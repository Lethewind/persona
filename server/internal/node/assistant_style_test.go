//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The system layer is the policy, then the card after one blank line; without a card it is the policy byte for byte,
// and an empty card leaves the execution fingerprint exactly as it was before the field existed.
func TestStyleInstructionsJoinAfterPolicyAndKeepFingerprints(t *testing.T) {
	policy := prompts.RenderSupervisionInstructions()
	for _, c := range []struct{ policy, style, want string }{
		{policy, "", policy},
		{"", testToneCard, testToneCard},
		{"", "", ""},
		{"Policy.", testToneCard, "Policy.\n\n" + testToneCard},
		{"Policy.\n", testToneCard, "Policy.\n\n" + testToneCard},
		{"Policy.\n\n", testToneCard, "Policy.\n\n" + testToneCard},
	} {
		if got := (modelExecution{SupervisionInstructions: c.policy, StyleInstructions: c.style}).systemLayer(); got != c.want {
			t.Fatalf("system layer of %q + %q = %q, want %q", c.policy, c.style, got, c.want)
		}
	}
	raw, err := json.Marshal(modelExecution{SupervisionInstructions: policy, StyleResolved: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Style") {
		t.Fatalf("an empty card is in the fingerprint: %s", raw)
	}
	n := codexTestNode(t)
	plain := n.executionFingerprint("claude", modelExecution{SupervisionInstructions: policy})
	if n.executionFingerprint("claude", modelExecution{SupervisionInstructions: policy}.withStyle(new(string))) != plain {
		t.Fatal("an explicit empty card changed the fingerprint")
	}
	if n.executionFingerprint("claude", modelExecution{SupervisionInstructions: policy, StyleInstructions: testToneCard}) == plain {
		t.Fatal("a card is not part of the execution fingerprint")
	}
	// The manager's model lookup (a compaction's refresh) reads the card's key the same way: absent is unresolved.
	f := withFakeHub(t, n)
	f.model = map[string]any{"launcher": "claude"}
	if _, ex := n.assistantModel(context.Background(), testThread); ex.StyleResolved || ex.StyleInstructions != "" {
		t.Fatal("an absent style_instructions resolved a card")
	}
	f.model = map[string]any{"launcher": "claude", "style_instructions": testToneCard}
	if _, ex := n.assistantModel(context.Background(), testThread); !ex.StyleResolved || ex.StyleInstructions != testToneCard {
		t.Fatal("the model lookup lost the manager's card")
	}
}

// Exercise the RPC decoder, the real process start, state persistence and resume: absent keeps the stored card, ""
// clears it, a value sets it, and Claude gets one --append-system-prompt with the policy first.
func TestAssistantStyleInstructionsStartupResumeAndClear(t *testing.T) {
	f := cliTestBash(t)
	cwd := t.TempDir()
	policy := prompts.RenderSupervisionInstructions()
	send := func(id, text string, extra map[string]any) string {
		t.Helper()
		params := map[string]any{"session_id": id, "cwd": cwd, "launcher": "claude", "text": text}
		for k, v := range extra {
			params[k] = v
		}
		raw, err := nodeCall(t, f.n, "assistant.send", params)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			ID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &result); err != nil || result.ID == "" {
			t.Fatalf("send result: %s (%v)", raw, err)
		}
		f.idle(t, result.ID)
		return result.ID
	}
	argv := func() string {
		t.Helper()
		b, _ := os.ReadFile(filepath.Join(f.dir, "cli-argv"))
		_ = os.Remove(filepath.Join(f.dir, "cli-argv"))
		return string(b)
	}
	resumable := func(id string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), id+".jsonl")
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.n.mu.Lock()
		f.n.paths[id] = path
		f.n.mu.Unlock()
	}

	// No card: the argv is what it was before cards existed.
	plain := send("", "Ordinary chat", map[string]any{"supervision_instructions": policy})
	if args := argv(); !strings.Contains(args, "--append-system-prompt "+policy+" ") || strings.Count(args, "--append-system-prompt") != 1 || strings.Contains(args, "tone-card") {
		t.Fatalf("a conversation without a card did not start on the policy alone: %q", args)
	}
	if st, _ := f.n.state.get(plain); st.StyleInstructions != "" {
		t.Fatal("a conversation without a card stored one")
	}

	// A card with a policy: one flag, the policy first.
	id := send("", "Toned chat", map[string]any{"supervision_instructions": policy, "style_instructions": testToneCard})
	first := f.proc(id)
	args := argv()
	if strings.Count(args, "--append-system-prompt") != 1 || !strings.Contains(args, "--append-system-prompt "+joinInstructionRemainderAndPolicy(policy, testToneCard)) {
		t.Fatalf("Claude did not get the policy and the card as one system-layer text: %q", args)
	}
	if st, _ := f.n.state.get(id); st.StyleInstructions != testToneCard || st.SupervisionInstructions != policy {
		t.Fatal("state did not keep the card apart from the policy")
	}

	// The key absent (an A2A delivery, a node-local send): the stored card stays and nothing restarts.
	send(id, "Absent key", map[string]any{"supervision_instructions": policy})
	if f.proc(id) != first || f.proc(id).model.StyleInstructions != testToneCard {
		t.Fatal("an absent style_instructions dropped or restarted the card")
	}
	if _, err := f.n.assistantSend(context.Background(), id, cwd, "", "Local resend", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != first || f.proc(id).model.StyleInstructions != testToneCard {
		t.Fatal("a node-local send lost the stored card")
	}

	// "" clears it: an idle conversation resumes in a new process on the policy alone.
	resumable(id)
	_ = argv()
	send(id, "Card removed", map[string]any{"supervision_instructions": policy, "style_instructions": ""})
	cleared := f.proc(id)
	if cleared == first || cleared.model.StyleInstructions != "" {
		t.Fatal("an explicit empty card did not clear it")
	}
	if args := argv(); !strings.Contains(args, "--resume "+id) || !strings.Contains(args, "--append-system-prompt "+policy+" ") || strings.Contains(args, "tone-card") {
		t.Fatalf("the cleared conversation did not resume on the policy alone: %q", args)
	}
	if st, _ := f.n.state.get(id); st.StyleInstructions != "" {
		t.Fatal("state kept a cleared card")
	}

	// A card alone (an ordinary chat, no role): the card is the whole system layer.
	alone := send("", "Card only", map[string]any{"style_instructions": testToneCard})
	if args := argv(); strings.Count(args, "--append-system-prompt") != 1 || !strings.Contains(args, "--append-system-prompt "+testToneCard) {
		t.Fatalf("a card without a policy did not start alone: %q", args)
	}
	if f.proc(plain).model.StyleInstructions != "" || f.proc(alone).model.SupervisionInstructions != "" {
		t.Fatal("a card or a policy leaked between conversations")
	}
}

// A guest (someone else's chat, a meeting's room) never gets the card, whatever the send says.
func TestStyleInstructionsNeverReachAGuest(t *testing.T) {
	f := cliTestBash(t)
	id, err := f.n.assistantSend(withGuest(context.Background(), []string{"lark_agent_reply"}), "", t.TempDir(), "claude", "someone asks", nil, "", "",
		cliExec().withStyle(ptr(testToneCard)))
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if args := f.file("cli-argv"); strings.Contains(args, "--append-system-prompt") || strings.Contains(args, "tone-card") {
		t.Fatalf("a guest got a system layer: %q", args)
	}
	if f.proc(id).model.StyleInstructions != "" {
		t.Fatal("a guest's process holds a card")
	}
	if st, _ := f.n.state.get(id); st.StyleInstructions != "" {
		t.Fatal("a guest's state holds a card")
	}
}

// A new card alone never refuses a send, even while the conversation works: the message goes in on the card the process
// runs, and the process is let go once it settled, so the next message starts on the new card.
func TestStyleOnlyChangeWhileBusyDeliversAndRecycles(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTestBash(t)
	ctx := i18n.With(context.Background(), i18n.En)
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})
	cardV1, cardV2 := testToneCard, strings.Replace(testToneCard, "Short", "Warm", 1)
	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "initial", nil, "", "", cliExec().withStyle(&cardV1))
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)
	// An ordinary chat (no role) at work in the background: a role change here would be refused.
	p1.mu.Lock()
	p1.tasks = []string{"watch deployment"}
	p1.tasksObserved = true
	p1.written = nil
	p1.mu.Unlock()
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "new card while busy", nil, "", "", cliExec().withStyle(&cardV2)); err != nil {
		t.Fatalf("a card change was refused while the conversation worked: %v", err)
	}
	f.idle(t, id)
	if f.proc(id) != p1 || !p1.alive() {
		t.Fatal("a card change killed the working process")
	}
	p1.mu.Lock()
	retire, held := p1.retire, p1.model.StyleInstructions
	p1.mu.Unlock()
	if !retire || !p1.retiring.Load() || held != cardV1 {
		t.Fatalf("the busy process was not kept on its card and armed to recycle (retire=%v card=%q)", retire, held)
	}
	if _, _, err := p1.recordBackgroundTasksChanged(json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	p1.mu.Lock()
	p1.written = nil
	p1.mu.Unlock()
	f.n.settleSoon(p1)
	cliWait(t, "the retiring process recycled once it settled", func() bool { return f.proc(id) == nil })
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "after recycle", nil, "", "", cliExec().withStyle(&cardV2)); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if p2 := f.proc(id); p2 == nil || p2 == p1 || p2.model.StyleInstructions != cardV2 {
		t.Fatal("the next message did not start on the new card")
	}
}

// A compaction keeps the card the conversation ran with, and takes the manager's current one when it says one.
func TestStyleInstructionsSurviveCompaction(t *testing.T) {
	for _, refreshed := range []bool{false, true} {
		t.Run("refreshed="+strconv.FormatBool(refreshed), func(t *testing.T) {
			f := cliTestBash(t)
			ctx, cwd := context.Background(), t.TempDir()
			id, err := f.n.assistantSend(ctx, "", cwd, "claude", "Facts", nil, "", "", modelExecution{StyleInstructions: testToneCard})
			if err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			path := filepath.Join(t.TempDir(), id+".jsonl")
			if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.n.mu.Lock()
			f.n.paths[id] = path
			f.n.mu.Unlock()
			f.n.stopAssistant(id)
			want := testToneCard
			f.fh.mu.Lock()
			f.fh.model = map[string]any{"launcher": "claude"}
			if refreshed {
				want = strings.Replace(testToneCard, "Short", "Formal", 1)
				f.fh.model["style_instructions"] = want
			}
			f.fh.mu.Unlock()
			_ = os.Remove(filepath.Join(f.dir, "cli-argv"))
			if err := f.n.assistantCompact(ctx, id, false); err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			if f.proc(id).model.StyleInstructions != want {
				t.Fatalf("the compacted conversation runs on %q, want %q", f.proc(id).model.StyleInstructions, want)
			}
			if st, _ := f.n.state.get(id); st.StyleInstructions != want {
				t.Fatal("the compaction did not keep the card in state")
			}
			// The runner starts the CLI on its own time: wait for its arguments before reading them.
			cliWait(t, "the compacted process's arguments", func() bool { return f.file("cli-argv") != "" })
			if args := f.file("cli-argv"); !strings.Contains(args, "--append-system-prompt "+want) {
				t.Fatalf("the compacted process started without the card: %q", args)
			}
		})
	}
}

// A warm spare started with one card is never adopted by a conversation that runs another (or none).
func TestStyleInstructionsWarmSpareIsolation(t *testing.T) {
	fakeClaudeHomeBash(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do :; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	params := map[string]any{"launcher": "claude", "cwd": cwd, "style_instructions": testToneCard}
	if _, err := nodeCall(t, n, "assistant.warm", params); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	spare := n.spare
	n.mu.Unlock()
	if spare == nil || spare.model.StyleInstructions != testToneCard {
		t.Fatal("the warm RPC lost the card")
	}
	t.Cleanup(spare.stop)
	if n.adoptSpare(cwd, "claude", modelExecution{}) != nil {
		t.Fatal("a spare with a card was adopted by a conversation without one")
	}
}

// Codex gets the card in developerInstructions after the policy; without one the bytes are what they were.
func TestCodexStyleInstructionsJoinDeveloperInstructions(t *testing.T) {
	for _, resume := range []bool{false, true} {
		for _, card := range []string{"", testToneCard} {
			t.Run("resume="+strconv.FormatBool(resume)+"/card="+strconv.FormatBool(card != ""), func(t *testing.T) {
				n := codexTestNode(t)
				cwd := t.TempDir()
				p, c, f := newFakeCodex(t, n, cwd)
				method := "thread/start"
				if resume {
					method = "thread/resume"
				}
				f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				policy := prompts.RenderSupervisionInstructions()
				p.model.SupervisionInstructions, p.model.StyleInstructions = policy, card
				if err := c.start(context.Background(), testThread, cwd, resume); err != nil {
					t.Fatal(err)
				}
				var params map[string]any
				if err := json.Unmarshal(f.sent(method)[0].Params, &params); err != nil {
					t.Fatal(err)
				}
				want := prompts.RenderCodexInstructions(codexMemoryPrompt(c.memDir), policy)
				if card != "" {
					want = prompts.RenderCodexInstructions(codexMemoryPrompt(c.memDir), joinInstructionRemainderAndPolicy(policy, card))
					if !strings.HasSuffix(want, card) || strings.Index(want, policy) > strings.Index(want, card) {
						t.Fatal("the card does not follow the policy")
					}
				}
				if params["developerInstructions"] != want {
					t.Fatalf("Codex thread received different instruction bytes: %q", params["developerInstructions"])
				}
			})
		}
	}
}

// An Agent's session.start carries its own task_instructions; a style_instructions key there is never read.
func TestStyleInstructionsNeverReachAnAgentStart(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, _, cwd, cmds := codexStartHerdr(t, 0)
	setupTaskCodexCLI(t, n)
	const rules = "Keep the task's scope."
	res, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "prompt": "Summarize the failed checks",
		"task_instructions": rules, "style_instructions": testToneCard})
	if err != nil {
		t.Fatal(err)
	}
	toned := func(a string) bool { return strings.Contains(a, "tone-card") }
	if slices.ContainsFunc(ran, toned) || slices.ContainsFunc(*cmds, toned) {
		t.Fatalf("an Agent's start carried the card: %q %q", ran, *cmds)
	}
	s := decodeSessions(t, []any{res["session"]})[0]
	if st, ok := n.state.get(s.SessionID); !ok || st.StyleInstructions != "" || st.TaskInstructions != rules {
		t.Fatalf("an Agent's state = %+v", st)
	}
	if raw, err := os.ReadFile(n.codexPath(s.SessionID)); err == nil && strings.Contains(string(raw), "tone-card") {
		t.Fatal("the card reached an Agent's transcript")
	}
}

// A runtime with a policy channel gets the card joined after the policy in supervision_instructions and keeps the two
// apart in state; a new card while it works never refuses the message (it goes on the card the runtime has) and lands
// with the first message once idle. A runtime without the channel never gets a card and refuses nothing for it.
func TestRuntimeStyleInstructionsJoinPolicyAndNeverRefuse(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, map[string]any{"runtime": "agy", "name": "Antigravity", "launcher": "agy",
		"caps": map[string]any{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true}})
	dir := filepath.Join(n.home, ".persona", "assistant")
	policy := prompts.RenderSupervisionInstructions()
	const sid = "agy-11111111-2222-4333-8444-555555555555"
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": dir, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	carried := func(raw json.RawMessage) string {
		t.Helper()
		var p struct {
			SupervisionInstructions string `json:"supervision_instructions"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		return p.SupervisionInstructions
	}
	send := func(text, card string) error {
		_, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": sid, "launcher": "agy", "cwd": dir, "text": text,
			"supervision_instructions": policy, "style_instructions": card})
		return err
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy", "cwd": dir, "text": "Hello",
		"supervision_instructions": policy, "style_instructions": testToneCard}); err != nil {
		t.Fatal(err)
	}
	joined := joinInstructionRemainderAndPolicy(policy, testToneCard)
	if got := carried(host.got("session.start")[0]); got != joined {
		t.Fatalf("session.start carried %q", got)
	}
	if got := carried(host.got("session.send")[0]); got != joined {
		t.Fatalf("session.send carried %q", got)
	}
	if st, _ := n.state.get(sid); st.SupervisionInstructions != policy || st.StyleInstructions != testToneCard {
		t.Fatalf("state mixed the policy and the card: %+v", st)
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": sid, "cwd": dir, "status": "working"}}})
	waitFor(t, "session working", func() bool { return listed(t, n)[sid].Status == "working" })
	if err := send("New card while working", ""); err != nil {
		t.Fatalf("a card change was refused while the runtime worked: %v", err)
	}
	if got := carried(host.got("session.send")[1]); got != joined {
		t.Fatalf("a working runtime was handed a new card mid-turn: %q", got)
	}
	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": sid, "cwd": dir, "status": "idle"}}})
	waitFor(t, "session idle", func() bool { return listed(t, n)[sid].Status == "idle" })
	if err := send("Once idle", ""); err != nil {
		t.Fatal(err)
	}
	if got := carried(host.got("session.send")[2]); got != policy {
		t.Fatalf("the cleared card did not land once idle: %q", got)
	}
	if st, _ := n.state.get(sid); st.SupervisionInstructions != policy || st.StyleInstructions != "" {
		t.Fatalf("state after the card was cleared: %+v", st)
	}
}
