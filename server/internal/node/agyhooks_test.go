//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

const (
	hookConvA = "11111111-1111-4111-8111-111111111111"
	hookConvB = "22222222-2222-4222-8222-222222222222"
)

func agyRow(pane, herdrConv string) host.Agent {
	a := host.Agent{Agent: agyAgent, PaneID: pane}
	if herdrConv != "" {
		a.AgentSession = &host.AgentSession{Source: "herdr:antigravity_cli", Agent: agyAgent, Kind: "id", Value: herdrConv}
	}
	return a
}

// agyNode is a node whose engines list the given rows (by host kind).
func agyNode(t *testing.T, rows map[string][]host.Agent) *Node {
	t.Helper()
	root := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(root, "antigravity-cli"))
	n := &Node{home: root, dir: filepath.Join(root, "node"), bin: "/opt/personad", hostAgents: rows, agents: map[string]host.Agent{}}
	for _, as := range rows {
		for _, a := range as {
			n.agents[otherSession(a)] = a
		}
	}
	return n
}

func TestAgyHookReportBindsEveryEngine(t *testing.T) {
	panes := []struct{ kind, pane string }{
		{host.Herdr, "w1:p1"},
		{host.HerdrCore, "herdr-core:t7"},
		{host.Orca, "orca:tab1:leaf1"},
		{host.Tern, "tern:b3"},
	}
	for _, p := range panes {
		row := agyRow(p.pane, "")
		n := agyNode(t, map[string][]host.Agent{p.kind: {row}})
		id := otherSession(row)
		if got := n.rawAgyConversationLocked(id, p.pane); got != "" {
			t.Fatalf("%s: conversation before any report: %q", p.pane, got)
		}
		if r := n.hookReport(p.pane, "PreInvocation", hookConvA); r["ok"] != true {
			t.Fatalf("%s: report refused", p.pane)
		}
		if got := n.rawAgyConversationLocked(id, p.pane); got != hookConvA {
			t.Errorf("%s: conversation = %q", p.pane, got)
		}
	}
}

func TestAgyHookReportConflicts(t *testing.T) {
	a, b := agyRow("w1:p1", ""), agyRow("w1:p2", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {a, b}})
	n.hookReport("w1:p1", "PreInvocation", hookConvA)
	n.hookReport("w1:p2", "PreInvocation", hookConvA)
	for _, row := range []host.Agent{a, b} {
		if got := n.rawAgyConversationLocked(otherSession(row), row.PaneID); got != "" {
			t.Errorf("two panes in one conversation: %s reads %q", row.PaneID, got)
		}
	}
	n.hookReport("w1:p2", "PreInvocation", hookConvB) // the second pane moves on: the first is alone again
	if got := n.rawAgyConversationLocked(otherSession(a), "w1:p1"); got != hookConvA {
		t.Errorf("after the other pane moved: %q", got)
	}
	if !n.agyConversationClaimedElsewhereLocked("w1:p1", hookConvB) {
		t.Error("the conversation of pane 2 is not claimed against pane 1")
	}
}

func TestAgyHookAndHerdrReportsMustAgree(t *testing.T) {
	row := agyRow("w1:p1", hookConvA)
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	id := otherSession(row)
	if got := n.rawAgyConversationLocked(id, "w1:p1"); got != hookConvA {
		t.Fatalf("herdr alone: %q", got)
	}
	n.hookReport("w1:p1", "PreInvocation", hookConvA)
	if got := n.rawAgyConversationLocked(id, "w1:p1"); got != hookConvA {
		t.Errorf("both agree: %q", got)
	}
	n.hookReport("w1:p1", "PreInvocation", hookConvB)
	if got := n.rawAgyConversationLocked(id, "w1:p1"); got != "" {
		t.Errorf("both disagree: %q", got)
	}
}

func TestAgyConflictingPaneStillBlocksOtherClaims(t *testing.T) {
	a := agyRow("w1:p1", hookConvA)
	b := agyRow("w1:p2", hookConvA)
	c := agyRow("w1:p3", hookConvB)
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {a, b, c}})
	n.hookReport(b.PaneID, "PreInvocation", hookConvB)
	for _, row := range []host.Agent{a, b, c} {
		if got := n.rawAgyConversationLocked(otherSession(row), row.PaneID); got != "" {
			t.Errorf("pane %s read a contested conversation", row.PaneID)
		}
	}
	n.hookReport(b.PaneID, "PreInvocation", hookConvA)
	if got := n.rawAgyConversationLocked(otherSession(c), c.PaneID); got != hookConvB {
		t.Error("the unique report should read again")
	}
}

func TestAgyHookReportValidation(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	for name, in := range map[string]nodeclient.AgyReport{
		"not a uuid":     {Event: "PreInvocation", Conversation: "../etc"},
		"unknown event":  {Event: "UnknownEvent", Conversation: hookConvA},
		"path outside":   {Event: "Stop", Conversation: hookConvA, TranscriptPath: "/etc/passwd"},
		"path traversal": {Event: "Stop", Conversation: hookConvA, TranscriptPath: filepath.Join(n.agyDataRoot(), "..", "x")},
		"empty conv":     {Event: "Stop"},
	} {
		b, _ := json.Marshal(in)
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: b}); r["ok"] != false {
			t.Errorf("%s: accepted", name)
		}
	}
	if r := n.agyHookKind(sockRequest{Input: []byte(`{}`)}); r["ok"] != false {
		t.Error("no pane: accepted")
	}
	good, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA,
		TranscriptPath: filepath.Join(n.agyDataRoot(), "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: good}); r["ok"] != true {
		t.Error("a transcript in the data directory was refused")
	}
}

func TestAgyHookReportAcceptsMultiAccountDataRoot(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	altRoot := filepath.Join(t.TempDir(), "account-work", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvA), 0o700); err != nil {
		t.Fatal(err)
	}
	unverifiedRoot := filepath.Join(t.TempDir(), "no-brain-dir")
	if err := os.MkdirAll(unverifiedRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	origPaneRoots := agyPaneRoots
	scans := 0
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		scans++
		return []string{altRoot, unverifiedRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })

	altTranscript := filepath.Join(altRoot, "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")
	first, _ := json.Marshal(nodeclient.AgyReport{
		Event:          "PreInvocation",
		Conversation:   hookConvA,
		TranscriptPath: altTranscript,
	})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: first}); r["ok"] != true {
		t.Fatalf("multi-account hook report was refused: %+v", r)
	}
	if scans != 1 {
		t.Fatalf("agyPaneRoots scans = %d, want 1", scans)
	}
	if got := n.agyRootKnownFor(hookConvA); got != altRoot {
		t.Fatalf("agyRootKnownFor(%s) = %q, want %q", hookConvA, got, altRoot)
	}

	// Second hook uses cached extra root without rescanning pane processes.
	second, _ := json.Marshal(nodeclient.AgyReport{
		Event:          "Stop",
		Conversation:   hookConvA,
		TranscriptPath: altTranscript,
	})
	if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: second}); r["ok"] != true {
		t.Fatalf("second multi-account hook report was refused: %+v", r)
	}
	if scans != 1 {
		t.Fatalf("second hook unexpectedly rescanned pane processes: scans = %d", scans)
	}

	// Outside paths, traversals, and roots lacking a brain directory remain rejected.
	for name, badPath := range map[string]string{
		"outside":         "/etc/passwd",
		"alt traversal":   filepath.Join(altRoot, "..", "outside"),
		"unverified root": filepath.Join(unverifiedRoot, "transcript.jsonl"),
	} {
		b, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA, TranscriptPath: badPath})
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: b}); r["ok"] != false {
			t.Errorf("%s (%q): unexpectedly accepted", name, badPath)
		}
	}
}

func TestAgyHookReportCoalescesConcurrentPaneScan(t *testing.T) {
	row := agyRow("w1:p1", "")
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	altRoot := filepath.Join(t.TempDir(), "account-concurrent", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvA), 0o700); err != nil {
		t.Fatal(err)
	}

	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	var scans atomic.Int32
	origPaneRoots := agyPaneRoots
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		if scans.Add(1) == 1 {
			close(scanStarted)
			<-releaseScan
		}
		return []string{altRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })

	altTranscript := filepath.Join(altRoot, "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl")
	first, _ := json.Marshal(nodeclient.AgyReport{Event: "PreInvocation", Conversation: hookConvA, TranscriptPath: altTranscript})
	second, _ := json.Marshal(nodeclient.AgyReport{Event: "Stop", Conversation: hookConvA, TranscriptPath: altTranscript})

	firstDone := make(chan map[string]any, 1)
	go func() { firstDone <- n.agyHookKind(sockRequest{Pane: "w1:p1", Input: first}) }()
	<-scanStarted

	secondDone := make(chan map[string]any, 1)
	go func() { secondDone <- n.agyHookKind(sockRequest{Pane: "w1:p1", Input: second}) }()

	timer := time.NewTimer(30 * time.Millisecond)
	defer timer.Stop()
	select {
	case res := <-secondDone:
		close(releaseScan)
		<-firstDone
		t.Fatalf("overlapping hook report returned while initial pane scan was still running: %+v", res)
	case <-timer.C:
	}

	close(releaseScan)
	res1 := <-firstDone
	res2 := <-secondDone
	if res1["ok"] != true {
		t.Fatalf("first concurrent hook report refused: %+v", res1)
	}
	if res2["ok"] != true {
		t.Fatalf("second concurrent hook report refused: %+v", res2)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("agyPaneRoots scans = %d, want 1 (coalesced)", got)
	}
}

func TestAgyHookReportOnlyForAgyRows(t *testing.T) {
	row := host.Agent{Agent: "claude", PaneID: "w1:p1"}
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {row}})
	n.hookReport("w1:p1", "PreInvocation", hookConvA)
	if got := n.agyReported(row); got != "" {
		t.Errorf("a claude row took a report: %q", got)
	}
}

func TestAgyHooksInstall(t *testing.T) {
	dir := t.TempDir()
	const token = "csrf-test-sentinel-not-a-credential"
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", token)
	path := filepath.Join(dir, "config", "hooks.json")
	other := `{
  "herdr": {
    "PreInvocation": [{"command": "bash x", "timeout": 10, "type": "command"}]
  },
  "moshi-hook": {"Stop": [{"command": "m", "timeout": 5, "type": "command"}], "enabled": true},
  "persona": {"Stop": [{"command": "old hook"}]}
}
`
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := agyHooksWanted("/opt/my tools/personad", "/data/persona", "/home/u")
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := agyHooksState(path, want); st != "missing" {
		t.Fatalf("state before = %q", st)
	}
	changed, err := installAgyHooks(path, want)
	if err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	if changed, _ = installAgyHooks(path, want); changed {
		t.Error("second install rewrote the file")
	}
	var top map[string]map[string]json.RawMessage
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"herdr"`) || !strings.Contains(string(b), `"moshi-hook"`) || !strings.Contains(string(b), `"enabled": true`) || !strings.Contains(string(b), "bash x") || strings.Contains(string(b), `"persona"`) {
		t.Fatalf("legacy cleanup changed other groups: %s", b)
	}
	b, _ = os.ReadFile(agyPluginFile(path, "hooks.json"))
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || len(top[agyHooksGroup]) != 4 {
		t.Fatalf("groups after install: %s", b)
	}
	manifest, _ := os.ReadFile(filepath.Join(dir, "config", "plugins", "persona-agy", "plugin.json"))
	var meta map[string]string
	if json.Unmarshal(manifest, &meta) != nil || meta["name"] != "persona-agy" || meta["version"] != "1.0.0" {
		t.Fatalf("manifest: %s", manifest)
	}
	for _, event := range []string{"SessionStart", "PreInvocation", "PostToolUse", "Stop"} {
		if !strings.Contains(string(top[agyHooksGroup][event]), "--agy "+event) {
			t.Errorf("missing hook command for %s", event)
		}
		var entries []map[string]json.RawMessage
		if json.Unmarshal(top[agyHooksGroup][event], &entries) != nil || len(entries) != 1 {
			t.Fatalf("invalid %s entries", event)
		}
		if event == "PostToolUse" {
			var hooks []map[string]json.RawMessage
			if string(entries[0]["matcher"]) != `"*"` || entries[0]["command"] != nil || json.Unmarshal(entries[0]["hooks"], &hooks) != nil || len(hooks) != 1 || hooks[0]["command"] == nil {
				t.Fatal("PostToolUse must use a native matcher group")
			}
		} else if entries[0]["command"] == nil || entries[0]["hooks"] != nil {
			t.Fatalf("%s must use flat hook entries", event)
		}
	}
	cmd := string(top[agyHooksGroup]["Stop"])
	for _, part := range []string{"'/opt/my tools/personad' hook --persona-home /data/persona --agy Stop", `"timeout": 5`} {
		if !strings.Contains(cmd, part) {
			t.Errorf("Stop entry %s lacks %q", cmd, part)
		}
	}
	if st, _ := agyHooksState(path, want); st != "installed" {
		t.Errorf("state = %q", st)
	}
	moved, _ := agyHooksWanted("/elsewhere/personad", "/data/persona", "/home/u")
	if st, _ := agyHooksState(path, moved); st != "stale" {
		t.Errorf("state for a moved binary = %q", st)
	}
	if changed, _ = installAgyHooks(path, moved); !changed {
		t.Error("a stale entry was not rewritten")
	}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			data, readErr := os.ReadFile(path)
			if strings.Contains(string(data), token) || strings.Contains(string(data), "ANTIGRAVITY_CSRF_TOKEN") {
				t.Error("CSRF credential written to disk")
			}
			return readErr
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if changed, err = uninstallAgyHooks(path); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), "persona") && strings.Contains(string(b), "--agy") {
		t.Errorf("entries left: %s", b)
	}
	if !strings.Contains(string(b), `"herdr"`) || !strings.Contains(string(b), `"moshi-hook"`) {
		t.Errorf("others lost: %s", b)
	}
	if changed, _ = uninstallAgyHooks(path); changed {
		t.Error("uninstall of nothing rewrote the file")
	}
}

func TestAgyHooksStableBinary(t *testing.T) {
	home := t.TempDir()
	stable := filepath.Join(home, ".persona", "bin", "persona-node")
	writeFile(t, stable, "")
	siblingDaemon := filepath.Join(home, ".persona", "bin", "personad")
	writeFile(t, siblingDaemon, "#!/bin/sh\necho personad\n")
	if err := os.Chmod(siblingDaemon, 0o700); err != nil {
		t.Fatal(err)
	}
	alias, other := filepath.Join(home, "current"), filepath.Join(home, "other")
	writeFile(t, other, "")
	if err := os.Symlink(stable, alias); err != nil {
		t.Fatal(err)
	}
	stStable, err := os.Stat(stable)
	if err != nil {
		t.Fatal(err)
	}
	stDaemon, err := os.Stat(siblingDaemon)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(stStable, stDaemon) {
		t.Fatal("fixture requires distinct inodes for personad and persona-node")
	}
	for _, tc := range []struct {
		mode      os.FileMode
		bin, want string
	}{
		{0o600, alias, alias}, {0o600, siblingDaemon, siblingDaemon}, {0o600, "", ""},
		{0o700, alias, stable}, {0o700, stable, stable}, {0o700, siblingDaemon, stable},
		{0o700, other, other}, {0o700, "/moved/persona-node", "/moved/persona-node"}, {0o700, "", stable},
	} {
		if err := os.Chmod(stable, tc.mode); err != nil {
			t.Fatal(err)
		}
		want, err := agyHooksWanted(tc.bin, "", home)
		if err != nil || stableAgyHookBin(tc.bin, home) != tc.want || !strings.Contains(string(want), tc.want+" hook") {
			t.Fatalf("binary selection for %o %q: %s %v", tc.mode, tc.bin, want, err)
		}
	}
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "0")
	if got := stableAgyHookBin(siblingDaemon, home); got != siblingDaemon {
		t.Fatalf("split-disabled stableAgyHookBin(%q) = %q, want %q", siblingDaemon, got, siblingDaemon)
	}
}

func TestAgyHooksUninstallWithInvalidLegacyJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "hooks.json")
	writeFile(t, path, "{invalid")
	writeFile(t, agyPluginFile(path, "hooks.json"), "{}")
	writeFile(t, agyPluginFile(path, "plugin.json"), agyPluginManifest)
	if changed, err := uninstallAgyHooks(path); !changed || err == nil {
		t.Fatalf("uninstall must remove plugin and report legacy error: %v %v", changed, err)
	}
	if _, err := os.Stat(filepath.Dir(agyPluginFile(path, "hooks.json"))); !os.IsNotExist(err) {
		t.Fatalf("plugin directory remains: %v", err)
	}
}

func TestAgyPostToolUsePreservesLifecycle(t *testing.T) {
	n := agyNode(t, nil)
	for _, event := range []string{"PreInvocation", "Stop"} {
		prev := agyHookReport{conversation: hookConvA, path: filepath.Join(n.agyDataRoot(), "original"), event: event, promptDigest: "turn", invocationSteps: 7, settled: event == "Stop"}
		n.agyReports = map[string]agyHookReport{"w1:p1": prev}
		in, _ := json.Marshal(nodeclient.AgyReport{Event: "PostToolUse", Conversation: hookConvA, TranscriptPath: filepath.Join(n.agyDataRoot(), "tool"), PromptDigest: "tool", InvocationSteps: 99,
			Settled: !prev.settled, LoopbackAddr: "127.0.0.1:12345", PID: 42})
		n.agyHookKind(sockRequest{Pane: "w1:p1", Input: in})
		got := n.agyReports["w1:p1"]
		if !got.at.After(prev.at) || got.loopbackAddr != "127.0.0.1:12345" || got.pid != 42 {
			t.Fatalf("tool observation metadata: %+v", got)
		}
		// Each landed step bumps toolReports, so the list follows it (#26900); the lifecycle fields stay.
		if got.toolReports != prev.toolReports+1 {
			t.Fatalf("tool reports %d, want %d", got.toolReports, prev.toolReports+1)
		}
		got.toolReports = prev.toolReports
		n.hookReport("w1:p1", "PostToolUse", hookConvA)
		if later := n.agyReports["w1:p1"]; later.loopbackAddr != got.loopbackAddr || later.pid != got.pid {
			t.Fatalf("tool observation lost endpoint metadata: %+v", later)
		}
		got.at, got.loopbackAddr, got.pid = prev.at, prev.loopbackAddr, prev.pid
		if got != prev {
			t.Fatalf("tool observation erased %s lifecycle: %+v", event, got)
		}
	}
	n.hookReport("w1:p1", "PostToolUse", hookConvB)
	if got := n.agyReports["w1:p1"]; got.event != "PostToolUse" || got.promptDigest != "" || got.invocationSteps != 0 || got.settled || got.loopbackAddr != "" || got.pid != 0 {
		t.Fatalf("new conversation inherited lifecycle or endpoint metadata: %+v", got)
	}
}

func TestAgyHooksDefaultDirOmitsHomeFlag(t *testing.T) {
	cmd := agyHookCommand("/bin/personad", "", "/h", "Stop")
	if cmd != "/bin/personad hook --agy Stop" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestEnsureAgyHooksOnlyWhenAgyIsHere(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(root, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir())
	n := &Node{home: root, dir: filepath.Join(root, ".persona"), bin: "/opt/personad"}
	file := n.agyHooksFile()
	n.ensureAgyHooks()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("hooks written without agy")
	}
	if err := os.MkdirAll(n.agyDataRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(n.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	n.ensureAgyHooks()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "installed" {
		t.Fatalf("state with agy = %q", st)
	}
	var out strings.Builder
	t.Setenv("HOME", root)
	t.Setenv("PERSONA_HOME", n.dir)
	if err := AgyHooksCommand([]string{"uninstall"}, &out); err != nil {
		t.Fatal(err)
	}
	if !n.agyHooksOptedOut() {
		t.Error("uninstall left no opt-out")
	}
	n.ensureAgyHooks()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "missing" {
		t.Errorf("the node put the entries back: %q", st)
	}
}

// Starting an agy work agent installs Persona's agy-hooks even if agy was not present when the node started,
// while honoring an explicit opt-out (#13950).
func TestAgyStartEnsuresAgyHooksBeforeLaunch(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir()) // agy not on daemon PATH, data dir absent
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})

	file := n.agyHooksFile()
	if _, err := os.Stat(file); err == nil {
		t.Fatal("hooks already existed before start")
	}
	var hooksAtLaunch string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(c.String(), "HERDR_AGENT=agy") {
			hooksAtLaunch, _ = agyHooksState(file, mustWanted(t, n))
			cancel()
		}
	})
	_, _ = n.startWorkAgent(ctx, n.hosts.Get(host.Herdr).(*herdrHost), home, agyAgent, agyAgent, "", "", "", "do it", "w1", "")
	if hooksAtLaunch != "installed" {
		t.Fatalf("agy-hooks state when agy launched = %q, want installed", hooksAtLaunch)
	}

	// Opt-out file prevents re-installing hooks on subsequent launches.
	if _, err := uninstallAgyHooks(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.dir, agyHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.ensureAgyHooksForLaunch()
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "missing" {
		t.Errorf("opted-out node rewrote hooks on launch: %q", st)
	}
}

// Recording an agy pane's resume command also ensures Persona's agy-hooks are installed (#13950).
func TestAgyHoldResumeEnsuresAgyHooks(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	t.Setenv("PATH", t.TempDir())
	f.reply("pane.report_agent", map[string]any{})
	file := n.agyHooksFile()
	n.holdResume(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), "w1:p2", "agy-w1-p2", claudeLaunch{Agent: agyAgent, Launcher: agyAgent})
	if st, _ := agyHooksState(file, mustWanted(t, n)); st != "installed" {
		t.Fatalf("agy-hooks state after holdResume = %q, want installed", st)
	}
}

func mustWanted(t *testing.T, n *Node) json.RawMessage {
	t.Helper()
	w, err := agyHooksWanted(n.bin, n.dir, n.home)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestCheckAgyHooksLines(t *testing.T) {
	root := t.TempDir()
	opts := DoctorOptions{Dir: filepath.Join(root, "node"), Bin: "/opt/personad", AgyHooksFile: filepath.Join(root, "config", "hooks.json")}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if c := checkAgyHooks(opts); c.Status != DoctorWarn || c.Hint == "" {
		t.Errorf("missing: %+v", c)
	}
	opts.Fix = true
	if !fixAgyHooks(opts) {
		t.Fatal("--fix did not install")
	}
	if c := checkAgyHooks(opts); c.Status != DoctorOK {
		t.Errorf("installed: %+v", c)
	}
	opts.Bin = "/moved/personad"
	if c := checkAgyHooks(opts); c.Status != DoctorWarn {
		t.Errorf("stale: %+v", c)
	}
	if _, err := uninstallAgyHooks(opts.AgyHooksFile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, agyHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := checkAgyHooks(opts); c.Status != DoctorOK {
		t.Errorf("opted out: %+v", c)
	}
	if fixAgyHooks(opts) {
		t.Error("--fix put back what was removed on purpose")
	}
}

// The hook's own code against the node's real socket: an Orca pane's PreInvocation names its conversation, and the
// node reads it back, with the hook printing {} as agy needs.
func TestAgyHookOverTheSocket(t *testing.T) {
	home := launchKeyHome(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", filepath.Join(home, ".gemini", "antigravity-cli"))
	row := agyRow("orca:tab1:leaf1", "")
	n := &Node{home: home, hostAgents: map[string][]host.Agent{host.Orca: {row}}, agents: map[string]host.Agent{otherSession(row): row}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var out strings.Builder
	input := `{"conversationId":"` + hookConvA + `","transcriptPath":"` + filepath.Join(n.agyDataRoot(), "brain", hookConvA, ".system_generated", "logs", "transcript.jsonl") + `","extra":true}`
	env := map[string]string{nodeclient.OrcaPaneEnv: "tab1:leaf1"}
	nodeclient.RunAgyHook(ctx, []string{"PreInvocation"}, strings.NewReader(input), &out, func(k string) string { return env[k] })
	if out.String() != "{}\n" {
		t.Errorf("hook printed %q", out.String())
	}
	if got := n.agyReported(row); got != hookConvA {
		t.Errorf("node's conversation = %q", got)
	}
	env["ANTIGRAVITY_LS_ADDRESS"] = "[::1]:12345"
	for _, event := range []string{"SessionStart", "PostToolUse"} {
		nodeclient.RunAgyHook(ctx, []string{event}, strings.NewReader(input), &out, func(k string) string {
			if k == "ANTIGRAVITY_CSRF_TOKEN" {
				t.Error("hook read CSRF credential")
			}
			return env[k]
		})
		n.mu.Lock()
		report := n.agyReports[row.PaneID]
		n.mu.Unlock()
		if report.event != "SessionStart" || report.loopbackAddr != "[::1]:12345" || report.pid != os.Getppid() {
			t.Fatalf("%s metadata: %+v", event, report)
		}
		delete(env, "ANTIGRAVITY_LS_ADDRESS") // later hooks preserve SessionStart's endpoint
	}
}

func TestAgyHookSubagentPreservesParentReport(t *testing.T) {
	const parentID, subA, subB = hookConvA, "aaaaaaaa-6666-4444-8555-666666666661", "aaaaaaaa-6666-4444-8555-666666666662"
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {agyRow("w1:p1", parentID)}})
	root := n.agyDataRoot()
	agyTestFile(t, root, parentID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Main"}`+"\n")
	agyTestFile(t, root, subA, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=`+parentID+`"}`+"\n")
	send := func(rep nodeclient.AgyReport) agyHookReport {
		in, _ := json.Marshal(rep)
		if r := n.agyHookKind(sockRequest{Pane: "w1:p1", Input: in}); r["ok"] != true {
			t.Fatalf("hook %s refused: %+v", rep.Event, r)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.agyReports["w1:p1"]
	}
	clearReport := func() { n.mu.Lock(); delete(n.agyReports, "w1:p1"); n.mu.Unlock() }
	send(nodeclient.AgyReport{Event: "PreInvocation", Conversation: parentID, PromptDigest: "d-main", InvocationSteps: 12, LoopbackAddr: "127.0.0.1:43210", PID: 1001})
	for _, ev := range []string{"PreInvocation", "PostToolUse", "Stop"} {
		got := send(nodeclient.AgyReport{Event: ev, Conversation: subA, PromptDigest: "d-sub", Settled: true, LoopbackAddr: "127.0.0.1:54321", PID: 2002})
		if got.conversation != parentID || got.event != "PreInvocation" || got.promptDigest != "d-main" || got.invocationSteps != 12 || got.settled || got.pid != 1001 {
			t.Fatalf("subagent %s clobbered parent report: %+v", ev, got)
		}
	}
	clearReport()
	if seeded := send(nodeclient.AgyReport{Event: "Stop", Conversation: subA, PromptDigest: "d-sub", Settled: true}); seeded.conversation != parentID || seeded.event != "PostToolUse" || seeded.settled || seeded.promptDigest != "" {
		t.Fatalf("cold subagent seed = %+v", seeded)
	}
	clearReport()
	n.hookReport("w1:p1", "PreInvocation", subB)
	agyTestFile(t, root, subB, `{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"[Message] sender=`+parentID+`"}`+"\n")
	if upgraded := send(nodeclient.AgyReport{Event: "PostToolUse", Conversation: subB}); upgraded.conversation != parentID || upgraded.settled {
		t.Fatalf("launch-race subB did not upgrade: %+v", upgraded)
	}
}

func TestAgyScanRootsScansWhenHerdrAndHookDiffer(t *testing.T) {
	n := agyNode(t, map[string][]host.Agent{host.Herdr: {agyRow("w1:p1", hookConvA)}})
	n.hookReport("w1:p1", "PreInvocation", hookConvB)
	altRoot := filepath.Join(t.TempDir(), "alt-root", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(altRoot, "brain", hookConvB), 0o700); err != nil {
		t.Fatal(err)
	}
	origPaneRoots, scans := agyPaneRoots, 0
	agyPaneRoots = func(_ *Node, _ context.Context, pane string) []string {
		if pane != "w1:p1" {
			return nil
		}
		scans++
		return []string{altRoot}
	}
	t.Cleanup(func() { agyPaneRoots = origPaneRoots })
	if !n.agyScanRoots() || scans != 1 || n.agyRootKnownFor(hookConvB) != altRoot {
		t.Fatalf("agyScanRoots failed: scans=%d root=%q want=%q", scans, n.agyRootKnownFor(hookConvB), altRoot)
	}
}
