package api

import (
	"context"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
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
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return id, false
	}
	if err := s.store.SetEndpointState(r.Context(), who, id, body.Epoch, next, body.Reason); err != nil {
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
