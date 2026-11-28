//go:build !linux

package testing

import "os/exec"

func setServerProcAttr(*exec.Cmd) {}
