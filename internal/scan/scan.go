// Package scan reads both servers of a plan and judges the plan.
package scan

import (
	"context"
	"errors"
	"sync"

	"github.com/saurabhraghuvanshii/dbshift/internal/agent"
	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/pgtools"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
)

// Scanner checks plans.
type Scanner struct {
	Store  *metadata.Store
	Policy destination.Policy
	Agents *agent.Client
	Tools  pgtools.Tools
	// GatewayHost is the name applications use for the gateway, if any.
	GatewayHost string
}

// Result is a report and the connections it was made from.
type Result struct {
	Report         preflight.Report
	Source, Target metadata.Connection
}

// ServerError says which server could not be read.
type ServerError struct {
	Server  string
	Problem *postgres.Problem
}

func (e *ServerError) Error() string { return e.Server + ": " + e.Problem.Error() }
func (e *ServerError) Unwrap() error { return e.Problem }

// Message explains the problem without revealing secrets.
func (e *ServerError) Message() string {
	return "The " + e.Server + " could not be checked. " + e.Problem.Message
}

type side struct {
	connection metadata.Connection
	inventory  *postgres.Inventory
	err        error
}

func (s Scanner) read(ctx context.Context, connectionID string) (out side) {
	// Read the version before the settings. If the connection changes in
	// between, the report is marked stale rather than wrongly current.
	if out.connection, out.err = s.Store.Connection(ctx, connectionID); out.err != nil {
		return out
	}
	params, err := s.Store.ConnectionParams(ctx, connectionID)
	if err != nil {
		out.err = err
		return out
	}
	if out.inventory, out.err = postgres.TakeInventory(ctx, s.Policy, params); out.err == nil {
		out.err = s.RefuseOwnDatabase(ctx, &out.inventory.Discovery)
	}
	return out
}

// RefuseOwnDatabase compares server identities rather than addresses, so an
// alias or tunnel to the metadata server is caught too.
func (s Scanner) RefuseOwnDatabase(ctx context.Context, found *postgres.Discovery) error {
	own, err := s.Store.SystemIdentifier(ctx)
	if err != nil {
		return err
	}
	if found.SystemIdentifier == own {
		return &postgres.Problem{
			Code: "own_database", Message: "This server holds DBShift's own data, so it cannot be a source or target.",
			Err: errors.New("system identifier matches the metadata server"),
		}
	}
	return nil
}

func (s Scanner) checkAgent(ctx context.Context, target side) preflight.Agent {
	address := target.connection.AgentAddress
	if address == "" {
		return preflight.Agent{}
	}
	found := preflight.Agent{Configured: true}
	status, err := s.Agents.Status(ctx, address)
	var known *agent.Error
	switch {
	case errors.As(err, &known):
		found.Problem = known.Message
	case err != nil:
		found.Problem = "The agent could not be checked."
	default:
		found.Problem = status.Unfit(target.inventory.SystemIdentifier, target.inventory.VersionNumber/10000)
		found.FreeBytes = status.FreeBytes
	}
	return found
}

// Check scans both servers. It only reads from them.
func (s Scanner) Check(ctx context.Context, plan metadata.Plan) (Result, error) {
	var source, target side
	var wg sync.WaitGroup
	wg.Go(func() { source = s.read(ctx, plan.SourceID) })
	wg.Go(func() { target = s.read(ctx, plan.TargetID) })
	wg.Wait()

	for _, each := range []struct {
		name string
		side
	}{{"source", source}, {"target", target}} {
		var problem *postgres.Problem
		switch {
		case errors.As(each.err, &problem):
			return Result{}, &ServerError{each.name, problem}
		case each.err != nil:
			return Result{}, each.err
		case each.connection.Purpose != each.name:
			return Result{}, metadata.ErrWrongPurpose
		}
	}
	judged := preflight.Plan{Strategy: plan.Strategy, Databases: plan.Databases, GatewayHost: s.GatewayHost}
	if plan.Strategy == preflight.Physical {
		judged.Agent = s.checkAgent(ctx, target)
	} else {
		_, err := s.Tools.Find(ctx, source.inventory.VersionNumber/10000, target.inventory.VersionNumber/10000)
		judged.CanCopySchema = err == nil
	}
	return Result{
		Report: preflight.Evaluate(judged, source.inventory, target.inventory),
		Source: source.connection, Target: target.connection,
	}, nil
}
