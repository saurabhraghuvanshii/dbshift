//go:build integration

package integration

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
	"github.com/saurabhraghuvanshii/dbshift/internal/preflight"
	"github.com/saurabhraghuvanshii/dbshift/internal/secret"
)

// superuser returns the address of a lab server for its superuser.
func superuser(t *testing.T, addressVar string) string {
	t.Helper()
	u := url.URL{
		Scheme: "postgres", User: url.UserPassword("postgres", os.Getenv("DBSHIFT_LAB_POSTGRES_PASSWORD")),
		Host: os.Getenv(addressVar), Path: "/postgres",
		RawQuery: url.Values{"sslmode": {"verify-full"}, "sslrootcert": {filepath.Join(os.Getenv("DBSHIFT_LAB_TLS_DIR"), "ca.crt")}}.Encode(),
	}
	return u.String()
}

// loadFixtures creates the example databases on a lab server.
func loadFixtures(t *testing.T, addressVar string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "psql", "--no-psqlrc", "--quiet", "-v", "ON_ERROR_STOP=1", "-f", "../fixtures/source.sql", superuser(t, addressVar))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("load fixtures: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		conn := connect(t, superuser(t, addressVar))
		exec1Background(t, conn, "DROP DATABASE IF EXISTS fixture_ready")
		exec1Background(t, conn, "DROP DATABASE IF EXISTS fixture_incompatible")
	})
}

type planned struct {
	*client
	path string
}

// plan registers both servers and creates a plan between them.
func (c *client) plan(sourceVar, targetVar, strategy string, databases ...string) planned {
	c.t.Helper()
	register := func(purpose, addressVar string) string {
		body := connection(c.t, purpose, addressVar, map[string]any{"purpose": purpose})
		return c.expect(201, "", "POST", "/v1/connections", body)["id"].(string)
	}
	created := c.expect(201, "", "POST", "/v1/migrations", map[string]any{
		"name": "plan", "strategy": strategy, "databases": databases,
		"source_id": register("source", sourceVar), "target_id": register("target", targetVar),
	})
	if created["report"] != nil {
		c.t.Error("a new plan already has a report")
	}
	return planned{c, "/v1/migrations/" + created["id"].(string)}
}

// check runs the scan and returns the verdict and the IDs of each status.
func (p planned) check() (string, map[string][]string) {
	p.t.Helper()
	report := p.expect(200, "", "POST", p.path+"/preflight", nil)["report"].(map[string]any)
	found := map[string][]string{}
	for _, item := range report["checks"].([]any) {
		check := item.(map[string]any)
		status := check["status"].(string)
		found[status] = append(found[status], check["id"].(string))
	}
	return report["verdict"].(string), found
}

func TestPreflightAcceptsCompatiblePlans(t *testing.T) {
	loadFixtures(t, "DBSHIFT_TEST_SOURCE")
	for strategy, databases := range map[string][]string{"physical": nil, "logical": {"fixture_ready"}} {
		s := newStack(t)
		verdict, found := s.admin().plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", strategy, databases...).check()
		if verdict != "compatible" {
			t.Errorf("%s: blocked by %v", strategy, found["blocker"])
		}
	}
}

func TestPreflightBlocksIncompatibleFixture(t *testing.T) {
	loadFixtures(t, "DBSHIFT_TEST_SOURCE")
	s := newStack(t)
	plan := s.admin().plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "logical", "fixture_incompatible", "fixture_ready", "gone")
	verdict, found := plan.check()
	if verdict != "blocked" {
		t.Error("not blocked")
	}
	want := map[string][]string{
		"blocker": {
			"always_triggers:fixture_incompatible", "database_exists:gone", "event_triggers_privilege:fixture_incompatible",
			"extensions_privilege", "forced_rls:fixture_incompatible", "large_objects:fixture_incompatible",
			"publishable:fixture_incompatible", "readable:fixture_incompatible", "replica_identity:fixture_incompatible",
			"replica_identity_type:fixture_incompatible", "replication_workers", "roles_membership", "roles_owners",
			"schema_owners:fixture_incompatible", "unlogged:fixture_incompatible",
		},
		"warning": {
			"event_triggers:fixture_incompatible", "foreign_tables:fixture_incompatible",
			"materialized_views:fixture_incompatible", "database_settings:fixture_incompatible",
			"publications:fixture_incompatible",
		},
	}
	slices.Sort(found["blocker"])
	if !slices.Equal(found["blocker"], want["blocker"]) {
		t.Errorf("blockers:\n got %v\nwant %v", found["blocker"], want["blocker"])
	}
	for _, id := range want["warning"] {
		if !slices.Contains(found["warning"], id) {
			t.Errorf("no warning %s", id)
		}
	}

	report := plan.expect(200, "", "GET", plan.path, nil)["report"].(map[string]any)
	for _, item := range report["checks"].([]any) {
		check := item.(map[string]any)
		if check["id"] != "replica_identity:fixture_incompatible" {
			continue
		}
		var tables []string
		for _, table := range check["evidence"].([]any) {
			tables = append(tables, table.(string))
		}
		// identity_full must not be listed: it can be replicated.
		if want := []string{"public.deferrable_key", "public.identity_nothing", "public.no_key"}; !slices.Equal(tables, want) {
			t.Errorf("tables without identity: %v", tables)
		}
	}
	if n := s.count("SELECT count(*) FROM dbshift.audit_log WHERE action = 'migration.preflight' AND detail->>'verdict' = 'blocked'"); n != 1 {
		t.Errorf("%d blocked scans audited, want 1", n)
	}
}

func TestPreflightAcrossVersions(t *testing.T) {
	policy, err := destination.Parse(os.Getenv("DBSHIFT_ALLOWED_DESTINATIONS"))
	if err != nil {
		t.Fatal(err)
	}
	servers := []string{"DBSHIFT_TEST_PG15", "DBSHIFT_TEST_PG16", "DBSHIFT_TEST_PG17", "DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_PG19"}
	inventories := map[string]*postgres.Inventory{}
	for _, name := range servers {
		loadFixtures(t, name)
		body := connection(t, "x", name, nil)
		inventory, err := postgres.TakeInventory(t.Context(), policy, postgres.Params{
			Host: body["host"].(string), Port: body["port"].(int), Database: "postgres", Username: "dbshift",
			Password: secret.Value(body["password"].(string)), TLSMode: "verify-full", CACert: body["ca_cert"].(string),
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		bad := inventory.Database("fixture_incompatible")
		if bad == nil || bad.Unreadable != "" || bad.NoIdentity.Count != 3 || bad.LargeObjects != 1 || bad.Unlogged.Count != 1 {
			t.Errorf("%s: fixture read as %+v", name, bad)
		}
		inventories[name] = inventory
	}
	// Every pair: physical needs the same major version, logical the same or newer.
	for i, from := range servers {
		for j, to := range servers {
			for strategy, allowed := range map[preflight.Strategy]bool{preflight.Physical: i == j, preflight.Logical: i <= j} {
				report := preflight.Evaluate(preflight.Plan{Strategy: strategy, Databases: []string{"fixture_ready"}}, inventories[from], inventories[to])
				blocked := slices.ContainsFunc(report.Checks, func(c preflight.Check) bool {
					return c.ID == "version_match" && c.Status == preflight.Blocker
				})
				if blocked == allowed {
					t.Errorf("%s from %s to %s: version blocked = %v", strategy, from, to, blocked)
				}
			}
		}
	}
}

func TestPreflightRefusesTargetWithData(t *testing.T) {
	conn := connect(t, superuser(t, "DBSHIFT_TEST_TARGET"))
	exec1(t, conn, "CREATE TABLE precious (id int)")
	t.Cleanup(func() { exec1Background(t, connect(t, superuser(t, "DBSHIFT_TEST_TARGET")), "DROP TABLE precious") })
	verdict, found := newStack(t).admin().plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical").check()
	if verdict != "blocked" || !slices.Equal(found["blocker"], []string{"target_empty"}) {
		t.Errorf("%s, blockers %v", verdict, found["blocker"])
	}
}

func TestReportGoesStaleWhenAConnectionChanges(t *testing.T) {
	s := newStack(t)
	plan := s.admin().plan("DBSHIFT_TEST_SOURCE", "DBSHIFT_TEST_TARGET", "physical")
	plan.check()
	saved := plan.expect(200, "", "GET", plan.path, nil)
	if saved["report_stale"] != false {
		t.Error("new report is stale")
	}
	source := "/v1/connections/" + saved["source_id"].(string)
	plan.expect(409, "in_use", "DELETE", source, map[string]any{"reason": "x"})
	plan.expect(200, "", "PUT", source, connection(t, "source", "DBSHIFT_TEST_SOURCE", nil))
	if plan.expect(200, "", "GET", plan.path, nil)["report_stale"] != true {
		t.Error("report is not stale after its source changed")
	}
	plan.expect(200, "", "PUT", source, connection(t, "source", "DBSHIFT_TEST_SOURCE", map[string]any{"purpose": "target"}))
	plan.expect(409, "wrong_purpose", "POST", plan.path+"/preflight", nil)

	plan.expect(204, "", "DELETE", plan.path, map[string]any{"reason": "done"})
	plan.expect(404, "not_found", "GET", plan.path, nil)
	plan.expect(204, "", "DELETE", source, map[string]any{"reason": "done"})
}

func TestInvalidPlansAreRefused(t *testing.T) {
	s := newStack(t)
	admin := s.admin()
	source := admin.expect(201, "", "POST", "/v1/connections", connection(t, "a", "DBSHIFT_TEST_SOURCE", nil))["id"].(string)
	target := admin.expect(201, "", "POST", "/v1/connections", connection(t, "b", "DBSHIFT_TEST_TARGET", map[string]any{"purpose": "target"}))["id"].(string)
	for name, test := range map[string]struct {
		status  int
		code    string
		changes map[string]any
	}{
		"same connection":            {400, "invalid", map[string]any{"target_id": source}},
		"reversed":                   {409, "wrong_purpose", map[string]any{"source_id": target, "target_id": source}},
		"unknown connection":         {400, "invalid", map[string]any{"source_id": strings.Repeat("0", 8) + "-0000-4000-8000-000000000000"}},
		"unknown strategy":           {400, "invalid", map[string]any{"strategy": "teleport"}},
		"logical without databases":  {400, "invalid", map[string]any{"strategy": "logical"}},
		"physical picking databases": {400, "invalid", map[string]any{"databases": []string{"postgres"}}},
	} {
		t.Run(name, func(*testing.T) {
			body := map[string]any{"name": name, "strategy": "physical", "source_id": source, "target_id": target}
			for key, value := range test.changes {
				body[key] = value
			}
			admin.expect(test.status, test.code, "POST", "/v1/migrations", body)
		})
	}
	if n := s.count("SELECT count(*) FROM dbshift.migrations"); n != 0 {
		t.Errorf("%d plans stored", n)
	}
}
