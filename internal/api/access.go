package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

const (
	auditPageSize = 100
	maxTokenDays  = 90
)

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	users, err := s.store.Users(r.Context())
	if err != nil {
		s.storeError(w, "list users", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) setRole(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Role   auth.Role `json:"role"`
		Reason string    `json:"reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Role != "" && !body.Role.Valid() {
		invalid(w, "Role must be viewer, operator, approver, admin or empty for no access.")
		return
	}
	reason, ok := validReason(w, body.Reason)
	if !ok {
		return
	}
	if err := s.store.SetRole(r.Context(), who, id, body.Role, reason); err != nil {
		s.storeError(w, "set role", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	tokens, err := s.store.Tokens(r.Context())
	if err != nil {
		s.storeError(w, "list tokens", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	var body struct {
		Name string    `json:"name"`
		Role auth.Role `json:"role"`
		Days int       `json:"days"`
	}
	if !decode(w, r, &body) {
		return
	}
	switch {
	case !plain(body.Name, 100):
		invalid(w, "Enter a name of up to 100 characters.")
		return
	case !body.Role.ValidForToken():
		invalid(w, "A token can only be a viewer or an operator.")
		return
	case body.Days < 1 || body.Days > maxTokenDays:
		invalid(w, "A token must expire within 1 to 90 days.")
		return
	}
	token := auth.TokenPrefix + auth.NewSecret()
	expires := time.Now().AddDate(0, 0, body.Days)
	if err := s.store.CreateToken(r.Context(), who, body.Name, body.Role, token, expires); err != nil {
		s.storeError(w, "create token", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "expires_at": expires})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.RevokeToken(r.Context(), who, id); err != nil {
		s.storeError(w, "revoke token", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	var before int64
	if text := r.URL.Query().Get("before"); text != "" {
		var err error
		if before, err = strconv.ParseInt(text, 10, 64); err != nil || before < 1 {
			invalid(w, "before must be a positive number.")
			return
		}
	}
	records, err := s.store.AuditPage(r.Context(), before, auditPageSize+1)
	if err != nil {
		s.storeError(w, "list audit", err)
		return
	}
	body := map[string]any{"records": records, "next_before": nil}
	if len(records) > auditPageSize {
		records = records[:auditPageSize]
		body["records"], body["next_before"] = records, records[auditPageSize-1].ID
	}
	writeJSON(w, http.StatusOK, body)
}

// exportAudit streams every record as one JSON object per line, newest first.
// A line {"complete":true} at the end shows that nothing was cut off.
func (s *Server) exportAudit(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	s.audit(r.Context(), metadata.Entry{Actor: who, Action: "audit.export", Outcome: metadata.Success})
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="dbshift-audit.ndjson"`)
	encoder, control := json.NewEncoder(w), http.NewResponseController(w)
	for before := int64(0); ; {
		records, err := s.store.AuditPage(r.Context(), before, 1000)
		if err != nil {
			s.log.Error("audit export stopped early", "error", err)
			return
		}
		if len(records) == 0 {
			_ = encoder.Encode(map[string]bool{"complete": true})
			return
		}
		_ = control.SetWriteDeadline(time.Now().Add(15 * time.Second))
		for _, record := range records {
			if err := encoder.Encode(record); err != nil {
				return
			}
		}
		before = records[len(records)-1].ID
	}
}
