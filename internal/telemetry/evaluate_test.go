package telemetry

import (
	"slices"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

const mib = 1 << 20

var (
	noon   = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	limits = metadata.Limits{WALBytes: 1000 * mib, LagBytes: 100 * mib}
)

func p[T any](v T) *T { return &v }

// healthy is a primary with one reader that has applied everything.
func healthy() *metadata.Measured {
	return &metadata.Measured{Server: &postgres.ServerState{
		At: noon, SystemIdentifier: "1", Timeline: 1, PositionBytes: p[int64](5000 * mib), FullView: true, WALDirBytes: p[int64](48 * mib),
		Archive: postgres.Archive{Mode: "on", Configured: true, LastArchived: p(noon), Waiting: p[int64](1)},
		Slots:   []postgres.ServerSlot{{Name: "a", Type: "physical", Active: true, WALStatus: "reserved", RetainedBytes: p[int64](0)}},
		Senders: []postgres.WALSender{{PID: 7, Slot: "a", State: "streaming", ReplayBehind: p[int64](0), ReplayedBytes: p[int64](5000 * mib)}},
	}}
}

func kinds(alerts []metadata.Alert) []string {
	found := []string{}
	for _, a := range alerts {
		found = append(found, a.Severity+" "+a.Kind+" "+a.Subject)
	}
	slices.Sort(found)
	return found
}

func TestEvaluate(t *testing.T) {
	inactive := func(m *metadata.Measured, since time.Duration, kept int64) {
		m.Server.Slots[0].Active, m.Server.Slots[0].InactiveSince = false, p(noon.Add(-since))
		m.Server.Slots[0].RetainedBytes = p(kept)
		m.Server.Senders = nil
	}
	for name, test := range map[string]struct {
		change func(*metadata.Measured)
		want   []string
	}{
		"healthy": {func(*metadata.Measured) {}, nil},
		// The two that must never be confused.
		"much kept, nothing behind": {func(m *metadata.Measured) { m.Server.Slots[0].RetainedBytes = p[int64](600 * mib) }, []string{"warning wal_size "}},
		"far behind, little kept":   {func(m *metadata.Measured) { m.Server.Senders[0].ReplayBehind = p[int64](200 * mib) }, []string{"warning replay_lag a"}},

		"unused slot":              {func(m *metadata.Measured) { inactive(m, 2*time.Minute, 0) }, []string{"warning slot_inactive a"}},
		"slot unused for a moment": {func(m *metadata.Measured) { inactive(m, 20*time.Second, 0) }, nil},
		"unused slot keeps a lot":  {func(m *metadata.Measured) { inactive(m, time.Hour, 1000*mib) }, []string{"critical wal_size ", "warning slot_inactive a"}},
		"slot of a failover copy": {func(m *metadata.Measured) {
			inactive(m, time.Hour, 0)
			m.Server.Slots[0].Synced = true
		}, nil},
		"lost slot": {func(m *metadata.Measured) {
			inactive(m, time.Hour, 0)
			m.Server.Slots[0].WALStatus, m.Server.Slots[0].RetainedBytes = "lost", nil
		}, []string{"critical slot_lost a"}},
		"slot past its limit": {func(m *metadata.Measured) { m.Server.Slots[0].WALStatus = "unreserved" }, []string{"critical slot_at_risk a"}},
		"slot near its limit": {func(m *metadata.Measured) {
			m.Server.SlotLimitBytes, m.Server.Slots[0].SafeBytes = p[int64](100*mib), p[int64](10*mib)
		}, []string{"warning slot_at_risk a"}},
		"slot far from its limit": {func(m *metadata.Measured) {
			m.Server.SlotLimitBytes, m.Server.Slots[0].SafeBytes = p[int64](100*mib), p[int64](90*mib)
		}, nil},
		"WAL directory over the limit": {func(m *metadata.Measured) { m.Server.WALDirBytes = p[int64](1000 * mib) }, []string{"critical wal_size "}},
		"role without pg_monitor": {func(m *metadata.Measured) {
			m.Server.WALDirBytes, m.Server.Archive.Waiting = nil, nil
			m.Server.Senders[0] = postgres.WALSender{PID: 7}
		}, nil},
		"base backup": {func(m *metadata.Measured) {
			m.Server.Senders[0].State, m.Server.Senders[0].ReplayBehind = "backup", p[int64](900*mib)
		}, nil},
		"two readers with one name": {func(m *metadata.Measured) {
			m.Server.Senders[0].ReplayBehind = p[int64](200 * mib)
			m.Server.Senders = append(m.Server.Senders, m.Server.Senders[0])
		}, []string{"warning replay_lag a"}},

		"archiving fails": {func(m *metadata.Measured) { m.Server.Archive.LastFailed = p(noon.Add(time.Second)) }, []string{"critical archive "}},
		"archiving never worked": {func(m *metadata.Measured) {
			m.Server.Archive.LastArchived, m.Server.Archive.LastFailed = nil, p(noon)
		}, []string{"critical archive "}},
		"archiving works again": {func(m *metadata.Measured) { m.Server.Archive.LastFailed = p(noon.Add(-time.Second)) }, nil},
		"archiving is slow":     {func(m *metadata.Measured) { m.Server.Archive.Waiting = p[int64](50) }, []string{"warning archive "}},
		"nothing to archive with": {func(m *metadata.Measured) {
			m.Server.Archive.Configured = false
		}, []string{"critical archive "}},
		"archiving is off": {func(m *metadata.Measured) {
			m.Server.Archive.Mode, m.Server.Archive.LastFailed = "off", p(noon.Add(time.Second))
		}, nil},

		"disk nearly full": {func(m *metadata.Measured) { m.DiskFreeBytes, m.DiskTotalBytes = p[int64](4), p[int64](100) }, []string{"critical disk "}},
		"disk filling":     {func(m *metadata.Measured) { m.DiskFreeBytes, m.DiskTotalBytes = p[int64](9), p[int64](100) }, []string{"warning disk "}},
		"disk not known":   {func(m *metadata.Measured) { m.DiskFreeBytes = p[int64](4) }, nil},
	} {
		m := healthy()
		test.change(m)
		if got := kinds(evaluate(m, limits)); !slices.Equal(got, test.want) {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
}

func TestCarry(t *testing.T) {
	before := healthy()
	before.Server.At = noon.Add(-10 * time.Second)
	before.Server.PositionBytes = p[int64](4000 * mib)
	before.Server.Senders[0].ReplayedBytes = p[int64](4500 * mib)

	now := healthy()
	carry(now, before)
	if now.WALPerSecond == nil || *now.WALPerSecond != 100*mib || now.ReplayedPerSecond[7] != 50*mib {
		t.Errorf("rates %v %v", now.WALPerSecond, now.ReplayedPerSecond)
	}
	for name, change := range map[string]func(*metadata.Measured){
		"another server":   func(m *metadata.Measured) { m.Server.SystemIdentifier = "2" },
		"another timeline": func(m *metadata.Measured) { m.Server.Timeline = 2 },
		"promoted":         func(m *metadata.Measured) { m.Server.InRecovery = true },
		"long ago":         func(m *metadata.Measured) { m.Server.At = noon.Add(-time.Hour) },
		"clock went back":  func(m *metadata.Measured) { m.Server.At = noon.Add(time.Second) },
	} {
		now, old := healthy(), *before
		server := *before.Server
		old.Server = &server
		change(&old)
		carry(now, &old)
		if now.WALPerSecond != nil || len(now.ReplayedPerSecond) != 0 {
			t.Errorf("%s: a rate was made up", name)
		}
	}

	// A server that does not say since when a slot is unused.
	unused := func(at time.Time) *metadata.Measured {
		m := healthy()
		m.Server.At, m.Server.Slots[0].Active = at, false
		return m
	}
	first, second := unused(noon), unused(noon.Add(time.Hour))
	carry(first, nil)
	carry(second, first)
	if got := second.Server.Slots[0].InactiveSince; got == nil || !got.Equal(noon) {
		t.Errorf("unused since %v", got)
	}
	used := healthy()
	carry(used, second)
	if used.Server.Slots[0].InactiveSince != nil {
		t.Error("a used slot counts as unused")
	}
}
