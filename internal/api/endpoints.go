package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// gatewayView is the gateway as people see it.
type gatewayView struct {
	Configured bool `json:"configured"`
	// Problem says why Status is empty.
	Problem string          `json:"problem"`
	Status  *gateway.Status `json:"status"`
	Ports   string          `json:"ports"`
	// Host is the name applications use.
	Host string `json:"host"`
}

// gatewayTimeout is less than the console waits.
const gatewayTimeout = 3 * time.Second

func (s *Server) viewGateway(ctx context.Context) gatewayView {
	view := gatewayView{Configured: s.routes != nil, Host: s.scanner.GatewayHost}
	if s.routes == nil {
		view.Problem = "This install has no gateway."
		return view
	}
	view.Ports = s.ports.String()
	ctx, cancel := context.WithTimeout(ctx, gatewayTimeout)
	defer cancel()
	status, err := s.routes.Status(ctx)
	if err != nil {
		view.Problem = "The gateway does not answer DBShift. Its connections may still work."
		return view
	}
	view.Status = &status
	return view
}

// syncRoutes sends a change to the gateway right away. If that fails, the
// reconciler keeps trying, and the endpoint shows that it is not confirmed.
func (s *Server) syncRoutes(ctx context.Context) {
	if s.routes == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatewayTimeout)
	defer cancel()
	if _, err := s.routes.Sync(ctx); err != nil {
		s.log.Warn("cannot send routes to the gateway yet", "error", err)
	}
}

func (s *Server) listEndpoints(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	endpoints, err := s.store.Endpoints(r.Context())
	if err != nil {
		s.storeError(w, "list endpoints", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"endpoints": endpoints, "gateway": s.viewGateway(r.Context())})
}

func (s *Server) getEndpoint(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if id, ok := pathID(w, r); ok {
		s.respondWithEndpoint(w, r, http.StatusOK, id)
	}
}

func (s *Server) respondWithEndpoint(w http.ResponseWriter, r *http.Request, status int, id string) {
	body := struct {
		metadata.Endpoint
		Epochs  []metadata.RouteEpoch `json:"epochs"`
		Gateway gatewayView           `json:"gateway"`
	}{}
	var err error
	if body.Endpoint, err = s.store.Endpoint(r.Context(), id); err == nil {
		body.Epochs, err = s.store.RouteEpochs(r.Context(), id, 50)
	}
	if err != nil {
		s.storeError(w, "read endpoint", err)
		return
	}
	body.Gateway = s.viewGateway(r.Context())
	writeJSON(w, status, body)
}

func (s *Server) createEndpoint(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	var body struct {
		Name         string `json:"name"`
		Role         string `json:"role"`
		Port         int    `json:"port"`
		ConnectionID string `json:"connection_id"`
		Database     string `json:"database"`
		Reason       string `json:"reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	switch {
	case s.routes == nil:
		writeError(w, http.StatusConflict, "no_gateway", "This install has no gateway.")
		return
	case !plain(body.Name, 100):
		invalid(w, "Enter a name of up to 100 characters.")
		return
	case body.Role != metadata.Writer && body.Role != metadata.Reader:
		invalid(w, "Role must be writer or reader.")
		return
	case !s.ports.Contain(body.Port):
		invalid(w, "Choose a port in the gateway's range, "+s.ports.String()+".")
		return
	case !uuid.MatchString(body.ConnectionID):
		invalid(w, "Choose a source connection.")
		return
	case !plain(body.Database, 63):
		invalid(w, "Choose a database.")
		return
	}
	var ok bool
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return
	}
	id, err := s.store.CreateEndpoint(r.Context(), who, metadata.EndpointInput(body))
	if err != nil {
		s.storeError(w, "create endpoint", err)
		return
	}
	s.syncRoutes(r.Context())
	s.respondWithEndpoint(w, r, http.StatusCreated, id)
}

type routeBody struct {
	State  gateway.State `json:"state,omitempty"`
	Drain  int           `json:"drain_seconds,omitempty"`
	Epoch  int64         `json:"epoch"`
	Reason string        `json:"reason"`
}

func (s *Server) changeRoute(w http.ResponseWriter, r *http.Request, who auth.Principal, state func(routeBody) gateway.State) (id string, ok bool) {
	if id, ok = pathID(w, r); !ok {
		return id, false
	}
	var body routeBody
	if !decode(w, r, &body) {
		return id, false
	}
	next := state(body)
	if next == "" {
		invalid(w, "State must be open or closed.")
		return id, false
	}
	if body.Drain < 0 || body.Drain > gateway.MaxDrain || body.Drain > 0 && next != gateway.Closed {
		invalid(w, "Only closing can take time, at most 3600 seconds.")
		return id, false
	}
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return id, false
	}
	if err := s.store.SetEndpointState(r.Context(), who, id, body.Epoch, next, body.Drain, body.Reason); err != nil {
		s.storeError(w, "change endpoint", err)
		return id, false
	}
	s.syncRoutes(r.Context())
	return id, true
}

func (s *Server) setEndpointState(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := s.changeRoute(w, r, who, func(body routeBody) gateway.State {
		if body.State == gateway.Open || body.State == gateway.Closed {
			return body.State
		}
		return ""
	})
	if ok {
		s.respondWithEndpoint(w, r, http.StatusOK, id)
	}
}

func (s *Server) deleteEndpoint(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	_, ok := s.changeRoute(w, r, who, func(routeBody) gateway.State { return gateway.Removed })
	if ok {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) setEndpointSettings(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Epoch          int64  `json:"epoch"`
		Reason         string `json:"reason"`
		MaxConnections int    `json:"max_connections"`
		Pool           *struct {
			Port       int          `json:"port"`
			Mode       string       `json:"mode"`
			Size       int          `json:"size"`
			MaxClients int          `json:"max_clients"`
			Wait       int          `json:"wait_seconds"`
			User       string       `json:"user"`
			Password   secret.Value `json:"password"`
		} `json:"pool"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return
	}
	if body.MaxConnections < 0 || body.MaxConnections > gateway.MaxSessions {
		invalid(w, "The connection limit must be at most 5000. 0 means no limit.")
		return
	}
	endpoint, err := s.store.Endpoint(r.Context(), id)
	if err != nil {
		s.storeError(w, "read endpoint", err)
		return
	}
	in := metadata.EndpointLimits{MaxConnections: body.MaxConnections, Reason: body.Reason}
	if p := body.Pool; p != nil {
		in.Password = p.Password
		in.Pool = gateway.Pool{Listen: p.Port, Mode: p.Mode, Size: p.Size, MaxClients: p.MaxClients, Wait: p.Wait, User: p.User}
		problem := ""
		switch {
		case !s.ports.Contain(p.Port):
			problem = "Choose a port for the pool in the gateway's range, " + s.ports.String() + "."
		case p.Mode != gateway.SessionMode && p.Mode != gateway.TransactionMode:
			problem = "Mode must be session or transaction."
		case p.Size < 1 || p.Size > gateway.MaxPoolSize:
			problem = "Server connections must be between 1 and 1000."
		case p.MaxClients < 1 || p.MaxClients > gateway.MaxPoolClients:
			problem = "Application connections must be between 1 and 10000."
		case p.Wait < 1 || p.Wait > gateway.MaxPoolWait:
			problem = "The longest wait must be between 1 and 3600 seconds."
		case !gateway.ValidPoolName(endpoint.Database):
			problem = "PgBouncer cannot serve a database with this name. It allows letters, digits, dots, hyphens and underscores."
		case !gateway.ValidPoolName(p.User):
			problem = "Enter a role with letters, digits, dots, hyphens and underscores only."
		case p.Password != "" && !plain(string(p.Password), 200):
			problem = "The password must have at most 200 characters, and none that cannot be printed."
		}
		if problem != "" {
			invalid(w, problem)
			return
		}
		if !s.checkPoolLogin(w, r, who, endpoint, in) {
			return
		}
	}
	if err := s.store.SetEndpointLimits(r.Context(), who, id, body.Epoch, in); err != nil {
		s.storeError(w, "change endpoint settings", err)
		return
	}
	s.syncRoutes(r.Context())
	s.respondWithEndpoint(w, r, http.StatusOK, id)
}

// checkPoolLogin signs in as the pool will and looks up a password, so that a
// pool which cannot work is not saved.
func (s *Server) checkPoolLogin(w http.ResponseWriter, r *http.Request, who auth.Principal, endpoint metadata.Endpoint, in metadata.EndpointLimits) bool {
	before := endpoint.Settings.Pool
	password := in.Password
	if password == "" {
		if before.Secret == "" || before.User != in.Pool.User {
			s.storeError(w, "check pool", metadata.ErrNoPool)
			return false
		}
		var err error
		if password, err = s.store.PoolPassword(r.Context(), before.Secret); err != nil {
			s.storeError(w, "read pool password", err)
			return false
		}
	}
	params, err := s.store.ConnectionParams(r.Context(), endpoint.ConnectionID)
	if err != nil {
		s.storeError(w, "read connection settings", err)
		return false
	}
	if !s.discoveries.allow(who) {
		tooManyRequests(w)
		return false
	}
	params.Database, params.Username, params.Password = endpoint.Database, in.Pool.User, password
	err = postgres.CheckPoolLogin(r.Context(), s.policy, params)
	if err == nil {
		return true
	}
	var problem *postgres.Problem
	if !errors.As(err, &problem) {
		s.internalError(w, "check pool", err)
		return false
	}
	s.log.Warn("pool refused", "endpoint", endpoint.ID, "code", problem.Code, "error", problem.Err)
	s.audit(r.Context(), metadata.Entry{
		Actor: who, Action: "endpoint.settings", Target: "endpoint:" + endpoint.ID, Outcome: metadata.Failed, Reason: in.Reason,
		Detail: map[string]any{"code": problem.Code},
	})
	writeError(w, http.StatusUnprocessableEntity, problem.Code, problem.Message)
	return false
}
