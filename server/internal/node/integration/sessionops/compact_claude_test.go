package sessionops_test

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// line is one line a CLI writes.
func line(s string) json.RawMessage { return json.RawMessage(s) }

const (
	emptyResult = `{"type":"result","subtype":"success","is_error":false,"result":""}`
	noBoundaryC = "没有压缩：对话太短，或者 Claude Code 没有执行 /compact"
)

// compaction is the compaction of the conversation the node last had the manager save.
func (n *testNode) compaction(id string) *proto.Compaction {
	n.t.Helper()
	raw, _ := json.Marshal(n.stored(id)["compaction"])
	var c *proto.Compaction
	if err := json.Unmarshal(raw, &c); err != nil {
		n.t.Fatal(err)
	}
	return c
}

func (n *testNode) untilCompacted(id, state, failure string) {
	n.t.Helper()
	defer func() {
		if n.t.Failed() {
			n.t.Logf("the compaction is %+v", n.compaction(id))
		}
	}()
	n.until("the compaction to be "+state+" with "+failure, func() bool {
		c := n.compaction(id)
		return c != nil && c.State == state && c.Error == failure && (c.FinishedAt != nil) == (state != proto.CompactionRunning)
	})
}

// What the user reads of a compaction is what Claude Code said of it, or a sentence in the language they asked in. The
// next compaction starts with none of it.
func TestCompactClaudeResult(t *testing.T) {
	const canceled = `{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"Compaction canceled."}]},"parent_tool_use_id":null,"local_command_source":"<local-command-stdout>Compaction canceled.</local-command-stdout>"}`
	const providerError = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["model unavailable"]}`
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", nil)
	compacts := func(t *testing.T, lang string, state, failure string, lines ...string) {
		t.Helper()
		before := len(run.read(`"/compact"`))
		read(t, n.ask(compactAssistant, c.id, map[string]any{"lang": lang}), done)
		n.untilCompacted(c.id, proto.CompactionRunning, "")
		n.until("/compact", func() bool { return len(run.read(`"/compact"`)) == before+1 })
		for _, l := range lines {
			run.says(line(l))
		}
		n.untilCompacted(c.id, state, failure)
	}
	for _, tc := range []struct {
		name, lang string
		lines      []string
		state      string
		text       string
	}{
		{"canceled", "", []string{canceled, emptyResult}, proto.CompactionFailed, "压缩已取消。请稍后再试。"},
		{"canceled in English", "en", []string{canceled, emptyResult}, proto.CompactionFailed, "Compaction was canceled. Try again in a moment."},
		{"canceled in Japanese", "ja", []string{canceled, emptyResult}, proto.CompactionFailed, "圧縮がキャンセルされました。しばらくしてからもう一度お試しください。"},
		{"unknown outcome", "", []string{emptyResult}, proto.CompactionFailed, noBoundaryC},
		{"real error", "", []string{providerError}, proto.CompactionFailed, "model unavailable"},
		{"real error after cancellation notice", "", []string{canceled, providerError}, proto.CompactionFailed, "model unavailable"},
		{"nonempty result after cancellation notice", "", []string{canceled, `{"type":"result","subtype":"success","is_error":false,"result":"Not enough messages to compact"}`}, proto.CompactionFailed, "Not enough messages to compact"},
		{"model text", "", []string{`{"type":"assistant","message":{"model":"example-model","content":[{"type":"text","text":"Compaction canceled."}]}}`, emptyResult}, proto.CompactionFailed, noBoundaryC},
		{"success", "", []string{`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":1234}}`, emptyResult}, proto.CompactionDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compacts(t, tc.lang, tc.state, tc.text, tc.lines...)
			compacts(t, tc.lang, proto.CompactionFailed, noBoundaryC, emptyResult)
		})
	}
}

// The user compacts any conversation of the assistant's, the main one or not. It is refused while the conversation
// answers or compacts, and is one /compact otherwise. It runs until the boundary comes or the turn ends without
// one. A compaction Claude Code makes on its own is not the user's.
func TestCompactClaude(t *testing.T) {
	quietSkills(t)
	for _, main := range []bool{true, false} {
		t.Run(map[bool]string{true: "main", false: "another"}[main], func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			c := n.talk("claude", startAssistantDir())
			run := c.begins("hello", map[string]any{"is_main": main})
			refusedWith(t, n.ask(compactAssistant, c.id, nil), "busy")
			c.rests()
			before := len(run.users())
			read(t, n.ask(compactAssistant, c.id, map[string]any{"only_running": true}), done)
			n.untilCompacted(c.id, proto.CompactionRunning, "")
			n.until("/compact", func() bool { return len(run.users()) == before+1 })
			if got := run.users()[before]; got != `{"message":{"content":"/compact","role":"user"},"type":"user"}` {
				t.Fatalf("sent %s", got)
			}
			if started := n.compaction(c.id); started.StartedAt.IsZero() {
				t.Fatalf("started %+v", started)
			}
			refusedWith(t, n.ask(compactAssistant, c.id, nil), "compacting")
			run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":180902,"post_tokens":9500}}`))
			run.says(line(`{"type":"result","subtype":"success"}`))
			n.untilCompacted(c.id, proto.CompactionDone, "")
			if got, _ := n.stored(c.id)["is_main"].(bool); got != main {
				t.Fatalf("is_main = %v after it", got)
			}
			if got := n.row(c.id).Compaction; got == nil || got.State != proto.CompactionDone {
				t.Fatalf("the list says %+v", got)
			}
			finished := n.compaction(c.id).FinishedAt
			run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto"}}`))
			c.says("go on", map[string]any{"is_main": main}) // the node read what came before its answer
			if got := n.compaction(c.id); got.State != proto.CompactionDone || !got.FinishedAt.Equal(*finished) {
				t.Fatalf("after an automatic one: %+v", got)
			}

			read(t, n.ask(compactAssistant, c.id, nil), done)
			n.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 2 })
			run.says(line(`{"type":"result","subtype":"success","is_error":false,"result":"Error: Not enough messages to compact."}`))
			n.untilCompacted(c.id, proto.CompactionFailed, "Error: Not enough messages to compact.")
			c.says("the conversation goes on", map[string]any{"is_main": main})
		})
	}
}

// boundaryLine is a compaction in Claude Code's transcript, which calls every one it was asked for manual.
func boundaryLine(id string) string {
	return `{"type":"system","subtype":"compact_boundary","uuid":"` + id + `","timestamp":"2026-01-01T00:00:00Z","compactMetadata":{"trigger":"manual","preTokens":180902}}`
}

// triggers is who asked for each compaction in the conversation's history, as the manager reads it.
func (n *testNode) triggers(id string, more map[string]any) []string {
	n.t.Helper()
	params := map[string]any{"limit": 100}
	for k, v := range more {
		params[k] = v
	}
	got := n.ask("session.items", id, params)
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if got.result == "" || json.Unmarshal([]byte(got.result), &page) != nil {
		n.t.Fatalf("session.items: %+v", got)
	}
	var out []string
	for _, it := range page.Items {
		if it.Compact != nil {
			if it.Compact.PreTokens != 0 && it.Compact.PreTokens != 180902 {
				n.t.Fatalf("a compaction from %d tokens", it.Compact.PreTokens)
			}
			out = append(out, it.Compact.Trigger)
		}
	}
	return out
}

// throughTheHub is the states as the hub gives them back: it keeps them in its database.
func throughTheHub(t *testing.T) func(map[string]any) {
	return func(saved map[string]any) {
		t.Helper()
		for id, state := range saved {
			raw, _ := json.Marshal(state)
			var kept db.NodeSession
			if err := json.Unmarshal(raw, &kept); err != nil {
				t.Fatal(err)
			}
			raw, _ = json.Marshal(kept)
			var back map[string]any
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatal(err)
			}
			saved[id] = back
		}
	}
}

// The history says which compaction Persona asked for on its own: the one that followed the request, no other, also
// after the node started anew, and not when the transcript is another one. Anything but "auto" is the user's.
func TestCompactClaudeOrigin(t *testing.T) {
	quietSkills(t)
	for _, origin := range []string{"auto", "", "manual", "future"} {
		t.Run("origin="+origin, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			dir, home := startAssistantDir(), os.Getenv("HOME")
			c := n.talk("claude", dir)
			run := c.says("hello", nil)
			writeClaudeTranscript(t, home, dir, c.id, claudeUserLine(dir, "hello"), boundaryLine("before"))
			read(t, n.ask(compactAssistant, c.id, map[string]any{"compact_origin": origin}), done)
			appendClaudeTranscript(t, home, dir, c.id, boundaryLine("requested"))
			run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":180902}}`))
			run.says(line(emptyResult))
			n.untilCompacted(c.id, proto.CompactionDone, "")
			appendClaudeTranscript(t, home, dir, c.id, boundaryLine("later-manual"))
			want := []string{"manual", "manual", "manual"}
			if origin == "auto" {
				want[1] = "auto"
			}
			check := func(when string) {
				t.Helper()
				if got := strings.Join(n.triggers(c.id, nil), " "); got != strings.Join(want, " ") {
					t.Fatalf("%s: %s, want %s", when, got, want)
				}
			}
			check("at first")
			n.restart(throughTheHub(t))
			n.configure()
			check("after a restart")
			writeClaudeTranscript(t, home, dir, c.id, claudeUserLine(dir, "hello"), boundaryLine("requested"))
			if got := n.triggers(c.id, nil); len(got) != 1 || got[0] != "manual" {
				t.Fatalf("another transcript: %s", got)
			}
		})
	}
}

// A compaction Persona asked for that failed leaves nothing for the next one, the user's.
func TestCompactClaudeOriginOfAFailedOne(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	dir, home := startAssistantDir(), os.Getenv("HOME")
	c := n.talk("claude", dir)
	run := c.says("hello", nil)
	writeClaudeTranscript(t, home, dir, c.id, claudeUserLine(dir, "hello"))
	read(t, n.ask(compactAssistant, c.id, map[string]any{"compact_origin": "auto"}), done)
	run.says(line(emptyResult))
	n.untilCompacted(c.id, proto.CompactionFailed, noBoundaryC)
	appendClaudeTranscript(t, home, dir, c.id, boundaryLine("later"))
	if got := n.triggers(c.id, nil); len(got) != 1 || got[0] != "manual" {
		t.Fatalf("the user's compaction reads %s", got)
	}
	if left, _ := n.stored(c.id)["automatic_compacts"].([]any); len(left) != 0 {
		t.Fatalf("the failed one is kept: %v", left)
	}
}

// managedClaude is a provider the manager set up on this computer, whose conversations run on the fake Claude.
func (n *testNode) managedClaude(launchers ...proto.ManagedLauncher) *claudeCLI {
	n.t.Helper()
	claude := n.installClaude(func(*cliRun, string) {})
	n.t.Setenv(managedRuns, "claude")
	n.must("launchers.managed", map[string]any{"launchers": launchers})
	return claude
}

// effortAfter ends the compaction the process was started for, sends the conversation a message on its own model, and is
// the effort the same process answers it at.
func (n *testNode) effortAfter(c *claudeCLI) string {
	n.t.Helper()
	run := n.started(c)
	run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual"}}`))
	run.says(line(emptyResult))
	n.untilCompacted(resting, proto.CompactionDone, "")
	if got := n.ask("assistant.send", resting, map[string]any{"text": "go on", "origin_known": true, "launcher": "gateway",
		"model": "example-model", "effort": "high", "model_fingerprint": "fp", "permission_mode": proto.ModeDefault, "permission_mode_explicit": true}); got.result == "" {
		n.t.Fatalf("assistant.send: %+v", got)
	}
	n.until("the message", func() bool { return len(c.last().read("go on")) > 0 })
	if c.last() != run {
		n.t.Fatal("the message went to another process")
	}
	set := run.read("effortLevel")
	if len(set) == 0 {
		return ""
	}
	var control struct {
		Request struct {
			Settings struct {
				Effort string `json:"effortLevel"`
			} `json:"settings"`
		} `json:"request"`
	}
	_ = json.Unmarshal([]byte(set[len(set)-1]), &control)
	return control.Request.Settings.Effort
}

// started is the first process the node starts of it.
func (n *testNode) started(c *claudeCLI) *cliRun {
	n.t.Helper()
	n.until("a process with a message", func() bool { return len(c.all()) > 0 && len(c.all()[0].users()) > 0 })
	return c.all()[0]
}

const resting = "0a0b0c0d-0000-4000-8000-000000000001"

// rested is a node with the conversation resting saved, whose transcript is on this computer and which no process runs.
func rested(t *testing.T, state map[string]any) *testNode {
	t.Helper()
	saved := map[string]any{resting: state}
	n := startNodeWithPrep(t, nil, saved, func(string) {
		dir := startAssistantDir()
		state["cwd"], state["origin_known"] = dir, true
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeClaudeTranscript(t, os.Getenv("HOME"), dir, resting, claudeUserLine(dir, "previous turn"))
	})
	return n
}

// A conversation no process runs is started to be compacted, on the window the manager says now, or on the one it had
// when the manager does not say.
func TestCompactClaudeStartedOnTheManagersWindow(t *testing.T) {
	quietSkills(t)
	const launcher = "compact-gateway"
	for _, tc := range []struct {
		name  string
		reply any
		want  int
	}{
		{"now", map[string]any{"launcher": launcher, "main_compact_window": 400_000, "origin_known": true, "is_main": true}, 400_000},
		{"an older manager", map[string]any{"launcher": launcher, "origin_known": true, "is_main": true}, 200_000},
		{"no answer", errAway, 200_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := rested(t, map[string]any{"launcher": launcher, "is_main": true, "main_compact_window": 200_000})
			n.answers = func(method string, _ json.RawMessage) (any, bool) { return tc.reply, method == "assistant.model" }
			n.configure()
			claude := n.managedClaude(proto.ManagedLauncher{Name: launcher, Model: "example-model"})
			read(t, n.ask(compactAssistant, resting, nil), done)
			n.untilCompacted(resting, proto.CompactionRunning, "")
			run := n.started(claude)
			if got := run.env("CLAUDE_CODE_AUTO_COMPACT_WINDOW"); got != strconv.Itoa(tc.want) || run.flag("--resume") != resting {
				t.Fatalf("window %s, want %d: %q", got, tc.want, run.Args)
			}
		})
	}
}

// What a conversation is started on to be compacted: its own model and effort when they are the engine's, and a
// provider whose secrets the node has to fetch first. Without them nothing starts and no compaction is recorded.
func TestCompactClaudeStartedOnItsModel(t *testing.T) {
	quietSkills(t)
	model := func(name, effort string) map[string]any {
		return map[string]any{"launcher": "gateway", "model": name, "model_effort": effort, "model_fingerprint": "fp", "app_mode": proto.ModeDefault, "app_mode_explicit": true}
	}
	for _, tc := range []struct {
		name          string
		state         map[string]any
		model, effort string
	}{
		{"its own", model("example-model", "high"), "example-model", "high"},
		{"not a model", model("not a valid model", "ultra"), "", ""},
		{"another engine's effort", model("example-model", "ultra"), "example-model", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := rested(t, tc.state)
			n.configure()
			claude := n.managedClaude(proto.ManagedLauncher{Name: "gateway", Model: "provider-model"})
			read(t, n.ask(compactAssistant, resting, nil), done)
			n.untilCompacted(resting, proto.CompactionRunning, "")
			run := n.started(claude)
			if model := run.flag("--model"); model != tc.model {
				t.Fatalf("started on %q, want %q: %q", model, tc.model, run.Args)
			}
			if tc.effort != "" && n.effortAfter(claude) != tc.effort {
				t.Fatalf("goes on at another effort than %q", tc.effort)
			}
		})
	}
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "its secrets fetched", true: "its secrets refused"}[refused], func(t *testing.T) {
			n := rested(t, model("example-model", "high"))
			pulls := 0
			n.answers = func(method string, _ json.RawMessage) (any, bool) {
				if method != "launchers.pull" {
					return nil, false
				}
				n.mu.Lock()
				defer n.mu.Unlock()
				pulls++
				if refused {
					return errors.New("the manager refused it"), true
				}
				return map[string]any{"launcher": proto.ManagedLauncher{Name: "gateway", BaseURL: "https://gw.example.com", Model: "example-model", APIKey: "sk-test-pulled"}}, true
			}
			n.configure()
			claude := n.managedClaude()
			n.must("launchers.catalog", map[string]any{"launchers": []proto.ManagedLauncher{proto.ManagedLauncher{Name: "gateway", BaseURL: "https://gw.example.com",
				Model: "example-model", Delivery: proto.DeliveryOnDemand, Rev: "r1"}.Public()}})
			got := n.ask(compactAssistant, resting, nil)
			n.mu.Lock()
			asked := pulls
			n.mu.Unlock()
			if asked != 1 {
				t.Fatalf("its secrets were asked for %d times", asked)
			}
			if refused {
				if got.result != "" || len(claude.all()) != 0 || n.compaction(resting) != nil {
					t.Fatalf("started without its secrets: %+v, %d processes, compaction %+v", got, len(claude.all()), n.compaction(resting))
				}
				return
			}
			read(t, got, done)
			n.untilCompacted(resting, proto.CompactionRunning, "")
			if run := n.started(claude); run.flag("--model") != "example-model" || n.effortAfter(claude) != "high" {
				t.Fatalf("started on %q", run.Args)
			}
		})
	}
}

// An adapter's conversation is compacted only with the manager's leave to use the adapter: nothing starts without it.
func TestCompactRefusedWithoutTheAdaptersLeave(t *testing.T) {
	quietSkills(t)
	n := rested(t, map[string]any{"launcher": proto.ExternalLauncherName("example-adapter", "example-target")})
	n.configure()
	claude := n.installClaude(nil)
	refusedWith(t, n.ask(compactAssistant, resting, nil), "adapter_scope_required")
	if len(claude.all()) != 0 || n.compaction(resting) != nil {
		t.Fatalf("%d processes, compaction %+v", len(claude.all()), n.compaction(resting))
	}
}

// A message that would start another process, as one with another permission mode does, waits in the process that
// compacts: the compaction goes on in it.
func TestCompactClaudeKeepsItsProcess(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", asksFirst)
	read(t, n.ask(compactAssistant, c.id, nil), done)
	n.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 1 })
	if got := c.sends("while it compacts", map[string]any{"permission_mode": proto.ModeBypass, "permission_mode_explicit": true}); got.result == "" {
		t.Fatalf("%+v", got)
	}
	n.until("the message", func() bool { return len(run.read("while it compacts")) == 1 })
	if gone(run) || len(c.cli.all()) != 1 {
		t.Fatal("the process that compacts was replaced")
	}
	if got := n.compaction(c.id); got == nil || got.State != proto.CompactionRunning {
		t.Fatalf("the compaction is %+v", got)
	}
}

// catalogs is a manager whose tools change: the answers say the revision, and call during before they go out.
func (n *testNode) catalogs() (now func(revision string, during func())) {
	var revision string
	var during func()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answers = func(method string, _ json.RawMessage) (any, bool) {
		if method != "mcp.tools" {
			return nil, false
		}
		n.mu.Lock()
		is, first := revision, during
		n.mu.Unlock()
		if first != nil {
			first()
		}
		return map[string]any{"tools": []proto.Tool{}, "catalog_digest": is}, true
	}
	return func(r string, d func()) {
		n.mu.Lock()
		defer n.mu.Unlock()
		revision, during = r, d
	}
}

// A process keeps the tools it was started with. The first message after a compaction starts another one when they
// changed, but not while the process compacts, has work, or waits for the answer to a hook, also when that began as the
// manager was asked. The new one resumes the conversation, once.
func TestCompactClaudeTakesNewTools(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	catalog := n.catalogs()
	catalog("first", nil)
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", nil)
	writeClaudeTranscript(t, os.Getenv("HOME"), c.dir, c.id, claudeUserLine(c.dir, "hello"))
	kept := func(when string) {
		t.Helper()
		if c.says(when, nil) != run || gone(run) {
			t.Fatalf("%s: the process was replaced", when)
		}
	}
	kept("nothing changed")
	catalog("second", nil)
	kept("the tools changed")

	run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto"}}`))
	works := func(tasks ...map[string]any) {
		run.says(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]map[string]any{}, tasks...)})
		n.until("its work", func() bool { return len(n.row(c.id).Background) == len(tasks) })
	}
	build := map[string]any{"task_id": "bg", "task_type": "local_bash", "description": "build"}
	works(build)
	kept("it works")
	works()
	catalog("second", func() { works(build) })
	kept("it began to work")
	catalog("second", nil)
	works()

	n.mu.Lock()
	usual := n.answers
	n.mu.Unlock()
	asked, letGo := n.holdsCards()
	var hook net.Conn
	catalog("second", func() {
		if hook != nil {
			return
		}
		hook = run.calls(n)
		event, _ := json.Marshal(map[string]any{"session_id": c.id, "hook_event_name": "PermissionRequest", "tool_name": "Bash", "tool_input": command("make")})
		request, _ := json.Marshal(nodeclient.Request{Kind: "hook", Input: event, Attempt: nodeclient.NewAttempt()})
		_, _ = hook.Write(append(request, '\n'))
		<-asked
	})
	kept("a hook waits")
	letGo()
	n.mu.Lock()
	n.answers = usual
	n.mu.Unlock()
	if hook == nil {
		t.Fatal("the manager was not asked about the tools as the hook waited")
	}
	_, _ = hook.Read(make([]byte, 1))
	catalog("second", nil)
	next := c.says("at rest", nil)
	if next == run || next.flag("--resume") != c.id {
		t.Fatalf("the process at rest was not replaced: %q", next.Args)
	}
	if again := c.says("once more", nil); again != next || len(c.cli.all()) != 2 {
		t.Fatalf("%d processes", len(c.cli.all()))
	}
}

// The process kept ready is not taken with the tools of before.
func TestSpareWithOtherTools(t *testing.T) {
	quietSkills(t)
	for _, changed := range []bool{true, false} {
		n := startNode(t, nil)
		n.configure()
		catalog := n.catalogs()
		catalog("before", nil)
		c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
		spare := c.warms(nil)
		if changed {
			catalog("after", nil)
		}
		if run := c.says("hello", asksFirst); (run == spare) == changed {
			t.Fatalf("the tools changed %v, the process kept ready was taken %v", changed, run == spare)
		}
	}
}

// A conversation whose only turn did not fit has nothing to compact: that is over at once, without a process, and the
// list says so although there is no transcript any more. What the user sends again makes one, and then the list tells
// that conversation, once, with the compaction still over.
func TestCompactClaudeOfAnOverflow(t *testing.T) {
	quietSkills(t)
	const reply = "real offline reply after the resend: the conversation is alive"
	n := rested(t, map[string]any{"launcher": "claude", "is_main": true})
	dir, home := startAssistantDir(), os.Getenv("HOME")
	n.configure()
	claude := n.installClaude(nil)
	writeClaudeTranscript(t, home, dir, resting,
		`{"type":"queue-operation","uuid":"q-ov","operation":"enqueue","content":"a long one"}`,
		`{"type":"user","uuid":"u-ov","message":{"role":"user","content":"a long one"}}`,
		`{"type":"assistant","uuid":"a-ov","message":{"role":"assistant","model":"primary-model","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`,
		`{"type":"user","uuid":"tr-ov","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"assistant","uuid":"e-ov","error":"invalid_request","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"prompt length 1202961 exceeds max length 1040384"}]}}`)
	read(t, n.ask(compactAssistant, resting, nil), done)
	n.untilCompacted(resting, proto.CompactionDone, "")
	if len(claude.all()) != 0 {
		t.Fatal("a process was started for nothing")
	}
	rows := func() (out []proto.Session) {
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(n.call("sessions.list", map[string]any{}).result), &list); err != nil {
			t.Fatal(err)
		}
		for _, s := range list.Sessions {
			if s.SessionID == resting {
				out = append(out, s)
			}
		}
		return out
	}
	over := func(s proto.Session) bool {
		return s.Compaction != nil && s.Compaction.State == proto.CompactionDone && s.Compaction.FinishedAt != nil
	}
	if got := rows(); len(got) != 1 || got[0].Status != proto.StatusIdle || got[0].Rev != 0 || !over(got[0]) {
		t.Fatalf("listed as %+v", got)
	}
	writeClaudeTranscript(t, home, dir, resting, claudeUserLine(dir, "resend the original message"),
		`{"type":"assistant","uuid":"a-resend","timestamp":"2026-12-07T01:00:00Z","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"`+reply+`"}]}}`,
		strings.Repeat(" ", 4096))
	info, err := os.Stat(filepath.Join(claudeProjectDir(home, dir), resting+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n.until("the transcript to be listed", func() bool {
		n.must("node.configure", map[string]any{"keep_sessions": []string{}}) // looks for transcripts again
		got := rows()
		return len(got) == 1 && got[0].Status == proto.StatusOffline
	})
	if got := rows()[0]; !strings.Contains(got.LastText, reply) || got.Rev != info.Size() || !over(got) {
		t.Fatalf("listed as %+v, a transcript of %d bytes", got, info.Size())
	}
}
