// Package gateway carries database connections from applications to whichever
// server a route names. It copies bytes and never looks inside them, so TLS
// stays between the application and PostgreSQL (decision D2).
//
// An endpoint can also have a pool: a PgBouncer in front of the gateway with a
// port of its own, which connects to the endpoint like any application
// (decision D8). The gateway starts, watches and pauses it.
//
// The gateway keeps its routes in a file of its own and needs nothing else to
// work. The control plane sends new routes, each with a higher epoch than the
// one before. A route with an older epoch is refused, whoever sends it.
package gateway

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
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
	// Drain is how many seconds connections may go on after the endpoint was
	// closed. Whoever is left then is cut off.
	Drain int `json:"drain,omitempty"`
	// MaxConnections limits this endpoint. Zero means no limit of its own.
	MaxConnections int  `json:"max_connections,omitempty"`
	Pool           Pool `json:"pool,omitzero"`
}

// Pool is a PgBouncer in front of an endpoint. The zero value means none.
type Pool struct {
	// Listen is the port applications use to be pooled.
	Listen int `json:"listen"`
	// Mode is when a server connection is given back: "session" or
	// "transaction".
	Mode string `json:"mode"`
	// Size limits connections to the server for each user. All users together
	// get one more, which looks up passwords.
	Size int `json:"size"`
	// MaxClients limits connections of applications.
	MaxClients int `json:"max_clients"`
	// Wait is how many seconds an application waits for a server connection,
	// also while the endpoint is closed, before it is turned away.
	Wait int `json:"wait"`
	// Database is the only one that the pool offers.
	Database string `json:"database"`
	// User looks up the password hashes of the others, and Secret says which
	// version of its password this is.
	User     string `json:"user"`
	Secret   string `json:"secret"`
	Password string `json:"password,omitempty"`
	// TLS is whether the server encrypts. CA verifies it.
	TLS bool   `json:"tls"`
	CA  string `json:"ca,omitempty"`
}

// Modes of a pool.
const (
	SessionMode     = "session"
	TransactionMode = "transaction"
)

// LookupFunction returns the name and password hash of a role. People create
// it in every pooled database. See docs/pooling.md.
const LookupFunction = "dbshift_pool.lookup"

// Redacted is the route without the password.
func (r Route) Redacted() Route {
	r.Pool.Password = ""
	return r
}

// uses reports whether the route needs a port.
func (r Route) uses(port int) bool {
	return r.State != Removed && (r.Listen == port || r.Pool.Listen == port && port != 0)
}

// sameBackend reports whether both lead to the same server.
func (r Route) sameBackend(other Route) bool { return r.Host == other.Host && r.Port == other.Port }

// Status is what the gateway is doing. Counts start when it does.
type Status struct {
	StartedAt  time.Time        `json:"started_at"`
	ListenHost string           `json:"listen_host"`
	Pooler     Pooler           `json:"pooler"`
	Endpoints  []EndpointStatus `json:"endpoints"`
}

// Pooler says whether this gateway can run pools.
type Pooler struct {
	Version string `json:"version"`
	// Problem is why it cannot, or "".
	Problem string `json:"problem"`
}

// PoolStatus is what one PgBouncer reported last.
type PoolStatus struct {
	// Epoch is the route it works for. While that is an older one, the
	// changes have not reached it.
	Epoch   int64  `json:"epoch"`
	Paused  bool   `json:"paused"`
	Problem string `json:"problem"`
	// Clients are connected applications, and Waiting those of them that need
	// a server connection now and have none.
	Clients int64 `json:"clients"`
	Waiting int64 `json:"waiting"`
	// LongestWait is in seconds, of those who wait now.
	LongestWait  float64 `json:"longest_wait"`
	ServersInUse int64   `json:"servers_in_use"`
	ServersIdle  int64   `json:"servers_idle"`
	Transactions int64   `json:"transactions"`
}

// EndpointStatus describes one endpoint, also a removed one.
type EndpointStatus struct {
	Route     Route `json:"route"`
	Listening bool  `json:"listening"`
	// Reachable is nil until the server was tried.
	Reachable *bool      `json:"reachable"`
	CheckedAt *time.Time `json:"checked_at"`
	Problem   string     `json:"problem"`

	// Broken is set after several failures in a row. Applications are then
	// turned away at once instead of waiting, until the server answers again.
	Broken bool `json:"broken"`
	// DrainUntil is when the remaining connections of a closed endpoint end.
	DrainUntil *time.Time  `json:"drain_until"`
	Pool       *PoolStatus `json:"pool"`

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
	// Pending means that the route was accepted and stored, but does not fully
	// apply yet. Send it again to ask.
	Pending = "pending"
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
	case r.Drain < 0 || r.Drain > MaxDrain || r.Drain > 0 && r.State != Closed:
		return errors.New("only a closed endpoint drains, for at most an hour")
	case r.MaxConnections < 0 || r.MaxConnections > MaxSessions:
		return errors.New("the connection limit is out of range")
	}
	if r.Pool == (Pool{}) || r.State == Removed {
		return nil
	}
	return r.Pool.check(ports, r.Listen)
}

// Limits of what a route may ask for.
const (
	MaxDrain       = 3600
	MaxSessions    = 5000
	MaxPoolSize    = 1000
	MaxPoolClients = 10000
	MaxPoolWait    = 3600
)

// PgBouncer's settings have no way to quote other characters.
var poolName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,62}$`)

// ValidPoolName reports whether a pool can work with a database or role.
func ValidPoolName(name string) bool { return poolName.MatchString(name) && name != "pgbouncer" }

func (p Pool) check(ports Ports, taken int) error {
	switch {
	case !ports.Contain(p.Listen) || p.Listen == taken:
		return errors.New("the pool needs a port of its own in the gateway's range")
	case p.Mode != SessionMode && p.Mode != TransactionMode:
		return errors.New("unknown pool mode")
	case p.Size < 1 || p.Size > MaxPoolSize || p.MaxClients < 1 || p.MaxClients > MaxPoolClients || p.Wait < 1 || p.Wait > MaxPoolWait:
		return errors.New("a limit of the pool is out of range")
	case !ValidPoolName(p.Database) || !ValidPoolName(p.User):
		return errors.New("a pool cannot use this database or role name")
	case p.Secret == "" || p.Password == "" || strings.ContainsFunc(p.Password, unicode.IsControl):
		return errors.New("the pool has no usable password")
	}
	return nil
}
