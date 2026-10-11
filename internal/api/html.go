package api

import (
	"html/template"
	"io"
	"net/http"
	"strings"
)

// The two browser-facing login pages (GET /auth/login, GET /auth/callback)
// render this when something went wrong before the browser could be sent
// back to the app. The only other HTML the server serves is the two static
// pages in site.go.
var errorPage = template.Must(template.New("error").Parse(`<!doctype html>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · 42 Slot Reminder</title>
<style>
body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;margin:0;padding:2rem;
     max-width:32rem;color:#1a1a1a;background:#fafafa}
h1{font-size:1.25rem;margin:0 0 .75rem}
p{line-height:1.5;margin:0}
</style>
<h1>{{.Title}}</h1>
<p>{{.Message}}</p>
`))

// page renders the error page to a string (the generated text/html response
// objects take a reader).
func page(title, message string) string {
	var b strings.Builder
	_ = errorPage.Execute(&b, struct{ Title, Message string }{title, message})
	return b.String()
}

func writeHTML(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, page(title, message))
}
