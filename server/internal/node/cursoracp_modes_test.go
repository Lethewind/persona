//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

func cursorACPListedSession(t *testing.T, n *Node, sid string) proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var resp struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal sessions.list: %v", err)
	}
	for _, s := range resp.Sessions {
		if s.SessionID == sid {
			return s
		}
	}
	t.Fatalf("session %s not found in sessions.list (%d sessions)", sid, len(resp.Sessions))
	return proto.Session{}
}

func startFakeCursorSession(t *testing.T, n *Node, cwd, mode string) string {
	t.Helper()
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"launcher":        "cursor",
		"cwd":             cwd,
		"permission_mode": mode,
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var started struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &started); err != nil || started.Session.SessionID == "" {
		t.Fatalf("unexpected session.start reply: %s (%v)", string(raw), err)
	}
	return started.Session.SessionID
}

func waitCursorPermResponses(t *testing.T, n *Node, sid, traceFile string, wantCount int) []string {
	t.Helper()
	var got []string
	pollCursorACPCondition(t, 10*time.Second, 25*time.Millisecond, func() bool {
		outcomes := readCursorTracePermOutcomes(t, traceFile)
		if len(outcomes) >= wantCount {
			s := cursorACPListedSession(t, n, sid)
			if s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked {
				got = outcomes
				return true
			}
		}
		return false
	})
	return got
}

func waitCursorSessionIdle(t *testing.T, n *Node, sid string) {
	t.Helper()
	pollCursorACPCondition(t, 10*time.Second, 25*time.Millisecond, func() bool {
		s := cursorACPListedSession(t, n, sid)
		return s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked
	})
}

func countCursorTraceEvents(t *testing.T, traceFile, eventName string) int {
	t.Helper()
	raw, err := os.ReadFile(traceFile)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) == nil && ev["event"] == eventName {
			n++
		}
	}
	return n
}

func readCursorTracePermOutcomes(t *testing.T, traceFile string) []string {
	t.Helper()
	raw, err := os.ReadFile(traceFile)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev struct {
			Event  string `json:"event"`
			Result struct {
				Outcome struct {
					Outcome  string `json:"outcome"`
					OptionID string `json:"optionId"`
				} `json:"outcome"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "perm_response" {
			if ev.Result.Outcome.OptionID != "" {
				out = append(out, ev.Result.Outcome.OptionID)
			} else {
				out = append(out, ev.Result.Outcome.Outcome)
			}
		}
	}
	return out
}

// Regression test: Cursor ACP rows must advertise bypass_available=true and
// capabilities.permission_modes without "auto", so clients enable Full access
// instead of disabling it and offering unsupported "auto".
func TestCursorACPModeCapabilitiesAndBypassAvailable(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	useFakeCursorACP(t, cursorHome, "default", "11111111-2222-4333-8444-555555555551", traceFile)

	n, _, _, _ := setupCursorACPTestNode(t, home, nil)
	sid := startFakeCursorSession(t, n, workDir, proto.ModeDefault)

	row := cursorACPListedSession(t, n, sid)
	if !row.BypassAvailable {
		t.Fatalf("expected BypassAvailable=true on Cursor ACP session, got false (row=%+v)", row)
	}
	if row.Capabilities == nil || row.Capabilities.Modes == nil || !*row.Capabilities.Modes {
		t.Fatalf("expected capabilities.modes=true, got %+v", row.Capabilities)
	}
	gotModes := row.Capabilities.PermissionModes.List()
	wantModes := []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass}
	if !slices.Equal(gotModes, wantModes) {
		t.Fatalf("capabilities.permission_modes = %v, want %v", gotModes, wantModes)
	}
}

// Regression test: session.modes must NOT silently downgrade "auto" to "default",
// must fall back "auto" -> "bypassPermissions" on ordinary sessions, must return
// applied/changed/permission_mode to the hub, and must immediately take effect on tool approval.
func TestCursorACPSessionModesAutoFallbackAndReply(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	useFakeCursorACP(t, cursorHome, "default", "11111111-2222-4333-8444-555555555551", traceFile)

	n, _, asked, _ := setupCursorACPTestNode(t, home, func(proto.Interaction) proto.Resolution {
		t.Error("unexpected permission card after switching mode")
		return proto.Resolution{Allow: proto.Bool(true)}
	})
	sid := startFakeCursorSession(t, n, workDir, proto.ModeDefault)

	// Simulate an older client or assistant sending permission_mode="auto".
	raw, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id":      sid,
		"permission_mode": "auto",
	})
	if err != nil {
		t.Fatalf("session.modes(auto): %v", err)
	}
	var reply struct {
		OK             bool   `json:"ok"`
		Applied        string `json:"applied"`
		Changed        *bool  `json:"changed"`
		PermissionMode string `json:"permission_mode"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("unmarshal session.modes reply %q: %v", string(raw), err)
	}
	if !reply.OK || reply.Applied != "now" || reply.Changed == nil || !*reply.Changed || reply.PermissionMode != proto.ModeBypass {
		t.Fatalf("session.modes(auto) reply = %s, want ok=true applied=now changed=true permission_mode=bypassPermissions", string(raw))
	}

	row := cursorACPListedSession(t, n, sid)
	if row.PermissionMode != proto.ModeBypass {
		t.Fatalf("sessions.list permission_mode = %q, want %q", row.PermissionMode, proto.ModeBypass)
	}

	// Verify persisted state on disk reflects bypassPermissions, not default.
	uuid, _ := cursor.ECursorACPUUIDFromID(sid)
	st := cursor.EReadCursorACPState(filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid))
	if st.PermissionMode != proto.ModeBypass {
		t.Fatalf("persisted state permission_mode = %q, want %q", st.PermissionMode, proto.ModeBypass)
	}

	// Run a bash tool call and verify it auto-approves with allow-once and no card.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "RUN_PERM please",
	}); err != nil {
		t.Fatalf("session.send: %v", err)
	}
	outcomes := waitCursorPermResponses(t, n, sid, traceFile, 1)
	if len(*asked) != 0 {
		t.Fatalf("expected 0 permission cards in bypassPermissions mode, got %d", len(*asked))
	}
	if !slices.Equal(outcomes, []string{"allow-once"}) {
		t.Fatalf("ACP permission outcomes = %v, want [allow-once]", outcomes)
	}

	// Verify switching back to acceptEdits and default reports effective mode immediately.
	for _, wantMode := range []string{"acceptEdits", proto.ModeDefault} {
		raw, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id":      sid,
			"permission_mode": wantMode,
		})
		if err != nil {
			t.Fatalf("session.modes(%s): %v", wantMode, err)
		}
		var r struct {
			OK             bool   `json:"ok"`
			Applied        string `json:"applied"`
			Changed        *bool  `json:"changed"`
			PermissionMode string `json:"permission_mode"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("unmarshal reply: %v", err)
		}
		if !r.OK || r.Applied != "now" || r.Changed == nil || !*r.Changed || r.PermissionMode != wantMode {
			t.Fatalf("session.modes(%s) reply = %s", wantMode, string(raw))
		}
		if got := cursorACPListedSession(t, n, sid).PermissionMode; got != wantMode {
			t.Fatalf("sessions.list permission_mode = %q, want %q", got, wantMode)
		}
	}
}

// Regression test (edge case 1): changing permission_mode on an idle-reclaimed (unloaded)
// session must persist without spawning a subprocess, survive subsequent session/load without
// being overwritten by ACP's default mode, and auto-approve subsequent tools.
func TestCursorACPModeChangeWhileIdleReclaimedSurvivesSessionLoad(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	useFakeCursorACP(t, cursorHome, "default", "11111111-2222-4333-8444-555555555551", traceFile)

	n, rh, asked, _ := setupCursorACPTestNode(t, home, func(proto.Interaction) proto.Resolution {
		t.Error("unexpected permission card after mode change while idle-reclaimed")
		return proto.Resolution{Allow: proto.Bool(true)}
	})
	sid := startFakeCursorSession(t, n, workDir, proto.ModeDefault)

	// Reclaim the idle subprocess so s.ProcForTest() == nil.
	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	bridge.BridgeMuForTest().Lock()
	sess := bridge.SessionsForTest()[sid]
	bridge.BridgeMuForTest().Unlock()
	if sess == nil {
		t.Fatalf("session %s not in bridge map", sid)
	}
	bridge.ReclaimIfIdleForTest(sess)
	sess.MuLockForTest()
	procAfterReclaim := sess.ProcForTest()
	sess.MuUnlockForTest()
	if procAfterReclaim != nil {
		t.Fatal("expected proc == nil after reclaimIfIdle")
	}

	spawnsBefore := countCursorTraceEvents(t, traceFile, "spawn")

	// Change permission mode while unloaded.
	raw, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id":      sid,
		"permission_mode": proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("session.modes while unloaded: %v", err)
	}
	var reply struct {
		OK             bool   `json:"ok"`
		Applied        string `json:"applied"`
		PermissionMode string `json:"permission_mode"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if !reply.OK || reply.Applied != "now" || reply.PermissionMode != proto.ModeBypass {
		t.Fatalf("unexpected reply %s", string(raw))
	}

	if spawnsAfter := countCursorTraceEvents(t, traceFile, "spawn"); spawnsAfter != spawnsBefore {
		t.Fatalf("permission-mode-only change on unloaded session spawned subprocess (%d -> %d)", spawnsBefore, spawnsAfter)
	}

	if row := cursorACPListedSession(t, n, sid); row.PermissionMode != proto.ModeBypass {
		t.Fatalf("sessions.list permission_mode = %q, want %q", row.PermissionMode, proto.ModeBypass)
	}

	// Now send a prompt that triggers session/load and a bash permission request.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "RUN_PERM after reload",
	}); err != nil {
		t.Fatalf("session.send after reclaim: %v", err)
	}
	outcomes := waitCursorPermResponses(t, n, sid, traceFile, 1)

	if row := cursorACPListedSession(t, n, sid); row.PermissionMode != proto.ModeBypass {
		t.Fatalf("permission_mode after session/load = %q, want %q", row.PermissionMode, proto.ModeBypass)
	}
	if len(*asked) != 0 {
		t.Fatalf("expected 0 permission cards after reload in bypassPermissions, got %d", len(*asked))
	}
	if !slices.Equal(outcomes, []string{"allow-once"}) {
		t.Fatalf("ACP permission outcomes = %v, want [allow-once]", outcomes)
	}
}

// Regression test (edge case 2): switching a session to bypassPermissions while a
// permission card is already open and waiting must immediately auto-approve that pending
// card with allow-once and withdraw the stale card from the hub (interaction.cancel).
func TestCursorACPPendingPermissionCardAutoApprovedOnModeSwitch(t *testing.T) {
	home := t.TempDir()
	workDir := t.TempDir()
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	useFakeCursorACP(t, cursorHome, "default", "11111111-2222-4333-8444-555555555551", traceFile)

	cardArrived := make(chan string, 1)
	releaseCard := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseCard) }) })

	n, _, _, getNotifies, _ := setupCursorACPTestNodeWithEvents(t, home, func(ix proto.Interaction) proto.Resolution {
		select {
		case cardArrived <- ix.ID:
		default:
		}
		// Block until test cleanup: the mode switch must auto-approve without user tapping the card!
		<-releaseCard
		return proto.Resolution{Dismiss: true}
	})
	sid := startFakeCursorSession(t, n, workDir, proto.ModeDefault)

	// Trigger a Bash permission card while in default mode.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "RUN_PERM pending card",
	}); err != nil {
		t.Fatalf("session.send: %v", err)
	}

	var pendingCardID string
	select {
	case pendingCardID = <-cardArrived:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for permission card to arrive")
	}

	// Switch to bypassPermissions while the card is still pending.
	raw, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id":      sid,
		"permission_mode": proto.ModeBypass,
	})
	if err != nil {
		t.Fatalf("session.modes(bypassPermissions) while card pending: %v", err)
	}
	var reply struct {
		OK             bool   `json:"ok"`
		Applied        string `json:"applied"`
		PermissionMode string `json:"permission_mode"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if !reply.OK || reply.Applied != "now" || reply.PermissionMode != proto.ModeBypass {
		t.Fatalf("unexpected reply: %s", string(raw))
	}

	// The turn must finish promptly without anyone answering the card!
	waitCursorSessionIdle(t, n, sid)

	// Verify ACP received allow-once (never allow-always or cancelled).
	outcomes := readCursorTracePermOutcomes(t, traceFile)
	if !slices.Equal(outcomes, []string{"allow-once"}) {
		t.Fatalf("ACP permission outcomes = %v, want [allow-once]", outcomes)
	}

	// Verify the stale card was cancelled on the hub via interaction.cancel.
	waitCursorACPCondition(t, 3*time.Second, func() bool {
		for _, ev := range getNotifies() {
			if ev.Method != "interaction.cancel" {
				continue
			}
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.ID == pendingCardID {
				return true
			}
		}
		return false
	})

	if row := cursorACPListedSession(t, n, sid); row.PermissionMode != proto.ModeBypass {
		t.Fatalf("sessions.list permission_mode = %q, want %q", row.PermissionMode, proto.ModeBypass)
	}
}
