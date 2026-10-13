package notify

import (
	"strconv"
	"strings"
)

// The exam notification kinds reach an account only when one of its
// installs runs an app that knows them. The 1.0 iOS app decodes the
// notification history with a closed enum (Components.Schemas.Notification
// .kindPayload) and fails the whole page on a kind it does not know, while
// a push with an unknown kind only opens the Week tab. So the rows are
// planned for an account with at least one device on app 1.1.0 or later
// (devices.app_version, as the app reports it: "1.1.0 (3)"), and for
// nobody else. An account with a 1.1 phone and a 1.0 tablet gets them and
// the tablet's history page fails until it is updated; that is the
// trade-off of judging by the newest install.

// examNoticesMinVersion is the first app version that knows the exam kinds.
var examNoticesMinVersion = [3]int{1, 1, 0}

// examNoticesEnabled reports whether any of the versions (one per device,
// nil when the device never reported one) is examNoticesMinVersion or
// later.
func examNoticesEnabled(versions []*string) bool {
	for _, v := range versions {
		if v != nil && versionAtLeast(*v, examNoticesMinVersion) {
			return true
		}
	}
	return false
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
