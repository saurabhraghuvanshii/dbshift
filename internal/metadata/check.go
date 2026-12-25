package metadata

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/health"
)

const undefinedTable = "42P01"

// Check reports whether the metadata database is reachable and its schema is
// exactly at version want.
func Check(pool *pgxpool.Pool, want int) health.Check {
	return health.Check{Name: "metadata_database", Run: func(ctx context.Context) error {
		var version int
		err := pool.QueryRow(ctx, "SELECT coalesce(max(version), 0) FROM dbshift.schema_migrations").Scan(&version)
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == undefinedTable:
			return &health.Failure{Detail: "schema has not been migrated"}
		case err != nil:
			return &health.Failure{Detail: "cannot query the metadata database", Err: err}
		case version != want:
			return &health.Failure{Detail: fmt.Sprintf("schema is at version %d, want %d", version, want)}
		}
		return nil
	}}
}
