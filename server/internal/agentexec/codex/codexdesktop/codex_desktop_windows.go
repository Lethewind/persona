package codexdesktop

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The Codex App's bus on Windows (codex_desktop.go): the App's main process (ChatGPT.exe, package OpenAI.Codex) serves
// it on one named pipe for the whole user session, \\.\pipe\codex-ipc, not on a socket in its Codex home. The frames
// and the methods are the macOS ones.

// codexDesktopPipe is the App's bus default. A variable for tests: none of them may reach the user's App.
var codexDesktopPipe = `\\.\pipe\codex-ipc`

// CodexPipeName resolves the bus name at call time. The node bridge installs a
// closure over its own test-redirectable pipe variable so the engine dial path
// cannot keep using the default name after a test points the node seam at a fake bus.
var CodexPipeName = func() string { return codexDesktopPipe }

// Recent builds expose the native thread queue without the legacy follower pipe.
// A queue can accept a message, but cannot interrupt a turn on the follower bus.
func CodexDesktopAvailable(home string) bool {
	return CodexDesktopBusAvailable(home) || CodexDesktopQueueCLI(home) != ""
}

func CodexDesktopBusAvailable(home string) bool {
	return home != "" && CodexPipeUp(CodexPipeName()) && codexGlobalStateExists(home)
}

func runningCodexDesktopCLI(home string) string {
	user, err := os.UserHomeDir()
	if err != nil || !codexQueueDefaultHome(home, user) || !codexGlobalStateExists(home) {
		return ""
	}
	handler := assocString("codex", assocStrAppID)
	if handler == "" {
		return ""
	}
	for _, p := range ScanCodexProcesses() {
		if !p.desktop || p.endpoint != "" || (p.home != "" && !codexQueueDefaultHome(p.home, user)) {
			continue
		}
		if exe, err := ProcessExecPath(p.pid); err == nil {
			if cli := BundledCLI(handler, uint32(p.pid), exe); cli != "" {
				return cli
			}
		}
	}
	return ""
}

var CodexDesktopQueueCLI = func(home string) string {
	cli := runningCodexDesktopCLI(home)
	if cli != "" {
		if _, err := codexQueueHelp(context.Background(), cli, home); err == nil {
			return cli
		}
	}
	return ""
}

var codexPipeSeen PipeProbe
var CodexPipeUp = codexPipeSeen.Up

func dialCodexDesktopBus(ctx context.Context, _ string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, CodexPipeName())
}

// OpenCodexThread asks the App to open a thread (it comes to the front, showing it). A variable for tests.
var OpenCodexThread = openCodexLink

// openCodexLink opens codex://threads/<id> through the link the App's package registered — only when it did, so
// nothing else gets the link. ShellExecute opens no console window.
func openCodexLink(thread string) error {
	if !codexLinkRegistered() {
		return errors.New("codex:// is not registered")
	}
	return shellOpen("codex://threads/" + thread)
}

// codexLinkRegistered: codex:// is a URL protocol (HKEY_CLASSES_ROOT\codex has "URL Protocol") with a handler to
// start. The App's package registers it as a packaged app's protocol: no shell\open\command, but an AppUserModelID
// the shell activates.
func codexLinkRegistered() bool {
	k, err := registry.OpenKey(registry.CLASSES_ROOT, "codex", registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	_, _, err = k.GetStringValue("URL Protocol")
	k.Close()
	if err != nil {
		return false
	}
	return assocString("codex", assocStrAppID) != "" || assocString("codex", assocStrCommand) != ""
}

const (
	assocfIsProtocol = 0x1000 // ASSOCF_IS_PROTOCOL
	assocStrCommand  = 1      // ASSOCSTR_COMMAND
	assocStrAppID    = 21     // ASSOCSTR_APPID
)

var assocQueryString = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

// assocString is what the shell associates with the URL scheme (AssocQueryString), "" for nothing.
func assocString(scheme string, what uint32) string {
	s, err := windows.UTF16PtrFromString(scheme)
	if err != nil || assocQueryString.Find() != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	r, _, _ := assocQueryString.Call(assocfIsProtocol, uintptr(what), uintptr(unsafe.Pointer(s)), 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r != 0 || n == 0 || n > uint32(len(buf)) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// shellOpen opens a link as the shell would. ShellExecute wants COM set up on its thread (a packaged app's protocol is
// activated through it), so it runs on a thread of its own.
func shellOpen(link string) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil {
			defer windows.CoUninitialize()
		}
		verb, _ := windows.UTF16PtrFromString("open")
		file, err := windows.UTF16PtrFromString(link)
		if err != nil {
			errc <- err
			return
		}
		errc <- windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
	}()
	return <-errc
}

var getCodexPackageFamily = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")

// Windows can keep old copies of the CLI around after an update. Match the
// running GUI's package to the registered codex:// handler before using its CLI.
func codexPackageFamily(pid uint32) string {
	if getCodexPackageFamily.Find() != nil {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [256]uint16
	n := uint32(len(buf))
	r, _, _ := getCodexPackageFamily.Call(uintptr(h), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

func codexQueuePackageMatches(handler, family string) bool {
	name, app, ok := strings.Cut(handler, "!")
	return ok && app != "" && strings.HasPrefix(strings.ToLower(name), "openai.codex_") && strings.EqualFold(name, family)
}

// BundledCLI accepts only the GUI in this session that owns the registered protocol.
func BundledCLI(handler string, pid uint32, exe string) string {
	var session, sid uint32
	if handler == "" || !strings.EqualFold(filepath.Base(exe), "ChatGPT.exe") || windows.ProcessIdToSessionId(uint32(os.Getpid()), &session) != nil || windows.ProcessIdToSessionId(pid, &sid) != nil || sid != session || !codexQueuePackageMatches(handler, codexPackageFamily(pid)) {
		return ""
	}
	cli := filepath.Join(filepath.Dir(exe), "resources", "codex.exe")
	if st, err := os.Stat(cli); err == nil && st.Mode().IsRegular() {
		return cli
	}
	return ""
}

// Up reports whether the named pipe exists, from the pipe namespace's listing: opening it (os.Stat does, through
// CreateFile) would take one of the App's free instances for a moment, or connect to it. Kept a few seconds, as the
// session list asks once per App thread every second.
func (p *PipeProbe) Up(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.name == name && time.Since(p.at) < codexPipeTTL {
		return p.up
	}
	path, err := windows.UTF16PtrFromString(name)
	up := false
	if err == nil {
		var d windows.Win32finddata
		if h, err := windows.FindFirstFile(path, &d); err == nil {
			windows.FindClose(h)
			up = true
		}
	}
	p.name, p.at, p.up = name, time.Now(), up
	return up
}

const codexPipeTTL = 2 * time.Second

// PipeProbe caches the last pipe lookup for one session list refresh.
type PipeProbe struct {
	mu   sync.Mutex
	name string
	at   time.Time
	up   bool
}
