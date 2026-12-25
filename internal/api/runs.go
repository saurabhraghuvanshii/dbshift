package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

type commandBody struct {
	// Mode is used by start, Gate and PlanHash by approve, Force by abort.
	Mode     workflow.Mode `json:"mode,omitempty"`
	Gate     workflow.Gate `json:"gate,omitempty"`
	PlanHash string        `json:"plan_hash,omitempty"`
	Force    bool          `json:"force,omitempty"`
	Reason   string        `json:"reason"`
}

// command handles a request that acts on a plan's run. Repeating it with the
// same Idempotency-Key has no further effect.
func (s *Server) command(run func(w http.ResponseWriter, r *http.Request, c metadata.Command, body commandBody) error) handler {
	return func(w http.ResponseWriter, r *http.Request, who auth.Principal) {
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if len(key) < 8 || !plain(key, 200) {
			writeError(w, http.StatusBadRequest, "idempotency_key", "Send an Idempotency-Key header of 8 to 200 characters, new for each action.")
			return
		}
		var body commandBody
		if !decode(w, r, &body) {
			return
		}
		if body.Reason, ok = validReason(w, body.Reason); !ok {
			return
		}
		raw, err := json.Marshal(body)
		if err != nil {
			s.internalError(w, "encode command", err)
			return
		}
		hash := sha256.Sum256(append([]byte(r.URL.Path+"\n"), raw...))
		err = run(w, r, metadata.Command{Actor: who, MigrationID: id, Key: key, RequestHash: hash[:], Reason: body.Reason}, body)
		if errors.Is(err, errAnswered) {
			return
		}
		if err != nil {
			s.storeError(w, "run command", err)
			return
		}
		s.respondWithMigration(w, r, http.StatusAccepted, id)
	}
}

var errAnswered = errors.New("response already written")

func (s *Server) startRun(w http.ResponseWriter, r *http.Request, c metadata.Command, body commandBody) error {
	switch body.Mode {
	case workflow.DryRun:
		return s.store.StartRun(r.Context(), c, body.Mode)
	case workflow.Live:
		plan, err := s.store.Migration(r.Context(), c.MigrationID)
		if err != nil {
			return err
		}
		if plan.Strategy == preflight.Physical {
			return s.store.StartRun(r.Context(), c, body.Mode)
		}
		writeError(w, http.StatusConflict, "not_available", "DBShift cannot do logical replication yet. Only dry runs are possible.")
	default:
		invalid(w, "Mode must be dry_run or live.")
	}
	return errAnswered
}

func (s *Server) approveRun(w http.ResponseWriter, r *http.Request, c metadata.Command, body commandBody) error {
	// No role that a token can have allows this. Check anyway: an approval
	// must come from a person.
	if c.Actor.Kind != auth.KindUser {
		writeError(w, http.StatusForbidden, "forbidden", "Only a signed-in person can approve.")
		return errAnswered
	}
	if body.Gate == workflow.CutoverGate {
		run, err := s.store.LatestRun(r.Context(), c.MigrationID)
		if err != nil {
			return err
		}
		if run != nil && run.Mode == workflow.Live {
			writeError(w, http.StatusConflict, "not_available", "DBShift cannot cut over yet. The target keeps following the source until you abort.")
			return errAnswered
		}
	}
	return s.store.ApproveRun(r.Context(), c, body.Gate, body.PlanHash)
}

func (s *Server) abortRun(_ http.ResponseWriter, r *http.Request, c metadata.Command, body commandBody) error {
	return s.store.AbortRun(r.Context(), c, body.Force)
}

func (s *Server) resumeRun(_ http.ResponseWriter, r *http.Request, c metadata.Command, _ commandBody) error {
	return s.store.ResumeRun(r.Context(), c)
}

// How the event stream behaves.
const (
	streamPoll      = time.Second
	streamHeartbeat = 10 * time.Second
	streamBatch     = 200
	streamsEach     = 20
)

// streams counts open event streams per principal.
type streams struct {
	mu   sync.Mutex
	open map[string]int
}

func (s *streams) enter(who auth.Principal) (leave func(), ok bool) {
	key := who.Kind + ":" + who.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[key] >= streamsEach {
		return nil, false
	}
	if s.open == nil {
		s.open = map[string]int{}
	}
	s.open[key]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.open[key]--; s.open[key] == 0 {
			delete(s.open, key)
		}
	}, true
}

// streamEvents sends a plan's events as they happen, starting after the one
// named by Last-Event-ID (or ?after=). Events are read from the database, so
// a client can continue at any server after any interruption. If events it
// missed have been deleted, it gets a "reset" and must load the plan again.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	from := r.Header.Get("Last-Event-ID")
	if from == "" {
		from = r.URL.Query().Get("after")
	}
	var after int64
	if from != "" {
		var err error
		if after, err = strconv.ParseInt(from, 10, 64); err != nil || after < 0 {
			invalid(w, "Last-Event-ID must be the ID of an event.")
			return
		}
	}
	events, missed, err := s.store.Events(r.Context(), id, after, streamBatch)
	if err != nil {
		s.storeError(w, "read events", err)
		return
	}
	leave, ok := s.streams.enter(who)
	if !ok {
		tooManyRequests(w)
		return
	}
	defer leave()

	w.Header().Set("Content-Type", "text/event-stream")
	// no-transform stops the console from compressing, and so delaying, events.
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	out := http.NewResponseController(w)
	ticker := time.NewTicker(streamPoll)
	defer ticker.Stop()
	checked := time.Now()
	message := "retry: 2000\n\n"
	for {
		if missed {
			message += "event: reset\ndata: {}\n\n"
		}
		for _, event := range events {
			data, err := json.Marshal(event)
			if err != nil {
				s.log.Error("cannot encode event", "event", event.ID, "error", err)
				return
			}
			message += fmt.Sprintf("id: %d\nevent: run\ndata: %s\n\n", event.ID, data)
			after = event.ID
		}
		if time.Since(checked) >= streamHeartbeat {
			// A person who signed out or lost their role must not keep watching.
			if now, err := s.principal(r); err != nil || !now.Can(auth.ReadMigrations) {
				return
			}
			checked = time.Now()
			message += ": still here\n\n"
		}
		if message != "" {
			_ = out.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := w.Write([]byte(message)); err != nil || out.Flush() != nil {
				return
			}
			message = ""
		}
		if len(events) < streamBatch {
			select {
			case <-r.Context().Done():
				return
			case <-s.stopping:
				return
			case <-ticker.C:
			}
		}
		if events, missed, err = s.store.Events(r.Context(), id, after, streamBatch); err != nil {
			// The client reconnects and continues where it was.
			return
		}
	}
}

// replication measures a live run's replication now, or up to two seconds ago.
func (s *Server) replication(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	run, err := s.store.LatestRun(r.Context(), id)
	if err == nil && run == nil {
		_, err = s.store.Migration(r.Context(), id)
	}
	if err != nil {
		s.storeError(w, "read run", err)
		return
	}
	if run == nil || run.Mode != workflow.Live || run.FinishedAt != nil {
		writeError(w, http.StatusConflict, "no_replication", "This plan has no live run in progress.")
		return
	}
	measured, err := s.monitor.Measure(r.Context(), s.scanner, id, run.ID)
	if err != nil {
		s.storeError(w, "measure replication", err)
		return
	}
	writeJSON(w, http.StatusOK, measured)
}
