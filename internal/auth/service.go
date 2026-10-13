// Package auth runs the 42 login flow and owns app sessions
// (docs/architecture.md §5.1): the signed OAuth state, the callback that
// turns a 42 code into a user row plus encrypted tokens, the one-time login
// code that carries the login back into the app, and the bearer sessions
// every other request is checked against.
package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
	"github.com/jihoon42/slot-reminder-server/internal/i18n"
	"github.com/jihoon42/slot-reminder-server/internal/intra"
	"github.com/jihoon42/slot-reminder-server/internal/store"
)

const (
	// DemoUserID is the seeded App Store review account (users.id < 0 ⇔ is_demo).
	DemoUserID int64 = -1

	DefaultSessionTTL   = 180 * 24 * time.Hour
	DefaultLoginCodeTTL = 60 * time.Second

	// PlatformWeb marks sessions whose platform is unknown (demo login).
	PlatformWeb = "web"
)

// Error codes carried back to the app in the callback redirect (?error=).
const (
	CallbackAccessDenied     = "access_denied"     // the user refused consent on the intra
	CallbackIntraDenied      = "intra_denied"      // the intra rejected the code (reused, expired)
	CallbackIntraUnavailable = "intra_unavailable" // network, 5xx, rate limit
	CallbackInternal         = "internal"
)

var (
	ErrInvalidCode  = errors.New("auth: unknown, expired or consumed login code")
	ErrUnauthorized = errors.New("auth: no valid session")
	ErrDemoDisabled = errors.New("auth: demo login disabled")
	ErrNotFound     = errors.New("auth: user not found")
)

// ValidationError reports a bad field in a request body.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return "auth: " + e.Field + ": " + e.Message }

// IntraAuth is what the login flow needs from the intra client.
type IntraAuth interface {
	AuthorizeURL(redirectURI, state string, scopes ...string) string
	Exchange(ctx context.Context, code, redirectURI string) (intra.Token, error)
	WithToken(accessToken string) intra.Source
}

// Options configures a Service.
type Options struct {
	CallbackURL  string   // absolute URL of GET /v1/auth/callback, registered on the 42 application
	AppReturnURL *url.URL // universal / app link the callback sends the browser to
	SessionTTL   time.Duration
	LoginCodeTTL time.Duration
	DemoEnabled  bool
	DemoCode     string
	Logger       *slog.Logger
}

// Service is safe for concurrent use.
type Service struct {
	pool   *store.Pool
	q      *dbgen.Queries
	intra  IntraAuth
	signer *StateSigner
	cipher *TokenCipher
	o      Options
	log    *slog.Logger
	now    func() time.Time
}

// New wires the service. pool may be shared with the rest of the server.
func New(pool *store.Pool, ic IntraAuth, signer *StateSigner, cipher *TokenCipher, o Options) (*Service, error) {
	if o.CallbackURL == "" || o.AppReturnURL == nil {
		return nil, errors.New("auth: CallbackURL and AppReturnURL are required")
	}
	if o.SessionTTL <= 0 {
		o.SessionTTL = DefaultSessionTTL
	}
	if o.LoginCodeTTL <= 0 {
		o.LoginCodeTTL = DefaultLoginCodeTTL
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.DemoEnabled && len(o.DemoCode) < 8 {
		return nil, errors.New("auth: DemoCode must be at least 8 characters when demo login is enabled")
	}
	return &Service{pool: pool, q: dbgen.New(pool), intra: ic, signer: signer, cipher: cipher,
		o: o, log: o.Logger, now: time.Now}, nil
}

// User is the account as the API shows it.
type User struct {
	ID          int64
	Login       string
	DisplayName *string
	ImageURL    *string
	CampusID    *int32
	Timezone    string
	Locale      string
	IsDemo      bool
	CreatedAt   time.Time
}

// Session is a freshly issued bearer session.
type Session struct {
	Token     string // shown to the app once; only its hash is stored
	ExpiresAt time.Time
	User      User
}

// Principal is who an authenticated request acts as.
type Principal struct {
	SessionID int64
	UserID    int64
	Platform  string
	IsDemo    bool
	Timezone  string
	Locale    string
}

// ---------------------------------------------------------------- login

// StartLogin returns the intra authorize URL the browser is sent to.
func (s *Service) StartLogin(platform string) (string, error) {
	state, err := s.signer.Sign(platform)
	if err != nil {
		return "", err
	}
	return s.intra.AuthorizeURL(s.o.CallbackURL, state), nil
}

// CallbackParams is what the intra sends to GET /auth/callback.
type CallbackParams struct {
	Code             string
	State            string
	Error            string // OAuth error code, e.g. access_denied
	ErrorDescription string
}

// FinishLogin handles the callback. The returned URL is where the browser
// goes next: the app link with ?code=<one-time code>, or with ?error=<code>
// when the intra refused or failed. Only an invalid state is an error — the
// page cannot be trusted to belong to a login the app started.
func (s *Service) FinishLogin(ctx context.Context, p CallbackParams) (string, error) {
	platform, err := s.signer.Verify(p.State)
	if err != nil {
		return "", err
	}
	if p.Error != "" || p.Code == "" {
		code := CallbackIntraDenied
		if p.Error == "access_denied" {
			code = CallbackAccessDenied
		}
		s.log.Info("login refused by the intra", "platform", platform, "error", p.Error, "description", p.ErrorDescription)
		return s.appReturn("error", code), nil
	}

	tok, err := s.intra.Exchange(ctx, p.Code, s.o.CallbackURL)
	if err != nil {
		s.log.Warn("login: code exchange failed", "platform", platform, "err", err)
		return s.appReturn("error", callbackCodeFor(err)), nil
	}
	me, err := s.intra.WithToken(tok.AccessToken).Me(ctx)
	if err != nil {
		s.log.Warn("login: /v2/me failed", "platform", platform, "err", err)
		return s.appReturn("error", callbackCodeFor(err)), nil
	}

	loginCode, err := NewSecret()
	if err != nil {
		return "", err
	}
	if err := s.pool.Tx(ctx, func(tx pgx.Tx) error {
		return s.enrol(ctx, s.q.WithTx(tx), me, tok, platform, loginCode)
	}); err != nil {
		s.log.Error("login: enrol failed", "platform", platform, "user_id", me.ID, "err", err)
		return s.appReturn("error", CallbackInternal), nil
	}
	s.log.Info("login", "user_id", me.ID, "login", me.Login, "platform", platform)
	return s.appReturn("code", loginCode), nil
}

// enrol writes everything a login produces, in one transaction: the
// campuses, the intra mirror row, the account (created once, timezone/locale
// seeded from the primary campus), its settings and sync state, the
// encrypted tokens, the user's own projects, and the one-time login code.
func (s *Service) enrol(ctx context.Context, q *dbgen.Queries, me intra.Me, tok intra.Token, platform, loginCode string) error {
	if me.ID <= 0 {
		return fmt.Errorf("intra user id %d is not positive", me.ID)
	}
	timezone, locale := "UTC", i18n.Default
	var campusID *int32
	if c, ok := me.PrimaryCampus(); ok {
		if c.TimeZone != "" {
			if _, err := time.LoadLocation(c.TimeZone); err == nil {
				timezone = c.TimeZone
			}
		}
		locale = i18n.Match(c.Language)
		id := int32(c.ID)
		campusID = &id
	}
	// The campuses with their time zone: the logtime mirror cuts days in
	// the primary one's (data-model.md §5 step E).
	for _, c := range me.Campuses {
		if err := q.UpsertCampus(ctx, dbgen.UpsertCampusParams{ID: int32(c.ID), Name: c.Name,
			TimeZone: nonEmpty(c.TimeZone), Language: nonEmpty(c.Language)}); err != nil {
			return fmt.Errorf("campus %d: %w", c.ID, err)
		}
	}
	if err := q.UpsertIntraUser(ctx, dbgen.UpsertIntraUserParams{
		ID: me.ID, Login: me.Login, DisplayName: nonEmpty(me.DisplayName), ImageUrl: nonEmpty(me.ImageURL), CampusID: campusID,
	}); err != nil {
		return fmt.Errorf("intra user: %w", err)
	}
	if _, err := q.EnsureUser(ctx, dbgen.EnsureUserParams{ID: me.ID, Timezone: timezone, Locale: locale}); err != nil {
		return fmt.Errorf("user: %w", err)
	}
	if err := q.EnsureNotificationSettings(ctx, me.ID); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := q.EnsureSyncState(ctx, me.ID); err != nil {
		return fmt.Errorf("sync state: %w", err)
	}
	accessEnc, version, err := s.cipher.Encrypt(me.ID, tok.AccessToken)
	if err != nil {
		return err
	}
	refreshEnc, _, err := s.cipher.Encrypt(me.ID, tok.RefreshToken)
	if err != nil {
		return err
	}
	if err := q.UpsertIntraToken(ctx, dbgen.UpsertIntraTokenParams{
		UserID: me.ID, AccessTokenEnc: accessEnc, RefreshTokenEnc: refreshEnc, KeyVersion: int16(version),
		Scope: tok.Scope, AccessTokenExpiresAt: tok.ExpiresAt,
	}); err != nil {
		return fmt.Errorf("token: %w", err)
	}
	for _, p := range me.Projects {
		if err := q.UpsertProject(ctx, dbgen.UpsertProjectParams{ID: p.ID, Name: p.Name, Slug: p.Slug}); err != nil {
			return fmt.Errorf("project %d: %w", p.ID, err)
		}
	}
	if err := q.CreateLoginCode(ctx, dbgen.CreateLoginCodeParams{
		CodeHash: HashSecret(loginCode), UserID: me.ID, Platform: platform, ExpiresAt: s.now().Add(s.o.LoginCodeTTL),
	}); err != nil {
		return fmt.Errorf("login code: %w", err)
	}
	return nil
}

func callbackCodeFor(err error) string {
	switch {
	case errors.Is(err, intra.ErrInvalidGrant), errors.Is(err, intra.ErrUnauthorized):
		return CallbackIntraDenied
	case errors.Is(err, intra.ErrTransient), errors.Is(err, intra.ErrRateLimited):
		return CallbackIntraUnavailable
	default:
		return CallbackInternal
	}
}

// appReturn is the configured app link with one query parameter added.
func (s *Service) appReturn(key, value string) string {
	u := *s.o.AppReturnURL
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

// ---------------------------------------------------------------- sessions

// Exchange consumes a one-time login code and issues a session.
func (s *Service) Exchange(ctx context.Context, code string, appVersion *string) (Session, error) {
	if code == "" || len(code) > 128 {
		return Session{}, ErrInvalidCode
	}
	row, err := s.q.ConsumeLoginCode(ctx, HashSecret(code))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrInvalidCode
	}
	if err != nil {
		return Session{}, fmt.Errorf("consume login code: %w", err)
	}
	return s.issue(ctx, row.UserID, row.Platform, appVersion)
}

// DemoLogin issues a session for the seeded demo account when DEMO_ENABLED
// and the shared code matches.
func (s *Service) DemoLogin(ctx context.Context, code string) (Session, error) {
	if !s.o.DemoEnabled {
		return Session{}, ErrDemoDisabled
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(s.o.DemoCode)) != 1 {
		return Session{}, ErrInvalidCode
	}
	sess, err := s.issue(ctx, DemoUserID, PlatformWeb, nil)
	if errors.Is(err, ErrNotFound) {
		return Session{}, fmt.Errorf("%w: demo account not seeded (run `slotreminder seed-demo`)", ErrDemoDisabled)
	}
	return sess, err
}

func (s *Service) issue(ctx context.Context, userID int64, platform string, appVersion *string) (Session, error) {
	user, err := s.User(ctx, userID)
	if err != nil {
		return Session{}, err
	}
	token, err := NewSecret()
	if err != nil {
		return Session{}, err
	}
	row, err := s.q.CreateSession(ctx, dbgen.CreateSessionParams{
		UserID: userID, TokenHash: HashSecret(token), Platform: platform, AppVersion: appVersion,
		ExpiresAt: s.now().Add(s.o.SessionTTL),
	})
	if err != nil {
		return Session{}, fmt.Errorf("create session: %w", err)
	}
	s.log.Info("session issued", "user_id", userID, "platform", platform, "session_id", row.ID)
	return Session{Token: token, ExpiresAt: row.ExpiresAt, User: user}, nil
}

// Authenticate resolves a bearer token. ErrUnauthorized covers every way a
// token can be bad; callers never learn which.
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, error) {
	if token == "" || len(token) > 128 {
		return Principal{}, ErrUnauthorized
	}
	row, err := s.q.GetSessionByTokenHash(ctx, HashSecret(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthorized
	}
	if err != nil {
		return Principal{}, fmt.Errorf("session lookup: %w", err)
	}
	if err := s.q.TouchSession(ctx, row.ID); err != nil {
		s.log.Debug("touch session", "session_id", row.ID, "err", err)
	}
	return Principal{SessionID: row.ID, UserID: row.UserID, Platform: row.Platform,
		IsDemo: row.IsDemo, Timezone: row.Timezone, Locale: row.Locale}, nil
}

// Logout revokes the session. Revoking twice is fine.
func (s *Service) Logout(ctx context.Context, sessionID int64) error {
	_, err := s.q.RevokeSession(ctx, sessionID)
	return err
}

// ---------------------------------------------------------------- account

// User loads the account for the API.
func (s *Service) User(ctx context.Context, id int64) (User, error) {
	row, err := s.q.GetUser(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return User{ID: row.ID, Login: row.Login, DisplayName: row.DisplayName, ImageURL: row.ImageUrl, CampusID: row.CampusID,
		Timezone: row.Timezone, Locale: row.Locale, IsDemo: row.IsDemo, CreatedAt: row.CreatedAt}, nil
}

// UpdateUser changes the time zone and/or locale; nil leaves a field alone.
func (s *Service) UpdateUser(ctx context.Context, id int64, timezone, locale *string) (User, error) {
	if timezone != nil {
		if *timezone == "" || len(*timezone) > 64 {
			return User{}, &ValidationError{Field: "timezone", Message: "must be an IANA zone name"}
		}
		if _, err := time.LoadLocation(*timezone); err != nil {
			return User{}, &ValidationError{Field: "timezone", Message: "unknown IANA zone name"}
		}
	}
	if locale != nil && !i18n.IsSupported(*locale) {
		return User{}, &ValidationError{Field: "locale", Message: "must be one of ko, en, fr, pt"}
	}
	if err := s.q.UpdateUserPrefs(ctx, dbgen.UpdateUserPrefsParams{ID: id, Timezone: timezone, Locale: locale}); err != nil {
		return User{}, fmt.Errorf("update user: %w", err)
	}
	return s.User(ctx, id)
}

// DeleteUser removes the account and, through cascades, everything it owns.
func (s *Service) DeleteUser(ctx context.Context, id int64) error {
	n, err := s.q.DeleteUser(ctx, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	s.log.Info("account deleted", "user_id", id)
	return nil
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
