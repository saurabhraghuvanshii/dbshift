// Package agent runs beside a target PostgreSQL and does the few things that
// cannot be done over SQL: replace its data directory with a copy of the
// source, run it as a standby, and undo that. It also holds the client that
// the control plane uses to ask for them.
//
// Both sides prove who they are with certificates. The agent accepts fixed
// commands only. It never runs text it was sent.
package agent

import "fmt"

// Phase is how far the agent is with a run.
type Phase string

// The phases. Idle means the server is the one that was there before.
const (
	Idle       Phase = "idle"
	Copying    Phase = "copying"
	Swapping   Phase = "swapping"
	Standby    Phase = "standby"
	Failed     Phase = "failed" // the original server is untouched
	Discarding Phase = "discarding"
)

// Status describes the target machine and the current run.
type Status struct {
	Major            int    `json:"major"`
	SystemIdentifier string `json:"system_identifier"`
	Running          bool   `json:"running"`
	FreeBytes        int64  `json:"free_bytes"`
	DiskBytes        int64  `json:"disk_bytes"`
	// Problem is set if the data directory cannot be replaced.
	Problem string `json:"problem"`

	RunID string `json:"run_id"`
	Phase Phase  `json:"phase"`
	// Error is why the last command failed. It holds no server output.
	Error       string `json:"error"`
	CopiedBytes int64  `json:"copied_bytes"`
	TotalBytes  int64  `json:"total_bytes"` // an estimate made by PostgreSQL
}

// Unfit explains why the agent cannot replace the given server, or returns "".
func (s Status) Unfit(systemIdentifier string, major int) string {
	switch {
	case s.SystemIdentifier != systemIdentifier:
		return "The agent looks after a different PostgreSQL server than this connection."
	case s.Major != major:
		return fmt.Sprintf("The agent uses PostgreSQL %d programs, but this server runs version %d.", s.Major, major)
	case s.Phase != Idle:
		return "The agent is still busy with run " + s.RunID + "."
	}
	return s.Problem
}

// Source is how the target reaches the source.
type Source struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	TLSMode  string `json:"tls_mode"`
	CACert   string `json:"ca_cert"`
}

// CopyRequest asks the agent to replace the target with a standby of the source.
type CopyRequest struct {
	RunID string `json:"run_id"`
	// Token is the fencing token of the worker's lease. A lower one than the
	// agent has seen for this run comes from a worker that was replaced.
	Token        int64  `json:"token"`
	TargetSystem string `json:"target_system"`
	SourceSystem string `json:"source_system"`
	SourceMajor  int    `json:"source_major"`
	Slot         string `json:"slot"`
	Source       Source `json:"source"`
	// Password is a plain string because secret.Value refuses to be encoded.
	Password string `json:"password"`
}

// DiscardRequest asks the agent to put the original server back.
type DiscardRequest struct {
	RunID string `json:"run_id"`
	Token int64  `json:"token"`
}

// Error is an answer from the agent, or a failure to reach it, that is safe to
// show to people.
type Error struct {
	Message string `json:"message"`
	// Refused means the agent understood and will not do it.
	Refused bool  `json:"-"`
	Err     error `json:"-"`
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}
func (e *Error) Unwrap() error { return e.Err }

func refuse(message string) error { return &Error{Message: message, Refused: true} }
