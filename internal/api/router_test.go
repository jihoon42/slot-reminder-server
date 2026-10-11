package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func do(t *testing.T, h http.Handler, method, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	var body map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s %s: body is not JSON: %q", method, path, rec.Body.String())
		}
	}
	return rec, body
}

func TestHealthOK(t *testing.T) {
	h := New(Deps{DB: fakeDB{}, Version: "test"})
	for _, path := range []string{"/healthz", "/v1/healthz"} {
		rec, body := do(t, h, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, rec.Code)
		}
		if body["status"] != "ok" || body["version"] != "test" {
			t.Errorf("%s: body %v", path, body)
		}
		if rec.Header().Get("X-Request-Id") == "" {
			t.Errorf("%s: missing X-Request-Id", path)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s: content type %q", path, ct)
		}
	}
	if rec, _ := do(t, h, http.MethodHead, "/healthz"); rec.Code != http.StatusOK { // uptime monitors probe with HEAD
		t.Errorf("HEAD /healthz: status %d", rec.Code)
	}
}

func TestHealthDatabaseDown(t *testing.T) {
	h := New(Deps{DB: fakeDB{err: errors.New("connection refused")}, Version: "test"})
	rec, body := do(t, h, http.MethodGet, "/healthz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	if body["code"] != "internal" {
		t.Errorf("body %v", body)
	}
}

func TestUnknownRouteIsJSON(t *testing.T) {
	h := New(Deps{DB: fakeDB{}, Version: "test"})
	rec, body := do(t, h, http.MethodGet, "/v1/nope")
	if rec.Code != http.StatusNotFound || body["code"] != "not_found" {
		t.Errorf("status %d body %v", rec.Code, body)
	}
	rec, body = do(t, h, http.MethodDelete, "/healthz")
	if rec.Code != http.StatusMethodNotAllowed || body["code"] != "not_found" {
		t.Errorf("status %d body %v", rec.Code, body)
	}
}

// The privacy policy and the support page come out of the binary (site.go);
// the App Store listing links to them on the API host.
func TestSitePages(t *testing.T) {
	h := New(Deps{DB: fakeDB{}, Version: "test"})
	for path, title := range map[string]string{"/privacy": "<title>Telecadeta 개인정보 처리방침", "/support": "<title>Telecadeta 지원"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Errorf("%s: content type %q", path, ct)
		}
		if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
			t.Errorf("%s: content length %q for %d bytes", path, cl, rec.Body.Len())
		}
		body := rec.Body.String()
		if !strings.Contains(body, title) || !strings.Contains(body, `<section id="en" lang="en">`) {
			t.Errorf("%s: not the bilingual page:\n%.200s", path, body)
		}
		// The operator's name and address are filled in, in both languages
		// (the support page's mailto link included).
		for _, blank := range []string{"[운영자 이름]", "[연락 이메일]", "[Operator name]", "[Contact email]", "mailto:["} {
			if strings.Contains(body, blank) {
				t.Errorf("%s: %q is still in the page", path, blank)
			}
		}
		if rec, _ := do(t, h, http.MethodHead, path); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("HEAD %s: status %d, %d body bytes", path, rec.Code, rec.Body.Len())
		}
		if rec, body := do(t, h, http.MethodPost, path); rec.Code != http.StatusMethodNotAllowed || body["code"] != "not_found" {
			t.Errorf("POST %s: %d %v", path, rec.Code, body)
		}
	}
	if !strings.Contains(string(supportPage), `href="mailto:jsuiskjh@gmail.com"`) {
		t.Error("support page: the mailto link does not carry the contact address")
	}

	// Nothing else changed: the API tree and the health check keep answering
	// JSON, and the pages exist only at their exact paths.
	for _, path := range []string{"/v1/privacy", "/v1/support", "/privacy/", "/support.html"} {
		if rec, body := do(t, h, http.MethodGet, path); rec.Code != http.StatusNotFound || body["code"] != "not_found" {
			t.Errorf("%s: %d %v", path, rec.Code, body)
		}
	}
	if rec, body := do(t, h, http.MethodGet, "/healthz"); rec.Code != http.StatusOK || body["status"] != "ok" {
		t.Errorf("/healthz: %d %v", rec.Code, body)
	}
}
