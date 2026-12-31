//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"syscall"
)

// prepareWindowsServiceEntry closes a console accidentally attached to a damaged
// service image and repairs the on-disk copy for the next Task Scheduler/Run launch.
// It never restarts the process here: the supervisor owns the run lock and its children.
func prepareWindowsServiceEntry(e *env) error {
	self, subsystem, isService := runningServiceExecutable(e)
	if !isService || subsystem != peSubsystemConsole {
		return nil
	}
	// Detach from the console before doing file replacement or starting child commands.
	_, _, _ = syscall.NewLazyDLL("kernel32.dll").NewProc("FreeConsole").Call()
	_ = self
	return ensureGUIServiceExecutable(e.serviceExePath(), e.binPath())
}

func runningServiceExecutable(e *env) (string, uint16, bool) {
	self, err := e.exe()
	if err != nil {
		return "", 0, false
	}
	if !strings.EqualFold(filepath.Base(self), serviceExe) &&
		!strings.EqualFold(filepath.Base(self), legacyServiceExe) {
		return self, 0, false
	}
	subsystem, err := peSubsystemFile(self)
	if err != nil {
		return self, 0, true
	}
	return self, subsystem, true
}
