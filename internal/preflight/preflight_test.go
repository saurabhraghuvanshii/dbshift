package preflight

import (
	"crypto/x509"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// server returns a healthy PostgreSQL 18 server with one replicable database.
func server(system string) *postgres.Inventory {
	size, archived := int64(1<<20), time.Now()
	glibc := postgres.Collation{Provider: "c", Locale: "en_US.UTF-8", Recorded: "2.41", Actual: "2.41"}
	return &postgres.Inventory{
		Discovery: postgres.Discovery{
			SystemIdentifier: system, Version: "18.7", VersionNumber: 180007, WALLevel: "logical", RoleReplication: true,
		},
		Platform: "x86_64-pc-linux-gnu",
		Settings: map[string]string{
			"archive_mode": "on", "block_size": "8192", "wal_block_size": "8192", "segment_size": "131072",
			"data_checksums": "on", "wal_log_hints": "off", "full_page_writes": "on", "wal_keep_size": "0",
			"max_connections": "100", "max_worker_processes": "8", "max_wal_senders": "10", "max_prepared_transactions": "0",
			"max_locks_per_transaction": "64", "max_replication_slots": "10", "max_logical_replication_workers": "4",
			"max_active_replication_origins": "10", "shared_preload_libraries": "",
		},
		Roles: []string{"app", "postgres"}, LoginRoles: []string{"app"}, SettableRoles: []string{"app"},
		CanCreateDatabases: true, CanCreateSubscription: true, LastArchived: &archived,
		AvailableExtensions: map[string][]string{"plpgsql": {"1.0"}, "hstore": {"1.7", "1.8"}},
		Collations:          map[string]postgres.Collation{glibc.Key(): glibc},
		Contents: []postgres.DatabaseInventory{{
			Name: "app", SizeBytes: &size, Encoding: "UTF8", Collation: glibc, CanCreate: true, Tables: 1, UserObjects: 1,
			LargestTable: "public.t", LargestBytes: 4096, Owners: []string{"app"},
			Extensions: []postgres.Extension{{Name: "plpgsql", Version: "1.0"}},
		}},
	}
}

func empty(system string) *postgres.Inventory {
	s := server(system)
	s.Contents = []postgres.DatabaseInventory{{Name: "postgres", Encoding: "UTF8", CanCreate: true}}
	return s
}

func plan(strategy Strategy) Plan {
	if strategy == Logical {
		return Plan{Strategy: Logical, Databases: []string{"app"}, CanCopySchema: true}
	}
	return Plan{Strategy: Physical, Agent: Agent{Configured: true, FreeBytes: 10 << 30}}
}

func ids(report Report, status Status) []string {
	var found []string
	for _, check := range report.Checks {
		if check.Status == status {
			found = append(found, check.ID)
		}
	}
	return found
}

func TestHealthyPlansAreCompatible(t *testing.T) {
	for _, strategy := range []Strategy{Physical, Logical} {
		report := Evaluate(plan(strategy), server("1"), empty("2"))
		if report.Verdict != Compatible {
			t.Errorf("%s blocked by %v", strategy, ids(report, Blocker))
		}
		if warnings := ids(report, Warning); !slices.Equal(warnings, []string{"disk_space"}) {
			t.Errorf("%s warnings: %v", strategy, warnings)
		}
		if c := report.Capacity; c.DataBytes == nil || *c.DataBytes != 1<<20 || c.Tables != 1 || c.LargestTable != "app: public.t" {
			t.Errorf("%s capacity: %+v", strategy, c)
		}
	}
}

func TestEachProblemIsFound(t *testing.T) {
	db := func(i *postgres.Inventory) *postgres.DatabaseInventory { return &i.Contents[0] }
	one := postgres.Listing{Count: 1, Examples: []string{"public.t"}}
	const p, l = Physical, Logical
	for _, test := range []struct {
		name     string
		strategy Strategy
		status   Status
		id       string
		change   func(source, target *postgres.Inventory)
	}{
		{"same server", p, Blocker, "distinct_servers", func(s, d *postgres.Inventory) { d.SystemIdentifier = s.SystemIdentifier }},
		{"source is a standby", l, Blocker, "source_primary", func(s, _ *postgres.Inventory) { s.InRecovery = true }},
		{"target is a standby", p, Blocker, "target_primary", func(_, d *postgres.Inventory) { d.InRecovery = true }},
		{"version too old", l, Blocker, "source_version", func(s, _ *postgres.Inventory) { s.VersionNumber = 140010 }},
		{"version too new", l, Blocker, "target_version", func(_, d *postgres.Inventory) { d.VersionNumber = 200000 }},
		{"physical across versions", p, Blocker, "version_match", func(s, _ *postgres.Inventory) { s.VersionNumber = 170001 }},
		{"downgrade", l, Blocker, "version_match", func(_, d *postgres.Inventory) { d.VersionNumber = 170001 }},
		{"older minor", p, Warning, "version_match", func(_, d *postgres.Inventory) { d.VersionNumber = 180001 }},
		{"database gone", l, Blocker, "database_exists:app", func(s, _ *postgres.Inventory) { db(s).Name = "other" }},
		{"database closed", p, Blocker, "database_readable:app", func(s, _ *postgres.Inventory) { db(s).Unreadable = "no" }},
		{"extension missing", p, Blocker, "extensions_available", func(s, _ *postgres.Inventory) {
			db(s).Extensions = []postgres.Extension{{Name: "postgis", Version: "3.5"}}
		}},
		{"extension version", l, Warning, "extensions_version", func(s, _ *postgres.Inventory) {
			db(s).Extensions = []postgres.Extension{{Name: "hstore", Version: "1.9"}}
		}},
		{"preload missing", p, Warning, "preload_libraries", func(s, _ *postgres.Inventory) {
			s.Settings["shared_preload_libraries"] = "pg_stat_statements, auto_explain"
		}},
		{"preload hidden", p, Warning, "preload_libraries", func(s, _ *postgres.Inventory) { delete(s.Settings, "shared_preload_libraries") }},
		{"collation differs", p, Blocker, "collation_version", func(_, d *postgres.Inventory) { changeLocale(d, "2.36") }},
		{"collation differs, logical", l, Warning, "collation_version", func(_, d *postgres.Inventory) { changeLocale(d, "2.36") }},
		{"index collation differs", p, Blocker, "collation_version", func(s, d *postgres.Inventory) {
			icu := postgres.Collation{Provider: "i", Locale: "de", Actual: "153.128"}
			db(s).IndexCollations = []postgres.Collation{icu}
			icu.Actual = "153.120"
			d.Collations[icu.Key()] = icu
		}},
		{"collation unknown", p, Warning, "collation_unknown", func(_, d *postgres.Inventory) { changeLocale(d, "") }},
		{"locale missing", l, Blocker, "collation_available", func(s, _ *postgres.Inventory) { db(s).Collation.Locale = "tr_TR.UTF-8" }},
		{"stale collation", l, Warning, "collation_stale", func(s, _ *postgres.Inventory) { db(s).Collation.Recorded = "2.31" }},
		{"SQL_ASCII", p, Warning, "encoding", func(s, _ *postgres.Inventory) { db(s).Encoding = "SQL_ASCII" }},
		{"tablespace, physical", p, Blocker, "tablespaces", func(s, _ *postgres.Inventory) { s.Tablespaces = []string{"fast"} }},
		{"tablespace, logical", l, Blocker, "tablespaces", func(s, _ *postgres.Inventory) { db(s).Tablespaces = []string{"fast"} }},
		{"prepared transactions", p, Warning, "prepared_transactions", func(s, _ *postgres.Inventory) { s.PreparedTransactions = 1 }},
		{"subscriptions", p, Warning, "subscriptions", func(s, _ *postgres.Inventory) { s.Subscriptions = one }},
		{"wal_level minimal", p, Blocker, "wal_level", func(s, _ *postgres.Inventory) { s.WALLevel = "minimal" }},
		{"wal_level replica", l, Blocker, "wal_level", func(s, _ *postgres.Inventory) { s.WALLevel = "replica" }},
		{"no replication right", p, Blocker, "replication_privilege", func(s, _ *postgres.Inventory) { s.RoleReplication = false }},
		{"senders used up", p, Blocker, "wal_senders", func(s, _ *postgres.Inventory) { s.UsedSenders = 9 }},
		{"slots used up", l, Blocker, "replication_slots", func(s, _ *postgres.Inventory) { s.UsedSlots = 9 }},
		{"slots unreadable", p, Blocker, "replication_slots", func(s, _ *postgres.Inventory) { delete(s.Settings, "max_replication_slots") }},
		{"too few workers", l, Blocker, "replication_workers", func(_, d *postgres.Inventory) { d.Settings["max_logical_replication_workers"] = "1" }},
		{"too few origins", l, Blocker, "replication_origins", func(_, d *postgres.Inventory) { d.Settings["max_active_replication_origins"] = "0" }},
		{"other processor", p, Blocker, "platform", func(_, d *postgres.Inventory) { d.Platform = "aarch64-unknown-linux-gnu" }},
		{"other C library", p, Blocker, "platform", func(_, d *postgres.Inventory) { d.Platform = "x86_64-pc-linux-musl" }},
		{"unknown platform", p, Blocker, "platform", func(s, d *postgres.Inventory) { s.Platform, d.Platform = "", "" }},
		{"other block size", p, Blocker, "storage_layout", func(_, d *postgres.Inventory) { d.Settings["block_size"] = "16384" }},
		{"low max_connections", p, Blocker, "standby_settings", func(_, d *postgres.Inventory) { d.Settings["max_connections"] = "50" }},
		{"target in use", p, Blocker, "target_empty", func(_, d *postgres.Inventory) { db(d).UserObjects = 1 }},
		{"target has a database", p, Blocker, "target_empty", func(_, d *postgres.Inventory) {
			d.Contents = append(d.Contents, postgres.DatabaseInventory{Name: "x"})
		}},
		{"unlogged, physical", p, Warning, "unlogged:app", func(s, _ *postgres.Inventory) { db(s).Unlogged = one }},
		{"no rewind", p, Warning, "rewind", func(s, _ *postgres.Inventory) { s.Settings["data_checksums"] = "off" }},
		{"rewind without WAL", p, Warning, "rewind", func(s, _ *postgres.Inventory) { s.Settings["archive_mode"] = "off" }},
		{"cannot subscribe", l, Blocker, "subscription_privilege", func(_, d *postgres.Inventory) { d.CanCreateSubscription = false }},
		{"cannot create database", l, Blocker, "target_database:app", func(_, d *postgres.Inventory) { d.CanCreateDatabases = false }},
		{"target database exists", l, Blocker, "target_database:app", func(_, d *postgres.Inventory) { db(d).Name = "app" }},
		{"target logs everything", l, Warning, "target_log", func(_, d *postgres.Inventory) { d.Settings["log_statement"] = "all" }},
		{"always trigger", l, Blocker, "always_triggers:app", func(s, _ *postgres.Inventory) { db(s).AlwaysTriggers = one }},
		{"forced row security", l, Blocker, "forced_rls:app", func(s, _ *postgres.Inventory) { db(s).ForcedRLS = one }},
		{"json without a key", l, Blocker, "replica_identity_type:app", func(s, _ *postgres.Inventory) { db(s).Uncomparable = one }},
		{"extension data", l, Warning, "extension_data:app", func(s, _ *postgres.Inventory) { db(s).ExtensionData = one }},
		{"own publications", l, Warning, "publications:app", func(s, _ *postgres.Inventory) { db(s).Publications = one }},
		{"database settings", l, Warning, "database_settings:app", func(s, _ *postgres.Inventory) { db(s).Settings = []string{"timezone"} }},
		{"not a member of an owner", l, Blocker, "roles_membership", func(_, d *postgres.Inventory) { d.SettableRoles = nil }},
		{"owner outside its schema", l, Blocker, "schema_owners:app", func(s, _ *postgres.Inventory) { db(s).Misplaced = one }},
		{"event trigger, no superuser", l, Blocker, "event_triggers_privilege:app", func(s, _ *postgres.Inventory) { db(s).EventTriggers = one }},
		{"extension for superusers", l, Blocker, "extensions_privilege", func(s, d *postgres.Inventory) {
			db(s).Extensions = []postgres.Extension{{Name: "hstore", Version: "1.8"}}
			d.SuperuserExtensions = []string{"hstore"}
		}},
		{"grantee missing", l, Blocker, "roles_owners", func(s, _ *postgres.Inventory) { db(s).Grantees = []string{"auditor"} }},
		{"no replica identity", l, Blocker, "replica_identity:app", func(s, _ *postgres.Inventory) { db(s).NoIdentity = one }},
		{"unlogged, logical", l, Blocker, "unlogged:app", func(s, _ *postgres.Inventory) { db(s).Unlogged = one }},
		{"unreadable table", l, Blocker, "readable:app", func(s, _ *postgres.Inventory) { db(s).NotReadable = one }},
		{"unowned table", l, Blocker, "publishable:app", func(s, _ *postgres.Inventory) { db(s).NotOwned = one }},
		{"large objects", l, Blocker, "large_objects:app", func(s, _ *postgres.Inventory) { db(s).LargeObjects = 1 }},
		{"cannot publish", l, Blocker, "publication_privilege:app", func(s, _ *postgres.Inventory) { db(s).CanCreate = false }},
		{"materialized view", l, Warning, "materialized_views:app", func(s, _ *postgres.Inventory) { db(s).MaterializedViews = one }},
		{"foreign table", l, Warning, "foreign_tables:app", func(s, _ *postgres.Inventory) { db(s).ForeignTables = one }},
		{"event trigger", l, Warning, "event_triggers:app", func(s, _ *postgres.Inventory) { db(s).EventTriggers = one }},
		{"sequences", l, Pass, "sequences:app", func(s, _ *postgres.Inventory) { db(s).Sequences = 1 }},
		{"owner missing", l, Blocker, "roles_owners", func(_, d *postgres.Inventory) { d.Roles = nil }},
		{"login missing", l, Warning, "roles_logins", func(s, _ *postgres.Inventory) { s.LoginRoles = []string{"reports"} }},
		{"no archiving", l, Warning, "backups", func(s, _ *postgres.Inventory) { s.Settings["archive_mode"] = "off" }},
		{"archiving fails", p, Warning, "backups", func(s, _ *postgres.Inventory) {
			later := s.LastArchived.Add(time.Minute)
			s.LastArchiveFailure = &later
		}},
		{"nothing archived", p, Warning, "backups", func(s, _ *postgres.Inventory) { s.LastArchived = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, target := server("1"), empty("2")
			test.change(source, target)
			report := Evaluate(plan(test.strategy), source, target)
			if !slices.Contains(ids(report, test.status), test.id) {
				t.Errorf("no %s %q; blockers %v, warnings %v", test.status, test.id, ids(report, Blocker), ids(report, Warning))
			}
			if want := len(ids(report, Blocker)) > 0; (report.Verdict == Blocked) != want || test.status == Blocker && !want {
				t.Errorf("verdict %s with blockers %v", report.Verdict, ids(report, Blocker))
			}
		})
	}
}

func changeLocale(i *postgres.Inventory, version string) {
	for key, collation := range i.Collations {
		collation.Actual = version
		i.Collations[key] = collation
	}
}

func TestHiddenSizeIsNotGuessed(t *testing.T) {
	source := server("1")
	source.Contents[0].SizeBytes = nil
	if c := Evaluate(plan(Physical), source, empty("2")).Capacity; c.DataBytes != nil {
		t.Errorf("reported %d bytes", *c.DataBytes)
	}
}

func TestByteOrderLocalesNeverConflict(t *testing.T) {
	source := server("1")
	source.Contents[0].Collation = postgres.Collation{Provider: "c", Locale: "C.UTF-8"}
	report := Evaluate(plan(Physical), source, empty("2"))
	for _, status := range []Status{Blocker, Warning} {
		for _, id := range ids(report, status) {
			if strings.HasPrefix(id, "collation") {
				t.Errorf("%s %s for C.UTF-8", status, id)
			}
		}
	}
}

func TestAgentAndDiskSpace(t *testing.T) {
	for name, test := range map[string]struct {
		agent  Agent
		status Status
		id     string
	}{
		"no agent":    {Agent{}, Warning, "agent"},
		"unreachable": {Agent{Configured: true, Problem: "x"}, Blocker, "agent"},
		"ready":       {Agent{Configured: true, FreeBytes: 10 << 30}, Pass, "agent"},
		"disk full":   {Agent{Configured: true, FreeBytes: 1 << 20}, Blocker, "disk_space"},
	} {
		report := Evaluate(Plan{Strategy: Physical, Agent: test.agent}, server("1"), empty("2"))
		if !slices.Contains(ids(report, test.status), test.id) {
			t.Errorf("%s: %+v", name, report.Checks)
		}
		if (report.Verdict == Blocked) != (test.status == Blocker) {
			t.Errorf("%s: %s", name, report.Verdict)
		}
	}
	// Logical plans never mention it.
	if report := Evaluate(plan(Logical), server("1"), empty("2")); slices.Contains(ids(report, Warning), "agent") {
		t.Error("a logical plan asks for an agent")
	}
}

func TestSuperusersMayCreateEverything(t *testing.T) {
	source, target := server("1"), empty("2")
	source.Contents[0].Misplaced.Count, source.Contents[0].EventTriggers.Count = 1, 1
	target.RoleSuperuser, target.SettableRoles = true, nil
	if report := Evaluate(plan(Logical), source, target); report.Verdict != Compatible {
		t.Errorf("blocked by %v", ids(report, Blocker))
	}
}

func TestLogicalPlansNeedPgDump(t *testing.T) {
	report := Evaluate(Plan{Strategy: Logical, Databases: []string{"app"}}, server("1"), empty("2"))
	if !slices.Equal(ids(report, Blocker), []string{"schema_tools"}) {
		t.Errorf("blockers %v", ids(report, Blocker))
	}
}

func TestGatewayNameIsLookedForInCertificates(t *testing.T) {
	with := plan(Physical)
	with.GatewayHost = "db.example.com"
	source, target := server("1"), empty("2")
	source.Certificate = &x509.Certificate{DNSNames: []string{"db.example.com"}}
	target.Certificate = &x509.Certificate{DNSNames: []string{"target.example.com"}}
	report := Evaluate(with, source, target)
	if !slices.Contains(ids(report, Pass), "source_gateway_name") || !slices.Contains(ids(report, Warning), "target_gateway_name") {
		t.Errorf("%+v", report.Checks)
	}
	target.Certificate = nil // reached without TLS
	if report = Evaluate(with, source, target); !slices.Contains(ids(report, Warning), "target_gateway_name") || report.Verdict != Compatible {
		t.Errorf("%+v", report.Checks)
	}
}
