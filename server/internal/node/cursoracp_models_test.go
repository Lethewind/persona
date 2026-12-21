//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

func readCursorACPStateFile(t *testing.T, cursorHome, uuid string) cursor.ECursorACPState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cursorHome, "acp-sessions", uuid, cursor.ECursorACPStateName))
	if err != nil {
		t.Fatalf("read %s: %v", cursor.ECursorACPStateName, err)
	}
	var st cursor.ECursorACPState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal %s: %v", cursor.ECursorACPStateName, err)
	}
	return st
}

func findSessionRow(t *testing.T, n *Node, sid string) map[string]any {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var res struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal sessions.list: %v", err)
	}
	for _, row := range res.Sessions {
		if row["session_id"] == sid {
			return row
		}
	}
	t.Fatalf("session %q not found in sessions.list (%d rows)", sid, len(res.Sessions))
	return nil
}

// TestCursorACPModelSwitchSyncsModelEffortAndEfforts verifies that:
//  1. Starting a session with a model+effort sets --model, applies ACP configOptions,
//     persists canonical model/effort to .persona-acp-state.json AND node state,
//     and exposes the active model's efforts list on sessions.list.
//  2. Switching ONLY effort via session.modes updates BOTH s.effort AND canonical s.model
//     (e.g. gemini-4-neon-high -> gemini-4-neon-low) so App display, state file, and respawn --model match.
//  3. Switching ONLY model to a no-effort model (auto-smart) clears stale effort to "".
//  4. Switching ONLY model to an effort model (gemini-4-neon) syncs s.model and s.effort
//     to ACP's actual active default (gemini-4-neon-medium / medium).
//  5. Requesting an unsupported effort returns an error and does NOT corrupt s.effort.
func TestCursorACPModelSwitchSyncsModelEffortAndEfforts(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	uuid := "12345678-1234-4321-8123-1234567890ab"
	useFakeCursorACP(t, cursorHome, "parameterized", uuid, traceFile)

	n, _, _, _ := setupCursorACPTestNode(t, home, nil)
	workDir := t.TempDir()

	// 1. New session with model="gemini-4-neon", effort="high".
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"model":           "gemini-4-neon",
		"effort":          "high",
		"permission_mode": "default",
		"prompt":          "hello model sync",
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var startRes struct {
		Session struct {
			SessionID string `json:"session_id"`
			Model     string `json:"model"`
			Effort    string `json:"effort"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID
	if startRes.Session.Model != "gemini-4-neon-high" || startRes.Session.Effort != "high" {
		t.Fatalf("start session = (%q, %q), want (gemini-4-neon-high, high)", startRes.Session.Model, startRes.Session.Effort)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	// Node state must record the model & effort for legacy/fallback recovery.
	if st, ok := n.state.get(sid); !ok || st.Model != "gemini-4-neon-high" || st.ModelEffort != "high" {
		t.Fatalf("node state after start = (%+v, ok=%v), want Model=gemini-4-neon-high Effort=high", st, ok)
	}
	// sessions.list must expose the active model's real effort levels.
	row := findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-high" || row["effort"] != "high" {
		t.Fatalf("sessions.list row = (model=%v, effort=%v), want (gemini-4-neon-high, high)", row["model"], row["effort"])
	}
	rawEfforts, _ := row["efforts"].([]any)
	var gotEfforts []string
	for _, e := range rawEfforts {
		if s, ok := e.(string); ok {
			gotEfforts = append(gotEfforts, s)
		}
	}
	if !slices.Equal(gotEfforts, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("sessions.list efforts = %v, want [low medium high xhigh]", gotEfforts)
	}

	// 2. Switch ONLY effort to "low": canonical model MUST become "gemini-4-neon-low"!
	modeRaw, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"effort":     "low",
	})
	if err != nil {
		t.Fatalf("session.modes effort=low: %v", err)
	}
	var modeRes struct {
		Model   string `json:"model"`
		Effort  string `json:"effort"`
		Changed bool   `json:"changed"`
	}
	if err := json.Unmarshal(modeRaw, &modeRes); err != nil {
		t.Fatalf("unmarshal modes: %v", err)
	}
	if modeRes.Model != "gemini-4-neon-low" || modeRes.Effort != "low" {
		t.Fatalf("session.modes(effort=low) reply = (%q, %q), want (gemini-4-neon-low, low)", modeRes.Model, modeRes.Effort)
	}
	if !modeRes.Changed {
		t.Fatalf("session.modes(effort=low) changed=false, want true")
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-low" || row["effort"] != "low" {
		t.Fatalf("sessions.list after effort=low = (%v, %v), want (gemini-4-neon-low, low)", row["model"], row["effort"])
	}
	persisted := readCursorACPStateFile(t, cursorHome, uuid)
	if persisted.Model != "gemini-4-neon-low" || persisted.Effort != "low" {
		t.Fatalf("persisted state after effort=low = (%q, %q), want (gemini-4-neon-low, low)", persisted.Model, persisted.Effort)
	}
	if st, ok := n.state.get(sid); !ok || st.Model != "gemini-4-neon-low" || st.ModelEffort != "low" {
		t.Fatalf("node state after effort=low = (%+v, ok=%v), want Model=gemini-4-neon-low Effort=low", st, ok)
	}

	// 3. Switch ONLY model to "auto-smart" (no effort support): stale effort MUST clear to ""!
	modeRaw, err = nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"model":      "auto-smart",
	})
	if err != nil {
		t.Fatalf("session.modes model=auto-smart: %v", err)
	}
	modeRes = struct {
		Model   string `json:"model"`
		Effort  string `json:"effort"`
		Changed bool   `json:"changed"`
	}{}
	if err := json.Unmarshal(modeRaw, &modeRes); err != nil {
		t.Fatalf("unmarshal modes auto-smart: %v", err)
	}
	if modeRes.Model != "auto-smart" || modeRes.Effort != "" {
		t.Fatalf("session.modes(model=auto-smart) reply = (%q, %q), want (auto-smart, \"\")", modeRes.Model, modeRes.Effort)
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "auto-smart" || row["effort"] != nil {
		t.Fatalf("sessions.list after model=auto-smart = (model=%v, effort=%v), want (auto-smart, <nil>)", row["model"], row["effort"])
	}

	// Requesting effort on a no-effort model MUST fail rather than silently lying.
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"effort":     "high",
	}); err == nil {
		t.Fatalf("expected error when setting effort on auto-smart, got nil")
	}

	// 4. Switch ONLY model to "gemini-4-neon" (no effort param): must reflect ACP's actual active effort ("medium").
	modeRaw, err = nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"model":      "gemini-4-neon",
	})
	if err != nil {
		t.Fatalf("session.modes model=gemini-4-neon: %v", err)
	}
	modeRes = struct {
		Model   string `json:"model"`
		Effort  string `json:"effort"`
		Changed bool   `json:"changed"`
	}{}
	if err := json.Unmarshal(modeRaw, &modeRes); err != nil {
		t.Fatalf("unmarshal modes gemini-4-neon: %v", err)
	}
	if modeRes.Model != "gemini-4-neon-medium" || modeRes.Effort != "medium" {
		t.Fatalf("session.modes(model=gemini-4-neon) reply = (%q, %q), want (gemini-4-neon-medium, medium)", modeRes.Model, modeRes.Effort)
	}

	// 5. Unsupported effort ("minimal") on gemini-4-neon MUST error and NOT overwrite s.effort.
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"effort":     "minimal",
	}); err == nil {
		t.Fatalf("expected error for unsupported effort=minimal on gemini-4-neon, got nil")
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-medium" || row["effort"] != "medium" {
		t.Fatalf("sessions.list after rejected effort=minimal = (%v, %v), want unchanged (gemini-4-neon-medium, medium)", row["model"], row["effort"])
	}

	// 6. Toggle 1m context ON, preserve [1m] across effort-only change, and toggle [1m] back OFF.
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"model":      "gemini-4-neon-high[1m]",
	}); err != nil {
		t.Fatalf("session.modes gemini-4-neon-high[1m]: %v", err)
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-high[1m]" || row["effort"] != "high" {
		t.Fatalf("sessions.list after 1m on = (%v, %v), want (gemini-4-neon-high[1m], high)", row["model"], row["effort"])
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"effort":     "xhigh",
	}); err != nil {
		t.Fatalf("session.modes effort=xhigh on [1m]: %v", err)
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-xhigh[1m]" || row["effort"] != "xhigh" {
		t.Fatalf("sessions.list after effort=xhigh on [1m] = (%v, %v), want (gemini-4-neon-xhigh[1m], xhigh)", row["model"], row["effort"])
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"model":      "gemini-4-neon-high",
	}); err != nil {
		t.Fatalf("session.modes gemini-4-neon-high (1m off): %v", err)
	}
	row = findSessionRow(t, n, sid)
	if row["model"] != "gemini-4-neon-high" || row["effort"] != "high" {
		t.Fatalf("sessions.list after 1m off = (%v, %v), want (gemini-4-neon-high, high)", row["model"], row["effort"])
	}
}

// TestCursorACPStartFailsOnRejectedModelAndNormalizesDefault verifies that:
//  1. If ACP rejects the explicitly requested model on session.start, session.start returns an error
//     rather than silently falling back to Cursor's default model while lying to the App.
//  2. Passing model="default" does NOT pass "--model default" to cursor-agent and truthfully reports
//     Cursor's actual default model from ACP configOptions.
func TestCursorACPStartFailsOnRejectedModelAndNormalizesDefault(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	uuid := "22345678-1234-4321-8123-1234567890ab"
	useFakeCursorACP(t, cursorHome, "parameterized", uuid, traceFile)

	n, _, _, _ := setupCursorACPTestNode(t, home, nil)
	workDir := t.TempDir()

	// Rejected model must return an error on session.start.
	t.Setenv("FAKE_CURSOR_ACP_REJECT_MODEL", "1")
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "gemini-4-neon-high",
		"prompt":   "should fail",
	}); err == nil {
		t.Fatalf("expected session.start to fail when ACP rejects model, got nil")
	}

	// model="default" must NOT pass "--model default" and must report ACP's real default ("auto-smart").
	t.Setenv("FAKE_CURSOR_ACP_REJECT_MODEL", "")
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "default",
		"prompt":   "hello default",
	})
	if err != nil {
		t.Fatalf("session.start model=default: %v", err)
	}
	var startRes struct {
		Session struct {
			Model  string `json:"model"`
			Effort string `json:"effort"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start default: %v", err)
	}
	if startRes.Session.Model != "auto-smart" {
		t.Fatalf("session.start(model=default) model = %q, want auto-smart", startRes.Session.Model)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)
	for _, e := range readCursorACPTrace(t, traceFile) {
		if e["event"] == "spawn" && e["model_flag"] == "default" {
			t.Fatalf("spawn must not pass --model default; trace event=%+v", e)
		}
	}
}

// TestCursorACPResumeReloadAndLegacyRecovery verifies all session/load paths:
//  1. Idle reclaim + session.send respawns with --model matching the last switched model/effort
//     and re-applies model + effort after session/load.
//  2. Explicit session.start(resume) with a new model/effort spawns with that --model, applies it,
//     AND persists it to .persona-acp-state.json so a later idle reclaim does NOT revert.
//  3. A legacy session on disk with NO .persona-acp-state.json recovers its model from node state
//     (n.state) instead of falling back to Cursor's global default (auto-smart / composer-2.5).
func TestCursorACPResumeReloadAndLegacyRecovery(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	uuid := "32345678-1234-4321-8123-1234567890ab"
	useFakeCursorACP(t, cursorHome, "parameterized", uuid, traceFile)

	n, rh, _, _ := setupCursorACPTestNode(t, home, nil)
	workDir := t.TempDir()

	// Start with gemini-4-neon-high, then switch to gpt-5.5 + xhigh.
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "gemini-4-neon-high",
		"prompt":   "turn 1",
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	var startRes struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": sid,
		"model":      "gpt-5.5",
		"effort":     "xhigh",
	}); err != nil {
		t.Fatalf("session.modes gpt-5.5 xhigh: %v", err)
	}

	// Simulate idle reclaim: close subprocess so next call triggers session/load.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close: %v", err)
	}
	waitCursorACPSessionClosed(t, n, sid)

	// 1. Send message after idle reclaim: respawn must pass --model gpt-5.5-extra-high and re-apply.
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "turn 2"}); err != nil {
		t.Fatalf("session.send after close: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 2)
	entries := readCursorACPTrace(t, traceFile)
	var spawnFlags []string
	for _, e := range entries {
		if e["event"] == "spawn" {
			f, _ := e["model_flag"].(string)
			spawnFlags = append(spawnFlags, f)
		}
	}
	if len(spawnFlags) < 2 || spawnFlags[1] != "gpt-5.5-extra-high" {
		t.Fatalf("second spawn model_flag = %v, want gpt-5.5-extra-high", spawnFlags)
	}

	// 2. Close subprocess, then explicitly resume with a NEW model (gemini-4-neon + low).
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close 2: %v", err)
	}
	waitCursorACPSessionClosed(t, n, sid)

	// Seed the cursor model catalog cache so this offline fake-ACP test never depends on a live `cursor-agent models` call.
	cacheKey := n.home + "\x00" + cursorAgent + "\x00" + cursorAgent + "\x00" + n.catalogFingerprint(cursorAgent)
	launcherModelsCache.Lock()
	launcherModelsCache.got[cacheKey] = proto.LauncherModels{
		Agent:      cursorAgent,
		EffortRule: proto.EffortRuleListed,
		Models: []proto.AgentModel{
			{
				ID: "gemini-4-neon",
				EffortModels: map[string]string{
					"low":    "gemini-4-neon-low",
					"medium": "gemini-4-neon-medium",
					"high":   "gemini-4-neon-high",
					"xhigh":  "gemini-4-neon-xhigh",
				},
				DefaultEffort: "high",
			},
		},
	}
	launcherModelsCache.Unlock()
	t.Cleanup(func() {
		launcherModelsCache.Lock()
		delete(launcherModelsCache.got, cacheKey)
		launcherModelsCache.Unlock()
	})
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"resume":   sid,
		"model":    "gemini-4-neon",
		"effort":   "low",
		"prompt":   "turn 3 resumed with new model",
	}); err != nil {
		t.Fatalf("session.start resume: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 3)

	// .persona-acp-state.json MUST persist the resumed model so a future idle reload keeps it!
	persisted := readCursorACPStateFile(t, cursorHome, uuid)
	if persisted.Model != "gemini-4-neon-low" || persisted.Effort != "low" {
		t.Fatalf("persisted state after resume = (%q, %q), want (gemini-4-neon-low, low)", persisted.Model, persisted.Effort)
	}
	entries = readCursorACPTrace(t, traceFile)
	spawnFlags = nil
	for _, e := range entries {
		if e["event"] == "spawn" {
			f, _ := e["model_flag"].(string)
			spawnFlags = append(spawnFlags, f)
		}
	}
	if len(spawnFlags) < 3 || spawnFlags[2] != "gemini-4-neon-low" {
		t.Fatalf("resume spawn model_flag = %v, want gemini-4-neon-low", spawnFlags)
	}

	// 3. Legacy session with NO .persona-acp-state.json on disk, only n.state recording gemini-4-neon-high.
	legacyUUID := "42345678-1234-4321-8123-1234567890ab"
	legacySID := "cursor-cli-" + legacyUUID
	legacyDir := filepath.Join(cursorHome, "acp-sessions", legacyUUID)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	metaRaw, _ := json.Marshal(cursor.ECursorACPMeta{SchemaVersion: 1, Cwd: workDir, Title: "Legacy Cursor Session"})
	if err := os.WriteFile(filepath.Join(legacyDir, "meta.json"), metaRaw, 0o600); err != nil {
		t.Fatalf("write legacy meta: %v", err)
	}
	storeRaw, _ := json.Marshal(fakeACPState{UUID: legacyUUID, Cwd: workDir, Model: "auto-smart", Mode: "agent"})
	if err := os.WriteFile(filepath.Join(legacyDir, "store.db"), storeRaw, 0o600); err != nil {
		t.Fatalf("write legacy store.db: %v", err)
	}
	// Seed node state (as if previously recorded by node / TUI) with gemini-4-neon-high.
	n.state.put(legacySID, sessionState{
		Launcher:    "cursor",
		Cwd:         workDir,
		Model:       "gemini-4-neon-high",
		ModelEffort: "high",
	})
	// Refresh bridge discovery so it sees the legacy disk session (with s.model == "").
	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	bridge.RefreshForTest(true)

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": legacySID, "text": "hello legacy"}); err != nil {
		t.Fatalf("session.send legacy: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 4)

	row := findSessionRow(t, n, legacySID)
	if row["model"] != "gemini-4-neon-high" || row["effort"] != "high" {
		t.Fatalf("legacy session after send = (model=%v, effort=%v), want (gemini-4-neon-high, high)", row["model"], row["effort"])
	}
	legacyPersisted := readCursorACPStateFile(t, cursorHome, legacyUUID)
	if legacyPersisted.Model != "gemini-4-neon-high" || legacyPersisted.Effort != "high" {
		t.Fatalf("legacy persisted state = (%q, %q), want (gemini-4-neon-high, high)", legacyPersisted.Model, legacyPersisted.Effort)
	}
}

// TestCursorACPTwoSessionsUseSeparateSubprocesses verifies that two concurrent Cursor ACP
// sessions run in two completely independent cursor-agent acp subprocesses with distinct PIDs
// and independent models/efforts.
func TestCursorACPTwoSessionsUseSeparateSubprocesses(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	useFakeCursorACP(t, cursorHome, "parameterized", "random", traceFile)

	n, rh, _, _ := setupCursorACPTestNode(t, home, nil)
	workDir := t.TempDir()

	raw1, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "gemini-4-neon-high",
		"prompt":   "session one",
	})
	if err != nil {
		t.Fatalf("session.start 1: %v", err)
	}
	var res1 struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(raw1, &res1)
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	raw2, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "gpt-5.5",
		"effort":   "xhigh",
		"prompt":   "session two",
	})
	if err != nil {
		t.Fatalf("session.start 2: %v", err)
	}
	var res2 struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(raw2, &res2)
	waitCursorACPTrace(t, traceFile, "session/prompt", 2)

	if res1.Session.SessionID == res2.Session.SessionID {
		t.Fatalf("expected two distinct session IDs, got identical %q", res1.Session.SessionID)
	}

	// Verify two distinct live subprocesses (distinct PIDs) in trace AND in bridge session table.
	var pids []float64
	for _, e := range readCursorACPTrace(t, traceFile) {
		if e["event"] == "spawn" {
			if pid, ok := e["pid"].(float64); ok {
				pids = append(pids, pid)
			}
		}
	}
	if len(pids) != 2 || pids[0] == pids[1] {
		t.Fatalf("expected 2 distinct subprocess PIDs, got %v", pids)
	}

	rh.cursorACP().mu.Lock()
	bridge := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	if bridge == nil {
		t.Fatal("cursorACPBridge not active")
	}
	s1, err := bridge.GetOrDiscoverSessionForTest(res1.Session.SessionID)
	if err != nil {
		t.Fatalf("getOrDiscoverSession 1: %v", err)
	}
	s2, err := bridge.GetOrDiscoverSessionForTest(res2.Session.SessionID)
	if err != nil {
		t.Fatalf("getOrDiscoverSession 2: %v", err)
	}
	s1.MuLockForTest()
	p1, m1, e1 := s1.ProcForTest(), s1.ModelForTest(), s1.EffortForTest()
	s1.MuUnlockForTest()
	s2.MuLockForTest()
	p2, m2, e2 := s2.ProcForTest(), s2.ModelForTest(), s2.EffortForTest()
	s2.MuUnlockForTest()
	if p1 == nil || p2 == nil || p1 == p2 || !p1.Alive() || !p2.Alive() {
		t.Fatalf("expected two distinct alive subprocesses, got p1=%v p2=%v", p1, p2)
	}
	if m1 != "gemini-4-neon-high" || e1 != "high" {
		t.Fatalf("session 1 = (%q, %q), want (gemini-4-neon-high, high)", m1, e1)
	}
	if m2 != "gpt-5.5-extra-high" || e2 != "xhigh" {
		t.Fatalf("session 2 = (%q, %q), want (gpt-5.5-extra-high, xhigh)", m2, e2)
	}

	// Switching session 1's model must not disturb session 2.
	if _, err := nodeCall(t, n, "session.modes", map[string]any{
		"session_id": res1.Session.SessionID,
		"effort":     "low",
	}); err != nil {
		t.Fatalf("session.modes session 1: %v", err)
	}
	row1 := findSessionRow(t, n, res1.Session.SessionID)
	row2 := findSessionRow(t, n, res2.Session.SessionID)
	if row1["model"] != "gemini-4-neon-low" || row1["effort"] != "low" {
		t.Fatalf("session 1 after switch = (%v, %v), want (gemini-4-neon-low, low)", row1["model"], row1["effort"])
	}
	if row2["model"] != "gpt-5.5-extra-high" || row2["effort"] != "xhigh" {
		t.Fatalf("session 2 disturbed by session 1 switch: (%v, %v)", row2["model"], row2["effort"])
	}
}
