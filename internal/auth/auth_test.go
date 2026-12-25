package auth

import "testing"

func TestPermissions(t *testing.T) {
	all := []Permission{ReadConnections, WriteConnections, ReadMigrations, WriteMigrations, ReadAudit, ManageAccess}
	want := map[Role][]bool{
		"":        {false, false, false, false, false, false},
		"unknown": {false, false, false, false, false, false},
		Viewer:    {true, false, true, false, false, false},
		Operator:  {true, true, true, true, false, false},
		Approver:  {true, false, true, false, true, false},
		Admin:     {true, true, true, true, true, true},
	}
	for role, expected := range want {
		for i, permission := range all {
			if got := (Principal{Role: role}).Can(permission); got != expected[i] {
				t.Errorf("%q can %s = %v", role, permission, got)
			}
		}
	}
}

func TestTokensCannotHoldPowerfulRoles(t *testing.T) {
	for role, want := range map[Role]bool{Viewer: true, Operator: true, Approver: false, Admin: false, "": false} {
		if role.ValidForToken() != want {
			t.Errorf("%q valid for token = %v", role, !want)
		}
	}
}
