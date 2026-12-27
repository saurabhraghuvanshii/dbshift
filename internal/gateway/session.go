package gateway

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"
)

// session is one application's connection and the one made for it.
type session struct {
	route Route // the one it was accepted under
	// end interrupts everything the session does. It may be called repeatedly.
	end     context.CancelFunc
	done    chan struct{}
	in, out atomic.Int64
	seen    Session // guarded by the gateway's mu
}

// serve starts a session if the route allows one. The decision and the entry
// in the list happen together, so that Apply sees every session it must end.
func (g *Gateway) serve(e *endpoint, client *net.TCPConn) {
	ctx, cancel := context.WithCancel(context.Background())
	g.mu.Lock()
	limit := e.status.Route.MaxConnections
	if g.stopped || e.status.Route.State != Open || g.sessions >= g.MaxSessions ||
		limit > 0 && len(e.sessions) >= limit || e.failures >= breakAfter {
		e.status.Refused++
		g.mu.Unlock()
		cancel()
		_ = client.Close()
		return
	}
	from, to := addrPort(client.RemoteAddr()), addrPort(client.LocalAddr())
	s := &session{route: e.status.Route, end: cancel, done: make(chan struct{}),
		seen: Session{Endpoint: e.status.Route.ID, Client: from, Started: time.Now(), near: from.Addr() == to.Addr()}}
	e.sessions[s] = struct{}{}
	e.status.Total++
	g.sessions++
	g.mu.Unlock()

	g.working.Go(func() {
		refused, failed := g.carry(ctx, e, s, client)
		cancel()
		g.mu.Lock()
		delete(e.sessions, s)
		g.ended(s.seen)
		g.sessions--
		e.status.BytesIn += s.in.Load()
		e.status.BytesOut += s.out.Load()
		if refused {
			e.status.Refused++
		}
		if failed {
			e.status.Failed++
		}
		g.mu.Unlock()
		close(s.done)
	})
}

const (
	dialTimeout      = 5 * time.Second
	handshakeTimeout = 10 * time.Second
)

// carry connects to the server and copies until either side is done.
func (g *Gateway) carry(ctx context.Context, e *endpoint, s *session, client *net.TCPConn) (refused, failed bool) {
	defer func() { _ = client.Close() }()
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	server, err := g.dial(dialCtx, s.route)
	cancel()
	if ctx.Err() == nil {
		g.checked(e, s.route, err)
	}
	if err != nil {
		return false, true
	}
	defer func() { _ = server.Close() }()
	g.mu.Lock()
	s.seen.Server = addrPort(server.LocalAddr())
	g.mu.Unlock()
	// Closing both ends is what interrupts reads and writes in progress.
	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = server.Close()
	})
	defer stop()

	if g.RequireTLS || !server.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() {
		if err := encrypted(client, server, s); err != nil {
			if errors.Is(err, errPlain) {
				g.Log.Warn("refused a connection without TLS", "endpoint", s.route.ID, "client", client.RemoteAddr().String())
			}
			return errors.Is(err, errPlain), false
		}
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		pass(server, client, &s.in)
	}()
	pass(client, server, &s.out)
	// The server hung up, so nothing the client still sends has a reader.
	_ = client.CloseRead()
	_ = server.Close()
	<-copied
	return false, false
}

// pass copies until from ends, and then tells to that nothing more comes. If
// to is broken, from is told to stop as well.
func pass(to, from *net.TCPConn, count *atomic.Int64) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			written, writeErr := to.Write(buffer[:n])
			count.Add(int64(written))
			if writeErr != nil {
				_ = from.Close()
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_ = to.Close()
				return
			}
			_ = to.CloseWrite()
			return
		}
	}
}

// What a PostgreSQL client can send first instead of a login.
const (
	cancelRequest = 80877102
	sslRequest    = 80877103
	gssRequest    = 80877104
	tlsHandshake  = 0x16 // TLS without asking first, from PostgreSQL 17 on
)

var errPlain = errors.New("the session is not encrypted")

// encrypted passes the first messages on and returns nil once both sides have
// agreed to encrypt. Requests to cancel a query are passed on as they are:
// older clients cannot encrypt them, and they hold no password or data.
func encrypted(client, server *net.TCPConn, s *session) error {
	deadline := time.Now().Add(handshakeTimeout)
	if err := errors.Join(client.SetDeadline(deadline), server.SetDeadline(deadline)); err != nil {
		return err
	}
	first, answer := make([]byte, 8), make([]byte, 1)
	for range 2 { // GSSAPI encryption may be offered and declined before TLS
		if _, err := io.ReadFull(client, first); err != nil {
			return err
		}
		code := binary.BigEndian.Uint32(first[4:])
		if first[0] != tlsHandshake && code != cancelRequest && code != sslRequest && code != gssRequest {
			return errPlain
		}
		n, err := server.Write(first)
		s.in.Add(int64(n))
		if err != nil {
			return err
		}
		if first[0] == tlsHandshake || code == cancelRequest {
			return errors.Join(client.SetDeadline(time.Time{}), server.SetDeadline(time.Time{}))
		}
		if _, err := io.ReadFull(server, answer); err != nil {
			return err
		}
		if answer[0] != 'S' && answer[0] != 'G' && code == sslRequest {
			return errPlain // the client would go on without TLS
		}
		n, err = client.Write(answer)
		s.out.Add(int64(n))
		if err != nil {
			return err
		}
		if answer[0] == 'S' || answer[0] == 'G' {
			return errors.Join(client.SetDeadline(time.Time{}), server.SetDeadline(time.Time{}))
		}
	}
	return errPlain
}
