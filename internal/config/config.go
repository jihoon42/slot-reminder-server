// Package config reads the server configuration from environment variables
// and validates it once, at startup. Nothing else in the program reads the
// environment. See docs/architecture.md §8 for the variable list.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Role decides which parts of the process run. Exactly one worker must exist
// at any time (docs/architecture.md §3).
type Role string

const (
	RoleAll    Role = "all"    // API + worker in one process (default)
	RoleAPI    Role = "api"    // HTTP API only
	RoleWorker Role = "worker" // sync scheduler + notification dispatcher only
)

// Config is the fully parsed configuration.
type Config struct {
	Role          Role
	ListenAddr    string
	DatabaseURL   string
	PublicBaseURL *url.URL // external base URL of this server (callbacks, feed URLs); optional until auth ships
	AppReturnURL  *url.URL // where the OAuth callback sends the browser back to the app; optional until auth ships
	TrustProxy    bool

	LogLevel  slog.Level
	LogFormat string // "text" or "json"

	Intra struct {
		ClientID     string
		ClientSecret string
		BaseURL      string // API origin; only ever changed to point at tools/fake-intra
	}
	StateHMACKey []byte           // 32 bytes; signs OAuth state
	TokenEncKeys map[uint8][]byte // key version -> 32-byte AES key; the highest version encrypts
	SessionTTL   time.Duration

	APNs struct {
		KeyP8    []byte // contents of the .p8 key (APNS_KEY_P8 is a path or base64)
		KeyID    string
		TeamID   string
		BundleID string
	}
	FCMServiceAccountJSON []byte // FCM_SERVICE_ACCOUNT_JSON is a path or base64

	Sync struct {
		Tick            time.Duration
		Lease           time.Duration
		Concurrency     int
		SlotHorizonDays int
	}

	// Demo is the App Store review account (architecture.md §5.7).
	// ExamNotices lets it have the exam notification kinds planned, under
	// the device rule like every account (DEMO_EXAM_NOTICES, default
	// false). Off, the account keeps its seeded exam and GET /me/exams but
	// gets no exam rows: the reviewers on app 1.0 sign in after the seed
	// planned them, so the device rule cannot hold the rows back, and one
	// row breaks their notification history until the next seed. To be
	// turned on once no reviewer is on 1.0 any more.
	Demo struct {
		Enabled     bool
		Code        string
		ExamNotices bool
	}

	// Logtime is the logtime mirror behind the home tab (data-model.md §5
	// step E). It is on per account: for everyone when Enabled
	// (LOGTIME_ENABLED), and whatever the switch for the 42 logins in
	// PilotLogins (LOGTIME_PILOT_LOGINS, lower case) and for the review
	// account. Baselines are a campus's monthly reference marks the API
	// shows next to the total, per 42 campus id (LOGTIME_BASELINES=
	// "69:40/80": Gyeongsan's support thresholds); a campus not listed has
	// none, since the marks differ by campus. DailyCapHours is the most of
	// one day a campus counts, per campus id the same way
	// (LOGTIME_DAILY_CAP_HOURS="69:12": Gyeongsan's support grant counts a
	// day up to 12 hours); a campus not listed has no cap. The cap is a
	// reading rule of the API: the stored totals are never cut.
	Logtime struct {
		Enabled       bool
		PilotLogins   map[string]bool
		Baselines     map[int32][]int
		DailyCapHours map[int32]int
	}

	// Exams is the exam mirror (data-model.md §5 step F): the exam sessions
	// the user is registered for, read with the application token. On per
	// account the same way as the logtime mirror: everyone when Enabled
	// (EXAMS_ENABLED), the 42 logins in PilotLogins (EXAMS_PILOT_LOGINS,
	// lower case) whatever the switch, and the review account.
	Exams struct {
		Enabled     bool
		PilotLogins map[string]bool
	}
}

// Load reads the process environment.
func Load() (*Config, error) { return LoadFromEnv(os.Getenv) }

// LoadFromEnv reads configuration through get (os.Getenv in production, a map
// in tests). Every problem is reported at once, joined into one error.
func LoadFromEnv(get func(string) string) (*Config, error) {
	c := &Config{}
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	c.Role = Role(getDefault(get, "ROLE", string(RoleAll)))
	switch c.Role {
	case RoleAll, RoleAPI, RoleWorker:
	default:
		fail("ROLE must be all, api or worker (got %q)", c.Role)
	}

	c.ListenAddr = getDefault(get, "LISTEN_ADDR", ":8080")

	c.DatabaseURL = get("DATABASE_URL")
	if c.DatabaseURL == "" {
		fail("DATABASE_URL is required")
	}

	if v := get("PUBLIC_BASE_URL"); v != "" {
		u, err := parseHTTPURL(v)
		if err != nil {
			fail("PUBLIC_BASE_URL: %v", err)
		}
		c.PublicBaseURL = u
	}
	if v := get("APP_RETURN_URL"); v != "" {
		u, err := url.Parse(v)
		if err != nil || u.Scheme == "" {
			fail("APP_RETURN_URL must be an absolute URL (https universal link or custom scheme)")
		}
		c.AppReturnURL = u
	}

	var err error
	if c.TrustProxy, err = parseBool(get, "TRUST_PROXY", false); err != nil {
		fail("%v", err)
	}

	if err := c.LogLevel.UnmarshalText([]byte(getDefault(get, "LOG_LEVEL", "info"))); err != nil {
		fail("LOG_LEVEL: %v", err)
	}
	c.LogFormat = getDefault(get, "LOG_FORMAT", "text")
	if c.LogFormat != "text" && c.LogFormat != "json" {
		fail("LOG_FORMAT must be text or json (got %q)", c.LogFormat)
	}

	c.Intra.ClientID = get("INTRA_CLIENT_ID")
	c.Intra.ClientSecret = get("INTRA_CLIENT_SECRET")
	c.Intra.BaseURL = getDefault(get, "INTRA_BASE_URL", "https://api.intra.42.fr")
	if u, err := parseHTTPURL(c.Intra.BaseURL); err != nil {
		fail("INTRA_BASE_URL: %v", err)
	} else if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		fail("INTRA_BASE_URL must be an origin without a path (got %q)", c.Intra.BaseURL)
	}

	if v := get("STATE_HMAC_KEY"); v != "" {
		k, err := decodeKey(v)
		if err != nil {
			fail("STATE_HMAC_KEY: %v", err)
		}
		c.StateHMACKey = k
	}
	if v := get("TOKEN_ENC_KEYS"); v != "" {
		keys, err := parseTokenKeys(v)
		if err != nil {
			fail("TOKEN_ENC_KEYS: %v", err)
		}
		c.TokenEncKeys = keys
	}

	if c.SessionTTL, err = parseDuration(get, "SESSION_TTL", 180*24*time.Hour); err != nil {
		fail("%v", err)
	}

	if v := get("APNS_KEY_P8"); v != "" {
		b, err := readPathOrBase64(v)
		if err != nil {
			fail("APNS_KEY_P8: %v", err)
		}
		c.APNs.KeyP8 = b
	}
	c.APNs.KeyID = get("APNS_KEY_ID")
	c.APNs.TeamID = get("APNS_TEAM_ID")
	c.APNs.BundleID = get("APNS_BUNDLE_ID")

	if v := get("FCM_SERVICE_ACCOUNT_JSON"); v != "" {
		b, err := readPathOrBase64(v)
		if err != nil {
			fail("FCM_SERVICE_ACCOUNT_JSON: %v", err)
		}
		c.FCMServiceAccountJSON = b
	}

	if c.Sync.Tick, err = parseDuration(get, "SYNC_TICK", 10*time.Second); err != nil {
		fail("%v", err)
	}
	if c.Sync.Lease, err = parseDuration(get, "SYNC_LEASE", 120*time.Second); err != nil {
		fail("%v", err)
	}
	if c.Sync.Concurrency, err = parseInt(get, "SYNC_CONCURRENCY", 2, 1, 16); err != nil {
		fail("%v", err)
	}
	if c.Sync.SlotHorizonDays, err = parseInt(get, "SYNC_SLOT_HORIZON_DAYS", 30, 1, 90); err != nil {
		fail("%v", err)
	}

	if c.Demo.Enabled, err = parseBool(get, "DEMO_ENABLED", false); err != nil {
		fail("%v", err)
	}
	c.Demo.Code = get("DEMO_CODE")
	if c.Demo.Enabled && len(c.Demo.Code) < 8 {
		fail("DEMO_CODE must be at least 8 characters when DEMO_ENABLED=true")
	}
	if c.Demo.ExamNotices, err = parseBool(get, "DEMO_EXAM_NOTICES", false); err != nil {
		fail("%v", err)
	}

	if c.Logtime.Enabled, err = parseBool(get, "LOGTIME_ENABLED", false); err != nil {
		fail("%v", err)
	}
	if v := get("LOGTIME_PILOT_LOGINS"); v != "" {
		if c.Logtime.PilotLogins, err = parseLogins(v); err != nil {
			fail("LOGTIME_PILOT_LOGINS: %v", err)
		}
	}
	if v := get("LOGTIME_BASELINES"); v != "" {
		if c.Logtime.Baselines, err = parseBaselines(v); err != nil {
			fail("LOGTIME_BASELINES: %v", err)
		}
	}
	if v := get("LOGTIME_DAILY_CAP_HOURS"); v != "" {
		if c.Logtime.DailyCapHours, err = parseDailyCaps(v); err != nil {
			fail("LOGTIME_DAILY_CAP_HOURS: %v", err)
		}
	}

	if c.Exams.Enabled, err = parseBool(get, "EXAMS_ENABLED", false); err != nil {
		fail("%v", err)
	}
	if v := get("EXAMS_PILOT_LOGINS"); v != "" {
		if c.Exams.PilotLogins, err = parseLogins(v); err != nil {
			fail("EXAMS_PILOT_LOGINS: %v", err)
		}
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return c, nil
}

// ValidateAuth reports what the 42 login flow needs. Called by the parts of
// the server that implement it; the skeleton only needs the database.
func (c *Config) ValidateAuth() error {
	var errs []error
	if c.Intra.ClientID == "" || c.Intra.ClientSecret == "" {
		errs = append(errs, errors.New("INTRA_CLIENT_ID and INTRA_CLIENT_SECRET are required"))
	}
	if c.StateHMACKey == nil {
		errs = append(errs, errors.New("STATE_HMAC_KEY is required"))
	}
	if len(c.TokenEncKeys) == 0 {
		errs = append(errs, errors.New("TOKEN_ENC_KEYS is required"))
	}
	if c.PublicBaseURL == nil {
		errs = append(errs, errors.New("PUBLIC_BASE_URL is required"))
	}
	if c.AppReturnURL == nil {
		errs = append(errs, errors.New("APP_RETURN_URL is required"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("config (auth): %w", errors.Join(errs...))
	}
	return nil
}

// CurrentTokenKey returns the highest-versioned encryption key, which new
// tokens are encrypted with. ok is false when no keys are configured.
func (c *Config) CurrentTokenKey() (version uint8, key []byte, ok bool) {
	for v, k := range c.TokenEncKeys {
		if !ok || v > version {
			version, key, ok = v, k, true
		}
	}
	return version, key, ok
}

// ---------------------------------------------------------------- helpers

func getDefault(get func(string) string, name, def string) string {
	if v := get(name); v != "" {
		return v
	}
	return def
}

func parseBool(get func(string) string, name string, def bool) (bool, error) {
	v := get(name)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("%s must be true or false (got %q)", name, v)
	}
	return b, nil
}

func parseInt(get func(string) string, name string, def, minVal, maxVal int) (int, error) {
	v := get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < minVal || n > maxVal {
		return def, fmt.Errorf("%s must be an integer in [%d, %d] (got %q)", name, minVal, maxVal, v)
	}
	return n, nil
}

func parseDuration(get func(string) string, name string, def time.Duration) (time.Duration, error) {
	v := get(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def, fmt.Errorf("%s must be a positive duration like 10s or 4320h (got %q)", name, v)
	}
	return d, nil
}

func parseHTTPURL(v string) (*url.URL, error) {
	u, err := url.Parse(v)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("must be an absolute http(s) URL (got %q)", v)
	}
	return u, nil
}

// decodeKey accepts standard or URL-safe base64 (with or without padding)
// and requires exactly 32 bytes.
func decodeKey(v string) ([]byte, error) {
	v = strings.TrimSpace(v)
	encodings := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	var last error
	for _, enc := range encodings {
		b, err := enc.DecodeString(v)
		if err == nil {
			if len(b) != 32 {
				return nil, fmt.Errorf("must decode to 32 bytes (got %d); generate one with `openssl rand -base64 32`", len(b))
			}
			return b, nil
		}
		last = err
	}
	return nil, fmt.Errorf("not base64: %v", last)
}

// parseTokenKeys parses "1:<base64>,2:<base64>". Versions must be unique
// and in 1..255.
func parseTokenKeys(v string) (map[uint8][]byte, error) {
	keys := map[uint8][]byte{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ver, b64, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("entry %q must look like <version>:<base64 key>", part)
		}
		n, err := strconv.Atoi(strings.TrimSpace(ver))
		if err != nil || n < 1 || n > 255 {
			return nil, fmt.Errorf("key version %q must be an integer in [1, 255]", ver)
		}
		if _, dup := keys[uint8(n)]; dup {
			return nil, fmt.Errorf("key version %d listed twice", n)
		}
		k, err := decodeKey(b64)
		if err != nil {
			return nil, fmt.Errorf("key version %d: %w", n, err)
		}
		keys[uint8(n)] = k
	}
	if len(keys) == 0 {
		return nil, errors.New("no keys")
	}
	return keys, nil
}

// loginRe is the shape of a 42 login (letters, digits, and the odd
// punctuation), enough to catch a stray space or a whole email address.
var loginRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// parseLogins parses a comma-separated list of 42 logins into a lower-case
// set.
func parseLogins(v string) (map[string]bool, error) {
	logins := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !loginRe.MatchString(part) {
			return nil, fmt.Errorf("%q is not a 42 login", part)
		}
		logins[strings.ToLower(part)] = true
	}
	if len(logins) == 0 {
		return nil, errors.New("no logins")
	}
	return logins, nil
}

// parseCampusID reads the campus of a per-campus entry: a 42 campus id, or
// a negative one for a synthetic campus (the review account's is -1).
// There is no wildcard: such a setting is one campus's rule, wrong for
// another.
func parseCampusID(s string) (int32, error) {
	id, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || id == 0 || id < math.MinInt32 || id > math.MaxInt32 {
		return 0, errors.New("campus id must be a non-zero integer (no wildcard: the setting is one campus's)")
	}
	return int32(id), nil
}

// parseBaselines parses "<campus id>:<hours>[/<hours>...][,...]". Hours are
// positive integers in ascending order (40/80: the first mark, then the
// next). The campus id rules are parseCampusID's.
func parseBaselines(v string) (map[int32][]int, error) {
	byCampus := map[int32][]int{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		campus, marks, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("entry %q must look like <campus id>:<hours>/<hours>", part)
		}
		var hours []int
		for _, h := range strings.Split(marks, "/") {
			n, err := strconv.Atoi(strings.TrimSpace(h))
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("entry %q: hours must be positive integers", part)
			}
			if len(hours) > 0 && n <= hours[len(hours)-1] {
				return nil, fmt.Errorf("entry %q: hours must be ascending", part)
			}
			hours = append(hours, n)
		}
		id, err := parseCampusID(campus)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", part, err)
		}
		if _, dup := byCampus[id]; dup {
			return nil, fmt.Errorf("campus %d listed twice", id)
		}
		byCampus[id] = hours
	}
	if len(byCampus) == 0 {
		return nil, errors.New("no entries")
	}
	return byCampus, nil
}

// parseDailyCaps parses "<campus id>:<hours>[,...]": the most of one day a
// campus counts, an integer number of hours in 1..24 (a cap a day cannot
// reach is a typo). The campus id rules are parseCampusID's: no wildcard,
// since the cap is one campus's rule; a campus not listed has no cap.
func parseDailyCaps(v string) (map[int32]int, error) {
	byCampus := map[int32]int{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		campus, hours, ok := strings.Cut(part, ":")
		if !ok {
			return nil, fmt.Errorf("entry %q must look like <campus id>:<hours>", part)
		}
		n, err := strconv.Atoi(strings.TrimSpace(hours))
		if err != nil || n < 1 || n > 24 {
			return nil, fmt.Errorf("entry %q: hours must be an integer in [1, 24]", part)
		}
		id, err := parseCampusID(campus)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", part, err)
		}
		if _, dup := byCampus[id]; dup {
			return nil, fmt.Errorf("campus %d listed twice", id)
		}
		byCampus[id] = n
	}
	if len(byCampus) == 0 {
		return nil, errors.New("no entries")
	}
	return byCampus, nil
}

// readPathOrBase64 loads a secret that is given either as a file path or
// inline as base64 (handy for PaaS environments without a filesystem).
func readPathOrBase64(v string) ([]byte, error) {
	if _, err := os.Stat(v); err == nil {
		b, err := os.ReadFile(v)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(strings.TrimSpace(v)); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("neither an existing file path nor base64")
}

// Versions lists the configured token key versions, ascending (for logs).
func (c *Config) Versions() []int {
	out := make([]int, 0, len(c.TokenEncKeys))
	for v := range c.TokenEncKeys {
		out = append(out, int(v))
	}
	sort.Ints(out)
	return out
}
