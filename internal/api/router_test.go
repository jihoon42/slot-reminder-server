package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
