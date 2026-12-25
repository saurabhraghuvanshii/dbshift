package agent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func (a *Agent) program(name string) string {
	if a.BinDir != "" {
		return filepath.Join(a.BinDir, name)
	}
	return name
}

// command prepares a PostgreSQL program with a small, fixed environment.
func (a *Agent) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, a.program(name), args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "HOME=" + a.StateDir}
	cmd.Dir = a.StateDir
	return cmd
}

var versionNumber = regexp.MustCompile(`\) (\d+)[.\w]*`)

func (a *Agent) programMajor(ctx context.Context) (int, error) {
	out, err := a.command(ctx, "pg_basebackup", "--version").Output()
	if err != nil {
		return 0, fmt.Errorf("run pg_basebackup: %w", err)
	}
	match := versionNumber.FindSubmatch(out)
	if match == nil {
		return 0, fmt.Errorf("unexpected version %q", out)
	}
	return strconv.Atoi(string(match[1]))
}

func (a *Agent) systemIdentifier(ctx context.Context, dir string) (string, error) {
	out, err := a.command(ctx, "pg_controldata", "-D", dir).Output()
	if err != nil {
		return "", fmt.Errorf("run pg_controldata: %w", err)
	}
	for line := range strings.Lines(string(out)) {
		if name, value, _ := strings.Cut(line, ":"); name == "Database system identifier" {
			return strings.TrimSpace(value), nil
		}
	}
	return "", errors.New("pg_controldata printed no system identifier")
}

func (a *Agent) serverRunning(ctx context.Context) bool {
	return a.command(ctx, "pg_ctl", "-D", a.DataDir, "status").Run() == nil
}

func (a *Agent) startServer(ctx context.Context) error {
	if a.serverRunning(ctx) {
		return nil
	}
	// A standby first has to replay to a consistent point, which can be long.
	// Without a log file, the server writes where the agent does.
	cmd := a.command(ctx, "pg_ctl", "-D", a.DataDir, "-w", "-t", "86400", "-s", "-o", a.Options, "start")
	cmd.Env = os.Environ()
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start PostgreSQL: %w", err)
	}
	return nil
}

func (a *Agent) stopServer(ctx context.Context) error {
	if found, err := exists(a.DataDir); err != nil || !found || !a.serverRunning(ctx) {
		return err
	}
	cmd := a.command(ctx, "pg_ctl", "-D", a.DataDir, "-w", "-t", "300", "-s", "-m", "fast", "stop")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("stop PostgreSQL: %w", err)
	}
	return nil
}

func (a *Agent) passPath() string { return filepath.Join(a.StateDir, "source.pass") }
func (a *Agent) caPath() string   { return filepath.Join(a.StateDir, "source-ca.crt") }

// prepareSource stores what is needed to connect to the source, and returns a
// connection string without the password.
func (a *Agent) prepareSource(r CopyRequest) (string, error) {
	for _, value := range []string{r.Source.Host, r.Source.Username, r.Password} {
		if value == "" || strings.ContainsAny(value, "\x00\r\n") {
			return "", refuse("The source's connection settings are not valid.")
		}
	}
	settings := []string{
		"host=" + quote(r.Source.Host), "port=" + strconv.Itoa(r.Source.Port), "user=" + quote(r.Source.Username),
		"passfile=" + quote(a.passPath()), "application_name=" + quote(r.Slot),
		// Notice a dead source or network within about a minute.
		"connect_timeout=10", "keepalives_idle=30", "keepalives_interval=10", "keepalives_count=3",
	}
	switch r.Source.TLSMode {
	case "verify-full":
		root := "system"
		if r.Source.CACert != "" {
			root = a.caPath()
			if err := writeFile(root, []byte(r.Source.CACert)); err != nil {
				return "", err
			}
		} else if a.major < 16 {
			return "", refuse("PostgreSQL 15 needs the source's CA certificate. Add it to the source connection.")
		}
		settings = append(settings, "sslmode=verify-full", "sslrootcert="+quote(root))
	case "disable":
		if ip, err := netip.ParseAddr(r.Source.Host); err != nil || !ip.IsLoopback() {
			return "", refuse("The target would reach the source without encryption. Turn on TLS for the source.")
		}
		settings = append(settings, "sslmode=disable")
	default:
		return "", refuse("The source's TLS mode is not valid.")
	}
	password := strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(r.Password)
	return strings.Join(settings, " "), writeFile(a.passPath(), []byte("*:*:*:*:"+password+"\n"))
}

// quote writes a value for a connection string.
func quote(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

// copy makes a verified copy beside the data directory, then swaps it in.
func (a *Agent) copy(ctx context.Context, r CopyRequest, connection string) error {
	if err := a.makeCopy(ctx, r, connection); err != nil {
		if ctx.Err() != nil {
			// Stopped on purpose. Whoever did so, or the next start, records it.
			return err
		}
		a.log.Error("copy failed", "run", r.RunID, "error", err)
		message := "The copy failed. The agent's log has the details."
		var known *Error
		if errors.As(err, &known) {
			message = known.Message
		}
		return a.enter(Failed, message)
	}
	if err := a.enter(Swapping, ""); err != nil {
		return err
	}
	return a.finishSwap(ctx)
}

func (a *Agent) makeCopy(ctx context.Context, r CopyRequest, connection string) error {
	if err := os.RemoveAll(a.newDir()); err != nil {
		return err
	}
	output, err := a.baseBackup(ctx, r.Slot, connection)
	if err != nil {
		return &Error{Message: explain(output), Err: err}
	}
	verify := a.command(ctx, "pg_verifybackup", "--quiet", a.newDir())
	verify.Stdout, verify.Stderr = os.Stderr, os.Stderr
	if err := verify.Run(); err != nil {
		return &Error{Message: "The copy does not match what the source sent.", Err: err}
	}
	system, err := a.systemIdentifier(ctx, a.newDir())
	if err != nil {
		return err
	}
	if system != r.SourceSystem {
		return &Error{Message: "The target reached a different server than the approved source. Check the source's replication address."}
	}
	return a.configureStandby(r.Slot, connection)
}

var progress = regexp.MustCompile(`(\d+)/(\d+) kB`)

// baseBackup returns the end of the program's output when it fails.
func (a *Agent) baseBackup(ctx context.Context, slot, connection string) (string, error) {
	// The child must not outlive the agent and keep writing. Linux ties that
	// to the thread that started it, so keep the thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := a.command(ctx, "pg_basebackup", "--dbname", connection, "--pgdata", a.newDir(), "--format=plain",
		"--wal-method=stream", "--slot", slot, "--checkpoint=fast", "--no-password", "--progress")
	dieWithParent(cmd)
	reader, writer := io.Pipe()
	cmd.Stderr = writer
	var tail bytes.Buffer
	read := make(chan struct{})
	go func() {
		defer close(read)
		scanner := bufio.NewScanner(reader)
		scanner.Split(splitProgress)
		for scanner.Scan() {
			line := scanner.Text()
			if match := progress.FindStringSubmatch(line); match != nil {
				copied, _ := strconv.ParseInt(match[1], 10, 64)
				total, _ := strconv.ParseInt(match[2], 10, 64)
				a.mu.Lock()
				a.copied, a.total = copied<<10, total<<10
				a.mu.Unlock()
			} else if strings.TrimSpace(line) != "" && tail.Len() < 8<<10 {
				a.log.Warn("pg_basebackup", "output", line)
				tail.WriteString(line + "\n")
			}
		}
		_, _ = io.Copy(io.Discard, reader)
	}()
	err := cmd.Run()
	_ = writer.Close()
	<-read
	return tail.String(), err
}

// splitProgress splits at line feeds and at the carriage returns with which
// pg_basebackup overwrites its progress.
func splitProgress(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// explain turns known output into fixed text. Other output stays in the log,
// because the source's messages are not trusted.
func explain(output string) string {
	for _, known := range []struct{ text, message string }{
		{"no pg_hba.conf entry", "The source's pg_hba.conf does not allow replication from the target."},
		{"password authentication failed", "The source rejected the username or password."},
		{"certificate verify failed", "The target could not verify the source's certificate."},
		{"does not match host name", "The source's certificate does not match its replication address."},
		{"could not translate host name", "The target cannot find the source's replication address."},
		{"Connection refused", "The target cannot connect to the source's replication address."},
		{"timeout expired", "The target cannot connect to the source's replication address."},
		{"No space left on device", "The target's disk is full."},
		{"number of requested standby connections exceeds", "The source has no free max_wal_senders."},
	} {
		if strings.Contains(output, known.text) {
			return known.message
		}
	}
	return "The copy failed. The agent's log has the details."
}

// Files of the target that stay in force on the copy. The checks before the
// migration looked at the target's settings, not at the source's.
var ownFiles = []string{
	"postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf", "server.crt", "server.key", "root.crt",
}

func (a *Agent) configureStandby(slot, connection string) error {
	auto := ""
	for _, name := range ownFiles {
		content, err := os.ReadFile(filepath.Join(a.DataDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if name == "postgresql.auto.conf" {
			auto = string(content)
			continue
		}
		if err := writeFile(filepath.Join(a.newDir(), name), content); err != nil {
			return err
		}
	}
	setting := func(name, value string) string {
		return name + " = '" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(value) + "'\n"
	}
	auto += "\n# Added by dbshift-agent\n" + setting("primary_conninfo", connection) + setting("primary_slot_name", slot) + "hot_standby = on\n"
	if err := writeFile(filepath.Join(a.newDir(), "postgresql.auto.conf"), []byte(auto)); err != nil {
		return err
	}
	return writeFile(filepath.Join(a.newDir(), "standby.signal"), nil)
}

// finishSwap moves the copy into place and starts it. It decides from what is
// on disk, so it can continue after a crash at any point.
func (a *Agent) finishSwap(ctx context.Context) error {
	ready, err := exists(a.newDir())
	if err != nil {
		return err
	}
	if ready {
		if err := a.stopServer(ctx); err != nil {
			return err
		}
		if err := a.moveIfThere(a.DataDir, a.oldDir()); err != nil {
			return err
		}
		if err := a.moveIfThere(a.newDir(), a.DataDir); err != nil {
			return err
		}
	}
	if err := a.startServer(ctx); err != nil {
		return err
	}
	a.log.Info("the copy runs as a standby")
	return a.enter(Standby, "")
}

// putBack undoes a copy at any stage. It deletes only directories that the
// agent made, and never the original.
func (a *Agent) putBack(ctx context.Context) error {
	original, err := exists(a.oldDir())
	if err != nil {
		return err
	}
	if original {
		if err := a.stopServer(ctx); err != nil {
			return err
		}
		if err := os.RemoveAll(a.discardDir()); err != nil {
			return err
		}
		if err := a.moveIfThere(a.DataDir, a.discardDir()); err != nil {
			return err
		}
		if err := a.moveIfThere(a.oldDir(), a.DataDir); err != nil {
			return err
		}
	}
	for _, path := range []string{a.newDir(), a.discardDir(), a.passPath(), a.caPath()} {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	if err := a.startServer(ctx); err != nil {
		return err
	}
	a.log.Info("the original server is back")
	return a.enter(Idle, "")
}

func (a *Agent) moveIfThere(from, to string) error {
	if found, err := exists(from); err != nil || !found {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return syncDir(filepath.Dir(from))
}

// StopTimeout is how long to allow for stopping the server at exit.
const StopTimeout = 5 * time.Minute
