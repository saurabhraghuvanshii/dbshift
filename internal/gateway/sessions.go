package gateway

import (
	"context"
	"maps"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Session is one connection of an application, as far as the gateway sees it:
// where it comes from, not who signs in.
type Session struct {
	Endpoint string `json:"endpoint"`
	// Client is the application's side. Server is the gateway's own side of the
	// connection to PostgreSQL. Without address translation in between, that is
	// what PostgreSQL shows as the client.
	Client  netip.AddrPort `json:"client"`
	Server  netip.AddrPort `json:"server"`
	Started time.Time      `json:"started"`
	// Pool means that it belongs to the endpoint's PgBouncer, which carries
	// the work of others.
	Pool bool `json:"pool"`
	// Unsure means that it may belong to PgBouncer, which was not asked since.
	Unsure bool `json:"unsure"`
	// Ended sessions are still listed for a minute.
	Ended *time.Time `json:"ended"`

	// near is whether the client is on this machine, as PgBouncer is.
	near bool
}

// PoolClient is a group of applications that are connected to a pool.
type PoolClient struct {
	Endpoint    string     `json:"endpoint"`
	Address     netip.Addr `json:"address"`
	Role        string     `json:"role"`
	Database    string     `json:"database"`
	Application string     `json:"application"`
	Connections int        `json:"connections"`
	LastSeen    time.Time  `json:"last_seen"`
	// Connected means that they were there when the pool was last asked.
	Connected bool `json:"connected"`
}

// Sessions is who uses the gateway now or did within the last minute.
type Sessions struct {
	Sessions    []Session    `json:"sessions"`
	PoolClients []PoolClient `json:"pool_clients"`
	// LookupRoles sign in for the pools themselves.
	LookupRoles []string `json:"lookup_roles"`
	// Truncated means that there were too many to remember.
	Truncated bool `json:"truncated"`
}

const (
	// remember is how long an ended session is still reported. It is longer
	// than the time between two questions of the control plane.
	remember    = time.Minute
	maxRemember = 5000
	// clientsEvery is how often a pool is asked who is connected.
	clientsEvery = 5 * time.Second
)

// ended remembers a session for a while. The caller holds mu.
func (g *Gateway) ended(s Session) {
	if !s.Server.IsValid() { // the server was never reached
		return
	}
	now := time.Now()
	s.Ended = &now
	expired := 0
	for expired < len(g.past) && now.Sub(*g.past[expired].Ended) > remember {
		expired++
	}
	if len(g.past)-expired >= maxRemember {
		g.forgot = now
		expired++
	}
	g.past = append(g.past[expired:], s)
}

// Sessions lists who uses the gateway.
func (g *Gateway) Sessions() Sessions {
	out := Sessions{Sessions: []Session{}, PoolClients: []PoolClient{}, LookupRoles: []string{}}
	pools := map[string]*pool{}
	g.mu.Lock()
	for id, e := range g.endpoints {
		if e.pool != nil {
			pools[id] = e.pool
			out.LookupRoles = append(out.LookupRoles, e.status.Route.Pool.User)
		}
		for s := range e.sessions {
			if s.seen.Server.IsValid() {
				out.Sessions = append(out.Sessions, s.seen)
			}
		}
	}
	for _, s := range g.past {
		if time.Since(*s.Ended) <= remember {
			out.Sessions = append(out.Sessions, s)
		}
	}
	out.Truncated = time.Since(g.forgot) <= remember
	g.mu.Unlock()

	for i, s := range out.Sessions {
		if p := pools[s.Endpoint]; p != nil {
			out.Sessions[i].Pool, out.Sessions[i].Unsure = p.owns(s)
		}
	}
	for _, p := range pools {
		out.PoolClients = append(out.PoolClients, p.connected()...)
	}
	return out
}

// owns reports whether a session was opened by this pool's PgBouncer, which is
// asked about once a second.
func (p *pool) owns(s Session) (owned, unsure bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen, ok := p.servers[s.Client]
	// The port may have belonged to PgBouncer earlier, and to another now.
	if ok && !seen.Before(s.Started.Add(-time.Second)) {
		return true, false
	}
	if s.Ended != nil {
		return false, s.near && s.Ended.Sub(s.Started) < 3*time.Second
	}
	return false, s.near && p.serversRead.Before(s.Started.Add(time.Second))
}

func (p *pool) connected() []PoolClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Collect(maps.Values(p.clients))
}

// readPeople notes PgBouncer's own connections and, now and then, the
// applications that are connected to it.
func (p *pool) readPeople(ctx context.Context, console *pgconn.PgConn, id string) error {
	now := time.Now()
	servers, err := ask(ctx, console, "SHOW SERVERS")
	if err != nil {
		return err
	}
	var clients []map[string]string
	due := now.Sub(p.clientsRead) >= clientsEvery
	if due {
		if clients, err = ask(ctx, console, "SHOW CLIENTS"); err != nil {
			return err
		}
		p.clientsRead = now
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.serversRead = now
	for _, row := range servers {
		if local, err := netip.ParseAddrPort(net.JoinHostPort(row["local_addr"], row["local_port"])); err == nil {
			p.servers[local] = now
		}
	}
	maps.DeleteFunc(p.servers, func(_ netip.AddrPort, seen time.Time) bool { return now.Sub(seen) > 2*remember })
	if !due {
		return nil
	}
	maps.DeleteFunc(p.clients, func(_ poolClientKey, c PoolClient) bool { return now.Sub(c.LastSeen) > remember })
	for key, c := range p.clients {
		c.Connected = false
		p.clients[key] = c
	}
	for _, row := range clients {
		if row["database"] == "pgbouncer" {
			continue
		}
		address, _ := netip.ParseAddr(row["addr"]) // none for a Unix socket
		key := poolClientKey{address, row["user"], row["database"], row["application_name"]}
		c, known := p.clients[key]
		if !known && len(p.clients) >= maxRemember {
			continue
		}
		if c.LastSeen != now {
			c = PoolClient{Endpoint: id, Address: address, Role: key.role, Database: key.database, Application: key.application, LastSeen: now, Connected: true}
		}
		c.Connections++
		p.clients[key] = c
	}
	return nil
}

type poolClientKey struct {
	address                     netip.Addr
	role, database, application string
}

func addrPort(a net.Addr) netip.AddrPort {
	tcp := a.(*net.TCPAddr).AddrPort()
	return netip.AddrPortFrom(tcp.Addr().Unmap(), tcp.Port())
}
