package workload

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// Ledger is an append-only file of intents and outcomes. An intent without an
// outcome, as after a crash of the generator, counts as unknown.
type Ledger struct {
	mu   sync.Mutex
	file *os.File
}

type entry struct {
	ID      string  `json:"id"`
	Outcome Outcome `json:"outcome,omitempty"`
}

// OpenLedger continues a ledger, or starts one. Earlier runs stay in it,
// because their writes are still in the database.
func OpenLedger(path string) (*Ledger, error) {
	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	// Drop a last line that a crash cut short. See ReadLedger.
	if err := file.Truncate(int64(bytes.LastIndexByte(content, '\n') + 1)); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &Ledger{file: file}, nil
}

func (l *Ledger) append(e entry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.file.Write(append(raw, '\n'))
	return err
}

// Intend records an operation before it is sent.
func (l *Ledger) Intend(id string) error { return l.append(entry{ID: id}) }

// Record stores an outcome.
func (l *Ledger) Record(id string, outcome Outcome) error { return l.append(entry{id, outcome}) }

// Close makes the ledger durable.
func (l *Ledger) Close() error { return errors.Join(l.file.Sync(), l.file.Close()) }

// ReadLedger returns the outcome of every operation that was attempted.
func ReadLedger(path string) (map[string]Outcome, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	outcomes := map[string]Outcome{}
	reader := bufio.NewReader(file)
	for line := 1; ; line++ {
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A crash can cut the last line short. Its intent is above it, or
			// it was an intent and nothing had been sent yet.
			return outcomes, nil
		}
		if err != nil {
			return nil, err
		}
		var e entry
		if err := json.Unmarshal(raw, &e); err != nil || e.ID == "" {
			return nil, fmt.Errorf("%s: line %d is damaged", path, line)
		}
		_, seen := outcomes[e.ID]
		switch e.Outcome {
		case "":
			if seen {
				return nil, fmt.Errorf("%s: line %d repeats operation %s", path, line, e.ID)
			}
			outcomes[e.ID] = Unknown
		case Acknowledged, Rejected, Unknown:
			outcomes[e.ID] = e.Outcome
		default:
			return nil, fmt.Errorf("%s: line %d has an outcome that does not exist", path, line)
		}
	}
}
