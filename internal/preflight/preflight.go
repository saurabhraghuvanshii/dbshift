// Package preflight decides whether a planned migration can work. It judges
// facts collected by the postgres package and makes no connections itself.
package preflight

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// Strategy is how data gets to the target.
type Strategy string

// The strategies. Physical copies the whole server (decision D3).
const (
	Physical Strategy = "physical"
	Logical  Strategy = "logical"
)

// The range of major versions the scanner is tested against.
const (
	MinMajor = 15
	MaxMajor = 19
)

// Status is the result of one check.
type Status string

// Anything that could make a migration fail or lose data blocks it. That
// includes facts DBShift needs but could not read.
const (
	Pass    Status = "pass"
	Warning Status = "warning"
	Blocker Status = "blocker"
)

// Check is one conclusion, with the facts behind it.
type Check struct {
	ID       string   `json:"id"`
	Status   Status   `json:"status"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Fix      string   `json:"fix"`
	Evidence []string `json:"evidence"`
}

// Verdict sums up a report.
type Verdict string

// Compatible does not mean safe to cut over: that needs live replication,
// validation, restore proof and approval.
const (
	Compatible Verdict = "compatible"
	Blocked    Verdict = "blocked"
)

// Capacity is measured on the source. Nothing in it is a time estimate.
type Capacity struct {
	// DataBytes is nil if the size of any database is hidden from the role.
	DataBytes    *int64 `json:"data_bytes"`
	Databases    int    `json:"databases"`
	Tables       int    `json:"tables"`
	LargestTable string `json:"largest_table"`
	LargestBytes int64  `json:"largest_bytes"`
}

// Report is the outcome of a scan.
type Report struct {
	Verdict       Verdict  `json:"verdict"`
	SourceVersion string   `json:"source_version"`
	TargetVersion string   `json:"target_version"`
	SourceSystem  string   `json:"source_system"`
	TargetSystem  string   `json:"target_system"`
	Databases     []string `json:"databases"`
	Capacity      Capacity `json:"capacity"`
	Checks        []Check  `json:"checks"`
}

// Plan is what the user wants to do.
type Plan struct {
	Strategy Strategy
	// Databases to move. Empty for a physical plan, which moves them all.
	Databases []string
	// Agent is what is known about the target's agent. Only physical plans
	// need one.
	Agent Agent
	// CanCopySchema is whether DBShift has a pg_dump that fits both servers.
	// Only logical plans need one.
	CanCopySchema bool
	// GatewayHost is the name applications use for the gateway. Empty without
	// a gateway.
	GatewayHost string
}

// Agent describes the program that would replace the target's data.
type Agent struct {
	Configured bool
	Problem    string
	FreeBytes  int64
}

type scan struct {
	plan           Plan
	source, target *postgres.Inventory
	moving         []postgres.DatabaseInventory
	checks         []Check
}

func (s *scan) add(status Status, id, title, detail, fix string, evidence ...string) {
	if evidence == nil {
		evidence = []string{}
	}
	s.checks = append(s.checks, Check{id, status, title, detail, fix, evidence})
}

func (s *scan) pass(id, title, detail string) { s.add(Pass, id, title, detail, "") }

func (s *scan) warn(id, title, detail, fix string, evidence ...string) {
	s.add(Warning, id, title, detail, fix, evidence...)
}

func (s *scan) block(id, title, detail, fix string, evidence ...string) {
	s.add(Blocker, id, title, detail, fix, evidence...)
}

// Evaluate checks a plan against both servers.
func Evaluate(plan Plan, source, target *postgres.Inventory) Report {
	s := &scan{plan: plan, source: source, target: target}
	s.servers()
	s.versions()
	s.selectDatabases()
	s.extensions()
	s.collations()
	s.encodings()
	s.tablespaces()
	s.activity()
	if plan.Strategy == Physical {
		s.physicalSource()
		s.physicalTarget()
		s.unloggedPhysical()
		s.rewind()
		s.agent()
	} else {
		s.logicalServers()
		s.logicalTarget()
		s.logicalObjects()
		s.roles()
		s.restore()
	}
	s.gateway()
	s.backups()
	capacity := s.capacity()

	report := Report{
		Verdict: Compatible, SourceVersion: source.Version, TargetVersion: target.Version,
		SourceSystem: source.SystemIdentifier, TargetSystem: target.SystemIdentifier,
		Databases: []string{}, Capacity: capacity, Checks: s.checks,
	}
	for _, database := range s.moving {
		report.Databases = append(report.Databases, database.Name)
	}
	rank := map[Status]int{Blocker: 0, Warning: 1, Pass: 2}
	slices.SortStableFunc(report.Checks, func(a, b Check) int { return rank[a.Status] - rank[b.Status] })
	if report.Checks[0].Status == Blocker {
		report.Verdict = Blocked
	}
	return report
}

func major(i *postgres.Inventory) int { return i.VersionNumber / 10000 }

func (s *scan) servers() {
	if s.source.SystemIdentifier == s.target.SystemIdentifier {
		s.block("distinct_servers", "Source and target are the same server",
			"Both have the same system identifier. The target may be an existing copy of the source.",
			"Use a separately created PostgreSQL server as the target.")
	} else {
		s.pass("distinct_servers", "Source and target are different servers", "")
	}
	for _, side := range s.sides() {
		if side.InRecovery {
			s.block(side.id+"_primary", "The "+side.id+" is a standby", "A standby is read-only and follows another server.",
				"Connect to a primary server.")
		}
	}
}

// gateway checks that applications which verify certificates can reach both
// servers through the gateway, which does not decrypt anything.
func (s *scan) gateway() {
	if s.plan.GatewayHost == "" {
		return
	}
	for _, side := range s.sides() {
		id, title := side.id+"_gateway_name", "The "+side.id+"'s certificate covers the gateway's name"
		if side.Certificate == nil {
			s.warn(id, "The "+side.id+" was reached without TLS",
				"The gateway passes TLS through, so applications can only encrypt if the server does.",
				"Turn on TLS on the server, with a certificate that includes "+s.plan.GatewayHost+".")
		} else if err := side.Certificate.VerifyHostname(s.plan.GatewayHost); err != nil {
			s.warn(id, "The "+side.id+"'s certificate does not cover the gateway's name",
				"Applications that use sslmode=verify-full would refuse this server when they connect through the gateway.",
				"Add "+s.plan.GatewayHost+" to the certificate's subject alternative names.")
		} else {
			s.pass(id, title, "")
		}
	}
}

type side struct {
	id string
	*postgres.Inventory
}

func (s *scan) sides() []side { return []side{{"source", s.source}, {"target", s.target}} }

func (s *scan) versions() {
	from, to := major(s.source), major(s.target)
	versions := []string{"Source " + s.source.Version, "Target " + s.target.Version}
	for _, side := range s.sides() {
		if m := major(side.Inventory); m < MinMajor || m > MaxMajor {
			s.block(side.id+"_version", fmt.Sprintf("PostgreSQL %d is not supported", m),
				fmt.Sprintf("DBShift is tested with versions %d to %d.", MinMajor, MaxMajor), "Use a supported version.", versions...)
		}
	}
	switch {
	case s.plan.Strategy == Physical && from != to:
		s.block("version_match", "Major versions differ",
			"Physical replication copies data files, which only work with the same major version.",
			"Use logical replication, or a target with the same major version.", versions...)
	case to < from:
		s.block("version_match", "The target is older than the source",
			"Moving to an older major version can fail on features the target lacks.",
			"Use a target with the same or a newer major version.", versions...)
	case from == to && s.target.VersionNumber < s.source.VersionNumber:
		s.warn("version_match", "The target is missing minor updates",
			"The source has fixes the target lacks.", "Update the target to at least the source's minor version.", versions...)
	default:
		s.add(Pass, "version_match", "Versions are compatible", "", "", versions...)
	}
}

func (s *scan) selectDatabases() {
	if s.plan.Strategy == Physical {
		s.moving = s.source.Contents
		names := []string{}
		for _, database := range s.moving {
			names = append(names, database.Name)
		}
		s.add(Pass, "scope", "Every database on the source will move together",
			"Physical replication cannot leave any out.", "", names...)
	} else {
		for _, name := range s.plan.Databases {
			database := s.source.Database(name)
			if database == nil {
				s.block("database_exists:"+name, "Database "+name+" does not exist on the source", "",
					"Create a new plan with databases that exist.")
				continue
			}
			s.moving = append(s.moving, *database)
		}
	}
	for _, database := range s.moving {
		if database.Unreadable != "" {
			s.block("database_readable:"+database.Name, "Database "+database.Name+" could not be checked", database.Unreadable,
				"Let the source role connect to it, then run the checks again.")
		}
	}
}

func (s *scan) extensions() {
	var missing, versions, uses []string
	for _, database := range s.moving {
		for _, extension := range database.Extensions {
			label := fmt.Sprintf("%s %s in %s", extension.Name, extension.Version, database.Name)
			available := s.target.AvailableExtensions[extension.Name]
			switch {
			case len(available) == 0:
				missing = append(missing, label)
			case !slices.Contains(available, extension.Version):
				versions = append(versions, label+" (target has "+strings.Join(available, ", ")+")")
			default:
				uses = append(uses, label)
			}
		}
	}
	if missing != nil {
		s.block("extensions_available", "The target lacks extensions the source uses", "",
			"Install these extension packages on the target server.", missing...)
	}
	if versions != nil {
		s.warn("extensions_version", "Extension versions differ", "Behaviour or stored data may change between versions.",
			"Install the same versions on the target, or read their upgrade notes.", versions...)
	}
	if missing == nil && versions == nil {
		s.add(Pass, "extensions_available", "The target has every extension the source uses", "", "", uses...)
	}
	s.preloads()
}

func (s *scan) preloads() {
	source, readSource := s.source.Settings["shared_preload_libraries"]
	target, readTarget := s.target.Settings["shared_preload_libraries"]
	if !readSource || !readTarget {
		s.warn("preload_libraries", "Preloaded libraries could not be compared",
			"The roles may not read shared_preload_libraries.", "Grant pg_monitor to the DBShift role on both servers.")
		return
	}
	split := func(list string) []string {
		return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '"' })
	}
	loaded := split(target)
	missing := slices.DeleteFunc(split(source), func(library string) bool { return slices.Contains(loaded, library) })
	if len(missing) > 0 {
		s.warn("preload_libraries", "The target does not preload the same libraries",
			"Some extensions do nothing unless preloaded.", "Add them to shared_preload_libraries on the target.", missing...)
		return
	}
	s.pass("preload_libraries", "The target preloads every library the source does", "")
}

func (s *scan) collations() {
	seen := map[string]bool{}
	var missing, changed, unknown, stale []string
	for _, database := range s.moving {
		for _, used := range append([]postgres.Collation{database.Collation}, database.IndexCollations...) {
			label := used.Locale + " in " + database.Name
			if !used.Versioned() || seen[label+used.Provider] {
				continue
			}
			seen[label+used.Provider] = true
			if used.Recorded != "" && used.Actual != "" && used.Recorded != used.Actual {
				stale = append(stale, fmt.Sprintf("%s: built with %s, now %s", label, used.Recorded, used.Actual))
			}
			target, exists := s.target.Collations[used.Key()]
			switch {
			case !exists && s.reportsVersions():
				missing = append(missing, label)
			case !exists || used.Actual == "" || target.Actual == "":
				unknown = append(unknown, label)
			case used.Actual != target.Actual:
				changed = append(changed, fmt.Sprintf("%s: source %s, target %s", label, used.Actual, target.Actual))
			}
		}
	}
	if stale != nil {
		s.warn("collation_stale", "Some source indexes may already be out of order",
			"The operating system's sorting rules changed after they were built.",
			"Rebuild them with REINDEX, then run ALTER DATABASE or ALTER COLLATION ... REFRESH VERSION.", stale...)
	}
	if missing != nil {
		s.block("collation_available", "The target lacks locales the source uses", "", "Install these locales on the target server.", missing...)
	}
	if changed != nil && s.plan.Strategy == Physical {
		s.block("collation_version", "Sorting rules differ between the servers",
			"Copied indexes would be in the wrong order, which gives wrong results and lets duplicates in.",
			"Use a target with the same operating system and ICU versions, or use logical replication.", changed...)
	} else if changed != nil {
		s.warn("collation_version", "Sorting rules differ between the servers",
			"Indexes are rebuilt on the target, but text may sort differently.", "Check queries that depend on text order.", changed...)
	}
	if unknown != nil {
		s.warn("collation_unknown", "Sorting rules could not be compared",
			"The platform does not report a version for these locales.",
			"Confirm that both servers run the same operating system version.", unknown...)
	}
	if missing == nil && changed == nil && unknown == nil {
		s.pass("collation_version", "Sorting rules match", "")
	}
}

// reportsVersions is false on platforms such as Alpine Linux, which accept any
// locale name and list none, so an absent locale proves nothing.
func (s *scan) reportsVersions() bool {
	for _, collation := range s.target.Collations {
		if collation.Provider == "c" && collation.Versioned() && collation.Actual != "" {
			return true
		}
	}
	return false
}

func (s *scan) encodings() {
	var loose []string
	for _, database := range s.moving {
		if database.Encoding == "SQL_ASCII" {
			loose = append(loose, database.Name)
		}
	}
	if loose != nil {
		s.warn("encoding", "Some databases do not check text encoding",
			"SQL_ASCII accepts any bytes, so text may be invalid in every other encoding.",
			"Keep SQL_ASCII on the target, or clean the text first.", loose...)
		return
	}
	s.pass("encoding", "Text encodings can be kept", "")
}

func (s *scan) tablespaces() {
	if s.plan.Strategy == Physical {
		if len(s.source.Tablespaces) > 0 {
			s.block("tablespaces", "The source uses custom tablespaces",
				"Their files live outside the data directory, and DBShift cannot place them on the target.",
				"Move these objects to pg_default and drop the tablespaces, or use logical replication.", s.source.Tablespaces...)
			return
		}
	} else {
		var missing []string
		for _, database := range s.moving {
			for _, name := range database.Tablespaces {
				if !slices.Contains(s.target.Tablespaces, name) && !slices.Contains(missing, name) {
					missing = append(missing, name)
				}
			}
		}
		if missing != nil {
			s.block("tablespaces", "The target lacks tablespaces the source uses", "", "Create them on the target.", missing...)
			return
		}
	}
	s.pass("tablespaces", "Tablespaces need no changes", "")
}

func (s *scan) activity() {
	if n := s.source.PreparedTransactions; n > 0 {
		s.warn("prepared_transactions", "The source has prepared transactions",
			fmt.Sprintf("They hold locks and must finish before cutover. Found: %d.", n), "Commit or roll them back. See pg_prepared_xacts.")
	}
	if s.source.Subscriptions.Count > 0 {
		s.warn("subscriptions", "The source receives data through subscriptions",
			"They will not move to the target by themselves, or may start there too early.",
			"Plan how each subscription will be stopped and recreated.", examples(s.source.Subscriptions)...)
	}
}

func examples(l postgres.Listing) []string {
	if more := l.Count - len(l.Examples); more > 0 {
		return append(slices.Clone(l.Examples), fmt.Sprintf("and %d more", more))
	}
	return l.Examples
}

// number reads an integer setting.
func number(i *postgres.Inventory, name string) (int, bool) {
	n, err := strconv.Atoi(i.Settings[name])
	return n, err == nil
}

// free checks that a limited resource has room.
func (s *scan) free(side side, id, setting string, used, need int) {
	limit, ok := number(side.Inventory, setting)
	switch {
	case !ok:
		s.block(id, setting+" on the "+side.id+" could not be read", "", "Grant pg_monitor to the DBShift role.")
	case limit-used < need:
		s.block(id, "The "+side.id+" does not have enough "+setting,
			fmt.Sprintf("%d of %d are in use, and this migration needs %d.", used, limit, need),
			fmt.Sprintf("Raise %s to at least %d and restart the server.", setting, used+need))
	default:
		s.pass(id, "The "+side.id+" has enough "+setting, fmt.Sprintf("%d of %d are in use.", used, limit))
	}
}

func (s *scan) replicationPrivilege() {
	if s.source.RoleReplication || s.source.RoleSuperuser {
		s.pass("replication_privilege", "The source role can start replication", "")
		return
	}
	s.block("replication_privilege", "The source role cannot start replication", "", "Run ALTER ROLE ... REPLICATION for it on the source.")
}

func (s *scan) physicalSource() {
	source := side{"source", s.source}
	if s.source.WALLevel == "minimal" {
		s.block("wal_level", "wal_level is minimal", "Replication needs replica or logical.",
			"Set wal_level = replica on the source and restart it.")
	} else {
		s.pass("wal_level", "wal_level allows physical replication", "wal_level is "+s.source.WALLevel+".")
	}
	s.replicationPrivilege()
	// The base backup uses two connections, one of which streams WAL.
	s.free(source, "wal_senders", "max_wal_senders", s.source.UsedSenders, 2)
	s.free(source, "replication_slots", "max_replication_slots", s.source.UsedSlots, 1)
}

// platform returns the parts of a build target that decide whether data files
// and sorting are compatible: the CPU and the C library.
func platform(triple string) string {
	parts := strings.Split(triple, "-")
	if len(parts) < 3 {
		return ""
	}
	return parts[0] + " " + parts[len(parts)-1]
}

func (s *scan) physicalTarget() {
	from, to := platform(s.source.Platform), platform(s.target.Platform)
	builds := []string{"Source " + s.source.Platform, "Target " + s.target.Platform}
	if from == "" || from != to {
		s.block("platform", "The servers are built for different platforms",
			"Data files and sorting depend on the processor and C library.",
			"Use a target built for the same platform, or use logical replication.", builds...)
	} else {
		s.add(Pass, "platform", "The servers are built for the same platform", "", "", builds...)
	}

	var differ []string
	for _, name := range []string{"block_size", "wal_block_size", "segment_size"} {
		if from, to := s.source.Settings[name], s.target.Settings[name]; from == "" || from != to {
			differ = append(differ, fmt.Sprintf("%s: source %s, target %s", name, from, to))
		}
	}
	if differ != nil {
		s.block("storage_layout", "The servers store data differently", "These are fixed when PostgreSQL is compiled.",
			"Use a PostgreSQL build with the same options.", differ...)
	} else {
		s.pass("storage_layout", "Both servers use the same storage layout", "")
	}

	// A standby refuses to start, or stops, if any of these is lower.
	var low []string
	for _, name := range []string{"max_connections", "max_worker_processes", "max_wal_senders", "max_prepared_transactions", "max_locks_per_transaction"} {
		from, ok1 := number(s.source, name)
		to, ok2 := number(s.target, name)
		if !ok1 || !ok2 || to < from {
			low = append(low, fmt.Sprintf("%s: source %s, target %s", name, s.source.Settings[name], s.target.Settings[name]))
		}
	}
	if low != nil {
		s.block("standby_settings", "Some target settings are too low", "A standby will not run with lower values than its source.",
			"Raise these on the target to at least the source's values.", low...)
	} else {
		s.pass("standby_settings", "Target settings are high enough for a standby", "")
	}

	var occupied []string
	for _, database := range s.target.Contents {
		if database.Name != "postgres" || database.Unreadable != "" || database.UserObjects > 0 || database.LargeObjects > 0 {
			occupied = append(occupied, database.Name)
		}
	}
	if occupied != nil {
		s.block("target_empty", "The target already holds data", "A physical copy replaces everything on the target.",
			"Use a new, empty server. Do not empty this one unless you are sure nobody needs it.", occupied...)
	} else {
		s.pass("target_empty", "The target is empty", "A physical copy will replace it.")
	}
}

func (s *scan) unloggedPhysical() {
	for _, database := range s.moving {
		if database.Unlogged.Count > 0 {
			s.warn("unlogged:"+database.Name, "Unlogged tables in "+database.Name+" will be empty on the target",
				"PostgreSQL does not replicate their contents.", "Run ALTER TABLE ... SET LOGGED on any whose data matters.",
				examples(database.Unlogged)...)
		}
	}
}

// rewind checks whether the old source could rejoin quickly after cutover
// (decision D4).
func (s *scan) rewind() {
	hints, checksums := s.source.Settings["wal_log_hints"], s.source.Settings["data_checksums"]
	var reasons []string
	if hints != "on" && checksums != "on" {
		reasons = append(reasons, "Neither wal_log_hints nor data checksums are on")
	}
	if s.source.Settings["full_page_writes"] != "on" {
		reasons = append(reasons, "full_page_writes is off")
	}
	if reasons != nil {
		s.warn("rewind", "Rollback will need a full rebuild of the old source",
			"pg_rewind cannot be used, so rollback stays unavailable until a complete new copy is made.",
			"Turn on wal_log_hints and full_page_writes on the source and restart it.", reasons...)
		return
	}
	if keep, ok := number(s.source, "wal_keep_size"); !ok || keep == 0 && !s.archiving() {
		s.warn("rewind", "pg_rewind may lack the WAL it needs",
			"The source neither archives WAL nor keeps a minimum amount, so rollback may need a full rebuild.",
			"Set up WAL archiving, or raise wal_keep_size on the source.")
		return
	}
	s.pass("rewind", "The old source can be rejoined with pg_rewind", "")
}

func (s *scan) archiving() bool {
	mode := s.source.Settings["archive_mode"]
	// The command itself may be hidden from the role; the mode never is.
	return mode == "on" || mode == "always"
}

func (s *scan) logicalServers() {
	source, target := side{"source", s.source}, side{"target", s.target}
	if s.source.WALLevel != "logical" {
		s.block("wal_level", "wal_level is "+s.source.WALLevel, "Logical replication needs logical.",
			"Set wal_level = logical on the source and restart it.")
	} else {
		s.pass("wal_level", "wal_level allows logical replication", "")
	}
	s.replicationPrivilege()
	n := len(s.plan.Databases)
	// Each database needs a slot that lasts and one more while tables are copied.
	s.free(source, "wal_senders", "max_wal_senders", s.source.UsedSenders, 2*n)
	s.free(source, "replication_slots", "max_replication_slots", s.source.UsedSlots, 2*n)
	s.free(target, "replication_workers", "max_logical_replication_workers", 0, 2*n)
	// PostgreSQL 18 split this limit off from max_replication_slots.
	origins := "max_replication_slots"
	if major(s.target) >= 18 {
		origins = "max_active_replication_origins"
	}
	s.free(target, "replication_origins", origins, 0, 2*n)
}

func (s *scan) logicalTarget() {
	if s.target.CanCreateSubscription {
		s.pass("subscription_privilege", "The target role can create subscriptions", "")
	} else {
		fix := "Grant pg_create_subscription to it on the target."
		if major(s.target) < 16 {
			fix = "PostgreSQL 15 needs a superuser for this. Use a superuser role or a newer target."
		}
		s.block("subscription_privilege", "The target role cannot create subscriptions", "", fix)
	}
	for _, database := range s.moving {
		id := "target_database:" + database.Name
		switch {
		case s.target.Database(database.Name) != nil:
			s.block(id, "The target already has a database named "+database.Name,
				"DBShift creates the database itself, so that an abort can remove exactly what the run made.",
				"Rename or drop it on the target if nobody needs it.")
		case !s.target.CanCreateDatabases:
			s.block(id, "The target role cannot create databases", "", "Run ALTER ROLE ... CREATEDB for it on the target.")
		default:
			s.pass(id, "Database "+database.Name+" can be created on the target", "")
		}
	}
	if s.target.Settings["log_statement"] == "all" || s.target.Settings["log_min_duration_statement"] == "0" {
		s.warn("target_log", "The target logs every statement", "Its log would then hold the source role's password.",
			"Set log_statement to ddl or less, and log_min_duration_statement above 0, during the migration.")
	}
	if s.plan.CanCopySchema {
		s.pass("schema_tools", "DBShift can copy the schema", "")
	} else {
		s.block("schema_tools", "DBShift has no fitting pg_dump, pg_restore and psql",
			fmt.Sprintf("It needs all three in one version from %d to %d, with the security fixes of August 2025.", major(s.source), major(s.target)),
			"Install current releases where the control plane runs. If they are not on its PATH, set DBSHIFT_PG_BIN_DIRS.")
	}
}

func (s *scan) logicalObjects() {
	for _, d := range s.moving {
		if d.Unreadable != "" {
			continue
		}
		clean := true
		block := func(l postgres.Listing, id, title, detail, fix string) {
			if l.Count > 0 {
				clean = false
				s.block(id+":"+d.Name, title+" in "+d.Name, detail, fix, examples(l)...)
			}
		}
		block(d.NoIdentity, "replica_identity", "Tables without a replica identity",
			"Updates and deletes on them would fail on the source once replication starts.",
			"Add a primary key, or set REPLICA IDENTITY to a unique index or FULL.")
		block(d.Unlogged, "unlogged", "Unlogged tables", "Logical replication skips them, so their data would be lost.",
			"Run ALTER TABLE ... SET LOGGED, or drop them.")
		block(d.NotReadable, "readable", "Tables or sequences the source role cannot read", "", "Grant it SELECT on them and USAGE on their schemas.")
		block(d.NotOwned, "publishable", "Tables the source role cannot publish", "Only an owner can add a table to a publication.",
			"Make the role a member of the roles that own them.")
		block(d.AlwaysTriggers, "always_triggers", "Triggers that also fire for replicated changes",
			"They already ran on the source, so their effects would happen twice.", "Set them to ENABLE TRIGGER, or drop them.")
		block(d.ForcedRLS, "forced_rls", "Tables with forced row-level security", "Rows could be hidden from replication.",
			"Run ALTER TABLE ... NO FORCE ROW LEVEL SECURITY, or use physical replication.")
		block(d.Uncomparable, "replica_identity_type", "Tables whose rows cannot be compared",
			"Their replica identity is FULL, but a column has a type such as json or xml, which has no equality.",
			"Add a primary key and use it as the replica identity.")
		if d.LargeObjects > 0 {
			clean = false
			s.block("large_objects:"+d.Name, "Large objects in "+d.Name,
				fmt.Sprintf("Logical replication does not copy them. Found: %d.", d.LargeObjects), "Move them into bytea columns, or use physical replication.")
		}
		if !d.CanCreate {
			clean = false
			s.block("publication_privilege:"+d.Name, "The source role cannot create a publication in "+d.Name, "",
				"Grant it CREATE on the database.")
		}
		if clean {
			s.pass("objects:"+d.Name, "Every table in "+d.Name+" can be replicated", fmt.Sprintf("Tables checked: %d.", d.Tables))
		}

		if d.MaterializedViews.Count > 0 {
			s.warn("materialized_views:"+d.Name, "Materialized views in "+d.Name, "They are not replicated.",
				"Refresh them on the target before cutover.", examples(d.MaterializedViews)...)
		}
		if d.ForeignTables.Count > 0 {
			s.warn("foreign_tables:"+d.Name, "Foreign tables in "+d.Name, "Only their definitions move. Their data stays on the remote server.",
				"Check that the target can reach the remote servers.", examples(d.ForeignTables)...)
		}
		if d.EventTriggers.Count > 0 {
			s.warn("event_triggers:"+d.Name, "Event triggers in "+d.Name, "They may interfere with schema changes DBShift makes.",
				"Review what they do.", examples(d.EventTriggers)...)
		}
		if d.Sequences > 0 {
			s.pass("sequences:"+d.Name, "Sequences in "+d.Name+" can be copied",
				fmt.Sprintf("DBShift copies their values again and again. The final ones follow the last write. Found: %d.", d.Sequences))
		}
		if d.ExtensionData.Count > 0 {
			s.warn("extension_data:"+d.Name, "Extensions that keep data of their own in "+d.Name,
				"DBShift creates them on the target, but does not copy rows in their tables.",
				"Copy settings you made for them by hand.", examples(d.ExtensionData)...)
		}
		if d.Publications.Count > 0 {
			s.warn("publications:"+d.Name, "Publications in "+d.Name, "They are not copied. Whoever subscribes to them has to move too.",
				"Plan how each subscriber will be moved.", examples(d.Publications)...)
		}
		if len(d.Settings) > 0 {
			s.warn("database_settings:"+d.Name, "Settings made for database "+d.Name, "ALTER DATABASE ... SET is not copied.",
				"Repeat them on the target.", d.Settings...)
		}
	}
}

func (s *scan) roles() {
	var owners, logins []string
	for _, database := range s.moving {
		for _, role := range slices.Concat(database.Owners, database.Grantees) {
			if !slices.Contains(s.target.Roles, role) && !slices.Contains(owners, role) {
				owners = append(owners, role)
			}
		}
	}
	for _, role := range s.source.LoginRoles {
		if !slices.Contains(s.target.Roles, role) && !slices.Contains(owners, role) {
			logins = append(logins, role)
		}
	}
	if owners != nil {
		s.block("roles_owners", "The target lacks roles that own objects or hold privileges", "Logical replication does not copy roles.",
			"Create these roles on the target.", owners...)
	} else {
		s.pass("roles_owners", "Every role the schema mentions exists on the target", "")
	}
	if len(logins) > 0 {
		s.warn("roles_logins", "Some login roles do not exist on the target", "Applications that use them could not connect after cutover.",
			"Create the ones that are still needed.", logins...)
	}
}

// restore checks that the target role may create the schema with its owners. A
// superuser always may.
func (s *scan) restore() {
	if s.target.RoleSuperuser {
		s.pass("restore_privilege", "The target role can create the whole schema", "It is a superuser.")
		return
	}
	var foreign, extensions []string
	clean := true
	for _, d := range s.moving {
		for _, owner := range d.Owners {
			if slices.Contains(s.target.Roles, owner) && !slices.Contains(s.target.SettableRoles, owner) && !slices.Contains(foreign, owner) {
				foreign = append(foreign, owner)
			}
		}
		for _, extension := range d.Extensions {
			// Every new database already has plpgsql.
			if extension.Name != "plpgsql" && slices.Contains(s.target.SuperuserExtensions, extension.Name) {
				extensions = append(extensions, extension.Name+" in "+d.Name)
			}
		}
		if d.Misplaced.Count > 0 {
			clean = false
			s.block("schema_owners:"+d.Name, "Objects in "+d.Name+" whose owner does not own the schema",
				"Only a superuser can recreate that on the target.",
				"Use a superuser on the target, or give the schema to the objects' owner. For the public schema, that is the owner of the database.",
				examples(d.Misplaced)...)
		}
		if d.EventTriggers.Count > 0 {
			clean = false
			s.block("event_triggers_privilege:"+d.Name, "Only a superuser can create the event triggers in "+d.Name, "",
				"Use a superuser on the target, or drop them.", examples(d.EventTriggers)...)
		}
	}
	if foreign != nil {
		s.block("roles_membership", "The target role cannot create objects for their owners", "",
			"On the target, grant these roles to it, or use a superuser.", foreign...)
	}
	if extensions != nil {
		s.block("extensions_privilege", "Only a superuser can create some extensions", "", "Use a superuser on the target.", extensions...)
	}
	if clean && foreign == nil && extensions == nil {
		s.pass("restore_privilege", "The target role can create the whole schema", "")
	}
}

func (s *scan) backups() {
	switch failed, archived := s.source.LastArchiveFailure, s.source.LastArchived; {
	case !s.archiving():
		s.warn("backups", "The source does not archive WAL",
			"It can only be restored to the time of a backup. DBShift cannot see whether backups exist.",
			"Set up WAL archiving. Cutover will require a proven restore.")
	case failed != nil && (archived == nil || failed.After(*archived)):
		s.warn("backups", "WAL archiving is failing on the source", "The latest attempt failed at "+failed.UTC().Format("2006-01-02 15:04 UTC")+".",
			"Fix archiving before migrating. Cutover will require a proven restore.")
	case archived == nil:
		s.warn("backups", "The source has not archived any WAL yet", "Archiving is on but unproven.",
			"Run pg_switch_wal() and check that the file arrives.")
	default:
		s.pass("backups", "The source archives WAL", "This does not prove that backups can be restored. Cutover will require that proof.")
	}
}

func (s *scan) capacity() Capacity {
	c := Capacity{Databases: len(s.moving)}
	var total int64
	known := true
	for _, database := range s.moving {
		if database.SizeBytes == nil {
			known = false
		} else {
			total += *database.SizeBytes
		}
		c.Tables += database.Tables
		if database.LargestBytes > c.LargestBytes {
			c.LargestBytes, c.LargestTable = database.LargestBytes, database.Name+": "+database.LargestTable
		}
	}
	detail := "The size of some databases is hidden from the source role."
	if known {
		c.DataBytes = &total
		detail = fmt.Sprintf("The data takes %.1f MiB on the source, and WAL kept during the copy needs room too.", float64(total)/(1<<20))
	}
	if free := s.plan.Agent.FreeBytes; s.plan.Strategy == Physical && s.plan.Agent.Problem == "" && free > 0 && known {
		s.targetSpace(total, free)
		return c
	}
	s.warn("disk_space", "Check free disk space yourself", detail+" PostgreSQL does not report free disk space.",
		"Confirm that the target can hold the data, and the source can hold extra WAL.")
	return c
}

// targetSpace compares the target's free space, which its agent reports, with
// the size of the data.
func (s *scan) targetSpace(total, free int64) {
	sizes := fmt.Sprintf("The data takes %.1f MiB, and the target has %.1f MiB free.", float64(total)/(1<<20), float64(free)/(1<<20))
	// WAL written during the copy needs room too.
	if free < total+total/5+1<<30 {
		s.block("disk_space", "The target's disk is too small", sizes+" DBShift wants a fifth more than the data, plus 1 GiB for WAL.",
			"Free up space on the target or use a larger disk.")
		return
	}
	s.warn("disk_space", "Check free disk space on the source yourself", sizes+" PostgreSQL does not report the source's free space.",
		"Confirm that the source can hold the WAL it writes during the copy.")
}

func (s *scan) agent() {
	switch agent := s.plan.Agent; {
	case !agent.Configured:
		s.warn("agent", "The target has no agent", "DBShift can do a dry run, but cannot replace the target's data.",
			"Install dbshift-agent on the target and add its address to the target connection.")
	case agent.Problem != "":
		s.block("agent", "The target's agent is not ready", agent.Problem, "Fix this on the target, then check again.")
	default:
		s.pass("agent", "The target's agent is ready", "")
	}
}
