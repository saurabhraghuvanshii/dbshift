//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/api"
	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/pgtools"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// provider is a fake identity provider whose tokens tests can corrupt.
type provider struct {
	*httptest.Server
	key     *ecdsa.PrivateKey
	subject string
	// tamper changes the claims, and forge signs with an unpublished key.
	tamper func(map[string]any)
	forge  bool

	challenge, nonce string
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{key: newKey(t)}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, body any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"ES256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: p.key.Public(), KeyID: "k", Algorithm: "ES256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" {
			http.Error(w, "PKCE required", http.StatusBadRequest)
			return
		}
		p.challenge, p.nonce = q.Get("code_challenge"), q.Get("nonce")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=good&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "good" || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		claims := map[string]any{
			"iss": p.URL, "aud": "dbshift", "sub": p.subject, "nonce": p.nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "email": p.subject + "@test.invalid",
		}
		if p.tamper != nil {
			p.tamper(claims)
		}
		key := p.key
		if p.forge {
			key = newKey(t)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key, KeyID: "k"}}, nil)
		if err != nil {
			t.Error(err)
			return
		}
		payload, _ := json.Marshal(claims)
		signed, err := signer.Sign(payload)
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := signed.CompactSerialize()
		reply(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": raw})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type stack struct {
	t        *testing.T
	url      string
	provider *provider
	pool     *pgxpool.Pool
	log      *lockedBuffer
}

// newStack serves the API over a new metadata database.
func newStack(t *testing.T) *stack { return newStackWith(t, func(*api.Config) {}) }

func newStackWith(t *testing.T, change func(*api.Config)) *stack {
	t.Helper()
	databaseURL := newDatabase(t)
	runCommand(t, "control-plane", databaseURL, "migrate")
	pool, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	box, err := secret.NewBox(os.Getenv("DBSHIFT_SECRET_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := destination.Parse(os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS"))
	if err != nil {
		t.Fatal(err)
	}

	s := &stack{t: t, provider: newProvider(t), pool: pool, log: &lockedBuffer{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("control plane log:\n%s", s.log)
		}
	})
	server := httptest.NewUnstartedServer(nil)
	s.url = "http://" + server.Listener.Addr().String()
	publicURL, _ := url.Parse(s.url)
	cfg := api.Config{
		Log: slog.New(slog.NewJSONHandler(s.log, nil)), Store: metadata.NewStore(pool, box), Policy: policy, PublicURL: publicURL, Agents: agents(policy), Tools: pgtools.Tools{Policy: policy},
		OIDC: api.OIDCConfig{Issuer: s.provider.URL, ClientID: "dbshift", ClientSecret: "oidc-client-secret", FirstAdminSubject: "first"},
	}
	change(&cfg)
	server.Config.Handler, err = api.Handler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(server.Close)
	return s
}

// client is one browser or script.
type client struct {
	*stack
	http  *http.Client
	token string
}

func (s *stack) browser() *client {
	jar, _ := cookiejar.New(nil)
	return &client{stack: s, http: &http.Client{Jar: jar}}
}

func (s *stack) script(token string) *client {
	return &client{stack: s, http: &http.Client{}, token: token}
}

// signIn follows the whole redirect chain and returns the final address.
func (c *client) signIn(subject string) string {
	c.t.Helper()
	c.provider.subject = subject
	resp, err := c.http.Get(c.url + "/auth/login")
	if err != nil {
		c.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.Request.URL.String()
}

func (c *client) do(method, path string, body any, headers ...string) (int, map[string]any) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.url+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded
}

func (c *client) expect(status int, code, method, path string, body any, headers ...string) map[string]any {
	c.t.Helper()
	got, decoded := c.do(method, path, body, headers...)
	gotCode := ""
	if e, ok := decoded["error"].(map[string]any); ok {
		gotCode, _ = e["code"].(string)
	}
	if got != status || gotCode != code {
		c.t.Fatalf("%s %s = %d %q, want %d %q", method, path, got, gotCode, status, code)
	}
	return decoded
}

// withRole signs in a new user and has the admin give them a role.
func (s *stack) withRole(admin *client, subject string, role auth.Role) *client {
	s.t.Helper()
	c := s.browser()
	c.signIn(subject)
	id := c.expect(200, "", "GET", "/v1/me", nil)["id"].(string)
	admin.expect(204, "", "PUT", "/v1/users/"+id+"/role", map[string]any{"role": role, "reason": "test"})
	return c
}

func (s *stack) admin() *client {
	s.t.Helper()
	c := s.browser()
	c.signIn("first")
	if role := c.expect(200, "", "GET", "/v1/me", nil)["role"]; role != "admin" {
		s.t.Fatalf("first admin has role %q", role)
	}
	return c
}

func (s *stack) count(sql string, args ...any) (n int) {
	s.t.Helper()
	if err := s.pool.QueryRow(s.t.Context(), sql, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func labCA(t *testing.T) string {
	t.Helper()
	pem, err := os.ReadFile(filepath.Join(os.Getenv("DBSHIFT_LAB_TLS_DIR"), "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(pem)
}

// connection returns a valid request for a lab server, with changes applied.
func connection(t *testing.T, name, addressVar string, changes map[string]any) map[string]any {
	t.Helper()
	host, portText, err := net.SplitHostPort(os.Getenv(addressVar))
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	body := map[string]any{
		"name": name, "purpose": "source", "host": host, "port": port, "database": "postgres", "username": "dbshift",
		"password": os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD"), "tls_mode": "verify-full", "ca_cert": labCA(t),
	}
	for key, value := range changes {
		body[key] = value
	}
	return body
}

func TestSignInRejectsBadTokens(t *testing.T) {
	s := newStack(t)
	for name, tamper := range map[string]func(map[string]any){
		"wrong nonce":    func(c map[string]any) { c["nonce"] = "other" },
		"wrong audience": func(c map[string]any) { c["aud"] = "other-app" },
		"wrong issuer":   func(c map[string]any) { c["iss"] = "https://evil.invalid" },
		"expired":        func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
		"no subject":     func(c map[string]any) { delete(c, "sub") },
	} {
		s.provider.tamper = tamper
		c := s.browser()
		if end := c.signIn("first"); !strings.HasSuffix(end, "/sign-in?error=refused") {
			t.Errorf("%s: ended at %s", name, end)
		}
		c.expect(401, "unauthenticated", "GET", "/v1/me", nil)
	}
	s.provider.tamper, s.provider.forge = nil, true
	c := s.browser()
	if end := c.signIn("first"); !strings.HasSuffix(end, "error=refused") {
		t.Errorf("forged signature: ended at %s", end)
	}
	if n := s.count("SELECT count(*) FROM dbshift.sessions"); n != 0 {
		t.Errorf("%d sessions exist", n)
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action = 'auth.sign_in' AND outcome = 'denied'"); n != 6 {
		t.Errorf("%d rejections audited, want 6", n)
	}
}

func TestCallbackIsTiedToTheBrowserThatStarted(t *testing.T) {
	s := newStack(t)
	victim := s.browser()
	for _, query := range []string{"code=good&state=guess", "code=good&state=", ""} {
		resp, err := victim.http.Get(s.url + "/auth/callback?" + query)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if !strings.HasSuffix(resp.Request.URL.String(), "error=expired") {
			t.Errorf("%q ended at %s", query, resp.Request.URL)
		}
	}
}

func TestSessionsEnd(t *testing.T) {
	s := newStack(t)
	c := s.admin()
	c.expect(204, "", "POST", "/auth/logout", nil)
	c.expect(401, "unauthenticated", "GET", "/v1/me", nil)

	c.signIn("first")
	exec1Pool(t, s.pool, "UPDATE dbshift.sessions SET expires_at = now() - interval '1 second'")
	c.expect(401, "unauthenticated", "GET", "/v1/me", nil)
}

func exec1Pool(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func TestRolesAreEnforced(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	const none = "00000000-0000-4000-8000-000000000000"
	newcomer := s.browser()
	newcomer.signIn("newcomer")
	clients := map[string]*client{
		"anonymous": s.browser(), "bad token": s.script(auth.TokenPrefix + "nope"), "newcomer": newcomer,
		"viewer": s.withRole(admin, "v", auth.Viewer), "operator": s.withRole(admin, "o", auth.Operator),
		"approver": s.withRole(admin, "a", auth.Approver), "admin": admin,
	}
	routes := []struct{ method, path, allowed string }{
		{"GET", "/v1/connections", "viewer operator approver admin"},
		{"GET", "/v1/adapters", "viewer operator approver admin"},
		{"GET", "/v1/connections/" + none, "viewer operator approver admin"},
		{"POST", "/v1/connections", "operator admin"},
		{"PUT", "/v1/connections/" + none, "operator admin"},
		{"DELETE", "/v1/connections/" + none, "operator admin"},
		{"POST", "/v1/connections/" + none + "/discover", "operator admin"},
		{"GET", "/v1/migrations", "viewer operator approver admin"},
		{"GET", "/v1/migrations/" + none, "viewer operator approver admin"},
		{"POST", "/v1/migrations", "operator admin"},
		{"DELETE", "/v1/migrations/" + none, "operator admin"},
		{"POST", "/v1/migrations/" + none + "/preflight", "operator admin"},
		{"GET", "/v1/migrations/" + none + "/events", "viewer operator approver admin"},
		{"GET", "/v1/migrations/" + none + "/replication", "viewer operator approver admin"},
		{"POST", "/v1/migrations/" + none + "/start", "operator admin"},
		{"POST", "/v1/migrations/" + none + "/abort", "operator admin"},
		{"POST", "/v1/migrations/" + none + "/resume", "operator admin"},
		{"POST", "/v1/migrations/" + none + "/approve", "approver admin"},
		{"GET", "/v1/endpoints", "viewer operator approver admin"},
		{"GET", "/v1/endpoints/" + none, "viewer operator approver admin"},
		{"POST", "/v1/endpoints", "operator admin"},
		{"PUT", "/v1/endpoints/" + none + "/state", "operator admin"},
		{"PUT", "/v1/endpoints/" + none + "/settings", "operator admin"},
		{"DELETE", "/v1/endpoints/" + none, "operator admin"},
		{"GET", "/v1/audit", "approver admin"},
		{"GET", "/v1/audit/export", "approver admin"},
		{"GET", "/v1/users", "admin"},
		{"PUT", "/v1/users/" + none + "/role", "admin"},
		{"GET", "/v1/tokens", "admin"},
		{"POST", "/v1/tokens", "admin"},
		{"DELETE", "/v1/tokens/" + none, "admin"},
	}
	for name, c := range clients {
		for _, route := range routes {
			status, _ := c.do(route.method, route.path, nil)
			switch allowed := strings.Contains(" "+route.allowed+" ", " "+name+" "); {
			case name == "anonymous" || name == "bad token":
				if status != 401 {
					t.Errorf("%s %s %s = %d, want 401", name, route.method, route.path, status)
				}
			case allowed == (status == 403) || status == 401 || status >= 500:
				t.Errorf("%s %s %s = %d, allowed %v", name, route.method, route.path, status, allowed)
			}
		}
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE outcome = 'denied' AND actor_label = 'v@test.invalid'"); n != 22 {
		t.Errorf("viewer: %d refusals audited, want 22", n)
	}
}

func TestRoleChangesApplyAtOnceAndKeepAnAdmin(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	me := admin.expect(200, "", "GET", "/v1/me", nil)["id"].(string)
	admin.expect(409, "last_admin", "PUT", "/v1/users/"+me+"/role", map[string]any{"role": "viewer", "reason": "x"})
	admin.expect(400, "invalid", "PUT", "/v1/users/"+me+"/role", map[string]any{"role": "root", "reason": "x"})
	admin.expect(400, "invalid", "PUT", "/v1/users/"+me+"/role", map[string]any{"role": "admin", "reason": " "})

	second := s.withRole(admin, "second", auth.Admin)
	second.expect(204, "", "PUT", "/v1/users/"+me+"/role", map[string]any{"role": "", "reason": "left the team"})
	admin.expect(403, "forbidden", "GET", "/v1/users", nil)

	// The configured first admin does not regain power while an admin exists.
	again := s.browser()
	again.signIn("first")
	again.expect(403, "forbidden", "GET", "/v1/users", nil)
}

func TestAPITokens(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	for _, body := range []map[string]any{
		{"name": "ci", "role": "admin", "days": 1}, {"name": "ci", "role": "approver", "days": 1},
		{"name": "ci", "role": "viewer", "days": 0}, {"name": "ci", "role": "viewer", "days": 91}, {"name": "", "role": "viewer", "days": 1},
	} {
		admin.expect(400, "invalid", "POST", "/v1/tokens", body)
	}
	token := admin.expect(201, "", "POST", "/v1/tokens", map[string]any{"name": "ci", "role": "viewer", "days": 1})["token"].(string)
	script := s.script(token)
	script.expect(200, "", "GET", "/v1/connections", nil)
	script.expect(403, "forbidden", "POST", "/v1/connections", map[string]any{})

	tokens := admin.expect(200, "", "GET", "/v1/tokens", nil)["tokens"].([]any)
	id := tokens[0].(map[string]any)["id"].(string)
	if n := s.count("SELECT count(*) FROM dbshift.api_tokens WHERE encode(token_hash, 'escape') LIKE '%' || $1 || '%'", token); n != 0 {
		t.Error("token stored in the clear")
	}
	admin.expect(204, "", "DELETE", "/v1/tokens/"+id, nil)
	script.expect(401, "unauthenticated", "GET", "/v1/connections", nil)
	admin.expect(404, "not_found", "DELETE", "/v1/tokens/"+id, nil)

	expired := admin.expect(201, "", "POST", "/v1/tokens", map[string]any{"name": "old", "role": "viewer", "days": 1})["token"].(string)
	exec1Pool(t, s.pool, "UPDATE dbshift.api_tokens SET expires_at = now() - interval '1 second'")
	s.script(expired).expect(401, "unauthenticated", "GET", "/v1/connections", nil)
}

func TestCrossOriginChangesAreRefused(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	body := map[string]any{"name": "ci", "role": "viewer", "days": 1}
	admin.expect(403, "cross_origin", "POST", "/v1/tokens", body, "Sec-Fetch-Site", "cross-site")
	admin.expect(403, "cross_origin", "POST", "/v1/tokens", body, "Origin", "https://evil.invalid")
	admin.expect(403, "cross_origin", "POST", "/auth/logout", nil, "Sec-Fetch-Site", "same-site")
	admin.expect(201, "", "POST", "/v1/tokens", body, "Origin", s.url, "Sec-Fetch-Site", "same-origin")
	admin.expect(415, "content_type", "POST", "/v1/tokens", body, "Content-Type", "text/plain")
}

func TestConnectionLifecycle(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	created := admin.expect(201, "", "POST", "/v1/connections", connection(t, "orders", "DBSHIFT_TEST_SOURCE", nil))
	found := created["discovery"].(map[string]any)
	if found["tls"] != true || found["wal_level"] != "logical" || found["role_superuser"] != false ||
		found["role_replication"] != true || found["version_number"].(float64) < 180000 || len(found["findings"].([]any)) != 0 {
		t.Errorf("unexpected discovery: %v", found)
	}
	path := "/v1/connections/" + created["id"].(string)

	admin.expect(409, "name_taken", "POST", "/v1/connections", connection(t, "orders", "DBSHIFT_TEST_TARGET", nil))
	admin.expect(200, "", "POST", path+"/discover", nil)
	updated := admin.expect(200, "", "PUT", path, connection(t, "orders-new", "DBSHIFT_TEST_TARGET", map[string]any{"purpose": "target"}))
	if updated["name"] != "orders-new" || updated["discovery"].(map[string]any)["system_identifier"] == found["system_identifier"] {
		t.Errorf("update did not rediscover: %v", updated)
	}
	// The stored password is required again on every update.
	admin.expect(400, "invalid", "PUT", path, connection(t, "x", "DBSHIFT_TEST_TARGET", map[string]any{"password": ""}))
	if n := s.count("SELECT count(*) FROM dbshift.secrets"); n != 1 {
		t.Errorf("%d secrets stored, want 1", n)
	}

	admin.expect(400, "invalid", "DELETE", path, map[string]any{"reason": ""})
	admin.expect(204, "", "DELETE", path, map[string]any{"reason": "retired"})
	admin.expect(404, "not_found", "GET", path, nil)
	if n := s.count("SELECT count(*) FROM dbshift.secrets"); n != 0 {
		t.Errorf("%d secrets left after delete", n)
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action LIKE 'connection.%' AND outcome = 'success'"); n != 4 {
		t.Errorf("%d changes audited, want 4", n)
	}
}

func TestUnsafeConnectionsAreRefused(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	owner := s.pool.Config().ConnConfig

	for name, test := range map[string]struct {
		code    string
		changes map[string]any
	}{
		"wrong password":       {"invalid_credentials", map[string]any{"password": "wrong-hunter2"}},
		"unknown user":         {"invalid_credentials", map[string]any{"username": "nobody"}},
		"missing database":     {"database_missing", map[string]any{"database": "nope"}},
		"untrusted CA":         {"tls_failed", map[string]any{"ca_cert": ""}},
		"certificate mismatch": {"tls_failed", map[string]any{"host": "localhost"}},
		"cloud metadata":       {"destination_blocked", map[string]any{"host": "169.254.169.254", "port": 80}},
		"unlisted port":        {"destination_blocked", map[string]any{"port": 22}},
		"unlisted address":     {"destination_blocked", map[string]any{"host": "127.0.0.2"}},
		"own database": {"own_database", map[string]any{
			"port": owner.Port, "username": owner.User, "password": owner.Password, "database": owner.Database, "tls_mode": "disable", "ca_cert": "",
		}},
	} {
		// Discovery is rate-limited per person, so spread the attempts out.
		c := s.withRole(admin, "op "+name, auth.Operator)
		t.Run(name, func(t *testing.T) {
			status, body := c.do("POST", "/v1/connections", connection(t, name, "DBSHIFT_TEST_SOURCE", test.changes))
			problem, _ := body["error"].(map[string]any)
			if status != 422 || problem["code"] != test.code {
				t.Errorf("got %d %v, want 422 %s", status, problem, test.code)
			}
		})
	}
	for name, changes := range map[string]map[string]any{
		"unix socket":         {"host": "/var/run/postgresql"},
		"several hosts":       {"host": "127.0.0.1,10.0.0.1"},
		"unverified TLS":      {"tls_mode": "require"},
		"certificate garbage": {"ca_cert": "not pem"},
		"control character":   {"username": "a\x00b"},
	} {
		t.Run(name, func(t *testing.T) {
			admin.expect(400, "invalid", "POST", "/v1/connections", connection(t, name, "DBSHIFT_TEST_SOURCE", changes))
		})
	}
	if n := s.count("SELECT (SELECT count(*) FROM dbshift.connections) + (SELECT count(*) FROM dbshift.secrets)"); n != 0 {
		t.Errorf("%d rows stored for refused connections", n)
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action = 'connection.create' AND outcome IN ('failed', 'denied')"); n != 9 {
		t.Errorf("%d refusals audited, want 9", n)
	}
}

func TestDiscoveryIsRateLimited(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	for range 15 {
		if status, _ := admin.do("POST", "/v1/connections", connection(t, "x", "DBSHIFT_TEST_SOURCE", map[string]any{"port": 22})); status == 429 {
			return
		}
	}
	t.Fatal("never limited")
}

func TestSecretsNeverLeak(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	password := os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")
	id := admin.expect(201, "", "POST", "/v1/connections", connection(t, "orders", "DBSHIFT_TEST_SOURCE", nil))["id"].(string)
	admin.do("POST", "/v1/connections", connection(t, "bad", "DBSHIFT_TEST_SOURCE", map[string]any{"password": "wrong-hunter2"}))
	admin.do("POST", "/v1/connections", map[string]any{"password": password, "unknown_field": password})
	token := admin.expect(201, "", "POST", "/v1/tokens", map[string]any{"name": "ci", "role": "viewer", "days": 1})["token"].(string)
	base, _ := url.Parse(s.url)
	session := admin.http.Jar.Cookies(base)[0].Value

	var output strings.Builder
	for _, path := range []string{"/v1/connections", "/v1/connections/" + id, "/v1/audit", "/v1/audit/export", "/v1/tokens", "/v1/users", "/v1/me"} {
		resp, err := admin.http.Get(s.url + path)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
		output.Write(raw)
	}
	if !strings.Contains(output.String(), "\n{\"complete\":true}\n") {
		t.Error("audit export has no completion marker")
	}
	var stored string
	err := s.pool.QueryRow(t.Context(), `
		SELECT string_agg(t::text, ' ') FROM (
			SELECT to_jsonb(x)::text || encode(x.sealed, 'escape') AS t FROM dbshift.secrets x
			UNION ALL SELECT to_jsonb(x)::text FROM dbshift.connections x
			UNION ALL SELECT to_jsonb(x)::text FROM dbshift.audit_log x
			UNION ALL SELECT to_jsonb(x)::text FROM dbshift.sessions x
			UNION ALL SELECT to_jsonb(x)::text FROM dbshift.api_tokens x) all_rows`).Scan(&stored)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"password": password, "wrong password": "wrong-hunter2", "token": token, "session": session, "client secret": "oidc-client-secret",
	} {
		for place, text := range map[string]string{"responses": output.String(), "log": s.log.String(), "database": stored} {
			if strings.Contains(text, value) {
				t.Errorf("%s found in %s", name, place)
			}
		}
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	s := newStack(t)
	s.admin()
	for _, sql := range []string{"UPDATE dbshift.audit_log SET reason = 'x'", "DELETE FROM dbshift.audit_log", "TRUNCATE dbshift.audit_log"} {
		if _, err := s.pool.Exec(context.Background(), sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", sql, err)
		}
	}
}
