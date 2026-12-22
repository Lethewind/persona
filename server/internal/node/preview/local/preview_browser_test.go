package local

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// chromiumAbort is what Chromium on Linux writes when it aborts at start: the reason, then a stack dump and the
// registers (#22415). Addresses and pids are made up.
const chromiumAbort = `[1234:1234:1204/101010.000000:FATAL:zygote_host_impl_linux.cc(128)] No usable sandbox! If you are running on Ubuntu 23.10+ or another Linux distro that has disabled unprivileged user namespaces with AppArmor, see https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md.
#0 0x5555deadbeef base::debug::CollectStackTrace()
#1 0x5555deadbef0 base::debug::StackTrace::StackTrace()
#2 0x5555deadbef1 logging::LogMessage::~LogMessage()
#3 0x5555deadbef2 content::ZygoteHostImpl::Init()
#4 0x5555deadbef3 content::ContentMainRunnerImpl::Initialize()
#5 0x5555deadbef4 content::RunContentProcess()
#6 0x5555deadbef5 ChromeMain
#7 0x7f00deadbef6 (/usr/lib/x86_64-linux-gnu/libc.so.6+0x29d8f)
Task trace:
#0 0x5555deadbef7 base::TaskAnnotator::RunTask()
Crash keys:
  "switch-1" = "--headless=new"
Received signal 6
#0 0x5555deadbef8 base::debug::CollectStackTrace()
#1 0x7f00deadbef9 (/usr/lib/x86_64-linux-gnu/libc.so.6+0x42519)
  r8: 0000000000000000  r9: 00007ffd00000000 r10: 0000000000000008 r11: 0000000000000246
 r12: 00007ffd00000010 r13: 0000000000000000 r14: 0000000000000000 r15: 0000000000000000
  di: 00000000000004d2  si: 00000000000004d2  bp: 00007ffd00000020  bx: 00007f0000000000
  dx: 0000000000000006  ax: 0000000000000000  cx: 00007f0000000030  sp: 00007ffd00000040
  ip: 00007f0000000050 efl: 0000000000000246 cgf: 002b000000000033 erf: 0000000000000000
 trp: 0000000000000000 msk: 0000000000000000 cr2: 0000000000000000
[end of stack trace]
`

// A browser that aborts at start: the error carries the reason it gave before the dump, not the registers.
func TestCrashReasonSkipsTheStackDump(t *testing.T) {
	got := crashReason(strings.TrimSpace(chromiumAbort))
	if !strings.Contains(got, "FATAL:zygote_host_impl_linux.cc") || !strings.Contains(got, "No usable sandbox") {
		t.Errorf("the reason is gone: %q", got)
	}
	for _, dump := range []string{"[end of stack trace]", "dx: 0000000000000006", "CollectStackTrace", "Received signal"} {
		if strings.Contains(got, dump) {
			t.Errorf("the dump is in the reason (%s): %q", dump, got)
		}
	}
	if len(got) > crashReasonMax+len("…") {
		t.Errorf("%d bytes, more than the cap", len(got))
	}

	// no dump: the last lines, as before
	if got := crashReason("one\ntwo\nthree\nfour\nfive"); got != "two\nthree\nfour\nfive" {
		t.Errorf("plain output: %q", got)
	}
	// all dump: still something to show
	if got := crashReason("Received signal 11\n#0 0x1 f()\n[end of stack trace]"); !strings.Contains(got, "[end of stack trace]") {
		t.Errorf("all dump: %q", got)
	}
	// a long line is cut on a character boundary
	long := strings.Repeat("é", crashReasonMax)
	if got := crashReason(long); len(got) > crashReasonMax+len("…") || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "éé") {
		t.Errorf("long line: %d bytes %q…", len(got), got[:10])
	}
}

// "No usable sandbox" before the stack dump still brings the start without the sandbox, and the error of a start
// that fails both ways says why.
func TestPreviewBrowserRetriesWithoutSandboxPastTheDump(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("previews are not available on Windows")
	}
	dir := t.TempDir()
	dump := filepath.Join(dir, "abort.txt")
	if err := os.WriteFile(dump, []byte(chromiumAbort), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	// the first start aborts as Chromium does without a sandbox; the one with --no-sandbox fails some other way
	bin := filepath.Join(dir, "fake-chromium")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\n" +
		"case \" $* \" in *' --no-sandbox '*) echo 'second start: no display' >&2; exit 1;; esac\n" +
		"cat '" + dump + "' >&2\nexit 134\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(previewBrowserEnv, bin)
	old := previewProfileDir
	previewProfileDir = func() (string, error) { return filepath.Join(dir, "profile"), nil }
	t.Cleanup(func() { previewProfileDir = old })

	_, err := startPreviewBrowser(context.Background())
	if err == nil {
		t.Fatal("a browser that never answers started")
	}
	data, _ := os.ReadFile(calls)
	starts := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(starts) != 2 || strings.Contains(" "+starts[0]+" ", " --no-sandbox ") || !strings.Contains(" "+starts[1]+" ", " --no-sandbox ") {
		t.Fatalf("starts: %q", starts)
	}
	if !strings.Contains(err.Error(), "second start: no display") {
		t.Errorf("the error is not the second start's: %v", err)
	}

	// the first start's error alone: the reason, not the registers
	_, _, err = connectBrowser(context.Background(), browserBin{"fake-chromium", bin}, []string{"--headless=new"})
	if err == nil || !strings.Contains(err.Error(), "No usable sandbox") || strings.Contains(err.Error(), "end of stack trace") {
		t.Errorf("first start: %v", err)
	}
	if !noUsableSandbox(err) {
		t.Errorf("noUsableSandbox(%v) = false", err)
	}
}

// Connection teardown must reclaim an active browser even if its last tab
// hasn't returned yet. The profile belongs to the user across connections.
func TestCloseWhileTabIsInFlight(t *testing.T) {
	cache, _ := cacheEnv(t, true)
	profile, err := previewProfileDir()
	if err != nil {
		t.Fatal(err)
	}
	cookie := filepath.Join(profile, "Cookies")
	if err := os.WriteFile(cookie, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	stopped := 0
	h := Host{b: &previewBrowser{exited: make(chan struct{}), stop: func() { stopped++ }}}
	if _, err := h.acquire(t.Context(), t.Logf); err != nil {
		t.Fatal(err)
	}
	h.Close()
	h.release(t.Logf)
	h.Close()
	if stopped != 1 || h.tabs != 0 || h.idle != nil {
		t.Fatalf("stops=%d tabs=%d idle=%v", stopped, h.tabs, h.idle)
	}
	if _, err := h.acquire(t.Context(), t.Logf); err != context.Canceled {
		t.Fatalf("late open: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(cache, "persona", "preview-browser", "Cookies"))
	if err != nil || string(data) != "saved" {
		t.Fatalf("profile changed: %q %v", data, err)
	}
}
