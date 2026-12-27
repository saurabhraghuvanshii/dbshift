package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MinTokenLength keeps weak tokens out.
const MinTokenLength = 32

// Handler serves the commands of the control plane to whoever has the token.
func (g *Gateway) Handler(token string) http.Handler {
	want := sha256.Sum256([]byte(token))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, g.Status())
	})
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, g.Sessions())
	})
	mux.HandleFunc("PUT /v1/routes", func(w http.ResponseWriter, r *http.Request) {
		var route Route
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&route); err != nil {
			write(w, http.StatusBadRequest, &Error{Code: Refused, Message: "The request is not valid. The gateway and DBShift may be different versions."})
			return
		}
		// A command counts even if its sender is gone, so do not stop halfway.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		err := g.Apply(ctx, route)
		var known *Error
		switch {
		case err == nil:
			write(w, http.StatusOK, g.Status())
		case errors.As(err, &known):
			g.Log.Warn("route refused", "endpoint", route.ID, "epoch", route.Epoch, "error", err)
			write(w, http.StatusConflict, known)
		default:
			g.Log.Error("cannot apply route", "endpoint", route.ID, "epoch", route.Epoch, "error", err)
			write(w, http.StatusInternalServerError, &Error{Message: "The gateway could not apply this route. Its log has the details."})
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		have := sha256.Sum256([]byte(given))
		if !ok || subtle.ConstantTimeCompare(have[:], want[:]) != 1 {
			write(w, http.StatusUnauthorized, &Error{Message: "The gateway does not accept this token."})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func write(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// Client talks to a gateway on behalf of the control plane.
type Client struct {
	URL   *url.URL
	Token string
}

// Status asks the gateway what it is doing.
func (c *Client) Status(ctx context.Context) (status Status, err error) {
	err = c.call(ctx, http.MethodGet, "/v1/status", nil, &status)
	return status, err
}

// Sessions asks the gateway who uses it.
func (c *Client) Sessions(ctx context.Context) (sessions Sessions, err error) {
	err = c.call(ctx, http.MethodGet, "/v1/sessions", nil, &sessions)
	return sessions, err
}

// Apply sends a route. An answer without an error is the acknowledgement that
// the route is in force and nothing uses an earlier one.
func (c *Client) Apply(ctx context.Context, route Route) (status Status, err error) {
	err = c.call(ctx, http.MethodPut, "/v1/routes", route, &status)
	return status, err
}

func (c *Client) call(ctx context.Context, method, path string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.URL.JoinPath(path).String(), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	// The token must not follow a redirect.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return &Error{Message: "The gateway cannot be reached.", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		answer := &Error{}
		if decoder.Decode(answer) != nil || answer.Message == "" {
			answer.Message = "The gateway returned an error. Its log has the details."
		}
		return answer
	}
	if err := decoder.Decode(into); err != nil {
		return &Error{Message: "The gateway's answer could not be read.", Err: err}
	}
	return nil
}
