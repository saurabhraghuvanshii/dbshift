//go:build integration

// Package integration runs against a disposable PostgreSQL server. Start it
// with scripts/test-integration.sh, which creates and removes the server.
package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

var binDir string

func TestMain(m *testing.M) {
	if os.Getenv("DBSHIFT_CRASH_AT") != "" {
		crashingWorker()
		return
	}
	if os.Getenv("DBSHIFT_TEST_POSTGRES_URL") == "" {
		fmt.Fprintln(os.Stderr, "DBSHIFT_TEST_POSTGRES_URL is not set; run scripts/test-integration.sh")
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "dbshift-integration-")
	if err != nil {
		panic(err)
	}
	binDir = dir
	build := exec.Command("go", "build", "-race", "-o", dir, "../../cmd/...")
	build.Stderr = os.Stderr
	code := 1
	if err := build.Run(); err == nil {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var databases atomic.Int64

// newDatabase creates an empty database for one test and returns its URL.
func newDatabase(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("DBSHIFT_TEST_POSTGRES_URL")
	name := fmt.Sprintf("test_%d", databases.Add(1))
	exec1(t, connect(t, admin), "CREATE DATABASE "+name)
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal("DBSHIFT_TEST_POSTGRES_URL is not a URL")
	}
	u.Path = "/" + name
	return u.String()
}

func connect(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.WithoutCancel(t.Context()), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func exec1(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// exec1Background is exec1 for cleanup, when the test's context has ended.
func exec1Background(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Error(err)
	}
}

func read(t *testing.T, files map[string]string) []metadata.Migration {
	t.Helper()
	dir := fstest.MapFS{}
	for name, sql := range files {
		dir[name] = &fstest.MapFile{Data: []byte(sql)}
	}
	migrations, err := metadata.ReadMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	return migrations
}

func TestMigrateIsRepeatableAndConcurrent(t *testing.T) {
	migrations, err := metadata.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	databaseURL := newDatabase(t)

	const workers = 5
	applied, errs := make([]int, workers), make([]error, workers)
	conns := make([]*pgx.Conn, workers)
	for i := range workers {
		conns[i] = connect(t, databaseURL)
	}
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() { applied[i], errs[i] = metadata.Migrate(t.Context(), conns[i], migrations) })
	}
	wg.Wait()

	total := 0
	for _, n := range applied {
		total += n
	}
	if err := errors.Join(errs...); err != nil || total != len(migrations) {
		t.Fatalf("applied %d of %d migrations across workers: %v", total, len(migrations), err)
	}
}

func TestInstallationIsUnique(t *testing.T) {
	databaseURL := newDatabase(t)
	runCommand(t, "control-plane", databaseURL, "migrate")
	conn := connect(t, databaseURL)
	for _, sql := range []string{
		"INSERT INTO dbshift.installation DEFAULT VALUES",
		"INSERT INTO dbshift.installation (singleton) VALUES (false)",
	} {
		if _, err := conn.Exec(t.Context(), sql); err == nil {
			t.Errorf("second installation accepted: %s", sql)
		}
	}
}

func TestMigrateRefusesUnsafeHistory(t *testing.T) {
	conn := connect(t, newDatabase(t))
	original := read(t, map[string]string{"0001_a.sql": "CREATE TABLE a ()", "0002_b.sql": "CREATE TABLE b ()"})
	if _, err := metadata.Migrate(t.Context(), conn, original); err != nil {
		t.Fatal(err)
	}
	edited := read(t, map[string]string{"0001_a.sql": "CREATE TABLE changed ()", "0002_b.sql": "CREATE TABLE b ()"})
	if _, err := metadata.Migrate(t.Context(), conn, edited); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Errorf("edited migration: got %v", err)
	}
	if _, err := metadata.Migrate(t.Context(), conn, original[:1]); err == nil || !strings.Contains(err.Error(), "newer binary") {
		t.Errorf("database newer than binary: got %v", err)
	}
}

func TestFailedMigrationRollsBackAndCanBeRetried(t *testing.T) {
	conn := connect(t, newDatabase(t))
	broken := read(t, map[string]string{"0001_a.sql": "CREATE TABLE a (); SELECT 1/0"})
	if _, err := metadata.Migrate(t.Context(), conn, broken); err == nil {
		t.Fatal("broken migration succeeded")
	}
	fixed := read(t, map[string]string{"0001_a.sql": "CREATE TABLE a ()"})
	if n, err := metadata.Migrate(t.Context(), conn, fixed); err != nil || n != 1 {
		t.Fatalf("retry applied %d: %v", n, err)
	}
}

func runCommand(t *testing.T, binary, databaseURL string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(binDir, binary), args...)
	cmd.Env = append(os.Environ(), "DBSHIFT_METADATA_URL="+databaseURL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", binary, args, err, out)
	}
}

// start runs a service on a free loopback port and checks that SIGTERM stops
// it cleanly when the test ends.
func start(t *testing.T, binary, addrVar string, env []string, args ...string) (baseURL string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	launch(t, binary, addr, append([]string{addrVar + "=" + addr}, env...), args...)
	return "http://" + addr
}

// launch is start for a given address. The service can be killed before the
// test ends.
func launch(t *testing.T, binary, addr string, env []string, args ...string) (kill func()) {
	t.Helper()
	cmd := exec.Command(filepath.Join(binDir, binary), args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	t.Cleanup(func() {
		if killed {
			return
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Errorf("%s did not stop cleanly: %v", binary, err)
		}
	})
	kill = func() {
		killed = true
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	for range 100 {
		if resp, err := http.Get("http://" + addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			return kill
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s did not start", binary)
	return nil
}

func readiness(t *testing.T, baseURL string) (code int, status, detail string) {
	t.Helper()
	resp, err := http.Get(baseURL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Status string
		Checks []struct{ Detail string }
	}
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Checks) != 1 {
		t.Fatalf("unexpected body %s: %v", raw, err)
	}
	return resp.StatusCode, body.Status, body.Checks[0].Detail
}

func TestControlPlaneBecomesReadyAfterMigration(t *testing.T) {
	databaseURL := newDatabase(t)
	base := start(t, "control-plane", "DBSHIFT_CONTROL_PLANE_ADDR", []string{"DBSHIFT_METADATA_URL=" + databaseURL}, "serve")

	if code, status, detail := readiness(t, base); code != 503 || status != "not_ready" || detail != "schema has not been migrated" {
		t.Fatalf("before migration: %d %s %q", code, status, detail)
	}
	runCommand(t, "control-plane", databaseURL, "migrate")
	if code, status, detail := readiness(t, base); code != 200 || status != "ready" {
		t.Fatalf("after migration: %d %s %q", code, status, detail)
	}
}

func TestControlPlaneStaysAliveWithoutDatabase(t *testing.T) {
	// Port 1 on loopback has no listener. start already proves /healthz answers.
	base := start(t, "control-plane", "DBSHIFT_CONTROL_PLANE_ADDR",
		[]string{"DBSHIFT_METADATA_URL=postgres://u:hunter2@127.0.0.1:1/db?sslmode=disable"}, "serve")
	if code, _, detail := readiness(t, base); code != 503 || detail != "cannot query the metadata database" {
		t.Fatalf("got %d %q", code, detail)
	}
}

func TestGatewayRunsAloneAndIsNotReady(t *testing.T) {
	base := start(t, "gateway", "DBSHIFT_GATEWAY_ADMIN_ADDR", []string{"DBSHIFT_METADATA_URL=", "DBSHIFT_GATEWAY_STATE_DIR=" + t.TempDir()})
	if code, status, _ := readiness(t, base); code != 503 || status != "not_ready" {
		t.Fatalf("got %d %s", code, status)
	}
}

func TestServicesRefusePublicAddresses(t *testing.T) {
	for binary, env := range map[string]string{
		"control-plane": "DBSHIFT_CONTROL_PLANE_ADDR=0.0.0.0:0",
		"gateway":       "DBSHIFT_GATEWAY_ADMIN_ADDR=0.0.0.0:0",
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		cmd := exec.CommandContext(ctx, filepath.Join(binDir, binary), "serve")
		cmd.Env = append(os.Environ(), env, "DBSHIFT_METADATA_URL=postgres://127.0.0.1:1/db")
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil || !strings.Contains(string(out), "not a loopback") {
			t.Errorf("%s: %v\n%s", binary, err, out)
		}
	}
}
