package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// Config says how a gateway works.
type Config struct {
	Log *slog.Logger
	// StateDir is private to this gateway and survives restarts.
	StateDir string
	// ListenHost is the IP address that endpoints listen on.
	ListenHost string
	Ports      Ports
	// Policy limits where routes may lead.
	Policy destination.Policy
	// RequireTLS turns away sessions that would not be encrypted. Sessions
	// that leave this machine for their server are never allowed without.
	RequireTLS bool

	// Name is what applications call the gateway. Pools connect to it by this
	// name, which the server's certificate includes.
	Name string
	// PgBouncer is the program for pools. Empty means there are none.
	PgBouncer string
	// PoolCert and PoolKey are files with the certificate that pools show to
	// applications.
	PoolCert, PoolKey string

	// The rest has defaults and is set only by tests.
	Probe       time.Duration // between two checks of a server
	MaxSessions int
}

type endpoint struct {
	status   EndpointStatus
	listener net.Listener
	sessions map[*session]struct{}
	failures int   // to reach the server, in a row
	pool     *pool // nil if there is none
}

// breakAfter is how many failures in a row stop further attempts.
const breakAfter = 5

// Gateway proxies connections according to its routes.
type Gateway struct {
	Config
	started time.Time
	lock    *os.File
	pooler  Pooler

	// applying is held while a route is applied, so that they take turns. mu
	// guards the rest, and is held only briefly.
	applying  sync.Mutex
	mu        sync.Mutex
	endpoints map[string]*endpoint
	sessions  int
	stopped   bool
	past      []Session // ended ones, oldest first
	forgot    time.Time // when one had to be left out of past
	working   sync.WaitGroup
}

// New loads the routes that were last applied and listens for them. Routes
// that cannot be read are an error: guessing could send writes to a server
// that is no longer the right one.
func New(cfg Config) (*Gateway, error) {
	if cfg.Probe == 0 {
		cfg.Probe = 10 * time.Second
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = MaxSessions
	}
	g := &Gateway{Config: cfg, started: time.Now(), endpoints: map[string]*endpoint{}, pooler: checkPooler(cfg)}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	var err error
	if g.lock, err = os.OpenFile(filepath.Join(cfg.StateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(g.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = g.lock.Close()
		return nil, fmt.Errorf("another gateway uses %s: %w", cfg.StateDir, err)
	}
	routes, err := g.read()
	if err != nil {
		_ = g.lock.Close()
		return nil, fmt.Errorf("read routes: %w", err)
	}
	for _, route := range routes {
		e := &endpoint{status: EndpointStatus{Route: route}, sessions: map[*session]struct{}{}}
		if route.Pool.Listen != 0 && route.State != Removed {
			e.pool = g.newPool(route)
		}
		g.endpoints[route.ID] = e
	}
	g.listenAll()
	return g, nil
}

func (g *Gateway) path() string { return filepath.Join(g.StateDir, "routes.json") }

func (g *Gateway) read() ([]Route, error) {
	raw, err := os.ReadFile(g.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var routes []Route
	if err := json.Unmarshal(raw, &routes); err != nil {
		return nil, err
	}
	seen, used := map[string]bool{}, map[int]bool{}
	for _, route := range routes {
		if err := route.check(Ports{1, 65535}); err != nil {
			return nil, err
		}
		if seen[route.ID] {
			return nil, errors.New("two routes for one endpoint")
		}
		seen[route.ID] = true
		for _, port := range []int{route.Listen, route.Pool.Listen} {
			if route.uses(port) && used[port] {
				return nil, errors.New("two uses of one port")
			}
			used[port] = used[port] || route.uses(port)
		}
	}
	return routes, nil
}

// save replaces the file so that a power cut leaves the old or the new one.
func (g *Gateway) save(routes []Route) error {
	raw, err := json.MarshalIndent(routes, "", "  ")
	if err != nil {
		return err
	}
	temporary := g.path() + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(raw)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary, g.path()); err != nil {
		return err
	}
	dir, err := os.Open(g.StateDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Apply makes a route the current one of its endpoint. When it returns
// without an error, the route is on disk, no connection made for an earlier
// one is left, and an open endpoint's pool works. A Pending error means that
// this takes longer. Applying the same route again is harmless.
func (g *Gateway) Apply(ctx context.Context, route Route) error {
	if err := route.check(g.Ports); err != nil {
		return &Error{Code: Refused, Message: "The gateway refuses this route: " + err.Error() + "."}
	}
	if route.Pool.Listen != 0 && route.State == Open {
		if problem := g.poolProblem(route); problem != "" {
			return &Error{Code: Refused, Message: problem}
		}
	}
	g.applying.Lock()
	defer g.applying.Unlock()

	// Only Apply changes routes, so they stay as they are read here.
	g.mu.Lock()
	current := g.endpoints[route.ID]
	routes := []Route{route}
	var portUser string
	for id, other := range g.endpoints {
		if id == route.ID {
			continue
		}
		routes = append(routes, other.status.Route)
		if route.State != Removed && (other.status.Route.uses(route.Listen) || other.status.Route.uses(route.Pool.Listen)) {
			portUser = other.status.Route.Name
		}
	}
	stopped := g.stopped
	g.mu.Unlock()

	switch {
	case stopped:
		return errors.New("the gateway is stopping")
	case current != nil && route.Epoch < current.status.Route.Epoch:
		return &Error{Code: Stale, Message: fmt.Sprintf("The gateway already has epoch %d of this route, which is newer than %d.", current.status.Route.Epoch, route.Epoch)}
	case current != nil && route.Epoch == current.status.Route.Epoch:
		if route != current.status.Route {
			return &Error{Code: Conflict, Message: fmt.Sprintf("The gateway has a different route with the same epoch %d.", route.Epoch)}
		}
		return g.settle(ctx, current)
	case portUser != "":
		return &Error{Code: Refused, Message: "Endpoint " + portUser + " already uses this port."}
	}

	var listener net.Listener
	if route.State != Removed {
		if current != nil && current.status.Route.Listen == route.Listen {
			listener = current.listener
		}
		if listener == nil {
			var err error
			if listener, err = g.listen(route.Listen); err != nil {
				return &Error{Code: Refused, Message: "The gateway cannot listen on this port. Another program may use it.", Err: err}
			}
		}
	}
	slices.SortFunc(routes, func(a, b Route) int { return strings.Compare(a.ID, b.ID) })
	if err := g.save(routes); err != nil {
		if listener != nil && (current == nil || listener != current.listener) {
			_ = listener.Close()
		}
		return fmt.Errorf("save routes: %w", err)
	}

	// Pause first: otherwise the pool would ask for new connections, be turned
	// away, and pass that on to applications that could have waited.
	if current != nil && current.pool != nil && route.State == Closed {
		current.pool.follow(route, false)
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		if problem := current.pool.settled(short, route.Epoch); problem != "" {
			g.Log.Warn("the pool is not paused before closing", "endpoint", route.ID, "problem", problem)
		}
		cancel()
	}

	g.mu.Lock()
	if current == nil {
		current = &endpoint{sessions: map[*session]struct{}{}}
		g.endpoints[route.ID] = current
	}
	before, old := current.listener, current.status.Route
	current.status.Route, current.listener = route, listener
	if before == nil || !route.sameBackend(old) || route.State != old.State {
		current.status.Reachable, current.status.CheckedAt, current.status.Problem = nil, nil, ""
		current.failures = 0
	}
	current.status.DrainUntil = nil
	if route.Drain > 0 {
		until := time.Now().Add(time.Duration(route.Drain) * time.Second)
		current.status.DrainUntil = &until
		time.AfterFunc(time.Until(until), func() { g.endStale(current) })
	}
	wanted := route.Pool.Listen != 0 && route.State != Removed
	switch {
	case current.pool != nil:
		current.pool.follow(route, !wanted)
	case wanted:
		current.pool = g.newPool(route)
	}
	if listener != nil && listener != before {
		g.accept(current, listener)
	}
	g.mu.Unlock()
	if before != nil && before != listener {
		_ = before.Close()
	}
	g.Log.Info("route applied", "endpoint", route.ID, "name", route.Name, "epoch", route.Epoch, "state", route.State,
		"listen", route.Listen, "pool", route.Pool.Listen, "drain", route.Drain, "backend", net.JoinHostPort(route.Host, strconv.Itoa(route.Port)))
	return g.settle(ctx, current)
}

// endStale ends the sessions that the current route does not allow, unless
// they may go on for a while. It returns those that are left.
func (g *Gateway) endStale(e *endpoint) (left []*session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	until := e.status.DrainUntil
	for s := range e.sessions {
		same := s.route.sameBackend(e.status.Route)
		if same && e.status.Route.State == Open {
			continue
		}
		left = append(left, s)
		if !same || until == nil || !time.Now().Before(*until) {
			s.end()
		}
	}
	return left
}

// settle waits until the current route applies in full.
func (g *Gateway) settle(ctx context.Context, e *endpoint) error {
	left := g.endStale(e)
	g.mu.Lock()
	route, until, p := e.status.Route, e.status.DrainUntil, e.pool
	g.mu.Unlock()
	if len(left) > 0 && until != nil && time.Now().Before(*until) {
		return &Error{Code: Pending, Message: fmt.Sprintf("%d connections may still finish.", len(left))}
	}
	for _, s := range left {
		select {
		case <-s.done:
		case <-ctx.Done():
			return &Error{Code: Pending, Message: "Connections of the earlier route have not ended yet."}
		}
	}
	// Whether writes have stopped does not depend on the pool, so a closed
	// endpoint does not wait for it.
	if p == nil || route.State == Closed {
		return nil
	}
	if problem := p.settled(ctx, route.Epoch); problem != "" {
		return &Error{Code: Pending, Message: problem}
	}
	return nil
}

func (g *Gateway) listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort(g.ListenHost, strconv.Itoa(port)))
}

// listenAll listens for endpoints that lack a listener, which happens when the
// port was taken while the gateway started.
func (g *Gateway) listenAll() {
	g.applying.Lock()
	defer g.applying.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, e := range g.endpoints {
		if g.stopped || e.listener != nil || e.status.Route.State == Removed {
			continue
		}
		listener, err := g.listen(e.status.Route.Listen)
		if err != nil {
			if e.status.Problem == "" {
				g.Log.Error("cannot listen, will keep trying", "endpoint", e.status.Route.ID, "error", err)
			}
			e.status.Problem = "The gateway cannot listen on this port. Another program may use it."
			continue
		}
		e.listener, e.status.Problem = listener, ""
		g.accept(e, listener)
	}
}

// accept serves a listener until it is closed. The caller holds mu.
func (g *Gateway) accept(e *endpoint, listener net.Listener) {
	g.working.Go(func() {
		for {
			conn, err := listener.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil { // for example, too many open files
				g.Log.Warn("cannot accept a connection", "error", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
			g.serve(e, conn.(*net.TCPConn))
		}
	})
}

// Run checks the servers behind open routes until ctx ends, and then stops the
// gateway and every session.
func (g *Gateway) Run(ctx context.Context) {
	ticker := time.NewTicker(min(time.Second, g.Probe))
	defer ticker.Stop()
	var probed time.Time
	for ctx.Err() == nil {
		g.listenAll()
		g.probe(ctx, time.Since(probed) >= g.Probe)
		if time.Since(probed) >= g.Probe {
			probed = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	// No route may be applied in between, or its listener would stay open.
	g.applying.Lock()
	defer g.applying.Unlock()
	g.mu.Lock()
	g.stopped = true
	for _, e := range g.endpoints {
		if e.pool != nil {
			e.pool.follow(e.status.Route, true)
		}
		if e.listener != nil {
			_ = e.listener.Close()
		}
		for s := range e.sessions {
			s.end()
		}
	}
	g.mu.Unlock()
	g.working.Wait()
	_ = g.lock.Close()
}

// probe opens and closes a connection to servers: to all, or only to those of
// new routes. PostgreSQL does not log a connection that sends nothing, unless
// it logs every connection.
func (g *Gateway) probe(ctx context.Context, all bool) {
	g.mu.Lock()
	var due []*endpoint
	var routes []Route
	for _, e := range g.endpoints {
		if e.status.Route.State == Open && e.listener != nil && (all || e.status.CheckedAt == nil || e.failures >= breakAfter) {
			due, routes = append(due, e), append(routes, e.status.Route)
		}
	}
	g.mu.Unlock()
	var wg sync.WaitGroup
	free := make(chan struct{}, 16)
	for i, e := range due {
		wg.Go(func() {
			free <- struct{}{}
			defer func() { <-free }()
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			conn, err := g.dial(ctx, routes[i])
			if err == nil {
				_ = conn.Close()
			}
			g.checked(e, routes[i], err)
		})
	}
	wg.Wait()
}

func (g *Gateway) dial(ctx context.Context, route Route) (*net.TCPConn, error) {
	conn, err := g.Policy.DialContext(ctx, "tcp", net.JoinHostPort(route.Host, strconv.Itoa(route.Port)))
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// checked records whether a route's server answered.
func (g *Gateway) checked(e *endpoint, route Route, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if e.status.Route != route || errors.Is(err, context.Canceled) {
		return
	}
	now, ok := time.Now(), err == nil
	problem := ""
	var timeout net.Error
	switch {
	case ok:
	case errors.Is(err, destination.ErrBlocked):
		problem = "The server's address is not on the gateway's allowlist."
	case errors.As(err, &timeout) && timeout.Timeout():
		problem = "The server did not answer in time."
	default:
		problem = "The server cannot be reached."
	}
	if e.failures++; ok {
		e.failures = 0
	}
	if was := e.status.Reachable; was == nil && !ok || was != nil && *was != ok {
		g.Log.Warn("server behind a route changed", "endpoint", route.ID, "reachable", ok, "error", err)
	}
	e.status.Reachable, e.status.CheckedAt, e.status.Problem = &ok, &now, problem
}

// Status describes every endpoint, sorted by ID.
func (g *Gateway) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	status := Status{StartedAt: g.started, ListenHost: g.ListenHost, Pooler: g.pooler, Endpoints: []EndpointStatus{}}
	for _, e := range g.endpoints {
		now := e.status
		now.Route, now.Broken = now.Route.Redacted(), e.failures >= breakAfter
		if e.pool != nil && now.Route.Pool.Listen != 0 {
			now.Pool = e.pool.current()
		}
		if len(e.sessions) == 0 {
			now.DrainUntil = nil
		}
		now.Listening, now.Active = e.listener != nil, int64(len(e.sessions))
		for s := range e.sessions {
			now.BytesIn += s.in.Load()
			now.BytesOut += s.out.Load()
		}
		status.Endpoints = append(status.Endpoints, now)
	}
	slices.SortFunc(status.Endpoints, func(a, b EndpointStatus) int { return strings.Compare(a.Route.ID, b.Route.ID) })
	return status
}

// Ready explains why the gateway cannot carry traffic for all its endpoints,
// or returns "".
func (g *Gateway) Ready() string {
	routes := 0
	for _, e := range g.Status().Endpoints {
		if e.Route.State == Removed {
			continue
		}
		routes++
		switch {
		case !e.Listening:
			return "endpoint " + e.Route.Name + " cannot listen on its port"
		case e.Route.State == Open && e.Reachable != nil && !*e.Reachable:
			return "the server behind endpoint " + e.Route.Name + " cannot be reached"
		case e.Pool != nil && e.Pool.Problem != "":
			return "the pool of endpoint " + e.Route.Name + " does not work"
		}
	}
	if routes == 0 {
		return "no routes yet"
	}
	return ""
}
