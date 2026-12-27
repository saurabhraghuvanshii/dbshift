package metadata

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// Measured is one measurement of a server.
type Measured struct {
	Server *postgres.ServerState `json:"server"`
	// WALPerSecond is how fast the server writes WAL, or replays it if it is a
	// standby. Nil until two measurements can be compared.
	WALPerSecond *float64 `json:"wal_per_second"`
	// ReplayedPerSecond is how fast each reader applies WAL, by process ID.
	ReplayedPerSecond map[int32]float64 `json:"replayed_per_second"`
	// The disk is known only for servers with an agent.
	DiskFreeBytes  *int64 `json:"disk_free_bytes"`
	DiskTotalBytes *int64 `json:"disk_total_bytes"`
	AgentProblem   string `json:"agent_problem"`

	// Consumers is stored by itself.
	Consumers *ConsumerSample `json:"-"`
}

// Limits say when a server needs attention.
type Limits struct {
	WALBytes int64 `json:"wal_bytes"`
	LagBytes int64 `json:"lag_bytes"`
}

// How serious an alert is.
const (
	Warning  = "warning"
	Critical = "critical"
)

// Alert is something about a server that needs attention.
type Alert struct {
	Kind     string `json:"kind"`
	Subject  string `json:"subject"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// AlertChange says that an alert was opened, changed its severity, or was resolved.
type AlertChange struct {
	Alert
	Change string
}

// Due is a server that a collector has claimed.
type Due struct {
	ConnectionID string
	Token        int64
	AgentAddress string
	Limits       Limits
	Failures     int
	Before       *Measured
	// The live physical run that is replacing this server, if any.
	MigrationID string
	RunID       string
}

// ClaimMeasurement returns a server that is due, or nil.
func (s *Store) ClaimMeasurement(ctx context.Context, lease time.Duration) (*Due, error) {
	d := &Due{}
	err := s.pool.QueryRow(ctx, `
		WITH claimed AS (
			UPDATE dbshift.server_status SET measure_token = measure_token + 1, next_measure_at = now() + $1::interval
			WHERE connection_id = (SELECT connection_id FROM dbshift.server_status WHERE next_measure_at <= now()
			                       ORDER BY next_measure_at LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING *)
		SELECT c.id::text, s.measure_token, c.agent_address, s.wal_limit_bytes, s.lag_limit_bytes, s.failures, s.measured,
		       coalesce(r.migration_id::text, ''), coalesce(r.id::text, '')
		FROM claimed s JOIN dbshift.connections c ON c.id = s.connection_id
		LEFT JOIN LATERAL (
			SELECT r.id, r.migration_id FROM dbshift.runs r JOIN dbshift.migrations m ON m.id = r.migration_id
			WHERE r.target_id = c.id AND r.mode = 'live' AND r.finished_at IS NULL AND m.strategy = 'physical') r ON true`, lease).Scan(
		&d.ConnectionID, &d.Token, &d.AgentAddress, &d.Limits.WALBytes, &d.Limits.LagBytes, &d.Failures, &d.Before, &d.MigrationID, &d.RunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// How long history is kept.
const (
	sampleAge = 24 * time.Hour
	alertAge  = 30 * 24 * time.Hour
	// unreachableAfter is longer than most restarts.
	unreachableAfter = time.Minute
)

// SaveMeasurement stores a measurement and makes alerts the only open ones. It
// does nothing if the connection was changed or claimed again since.
func (s *Store) SaveMeasurement(ctx context.Context, d Due, m Measured, alerts []Alert, next time.Duration) (changes []AlertChange, err error) {
	var kept, behind *int64
	if len(m.Server.Slots) == 0 {
		kept = new(int64)
	}
	for _, slot := range m.Server.Slots {
		kept = larger(kept, slot.RetainedBytes)
	}
	for _, sender := range m.Server.Senders {
		behind = larger(behind, sender.ReplayBehind)
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		changes = nil
		if err := lockConnection(ctx, tx, d.ConnectionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE dbshift.server_status SET measured = $3, measured_at = now(), problem = '', failures = 0, failing_since = NULL,
				next_measure_at = now() + $4::interval
			WHERE connection_id = $1 AND measure_token = $2`, d.ConnectionID, d.Token, m, next)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dbshift.server_samples (connection_id, kept_bytes, behind_bytes, wal_dir_bytes, wal_per_second)
			VALUES ($1, $2, $3, $4, $5)`, d.ConnectionID, kept, behind, m.Server.WALDirBytes, m.WALPerSecond); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM dbshift.server_samples WHERE connection_id = $1 AND at < now() - $2::interval", d.ConnectionID, sampleAge); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM dbshift.alerts WHERE connection_id = $1 AND resolved_at < now() - $2::interval", d.ConnectionID, alertAge); err != nil {
			return err
		}
		if m.Consumers != nil {
			if err := saveConsumers(ctx, tx, d.ConnectionID, *m.Consumers); err != nil {
				return err
			}
		}
		changes, err = updateAlerts(ctx, tx, d.ConnectionID, alerts, true)
		return err
	})
	return changes, err
}

// lockConnection takes the lock that new samples and alerts need anyway, but
// before the status row, as changes of the connection do. The other order
// could deadlock with them.
func lockConnection(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "SELECT FROM dbshift.connections WHERE id = $1 FOR KEY SHARE", id)
	return err
}

func larger(a, b *int64) *int64 {
	if a == nil || b != nil && *b > *a {
		return b
	}
	return a
}

// updateAlerts opens and changes alerts. With all, it also resolves the open
// ones that are not in the list. The caller holds the server's status row.
func updateAlerts(ctx context.Context, tx pgx.Tx, connectionID string, alerts []Alert, all bool) (changes []AlertChange, err error) {
	rows, err := tx.Query(ctx, "SELECT kind, subject, severity, message FROM dbshift.alerts WHERE connection_id = $1 AND resolved_at IS NULL", connectionID)
	if err != nil {
		return nil, err
	}
	open, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Alert])
	if err != nil {
		return nil, err
	}
	same := func(a Alert) func(Alert) bool {
		return func(b Alert) bool { return a.Kind == b.Kind && a.Subject == b.Subject }
	}
	const at = " WHERE connection_id = $1 AND kind = $2 AND subject = $3 AND resolved_at IS NULL"
	for _, alert := range alerts {
		i := slices.IndexFunc(open, same(alert))
		switch {
		case i < 0:
			changes = append(changes, AlertChange{alert, "opened"})
			_, err = tx.Exec(ctx, "INSERT INTO dbshift.alerts (connection_id, kind, subject, severity, message) VALUES ($1, $2, $3, $4, $5)",
				connectionID, alert.Kind, alert.Subject, alert.Severity, alert.Message)
		case open[i] != alert:
			if open[i].Severity != alert.Severity {
				changes = append(changes, AlertChange{alert, "changed"})
			}
			_, err = tx.Exec(ctx, "UPDATE dbshift.alerts SET severity = $4, message = $5"+at,
				connectionID, alert.Kind, alert.Subject, alert.Severity, alert.Message)
		}
		if err != nil {
			return nil, err
		}
	}
	for _, alert := range open {
		if !all || slices.ContainsFunc(alerts, same(alert)) {
			continue
		}
		changes = append(changes, AlertChange{alert, "resolved"})
		if _, err := tx.Exec(ctx, "UPDATE dbshift.alerts SET resolved_at = now()"+at, connectionID, alert.Kind, alert.Subject); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

// FailMeasurement records that a server could not be measured. Its other
// alerts stay open, because nothing shows that they are over.
func (s *Store) FailMeasurement(ctx context.Context, d Due, problem string, next time.Duration) (changes []AlertChange, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		changes = nil
		if err := lockConnection(ctx, tx, d.ConnectionID); err != nil {
			return err
		}
		var lasting bool
		err := tx.QueryRow(ctx, `
			UPDATE dbshift.server_status SET problem = $3, failures = failures + 1, failing_since = coalesce(failing_since, now()),
				next_measure_at = now() + $4::interval
			WHERE connection_id = $1 AND measure_token = $2 RETURNING failing_since <= now() - $5::interval`,
			d.ConnectionID, d.Token, problem, next, unreachableAfter).Scan(&lasting)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !lasting {
			return err
		}
		changes, err = updateAlerts(ctx, tx, d.ConnectionID, []Alert{{
			Kind: "unreachable", Severity: Critical, Message: "DBShift cannot measure this server, so it cannot see new problems either. " + problem,
		}}, false)
		return err
	})
	return changes, err
}

// SkipMeasurement records why there is nothing to measure at the moment.
func (s *Store) SkipMeasurement(ctx context.Context, d Due, why string, next time.Duration) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE dbshift.server_status SET problem = $3, next_measure_at = now() + $4::interval
		WHERE connection_id = $1 AND measure_token = $2`, d.ConnectionID, d.Token, why, next)
	return err
}

// ServerStatus is a server as last measured.
type ServerStatus struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Purpose    string     `json:"purpose"`
	MeasuredAt *time.Time `json:"measured_at"`
	// Problem says why the latest attempt failed. Measured is then older.
	Problem  string    `json:"problem"`
	Measured *Measured `json:"measured"`
	Limits   Limits    `json:"limits"`
}

const selectServers = `
	SELECT c.id::text, c.name, c.purpose, s.measured_at, s.problem, s.measured, s.wal_limit_bytes, s.lag_limit_bytes
	FROM dbshift.server_status s JOIN dbshift.connections c ON c.id = s.connection_id `

func scanServer(row pgx.CollectableRow) (s ServerStatus, err error) {
	err = row.Scan(&s.ID, &s.Name, &s.Purpose, &s.MeasuredAt, &s.Problem, &s.Measured, &s.Limits.WALBytes, &s.Limits.LagBytes)
	return s, err
}

// Servers lists every registered server by name.
func (s *Store) Servers(ctx context.Context) ([]ServerStatus, error) {
	rows, err := s.pool.Query(ctx, selectServers+"ORDER BY c.name")
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]ServerStatus{}, rows, scanServer)
}

// Server returns one server.
func (s *Store) Server(ctx context.Context, id string) (ServerStatus, error) {
	rows, err := s.pool.Query(ctx, selectServers+"WHERE c.id = $1", id)
	if err != nil {
		return ServerStatus{}, err
	}
	found, err := pgx.CollectExactlyOneRow(rows, scanServer)
	return found, translate(err)
}

// Sample is the highest of each value within one interval.
type Sample struct {
	At           time.Time `json:"at"`
	KeptBytes    *int64    `json:"kept_bytes"`
	BehindBytes  *int64    `json:"behind_bytes"`
	WALDirBytes  *int64    `json:"wal_dir_bytes"`
	WALPerSecond *float64  `json:"wal_per_second"`
}

// Samples returns a server's recent history, oldest first. An interval without
// a measurement is missing.
func (s *Store) Samples(ctx context.Context, id string, since, interval time.Duration) ([]Sample, error) {
	return list[Sample](ctx, s, `
		SELECT date_bin($3::interval, at, 'epoch') AS bin, max(kept_bytes), max(behind_bytes), max(wal_dir_bytes), max(wal_per_second)
		FROM dbshift.server_samples WHERE connection_id = $1 AND at > now() - $2::interval GROUP BY bin ORDER BY bin`, id, since, interval)
}

// AlertRecord is a stored alert.
type AlertRecord struct {
	ID             int64      `json:"id"`
	ConnectionID   string     `json:"connection_id"`
	ConnectionName string     `json:"connection_name"`
	Kind           string     `json:"kind"`
	Subject        string     `json:"subject"`
	Severity       string     `json:"severity"`
	Message        string     `json:"message"`
	OpenedAt       time.Time  `json:"opened_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
}

// Alerts lists open alerts, the most severe first, or resolved ones, the
// latest first. An empty connectionID means every server.
func (s *Store) Alerts(ctx context.Context, connectionID string, resolved bool, limit int) ([]AlertRecord, error) {
	return list[AlertRecord](ctx, s, `
		SELECT a.id, c.id::text, c.name, a.kind, a.subject, a.severity, a.message, a.opened_at, a.resolved_at
		FROM dbshift.alerts a JOIN dbshift.connections c ON c.id = a.connection_id
		WHERE ($1 = '' OR c.id::text = $1) AND (a.resolved_at IS NOT NULL) = $2
		ORDER BY a.resolved_at DESC, a.severity = 'critical' DESC, a.opened_at DESC, a.id LIMIT $3`, connectionID, resolved, limit)
}

// SetLimits changes when a server needs attention, and has it measured now.
func (s *Store) SetLimits(ctx context.Context, actor auth.Principal, id string, limits Limits, reason string) error {
	entry := Entry{Actor: actor, Action: "connection.limits", Target: "connection:" + id, Reason: reason,
		Detail: map[string]any{"wal_bytes": limits.WALBytes, "lag_bytes": limits.LagBytes}}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE dbshift.server_status SET wal_limit_bytes = $2, lag_limit_bytes = $3 WHERE connection_id = $1", id, limits.WALBytes, limits.LagBytes)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return measureAgain(ctx, tx, id)
	})
}

// measureAgain makes a server due and discards a measurement in progress.
func measureAgain(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "UPDATE dbshift.server_status SET measure_token = measure_token + 1, next_measure_at = now() WHERE connection_id = $1", id)
	return err
}

// SlotOwner is the run that made a slot.
type SlotOwner struct {
	RunID         string `json:"-"`
	MigrationID   string `json:"migration_id"`
	MigrationName string `json:"migration_name"`
	// Active means that the run still needs the slot.
	Active bool `json:"active"`
}

// SlotOwners finds the runs that made the given slots, by slot name. A slot of
// someone else, or of a deleted plan, is missing.
func (s *Store) SlotOwners(ctx context.Context, slots []postgres.ServerSlot) (map[string]SlotOwner, error) {
	byRun := map[string][]string{}
	for _, slot := range slots {
		// See physical.SlotName and logical's object names.
		if rest, ours := strings.CutPrefix(slot.Name, "dbshift_"); ours {
			run, _, _ := strings.Cut(rest, "_")
			byRun[run] = append(byRun[run], slot.Name)
		}
	}
	owners := map[string]SlotOwner{}
	if len(byRun) == 0 {
		return owners, nil
	}
	runs := []string{}
	for run := range byRun {
		runs = append(runs, run)
	}
	found, err := list[SlotOwner](ctx, s, `
		SELECT replace(r.id::text, '-', ''), m.id::text, m.name, r.finished_at IS NULL
		FROM dbshift.runs r JOIN dbshift.migrations m ON m.id = r.migration_id WHERE replace(r.id::text, '-', '') = ANY($1)`, runs)
	for _, owner := range found {
		for _, slot := range byRun[owner.RunID] {
			owners[slot] = owner
		}
	}
	return owners, err
}
