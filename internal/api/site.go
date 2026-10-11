package api

import (
	"embed"
	"net/http"
	"strconv"
)

// The two public pages the App Store listing links to — the privacy policy
// and the support page, each in Korean and English — are served next to the
// API as GET /privacy and GET /support, so the one Caddy route in
// docs/deploy.md covers them and a redeploy is how they change. They are
// static files embedded in the binary; nothing here needs a session or the
// database.
//
//go:embed site/privacy.html site/support.html
var site embed.FS

var (
	privacyPage = mustPage("privacy.html")
	supportPage = mustPage("support.html")
)

// mustPage reads an embedded page at start-up, so a misspelt name fails the
// process (and every test), not the first visitor.
func mustPage(name string) []byte {
	b, err := site.ReadFile("site/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

// servePage answers GET and HEAD with one page. An hour of caching is
// plenty: the pages change with a deploy, not with the data.
func servePage(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Length", strconv.Itoa(len(body)))
		h.Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}
}
