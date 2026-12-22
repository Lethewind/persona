//go:build windows

package node

import (
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/charmbracelet/x/vt"
	"golang.org/x/sys/windows"
)

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

// liveConsole is a program in a real Windows pseudo console, with its screen kept by a terminal emulator.
type liveConsole struct {
	pc        windows.Handle
	process   windows.Handle
	pid       uint32
	in        *os.File
	out       *os.File
	mu        sync.Mutex
	emu       *vt.Emulator
	drained   chan struct{}
	closeOnce sync.Once
}

func openLiveArgv(t *testing.T, dir string, environ []string, argv ...string) *liveConsole {
	t.Helper()
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		t.Fatal(err)
	}
	const cols, rows = 120, 40
	c := &liveConsole{emu: vt.NewEmulator(cols, rows), drained: make(chan struct{})}
	if err := windows.CreatePseudoConsole(windows.Coord{X: cols, Y: rows}, inR, outW, 0, &c.pc); err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	c.in, c.out = os.NewFile(uintptr(inW), "conpty-in"), os.NewFile(uintptr(outR), "conpty-out")
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&c.pc)), unsafe.Sizeof(c.pc)); err != nil {
		t.Fatal(err)
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = windows.STARTF_USESTDHANDLES // the console's handles, never the test's own redirected ones
	line, _ := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	cwd, _ := windows.UTF16PtrFromString(dir)
	env := envBlock(environ)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], cwd, &si.StartupInfo, &pi); err != nil {
		c.close()
		t.Fatal(err)
	}
	windows.CloseHandle(pi.Thread)
	c.process, c.pid = pi.Process, pi.ProcessId
	go func() { // terminal replies (cursor reports) go back to the program, as a terminal's do
		_, _ = io.Copy(c.in, c.emu)
	}()
	go func() {
		defer close(c.drained)
		buf := make([]byte, 32<<10)
		for {
			k, err := c.out.Read(buf)
			if k > 0 {
				c.mu.Lock()
				_, _ = c.emu.Write(buf[:k])
				c.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(c.close)
	return c
}

func (c *liveConsole) screen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.emu.String()
}

func (c *liveConsole) keys(t *testing.T, keys ...string) {
	t.Helper()
	var seq strings.Builder
	for _, k := range keys {
		s, ok := liveKeys[k]
		if !ok {
			t.Fatalf("no sequence for key %q", k)
		}
		seq.WriteString(s)
	}
	if _, err := c.in.WriteString(seq.String()); err != nil {
		t.Fatal(err)
	}
}

// wait waits up to d for the program to end, and says its exit code.
func (c *liveConsole) wait(d time.Duration) (uint32, bool) {
	ev, err := windows.WaitForSingleObject(c.process, uint32(d.Milliseconds()))
	if err != nil || ev != windows.WAIT_OBJECT_0 {
		return 0, false
	}
	var code uint32
	_ = windows.GetExitCodeProcess(c.process, &code)
	return code, true
}

func (c *liveConsole) alive() bool {
	_, ended := c.wait(0)
	return !ended
}

// close closes the console, which ends the programs attached to it, then makes sure the one it started has ended.
func (c *liveConsole) close() {
	c.closeOnce.Do(func() {
		if c.pc != 0 {
			windows.ClosePseudoConsole(c.pc)
		}
		if c.process != 0 {
			if _, ended := c.wait(10 * time.Second); !ended {
				_ = windows.TerminateProcess(c.process, 1)
				_, _ = c.wait(5 * time.Second)
			}
			windows.CloseHandle(c.process)
		}
		if c.in != nil {
			c.in.Close()
		}
		if c.out != nil {
			c.out.Close()
			<-c.drained
		}
		_ = c.emu.Close()
	})
}

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

func envBlock(env []string) []uint16 {
	slices.SortFunc(env, func(a, b string) int { return strings.Compare(strings.ToUpper(a), strings.ToUpper(b)) })
	var block []uint16
	for _, kv := range env {
		block = append(block, utf16.Encode([]rune(kv))...)
		block = append(block, 0)
	}
	return append(block, 0)
}

var liveKeys = map[string]string{"enter": "\r", "escape": "\x1b", "esc": "\x1b", "up": "\x1b[A", "down": "\x1b[B"}
