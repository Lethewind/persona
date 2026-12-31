package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakePE is the smallest image setSubsystem reads: an MZ header pointing at a PE header with a PE32+ optional header
// whose Subsystem is subsystem.
func fakePE(subsystem uint16) []byte {
	const pe = 0x80
	b := make([]byte, pe+4+20+240)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[0x3c:], pe)
	copy(b[pe:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[pe+4+16:], 240) // SizeOfOptionalHeader
	opt := pe + 4 + 20
	binary.LittleEndian.PutUint16(b[opt:], 0x20b)
	binary.LittleEndian.PutUint16(b[opt+68:], subsystem)
	return b
}

func subsystemOf(t *testing.T, b []byte) uint16 {
	t.Helper()
	opt := int(binary.LittleEndian.Uint32(b[0x3c:])) + 4 + 20
	return binary.LittleEndian.Uint16(b[opt+68:])
}

func TestSetSubsystem(t *testing.T) {
	b := fakePE(peSubsystemConsole)
	if err := setSubsystem(b, peSubsystemConsole, peSubsystemGUI); err != nil {
		t.Fatal(err)
	}
	if got := subsystemOf(t, b); got != peSubsystemGUI {
		t.Fatalf("subsystem %d", got)
	}
	// Already GUI, a script, a cut-off file: refused, nothing changed.
	if err := setSubsystem(b, peSubsystemConsole, peSubsystemGUI); err == nil || !strings.Contains(err.Error(), "subsystem is 2") {
		t.Fatalf("GUI image: %v", err)
	}
	for name, bad := range map[string][]byte{
		"script":    []byte("#!/bin/sh\nexec persona-link \"$@\"\n" + strings.Repeat(" ", 100)),
		"truncated": fakePE(peSubsystemConsole)[:0x90],
		"no PE":     append([]byte("MZ"), make([]byte, 0x200)...),
	} {
		before := string(bad)
		if err := setSubsystem(bad, peSubsystemConsole, peSubsystemGUI); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if string(bad) != before {
			t.Errorf("%s: changed", name)
		}
	}
}

func TestCrossCompiledWindowsLinkAndServiceSubsystems(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles the real Windows connector")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not available")
	}

	dir := t.TempDir()
	link := filepath.Join(dir, "persona-link.exe")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", link, ".")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cross-build persona-link: %v\n%s", err, out)
	}

	if got := peSubsystemOf(t, link); got != peSubsystemConsole {
		t.Fatalf("persona-link.exe subsystem = %d, want %d (CUI)", got, peSubsystemConsole)
	}

	service := filepath.Join(dir, serviceExe)
	if err := guiCopy(link, service); err != nil {
		t.Fatalf("guiCopy: %v", err)
	}
	if got := peSubsystemOf(t, service); got != peSubsystemGUI {
		t.Fatalf("persona-link-service.exe subsystem = %d, want %d (GUI)", got, peSubsystemGUI)
	}
	if got := peSubsystemOf(t, link); got != peSubsystemConsole {
		t.Fatalf("persona-link.exe changed to subsystem %d", got)
	}
}

func TestEnsureGUIServiceExecutableRepairsConsoleCopy(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "persona-link.exe")
	service := filepath.Join(dir, serviceExe)
	image := append(fakePE(peSubsystemConsole), []byte("same build bytes")...)
	if err := os.WriteFile(link, image, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(service, image, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ensureGUIServiceExecutable(service, link); err != nil {
		t.Fatal(err)
	}
	serviceBytes, err := os.ReadFile(service)
	if err != nil {
		t.Fatal(err)
	}
	if got := subsystemOf(t, serviceBytes); got != peSubsystemGUI {
		t.Fatalf("repaired service subsystem = %d, want %d", got, peSubsystemGUI)
	}
	linkBytes, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	if got := subsystemOf(t, linkBytes); got != peSubsystemConsole {
		t.Fatalf("link changed to subsystem %d", got)
	}

	// A valid GUI copy is untouched, and a missing link is not required when the service copy is already GUI.
	guiImage := append(fakePE(peSubsystemGUI), []byte("same build bytes")...)
	if err := os.WriteFile(service, guiImage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureGUIServiceExecutable(service, filepath.Join(dir, "missing.exe")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(service); err != nil || !bytes.Equal(got, guiImage) {
		t.Fatalf("valid GUI service changed: err=%v", err)
	}
}

func peSubsystemOf(t *testing.T, path string) uint16 {
	t.Helper()
	file, err := pe.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	optional, ok := file.OptionalHeader.(*pe.OptionalHeader64)
	if !ok {
		t.Fatalf("%s is not PE32+", path)
	}
	return optional.Subsystem
}

func TestGUICopy(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "persona-link.exe"), filepath.Join(dir, serviceExe)
	if err := os.WriteFile(src, fakePE(peSubsystemConsole), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := guiCopy(src, dst); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	if subsystemOf(t, b) != peSubsystemGUI {
		t.Fatal("copy is not GUI")
	}
	if a, _ := os.ReadFile(src); subsystemOf(t, a) != peSubsystemConsole {
		t.Fatal("the original changed")
	}
	if err := guiCopy(filepath.Join(dir, "missing.exe"), dst); err == nil {
		t.Fatal("copied a missing file")
	}
}

// The real thing: this test binary is a Go console program like persona-link.exe.
func TestGUICopyOfAGoProgram(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("needs a Windows build")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "gui.exe")
	if err := guiCopy(self, dst); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dst)
	if subsystemOf(t, b) != peSubsystemGUI {
		t.Fatal("not GUI")
	}
}

func TestInstallProgramCopies(t *testing.T) {
	for _, tc := range []struct {
		name      string
		install   func(string, string) error
		subsystem uint16
	}{
		{"copyExecutable", copyExecutable, peSubsystemConsole},
		{"guiCopy", guiCopy, peSubsystemGUI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "new.exe"), filepath.Join(dir, "installed.exe")
			for _, build := range []string{"first", "upgrade"} {
				if err := os.WriteFile(src, append(fakePE(peSubsystemConsole), build...), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := tc.install(src, dst); err != nil {
					t.Fatalf("%s: %v", build, err)
				}
				want := append(fakePE(tc.subsystem), build...)
				if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("%s: wrong installed image, err=%v", build, err)
				}
			}

			// A directory must stay in place and the failed copy must leave no staging file.
			blocked := filepath.Join(dir, "blocked.exe")
			if err := os.Mkdir(blocked, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := tc.install(src, blocked); err == nil {
				t.Fatal("replaced a directory")
			}
			if _, err := os.Stat(blocked + ".tmp"); !os.IsNotExist(err) {
				t.Fatalf("staging file after failed install: %v", err)
			}
		})
	}
}
