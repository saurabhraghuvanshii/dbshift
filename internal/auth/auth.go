// Package auth defines who may do what.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"slices"
)

// Role is what an admin assigns to a user or token. The empty role has no access.
type Role string

// The roles, from least to most trusted. They are not a strict hierarchy:
// approvers cannot change connections, so one person rarely holds both powers.
const (
	Viewer   Role = "viewer"
	Operator Role = "operator"
	Approver Role = "approver"
	Admin    Role = "admin"
)

// Permission is one kind of action.
type Permission string

// Every permission in use.
const (
	ReadConnections  Permission = "connections:read"
	WriteConnections Permission = "connections:write"
	ReadMigrations   Permission = "migrations:read"
	WriteMigrations  Permission = "migrations:write"
	// ApproveMigrations must never be given to a role that tokens can hold.
	ApproveMigrations Permission = "migrations:approve"
	// WriteGateway can interrupt applications, but not move them elsewhere.
	ReadGateway  Permission = "gateway:read"
	WriteGateway Permission = "gateway:write"
	ReadAudit    Permission = "audit:read"
	ManageAccess Permission = "access:manage"
)

var granted = map[Role][]Permission{
	Viewer:   {ReadConnections, ReadMigrations, ReadGateway},
	Operator: {ReadConnections, WriteConnections, ReadMigrations, WriteMigrations, ReadGateway, WriteGateway},
	Approver: {ReadConnections, ReadMigrations, ReadGateway, ApproveMigrations, ReadAudit},
	Admin:    {ReadConnections, WriteConnections, ReadMigrations, WriteMigrations, ReadGateway, WriteGateway, ApproveMigrations, ReadAudit, ManageAccess},
}

// Permissions lists what a role may do.
func (r Role) Permissions() []Permission { return slices.Clone(granted[r]) }

// RolesWith lists the roles that hold a permission, sorted by name.
func RolesWith(permission Permission) []string {
	var roles []string
	for role, permissions := range granted {
		if slices.Contains(permissions, permission) {
			roles = append(roles, string(role))
		}
	}
	slices.Sort(roles)
	return roles
}

// Valid reports whether r can be assigned to a user.
func (r Role) Valid() bool { return granted[r] != nil }

// ValidForToken reports whether r can be given to an API token. Tokens can
// never approve, nor manage access, which would let them create an approver.
func (r Role) ValidForToken() bool { return r == Viewer || r == Operator }

// Kinds of principal, matching audit_log.actor_type.
const (
	KindUser      = "user"
	KindToken     = "token"
	KindSystem    = "system"
	KindAnonymous = "anonymous"
)

// Principal is whoever is making a request.
type Principal struct {
	Kind  string
	ID    string
	Label string
	Role  Role
}

// Can reports whether the principal holds a permission.
func (p Principal) Can(permission Permission) bool {
	return slices.Contains(granted[p.Role], permission)
}

// TokenPrefix makes API tokens recognizable to secret scanners.
const TokenPrefix = "dbshift_"

// NewSecret returns 256 random bits as text.
func NewSecret() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails; it crashes the program instead
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Hash is how session and API tokens are stored. A fast hash is enough because
// tokens are random, not chosen by people.
func Hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
