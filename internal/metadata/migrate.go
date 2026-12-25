// Package metadata manages DBShift's own database. It never touches databases
// being migrated.
package metadata

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"
)

//go:embed migrations/*.sql
var embedded embed.FS

// migrationLock is an arbitrary key that serializes concurrent migrators.
const migrationLock int64 = 0x6462736869667401

var fileName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// Migration is one forward-only schema change.
type Migration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// Migrations returns the migrations built into this binary.
func Migrations() ([]Migration, error) {
	dir, err := fs.Sub(embedded, "migrations")
	if err != nil {
		return nil, err
	}
	return ReadMigrations(dir)
}

// ReadMigrations loads NNNN_name.sql files, which must number from 1 without
// gaps.
func ReadMigrations(dir fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(dir, ".") // sorted by name
	if err != nil {
		return nil, err
	}
	var migrations []Migration
	for _, entry := range entries {
		match := fileName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("migration %q: want NNNN_name.sql", entry.Name())
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, err
		}
		if want := len(migrations) + 1; version != want {
			return nil, fmt.Errorf("migration %q: want version %d", entry.Name(), want)
		}
		sql, err := fs.ReadFile(dir, entry.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(sql)
		migrations = append(migrations, Migration{version, entry.Name(), string(sql), hex.EncodeToString(sum[:])})
	}
	return migrations, nil
}

// Migrate applies pending migrations and returns how many it applied. It
// refuses to run if an applied migration was edited or if the database is
// newer than this binary. The connection's session holds a lock meanwhile.
func Migrate(ctx context.Context, conn *pgx.Conn, migrations []Migration) (applied int, err error) {
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLock); err != nil {
		return 0, fmt.Errorf("lock: %w", err)
	}
	defer func() {
		_, unlockErr := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLock)
		// A broken connection has already released the lock.
		if unlockErr != nil && !conn.IsClosed() {
			err = errors.Join(err, fmt.Errorf("unlock: %w", unlockErr))
		}
	}()

	if _, err := conn.Exec(ctx, `
		CREATE SCHEMA IF NOT EXISTS dbshift;
		CREATE TABLE IF NOT EXISTS dbshift.schema_migrations (
			version    integer     PRIMARY KEY,
			name       text        NOT NULL,
			checksum   text        NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return 0, fmt.Errorf("prepare: %w", err)
	}

	current, err := verifyApplied(ctx, conn, migrations)
	if err != nil {
		return 0, err
	}
	for _, m := range migrations[current:] {
		if err := apply(ctx, conn, m); err != nil {
			return applied, fmt.Errorf("migration %s: %w", m.Name, err)
		}
		applied++
	}
	return applied, nil
}

func verifyApplied(ctx context.Context, conn *pgx.Conn, migrations []Migration) (int, error) {
	rows, err := conn.Query(ctx, "SELECT version, checksum FROM dbshift.schema_migrations ORDER BY version")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var version int
		var checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return 0, err
		}
		count++
		if version != count {
			return 0, fmt.Errorf("migration history has a gap at version %d", count)
		}
		if version > len(migrations) {
			return 0, fmt.Errorf("database is at version %d but this binary only knows %d; use a newer binary", version, len(migrations))
		}
		if known := migrations[version-1]; checksum != known.Checksum {
			return 0, fmt.Errorf("migration %s changed after it was applied", known.Name)
		}
	}
	return count, rows.Err()
}

func apply(ctx context.Context, conn *pgx.Conn, m Migration) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			"INSERT INTO dbshift.schema_migrations (version, name, checksum) VALUES ($1, $2, $3)",
			m.Version, m.Name, m.Checksum)
		return err
	})
}
