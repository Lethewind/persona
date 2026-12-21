package node

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudePluginAutoAndSafeDirs(t *testing.T) {
	if want := slices.Contains([]string{"darwin", "windows", "linux"}, runtime.GOOS); claudePluginAuto != want {
		t.Fatalf("automatic installation = %v, want %v", claudePluginAuto, want)
	}
	home := filepath.Join(string(filepath.Separator), "home", "me")
	for _, dir := range []string{os.TempDir(), "/tmp/claude", "/private/tmp/claude", "/var/folders/claude", filepath.Join(home, "tmp-test"), filepath.Join(home, "test-temp")} {
		if !isTempClaudeDir(dir) {
			t.Errorf("temporary profile accepted: %s", dir)
		}
	}
	def, work, data := filepath.Join(home, ".claude"), filepath.Join(home, "work"), filepath.Join(home, ".persona")
	if got := claudePluginDirs(home, data, "/tmp/claude", "~/work", work, def, filepath.Join(data, "profile"), data, "/tmp/claude"); !slices.Equal(got, []string{def, work}) {
		t.Fatalf("directories = %v", got)
	}
}

func TestCCPluginRequestRefreshesUnknownPID(t *testing.T) {
	if !slices.Contains([]string{"darwin", "windows", "linux"}, runtime.GOOS) {
		t.Skip("peer PID unavailable")
	}
	n, _, _ := herdrNode(t)
	n.cdirs = newClaudeDirs()
	profile := t.TempDir()
	writeOutsideClaude(t, profile, sidA, "cli", "idle", nil, nil)
	var scans atomic.Int64
	n.cdirs.scanned = time.Now() // ordinary discovery must not bypass this fresh cache
	n.cdirs.scan = func() map[int]procEnv {
		scans.Add(1)
		return map[int]procEnv{os.Getpid(): {ConfigDir: filepath.Join(profile, ".claude"), Cmd: true}}
	}
	client := pluginSocket(t, n)
	if status, out := pluginPost(t, client, "ack", map[string]any{"session_id": sidA}); status != http.StatusOK {
		t.Fatalf("unknown PID was not refreshed: %d %v", status, out)
	}
	for range 3 {
		if status, out := pluginPost(t, client, "ack", map[string]any{"session_id": sidB}); status != http.StatusForbidden || out["error"] != "not_this_session" {
			t.Fatalf("session mismatch accepted: %d %v", status, out)
		}
	}
	if scans.Load() != 1 {
		t.Fatalf("refresh was not rate limited: %d scans", scans.Load())
	}
	n.ccPlugins.Refreshed.Store(time.Now().Add(-3 * time.Second).UnixNano())
	pluginPost(t, client, "ack", map[string]any{"session_id": sidB})
	if scans.Load() != 2 {
		t.Fatalf("refresh did not resume after cooldown: %d scans", scans.Load())
	}
}

func TestDoctorClaudePlugin(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		for _, state := range []string{proto.ClaudePluginClaudeMissing, proto.ClaudePluginInstalled, proto.ClaudePluginOutdated, proto.ClaudePluginNotInstalled, proto.ClaudePluginDisabled, proto.ClaudePluginError, "version-mismatch"} {
			for _, fix := range []bool{false, true} {
				var ops []claudeplugin.Op
				c, include, fixed := checkClaudePlugin(context.Background(), lang, fix, func(_ context.Context, op claudeplugin.Op) (proto.ClaudePlugin, error) {
					ops = append(ops, op)
					st := proto.ClaudePlugin{State: state, Bundled: "1.0.0", Version: "1.0.0"}
					if state == "version-mismatch" {
						st.State, st.Version = proto.ClaudePluginInstalled, "0.9.0"
					}
					if op == claudeplugin.OpInstall {
						st.State, st.Version = proto.ClaudePluginInstalled, st.Bundled
					}
					if state == proto.ClaudePluginError {
						return st, errors.New("installation failed")
					}
					return st, nil
				})
				wantFix := fix && state != proto.ClaudePluginClaudeMissing && state != proto.ClaudePluginInstalled
				wantOps := []claudeplugin.Op{claudeplugin.OpStatus}
				if wantFix {
					wantOps = append(wantOps, claudeplugin.OpInstall)
				}
				if include != (state != proto.ClaudePluginClaudeMissing) || fixed != (wantFix && state != proto.ClaudePluginError) || !slices.Equal(ops, wantOps) {
					t.Fatalf("%s/%s fix=%v: %+v, include=%v fixed=%v ops=%v", lang, state, fix, c, include, fixed, ops)
				}
				if include && (c.Name != "claude-plugin" || c.Detail == "" || strings.HasPrefix(c.Detail, "node-doctor.")) {
					t.Fatalf("unlocalized check: %+v", c)
				}
				if include && ((c.Status == DoctorOK) != (state == proto.ClaudePluginInstalled || fixed) || (c.Hint == "") != (c.Status == DoctorOK)) {
					t.Fatalf("%s fix=%v: %+v", state, fix, c)
				}
			}
		}
	}
}

func TestDoctorClaudePluginFixRecorded(t *testing.T) {
	e := newDoctorEnv(t)
	e.healthy(t)
	installed := false
	m := &claudeplugin.Manager{DataDir: t.TempDir(), Dirs: []string{t.TempDir()}, Bundle: &claudeplugin.Bundle{Name: "persona", Market: "test", Version: "1.0.0"},
		FindClaude: func(context.Context) (claudeplugin.Claude, bool) {
			return claudeplugin.Claude{Exe: "claude", Version: "2.1.300"}, true
		},
		Run: func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
			if args[1] == "list" && installed {
				return []byte(`[{"id":"persona@test","version":"1.0.0","scope":"user","enabled":true}]`), nil
			}
			if args[1] == "list" {
				return []byte(`[]`), nil
			}
			installed = args[1] == "install" || installed
			return []byte(`{"outcome":"ok"}`), nil
		}}
	e.opts.ClaudePlugin = func(ctx context.Context, lang i18n.Lang, fix bool) (DoctorCheck, bool, bool) {
		return checkClaudePlugin(ctx, lang, fix, m.Do)
	}
	e.opts.Fix = true
	rep := RunDoctor(context.Background(), e.opts)
	if !installed || !slices.Equal(rep.Fixed, []string{"claude-plugin"}) || doctorCheckNamed(t, rep, "claude-plugin").Status != DoctorOK {
		t.Fatalf("fix was not recorded: %+v", rep)
	}
}
