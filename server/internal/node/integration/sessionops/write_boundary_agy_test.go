package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// agyMain is the main conversation on Antigravity's plugin, which asks the node about each tool and is told how to
// confine the worker it runs the turn in.
type agyMain struct {
	*compacts
	manager *manager
	dir     string
	repo    string
	uses    int
}

func newAgyMain(t *testing.T, policy proto.AssistantWriteBoundary) *agyMain {
	t.Helper()
	c := newCompactsWith(t, map[string]bool{"assistant_environment": true, "assistant_write_boundary": true, "assistant_write_profiles": true,
		"queue_send_now": true, "steer": true, "modes": true})
	a := &agyMain{compacts: c, dir: startAssistantDir(), repo: t.TempDir()}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	a.manager = c.managed()
	a.sets(a.manager, policy)
	return a
}

// sends is a message to the main conversation, which runs without asking.
func (a *agyMain) sends(text string, more ...map[string]any) reply {
	params := map[string]any{"text": text, "origin_known": true, "is_main": true, "permission_mode": proto.ModeBypass, "permission_mode_explicit": true}
	for _, m := range more {
		for k, v := range m {
			params[k] = v
		}
	}
	return a.ask("assistant.send", a.id, params)
}

// tool is the node's answer to the plugin about a tool of the conversation.
func (a *agyMain) tool(name string, input map[string]any) proto.Resolution {
	a.t.Helper()
	a.uses++
	ctx, cancel := context.WithTimeout(a.ctx, patience)
	defer cancel()
	id := "ix_write_" + string(rune('a'+a.uses/26)) + string(rune('a'+a.uses%26))
	var got proto.Resolution
	if err := a.agy.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{"id": id, "session_id": a.id, "kind": "permission",
		"tool_name": name, "tool_input": input, "tool_use_id": id + "_use", "cwd": a.dir, "permission_mode": proto.ModeBypass}}, &got); err != nil {
		a.t.Fatal(err)
	}
	if got.Allow == nil {
		a.t.Fatalf("%s: neither allowed nor refused: %+v", name, got)
	}
	return got
}

// confined says whether a shell command of the conversation goes on, as it does only in a confined worker.
func (a *agyMain) confined() bool {
	a.t.Helper()
	got := a.tool("Bash", command("git status"))
	if !*got.Allow && got.Reason != "write_boundary" {
		a.t.Fatalf("refused for another reason: %+v", got)
	}
	return *got.Allow
}

// worker is the plugin telling which process runs the conversation, confined by profile or not at all; pid 0 is none.
func (a *agyMain) worker(pid int, profile string) {
	a.t.Helper()
	pids, sandboxed, profiles := map[string]int{}, map[string]bool{}, map[string]string{}
	if pid > 0 {
		pids[a.id] = pid
	}
	if profile != "" {
		sandboxed[a.id], profiles[a.id] = true, profile
	}
	a.agy.tell("runtime.assistant_pids", map[string]any{"pids": pids, "write_sandboxed": sandboxed, "write_profiles": profiles})
	a.shows(proto.StatusWorking, 1, "") // the node read it once it read this
}

// profile is what the node told the plugin in its last request of this method.
func (a *agyMain) profile(method string) (p struct {
	Session    string   `json:"session_id"`
	Active     bool     `json:"assistant_write_boundary"`
	Sandbox    []string `json:"assistant_sandbox"`
	Key        string   `json:"assistant_write_profile"`
	Generation float64  `json:"assistant_write_generation"`
	Mode       *string  `json:"permission_mode"`
}) {
	a.t.Helper()
	asked := a.agy.asked(method)
	if len(asked) == 0 {
		a.t.Fatalf("the plugin was not asked %s", method)
	}
	if err := json.Unmarshal([]byte(asked[len(asked)-1]), &p); err != nil {
		a.t.Fatal(err)
	}
	return p
}

// The plugin asks before every tool, also while the conversation runs without asking. A write outside is refused and
// says where the work belongs; one to confirm is one card, which allows this once.
func TestWriteBoundaryOfTheMainAntigravity(t *testing.T) {
	a := newAgyMain(t, enforced)
	took(t, a.sends("hello"))
	a.shows(proto.StatusWorking, 1, "")
	for name, input := range map[string]map[string]any{
		"Write": file(filepath.Join(a.repo, "code.go")), "Bash": command("sh -c 'git commit -m x'"), "run_command": command("echo x > out.txt"),
	} {
		if got := a.tool(name, input); *got.Allow || got.Reason != "write_boundary" || !(verdict{decision: "deny", reason: got.Message}).delegates() {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := a.tool("Write", file("notes.md")); !*got.Allow {
		t.Fatalf("a write in its own directory: %+v", got)
	}
	if asked := a.manager.asked(); len(asked) != 0 {
		t.Fatalf("an enforced boundary asked the user: %+v", asked)
	}
	a.sets(a.manager, confirmed)
	a.manager.allows(true)
	if got := a.tool("Write", file(filepath.Join(a.repo, "confirmed.go"))); !*got.Allow || got.Always {
		t.Fatalf("a write the user confirms: %+v", got)
	}
	asked := a.manager.asked()
	if len(asked) != 1 || asked[0].SessionID != a.id || asked[0].Kind != proto.IxPermission || asked[0].Summary == "" || !asked[0].WriteOperation ||
		len(asked[0].AlwaysKeys) != 0 || asked[0].AlwaysLabel != "" {
		t.Fatalf("the user was asked %+v", asked)
	}
}

// A shell goes on only in a worker known to be confined as the policy says now: one that took a message sent with the
// confinement, or one the plugin reports with it. A message that failed, waits, or joins the turn that runs says nothing
// of the worker, and neither does a report of another confinement.
func TestWriteBoundaryOfTheWorkerAntigravityRuns(t *testing.T) {
	confinesWrites(t)
	first, second := t.TempDir(), t.TempDir()
	a := newAgyMain(t, sandboxed(proto.AssistantWriteEnforce, first, second))
	unconfined := func(when string) {
		t.Helper()
		if a.confined() {
			t.Fatalf("%s: a shell went on", when)
		}
	}
	confined := func(when string) {
		t.Helper()
		if !a.confined() {
			t.Fatalf("%s: a shell was refused", when)
		}
	}
	fails := func(string, json.RawMessage) (any, error) { return nil, errors.New("rpc failed") }
	says := func(answer map[string]any) func(string, json.RawMessage) (any, error) {
		return func(method string, _ json.RawMessage) (any, error) {
			if method == "session.modes" {
				return nil, errors.New("modes failed")
			}
			return answer, nil
		}
	}
	sent, queued := says(map[string]any{"ok": true}), says(map[string]any{"queued": true})

	if got := a.sends(""); got.result == "" {
		t.Fatalf("a message without words prepares the conversation: %+v", got)
	}
	unconfined("a conversation that was only prepared")
	a.answer(fails)
	if got := a.sends("fails"); got.result != "" {
		t.Fatalf("the plugin's failure was not told: %+v", got)
	}
	unconfined("a message that failed")
	if got := a.sends("a new one fails", map[string]any{"session_id": "", "launcher": "agy", "cwd": a.dir}); got.result != "" {
		t.Fatalf("the plugin's failure was not told: %+v", got)
	}
	unconfined("a conversation that did not start")

	came, letGo := make(chan struct{}), make(chan struct{})
	a.answer(func(method string, _ json.RawMessage) (any, error) {
		if method != send {
			return nil, errors.New(method + " failed")
		}
		close(came)
		<-letGo
		return map[string]any{"ok": true}, nil
	})
	delivered := make(chan reply, 1)
	go func() { delivered <- a.sends("on its way") }()
	<-came
	unconfined("a message on its way")
	close(letGo)
	if got := <-delivered; got.result == "" {
		t.Fatalf("%+v", got)
	}
	confined("a message that was delivered")
	a.shows(proto.StatusWorking, 1, "")
	wide := a.profile(send)
	if wide.Key == "" || len(wide.Sandbox) == 0 || !wide.Active {
		t.Fatalf("the plugin was told %+v", wide)
	}

	a.answer(sent)
	modes := len(a.agy.asked("session.modes"))
	a.sets(a.manager, sandboxed(proto.AssistantWriteEnforce, first))
	a.until("the plugin to be told the narrower one", func() bool { return len(a.agy.asked("session.modes")) > modes })
	a.worker(4201, wide.Key)
	unconfined("a worker confined to more than the policy allows, the plugin not told")
	a.sets(a.manager, sandboxed(proto.AssistantWriteConfirm, first))
	if got := a.tool("Bash", command("git status")); *got.Allow || len(a.manager.asked()) != 1 {
		t.Fatalf("the same with a boundary to confirm: %+v, %d cards", got, len(a.manager.asked()))
	}
	a.sets(a.manager, sandboxed(proto.AssistantWriteEnforce, first))
	a.worker(4201, "")
	if got := a.sends("joins the turn", map[string]any{"interject_background": true}); got.result == "" {
		t.Fatalf("%+v", got)
	}
	unconfined("a message that joined the turn")
	a.answer(queued)
	if got := a.sends("waits for the turn"); got.result == "" {
		t.Fatalf("%+v", got)
	}
	unconfined("a message that waits for the turn")
	tight := a.profile(send)
	if tight.Key == "" || tight.Key == wide.Key {
		t.Fatalf("the plugin was told %+v, before %+v", tight, wide)
	}
	a.worker(4202, tight.Key)
	confined("the worker that runs it now")

	a.worker(0, "")
	a.answer(sent)
	if got := a.ask("session.queue.send_now", a.id, nil); got.result == "" {
		t.Fatalf("%+v", got)
	}
	unconfined("a message sent now, its worker not known")
	a.worker(4203, tight.Key)
	confined("its worker, once known")

	a.sets(a.manager, enforced)
	if got := a.sends("not confined"); got.result == "" {
		t.Fatalf("%+v", got)
	}
	a.worker(4203, tight.Key)
	unconfined("a message sent without a confinement, and an old report")
}

// The plugin is told of a new policy at once for the main conversation alone, which may have messages waiting, each time
// at a later generation, and without touching its mode.
func TestWriteBoundaryToldToAntigravity(t *testing.T) {
	a := newAgyMain(t, noBoundary)
	took(t, a.sends("hello"))
	took(t, a.ask("assistant.send", "agy-mark", map[string]any{"text": "hello", "origin_known": true, "cwd": a.dir, "launcher": "agy"}))
	a.shows(proto.StatusWorking, 1, "")
	told := len(a.agy.asked("session.modes"))
	last := 0.0
	for i, policy := range []proto.AssistantWriteBoundary{enforced, noBoundary} {
		a.sets(a.manager, policy)
		a.until("the plugin to be told", func() bool { return len(a.agy.asked("session.modes")) > told+i })
		got := a.profile("session.modes")
		if got.Session != a.id || got.Active != !policy.IsZero() || got.Mode != nil || got.Generation <= last {
			t.Fatalf("the plugin was told %+v, the generation before %v", got, last)
		}
		last = got.Generation
	}
	if got := len(a.agy.asked("session.modes")) - told; got != 2 {
		t.Fatalf("the plugin was told %d times", got)
	}
}
