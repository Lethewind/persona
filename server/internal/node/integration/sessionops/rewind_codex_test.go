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
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexTurn is one turn of a thread: its messages, each of one or more texts.
type codexTurn struct {
	id   string
	says [][]string
}

func asked(id string, texts ...string) codexTurn {
	return codexTurn{id: id, says: [][]string{texts}}
}

const liveSnapshot = "<persona-context>live snapshot</persona-context>"

// codexPast is an assistant conversation at rest whose thread Codex keeps in another home than its usual one, so that
// the conversation's id is not the thread's.
type codexPast struct {
	*testNode
	codex           *codexCLI
	id, dir, log    string
	turns           []codexTurn // changed only by the app-server's answers, and by the test while it asks for none
	withoutTurnList bool        // an app-server from before thread/turns/list and thread/revert
}

func newCodexPast(t *testing.T, state map[string]any, turns ...codexTurn) *codexPast {
	t.Helper()
	quietSkills(t)
	saved, home := map[string]any{}, ""
	p := &codexPast{turns: slices.Clone(turns)}
	p.testNode = startNodeWithPrep(t, nil, saved, func(data string) {
		p.dir, home = startAssistantDir(), filepath.Join(filepath.Dir(data), "other-codex")
		if err := os.MkdirAll(p.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p.log = writeRollout(t, home, codexThread, p.dir)
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		p.id = codexhome.SourceID(home, codexThread, "")
		row := map[string]any{"launcher": "codex", "cwd": p.dir, "origin_known": true}
		maps.Copy(row, state)
		saved[p.id] = row
	})
	p.write()
	p.codex = p.installCodex()
	p.codex.finds("initialize", map[string]any{"codexHome": home})
	p.codex.finds("thread/resume", threadAt(p.log))
	p.codex.finds("thread/read", func(params json.RawMessage) any {
		thread := map[string]any{"id": codexThread, "status": map[string]any{"type": "idle"}}
		if strings.Contains(string(params), `"includeTurns":true`) {
			thread["turns"] = p.told()
		}
		return map[string]any{"thread": thread}
	})
	p.codex.finds("thread/turns/list", func(json.RawMessage) any {
		if p.withoutTurnList {
			return noSuchMethod
		}
		return map[string]any{"data": p.told()}
	})
	p.codex.finds("thread/revert", func(params json.RawMessage) any {
		if p.withoutTurnList {
			return noSuchMethod
		}
		var before struct {
			Turn string `json:"beforeTurnId"`
		}
		_ = json.Unmarshal(params, &before)
		return p.keepsTurns(slices.IndexFunc(p.turns, func(turn codexTurn) bool { return turn.id == before.Turn }))
	})
	p.codex.finds("thread/rollback", func(params json.RawMessage) any {
		var last struct {
			Turns int `json:"numTurns"`
		}
		_ = json.Unmarshal(params, &last)
		return p.keepsTurns(len(p.turns) - last.Turns)
	})
	p.must("node.configure", map[string]any{"codex": proto.CodexConfig{Homes: []string{home}}, "keep_sessions": []string{p.id}})
	p.until("the history to be read", func() bool { return p.ask("session.items", p.id, map[string]any{"limit": 1}).result != "" })
	return p
}

// told is the turns as the app-server tells them.
func (p *codexPast) told() []any {
	out := []any{}
	for _, turn := range p.turns {
		items := []any{}
		for _, texts := range turn.says {
			items = append(items, map[string]any{"type": "userMessage", "id": "u-" + turn.id,
				"content": []any{map[string]any{"type": "text", "text": strings.Join(texts, "\n"), "text_elements": []any{}}}})
		}
		out = append(out, map[string]any{"id": turn.id, "status": "completed", "items": items})
	}
	return out
}

// keepsTurns forgets every turn but the first n, in the log too.
func (p *codexPast) keepsTurns(n int) any {
	if n < 0 {
		return codexRefusal{Code: -32602, Message: "no such turn"}
	}
	p.turns = p.turns[:n]
	p.write()
	return threadAt(p.log)
}

// write writes the thread's log.
func (p *codexPast) write() {
	event := func(payload map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"type": "event_msg", "payload": payload})
		return string(raw)
	}
	meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": codexThread, "cwd": p.dir}})
	lines := []string{string(meta)}
	for _, turn := range p.turns {
		lines = append(lines, event(map[string]any{"type": "task_started", "turn_id": turn.id}))
		item := func(kind, id string, texts ...string) {
			content := []any{}
			for _, text := range texts {
				content = append(content, map[string]any{"type": "text", "text": text})
			}
			lines = append(lines, event(map[string]any{"type": "item_completed", "turn_id": turn.id, "item": map[string]any{"type": kind, "id": id, "content": content}}))
		}
		for i, texts := range turn.says {
			id := "u-" + turn.id
			if i > 0 {
				id += "-steer"
			}
			item("UserMessage", id, texts...)
		}
		item("AgentMessage", "a-"+turn.id, "Reply "+turn.id)
		lines = append(lines, event(map[string]any{"type": "task_complete", "turn_id": turn.id}))
	}
	if err := os.WriteFile(p.log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		p.t.Error(err)
	}
}

// takes has the conversation answer a message, and is what Codex was asked for it.
func (p *codexPast) takes(turn, text string, more map[string]any) string {
	p.t.Helper()
	p.codex.finds("turn/start", map[string]any{"turn": map[string]any{"id": turn}})
	before := p.codex.count("turn/start")
	params := map[string]any{"text": text, "origin_known": true}
	maps.Copy(params, more)
	if got := p.ask("assistant.send", p.id, params); got.result == "" {
		p.t.Fatalf("%s: %+v", text, got)
	}
	p.until("the message "+text, func() bool { return p.codex.count("turn/start") == before+1 })
	p.turns = append(p.turns, asked(turn, liveSnapshot, text))
	p.write()
	p.codex.ends(turn, "completed")
	p.until("the turn's end", func() bool {
		status := p.row(p.id).Status
		return status == proto.StatusDone || status == proto.StatusIdle
	})
	return p.codex.got("turn/start")[before]
}

func (p *codexPast) said() string {
	var texts []string
	for _, it := range p.items(p.id).Items {
		texts = append(texts, it.Text)
	}
	return strings.Join(texts, " | ")
}

// A Codex conversation goes back by its app-server, with thread/revert or, on an older one, thread/rollback. It keeps
// its own id, and its thread, though the thread is in another home. The context is told again afterwards.
func TestRewindCodex(t *testing.T) {
	for name, older := range map[string]bool{"revert": false, "rollback": true} {
		t.Run(name, func(t *testing.T) {
			p := newCodexPast(t, nil, asked("t1", liveSnapshot, "first ask"), asked("t2", liveSnapshot, "second ask"), asked("t3", liveSnapshot, "third ask"))
			p.withoutTurnList = older
			p.mu.Lock()
			p.answers = func(method string, _ json.RawMessage) (any, bool) {
				return map[string]string{"text": "- Example snapshot"}, method == "assistant.context"
			}
			p.mu.Unlock()
			if first, second := p.takes("t4", "fourth ask", nil), p.takes("t5", "fifth ask", nil); !strings.Contains(first, "Example snapshot") || strings.Contains(second, "Example snapshot") {
				t.Fatalf("the context was told as %s, then %s", first, second)
			}
			page := p.items(p.id)
			at := slices.IndexFunc(page.Items, func(it proto.Item) bool { return it.Role == "user" && strings.Contains(it.Text, "second ask") })
			if at < 0 {
				t.Fatalf("no second ask in %+v", page)
			}
			got := wentBack(t, p.rewinds(p.id, map[string]any{"target_item_id": page.Items[at].ID, "expected_history": page.History, "reason": proto.RewindReasonEdit}))
			if got.Prompt != "second ask" || !got.InputCleared || got.First {
				t.Fatalf("went back as %+v", got)
			}
			if said := p.said(); strings.Contains(said, "second ask") || !strings.Contains(said, "first ask") {
				t.Fatalf("the history is %s", said)
			}
			if got := wentBack(t, p.rewinds(p.id, map[string]any{"target_item_id": p.items(p.id).Items[0].ID})); !got.First {
				t.Fatalf("went back to the first message as %+v", got)
			}
			whole := 0
			for _, params := range p.codex.got("thread/read") {
				if strings.Contains(params, `"includeTurns":true`) {
					whole++
				}
			}
			want := []int{1, 4, 2, 0, 0}
			if older {
				want = []int{1, 4, 2, 2, 4}
			}
			if have := []int{p.codex.count("thread/resume"), p.codex.count("thread/turns/list"), p.codex.count("thread/revert"), p.codex.count("thread/rollback"), whole}; !slices.Equal(have, want) {
				t.Fatalf("resumed, turns listed, reverted, rolled back, read whole: %v, want %v", have, want)
			}
			for _, method := range []string{"thread/resume", "thread/read", "thread/turns/list", "thread/revert", "thread/rollback"} {
				for _, params := range p.codex.got(method) {
					if !strings.Contains(params, `"threadId":"`+codexThread+`"`) {
						t.Errorf("%s was asked for %s", method, params)
					}
				}
			}
			if p.row(p.id).SessionID != p.id || p.row(codexThread).SessionID != "" {
				t.Fatal("the conversation is listed as its thread")
			}
			if again := p.takes("t6", "first again", nil); !strings.Contains(again, "Example snapshot") {
				t.Fatalf("the context was not told again: %s", again)
			}
		})
	}
}

// What Persona, another agent or an automation said in a conversation, and what was said into a running turn, does not
// stop the owner from going back to their own message, with no process running.
func TestRewindCodexAfterWhatOthersSaid(t *testing.T) {
	round := prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{{ID: "todo_1", Title: "deploy", Kind: "review"}}})
	if !prompts.IsSuperviseRound(round) {
		t.Fatal("not a supervision round")
	}
	p := newCodexPast(t, nil,
		codexTurn{"t1", [][]string{{liveSnapshot + "\nfirst ask"}, {"first ask"}}},
		asked("t2", "<heartbeat><automation_id>auto-1</automation_id><current_time_iso>2026-12-08T09:00:00Z</current_time_iso><instructions>first ask</instructions></heartbeat>"),
		asked("t3", "<paseo-system version=\"1\" kind=\"agent-message\" source-agent-id=\"peer-1\" message-id=\"m1\">\nfirst ask\n</paseo-system>"),
		asked("t4", "<paseo-system version=\"1\" kind=\"agent-notification\" source-agent-id=\"child-1\" message-id=\"m2\" event=\"finished\">\nAgent child-1 (helper) finished.\n</paseo-system>"),
		asked("t5", round),
		asked("t6", liveSnapshot+"\nsecond ask"))
	if got := wentBack(t, p.rewinds(p.id, map[string]any{"target_item_id": "u-t1#0"})); got.Prompt != "first ask" || !got.First {
		t.Fatalf("went back as %+v", got)
	}
}

// Not in a turn, not the files, and not on the TRAE CLI, which does not offer it either.
func TestRewindCodexRefusals(t *testing.T) {
	back := map[string]any{"prompt": "hello", "occurrence": 1}
	q := startCodexSegment(t)
	refusedWith(t, q.rewinds(q.id, back), "rewind_busy")
	refusedWith(t, q.rewinds(q.id, map[string]any{"prompt": "hello", "occurrence": 1, "restore": "code_and_conversation"}), "rewind_unsupported")

	n := rested(t, map[string]any{"launcher": "traex"})
	n.must("node.configure", map[string]any{"keep_sessions": []string{resting}})
	n.until("the TRAE conversation", func() bool { return n.row(resting).Capabilities != nil })
	if got := may(n.row(resting)); got != [4]bool{} {
		t.Fatalf("the TRAE CLI offers %v", got)
	}
	refusedWith(t, n.rewinds(resting, back), "rewind_unsupported")
}

// A conversation no process runs is resumed to go back in, as it was saved: on its provider, whose secrets are fetched,
// its model, and the supervision it had. The next message, which asks for the same, goes to that process.
func TestRewindCodexResumesAsSaved(t *testing.T) {
	const policy = "Preserve rewind supervision policy."
	second := map[string]any{"prompt": "second ask", "occurrence": 1, "prompts_after": 0}
	turns := []codexTurn{asked("t1", liveSnapshot, "first ask"), asked("t2", liveSnapshot, "second ask")}
	resumed := func(p *codexPast) (params struct {
		Model        *string `json:"model"`
		Instructions string  `json:"developerInstructions"`
	}) {
		calls := p.codex.got("thread/resume")
		if len(calls) != 1 || json.Unmarshal([]byte(calls[0]), &params) != nil {
			p.t.Fatalf("resumed as %q", calls)
		}
		return params
	}
	type turn struct {
		Model, Effort *string
	}
	asks := func(raw string) (params turn) {
		_ = json.Unmarshal([]byte(raw), &params)
		return params
	}
	t.Run("its provider and model", func(t *testing.T) {
		p := newCodexPast(t, map[string]any{"launcher": "codex-gw", "model_source": map[string]any{"role": "main"}, "model": "gpt-5.4", "model_effort": "ultra",
			"model_fingerprint": "fp-codex-rewind", "is_main": true, "main_compact_window": 200_000, "supervision_instructions": policy,
			"supervision_role": assistantwire.SupervisionRoleMain, "origin": "user", "follows_setting": true}, turns...)
		provider := proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", BaseURL: "https://gw.example.com", APIKey: "sk-rewind-pulled-secret", Delivery: proto.DeliveryOnDemand, Rev: "r1"}
		pulls := 0
		p.mu.Lock()
		p.answers = func(method string, _ json.RawMessage) (any, bool) {
			if method != "launchers.pull" {
				return nil, false
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			pulls++
			return map[string]any{"launcher": provider}, true
		}
		p.mu.Unlock()
		t.Setenv(managedRuns, "codex")
		p.must("launchers.catalog", map[string]any{"launchers": []proto.ManagedLauncher{provider.Public()}})
		if got := wentBack(t, p.rewinds(p.id, second)); got.Prompt != "second ask" {
			t.Fatalf("went back as %+v", got)
		}
		p.mu.Lock()
		fetched := pulls
		p.mu.Unlock()
		run, params := p.codex.last(), resumed(p)
		if fetched != 1 || run.env("OPENAI_API_KEY") != "sk-rewind-pulled-secret" {
			t.Fatalf("its secrets were fetched %d times", fetched)
		}
		if params.Model == nil || *params.Model != "gpt-5.4" || !strings.Contains(params.Instructions, policy) {
			t.Fatalf("resumed as %+v", params)
		}
		next := asks(p.takes("t3", "the next one", map[string]any{"launcher": "codex-gw", "model_source": map[string]any{"role": "main"}, "model": "gpt-5.4", "effort": "ultra",
			"model_fingerprint": "fp-codex-rewind", "is_main": true, "main_compact_window": 200_000, "supervision_instructions": policy,
			"supervision_role": assistantwire.SupervisionRoleMain, "origin": "user", "follows_setting": true}))
		if n := len(p.codex.all()); n != 1 {
			t.Fatalf("the next message went to another process, of %d", n)
		}
		if next.Model == nil || *next.Model != "gpt-5.4" || next.Effort == nil || *next.Effort != "ultra" {
			t.Fatalf("the next message runs as %+v", next)
		}
	})
	t.Run("not a model", func(t *testing.T) {
		p := newCodexPast(t, map[string]any{"model": "not a valid model", "model_effort": "bogus-effort", "model_fingerprint": "fp-legacy-bad"}, turns...)
		wentBack(t, p.rewinds(p.id, second))
		if params := resumed(p); params.Model != nil {
			t.Fatalf("resumed on %q", *params.Model)
		}
		if raw := p.takes("t3", "the next one", nil); strings.Contains(raw, "not a valid model") || strings.Contains(raw, "bogus-effort") {
			t.Fatalf("the next message runs as %s", raw)
		}
	})
}
