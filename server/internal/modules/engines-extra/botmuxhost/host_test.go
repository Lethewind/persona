package botmuxhost

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// One observe answers the refreshes of a moment; botmux not running is no sessions, not a failure.
func TestBotmuxObserveIsReusedAndOfflineIsEmpty(t *testing.T) {
	f := newFakeBotmux(t)
	h := &Host{run: f.run}
	for range 3 {
		if _, err := h.Agents(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if f.observes != 1 {
		t.Fatalf("observed %d times", f.observes)
	}
	h.at = time.Now().Add(-reuse)
	if _, err := h.Agents(context.Background()); err != nil || f.observes != 2 {
		t.Fatalf("after %s: observed %d times, %v", reuse, f.observes, err)
	}
	f.offline = true
	_, err := (&Host{run: f.run}).Agents(context.Background())
	if !errors.Is(err, host.ErrNotRunning) {
		t.Fatalf("offline: %v", err)
	}
}

// A botmux from before `observe` prints its usage and exits 0: that is botmux not running here, saying to upgrade, not
// a parse error (#3023). Valid JSON of another schema is still an error.
func TestBotmuxTooOldIsNotRunning(t *testing.T) {
	usage := []byte("\nbotmux v3.13.0 — IM ↔ AI 编程 CLI 桥接\n\n命令:\n  setup  交互式配置\n")
	h := &Host{run: func(context.Context, ...string) ([]byte, error) { return usage, nil }}
	_, err := h.Agents(context.Background())
	if !errors.Is(err, host.ErrNotRunning) || !strings.Contains(err.Error(), "botmux upgrade") {
		t.Fatalf("old botmux: %v", err)
	}
	h = &Host{run: func(context.Context, ...string) ([]byte, error) { return []byte(`{"schemaVersion":2}`), nil }}
	_, err = h.Agents(context.Background())
	if err == nil || errors.Is(err, host.ErrNotRunning) || !strings.Contains(err.Error(), "schema 2") {
		t.Fatalf("other schema: %v", err)
	}
}

// A botmux without `observe` is not run again every 5 seconds: its answer holds until the CLI file changes (an
// upgrade) or tooOldReuse passes (#5337). Without a file to check, it is asked again as before.
func TestBotmuxTooOldIsReused(t *testing.T) {
	usage := []byte("\nbotmux v3.13.0 — IM ↔ AI 编程 CLI 桥接\n\n命令:\n  setup  交互式配置\n")
	bin := filepath.Join(t.TempDir(), "botmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := 0
	out := usage
	h := &Host{bin: bin, run: func(context.Context, ...string) ([]byte, error) { runs++; return out, nil }}
	look := func(want int, why string) {
		t.Helper()
		_, err := h.Agents(context.Background())
		if runs != want {
			t.Fatalf("%s: %d runs, want %d", why, runs, want)
		}
		if !errors.Is(err, host.ErrNotRunning) {
			t.Fatalf("%s: %v", why, err)
		}
	}
	look(1, "first look")
	h.at = time.Now().Add(-reuse)
	look(1, "after 5 seconds, same CLI")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n# upgraded\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	look(2, "the CLI file changed")
	h.at = time.Now().Add(-tooOldReuse)
	look(3, "after the upper bound")
	h.at = time.Time{} // a delivered message: look again at once
	look(4, "asked to look again")

	out = []byte(`{"schemaVersion":1,"daemons":[{"probe":{"status":"ok"},"sessions":[]}]}`)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n# observes now\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.at = time.Now().Add(-reuse)
	if _, err := h.Agents(context.Background()); err != nil || runs != 5 {
		t.Fatalf("upgraded: %v, %d runs", err, runs)
	}
	h.at = time.Now().Add(-reuse)
	if _, err := h.Agents(context.Background()); err != nil || runs != 6 {
		t.Fatalf("a botmux that observes is asked every 5 seconds: %v, %d runs", err, runs)
	}

	runs, out = 0, usage
	h = &Host{run: func(context.Context, ...string) ([]byte, error) { runs++; return out, nil }}
	look(1, "no CLI file")
	h.at = time.Now().Add(-reuse)
	look(2, "no CLI file to check: asked again after 5 seconds")
}

// A failure after botmux took the message may have delivered it (no "nothing typed" refusal, the phone must not
// resend blindly); a dashboard that moved to another port is asked for again.
func TestBotmuxUncertainDeliveryAndMovedDashboard(t *testing.T) {
	f := newFakeBotmux(t)
	f.rows = []map[string]any{bmxRow(bmxSIDa, "claude-code", "alive", "idle", false, "a")}
	h := &Host{run: f.run, client: f.srv.Client()}
	for _, status := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable} {
		f.mu.Lock()
		f.status = status
		f.mu.Unlock()
		err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "x")
		if err == nil || errors.Is(err, host.ErrNotDelivered) != (status == http.StatusServiceUnavailable) {
			t.Errorf("%d: %v", status, err)
		}
	}
	f.mu.Lock()
	f.status = 0
	f.mu.Unlock()
	h.mu.Lock()
	h.base = "http://127.0.0.1:1" // where the dashboard was: nothing listens there now
	h.mu.Unlock()
	if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "y"); err != nil {
		t.Fatalf("after the dashboard moved: %v", err)
	}
}

// The resident node (launchd) has only the system's PATH: botmux is found at the launcher its installer writes.
func TestBotmuxFoundOutsidePATH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("PATH", t.TempDir())
	if bin := findBotmux(); bin != "" {
		t.Fatalf("found %q without botmux", bin)
	}
	dir := filepath.Join(home, ".botmux", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "botmux")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if bin := findBotmux(); bin != launcher {
		t.Fatalf("findBotmux = %q, want %q", bin, launcher)
	}
}

// One directory with or without its trailing slash is one space; a directory named like its parent, ignoring case,
// carries the parent in its label, whatever else is listed (#1836).
func TestBotmuxSpacesByCleanDirectoryAndDistinctLabels(t *testing.T) {
	if got := dir("/work/Botmux/"); got != "/work/Botmux" {
		t.Fatalf("dir = %q", got)
	}
	spaces := []host.Space{
		{ID: workspacePrefix + "/work/Botmux", Label: "Botmux", Cwd: "/work/Botmux"},
		{ID: workspacePrefix + "/work/Botmux/botmux", Label: "botmux", Cwd: "/work/Botmux/botmux"},
		{ID: workspacePrefix + "/work/app", Label: "app", Cwd: "/work/app"},
	}
	spaceLabels(spaces)
	var got []string
	for _, sp := range spaces {
		got = append(got, sp.Label)
	}
	if want := []string{"Botmux", "Botmux/botmux", "app"}; !slices.Equal(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	alone := []host.Space{{ID: workspacePrefix + "/work/Botmux/botmux", Label: "botmux", Cwd: "/work/Botmux/botmux"}}
	if spaceLabels(alone); alone[0].Label != "Botmux/botmux" {
		t.Fatalf("alone label = %q, want the same as beside its parent", alone[0].Label)
	}
}

// botmux's data directory as botmux resolves it: SESSION_DATA_DIR, the ~/.botmux/.data-dir breadcrumb, ~/.botmux/data.
func TestBotmuxDataDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SESSION_DATA_DIR", "")
	if got := dataDir(); got != filepath.Join(home, ".botmux", "data") {
		t.Fatalf("default = %q", got)
	}
	if err := os.MkdirAll(filepath.Join(home, ".botmux"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".botmux", ".data-dir"), []byte("/srv/botmux-data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDir(); got != "/srv/botmux-data" {
		t.Fatalf("breadcrumb = %q", got)
	}
	t.Setenv("SESSION_DATA_DIR", "/env/data")
	if got := dataDir(); got != "/env/data" {
		t.Fatalf("env = %q", got)
	}
}

// TestBotmuxDashboardLink: the loopback link and its token are read from both output formats; the https workbench
// links and the hidden line are not a link.
func TestBotmuxDashboardLink(t *testing.T) {
	for _, c := range []struct{ name, out, base, token string }{
		{"before 3.58", bmxOldDashboard("4100", "fake-old_1"), "http://127.0.0.1:4100", "fake-old_1"},
		{"3.58 shown", bmxShown("9001", "fake-new_2"), "http://127.0.0.1:9001", "fake-new_2"},
		{"3.58 hidden", bmxHidden, "", ""},
		{"usage", bmxUsage, "", ""},
	} {
		base, token := dashboardLink([]byte(c.out))
		if base != c.base || token != c.token {
			t.Errorf("%s: %q %q, want %q %q", c.name, base, token, c.base, c.token)
		}
	}
}

// TestBotmuxDashboardFormats: botmux 3.58 is asked with showLink; an older botmux that rejects the flag is asked
// again without it; a botmux that hides the link either way is an error that names the flag and not the token.
func TestBotmuxDashboardFormats(t *testing.T) {
	const secret = "fake-secret-token"
	for _, c := range []struct {
		name  string
		run   func(args ...string) ([]byte, error)
		base  string
		calls int
		err   string
	}{
		{"3.58", func(args ...string) ([]byte, error) {
			if len(args) == 3 && args[2] == showLink {
				return []byte(bmxShown("9001", secret)), nil
			}
			return []byte(bmxHidden), nil
		}, "http://127.0.0.1:9001", 1, ""},
		{"before 3.58, flag rejected", func(args ...string) ([]byte, error) {
			if len(args) == 3 {
				return []byte(bmxUsage), errors.New("exit status 1")
			}
			return []byte(bmxOldDashboard("4100", secret)), nil
		}, "http://127.0.0.1:4100", 2, ""},
		{"before 3.58, flag ignored", func(args ...string) ([]byte, error) {
			if len(args) == 3 {
				return []byte(bmxUsage), nil
			}
			return []byte(bmxOldDashboard("4100", secret)), nil
		}, "http://127.0.0.1:4100", 2, ""},
		{"hidden either way", func(args ...string) ([]byte, error) {
			return []byte(bmxHidden), nil
		}, "", 2, showLink},
		{"no botmux", func(args ...string) ([]byte, error) {
			return nil, errors.New("exec: not found")
		}, "", 2, "not found"},
	} {
		calls := 0
		h := &Host{run: func(_ context.Context, args ...string) ([]byte, error) {
			calls++
			if len(args) < 2 || args[0] != "dashboard" || args[1] != "current" {
				t.Fatalf("%s: unexpected botmux %v", c.name, args)
			}
			return c.run(args...)
		}}
		base, token, err := h.dashboard(context.Background(), true)
		if calls != c.calls {
			t.Errorf("%s: botmux ran %d times, want %d", c.name, calls, c.calls)
		}
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), secret) {
				t.Errorf("%s: err %v, want one naming %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || base != c.base || token != secret {
			t.Errorf("%s: %q %q %v, want %q and the token", c.name, base, token, err, c.base)
		}
		if b, tk, _ := h.dashboard(context.Background(), false); b != base || tk != token || calls != c.calls {
			t.Errorf("%s: not kept until fresh", c.name)
		}
	}
}

func TestBotmuxScreenRefusal(t *testing.T) {
	h := &Host{}
	if h.CanDriveScreen() {
		t.Fatal("a message-only host cannot drive a screen")
	}
	ctx, pane := context.Background(), host.PaneRef{Kind: host.Botmux, ID: "test"}
	_, read := h.Read(ctx, pane, host.ReadOpts{})
	for _, err := range []error{read, h.SendText(ctx, pane, "message"), h.SendKeys(ctx, pane, "enter")} {
		if !errors.Is(err, host.ErrUnsupported) || err.Error() == host.ErrUnsupported.Error() {
			t.Fatalf("missing terminal refusal or explanation: %v", err)
		}
	}
}
