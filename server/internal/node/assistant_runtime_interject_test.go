//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantRuntimeInterjectPreemption(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        string
		interject     bool
		public        bool
		state         func(cwd string) sessionState
		origin        string
		originKnown   bool
		commandText   string
		wantSteer     bool
		wantInterject bool
		wantPriorCtx  bool
		wantErr       error
	}{
		{
			name:        "busy agy assistant with interject and no prior context steers with wrapped interject note",
			status:      proto.StatusWorking,
			interject:   true,
			public:      true,
			commandText: "what is taking so long?",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     true,
			wantInterject: true,
			wantPriorCtx:  false,
		},
		{
			name:        "busy agy assistant with interject and existing live context preserves snapshot and appends wrapped note",
			status:      proto.StatusWorking,
			interject:   true,
			public:      false,
			commandText: "give me a quick update",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     true,
			wantInterject: true,
			wantPriorCtx:  true,
		},
		{
			name:        "busy agy assistant without interject does not steer or inject note",
			status:      proto.StatusWorking,
			interject:   false,
			public:      false,
			commandText: "queue behind current turn",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     false,
			wantInterject: false,
			wantPriorCtx:  true,
		},
		{
			name:        "idle agy assistant forwards steer intent without an interject note",
			status:      proto.StatusIdle,
			interject:   true,
			public:      false,
			commandText: "normal turn on idle session",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     true,
			wantInterject: false,
			wantPriorCtx:  true,
		},
		{
			name:        "busy agy guest session with interject does not steer or inject note",
			status:      proto.StatusWorking,
			interject:   true,
			public:      true,
			commandText: "guest message",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, Guest: []string{"read_only"}, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     false,
			wantInterject: false,
			wantPriorCtx:  false,
		},
		{
			name:        "busy agy explicit inbox session with interject does not steer or inject note",
			status:      proto.StatusWorking,
			interject:   true,
			public:      false,
			commandText: "inbox message",
			origin:      originInbox,
			originKnown: true,
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     false,
			wantInterject: false,
			wantPriorCtx:  true,
		},
		{
			name:        "busy agy persisted inbox session with unknown send origin does not steer or inject note",
			status:      proto.StatusWorking,
			interject:   true,
			public:      false,
			commandText: "persisted inbox message",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantErr: errAssistantOriginBusy,
		},
		{
			name:        "busy agy control command /compact with interject does not steer",
			status:      proto.StatusWorking,
			interject:   true,
			public:      false,
			commandText: "/compact",
			state: func(cwd string) sessionState {
				return sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault}
			},
			wantSteer:     false,
			wantInterject: false,
			wantPriorCtx:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			assistantHub(hub)
			host, conn := dialBuiltinAgyForInbox(t, n, "agy-interject-inst", map[string]any{"guest_isolation": true})
			const id = "agy-interject-1"
			cwd := identity.AssistantDir(n.home)
			st := tc.state(cwd)
			if len(st.Guest) > 0 {
				cwd = filepath.Join(n.home, ".persona", "guest")
				st.Cwd = cwd
			}
			n.state.put(id, st)
			n.runtimes.setSessions(conn, []proto.Session{{SessionID: id, Cwd: cwd, Launcher: agyAgent, Status: tc.status}})
			host.mu.Lock()
			host.answer = func(method string, _ json.RawMessage) (any, error) {
				return map[string]bool{"ok": true}, nil
			}
			host.mu.Unlock()

			ctx := withRuntimeInterject(context.Background(), tc.interject)
			_, err := n.assistantSendRuntime(ctx, conn, id, cwd, agyAgent, tc.commandText, nil, proto.ModeDefault, tc.public, false, false, tc.origin, tc.originKnown, nil, 0)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("assistantSendRuntime err = %v, want %v", err, tc.wantErr)
				}
				if calls := host.got("session.send"); len(calls) != 0 {
					t.Fatalf("expected 0 session.send calls on %v, got %d", err, len(calls))
				}
				return
			}
			if err != nil {
				t.Fatalf("assistantSendRuntime: %v", err)
			}

			all := host.got("session.send")
			if len(all) != 1 {
				t.Fatalf("session.send calls = %d, want 1", len(all))
			}
			var raw map[string]any
			if err := json.Unmarshal(all[0], &raw); err != nil {
				t.Fatal(err)
			}
			if _, hasUndoc := raw["interject_background"]; hasUndoc {
				t.Fatalf("session.send must not emit undocumented interject_background field: %s", all[0])
			}
			steer, _ := raw["steer"].(bool)
			if steer != tc.wantSteer {
				t.Fatalf("steer = %v, want %v (payload: %s)", steer, tc.wantSteer, all[0])
			}
			ctxStr, _ := raw["context"].(string)
			hasInterject := strings.Contains(ctxStr, `title="插话"`)
			if hasInterject != tc.wantInterject {
				t.Fatalf("has interject note = %v, want %v (context: %q)", hasInterject, tc.wantInterject, ctxStr)
			}
			if tc.wantInterject {
				if !strings.HasSuffix(ctxStr, "</persona-context>\n</persona-context>") {
					t.Fatalf("expected outer <persona-context> wrapper around interject note, got %q", ctxStr)
				}
				if strings.Contains(ctxStr, "已经转到后台继续跑") {
					t.Fatalf("Antigravity steer interject must use Background:false wording, got %q", ctxStr)
				}
			}
			if tc.wantPriorCtx && !strings.Contains(ctxStr, "测试时间") {
				t.Fatalf("expected prior live snapshot context to be preserved, got %q", ctxStr)
			}
		})
	}

	t.Run("assistantSend propagates sendOpts Interject to busy agy runtime", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		host, conn := dialBuiltinAgyForInbox(t, n, "agy-interject-e2e", map[string]any{"guest_isolation": true})
		const id = "agy-interject-e2e-1"
		cwd := identity.AssistantDir(n.home)
		n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: id, Cwd: cwd, Launcher: agyAgent, Status: proto.StatusWorking}})
		host.mu.Lock()
		host.answer = func(method string, _ json.RawMessage) (any, error) {
			return map[string]bool{"ok": true}, nil
		}
		host.mu.Unlock()

		if _, err := n.assistantSend(context.Background(), id, cwd, agyAgent, "status check", nil, proto.ModeDefault, "", modelExecution{Interject: true}); err != nil {
			t.Fatalf("assistantSend: %v", err)
		}
		all := host.got("session.send")
		if len(all) != 1 {
			t.Fatalf("session.send calls = %d, want 1", len(all))
		}
		var sent struct {
			Steer   bool   `json:"steer"`
			Context string `json:"context"`
		}
		if err := json.Unmarshal(all[0], &sent); err != nil {
			t.Fatal(err)
		}
		if !sent.Steer || !strings.Contains(sent.Context, `title="插话"`) {
			t.Fatalf("expected steer=true and interject note from assistantSend, got steer=%v ctx=%q", sent.Steer, sent.Context)
		}
	})

	t.Run("an accepted steer can be followed by a late foreground settlement row", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		host, conn := dialBuiltinAgyForInbox(t, n, "agy-follow-up", map[string]any{"guest_isolation": true})
		const id = "agy-follow-up-1"
		cwd := identity.AssistantDir(n.home)
		n.state.put(id, sessionState{Cwd: cwd, Launcher: agyAgent, RuntimeAssistant: true, AppMode: proto.ModeDefault})
		row := proto.Session{SessionID: id, Cwd: cwd, Launcher: agyAgent, Status: proto.StatusWorking}
		n.runtimes.setSessions(conn, []proto.Session{row})
		host.mu.Lock()
		host.answer = func(method string, raw json.RawMessage) (any, error) {
			if method != "session.send" {
				return map[string]bool{"ok": true}, nil
			}
			var sent struct {
				Steer bool `json:"steer"`
			}
			if err := json.Unmarshal(raw, &sent); err != nil {
				return nil, err
			}
			// The prompt stays open on the companion. An ordinary send would queue.
			return map[string]bool{"ok": true, "queued": !sent.Steer}, nil
		}
		host.mu.Unlock()

		send := func(text string) bool {
			t.Helper()
			ctx, queued := withSendQueued(withRuntimeInterject(context.Background(), true))
			if _, err := n.assistantSendRuntime(ctx, conn, id, cwd, agyAgent, text, nil, proto.ModeDefault, true, false, false, "", false, nil, 0); err != nil {
				t.Fatalf("assistantSendRuntime: %v", err)
			}
			return *queued
		}
		if send("Tell me the next step.") {
			t.Fatal("the first interjection was queued")
		}
		// A delayed row still describes the previously settled foreground answer.
		row.Status = proto.StatusDone
		n.runtimes.setSessions(conn, []proto.Session{row})
		if send("Summarize it too.") {
			t.Fatal("the cached foreground settlement sent the second interjection to the queue")
		}
	})
}
