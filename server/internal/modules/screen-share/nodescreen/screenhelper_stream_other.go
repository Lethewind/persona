//go:build !windows

package nodescreen

import "os/exec"

func streamHelperSysProcAttr(*exec.Cmd) {}

// streamHelperInUse is always false off Windows: nothing there holds a helper image open the way Windows does.
func streamHelperInUse(error) bool { return false }
