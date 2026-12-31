package sessionops_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// A process of the assistant's knows the information categories of its conversation from PERSONA_CATEGORIES: sorted
// names, "" for a general one, and no variable at all while they are not known, which counts as the strictest.
const (
	general   = ""
	unknownIn = "not set"
)

// env is what the process was started with, unknownIn for a variable it does not have.
func (l launched) env(name string) string {
	for _, kv := range slices.Backward(l.Env) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return unknownIn
}

func (r *cliRun) categories() string { return r.env("PERSONA_CATEGORIES") }

// prepares is the manager preparing a directory of the assistant's; categories nil is a manager that knows none.
func (n *testNode) prepares(dir string, categories []string) string {
	n.t.Helper()
	params := map[string]any{"dir": dir, "claude_md": "# Example"}
	if categories != nil {
		params["categories"] = categories
	}
	n.must("assistant.prepare", params)
	return filepath.Join(os.Getenv("HOME"), dir)
}

func quietSkills(t *testing.T) {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
}

// talks is a conversation of the assistant's on a fake CLI, whose turns end at once unless they are held.
type talks struct {
	*testNode
	launcher string
	cli      *cli
	claude   *claudeCLI // nil on another agent
	id, dir  string
	ends     func() // ends the turn that runs
	turns    func() int
	always   map[string]any // what each message says beside its words
}

func (n *testNode) talk(launcher, dir string) *talks {
	n.t.Helper()
	c := &talks{testNode: n, launcher: launcher, dir: dir}
	switch launcher {
	case "claude", "interactive claude":
		c.launcher = "claude"
		install := n.installClaude
		if launcher != "claude" {
			install, c.always = n.installInteractiveClaude, map[string]any{"claude_interactive": true}
		}
		claude := install(func(*cliRun, string) {})
		c.cli, c.claude, c.ends = claude.cli, claude, func() { claude.last().answers("ok") }
		c.turns = func() int {
			total := 0
			for _, run := range claude.all() {
				total += len(run.users())
			}
			return total
		}
	case "codex":
		codex := n.installCodex()
		path := writeRollout(n.t, n.codexHome, codexThread, dir)
		thread := threadAt(path)
		codex.finds("thread/start", thread)
		codex.finds("thread/resume", thread)
		c.cli, c.ends = codex.cli, func() {
			var turn struct{ ThreadID string }
			turns := codex.got("turn/start")
			_ = json.Unmarshal([]byte(turns[len(turns)-1]), &turn)
			codex.tells("turn/completed", map[string]any{"threadId": turn.ThreadID, "turn": map[string]any{"id": "turn-1", "status": "completed"}})
		}
		c.turns = func() int { return len(codex.got("turn/start")) }
	}
	return c
}

func (c *talks) sends(text string, more map[string]any) reply {
	params := map[string]any{"launcher": c.launcher, "cwd": c.dir, "text": text, "origin_known": true}
	maps.Copy(params, c.always)
	maps.Copy(params, more)
	return c.ask("assistant.send", c.id, params)
}

// begins sends a message and returns the process that runs its turn.
func (c *talks) begins(text string, more map[string]any) *cliRun {
	c.t.Helper()
	before := c.turns()
	c.id = startAssistantReplyOf(c.t, c.sends(text, more)).SessionID
	c.until("the turn of "+text, func() bool { return c.turns() == before+1 })
	return c.cli.last()
}

// says is begins, until the turn ended.
func (c *talks) says(text string, more map[string]any) *cliRun {
	c.t.Helper()
	run := c.begins(text, more)
	c.rests()
	return run
}

func (c *talks) rests() {
	c.t.Helper()
	c.ends()
	c.until("the turn's end", func() bool { s := c.row(c.id).Status; return s == proto.StatusDone || s == proto.StatusIdle })
}

func tagged(categories ...string) map[string]any {
	return map[string]any{"categories": append([]string{}, categories...)}
}

var untagged = map[string]any{"categories_unknown": true}

// The directory the manager prepared has categories for the conversations in it. Names are sorted and told once; a
// manager that says none, and a name that is no category, leave them unknown, also when the node itself was started with
// the variable.
func TestCategoriesOfADirectory(t *testing.T) {
	quietSkills(t)
	t.Setenv("PERSONA_CATEGORIES", "")
	for _, c := range []struct {
		name, dir string
		tags      []string
		want      string
	}{
		{"general", ".persona/assistant", []string{}, general},
		{"one", ".persona/health", []string{"health"}, "health"},
		{"several", ".persona/tracks/qa-mix", []string{"finance", "emotion", "finance", "legal_id"}, "emotion,finance,legal_id"},
		{"older manager", ".persona/assistant", nil, unknownIn},
		{"no name", ".persona/assistant", []string{"Bad Cat"}, unknownIn},
		{"a line break", ".persona/assistant", []string{"health", "qa\nX=1"}, unknownIn},
		{"empty", ".persona/assistant", []string{""}, unknownIn},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			if got := n.talk("claude", n.prepares(c.dir, c.tags)).says("hello", nil).categories(); got != c.want {
				t.Fatalf("PERSONA_CATEGORIES = %q, want %q", got, c.want)
			}
		})
	}
}

// Each message says the categories of its conversation, which go before its directory's. A process at rest is replaced
// when it lacks some of them, or they are not known any more. One that has more than it needs is kept.
func TestCategoriesOfAConversation(t *testing.T) {
	quietSkills(t)
	for _, launcher := range []string{"claude", "interactive claude", "codex"} {
		t.Run(launcher, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.talk(launcher, n.prepares(".persona/assistant", []string{}))
			var last *cliRun
			for _, step := range []struct {
				text string
				more map[string]any
				anew bool
				want string
			}{
				{"first", nil, true, general},
				{"still general", tagged(), false, general},
				{"sensitive", tagged("finance", "emotion"), true, "emotion,finance"},
				{"an older manager says nothing", nil, false, "emotion,finance"},
				{"the same", tagged("emotion", "finance"), false, "emotion,finance"},
				{"the user took one away", tagged("finance"), false, "emotion,finance"},
				{"one it lacks", tagged("finance", "health"), true, "finance,health"},
				{"not tagged yet", untagged, true, unknownIn},
				{"tagged in time", tagged(), false, unknownIn},
				{"unknown covers every one", tagged("emotion", "finance"), false, unknownIn},
				{"no name", tagged("finance", "BAD"), false, unknownIn},
			} {
				run := c.says(step.text, step.more)
				if (run != last) != step.anew {
					t.Fatalf("%s: a new process %v, want %v", step.text, run != last, step.anew)
				}
				if got := run.categories(); got != step.want {
					t.Fatalf("%s: PERSONA_CATEGORIES = %q, want %q", step.text, got, step.want)
				}
				last = run
			}
			other := *c
			other.id = ""
			if launcher != "codex" { // the fake Codex has one thread
				if got := other.says("another conversation in the directory", nil).categories(); got != general {
					t.Fatalf("the other conversation: PERSONA_CATEGORIES = %q, want the directory's", got)
				}
			}
		})
	}
}

// A process that works is not replaced: the message that needs stricter categories is refused and goes nowhere, and the
// work goes on. One that already runs with none known takes every message.
func TestCategoriesOfAConversationAtWork(t *testing.T) {
	quietSkills(t)
	refuses := func(t *testing.T, c *talks, run *cliRun) {
		t.Helper()
		before := c.turns()
		for _, more := range []map[string]any{untagged, tagged("emotion", "finance")} {
			refusedWith(t, c.sends("stricter", more), assistantwire.CodeConversationBusy)
		}
		select {
		case <-run.ended:
			t.Fatal("the process at work was ended")
		default:
		}
		if c.cli.last() != run || c.turns() != before || len(run.read("stricter")) != 0 {
			t.Fatal("the refused message replaced or reached the process at work")
		}
	}
	for _, launcher := range []string{"claude", "interactive claude", "codex"} {
		t.Run(launcher+" in a turn", func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.talk(launcher, n.prepares(".persona/assistant", []string{}))
			run := c.begins("start", nil)
			refuses(t, c, run)
			c.rests()
			if next := c.says("once it rests", untagged); next == run || next.categories() != unknownIn {
				t.Fatalf("at rest: a new process %v with PERSONA_CATEGORIES = %q", next != run, next.categories())
			}
		})
	}
	t.Run("compacting", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
		run := c.says("start", nil)
		read(t, n.ask(compactAssistant, c.id, nil), done)
		n.until("the compaction", func() bool { return n.row(c.id).Compaction.Running() })
		refuses(t, c, run)
	})
	tasks := func(run *cliRun, running ...map[string]any) {
		run.says(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]map[string]any{}, running...)})
	}
	build := map[string]any{"task_id": "bg", "task_type": "local_bash", "description": "build"}
	t.Run("a background task", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
		run := c.says("start", nil)
		tasks(run, build)
		n.until("the background task", func() bool { return len(n.row(c.id).Background) == 1 })
		refuses(t, c, run)

		// Once its hook said that each of its commands reads them anew, the message goes in and they are changed for it.
		file := run.env(nodeclient.CategoriesFileEnv)
		start, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": c.id, "source": "startup", "cwd": c.dir})
		run.asks(n, nodeclient.Request{Kind: "hook", Input: start, Attempt: nodeclient.NewAttempt(), CategoriesFile: file})
		if next := c.says("stricter", tagged("emotion", "finance")); next != run {
			t.Fatal("the process with the task was replaced")
		}
		if now, err := os.ReadFile(file); err != nil || string(now) != "emotion,finance\n" {
			t.Fatalf("its commands read %q: %v", now, err)
		}
		tasks(run)
		n.until("the process to be let go", func() bool { return gone(run) })
		if next := c.says("afterwards", tagged("emotion", "finance")); next == run || next.categories() != "emotion,finance" {
			t.Fatalf("after the task: a new process %v with PERSONA_CATEGORIES = %q", next != run, next.categories())
		}
	})
	for _, launcher := range []string{"claude", "interactive claude"} {
		t.Run(launcher+" with a task that is over", func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.talk(launcher, n.prepares(".persona/assistant", []string{}))
			run := c.says("start", nil)
			tasks(run, build) // the last the node heard, though none runs any more: Claude Code says so when it is asked
			n.until("the background task", func() bool { return len(n.row(c.id).Background) == 1 })
			c.claude.control = func(request map[string]any) (map[string]any, string) {
				if request["subtype"] == "initialize" {
					tasks(run)
				}
				return nil, ""
			}
			if next := c.says("stricter", tagged("emotion", "finance")); next == run || next.categories() != "emotion,finance" {
				t.Fatalf("a new process %v with PERSONA_CATEGORIES = %q", next != run, next.categories())
			}
		})
	}
	t.Run("none known already", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.talk("claude", n.prepares(".persona/assistant", nil))
		run := c.begins("start", nil)
		if run.categories() != unknownIn {
			t.Fatalf("PERSONA_CATEGORIES = %q before any are known", run.categories())
		}
		if next := c.begins("while it works", tagged()); next != run {
			t.Fatal("the process at work was replaced")
		}
		c.rests()
		if next := c.says("at rest", tagged()); next != run || next.categories() != unknownIn {
			t.Fatal("knowing more of the categories needs no new process")
		}
	})
}

// warms has the node keep a process ready, and returns it.
func (c *talks) warms(more map[string]any) *cliRun {
	c.t.Helper()
	before := len(c.cli.all())
	params := map[string]any{"launcher": c.launcher, "cwd": c.dir}
	maps.Copy(params, more)
	c.must("assistant.warm", params)
	c.until("the process kept ready", func() bool { return len(c.cli.all()) == before+1 })
	return c.cli.last()
}

func gone(run *cliRun) bool {
	select {
	case <-run.ended:
		return true
	default:
		return false
	}
}

// asksFirst is a message to a conversation that does not run without asking, which the process kept ready cannot.
var asksFirst = map[string]any{"permission_mode": proto.ModeDefault, "permission_mode_explicit": true}

// The process kept ready runs the next conversation when it was started as that one needs. Started before its directory
// was prepared, or before the categories there changed, it is replaced.
func TestSpareRunsTheNextConversation(t *testing.T) {
	quietSkills(t)
	for _, launcher := range []string{"claude", "codex"} {
		t.Run(launcher, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.talk(launcher, startAssistantDir())
			early := c.warms(nil)
			if got := early.categories(); got != unknownIn {
				t.Fatalf("before the directory was prepared: PERSONA_CATEGORIES = %q", got)
			}
			n.prepares(".persona/assistant", []string{})
			second := c.warms(nil)
			if got := second.categories(); got != general {
				t.Fatalf("once it was prepared: PERSONA_CATEGORIES = %q", got)
			}
			n.until("the first one's end", func() bool { return gone(early) })
			n.prepares(".persona/assistant", []string{"health"})
			third := c.warms(nil)
			if got := third.categories(); got != "health" {
				t.Fatalf("once its categories changed: PERSONA_CATEGORIES = %q", got)
			}
			n.until("the second one's end", func() bool { return gone(second) })
			if run := c.says("hello", asksFirst); run != third {
				t.Fatal("the conversation did not take the process kept ready for it")
			}
		})
	}
	t.Run("stale when the conversation starts", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
		stale := c.warms(nil)
		n.prepares(".persona/assistant", []string{"health"})
		if run := c.says("hello", nil); run == stale || run.categories() != "health" {
			t.Fatalf("the conversation runs with PERSONA_CATEGORIES = %q on the stale process: %v", run.categories(), run == stale)
		}
	})
}

// A process kept ready with another write boundary than the main conversation's is not taken for it, whether the
// boundary was turned on since or off.
func TestSpareWithAnotherWriteBoundary(t *testing.T) {
	quietSkills(t)
	main := map[string]any{"is_main": true}
	maps.Copy(main, asksFirst)
	for _, launcher := range []string{"claude", "codex"} {
		for _, c := range []struct {
			name        string
			before, now proto.AssistantWriteMode
		}{
			{"turned on", proto.AssistantWriteOff, proto.AssistantWriteEnforce},
			{"turned off", proto.AssistantWriteEnforce, proto.AssistantWriteOff},
			{"as it was", proto.AssistantWriteEnforce, proto.AssistantWriteEnforce},
		} {
			t.Run(launcher+", "+c.name, func(t *testing.T) {
				n := startNode(t, nil)
				n.configure()
				n.boundary(proto.AssistantWriteBoundary{Mode: c.before})
				talk := n.talk(launcher, n.prepares(".persona/assistant", []string{}))
				spare := talk.warms(main)
				n.boundary(proto.AssistantWriteBoundary{Mode: c.now})
				if run := talk.says("hello", main); (run == spare) != (c.before == c.now) {
					t.Fatalf("the main conversation took the process kept ready: %v", run == spare)
				}
			})
		}
	}
}
