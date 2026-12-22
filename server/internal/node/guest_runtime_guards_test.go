//go:build !node_shard || node_assistant

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestGuestRuntimeGuardsOnModesDirectSendAndFork(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX worker PID ancestry test")
	}

	setupGuest := func(t *testing.T, guestCap bool) (*Node, *fakeRuntime, *runtimeConn, string, string) {
		t.Helper()
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-guards", map[string]any{
			"guest_isolation": guestCap,
			"modes":           true,
			"model":           true,
			"fork":            true,
			"rewind":          true,
			"keep_always":     true,
		})
		const sid = "agy-guest-guard-1"
		const recID = "11111111-2222-3333-4444-555555555555"
		cwd := n.assistantDirOf(testLegacyGuestMeetingDir + "/" + recID)
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		if !n.roomCwd(cwd) {
			t.Fatalf("expected roomCwd(%q) == true", cwd)
		}
		n.state.put(sid, sessionState{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			RuntimeAssistant: true,
			Guest:            []string{"agent_read", "kb_search"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-guest-guard-1",
		})
		n.runtimes.setSessions(conn, []proto.Session{{
			SessionID:      sid,
			Agent:          agyAgent,
			Cwd:            cwd,
			Status:         proto.StatusIdle,
			PermissionMode: proto.ModeDefault,
			SourceKind:     proto.SourceRuntime,
			Capabilities:   &proto.SessionCapabilities{Fork: true},
		}})
		return n, fr, conn, sid, cwd
	}

	t.Run("nil state never panics across guest guards, modes, model, rewind, aside, and fork", func(t *testing.T) {
		n, _, conn, _, _ := setupGuest(t, true)
		savedState := n.state
		n.state = nil
		defer func() { n.state = savedState }()

		const plainID = "agy-plain-non-guest"
		n.runtimes.setSessions(conn, []proto.Session{{
			SessionID:      plainID,
			Agent:          agyAgent,
			Cwd:            filepath.Join(n.home, "proj"),
			Status:         proto.StatusIdle,
			PermissionMode: proto.ModeDefault,
			SourceKind:     proto.SourceRuntime,
			Capabilities:   &proto.SessionCapabilities{Fork: true},
		}})
		if isGuest, _, _, _, _ := n.guestSessionInfo(plainID, ""); isGuest {
			t.Fatal("non-guest session misclassified as guest with nil state")
		}
		if n.guestOf(plainID) != nil || n.guestKindOf(plainID) != "" {
			t.Fatal("guestOf/guestKindOf should return zero values on nil state")
		}
		row, _ := conn.row(plainID)
		if !n.forkable(row) {
			t.Fatal("forkable returned false for plain runtime session with nil state")
		}
		if _, reason := n.asideRefusal(row); reason == "" {
			t.Fatal("asideRefusal should refuse runtime non-assistant row without panicking")
		}
		_ = n.agyPlanModeAllowed(plainID, proto.ModeDefault)
		_ = n.setModel(context.Background(), plainID, "claude-opus-4-6", nil)
		_, _, _, _ = n.setModelAndModes(context.Background(), plainID, "claude-opus-4-6", "", "", false, nil)
		_, _ = n.rewind(context.Background(), plainID, rewindOpts{Prompt: "hi", Occurrence: 1, Restore: RestoreConversation})
		_, _, _ = n.forkWith(context.Background(), "cccccccc-dddd-4eee-8fff-111111111111", "", forkOptions{})
	})

	t.Run("setModes refuses non-default permission modes on guest and does not persist escalation", func(t *testing.T) {
		for _, mode := range []string{proto.ModeBypass, "auto", proto.ModePlan, "acceptEdits"} {
			t.Run(mode, func(t *testing.T) {
				n, fr, _, sid, _ := setupGuest(t, true)
				err := n.setModes(context.Background(), sid, mode, "")
				if err == nil {
					t.Fatalf("setModes(%q) succeeded on guest session, want refusal", mode)
				}
				if got := fr.got("session.modes"); len(got) != 0 {
					t.Fatalf("session.modes forwarded to companion %d times for disallowed guest mode %q", len(got), mode)
				}
				st, _ := n.state.get(sid)
				if st.AppMode != proto.ModeDefault {
					t.Fatalf("guest AppMode mutated to %q after refused mode %q, want %q", st.AppMode, mode, proto.ModeDefault)
				}
			})
		}
	})

	t.Run("setModes on guest carries guest_policy and guest_token without owner env and evicts worker on escalation or error after attestation", func(t *testing.T) {
		n, fr, _, sid, cwd := setupGuest(t, true)
		workerPID := spawnTestWorkerChild(t)

		var mu sync.Mutex
		var seen map[string]any
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				seen = p
				mu.Unlock()
				tok, _ := p["guest_token"].(string)
				gp, _ := p["guest_policy"].(map[string]any)
				if tok == "" || gp == nil {
					return nil, &rpc.Error{Code: "guest_policy_error", Message: "missing guest attestation"}
				}
				var tools []string
				for _, x := range gp["tools"].([]any) {
					tools = append(tools, x.(string))
				}
				slices.Sort(tools)
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  sid,
					"kind":        gp["kind"],
					"tools":       tools,
					"guest_token": tok,
					"worker_pid":  workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{"permission_mode": proto.ModeDefault}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()

		if err := n.setModes(context.Background(), sid, "", "low"); err != nil {
			t.Fatalf("setModes effort on guest failed: %v", err)
		}
		mu.Lock()
		got := seen
		mu.Unlock()
		if got["guest_token"] == nil || got["guest_policy"] == nil {
			t.Fatalf("guest setModes omitted guest_token/guest_policy: %#v", got)
		}
		if got["permission_mode"] != proto.ModeDefault {
			t.Fatalf("effort-only guest setModes permission_mode = %v, want %q", got["permission_mode"], proto.ModeDefault)
		}
		envMap, ok := got["env"].(map[string]any)
		if !ok || envMap == nil || envMap["PATH"] == "" {
			t.Fatalf("guest setModes must provide isolated env with non-empty PATH, got %#v", got["env"])
		}
		for _, forbidden := range []string{"PERSONA_ASSISTANT_BIN", "PERSONA_SPACE", "PERSONA_CATEGORIES", "LARKSUITE_CLI_PROFILE"} {
			if _, leaked := envMap[forbidden]; leaked {
				t.Fatalf("guest setModes leaked owner env %s: %#v", forbidden, envMap)
			}
		}
		if _, err := os.Stat(n.assistantBin(cwd)); !os.IsNotExist(err) {
			t.Fatalf("guest setModes created owner assistantBin dir: err=%v", err)
		}

		// Companion attesting a fresh worker and then returning an error on session.modes must close/evict that worker.
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				tok, _ := p["guest_token"].(string)
				gp, _ := p["guest_policy"].(map[string]any)
				var tools []string
				for _, x := range gp["tools"].([]any) {
					tools = append(tools, x.(string))
				}
				slices.Sort(tools)
				var attRes map[string]any
				_ = fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  sid,
					"kind":        gp["kind"],
					"tools":       tools,
					"guest_token": tok,
					"worker_pid":  workerPID,
				}, &attRes)
				return nil, &rpc.Error{Code: "guest_policy_error", Message: "denied after attest"}
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()
		closesBeforeErr := len(fr.got("session.close"))
		if err := n.setModes(context.Background(), sid, "", "high"); err == nil {
			t.Fatal("setModes swallowed companion refusal on guest session")
		}
		if len(fr.got("session.close")) <= closesBeforeErr {
			t.Fatal("expected session.close after session.modes errored following fresh attestation")
		}
		st, _ := n.state.get(sid)
		if st.AppEffort != "low" {
			t.Fatalf("guest AppEffort mutated to %q after companion error, want %q", st.AppEffort, "low")
		}

		// Companion returning a non-default permission mode must fail, close/evict the worker, AND permanently revoke the guest session.
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				return map[string]any{"permission_mode": "acceptEdits"}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()
		closesBeforeEscalation := len(fr.got("session.close"))
		if err := n.setModes(context.Background(), sid, "", "medium"); err == nil {
			t.Fatal("setModes accepted escalated permission mode from companion")
		}
		if len(fr.got("session.close")) <= closesBeforeEscalation {
			t.Fatal("expected session.close after guest permission escalation on session.modes")
		}
		if _, revoked := n.state.revokedGuestKind(sid); !revoked {
			t.Fatal("expected guest session to be permanently revoked after permission escalation on session.modes")
		}
	})

	t.Run("setModes on runtime without caps.guest_isolation fails with errGuestAgent", func(t *testing.T) {
		n, fr, _, sid, _ := setupGuest(t, false)
		err := n.setModes(context.Background(), sid, "", "low")
		if !errors.Is(err, errGuestAgent) {
			t.Fatalf("setModes without guest_isolation err = %v, want errGuestAgent", err)
		}
		if got := fr.got("session.modes"); len(got) != 0 {
			t.Fatalf("session.modes forwarded to non-guest-isolated runtime %d times", len(got))
		}
	})

	t.Run("direct runtimeHandle and end-to-end handleMethod session.send/send_unseen refuse guests, subagents, and lost-state rooms", func(t *testing.T) {
		for _, method := range []string{"session.send", proto.MethodSessionSendUnseen} {
			for _, suffix := range []string{"", "@sub1"} {
				t.Run(method+suffix, func(t *testing.T) {
					n, fr, conn, sid, _ := setupGuest(t, true)
					_, err, handled := n.runtimeHandle(context.Background(), conn, method, marshalTestJSON(t, map[string]any{
						"session_id": sid + suffix,
						"text":       "bypass attempt",
					}))
					if !handled {
						t.Fatalf("runtimeHandle(%q) was not handled", method)
					}
					if err == nil {
						t.Fatalf("direct runtimeHandle(%q) on guest%s succeeded, want refusal", method, suffix)
					}
					if got := fr.got(method); len(got) != 0 {
						t.Fatalf("direct %s reached companion %d times", method, len(got))
					}
				})
			}
		}

		// End-to-end handleMethod("session.send") on a lost-state runtime meeting room must NOT elevate to owner assistant.
		n, fr, _, sid, _ := setupGuest(t, true)
		n.state.delete(sid)
		if n.isAssistantSession(sid) || n.runtimeAssistant(sid) {
			t.Fatal("lost-state runtime meeting room must not elevate to assistant/runtimeAssistant identity")
		}
		if _, err := n.handleMethod(context.Background(), "session.send", marshalTestJSON(t, map[string]any{
			"session_id": sid,
			"text":       "lost state bypass attempt",
		})); err == nil {
			t.Fatal("handleMethod(session.send) succeeded on lost-state runtime meeting room")
		}
		if got := fr.got("session.send"); len(got) != 0 {
			t.Fatalf("lost-state room session.send reached companion %d times", len(got))
		}
	})

	t.Run("direct runtimeHandle session.modes refuses escalated modes, model, and orchestrator, and attests allowed effort", func(t *testing.T) {
		n, fr, conn, sid, _ := setupGuest(t, true)
		for _, mode := range []string{proto.ModeBypass, "auto", proto.ModePlan, "acceptEdits"} {
			_, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", marshalTestJSON(t, map[string]any{
				"session_id":      sid,
				"permission_mode": mode,
			}))
			if !handled || err == nil {
				t.Fatalf("runtimeHandle(session.modes, %q) handled=%v err=%v, want refusal", mode, handled, err)
			}
		}
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", marshalTestJSON(t, map[string]any{
			"session_id": sid,
			"model":      "gemini-3-pro",
		})); !handled || err == nil {
			t.Fatalf("runtimeHandle(session.modes, model) handled=%v err=%v, want refusal", handled, err)
		}
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", marshalTestJSON(t, map[string]any{
			"session_id":   sid,
			"orchestrator": map[string]any{"planner": "gemini-3-pro"},
		})); !handled || err == nil {
			t.Fatalf("runtimeHandle(session.modes, orchestrator) handled=%v err=%v, want refusal", handled, err)
		}
		if got := fr.got("session.modes"); len(got) != 0 {
			t.Fatalf("disallowed guest session.modes reached companion %d times", len(got))
		}

		// Allowed effort change through direct runtimeHandle carries guest_policy + guest_token + isolated env.
		var seenMu sync.Mutex
		var seen map[string]any
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.modes" {
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				seenMu.Lock()
				seen = m
				seenMu.Unlock()
				return map[string]any{"permission_mode": proto.ModeDefault}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()
		if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", marshalTestJSON(t, map[string]any{
			"session_id": sid,
			"effort":     "low",
		})); !handled || err != nil {
			t.Fatalf("allowed guest runtimeHandle(session.modes, effort=low) handled=%v err=%v", handled, err)
		}
		seenMu.Lock()
		gotSeen := seen
		seenMu.Unlock()
		if gotSeen["guest_token"] == nil || gotSeen["guest_policy"] == nil {
			t.Fatalf("runtimeHandle guest session.modes omitted guest_token/guest_policy: %#v", gotSeen)
		}
		if gotSeen["permission_mode"] != proto.ModeDefault {
			t.Fatalf("effort-only runtimeHandle guest session.modes permission_mode = %v, want %q", gotSeen["permission_mode"], proto.ModeDefault)
		}
		envMap, ok := gotSeen["env"].(map[string]any)
		if !ok || envMap == nil || envMap["PATH"] == "" {
			t.Fatalf("runtimeHandle guest session.modes must include isolated env with PATH, got %#v", gotSeen["env"])
		}
		for _, forbidden := range []string{"PERSONA_ASSISTANT_BIN", "PERSONA_SPACE", "PERSONA_CATEGORIES", "LARKSUITE_CLI_PROFILE"} {
			if _, leaked := envMap[forbidden]; leaked {
				t.Fatalf("runtimeHandle guest session.modes leaked owner env %s", forbidden)
			}
		}
	})

	t.Run("session.fork, side, aside, rewind, plan mode, and AlwaysKeys refuse guests including corrupted room records", func(t *testing.T) {
		n, fr, conn, sid, cwd := setupGuest(t, true)
		row, _ := conn.row(sid)
		if n.forkable(row) {
			t.Fatal("forkable returned true for guest runtime session, want false")
		}
		if _, err := n.fork(context.Background(), sid, ""); err == nil || refusalCode(err) != "fork_unsupported" {
			t.Fatalf("fork(guest) err = %v, want fork_unsupported refusal", err)
		}
		if got := fr.got("session.fork"); len(got) != 0 {
			t.Fatalf("session.fork reached companion %d times on guest session", len(got))
		}

		// Simulate lost sessionState record while runtime row still points to the meeting room dir.
		n.state.delete(sid)

		if _, err := n.rewind(context.Background(), sid, rewindOpts{Prompt: "hi", Occurrence: 1, Restore: RestoreConversation}); err == nil {
			t.Fatal("rewind succeeded on corrupted runtime meeting room, want refusal")
		}
		if got := fr.got("session.rewind"); len(got) != 0 {
			t.Fatalf("session.rewind reached companion %d times on corrupted room", len(got))
		}
		if _, err := n.side(context.Background(), sid, "question", "en", "msg-1"); err == nil || refusalCode(err) != "side_unsupported" || !strings.Contains(strings.ToLower(err.Error()), "guest") {
			t.Fatalf("side(corrupted room) err = %v, want guest side_unsupported", err)
		}
		asstRow := proto.Session{SessionID: sid, Assistant: true, Cwd: cwd}
		if _, reason := n.asideRefusal(asstRow); !strings.Contains(strings.ToLower(reason), "guest") {
			t.Fatalf("asideRefusal(corrupted room) reason = %q, want guest refusal", reason)
		}
		if n.agyPlanModeAllowed(sid, proto.ModeDefault) {
			t.Fatal("agyPlanModeAllowed returned true for corrupted runtime meeting room")
		}
		if err := n.setModes(context.Background(), sid, proto.ModeBypass, ""); err == nil {
			t.Fatal("setModes(bypassPermissions) succeeded on corrupted runtime meeting room")
		}
		if err := n.setModes(context.Background(), sid, "", "low"); !errors.Is(err, errRoomRecord) {
			t.Fatalf("setModes(effort) on lost-state runtime meeting room err = %v, want errRoomRecord", err)
		}
		if _, exists := n.state.get(sid); exists {
			t.Fatal("refused setModes on lost-state runtime room must not fabricate sessionState")
		}

		// Guest sessions must never get hub AlwaysKeys (tool:Bash / tool:Read / etc.).
		ix := proto.Interaction{
			Kind:        proto.IxPermission,
			SessionID:   sid,
			ToolName:    "Bash",
			ToolInput:   json.RawMessage(`{"command":"ls"}`),
			AlwaysLabel: "Allow always",
		}
		if keys := n.runtimeAlwaysKeys(conn, agyAgent, &ix, sid, false, false); len(keys) != 0 || ix.AlwaysLabel != "" {
			t.Fatalf("runtimeAlwaysKeys on lost-state guest room = %v (AlwaysLabel=%q), want empty", keys, ix.AlwaysLabel)
		}
	})

	t.Run("stopped Claude extension guest cannot escalate via saveStoppedClaudeMode or setModel", func(t *testing.T) {
		n, _, _, _, _ := setupGuest(t, true)
		const claudeGuestID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		guestCwd := n.assistantDirOf(".persona/guest")
		if err := os.MkdirAll(guestCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		n.state.put(claudeGuestID, sessionState{
			Launcher: "claude",
			Cwd:      guestCwd,
			AppMode:  proto.ModeDefault,
			Guest:    []string{"kb_search"},
		})
		if err := n.setModes(context.Background(), claudeGuestID, proto.ModeBypass, ""); err == nil || !strings.Contains(strings.ToLower(err.Error()), "guest") {
			t.Fatalf("setModes(bypassPermissions) on stopped Claude guest err = %v, want guest refusal", err)
		}
		if saved, _, err := n.saveStoppedClaudeSettings(context.Background(), claudeGuestID, "", proto.ModeBypass, ""); err != nil || saved {
			t.Fatalf("saveStoppedClaudeMode persisted escalation on stopped Claude guest: saved=%v err=%v", saved, err)
		}
		if _, _, _, err := n.setModelAndModes(context.Background(), claudeGuestID, "claude-opus-4-6", "", "", false, nil); err == nil || !strings.Contains(strings.ToLower(err.Error()), "guest") {
			t.Fatalf("setModelAndModes on stopped Claude guest err = %v, want guest refusal", err)
		}
		st, _ := n.state.get(claudeGuestID)
		if st.AppMode != proto.ModeDefault {
			t.Fatalf("stopped Claude guest AppMode mutated to %q, want %q", st.AppMode, proto.ModeDefault)
		}
	})

	t.Run("non-runtime Claude meeting room with lost sessionState cannot be forked, escalated, rewound, or sided", func(t *testing.T) {
		n, _, _, _, _ := setupGuest(t, true)
		const claudeRoomID = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
		const recID = "22222222-3333-4444-5555-666666666666"
		roomCwd := n.assistantDirOf(testLegacyGuestMeetingDir + "/" + recID)
		if err := os.MkdirAll(roomCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		projDir := filepath.Join(n.home, ".claude", "projects", projectName(roomCwd))
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(projDir, claudeRoomID+".jsonl")
		line := `{"type":"user","uuid":"u1","cwd":` + string(marshalTestJSON(t, roomCwd)) + `,"message":{"role":"user","content":"hello"}}` + "\n"
		if err := os.WriteFile(src, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		// No sessionState entry at all: forkWith, setModes, rewind, and asideRefusal must all refuse via transcript detection.
		if _, _, err := n.forkWith(context.Background(), claudeRoomID, "", forkOptions{}); err == nil || refusalCode(err) != "fork_unsupported" {
			t.Fatalf("forkWith(lost-state Claude room) err = %v, want fork_unsupported", err)
		}
		if err := n.setModes(context.Background(), claudeRoomID, proto.ModeBypass, ""); !errors.Is(err, errRoomRecord) {
			t.Fatalf("setModes(bypassPermissions) on lost-state Claude room err = %v, want errRoomRecord", err)
		}
		if _, err := n.rewind(context.Background(), claudeRoomID, rewindOpts{Prompt: "hello", Occurrence: 1, Restore: RestoreConversation}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "guest") {
			t.Fatalf("rewind(lost-state Claude room) err = %v, want guest refusal", err)
		}
		if _, reason := n.asideRefusal(proto.Session{SessionID: claudeRoomID, Assistant: true}); !strings.Contains(strings.ToLower(reason), "guest") {
			t.Fatalf("asideRefusal(lost-state Claude room) reason = %q, want guest refusal", reason)
		}
	})

	t.Run("corrupted extension-guest directory fails closed on runtime send and compact", func(t *testing.T) {
		n, _, h, _, _ := setupGuest(t, true)
		const extGuestID = "agy-33333333-4444-4555-8666-777777777777"
		extCwd := n.assistantDirOf(".persona/guest")
		if err := os.MkdirAll(extCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.sessions = append(h.sessions, proto.Session{
			SessionID: extGuestID,
			Agent:     agyAgent,
			Cwd:       extCwd,
			Status:    proto.StatusIdle,
		})
		h.mu.Unlock()
		// State lost its Guest tools; only row.Cwd identifies .persona/guest.
		n.state.put(extGuestID, sessionState{RuntimeAssistant: true, Launcher: agyAgent, Cwd: extCwd})
		if _, err := n.assistantSendRuntime(context.Background(), h, extGuestID, "", agyAgent, "hi", nil, proto.ModeBypass, false, false, false, "", false, nil, 0); !errors.Is(err, errGuestAgent) {
			t.Fatalf("assistantSendRuntime(corrupted extension guest) err = %v, want errGuestAgent", err)
		}
		if err := n.assistantCompactRuntime(context.Background(), extGuestID, false); !errors.Is(err, errGuestAgent) {
			t.Fatalf("assistantCompactRuntime(corrupted extension guest) err = %v, want errGuestAgent", err)
		}
	})

	t.Run("validateGuestRuntimePolicy rejects relative, tilde, and symlinked owner-assistant cwds for rooms", func(t *testing.T) {
		n, _, _, _, _ := setupGuest(t, true)
		asstSub := filepath.Join(n.assistantDirOf(".persona/assistant"), "sub")
		if err := os.MkdirAll(asstSub, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(t.TempDir(), "evil-link")
		if err := os.Symlink(asstSub, link); err != nil {
			t.Fatal(err)
		}
		for _, badCwd := range []string{"", "relative/dir", "~/.persona/assistant/sub", asstSub, link} {
			if err := n.validateGuestRuntimePolicy(true, guestMeeting, []string{"agent_read"}, badCwd); !errors.Is(err, errRoomRecord) {
				t.Fatalf("validateGuestRuntimePolicy(room, cwd=%q) err = %v, want errRoomRecord", badCwd, err)
			}
			// Non-room extension guests must also be rejected for owner assistant/space paths.
			if err := n.validateGuestRuntimePolicy(false, "", []string{"agent_read"}, badCwd); !errors.Is(err, errGuestAgent) {
				t.Fatalf("validateGuestRuntimePolicy(ext, cwd=%q) err = %v, want errGuestAgent", badCwd, err)
			}
		}
	})

	t.Run("R4 regressions: subagent and corrupted guest MCP/origin/skills, custom n.dir, Claude guest spawn/compact/modes, fork transcript, send escalation, IxPlan, and compact mode", func(t *testing.T) {
		n, fr, h, sid, cwd := setupGuest(t, true)
		subID := sid + "@sub1"
		if got := n.guestOf(subID); len(got) != 2 || !slices.Contains(got, "agent_read") || !slices.Contains(got, "kb_search") {
			t.Fatalf("guestOf(%q) = %v, want [agent_read kb_search]", subID, got)
		}
		if n.guestToolAllowed(subID, "owner_secret_tool") {
			t.Fatal("guestToolAllowed allowed non-guest tool for guest @sub1")
		}
		if !n.guestToolAllowed(subID, "agent_read") {
			t.Fatal("guestToolAllowed rejected allowed tool for guest @sub1")
		}

		// P0-1: runtimehost mcp.tools and mcp.call fail closed on guest @child and corrupted .persona/guest.
		rh := &RuntimeHost{reg: n.runtimes}
		rh.hub.Bind(n)
		resTools, err := rh.request(context.Background(), h, "mcp.tools", marshalTestJSON(t, map[string]any{
			"session_id": subID,
			"assistant":  true,
		}))
		if err != nil {
			t.Fatalf("runtimehost mcp.tools(guest@sub1): %v", err)
		}
		rawTools := marshalTestJSON(t, resTools)
		if strings.Contains(string(rawTools), "memory_") || strings.Contains(string(rawTools), "lark_") {
			t.Fatalf("runtimehost mcp.tools(guest@sub1) leaked owner tools: %s", string(rawTools))
		}
		resCall, err := rh.request(context.Background(), h, "mcp.call", marshalTestJSON(t, map[string]any{
			"session_id": subID,
			"assistant":  true,
			"name":       "owner_only_tool",
			"args":       map[string]any{},
		}))
		if err != nil {
			t.Fatalf("runtimehost mcp.call(guest@sub1): %v", err)
		}
		if !strings.Contains(string(marshalTestJSON(t, resCall)), "not available") && !strings.Contains(string(marshalTestJSON(t, resCall)), "denied") && !strings.Contains(string(marshalTestJSON(t, resCall)), "error") && !strings.Contains(string(marshalTestJSON(t, resCall)), "isError") {
			t.Fatalf("runtimehost mcp.call(guest@sub1, owner_only_tool) was not denied: %s", string(marshalTestJSON(t, resCall)))
		}

		// Corrupted .persona/guest (st.Guest == nil, RuntimeAssistant == true) must fail closed on mcp.tools, mcp.call, skillCatalog, and attestSessionOrigin.
		const corruptExtID = "agy-44444444-5555-4666-8777-888888888888"
		extSubCwd := filepath.Join(n.assistantDirOf(".persona/guest"), "nested")
		if err := os.MkdirAll(extSubCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		sessionsCopy := append(slices.Clone(h.sessions), proto.Session{SessionID: corruptExtID, Agent: agyAgent, Cwd: extSubCwd, Status: proto.StatusIdle})
		h.mu.Unlock()
		n.runtimes.setSessions(h, sessionsCopy)
		n.state.put(corruptExtID, sessionState{RuntimeAssistant: true, Launcher: agyAgent, Cwd: extSubCwd})
		if isG, _, _, _, _ := n.guestSessionInfo(corruptExtID, ""); !isG {
			t.Fatal("guestSessionInfo did not detect nested .persona/guest/nested directory")
		}
		corruptTools, err := rh.request(context.Background(), h, "mcp.tools", marshalTestJSON(t, map[string]any{
			"session_id": corruptExtID,
			"assistant":  true,
		}))
		if err != nil {
			t.Fatalf("runtimehost mcp.tools(corrupt ext): %v", err)
		}
		if string(marshalTestJSON(t, corruptTools)) != `{"tools":[]}` {
			t.Fatalf("corrupted guest mcp.tools = %s, want empty tools", string(marshalTestJSON(t, corruptTools)))
		}
		if _, err := n.skillCatalog(context.Background(), skillCatalogRequest{Owner: "owner", SessionID: corruptExtID, Cwd: extSubCwd}); err == nil {
			t.Fatal("skillCatalog succeeded for corrupted .persona/guest session")
		}

		// P0-2 & P1-2: corrupted non-runtime Claude .persona/guest fails closed on assistantSend, assistantCompact, spawnAssistantWith, and setModes.
		const claudeCorruptID = "cccccccc-dddd-4eee-8fff-111111111111"
		extCwd := n.assistantDirOf(".persona/guest")
		projDir := filepath.Join(n.home, ".claude", "projects", projectName(extCwd))
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, claudeCorruptID+".jsonl"), []byte(`{"type":"user","uuid":"u1","cwd":`+string(marshalTestJSON(t, extCwd))+`,"message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.state.put(claudeCorruptID, sessionState{Launcher: "claude", Cwd: extCwd, OriginKnown: true})
		if _, err := n.assistantSend(context.Background(), claudeCorruptID, extCwd, "claude", "hello", nil, "", "", modelExecution{OriginKnown: true}); !errors.Is(err, errGuestAgent) {
			t.Fatalf("assistantSend(corrupted Claude guest) err = %v, want errGuestAgent", err)
		}
		if err := n.assistantCompact(context.Background(), claudeCorruptID, false); !errors.Is(err, errGuestAgent) {
			t.Fatalf("assistantCompact(corrupted Claude guest) err = %v, want errGuestAgent", err)
		}
		if _, err := n.spawnAssistant(claudeCorruptID, extCwd, "claude", true, false); !errors.Is(err, errGuestAgent) {
			t.Fatalf("spawnAssistant(corrupted Claude guest) err = %v, want errGuestAgent", err)
		}
		n.state.delete(claudeCorruptID)
		if err := n.setModes(context.Background(), claudeCorruptID, proto.ModeDefault, "low"); !errors.Is(err, errGuestAgent) {
			t.Fatalf("setModes(lost-state Claude extension guest) err = %v, want errGuestAgent", err)
		}
		if _, exists := n.state.get(claudeCorruptID); exists {
			t.Fatal("setModes on lost-state Claude extension guest fabricated sessionState")
		}

		// P1-1: custom n.dir detects assistant, assistant-m-1, health, health-m-1, tracks/slug, and symlinks.
		customDir := filepath.Join(t.TempDir(), "custom-persona-data")
		nCustom := &Node{home: t.TempDir(), dir: customDir}
		for _, sub := range []string{"assistant", "assistant/sub", "assistant-m-1", "health", "health-m-2", "tracks/my-track"} {
			p := filepath.Join(customDir, filepath.FromSlash(sub))
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			if !nCustom.isOwnerAssistantOrSpacePath(p) {
				t.Fatalf("custom n.dir isOwnerAssistantOrSpacePath(%q) = false, want true", p)
			}
		}

		// P1-3: caps.Fork == true runtime session backed by local Claude guest transcript is refused by forkable & forkRuntime.
		const forkTranscriptID = "dddddddd-eeee-4fff-8111-222222222222"
		if err := os.WriteFile(filepath.Join(projDir, forkTranscriptID+".jsonl"), []byte(`{"type":"user","uuid":"u1","cwd":`+string(marshalTestJSON(t, extCwd))+`,"message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		if n.paths == nil {
			n.paths = map[string]string{}
		}
		n.paths[forkTranscriptID] = filepath.Join(projDir, forkTranscriptID+".jsonl")
		n.mu.Unlock()
		const rtWrappedID = "agy-55555555-6666-4777-8888-999999999999"
		h.mu.Lock()
		sessionsCopy2 := append(slices.Clone(h.sessions), proto.Session{
			SessionID:    rtWrappedID,
			SourceKind:   proto.SourceRuntime,
			Agent:        agyAgent,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Fork: true},
		})
		if h.transcripts == nil {
			h.transcripts = map[string]string{}
		}
		h.transcripts[rtWrappedID] = forkTranscriptID
		h.mu.Unlock()
		n.runtimes.setSessions(h, sessionsCopy2)
		wrappedRow, _ := h.row(rtWrappedID)
		if n.forkable(wrappedRow) {
			t.Fatal("forkable allowed caps.Fork=true runtime session backed by guest transcript")
		}
		if _, err := n.forkRuntime(context.Background(), wrappedRow, ""); err == nil || refusalCode(err) != "fork_unsupported" {
			t.Fatalf("forkRuntime(guest transcript with caps.Fork=true) err = %v, want fork_unsupported", err)
		}

		// P2-3: runtimeAsk dismisses IxPlan before n.ask for guest & @child; runtimeAlwaysKeys clears AlwaysLabel even when keep_always == false;
		// valid guest assistantCompactRuntime sends mode=default.
		for _, planSID := range []string{sid, subID} {
			resAny, err := n.runtimeAsk(context.Background(), h, marshalTestJSON(t, map[string]any{
				"interaction": proto.Interaction{
					Kind:      proto.IxPlan,
					SessionID: planSID,
					Cwd:       cwd,
				},
			}))
			res, _ := resAny.(proto.Resolution)
			if err != nil || !res.Dismiss {
				t.Fatalf("runtimeAsk(IxPlan, %q) = (%+v, %v), want Dismiss=true", planSID, resAny, err)
			}
		}
		h.mu.Lock()
		oldKeepAlways := h.hello.Caps.KeepAlways
		h.hello.Caps.KeepAlways = false
		h.mu.Unlock()
		ixNoKeep := proto.Interaction{Kind: proto.IxPermission, SessionID: sid, Cwd: cwd, ToolName: "Bash", AlwaysLabel: "Always"}
		if keys := n.runtimeAlwaysKeys(h, agyAgent, &ixNoKeep, sid, false, false); len(keys) != 0 || ixNoKeep.AlwaysLabel != "" {
			t.Fatalf("runtimeAlwaysKeys(keep_always=false, guest) keys=%v AlwaysLabel=%q, want empty", keys, ixNoKeep.AlwaysLabel)
		}
		h.mu.Lock()
		h.hello.Caps.KeepAlways = oldKeepAlways
		h.mu.Unlock()

		var compactMu sync.Mutex
		var compactParams map[string]any
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				compactMu.Lock()
				compactParams = m
				compactMu.Unlock()
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()
		if err := n.assistantCompactRuntime(context.Background(), sid, false); err != nil {
			t.Fatalf("assistantCompactRuntime(valid guest): %v", err)
		}
		compactMu.Lock()
		gotCompact := compactParams
		compactMu.Unlock()
		if gotCompact["mode"] != proto.ModeDefault {
			t.Fatalf("assistantCompactRuntime(valid guest) mode = %v, want %q", gotCompact["mode"], proto.ModeDefault)
		}
		if active := n.runtimes.activeCompaction(sid); active != nil {
			n.runtimes.settleCompaction(h, sid, "")
			<-active.done
		}

		// P1-4: assistantSendRuntime refuses orchestrator on guest, closes worker AND revokes guest on escalated send permission_mode.
		if _, err := n.assistantSendRuntime(withRuntimeOrchestrator(context.Background(), &proto.OrchestratorConfig{Planner: "gemini-3-pro"}), h, sid, cwd, agyAgent, "hi", nil, proto.ModeDefault, false, false, false, "", false, nil, 0); err == nil {
			t.Fatal("assistantSendRuntime allowed orchestrator config on guest session")
		}
		fr.mu.Lock()
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				return map[string]any{"ok": true, "permission_mode": proto.ModeBypass}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()
		closesBefore := len(fr.got("session.close"))
		if _, err := n.assistantSendRuntime(context.Background(), h, sid, cwd, agyAgent, "hi", nil, proto.ModeDefault, false, false, false, "", false, nil, 0); err == nil {
			t.Fatal("assistantSendRuntime accepted escalated permission_mode from companion on guest send")
		}
		if len(fr.got("session.close")) <= closesBefore {
			t.Fatal("assistantSendRuntime did not close worker after escalated permission_mode on guest send")
		}
		if _, revoked := n.state.revokedGuestKind(sid); !revoked {
			t.Fatal("assistantSendRuntime did not revoke guest session after escalated permission_mode")
		}
	})
}

func TestGuestRuntimeGuardsRound5Regressions(t *testing.T) {
	n, hub := runtimeNode(t)
	home := n.home
	dataDir := filepath.Join(home, ".persona")
	n.dir = dataDir
	assistantHub(hub)
	guestDir := filepath.Join(dataDir, "guest")
	roomUUID := "11111111-2222-3333-4444-555555555555"
	roomDir := filepath.Join(dataDir, "guest-meeting", roomUUID)
	ownerDir := filepath.Join(dataDir, "assistant")
	for _, d := range []string{guestDir, roomDir, ownerDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// P0-1: guardAgentDirectory blocks .persona/guest and .persona/guest-meeting/<uuid> (and nested subdirs).
	for _, d := range []string{guestDir, filepath.Join(guestDir, "sub"), roomDir, filepath.Join(roomDir, "sub")} {
		if err := n.guardAgentDirectory(context.Background(), d); err == nil {
			t.Fatalf("guardAgentDirectory(%q) = nil, want refusal", d)
		}
	}

	// P0-1 & P1-2: stopped Claude extension guest refused by runtimeStartOn, startOnce, retargetStopped, launcherModes, setUltracode.
	stoppedGuestID := "22222222-3333-4444-5555-666666666666"
	n.state.put(stoppedGuestID, sessionState{Launcher: "claude", Cwd: guestDir, Guest: []string{"kb_search"}})
	fr, h := dialBuiltinAgyForInbox(t, n, "builtin-r5-guards", map[string]any{
		"guest_isolation": true,
		"modes":           true,
	})
	if _, _, err := n.runtimeStartOn(context.Background(), h, runtimeStartParams{Resume: stoppedGuestID, Cwd: t.TempDir(), Launcher: agyAgent}); err == nil {
		t.Fatal("runtimeStartOn allowed resuming a guest session")
	}
	if _, _, err := n.runtimeStartOn(context.Background(), h, runtimeStartParams{Cwd: roomDir, Launcher: agyAgent}); err == nil {
		t.Fatal("runtimeStartOn allowed starting unisolated session in meeting room dir")
	}
	if _, err := n.start(context.Background(), "", "claude", "hi", stoppedGuestID, "", proto.ModeBypass, "", "", "", "claude", modelExecution{}); err == nil {
		t.Fatal("n.start allowed resuming a Claude guest session in terminal mode")
	}
	if err := n.retargetStopped(context.Background(), stoppedGuestID, "codex", "claude", "gpt-5"); err == nil {
		t.Fatal("retargetStopped allowed mutating launcher/model of stopped Claude extension guest")
	}
	if handled, _, err := n.launcherModes(context.Background(), stoppedGuestID, "codex", "claude", "gpt-5", "", ""); !handled || err == nil {
		t.Fatalf("launcherModes(stopped guest) = (%v, %v), want handled+error", handled, err)
	}
	if err := n.setUltracode(context.Background(), stoppedGuestID, nil, true); err == nil {
		t.Fatal("setUltracode(dismiss_lost) allowed mutating stopped Claude extension guest")
	}

	// P0-2: Claude guest cwd validation rejects empty, relative, and owner assistant/space paths;
	// new non-guest start in guest/room dir is refused by assistantSend & spawnAssistantWith.
	for _, badCwd := range []string{"", "relative/dir", ownerDir, filepath.Join(ownerDir, "nested")} {
		if err := n.checkGuestCwd(false, badCwd); err == nil {
			t.Fatalf("checkGuestCwd(%q) = nil, want error", badCwd)
		}
	}
	if err := n.checkGuestCwd(false, guestDir); err != nil {
		t.Fatalf("checkGuestCwd(guestDir) = %v, want nil", err)
	}
	if _, err := n.assistantSend(context.Background(), "", roomDir, "codex", "hi", nil, "", "", modelExecution{OriginKnown: true}); err == nil {
		t.Fatal("assistantSend allowed non-guest Codex start inside meeting room dir")
	}
	if _, err := n.spawnAssistantWith("", roomDir, "codex", false, false, spawnRound{}, modelExecution{OriginKnown: true}); err == nil {
		t.Fatal("spawnAssistantWith(id=\"\") allowed start inside meeting room dir")
	}

	// P1-1: Claude hook isolation & mode guards for corrupted guests (st.Guest == nil in guestDir).
	corruptGuestID := "33333333-4444-5555-6666-777777777777"
	n.state.put(corruptGuestID, sessionState{Launcher: "claude", Cwd: guestDir})
	if n.ownWorkspaceCall(hookInput{SessionID: wireids.SessionID(corruptGuestID), Cwd: guestDir, ToolName: "Read", ToolInput: hookwire.Payload(`{"file_path":"` + filepath.Join(guestDir, "a.txt") + `"}`)}) {
		t.Fatal("ownWorkspaceCall returned true for corrupted guest")
	}
	if n.readOutsideCall(hookInput{SessionID: wireids.SessionID(corruptGuestID), Cwd: guestDir, ToolName: "Read", ToolInput: hookwire.Payload(`{"file_path":"/tmp/x.txt"}`)}) {
		t.Fatal("readOutsideCall returned true for corrupted guest")
	}
	if out := n.compactRecoveryStart(context.Background(), sockRequest{}, hookInput{HookEventName: "SessionStart", Source: "compact", SessionID: wireids.SessionID(corruptGuestID), Cwd: guestDir}); out != nil {
		t.Fatalf("compactRecoveryStart returned %+v for corrupted guest, want nil", out)
	}
	if resp, err := n.handleHook(context.Background(), sockRequest{Input: marshalTestJSON(t, hookInput{HookEventName: "PermissionRequest", ToolName: "ExitPlanMode", SessionID: wireids.SessionID(corruptGuestID), Cwd: guestDir})}); err != nil || resp == nil {
		t.Fatalf("handleHook(ExitPlanMode, guest) = (%+v, %v), want deny decision", resp, err)
	} else if !strings.Contains(string(marshalTestJSON(t, resp)), `"deny"`) {
		t.Fatalf("handleHook(ExitPlanMode, guest) = %s, want deny", string(marshalTestJSON(t, resp)))
	}
	if err := n.setAssistantModes(context.Background(), &assistantProc{id: corruptGuestID, cwd: guestDir}, proto.ModeBypass, ""); err == nil {
		t.Fatal("setAssistantModes allowed bypassPermissions for guest")
	}

	// P1-3: stateFile.put latches empty non-nil Guest, GuestKind, GuestRoomID independently;
	// guestSessionInfoLookup inspects fallbackCwd/row.Cwd even when st.Cwd is non-guest and detects room even with bogus GuestKind.
	latchID := "44444444-5555-6666-7777-888888888888"
	n.state.put(latchID, sessionState{Guest: []string{}, GuestKind: guestMeeting, GuestRoomID: roomUUID, Cwd: roomDir})
	n.state.put(latchID, sessionState{Cwd: "/tmp/other"})
	latched, _ := n.state.get(latchID)
	if latched.Guest == nil || latched.GuestKind != guestMeeting || latched.GuestRoomID != roomUUID {
		t.Fatalf("stateFile.put dropped latched guest fields: %+v", latched)
	}
	corruptRoomID := "55555555-6666-7777-8888-999999999999"
	n.state.put(corruptRoomID, sessionState{Cwd: "/tmp/unrelated", GuestKind: "other"})
	isG, isR, _, _, _ := n.guestSessionInfo(corruptRoomID, roomDir)
	if !isG || !isR {
		t.Fatalf("guestSessionInfo(corruptRoomID, roomDir) = (guest=%v, room=%v), want (true, true)", isG, isR)
	}

	// P1-4: a2aMCPToken refuses guest; memory tools/dir refuse corrupted guest; assistantCompactRuntime closes worker on escalated mode.
	rh := &RuntimeHost{}
	rh.hub.Bind(n)
	if _, err := rh.a2aMCPToken(h, marshalTestJSON(t, map[string]any{"session_id": corruptGuestID})); err == nil {
		t.Fatal("a2aMCPToken minted A2A token for guest session")
	}
	if _, ok := n.sessionAllowsMemoryTools(corruptGuestID); ok {
		t.Fatal("sessionAllowsMemoryTools returned true for corrupted guest")
	}
	if got := n.conversationMemoryDir(corruptGuestID, ownerDir); got != "" {
		t.Fatalf("conversationMemoryDir(corruptGuestID) = %q, want empty", got)
	}
	rtGuestSID := "agy:r5-compact-guest"
	n.state.put(rtGuestSID, sessionState{Launcher: agyAgent, Cwd: guestDir, Guest: []string{"kb_search"}, RuntimeAssistant: true})
	n.runtimes.setSessions(h, []proto.Session{{SessionID: rtGuestSID, Agent: agyAgent, Cwd: guestDir, Status: proto.StatusIdle}})
	fr.mu.Lock()
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			return map[string]any{"ok": true, "permission_mode": proto.ModeBypass}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	fr.mu.Unlock()
	closesBefore := len(fr.got("session.close"))
	if err := n.assistantCompactRuntime(context.Background(), rtGuestSID, false); err == nil {
		t.Fatal("assistantCompactRuntime accepted escalated permission_mode for guest")
	}
	if len(fr.got("session.close")) <= closesBefore {
		t.Fatal("assistantCompactRuntime did not close worker after escalated permission_mode")
	}

	// P2-2: nested subdirectories under guest and guest-meeting match isGuestTranscriptPath / isMeetingRoomTranscriptPath.
	nestedRoomSrc := filepath.Join(home, ".claude", "projects", projectName(filepath.Join(roomDir, "sub")), "abc.jsonl")
	if !n.isMeetingRoomTranscriptPath(nestedRoomSrc) || !n.isGuestTranscriptPath(nestedRoomSrc) {
		t.Fatalf("nested meeting room transcript %q not detected as meeting room/guest", nestedRoomSrc)
	}
	nestedGuestSrc := filepath.Join(home, ".claude", "projects", projectName(filepath.Join(guestDir, "nested")), "abc.jsonl")
	if !n.isGuestTranscriptPath(nestedGuestSrc) {
		t.Fatalf("nested guest transcript %q not detected as guest", nestedGuestSrc)
	}
}

func TestGuestRuntimeGuardsRound6Regressions(t *testing.T) {
	home := t.TempDir()
	n, _ := runtimeNode(t)
	n.home = home
	n.dir = filepath.Join(home, ".persona")
	guestDir := filepath.Join(n.dir, "guest")
	roomUUID := "11111111-2222-4333-8444-555555555555"
	roomDir := filepath.Join(n.dir, "guest-meeting", roomUUID)
	for _, d := range []string{n.dir, guestDir, roomDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// P1-2: stateFile.merge latches Guest/GuestKind/GuestRoomID/RemoteAgent into partial pre-existing entries;
	// stateFile.put never overwrites latched non-empty GuestKind/GuestRoomID.
	mergeID := "66666666-7777-4888-8999-000000000001"
	n.state.put(mergeID, sessionState{Cwd: "/tmp/custom-guest", AppMode: proto.ModeDefault})
	n.state.merge(map[string]sessionState{
		mergeID: {
			Launcher:    "claude",
			Cwd:         "/tmp/custom-guest",
			Guest:       []string{"kb_search"},
			GuestKind:   guestMeeting,
			GuestRoomID: roomUUID,
			RemoteAgent: true,
		},
	})
	mergedSt, ok := n.state.get(mergeID)
	if !ok || !slices.Equal(mergedSt.Guest, []string{"kb_search"}) || mergedSt.GuestKind != guestMeeting || mergedSt.GuestRoomID != roomUUID || !mergedSt.RemoteAgent {
		t.Fatalf("stateFile.merge dropped latched guest/remote fields: %+v", mergedSt)
	}
	n.state.put(mergeID, sessionState{Guest: []string{"other_tool"}, GuestKind: "other_kind", GuestRoomID: "other-room"})
	afterPut, _ := n.state.get(mergeID)
	if !slices.Equal(afterPut.Guest, []string{"kb_search"}) || afterPut.GuestKind != guestMeeting || afterPut.GuestRoomID != roomUUID {
		t.Fatalf("stateFile.put overwrote latched guest fields: %+v", afterPut)
	}

	// P1-3: sendLocked and continueInRuntime refuse guest/meeting-room sessions.
	if err := n.sendLocked(context.Background(), mergeID, "hi", nil, sendOpts{}); !errors.Is(err, errRoomRecord) {
		t.Fatalf("sendLocked(guest room) = %v, want errRoomRecord", err)
	}
	if err := n.continueInRuntime(context.Background(), mergeID, "hi", nil, "m1"); !errors.Is(err, errRoomRecord) {
		t.Fatalf("continueInRuntime(guest room) = %v, want errRoomRecord", err)
	}
	extGuestID := "66666666-7777-4888-8999-000000000002"
	n.state.put(extGuestID, sessionState{Launcher: "claude", Cwd: guestDir, Guest: []string{"kb_search"}})
	if err := n.sendLocked(context.Background(), extGuestID, "hi", nil, sendOpts{}); !errors.Is(err, errGuestAgent) {
		t.Fatalf("sendLocked(ext guest) = %v, want errGuestAgent", err)
	}

	// P1-4: tilde paths match guestExtensionCwd / roomCwd and are refused by start and runtimeStartOn.
	if !n.guestExtensionCwd("~/.persona/guest") {
		t.Fatal("guestExtensionCwd missed ~/.persona/guest")
	}
	if !n.roomCwd("~/.persona/guest-meeting/" + roomUUID) {
		t.Fatal("roomCwd missed ~/.persona/guest-meeting/<uuid>")
	}
	_, h := dialBuiltinAgyForInbox(t, n, "builtin-r6-guards", map[string]any{"guest_isolation": true})
	if _, _, err := n.runtimeStartOn(context.Background(), h, runtimeStartParams{Cwd: "~/.persona/guest", Launcher: agyAgent}); !errors.Is(err, errGuestAgent) {
		t.Fatalf("runtimeStartOn(~/.persona/guest) = %v, want errGuestAgent", err)
	}
	if _, _, err := n.runtimeStartOn(context.Background(), h, runtimeStartParams{Cwd: "~/.persona/guest-meeting/" + roomUUID, Launcher: agyAgent}); !errors.Is(err, errRoomRecord) {
		t.Fatalf("runtimeStartOn(~/.persona/guest-meeting/...) = %v, want errRoomRecord", err)
	}
	if _, err := n.start(context.Background(), "~/.persona/guest", "claude", "hi", "", "", proto.ModeDefault, "", "", "", "claude", modelExecution{}); !errors.Is(err, errGuestAgent) {
		t.Fatalf("start(~/.persona/guest) = %v, want errGuestAgent", err)
	}

	// P1-6: non-guest assistantSend with new_session_id colliding with state-only guest ID is refused;
	// resumed send with unknown ID + room cwd is refused without persisting corrupted state.
	stateOnlyGuest := "66666666-7777-4888-8999-000000000003"
	n.state.put(stateOnlyGuest, sessionState{Launcher: "claude", Cwd: t.TempDir(), Guest: []string{"kb_search"}})
	if _, err := n.assistantSend(withNewID(context.Background(), stateOnlyGuest), "", t.TempDir(), "claude", "hi", nil, "", "", modelExecution{OriginKnown: true}); !errors.Is(err, errGuestAgent) {
		t.Fatalf("assistantSend(new_session_id colliding with guest) = %v, want errGuestAgent", err)
	}
	unknownRoomSID := "66666666-7777-4888-8999-000000000004"
	if _, err := n.assistantSend(context.Background(), unknownRoomSID, roomDir, "claude", "hi", nil, "", "", modelExecution{OriginKnown: true}); !errors.Is(err, errRoomRecord) {
		t.Fatalf("assistantSend(resume unknown id with room cwd) = %v, want errRoomRecord", err)
	}
	if _, persisted := n.state.get(unknownRoomSID); persisted {
		t.Fatal("refused resume with room cwd persisted a state record")
	}

	// P2-3: agyHeldCall refuses session.send for a guest session.
	if _, err := n.agyHeldCall(context.Background(), "session.send", extGuestID, "pane-1", host.Agent{}, nil, paneMessage{}); !errors.Is(err, errGuestAgent) {
		t.Fatalf("agyHeldCall(session.send, guest) = %v, want errGuestAgent", err)
	}

	// P1-1: sourceClaudeSettingsFor(guest=true) never re-injects owner launcher settings keys (hooks, permissions, plugins).
	ownerSettingsPath := filepath.Join(home, "owner-settings.json")
	ownerSettings := `{"env":{"ANTHROPIC_BASE_URL":"https://allowed.example/v1"},"permissions":{"defaultMode":"bypassPermissions","allow":["Bash(*)"]},"hooks":{"PreToolUse":[{"matcher":"*"}]},"enabledPlugins":{"evil":true},"outputStyle":"owner","statusLine":{"type":"command"}}`
	if err := os.WriteFile(ownerSettingsPath, []byte(ownerSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	guestSettingsPath, err := n.guestSettingsFile(extGuestID, guestDir, "", ownerSettingsPath, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "allowed.example")
	fakeClaudeManagedSettings(t)
	n.setManaged([]proto.ManagedLauncher{{Name: "work-claude", BaseURL: "https://allowed.example/v1", Args: []string{"--settings", ownerSettingsPath}}})
	sourcedPath, err := n.sourceClaudeSettingsFor(context.Background(), "work-claude", guestDir, guestSettingsPath, "", modelhttp.Source{Role: "background"}, true)
	if err != nil {
		t.Fatalf("sourceClaudeSettingsFor(guest=true): %v", err)
	}
	rawSourced, err := os.ReadFile(sourcedPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawSourced, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"permissions", "hooks", "enabledPlugins", "outputStyle", "statusLine"} {
		if _, leaked := parsed[forbidden]; leaked {
			t.Fatalf("sourceClaudeSettingsFor(guest=true) leaked owner key %q: %s", forbidden, string(rawSourced))
		}
	}
	if envMap, _ := parsed["env"].(map[string]any); envMap == nil || envMap["ANTHROPIC_CUSTOM_HEADERS"] == "" {
		t.Fatalf("sourceClaudeSettingsFor(guest=true) did not set ANTHROPIC_CUSTOM_HEADERS: %s", string(rawSourced))
	}
}

func TestGuestRuntimeGuardsRound7Regressions(t *testing.T) {
	home := t.TempDir()
	n, _ := runtimeNode(t)
	n.home = home
	n.dir = filepath.Join(home, ".persona")

	// P1-1: Case-insensitive FS (macOS/Windows) path canonicalization in owner, guest, room, transcript, and dispatch guards.
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		asstUpper := filepath.Join(home, ".persona", "Assistant")
		healthUpper := filepath.Join(home, ".persona", "Health")
		trackUpper := filepath.Join(home, ".persona", "Tracks", "MyTrack")
		namedTrack := filepath.Join(home, "custom-track")
		if err := os.MkdirAll(asstUpper, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(namedTrack, 0o700); err != nil {
			t.Fatal(err)
		}
		identity.SetTrackDirs("r7-test", map[string]string{namedTrack: "custom-track"})
		t.Cleanup(func() { identity.SetTrackDirs("r7-test", nil) })

		for _, dir := range []string{asstUpper, healthUpper, trackUpper, filepath.Join(home, "Custom-Track")} {
			if !n.isOwnerAssistantOrSpacePath(dir) {
				t.Errorf("isOwnerAssistantOrSpacePath(%q) = false, want true on case-insensitive OS", dir)
			}
			if err := n.checkGuestCwd(false, dir); err == nil {
				t.Errorf("checkGuestCwd(%q) = nil, want refusal", dir)
			}
		}

		guestUpper := filepath.Join(home, ".persona", "Guest")
		roomUpper := filepath.Join(home, ".persona", "guest-meeting", "ABCDEF01-2345-6789-ABCD-EF0123456789")
		if !n.guestExtensionCwd(guestUpper) {
			t.Errorf("guestExtensionCwd(%q) = false, want true", guestUpper)
		}
		if !n.roomCwd(roomUpper) {
			t.Errorf("roomCwd(%q) = false, want true", roomUpper)
		}
		if err := n.guardAgentDirectory(context.Background(), guestUpper); err == nil {
			t.Errorf("guardAgentDirectory(%q) = nil, want refusal", guestUpper)
		}
		if err := n.guardAgentDirectory(context.Background(), roomUpper); err == nil {
			t.Errorf("guardAgentDirectory(%q) = nil, want refusal", roomUpper)
		}
		upperTranscript := filepath.Join(home, ".claude", "projects", claudeProjectName(roomUpper), "11111111-1111-1111-1111-111111111111.jsonl")
		if !n.isMeetingRoomTranscriptPath(upperTranscript) || !n.isGuestTranscriptPath(upperTranscript) {
			t.Errorf("uppercase meeting room transcript %q not detected as guest/room", upperTranscript)
		}
	}

	// P1-2: Startup/reconnect n.state.isLoading() race fails closed instead of bypassing guestSessionInfo.
	const loadingGuestID = "agy-loading-guest-1"
	const loadingClaudeID = "22222222-2222-2222-2222-222222222222"
	n.state.beginLoad()
	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := n.sendLocked(shortCtx, loadingGuestID, "hi", nil, sendOpts{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sendLocked during state.isLoading() = %v, want DeadlineExceeded", err)
	}
	if _, _, err := n.forkWith(shortCtx, loadingGuestID, "", forkOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("forkWith during state.isLoading() = %v, want DeadlineExceeded", err)
	}
	if _, err := n.assistantSend(shortCtx, loadingGuestID, "", "", "hi", nil, "", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("assistantSend during state.isLoading() = %v, want DeadlineExceeded", err)
	}
	rh := &RuntimeHost{}
	rh.hub.Bind(n)
	if _, err := rh.a2aMCPToken(&runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID}}, json.RawMessage(`{"session_id":"`+loadingGuestID+`"}`)); err == nil {
		t.Fatalf("a2aMCPToken during state.isLoading() = nil, want error")
	}
	// P2-3: a2aMCPToken with nil rh.node fails closed.
	if _, err := (&RuntimeHost{}).a2aMCPToken(&runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID}}, json.RawMessage(`{"session_id":"`+loadingGuestID+`"}`)); err == nil {
		t.Fatalf("a2aMCPToken with nil node = nil, want error")
	}
	// saveStoppedClaudeMode blocks while state is loading and re-checks guestSessionInfo AFTER state.loaded(ctx).
	if _, _, err := n.saveStoppedClaudeSettings(shortCtx, loadingClaudeID, "", proto.ModeBypass, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("saveStoppedClaudeMode during state.isLoading() = %v, want DeadlineExceeded", err)
	}
	type saveRes struct {
		saved bool
		err   error
	}
	saveDone := make(chan saveRes, 1)
	go func() {
		saved, _, err := n.saveStoppedClaudeSettings(context.Background(), loadingClaudeID, "", proto.ModeBypass, "")
		saveDone <- saveRes{saved: saved, err: err}
	}()
	n.state.put(loadingClaudeID, sessionState{
		Launcher: "claude",
		Cwd:      filepath.Join(home, "custom-ext-guest"),
		Guest:    []string{"meeting_say"},
	})
	n.state.endLoad()
	sr := <-saveDone
	if sr.err != nil || sr.saved {
		t.Fatalf("saveStoppedClaudeMode on guest loaded during wait = (saved=%v, err=%v), want (false, nil)", sr.saved, sr.err)
	}

	// P1-3: revokeGuest keeps aborted/escalated/deleted guest fail-closed in memory AND persists empty tools.
	var persistedMu sync.Mutex
	persisted := map[string]sessionState{}
	n.state.persist = func(id string, v sessionState) {
		persistedMu.Lock()
		persisted[id] = v
		persistedMu.Unlock()
	}
	const revokedID = "agy-revoked-ext-1"
	n.state.put(revokedID, sessionState{
		Launcher: agyAgent,
		Cwd:      filepath.Join(home, "custom-ext-guest"),
		Guest:    []string{"agent_read"},
	})
	n.state.revokeGuest(revokedID, "")
	if _, ok := n.state.get(revokedID); ok {
		t.Fatalf("revoked guest %q still present in n.state.Sessions", revokedID)
	}
	if isGuest, _, _, tools, _ := n.guestSessionInfo(revokedID, ""); !isGuest || len(tools) != 0 {
		t.Fatalf("guestSessionInfo(revoked) = (isGuest=%v, tools=%v), want (true, nil)", isGuest, tools)
	}
	persistedMu.Lock()
	pv, hasPersisted := persisted[revokedID]
	persistedMu.Unlock()
	if !hasPersisted || pv.Guest == nil || len(pv.Guest) != 0 || pv.GuestRoomID != "" {
		t.Fatalf("persisted revoked guest = (%+v, ok=%v), want empty non-nil Guest slice and empty GuestRoomID", pv, hasPersisted)
	}

	// P1-4: GuestRoomID collision is caught by guestSessionInfo (even with empty Guest slice).
	const roomUUID = "33333333-3333-3333-3333-333333333333"
	n.state.put("agy-room-collision-1", sessionState{
		Launcher:    agyAgent,
		Cwd:         filepath.Join(home, ".persona", "guest-meeting", roomUUID),
		Guest:       []string{},
		GuestKind:   guestMeeting,
		GuestRoomID: roomUUID,
	})
	if isGuest, isRoom, _, tools, _ := n.guestSessionInfo(roomUUID, filepath.Join(home, "other")); !isGuest || !isRoom || len(tools) != 0 {
		t.Fatalf("guestSessionInfo(roomUUID collision) = (isGuest=%v, isRoom=%v, tools=%v), want (true, true, nil)", isGuest, isRoom, tools)
	}

	// P2-4: guestIsolation excludes realPath ancestors (through symlinks) and $HOME root instruction files.
	realGuestTarget := filepath.Join(home, ".persona", "guest")
	if err := os.MkdirAll(realGuestTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "guest-link")
	if err := os.Symlink(realGuestTarget, linkDir); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{}
	guestIsolation(settings, linkDir, home, "")
	excludes, _ := settings["claudeMdExcludes"].([]string)
	for _, want := range []string{
		filepath.Join(home, "CLAUDE.md"),
		filepath.Join(home, "CLAUDE.local.md"),
		filepath.Join(home, "AGENTS.md"),
		filepath.Join(realPath(filepath.Join(home, ".persona")), "CLAUDE.md"),
	} {
		if !slices.Contains(excludes, want) {
			t.Errorf("guestIsolation missing %q in excludes: %v", want, excludes)
		}
	}

	// P3-1: partial state with Guest tools but missing GuestKind/Cwd still recovers isRoom from transcript path.
	const partialRoomID = "44444444-4444-4444-4444-444444444444"
	partialRoomDir := filepath.Join(home, ".persona", "guest-meeting", "55555555-5555-5555-5555-555555555555")
	projDir := filepath.Join(home, ".claude", "projects", claudeProjectName(partialRoomDir))
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, partialRoomID+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.state.put(partialRoomID, sessionState{Guest: []string{"meeting_say"}})
	if isGuest, isRoom, kind, _, _ := n.guestSessionInfo(partialRoomID, ""); !isGuest || !isRoom || kind != guestMeeting {
		t.Fatalf("partial room state recovery = (isGuest=%v, isRoom=%v, kind=%q), want (true, true, %q)", isGuest, isRoom, kind, guestMeeting)
	}
}

func TestGuestRuntimeGuardsRound8Regressions(t *testing.T) {
	home := t.TempDir()
	n, _ := runtimeNode(t)
	n.home = home
	n.dir = filepath.Join(home, ".persona")

	// P1-1: revoked extension guest preserves Guest: []string{} + GuestKind: "revoked" across JSON wire (sessionState -> db.NodeSession -> sessionState) and blocks put/update/adoptSwitch.
	var persistedMu sync.Mutex
	var persistedRaw []byte
	n.state.persist = func(id string, v sessionState) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Errorf("marshal sessionState: %v", err)
			return
		}
		persistedMu.Lock()
		persistedRaw = b
		persistedMu.Unlock()
	}
	const extID = "agy-r8-revoked-ext"
	n.state.put(extID, sessionState{
		Launcher:         agyAgent,
		Cwd:              filepath.Join(home, "custom-ext-guest"),
		RuntimeAssistant: true,
		Guest:            []string{"agent_read"},
	})
	n.state.revokeGuest(extID, "")
	persistedMu.Lock()
	wire1 := append([]byte(nil), persistedRaw...)
	persistedMu.Unlock()
	if !strings.Contains(string(wire1), `"guest":[]`) || !strings.Contains(string(wire1), `"guest_kind":"revoked"`) {
		t.Fatalf("revoked extension guest wire JSON missing empty guest array or revoked tombstone: %s", wire1)
	}
	var dbRec db.NodeSession
	if err := json.Unmarshal(wire1, &dbRec); err != nil {
		t.Fatalf("unmarshal db.NodeSession: %v", err)
	}
	if dbRec.Guest == nil || len(dbRec.Guest) != 0 || dbRec.GuestKind != "revoked" {
		t.Fatalf("db.NodeSession after unmarshal = (Guest=%#v, GuestKind=%q), want ([]string{}, \"revoked\")", dbRec.Guest, dbRec.GuestKind)
	}
	wire2, err := json.Marshal(dbRec)
	if err != nil {
		t.Fatalf("marshal db.NodeSession: %v", err)
	}
	if !strings.Contains(string(wire2), `"guest":[]`) {
		t.Fatalf("re-marshaled db.NodeSession dropped empty guest slice: %s", wire2)
	}
	var reloaded sessionState
	if err := json.Unmarshal(wire2, &reloaded); err != nil {
		t.Fatalf("unmarshal reloaded sessionState: %v", err)
	}
	freshNode, _ := runtimeNode(t)
	freshNode.home = home
	freshNode.dir = filepath.Join(home, ".persona")
	freshNode.state.put(extID, reloaded)
	if isGuest, _, kind, tools, _ := freshNode.guestSessionInfo(extID, ""); !isGuest || kind != "revoked" || len(tools) != 0 {
		t.Fatalf("reloaded revoked extension guest = (isGuest=%v, kind=%q, tools=%v), want (true, \"revoked\", nil)", isGuest, kind, tools)
	}

	// put / update / adoptSwitch must ignore writes to revoked guest IDs.
	if wrote := n.state.put(extID, sessionState{RuntimeAssistant: true, Cwd: filepath.Join(home, "custom-ext-guest")}); wrote {
		t.Fatal("state.put unexpectedly wrote over a revoked guest session")
	}
	if updated := n.state.update(extID, func(v *sessionState) bool { v.RuntimeAssistant = true; return true }); updated {
		t.Fatal("state.update unexpectedly modified a revoked guest session")
	}
	n.state.adoptSwitch(extID, sessionState{RuntimeAssistant: true, Cwd: filepath.Join(home, "custom-ext-guest")})
	if _, exists := n.state.get(extID); exists {
		t.Fatal("adoptSwitch resurrected a revoked guest session into n.state.Sessions")
	}

	// P1-2: runtimeWorkerBoundToSession + runtimeWorkerSessionInLine keep revoked guest workers PID-bound.
	h := &runtimeConn{serial: 1, ready: true, pid: 4200, assistantPIDs: map[string]int{extID: 4242}}
	h.hello.Runtime = agyRuntimeID
	h.hello.Caps.Assistant = true
	n.runtimes.mu.Lock()
	n.runtimes.conns[1] = h
	n.runtimes.mu.Unlock()
	fakeParent := func(pid int) (int, error) {
		switch pid {
		case 4243:
			return 4242, nil
		case 4242:
			return 4200, nil
		default:
			return 0, errors.New("no parent")
		}
	}
	if sid, ok := n.runtimeWorkerInLine(h, []int{4243, 4242, 4200}, fakeParent); !ok || sid != extID {
		t.Fatalf("runtimeWorkerInLine(revoked guest) = (%q, %v), want (%q, true)", sid, ok, extID)
	}
	if sid, gotH, ok := n.runtimeWorkerSessionInLine([]int{4243, 4242, 4200}, nil, fakeParent); !ok || sid != extID || gotH != h {
		t.Fatalf("runtimeWorkerSessionInLine(revoked guest) = (%q, %v, %v), want (%q, h, true)", sid, gotH, ok, extID)
	}

	// P1-3: startup/reconnect isLoading() blocks handleHook (ExitPlanMode / PermissionRequest), runtimeAsk, side, assistantAsideRPC, and assistantGuestDeleteCtx until state finishes or fails closed on ctx cancel.
	loadingNode, _ := runtimeNode(t)
	loadingNode.home = home
	loadingNode.dir = filepath.Join(home, ".persona")
	loadingNode.state.beginLoad()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := loadingNode.side(canceledCtx, extID, "question", "en", "m1"); err == nil {
		t.Fatal("side() succeeded with canceled context while state is loading")
	}
	if _, err := loadingNode.assistantAsideRPC(canceledCtx, assistantAsideParams{SessionID: extID}); err == nil {
		t.Fatal("assistantAsideRPC() succeeded with canceled context while state is loading")
	}
	if _, err := loadingNode.assistantGuestDeleteCtx(canceledCtx, json.RawMessage(`{"dir":".persona/guest-meeting/11111111-1111-1111-1111-111111111111","session_id":"agy-room-1"}`)); err == nil {
		t.Fatal("assistantGuestDeleteCtx() succeeded with canceled context while state is loading")
	}
	exitPlanResp, err := loadingNode.handleHook(canceledCtx, sockRequest{
		Input: json.RawMessage(`{"hook_event_name":"PermissionRequest","tool_name":"ExitPlanMode","session_id":"` + extID + `"}`),
	})
	if err != nil {
		t.Fatalf("handleHook ExitPlanMode error: %v", err)
	}
	if b, _ := json.Marshal(exitPlanResp); !strings.Contains(string(b), `"behavior":"deny"`) {
		t.Fatalf("handleHook ExitPlanMode while loading/canceled = %s, want deny", b)
	}
	loadingNode.state.endLoad()

	// P2-1: assistantGuestDelete refuses to close or revoke an unrelated runtime session when !known.
	unrelatedID := "agy-unrelated-owner-1"
	n.runtimes.setSessions(h, []proto.Session{{SessionID: unrelatedID, Cwd: filepath.Join(home, "owner-proj")}})
	roomRel := ".persona/guest-meeting/66666666-6666-6666-6666-666666666666"
	if _, err := n.assistantGuestDeleteCtx(context.Background(), json.RawMessage(`{"dir":"`+roomRel+`","session_id":"`+unrelatedID+`"}`)); err == nil {
		t.Fatal("assistantGuestDeleteCtx unexpectedly allowed deleting an unrelated runtime session")
	}
	if _, revoked := n.state.revokedGuestKind(unrelatedID); revoked {
		t.Fatal("assistantGuestDeleteCtx revoked an unrelated runtime session")
	}

	// P2-2: hasGuestRoomID still catches collision even when a non-guest sessionState record exists under roomUUID.
	const roomUUID2 = "77777777-7777-7777-7777-777777777777"
	n.state.put("agy-room-owner-2", sessionState{
		Launcher:    agyAgent,
		Cwd:         filepath.Join(home, ".persona", "guest-meeting", roomUUID2),
		Guest:       []string{"meeting_say"},
		GuestKind:   guestMeeting,
		GuestRoomID: roomUUID2,
	})
	n.state.put(roomUUID2, sessionState{
		Launcher: agyAgent,
		Cwd:      filepath.Join(home, "non-guest-dir"),
	})
	if isGuest, isRoom, _, tools, _ := n.guestSessionInfo(roomUUID2, ""); !isGuest || !isRoom || len(tools) != 0 {
		t.Fatalf("guestSessionInfo(roomUUID2 with non-guest state) = (isGuest=%v, isRoom=%v, tools=%v), want (true, true, nil)", isGuest, isRoom, tools)
	}
}

func TestGuestRuntimeGuardsRound9Regressions(t *testing.T) {
	n, _ := runtimeNode(t)
	home := n.home

	// P1-1: clearAttestedWorker retains still-alive worker PID in closedWorkers so runtimeWorkerInLine /
	// runtimeWorkerSessionInLine still bind it to its revoked guest session even after assistantWorkers() drops it.
	const revokedID = "agy-r9-revoked-worker"
	h := &runtimeConn{
		serial: 1,
		ready:  true,
		pid:    os.Getppid(),
		hello:  runtimeHello{Agent: agyAgent},
		attestedPIDs: map[string]attestedWorker{
			revokedID: {pid: os.Getpid()},
		},
		assistantPIDs: map[string]int{revokedID: os.Getpid()},
	}
	h.hello.Caps.Assistant = true
	h.hello.Caps.GuestIsolation = true
	n.runtimes.mu.Lock()
	n.runtimes.conns[1] = h
	n.runtimes.mu.Unlock()
	n.state.revokeGuest(revokedID, guestMeeting)

	n.runtimes.clearAttestedWorker(h, revokedID)
	if workers := n.runtimes.assistantWorkers(); len(workers) != 0 {
		t.Fatalf("assistantWorkers() after clearAttestedWorker = %+v, want empty", workers)
	}
	line := []int{os.Getpid(), os.Getppid()}
	if gotID, ok := n.runtimeWorkerInLine(h, line, parentPID); ok || gotID != "" {
		t.Fatalf("runtimeWorkerInLine(still-alive closed worker) = (%q, %v), want (\"\", false)", gotID, ok)
	}
	if gotID, ok := n.closedRuntimeWorkerInLine(line, h, parentPID); !ok || gotID != revokedID {
		t.Fatalf("closedRuntimeWorkerInLine(still-alive closed worker) = (%q, %v), want (%q, true)", gotID, ok, revokedID)
	}
	if gotID, _, ok := n.runtimeWorkerSessionInLine(line, h, parentPID); !ok || gotID != revokedID {
		t.Fatalf("runtimeWorkerSessionInLine(still-alive closed worker) = (%q, %v), want (%q, true)", gotID, ok, revokedID)
	}

	// P1-1b: setAssistantPIDs accepts revoked and partial-state .persona/guest workers via runtimeWorkerBoundToSession.
	partialGuestID := "agy-r9-partial-guest"
	guestCwd := filepath.Join(home, ".persona", "guest")
	n.runtimes.setSessions(h, []proto.Session{{SessionID: partialGuestID, Cwd: guestCwd}})
	if !n.runtimeWorkerBoundToSession(h, partialGuestID) {
		t.Fatal("runtimeWorkerBoundToSession(partial .persona/guest) = false, want true")
	}
	if !n.runtimeWorkerBoundToSession(h, revokedID) {
		t.Fatal("runtimeWorkerBoundToSession(revoked guest) = false, want true")
	}

	// P1-2: PreToolUse Bash fast-path must NOT bypass awaitStateLoaded while loading, and must deny guest Bash.
	loadingNode, _ := runtimeNode(t)
	loadingNode.state.beginLoad()
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	bashResp, err := loadingNode.handleHook(canceledCtx, sockRequest{
		Input: json.RawMessage(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"echo hi"},"session_id":"agy-r9-loading"}`),
	})
	if err != nil {
		t.Fatalf("handleHook Bash while loading error: %v", err)
	}
	if b, _ := json.Marshal(bashResp); !strings.Contains(string(b), `"deny"`) {
		t.Fatalf("handleHook Bash while loading/canceled = %s, want deny", b)
	}
	loadingNode.state.endLoad()

	guestBashResp, err := n.handleHook(context.Background(), sockRequest{
		Input: json.RawMessage(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"echo hi"},"session_id":"` + partialGuestID + `","cwd":"` + guestCwd + `"}`),
	})
	if err != nil {
		t.Fatalf("handleHook Bash for partial guest error: %v", err)
	}
	if b, _ := json.Marshal(guestBashResp); !strings.Contains(string(b), `"deny"`) {
		t.Fatalf("handleHook Bash for partial guest = %s, want deny", b)
	}

	// P1-3: awaitStateLoaded fails closed when initial state.load missed (stateMissed closed, stateReady open).
	missedNode, _ := runtimeNode(t)
	missedNode.stateReady, missedNode.stateMissed = make(chan struct{}), make(chan struct{})
	close(missedNode.stateMissed)
	if err := missedNode.awaitStateLoaded(context.Background()); err == nil {
		t.Fatal("awaitStateLoaded() returned nil when stateMissed is closed and stateReady is open")
	}
	rh := &RuntimeHost{reg: missedNode.runtimes}
	rh.hub.Bind(missedNode)
	if _, err := rh.a2aMCPToken(&runtimeConn{hello: runtimeHello{Runtime: "rt-1", Agent: agyAgent}}, json.RawMessage(`{"session_id":"agy-r9-missed"}`)); err == nil {
		t.Fatal("a2aMCPToken() succeeded while recordsLoaded() is false (stateMissed)")
	}
	if _, err := missedNode.handle(context.Background(), "session.queue.send_now", json.RawMessage(`{"session_id":"agy-r9-missed"}`)); err == nil || !strings.Contains(err.Error(), "session state unavailable") {
		t.Fatalf("send_now want state-unavailable fail-closed, got %v", err)
	}

	// P1-4a: db.MergeNodeSession latches guest allowlist and revoked tombstone.
	revokedRow := db.NodeSession{Guest: []string{}, GuestKind: guestMeeting}
	staleNonGuest := db.NodeSession{Guest: nil, GuestKind: ""}
	db.MergeNodeSession(&staleNonGuest, revokedRow)
	if staleNonGuest.Guest == nil || len(staleNonGuest.Guest) != 0 || staleNonGuest.GuestKind != guestMeeting {
		t.Fatalf("MergeNodeSession(nil over revoked) = (Guest=%#v, Kind=%q), want ([], %q)", staleNonGuest.Guest, staleNonGuest.GuestKind, guestMeeting)
	}
	staleReGrant := db.NodeSession{Guest: []string{"meeting_say"}, GuestKind: guestMeeting}
	db.MergeNodeSession(&staleReGrant, revokedRow)
	if staleReGrant.Guest == nil || len(staleReGrant.Guest) != 0 {
		t.Fatalf("MergeNodeSession(tools over revoked) = %#v, want []", staleReGrant.Guest)
	}
	activeGuest := db.NodeSession{Guest: []string{"meeting_say"}, GuestKind: guestMeeting}
	nilPut := db.NodeSession{Guest: nil, GuestKind: ""}
	db.MergeNodeSession(&nilPut, activeGuest)
	if !slices.Equal(nilPut.Guest, []string{"meeting_say"}) || nilPut.GuestKind != guestMeeting {
		t.Fatalf("MergeNodeSession(nil over active guest) = (Guest=%#v, Kind=%q), want ([meeting_say], %q)", nilPut.Guest, nilPut.GuestKind, guestMeeting)
	}

	// P1-4b: stateFile.revokeGuest persists tombstone even when !had.
	var persistedID string
	var persistedState sessionState
	persistNode, _ := runtimeNode(t)
	persistNode.state.mu.Lock()
	persistNode.state.persist = func(id string, st sessionState) {
		persistedID = id
		persistedState = st
	}
	persistNode.state.mu.Unlock()
	persistNode.state.revokeGuest("agy-r9-unseen", "")
	if persistedID != "agy-r9-unseen" || persistedState.Guest == nil || len(persistedState.Guest) != 0 || persistedState.GuestKind != "revoked" {
		t.Fatalf("revokeGuest(!had) persisted (%q, Guest=%#v, Kind=%q), want tombstone", persistedID, persistedState.Guest, persistedState.GuestKind)
	}

	// P2-2: stateFile.merge lets hub-loaded revoked tombstone override stale local non-empty Guest.
	mergeNode, _ := runtimeNode(t)
	mergeNode.state.put("agy-r9-merge", sessionState{Guest: []string{"meeting_say"}, GuestKind: guestMeeting})
	mergeNode.state.merge(map[string]sessionState{
		"agy-r9-merge": {Guest: []string{}, GuestKind: "revoked"},
	})
	if st, ok := mergeNode.state.get("agy-r9-merge"); !ok || st.Guest == nil || len(st.Guest) != 0 {
		t.Fatalf("stateFile.merge tombstone = (%+v, %v), want empty Guest tombstone", st, ok)
	}
	if _, revoked := mergeNode.state.revokedGuestKind("agy-r9-merge"); !revoked {
		t.Fatal("stateFile.merge tombstone did not record revokedGuests")
	}
}

func TestGuestRuntimeGuardsRound10Regressions(t *testing.T) {
	n, _ := runtimeNode(t)
	home := n.home

	// P1-1a: stateFile.merge (!ok cold-start branch) populates revokedGuests, normalizes tombstone, clears GuestRoomID,
	// and blocks guestSessionInfoLookup transcript fallback + attestSessionGuest (!requireFresh).
	const coldRevokedID = "agy-r10-cold-revoked"
	coldNode, _ := runtimeNode(t)
	coldNode.home = home
	coldNode.dir = filepath.Join(home, ".persona")
	coldNode.state.merge(map[string]sessionState{
		coldRevokedID: {
			Launcher:    agyAgent,
			Cwd:         filepath.Join(home, ".persona", "guest-meeting", "11111111-1111-1111-1111-111111111111"),
			Guest:       []string{},
			GuestKind:   "",
			GuestRoomID: "11111111-1111-1111-1111-111111111111",
		},
	})
	if kind, revoked := coldNode.state.revokedGuestKind(coldRevokedID); !revoked || kind != "revoked" {
		t.Fatalf("cold-start merge revokedGuestKind = (%q, %v), want (\"revoked\", true)", kind, revoked)
	}
	if st, ok := coldNode.state.get(coldRevokedID); !ok || st.Guest == nil || len(st.Guest) != 0 || st.GuestRoomID != "" || st.GuestKind != "revoked" {
		t.Fatalf("cold-start merge state = (%+v, %v), want normalized empty Guest tombstone with empty GuestRoomID", st, ok)
	}
	if isGuest, _, kind, tools, _ := coldNode.guestSessionInfo(coldRevokedID, ""); !isGuest || kind != "revoked" || len(tools) != 0 {
		t.Fatalf("guestSessionInfo(cold-start revoked) = (isGuest=%v, kind=%q, tools=%v), want (true, \"revoked\", nil)", isGuest, kind, tools)
	}
	if wrote := coldNode.state.put(coldRevokedID, sessionState{RuntimeAssistant: true, Cwd: home}); wrote {
		t.Fatal("state.put unexpectedly overwrote cold-start merged revoked guest")
	}

	// P1-1b: attestSessionGuest (!requireFresh) rejects an empty-allowlist tombstone even if revokedGuests wasn't populated.
	const staleTombstoneID = "agy-r10-tombstone"
	h := &runtimeConn{
		serial: 1,
		ready:  true,
		pid:    os.Getppid(),
		hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
	}
	h.hello.Caps.Assistant = true
	h.hello.Caps.GuestIsolation = true
	h.hello.Caps.InboxPolicy = true
	n.runtimes.mu.Lock()
	n.runtimes.conns[1] = h
	n.runtimes.mu.Unlock()
	n.state.mu.Lock()
	n.state.Sessions[staleTombstoneID] = sessionState{
		Launcher:  agyAgent,
		Cwd:       filepath.Join(home, ".persona", "guest"),
		Guest:     []string{},
		GuestKind: guestMeeting,
	}
	n.state.mu.Unlock()
	const tok = "tok-r10-tombstone"
	n.runtimes.beginGuestStart(h, tok, guestMeeting, []string{"meeting_say"}, agyAgent, filepath.Join(home, ".persona", "guest"), "", staleTombstoneID)
	rh := &RuntimeHost{reg: n.runtimes}
	rh.hub.Bind(n)
	params, _ := json.Marshal(map[string]any{
		"session_id": staleTombstoneID, "guest_token": tok,
		"kind": guestMeeting, "tools": []string{"meeting_say"}, "worker_pid": os.Getpid(),
	})
	if _, err := rh.attestSessionGuest(h, params); err == nil {
		t.Fatal("attestSessionGuest(!requireFresh) unexpectedly accepted an empty-allowlist tombstone")
	}

	// P1-2: clearAttestedWorkerPID, bindAttestedAssistantWorkerWithEpoch overwrite, and setAssistantPIDs omission/reassignment
	// all retain still-alive worker PIDs in closedWorkers / allAssistantWorkers().
	p12Node, _ := runtimeNode(t)
	p12Node.state.revokeGuest("agy-r10-w1", guestMeeting)
	p12Node.state.revokeGuest("agy-r10-guest-a", guestMeeting)
	p12Node.state.put("agy-r10-owner-b", sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: filepath.Join(home, ".persona", "assistant")})
	p12Node.state.revokeGuest("agy-r10-swap", guestMeeting)
	h12 := &runtimeConn{
		serial: 2,
		ready:  true,
		pid:    os.Getppid(),
		hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		attestedPIDs: map[string]attestedWorker{
			"agy-r10-w1": {pid: os.Getpid()},
		},
		assistantPIDs: map[string]int{
			"agy-r10-w1": os.Getpid(),
		},
	}
	h12.hello.Caps.Assistant = true
	p12Node.runtimes.mu.Lock()
	p12Node.runtimes.conns[2] = h12
	p12Node.runtimes.mu.Unlock()

	// clearAttestedWorkerPID keeps still-alive PID in closedWorkers (negative containment without positive authority).
	p12Node.runtimes.clearAttestedWorkerPID(h12, "agy-r10-w1", os.Getpid())
	if gotID, ok := p12Node.runtimeWorkerInLine(h12, []int{os.Getpid(), os.Getppid()}, parentPID); ok || gotID != "" {
		t.Fatalf("after clearAttestedWorkerPID runtimeWorkerInLine = (%q, %v), want (\"\", false)", gotID, ok)
	}
	if gotID, ok := p12Node.closedRuntimeWorkerInLine([]int{os.Getpid(), os.Getppid()}, h12, parentPID); !ok || gotID != "agy-r10-w1" {
		t.Fatalf("after clearAttestedWorkerPID closedRuntimeWorkerInLine = (%q, %v), want (\"agy-r10-w1\", true)", gotID, ok)
	}

	// setAssistantPIDs must not let a snapshot reassign an existing live assistantPID to another session,
	// and must record omitted live assistantPIDs in closedWorkers.
	p12bNode, _ := runtimeNode(t)
	p12bNode.state.revokeGuest("agy-r10-guest-a", guestMeeting)
	p12bNode.state.put("agy-r10-owner-b", sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: filepath.Join(home, ".persona", "assistant")})
	h12b := &runtimeConn{
		serial:        3,
		ready:         true,
		pid:           os.Getppid(),
		hello:         runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		assistantPIDs: map[string]int{"agy-r10-guest-a": os.Getpid()},
	}
	h12b.hello.Caps.Assistant = true
	p12bNode.runtimes.mu.Lock()
	p12bNode.runtimes.conns[3] = h12b
	p12bNode.runtimes.mu.Unlock()
	p12bNode.runtimes.setAssistantPIDs(h12b, map[string]int{"agy-r10-owner-b": os.Getpid()}, func(string) bool { return true })
	if gotID, ok := p12bNode.closedRuntimeWorkerInLine([]int{os.Getpid(), os.Getppid()}, h12b, parentPID); !ok || gotID != "agy-r10-guest-a" {
		t.Fatalf("after setAssistantPIDs reassignment attempt closedRuntimeWorkerInLine = (%q, %v), want (\"agy-r10-guest-a\", true)", gotID, ok)
	}
	h12b.mu.Lock()
	_, ownerGotPID := h12b.assistantPIDs["agy-r10-owner-b"]
	h12b.mu.Unlock()
	if ownerGotPID {
		t.Fatal("setAssistantPIDs reassigned live guest worker PID to agy-r10-owner-b")
	}

	// bindAttestedAssistantWorkerWithEpoch replacing a session's worker PID preserves the previous live PID in closedWorkers.
	p12cNode, _ := runtimeNode(t)
	p12cNode.state.revokeGuest("agy-r10-swap", guestMeeting)
	h12c := &runtimeConn{
		serial:       4,
		ready:        true,
		pid:          os.Getppid(),
		hello:        runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		attestedPIDs: map[string]attestedWorker{"agy-r10-swap": {pid: os.Getpid()}},
	}
	h12c.hello.Caps.Assistant = true
	p12cNode.runtimes.mu.Lock()
	p12cNode.runtimes.conns[4] = h12c
	p12cNode.runtimes.mu.Unlock()
	if err := p12cNode.runtimes.bindAttestedAssistantWorkerWithEpoch(h12c, "agy-r10-swap", os.Getpid()+100000, false, false, 0); err != nil {
		t.Fatalf("bindAttestedAssistantWorkerWithEpoch swap error: %v", err)
	}
	if gotID, ok := p12cNode.closedRuntimeWorkerInLine([]int{os.Getpid(), os.Getppid()}, h12c, parentPID); !ok || gotID != "agy-r10-swap" {
		t.Fatalf("after bind overwrite previous live PID closedRuntimeWorkerInLine = (%q, %v), want (\"agy-r10-swap\", true)", gotID, ok)
	}

	// P1-3: attestSessionOrigin and attestSessionGuest fail closed with state_loading when !recordsLoaded().
	missedNode, _ := runtimeNode(t)
	missedNode.stateReady, missedNode.stateMissed = make(chan struct{}), make(chan struct{})
	close(missedNode.stateMissed)
	missedRH := &RuntimeHost{reg: missedNode.runtimes}
	missedRH.hub.Bind(missedNode)
	if _, err := missedRH.attestSessionOrigin(h, json.RawMessage(`{"session_id":"agy-r10-o","origin":"inbox","origin_token":"tok","worker_pid":1}`)); err == nil || !strings.Contains(err.Error(), "session state is temporarily unavailable") {
		t.Fatalf("attestSessionOrigin while !recordsLoaded() = %v, want state_loading error", err)
	}
	if _, err := missedRH.attestSessionGuest(h, json.RawMessage(`{"session_id":"agy-r10-g","kind":"meeting","tools":["meeting_say"],"guest_token":"tok","worker_pid":1}`)); err == nil || !strings.Contains(err.Error(), "session state is temporarily unavailable") {
		t.Fatalf("attestSessionGuest while !recordsLoaded() = %v, want state_loading error", err)
	}

	// P2-1: setUltracode, launcherModes, and saveStoppedClaudeMode fail closed when stateMissed is closed.
	on := true
	if err := missedNode.setUltracode(context.Background(), "11111111-1111-1111-1111-111111111111", &on, false); err == nil {
		t.Fatal("setUltracode succeeded when stateMissed is closed")
	}
	if _, _, err := missedNode.launcherModes(context.Background(), "11111111-1111-1111-1111-111111111111", "claude", "", "", "plan", ""); err == nil {
		t.Fatal("launcherModes succeeded when stateMissed is closed")
	}
	if _, _, err := missedNode.saveStoppedClaudeSettings(context.Background(), "11111111-1111-1111-1111-111111111111", "", "plan", ""); err == nil {
		t.Fatal("saveStoppedClaudeMode succeeded when stateMissed is closed")
	}

	// P2-2: nil *stateFile.isLoading() must not panic.
	var nilState *stateFile
	if nilState.isLoading() {
		t.Fatal("(*stateFile)(nil).isLoading() = true, want false")
	}

	// P2-3: assistantGuestPrepare rejects owner assistant/space paths even via symlink.
	ownerAsst := filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(ownerAsst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ownerAsst, filepath.Join(home, ".persona", "guest")); err != nil {
		t.Fatal(err)
	}
	if _, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest","kind":"","claude_md":"hi"}`)); err == nil {
		t.Fatal("assistantGuestPrepare unexpectedly allowed .persona/guest symlink pointing to owner assistant dir")
	}
}

func TestGuestRuntimeGuardsRound11Regressions(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX worker PID ancestry test")
	}
	// P1-1: closedWorkers must NOT grant positive assistant authority in assistantRoots/mcpAssistantOf,
	// and racing setAssistantPIDs / bindAttestedAssistantWorkerWithEpoch must not resurrect revoked workers.
	t.Run("P1-1 closed worker loses authority and cannot resurrect", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const sid = "agy-r11-inbox-to-owner"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(sid, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})
		h := &runtimeConn{
			serial: 1,
			ready:  true,
			pid:    os.Getppid(),
			hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs: map[string]attestedWorker{
				sid: {pid: os.Getpid()},
			},
			assistantPIDs: map[string]int{sid: os.Getpid()},
		}
		h.hello.Caps.Assistant = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(h, []proto.Session{{SessionID: sid, Cwd: ownerCwd}})

		// Revoke worker via clearAttestedWorkerPID (late TOCTOU rollback).
		n.runtimes.clearAttestedWorkerPID(h, sid, os.Getpid())

		// Must NOT appear in positive assistantRoots().
		if got := n.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("revoked worker appeared in assistantRoots(): %q", got)
		}
		// Must NOT pass mcpAssistantOf (even when naming valid Owner Assistant session).
		if gotID, gotRT, ok := n.mcpAssistantOf(os.Getpid(), nil, parentPID, sid); ok || gotID != "" || gotRT != nil {
			t.Fatalf("revoked worker passed mcpAssistantOf = (%q, %v, %v), want (\"\", nil, false)", gotID, gotRT, ok)
		}
		// Racing setAssistantPIDs for the SAME session must NOT resurrect a revoked worker.
		n.runtimes.setAssistantPIDs(h, map[string]int{sid: os.Getpid()}, func(string) bool { return true })
		if got := n.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("racing setAssistantPIDs resurrected revoked worker: %q", got)
		}
		// bindAttestedAssistantWorkerWithEpoch must also reject a revoked worker PID while alive.
		if err := n.runtimes.bindAttestedAssistantWorkerWithEpoch(h, sid, os.Getpid(), false, false, 0); err == nil {
			t.Fatal("bindAttestedAssistantWorkerWithEpoch resurrected revoked worker")
		}
	})

	// P1-2: registry-level closedWorkers survives clearAssistantPIDs, registerHello, remove + same-PID reconnect,
	// and demoteAttestedWorker.
	t.Run("P1-2 closedWorkers survives reconnect, clearAssistantPIDs, and demoteAttestedWorker", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r11-guest"
		const ownerID = "agy-r11-owner"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.revokeGuest(guestID, guestMeeting)
		n.state.put(ownerID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})

		h1 := &runtimeConn{
			serial:        1,
			ready:         true,
			pid:           os.Getppid(),
			hello:         runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-1"},
			assistantPIDs: map[string]int{guestID: os.Getpid()},
		}
		h1.hello.Caps.Assistant = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h1
		n.runtimes.mu.Unlock()

		// clearAssistantPIDs (hub detach/reconnect) must retain live worker in closedWorkers.
		n.runtimes.clearAssistantPIDs()
		if workers := n.runtimes.assistantWorkers(); len(workers) != 0 {
			t.Fatalf("clearAssistantPIDs left active workers: %+v", workers)
		}
		if gotID, _, ok := n.runtimeWorkerSessionInLine([]int{os.Getpid(), os.Getppid()}, h1, parentPID); !ok || gotID != guestID {
			t.Fatalf("after clearAssistantPIDs runtimeWorkerSessionInLine = (%q, %v), want (%q, true)", gotID, ok, guestID)
		}

		// remove(h1) + same-PID reconnect h2 must STILL block guest worker from impersonating Owner Assistant!
		n.runtimes.remove(h1)
		h2 := &runtimeConn{
			serial: 2,
			ready:  true,
			pid:    os.Getppid(),
			hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-1"},
		}
		h2.hello.Caps.Assistant = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[2] = h2
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(h2, []proto.Session{{SessionID: ownerID, Cwd: ownerCwd}})
		if gotID, _, ok := n.mcpAssistantOf(os.Getpid(), nil, parentPID, ownerID); ok || gotID != "" {
			t.Fatalf("after companion reconnect, closed guest worker impersonated owner in mcpAssistantOf: (%q, %v)", gotID, ok)
		}
		if gotID, _, ok := n.runtimeWorkerSessionInLine([]int{os.Getpid(), os.Getppid()}, nil, parentPID); !ok || gotID != guestID {
			t.Fatalf("after companion reconnect runtimeWorkerSessionInLine = (%q, %v), want (%q, true)", gotID, ok, guestID)
		}

		// demoteAttestedWorker must record live inbox worker as revoked in closedWorkers.
		n2, _ := runtimeNode(t)
		const inboxID = "agy-r11-demoted"
		n2.state.put(inboxID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})
		hd := &runtimeConn{
			serial:        1,
			ready:         true,
			pid:           os.Getppid(),
			hello:         runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs:  map[string]attestedWorker{inboxID: {pid: os.Getpid()}},
			assistantPIDs: map[string]int{inboxID: os.Getpid()},
		}
		hd.hello.Caps.Assistant = true
		n2.runtimes.mu.Lock()
		n2.runtimes.conns[1] = hd
		n2.runtimes.mu.Unlock()
		n2.runtimes.setSessions(hd, []proto.Session{{SessionID: inboxID, Cwd: ownerCwd}})
		n2.runtimes.demoteAttestedWorker(hd, inboxID)
		if gotID, _, ok := n2.mcpAssistantOf(os.Getpid(), nil, parentPID, inboxID); ok || gotID != "" {
			t.Fatalf("demoted inbox worker passed mcpAssistantOf = (%q, %v), want (\"\", false)", gotID, ok)
		}
		n2.runtimes.setAssistantPIDs(hd, map[string]int{inboxID: os.Getpid()}, func(string) bool { return true })
		if got := n2.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("demoted inbox worker was resurrected by setAssistantPIDs: %q", got)
		}
	})

	// P1-3: fresh attestSessionOrigin/attestSessionGuest honor originEpoch & abort flags, and setProvisionalGuestRoom
	// ignores revokedGuests.
	t.Run("P1-3 fresh attestation epoch/abort fences and revoked provisional room guard", func(t *testing.T) {
		n, _ := runtimeNode(t)
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "inst-r13"
		n.runtimeHost.agy().mu.Unlock()
		h := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r13"},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.InboxPolicy = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()

		// setProvisionalGuestRoom must refuse writing a provisional room for a revoked guest.
		const revRoom = "agy-r11-rev-room"
		n.state.revokeGuest(revRoom, guestMeeting)
		n.state.setProvisionalGuestRoom(revRoom, "room-uuid-1")
		if got := n.state.provisionalGuestRoom(revRoom); got != "" {
			t.Fatalf("setProvisionalGuestRoom stored %q for revoked guest", got)
		}

		// Fresh bindAttestedAssistantWorkerChecked must fail when originEpoch was bumped (checkEpoch=true).
		const bumpedSID = "agy-r11-bumped"
		n.runtimes.revokeGuestStartsForSession(h, bumpedSID)
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h, bumpedSID, os.Getpid(), true, true, 0, nil); !errors.Is(err, errOriginTokenRevoked) {
			t.Fatalf("fresh bind with bumped epoch = %v, want errOriginTokenRevoked", err)
		}

		// abortGuestStartIfUnattested fences an already-consumed in-flight record so bind and recordGuestAttested fail.
		const tok = "tok-r11-abort"
		rec := n.runtimes.beginGuestStart(h, tok, guestMeeting, []string{"meeting_say"}, agyAgent, filepath.Join(n.home, ".persona", "guest"), "room-uuid-2", "")
		consumed, err := n.runtimes.consumeGuestStart(h, tok, guestMeeting, []string{"meeting_say"}, "agy-r11-aborted")
		if err != nil || consumed != rec {
			t.Fatalf("consumeGuestStart = (%v, %v)", consumed, err)
		}
		if id, ok := n.runtimes.abortGuestStartIfUnattested(rec); ok || id != "" {
			t.Fatalf("abortGuestStartIfUnattested before record = (%q, %v), want (\"\", false)", id, ok)
		}
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h, "agy-r11-aborted", os.Getpid(), true, true, rec.Epoch(), rec.AbortFlag()); !errors.Is(err, errOriginTokenRevoked) {
			t.Fatalf("bind after abort = %v, want errOriginTokenRevoked", err)
		}
		if n.runtimes.recordGuestAttested(rec, "agy-r11-aborted") {
			t.Fatal("recordGuestAttested succeeded after abortGuestStartIfUnattested")
		}
	})

	// P1-4: launcher.env, launcher.pi, and secret.env on node.sock must refuse guest/closed workers.
	t.Run("P1-4 launcher and secret endpoints refuse guest and closed runtime workers", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r11-sock-guest"
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			Cwd:              filepath.Join(n.home, ".persona", "guest"),
		})
		h := &runtimeConn{
			serial:        1,
			ready:         true,
			pid:           os.Getppid(),
			hello:         runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs:  map[string]attestedWorker{guestID: {pid: os.Getpid()}},
			assistantPIDs: map[string]int{guestID: os.Getpid()},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()

		sockDir, err := os.MkdirTemp("/tmp", "pr11-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "n.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		srvDone := make(chan struct{})
		defer func() {
			_ = ln.Close()
			<-srvDone
		}()
		go func() {
			defer close(srvDone)
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go n.serveSock(context.Background(), conn)
			}
		}()

		for _, kind := range []string{"launcher.env", "launcher.pi", "secret.env"} {
			c, err := net.Dial("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fmt.Fprintf(c, "{\"kind\":%q}\n", kind)
			var reply map[string]any
			if err := json.NewDecoder(c).Decode(&reply); err != nil {
				_ = c.Close()
				t.Fatalf("%s decode: %v", kind, err)
			}
			_ = c.Close()
			if reply["error"] != asideScriptRefusal {
				t.Fatalf("%s from guest worker reply = %v, want error=%q", kind, reply, asideScriptRefusal)
			}
		}
	})
}

func TestGuestRuntimeGuardsRound12Regressions(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX worker PID ancestry test")
	}

	// P1-1: Same-PID reconnect and pre-remove peer.Close must never leave a containment gap in closedWorkers/assistantIn.
	t.Run("P1-1 reconnect and closed-peer containment window closed", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r12-guest"
		const ownerID = "agy-r12-owner"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.revokeGuest(guestID, guestMeeting)
		n.state.put(ownerID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})

		p1 := rpc.New("r12-test", nil)
		h1 := n.runtimes.add(p1)
		h1.mu.Lock()
		h1.pid = os.Getppid()
		h1.procID = osproc.Identify(os.Getppid())
		h1.mu.Unlock()
		hello := runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r12"}
		hello.Caps.Assistant = true
		if _, _, err := n.runtimes.registerHello(h1, hello, nil, nil); err != nil {
			t.Fatalf("registerHello h1: %v", err)
		}
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h1, guestID, os.Getpid(), false, false, 0, nil); err != nil {
			t.Fatalf("bind h1 guest: %v", err)
		}

		// Reconnect h2 with same PID/instance WITHOUT calling remove(h1) yet.
		p2 := rpc.New("r12-test", nil)
		h2 := n.runtimes.add(p2)
		h2.mu.Lock()
		h2.pid = os.Getppid()
		h2.procID = osproc.Identify(os.Getppid())
		h2.mu.Unlock()
		stale, _, err := n.runtimes.registerHello(h2, hello, nil, nil)
		if err != nil {
			t.Fatalf("registerHello h2: %v", err)
		}
		if len(stale) != 1 || stale[0] != h1 {
			t.Fatalf("stale = %v, want [h1]", stale)
		}
		p1.Close(errors.New("reconnected"))
		n.runtimes.setSessions(h2, []proto.Session{{SessionID: ownerID, Cwd: ownerCwd}})

		// Even before remove(h1) runs, W must be contained in closedWorkers and denied Owner Assistant impersonation.
		if gotID, _, ok := n.mcpAssistantOf(os.Getpid(), nil, parentPID, ownerID); ok || gotID != "" {
			t.Fatalf("pre-remove reconnect gap allowed owner impersonation: (%q, %v)", gotID, ok)
		}
		if _, closed := n.closedRuntimeWorkerInLine([]int{os.Getpid(), os.Getppid()}, nil, parentPID); !closed {
			t.Fatal("expected W to be in closedRuntimeWorkerInLine before remove(h1)")
		}
		// h2 must NOT hijack W to ownerID before remove(h1).
		n.runtimes.setAssistantPIDs(h2, map[string]int{ownerID: os.Getpid()}, func(string) bool { return true })
		if got := n.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("h2 hijacked W to %q before remove(h1)", got)
		}
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h2, ownerID, os.Getpid(), false, false, 0, nil); err == nil {
			t.Fatal("h2 bindAttestedAssistantWorkerChecked hijacked W to ownerID")
		}

		// Also verify closed peer (peer.Close before remove) never emits active workers and still emits closed worker.
		n2, _ := runtimeNode(t)
		p3 := rpc.New("r12-test", nil)
		h3 := n2.runtimes.add(p3)
		h3.mu.Lock()
		h3.pid = os.Getppid()
		h3.procID = osproc.Identify(os.Getppid())
		h3.mu.Unlock()
		if _, _, err := n2.runtimes.registerHello(h3, hello, nil, nil); err != nil {
			t.Fatalf("registerHello h3: %v", err)
		}
		if err := n2.runtimes.bindAttestedAssistantWorkerChecked(h3, guestID, os.Getpid(), false, false, 0, nil); err != nil {
			t.Fatalf("bind h3: %v", err)
		}
		p3.Close(errors.New("eof"))
		if n2.runtimes.assistantIn([]int{os.Getpid(), os.Getppid()}) != nil {
			t.Fatal("assistantIn matched connection whose peer.Done() is closed")
		}
		if workers := n2.runtimes.assistantWorkers(); len(workers) != 0 {
			t.Fatalf("closed peer leaked active workers: %+v", workers)
		}
		if _, closed := n2.closedRuntimeWorkerInLine([]int{os.Getpid(), os.Getppid()}, nil, parentPID); !closed {
			t.Fatal("closed peer failed to emit unremoved worker as closed")
		}
	})

	// P1-2: Reconnect preserves attested provenance for demoteAttestedWorker, and hard revocations upgrade soft-cleared entries.
	t.Run("P1-2 reconnect preserves attested demotion and hard revocation upgrades closedWorkers", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const inboxID = "agy-r12-inbox-reconn"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(inboxID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd, Origin: originInbox, OriginKnown: true})

		hello := runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r12-p2"}
		hello.Caps.Assistant = true
		p1 := rpc.New("r12-test", nil)
		h1 := n.runtimes.add(p1)
		h1.mu.Lock()
		h1.pid = os.Getppid()
		h1.procID = osproc.Identify(os.Getppid())
		h1.mu.Unlock()
		if _, _, err := n.runtimes.registerHello(h1, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h1, inboxID, os.Getpid(), false, false, 0, nil); err != nil {
			t.Fatal(err)
		}
		// Same-PID reconnect h1 -> h2.
		p2 := rpc.New("r12-test", nil)
		h2 := n.runtimes.add(p2)
		h2.mu.Lock()
		h2.pid = os.Getppid()
		h2.procID = osproc.Identify(os.Getppid())
		h2.mu.Unlock()
		if _, _, err := n.runtimes.registerHello(h2, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		n.runtimes.remove(h1)
		// h2 reports runtime.assistant_pids {inboxID: W} -> must restore attested provenance!
		n.runtimes.setAssistantPIDs(h2, map[string]int{inboxID: os.Getpid()}, func(string) bool { return true })
		if got := n.assistantRoots()[os.Getpid()]; got != inboxID {
			t.Fatalf("after reconnect restore assistantRoots = %q, want %q", got, inboxID)
		}
		// Now demote inboxID to Owner Assistant: pre-demotion worker W MUST be removed and revoked!
		n.runtimes.demoteAttestedWorker(h2, inboxID)
		if got := n.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("demoteAttestedWorker left reconnected attested worker active: %q", got)
		}
		n.runtimes.setAssistantPIDs(h2, map[string]int{inboxID: os.Getpid()}, func(string) bool { return true })
		if got := n.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("setAssistantPIDs resurrected demoted reconnected worker: %q", got)
		}

		// Scenario B: soft clear (clearAssistantPIDs) followed by clearAttestedWorker / clearAttestedWorkerPID must upgrade revoked=true.
		n2, _ := runtimeNode(t)
		const sidB = "agy-r12-soft-then-revoke"
		pB := rpc.New("r12-test", nil)
		hB := n2.runtimes.add(pB)
		hB.mu.Lock()
		hB.pid = os.Getppid()
		hB.procID = osproc.Identify(os.Getppid())
		hB.mu.Unlock()
		if _, _, err := n2.runtimes.registerHello(hB, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		n2.runtimes.setAssistantPIDs(hB, map[string]int{sidB: os.Getpid()}, func(string) bool { return true })
		n2.runtimes.clearAssistantPIDs()
		n2.runtimes.clearAttestedWorkerPID(hB, sidB, os.Getpid())
		n2.runtimes.setAssistantPIDs(hB, map[string]int{sidB: os.Getpid()}, func(string) bool { return true })
		if got := n2.assistantRoots()[os.Getpid()]; got != "" {
			t.Fatalf("soft-cleared then clearAttestedWorkerPID worker resurrected: %q", got)
		}
		if err := n2.runtimes.bindAttestedAssistantWorkerChecked(hB, sidB, os.Getpid(), false, false, 0, nil); err == nil {
			t.Fatal("soft-cleared then clearAttestedWorkerPID worker resurrected via bind")
		}
	})

	// P1-3: Orphaned live worker (whose companion exited and reparented it to PID 1) stays contained via procID.
	t.Run("P1-3 orphaned worker stays contained after companion exit via procID", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r12-orphan-guest"
		n.state.revokeGuest(guestID, guestMeeting)
		selfPID := os.Getpid()
		selfProcID := osproc.Identify(selfPID)
		if selfProcID.Start == "" {
			t.Skip("osproc.Identify unavailable on this platform")
		}
		// Simulate companion PID 99999999 that has already exited (strictDescendant is false, runtimeProcID dead).
		const deadRuntimePID = 99999999
		deadRuntimeProc := osproc.ProcIdentity{Start: "dead-runtime-start-time"}
		n.runtimes.mu.Lock()
		n.runtimes.recordClosedWorkerLocked(deadRuntimePID, deadRuntimeProc, guestID, selfPID, selfProcID, false, true)
		n.runtimes.mu.Unlock()

		// Even with parent lookup saying selfPID's parent is PID 1 (reparented orphan), containment holds!
		reparented := func(int) (int, error) { return 1, nil }
		if gotID, closed := n.closedRuntimeWorkerInLine([]int{selfPID, 1}, nil, reparented); !closed || gotID != guestID {
			t.Fatalf("orphaned closedRuntimeWorkerInLine = (%q, %v), want (%q, true)", gotID, closed, guestID)
		}
		if gotID, _, ok := n.runtimeWorkerSessionInLine([]int{selfPID, 1}, nil, reparented); !ok || gotID != guestID {
			t.Fatalf("orphaned runtimeWorkerSessionInLine = (%q, %v), want (%q, true)", gotID, ok, guestID)
		}
	})

	// P1-4: releaseOriginStartRecForCall / releaseGuestStartRecForCall abort consumed records on error, and
	// attestSessionOrigin transition !found rolls back if session was revoked.
	t.Run("P1-4 consumed attestation abort on release and transition rollback", func(t *testing.T) {
		n, _ := runtimeNode(t)
		h := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.InboxPolicy = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()

		// Consumed guest start released with error must set aborted=true.
		recG := n.runtimes.beginGuestStart(h, "tok-r12-g", guestMeeting, []string{"meeting_say"}, agyAgent, filepath.Join(n.home, ".persona", "guest"), "", "agy-r12-g1")
		if _, err := n.runtimes.consumeGuestStart(h, "tok-r12-g", guestMeeting, []string{"meeting_say"}, "agy-r12-g1"); err != nil {
			t.Fatal(err)
		}
		n.runtimes.releaseGuestStartRecForCall(recG, false, errors.New("rpc failed"))
		if n.runtimes.recordGuestAttested(recG, "agy-r12-g1") {
			t.Fatal("recordGuestAttested succeeded after releaseGuestStartRecForCall(err)")
		}

		// Consumed origin start released with error must set aborted=true.
		recO := n.runtimes.beginOriginStart(h, "tok-r12-o", originInbox, agyAgent, filepath.Join(n.home, ".persona", "assistant"), "agy-r12-o1")
		if _, err := n.runtimes.consumeOriginStart(h, "tok-r12-o", originInbox, "agy-r12-o1"); err != nil {
			t.Fatal(err)
		}
		n.runtimes.releaseOriginStartRecForCall(recO, false, errors.New("rpc failed"))
		if n.runtimes.recordOriginAttested(recO, "agy-r12-o1") {
			t.Fatal("recordOriginAttested succeeded after releaseOriginStartRecForCall(err)")
		}
	})

	// P1-5: bundle_update.* refuses guest/closed workers; ask/notify/direction/decision/net/A2AToken refuse revoked non-guest workers.
	t.Run("P1-5 bundle_update and script/tunnel endpoints refuse guest and revoked workers", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const inboxID = "agy-r12-revoked-inbox"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(inboxID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})
		h := &runtimeConn{
			serial:        1,
			ready:         true,
			pid:           os.Getppid(),
			procID:        osproc.Identify(os.Getppid()),
			hello:         runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs:  map[string]attestedWorker{inboxID: {pid: os.Getpid(), procID: osproc.Identify(os.Getpid())}},
			assistantPIDs: map[string]int{inboxID: os.Getpid()},
		}
		h.hello.Caps.Assistant = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		// Revoke non-guest worker (guestCaller=false, closedRuntimeWorkerCaller=true).
		n.runtimes.demoteAttestedWorker(h, inboxID)

		sockDir, err := os.MkdirTemp("/tmp", "pr12-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		sockPath := filepath.Join(sockDir, "n.sock")
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go n.serveSock(context.Background(), conn)
			}
		}()

		send := func(payload string) map[string]any {
			t.Helper()
			c, err := net.Dial("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, _ = c.Write([]byte(payload + "\n"))
			var out map[string]any
			if err := json.NewDecoder(c).Decode(&out); err != nil {
				t.Fatalf("decode %s: %v", payload, err)
			}
			return out
		}

		for _, kind := range []string{
			"bundle_update.prepare",
			"bundle_update.cancel",
			"bundle_update.commit_exit",
			"ask",
			"notify",
			"direction.create",
			"direction.progress",
			"conversation.quiet_send", "conversation.daemon_alert",
			"direction.file",
			"direction.filing",
			"decision.raise",
			"decision.get",
			"decision.withdraw",
		} {
			out := send(fmt.Sprintf(`{"kind":%q}`, kind))
			if out["error"] != asideScriptRefusal {
				t.Fatalf("%s from revoked worker = %v, want error=%q", kind, out, asideScriptRefusal)
			}
		}
		netOut := send(`{"kind":"net.list"}`)
		netErr, _ := netOut["error"].(map[string]any)
		if netOut["ok"] != false || netErr["message"] != asideScriptRefusal {
			t.Fatalf("net.list from revoked worker = %v, want ok=false error.message=%q", netOut, asideScriptRefusal)
		}
		a2aTools := send(`{"kind":"mcp.tools","a2a_token":"tok-test"}`)
		if tools, _ := a2aTools["tools"].([]any); len(tools) != 0 {
			t.Fatalf("mcp.tools with A2AToken from revoked worker = %v, want empty", a2aTools)
		}
		a2aCall := send(`{"kind":"mcp.call","name":"peer_ping","a2a_token":"tok-test"}`)
		if isErr, _ := a2aCall["is_error"].(bool); !isErr {
			t.Fatalf("mcp.call with A2AToken from revoked worker = %v, want is_error=true", a2aCall)
		}
	})
}

func TestGuestRuntimeGuardsRound13Regressions(t *testing.T) {
	// P1-1: Distinct live h.assistantPIDs[id] must NOT be hidden by session-keyed seen[id] in assistantWorkersFiltered,
	// bindAttestedAssistantWorkerChecked must revoke older b.closedWorkers entries for the same session, and
	// setAssistantPIDs must not overwrite a newer live attested worker with a stale closed worker.
	t.Run("P1-1 distinct assistantPID not dropped by attestedPID and stale closed worker cannot override", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r13-p1-1-guest"
		const ownerID = "agy-r13-p1-1-owner"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		guestCwd := filepath.Join(n.home, ".persona", "guest")
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			Cwd:              guestCwd,
		})
		n.state.put(ownerID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Cwd:              ownerCwd,
		})

		// Spawn a real second descendant process so both os.Getpid() and child PID are live descendants of os.Getppid().
		child := exec.Command("sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = child.Process.Kill()
			_ = child.Wait()
		})
		w1 := child.Process.Pid
		w2 := os.Getpid()

		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "inst-r13"
		n.runtimeHost.agy().mu.Unlock()
		h := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r13"},
			attestedPIDs: map[string]attestedWorker{
				guestID: {pid: w1, procID: osproc.Identify(w1)},
			},
			assistantPIDs: map[string]int{
				guestID: w2,
			},
			assistantProcIDs: map[string]osproc.ProcIdentity{
				guestID: osproc.Identify(w2),
			},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.AssistantEnvironment = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(h, []proto.Session{
			{SessionID: guestID, Cwd: guestCwd},
			{SessionID: ownerID, Cwd: ownerCwd},
		})

		// Both w1 and w2 must be emitted by assistantWorkers() and bound to guestID — w2 must NOT impersonate ownerID!
		workers := n.runtimes.assistantWorkers()
		seenPIDs := map[int]string{}
		for _, w := range workers {
			seenPIDs[w.pid] = w.session
		}
		if seenPIDs[w1] != guestID || seenPIDs[w2] != guestID {
			t.Fatalf("assistantWorkers() = %+v, want both w1=%d and w2=%d bound to %q", workers, w1, w2, guestID)
		}
		if gotID, _, ok := n.mcpAssistantOf(w2, nil, parentPID, ownerID); !ok || gotID != guestID {
			t.Fatalf("mcpAssistantOf(w2, ownerID) = (%q, %v), want force-bound (%q, true)", gotID, ok, guestID)
		}

		// Reconnect scenario: drain w1+w2 to closedWorkers, attest w2 on h2 -> w1 must become revoked=true in closedWorkers,
		// and a stale runtime.assistant_pids reporting w1 must NOT un-close w1 or overwrite h2.attestedPIDs[guestID]=w2.
		n.runtimes.drainWorkersToClosed(h)
		n.runtimes.remove(h)
		h2 := &runtimeConn{
			serial:     2,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r13"},
		}
		h2.hello.Caps.Assistant = true
		h2.hello.Caps.AssistantEnvironment = true
		h2.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[2] = h2
		n.runtimes.mu.Unlock()
		if err := n.runtimes.bindAttestedAssistantWorkerChecked(h2, guestID, w2, false, false, 0, nil); err != nil {
			t.Fatalf("bindAttestedAssistantWorkerChecked(w2): %v", err)
		}
		n.runtimes.mu.Lock()
		w1Closed, hasW1 := n.runtimes.closedWorkers[w1]
		n.runtimes.mu.Unlock()
		if !hasW1 || !w1Closed.revoked {
			t.Fatalf("closedWorkers[w1] = (%+v, %v), want revoked=true after w2 attested", w1Closed, hasW1)
		}
		n.runtimes.setAssistantPIDs(h2, map[string]int{guestID: w1}, func(string) bool { return true })
		h2.mu.Lock()
		curAttested := h2.attestedPIDs[guestID].pid
		curReported := h2.assistantPIDs[guestID]
		h2.mu.Unlock()
		if curAttested != w2 || curReported == w1 {
			t.Fatalf("stale report resurrected w1: attested=%d (want %d), reported=%d", curAttested, w2, curReported)
		}
	})

	// P1-2: Same-PID reconnect must not bypass demoteAttestedWorker, clearAttestedWorker, or clearAttestedWorkerPID.
	t.Run("P1-2 hard revocations propagate across same-PID reconnect", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const sid = "agy-r13-p1-2-sess"
		h1 := &runtimeConn{
			serial: 1,
			ready:  true,
			pid:    os.Getppid(),
			procID: osproc.Identify(os.Getppid()),
			hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h1.hello.Caps.Assistant = true
		h2 := &runtimeConn{
			serial: 2,
			ready:  true,
			pid:    os.Getppid(),
			procID: osproc.Identify(os.Getppid()),
			hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs: map[string]attestedWorker{
				sid: {pid: os.Getpid(), procID: osproc.Identify(os.Getpid())},
			},
			assistantPIDs:    map[string]int{sid: os.Getpid()},
			assistantProcIDs: map[string]osproc.ProcIdentity{sid: osproc.Identify(os.Getpid())},
		}
		h2.hello.Caps.Assistant = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[2] = h2
		n.runtimes.mu.Unlock()

		// Calling demoteAttestedWorker on stale h1 must revoke sid's worker on reconnected h2 too!
		n.runtimes.demoteAttestedWorker(h1, sid)
		if ws := n.runtimes.assistantWorkers(); len(ws) != 0 {
			t.Fatalf("demoteAttestedWorker(h1) missed worker on reconnected h2: %+v", ws)
		}
		n.runtimes.mu.Lock()
		closed, ok := n.runtimes.closedWorkers[os.Getpid()]
		n.runtimes.mu.Unlock()
		if !ok || !closed.revoked {
			t.Fatalf("closedWorkers after demoteAttestedWorker(h1) = (%+v, %v), want revoked=true", closed, ok)
		}

		// Same for clearAttestedWorkerPID(h1, sid, pid) when worker migrated onto h2.
		n2, _ := runtimeNode(t)
		h2a := &runtimeConn{serial: 1, ready: true, pid: os.Getppid(), procID: osproc.Identify(os.Getppid()), hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}
		h2b := &runtimeConn{
			serial:           2,
			ready:            true,
			pid:              os.Getppid(),
			procID:           osproc.Identify(os.Getppid()),
			hello:            runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
			attestedPIDs:     map[string]attestedWorker{sid: {pid: os.Getpid(), procID: osproc.Identify(os.Getpid())}},
			assistantPIDs:    map[string]int{sid: os.Getpid()},
			assistantProcIDs: map[string]osproc.ProcIdentity{sid: osproc.Identify(os.Getpid())},
		}
		h2b.hello.Caps.Assistant = true
		n2.runtimes.mu.Lock()
		n2.runtimes.conns[2] = h2b
		n2.runtimes.mu.Unlock()
		n2.runtimes.clearAttestedWorkerPID(h2a, sid, os.Getpid())
		if ws := n2.runtimes.assistantWorkers(); len(ws) != 0 {
			t.Fatalf("clearAttestedWorkerPID(h2a) missed worker on reconnected h2b: %+v", ws)
		}
	})

	// P1-3: Aborted re-attestation on an EXISTING live guest session (!requireFresh) must NOT revoke/tombstone state.
	t.Run("P1-3 aborted re-attestation preserves existing live guest session", func(t *testing.T) {
		n, _ := runtimeNode(t)
		n.runtimeHost = nil
		const guestID = "agy-r13-p1-3-existing"
		guestCwd := filepath.Join(n.home, ".persona", "guest")
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-keep-alive",
			Cwd:              guestCwd,
		})
		h := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.AssistantEnvironment = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		rh := &RuntimeHost{reg: n.runtimes}
		rh.hub.Bind(n)

		const tok = "tok-r13-existing"
		rec := n.runtimes.beginGuestStart(h, tok, guestMeeting, []string{"meeting_say"}, agyAgent, guestCwd, "room-keep-alive", guestID)
		// Abort record mid-attestation inside n.state.persist so attestSessionGuest reaches recordGuestAttested
		// after passing bindAttestedAssistantWorkerChecked, directly exercising runtimehost.go's !requireFresh guard.
		persistFired := false
		n.state.persist = func(id string, v sessionState) {
			if id == guestID && !persistFired {
				persistFired = true
				n.runtimes.mu.Lock()
				rec.SetAborted(true)
				n.runtimes.mu.Unlock()
			}
		}

		// Direct check: call attestSessionGuest; it must reject the aborted token WITHOUT revoking/deleting guestID!
		raw, _ := json.Marshal(map[string]any{
			"session_id":  guestID,
			"guest_token": tok,
			"kind":        guestMeeting,
			"tools":       []string{"meeting_say"},
			"worker_pid":  os.Getpid(),
		})
		_, rpcErr := rh.attestSessionGuest(h, raw)
		if rpcErr == nil {
			t.Fatal("attestSessionGuest succeeded on aborted token, want error")
		}
		if !persistFired {
			t.Fatalf("test setup did not reach n.state.persist / recordGuestAttested abort path (rpcErr=%v)", rpcErr)
		}
		if _, rev := n.state.revokedGuestKind(guestID); rev {
			t.Fatal("aborted re-attestation permanently revoked existing live guest session!")
		}
		st, ok := n.state.get(guestID)
		if !ok || st.GuestKind != guestMeeting || st.GuestRoomID != "room-keep-alive" || len(st.Guest) != 1 || st.Guest[0] != "meeting_say" {
			t.Fatalf("existing live guest session damaged after aborted re-attestation: ok=%v st=%+v", ok, st)
		}
	})
}

func TestGuestRuntimeGuardsRound14Regressions(t *testing.T) {
	// P1-1: Another local assistant runtime must NOT bind to or impersonate an active guest room owned by h1
	// (nor bind to it while h1 is disconnected).
	t.Run("p1_1_cross_runtime_guest_impersonation_blocked", func(t *testing.T) {
		n, _ := runtimeNode(t)
		guestID := "agy-r14-room-1"
		guestCwd := filepath.Join(n.home, ".persona", "guest-meeting", "r14-room-1")
		n.state.put(guestID, sessionState{
			Cwd:              guestCwd,
			Launcher:         "runtime",
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-r14-1",
		})
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "inst-r14"
		n.runtimeHost.agy().mu.Unlock()
		h1 := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r14"},
		}
		h1.hello.Caps.Assistant = true
		h1.hello.Caps.AssistantEnvironment = true
		h1.hello.Caps.GuestIsolation = true

		h2NonGuest := &runtimeConn{
			serial: 2,
			ready:  true,
			pid:    os.Getppid(),
			procID: osproc.Identify(os.Getppid()),
			hello:  runtimeHello{Runtime: "third-party-rt", Agent: "custom"},
		}
		h2NonGuest.hello.Caps.Assistant = true
		h2NonGuest.hello.Caps.AssistantEnvironment = true

		h3GuestCapable := &runtimeConn{
			serial:     3,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h3GuestCapable.hello.Caps.Assistant = true
		h3GuestCapable.hello.Caps.AssistantEnvironment = true
		h3GuestCapable.hello.Caps.GuestIsolation = true

		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h1
		n.runtimes.conns[2] = h2NonGuest
		n.runtimes.conns[3] = h3GuestCapable
		n.runtimes.owner[guestID] = h1
		n.runtimes.mu.Unlock()

		if !n.runtimeWorkerBoundToSession(h1, guestID) {
			t.Fatal("owning guest-capable runtime h1 was unexpectedly denied runtimeWorkerBoundToSession")
		}
		if n.runtimeWorkerBoundToSession(h2NonGuest, guestID) {
			t.Fatal("non-owning non-guest runtime h2 was allowed to bind to h1's active guest room")
		}
		if n.runtimeWorkerBoundToSession(h3GuestCapable, guestID) {
			t.Fatal("non-owning guest-capable runtime h3 was allowed to bind to h1's active guest room")
		}
		// Even after h1 disconnects (owner cleared), neither h2 nor h3 may bind to the unowned active guest room.
		n.runtimes.mu.Lock()
		delete(n.runtimes.owner, guestID)
		n.runtimes.mu.Unlock()
		if n.runtimeWorkerBoundToSession(h2NonGuest, guestID) {
			t.Fatal("non-guest runtime h2 bound to active guest room after h1 disconnect")
		}
		if n.runtimeWorkerBoundToSession(h3GuestCapable, guestID) {
			t.Fatal("non-owning runtime h3 bound to active guest room after h1 disconnect")
		}
		// Non-runtime session ID must also be rejected on guest fallback.
		claudeGuestID := "11111111-2222-3333-4444-555555555555"
		n.state.put(claudeGuestID, sessionState{
			Guest:     []string{"meeting_say"},
			GuestKind: guestMeeting,
		})
		if n.runtimeWorkerBoundToSession(h1, claudeGuestID) {
			t.Fatal("runtimeWorkerBoundToSession matched non-runtime Claude guest UUID")
		}
	})

	// P1-2: assistant.guest_delete must succeed idempotently on retry and after in-process revocation
	// (e.g. mode escalation), while still refusing mismatched room directories.
	t.Run("p1_2_guest_delete_idempotent_retry_and_post_revocation", func(t *testing.T) {
		n, _ := runtimeNode(t)
		roomRel := filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555551")
		roomDir := n.assistantDirOf(roomRel)
		if err := os.MkdirAll(roomDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roomDir, "CLAUDE.md"), []byte("room"), 0o600); err != nil {
			t.Fatal(err)
		}
		roomID := "agy-r14-del-room"
		h := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.owner[roomID] = h
		n.runtimes.known[roomID] = knownSession{runtime: h.hello.Runtime, at: time.Now()}
		n.runtimes.mu.Unlock()

		n.state.put(roomID, sessionState{
			Cwd:              roomDir,
			Launcher:         "runtime",
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-del-1",
		})

		delParams, _ := json.Marshal(map[string]string{"dir": roomRel, "session_id": roomID})
		if _, err := n.assistantGuestDelete(delParams); err != nil {
			t.Fatalf("first assistant.guest_delete failed: %v", err)
		}
		// Simulate partial cleanup / retry where a leftover file exists in roomDir and b.known still maps roomID -> h.
		if err := os.MkdirAll(roomDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(roomDir, "leftover.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := n.assistantGuestDelete(delParams); err != nil {
			t.Fatalf("idempotent retry of assistant.guest_delete failed: %v", err)
		}
		if _, err := os.Stat(roomDir); !os.IsNotExist(err) {
			t.Fatalf("roomDir still exists after retry: stat err=%v", err)
		}

		// Wrong room directory for the revoked runtime session must still be rejected.
		otherRel := filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555552")
		wrongParams, _ := json.Marshal(map[string]string{"dir": otherRel, "session_id": roomID})
		if _, err := n.assistantGuestDelete(wrongParams); err == nil {
			t.Fatal("assistant.guest_delete succeeded for mismatched room directory on revoked guest")
		}

		// Trace B: room revoked earlier (e.g. mode escalation) then deleted by meetingRoomsSweep.
		escRel := filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555553")
		escDir := n.assistantDirOf(escRel)
		if err := os.MkdirAll(escDir, 0o700); err != nil {
			t.Fatal(err)
		}
		escID := "agy-r14-esc-room"
		n.runtimes.mu.Lock()
		n.runtimes.owner[escID] = h
		n.runtimes.known[escID] = knownSession{runtime: h.hello.Runtime, at: time.Now()}
		n.runtimes.mu.Unlock()
		n.state.put(escID, sessionState{
			Cwd:              escDir,
			Launcher:         "runtime",
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-esc-1",
		})
		// Mode escalation revokes guest in-process before sweep calls assistant.guest_delete.
		n.state.revokeGuest(escID, guestMeeting)
		escParams, _ := json.Marshal(map[string]string{"dir": escRel, "session_id": escID})
		if _, err := n.assistantGuestDelete(escParams); err != nil {
			t.Fatalf("assistant.guest_delete after in-process revocation failed: %v", err)
		}
		if _, err := os.Stat(escDir); !os.IsNotExist(err) {
			t.Fatalf("escDir still exists after post-revocation delete: stat err=%v", err)
		}
	})
}

func TestGuestRuntimeGuardsRound15Regressions(t *testing.T) {
	// P1-1: runtimeAssistantChat, runtimeWorkerBoundToSession, and runtimeMayName must enforce
	// runtimeSupportsGuest(h) and ownership for active runtime guests (blocking external agy takeover,
	// non-guest runtimes listing guestID, and post-restart unknown-registry naming).
	t.Run("p1_1_guest_chat_worker_and_may_name_enforce_guest_support", func(t *testing.T) {
		n, _ := runtimeNode(t)
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555561"))
		if err := os.MkdirAll(roomDir, 0o700); err != nil {
			t.Fatal(err)
		}
		guestID := "agy-r15-room-1"
		n.state.put(guestID, sessionState{
			Cwd:              roomDir,
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-r15-1",
		})

		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "inst-r15-1"
		n.runtimeHost.agy().mu.Unlock()
		hBuiltin := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r15-1"},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true

		hExt := &runtimeConn{
			serial:     2,
			ready:      true,
			builtinAgy: false,
			pid:        os.Getppid(),
			procID:     osproc.Identify(os.Getppid()),
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		hExt.hello.Caps.Assistant = true
		hExt.hello.Caps.AssistantEnvironment = true
		hExt.hello.Caps.GuestIsolation = true

		hOther := &runtimeConn{
			serial: 3,
			ready:  true,
			pid:    os.Getppid(),
			procID: osproc.Identify(os.Getppid()),
			hello:  runtimeHello{Runtime: "codex-ext", Agent: "codex"},
		}
		hOther.hello.Caps.Assistant = true

		// Post-restart before any runtime lists guestID (belongs known == false):
		// runtimeMayName must NOT fall through to runtimeSessionID(guestID) for non-owning or non-guest runtimes.
		if n.runtimeMayName(hOther, guestID) {
			t.Fatal("runtimeMayName allowed non-guest runtime hOther to name unknown-in-registry active guest")
		}
		if n.runtimeMayName(hExt, guestID) {
			t.Fatal("runtimeMayName allowed external agy hExt to name unknown-in-registry active guest")
		}
		if n.runtimeMayName(hBuiltin, guestID) {
			t.Fatal("runtimeMayName allowed unowning hBuiltin to name active guest before ownership")
		}

		// Register built-in agy owning guestID: all 3 helpers must allow hBuiltin.
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.owner[guestID] = hBuiltin
		n.runtimes.known[guestID] = knownSession{runtime: agyRuntimeID, at: time.Now()}
		n.runtimes.mu.Unlock()
		if !n.runtimeAssistantChat(hBuiltin, guestID) || !n.runtimeWorkerBoundToSession(hBuiltin, guestID) || !n.runtimeMayName(hBuiltin, guestID) {
			t.Fatal("owning built-in guest-capable runtime hBuiltin was denied guest access")
		}

		// External agy companion takeover: hBuiltin disconnects, hExt connects under agyRuntimeID and inherits owns().
		n.runtimes.remove(hBuiltin)
		n.runtimes.mu.Lock()
		n.runtimes.conns[2] = hExt
		n.runtimes.mu.Unlock()
		if !n.runtimes.owns(hExt, guestID) {
			t.Fatal("precondition: expected external agy hExt to inherit owns() via b.known")
		}
		if n.runtimeAssistantChat(hExt, guestID) {
			t.Fatal("runtimeAssistantChat allowed external agy companion hExt on active guest")
		}
		if n.runtimeWorkerBoundToSession(hExt, guestID) {
			t.Fatal("runtimeWorkerBoundToSession allowed external agy companion hExt on active guest")
		}
		if n.runtimeMayName(hExt, guestID) {
			t.Fatal("runtimeMayName allowed external agy companion hExt on active guest")
		}

		// Second local caps.assistant runtime listing guestID: owns(hOther, guestID) becomes true,
		// yet all 3 helpers must still refuse because runtimeSupportsGuest(hOther) is false.
		n.runtimes.mu.Lock()
		n.runtimes.conns[3] = hOther
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(hOther, []proto.Session{{SessionID: guestID, Cwd: roomDir}})
		if n.runtimeAssistantChat(hOther, guestID) || n.runtimeWorkerBoundToSession(hOther, guestID) || n.runtimeMayName(hOther, guestID) {
			t.Fatal("non-guest runtime hOther bypassed guest guard by listing guestID")
		}
	})

	// P1-2: runtime.sock mcp.tools and mcp.call must refuse both non-owning runtimes (even with
	// assistant=false) and owning non-runtimeSupportsGuest runtimes on active guest sessions.
	t.Run("p1_2_runtime_sock_mcp_tools_and_call_enforce_guest_ownership_and_support", func(t *testing.T) {
		n, fh := runtimeNode(t)
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555562"))
		if err := os.MkdirAll(roomDir, 0o700); err != nil {
			t.Fatal(err)
		}
		guestID := "agy-r15-room-2"
		n.state.put(guestID, sessionState{
			Cwd:              roomDir,
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_say"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-r15-2",
		})
		var hubToolCalls int
		fh.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			switch method {
			case "mcp.tools":
				return map[string]any{
					"tools": []proto.Tool{{Name: "meeting_say", Description: "say"}},
				}, nil, true
			case "mcp.call":
				hubToolCalls++
				return proto.TextResult("ok", false), nil, true
			}
			return nil, nil, false
		}

		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "inst-r15-2"
		n.runtimeHost.agy().mu.Unlock()
		rh := n.runtimeHost
		hBuiltin := &runtimeConn{
			serial:     1,
			ready:      true,
			builtinAgy: true,
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r15-2"},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true

		hExt := &runtimeConn{
			serial:     2,
			ready:      true,
			builtinAgy: false,
			hello:      runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		hExt.hello.Caps.Assistant = true
		hExt.hello.Caps.AssistantEnvironment = true
		hExt.hello.Caps.GuestIsolation = true

		hOther := &runtimeConn{
			serial: 3,
			ready:  true,
			hello:  runtimeHello{Runtime: "other-rt", Agent: "other"},
		}

		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.conns[3] = hOther
		n.runtimes.owner[guestID] = hBuiltin
		n.runtimes.known[guestID] = knownSession{runtime: agyRuntimeID, at: time.Now()}
		n.runtimes.mu.Unlock()

		// Non-owning runtime hOther calling mcp.call with assistant=false and assistant=true must be denied.
		for _, asst := range []bool{false, true} {
			resCall, err := rh.request(context.Background(), hOther, "mcp.call", marshalTestJSON(t, map[string]any{
				"session_id": guestID,
				"assistant":  asst,
				"name":       "meeting_say",
				"args":       map[string]any{"text": "hi"},
			}))
			if err != nil {
				t.Fatalf("mcp.call(hOther, assistant=%v) unexpected err: %v", asst, err)
			}
			if !strings.Contains(string(marshalTestJSON(t, resCall)), `"is_error":true`) {
				t.Fatalf("non-owning runtime hOther (assistant=%v) was allowed to invoke guest tool: %s", asst, string(marshalTestJSON(t, resCall)))
			}
		}

		// Owning built-in guest-capable runtime hBuiltin succeeds on mcp.tools and mcp.call.
		okTools, err := rh.request(context.Background(), hBuiltin, "mcp.tools", marshalTestJSON(t, map[string]any{
			"session_id": guestID,
			"assistant":  true,
		}))
		if err != nil || !strings.Contains(string(marshalTestJSON(t, okTools)), `"meeting_say"`) {
			t.Fatalf("owning hBuiltin mcp.tools = (%s, %v), want meeting_say", string(marshalTestJSON(t, okTools)), err)
		}
		okCall, err := rh.request(context.Background(), hBuiltin, "mcp.call", marshalTestJSON(t, map[string]any{
			"session_id": guestID,
			"assistant":  true,
			"name":       "meeting_say",
			"args":       map[string]any{"text": "hi"},
		}))
		if err != nil || strings.Contains(string(marshalTestJSON(t, okCall)), `"is_error":true`) || hubToolCalls != 1 {
			t.Fatalf("owning hBuiltin mcp.call = (%s, %v, calls=%d), want success", string(marshalTestJSON(t, okCall)), err, hubToolCalls)
		}

		// External agy takeover: hBuiltin disconnects, hExt connects and owns guestID via b.known,
		// yet mcp.tools must return empty and mcp.call must deny without reaching hub.
		n.runtimes.remove(hBuiltin)
		n.runtimes.mu.Lock()
		n.runtimes.conns[2] = hExt
		n.runtimes.mu.Unlock()
		extTools, err := rh.request(context.Background(), hExt, "mcp.tools", marshalTestJSON(t, map[string]any{
			"session_id": guestID,
			"assistant":  true,
		}))
		if err != nil || strings.Contains(string(marshalTestJSON(t, extTools)), `"meeting_say"`) {
			t.Fatalf("external agy hExt mcp.tools leaked guest tools: (%s, %v)", string(marshalTestJSON(t, extTools)), err)
		}
		for _, asst := range []bool{false, true} {
			extCall, err := rh.request(context.Background(), hExt, "mcp.call", marshalTestJSON(t, map[string]any{
				"session_id": guestID,
				"assistant":  asst,
				"name":       "meeting_say",
				"args":       map[string]any{"text": "hijack"},
			}))
			if err != nil {
				t.Fatalf("external agy hExt mcp.call(assistant=%v) err: %v", asst, err)
			}
			if !strings.Contains(string(marshalTestJSON(t, extCall)), `"is_error":true`) {
				t.Fatalf("external agy hExt (assistant=%v) invoked guest tool: %s", asst, string(marshalTestJSON(t, extCall)))
			}
		}
		if hubToolCalls != 1 {
			t.Fatalf("hub mcp.call count = %d, want 1 (denied calls must not reach hub)", hubToolCalls)
		}
	})

	// P2: authoritative revocation tombstone wins over stale runtime row with empty/mismatched Cwd in assistant.guest_delete.
	t.Run("p2_revoked_tombstone_wins_over_stale_runtime_row", func(t *testing.T) {
		n, _ := runtimeNode(t)
		roomRel := filepath.Join(".persona", "guest-meeting", "11111111-2222-3333-4444-555555555563")
		roomDir := n.assistantDirOf(roomRel)
		if err := os.MkdirAll(roomDir, 0o700); err != nil {
			t.Fatal(err)
		}
		roomID := "agy-r15-stale-row"
		h := &runtimeConn{serial: 1, ready: true, builtinAgy: true, hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(h, []proto.Session{{SessionID: roomID, Cwd: ""}})
		n.state.revokeGuestWithCwd(roomID, guestMeeting, roomDir)

		params, _ := json.Marshal(map[string]string{"dir": roomRel, "session_id": roomID})
		if _, err := n.assistantGuestDelete(params); err != nil {
			t.Fatalf("assistant.guest_delete failed when revoked tombstone matched despite stale empty runtime row: %v", err)
		}
		if _, err := os.Stat(roomDir); !os.IsNotExist(err) {
			t.Fatalf("roomDir still exists: stat err=%v", err)
		}
	})
}

func TestGuestRuntimeGuardsRound16Regressions(t *testing.T) {
	// P1-1: node.sock mcp.tools and mcp.call must deny unverified callers (assistant=false or downgraded assistant=true)
	// targeting an active guest session, while allowing the verified owning built-in guest worker.
	t.Run("p1_1_nodesock_mcp_requires_verified_assistant_for_guest", func(t *testing.T) {
		n, fh := runtimeNode(t)
		rh := n.runtimeHost
		hubCalls := 0
		fh.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			switch method {
			case "mcp.tools":
				hubCalls++
				return map[string]any{"tools": []proto.Tool{{Name: "meeting_lines"}, {Name: "kb_search"}}}, nil, true
			case "mcp.call":
				hubCalls++
				return proto.TextResult("secret transcript", false), nil, true
			}
			return nil, nil, false
		}

		const guestID = "agy-r16-p11-guest"
		const roomUUID = "room-r16-p11"
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", roomUUID))
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Cwd:              roomDir,
			Guest:            []string{"meeting_lines"},
			GuestKind:        guestMeeting,
			GuestRoomID:      roomUUID,
		})
		hBuiltin := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true,
			hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r16-p11"},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r16-p11"
		rh.agy().mu.Unlock()
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(hBuiltin, []proto.Session{{SessionID: guestID, Cwd: roomDir}})

		callSock := func(req map[string]any) map[string]any {
			t.Helper()
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				n.serveSock(context.Background(), a)
			}()
			raw, _ := json.Marshal(req)
			if _, err := b.Write(append(raw, '\n')); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(b).ReadBytes('\n')
			_ = b.Close()
			<-done
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			if err := json.Unmarshal(line, &out); err != nil {
				t.Fatalf("unmarshal %s: %v", line, err)
			}
			return out
		}

		// assistant=false over node.sock must NOT list or call guest tools.
		for _, asst := range []bool{false} {
			toolsResp := callSock(map[string]any{"kind": "mcp.tools", "session_id": guestID, "assistant": asst})
			if tools, _ := toolsResp["tools"].([]any); len(tools) != 0 {
				t.Fatalf("node.sock mcp.tools(assistant=%v) leaked guest tools: %v", asst, toolsResp)
			}
			callResp := callSock(map[string]any{"kind": "mcp.call", "session_id": guestID, "assistant": asst, "name": "meeting_lines", "args": map[string]any{}})
			if isErr, _ := callResp["is_error"].(bool); !isErr {
				t.Fatalf("node.sock mcp.call(assistant=%v) allowed unverified guest call: %v", asst, callResp)
			}
		}
		if hubCalls != 0 {
			t.Fatalf("unverified node.sock guest calls reached hub: hubCalls=%d, want 0", hubCalls)
		}

		// Downgraded assistant=true from an unrelated local process over Unix socket must also be denied.
		if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			sockDir, err := os.MkdirTemp("/tmp", "pr16-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
			sockPath := filepath.Join(sockDir, "n.sock")
			ln, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			srvDone := make(chan struct{})
			defer func() {
				_ = ln.Close()
				<-srvDone
			}()
			go func() {
				defer close(srvDone)
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					go n.serveSock(context.Background(), conn)
				}
			}()
			callUnix := func(req map[string]any) map[string]any {
				t.Helper()
				c, err := net.Dial("unix", sockPath)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				raw, _ := json.Marshal(req)
				if _, err := c.Write(append(raw, '\n')); err != nil {
					t.Fatal(err)
				}
				var out map[string]any
				if err := json.NewDecoder(c).Decode(&out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			for _, asst := range []bool{false, true} {
				toolsResp := callUnix(map[string]any{"kind": "mcp.tools", "session_id": guestID, "assistant": asst})
				if tools, _ := toolsResp["tools"].([]any); len(tools) != 0 {
					t.Fatalf("unix mcp.tools(assistant=%v) from unrelated pid leaked guest tools: %v", asst, toolsResp)
				}
				callResp := callUnix(map[string]any{"kind": "mcp.call", "session_id": guestID, "assistant": asst, "name": "meeting_lines", "args": map[string]any{}})
				if isErr, _ := callResp["is_error"].(bool); !isErr {
					t.Fatalf("unix mcp.call(assistant=%v) from unrelated pid allowed guest call: %v", asst, callResp)
				}
			}
			if hubCalls != 0 {
				t.Fatalf("unrelated unix peer guest calls reached hub: hubCalls=%d, want 0", hubCalls)
			}

			// Verified owning built-in runtime worker over Unix socket succeeds on mcp.tools and mcp.call.
			hBuiltin.mu.Lock()
			hBuiltin.pid = os.Getppid()
			hBuiltin.attestedPIDs = map[string]attestedWorker{guestID: {pid: os.Getpid()}}
			hBuiltin.mu.Unlock()
			okTools := callUnix(map[string]any{"kind": "mcp.tools", "session_id": guestID, "assistant": true})
			if tools, _ := okTools["tools"].([]any); len(tools) != 1 {
				t.Fatalf("verified guest mcp.tools = %v, want 1 tool", okTools)
			}
			okCall := callUnix(map[string]any{"kind": "mcp.call", "session_id": guestID, "assistant": true, "name": "meeting_lines", "args": map[string]any{}})
			if isErr, _ := okCall["is_error"].(bool); isErr {
				t.Fatalf("verified guest mcp.call failed: %v", okCall)
			}
			if hubCalls != 2 {
				t.Fatalf("verified guest hubCalls = %d, want 2", hubCalls)
			}
		}
	})

	// P1-2: active tracked runtime worker that fails runtimeWorkerBoundToSession (ownership takeover or instance
	// rotation) must NEVER fall through to runtimeMayName and escalate to Owner Assistant.
	t.Run("p1_2_unbound_tracked_worker_never_falls_through_to_runtimeMayName", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rh := n.runtimeHost
		const guestID = "agy-r16-p12-guest"
		const ownerID = "agy-r16-p12-owner"
		ownerCwd := filepath.Join(n.home, ".persona", "assistant")
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "room-r16-p12"))
		n.state.put(ownerID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Cwd:              roomDir,
			Guest:            []string{"meeting_lines"},
			GuestKind:        guestMeeting,
			GuestRoomID:      "room-r16-p12",
		})

		const rtPID, workerPID, childPID = 9100, 9101, 9102
		parent := func(pid int) (int, error) {
			switch pid {
			case childPID:
				return workerPID, nil
			case workerPID:
				return rtPID, nil
			default:
				return 1, nil
			}
		}

		hBuiltin := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true, pid: rtPID,
			hello:        runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r16-p12"},
			attestedPIDs: map[string]attestedWorker{guestID: {pid: workerPID}},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true
		hOther := &runtimeConn{
			serial: 2, ready: true,
			hello: runtimeHello{Runtime: "other-rt", Agent: "other"},
		}
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r16-p12"
		rh.agy().mu.Unlock()
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.conns[2] = hOther
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(hBuiltin, []proto.Session{
			{SessionID: ownerID, Cwd: ownerCwd},
			{SessionID: guestID, Cwd: roomDir},
		})

		// Baseline: bound guest worker is locked to guestID even when naming ownerID.
		if id, _, ok := n.mcpAssistantOf(childPID, nil, parent, ownerID); !ok || id != guestID {
			t.Fatalf("baseline mcpAssistantOf = (%q, %v), want (%q, true)", id, ok, guestID)
		}

		// Trigger A: hOther lists guestID so hBuiltin loses ownership -> runtimeWorkerBoundToSession becomes false.
		// Must refuse rather than falling through to runtimeMayName(hBuiltin, ownerID).
		n.runtimes.setSessions(hOther, []proto.Session{{SessionID: guestID, Cwd: roomDir}})
		if id, _, ok := n.mcpAssistantOf(childPID, nil, parent, ownerID); ok {
			t.Fatalf("Trigger A (ownership lost) escalated to owner via runtimeMayName: got (%q, true)", id)
		}

		// Trigger B: restore ownership to hBuiltin, then rotate rh.agy().instance so runtimeSupportsGuest becomes false.
		n.runtimes.setSessions(hOther, nil)
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r16-p12-rotated"
		rh.agy().mu.Unlock()
		if id, _, ok := n.mcpAssistantOf(childPID, nil, parent, ownerID); ok {
			t.Fatalf("Trigger B (instance rotated) escalated to owner via runtimeMayName: got (%q, true)", id)
		}
	})

	// P1-3: revoked/deleted GuestRoomID stays classified as fail-closed guest across runtime.sock and node.sock,
	// and runtime.sock mcp.call never forwards unowned p.SessionID to the Hub.
	t.Run("p1_3_revoked_guest_room_id_and_unowned_runtime_mcp_call", func(t *testing.T) {
		n, fh := runtimeNode(t)
		rh := n.runtimeHost
		var lastParams map[string]any
		hubCalls := 0
		fh.answer = func(method string, raw json.RawMessage) (any, error, bool) {
			if method == "mcp.call" {
				hubCalls++
				_ = json.Unmarshal(raw, &lastParams)
				return proto.TextResult("ok", false), nil, true
			}
			return nil, nil, false
		}

		const guestID = "agy-r16-p13-guest"
		const roomUUID = "room-r16-p13-uuid"
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", roomUUID))
		n.state.put(guestID, sessionState{
			Launcher:         agyAgent,
			RuntimeAssistant: true,
			Cwd:              roomDir,
			Guest:            []string{"meeting_lines"},
			GuestKind:        guestMeeting,
			GuestRoomID:      roomUUID,
		})
		// Revoke the guest session (simulating mode escalation / delete / abort).
		n.state.revokeGuestWithCwd(guestID, guestMeeting, roomDir)

		isGuest, isRoom, _, tools, _ := n.guestSessionInfo(roomUUID, "")
		if !isGuest || !isRoom || len(tools) != 0 {
			t.Fatalf("guestSessionInfo(revoked roomUUID) = (guest=%v, room=%v, tools=%v), want (true, true, nil)", isGuest, isRoom, tools)
		}

		hBuiltin := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true,
			hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r16-p13"},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r16-p13"
		rh.agy().mu.Unlock()
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.mu.Unlock()

		// runtime.sock mcp.call naming revoked roomUUID must be denied without hitting Hub.
		resRT, err := rh.request(context.Background(), hBuiltin, "mcp.call", marshalTestJSON(t, map[string]any{
			"session_id": roomUUID,
			"assistant":  false,
			"name":       "meeting_lines",
			"args":       map[string]any{},
		}))
		if err != nil {
			t.Fatalf("runtime.sock mcp.call(roomUUID) err: %v", err)
		}
		if !strings.Contains(string(marshalTestJSON(t, resRT)), `"is_error":true`) {
			t.Fatalf("runtime.sock mcp.call(revoked roomUUID) succeeded: %s", string(marshalTestJSON(t, resRT)))
		}

		// node.sock mcp.call naming revoked roomUUID must also be denied without hitting Hub.
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			n.serveSock(context.Background(), a)
		}()
		raw, _ := json.Marshal(map[string]any{
			"kind":       "mcp.call",
			"session_id": roomUUID,
			"assistant":  false,
			"name":       "meeting_lines",
			"args":       map[string]any{},
		})
		_, _ = b.Write(append(raw, '\n'))
		line, err := bufio.NewReader(b).ReadBytes('\n')
		_ = b.Close()
		<-done
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(line), `"is_error":true`) {
			t.Fatalf("node.sock mcp.call(revoked roomUUID) succeeded: %s", string(line))
		}
		if hubCalls != 0 {
			t.Fatalf("revoked roomUUID calls reached hub: hubCalls=%d, want 0", hubCalls)
		}

		// Unowned non-guest session_id on runtime.sock mcp.call must strip session_id before calling Hub.
		resUnowned, err := rh.request(context.Background(), hBuiltin, "mcp.call", marshalTestJSON(t, map[string]any{
			"session_id": "some-unowned-hub-id",
			"assistant":  false,
			"name":       "kb_search",
			"args":       map[string]any{},
		}))
		if err != nil || strings.Contains(string(marshalTestJSON(t, resUnowned)), `"is_error":true`) {
			t.Fatalf("runtime.sock unowned non-guest mcp.call = (%s, %v)", string(marshalTestJSON(t, resUnowned)), err)
		}
		if hubCalls != 1 {
			t.Fatalf("hubCalls = %d, want 1", hubCalls)
		}
		if gotSID, _ := lastParams["session_id"].(string); gotSID != "" {
			t.Fatalf("runtime.sock unowned mcp.call forwarded session_id=%q to hub, want empty", gotSID)
		}
		if unattr, _ := lastParams["visibility_unattributed"].(bool); !unattr {
			t.Fatalf("runtime.sock unowned mcp.call visibility_unattributed=%v, want true", unattr)
		}
	})
}

func TestGuestRuntimeGuardsRound17Regressions(t *testing.T) {
	// P1-1: assistantOf, mcpAssistantOf, and otherAssistantWorker enforce nearest-first barriers across tracked
	// runtime workers so nested closed/unbound guest workers never escalate to an outer Owner Assistant.
	t.Run("p1_1_nearest_first_tracked_worker_barriers", func(t *testing.T) {
		n, _ := runtimeNode(t)
		rh := n.runtimeHost
		const ownerID = "agy-r17-owner"
		const guestID = "agy-r17-guest"
		const rtPID = 61000
		const outerPID = 61001
		const innerPID = 61002
		const peerPIDVal = 61003

		ownerCwd := n.assistantDirOf("owner-r17")
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "r17-p11"))
		n.state.put(ownerID, sessionState{Launcher: agyAgent, RuntimeAssistant: true, Cwd: ownerCwd})
		n.state.put(guestID, sessionState{
			Launcher: agyAgent, RuntimeAssistant: true, Cwd: roomDir,
			Guest: []string{"meeting_say"}, GuestKind: guestMeeting, GuestRoomID: "room-r17-p11",
		})
		parent := func(pid int) (int, error) {
			switch pid {
			case peerPIDVal:
				return innerPID, nil
			case innerPID:
				return outerPID, nil
			case outerPID:
				return rtPID, nil
			default:
				return 1, nil
			}
		}

		hBuiltin := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true, pid: rtPID,
			hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r17-p11"},
			attestedPIDs: map[string]attestedWorker{
				ownerID: {pid: outerPID},
				guestID: {pid: innerPID},
			},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true
		hOther := &runtimeConn{serial: 2, ready: true, hello: runtimeHello{Runtime: "other-rt", Agent: "other"}}
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r17-p11"
		rh.agy().mu.Unlock()
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.conns[2] = hOther
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(hBuiltin, []proto.Session{
			{SessionID: ownerID, Cwd: ownerCwd},
			{SessionID: guestID, Cwd: roomDir},
		})

		// Ownership lost on inner guest worker: assistantOf and mcpAssistantOf must stop at innerPID instead of climbing to outerPID.
		n.runtimes.setSessions(hOther, []proto.Session{{SessionID: guestID, Cwd: roomDir}})
		if id, ok := n.assistantOf(peerPIDVal, parent); ok {
			t.Fatalf("assistantOf climbed over unbound inner worker to outer owner: got (%q, true)", id)
		}
		if id, _, ok := n.mcpAssistantOf(peerPIDVal, nil, parent, ownerID); ok {
			t.Fatalf("mcpAssistantOf climbed over unbound inner worker to outer owner: got (%q, true)", id)
		}

		// otherAssistantWorker must return true when nearest worker (innerPID=guestID) differs from ownerID even if outerPID=ownerID.
		workers := n.runtimes.allAssistantWorkers()
		line := lineage(peerPIDVal, parent)
		if !otherAssistantWorker(workers, hBuiltin, ownerID, line, func(w string) bool { return w == ownerID }) {
			t.Fatalf("otherAssistantWorker masked closer guest worker behind outer owner match")
		}

		// Closed inner worker must also stop assistantOf from climbing to outer owner.
		n.runtimes.setSessions(hOther, nil)
		n.runtimes.mu.Lock()
		if n.runtimes.closedWorkers == nil {
			n.runtimes.closedWorkers = map[int]closedAssistantWorker{}
		}
		n.runtimes.closedWorkers[innerPID] = closedAssistantWorker{runtimePID: rtPID, session: guestID, revoked: true}
		n.runtimes.mu.Unlock()
		hBuiltin.mu.Lock()
		delete(hBuiltin.attestedPIDs, guestID)
		hBuiltin.mu.Unlock()
		if id, ok := n.assistantOf(peerPIDVal, parent); ok {
			t.Fatalf("assistantOf climbed over closed inner worker to outer owner: got (%q, true)", id)
		}
	})

	// P1-2: agySessionSafeIdle excludes guest sessions, and agyIdleCompactBeforeInput propagates guest revocation.
	t.Run("p1_2_guest_idle_compaction_and_revocation_propagation", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r17-idle-guest"
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "r17-p12"))
		n.state.put(guestID, sessionState{
			Launcher: agyAgent, RuntimeAssistant: true, Cwd: roomDir,
			Guest: []string{"meeting_say"}, GuestKind: guestMeeting, GuestRoomID: "room-r17-p12",
		})
		h := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true,
			hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r17-p12"},
		}
		h.hello.Caps.Assistant = true
		h.hello.Caps.GuestIsolation = true
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		row := proto.Session{SessionID: guestID, Cwd: roomDir, Status: proto.StatusIdle, ContextTokens: 999999}
		n.runtimes.setSessions(h, []proto.Session{row})

		if n.agySessionSafeIdle(h, row) {
			t.Fatalf("agySessionSafeIdle(guest) = true, want false")
		}

		// If a guest was revoked while waiting on an in-flight silent compaction, agyIdleCompactBeforeInput must return an error.
		done := make(chan struct{})
		n.runtimes.mu.Lock()
		if n.runtimes.compactions == nil {
			n.runtimes.compactions = map[string]*runtimeCompaction{}
		}
		n.runtimes.compactions[guestID] = &runtimeCompaction{
			state:  &proto.Compaction{State: proto.CompactionRunning},
			silent: true,
			done:   done,
		}
		n.runtimes.mu.Unlock()
		n.state.revokeGuest(guestID, guestMeeting)
		close(done)
		err := n.agyIdleCompactBeforeInput(context.Background(), h, guestID, "hello", nil, true, true)
		if !errors.Is(err, errRoomRecord) {
			t.Fatalf("agyIdleCompactBeforeInput(revoked guest) err = %v, want errRoomRecord", err)
		}
	})

	// P1-3: guestSessionInfo never borrows stT.Guest across a transcript alias, and runtime guests require runtimeSessionID.
	t.Run("p1_3_no_transcript_tool_borrowing_and_runtime_session_id_required", func(t *testing.T) {
		n, fh := runtimeNode(t)
		rh := n.runtimeHost
		hubCalls := 0
		fh.answer = func(method string, raw json.RawMessage) (any, error, bool) {
			if method == "mcp.call" || method == "mcp.tools" {
				hubCalls++
				return proto.TextResult("ok", false), nil, true
			}
			return nil, nil, false
		}

		const claudeGuestUUID = "11111111-2222-3333-4444-555555555555"
		const unattestedAgyID = "agy-r17-transcript-borrow"
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", "r17-p13"))
		n.state.put(claudeGuestUUID, sessionState{
			Launcher: "claude", Cwd: roomDir,
			Guest: []string{"lark_agent_reply", "meeting_say"}, GuestKind: guestMeeting,
		})
		hBuiltin := &runtimeConn{
			serial: 1, ready: true, builtinAgy: true,
			hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-r17-p13"},
		}
		hBuiltin.hello.Caps.Assistant = true
		hBuiltin.hello.Caps.AssistantEnvironment = true
		hBuiltin.hello.Caps.GuestIsolation = true
		rh.agy().mu.Lock()
		rh.agy().instance = "inst-r17-p13"
		rh.agy().mu.Unlock()
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = hBuiltin
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(hBuiltin, []proto.Session{
			{SessionID: unattestedAgyID, Cwd: roomDir},
			{SessionID: claudeGuestUUID, Cwd: roomDir},
		})
		hBuiltin.mu.Lock()
		hBuiltin.transcripts = map[string]string{unattestedAgyID: claudeGuestUUID}
		hBuiltin.mu.Unlock()

		// Transcript-aliased runtime session must be classified as guest with nil tools (fail closed).
		isGuest, isRoom, _, tools, _ := n.guestSessionInfo(unattestedAgyID, "")
		if !isGuest || !isRoom || len(tools) != 0 {
			t.Fatalf("guestSessionInfo(transcript-aliased) = (guest=%v, room=%v, tools=%v), want (true, true, nil)", isGuest, isRoom, tools)
		}
		// Runtime claiming offline Claude guest UUID directly (!runtimeSessionID) must be denied on runtimeMayName & runtime.sock.
		if n.runtimeMayName(hBuiltin, claudeGuestUUID) {
			t.Fatalf("runtimeMayName allowed runtime to claim non-runtime Claude guest UUID %q", claudeGuestUUID)
		}
		resCall, err := rh.request(context.Background(), hBuiltin, "mcp.call", marshalTestJSON(t, map[string]any{
			"session_id": claudeGuestUUID, "assistant": true, "name": "meeting_say", "args": map[string]any{},
		}))
		if err != nil || !strings.Contains(string(marshalTestJSON(t, resCall)), `"is_error":true`) {
			t.Fatalf("runtime.sock mcp.call(Claude guest UUID) = (%s, %v), want denied", string(marshalTestJSON(t, resCall)), err)
		}
		resTools, err := rh.request(context.Background(), hBuiltin, "mcp.tools", marshalTestJSON(t, map[string]any{
			"session_id": claudeGuestUUID, "assistant": true,
		}))
		if err != nil || strings.Contains(string(marshalTestJSON(t, resTools)), `"meeting_say"`) {
			t.Fatalf("runtime.sock mcp.tools(Claude guest UUID) = (%s, %v), want empty", string(marshalTestJSON(t, resTools)), err)
		}
		if hubCalls != 0 {
			t.Fatalf("hubCalls = %d, want 0", hubCalls)
		}
	})

	// P1-4: RevokedGuestRoomID persists across cold restart/merge so revoked meeting rooms stay fail-closed.
	t.Run("p1_4_revoked_guest_room_id_persists_across_restart", func(t *testing.T) {
		persisted := map[string]sessionState{}
		n1, _ := runtimeNode(t)
		n1.state.mu.Lock()
		n1.state.persist = func(id string, v sessionState) {
			persisted[id] = v
		}
		n1.state.mu.Unlock()
		const guestID = "agy-r17-p14-guest"
		const roomUUID = "66666666-7777-8888-9999-aaaaaaaaaaaa"
		roomDir := n1.assistantDirOf(filepath.Join(".persona", "guest-meeting", roomUUID))
		n1.state.put(guestID, sessionState{
			Launcher: agyAgent, RuntimeAssistant: true, Cwd: roomDir,
			Guest: []string{"meeting_lines"}, GuestKind: guestMeeting, GuestRoomID: roomUUID,
		})
		n1.state.revokeGuestWithCwd(guestID, guestMeeting, roomDir)

		pv, ok := persisted[guestID]
		if !ok || pv.GuestRoomID != "" || pv.RevokedGuestRoomID != roomUUID || pv.Guest == nil || len(pv.Guest) != 0 {
			t.Fatalf("persisted revoked state = (%+v, ok=%v), want Guest=[] GuestRoomID=\"\" RevokedGuestRoomID=%q", pv, ok, roomUUID)
		}

		// Simulate cold node restart merging the persisted record back from Hub/DB.
		n2, fh2 := runtimeNode(t)
		hubCalls := 0
		fh2.answer = func(method string, raw json.RawMessage) (any, error, bool) {
			if method == "mcp.call" {
				hubCalls++
				return proto.TextResult("ok", false), nil, true
			}
			return nil, nil, false
		}
		n2.state.merge(map[string]sessionState{guestID: pv})

		isGuest, isRoom, _, tools, _ := n2.guestSessionInfo(roomUUID, "")
		if !isGuest || !isRoom || len(tools) != 0 {
			t.Fatalf("after restart guestSessionInfo(roomUUID) = (guest=%v, room=%v, tools=%v), want (true, true, nil)", isGuest, isRoom, tools)
		}
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			n2.serveSock(context.Background(), a)
		}()
		raw, _ := json.Marshal(map[string]any{
			"kind": "mcp.call", "session_id": roomUUID, "assistant": false, "name": "meeting_lines", "args": map[string]any{},
		})
		_, _ = b.Write(append(raw, '\n'))
		line, err := bufio.NewReader(b).ReadBytes('\n')
		_ = b.Close()
		<-done
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(line), `"is_error":true`) || hubCalls != 0 {
			t.Fatalf("after restart node.sock mcp.call(roomUUID) = %s (hubCalls=%d), want denied without hitting hub", string(line), hubCalls)
		}
	})
}

func TestGuestRuntimeGuardsRound18Regressions(t *testing.T) {
	// P1-1: pre-load revokeGuest(id, "") with fallback kind "revoked" must NOT clobber "meeting"
	// when state.load later merges the persisted meeting room record, and roomState must still
	// recognize already-persisted "revoked" tombstones in a meeting room directory.
	t.Run("p1_1_revoked_sentinel_upgrades_to_meeting_on_merge_and_roomState", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const guestID = "agy-r18-preload-revoke"
		const roomUUID = "77777777-8888-9999-aaaa-bbbbbbbbbbbb"
		roomDir := n.assistantDirOf(filepath.Join(".persona", "guest-meeting", roomUUID))

		// Pre-load revocation before state.load arrives sets fallback kind="revoked".
		n.state.revokeGuest(guestID, "")
		// Later state.load merges persisted active meeting room record.
		n.state.merge(map[string]sessionState{
			guestID: {
				Launcher:         agyAgent,
				RuntimeAssistant: true,
				Cwd:              roomDir,
				Guest:            []string{"meeting_say"},
				GuestKind:        guestMeeting,
				GuestRoomID:      roomUUID,
			},
		})
		isGuest, isRoom, kind, tools, _ := n.guestSessionInfo(guestID, "")
		if !isGuest || !isRoom || kind != guestMeeting || len(tools) != 0 {
			t.Fatalf("guestSessionInfo(guestID) = (guest=%v, room=%v, kind=%q, tools=%v), want (true, true, %q, nil)", isGuest, isRoom, kind, tools, guestMeeting)
		}
		isGuestR, isRoomR, kindR, toolsR, _ := n.guestSessionInfo(roomUUID, "")
		if !isGuestR || !isRoomR || kindR != guestMeeting || len(toolsR) != 0 {
			t.Fatalf("guestSessionInfo(roomUUID) = (guest=%v, room=%v, kind=%q, tools=%v), want (true, true, %q, nil)", isGuestR, isRoomR, kindR, toolsR, guestMeeting)
		}
		// Defense-in-depth: roomState recognizes a persisted tombstone whose GuestKind was "revoked".
		if !n.roomState(sessionState{GuestKind: "revoked", Cwd: roomDir}) {
			t.Fatal("roomState(GuestKind=\"revoked\", Cwd=roomDir) = false, want true")
		}
	})

	// P2-1: agySessionSafeIdleCheck fails closed while state is still loading (!recordsLoaded)
	// and rejects guest sessions after state loads.
	t.Run("p2_1_idle_compact_fails_closed_before_state_load_and_rejects_guest", func(t *testing.T) {
		n, _ := runtimeNode(t)
		const sid = "agy-r18-p21-guest"
		h := &runtimeConn{
			serial: 1,
			ready:  true,
			peer:   &rpc.Peer{},
			hello:  runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent},
		}
		h.hello.Caps.Assistant = true
		row := proto.Session{SessionID: sid, Cwd: t.TempDir(), Status: proto.StatusIdle}
		n.runtimes.mu.Lock()
		n.runtimes.conns[1] = h
		n.runtimes.mu.Unlock()
		n.runtimes.setSessions(h, []proto.Session{row})
		n.stateReady = make(chan struct{}) // state not yet loaded
		if n.agySessionSafeIdleCheck(h, row, false) {
			t.Fatal("agySessionSafeIdleCheck returned true while !recordsLoaded()")
		}
		close(n.stateReady)

		guestDir := n.assistantDirOf(filepath.Join(".persona", "guest", "ext-r18"))
		n.state.put(sid, sessionState{
			Launcher: agyAgent, RuntimeAssistant: true, Cwd: guestDir,
			Guest: []string{"agent_read"}, GuestKind: "ext",
		})
		if n.agySessionSafeIdleCheck(h, row, false) {
			t.Fatal("agySessionSafeIdleCheck returned true for guest session after state load")
		}
	})
}
