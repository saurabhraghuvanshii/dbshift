package workload

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Report compares a database with a ledger.
type Report struct {
	Acknowledged int `json:"acknowledged"`
	Rejected     int `json:"rejected"`
	Unknown      int `json:"unknown"`
	// UnknownPresent is how many of the unknown ones turned out to exist.
	UnknownPresent int `json:"unknown_present"`

	// Lost operations were acknowledged and are missing.
	Lost []string `json:"lost"`
	// Changed operations exist with different content.
	Changed []string `json:"changed"`
	// Unexpected operations were rejected or never attempted, but exist.
	Unexpected []string `json:"unexpected"`
	// WrongBalances are accounts that do not add up to their operations.
	WrongBalances []string `json:"wrong_balances"`
}

// OK reports whether nothing is wrong. A report about no writes proves nothing
// and is not OK.
func (r Report) OK() bool {
	return r.Acknowledged > 0 && len(r.Lost)+len(r.Changed)+len(r.Unexpected)+len(r.WrongBalances) == 0
}

// Check reads the workload's tables in one snapshot and compares them.
func Check(ctx context.Context, conn *pgx.Conn, outcomes map[string]Outcome) (Report, error) {
	r := Report{Lost: []string{}, Changed: []string{}, Unexpected: []string{}, WrongBalances: []string{}}
	found := map[string]bool{}
	sums := map[int]int64{}
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT id, account, amount, payload FROM operations")
		if err != nil {
			return err
		}
		var got Operation
		_, err = pgx.ForEachRow(rows, []any{&got.ID, &got.Account, &got.Amount, &got.Payload}, func() error {
			found[got.ID] = true
			sums[got.Account] += got.Amount
			if outcome, attempted := outcomes[got.ID]; !attempted || outcome == Rejected {
				r.Unexpected = append(r.Unexpected, got.ID)
			} else if want, err := regenerate(got.ID); err != nil || want != got {
				r.Changed = append(r.Changed, got.ID)
			}
			return nil
		})
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, "SELECT id, balance FROM accounts ORDER BY id")
		if err != nil {
			return err
		}
		var id int
		var balance int64
		_, err = pgx.ForEachRow(rows, []any{&id, &balance}, func() error {
			if balance != sums[id] {
				r.WrongBalances = append(r.WrongBalances, fmt.Sprintf("account %d has %d, its operations add up to %d", id, balance, sums[id]))
			}
			delete(sums, id)
			return nil
		})
		for id := range sums {
			r.WrongBalances = append(r.WrongBalances, fmt.Sprintf("account %d is missing", id))
		}
		return err
	})
	for id, outcome := range outcomes {
		switch outcome {
		case Acknowledged:
			r.Acknowledged++
			if !found[id] {
				r.Lost = append(r.Lost, id)
			}
		case Rejected:
			r.Rejected++
		case Unknown:
			r.Unknown++
			if found[id] {
				r.UnknownPresent++
			}
		}
	}
	for _, list := range [][]string{r.Lost, r.Changed, r.Unexpected, r.WrongBalances} {
		slices.Sort(list)
	}
	return r, err
}

// regenerate rebuilds an operation from its ID.
func regenerate(id string) (Operation, error) {
	parts := strings.Split(id, "-")
	if len(parts) != 3 {
		return Operation{}, errors.New("not an operation ID")
	}
	seed, err1 := strconv.ParseUint(parts[0], 10, 64)
	writer, err2 := strconv.Atoi(parts[1])
	n, err3 := strconv.Atoi(parts[2])
	return Generate(seed, writer, n), errors.Join(err1, err2, err3)
}

// WaitForReplay waits until the target has everything its source has written so
// far. Without this, a check would confuse lag with loss. Both connections must
// be to the workload's database.
func WaitForReplay(ctx context.Context, source, target *pgx.Conn) error {
	var from, to, position string
	if err := source.QueryRow(ctx, "SELECT system_identifier::text, pg_current_wal_lsn()::text FROM pg_control_system()").Scan(&from, &position); err != nil {
		return fmt.Errorf("read source: %w", err)
	}
	var standing bool
	if err := target.QueryRow(ctx, "SELECT system_identifier::text, pg_is_in_recovery() FROM pg_control_system()").Scan(&to, &standing); err != nil {
		return fmt.Errorf("read target: %w", err)
	}
	arrived := func() (reached bool, err error) {
		err = target.QueryRow(ctx, "SELECT coalesce(pg_last_wal_replay_lsn() >= $1::text::pg_lsn, false)", position).Scan(&reached)
		return reached, err
	}
	switch {
	case from == to && standing:
	case from != to && !standing:
		arrived = func() (bool, error) { return subscribed(ctx, source, target, position) }
	default:
		return errors.New("the target does not follow the source")
	}
	for {
		reached, err := arrived()
		if err != nil {
			return err
		}
		if reached {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the target has not replayed up to %s: %w", position, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// subscribed reports whether DBShift's subscription has copied every table and
// confirmed everything up to position.
func subscribed(ctx context.Context, source, target *pgx.Conn, position string) (reached bool, err error) {
	var slot string
	var copied bool
	err = target.QueryRow(ctx, `
		SELECT subslotname::text, NOT EXISTS (SELECT FROM pg_subscription_rel WHERE srsubid = s.oid AND srsubstate <> 'r')
		FROM pg_subscription s JOIN pg_database d ON d.oid = subdbid
		WHERE datname = current_database() AND starts_with(subslotname::text, 'dbshift_')`).Scan(&slot, &copied)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errors.New("the target does not follow the source")
	}
	if err != nil || !copied {
		return false, err
	}
	// The slot's name is unique, so finding it proves that this is the source.
	err = source.QueryRow(ctx, "SELECT coalesce(confirmed_flush_lsn >= $2::text::pg_lsn, false) FROM pg_replication_slots WHERE slot_name = $1", slot, position).Scan(&reached)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errors.New("the source has no slot for the target")
	}
	return reached, err
}
