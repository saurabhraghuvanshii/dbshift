package health

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func get(t *testing.T, path string, checks ...Check) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler("test", slog.New(slog.DiscardHandler), checks...).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestReadiness(t *testing.T) {
	pass := Check{"good", func(context.Context) error { return nil }}
	known := Check{"known", func(context.Context) error {
		return &Failure{Detail: "cannot connect", Err: errors.New("password=hunter2")}
	}}
	unknown := Check{"unknown", func(context.Context) error { return errors.New("password=hunter2") }}

	if rec := get(t, "/readyz", pass); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ready"`) {
		t.Fatalf("passing check: %d %s", rec.Code, rec.Body)
	}
	rec := get(t, "/readyz", pass, known, unknown)
	body := rec.Body.String()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "cannot connect") || !strings.Contains(body, "check failed") {
		t.Fatalf("failing checks: %d %s", rec.Code, body)
	}
	if strings.Contains(body, "hunter2") {
		t.Fatalf("response leaked an internal error: %s", body)
	}
}

func TestLivenessIgnoresChecks(t *testing.T) {
	rec := get(t, "/healthz", Check{"bad", func(context.Context) error { return errors.New("down") }})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestOnlyGetIsAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler("test", slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got %d", rec.Code)
	}
}
