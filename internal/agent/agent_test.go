package agent

import (
	"bufio"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// programs stand in for PostgreSQL's. A server's identity is the file "id" in
// its data directory, and it runs while the file "running" exists.
var programs = map[string]string{
	"pg_basebackup":  `echo "pg_basebackup (PostgreSQL) 18.7"`,
	"pg_controldata": `echo "Database system identifier:           $(cat "$2/id")"`,
	"pg_ctl": `dir=$2
for last; do :; done
case $last in
status) test -e "$dir/running" ;;
start) touch "$dir/running" ;;
stop) rm "$dir/running" ;;
esac`,
}

const testRun = "00000000-0000-4000-8000-000000000001"

type site struct {
	*testing.T
	Config
}

func newSite(t *testing.T) site {
	t.Helper()
	root := t.TempDir()
	s := site{t, Config{
		Log: slog.New(slog.DiscardHandler), DataDir: filepath.Join(root, "db", "data"),
		StateDir: filepath.Join(root, "state"), BinDir: filepath.Join(root, "bin"),
	}}
	if err := errors.Join(os.MkdirAll(s.BinDir, 0o700), os.MkdirAll(filepath.Dir(s.DataDir), 0o700), os.MkdirAll(s.StateDir, 0o700)); err != nil {
		t.Fatal(err)
	}
	for name, body := range programs {
		if err := os.WriteFile(filepath.Join(s.BinDir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// server creates a data directory, or does nothing if id is empty.
func (s site) server(suffix, id string) {
	s.Helper()
	if id == "" {
		return
	}
	if err := errors.Join(os.Mkdir(s.DataDir+suffix, 0o700), os.WriteFile(filepath.Join(s.DataDir+suffix, "id"), []byte(id), 0o600)); err != nil {
		s.Fatal(err)
	}
}

func (s site) id(suffix string) string {
	raw, _ := os.ReadFile(filepath.Join(s.DataDir+suffix, "id"))
	return string(raw)
}

func (s site) open(phase Phase) *Agent {
	s.Helper()
	content := `{"run_id":"` + testRun + `","phase":"` + string(phase) + `","tokens":{"` + testRun + `":5}}`
	if err := os.WriteFile(filepath.Join(s.StateDir, "state.json"), []byte(content), 0o600); err != nil {
		s.Fatal(err)
	}
	a, err := Open(s.Context(), s.Config)
	if err != nil {
		s.Fatal(err)
	}
	return a
}

func (s site) wait(a *Agent, want Phase) Status {
	s.Helper()
	var status Status
	for range 500 {
		var err error
		if status, err = a.Status(s.Context()); err == nil && status.Phase == want {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.Fatalf("phase %s, want %s", status.Phase, want)
	return status
}

// A crash can leave the directories in each of these arrangements.
func TestSwapContinuesAfterACrashAnywhere(t *testing.T) {
	for name, left := range map[string]struct{ data, new, original string }{
		"before moving":         {"old", "copy", ""},
		"original moved away":   {"", "copy", "old"},
		"copy moved into place": {"copy", "", "old"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			s.server("", left.data)
			s.server(".dbshift-new", left.new)
			s.server(".dbshift-original", left.original)
			status := s.wait(s.open(Swapping), Standby)
			if !status.Running || status.SystemIdentifier != "copy" || s.id(".dbshift-original") != "old" {
				t.Errorf("%+v, original %q", status, s.id(".dbshift-original"))
			}
		})
	}
}

func TestDiscardContinuesAfterACrashAnywhere(t *testing.T) {
	for name, left := range map[string]struct{ data, new, original, discard string }{
		"copy never finished":     {"old", "half", "", ""},
		"swap had not begun":      {"old", "copy", "", ""},
		"swap was halfway":        {"", "copy", "old", ""},
		"copy in place":           {"copy", "", "old", ""},
		"copy moved away":         {"", "", "old", "copy"},
		"original back in place":  {"old", "", "", "copy"},
		"leftovers of a removal":  {"copy", "", "old", "earlier"},
		"everything already done": {"old", "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			s.server("", left.data)
			s.server(".dbshift-new", left.new)
			s.server(".dbshift-original", left.original)
			s.server(".dbshift-discard", left.discard)
			if err := os.WriteFile(filepath.Join(s.StateDir, "source.pass"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			status := s.wait(s.open(Discarding), Idle)
			if !status.Running || status.SystemIdentifier != "old" || status.Problem != "" {
				t.Errorf("%+v", status)
			}
			if left, _ := filepath.Glob(s.DataDir + ".*"); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			if _, err := os.Stat(filepath.Join(s.StateDir, "source.pass")); !errors.Is(err, os.ErrNotExist) {
				t.Error("the source's password is still stored")
			}
		})
	}
}

func TestInterruptedCopyIsReportedAndHarmless(t *testing.T) {
	s := newSite(t)
	s.server("", "old")
	s.server(".dbshift-new", "half")
	status := s.wait(s.open(Copying), Failed)
	if !status.Running || status.SystemIdentifier != "old" || status.Error == "" {
		t.Errorf("%+v", status)
	}
}

func TestCommandsNeedTheRightRunAndToken(t *testing.T) {
	s := newSite(t)
	s.server("", "copy")
	s.server(".dbshift-original", "old")
	a := s.open(Standby)
	const other = "00000000-0000-4000-8000-000000000002"
	for name, r := range map[string]DiscardRequest{
		"old token": {testRun, 4}, "no token": {testRun, 0}, "other run": {other, 9}, "bad run": {"../../x", 9},
	} {
		var refused *Error
		if _, err := a.Discard(t.Context(), r); !errors.As(err, &refused) || !refused.Refused {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A worker that takes over joins the work instead of repeating it.
	if status, err := a.Copy(t.Context(), CopyRequest{RunID: testRun, Token: 6}); err != nil || status.Phase != Standby {
		t.Errorf("%+v, %v", status, err)
	}
	if _, err := a.Copy(t.Context(), CopyRequest{RunID: testRun, Token: 5}); err == nil {
		t.Error("the worker before it was still obeyed")
	}
	if _, err := a.Discard(t.Context(), DiscardRequest{testRun, 6}); err != nil {
		t.Fatal(err)
	}
	s.wait(a, Idle)
	// Tokens outlive the run and the process.
	a, err := Open(t.Context(), s.Config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Copy(t.Context(), CopyRequest{RunID: testRun, Token: 5}); err == nil {
		t.Error("a finished run was started again by an old worker")
	}
}

func TestUnmovableDataDirectory(t *testing.T) {
	s := newSite(t)
	s.server("-elsewhere", "old")
	if err := os.Symlink(s.DataDir+"-elsewhere", s.DataDir); err != nil {
		t.Fatal(err)
	}
	if status := s.wait(s.open(Idle), Idle); status.Problem == "" {
		t.Error("a link was accepted")
	}
	s = newSite(t)
	s.server("", "old")
	s.server(".dbshift-original", "older")
	if status := s.wait(s.open(Idle), Idle); status.Problem == "" {
		t.Error("an earlier original would have been in the way")
	}
}

func TestConnectionSettings(t *testing.T) {
	a := &Agent{Config: Config{StateDir: t.TempDir()}, major: 18}
	request := CopyRequest{Slot: "dbshift_x", Password: `a:b\c'd`, Source: Source{Host: "db", Port: 5432, Username: `o'x sslmode=disable`, TLSMode: "verify-full", CACert: "pem"}}
	got, err := a.prepareSource(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `user='o\'x sslmode=disable' `) || strings.Contains(got, "a:b") {
		t.Error(got)
	}
	raw, err := os.ReadFile(a.passPath())
	if err != nil || string(raw) != `*:*:*:*:a\:b\\c'd`+"\n" {
		t.Errorf("%q %v", raw, err)
	}
	if info, _ := os.Stat(a.passPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	request.Source.CACert = ""
	a.major = 15
	if _, err := a.prepareSource(request); err == nil {
		t.Error("PostgreSQL 15 has no sslrootcert=system")
	}
}

func TestProgressLines(t *testing.T) {
	scanner := bufio.NewScanner(strings.NewReader("waiting for checkpoint\n   10/200 kB (5%), 0/1 tablespace\r  200/200 kB (100%), 1/1 tablespace\nlast"))
	scanner.Split(splitProgress)
	var got []string
	for scanner.Scan() {
		if match := progress.FindStringSubmatch(scanner.Text()); match != nil {
			got = append(got, match[1])
		}
	}
	if strings.Join(got, " ") != "10 200" {
		t.Error(got)
	}
}
