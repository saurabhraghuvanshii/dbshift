// Package telemetry measures every registered server again and again, keeps a
// short history and decides what needs attention. It only reads from servers.
package telemetry

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/metadata"
	"github.com/saurabhraghuvanshii/dbshift/internal/postgres"
)

// How long something must last before it counts. Restarts are shorter.
const inactiveAfter = time.Minute

const (
	// waitingFiles allows for files that finish while others are archived.
	waitingFiles = 32
	// longestInterval is the oldest measurement a rate may be based on.
	longestInterval = 10 * time.Minute
)

// carry completes a measurement with what only two in a row can tell: rates,
// and since when a slot is unused if the server does not say.
func carry(now *metadata.Measured, before *metadata.Measured) {
	related := before != nil && before.Server.SystemIdentifier == now.Server.SystemIdentifier &&
		before.Server.Timeline == now.Server.Timeline && before.Server.InRecovery == now.Server.InRecovery
	seconds := 0.0
	if related {
		since := now.Server.At.Sub(before.Server.At)
		if since > 0 && since <= longestInterval {
			seconds = since.Seconds()
		}
	}
	rate := func(from, to *int64) *float64 {
		if seconds == 0 || from == nil || to == nil || *to < *from {
			return nil
		}
		perSecond := float64(*to-*from) / seconds
		return &perSecond
	}
	if related {
		now.WALPerSecond = rate(before.Server.PositionBytes, now.Server.PositionBytes)
	}
	now.ReplayedPerSecond = map[int32]float64{}
	for _, sender := range now.Server.Senders {
		if !related {
			break
		}
		i := slices.IndexFunc(before.Server.Senders, func(s postgres.WALSender) bool {
			return s.PID == sender.PID && s.Application == sender.Application && s.Slot == sender.Slot
		})
		if i < 0 {
			continue
		}
		if perSecond := rate(before.Server.Senders[i].ReplayedBytes, sender.ReplayedBytes); perSecond != nil {
			now.ReplayedPerSecond[sender.PID] = *perSecond
		}
	}
	for i := range now.Server.Slots {
		slot := &now.Server.Slots[i]
		if slot.Active {
			slot.InactiveSince = nil
			continue
		}
		if slot.InactiveSince != nil {
			continue
		}
		at := now.Server.At
		if related {
			j := slices.IndexFunc(before.Server.Slots, func(s postgres.ServerSlot) bool { return s.Name == slot.Name })
			if j >= 0 && before.Server.Slots[j].InactiveSince != nil {
				at = *before.Server.Slots[j].InactiveSince
			}
		}
		slot.InactiveSince = &at
	}
}

// size writes a number of bytes the way the console does.
func size(bytes int64) string {
	value, unit := float64(bytes), 0
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}

// evaluate returns what needs attention, at most one alert for each kind and
// subject. WAL that is kept and readers that are behind are separate problems
// with separate limits: either can grow while the other is fine.
func evaluate(m *metadata.Measured, limits metadata.Limits) []metadata.Alert {
	var found []metadata.Alert
	add := func(kind, subject, severity, message string, args ...any) {
		alert := metadata.Alert{Kind: kind, Subject: subject, Severity: severity, Message: fmt.Sprintf(message, args...)}
		same := slices.IndexFunc(found, func(a metadata.Alert) bool { return a.Kind == kind && a.Subject == subject })
		switch {
		case same < 0:
			found = append(found, alert)
		case found[same].Severity == metadata.Warning && severity == metadata.Critical:
			found[same] = alert
		}
	}
	server := m.Server

	kept, keeper := int64(0), ""
	for _, slot := range server.Slots {
		retained := int64(0)
		if slot.RetainedBytes != nil {
			retained = *slot.RetainedBytes
		}
		if retained > kept {
			kept, keeper = retained, slot.Name
		}
		if slot.WALStatus == "lost" {
			add("slot_lost", slot.Name, metadata.Critical,
				"Slot %s has lost WAL that its reader still needs. The reader cannot continue from here and has to start again.", slot.Name)
			continue
		}
		if slot.WALStatus == "unreserved" {
			add("slot_at_risk", slot.Name, metadata.Critical,
				"Slot %s is past max_slot_wal_keep_size and can lose its WAL at the next checkpoint.", slot.Name)
		} else if slot.SafeBytes != nil && server.SlotLimitBytes != nil && *slot.SafeBytes < *server.SlotLimitBytes/5 {
			add("slot_at_risk", slot.Name, metadata.Warning,
				"Slot %s can lose its WAL after %s more is written, because of max_slot_wal_keep_size.", slot.Name, size(max(*slot.SafeBytes, 0)))
		}
		if !slot.Active && !slot.Synced && slot.InactiveSince != nil && server.At.Sub(*slot.InactiveSince) >= inactiveAfter {
			add("slot_inactive", slot.Name, metadata.Warning,
				"Nobody reads slot %s, but the server keeps %s of WAL for it. DBShift never deletes such a slot by itself.", slot.Name, size(retained))
		}
	}

	// The directory also holds files that are only kept for reuse, but that is
	// disk space too.
	used, what := kept, "WAL kept for slot "+keeper
	if server.WALDirBytes != nil && *server.WALDirBytes > kept {
		used, what = *server.WALDirBytes, "WAL on this server's disk"
	}
	switch {
	case used >= limits.WALBytes:
		add("wal_size", "", metadata.Critical, "%s is %s, which is over the limit of %s.", what, size(used), size(limits.WALBytes))
	case used >= limits.WALBytes/2:
		add("wal_size", "", metadata.Warning, "%s is %s, more than half of the limit of %s.", what, size(used), size(limits.WALBytes))
	}

	for _, sender := range server.Senders {
		// A base backup reads no WAL, so it cannot be behind.
		if sender.State != "streaming" && sender.State != "catchup" || sender.ReplayBehind == nil || *sender.ReplayBehind < limits.LagBytes {
			continue
		}
		name := cmp.Or(sender.Slot, sender.Application, "without a name")
		add("replay_lag", name, metadata.Warning,
			"Reader %s has not applied %s of WAL yet. The limit is %s.", name, size(*sender.ReplayBehind), size(limits.LagBytes))
	}

	if archive := server.Archive; archive.Mode != "off" {
		waiting := int64(0)
		if archive.Waiting != nil {
			waiting = *archive.Waiting
		}
		switch {
		case archive.LastFailed != nil && (archive.LastArchived == nil || archive.LastFailed.After(*archive.LastArchived)):
			add("archive", "", metadata.Critical,
				"Archiving fails, and %d WAL files wait for it. The server keeps them until it works. PostgreSQL's log says why.", waiting)
		case !archive.Configured && waiting > 0:
			add("archive", "", metadata.Critical,
				"Archiving is on, but no command or library is set. %d WAL files wait, and the server keeps them all.", waiting)
		case waiting >= waitingFiles:
			add("archive", "", metadata.Warning, "%d WAL files wait to be archived. Archiving is slower than writing.", waiting)
		}
	}

	if free, total := m.DiskFreeBytes, m.DiskTotalBytes; free != nil && total != nil && *total > 0 {
		severity := ""
		if *free < *total/20 {
			severity = metadata.Critical
		} else if *free < *total/10 {
			severity = metadata.Warning
		}
		if severity != "" {
			add("disk", "", severity, "The disk with this server's data has %s of %s left.", size(*free), size(*total))
		}
	}
	return found
}
