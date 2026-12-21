package orca

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The process trees as a Mac shows them (2026-11-06): an agent in an Orca pane sits under Orca's terminal host, which
// has no pane key; one inside a tmux started from that pane sits under the tmux server, which inherited the key.
const nestedPtyPSTree = `
    1     0 ??
26485     1 ??
30044 26485 ttys001
30046 30044 ttys001
30058 30046 ttys001
30059 30058 ttys001
22651     1 ??
22656 22651 ttys004
22658 22656 ttys004
22675 22658 ttys004
40000 30059 ttys009
40001 40000 ttys009
`

// A pty made inside the pane (tmux, zellij, screen, script, a node-pty in an MCP server…) is not the pane: its
// processes inherited the pane key and are each "in front" of that pty while the pane may show a shell. Counted as
// the pane's, tmux's `claude -p` workers took the pane from the claude that started them (#5463); a message would go
// to the pane's shell as a command once claude had left it. Told by the pty's owner, not by a variable: Orca's own
// agent teams set TMUX in a real pane, and it stays the pane's.
func TestOrcaNestedPtysAreNotThePanes(t *testing.T) {
	tree := ParsePSTree(nestedPtyPSTree)
	if q := PtyOwner(tree, 30059); q != 26485 {
		t.Errorf("owner of the pane's claude: %d, want Orca's terminal host 26485", q)
	}
	if q := PtyOwner(tree, 22675); q != 22651 {
		t.Errorf("owner of tmux's claude: %d, want the tmux server 22651", q)
	}
	if q := PtyOwner(tree, 99999); q != 0 {
		t.Errorf("an unknown process has owner %d", q)
	}
	cands := ParsePSArgs(strings.Join([]string{
		"30059 S+   04:00:00 claude --resume 3029711c",
		"22675 S+   00:05:00 claude -p do-triage-a",
		"40001 S+   00:01:00 claude", // under `script` run by the pane's claude: its own pty
	}, "\n"), time.Now())
	owners := map[int]int{}
	for pid := range cands {
		owners[pid] = PtyOwner(tree, pid)
	}
	env := strings.Join([]string{
		"30059 claude --resume 3029711c ORCA_PANE_KEY=tab1:leaf1 TMUX=/tmp/orca-claude-agent-teams/t1,0,1",
		"22675 claude -p do-triage-a TMUX=/private/tmp/tmux-501/default,22651,0 ORCA_PANE_KEY=tab1:leaf1",
		"40001 claude ORCA_PANE_KEY=tab1:leaf1",
		"26485 orca-terminal-host HOME=/Users/u",
		"22651 tmux HOME=/Users/u ORCA_PANE_KEY=tab1:leaf1",
		"40000 node pty-host.js HOME=/Users/u ORCA_PANE_KEY=tab1:leaf1",
	}, "\n")
	got := ParsePSEnv(env, cands, owners)
	if ps := got["tab1:leaf1"]; len(ps) != 1 || ps[0].pid != 30059 {
		t.Fatalf("the pane's processes: %+v, want only the claude of the pane's own pty", ps)
	}
	// An owner whose environment ps cannot show (Apple's own binaries: /usr/bin/script, screen) may carry the key:
	// not taken. Here the pane's own owner is shown without its environment.
	noEnv := strings.Replace(env, "26485 orca-terminal-host HOME=/Users/u", "26485 /usr/bin/script", 1)
	if ps := ParsePSEnv(noEnv, cands, owners)["tab1:leaf1"]; len(ps) != 0 {
		t.Errorf("taken with an owner whose environment is unknown: %+v", ps)
	}
	delete(owners, 30059) // its owner is unknown (the chain broke): not taken as the pane's
	if ps := ParsePSEnv(env, cands, owners)["tab1:leaf1"]; len(ps) != 0 {
		t.Errorf("taken without a known owner: %+v", ps)
	}
}

// The process scan keeps the claude / codex processes in front (not suspended, not in the background), only the pane
// key out of their environment (never the hook token), skips agents inside a herdr / herdr-core nested in an Orca
// terminal, finds claude and codex under node too, falls back on ORCA_AGENT_PANE, and lists claude first.
func TestOrcaProcessParsing(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	args := strings.Join([]string{
		"  101 S+   01:00 /usr/local/bin/claude --resume x",
		"  102 S+   1-02:03:04 node /opt/lib/node_modules/@anthropic-ai/claude-code/cli.js",
		"  103 R+   00:05 /opt/bin/codex",
		"  104 Ss+  00:05 -zsh",
		"  105 T+   00:09 /usr/local/bin/claude", // suspended (ctrl+z)
		"  106 S    00:09 /usr/local/bin/claude", // in the background (claude -p … &)
		"  107 S+   00:09 /usr/local/bin/claude", // inside a herdr nested in the Orca terminal
		"  108 S+   00:09 /usr/local/bin/claude", // inside herdr-core
		"  100 S+   00:30 node /opt/lib/node_modules/@openai/codex/bin/codex.js",
		"garbage",
	}, "\n")
	cands := ParsePSArgs(args, now)
	if _, ok := cands[105]; ok {
		t.Error("a suspended claude counts")
	}
	if _, ok := cands[106]; ok {
		t.Error("a background claude counts")
	}
	if p := cands[102]; p.start != now.Add(-(26*time.Hour + 3*time.Minute + 4*time.Second)) {
		t.Errorf("start %v", p.start)
	}
	env := strings.Join([]string{
		"  101 /usr/local/bin/claude --resume x TERM=xterm ORCA_AGENT_HOOK_TOKEN=secret ORCA_PANE_KEY=tab1:leaf1 HOME=/h",
		"  102 node /opt/lib/node_modules/@anthropic-ai/claude-code/cli.js ORCA_AGENT_PANE=tab2:leaf2",
		"  103 /opt/bin/codex ORCA_PANE_KEY=tab1:leaf1",
		"  107 /usr/local/bin/claude ORCA_PANE_KEY=tab5:leaf5 HERDR_PANE_ID=w1:p1",
		"  108 /usr/local/bin/claude ORCA_PANE_KEY=tab5:leaf5 HC_TERMINAL_ID=t3",
		"  100 node /opt/lib/node_modules/@openai/codex/bin/codex.js ORCA_PANE_KEY=tab4:leaf4",
		"  999 /usr/local/bin/claude ORCA_PANE_KEY=tab9:leaf9", // not a candidate
	}, "\n")
	got := ParsePSEnv(env, cands, nil) // the pty owners: TestOrcaNestedPtysAreNotThePanes
	pids := map[string][]int{}
	for pane, ps := range got {
		for _, p := range ps {
			pids[pane] = append(pids[pane], p.pid)
		}
	}
	want := map[string][]int{"tab1:leaf1": {101, 103}, "tab2:leaf2": {102}, "tab4:leaf4": {100}}
	if fmt.Sprint(pids) != fmt.Sprint(want) {
		t.Errorf("parsed %v\nwant %v", pids, want)
	}
	if strings.Contains(fmt.Sprintf("%+v", got), "secret") {
		t.Error("the hook token was kept")
	}
	for stat, front := range map[string]bool{
		"42 (claude) S 1 42 42 34816 42 4194304":      true,
		"42 (claude code) S 1 42 42 34816 77 4194304": false, // background: another group has the terminal
		"42 (claude) T 1 42 42 34816 42 4194304":      false, // stopped
	} {
		if ProcInFront(stat) != front {
			t.Errorf("procInFront(%q) = %v", stat, !front)
		}
	}
	for s, want := range map[string]time.Duration{"00:05": 5 * time.Second, "01:02:03": time.Hour + 2*time.Minute + 3*time.Second,
		"2-00:00:01": 48*time.Hour + time.Second} {
		if d, ok := ParseEtime(s); !ok || d != want {
			t.Errorf("parseEtime(%q) = %v", s, d)
		}
	}
}
