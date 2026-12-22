package node

import (
	"context"
	"net"
	"runtime"
	"unsafe"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	cdx "github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
)

// The Codex App's bus on Windows (codex_desktop.go): the App's main process (ChatGPT.exe, package OpenAI.Codex) serves
// it on one named pipe for the whole user session, \\.\pipe\codex-ipc, not on a socket in its Codex home. The frames
// and the methods are the macOS ones.

// codexDesktopPipe is the App's bus. A variable for tests: none of them may reach the user's App.
var codexDesktopPipe = `\\.\pipe\codex-ipc`

// Bridge the node-owned, test-redirectable pipe vars into the engine seams at call time.
func init() {
	cdx.CodexPipeName = func() string { return codexDesktopPipe }
	cdx.CodexPipeUp = func(name string) bool { return codexPipeUp(name) }
}

func codexDesktopAvailable(home string) bool    { return cdx.CodexDesktopAvailable(home) }
func codexDesktopBusAvailable(home string) bool { return cdx.CodexDesktopBusAvailable(home) }

// Capture the engine defaults before the node installs its redirectable test seams.
var codexDesktopQueueCLI = cdx.CodexDesktopQueueCLI
var openCodexThread = cdx.OpenCodexThread

var codexPipeSeen codexdesktop.PipeProbe
var codexPipeUp = codexPipeSeen.Up

func dialCodexDesktopBus(ctx context.Context, _ string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, codexDesktopPipe)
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
