package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

const (
	signInTime      = 10 * time.Minute
	sessionLifetime = 8 * time.Hour
)

// OIDCConfig describes the identity provider.
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret secret.Value
	// FirstAdminSubject becomes admin on sign-in while there is no admin.
	FirstAdminSubject string
}

// oidcClient contacts the provider on first use, so the control plane can
// start while the provider is down.
type oidcClient struct {
	cfg         OIDCConfig
	redirectURL string
	http        *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
}

func newOIDCClient(cfg OIDCConfig, publicURL *url.URL) *oidcClient {
	return &oidcClient{
		cfg:         cfg,
		redirectURL: publicURL.JoinPath("/auth/callback").String(),
		http:        &http.Client{Timeout: 5 * time.Second},
	}
}

func (c *oidcClient) connect(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.provider == nil {
		// The provider keeps this context to refresh keys, so it must outlive the request.
		provider, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), c.http), c.cfg.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("contact identity provider: %w", err)
		}
		c.provider = provider
	}
	return c.provider, &oauth2.Config{
		ClientID:     c.cfg.ClientID,
		ClientSecret: c.cfg.ClientSecret.Reveal(),
		Endpoint:     c.provider.Endpoint(),
		RedirectURL:  c.redirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}, nil
}

// attempt ties a callback to the browser that started signing in. It lives in
// a short-lived HttpOnly cookie.
type attempt struct{ state, nonce, verifier string }

func (a attempt) String() string { return a.state + "." + a.nonce + "." + a.verifier }

func parseAttempt(text string) (attempt, bool) {
	parts := strings.Split(text, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return attempt{}, false
	}
	return attempt{parts[0], parts[1], parts[2]}, true
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// exchange completes a sign-in and returns the verified identity.
func (c *oidcClient) exchange(ctx context.Context, a attempt, code string) (metadata.Identity, error) {
	provider, config, err := c.connect(ctx)
	if err != nil {
		return metadata.Identity{}, err
	}
	token, err := config.Exchange(oidc.ClientContext(ctx, c.http), code, oauth2.VerifierOption(a.verifier))
	if err != nil {
		// The library's error holds the provider's raw response, so drop it.
		return metadata.Identity{}, errors.New("identity provider refused the sign-in code")
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return metadata.Identity{}, errors.New("identity provider sent no ID token")
	}
	idToken, err := provider.Verifier(&oidc.Config{ClientID: c.cfg.ClientID}).Verify(ctx, raw)
	if err != nil {
		return metadata.Identity{}, fmt.Errorf("verify ID token: %w", err)
	}
	if !same(idToken.Nonce, a.nonce) {
		return metadata.Identity{}, errors.New("ID token nonce does not match")
	}
	if idToken.Subject == "" {
		return metadata.Identity{}, errors.New("ID token has no subject")
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return metadata.Identity{}, errors.New("ID token claims are not valid")
	}
	return metadata.Identity{
		Issuer: idToken.Issuer, Subject: idToken.Subject,
		Email: label(claims.Email), Name: label(claims.Name),
	}, nil
}

// label makes provider-supplied text safe to store and short enough to show.
func label(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, text)
	if runes := []rune(text); len(runes) > 200 {
		return string(runes[:200])
	}
	return text
}

func (s *Server) secureCookies() bool { return s.publicURL.Scheme == "https" }

func (s *Server) cookieName(name string) string {
	if s.secureCookies() {
		return "__Host-dbshift_" + name
	}
	return "dbshift_" + name
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	cookie := &http.Cookie{
		Name: s.cookieName(name), Value: value, Path: "/", MaxAge: int(lifetime.Seconds()),
		HttpOnly: true, Secure: s.secureCookies(), SameSite: http.SameSiteLaxMode,
	}
	if value == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.signIns.Allow() {
		s.signInFailed(w, r, "busy")
		return
	}
	_, config, err := s.oidc.connect(r.Context())
	if err != nil {
		s.log.Error("sign-in unavailable", "error", err)
		s.signInFailed(w, r, "provider_unavailable")
		return
	}
	a := attempt{auth.NewSecret(), auth.NewSecret(), oauth2.GenerateVerifier()}
	s.setCookie(w, "sign_in", a.String(), signInTime)
	http.Redirect(w, r, config.AuthCodeURL(a.state, oidc.Nonce(a.nonce), oauth2.S256ChallengeOption(a.verifier)), http.StatusSeeOther)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if !s.signIns.Allow() {
		s.signInFailed(w, r, "busy")
		return
	}
	query := r.URL.Query()
	cookie, err := r.Cookie(s.cookieName("sign_in"))
	s.setCookie(w, "sign_in", "", 0) // one use only
	var a attempt
	ok := err == nil
	if ok {
		a, ok = parseAttempt(cookie.Value)
	}
	if !ok || !same(query.Get("state"), a.state) {
		s.signInRejected(w, r, "expired", "state does not match this browser")
		return
	}
	if query.Get("code") == "" {
		s.signInRejected(w, r, "refused", "identity provider returned no code")
		return
	}
	who, err := s.oidc.exchange(r.Context(), a, query.Get("code"))
	if err != nil {
		s.signInRejected(w, r, "refused", err.Error())
		return
	}
	session := auth.NewSecret()
	firstAdmin := s.oidc.cfg.FirstAdminSubject != "" && who.Subject == s.oidc.cfg.FirstAdminSubject
	if err := s.store.SignIn(r.Context(), who, firstAdmin, session, time.Now().Add(sessionLifetime)); err != nil {
		s.log.Error("cannot store session", "error", err)
		s.signInFailed(w, r, "unavailable")
		return
	}
	s.setCookie(w, "session", session, sessionLifetime)
	http.Redirect(w, r, s.publicURL.JoinPath("/").String(), http.StatusSeeOther)
}

func (s *Server) signInRejected(w http.ResponseWriter, r *http.Request, code, reason string) {
	s.log.Warn("sign-in rejected", "reason", reason)
	s.audit(r.Context(), metadata.Entry{
		Actor: auth.Principal{Kind: auth.KindAnonymous}, Action: "auth.sign_in",
		Outcome: metadata.Denied, Detail: map[string]any{"code": code},
	})
	s.signInFailed(w, r, code)
}

func (s *Server) signInFailed(w http.ResponseWriter, r *http.Request, code string) {
	to := s.publicURL.JoinPath("/sign-in")
	to.RawQuery = url.Values{"error": {code}}.Encode()
	http.Redirect(w, r, to.String(), http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(s.cookieName("session"))
	if err == nil {
		who, err := s.store.SessionPrincipal(r.Context(), cookie.Value)
		if err == nil {
			err = s.store.SignOut(r.Context(), who, cookie.Value)
		}
		if err != nil && !errors.Is(err, metadata.ErrNotFound) {
			s.internalError(w, "sign out", err)
			return
		}
	}
	s.setCookie(w, "session", "", 0)
	w.WriteHeader(http.StatusNoContent)
}

// me works for users without a role, so the console can tell them so.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	who, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	body := map[string]any{"kind": who.Kind, "id": who.ID, "label": who.Label, "role": who.Role, "permissions": append([]auth.Permission{}, who.Role.Permissions()...)}
	if who.Kind == auth.KindUser {
		subject, err := s.store.UserSubject(r.Context(), who.ID)
		if err != nil {
			s.storeError(w, "read user", err)
			return
		}
		body["subject"] = subject
	}
	writeJSON(w, http.StatusOK, body)
}
