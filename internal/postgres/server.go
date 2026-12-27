package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// ServerState is what one server says about its WAL. A value the server or the
// role could not provide is nil, never a guess.
type ServerState struct {
	// At is the server's own clock.
	At               time.Time `json:"at"`
	SystemIdentifier string    `json:"system_identifier"`
	InRecovery       bool      `json:"in_recovery"`
	Timeline         int32     `json:"timeline"`
	// Position is the end of WAL on a primary, and the end of what was
	// replayed on a standby. Bytes is the same as a number.
	Position      *string `json:"position"`
	PositionBytes *int64  `json:"position_bytes"`
	// FullView is false if the role lacks pg_monitor, so that positions of
	// standbys and the size of the WAL directory are hidden from it.
	FullView bool `json:"full_view"`
	// WALDirBytes is the disk space that WAL files use.
	WALDirBytes *int64 `json:"wal_dir_bytes"`
	// SlotLimitBytes is max_slot_wal_keep_size, nil if there is no limit.
	SlotLimitBytes *int64       `json:"slot_limit_bytes"`
	Archive        Archive      `json:"archive"`
	Slots          []ServerSlot `json:"slots"`
	Senders        []WALSender  `json:"senders"`
	// Clients is not part of the stored measurement.
	Clients *Clients `json:"-"`
}

// Archive is how WAL archiving goes.
type Archive struct {
	// Mode is off, on or always. Off also on a standby whose mode is on,
	// because that archives nothing.
	Mode string `json:"mode"`
	// Configured is false if there is no command or library to archive with.
	Configured   bool       `json:"configured"`
	Archived     int64      `json:"archived"`
	LastArchived *time.Time `json:"last_archived"`
	Failed       int64      `json:"failed"`
	LastFailed   *time.Time `json:"last_failed"`
	// Waiting is how many finished files are not archived yet.
	Waiting *int64 `json:"waiting"`
}

// ServerSlot is a replication slot. What it retains is disk space, and says
// nothing about how far its reader is behind.
type ServerSlot struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // physical or logical
	Database string `json:"database"`
	Active   bool   `json:"active"`
	// Synced slots are copies of another server's, and never active here.
	Synced    bool   `json:"synced"`
	WALStatus string `json:"wal_status"`
	// RetainedBytes is nil if the slot keeps no WAL.
	RetainedBytes *int64 `json:"retained_bytes"`
	// SafeBytes is how much WAL may still be written before the slot can be
	// lost. Nil if there is no limit.
	SafeBytes *int64 `json:"safe_bytes"`
	// InactiveSince comes from PostgreSQL 17 and newer. For older servers it
	// is when DBShift first saw the slot unused.
	InactiveSince *time.Time `json:"inactive_since"`
}

// WALSender is a connected reader of WAL. The four distances tell where a delay
// arises: in sending, in the network, on the reader's disk, or in applying.
type WALSender struct {
	PID         int32   `json:"pid"`
	Application string  `json:"application"`
	Slot        string  `json:"slot"`
	Type        string  `json:"type"` // physical, logical, or empty without a slot
	State       string  `json:"state"`
	Sent        *string `json:"sent"`
	Written     *string `json:"written"`
	Flushed     *string `json:"flushed"`
	Replayed    *string `json:"replayed"`
	// Behind is counted from the end of the server's WAL.
	SentBehind    *int64 `json:"sent_behind"`
	WriteBehind   *int64 `json:"write_behind"`
	FlushBehind   *int64 `json:"flush_behind"`
	ReplayBehind  *int64 `json:"replay_behind"`
	ReplayDelayMS *int64 `json:"replay_delay_ms"`
	ReplayedBytes *int64 `json:"replayed_bytes"`
}

// ReadServer reads a server's WAL, slots, readers and archiving in one
// read-only transaction.
func ReadServer(ctx context.Context, policy destination.Policy, params Params) (*ServerState, error) {
	s := &ServerState{}
	err := inspect(ctx, policy, params, func(tx pgx.Tx) error {
		var walDir, archiveDir bool
		err := tx.QueryRow(ctx, `
			SELECT clock_timestamp(), (SELECT system_identifier::text FROM pg_control_system()), r.recovering,
			       coalesce((SELECT nullif(received_tli, 0) FROM pg_stat_wal_receiver), (SELECT timeline_id FROM pg_control_checkpoint())),
			       r.lsn::text, pg_wal_lsn_diff(r.lsn, '0/0')::bigint, pg_has_role(current_user, 'pg_monitor', 'USAGE'),
			       (SELECT nullif(setting, '-1')::bigint * 1024 * 1024 FROM pg_settings WHERE name = 'max_slot_wal_keep_size'),
			       CASE WHEN r.recovering AND current_setting('archive_mode') = 'on' THEN 'off' ELSE current_setting('archive_mode') END,
			       current_setting('archive_command') NOT IN ('', '(disabled)') OR current_setting('archive_library') <> '',
			       a.archived_count, a.last_archived_time, a.failed_count, a.last_failed_time,
			       has_function_privilege('pg_ls_waldir()', 'EXECUTE'), has_function_privilege('pg_ls_archive_statusdir()', 'EXECUTE')
			FROM pg_stat_archiver a, (SELECT pg_is_in_recovery() AS recovering,
			       CASE WHEN pg_is_in_recovery() THEN pg_last_wal_replay_lsn() ELSE pg_current_wal_lsn() END AS lsn) r`).Scan(
			&s.At, &s.SystemIdentifier, &s.InRecovery, &s.Timeline, &s.Position, &s.PositionBytes, &s.FullView, &s.SlotLimitBytes,
			&s.Archive.Mode, &s.Archive.Configured, &s.Archive.Archived, &s.Archive.LastArchived, &s.Archive.Failed, &s.Archive.LastFailed,
			&walDir, &archiveDir)
		if err != nil {
			return err
		}
		if walDir {
			if err := tx.QueryRow(ctx, "SELECT coalesce(sum(size), 0)::bigint FROM pg_ls_waldir()").Scan(&s.WALDirBytes); err != nil {
				return err
			}
		}
		if archiveDir {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_ls_archive_statusdir() WHERE name LIKE '%.ready'`).Scan(&s.Archive.Waiting); err != nil {
				return err
			}
		}
		// Columns that older versions lack are read through JSON.
		rows, err := tx.Query(ctx, `
			SELECT slot_name::text, slot_type, coalesce(database::text, ''), active, coalesce((to_jsonb(s)->>'synced')::boolean, false),
			       coalesce(wal_status, ''), greatest(pg_wal_lsn_diff($1::text::pg_lsn, restart_lsn), 0)::bigint, safe_wal_size,
			       (to_jsonb(s)->>'inactive_since')::timestamptz
			FROM pg_replication_slots s ORDER BY 1 LIMIT 1000`, s.Position)
		if err != nil {
			return err
		}
		if s.Slots, err = pgx.AppendRows([]ServerSlot{}, rows, pgx.RowToStructByPos[ServerSlot]); err != nil {
			return err
		}
		// Readers go on while this runs, so they can seem ahead of the end.
		rows, err = tx.Query(ctx, `
			SELECT r.pid, coalesce(r.application_name, ''), coalesce(s.slot_name::text, ''), coalesce(s.slot_type, ''), coalesce(r.state, ''),
			       r.sent_lsn::text, r.write_lsn::text, r.flush_lsn::text, r.replay_lsn::text,
			       greatest(pg_wal_lsn_diff(e.lsn, r.sent_lsn), 0)::bigint, greatest(pg_wal_lsn_diff(e.lsn, r.write_lsn), 0)::bigint,
			       greatest(pg_wal_lsn_diff(e.lsn, r.flush_lsn), 0)::bigint, greatest(pg_wal_lsn_diff(e.lsn, r.replay_lsn), 0)::bigint,
			       (extract(epoch FROM r.replay_lag) * 1000)::bigint, pg_wal_lsn_diff(r.replay_lsn, '0/0')::bigint
			FROM pg_stat_replication r LEFT JOIN pg_replication_slots s ON s.active_pid = r.pid, (SELECT $1::text::pg_lsn AS lsn) e
			ORDER BY 3, 2, 1 LIMIT 1000`, s.Position)
		if err != nil {
			return err
		}
		if s.Senders, err = pgx.AppendRows([]WALSender{}, rows, pgx.RowToStructByPos[WALSender]); err != nil {
			return err
		}
		s.Clients, err = readClients(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}
