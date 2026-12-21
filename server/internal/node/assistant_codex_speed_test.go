//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexAssistantStartSpeedPrecedesFirstTurn(t *testing.T) {
	for _, tc := range []struct {
		name, tier, refuse string
	}{
		{name: "Fast and effort stay independent", tier: "priority"},
		{name: "untouched start has no speed override"},
		{name: "a native refusal prevents the first turn", tier: "priority", refuse: "Fast unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			probedLaunchers(t, map[string]string{"cx_test": "codex"})
			withFakeHub(t, n)
			cwd := t.TempDir()
			p, c, f := newFakeCodex(t, n, cwd)
			f.results["thread/start"] = map[string]any{
				"thread": map[string]any{"id": testThread}, "model": "example", "serviceTier": "default",
			}
			f.results["model/list"] = map[string]any{"data": []any{map[string]any{
				"model": "example", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}},
			}}}
			f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
			if err := c.start(context.Background(), "", cwd, false); err != nil {
				t.Fatal(err)
			}
			// Adopt an already-open warm thread: even then the explicit choice is applied before its first turn.
			p.model = modelExecution{Effort: "high"}
			p.cmd = &exec.Cmd{} // the fake has pipes but no OS process; stop still exercises registry cleanup
			p.fingerprint = n.executionFingerprint("cx_test", p.model)
			n.spare = p
			if tc.refuse != "" {
				f.mu.Lock()
				f.errors = map[string]string{"thread/settings/update": tc.refuse}
				f.mu.Unlock()
			}
			id, err := n.assistantSend(context.Background(), "", cwd, "cx_test", "hello", nil, proto.ModeBypass, "high",
				modelExecution{Effort: "high", ServiceTier: tc.tier})
			if tc.refuse != "" {
				if err == nil || len(f.sent("turn/start")) != 0 {
					t.Fatalf("refused speed delivered a turn: id %q err %v", id, err)
				}
				if refusalCode(err) != "assistant_service_tier_refused" {
					t.Fatalf("native refusal lost its code: %v", err)
				}
				n.mu.Lock()
				registered := n.processes.Has(testThread)
				spare := n.spare
				n.mu.Unlock()
				if registered || spare != nil {
					t.Fatalf("refused start left a process: registered %t spare %p", registered, spare)
				}
				if _, known := n.state.get(testThread); known {
					t.Fatal("refused start persisted a conversation")
				}
				for _, row := range n.assistantSessions() {
					if row.SessionID == testThread {
						t.Fatalf("refused start is still listed: %+v", row)
					}
				}
				return
			}
			if err != nil || id != testThread {
				t.Fatalf("start: id %q err %v", id, err)
			}
			updates := f.sent("thread/settings/update")
			if tc.tier == "" {
				if len(updates) != 0 {
					t.Fatalf("untouched start changed native speed: %v", updates)
				}
			} else {
				if len(updates) != 1 {
					t.Fatalf("speed updates: %v", updates)
				}
				var params map[string]any
				_ = json.Unmarshal(updates[0].Params, &params)
				if len(params) != 2 || params["threadId"] != testThread || params["serviceTier"] != "priority" {
					t.Fatalf("speed changed other settings: %v", params)
				}
			}
			turns := f.sent("turn/start")
			if len(turns) != 1 {
				t.Fatalf("first turns: %v", turns)
			}
			var turn map[string]any
			_ = json.Unmarshal(turns[0].Params, &turn)
			if turn["effort"] != "high" {
				t.Fatalf("speed changed effort: %v", turn)
			}
			f.mu.Lock()
			speedAt, turnAt := -1, -1
			for i, m := range f.got {
				if m.Method == "thread/settings/update" {
					speedAt = i
				}
				if m.Method == "turn/start" && turnAt < 0 {
					turnAt = i
				}
			}
			f.mu.Unlock()
			if tc.tier != "" && (speedAt < 0 || speedAt > turnAt) {
				t.Fatalf("speed was not acknowledged before the first turn: update %d turn %d", speedAt, turnAt)
			}
		})
	}
}

func TestAssistantServiceTierRefusesBeforeNormalization(t *testing.T) {
	for _, tc := range []struct {
		name, id, code string
		guest          bool
	}{
		{name: "a resumed guest cannot lose the tier with its options", id: testThread, code: "assistant_service_tier_start_only", guest: true},
		{name: "a non-Codex start is coded and never spawns", code: "assistant_service_tier_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			probedLaunchers(t, map[string]string{"claude": "claude"})
			withFakeHub(t, n)
			if tc.guest {
				n.state.put(tc.id, sessionState{Launcher: "claude", Guest: []string{"lark_agent_reply"}})
			}
			id, err := n.assistantSend(context.Background(), tc.id, t.TempDir(), "claude", "hello", nil, proto.ModeBypass, "",
				modelExecution{ServiceTier: "priority"})
			if id != "" || refusalCode(err) != tc.code {
				t.Fatalf("start: id %q code %q err %v, want %q", id, refusalCode(err), err, tc.code)
			}
			n.mu.Lock()
			processes := n.processes.Count()
			n.mu.Unlock()
			if processes != 0 {
				t.Fatalf("refused request spawned %d processes", processes)
			}
		})
	}
}

func TestCodexAssistantSpeed(t *testing.T) {
	n := codexTestNode(t)
	p, c, f := newFakeCodex(t, n, t.TempDir())
	f.results["thread/start"] = map[string]any{
		"thread": map[string]any{"id": testThread},
		"model":  "example", "serviceTier": "default",
	}
	f.results["model/list"] = map[string]any{"data": []any{map[string]any{
		"model": "example", "id": "alias",
		"serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}},
	}}}
	if err := c.start(context.Background(), "", p.cwd, false); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.processes.Register(testThread, "", p)
	n.mu.Unlock()
	rows := n.assistantSessions()
	if len(rows) != 1 || rows[0].ServiceTier != "default" || len(rows[0].ServiceTiers) != 2 {
		t.Fatalf("assistant speed missing: %+v", rows)
	}
	_, err := n.handle(context.Background(), "session.speed", json.RawMessage(`{"session_id":"`+testThread+`","service_tier":"priority"}`))
	if err != nil {
		t.Fatal(err)
	}
	requests := f.sent("thread/settings/update")
	if len(requests) != 1 {
		t.Fatalf("speed requests: %v", requests)
	}
	var params map[string]any
	if err := json.Unmarshal(requests[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	if len(params) != 2 || params["serviceTier"] != "priority" || params["threadId"] != testThread {
		t.Fatalf("speed changed other settings: %v", params)
	}
	row := proto.Session{Model: "example"}
	c.speedRow(&row)
	if row.ServiceTier != "priority" {
		t.Fatal("Fast was not acknowledged")
	}
	c.notification("thread/settings/updated", json.RawMessage(`{"threadId":"`+testThread+`","threadSettings":{"model":"example","serviceTier":null}}`))
	c.speedRow(&row)
	if row.ServiceTier != "default" {
		t.Fatal("native Standard was not synchronized")
	}
	f.mu.Lock()
	f.errors = map[string]string{"thread/settings/update": "speed unavailable"}
	f.mu.Unlock()
	if err := c.setSpeed(context.Background(), "priority"); err == nil {
		t.Fatal("native refusal became success")
	}
	c.speedRow(&row)
	if row.ServiceTier != "default" {
		t.Fatal("refused speed was advertised")
	}
}

func TestCodexAssistantSpeedFollowsLiveSwitchAndExplicitModel(t *testing.T) {
	t.Run("L0 live switch updates speedRow and setSpeed in both directions", func(t *testing.T) {
		n := codexTestNode(t)
		probedLaunchers(t, map[string]string{"codex": "codex"})
		cwd := t.TempDir()
		p, c, f := newFakeCodex(t, n, cwd)
		f.results["thread/start"] = map[string]any{
			"thread": map[string]any{"id": testThread},
			"model":  "standard-only", "serviceTier": "default",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "standard-only"},
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := c.start(t.Context(), "", cwd, false); err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		p.launcher = "codex"
		p.model = modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}
		p.procKey = n.processKey("codex", p.model)
		p.mu.Unlock()
		n.mu.Lock()
		n.processes.Register(testThread, "", p)
		n.mu.Unlock()

		// Initially on standard-only: no speed choices, setSpeed refuses.
		var row proto.Session
		c.speedRow(&row)
		if len(row.ServiceTiers) != 0 {
			t.Fatalf("standard-only ServiceTiers = %+v, want empty", row.ServiceTiers)
		}
		if err := c.setSpeed(t.Context(), "priority"); err == nil {
			t.Fatal("standard-only unexpectedly accepted priority speed")
		}

		// L0 live switch to fast-capable: speed choices appear and setSpeed succeeds.
		if !n.liveSwitch(t.Context(), p, "codex", modelExecution{Model: "fast-capable", ProcFingerprint: "proc-1"}) {
			t.Fatal("expected L0 liveSwitch to fast-capable to succeed")
		}
		row = proto.Session{}
		c.speedRow(&row)
		if len(row.ServiceTiers) != 2 {
			t.Fatalf("after liveSwitch to fast-capable, ServiceTiers = %+v, want 2 choices", row.ServiceTiers)
		}
		if err := c.setSpeed(t.Context(), "priority"); err != nil {
			t.Fatalf("after liveSwitch to fast-capable, setSpeed(priority) failed: %v", err)
		}

		// L0 live switch back to standard-only: speed choices disappear and setSpeed refuses.
		if !n.liveSwitch(t.Context(), p, "codex", modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}) {
			t.Fatal("expected L0 liveSwitch back to standard-only to succeed")
		}
		row = proto.Session{}
		c.speedRow(&row)
		if len(row.ServiceTiers) != 0 {
			t.Fatalf("after liveSwitch back to standard-only, ServiceTiers = %+v, want empty", row.ServiceTiers)
		}
		if err := c.setSpeed(t.Context(), "priority"); err == nil {
			t.Fatal("after liveSwitch back to standard-only, setSpeed(priority) unexpectedly succeeded")
		}
	})

	t.Run("explicit proc model works when thread/start omits model", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		p, c, f := newFakeCodex(t, n, cwd)
		p.mu.Lock()
		p.model = modelExecution{Model: "fast-capable"}
		p.mu.Unlock()
		f.results["thread/start"] = map[string]any{
			"thread":      map[string]any{"id": testThread},
			"serviceTier": "default",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := c.start(t.Context(), "", cwd, false); err != nil {
			t.Fatal(err)
		}

		var row proto.Session
		c.speedRow(&row)
		if len(row.ServiceTiers) != 2 {
			t.Fatalf("ServiceTiers with empty thread/start model = %+v, want 2 choices", row.ServiceTiers)
		}
		if err := c.setSpeed(t.Context(), "priority"); err != nil {
			t.Fatalf("setSpeed(priority) with empty thread/start model failed: %v", err)
		}
	})

	t.Run("concurrent liveSwitch and deliver have no race on p.model", func(t *testing.T) {
		n := codexTestNode(t)
		probedLaunchers(t, map[string]string{"codex": "codex"})
		cwd := t.TempDir()
		p, c, f := newFakeCodex(t, n, cwd)
		f.results["thread/start"] = map[string]any{
			"thread": map[string]any{"id": testThread},
			"model":  "standard-only", "serviceTier": "default",
		}
		f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}
		if err := c.start(t.Context(), "", cwd, false); err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		p.launcher = "codex"
		p.model = modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"}
		p.procKey = n.processKey("codex", p.model)
		p.mu.Unlock()

		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 20 {
				n.liveSwitch(t.Context(), p, "codex", modelExecution{Model: "fast-capable", ProcFingerprint: "proc-1"})
				n.liveSwitch(t.Context(), p, "codex", modelExecution{Model: "standard-only", ProcFingerprint: "proc-1"})
			}
		}()
		for range 10 {
			c.mu.Lock()
			c.turnID = ""
			c.mu.Unlock()
			if err := c.deliver(t.Context(), "", "hi", nil); err != nil {
				t.Fatalf("deliver failed: %v", err)
			}
		}
		<-done
	})

	t.Run("explicit default overrides priority inherited from codex config", func(t *testing.T) {
		n := codexTestNode(t)
		cwd := t.TempDir()
		_, c, f := newFakeCodex(t, n, cwd)
		f.results["thread/start"] = map[string]any{
			"thread":      map[string]any{"id": testThread},
			"model":       "fast-capable",
			"serviceTier": "priority",
		}
		f.results["model/list"] = map[string]any{"data": []any{
			map[string]any{"model": "fast-capable", "serviceTiers": []proto.ServiceTier{{ID: "priority", Name: "Fast"}}},
		}}
		if err := c.start(t.Context(), "", cwd, false); err != nil {
			t.Fatal(err)
		}
		if err := c.setSpeed(t.Context(), "default"); err != nil {
			t.Fatalf("setSpeed(default) failed: %v", err)
		}
		requests := f.sent("thread/settings/update")
		if len(requests) != 1 {
			t.Fatalf("speed requests = %v, want 1", requests)
		}
		var params map[string]any
		if err := json.Unmarshal(requests[0].Params, &params); err != nil {
			t.Fatal(err)
		}
		if len(params) != 2 || params["threadId"] != testThread || params["serviceTier"] != "default" {
			t.Fatalf("speed update params = %v, want threadId=%q serviceTier=default", params, testThread)
		}
		var row proto.Session
		c.speedRow(&row)
		if row.ServiceTier != "default" {
			t.Fatalf("ServiceTier = %q, want %q", row.ServiceTier, "default")
		}
	})
}
