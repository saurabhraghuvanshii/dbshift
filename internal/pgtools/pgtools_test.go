package pgtools

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestConninfoKeepsEveryCharacter(t *testing.T) {
	want := `it's a \ "test" host=elsewhere`
	config, err := pgx.ParseConfig(Conninfo(map[string]string{"host": "127.0.0.1", "user": want, "dbname": want, "sslmode": "disable"}))
	if err != nil {
		t.Fatal(err)
	}
	if config.User != want || config.Database != want || config.Host != "127.0.0.1" {
		t.Errorf("user %q, database %q, host %q", config.User, config.Database, config.Host)
	}
}

func TestFindPicksAFittingVersion(t *testing.T) {
	help := "--restrict-key"
	fake := func(versions ...int) string {
		dir := t.TempDir()
		for i, name := range []string{"pg_dump", "pg_restore", "psql"} {
			if versions[i] == 0 {
				continue
			}
			script := fmt.Sprintf("#!/bin/sh\necho '%s (PostgreSQL) %d.2 %s'\n", name, versions[i], help)
			if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	old, mixed, incomplete, seventeen, nineteen := fake(15, 15, 15), fake(17, 18, 17), fake(17, 17, 0), fake(17, 17, 17), fake(19, 19, 19)
	help = ""
	unfixed := fake(17, 17, 17)
	tools := Tools{Dirs: []string{"relative", t.TempDir(), unfixed, old, mixed, incomplete, nineteen, seventeen}}
	for _, c := range []struct {
		source, target int
		want           string
	}{{16, 18, seventeen}, {17, 17, seventeen}, {15, 18, old}, {18, 19, nineteen}, {18, 18, ""}, {16, 16, ""}} {
		set, err := tools.Find(t.Context(), c.source, c.target)
		if c.want == "" {
			if err == nil {
				t.Errorf("%d to %d found %s", c.source, c.target, set.dump)
			}
		} else if err != nil || set.dump != filepath.Join(c.want, "pg_dump") {
			t.Errorf("%d to %d found %q, %v", c.source, c.target, set.dump, err)
		}
	}
}
