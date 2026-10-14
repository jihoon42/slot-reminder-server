package config

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func key32(fill byte) string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = fill
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestDefaults(t *testing.T) {
	c, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Role != RoleAll || c.ListenAddr != ":8080" || c.LogFormat != "text" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if c.Sync.Tick != 10*time.Second || c.Sync.Lease != 120*time.Second || c.Sync.Concurrency != 2 || c.Sync.SlotHorizonDays != 30 {
		t.Errorf("unexpected sync defaults: %+v", c.Sync)
	}
	if c.SessionTTL != 180*24*time.Hour {
		t.Errorf("session ttl: %v", c.SessionTTL)
	}
	if c.Intra.BaseURL != "https://api.intra.42.fr" {
		t.Errorf("intra base url: %q", c.Intra.BaseURL)
	}
	if err := c.ValidateAuth(); err == nil {
		t.Error("ValidateAuth should fail with no auth settings")
	}
}

func TestMissingDatabaseURL(t *testing.T) {
	_, err := LoadFromEnv(env(map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("expected DATABASE_URL error, got %v", err)
	}
}

func TestReportsEveryProblemAtOnce(t *testing.T) {
	_, err := LoadFromEnv(env(map[string]string{
		"ROLE":       "batch",
		"LOG_FORMAT": "xml",
		"SYNC_TICK":  "-5s",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"ROLE", "DATABASE_URL", "LOG_FORMAT", "SYNC_TICK"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %s: %v", want, err)
		}
	}
}

func TestKeysAndTokenKeyRotation(t *testing.T) {
	c, err := LoadFromEnv(env(map[string]string{
		"DATABASE_URL":        "postgres://x",
		"STATE_HMAC_KEY":      key32('s'),
		"TOKEN_ENC_KEYS":      "1:" + key32('a') + ", 2:" + key32('b'),
		"INTRA_CLIENT_ID":     "uid",
		"INTRA_CLIENT_SECRET": "sec",
		"PUBLIC_BASE_URL":     "https://api.example.com",
		"APP_RETURN_URL":      "slotreminder://auth",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.StateHMACKey) != 32 {
		t.Errorf("state key length %d", len(c.StateHMACKey))
	}
	v, k, ok := c.CurrentTokenKey()
	if !ok || v != 2 || k[0] != 'b' {
		t.Errorf("current key: v=%d ok=%v first=%q", v, ok, k[0])
	}
	if got := c.Versions(); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("versions: %v", got)
	}
	if err := c.ValidateAuth(); err != nil {
		t.Errorf("ValidateAuth: %v", err)
	}
}

func TestRejectsBadKeys(t *testing.T) {
	cases := map[string]map[string]string{
		"short hmac":      {"STATE_HMAC_KEY": base64.StdEncoding.EncodeToString([]byte("short"))},
		"not base64":      {"STATE_HMAC_KEY": "***"},
		"dup version":     {"TOKEN_ENC_KEYS": "1:" + key32('a') + ",1:" + key32('b')},
		"bad version":     {"TOKEN_ENC_KEYS": "0:" + key32('a')},
		"missing colon":   {"TOKEN_ENC_KEYS": key32('a')},
		"demo code short": {"DEMO_ENABLED": "true", "DEMO_CODE": "abc"},
		"bad bool":        {"TRUST_PROXY": "yes please"},
		"bad url":         {"PUBLIC_BASE_URL": "api.example.com"},
		"intra not http":  {"INTRA_BASE_URL": "ftp://api.intra.42.fr"},
		"intra with path": {"INTRA_BASE_URL": "http://localhost:8484/v2"},
	}
	for name, extra := range cases {
		m := map[string]string{"DATABASE_URL": "postgres://x"}
		for k, v := range extra {
			m[k] = v
		}
		if _, err := LoadFromEnv(env(m)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestURLSafeBase64Accepted(t *testing.T) {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(0xfb) // produces '-' and '_' in URL-safe encoding
	}
	c, err := LoadFromEnv(env(map[string]string{
		"DATABASE_URL":   "postgres://x",
		"STATE_HMAC_KEY": base64.RawURLEncoding.EncodeToString(b),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.StateHMACKey) != 32 {
		t.Errorf("length %d", len(c.StateHMACKey))
	}
}

func TestLogtimeSettings(t *testing.T) {
	c, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Logtime.Enabled || c.Logtime.Baselines != nil || c.Logtime.PilotLogins != nil || c.Logtime.DailyCapHours != nil {
		t.Errorf("logtime must be off, with no pilots, no baselines and no daily caps, by default: %+v", c.Logtime)
	}
	c, err = LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_ENABLED": "true",
		"LOGTIME_BASELINES": " 69:40/80 , -1:40/80 ", "LOGTIME_PILOT_LOGINS": " jkim2, Demo_Jane ,"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Logtime.Enabled || len(c.Logtime.Baselines) != 2 || len(c.Logtime.Baselines[69]) != 2 ||
		c.Logtime.Baselines[69][0] != 40 || c.Logtime.Baselines[69][1] != 80 || len(c.Logtime.Baselines[-1]) != 2 {
		t.Errorf("logtime: %+v", c.Logtime)
	}
	if len(c.Logtime.PilotLogins) != 2 || !c.Logtime.PilotLogins["jkim2"] || !c.Logtime.PilotLogins["demo_jane"] {
		t.Errorf("pilot logins (lower case): %+v", c.Logtime.PilotLogins)
	}
	for _, bad := range []string{"69", "69:", "69:0", "69:80/40", "69:40/40", "x:40", "0:40", "69:40,69:50", "*:40", "*:1,*:2", "69:forty", ","} {
		if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_BASELINES": bad})); err == nil || !strings.Contains(err.Error(), "LOGTIME_BASELINES") {
			t.Errorf("%q: want an error naming LOGTIME_BASELINES, got %v", bad, err)
		}
	}
	for _, bad := range []string{",", "j kim", "jkim2@student.42gyeongsan.kr"} {
		if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_PILOT_LOGINS": bad})); err == nil || !strings.Contains(err.Error(), "LOGTIME_PILOT_LOGINS") {
			t.Errorf("%q: want an error naming LOGTIME_PILOT_LOGINS, got %v", bad, err)
		}
	}
	if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_ENABLED": "yes"})); err == nil || !strings.Contains(err.Error(), "LOGTIME_ENABLED") {
		t.Errorf("want an error naming LOGTIME_ENABLED, got %v", err)
	}
}

// The daily cap is per campus like the marks: one integer number of hours
// a day can hold, no wildcard, no default.
func TestLogtimeDailyCap(t *testing.T) {
	c, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_DAILY_CAP_HOURS": " 69:12 , -1:12 ,"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Logtime.DailyCapHours) != 2 || c.Logtime.DailyCapHours[69] != 12 || c.Logtime.DailyCapHours[-1] != 12 {
		t.Errorf("daily caps: %+v", c.Logtime.DailyCapHours)
	}
	if _, ok := c.Logtime.DailyCapHours[7]; ok {
		t.Errorf("a campus not listed must have no cap: %+v", c.Logtime.DailyCapHours)
	}
	for _, bad := range []string{"69", "69:", "69:0", "69:25", "69:-1", "69:12/13", "69:12.5", "69:twelve", "x:12", "0:12", "*:12", "69:12,69:10", ","} {
		if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_DAILY_CAP_HOURS": bad})); err == nil || !strings.Contains(err.Error(), "LOGTIME_DAILY_CAP_HOURS") {
			t.Errorf("%q: want an error naming LOGTIME_DAILY_CAP_HOURS, got %v", bad, err)
		}
	}
	// A bad cap does not hide the other problems (every problem at once).
	_, err = LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_DAILY_CAP_HOURS": "69:0", "LOGTIME_BASELINES": "69:0"}))
	if err == nil || !strings.Contains(err.Error(), "LOGTIME_DAILY_CAP_HOURS") || !strings.Contains(err.Error(), "LOGTIME_BASELINES") {
		t.Errorf("want both settings named, got %v", err)
	}
}

// The exam mirror is switched on like the logtime mirror: off by default,
// for the pilot logins whatever the switch, for everyone once it is on.
func TestExamSettings(t *testing.T) {
	c, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Exams.Enabled || c.Exams.PilotLogins != nil {
		t.Errorf("exams must be off, with no pilots, by default: %+v", c.Exams)
	}
	// The review account's exam notices have a switch of their own, off
	// by default.
	if c.Demo.ExamNotices {
		t.Error("the demo account's exam notices must be off by default")
	}
	c, err = LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "DEMO_EXAM_NOTICES": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Demo.ExamNotices {
		t.Error("DEMO_EXAM_NOTICES=true not read")
	}
	if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "DEMO_EXAM_NOTICES": "yes"})); err == nil || !strings.Contains(err.Error(), "DEMO_EXAM_NOTICES") {
		t.Errorf("want an error naming DEMO_EXAM_NOTICES, got %v", err)
	}
	c, err = LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "EXAMS_ENABLED": "true", "EXAMS_PILOT_LOGINS": " jkim2, Demo_Jane ,"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Exams.Enabled || len(c.Exams.PilotLogins) != 2 || !c.Exams.PilotLogins["jkim2"] || !c.Exams.PilotLogins["demo_jane"] {
		t.Errorf("exams: %+v", c.Exams)
	}
	for _, bad := range []string{",", "j kim", "jkim2@student.42gyeongsan.kr"} {
		if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "EXAMS_PILOT_LOGINS": bad})); err == nil || !strings.Contains(err.Error(), "EXAMS_PILOT_LOGINS") {
			t.Errorf("%q: want an error naming EXAMS_PILOT_LOGINS, got %v", bad, err)
		}
	}
	if _, err := LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "EXAMS_ENABLED": "yes"})); err == nil || !strings.Contains(err.Error(), "EXAMS_ENABLED") {
		t.Errorf("want an error naming EXAMS_ENABLED, got %v", err)
	}
	// The two mirrors are switched independently.
	c, err = LoadFromEnv(env(map[string]string{"DATABASE_URL": "postgres://x", "LOGTIME_ENABLED": "true"}))
	if err != nil || !c.Logtime.Enabled || c.Exams.Enabled {
		t.Errorf("logtime on, exams off: %v %+v %+v", err, c.Logtime.Enabled, c.Exams.Enabled)
	}
}
