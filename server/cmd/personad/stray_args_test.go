package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/hubcli"
)

// TestStrayArgsRefused runs main in a child process (this test binary, re-executed): arguments after hub run, hub
// slot, hub tailcat-key, hub doctor, the hub token commands and relay's config path, and an unknown hub
// command, are refused with exit 2 and the usage (no log timestamp), before anything starts or is written (no
// hub.json, no tailcat key, no listener).
func TestStrayArgsRefused(t *testing.T) {
	if args := os.Getenv("PERSONAD_TEST_MAIN_ARGS"); args != "" {
		os.Args = append([]string{"personad"}, strings.Split(args, "\x1f")...)
		main()
		os.Exit(0)
	}
	home := t.TempDir()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"hub", "run", "--listen", ":1"}, "usage: personad hub [run]"},
		{[]string{"hub", "run", "x"}, "usage: personad hub [run]"},
		{[]string{"hub", "slot", "x"}, "personad hub slot takes no arguments"},
		{[]string{"hub", "tailcat-key", "x"}, "personad hub tailcat-key takes no arguments"},
		{[]string{"hub", "doctor", "x"}, "personad hub doctor takes no arguments"},
		{[]string{"hub", "manager-code", "x"}, "personad hub manager-code takes no arguments"},
		{[]string{"hub", "assistant-token", "x"}, "personad hub assistant-token takes no arguments"},
		{[]string{"hub", "component-token"}, "usage: personad hub component-token <id> [name]"},
		{[]string{"hub", "component-token", "peer", "Peer", "extra"}, "usage: personad hub component-token <id> [name]"},
		{[]string{"hub", "component-token", "assistant"}, "usage: personad hub component-token <id> [name]"},
		{[]string{"hub", "carrier-token", "--unexpected"}, "usage: personad hub carrier-token [id] [name]"},
		{[]string{"hub", "carrier-token", "carrier", "Carrier", "extra"}, "usage: personad hub carrier-token [id] [name]"},
		{[]string{"hub", "carrier-token", "assistant"}, "usage: personad hub carrier-token [id] [name]"},
		{[]string{"hub", "bogus"}, "unknown hub command \"bogus\"\nusage:\n" + named(hubcli.Usage)},
		{[]string{"relay", "a", "b"}, "usage: personad relay [config]"},
		{[]string{"upgrade", "check", "unexpected"}, "usage: personad upgrade check"},
		{[]string{"pool"}, named("usage:\n" + hubcli.PoolUsage)},
		{[]string{"pool", "bogus"}, "unknown pool command \"bogus\"\n" + named("usage:\n"+hubcli.PoolUsage)},
		{[]string{"pool", "help", "extra"}, named("usage:\n" + hubcli.PoolUsage)},
		{[]string{"pool", "list", "extra"}, named("usage:\n" + hubcli.PoolUsage)},
		{[]string{"pool", "show"}, named("usage:\n" + hubcli.PoolUsage)},
		{[]string{"pool", "show", "a", "b"}, named("usage:\n" + hubcli.PoolUsage)},
		{[]string{"pool", "list", "--kind", "bogus"}, "invalid --kind: expected node, api or all"},
		{[]string{"pool", "save", "p"}, "pool save needs --file <path|->"},
		{[]string{"pool", "delete", "p", "--revision", "x"}, "invalid --revision: expected a non-negative number"},
		{[]string{"pool", "show", "p", "--hub", "https://hub.example"}, "supply --hub and --token-file together"},
	} {
		// A regression would start a server: the deadline keeps it from hanging the test.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStrayArgsRefused$")
		cmd.Env = append(os.Environ(), "PERSONAD_TEST_MAIN_ARGS="+strings.Join(tc.args, "\x1f"), "HOME="+home,
			"PERSONA_HOME="+filepath.Join(home, ".persona"))
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		cancel()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != 2 || stdout.String() != "" || strings.TrimSpace(stderr.String()) != tc.want {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2 and %q", tc.args, code, stdout.String(), stderr.String(), tc.want)
		}
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if e.Name() != ".cache" && e.Name() != ".config" {
			t.Errorf("a refused command wrote %s in HOME", e.Name())
		}
	}
}

func TestUpgradeCheckReadOnly(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	run := func(wantStatus string, wantCode int) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStrayArgsRefused$")
		cmd.Env = append(os.Environ(), "PERSONAD_TEST_MAIN_ARGS=upgrade\x1fcheck", "PERSONA_HOME="+state,
			"PERSONA_DATABASE_URL=", "PERSONA_PROFILE_DIR="+home)
		out, err := cmd.Output()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
			if len(exit.Stderr) != 0 {
				t.Fatalf("unexpected diagnostic output: %s", exit.Stderr)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if code != wantCode || !strings.HasPrefix(string(out), wantStatus) {
			t.Fatalf("upgrade check: exit %d, output %q, want exit %d and prefix %q", code, out, wantCode, wantStatus)
		}
	}
	run("direct_start\n", 0)
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("first-install check created state: %v", err)
	}
	partial := filepath.Join(state, "controlled-upgrade", "backups", ".partial-abandoned")
	if err := os.MkdirAll(partial, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(state, "hub.json")
	const contents = `{"database_url":"postgres://localhost:1/fixture?sslmode=disable"}`
	if err := os.WriteFile(config, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	run("unknown: ", 1)
	journal := filepath.Join(state, "controlled-upgrade")
	if err := os.WriteFile(filepath.Join(journal, "attempt.json"), []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	run("recovery_blocked: ", 1)
	entries, err := os.ReadDir(journal)
	if err != nil || len(entries) != 2 {
		t.Fatalf("upgrade check wrote extra recovery records: %v, %v", entries, err)
	}
	if _, err := os.Stat(partial); err != nil {
		t.Fatalf("upgrade check touched partial backup: %v", err)
	}
	if data, err := os.ReadFile(config); err != nil || string(data) != contents {
		t.Fatalf("upgrade check edited hub.json: %v", err)
	}
}

func TestVersionAndModuleProgramArgs(t *testing.T) {
	home := t.TempDir()
	runSplit := func(args ...string) (stdout, stderr string, code int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStrayArgsRefused$")
		cmd.Env = append(os.Environ(), "PERSONAD_TEST_MAIN_ARGS="+strings.Join(args, "\x1f"), "HOME="+home,
			"PERSONA_HOME="+filepath.Join(home, ".persona"))
		var outBuf, errBuf strings.Builder
		cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return outBuf.String(), errBuf.String(), code
	}

	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		out, errOut, code := runSplit(args...)
		if code != 0 || !strings.HasPrefix(out, "dev") || errOut != "" {
			t.Errorf("%q: exit %d, stdout=%q, stderr=%q", args, code, out, errOut)
		}
	}
	if out, errOut, code := runSplit("version", "-v"); code != 0 || !strings.Contains(out, "channel ") || errOut != "" {
		t.Errorf("version -v: exit %d, stdout=%q, stderr=%q", code, out, errOut)
	}
	for _, helpArg := range []string{"-h", "--help", "-help", "help"} {
		out, errOut, code := runSplit("version", helpArg)
		if code != 0 || out != "usage: personad version [-v]\n" || errOut != "" {
			t.Errorf("version %s: exit %d, stdout=%q, stderr=%q", helpArg, code, out, errOut)
		}
	}
	for _, bad := range [][]string{
		{"version", "--bogus"},
		{"version", "extra"},
		{"version", "-v", "extra"},
		{"--version", "extra"},
		{"--version", "-v"},
		{"-v", "extra"},
	} {
		out, errOut, code := runSplit(bad...)
		if code != 2 || strings.TrimSpace(errOut) != "usage: personad version [-v]" || out != "" {
			t.Errorf("%q: exit %d, stdout=%q, stderr=%q; want exit 2 with usage on stderr", bad, code, out, errOut)
		}
	}

	for _, name := range []string{"volc", "voice"} {
		if _, ok := builtinext.LookupProgram(name); !ok {
			continue
		}
		for _, helpArg := range []string{"-h", "--help", "-help", "help"} {
			out, errOut, code := runSplit(name, helpArg)
			want := "usage: personad " + name + "\n"
			if code != 0 || out != want || errOut != "" {
				t.Errorf("%s %s: exit %d, stdout=%q, stderr=%q; want exit 0 with %q", name, helpArg, code, out, errOut, want)
			}
		}
		for _, bad := range [][]string{
			{name, "--bogus"},
			{name, "extra"},
			{name, "-h", "extra"},
		} {
			out, errOut, code := runSplit(bad...)
			want := "personad " + name + " takes no arguments"
			if code != 2 || strings.TrimSpace(errOut) != want || out != "" {
				t.Errorf("%q: exit %d, stdout=%q, stderr=%q; want exit 2 with %q", bad, code, out, errOut, want)
			}
		}
	}
}
