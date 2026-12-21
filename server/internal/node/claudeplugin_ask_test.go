//go:build !node_shard || node_claude

package node

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

const askPlugin = "persona@persona"

// askScreen is Claude Code's question about a plugin installed while the session was open, as its question picker
// draws it (the layout of claude-2.1.316-questions-single-100.txt: the header chip, the question, the numbered
// choices, "Chat about this" under the rule), with question and body as given and the cursor on choice cursor.
func askScreen(question, body string, cursor int, choices ...string) string {
	rule := strings.Repeat("─", 100)
	var b strings.Builder
	b.WriteString("✻ Worked for 2m 3s\n\n" + rule + "\n ☐ Plugins\n\n" + question + "\n\n" + body + "\n\n")
	for i, c := range choices {
		mark := "  "
		if i+1 == cursor {
			mark = "❯ "
		}
		fmt.Fprintf(&b, "%s%d. %s\n", mark, i+1, c)
	}
	fmt.Fprintf(&b, "%s\n  %d. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel", rule, len(choices)+1)
	return b.String()
}

func theAsk() string {
	return askScreen("Turn on the plugin persona@persona?", pluginAskBody, 1, "Not now", "Turn it on")
}

// fakeAskKeeper is the resident keeper as the answer sees it: this build's plugin id and what Owns says for each
// config directory.
type fakeAskKeeper struct {
	mu     sync.Mutex
	id     string
	owned  map[string]bool
	asked  []string
	onOwns func()
}

func (k *fakeAskKeeper) PluginID() string { return k.id }

func (k *fakeAskKeeper) Owns(_ context.Context, id, dir string) (bool, string) {
	k.mu.Lock()
	k.asked = append(k.asked, id+" "+dir)
	ok, f := k.owned[dir] && id == k.id, k.onOwns
	k.mu.Unlock()
	if f != nil {
		f()
	}
	if !ok {
		return false, "not this build's plugin in " + dir
	}
	return true, ""
}

func (k *fakeAskKeeper) owns(dir string, ok bool) {
	k.mu.Lock()
	k.owned[dir] = ok
	k.mu.Unlock()
}

// askNode is a node with session sidA's claude (pid 4242) in herdr-core terminal t1, running with config directory
// profile, and a keeper that owns the plugin there.
func askNode(t *testing.T) (*Node, *fakeHC, *fakeAskKeeper, string) {
	t.Helper()
	n, hc := hcSession(t)
	profile := filepath.Join(n.home, "profiles", "work")
	n.cdirs = newClaudeDirs()
	n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{4242: {Cmd: true}} }
	k := &fakeAskKeeper{id: askPlugin, owned: map[string]bool{profile: true}}
	n.pluginAsks.keeper = k
	n.pluginAsks.configDir = func(pid int) (string, bool) { return profile, pid == 4242 }
	hc.setScreen("t1", theAsk())
	return n, hc, k, profile
}

// settled waits until no answer is under way in pane.
func settled(t *testing.T, n *Node, pane string) {
	t.Helper()
	eventually(t, "the answer settled", func() bool {
		n.pluginAsks.mu.Lock()
		defer n.pluginAsks.mu.Unlock()
		s := n.pluginAsks.panes[pane]
		return s != nil && !s.busy && !s.at.IsZero()
	})
}

const askPane = "herdr-core:t1"

// The question, this build's plugin from its own folder, a pane the node lists: "Turn it on" is pressed once, after the
// screen was read again; the same question is not pressed again at once.
func TestNodeAnswersPluginAsk(t *testing.T) {
	n, hc, k, profile := askNode(t)
	n.seePluginAsk(sidA, askPane, theAsk())
	settled(t, n, askPane)
	want := []string{call("terminal.read", map[string]any{"terminal": "t1", "lines": 0}),
		call("terminal.keys", map[string]any{"terminal": "t1", "keys": []string{"2"}})}
	assertTrace(t, hc.trace("terminal.read", "terminal.keys"), want)
	if !slices.Equal(k.asked, []string{askPlugin + " " + profile}) {
		t.Fatalf("owns asked %v", k.asked)
	}
	n.seePluginAsk(sidA, askPane, theAsk()) // declined before anything is read: nothing more to wait for
	assertTrace(t, hc.trace("terminal.read", "terminal.keys"), want)
}

// Anything that does not hold leaves the question for a person: nothing pressed.
func TestNodeLeavesPluginAskWhenUnsure(t *testing.T) {
	cases := map[string]func(t *testing.T, n *Node, hc *fakeHC, k *fakeAskKeeper, profile string) (id, text string){
		"not this build's plugin there": func(_ *testing.T, _ *Node, _ *fakeHC, k *fakeAskKeeper, profile string) (string, string) {
			k.owns(profile, false)
			return sidA, theAsk()
		},
		"another plugin's question": func(_ *testing.T, _ *Node, hc *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			other := askScreen("Turn on the plugin other@persona?", pluginAskBody, 1, "Not now", "Turn it on")
			hc.setScreen("t1", other)
			return sidA, other
		},
		"a session the node does not list": func(_ *testing.T, _ *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			return "0d000000-0000-4000-8000-0000000000ff", theAsk()
		},
		"on Claude's agents list": func(_ *testing.T, n *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			n.mu.Lock()
			n.onAgentsList = map[string]bool{sidA: true}
			n.mu.Unlock()
			return sidA, theAsk()
		},
		"only Persona-started sessions shown": func(_ *testing.T, n *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			n.personaStartedSessionsOnly.Store(true)
			return sidA, theAsk()
		},
		"no live claude runs it": func(_ *testing.T, n *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			n.cdirs.scan = func() map[int]procEnv { return nil }
			return sidA, theAsk()
		},
		"its config directory unknown": func(_ *testing.T, n *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			n.pluginAsks.configDir = func(int) (string, bool) { return "", false }
			return sidA, theAsk()
		},
		"the question changed before the answer": func(_ *testing.T, _ *Node, hc *fakeHC, k *fakeAskKeeper, _ string) (string, string) {
			k.onOwns = func() { hc.setScreen("t1", screenFixtureText("permission")) }
			return sidA, theAsk()
		},
		"a terminal the node does not read": func(_ *testing.T, n *Node, _ *fakeHC, _ *fakeAskKeeper, _ string) (string, string) {
			n.mu.Lock()
			a := n.agents[sidA]
			a.PaneID = "tmux:%3"
			n.agents[sidA] = a
			n.mu.Unlock()
			return sidA, theAsk()
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			n, hc, k, profile := askNode(t)
			id, text := setup(t, n, hc, k, profile)
			n.seePluginAsk(id, askPane, text)
			settled(t, n, askPane)
			if keys := hc.trace("terminal.keys"); len(keys) != 0 {
				t.Fatalf("pressed %v", keys)
			}
		})
	}
}

// A node that keeps no plugin (not the resident one) answers nothing.
func TestNoKeeperNoPluginAsk(t *testing.T) {
	n, hc, _, _ := askNode(t)
	n.pluginAsks.keeper = nil
	n.seePluginAsk(sidA, askPane, theAsk())
	n.lookForPluginAsk(sidA, host.Agent{Agent: "claude", PaneID: askPane})
	if tr := hc.trace("terminal.read", "terminal.keys"); len(tr) != 0 {
		t.Fatalf("calls %v", tr)
	}
}

// A pane its host calls blocked is read for the question alone, at most every paneDialogEvery.
func TestLookForPluginAskReadsBlockedPanes(t *testing.T) {
	n, hc, _, _ := askNode(t)
	a := host.Agent{Agent: "claude", PaneID: askPane}
	n.lookForPluginAsk(sidA, a)
	settled(t, n, askPane)
	if keys := hc.trace("terminal.keys"); len(keys) != 1 {
		t.Fatalf("keys %v", keys)
	}
	reads := len(hc.trace("terminal.read"))
	n.lookForPluginAsk(sidA, a)
	if got := len(hc.trace("terminal.read")); got != reads {
		t.Fatalf("read again within paneDialogEvery: %d reads, was %d", got, reads)
	}
	n.lookForPluginAsk(sidA, host.Agent{Agent: "codex", PaneID: askPane})
	n.lookForPluginAsk(sidA, host.Agent{Agent: "claude", PaneID: "tmux:%3"})
	if got := len(hc.trace("terminal.read")); got != reads {
		t.Fatalf("read a Codex pane or a terminal the node does not answer in: %d reads", got)
	}
}

// The keeper's InUse: the claude of a session the serving node answers for holds no install back; others do, and so
// does every one while no node serves.
func TestAnswersPluginAskFor(t *testing.T) {
	n, _, _, _ := askNode(t)
	if !n.answersPluginAskFor(4242) || n.answersPluginAskFor(4343) {
		t.Fatalf("4242 %v, 4343 %v", n.answersPluginAskFor(4242), n.answersPluginAskFor(4343))
	}
	saved := pluginAskNode.Load()
	t.Cleanup(func() { pluginAskNode.Bind(saved) })
	pluginAskNode.Bind(nil)
	if answersPluginAsk(4242) {
		t.Fatal("answered with no node serving")
	}
	pluginAskNode.Bind(n.answersPluginAskFor)
	if !answersPluginAsk(4242) {
		t.Fatal("the serving node's session")
	}
	n.mu.Lock()
	n.onAgentsList = map[string]bool{sidA: true}
	n.mu.Unlock()
	if answersPluginAsk(4242) {
		t.Fatal("a session on Claude's agents list, which the node does not answer in")
	}
}
