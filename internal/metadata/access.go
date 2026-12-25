package metadata

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/auth"
)

// Identity is what the identity provider vouched for.
type Identity struct {
	Issuer, Subject, Email, Name string
}

func (i Identity) label() string {
	if i.Email != "" {
		return i.Email
	}
	if i.Name != "" {
		return i.Name
	}
	return i.Subject
}

// Changes to admins take this lock so that two of them cannot race to remove
// the last admin, or to become the first.
const lockRoles = "LOCK TABLE dbshift.role_assignments IN SHARE ROW EXCLUSIVE MODE"

// SignIn records the user and starts a session. If firstAdmin is set and no
// admin exists yet, the user becomes admin.
func (s *Store) SignIn(ctx context.Context, who Identity, firstAdmin bool, sessionToken string, expires time.Time) error {
	entry := Entry{Action: "auth.sign_in"}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		entry.Actor = auth.Principal{Kind: auth.KindUser, Label: who.label()}
		err := tx.QueryRow(ctx, `
			INSERT INTO dbshift.users (issuer, subject, email, name) VALUES ($1, $2, $3, $4)
			ON CONFLICT (issuer, subject) DO UPDATE
			SET email = excluded.email, name = excluded.name, last_login_at = now()
			RETURNING id::text`, who.Issuer, who.Subject, who.Email, who.Name).Scan(&entry.Actor.ID)
		if err != nil {
			return err
		}
		if firstAdmin {
			if err := claimFirstAdmin(ctx, tx, entry.Actor); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM dbshift.sessions WHERE expires_at < now()"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO dbshift.sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)",
			auth.Hash(sessionToken), entry.Actor.ID, expires)
		return err
	})
}

func claimFirstAdmin(ctx context.Context, tx pgx.Tx, who auth.Principal) error {
	if _, err := tx.Exec(ctx, lockRoles); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO dbshift.role_assignments (user_id, role)
		SELECT $1, 'admin' WHERE NOT EXISTS (SELECT FROM dbshift.role_assignments WHERE role = 'admin')
		ON CONFLICT (user_id) DO UPDATE SET role = 'admin', assigned_at = now()`, who.ID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return writeAudit(ctx, tx, Entry{
		Actor: auth.Principal{Kind: auth.KindSystem}, Action: "access.role_set", Target: "user:" + who.ID,
		Outcome: Success, Reason: "first admin named in configuration", Detail: map[string]any{"role": auth.Admin},
	})
}

// SignOut ends a session.
func (s *Store) SignOut(ctx context.Context, actor auth.Principal, sessionToken string) error {
	return s.change(ctx, &Entry{Actor: actor, Action: "auth.sign_out"}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM dbshift.sessions WHERE token_hash = $1", auth.Hash(sessionToken))
		return err
	})
}

// SessionPrincipal looks up a live session. The role is read each time, so
// role changes take effect at once.
func (s *Store) SessionPrincipal(ctx context.Context, sessionToken string) (auth.Principal, error) {
	p := auth.Principal{Kind: auth.KindUser}
	err := s.pool.QueryRow(ctx, `
		SELECT u.id::text, coalesce(nullif(u.email, ''), nullif(u.name, ''), u.subject), coalesce(r.role, '')
		FROM dbshift.sessions s
		JOIN dbshift.users u ON u.id = s.user_id
		LEFT JOIN dbshift.role_assignments r ON r.user_id = u.id
		WHERE s.token_hash = $1 AND s.expires_at > now()`, auth.Hash(sessionToken)).Scan(&p.ID, &p.Label, &p.Role)
	return p, translate(err)
}

// TokenPrincipal looks up a live API token.
func (s *Store) TokenPrincipal(ctx context.Context, token string) (auth.Principal, error) {
	p := auth.Principal{Kind: auth.KindToken}
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, name, role FROM dbshift.api_tokens
		WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > now()`, auth.Hash(token)).Scan(&p.ID, &p.Label, &p.Role)
	return p, translate(err)
}

// User is someone who has signed in at least once.
type User struct {
	ID          string    `json:"id"`
	Issuer      string    `json:"issuer"`
	Subject     string    `json:"subject"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	Role        auth.Role `json:"role"`
	LastLoginAt time.Time `json:"last_login_at"`
}

// Users lists everyone who has signed in.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	return list[User](ctx, s, `
		SELECT u.id::text, u.issuer, u.subject, u.email, u.name, coalesce(r.role, ''), u.last_login_at
		FROM dbshift.users u LEFT JOIN dbshift.role_assignments r ON r.user_id = u.id
		ORDER BY u.created_at, u.id`)
}

// UserSubject returns the identity provider's name for a user.
func (s *Store) UserSubject(ctx context.Context, userID string) (string, error) {
	var subject string
	err := s.pool.QueryRow(ctx, "SELECT subject FROM dbshift.users WHERE id = $1", userID).Scan(&subject)
	return subject, translate(err)
}

// SetRole assigns a role, or removes access when role is empty.
func (s *Store) SetRole(ctx context.Context, actor auth.Principal, userID string, role auth.Role, reason string) error {
	entry := Entry{Actor: actor, Action: "access.role_set", Target: "user:" + userID, Reason: reason}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockRoles); err != nil {
			return err
		}
		var previous auth.Role
		var otherAdmins int
		err := tx.QueryRow(ctx, `
			SELECT coalesce(r.role, ''),
			       (SELECT count(*) FROM dbshift.role_assignments WHERE role = 'admin' AND user_id <> u.id)
			FROM dbshift.users u LEFT JOIN dbshift.role_assignments r ON r.user_id = u.id
			WHERE u.id = $1`, userID).Scan(&previous, &otherAdmins)
		if err != nil {
			return translate(err)
		}
		if previous == auth.Admin && role != auth.Admin && otherAdmins == 0 {
			return ErrLastAdmin
		}
		entry.Detail = map[string]any{"previous_role": previous, "role": role}
		if role == "" {
			_, err = tx.Exec(ctx, "DELETE FROM dbshift.role_assignments WHERE user_id = $1", userID)
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO dbshift.role_assignments (user_id, role) VALUES ($1, $2)
			ON CONFLICT (user_id) DO UPDATE SET role = excluded.role, assigned_at = now()`, userID, role)
		return err
	})
}

// Token describes an API token, never its value.
type Token struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Role      auth.Role  `json:"role"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

// Tokens lists all API tokens, newest first.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	return list[Token](ctx, s, `
		SELECT t.id::text, t.name, t.role, coalesce(nullif(u.email, ''), nullif(u.name, ''), u.subject),
		       t.created_at, t.expires_at, t.revoked_at
		FROM dbshift.api_tokens t JOIN dbshift.users u ON u.id = t.created_by
		ORDER BY t.created_at DESC, t.id`)
}

// CreateToken stores the hash of a new token.
func (s *Store) CreateToken(ctx context.Context, actor auth.Principal, name string, role auth.Role, token string, expires time.Time) error {
	entry := Entry{Actor: actor, Action: "access.token_create", Detail: map[string]any{"name": name, "role": role, "expires_at": expires}}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `
			INSERT INTO dbshift.api_tokens (name, token_hash, role, created_by, expires_at)
			VALUES ($1, $2, $3, $4, $5) RETURNING id::text`, name, auth.Hash(token), role, actor.ID, expires).Scan(&id)
		entry.Target = "token:" + id
		return err
	})
}

// RevokeToken stops a token from working, permanently.
func (s *Store) RevokeToken(ctx context.Context, actor auth.Principal, id string) error {
	entry := Entry{Actor: actor, Action: "access.token_revoke", Target: "token:" + id}
	return s.change(ctx, &entry, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE dbshift.api_tokens SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL", id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}
