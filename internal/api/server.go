// Package api serves the control plane's HTTP API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/monitor"
	"github.com/saurabhraghuvanshii/dbshift/internal/pgtools"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/routing"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
)

const maxBody = 256 << 10

// Server handles API requests.
type Server struct {
	log       *slog.Logger
	store     *metadata.Store
	policy    destination.Policy
	scanner   scan.Scanner
	stopping  <-chan struct{}
	oidc      *oidcClient
	publicURL *url.URL

	signIns     *rate.Limiter
	requests    *limiters
	discoveries *limiters
	streams     streams
	monitor     *monitor.Monitor
	routes      *routing.Reconciler
	ports       gateway.Ports
}

// Config holds what the API needs.
type Config struct {
	Log    *slog.Logger
	Store  *metadata.Store
	Policy destination.Policy
	Agents *agent.Client
	Tools  pgtools.Tools
	// GatewayHost is the name applications use for the gateway, if any.
	GatewayHost string
	PublicURL   *url.URL
	OIDC        OIDCConfig
	// Routes is nil if no gateway is configured. Ports are those it offers.
	Routes *routing.Reconciler
	Ports  gateway.Ports
	// Stopping closes when the process is about to end. Event streams, which
	// would otherwise never finish, end then.
	Stopping <-chan struct{}
}

// Handler returns the API.
func Handler(cfg Config) (http.Handler, error) {
	s := &Server{
		log: cfg.Log, store: cfg.Store, policy: cfg.Policy, publicURL: cfg.PublicURL,
		scanner: scan.Scanner{Store: cfg.Store, Policy: cfg.Policy, Agents: cfg.Agents, Tools: cfg.Tools, GatewayHost: cfg.GatewayHost}, stopping: cfg.Stopping,
		oidc:        newOIDCClient(cfg.OIDC, cfg.PublicURL),
		signIns:     rate.NewLimiter(5, 30),
		monitor:     monitor.New(),
		routes:      cfg.Routes,
		ports:       cfg.Ports,
		requests:    &limiters{limit: 20, burst: 100},
		discoveries: &limiters{limit: 0.5, burst: 10},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", s.login)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/logout", s.logout)

	mux.HandleFunc("GET /v1/me", s.me)
	mux.Handle("GET /v1/adapters", s.allow(auth.ReadConnections, s.adapters))
	mux.Handle("GET /v1/connections", s.allow(auth.ReadConnections, s.listConnections))
	mux.Handle("POST /v1/connections", s.allow(auth.WriteConnections, s.createConnection))
	mux.Handle("GET /v1/connections/{id}", s.allow(auth.ReadConnections, s.getConnection))
	mux.Handle("PUT /v1/connections/{id}", s.allow(auth.WriteConnections, s.replaceConnection))
	mux.Handle("DELETE /v1/connections/{id}", s.allow(auth.WriteConnections, s.deleteConnection))
	mux.Handle("POST /v1/connections/{id}/discover", s.allow(auth.WriteConnections, s.rediscover))
	mux.Handle("PUT /v1/connections/{id}/limits", s.allow(auth.WriteConnections, s.setLimits))
	mux.Handle("GET /v1/servers", s.allow(auth.ReadConnections, s.listServers))
	mux.Handle("GET /v1/servers/{id}", s.allow(auth.ReadConnections, s.getServer))
	mux.Handle("GET /v1/alerts", s.allow(auth.ReadConnections, s.listAlerts))
	mux.Handle("GET /v1/migrations", s.allow(auth.ReadMigrations, s.listMigrations))
	mux.Handle("POST /v1/migrations", s.allow(auth.WriteMigrations, s.createMigration))
	mux.Handle("GET /v1/migrations/{id}", s.allow(auth.ReadMigrations, s.getMigration))
	mux.Handle("DELETE /v1/migrations/{id}", s.allow(auth.WriteMigrations, s.deleteMigration))
	mux.Handle("POST /v1/migrations/{id}/preflight", s.allow(auth.WriteMigrations, s.runPreflight))
	mux.Handle("GET /v1/migrations/{id}/replication", s.allow(auth.ReadMigrations, s.replication))
	mux.Handle("GET /v1/migrations/{id}/events", s.allow(auth.ReadMigrations, s.streamEvents))
	mux.Handle("POST /v1/migrations/{id}/start", s.allow(auth.WriteMigrations, s.command(s.startRun)))
	mux.Handle("POST /v1/migrations/{id}/approve", s.allow(auth.ApproveMigrations, s.command(s.approveRun)))
	mux.Handle("POST /v1/migrations/{id}/abort", s.allow(auth.WriteMigrations, s.command(s.abortRun)))
	mux.Handle("POST /v1/migrations/{id}/resume", s.allow(auth.WriteMigrations, s.command(s.resumeRun)))
	mux.Handle("GET /v1/endpoints", s.allow(auth.ReadGateway, s.listEndpoints))
	mux.Handle("POST /v1/endpoints", s.allow(auth.WriteGateway, s.createEndpoint))
	mux.Handle("GET /v1/endpoints/{id}", s.allow(auth.ReadGateway, s.getEndpoint))
	mux.Handle("PUT /v1/endpoints/{id}/state", s.allow(auth.WriteGateway, s.setEndpointState))
	mux.Handle("PUT /v1/endpoints/{id}/settings", s.allow(auth.WriteGateway, s.setEndpointSettings))
	mux.Handle("DELETE /v1/endpoints/{id}", s.allow(auth.WriteGateway, s.deleteEndpoint))
	mux.Handle("GET /v1/dependencies", s.allow(auth.ReadConnections, s.listDependencies))
	mux.Handle("POST /v1/dependencies", s.allow(auth.WriteConnections, s.declareDependency))
	mux.Handle("DELETE /v1/dependencies/{id}", s.allow(auth.WriteConnections, s.withdrawDependency))
	mux.Handle("GET /v1/audit", s.allow(auth.ReadAudit, s.listAudit))
	mux.Handle("GET /v1/audit/export", s.allow(auth.ReadAudit, s.exportAudit))
	mux.Handle("GET /v1/users", s.allow(auth.ManageAccess, s.listUsers))
	mux.Handle("PUT /v1/users/{id}/role", s.allow(auth.ManageAccess, s.setRole))
	mux.Handle("GET /v1/tokens", s.allow(auth.ManageAccess, s.listTokens))
	mux.Handle("POST /v1/tokens", s.allow(auth.ManageAccess, s.createToken))
	mux.Handle("DELETE /v1/tokens/{id}", s.allow(auth.ManageAccess, s.revokeToken))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { notFound(w) })

	// Refuses changes sent by other websites using a signed-in browser.
	csrf := http.NewCrossOriginProtection()
	if err := csrf.AddTrustedOrigin(cfg.PublicURL.Scheme + "://" + cfg.PublicURL.Host); err != nil {
		return nil, err
	}
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, "cross_origin", "Requests from other websites are not allowed.")
	}))
	return s.logged(csrf.Handler(mux)), nil
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logged records requests without query strings, which can hold sign-in codes.
func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		recorder := &statusRecorder{w, http.StatusOK}
		next.ServeHTTP(recorder, r)
		s.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", recorder.status,
			"duration_ms", time.Since(start).Milliseconds())
	})
}

type handler func(http.ResponseWriter, *http.Request, auth.Principal)

// allow runs next only for a principal that holds the permission.
func (s *Server) allow(permission auth.Permission, next handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if !who.Can(permission) {
			s.audit(r.Context(), metadata.Entry{
				Actor: who, Action: string(permission), Target: r.Method + " " + r.URL.Path,
				Outcome: metadata.Denied, Detail: map[string]any{"role": who.Role},
			})
			writeError(w, http.StatusForbidden, "forbidden", "Your role does not allow this.")
			return
		}
		next(w, r, who)
	})
}

// authenticate writes the error response itself when it returns false.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	who, err := s.principal(r)
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Sign in or send a valid API token.")
		return who, false
	case err != nil:
		s.internalError(w, "authenticate", err)
		return who, false
	case !s.requests.allow(who):
		tooManyRequests(w)
		return who, false
	}
	return who, true
}

func (s *Server) principal(r *http.Request) (auth.Principal, error) {
	// A request that names a token must not fall back to the browser session.
	if header := r.Header.Get("Authorization"); header != "" {
		token, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || !strings.HasPrefix(token, auth.TokenPrefix) {
			return auth.Principal{}, metadata.ErrNotFound
		}
		return s.store.TokenPrincipal(r.Context(), token)
	}
	cookie, err := r.Cookie(s.cookieName("session"))
	if err != nil {
		return auth.Principal{}, metadata.ErrNotFound
	}
	return s.store.SessionPrincipal(r.Context(), cookie.Value)
}

func (s *Server) audit(ctx context.Context, e metadata.Entry) {
	if err := s.store.Audit(context.WithoutCancel(ctx), e); err != nil {
		s.log.Error("cannot write audit entry", "action", e.Action, "outcome", e.Outcome, "error", err)
	}
}

// limiters rate-limits each principal separately. Only authenticated callers
// get an entry, so the map stays as small as the list of users and tokens.
type limiters struct {
	limit rate.Limit
	burst int
	mu    sync.Mutex
	byID  map[string]*rate.Limiter
}

func (l *limiters) allow(who auth.Principal) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID == nil {
		l.byID = map[string]*rate.Limiter{}
	}
	key := who.Kind + ":" + who.ID
	if l.byID[key] == nil {
		l.byID[key] = rate.NewLimiter(l.limit, l.burst)
	}
	return l.byID[key].Allow()
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	var body errorBody
	body.Error.Code, body.Error.Message = code, message
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "Not found.")
}

func tooManyRequests(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many requests. Wait a few seconds and try again.")
}

func (s *Server) internalError(w http.ResponseWriter, doing string, err error) {
	s.log.Error("request failed", "doing", doing, "error", err)
	writeError(w, http.StatusInternalServerError, "internal", "Something went wrong. The control plane log has the details.")
}

// storeError reports an error from the store.
func (s *Server) storeError(w http.ResponseWriter, doing string, err error) {
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		notFound(w)
	case errors.Is(err, metadata.ErrNameTaken):
		writeError(w, http.StatusConflict, "name_taken", "This name is already in use.")
	case errors.Is(err, metadata.ErrInUse):
		writeError(w, http.StatusConflict, "in_use", "A migration plan or a gateway endpoint uses this connection. Delete that first.")
	case errors.Is(err, metadata.ErrWrongPurpose):
		writeError(w, http.StatusConflict, "wrong_purpose", "A plan needs one source connection and one target connection.")
	case errors.Is(err, metadata.ErrRunActive):
		writeError(w, http.StatusConflict, "run_active", "A run is in progress. Wait until it ends, or abort it.")
	case errors.Is(err, metadata.ErrTargetBusy):
		writeError(w, http.StatusConflict, "target_busy", "Another migration is using this target. Wait until it ends, or abort it.")
	case errors.Is(err, metadata.ErrNoRun):
		writeError(w, http.StatusConflict, "no_run", "This plan has no run in progress.")
	case errors.Is(err, metadata.ErrWrongState):
		writeError(w, http.StatusConflict, "wrong_state", "The run is not in a state that allows this. Load it again.")
	case errors.Is(err, metadata.ErrPlanChanged):
		writeError(w, http.StatusConflict, "plan_changed", "This is not what the run is waiting for. Load it again and review it.")
	case errors.Is(err, metadata.ErrKeyReused):
		writeError(w, http.StatusConflict, "key_reused", "This Idempotency-Key was already used for a different request.")
	case errors.Is(err, metadata.ErrStaleEpoch):
		writeError(w, http.StatusConflict, "stale_epoch", "Someone changed this route in the meantime. Load it again and review it.")
	case errors.Is(err, metadata.ErrPortTaken):
		writeError(w, http.StatusConflict, "port_taken", "Another endpoint uses this port.")
	case errors.Is(err, metadata.ErrDatabaseRouted):
		writeError(w, http.StatusConflict, "database_routed", "This database already has an endpoint. Two could lead its writes to different servers.")
	case errors.Is(err, metadata.ErrNotRoutable):
		writeError(w, http.StatusConflict, "not_routable", "An endpoint needs a source connection to a primary server that has this database.")
	case errors.Is(err, metadata.ErrNotStandby):
		writeError(w, http.StatusConflict, "not_standby", "A reader needs a source connection to a standby. On a primary it could write.")
	case errors.Is(err, metadata.ErrNoPool):
		invalid(w, "Enter the password of the pool's role.")
	case errors.Is(err, metadata.ErrEndpointServer):
		writeError(w, http.StatusConflict, "endpoint_server", "A gateway endpoint uses this connection, so it must stay a source and lead to the same server in the same role.")
	case errors.Is(err, metadata.ErrLastAdmin):
		writeError(w, http.StatusConflict, "last_admin", "Make someone else an admin first. There must always be one.")
	default:
		s.internalError(w, doing, err)
	}
}

// decode reads a JSON body. Requiring the JSON content type also means an HTML
// form can never submit one.
func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "content_type", "Send JSON with Content-Type: application/json.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		// The parser's message may quote the input, which may hold a password.
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body is not valid.")
		return false
	}
	return true
}

func invalid(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "invalid", message)
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// pathID returns the {id} in the path, or writes a 404.
func pathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		notFound(w)
		return "", false
	}
	return id, true
}

func (s *Server) adapters(w http.ResponseWriter, _ *http.Request, _ auth.Principal) {
	writeJSON(w, http.StatusOK, map[string]any{"adapters": postgres.Adapters()})
}
