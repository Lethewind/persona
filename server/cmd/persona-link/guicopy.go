package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/nodeupdate"
)

// guiCopy writes a copy of the Windows program at src to dst that runs without a console window: the same bytes with
// the PE optional header's Subsystem changed from console (3) to GUI (2). Task Scheduler gives a console program
// started in the user's session a console window of its own (a Windows Terminal one where that is the default
// terminal); a GUI one gets none. The service's supervisor runs from this copy, and starts persona-link and the node
// with CREATE_NO_WINDOW (winservice.go). A copy rather than a second build: whatever persona-link.exe is installed,
// from a release or from `go build`, the supervisor is the same program.
func guiCopy(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := setSubsystem(b, peSubsystemConsole, peSubsystemGUI); err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	if err := nodeupdate.ReplaceProgram(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

const (
	peSubsystemGUI     = 2
	peSubsystemConsole = 3
)

// setSubsystem changes a PE image's Subsystem field from want to to; it refuses anything that is not a PE image with
// Subsystem want. The field is at offset 68 of the optional header in both PE32 and PE32+.
func setSubsystem(b []byte, want, to uint16) error {
	got, err := peSubsystem(b)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("subsystem is %d, want %d", got, want)
	}
	binary.LittleEndian.PutUint16(b[peOffset(b)+4+20+68:], to)
	return nil
}

// peSubsystemFile reads a PE image's Subsystem field.
func peSubsystemFile(path string) (uint16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return peSubsystem(b)
}

// peSubsystem reads the Subsystem field at offset 68 of the optional header in both PE32 and PE32+.
func peSubsystem(b []byte) (uint16, error) {
	if len(b) < 0x40 || b[0] != 'M' || b[1] != 'Z' {
		return 0, errors.New("not a Windows program (no MZ header)")
	}
	pe := peOffset(b)
	const coff = 20
	opt := pe + 4 + coff
	if pe <= 0 || opt+70 > len(b) || string(b[pe:pe+4]) != "PE\x00\x00" {
		return 0, errors.New("not a Windows program (no PE header)")
	}
	if size := int(binary.LittleEndian.Uint16(b[pe+4+16:])); size < 70 {
		return 0, errors.New("not a Windows program (optional header too short)")
	}
	if magic := binary.LittleEndian.Uint16(b[opt:]); magic != 0x10b && magic != 0x20b {
		return 0, fmt.Errorf("not a Windows program (optional header magic %#x)", magic)
	}
	return binary.LittleEndian.Uint16(b[opt+68:]), nil
}

func peOffset(b []byte) int {
	return int(binary.LittleEndian.Uint32(b[0x3c:]))
}

// ensureGUIServiceExecutable repairs a service copy that was overwritten by a console-subsystem
// persona-link.exe. The normal install path creates the GUI copy; this also covers a damaged copy
// left by a manual replacement or an update path outside install. A valid GUI copy is left alone.
func ensureGUIServiceExecutable(servicePath, linkPath string) error {
	got, err := peSubsystemFile(servicePath)
	if err != nil {
		return err
	}
	if got == peSubsystemGUI {
		return nil
	}
	if got != peSubsystemConsole {
		return fmt.Errorf("%s: unsupported PE subsystem %d", servicePath, got)
	}
	if linkPath != "" && fileExists(linkPath) {
		if err := guiCopy(linkPath, servicePath); err == nil {
			return nil
		}
	}
	// The service executable itself is the same build as persona-link. Patching it in place also
	// works when the separate persona-link.exe is missing.
	return guiCopy(servicePath, servicePath)
}
