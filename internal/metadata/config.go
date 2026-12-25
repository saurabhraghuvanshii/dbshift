package metadata

import (
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrURL deliberately omits the parser's message, which can quote parts of the
// connection string.
var ErrURL = errors.New("DBSHIFT_METADATA_URL is missing or is not a valid PostgreSQL URL")

// PoolConfig parses the metadata database URL.
func PoolConfig(url string) (*pgxpool.Config, error) {
	// An empty string is valid to pgx and would fall back to PG* variables.
	if url == "" {
		return nil, ErrURL
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, ErrURL
	}
	return cfg, nil
}
