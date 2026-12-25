package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Handler serves the agent's commands. It does not authenticate: Serve does.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		status, err := a.Status(r.Context())
		a.answer(w, status, err)
	})
	mux.HandleFunc("POST /v1/copy", func(w http.ResponseWriter, r *http.Request) {
		var body CopyRequest
		if decode(w, r, &body) {
			status, err := a.Copy(r.Context(), body)
			a.answer(w, status, err)
		}
	})
	mux.HandleFunc("POST /v1/discard", func(w http.ResponseWriter, r *http.Request) {
		var body DiscardRequest
		if decode(w, r, &body) {
			status, err := a.Discard(r.Context(), body)
			a.answer(w, status, err)
		}
	})
	return mux
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		// The parser's message may quote the input, which holds a password.
		write(w, http.StatusBadRequest, &Error{Message: "The request is not valid. The agent and DBShift may be different versions."})
		return false
	}
	return true
}

func (a *Agent) answer(w http.ResponseWriter, status Status, err error) {
	var known *Error
	switch {
	case err == nil:
		write(w, http.StatusOK, status)
	case errors.As(err, &known) && known.Refused:
		write(w, http.StatusConflict, known)
	default:
		a.log.Error("command failed", "error", err)
		write(w, http.StatusInternalServerError, &Error{Message: "The agent could not do this. Its log has the details."})
	}
}

func write(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// ServerTLS accepts only clients whose certificate was issued by the agents'
// own CA for client use. An agent's certificate must not have that use, so
// that one agent cannot command another.
func ServerTLS(files Files) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			ca, pair, err := files.load()
			if err != nil {
				return nil, err
			}
			return &tls.Config{
				MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair},
				ClientCAs: ca, ClientAuth: tls.RequireAndVerifyClientCert,
			}, nil
		},
	}
}

// Serve answers on addr until ctx ends.
func (a *Agent) Serve(ctx context.Context, addr string, files Files) error {
	if _, _, err := files.load(); err != nil {
		return err
	}
	listener, err := tls.Listen("tcp", addr, ServerTLS(files))
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: a.Handler(), ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 16 << 10, ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelWarn),
	}
	a.log.Info("listening", "addr", listener.Addr().String())
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return server.Shutdown(stop)
}
