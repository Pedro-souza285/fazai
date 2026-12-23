//go:build !windows

package hexapi

import "os/exec"

func hideStartWindow(*exec.Cmd) {}
