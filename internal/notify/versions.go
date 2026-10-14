package notify

import (
	"strconv"
	"strings"
	"time"

	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// The exam notification kinds reach an account only when every app it is
// still used from knows them. The 1.0 iOS app decodes the notification
// history with a closed enum (Components.Schemas.Notification.kindPayload)
// and fails the whole page on a kind it does not know, whatever the row's
// status, while a push with an unknown kind only opens the Week tab. So
// the rows are planned for an account whose recent installs, the devices
// not invalidated and seen within recentDeviceWindow, all run app 1.1.0 or
// later (devices.app_version, as the app reports it: "1.1.0 (3)"), and
// only when there is at least one such install. One recent install on 1.0
// holds the rows back even next to a 1.1 one: the demo account is shared
// with reviewers on 1.0 while a 1.1 build is tried on it, and an own
// account may run a 1.0 TestFlight build next to a 1.1 one; a row, once
// written, stays in the history and cannot be taken back. The price is an
// account that keeps an old 1.0 install around getting no exam notices
// for up to fourteen days after that install was last opened, and a
// broken history screen is worse (2026-10-14). The review account is held
// back further: its reviewers on 1.0 sign in after the seed planned the
// rows, so it gets the exam kinds only under DEMO_EXAM_NOTICES (hook.go,
// WithDemoExamNotices).

// examNoticesMinVersion is the first app version that knows the exam kinds.
var examNoticesMinVersion = [3]int{1, 1, 0}

// recentDeviceWindow is how long after it was last seen an install still
// counts as one the account is used from.
const recentDeviceWindow = 14 * 24 * time.Hour

// examNoticesEnabled judges the account's installs (ListDeviceAppVersions
// rows) as of now: true when at least one is recent and every recent one
// runs examNoticesMinVersion or later. An install that never reported a
// version counts as older.
func examNoticesEnabled(devices []dbgen.ListDeviceAppVersionsRow, now time.Time) bool {
	recent := 0
	for _, d := range devices {
		if d.InvalidatedAt != nil || d.LastSeenAt.Before(now.Add(-recentDeviceWindow)) {
			continue
		}
		recent++
		if d.AppVersion == nil || !versionAtLeast(*d.AppVersion, examNoticesMinVersion) {
			return false
		}
	}
	return recent > 0
}

// versionAtLeast parses the leading dotted number of v ("1.1.0 (3)",
// "1.10", "2") and compares it to want; what it cannot parse is older.
func versionAtLeast(v string, want [3]int) bool {
	v = strings.TrimSpace(v)
	end := 0
	for end < len(v) && (v[end] >= '0' && v[end] <= '9' || v[end] == '.') {
		end++
	}
	var got [3]int
	parts := strings.Split(v[:end], ".")
	if len(parts) == 0 || parts[0] == "" {
		return false
	}
	for i, p := range parts {
		if i >= len(got) {
			break
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		got[i] = n
	}
	for i := range got {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}
