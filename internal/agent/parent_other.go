//go:build !linux

package agent

import "os/exec"

func dieWithParent(*exec.Cmd) {}
