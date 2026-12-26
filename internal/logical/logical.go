// Package logical moves chosen databases with PostgreSQL's logical
// replication: DBShift copies the schema, and a subscription on the target
// copies the rows and then follows the source.
package logical

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/pgtools"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/scan"
	"github.com/saurabhraghuvanshii/dbshift/internal/worker"
	"github.com/saurabhraghuvanshii/dbshift/internal/workflow"
)

// Steps returns the steps of a live logical migration that this version can
// do. Cutover comes later, so there is nothing after READY.
func Steps(scanner scan.Scanner) map[workflow.State]worker.Step {
	return map[workflow.State]worker.Step{
		workflow.Preflight: worker.Preflight{Scanner: scanner, Mode: workflow.Live},
		workflow.Bootstrap: bootstrap{scanner},
		workflow.Syncing:   syncing{scanner},
		workflow.Ready:     ready{scanner},
	}
}

// ends are both servers of a run.
type ends struct {
	s              scan.Scanner
	runID          string
	source         metadata.Connection
	sourceParams   postgres.Params
	targetParams   postgres.Params
	sourceID       string // system identifiers that were approved
	targetID       string
	sourceVersion  int
	targetVersion  int
	databaseNames  []string
	approvedSource workflow.Subject
}

// database is one database of a run. Everything DBShift makes for it on either
// server is called name, which holds the run's id and so proves whose it is.
type database struct {
	postgres.Claim
	name           string
	source, target postgres.Params
}

func objectName(runID string, i int) string {
	return "dbshift_" + strings.ReplaceAll(runID, "-", "") + "_" + strconv.Itoa(i+1)
}

func load(ctx context.Context, s scan.Scanner, plan metadata.Plan, runID string) (e ends, err error) {
	e = ends{s: s, runID: runID, databaseNames: plan.Databases}
	if e.source, err = s.Store.Connection(ctx, plan.SourceID); err != nil {
		return e, err
	}
	if e.sourceParams, err = s.Store.ConnectionParams(ctx, plan.SourceID); err != nil {
		return e, err
	}
	e.targetParams, err = s.Store.ConnectionParams(ctx, plan.TargetID)
	return e, err
}

// loadApproved is load for the worker. Its sessions carry the run's id, so
// that a worker that takes over can end them.
func loadApproved(ctx context.Context, s scan.Scanner, op worker.Op) (e ends, err error) {
	plan, err := s.Store.Migration(ctx, op.MigrationID)
	if err != nil {
		return e, err
	}
	subject, err := s.Store.Subject(ctx, op.RunID)
	if err != nil {
		return e, err
	}
	if e, err = load(ctx, s, plan, op.RunID); err != nil {
		return e, err
	}
	e.databaseNames, e.approvedSource = subject.Databases, subject
	e.sourceID, e.targetID = subject.Source.SystemIdentifier, subject.Target.SystemIdentifier
	app := "dbshift-worker-" + strings.ReplaceAll(op.RunID, "-", "")
	e.sourceParams.App, e.targetParams.App = app, app
	return e, nil
}

func (e ends) databases() []database {
	var out []database
	for i, name := range e.databaseNames {
		d := database{name: objectName(e.runID, i), source: e.sourceParams, target: e.targetParams}
		d.Claim = postgres.Claim{Name: name, Temporary: d.name, RunID: e.runID}
		d.source.Database, d.target.Database = name, name
		out = append(out, d)
	}
	return out
}

// failure turns a known problem into one that may be shown.
func failure(where string, err error) error {
	var problem *postgres.Problem
	if errors.As(err, &problem) {
		return &worker.Failure{Message: where + ": " + problem.Message, Err: err}
	}
	return err
}

// checkServers makes sure that both are still the servers that were approved.
func (e *ends) checkServers(ctx context.Context) error {
	source, err := postgres.Discover(ctx, e.s.Policy, e.sourceParams)
	if err != nil {
		return failure("Source", err)
	}
	target, err := postgres.Discover(ctx, e.s.Policy, e.targetParams)
	if err != nil {
		return failure("Target", err)
	}
	switch {
	case source.SystemIdentifier != e.sourceID || source.InRecovery:
		return worker.Permanent("The source is no longer the primary server that was approved.")
	case target.SystemIdentifier != e.targetID || target.InRecovery:
		return worker.Permanent("The target is no longer the primary server that was approved.")
	}
	e.sourceVersion, e.targetVersion = source.VersionNumber/10000, target.VersionNumber/10000
	return nil
}

// bootstrap makes the databases on the target and starts replication.
type bootstrap struct{ s scan.Scanner }

// Reconcile allows a repeat, because Run looks at what is there before each
// part and continues from it.
func (bootstrap) Reconcile(context.Context, worker.Op) (worker.Finding, worker.Outcome, error) {
	return worker.NotDone, worker.Outcome{}, nil
}

func (b bootstrap) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	e, err := loadApproved(ctx, b.s, op)
	if err != nil {
		return worker.Outcome{}, err
	}
	if err := e.checkServers(ctx); err != nil {
		return worker.Outcome{}, err
	}
	if err := postgres.EndSessions(ctx, b.s.Policy, e.sourceParams); err != nil {
		return worker.Outcome{}, failure("Source", err)
	}
	if err := postgres.EndSessions(ctx, b.s.Policy, e.targetParams); err != nil {
		return worker.Outcome{}, failure("Target", err)
	}
	begun := false
	for _, d := range e.databases() {
		state, err := postgres.ReadClaim(ctx, b.s.Policy, e.targetParams, d.Claim)
		if err != nil {
			return worker.Outcome{}, failure("Target", err)
		}
		begun = begun || state == postgres.Preparing || state == postgres.Prepared
	}
	if !begun {
		if err := worker.CheckAgain(ctx, b.s, op, e.approvedSource); err != nil {
			return worker.Outcome{}, err
		}
	}
	for _, d := range e.databases() {
		if err := b.start(ctx, op, e, d); err != nil {
			return worker.Outcome{}, err
		}
	}
	return worker.Outcome{Detail: fmt.Sprintf("Created %s with the source's schema, and started copying the rows", count(len(e.databaseNames), "database"))}, nil
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}

// start brings one database to the point where PostgreSQL replicates it. The
// order matters: the publication must exist before the slot, and the slot
// before the subscription.
func (b bootstrap) start(ctx context.Context, op worker.Op, e ends, d database) error {
	state, err := postgres.ReadClaim(ctx, b.s.Policy, e.targetParams, d.Claim)
	if err != nil {
		return failure("Target", err)
	}
	if state == postgres.Foreign {
		return worker.Permanent("The target already has a database named " + d.Name + ", which this run did not make.")
	}
	if state != postgres.Prepared {
		if err := b.copySchema(ctx, op, e, d); err != nil {
			return err
		}
	}
	// A slot made for a subscription that already runs would start too late, and
	// silently skip changes. If that one lost its slot, the next step says so.
	existing, err := postgres.ReadSubscription(ctx, b.s.Policy, d.target, d.name)
	if err != nil {
		return failure("Target", err)
	}
	if existing != nil {
		return nil
	}
	if err := postgres.EnsureLogicalSlot(ctx, b.s.Policy, d.source, d.name); err != nil {
		return failure("Source", err)
	}
	conninfo, err := e.conninfo(d)
	if err != nil {
		return err
	}
	err = postgres.EnsureSubscription(ctx, b.s.Policy, d.target, d.name, conninfo)
	if strings.HasPrefix(postgres.SQLState(err), "08") {
		return &worker.Failure{Message: "The target cannot connect to the source. Check the replication address, the source's pg_hba.conf, and that the target server has the source's CA certificate. The target's PostgreSQL log says more.", Err: err}
	}
	return failure("Target", err)
}

// copySchema makes the database on the target and copies the schema. Whatever
// an earlier attempt left there is replaced: it cannot hold rows yet.
func (b bootstrap) copySchema(ctx context.Context, op worker.Op, e ends, d database) error {
	tools, err := b.s.Tools.Find(ctx, e.sourceVersion, e.targetVersion)
	if err != nil {
		return &worker.Failure{Message: "DBShift no longer finds a fitting pg_dump, pg_restore and psql.", Err: err}
	}
	spec, err := postgres.ReadDatabaseSpec(ctx, b.s.Policy, d.source)
	if err != nil {
		return failure("Source", err)
	}
	// The dump, the publication and the recorded schema must describe the same
	// tables, and no transaction can span all three.
	before, err := postgres.ReadSchema(ctx, b.s.Policy, d.source)
	if err != nil {
		return failure("Source", err)
	}
	if err := postgres.ReplacePublication(ctx, b.s.Policy, d.source, d.name); err != nil {
		return failure("Source", err)
	}
	dump, err := tools.Dump(ctx, d.source)
	if err != nil {
		return &worker.Failure{Message: "The schema of " + d.Name + " could not be read from the source. The control plane log says why.", Err: err}
	}
	after, err := postgres.ReadSchema(ctx, b.s.Policy, d.source)
	if err != nil {
		return failure("Source", err)
	}
	if changed := before.Differences(after); len(changed) > 0 {
		return &worker.Failure{Message: "The schema of " + d.Name + " changed while it was copied: " + some(changed) + "."}
	}
	if err := b.s.Store.SaveSchema(ctx, op.RunID, op.Token, d.Name, after); err != nil {
		return err
	}
	if err := postgres.RecreateDatabase(ctx, b.s.Policy, e.targetParams, d.Claim, spec); err != nil {
		return failure("Target", err)
	}
	if err := tools.Restore(ctx, d.target, dump); err != nil {
		return &worker.Failure{Message: "The target did not accept the schema of " + d.Name + ". The control plane log says why.", Err: err}
	}
	return failure("Target", postgres.MarkPrepared(ctx, b.s.Policy, e.targetParams, d.Claim))
}

// some names the first few of many.
func some(names []string) string {
	if len(names) > 3 {
		return strings.Join(names[:3], ", ") + fmt.Sprintf(" and %d more", len(names)-3)
	}
	return strings.Join(names, ", ")
}

// conninfo is how the target reaches the source. PostgreSQL stores it on the
// target, where only superusers can read it.
func (e ends) conninfo(d database) (string, error) {
	host, port := e.source.Host, strconv.Itoa(e.source.Port)
	if e.source.ReplicationAddress != "" {
		var err error
		if host, port, err = net.SplitHostPort(e.source.ReplicationAddress); err != nil {
			return "", err
		}
	}
	settings := map[string]string{
		"host": host, "port": port, "dbname": d.Name, "user": e.source.Username, "password": d.source.Password.Reveal(),
		"sslmode": e.source.TLSMode, "connect_timeout": "10", "gssencmode": "disable",
		// Notice a dead source or network within about a minute.
		"keepalives_idle": "30", "keepalives_interval": "10", "keepalives_count": "3",
	}
	switch {
	case e.source.TLSMode != postgres.TLSVerifyFull:
		if ip, err := netip.ParseAddr(host); err != nil || !ip.IsLoopback() {
			return "", worker.Permanent("The target would reach the source without encryption. Turn on TLS for the source.")
		}
	case e.source.CACert == "" && e.targetVersion < 16:
		return "", worker.Permanent("PostgreSQL 15 cannot use the system's CA certificates. Add the source's CA certificate to its connection.")
	case e.source.CACert == "":
		settings["sslrootcert"] = "system"
	}
	// Otherwise PostgreSQL on the target reads ~/.postgresql/root.crt. DBShift
	// cannot put a file there.
	return pgtools.Conninfo(settings), nil
}

const (
	pollEvery = time.Second
	// caughtUp is how far behind a target may be and still count as ready. A
	// busy source is never at zero.
	caughtUp = 16 << 20
	// Reading a whole schema is more work than reading positions.
	schemaEvery = 10 * time.Second
)

// view is what both servers say about one database.
type view struct {
	source  postgres.Publisher
	target  postgres.Subscription
	reached bool
}

const lostSlot = "The source has deleted WAL that the target still needs, because max_slot_wal_keep_size was exceeded. Abort, then start again."

// look reads both sides of a database and makes sure they still belong
// together. Position is on the source.
func (e ends) look(ctx context.Context, d database, position string) (v view, err error) {
	if position == "" {
		position = "FFFFFFFF/FFFFFFFF"
	}
	if v.source, v.reached, err = postgres.ReadPublisher(ctx, e.s.Policy, d.source, d.name, position); err != nil {
		return v, failure("Source", err)
	}
	target, err := postgres.ReadSubscription(ctx, e.s.Policy, d.target, d.name)
	if err != nil {
		return v, failure("Target", err)
	}
	if target != nil {
		v.target = *target
	}
	switch {
	case v.source.SystemIdentifier != e.sourceID || v.source.InRecovery:
		return v, worker.Permanent("The source is no longer the primary server that was approved.")
	case target != nil && target.SystemIdentifier != e.targetID:
		return v, worker.Permanent("The target is no longer the server that was approved.")
	}
	if problem := broken(&v.source, target); problem != "" {
		return v, worker.Permanent(d.Name + ": " + problem)
	}
	return v, nil
}

// broken says why replication cannot go on by itself, or "".
func broken(source *postgres.Publisher, target *postgres.Subscription) string {
	switch {
	case source != nil && source.Slot == nil:
		return "The replication slot on the source is gone."
	case source != nil && source.Slot.WALStatus == "lost":
		return lostSlot
	case target == nil:
		return "The subscription on the target is gone."
	case !target.Enabled:
		return "The subscription on the target is disabled."
	}
	return ""
}

// checkSchema notices that someone changed the source's schema. PostgreSQL
// does not replicate that, and could go on without a new table or column.
func (e ends) checkSchema(ctx context.Context, d database) error {
	copied, err := e.s.Store.Schema(ctx, e.runID, d.Name)
	if err != nil {
		return err
	}
	now, err := postgres.ReadSchema(ctx, e.s.Policy, d.source)
	if err != nil {
		return failure("Source", err)
	}
	if changed := postgres.Schema(copied).Differences(now); len(changed) > 0 {
		return worker.Permanent("The source's schema changed in " + d.Name + ": " + some(changed) +
			". Schema changes are not replicated. Undo them and resume, or abort and start again.")
	}
	return nil
}

// syncing waits until every table is copied and the target has confirmed
// everything the source had written by then.
type syncing struct{ s scan.Scanner }

// Reconcile allows a repeat because the step only watches, and copies
// sequence values, which can be done any number of times.
func (syncing) Reconcile(context.Context, worker.Op) (worker.Finding, worker.Outcome, error) {
	return worker.NotDone, worker.Outcome{}, nil
}

func (y syncing) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	e, err := loadApproved(ctx, y.s, op)
	if err != nil {
		return worker.Outcome{}, err
	}
	mark := ""
	var checked time.Time
	for {
		all := true
		tables, position := 0, ""
		for _, d := range e.databases() {
			v, err := e.look(ctx, d, mark)
			if err := lasting(err); err != nil {
				return worker.Outcome{}, err
			}
			all = all && err == nil && v.target.Tables == v.target.ReadyTables && (mark == "" || v.reached && following(v))
			tables, position = tables+v.target.Tables, v.source.Position
		}
		if time.Since(checked) > schemaEvery {
			for _, d := range e.databases() {
				if err := lasting(e.checkSchema(ctx, d)); err != nil {
					return worker.Outcome{}, err
				}
			}
			checked = time.Now()
		}
		switch {
		case all && mark == "":
			mark = position
			continue
		case all:
			// The changes that came with the last rows must not be missed.
			sequences, err := e.finish(ctx)
			if err != nil {
				return worker.Outcome{}, err
			}
			return worker.Outcome{Detail: fmt.Sprintf("Copied %s. The target confirmed everything up to %s. Set %s", count(tables, "table"), mark, count(sequences, "sequence"))}, nil
		}
		if err := worker.Pause(ctx, pollEvery); err != nil {
			return worker.Outcome{}, err
		}
	}
}

func following(v view) bool {
	return v.source.Sender != nil && v.source.Sender.State == "streaming" && v.source.ConfirmedBehind != nil && *v.source.ConfirmedBehind <= caughtUp
}

// lasting drops errors that may pass. Either server may be restarting. That
// takes as long as it takes, and the page shows it.
func lasting(err error) error {
	var known *worker.Failure
	if errors.As(err, &known) && !known.Permanent {
		return nil
	}
	return err
}

// finish checks the schemas and copies the sequences' values.
func (e ends) finish(ctx context.Context) (sequences int, err error) {
	for _, d := range e.databases() {
		if err := e.checkSchema(ctx, d); err != nil {
			return 0, err
		}
		n, err := postgres.SyncSequences(ctx, e.s.Policy, d.source, d.target)
		if err != nil {
			return 0, failure("Sequences in "+d.Name, err)
		}
		sequences += n
	}
	return sequences, nil
}

// ready confirms the state that people are about to rely on. The worker
// repeats it until the cutover, which also keeps the sequences close.
type ready struct{ s scan.Scanner }

func (ready) Reconcile(context.Context, worker.Op) (worker.Finding, worker.Outcome, error) {
	return worker.NotDone, worker.Outcome{}, nil
}

func (r ready) Run(ctx context.Context, op worker.Op) (worker.Outcome, error) {
	e, err := loadApproved(ctx, r.s, op)
	if err != nil {
		return worker.Outcome{}, err
	}
	for _, d := range e.databases() {
		v, err := e.look(ctx, d, "")
		if err != nil {
			return worker.Outcome{}, err
		}
		if v.source.Sender == nil || v.source.Sender.State != "streaming" {
			return worker.Outcome{}, &worker.Failure{Message: d.Name + ": The target is not connected to the source."}
		}
	}
	sequences, err := e.finish(ctx)
	if err != nil {
		return worker.Outcome{}, err
	}
	return worker.Outcome{Detail: fmt.Sprintf("Replicating %s, and keeping %s close", count(len(e.databaseNames), "database"), count(sequences, "sequence"))}, nil
}

// Cleanup removes the databases that the run made on the target, and its slots
// and publications on the source. An abort, which a person asked for with a
// reason, is the only thing that makes DBShift delete any of them, and only
// those that carry the run's id.
func Cleanup(s scan.Scanner) func(context.Context, worker.Op) error {
	return func(ctx context.Context, op worker.Op) error {
		begun, err := s.Store.StepBegun(ctx, op.RunID, workflow.Bootstrap)
		if err != nil || !begun {
			return err
		}
		e, err := loadApproved(ctx, s, op)
		if err != nil {
			return err
		}
		// Even if the target cannot be reached, try to free the source, where a
		// forgotten slot would fill the disk.
		var errs []error
		endErr := e.sameServer(ctx, "Target", e.targetParams, e.targetID)
		sourceErr := e.sameServer(ctx, "Source", e.sourceParams, e.sourceID)
		for _, d := range e.databases() {
			var subscription uint32
			if endErr == nil {
				id, err := e.cleanTarget(ctx, d)
				subscription = id
				errs = append(errs, failure("Target", err))
			}
			if sourceErr == nil {
				if err := postgres.DropLogicalSlots(ctx, s.Policy, e.sourceParams, d.name, subscription, e.targetID); err != nil {
					errs = append(errs, failure("Cannot remove the replication slot "+d.name+" from the source", err))
				}
				errs = append(errs, failure("Source", postgres.DropPublication(ctx, s.Policy, d.source, d.name)))
			}
		}
		return errors.Join(append([]error{sourceErr, endErr}, errs...)...)
	}
}

// sameServer refuses to delete anything on a server that was not approved.
func (e ends) sameServer(ctx context.Context, name string, params postgres.Params, want string) error {
	found, err := postgres.Discover(ctx, e.s.Policy, params)
	if err != nil {
		return failure(name, err)
	}
	if found.SystemIdentifier != want {
		return &worker.Failure{Message: name + ": This is no longer the server that was approved, so nothing was removed from it."}
	}
	return failure(name, postgres.EndSessions(ctx, e.s.Policy, params))
}

func (e ends) cleanTarget(ctx context.Context, d database) (subscription uint32, err error) {
	state, err := postgres.ReadClaim(ctx, e.s.Policy, e.targetParams, d.Claim)
	if err != nil {
		return 0, err
	}
	if state == postgres.Prepared {
		if subscription, err = postgres.DropSubscription(ctx, e.s.Policy, d.target, d.name); err != nil {
			return subscription, err
		}
	}
	return subscription, postgres.DropDatabase(ctx, e.s.Policy, e.targetParams, d.Claim)
}
