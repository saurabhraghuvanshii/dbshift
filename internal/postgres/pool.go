package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// CheckPoolLogin finds out whether a role can look up password hashes the way
// a pool does. See docs/pooling.md. Failures are returned as *Problem.
func CheckPoolLogin(ctx context.Context, policy destination.Policy, params Params) error {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	refuse := func(message string) error {
		return &Problem{"pool_login", message, errors.New("the role does not fit")}
	}
	return inspect(ctx, policy, params, func(tx pgx.Tx) error {
		var superuser, usable, scram bool
		err := tx.QueryRow(ctx, `
			SELECT r.rolsuper, coalesce(has_function_privilege(to_regprocedure('dbshift_pool.lookup(name)'), 'EXECUTE')
			       AND has_schema_privilege(to_regnamespace('dbshift_pool'), 'USAGE'), false)
			FROM pg_roles r WHERE r.rolname = current_user`).Scan(&superuser, &usable)
		switch {
		case err != nil:
			return err
		case superuser:
			return refuse("The pool's role is a superuser. Use a role that can do nothing but look up passwords.")
		case !usable:
			return refuse("The function dbshift_pool.lookup(name) does not exist in this database, or the pool's role may not use it.")
		}
		err = tx.QueryRow(ctx, "SELECT coalesce((SELECT hash LIKE 'SCRAM-SHA-256$%' FROM dbshift_pool.lookup(current_user)), false)").Scan(&scram)
		if err == nil && !scram {
			return refuse("The function dbshift_pool.lookup(name) did not return a SCRAM password hash with the columns name and hash.")
		}
		return err
	})
}
