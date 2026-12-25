// Package workflow defines the states of a migration run and the rules for
// moving between them. It performs no work and stores nothing.
package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
)

// State is where a run is. A run in a working state is doing, or about to do,
// that state's step.
type State string

// The states. A plan that has never been started has no run and is a draft.
const (
	Preflight       State = "PREFLIGHT"
	Bootstrap       State = "BOOTSTRAP"
	Syncing         State = "SYNCING"
	Ready           State = "READY"
	Fencing         State = "FENCING"
	FinalValidation State = "FINAL_VALIDATION"
	Promoting       State = "PROMOTING"
	Routing         State = "ROUTING"
	Verifying       State = "VERIFYING"
	Completed       State = "COMPLETED"

	Failed            State = "FAILED"
	Aborted           State = "ABORTED"
	NeedsIntervention State = "NEEDS_INTERVENTION"
)

var path = []State{Preflight, Bootstrap, Syncing, Ready, Fencing, FinalValidation, Promoting, Routing, Verifying, Completed}

// Working lists the states that have a step, in order.
func Working() []State { return slices.Clone(path[:len(path)-1]) }

// Next returns the state after s once its step is done.
func (s State) Next() State {
	if i := slices.Index(path, s); i >= 0 && i < len(path)-1 {
		return path[i+1]
	}
	return s
}

// Terminal reports whether a run in s has ended.
func (s State) Terminal() bool { return s == Completed || s == Failed || s == Aborted }

// CanAbort reports whether a run in s may simply be abandoned. From fencing
// onwards the source may no longer accept writes, so stopping is not enough.
func (s State) CanAbort() bool {
	i := slices.Index(path, s)
	return i >= 0 && i < slices.Index(path, Fencing)
}

// GiveUp returns where a run goes when the step of s cannot be finished. Only
// the preflight changes nothing; after any other step a person must look.
func (s State) GiveUp() State {
	if s == Preflight {
		return Failed
	}
	return NeedsIntervention
}

// Gate names something a person must approve.
type Gate string

// The gates. Bootstrap replaces what is on the target, and cutover moves
// writes to it.
const (
	NoGate        Gate = ""
	BootstrapGate Gate = "bootstrap"
	CutoverGate   Gate = "cutover"
)

// GateBefore returns the approval needed to enter s from the state before it.
func (s State) GateBefore() Gate {
	switch s {
	case Bootstrap:
		return BootstrapGate
	case Fencing:
		return CutoverGate
	}
	return NoGate
}

// GateOver returns the approval that the work of s relies on.
func (s State) GateOver() Gate {
	switch i := slices.Index(path, s); {
	case i >= slices.Index(path, Fencing):
		return CutoverGate
	case i >= slices.Index(path, Bootstrap):
		return BootstrapGate
	}
	return NoGate
}

// Mode says whether a run may change databases.
type Mode string

// A dry run performs the real preflight, then goes through the other steps
// without touching any database.
const (
	DryRun Mode = "dry_run"
	Live   Mode = "live"
)

// Server is one side of a migration as the preflight found it.
type Server struct {
	Name             string `json:"name"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	Version          string `json:"version"`
	SystemIdentifier string `json:"system_identifier"`
}

// Subject is exactly what people approve.
type Subject struct {
	RunID     string             `json:"run_id"`
	Mode      Mode               `json:"mode"`
	Strategy  preflight.Strategy `json:"strategy"`
	Source    Server             `json:"source"`
	Target    Server             `json:"target"`
	Databases []string           `json:"databases"`
}

// Hash identifies the subject. It covers the run, so an approval can never be
// used for another one.
func (s Subject) Hash() string {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err) // only strings and numbers
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
