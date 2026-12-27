package api

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
)

func (s *Server) listDependencies(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	id := r.URL.Query().Get("connection_id")
	if id != "" && !uuid.MatchString(id) {
		notFound(w)
		return
	}
	uses, err := s.store.Uses(r.Context(), id)
	if err != nil {
		s.storeError(w, "list dependencies", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": uses, "stale_after_seconds": int(metadata.StaleAfter.Seconds())})
}

func (s *Server) declareDependency(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	var body struct {
		ConnectionID string `json:"connection_id"`
		Name         string `json:"name"`
		Owner        string `json:"owner"`
		Note         string `json:"note"`
		Database     string `json:"database"`
		Role         string `json:"role"`
		Application  string `json:"application"`
		Address      string `json:"address"`
		Reason       string `json:"reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	in := metadata.DependencyInput{ConnectionID: body.ConnectionID, Name: strings.TrimSpace(body.Name), Owner: strings.TrimSpace(body.Owner),
		Note: strings.TrimSpace(body.Note), Database: body.Database, Role: body.Role, Application: body.Application}
	optional := func(text string, limit int) bool { return text == "" || plain(text, limit) }
	switch {
	case !uuid.MatchString(in.ConnectionID):
		invalid(w, "Choose a connection.")
		return
	case !plain(in.Name, 100):
		invalid(w, "Enter a name of up to 100 characters.")
		return
	case !optional(in.Owner, 200) || !optional(in.Note, 500):
		invalid(w, "The owner can have up to 200 characters, and the note 500.")
		return
	case !optional(in.Database, 63) || !optional(in.Role, 63) || !optional(in.Application, 63):
		invalid(w, "Database, role and application name can have up to 63 characters.")
		return
	}
	if text := strings.TrimSpace(body.Address); text != "" {
		var ok bool
		if in.Address, ok = parseNetwork(text); !ok {
			invalid(w, "Enter an address such as 10.0.0.5 or a network such as 10.0.0.0/24.")
			return
		}
	}
	if in.Role == "" && in.Application == "" && !in.Address.IsValid() {
		invalid(w, "Enter a role, an application name or an address, so that DBShift can recognize it.")
		return
	}
	reason, ok := validReason(w, body.Reason)
	if !ok {
		return
	}
	id, err := s.store.Declare(r.Context(), who, in, reason)
	if err != nil {
		s.storeError(w, "declare dependency", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// parseNetwork accepts an address or a network without bits beyond its mask.
func parseNetwork(text string) (netip.Prefix, bool) {
	if address, err := netip.ParseAddr(text); err == nil && address.Zone() == "" {
		address = address.Unmap()
		return netip.PrefixFrom(address, address.BitLen()), true
	}
	prefix, err := netip.ParsePrefix(text)
	return prefix, err == nil && prefix == prefix.Masked() && !prefix.Addr().Is4In6()
}

func (s *Server) withdrawDependency(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Reason, ok = validReason(w, body.Reason); !ok {
		return
	}
	if err := s.store.Withdraw(r.Context(), who, id, body.Reason); err != nil {
		s.storeError(w, "withdraw dependency", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
