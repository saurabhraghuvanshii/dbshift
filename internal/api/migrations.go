package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
)

// preflightTimeout stays below the console proxy's 30-second limit.
const preflightTimeout = 25 * time.Second

func (s *Server) listMigrations(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	migrations, err := s.store.Migrations(r.Context())
	if err != nil {
		s.storeError(w, "list migrations", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"migrations": migrations})
}

func (s *Server) getMigration(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if id, ok := pathID(w, r); ok {
		s.respondWithMigration(w, r, http.StatusOK, id)
	}
}

func (s *Server) respondWithMigration(w http.ResponseWriter, r *http.Request, status int, id string) {
	migration, err := s.store.Migration(r.Context(), id)
	if err != nil {
		s.storeError(w, "read migration", err)
		return
	}
	run, err := s.store.LatestRun(r.Context(), id)
	if err != nil {
		s.storeError(w, "read run", err)
		return
	}
	writeJSON(w, status, struct {
		metadata.Plan
		Run *metadata.Run `json:"run"`
	}{migration, run})
}

type planBody struct {
	Name      string             `json:"name"`
	Strategy  preflight.Strategy `json:"strategy"`
	SourceID  string             `json:"source_id"`
	TargetID  string             `json:"target_id"`
	Databases []string           `json:"databases"`
}

func (b planBody) problem() string {
	switch {
	case !plain(b.Name, 100):
		return "Enter a name of up to 100 characters."
	case !uuid.MatchString(b.SourceID) || !uuid.MatchString(b.TargetID):
		return "Choose a source and a target."
	case b.SourceID == b.TargetID:
		return "The source and target must be different connections."
	case b.Strategy != preflight.Physical && b.Strategy != preflight.Logical:
		return "Strategy must be physical or logical."
	case b.Strategy == preflight.Physical && len(b.Databases) > 0:
		return "Physical replication moves every database, so do not list any."
	case b.Strategy == preflight.Logical && len(b.Databases) == 0:
		return "Choose at least one database to move."
	case len(b.Databases) > postgres.MaxInventoryDatabases:
		return "Choose at most 100 databases."
	case slices.ContainsFunc(b.Databases, func(name string) bool { return !plain(name, 63) }):
		return "A database name is not valid."
	}
	return ""
}

func (s *Server) createMigration(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	var body planBody
	if !decode(w, r, &body) {
		return
	}
	if problem := body.problem(); problem != "" {
		invalid(w, problem)
		return
	}
	in := metadata.PlanInput(body)
	in.Databases = append([]string{}, in.Databases...)
	slices.Sort(in.Databases)
	in.Databases = slices.Compact(in.Databases)
	id, err := s.store.CreateMigration(r.Context(), who, in)
	if errors.Is(err, metadata.ErrNotFound) {
		invalid(w, "The source or target connection no longer exists.")
		return
	}
	if err != nil {
		s.storeError(w, "create migration", err)
		return
	}
	s.respondWithMigration(w, r, http.StatusCreated, id)
}

func (s *Server) deleteMigration(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	reason, ok := readReason(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteMigration(r.Context(), who, id, reason); err != nil {
		s.storeError(w, "delete migration", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runPreflight(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	migration, err := s.store.Migration(r.Context(), id)
	if err != nil {
		s.storeError(w, "read migration", err)
		return
	}
	if !s.discoveries.allow(who) {
		tooManyRequests(w)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(preflightTimeout + 10*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), preflightTimeout)
	defer cancel()

	found, err := s.scanner.Check(ctx, migration)
	var server *scan.ServerError
	if errors.As(err, &server) {
		s.audit(r.Context(), metadata.Entry{
			Actor: who, Action: "migration.preflight", Target: "migration:" + id, Outcome: metadata.Failed,
			Detail: map[string]any{"code": server.Problem.Code, "server": server.Server},
		})
		writeError(w, http.StatusUnprocessableEntity, server.Problem.Code, server.Message())
		return
	}
	if err != nil {
		s.storeError(w, "scan servers", err)
		return
	}
	err = s.store.SaveReport(r.Context(), who, id, found.Report, found.Source.UpdatedAt, found.Target.UpdatedAt)
	if err != nil {
		s.storeError(w, "save report", err)
		return
	}
	s.respondWithMigration(w, r, http.StatusOK, id)
}
