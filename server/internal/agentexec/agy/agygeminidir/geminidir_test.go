package agygeminidir

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func countingProbe(t *testing.T, help *string, finished *bool) (Probe, *int) {
	t.Helper()
	ForgetAll()
	t.Cleanup(ForgetAll)
	calls := 0
	return func(context.Context, Target) (string, bool) {
		calls++
		return *help, *finished
	}, &calls
}

func TestTakesAsksOncePerBinary(t *testing.T) {
	help, finished := "  --gemini-dir  Path where Gemini files are stored", true
	probe, calls := countingProbe(t, &help, &finished)
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	target, ctx := Binary(bin), context.Background()
	if !Takes(ctx, target, probe) || !Takes(ctx, target, probe) || *calls != 1 {
		t.Fatalf("listed flag: want yes from one probe, probes=%d", *calls)
	}
	// An updated agy (another size and mtime) is asked again.
	help = "  --agent  Agent for the session"
	if err := os.WriteFile(bin, []byte("version 0"), 0o700); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(bin, later, later); err != nil {
		t.Fatal(err)
	}
	if Takes(ctx, target, probe) || *calls != 2 {
		t.Fatalf("replaced agy without the flag: want no from a new probe, probes=%d", *calls)
	}
	Forget(target) // agy refused the flag: ask again
	if Takes(ctx, target, probe) || *calls != 3 {
		t.Fatalf("after Forget: probes=%d", *calls)
	}
	// A probe that did not finish answers no and is not kept.
	other := Binary(filepath.Join(t.TempDir(), "agy"))
	help, finished = "  --gemini-dir", false
	if Takes(ctx, other, probe) || Takes(ctx, other, probe) || *calls != 5 {
		t.Fatalf("unfinished probe: want no, asked every time, probes=%d", *calls)
	}
	if Takes(ctx, Target{}, probe) || *calls != 5 {
		t.Fatal("no target: no probe, no flag")
	}
}

func TestTakesShellLauncherExpires(t *testing.T) {
	help, finished := "--gemini_dir", true
	probe, calls := countingProbe(t, &help, &finished)
	target := Shell("agy-wrapper")
	if !Takes(context.Background(), target, probe) || !Takes(context.Background(), target, probe) || *calls != 1 {
		t.Fatalf("shell launcher: probes=%d", *calls)
	}
	key, ttl := target.key()
	answers.Store(key, answer{takes: false, at: time.Now().Add(-ttl - time.Second), ttl: ttl})
	if !Takes(context.Background(), target, probe) || *calls != 2 {
		t.Fatalf("an expired shell answer is asked again: probes=%d", *calls)
	}
}

func TestRunReadsAcpHelp(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, body   string
		takes, known bool
	}{
		{"new", `[ "$1 $2" = "acp --help" ] && echo '  --gemini-dir  Path'`, true, true},
		{"old", `echo '  --agent  Agent'`, false, true},
		{"nonzero", `echo '  --gemini_dir  Path'; exit 2`, true, true},
		{"missing", `echo "$HOME/agy: not found" >&2; exit 127`, false, false},
	}
	for _, tc := range cases {
		bin := fakeexe.Write(t, filepath.Join(dir, tc.name), "#!/bin/sh\n"+tc.body+"\n")
		ctx := context.Background()
		out, known := Run(ctx, exec.CommandContext(ctx, bin, "acp", "--help"))
		if known != tc.known || listed.MatchString(out) != tc.takes {
			t.Errorf("%s: known=%v out=%q, want known=%v takes=%v", tc.name, known, out, tc.known, tc.takes)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, known := Run(ctx, exec.CommandContext(ctx, fakeexe.Write(t, filepath.Join(dir, "late"), "#!/bin/sh\necho --gemini-dir\n"))); known {
		t.Error("a probe out of time learns nothing")
	}
}

func TestRefused(t *testing.T) {
	if !Refused("x", "flags provided but not defined: -gemini_dir") || !Refused("flag provided but not defined: --gemini-dir") ||
		Refused("flags provided but not defined: -bogus", "") {
		t.Fatal("Refused")
	}
}

// The run's own folder links only the sign-in files, installation_id and builtin: no bin link, no pre-written
// last_check.timestamp, none of the user's settings.json or ~/.gemini/config. Passed by flag it replaces no HOME;
// under a replaced HOME it sits at HOME/.gemini.
func TestPrepareLinksOnlySignInAndRuntime(t *testing.T) {
	realHome := t.TempDir()
	realData := filepath.Join(realHome, ".gemini", "antigravity-cli")
	for _, d := range []string{filepath.Join(realData, "bin"), filepath.Join(realData, "builtin"), filepath.Join(realHome, ".gemini", "config")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"antigravity-oauth-token": "tok", "antigravity-oauth-token-unified": "u", "installation_id": "inst",
		"settings.json": `{"toolPermission":"always-proceed"}`, "last_check.timestamp": "real",
	} {
		if err := os.WriteFile(filepath.Join(realData, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	signIn := []string{"antigravity-oauth-token", "antigravity-oauth-token-unified", "antigravity-oauth-token-unified-session"}
	for _, byFlag := range []bool{true, false} {
		dir := t.TempDir()
		iso, err := Prepare(dir, realData, realHome, signIn, byFlag)
		if err != nil {
			t.Fatalf("Prepare(flag=%v): %v", byFlag, err)
		}
		if iso.ByFlag() != byFlag || !strings.HasPrefix(iso.DataDir(), dir+string(filepath.Separator)) {
			t.Fatalf("flag=%v: %+v outside %s", byFlag, iso, dir)
		}
		if byFlag {
			if iso.Home() != "" || iso.GeminiDir() != filepath.Join(dir, "agy-gemini") ||
				!slices.Equal(iso.TopArgs(), []string{"--gemini_dir", iso.GeminiDir()}) ||
				!slices.Equal(iso.ACPArgs(), []string{"--gemini-dir", iso.GeminiDir()}) {
				t.Fatalf("by flag: %+v top=%q acp=%q", iso, iso.TopArgs(), iso.ACPArgs())
			}
			if _, err := os.Lstat(filepath.Join(dir, "Library")); !os.IsNotExist(err) {
				t.Fatalf("no keychain link without a replaced HOME: %v", err)
			}
		} else if iso.GeminiDir() != filepath.Join(iso.Home(), ".gemini") || len(iso.TopArgs()) != 0 || len(iso.ACPArgs()) != 0 {
			t.Fatalf("replaced HOME: %+v", iso)
		}
		entries, err := os.ReadDir(iso.DataDir())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if want := []string{"antigravity-oauth-token", "antigravity-oauth-token-unified", "builtin", "installation_id"}; !slices.Equal(names, want) {
			t.Fatalf("flag=%v: the folder holds %q, want %q", byFlag, names, want)
		}
		if _, err := os.Lstat(filepath.Join(iso.GeminiDir(), "config")); !os.IsNotExist(err) {
			t.Fatalf("flag=%v: ~/.gemini/config leaked: %v", byFlag, err)
		}
	}
	if iso, err := Prepare(t.TempDir(), "", "", signIn, true); err != nil {
		t.Fatal(err)
	} else if entries, err := os.ReadDir(iso.DataDir()); err != nil || len(entries) != 0 {
		t.Fatalf("no real data directory: entries=%v err=%v", entries, err)
	}
}

func TestProbeContextLeavesTheRunItsTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	pctx, pcancel := ProbeContext(ctx)
	defer pcancel()
	if d, _ := pctx.Deadline(); time.Until(d) > 2*time.Second+100*time.Millisecond {
		t.Fatalf("probe gets %s of 8s", time.Until(d))
	}
	free, freeCancel := ProbeContext(context.Background())
	defer freeCancel()
	if d, _ := free.Deadline(); time.Until(d) > probeTimeout {
		t.Fatal("probe is bounded without a deadline")
	}
}
