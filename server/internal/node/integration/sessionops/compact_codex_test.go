package sessionops_test

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// looping is an assistant conversation on a Codex whose window is 124,518 tokens, its first turn running.
type looping struct {
	*testNode
	codex *codexCLI
	id    string
}

func newLooping(t *testing.T, more map[string]any) *looping {
	t.Helper()
	n := startNode(t, nil)
	n.configure()
	l := &looping{testNode: n, codex: n.installCodex()}
	l.id = n.startCodex(l.codex, more)
	l.begins("turn-1")
	return l
}

func (l *looping) begins(turn string) {
	l.t.Helper()
	l.codex.tells("turn/started", map[string]any{"turn": map[string]any{"id": turn}})
}

// uses is a request of the turn that sent input tokens.
func (l *looping) uses(turn string, input int) {
	l.t.Helper()
	l.codex.tells("thread/tokenUsage/updated", map[string]any{"turnId": turn, "tokenUsage": map[string]any{"last": map[string]any{"inputTokens": input}, "modelContextWindow": 124518}})
}

// compacts is Codex compacting within the turn, and what the next request then sends.
func (l *looping) compacts(turn string, input int) {
	l.t.Helper()
	l.codex.tells("item/completed", map[string]any{"item": map[string]any{"type": "contextCompaction", "id": "cc"}})
	l.codex.tells("thread/compacted", map[string]any{"turnId": turn})
	l.uses(turn, 0)
	l.uses(turn, input)
}

// over ends the turn and returns the conversation's row then.
func (l *looping) over(turn, status string) proto.Session {
	l.t.Helper()
	l.codex.ends(turn, status)
	l.until("the turn's end", func() bool { return l.row(l.id).Status != proto.StatusWorking })
	return l.row(l.id)
}

// Compactions that make no room would go on forever: the second in a row stops the turn, once, and the user is told why
// in their language. It is theirs to act on: the node does not try another model.
func TestCompactCodexLoop(t *testing.T) {
	quietSkills(t)
	l := newLooping(t, nil)
	l.compacts("turn-1", 173247)
	l.compacts("turn-1", 170533)
	l.until("the turn to be stopped", func() bool { return l.codex.count("turn/interrupt") > 0 })
	row := l.over("turn-1", "interrupted")
	if want := i18n.T(i18n.Default, "node-codex-assistant.compaction_loop_stopped"); row.TurnError != want || row.TurnErrorKind != proto.TurnErrorUser {
		t.Fatalf("the turn ended with %q (%s), want %q", row.TurnError, row.TurnErrorKind, want)
	}
	if interrupts, turns := l.codex.count("turn/interrupt"), l.codex.count("turn/start"); interrupts != 1 || turns != 1 || len(l.codex.all()) != 1 {
		t.Fatalf("%d interrupts, %d turns, %d processes", interrupts, turns, len(l.codex.all()))
	}
}

// A compaction that makes room starts the count again, and so does a turn. A request that fills the window without a
// compaction before it is no loop.
func TestCompactCodexIsNoLoop(t *testing.T) {
	quietSkills(t)
	for _, c := range []struct {
		name string
		uses func(l *looping)
	}{
		{"room again", func(l *looping) {
			l.compacts("turn-1", 30000)
			l.compacts("turn-1", 120000)
			l.compacts("turn-1", 40000)
			l.compacts("turn-1", 118000)
		}},
		{"no compaction", func(l *looping) {
			for range 3 {
				l.uses("turn-1", 123000)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLooping(t, nil)
			c.uses(l)
			l.over("turn-1", "completed")
			l.codex.finds("turn/start", map[string]any{"turn": map[string]any{"id": "turn-2"}})
			if got := l.ask("assistant.send", l.id, map[string]any{"text": "go on", "origin_known": true}); got.result == "" {
				t.Fatalf("%+v", got)
			}
			l.until("the next turn", func() bool { return l.codex.count("turn/start") == 2 })
			l.begins("turn-2")
			l.compacts("turn-2", 119000)
			if row := l.over("turn-2", "interrupted"); row.TurnError != "" || l.codex.count("turn/interrupt") != 0 {
				t.Fatalf("taken for a loop: %q, %d interrupts", row.TurnError, l.codex.count("turn/interrupt"))
			}
		})
	}
}

// codexBoundary is a compaction in Codex's log, which does not say who asked for it.
func codexBoundary(id string) string {
	return `{"timestamp":"2026-01-01T00:00:04Z","type":"compacted","payload":{"message":""}}` + "\n" +
		`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction","id":"` + id + `"}}}`
}

// The history of a Codex conversation says which compaction Persona asked for on its own, and nothing of the others:
// that one alone, not a message with the same words, also after a restart, and not in another log.
func TestCompactCodexOrigin(t *testing.T) {
	quietSkills(t)
	for _, c := range []struct {
		name, origin string
		failed       bool
	}{
		{"automatic", "auto", false},
		{"manual", "manual", false},
		{"older request", "", false},
		{"unknown origin", "future", false},
		{"failed automatic", "auto", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			codex := n.installCodex()
			dir := startAssistantDir()
			log := writeRollout(t, n.codexHome, codexThread, dir)
			codex.finds("thread/start", threadAt(log))
			codex.finds("thread/resume", threadAt(log))
			appends := func(lines string) {
				t.Helper()
				f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString(lines + "\n"); err != nil {
					t.Fatal(err)
				}
				_ = f.Close()
			}
			id := n.startCodex(codex, nil)
			codex.ends("turn-1", "completed")
			n.until("the turn's end", func() bool { return n.row(id).Status != proto.StatusWorking })
			appends(codexBoundary("before"))
			read(t, n.ask(compactAssistant, id, map[string]any{"compact_origin": c.origin}), done)
			n.until("the compaction to be asked for", func() bool { return codex.count("thread/compact/start") == 1 })
			words, _ := json.Marshal(transcript.CompactedNotice)
			appends(`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"quoted","content":[{"type":"text","text":` + string(words) + `}]}}}`)
			codex.tells("turn/started", map[string]any{"turn": map[string]any{"id": "compact-turn"}})
			if c.failed {
				codex.tells("turn/completed", map[string]any{"turn": map[string]any{"id": "compact-turn", "status": "failed", "error": map[string]any{"message": "stream lost"}}})
				n.until("the compaction's failure", func() bool { return n.compaction(id).State == proto.CompactionFailed })
				appends(codexBoundary("requested"))
			} else {
				appends(codexBoundary("requested"))
				codex.tells("item/completed", map[string]any{"item": map[string]any{"type": "contextCompaction", "id": "requested"}})
				codex.tells("thread/compacted", map[string]any{"turnId": "compact-turn"})
				codex.ends("compact-turn", "completed")
				n.untilCompacted(id, proto.CompactionDone, "")
			}
			appends(codexBoundary("later-manual"))

			check := func(when string, limit int) {
				t.Helper()
				got := n.ask("session.items", id, map[string]any{"limit": limit})
				var page struct {
					Items []proto.Item `json:"items"`
				}
				if json.Unmarshal([]byte(got.result), &page) != nil {
					t.Fatalf("session.items: %+v", got)
				}
				var notices []string
				for _, it := range page.Items {
					who := "nobody"
					if it.Compact != nil {
						who = it.Compact.Trigger
					}
					if strings.Contains(it.Text, transcript.CompactedNotice) || it.Compact != nil {
						notices = append(notices, who)
					}
				}
				want := []string{"nobody", "nobody", "nobody", "nobody"} // before, the message, requested, later
				if c.origin == "auto" && !c.failed {
					want[2] = "auto"
				}
				if want = want[max(0, len(want)-limit):]; !slices.Equal(notices, want) {
					t.Fatalf("%s: %q, want %q in %s", when, notices, want, got.result)
				}
			}
			check("at first", 100)
			n.restart(throughTheHub(t))
			n.configure()
			check("after a restart", 100)
			check("the last two", 2)
			kept, _ := n.saved[id].(map[string]any)["automatic_compacts"].([]any)
			if (len(kept) == 1) != (c.origin == "auto" && !c.failed) {
				t.Fatalf("kept %v", kept)
			}
			writeRollout(t, n.codexHome, codexThread, dir)
			if err := os.Remove(log); err == nil { // another log of the same thread
				log = writeRollout(t, n.codexHome, codexThread, dir)
			}
			appends(codexBoundary("requested"))
			if got := n.triggers(id, nil); len(got) != 0 {
				t.Fatalf("another log: %q", got)
			}
		})
	}
}

// room is a meeting's conversation no process runs, with its transcript.
func (n *testNode) room(tools ...string) (string, *claudeCLI) {
	n.t.Helper()
	claude := n.installClaude(nil)
	id := n.guest("meeting", tools...)
	n.until("the room's first answer", func() bool { return n.row(id).Status == proto.StatusDone || n.row(id).Status == proto.StatusIdle })
	run := claude.last()
	n.must("session.close", map[string]any{"session_id": id})
	n.until("the room's process to end", func() bool { return gone(run) })
	return id, claude
}

// A meeting's room is compacted as it runs: started for it, it has the tools its record grants and no others, its own
// settings and none of the owner's setup. The manager, which compacts long meetings, does not have one started for that.
func TestCompactRoom(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	tools := []string{"meeting_lines", "meeting_earlier", "meeting_topics_set"}
	id, claude := n.room(tools...)
	first := claude.last()
	refusedWith(t, n.ask(compactAssistant, id, map[string]any{"only_running": true}), "not_running")
	if len(claude.all()) != 1 || n.compaction(id) != nil {
		t.Fatalf("%d processes, compaction %+v", len(claude.all()), n.compaction(id))
	}
	read(t, n.ask(compactAssistant, id, nil), done)
	n.untilCompacted(id, proto.CompactionRunning, "")
	n.until("its process", func() bool { return len(claude.all()) == 2 })
	run := claude.last()
	same := slices.Clone(first.Args)
	if i := slices.Index(same, "--session-id"); i >= 0 {
		same[i] = "--resume"
	}
	if !slices.Equal(run.Args, same) || run.flag("--resume") != id {
		t.Fatalf("started as\n%q\nwant\n%q", run.Args, same)
	}
	if !slices.Contains(run.Args, "--strict-mcp-config") || run.flag("--setting-sources") != "project" {
		t.Fatalf("the owner's setup is not kept out: %q", run.Args)
	}
	builtins, allowed := strings.Split(run.flag("--tools"), ","), strings.Split(run.flag("--allowedTools"), ",")
	for _, tool := range tools {
		if !slices.ContainsFunc(allowed, func(name string) bool { return strings.HasPrefix(name, "mcp__") && strings.HasSuffix(name, "__"+tool) }) {
			t.Errorf("it may not use %s: %q", tool, allowed)
		}
	}
	for _, name := range allowed {
		if !strings.HasPrefix(name, "mcp__") && !slices.Contains(builtins, name) {
			t.Errorf("it may use %s, which it is not given", name)
		}
	}
	for _, name := range append(builtins, allowed...) {
		if slices.Contains([]string{"Bash", "PowerShell", "Read", "Write", "Edit", "MultiEdit", "NotebookEdit", "Glob", "Grep", "LS", "Monitor", "Skill", "Agent"}, name) {
			t.Errorf("it may use %s", name)
		}
	}
}

// A guest conversation is Claude Code's. On a launcher that runs another agent by now it is not compacted, and nothing
// of it starts, by a message either.
func TestCompactGuestOnAnotherAgent(t *testing.T) {
	quietSkills(t)
	const room, guest = "7d4a3c1e-1111-4222-8333-444455556666", "8e5b4d2f-2222-4333-8444-555566667777"
	states := map[string]any{}
	n := startNodeWithPrep(t, nil, states, func(data string) {
		for id, state := range map[string]map[string]any{
			room:  {"cwd": data + "/guest-meeting/0f8fad5b-d9cb-469f-a165-70867728950e", "guest": []string{"meeting_lines"}, "guest_kind": "meeting"},
			guest: {"cwd": data + "/guest", "guest": []string{"lark_send"}},
		} {
			maps.Copy(state, map[string]any{"launcher": "codex", "origin_known": true})
			states[id] = state
			dir := state["cwd"].(string)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeClaudeTranscript(t, os.Getenv("HOME"), dir, id, claudeUserLine(dir, "x"))
		}
	})
	n.configure()
	codex := n.installCodex()
	for _, id := range []string{room, guest} {
		if got := n.ask(compactAssistant, id, nil); got.result != "" || !strings.Contains(got.message, "Claude Code") {
			t.Errorf("%s compacted: %+v", id, got)
		}
		if got := n.ask("session.send", id, map[string]any{"text": "more"}); got.result != "" {
			t.Errorf("%s started: %+v", id, got)
		}
		if n.compaction(id) != nil || len(codex.all()) != 0 {
			t.Errorf("%s: compaction %+v, %d processes", id, n.compaction(id), len(codex.all()))
		}
	}
}
