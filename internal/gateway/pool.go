package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// oldestPgBouncer is the first release without the security problems that were
// fixed in December 2026. Some of them let people sign in without a password.
var oldestPgBouncer = [3]int{1, 26, 2}

var versionLine = regexp.MustCompile(`(?m)^PgBouncer (\d+)\.(\d+)\.(\d+)$`)

func checkPooler(cfg Config) Pooler {
	if cfg.PgBouncer == "" {
		return Pooler{Problem: "This gateway has no PgBouncer, so endpoints cannot have pools."}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, cfg.PgBouncer, "-V").Output()
	found := versionLine.FindSubmatch(out)
	if err != nil || found == nil {
		cfg.Log.Error("cannot use PgBouncer", "path", cfg.PgBouncer, "error", err)
		return Pooler{Problem: "The gateway could not run PgBouncer. Its log has the details."}
	}
	var version [3]int
	for i := range version {
		version[i], _ = strconv.Atoi(string(found[i+1]))
	}
	p := Pooler{Version: fmt.Sprintf("%d.%d.%d", version[0], version[1], version[2])}
	for i, part := range version {
		if part > oldestPgBouncer[i] {
			break
		}
		if part < oldestPgBouncer[i] {
			p.Problem = "PgBouncer " + p.Version + " has known security problems. Install 1.26.2 or newer."
			break
		}
	}
	return p
}

// poolProblem explains why the gateway cannot run a route's pool, or returns "".
func (g *Gateway) poolProblem(route Route) string {
	switch {
	case g.pooler.Problem != "":
		return g.pooler.Problem
	case g.RequireTLS && g.PoolCert == "":
		return "Pools need a certificate, because applications reach this gateway over a network. Set DBSHIFT_POOL_CERT_FILE."
	case route.Pool.TLS && !validName(g.Name):
		return "Pools need the gateway's name to verify the server. Set DBSHIFT_GATEWAY_HOST for the gateway too."
	}
	return ""
}

// systemCAs is where this Linux keeps the certificates it trusts.
func systemCAs() string {
	for _, path := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/cert.pem"} {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return "/etc/ssl/certs/ca-certificates.crt"
}

func validName(name string) bool {
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	return name != "" && strings.Trim(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz0123456789.-") == ""
}

// pool keeps one PgBouncer in the state that the route asks for. Each has a
// process of its own, so that none can hold up or bring down another.
type pool struct {
	g    *Gateway
	dir  string // for its settings, which include a password
	kick chan struct{}

	mu          sync.Mutex
	route       Route
	retired     bool // the process has to go
	status      PoolStatus
	changed     chan struct{}                // closed when status changes
	servers     map[netip.AddrPort]time.Time // PgBouncer's side of its connections, and when it last had them
	clients     map[poolClientKey]PoolClient
	serversRead time.Time

	// Used only by run.
	process     *process
	written     string // the settings that the process has
	clientsRead time.Time
}

// process is a running PgBouncer.
type process struct {
	cmd     *exec.Cmd
	port    int
	sockets string // directory of the socket for commands
	exited  chan struct{}
}

func (g *Gateway) newPool(route Route) *pool {
	p := &pool{
		g: g, dir: filepath.Join(g.StateDir, "pools", route.ID), kick: make(chan struct{}, 1),
		route: route, changed: make(chan struct{}),
		servers: map[netip.AddrPort]time.Time{}, clients: map[poolClientKey]PoolClient{},
	}
	g.working.Go(p.run)
	return p
}

// follow makes the pool work for a route. A retired pool stops its process,
// but comes back if a later route wants it.
func (p *pool) follow(route Route, retired bool) {
	p.mu.Lock()
	p.route, p.retired = route, retired
	p.mu.Unlock()
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (p *pool) current() *PoolStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	status := p.status
	return &status
}

// settled waits until the pool works for an epoch. It returns what is in the
// way if that takes too long.
func (p *pool) settled(ctx context.Context, epoch int64) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		p.mu.Lock()
		status, changed := p.status, p.changed
		p.mu.Unlock()
		if status.Epoch >= epoch && status.Problem == "" {
			return ""
		}
		select {
		case <-changed:
		case <-ctx.Done():
			if status.Problem != "" {
				return status.Problem
			}
			return "The pool is not ready yet."
		}
	}
}

// run works until the gateway stops.
func (p *pool) run() {
	defer p.stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		p.mu.Lock()
		route, retired, before := p.route, p.retired, p.status
		p.mu.Unlock()
		p.g.mu.Lock()
		stopped := p.g.stopped
		p.g.mu.Unlock()
		if stopped {
			return
		}
		status := PoolStatus{Epoch: route.Epoch}
		var err error
		if retired {
			p.stop()
			err = os.RemoveAll(p.dir)
		} else if status, err = p.step(route); err != nil {
			status.Epoch = before.Epoch
		}
		if err != nil {
			var known *Error
			status.Problem = "The pool does not work. The gateway's log has the details."
			if errors.As(err, &known) {
				status.Problem = known.Message
			}
			if before.Problem != status.Problem {
				p.g.Log.Error("pool", "endpoint", route.ID, "error", err)
			}
		}
		p.mu.Lock()
		p.status = status
		close(p.changed)
		p.changed = make(chan struct{})
		p.mu.Unlock()
		var exited chan struct{}
		if p.process != nil {
			exited = p.process.exited
		}
		tick := ticker.C
		if retired && err == nil {
			tick = nil // nothing to look after
		}
		select {
		case <-p.kick:
		case <-tick:
		case <-exited:
			p.g.Log.Error("PgBouncer ended by itself", "endpoint", route.ID, "state", p.process.cmd.ProcessState.String())
			p.stop()
			<-ticker.C // not faster than once a second
		}
	}
}

// step brings the process to the state of the route and reads its numbers.
func (p *pool) step(route Route) (PoolStatus, error) {
	status := PoolStatus{Epoch: route.Epoch}
	if problem := p.g.poolProblem(route); problem != "" {
		p.stop()
		return status, &Error{Message: problem}
	}
	if p.process != nil && p.process.port != route.Pool.Listen {
		p.stop()
	}
	if p.process == nil {
		if err := p.start(route); err != nil {
			p.stop()
			return status, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	console, err := p.console(ctx)
	if err != nil {
		return status, err
	}
	defer func() { _ = console.Close(context.Background()) }()

	settings := p.settings(route, p.process.sockets)
	if settings != p.written {
		if err := p.write(route, settings); err != nil {
			return status, err
		}
		if _, err := ask(ctx, console, "RELOAD"); err != nil {
			return status, err
		}
		p.written = settings
	}
	if err := p.setPaused(ctx, console, route, route.State == Closed); err != nil {
		return status, err
	}
	status.Paused = route.State == Closed
	if err := read(ctx, console, &status); err != nil {
		return status, err
	}
	return status, p.readPeople(ctx, console, route.ID)
}

// setPaused pauses or resumes, if that is not the state already. PAUSE works
// at once but answers only when no server connection is left, and never if
// someone resumes in the meantime. So its answer is not waited for.
func (p *pool) setPaused(ctx context.Context, console *pgconn.PgConn, route Route, want bool) error {
	paused := func() (bool, error) {
		rows, err := ask(ctx, console, "SHOW DATABASES")
		for _, row := range rows {
			if row["name"] == route.Pool.Database {
				return row["paused"] == "1", err
			}
		}
		return false, errors.Join(err, errors.New("PgBouncer does not know the database"))
	}
	is, err := paused()
	if err != nil || is == want {
		return err
	}
	if !want {
		_, err := ask(ctx, console, "RESUME "+quoted(route.Pool.Database))
		return err
	}
	pausing, err := p.console(ctx)
	if err != nil {
		return err
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	_, _ = ask(short, pausing, "PAUSE "+quoted(route.Pool.Database))
	cancel()
	_ = pausing.Close(context.Background())
	if is, err = paused(); err == nil && !is {
		err = errors.New("PgBouncer did not pause")
	}
	return err
}

func quoted(name string) string { return `"` + name + `"` }

// settings returns PgBouncer's configuration. Names were checked, so that none
// can add a line.
func (p *pool) settings(route Route, sockets string) string {
	host := p.g.ListenHost
	server := "disable"
	if route.Pool.TLS {
		host, server = p.g.Name, "verify-full"
	}
	client := "disable"
	if p.g.PoolCert != "" {
		client = "allow"
	}
	if p.g.RequireTLS {
		client = "require"
	}
	lines := []string{
		"[databases]",
		fmt.Sprintf("%s = host=%s port=%d dbname=%[1]s", route.Pool.Database, host, route.Listen),
		"[pgbouncer]",
		"listen_addr = " + p.g.ListenHost,
		"listen_port = " + strconv.Itoa(route.Pool.Listen),
		"unix_socket_dir = " + sockets,
		"unix_socket_mode = 0700",
		"auth_type = scram-sha-256",
		"auth_file = " + filepath.Join(p.dir, "users.txt"),
		"auth_user = " + route.Pool.User,
		"auth_query = SELECT name, hash FROM " + LookupFunction + "($1)",
		"pool_mode = " + route.Pool.Mode,
		"default_pool_size = " + strconv.Itoa(route.Pool.Size),
		// One more, for looking up passwords. Otherwise each sign-in would push
		// out a connection that applications use.
		"max_db_connections = " + strconv.Itoa(route.Pool.Size+1),
		"max_client_conn = " + strconv.Itoa(route.Pool.MaxClients),
		"query_wait_timeout = " + strconv.Itoa(route.Pool.Wait),
		// The gateway already waits between attempts to reach a server that
		// does not answer.
		"server_login_retry = 1",
		"server_connect_timeout = 10",
		// JDBC sends it. It changes nothing on supported versions.
		"ignore_startup_parameters = extra_float_digits",
		"client_tls_sslmode = " + client,
		"server_tls_sslmode = " + server,
		"log_connections = 0",
		"log_disconnections = 0",
		"log_stats = 0",
	}
	if p.g.PoolCert != "" {
		lines = append(lines, "client_tls_cert_file = "+p.g.PoolCert, "client_tls_key_file = "+p.g.PoolKey)
	}
	if route.Pool.TLS && route.Pool.CA != "" {
		lines = append(lines, "server_tls_ca_file = "+filepath.Join(p.dir, "ca.crt"))
	} else if route.Pool.TLS {
		lines = append(lines, "server_tls_ca_file = "+systemCAs())
	}
	// The files' contents are not part of this text, but a change must be seen.
	return strings.Join(lines, "\n") + fmt.Sprintf("\n; password %s, CA %x\n", route.Pool.Secret, sha256.Sum256([]byte(route.Pool.CA)))
}

func (p *pool) write(route Route, settings string) error {
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return err
	}
	password := strings.ReplaceAll(route.Pool.Password, `"`, `""`)
	for name, content := range map[string]string{
		"users.txt": fmt.Sprintf("%q \"%s\"\n", route.Pool.User, password), "ca.crt": route.Pool.CA, "pgbouncer.ini": settings,
	} {
		if err := os.WriteFile(filepath.Join(p.dir, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (p *pool) start(route Route) error {
	address := net.JoinHostPort(p.g.ListenHost, strconv.Itoa(route.Pool.Listen))
	// PgBouncer would start without the port and only mention it in its log.
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return &Error{Message: "The pool cannot listen on its port. Another program may use it.", Err: err}
	}
	_ = listener.Close()
	// The path of a socket must be short, which the state directory may not be.
	sockets, err := os.MkdirTemp("", "dbshift-pool-")
	if err != nil {
		return err
	}
	settings := p.settings(route, sockets)
	if err := p.write(route, settings); err != nil {
		_ = os.RemoveAll(sockets)
		return err
	}
	cmd := exec.Command(p.g.PgBouncer, filepath.Join(p.dir, "pgbouncer.ini"))
	cmd.Env = []string{}
	cmd.Dir = "/"
	// If the gateway is killed, the next one needs the port.
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	output, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(sockets)
		return err
	}
	started := make(chan error)
	process := &process{cmd: cmd, port: route.Pool.Listen, sockets: sockets, exited: make(chan struct{})}
	go func() {
		// Linux sends the signal above when this thread ends, not the program.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err != nil {
			return
		}
		p.log(route.ID, output)
		_ = cmd.Wait()
		close(process.exited)
	}()
	if err := <-started; err != nil {
		_ = os.RemoveAll(sockets)
		return err
	}
	p.process, p.written = process, settings

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		console, err := p.console(ctx)
		if err == nil {
			return console.Close(ctx)
		}
		select {
		case <-process.exited:
			return errors.New("PgBouncer ended while it started")
		case <-ctx.Done():
			return err
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// log passes on what PgBouncer writes. It has no passwords or queries.
func (p *pool) log(id string, output io.Reader) {
	lines := bufio.NewScanner(output)
	for lines.Scan() {
		p.g.Log.Info("pgbouncer", "endpoint", id, "message", lines.Text())
	}
	_, _ = io.Copy(io.Discard, output) // after a line that is too long
}

func (p *pool) stop() {
	if p.process == nil {
		return
	}
	_ = p.process.cmd.Process.Signal(syscall.SIGQUIT) // at once
	select {
	case <-p.process.exited:
	case <-time.After(3 * time.Second):
		_ = p.process.cmd.Process.Kill()
		<-p.process.exited
	}
	_ = os.RemoveAll(p.process.sockets)
	p.process, p.written = nil, ""
}

// console connects for commands. PgBouncer lets in whoever runs as the same
// user, without a password.
func (p *pool) console(ctx context.Context) (*pgconn.PgConn, error) {
	process := p.process
	if process == nil {
		return nil, errors.New("PgBouncer is not running")
	}
	cfg, err := pgconn.ParseConfig(fmt.Sprintf("host=%s port=%d user=pgbouncer dbname=pgbouncer sslmode=disable target_session_attrs=any", process.sockets, process.port))
	if err != nil {
		return nil, err
	}
	return pgconn.ConnectConfig(ctx, cfg)
}

// ask runs a command and returns rows by column name.
func ask(ctx context.Context, console *pgconn.PgConn, command string) ([]map[string]string, error) {
	results, err := console.Exec(ctx, command).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", command, err)
	}
	var rows []map[string]string
	for _, result := range results {
		for _, values := range result.Rows {
			row := map[string]string{}
			for i, field := range result.FieldDescriptions {
				row[field.Name] = string(values[i])
			}
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func read(ctx context.Context, console *pgconn.PgConn, status *PoolStatus) error {
	pools, err := ask(ctx, console, "SHOW POOLS")
	if err != nil {
		return err
	}
	number := func(row map[string]string, name string) int64 {
		n, _ := strconv.ParseInt(row[name], 10, 64)
		return n
	}
	for _, row := range pools {
		if row["database"] == "pgbouncer" {
			continue
		}
		waiting := number(row, "cl_waiting")
		status.Waiting += waiting
		status.Clients += number(row, "cl_active") + waiting
		status.ServersInUse += number(row, "sv_active")
		status.ServersIdle += number(row, "sv_idle") + number(row, "sv_used") + number(row, "sv_tested")
		status.LongestWait = max(status.LongestWait, float64(number(row, "maxwait"))+float64(number(row, "maxwait_us"))/1e6)
	}
	totals, err := ask(ctx, console, "SHOW STATS")
	for _, row := range totals {
		if row["database"] != "pgbouncer" {
			status.Transactions += number(row, "total_xact_count")
		}
	}
	return err
}
