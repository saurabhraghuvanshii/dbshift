package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// Slot is a replication slot on the source.
type Slot struct {
	Active bool `json:"active"`
	// WALStatus is reserved, extended, unreserved or lost.
	WALStatus string `json:"wal_status"`
	// RetainedBytes is how much WAL the source keeps for the slot.
	RetainedBytes *int64 `json:"retained_bytes"`
}

// Sender is the source's view of a connected standby. Positions are how many
// bytes the standby is behind.
type Sender struct {
	State       string `json:"state"`
	SentBehind  *int64 `json:"sent_behind"`
	WriteBehind *int64 `json:"write_behind"`
	FlushBehind *int64 `json:"flush_behind"`
	// ReplayBehind covers everything until the change is visible.
	ReplayBehind *int64 `json:"replay_behind"`
	// ReplayDelayMS is empty while there is nothing to replay.
	ReplayDelayMS *int64 `json:"replay_delay_ms"`
}

// SourceState is the source's side of physical replication.
type SourceState struct {
	SystemIdentifier string `json:"system_identifier"`
	InRecovery       bool   `json:"in_recovery"`
	Timeline         int32  `json:"timeline"`
	// Position is the end of the source's WAL.
	Position string `json:"position"`
	// Slot is nil if it does not exist, Sender if no standby is connected.
	Slot   *Slot   `json:"slot"`
	Sender *Sender `json:"sender"`
}

// TargetState is the standby's side.
type TargetState struct {
	SystemIdentifier string  `json:"system_identifier"`
	InRecovery       bool    `json:"in_recovery"`
	Timeline         int32   `json:"timeline"`
	Received         *string `json:"received"`
	Replayed         *string `json:"replayed"`
	ReplayPaused     bool    `json:"replay_paused"`
}

// ReadSource reads the source's side of the replication that uses slot.
func ReadSource(ctx context.Context, policy destination.Policy, params Params, slot string) (SourceState, error) {
	var s SourceState
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT (SELECT system_identifier::text FROM pg_control_system()), pg_is_in_recovery(),
			       (SELECT timeline_id FROM pg_control_checkpoint()),
			       CASE WHEN pg_is_in_recovery() THEN '0/0' ELSE pg_current_wal_lsn()::text END`).Scan(
			&s.SystemIdentifier, &s.InRecovery, &s.Timeline, &s.Position)
		if err != nil || s.InRecovery {
			return err
		}
		s.Slot, s.Sender, err = readSlot(ctx, tx, slot)
		return err
	})
	return s, err
}

// readSlot reads a slot and the connection that uses it. Either may be nil.
func readSlot(ctx context.Context, tx pgx.Tx, name string) (*Slot, *Sender, error) {
	slot, sender := &Slot{}, &Sender{}
	var pid *int32
	err := tx.QueryRow(ctx, `
		SELECT active, coalesce(wal_status, ''), pg_wal_lsn_diff(pg_current_wal_lsn(), restart_lsn)::bigint, active_pid
		FROM pg_replication_slots WHERE slot_name = $1`, name).Scan(&slot.Active, &slot.WALStatus, &slot.RetainedBytes, &pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil || pid == nil {
		return slot, nil, err
	}
	// The end of WAL is read first, so the other side can seem ahead of it.
	err = tx.QueryRow(ctx, `
		WITH now AS MATERIALIZED (SELECT pg_current_wal_lsn() AS lsn)
		SELECT coalesce(state, ''), greatest(pg_wal_lsn_diff(lsn, sent_lsn), 0)::bigint,
		       greatest(pg_wal_lsn_diff(lsn, write_lsn), 0)::bigint, greatest(pg_wal_lsn_diff(lsn, flush_lsn), 0)::bigint,
		       greatest(pg_wal_lsn_diff(lsn, replay_lsn), 0)::bigint, (extract(epoch FROM replay_lag) * 1000)::bigint
		FROM pg_stat_replication, now WHERE pid = $1`, *pid).Scan(
		&sender.State, &sender.SentBehind, &sender.WriteBehind, &sender.FlushBehind, &sender.ReplayBehind, &sender.ReplayDelayMS)
	if errors.Is(err, pgx.ErrNoRows) {
		return slot, nil, nil
	}
	return slot, sender, err
}

// ReadTarget reads the standby's side. reached says whether it has replayed
// everything up to position, which must come from the same WAL history.
func ReadTarget(ctx context.Context, policy destination.Policy, params Params, position string) (t TargetState, reached bool, err error) {
	err = inspect(ctx, policy, params, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT (SELECT system_identifier::text FROM pg_control_system()), pg_is_in_recovery(),
			       coalesce((SELECT nullif(received_tli, 0) FROM pg_stat_wal_receiver), (SELECT timeline_id FROM pg_control_checkpoint())),
			       pg_last_wal_receive_lsn()::text, pg_last_wal_replay_lsn()::text,
			       CASE WHEN pg_is_in_recovery() THEN pg_is_wal_replay_paused() ELSE false END,
			       coalesce(pg_last_wal_replay_lsn() >= $1::text::pg_lsn, false)`, position).Scan(
			&t.SystemIdentifier, &t.InRecovery, &t.Timeline, &t.Received, &t.Replayed, &t.ReplayPaused, &reached)
	})
	return t, reached, err
}

// change runs fn outside a transaction on a connection that may write.
func change(ctx context.Context, policy destination.Policy, params Params, fn func(*pgx.Conn) error) error {
	cfg, err := params.config(policy)
	if err != nil {
		return &Problem{"invalid_settings", "The connection settings are not valid.", err}
	}
	cfg.RuntimeParams["default_transaction_read_only"] = "off"
	cfg.RuntimeParams["statement_timeout"] = "30000"
	cfg.RuntimeParams["lock_timeout"] = "10000"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return explain(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if err := fn(conn); err != nil {
		if SQLState(err) == "42501" {
			return &Problem{"insufficient_privilege", "This role lacks a privilege for something DBShift has to change. The control plane log has the details.", err}
		}
		return explain(err)
	}
	return nil
}

// EnsureSlot creates a physical slot that keeps WAL from now on, unless it
// already exists.
func EnsureSlot(ctx context.Context, policy destination.Policy, params Params, slot string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `
			SELECT pg_create_physical_replication_slot($1, true)
			WHERE NOT EXISTS (SELECT FROM pg_replication_slots WHERE slot_name = $1)`, slot)
		return err
	})
}

// DropSlot removes a slot if it exists. A standby that still uses it makes
// this fail.
func DropSlot(ctx context.Context, policy destination.Policy, params Params, slot string) error {
	return change(ctx, policy, params, func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", slot)
		return err
	})
}
