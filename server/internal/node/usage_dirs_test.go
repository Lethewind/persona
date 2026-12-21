package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func usageGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// usageTempRootsAre makes roots (and their physical paths) the temporary folders while the test runs: t.TempDir is in
// the system's own, so a test of anything else says there are none.
func usageTempRootsAre(t *testing.T, roots ...string) {
	t.Helper()
	old := usageTempRoots
	var all []string
	for _, r := range roots {
		all = append(all, r, realPath(r))
	}
	usageTempRoots = func() []string { return all }
	t.Cleanup(func() { usageTempRoots = old })
}

func usageMkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A temporary folder is :temp for an older manager, and named by its path for one that takes them (temp_dirs, #16827).
func TestUsageDirKey(t *testing.T) {
	home := "/home/tester" // not under the temporary folder, as a home is (t.TempDir is)
	n := &Node{home: home}
	inTemp := filepath.Join(os.TempDir(), "y")
	for cwd, want := range map[string][2]string{
		home:                               {"~", "~"},
		filepath.Join(home, "code", "app"): {"~/code/app", "~/code/app"},
		"~/code/app":                       {"~/code/app", "~/code/app"},
		"/srv/work":                        {"/srv/work", "/srv/work"},
		"/tmp/x":                           {proto.UsageDirTemp, "/tmp/x"},
		"/tmp/x/../x/sub/":                 {proto.UsageDirTemp, "/tmp/x/sub"},
		inTemp:                             {proto.UsageDirTemp, filepath.Clean(inTemp)},
		"":                                 {proto.UsageDirUnknown, proto.UsageDirUnknown},
		"relative/path":                    {proto.UsageDirUnknown, proto.UsageDirUnknown},
	} {
		for i, temps := range []bool{false, true} {
			if got := n.usageDirKey(cwd, temps); got != want[i] {
				t.Errorf("%q (temps %v) = %q, want %q", cwd, temps, got, want[i])
			}
		}
	}
	for dir, want := range map[string]bool{"/tmp/x": true, proto.UsageDirTemp: true, "~/code/app": false, "/srv/work": false,
		proto.UsageDirAssistant: false, "": false} {
		if n.usageTempKey(dir) != want {
			t.Errorf("usageTempKey(%q) = %v", dir, !want)
		}
	}
}

// The meter asks the manager whether it keeps directories: one that does gets each bucket's start directory (where
// the transcript's head says the session started, never where a later line cd'd); an older one, buckets as before.
func TestUsageMeterAsksTheManager(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		n, reports := usageStartupNodeDirs(t, keeps)
		cfg := os.Getenv("CLAUDE_CONFIG_DIR")
		project := filepath.Join(cfg, "projects", "fixture")
		n.home = filepath.Join(filepath.VolumeName(os.TempDir()), "/home/tester") // absolute (Windows: on a drive), outside the fixture's temporary folder; only the transcript is read
		start := filepath.Join(n.home, "code", "shop")
		now := time.Now().UTC()
		body := `{"type":"user","cwd":` + string(mustJSON(start)) + `,"timestamp":"` + now.Format(time.RFC3339Nano) + `","message":{"content":"hi"}}` + "\n" +
			`{"type":"user","cwd":"/tmp/elsewhere","timestamp":"` + now.Format(time.RFC3339Nano) + `"}` + "\n" +
			claudeReply(now, "r1", "fixture-model", 1, 0, 0, 2)
		if err := os.WriteFile(filepath.Join(project, "fixture-session.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		close(ready)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.meterUsage(ctx, ready) }()
		select {
		case p := <-reports:
			var report struct {
				Params struct {
					Buckets []proto.UsageBucket `json:"buckets"`
				} `json:"params"`
			}
			if err := json.Unmarshal(p, &report); err != nil || len(report.Params.Buckets) == 0 {
				t.Fatalf("report %s, %v", p, err)
			}
			for _, b := range report.Params.Buckets {
				if want := map[bool]string{true: "~/code/shop", false: ""}[keeps]; b.Dir != want {
					t.Errorf("keeps=%v: bucket %+v, want dir %q", keeps, b, want)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("keeps=%v: no report", keeps)
		}
		if keeps != (n.usageDirs.get() != nil) {
			t.Errorf("keeps=%v: resolver %v", keeps, n.usageDirs.get())
		}
		cancel()
		<-done
		if n.usageDirs.get() != nil {
			t.Error("the resolver outlived its connection")
		}
	}
}

// A manager that takes temporary folders (temp_dirs) gets a session that started in one by its path, which the node
// resolves in the background (TestResolveUsageDirTemp); an older one gets :temp, as before (#16827).
func TestUsageMeterTempDirs(t *testing.T) {
	for _, temps := range []bool{true, false} {
		n, reports := usageStartupNodeFeatures(t, true, temps)
		project := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "fixture")
		n.home = "/home/tester"
		lane := filepath.Join(t.TempDir(), "app-lane-x") // in the system's temporary folder
		now := time.Now().UTC()
		body := `{"type":"user","cwd":` + string(mustJSON(lane)) + `,"timestamp":"` + now.Format(time.RFC3339Nano) + `","message":{"content":"hi"}}` + "\n" +
			claudeReply(now, "r1", "fixture-model", 1, 0, 0, 2)
		if err := os.WriteFile(filepath.Join(project, "fixture-session.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		close(ready)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.meterUsage(ctx, ready) }()
		want := map[bool]string{true: filepath.Clean(lane), false: proto.UsageDirTemp}[temps]
		select {
		case p := <-reports:
			var report struct {
				Params struct {
					Buckets []proto.UsageBucket `json:"buckets"`
				} `json:"params"`
			}
			if err := json.Unmarshal(p, &report); err != nil || len(report.Params.Buckets) == 0 {
				t.Fatalf("report %s, %v", p, err)
			}
			for _, b := range report.Params.Buckets {
				if b.Dir != want {
					t.Errorf("temps=%v: bucket %+v, want dir %q", temps, b, want)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("temps=%v: no report", temps)
		}
		dirs := n.usageDirs.get()
		dirs.Mu.Lock()
		asked := dirs.Asked[want]
		dirs.Mu.Unlock()
		if dirs.Temps != temps || asked != temps { // a token is never resolved
			t.Errorf("temps=%v: resolver temps %v, asked to resolve %v", temps, dirs.Temps, asked)
		}
		cancel()
		<-done
	}
}

// A backfill request carries what its buckets' directories resolve to, each resolved once a run; tokens and
// directories that are gone carry nothing.
func TestBackfillDirs(t *testing.T) {
	usageTempRootsAre(t)
	home := t.TempDir()
	usageMkdir(t, home, "Notes")
	n := &Node{home: home}
	resolved := map[string]*proto.UsageDir{}
	buckets := []proto.UsageBucket{{Dir: "~/Notes"}, {Dir: "~/Notes"}, {Dir: "~/gone"}, {Dir: proto.UsageDirAssistant}, {}}
	got := n.backfillDirs(context.Background(), buckets, resolved)
	if len(got) != 1 || got[0].Project != "folder:notes" || len(resolved) != 2 || resolved["~/gone"] != nil {
		t.Fatalf("dirs = %+v, resolved = %v", got, resolved)
	}
	if err := os.RemoveAll(filepath.Join(home, "Notes")); err != nil {
		t.Fatal(err)
	}
	if again := n.backfillDirs(context.Background(), buckets[:1], resolved); len(again) != 1 || again[0].Name != "Notes" {
		t.Fatalf("not resolved again: %+v", again)
	}
}
