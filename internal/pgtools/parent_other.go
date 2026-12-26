//go:build !linux

package pgtools

import "os/exec"

func dieWithParent(*exec.Cmd) {}
