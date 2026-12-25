package workflow

import (
	"reflect"
	"testing"
)

func TestPathThroughStates(t *testing.T) {
	var got []State
	for s := Preflight; ; s = s.Next() {
		got = append(got, s)
		if s.Terminal() {
			break
		}
	}
	want := []State{Preflight, Bootstrap, Syncing, Ready, Fencing, FinalValidation, Promoting, Routing, Verifying, Completed}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("path = %v", got)
	}
	for _, s := range []State{Completed, Failed, Aborted, NeedsIntervention} {
		if s.Next() != s {
			t.Errorf("%s moves on to %s by itself", s, s.Next())
		}
	}
}

func TestRulesPerState(t *testing.T) {
	for _, test := range []struct {
		state    State
		canAbort bool
		giveUp   State
		before   Gate
		over     Gate
	}{
		{Preflight, true, Failed, NoGate, NoGate},
		{Bootstrap, true, NeedsIntervention, BootstrapGate, BootstrapGate},
		{Syncing, true, NeedsIntervention, NoGate, BootstrapGate},
		{Ready, true, NeedsIntervention, NoGate, BootstrapGate},
		{Fencing, false, NeedsIntervention, CutoverGate, CutoverGate},
		{FinalValidation, false, NeedsIntervention, NoGate, CutoverGate},
		{Promoting, false, NeedsIntervention, NoGate, CutoverGate},
		{Routing, false, NeedsIntervention, NoGate, CutoverGate},
		{Verifying, false, NeedsIntervention, NoGate, CutoverGate},
	} {
		s := test.state
		if s.CanAbort() != test.canAbort || s.GiveUp() != test.giveUp || s.GateBefore() != test.before || s.GateOver() != test.over {
			t.Errorf("%s: abort %v, give up %s, gate before %q, gate over %q", s, s.CanAbort(), s.GiveUp(), s.GateBefore(), s.GateOver())
		}
	}
	for _, s := range []State{Completed, Failed, Aborted, NeedsIntervention, "", "bogus"} {
		if s.CanAbort() {
			t.Errorf("%q can be aborted", s)
		}
	}
}

func TestHashCoversEveryField(t *testing.T) {
	server := Server{"a", "h", 1, "18", "7"}
	base := Subject{"run", DryRun, "physical", server, server, []string{"x"}}
	seen := map[string]bool{base.Hash(): true}
	changes := []func(*Subject){
		func(s *Subject) { s.RunID = "other" }, func(s *Subject) { s.Mode = Live }, func(s *Subject) { s.Strategy = "logical" },
		func(s *Subject) { s.Databases = []string{"x", "y"} }, func(s *Subject) { s.Source.SystemIdentifier = "8" },
		func(s *Subject) { s.Target.SystemIdentifier = "8" }, func(s *Subject) { s.Target.Host = "i" }, func(s *Subject) { s.Target.Port = 2 },
		func(s *Subject) { s.Target.Version = "19" }, func(s *Subject) { s.Target.Name = "b" },
	}
	for i, change := range changes {
		s := base
		change(&s)
		if seen[s.Hash()] {
			t.Errorf("change %d does not change the hash", i)
		}
		seen[s.Hash()] = true
	}
}
