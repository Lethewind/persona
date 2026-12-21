//go:build windows

package nodescreen

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// The helper runs in the signed-in user's session with no window of its own, as the node's other children do
// (node/desktop_exec_windows.go).
func streamHelperSysProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.HideWindow = true
}

// streamHelperInUse reports whether a failed swap means the target is held by a running image, which the hub should
// retry later, rather than a permanent fault. Renaming over a running image on Windows answers ERROR_ACCESS_DENIED.
func streamHelperInUse(err error) bool {
	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) {
		return false
	}
	return errors.Is(linkErr.Err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(linkErr.Err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(linkErr.Err, windows.ERROR_ACCESS_DENIED)
}
