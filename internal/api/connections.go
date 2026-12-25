package api

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

type connectionBody struct {
	Name     string       `json:"name"`
	Purpose  string       `json:"purpose"`
	Host     string       `json:"host"`
	Port     int          `json:"port"`
	Database string       `json:"database"`
	Username string       `json:"username"`
	Password secret.Value `json:"password"`
	TLSMode  string       `json:"tls_mode"`
	CACert   string       `json:"ca_cert"`

	AgentAddress       string `json:"agent_address"`
	ReplicationAddress string `json:"replication_address"`
}

var hostname = regexp.MustCompile(`^([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?\.)*[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)

// plain reports whether text is 1 to limit bytes with no control characters.
func plain(text string, limit int) bool {
	return text != "" && len(text) <= limit && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r == 0x7f })
}

func validHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return len(host) <= 253 && hostname.MatchString(host)
}

// validAddress accepts host:port, or nothing.
func validAddress(address string) bool {
	if address == "" {
		return true
	}
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	return err == nil && validHost(host) && portErr == nil && number > 0
}

func (b connectionBody) problem() string {
	switch {
	case !plain(b.Name, 100):
		return "Enter a name of up to 100 characters."
	case b.Purpose != "source" && b.Purpose != "target":
		return "Purpose must be source or target."
	case !validHost(b.Host):
		return "Enter a host name or IP address."
	case b.Port < 1 || b.Port > 65535:
		return "Enter a port from 1 to 65535."
	case !plain(b.Database, 63):
		return "Enter a database name."
	case !plain(b.Username, 63):
		return "Enter a username."
	case !plain(b.Password.Reveal(), 1000):
		return "Enter the password."
	case b.TLSMode != postgres.TLSVerifyFull && b.TLSMode != postgres.TLSDisable:
		return "TLS mode must be verify-full or disable."
	case !validAddress(b.AgentAddress) || !validAddress(b.ReplicationAddress):
		return "Enter addresses as host:port."
	case b.AgentAddress != "" && b.Purpose != "target":
		return "Only a target has an agent."
	case b.ReplicationAddress != "" && b.Purpose != "source":
		return "Only a source has a replication address."
	case b.TLSMode == postgres.TLSDisable && b.CACert != "":
		return "A CA certificate has no effect without TLS. Remove it or turn TLS on."
	}
	if b.CACert != "" {
		if _, err := postgres.ParseCA(b.CACert); err != nil {
			return "The CA certificate is not valid PEM."
		}
	}
	return ""
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	connections, err := s.store.Connections(r.Context())
	if err != nil {
		s.storeError(w, "list connections", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": connections})
}

func (s *Server) getConnection(w http.ResponseWriter, r *http.Request, _ auth.Principal) {
	if id, ok := pathID(w, r); ok {
		s.respondWithConnection(w, r, http.StatusOK, id)
	}
}

func (s *Server) respondWithConnection(w http.ResponseWriter, r *http.Request, status int, id string) {
	connection, err := s.store.Connection(r.Context(), id)
	if err != nil {
		s.storeError(w, "read connection", err)
		return
	}
	writeJSON(w, status, connection)
}

// verified reads a connection from the request and proves it works. Nothing is
// stored unless the server accepts the credentials.
func (s *Server) verified(w http.ResponseWriter, r *http.Request, who auth.Principal, action, target string) (metadata.ConnectionInput, *postgres.Discovery, bool) {
	var body connectionBody
	if !decode(w, r, &body) {
		return metadata.ConnectionInput{}, nil, false
	}
	if problem := body.problem(); problem != "" {
		invalid(w, problem)
		return metadata.ConnectionInput{}, nil, false
	}
	in := metadata.ConnectionInput(body)
	found, ok := s.discover(w, r, who, action, target, in.Params())
	if ok && in.AgentAddress != "" {
		ok = s.checkAgent(w, r, who, action, target, in.AgentAddress, found)
	}
	return in, found, ok
}

// checkAgent proves that the agent answers and looks after this very server.
func (s *Server) checkAgent(w http.ResponseWriter, r *http.Request, who auth.Principal, action, target, address string, found *postgres.Discovery) bool {
	status, err := s.scanner.Agents.Status(r.Context(), address)
	message := ""
	var known *agent.Error
	switch {
	case errors.As(err, &known):
		message = known.Message
	case err != nil:
		s.internalError(w, "check agent", err)
		return false
	case status.SystemIdentifier != found.SystemIdentifier:
		message = "This agent looks after a different PostgreSQL server."
	default:
		return true
	}
	s.log.Warn("agent refused", "address", address, "error", err)
	s.audit(r.Context(), metadata.Entry{
		Actor: who, Action: action, Target: target, Outcome: metadata.Failed,
		Detail: map[string]any{"code": "agent", "agent_address": address},
	})
	writeError(w, http.StatusUnprocessableEntity, "agent", message)
	return false
}

func (s *Server) discover(w http.ResponseWriter, r *http.Request, who auth.Principal, action, target string, params postgres.Params) (*postgres.Discovery, bool) {
	if !s.discoveries.allow(who) {
		tooManyRequests(w)
		return nil, false
	}
	found, err := postgres.Discover(r.Context(), s.policy, params)
	if err == nil {
		err = s.scanner.RefuseOwnDatabase(r.Context(), found)
	}
	if err == nil {
		return found, true
	}
	var problem *postgres.Problem
	if !errors.As(err, &problem) {
		s.internalError(w, "discover", err)
		return nil, false
	}
	outcome := metadata.Failed
	if problem.Code == "destination_blocked" || problem.Code == "own_database" {
		outcome = metadata.Denied
	}
	s.audit(r.Context(), metadata.Entry{
		Actor: who, Action: action, Target: target, Outcome: outcome,
		Detail: map[string]any{"code": problem.Code, "host": params.Host, "port": params.Port},
	})
	writeError(w, http.StatusUnprocessableEntity, problem.Code, problem.Message)
	return nil, false
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	in, found, ok := s.verified(w, r, who, "connection.create", "")
	if !ok {
		return
	}
	id, err := s.store.CreateConnection(r.Context(), who, in, found)
	if err != nil {
		s.storeError(w, "create connection", err)
		return
	}
	s.respondWithConnection(w, r, http.StatusCreated, id)
}

func (s *Server) replaceConnection(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	in, found, ok := s.verified(w, r, who, "connection.update", "connection:"+id)
	if !ok {
		return
	}
	if err := s.store.ReplaceConnection(r.Context(), who, id, in, found); err != nil {
		s.storeError(w, "update connection", err)
		return
	}
	s.respondWithConnection(w, r, http.StatusOK, id)
}

func (s *Server) rediscover(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	connection, err := s.store.Connection(r.Context(), id)
	if err != nil {
		s.storeError(w, "read connection", err)
		return
	}
	params, err := s.store.ConnectionParams(r.Context(), id)
	if err != nil {
		s.storeError(w, "read connection settings", err)
		return
	}
	found, ok := s.discover(w, r, who, "connection.discover", "connection:"+id, params)
	if !ok {
		return
	}
	if err := s.store.SaveDiscovery(r.Context(), who, id, connection.UpdatedAt, found); err != nil {
		s.storeError(w, "save discovery", err)
		return
	}
	s.respondWithConnection(w, r, http.StatusOK, id)
}

// readReason reads {"reason": "..."} for changes that must be explained.
func readReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &body) {
		return "", false
	}
	return validReason(w, body.Reason)
}

func validReason(w http.ResponseWriter, reason string) (string, bool) {
	reason = strings.TrimSpace(reason)
	if !plain(reason, 500) {
		invalid(w, "Enter a reason of up to 500 characters.")
		return "", false
	}
	return reason, true
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request, who auth.Principal) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	reason, ok := readReason(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteConnection(r.Context(), who, id, reason); err != nil {
		s.storeError(w, "delete connection", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
