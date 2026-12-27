package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The gateway must keep working when the control plane and its database are
// gone, so it must not even link against them.
func TestGatewayDoesNotDependOnMetadata(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.HasSuffix(dep, "/internal/metadata") || strings.HasSuffix(dep, "/internal/routing") || strings.Contains(dep, "jackc/pgx") {
			t.Errorf("gateway depends on %s", dep)
		}
	}
}
