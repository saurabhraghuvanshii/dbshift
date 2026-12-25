package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// Errors callers are expected to handle.
var (
	ErrNotFound  = errors.New("not found")
	ErrNameTaken = errors.New("name is already in use")
	ErrLastAdmin = errors.New("the last admin cannot lose the admin role")
	ErrInUse     = errors.New("record is used by another record")
	// ErrWrongPurpose means a plan's connections are not a source and a target.
	ErrWrongPurpose = errors.New("connection has the wrong purpose")
)

const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

// Store reads and writes DBShift's own records. Every change is committed
// together with its audit entry, or not at all.
type Store struct {
	pool *pgxpool.Pool
	box  *secret.Box
}

// NewStore returns a Store that seals credentials with box.
func NewStore(pool *pgxpool.Pool, box *secret.Box) *Store { return &Store{pool, box} }

// Outcomes for audit entries.
const (
	Success = "success"
	Denied  = "denied"
	Failed  = "failed"
)

// Entry is one audit record. Detail must never hold secrets.
type Entry struct {
	Actor   auth.Principal
	Action  string
	Target  string
	Outcome string
	Reason  string
	Detail  map[string]any
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func writeAudit(ctx context.Context, db execer, e Entry) error {
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	_, err := db.Exec(ctx, `
		INSERT INTO dbshift.audit_log (actor_type, actor_id, actor_label, action, target, outcome, reason, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		e.Actor.Kind, e.Actor.ID, e.Actor.Label, e.Action, e.Target, e.Outcome, e.Reason, e.Detail)
	return err
}

// Audit records something that changed nothing else, such as a refusal.
func (s *Store) Audit(ctx context.Context, e Entry) error { return writeAudit(ctx, s.pool, e) }

// change runs fn and records entry in the same transaction. fn may fill in
// details of the entry.
func (s *Store) change(ctx context.Context, entry *Entry, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		entry.Outcome = Success
		return writeAudit(ctx, tx, *entry)
	})
}

// AuditRecord is a stored audit entry.
type AuditRecord struct {
	ID         int64           `json:"id"`
	OccurredAt time.Time       `json:"occurred_at"`
	ActorType  string          `json:"actor_type"`
	ActorID    string          `json:"actor_id"`
	ActorLabel string          `json:"actor_label"`
	Action     string          `json:"action"`
	Target     string          `json:"target"`
	Outcome    string          `json:"outcome"`
	Reason     string          `json:"reason"`
	Detail     json.RawMessage `json:"detail"`
}

// AuditPage returns up to limit records older than before, newest first. Zero
// means start from the newest.
func (s *Store) AuditPage(ctx context.Context, before int64, limit int) ([]AuditRecord, error) {
	return list[AuditRecord](ctx, s, `
		SELECT id, occurred_at, actor_type, actor_id, actor_label, action, target, outcome, reason, detail
		FROM dbshift.audit_log WHERE $1 = 0 OR id < $1 ORDER BY id DESC LIMIT $2`, before, limit)
}

// SystemIdentifier identifies the server that holds the metadata, so that it
// is never used as a source or target.
func (s *Store) SystemIdentifier(ctx context.Context) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, "SELECT system_identifier::text FROM pg_control_system()").Scan(&id)
	return id, err
}

func list[T any](ctx context.Context, s *Store, sql string, args ...any) ([]T, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]T{}, rows, pgx.RowToStructByPos[T])
}

func translate(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == uniqueViolation:
		return ErrNameTaken
	case errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation:
		return ErrInUse
	}
	return err
}
