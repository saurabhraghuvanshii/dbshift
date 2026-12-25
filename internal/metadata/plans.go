package metadata

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// PlanInput is a new migration plan.
type PlanInput struct {
	Name      string
	Strategy  preflight.Strategy
	SourceID  string
	TargetID  string
	Databases []string
}

// Plan is a saved migration plan and its latest compatibility report.
type Plan struct {
	ID         string             `json:"id"`
	Name       string             `json:"name"`
	Strategy   preflight.Strategy `json:"strategy"`
	SourceID   string             `json:"source_id"`
	SourceName string             `json:"source_name"`
	TargetID   string             `json:"target_id"`
	TargetName string             `json:"target_name"`
	Databases  []string           `json:"databases"`
	CreatedAt  time.Time          `json:"created_at"`
	Report     *preflight.Report  `json:"report"`
	ReportedAt *time.Time         `json:"reported_at"`
	// ReportStale means a connection changed after the report was made.
	ReportStale bool `json:"report_stale"`
	// RunState is where the latest run is, or empty if there is none.
	RunState workflow.State `json:"run_state"`
	// Replicating means that a live run is in progress.
	Replicating bool `json:"replicating"`
}

const selectMigrations = `
	SELECT m.id::text, m.name, m.strategy, m.source_id::text, s.name, m.target_id::text, t.name, m.databases,
	       m.created_at, r.report, r.created_at,
	       coalesce(r.source_updated_at <> s.updated_at OR r.target_updated_at <> t.updated_at, false),
	       coalesce((SELECT state FROM dbshift.runs WHERE migration_id = m.id ORDER BY created_at DESC, id LIMIT 1), ''),
	       EXISTS (SELECT FROM dbshift.runs WHERE migration_id = m.id AND mode = 'live' AND finished_at IS NULL)
	FROM dbshift.migrations m
	JOIN dbshift.connections s ON s.id = m.source_id
	JOIN dbshift.connections t ON t.id = m.target_id
	LEFT JOIN LATERAL (
		SELECT * FROM dbshift.preflight_reports p WHERE p.migration_id = m.id ORDER BY p.id DESC LIMIT 1
	) r ON true `

// Migrations lists plans, newest first.
func (s *Store) Migrations(ctx context.Context) ([]Plan, error) {
	return list[Plan](ctx, s, selectMigrations+"ORDER BY m.created_at DESC, m.id")
}

// Migration returns one plan.
func (s *Store) Migration(ctx context.Context, id string) (Plan, error) {
	rows, err := s.pool.Query(ctx, selectMigrations+"WHERE m.id = $1", id)
	if err != nil {
		return Plan{}, err
	}
	m, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Plan])
	return m, translate(err)
}

// CreateMigration saves a plan. ErrWrongPurpose means the connections are not
// a source and a target.
func (s *Store) CreateMigration(ctx context.Context, actor auth.Principal, in PlanInput) (string, error) {
	var id string
	entry := Entry{Actor: actor, Action: "migration.create", Detail: map[string]any{
		"name": in.Name, "strategy": in.Strategy, "source_id": in.SourceID, "target_id": in.TargetID, "databases": in.Databases,
	}}
	err := s.change(ctx, &entry, func(tx pgx.Tx) error {
		if err := checkPurposes(ctx, tx, in.SourceID, in.TargetID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			INSERT INTO dbshift.migrations (name, strategy, source_id, target_id, databases)
			VALUES ($1, $2, $3, $4, $5) RETURNING id::text`,
			in.Name, in.Strategy, in.SourceID, in.TargetID, in.Databases).Scan(&id)
		entry.Target = "migration:" + id
		return err
	})
	return id, translate(err)
}

// checkPurposes makes sure that a plan has a source and a target, and locks
// both connections against changes until tx ends.
func checkPurposes(ctx context.Context, tx pgx.Tx, sourceID, targetID string) error {
	var source, target string
	err := tx.QueryRow(ctx, `
		SELECT s.purpose, t.purpose FROM dbshift.connections s, dbshift.connections t
		WHERE s.id = $1 AND t.id = $2 FOR SHARE`, sourceID, targetID).Scan(&source, &target)
	if err == nil && (source != "source" || target != "target") {
		return ErrWrongPurpose
	}
	return err
}

// SaveReport stores a compatibility report together with the versions of the
// connections it was made from.
func (s *Store) SaveReport(ctx context.Context, actor auth.Principal, id string, report preflight.Report, source, target time.Time) error {
	blockers := []string{}
	for _, check := range report.Checks {
		if check.Status == preflight.Blocker {
			blockers = append(blockers, check.ID)
		}
	}
	entry := Entry{Actor: actor, Action: "migration.preflight", Target: "migration:" + id,
		Detail: map[string]any{"verdict": report.Verdict, "blockers": blockers}}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO dbshift.preflight_reports (migration_id, verdict, report, source_updated_at, target_updated_at)
			VALUES ($1, $2, $3, $4, $5)`, id, report.Verdict, report, source, target)
		return err
	}))
}

// DeleteMigration removes a plan with its reports and ended runs. The audit
// log keeps their outcomes.
func (s *Store) DeleteMigration(ctx context.Context, actor auth.Principal, id, reason string) error {
	entry := Entry{Actor: actor, Action: "migration.delete", Target: "migration:" + id, Reason: reason}
	return translate(s.change(ctx, &entry, func(tx pgx.Tx) error {
		var name string
		if _, err := tx.Exec(ctx, "SELECT FROM dbshift.migrations WHERE id = $1 FOR UPDATE", id); err != nil {
			return err
		}
		if err := refuseActiveRun(ctx, tx, "m.id = $1", id); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "DELETE FROM dbshift.migrations WHERE id = $1 RETURNING name", id).Scan(&name)
		entry.Detail = map[string]any{"name": name}
		return err
	}))
}
