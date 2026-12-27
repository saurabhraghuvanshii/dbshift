package gateway

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// server greets every connection with its name and then returns what it gets.
func server(t *testing.T, name string) int {
	t.Helper()
	return serve(t, func(conn *net.TCPConn) {
		_, _ = io.WriteString(conn, name+"\n")
		_, _ = io.Copy(conn, conn)
	})
}

func serve(t *testing.T, handle func(*net.TCPConn)) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				handle(conn.(*net.TCPConn))
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port
}

func config(t *testing.T) Config {
	t.Helper()
	policy, err := destination.Parse("127.0.0.1/32:1024-65535")
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Log: slog.New(slog.DiscardHandler), StateDir: t.TempDir(), ListenHost: "127.0.0.1", Ports: Ports{1024, 65535},
		Policy: policy, Probe: 20 * time.Millisecond,
	}
}

// run starts a gateway and returns a function that stops it.
func run(t *testing.T, cfg Config) (g *Gateway, stop func()) {
	t.Helper()
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return g, stop
}

func apply(t *testing.T, g *Gateway, route Route) {
	t.Helper()
	if err := g.Apply(t.Context(), route); err != nil {
		t.Fatalf("epoch %d: %v", route.Epoch, err)
	}
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var known *Error
	if !errors.As(err, &known) || known.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func dial(t *testing.T, port int) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTCP("tcp", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	return conn
}

// greeting returns the name of the server behind a port, or "".
func greeting(conn net.Conn) string {
	line, _ := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(line)
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("never %s", what)
}

func only(t *testing.T, g *Gateway) EndpointStatus {
	t.Helper()
	status := g.Status()
	if len(status.Endpoints) != 1 {
		t.Fatalf("%d endpoints", len(status.Endpoints))
	}
	return status.Endpoints[0]
}

func TestOnlyNewerRoutesApply(t *testing.T) {
	g, _ := run(t, config(t))
	first := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 5}
	second := first
	second.Port, second.Epoch = server(t, "two"), 6
	apply(t, g, first)
	apply(t, g, first) // a repeated command is harmless
	apply(t, g, second)
	assertCode(t, g.Apply(t.Context(), first), Stale)
	conflicting := first
	conflicting.Epoch = 6
	assertCode(t, g.Apply(t.Context(), conflicting), Conflict)
	if name := greeting(dial(t, first.Listen)); name != "two" {
		t.Fatalf("reached %q", name)
	}

	for name, change := range map[string]func(*Route){
		"no ID": func(r *Route) { r.ID = "" }, "no epoch": func(r *Route) { r.Epoch = 0 }, "state": func(r *Route) { r.State = "half" },
		"port": func(r *Route) { r.Listen = 80 }, "no server": func(r *Route) { r.Host = "" },
		"port of another endpoint": func(r *Route) { r.ID = "b" },
	} {
		route := second
		route.Epoch = 7
		change(&route)
		t.Run(name, func(t *testing.T) { assertCode(t, g.Apply(t.Context(), route), Refused) })
	}
	if got := only(t, g).Route; got != second {
		t.Fatalf("route is now %+v", got)
	}
}

func TestRestartKeepsRoutes(t *testing.T) {
	cfg := config(t)
	g, stop := run(t, cfg)
	kept := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 3}
	gone := Route{ID: "b", Name: "old", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: kept.Port, Epoch: 1}
	apply(t, g, kept)
	apply(t, g, gone)
	removed := gone
	removed.State, removed.Epoch = Removed, 2
	apply(t, g, removed)

	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "another gateway") {
		t.Fatalf("a second gateway with the same routes: %v", err)
	}
	stop()
	if err := g.Apply(t.Context(), kept); err == nil {
		t.Fatal("a stopped gateway accepted a route")
	}
	g, stop = run(t, cfg)
	if name := greeting(dial(t, kept.Listen)); name != "one" {
		t.Fatalf("reached %q", name)
	}
	older := kept
	older.Epoch = 2
	assertCode(t, g.Apply(t.Context(), older), Stale)
	assertCode(t, g.Apply(t.Context(), gone), Stale) // a late command does not revive it
	if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", gone.Listen)); err == nil {
		_ = conn.Close()
		t.Fatal("a removed endpoint still listens")
	}
	stop()

	for name, content := range map[string]string{
		"cut off": "[{", "no epoch": `[{"id":"a","listen":2000,"state":"open","host":"h","port":1}]`,
		"twice": `[{"id":"a","listen":2000,"state":"open","host":"h","port":1,"epoch":1},{"id":"a","listen":2001,"state":"open","host":"h","port":1,"epoch":2}]`,
	} {
		if err := os.WriteFile(filepath.Join(cfg.StateDir, "routes.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: a gateway started with routes it cannot trust", name)
		}
	}
}

// Whoever is told that a route applies may rely on it that no connection of
// an earlier route is left, whatever applications do in the meantime.
func TestNoSessionOutlivesItsRoute(t *testing.T) {
	g, _ := run(t, config(t))
	names := []string{"one", "two"}
	ports := []int{server(t, "one"), server(t, "two")}
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: ports[0], Epoch: 1}
	apply(t, g, route)
	for range 30 {
		old := dial(t, route.Listen)
		if name := greeting(old); name != names[(route.Epoch-1)%2] {
			t.Fatalf("epoch %d reached %q", route.Epoch, name)
		}
		during := make([]*net.TCPConn, 8)
		var wg sync.WaitGroup
		for i := range during {
			wg.Go(func() {
				during[i], _ = net.DialTCP("tcp", nil, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: route.Listen})
			})
		}
		route.Epoch++
		route.Port = ports[(route.Epoch-1)%2]
		apply(t, g, route)
		g.mu.Lock()
		for s := range g.endpoints["a"].sessions {
			if s.route.Port != route.Port {
				t.Error("a session of the earlier route is left")
			}
		}
		g.mu.Unlock()
		if _, err := old.Read(make([]byte, 1)); err == nil {
			t.Fatal("the earlier connection still works")
		}
		wg.Wait()
		for _, conn := range during {
			if conn != nil {
				_ = conn.Close()
			}
		}
	}
	// An address that stays the same leaves connections alone.
	conn := dial(t, route.Listen)
	greeting(conn)
	route.Epoch++
	route.Name = "renamed"
	apply(t, g, route)
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Fatalf("a connection to the same server was ended: %v", err)
	}
}

func TestClosedEndpointKeepsItsPort(t *testing.T) {
	g, _ := run(t, config(t))
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1}
	apply(t, g, route)
	before := dial(t, route.Listen)
	greeting(before)
	route.State, route.Epoch = Closed, 2
	apply(t, g, route)
	if _, err := before.Read(make([]byte, 1)); err == nil {
		t.Fatal("a connection survived closing")
	}
	if name := greeting(dial(t, route.Listen)); name != "" {
		t.Fatalf("a closed endpoint reached %q", name)
	}
	if s := only(t, g); s.Refused != 1 || s.Active != 0 || !s.Listening {
		t.Fatalf("%+v", s)
	}
	route.State, route.Epoch = Open, 3
	apply(t, g, route)
	if name := greeting(dial(t, route.Listen)); name != "one" {
		t.Fatalf("reached %q", name)
	}
}

func TestAccounting(t *testing.T) {
	cfg := config(t)
	cfg.MaxSessions = 1
	g, _ := run(t, cfg)
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1}
	if g.Ready() == "" {
		t.Error("ready without routes")
	}
	apply(t, g, route)
	conn := dial(t, route.Listen)
	greeting(conn)
	if name := greeting(dial(t, route.Listen)); name != "" {
		t.Error("the limit was exceeded")
	}
	if s := only(t, g); s.Active != 1 || s.Total != 1 || s.Refused != 1 || s.BytesOut != 4 {
		t.Errorf("%+v", s)
	}
	// Whoever stops sending must still get the whole answer.
	sent := strings.Repeat("0123456789", 1<<17)
	go func() { _, _ = io.WriteString(conn, sent); _ = conn.CloseWrite() }()
	if got, err := io.ReadAll(conn); err != nil || string(got) != sent {
		t.Fatalf("%d of %d bytes: %v", len(got), len(sent), err)
	}
	eventually(t, "idle", func() bool { return only(t, g).Active == 0 })
	if s := only(t, g); s.BytesIn != int64(len(sent)) || s.BytesOut != int64(len(sent))+4 {
		t.Errorf("%+v", s)
	}
	eventually(t, "ready", func() bool { s := only(t, g); return s.Reachable != nil && *s.Reachable && g.Ready() == "" })

	route.Port, route.Epoch = freePort(t), 2
	apply(t, g, route)
	if name := greeting(dial(t, route.Listen)); name != "" {
		t.Errorf("reached %q", name)
	}
	eventually(t, "unreachable", func() bool { s := only(t, g); return s.Failed == 1 && s.Problem != "" && g.Ready() != "" })
}

func TestDestinationsAreLimited(t *testing.T) {
	cfg := config(t)
	cfg.Policy, _ = destination.Parse("192.0.2.1/32:5432")
	g, _ := run(t, cfg)
	apply(t, g, Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1})
	if name := greeting(dial(t, only(t, g).Route.Listen)); name != "" {
		t.Fatalf("reached %q", name)
	}
	eventually(t, "blocked", func() bool { return strings.Contains(only(t, g).Problem, "allowlist") })
}

func TestPortInUse(t *testing.T) {
	cfg := config(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	route := Route{ID: "a", Name: "app", Listen: blocker.Addr().(*net.TCPAddr).Port, State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1}
	g, stop := run(t, cfg)
	assertCode(t, g.Apply(t.Context(), route), Refused)
	if len(g.Status().Endpoints) != 0 {
		t.Fatal("a refused route was kept")
	}
	_ = blocker.Close()
	apply(t, g, route)
	stop()

	// After a restart, a port that is taken is tried again.
	if blocker, err = net.Listen("tcp", blocker.Addr().String()); err != nil {
		t.Fatal(err)
	}
	g, _ = run(t, cfg)
	if s := only(t, g); s.Listening || s.Problem == "" || !strings.Contains(g.Ready(), "cannot listen") {
		t.Fatalf("%+v", s)
	}
	_ = blocker.Close()
	eventually(t, "listening", func() bool { return only(t, g).Listening })
}

func request(code uint32) string {
	return string(binary.BigEndian.AppendUint32([]byte{0, 0, 0, 8}, code))
}

func TestPlainSessionsAreRefused(t *testing.T) {
	const login = "\x00\x00\x00\x08\x00\x03\x00\x00"
	for name, c := range map[string]struct {
		answers string // of the server, one for each request
		sends   []string
		reaches string // what the server gets
		client  string // what the client gets
	}{
		"no TLS":                  {"", []string{login}, "", ""},
		"server without TLS":      {"N", []string{request(sslRequest), login}, request(sslRequest), ""},
		"TLS":                     {"S", []string{request(sslRequest), "hello"}, request(sslRequest) + "hello", "S"},
		"TLS at once":             {"", []string{"\x16\x03\x01\x00\x05hello"}, "\x16\x03\x01\x00\x05hello", ""},
		"GSS, then TLS":           {"NS", []string{request(gssRequest), request(sslRequest), "hello"}, request(gssRequest) + request(sslRequest) + "hello", "NS"},
		"GSS declined, then none": {"N", []string{request(gssRequest), login}, request(gssRequest), "N"},
		"cancel":                  {"", []string{request(cancelRequest) + "12345678"}, request(cancelRequest) + "12345678", ""},
	} {
		t.Run(name, func(t *testing.T) {
			reached := make(chan string, 1)
			port := serve(t, func(conn *net.TCPConn) {
				var got []byte
				buffer := make([]byte, 8)
				for i := range len(c.answers) {
					if _, err := io.ReadFull(conn, buffer); err != nil {
						return // the gateway checks whether the server is there
					}
					got = append(got, buffer...)
					_, _ = conn.Write([]byte{c.answers[i]})
				}
				rest, _ := io.ReadAll(conn)
				if got = append(got, rest...); len(got) > 0 {
					reached <- string(got)
				}
			})
			cfg := config(t)
			cfg.RequireTLS = true
			g, _ := run(t, cfg)
			route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: port, Epoch: 1}
			apply(t, g, route)
			conn := dial(t, route.Listen)
			var got []byte
			for i, message := range c.sends {
				_, _ = io.WriteString(conn, message)
				if i < len(c.client) {
					answer := make([]byte, 1)
					_, _ = io.ReadFull(conn, answer)
					got = append(got, answer...)
				}
			}
			_ = conn.CloseWrite()
			rest, _ := io.ReadAll(conn)
			if got = append(got, rest...); string(got) != c.client {
				t.Errorf("client got %q, want %q", got, c.client)
			}
			eventually(t, "idle", func() bool { return only(t, g).Active == 0 })
			if c.reaches == "" {
				select {
				case got := <-reached:
					t.Errorf("the server got %q", got)
				case <-time.After(50 * time.Millisecond):
				}
			} else if got := <-reached; got != c.reaches {
				t.Errorf("server got %q, want %q", got, c.reaches)
			}
		})
	}
}

func TestControlNeedsTheToken(t *testing.T) {
	g, _ := run(t, config(t))
	const token = "0123456789abcdef0123456789abcdef"
	control := httptest.NewServer(g.Handler(token))
	defer control.Close()
	address, _ := url.Parse(control.URL)
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Closed, Host: "127.0.0.1", Port: 5432, Epoch: 2}
	for _, wrong := range []string{"", token[1:], token + "x"} {
		client := Client{URL: address, Token: wrong}
		if _, err := client.Apply(t.Context(), route); err == nil {
			t.Errorf("token %q may change routes", wrong)
		}
		if _, err := client.Sessions(t.Context()); err == nil {
			t.Errorf("token %q may see who is connected", wrong)
		}
		if _, err := client.Status(t.Context()); err == nil {
			t.Errorf("token %q may read routes", wrong)
		}
	}
	client := Client{URL: address, Token: token}
	status, err := client.Apply(t.Context(), route)
	if err != nil || len(status.Endpoints) != 1 || status.Endpoints[0].Route != route {
		t.Fatalf("%+v %v", status, err)
	}
	route.Epoch = 1
	_, err = client.Apply(t.Context(), route)
	assertCode(t, err, Stale)
}

func TestParsePorts(t *testing.T) {
	if ports, err := ParsePorts("6432-6441"); err != nil || !ports.Contain(6432) || !ports.Contain(6441) || ports.Contain(6442) {
		t.Errorf("%v %v", ports, err)
	}
	for _, text := range []string{"", "6432", "6441-6432", "80-90", "6432-70000", "a-b"} {
		if _, err := ParsePorts(text); err == nil {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestDrainLetsConnectionsFinish(t *testing.T) {
	g, _ := run(t, config(t))
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1}
	apply(t, g, route)
	quick, slow := dial(t, route.Listen), dial(t, route.Listen)
	greeting(quick)
	greeting(slow)

	route.State, route.Epoch, route.Drain = Closed, 2, 1
	started := time.Now()
	assertCode(t, g.Apply(t.Context(), route), Pending)
	if name := greeting(dial(t, route.Listen)); name != "" {
		t.Errorf("a draining endpoint let %q in", name)
	}
	if _, err := io.WriteString(quick, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(quick, make([]byte, 1)); err != nil {
		t.Errorf("a draining connection was cut: %v", err)
	}
	_ = quick.Close()
	eventually(t, "down to one", func() bool { return only(t, g).Active == 1 })
	assertCode(t, g.Apply(t.Context(), route), Pending)
	_, err := slow.Read(make([]byte, 1))
	if took := time.Since(started); err == nil || took < 900*time.Millisecond || took > 3*time.Second {
		t.Errorf("the last connection ended after %v: %v", took, err)
	}
	apply(t, g, route) // now it is confirmed

	// Opening again keeps connections that were still draining.
	route.State, route.Epoch, route.Drain = Open, 3, 0
	apply(t, g, route)
	kept := dial(t, route.Listen)
	greeting(kept)
	route.State, route.Epoch, route.Drain = Closed, 4, 1
	assertCode(t, g.Apply(t.Context(), route), Pending)
	route.State, route.Epoch, route.Drain = Open, 5, 0
	apply(t, g, route)
	time.Sleep(1200 * time.Millisecond)
	if _, err := io.WriteString(kept, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(kept, make([]byte, 1)); err != nil {
		t.Errorf("a connection was cut after the endpoint was opened again: %v", err)
	}
	// Another server cannot have the connections of this one, drain or not.
	route.Port, route.Epoch = server(t, "two"), 6
	apply(t, g, route)
	if n := only(t, g).Active; n != 0 {
		t.Errorf("%d connections of the earlier server are left", n)
	}
}

func TestBrokenServerIsNotTriedByEveryone(t *testing.T) {
	cfg := config(t)
	cfg.Probe = time.Hour // only the first check, and those of a broken server
	g, _ := run(t, cfg)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Epoch: 1}
	_ = listener.Close()
	apply(t, g, route)
	eventually(t, "checked", func() bool { return only(t, g).CheckedAt != nil })
	for range breakAfter + 3 {
		if name := greeting(dial(t, route.Listen)); name != "" {
			t.Fatalf("reached %q", name)
		}
	}
	s := only(t, g)
	if !s.Broken || s.Failed > breakAfter || s.Refused == 0 {
		t.Errorf("%+v", s)
	}
	if listener, err = net.Listen("tcp", address); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	eventually(t, "tried again", func() bool { return !only(t, g).Broken })
}

func TestEndpointHasItsOwnLimit(t *testing.T) {
	g, _ := run(t, config(t))
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: server(t, "one"), Epoch: 1, MaxConnections: 2}
	apply(t, g, route)
	for i, want := range []string{"one", "one", ""} {
		if name := greeting(dial(t, route.Listen)); name != want {
			t.Errorf("connection %d reached %q", i+1, name)
		}
	}
	route.MaxConnections, route.Epoch = 1, 2
	apply(t, g, route)
	if s := only(t, g); s.Active != 2 {
		t.Errorf("a lower limit cut connections: %+v", s)
	}
}

func TestOnlySafePoolersAreUsed(t *testing.T) {
	cfg := config(t)
	for version, usable := range map[string]bool{"1.26.2": true, "1.27.0": true, "2.0.0": true, "1.26.1": false, "1.25.9": false, "x": false} {
		cfg.PgBouncer = filepath.Join(t.TempDir(), "pgbouncer")
		if err := os.WriteFile(cfg.PgBouncer, []byte("#!/bin/sh\necho 'PgBouncer "+version+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if p := checkPooler(cfg); (p.Problem == "") != usable {
			t.Errorf("%s: %+v", version, p)
		}
	}
}

func TestPoolSettingsAreChecked(t *testing.T) {
	good := Pool{Listen: 2001, Mode: TransactionMode, Size: 5, MaxClients: 50, Wait: 10, Database: "shop", User: "look_up", Secret: "1", Password: `a"b`}
	if err := good.check(Ports{2000, 2010}, 2000); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Pool){
		"port of the endpoint": func(p *Pool) { p.Listen = 2000 }, "port outside": func(p *Pool) { p.Listen = 3000 },
		"mode": func(p *Pool) { p.Mode = "statement" }, "size": func(p *Pool) { p.Size = 0 }, "clients": func(p *Pool) { p.MaxClients = 0 },
		"wait": func(p *Pool) { p.Wait = 0 }, "no password": func(p *Pool) { p.Password = "" },
		"line in the database": func(p *Pool) { p.Database = "a\nadmin_users = a" }, "space in the user": func(p *Pool) { p.User = "a b" },
		"the console": func(p *Pool) { p.Database = "pgbouncer" }, "line in the password": func(p *Pool) { p.Password = "a\nb" },
	} {
		p := good
		change(&p)
		if p.check(Ports{2000, 2010}, 2000) == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	g, _ := run(t, config(t)) // which has no PgBouncer
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: 1, Epoch: 1, Pool: good}
	route.Pool.Listen = freePort(t)
	assertCode(t, g.Apply(t.Context(), route), Refused)
	if strings.Contains(fmt.Sprint(route.Redacted()), good.Password) {
		t.Error("the password is still in a redacted route")
	}
}

func TestSessionsAreListedWithBothSides(t *testing.T) {
	seen := make(chan string, 4)
	port := serve(t, func(conn *net.TCPConn) {
		if first, _ := io.ReadAll(io.LimitReader(conn, 1)); len(first) > 0 { // not a check of the server
			seen <- conn.RemoteAddr().String()
			_, _ = io.Copy(io.Discard, conn)
		}
	})
	g, _ := run(t, config(t))
	route := Route{ID: "a", Name: "app", Listen: freePort(t), State: Open, Host: "127.0.0.1", Port: port, Epoch: 1}
	apply(t, g, route)
	conn := dial(t, route.Listen)
	_, _ = io.WriteString(conn, "x")
	server := <-seen
	got := g.Sessions().Sessions
	if len(got) != 1 || got[0].Endpoint != "a" || got[0].Ended != nil || got[0].Pool ||
		got[0].Client.String() != conn.LocalAddr().String() || got[0].Server.String() != server {
		t.Fatalf("got %+v, want client %s and server side %s", got, conn.LocalAddr(), server)
	}
	_ = conn.Close()
	eventually(t, "the session is listed as ended", func() bool {
		got := g.Sessions().Sessions
		return len(got) == 1 && got[0].Ended != nil && got[0].Server.String() == server
	})

	// It forgets the oldest instead of growing without limit, and says so.
	g.mu.Lock()
	for range maxRemember {
		g.ended(got[0])
	}
	g.mu.Unlock()
	if now := g.Sessions(); len(now.Sessions) != maxRemember || !now.Truncated {
		t.Errorf("%d sessions, truncated %v", len(now.Sessions), now.Truncated)
	}
	g.mu.Lock()
	old := time.Now().Add(-2 * remember)
	for i := range g.past {
		g.past[i].Ended = &old
	}
	g.forgot = old
	g.mu.Unlock()
	if now := g.Sessions(); len(now.Sessions) != 0 || now.Truncated {
		t.Errorf("old sessions are still listed: %d", len(now.Sessions))
	}
}
