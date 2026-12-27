// Package gateway carries database connections from applications to whichever
// server a route names. It copies bytes and never looks inside them, so TLS
// stays between the application and PostgreSQL (decision D2).
//
// The gateway keeps its routes in a file of its own and needs nothing else to
// work. The control plane sends new routes, each with a higher epoch than the
// one before. A route with an older epoch is refused, whoever sends it.
package gateway

import (
	"errors"
	"time"
)

// State is what an endpoint does with connections.
type State string

// The states. Closed keeps the port and turns every connection away. Removed
// is remembered, so that a delayed command cannot bring the endpoint back.
const (
	Open    State = "open"
	Closed  State = "closed"
	Removed State = "removed"
)

// Route says where the connections of one endpoint go.
type Route struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Listen is the port that applications use.
	Listen int    `json:"listen"`
	State  State  `json:"state"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Epoch  int64  `json:"epoch"`
}

// sameBackend reports whether both lead to the same server.
func (r Route) sameBackend(other Route) bool { return r.Host == other.Host && r.Port == other.Port }

// Status is what the gateway is doing. Counts start when it does.
type Status struct {
	StartedAt  time.Time        `json:"started_at"`
	ListenHost string           `json:"listen_host"`
	Endpoints  []EndpointStatus `json:"endpoints"`
}

// EndpointStatus describes one endpoint, also a removed one.
type EndpointStatus struct {
	Route     Route `json:"route"`
	Listening bool  `json:"listening"`
	// Reachable is nil until the server was tried.
	Reachable *bool      `json:"reachable"`
	CheckedAt *time.Time `json:"checked_at"`
	Problem   string     `json:"problem"`

	Active int64 `json:"active"`
	Total  int64 `json:"total"`
	// Refused connections met a closed endpoint, a limit or missing TLS.
	Refused int64 `json:"refused"`
	// Failed connections found no server.
	Failed   int64 `json:"failed"`
	BytesIn  int64 `json:"bytes_in"` // from applications
	BytesOut int64 `json:"bytes_out"`
}

// Error codes for routes that are not applied.
const (
	Stale    = "stale_epoch"
	Conflict = "conflicting_route"
	Refused  = "refused"
)

// Error is a reason that is safe to show to people.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Err     error  `json:"-"`
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}
func (e *Error) Unwrap() error { return e.Err }

func (r Route) check(ports Ports) error {
	switch {
	case r.ID == "" || r.Epoch < 1:
		return errors.New("a route needs an ID and an epoch")
	case r.State != Open && r.State != Closed && r.State != Removed:
		return errors.New("unknown state")
	case r.State != Removed && !ports.Contain(r.Listen):
		return errors.New("the port is outside the gateway's range")
	case r.Host == "" || r.Port < 1 || r.Port > 65535:
		return errors.New("a route needs a server")
	}
	return nil
}
