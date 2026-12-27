package telemetry

import (
	"cmp"
	"net/netip"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/gateway"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// justEnded is how long ago a session may have ended and still be in the
// server's answer. After that, someone else can have its port.
const justEnded = timeout

// proxy is what the gateway said about its sessions.
type proxy struct {
	// Problem is why Sessions is empty, or "".
	Problem  string
	Sessions gateway.Sessions
	// Endpoints are those that lead to the measured server.
	Endpoints map[string]bool
}

// consumers sums up who uses a server. p is nil if there is no gateway.
//
// PostgreSQL shows the gateway as the client of every session it carries. The
// port on the gateway's side tells which one it is, so the application behind
// it can be named. That fails if addresses are translated on the way. Then
// nothing is guessed: a session called direct will not follow the gateway to
// another server, so taking one for proxied could lose it.
func consumers(c *postgres.Clients, p *proxy, now time.Time) []metadata.Consumer {
	found := map[metadata.ConsumerKey]int{}
	carried := map[netip.AddrPort]gateway.Session{}
	busy := false // the gateway carries something, which may lead here
	if p != nil {
		for _, s := range p.Sessions.Sessions {
			if known, ok := carried[s.Server]; !ok || known.Started.Before(s.Started) {
				carried[s.Server] = s
			}
			busy = busy || s.Ended == nil || now.Sub(*s.Ended) < justEnded
		}
	}
	matched := map[netip.AddrPort]bool{}
	for _, client := range c.List {
		if client.Own {
			continue
		}
		key := metadata.ConsumerKey{
			Via: metadata.Direct, Address: client.Address.Addr(), Role: client.Role, Database: client.Database,
			Application: client.Application, Replication: client.Replication,
		}
		session, proxied := carried[client.Address]
		switch {
		case client.Hidden:
			key.Via = metadata.Unclear
		case proxied && client.Address.IsValid() && (session.Ended == nil || now.Sub(*session.Ended) < justEnded):
			matched[client.Address] = true
			if session.Pool || session.Unsure {
				continue // the pool lists its applications, or the next sample shows more
			}
			key.Via, key.EndpointID, key.Address = metadata.ViaGateway, session.Endpoint, session.Client.Addr()
		case p == nil || client.Address.Addr() != c.Address:
		case p.Problem != "":
			continue // the coverage says so
		case c.Translated && busy || p.Sessions.Truncated:
			if slices.Contains(p.Sessions.LookupRoles, client.Role) {
				continue
			}
			key.Via = metadata.Unclear
		}
		found[key]++
	}
	if p != nil {
		for at, s := range carried {
			if p.Endpoints[s.Endpoint] && !s.Pool && !s.Unsure && !matched[at] {
				key := metadata.ConsumerKey{Via: metadata.ViaGateway, EndpointID: s.Endpoint, Address: s.Client.Addr()}
				if found[key] += 0; s.Ended == nil {
					found[key]++
				}
			}
		}
		for _, one := range p.Sessions.PoolClients {
			if p.Endpoints[one.Endpoint] {
				key := metadata.ConsumerKey{Via: metadata.ViaPool, EndpointID: one.Endpoint, Address: one.Address, Role: one.Role,
					Database: one.Database, Application: one.Application}
				if found[key] += 0; one.Connected {
					found[key] += one.Connections
				}
			}
		}
	}
	out := make([]metadata.Consumer, 0, len(found))
	for key, n := range found {
		out = append(out, metadata.Consumer{ConsumerKey: key, Connections: n})
	}
	// The busiest first, in case there are too many to store.
	slices.SortFunc(out, func(a, b metadata.Consumer) int { return cmp.Compare(b.Connections, a.Connections) })
	return out
}

func sample(server *postgres.ServerState, p *proxy) *metadata.ConsumerSample {
	s := &metadata.ConsumerSample{
		Consumers: consumers(server.Clients, p, time.Now()), ServerAt: server.At, Opened: server.Clients.Opened, FullView: server.FullView, Started: []time.Time{},
	}
	if p != nil {
		s.GatewayProblem = p.Problem
	}
	for _, client := range server.Clients.List {
		if !client.Own && !client.Hidden && !client.Replication {
			s.Started = append(s.Started, client.Started)
		}
	}
	return s
}
