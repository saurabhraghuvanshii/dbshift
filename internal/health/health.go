// Package health serves liveness and readiness endpoints.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/buildinfo"
)

const checkTimeout = 2 * time.Second

// Failure is a check error whose Detail is safe to show to clients. Any other
// error is logged and reported only as "check failed".
type Failure struct {
	Detail string
	Err    error
}

func (f *Failure) Error() string {
	if f.Err == nil {
		return f.Detail
	}
	return f.Detail + ": " + f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }

// Check is one readiness condition.
type Check struct {
	Name string
	Run  func(context.Context) error
}

type checkResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type response struct {
	Status  string        `json:"status"`
	Service string        `json:"service"`
	Version string        `json:"version"`
	Checks  []checkResult `json:"checks,omitempty"`
}

// Handler serves GET /healthz, which only shows the process is alive, and
// GET /readyz, which runs every check.
func Handler(service string, log *slog.Logger, checks ...Check) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, response{Status: "alive", Service: service, Version: buildinfo.Version})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
		defer cancel()

		code := http.StatusOK
		body := response{Status: "ready", Service: service, Version: buildinfo.Version}
		for _, check := range checks {
			result := checkResult{Name: check.Name, Status: "pass"}
			if err := check.Run(ctx); err != nil {
				log.Warn("readiness check failed", "check", check.Name, "error", err)
				code, body.Status = http.StatusServiceUnavailable, "not_ready"
				result.Status, result.Detail = "fail", "check failed"
				var failure *Failure
				if errors.As(err, &failure) {
					result.Detail = failure.Detail
				}
			}
			body.Checks = append(body.Checks, result)
		}
		write(w, code, body)
	})
	return mux
}

func write(w http.ResponseWriter, code int, body response) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	// The client has gone away if this fails; there is nobody to tell.
	_ = json.NewEncoder(w).Encode(body)
}
