// Package i18n holds what the server needs to speak the user's language:
// the supported locales and, later, the message catalogues for notifications
// and calendar feeds (architecture.md §5.3).
package i18n

import "strings"

// Supported locales, in the order the apps ship translations. Adding one is a
// deliberate API change (api/openapi.yaml: Locale).
var Supported = []string{"ko", "en", "fr", "pt"}

// Default is used when nothing better is known.
const Default = "en"

// IsSupported reports whether tag is exactly one of Supported.
func IsSupported(tag string) bool {
	for _, s := range Supported {
		if tag == s {
			return true
		}
	}
	return false
}

// Match picks the supported locale for a BCP 47-ish tag as the intra or a
// device reports it: "ko", "pt-BR" → "pt", "fr_CA" → "fr", "" or "ja" → Default.
func Match(tag string) string {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if i := strings.IndexAny(tag, "-_"); i >= 0 {
		tag = tag[:i]
	}
	if IsSupported(tag) {
		return tag
	}
	return Default
}
