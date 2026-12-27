package api

import (
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

func (s *Server) listServers(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	servers, err := s.store.Servers(r.Context())
	if err != nil {
		s.storeError(w, "list servers", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
}

// The choices for ?hours=, and how close together their samples are.
var histories = map[string]struct{ since, interval time.Duration }{
	"":   {time.Hour, 30 * time.Second},
	"1":  {time.Hour, 30 * time.Second},
	"24": {24 * time.Hour, 5 * time.Minute},
}

const resolvedAlerts = 50

func (s *Server) getServer(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	history, ok := histories[r.URL.Query().Get("hours")]
	if !ok {
		invalid(w, "Hours must be 1 or 24.")
		return
	}
	body := struct {
		metadata.ServerStatus
		SlotOwners      map[string]metadata.SlotOwner `json:"slot_owners"`
		IntervalSeconds int                           `json:"interval_seconds"`
		Samples         []metadata.Sample             `json:"samples"`
		Alerts          []metadata.AlertRecord        `json:"alerts"`
		Resolved        []metadata.AlertRecord        `json:"resolved"`
	}{IntervalSeconds: int(history.interval.Seconds()), SlotOwners: map[string]metadata.SlotOwner{}}
	var err error
	if body.ServerStatus, err = s.store.Server(r.Context(), id); err == nil && body.Measured != nil {
		body.SlotOwners, err = s.store.SlotOwners(r.Context(), body.Measured.Server.Slots)
	}
	if err == nil {
		body.Samples, err = s.store.Samples(r.Context(), id, history.since, history.interval)
	}
	if err == nil {
		body.Alerts, err = s.store.Alerts(r.Context(), id, false, 1000)
	}
	if err == nil {
		body.Resolved, err = s.store.Alerts(r.Context(), id, true, resolvedAlerts)
	}
	if err != nil {
		s.storeError(w, "read server", err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	alerts, err := s.store.Alerts(r.Context(), "", false, 1000)
	if err != nil {
		s.storeError(w, "list alerts", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

func (s *Server) setLimits(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		metadata.Limits
		Reason string `json:"reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return
	}
	const least, most = 1 << 20, 1 << 50
	if min(body.WALBytes, body.LagBytes) < least || max(body.WALBytes, body.LagBytes) > most {
		invalid(w, "Limits must be between 1 MiB and 1 PiB.")
		return
	}
	if err := s.store.SetLimits(r.Context(), who, id, body.Limits, body.Reason); err != nil {
		s.storeError(w, "set limits", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
