package metadata

import (
	"testing"
	"testing/fstest"
)

func TestEmbeddedMigrationsLoad(t *testing.T) {
	migrations, err := Migrations()
	if err != nil || len(migrations) == 0 {
		t.Fatalf("got %d migrations, %v", len(migrations), err)
	}
}

func TestReadMigrationsRejectsBadNames(t *testing.T) {
	file := &fstest.MapFile{Data: []byte("SELECT 1")}
	for name, dir := range map[string]fstest.MapFS{
		"gap":           {"0001_a.sql": file, "0003_c.sql": file},
		"duplicate":     {"0001_a.sql": file, "0001_b.sql": file},
		"starts at two": {"0002_a.sql": file},
		"bad name":      {"init.sql": file},
	} {
		if _, err := ReadMigrations(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
