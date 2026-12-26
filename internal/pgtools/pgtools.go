// Package pgtools runs pg_dump, pg_restore and psql, which copy a database's
// schema.
package pgtools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// Tools finds the programs.
type Tools struct {
	Policy destination.Policy
	// Dirs are searched in order for a fitting version. Empty means PATH.
	Dirs []string
}

var versionNumber = regexp.MustCompile(`\) (\d+)`)

// Find returns the first set of programs whose major version lies between the
// source's and the target's. An older one cannot read the source, and a newer
// one may use commands that the target does not know.
func (t Tools) Find(ctx context.Context, source, target int) (Set, error) {
	dirs := t.Dirs
	if len(dirs) == 0 {
		dirs = filepath.SplitList(os.Getenv("PATH"))
	}
	for _, dir := range dirs {
		set := Set{policy: t.Policy, dump: filepath.Join(dir, "pg_dump"), restore: filepath.Join(dir, "pg_restore"), psql: filepath.Join(dir, "psql")}
		if n := major(ctx, set.dump); n >= source && n <= target && n == major(ctx, set.restore) && n == major(ctx, set.psql) && restricts(ctx, set.restore) {
			return set, nil
		}
	}
	return Set{}, fmt.Errorf("no pg_dump, pg_restore and psql of versions %d to %d with the security fixes of August 2025", source, target)
}

// restricts reports whether pg_restore keeps psql from obeying commands that a
// hostile source hid in its schema, such as running a program on this machine
// (CVE-2025-8714 and CVE-2025-8715). Older minor releases do not.
func restricts(ctx context.Context, restore string) bool {
	out, err := exec.CommandContext(ctx, restore, "--help").Output()
	return err == nil && bytes.Contains(out, []byte("--restrict-key"))
}

func major(ctx context.Context, program string) int {
	if !filepath.IsAbs(program) {
		return 0
	}
	out, err := exec.CommandContext(ctx, program, "--version").Output()
	found := versionNumber.FindSubmatch(out)
	if err != nil || found == nil {
		return 0
	}
	n, _ := strconv.Atoi(string(found[1]))
	return n
}

// Set holds programs that belong together.
type Set struct {
	policy              destination.Policy
	dump, restore, psql string
}

// Dump returns the schema of a database, in pg_dump's own format. It stays in
// memory, because it can hold passwords for foreign servers.
func (p Set) Dump(ctx context.Context, from postgres.Params) ([]byte, error) {
	return p.connected(ctx, from, nil, p.dump, "--format=custom", "--schema-only", "--no-publications", "--no-subscriptions", "--lock-wait-timeout=10s")
}

// Restore creates the schema in an empty database, completely or not at all.
// pg_restore refuses to connect to a server newer than itself, but its script
// is made to work there. So it only writes the script, and psql runs it.
func (p Set) Restore(ctx context.Context, to postgres.Params, dump []byte) error {
	script, err := run(ctx, "", nil, dump, p.restore, "--no-publications", "--no-subscriptions", "--file=-")
	if err != nil {
		return err
	}
	if !bytes.Contains(script, []byte("\n\\restrict ")) {
		return errors.New("pg_restore wrote a script that psql must not trust")
	}
	// Terse messages do not quote the statement.
	_, err = p.connected(ctx, to, script, p.psql, "--no-psqlrc", "--quiet", "--single-transaction",
		"--set=ON_ERROR_STOP=1", "--set=VERBOSITY=terse", "--set=SHOW_CONTEXT=never", "--file=-")
	return err
}

// connected runs a program that connects to a database.
func (p Set) connected(ctx context.Context, params postgres.Params, input []byte, program string, args ...string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "dbshift-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	conninfo, err := p.conninfo(ctx, params, dir)
	if err != nil {
		return nil, err
	}
	env := []string{"HOME=" + dir, "PGPASSWORD=" + params.Password.Reveal(), "PGAPPNAME=" + params.App}
	return run(ctx, dir, env, input, program, append(args, "--no-password", "--dbname="+conninfo)...)
}

func run(ctx context.Context, dir string, env []string, input []byte, program string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	dieWithParent(cmd)
	// Nothing of the control plane's environment, which holds its secrets.
	cmd.Env = append([]string{"LC_ALL=C"}, env...)
	cmd.Dir = dir
	var out, problems bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &out, &problems
	if err := cmd.Run(); err != nil {
		message := problems.String()
		if len(message) > 2000 {
			message = message[:2000]
		}
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(program), err, strings.TrimSpace(message))
	}
	return out.Bytes(), nil
}

// conninfo names the address itself, so that the program connects only where
// the allowlist was checked. The host name is still used for the certificate.
func (p Set) conninfo(ctx context.Context, params postgres.Params, dir string) (string, error) {
	address, err := p.policy.Resolve(ctx, params.Host, params.Port, params.TLSMode == postgres.TLSDisable)
	if err != nil {
		return "", err
	}
	settings := map[string]string{
		"host": params.Host, "hostaddr": address.String(), "port": strconv.Itoa(params.Port), "dbname": params.Database,
		"user": params.Username, "connect_timeout": "10", "sslmode": params.TLSMode, "gssencmode": "disable",
	}
	switch {
	case params.TLSMode == postgres.TLSVerifyFull && params.CACert == "":
		settings["sslrootcert"] = "system"
	case params.TLSMode == postgres.TLSVerifyFull:
		file := filepath.Join(dir, "ca.crt")
		if err := os.WriteFile(file, []byte(params.CACert), 0o600); err != nil {
			return "", err
		}
		settings["sslrootcert"] = file
	case params.TLSMode != postgres.TLSDisable:
		return "", errors.New("unknown TLS mode")
	}
	return Conninfo(settings), nil
}

// Conninfo writes a libpq connection string.
func Conninfo(settings map[string]string) string {
	parts := make([]string, 0, len(settings))
	for name, value := range settings {
		parts = append(parts, name+"='"+strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)+"'")
	}
	return strings.Join(parts, " ")
}
