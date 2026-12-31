//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeSupportsGuestFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	t.Run("verified built-in companion with guest_isolation allowed", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		_, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-ok", map[string]any{"guest_isolation": true})
		if !n.runtimeSupportsGuest(conn) {
			t.Fatal("verified built-in companion advertising caps.guest_isolation should satisfy runtimeSupportsGuest")
		}
		launchers := n.runtimes.launchers()
		i := slices.IndexFunc(launchers, func(l proto.Launcher) bool { return l.Name == agyAgent })
		if i < 0 || !launchers[i].GuestIsolation {
			t.Fatalf("runtime launchers = %+v, want GuestIsolation=true on %s", launchers, agyAgent)
		}
	})

	t.Run("without caps.guest_isolation refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		_, conn := dialBuiltinAgyForInbox(t, n, "builtin-no-guest", map[string]any{"guest_isolation": false})
		if n.runtimeSupportsGuest(conn) {
			t.Fatal("companion without caps.guest_isolation must be refused")
		}
		launchers := n.runtimes.launchers()
		i := slices.IndexFunc(launchers, func(l proto.Launcher) bool { return l.Name == agyAgent })
		if i < 0 || launchers[i].GuestIsolation {
			t.Fatalf("runtime launchers = %+v, want GuestIsolation=false", launchers)
		}
	})

	t.Run("external runtime spoofing caps.guest_isolation refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		_ = dialRuntime(t, n, map[string]any{
			"runtime":  "external-spoof",
			"name":     "External Spoof",
			"agent":    agyAgent,
			"launcher": "ext-agy",
			"caps": map[string]any{
				"start":                 true,
				"send":                  true,
				"assistant":             true,
				"assistant_environment": true,
				"guest_isolation":       true,
			},
		})
		var conn *runtimeConn
		waitFor(t, "external runtime registered", func() bool {
			conn = n.runtimeOf("ext-agy")
			return conn != nil && conn.ready
		})
		if n.runtimeSupportsGuest(conn) {
			t.Fatal("external non-attested runtime spoofing caps.guest_isolation must be refused")
		}
	})
}

func TestGuestRuntimeStartSendAttestMCPAndDelete(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}
	n, hub := runtimeNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	assistantHub(hub)

	var hubMu sync.Mutex
	var mcpToolsQueries []assistantwire.MCPToolsQuery
	var mcpCalls []map[string]any
	hub.mu.Lock()
	prevAnswer := hub.answer
	hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
		switch method {
		case "mcp.tools":
			var q assistantwire.MCPToolsQuery
			_ = json.Unmarshal(params, &q)
			hubMu.Lock()
			mcpToolsQueries = append(mcpToolsQueries, q)
			hubMu.Unlock()
			return assistantwire.MCPToolsReply{
				Tools: []proto.Tool{
					{Name: "agent_read"},
					{Name: "kb_search"},
					{Name: "todo_create"}, // hub over-returned; node must still strip for guests
				},
			}, nil, true
		case "mcp.call":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			hubMu.Lock()
			mcpCalls = append(mcpCalls, p)
			hubMu.Unlock()
			return proto.TextResult("allowed-ok", false), nil, true
		default:
			if prevAnswer != nil {
				return prevAnswer(method, params)
			}
			return map[string]any{"ok": true}, nil, true
		}
	}
	hub.mu.Unlock()

	fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-guest-flow", map[string]any{"guest_isolation": true})
	workerPID := spawnTestWorkerChild(t)

	const (
		recID     = "11111111-2222-3333-4444-555555555555"
		roomID    = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		runtimeID = "agy-room-1111"
	)
	prepAny, err := n.guestPaths(nil).Prepare(mustHistoryJSON(t, map[string]any{
		"dir":       testLegacyGuestMeetingDir + "/" + recID,
		"claude_md": "# Meeting room instructions",
		"kind":      assistant.GuestMeeting,
	}))
	if err != nil {
		t.Fatalf("assistantGuestPrepare: %v", err)
	}
	prepMap := prepAny.(map[string]any)
	roomCwd := prepMap["cwd"].(string)

	var mu sync.Mutex
	var startParams map[string]any
	var sendParams map[string]any
	var closedIDs []string
	var startCalls int

	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			startCalls++
			startParams = p
			mu.Unlock()
			token, _ := p["guest_token"].(string)
			gp, _ := p["guest_policy"].(map[string]any)
			var tools []string
			for _, x := range gp["tools"].([]any) {
				tools = append(tools, x.(string))
			}
			var attRes map[string]any
			if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
				"session_id":  runtimeID,
				"kind":        gp["kind"],
				"tools":       tools,
				"guest_token": token,
				"worker_pid":  workerPID,
			}, &attRes); err != nil {
				return nil, err
			}
			return map[string]any{
				"session": proto.Session{
					SessionID:      runtimeID,
					Agent:          agyAgent,
					Cwd:            roomCwd,
					Status:         proto.StatusIdle,
					PermissionMode: proto.ModeDefault,
				},
			}, nil
		case "session.send":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			sendParams = p
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		case "session.close":
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			closedIDs = append(closedIDs, p.SessionID)
			mu.Unlock()
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	guestTools := []string{"agent_read", "kb_search"}
	resRaw, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd":            roomCwd,
		"text":           "Meeting started",
		"new_session_id": roomID,
		"is_main":        false,
		"launcher":       agyAgent,
		"config_dir":     "meeting",
		"guest":          map[string]any{"tools": guestTools, "kind": assistant.GuestMeeting},
		"client_msg_id":  "meeting-" + recID,
	})
	if err != nil {
		t.Fatalf("assistant.send on guest-isolated runtime failed: %v", err)
	}
	var resMap map[string]any
	if err := json.Unmarshal(resRaw, &resMap); err != nil {
		t.Fatalf("unmarshal assistant.send result: %v", err)
	}
	if resMap["session_id"] != runtimeID || resMap["guest_runtime"] != true {
		t.Fatalf("assistant.send result = %#v, want session_id=%s guest_runtime=true", resMap, runtimeID)
	}

	mu.Lock()
	sp, mp := startParams, sendParams
	mu.Unlock()
	if sp["permission_mode"] != proto.ModeDefault {
		t.Fatalf("start permission_mode = %v, want default", sp["permission_mode"])
	}
	if _, hasMem := sp["memory_dir"]; hasMem {
		t.Fatalf("guest start must not receive owner memory_dir: %#v", sp)
	}
	if _, hasSup := sp["supervision_instructions"]; hasSup {
		t.Fatalf("guest start must not receive supervision_instructions: %#v", sp)
	}
	gp, _ := sp["guest_policy"].(map[string]any)
	if gp["strip_builtin_tools"] != true || gp["isolate_owner_setup"] != true || gp["kind"] != assistant.GuestMeeting {
		t.Fatalf("guest_policy = %#v", gp)
	}
	if _, hasCtx := mp["context"]; hasCtx {
		t.Fatalf("guest send must not inject owner live context/instructions: %#v", mp["context"])
	}
	if tok, _ := mp["guest_token"].(string); tok == "" {
		t.Fatal("guest session.send must carry a fresh one-time guest_token")
	}

	// Idempotent retry with the same new_session_id returns the existing runtime guest room without starting another.
	retryRaw, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd":            roomCwd,
		"text":           "Meeting started",
		"new_session_id": roomID,
		"is_main":        false,
		"launcher":       agyAgent,
		"guest":          map[string]any{"tools": guestTools, "kind": assistant.GuestMeeting},
	})
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	var retryMap map[string]any
	if err := json.Unmarshal(retryRaw, &retryMap); err != nil {
		t.Fatalf("unmarshal retry result: %v", err)
	}
	if retryMap["session_id"] != runtimeID || retryMap["existed"] != true || retryMap["guest_runtime"] != true {
		t.Fatalf("retry result = %#v, want existed=true session_id=%s", retryMap, runtimeID)
	}
	mu.Lock()
	gotStarts := startCalls
	mu.Unlock()
	if gotStarts != 1 {
		t.Fatalf("expected 1 session.start across idempotent retry, got %d", gotStarts)
	}

	// MCP tools discovery through runtime socket maps runtimeID -> roomID and strips tools outside guestTools.
	var toolsResp struct {
		Tools []proto.Tool `json:"tools"`
	}
	if err := fr.peer.Call(context.Background(), "mcp.tools", map[string]any{
		"session_id": runtimeID,
		"assistant":  true,
	}, &toolsResp); err != nil {
		t.Fatalf("mcp.tools failed: %v", err)
	}
	var gotNames []string
	for _, tl := range toolsResp.Tools {
		gotNames = append(gotNames, tl.Name)
	}
	if !slices.Equal(gotNames, guestTools) {
		t.Fatalf("guest mcp.tools = %v, want %v", gotNames, guestTools)
	}
	hubMu.Lock()
	if len(mcpToolsQueries) != 1 || string(mcpToolsQueries[0].SessionID) != roomID || !mcpToolsQueries[0].Guest {
		t.Fatalf("hub mcp.tools query = %+v, want SessionID=%s Guest=true", mcpToolsQueries, roomID)
	}
	hubMu.Unlock()

	// MCP call for an allowed tool forwards roomID + guest=true; disallowed tool is rejected locally on node.
	var okCall proto.ToolResult
	if err := fr.peer.Call(context.Background(), "mcp.call", map[string]any{
		"session_id": runtimeID,
		"assistant":  true,
		"name":       "agent_read",
		"args":       map[string]any{},
	}, &okCall); err != nil || okCall.IsError {
		t.Fatalf("allowed mcp.call failed: %+v, %v", okCall, err)
	}
	var deniedCall proto.ToolResult
	if err := fr.peer.Call(context.Background(), "mcp.call", map[string]any{
		"session_id": runtimeID,
		"assistant":  true,
		"name":       "todo_create",
		"args":       map[string]any{},
	}, &deniedCall); err != nil || !deniedCall.IsError {
		t.Fatalf("disallowed guest tool todo_create must be denied on node, got: %+v, %v", deniedCall, err)
	}
	hubMu.Lock()
	if len(mcpCalls) != 1 || mcpCalls[0]["name"] != "agent_read" || mcpCalls[0]["session_id"] != roomID || mcpCalls[0]["guest"] != true {
		t.Fatalf("hub mcp.calls = %#v, want only agent_read with roomID=%s", mcpCalls, roomID)
	}
	hubMu.Unlock()

	// assistant.guest_delete closes the runtime session, clears persisted GuestRoomID, removes state, and deletes the room directory.
	persisted := map[string]recordtest.Row{}
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) { persisted[id] = v })
	delAny, err := n.deleteRoom(context.Background(), mustHistoryJSON(t, map[string]any{
		"dir":        testLegacyGuestMeetingDir + "/" + recID,
		"session_id": runtimeID,
	}))
	if err != nil || delAny.(map[string]any)["deleted"] != true {
		t.Fatalf("assistantGuestDelete failed: %#v, %v", delAny, err)
	}
	mu.Lock()
	gotClosed := slices.Clone(closedIDs)
	mu.Unlock()
	if !slices.Contains(gotClosed, runtimeID) {
		t.Fatalf("expected runtime session.close for %s, got %v", runtimeID, gotClosed)
	}
	if _, err := os.Stat(roomCwd); !os.IsNotExist(err) {
		t.Fatalf("room directory %s still exists after delete: %v", roomCwd, err)
	}
	if _, exists := recordtest.Get(n.state, runtimeID); exists {
		t.Fatalf("session state for %s still exists after delete", runtimeID)
	}
	if p, ok := persisted[runtimeID]; !ok || p.GuestRoomID != "" {
		t.Fatalf("expected assistantGuestDelete to persist cleared GuestRoomID, got ok=%v state=%+v", ok, p)
	}
	reloaded := newRecords()
	recordtest.Load(reloaded, persisted)
	if id, ok := reloaded.ByGuestRoom(roomID); ok {
		t.Fatalf("deleted guest room %q resurrected as %q after restart/merge", roomID, id)
	}
}

func TestGuestRuntimeUnattestedOrEscalatedModeRefused(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("missing attestation closes session fail-closed", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-guest-unattested", map[string]any{"guest_isolation": true})
		var closed []string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": proto.Session{SessionID: "agy-unattested-1", Agent: agyAgent, Cwd: n.home, Status: proto.StatusIdle}}, nil
			case "session.close":
				var p struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &p)
				closed = append(closed, p.SessionID)
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		_, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"agent_read"}, assistant.GuestMeeting, nil), assistantMessage{cwd: n.home, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{})
		if err == nil || !strings.Contains(err.Error(), "failed isolation attestation") || refusalCode(err) != "visitor_start_unconfirmed" {
			t.Fatalf("expected isolation attestation failure, got: %v", err)
		}
		if !slices.Contains(closed, "agy-unattested-1") {
			t.Fatalf("unattested guest session must be closed fail-closed, closed=%v", closed)
		}
	})

	t.Run("escalated permission mode closes session fail-closed", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		persisted := map[string]recordtest.Row{}
		recordtest.OnSave(n.state, func(id string, v recordtest.Row) { persisted[id] = v })
		fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-guest-escalated", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)
		var closed []string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				token, _ := p["guest_token"].(string)
				var attRes map[string]any
				_ = fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  "agy-escalated-1",
					"kind":        assistant.GuestMeeting,
					"tools":       []string{"agent_read"},
					"guest_token": token,
					"worker_pid":  workerPID,
				}, &attRes)
				return map[string]any{"session": proto.Session{SessionID: "agy-escalated-1", Agent: agyAgent, Cwd: n.home, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass}}, nil
			case "session.close":
				var p struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &p)
				closed = append(closed, p.SessionID)
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		roomID := "room-escalated-retry-1"
		ctx := assistant.WithNewID(nodekit.WithGuestSpec(context.Background(), []string{"agent_read"}, assistant.GuestMeeting, nil), roomID)
		_, err := n.admitAssistant(ctx, assistantMessage{cwd: n.home, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{})
		if err == nil || !strings.Contains(err.Error(), "escalated permission mode") || refusalCode(err) != "visitor_start_unconfirmed" {
			t.Fatalf("expected permission escalation failure, got: %v", err)
		}
		if !slices.Contains(closed, "agy-escalated-1") {
			t.Fatalf("escalated guest session must be closed fail-closed, closed=%v", closed)
		}
		if _, exists := recordtest.Get(n.state, "agy-escalated-1"); exists {
			t.Fatal("aborted attested guest session state must be removed so room retries start fresh")
		}
		if got, _ := n.state.ByGuestRoom(roomID); got != "" {
			t.Fatalf("byGuestRoom(%q) = %q, want empty after aborted start", roomID, got)
		}
		reloaded := newRecords()
		recordtest.Load(reloaded, persisted)
		if id, ok := reloaded.ByGuestRoom(roomID); ok {
			t.Fatalf("aborted guest start resurrected GuestRoomID %q -> %q after restart/merge", roomID, id)
		}
	})

	t.Run("attested session-id mismatch clears attested state for retry", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, _ := dialBuiltinAgyForInbox(t, n, "builtin-guest-mismatch", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)
		var closed []string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				token, _ := p["guest_token"].(string)
				var attRes map[string]any
				_ = fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  "agy-attested-a",
					"kind":        assistant.GuestMeeting,
					"tools":       []string{"agent_read"},
					"guest_token": token,
					"worker_pid":  workerPID,
				}, &attRes)
				return map[string]any{"session": proto.Session{SessionID: "agy-other-b", Agent: agyAgent, Cwd: n.home, Status: proto.StatusIdle}}, nil
			case "session.close":
				var p struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &p)
				closed = append(closed, p.SessionID)
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		roomID := "room-mismatch-retry-1"
		ctx := assistant.WithNewID(nodekit.WithGuestSpec(context.Background(), []string{"agent_read"}, assistant.GuestMeeting, nil), roomID)
		_, err := n.admitAssistant(ctx, assistantMessage{cwd: n.home, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{})
		if err == nil || !strings.Contains(err.Error(), "failed isolation attestation") || refusalCode(err) != "visitor_start_unconfirmed" {
			t.Fatalf("expected isolation attestation failure, got: %v", err)
		}
		if !slices.Contains(closed, "agy-attested-a") || !slices.Contains(closed, "agy-other-b") {
			t.Fatalf("both mismatched sessions must be closed, closed=%v", closed)
		}
		if _, exists := recordtest.Get(n.state, "agy-attested-a"); exists {
			t.Fatal("attested guest state must be removed on session-id mismatch")
		}
		if got, _ := n.state.ByGuestRoom(roomID); got != "" {
			t.Fatalf("byGuestRoom(%q) = %q, want empty after mismatch", roomID, got)
		}
	})

	t.Run("runtime without caps.guest_isolation gets errGuestAgent", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		dialBuiltinAgyForInbox(t, n, "builtin-guest-disabled", map[string]any{"guest_isolation": false})
		_, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"agent_read"}, assistant.GuestMeeting, nil), assistantMessage{cwd: n.home, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{})
		if !errors.Is(err, assistantguest.ErrAgent) {
			t.Fatalf("expected errGuestAgent, got: %v", err)
		}
	})
}

func TestGuestRuntimeCompactionCarriesGuestPolicyAndAttestation(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX worker PID ancestry test")
	}

	t.Run("guest /compact sends assistant, guest_policy, and one-time attested guest_token", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-compact", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)

		const (
			sid    = "agy-guest-compact-1"
			roomID = "room-guest-compact-1"
		)
		cwd := filepath.Join(n.dir, "guest-meeting", "rec-compact-1")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		// Unsorted tools verify canonical sorting matches companion normalizeGuestPolicy().
		guestTools := []string{"meeting_lines", "meeting_earlier"}
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			RuntimeAssistant: true,
			Guest:            guestTools,
			GuestKind:        assistant.GuestMeeting,
			GuestRoomID:      roomID,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		var mu sync.Mutex
		var seenParams map[string]any
		var seenToken string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				tok, _ := p["guest_token"].(string)
				gp, _ := p["guest_policy"].(map[string]any)
				mu.Lock()
				seenParams = p
				seenToken = tok
				mu.Unlock()
				if tok == "" || gp == nil {
					return nil, &rpc.Error{Code: "guest_policy_error", Message: "Guest worker must be attested before loading or resuming a session"}
				}
				var tools []string
				if rawTools, ok := gp["tools"].([]any); ok {
					for _, x := range rawTools {
						if s, ok := x.(string); ok {
							tools = append(tools, s)
						}
					}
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
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		// Call with isAssistant=false too (as idle compaction could if state lacked assistant markers)
		// to verify guest compaction still enforces assistant=true and guest isolation.
		compaction, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, false, true, false)
		if err != nil {
			t.Fatalf("guest startRuntimeCompactionLocked failed: %v", err)
		}
		compaction.settle("")
		<-compaction.done

		mu.Lock()
		gotParams := seenParams
		gotTok := seenToken
		mu.Unlock()
		if gotParams["assistant"] != true {
			t.Fatalf("guest /compact assistant = %v, want true (params=%#v)", gotParams["assistant"], gotParams)
		}
		if gotParams["origin"] != nil || gotParams["origin_token"] != nil || gotParams["inbox_policy"] != nil {
			t.Fatalf("guest /compact leaked inbox params: %#v", gotParams)
		}
		if envMap, _ := gotParams["env"].(map[string]any); envMap != nil {
			for _, forbidden := range []string{"PERSONA_ASSISTANT_BIN", "PERSONA_SPACE", "PERSONA_CATEGORIES", "LARKSUITE_CLI_PROFILE"} {
				if _, leaked := envMap[forbidden]; leaked {
					t.Fatalf("guest /compact leaked owner env %s: %#v", forbidden, envMap)
				}
			}
		}
		if _, err := os.Stat(filepath.Join(cwd, "bin")); !os.IsNotExist(err) {
			t.Fatalf("guest /compact must not create owner wrapper bin dir in guest cwd: err=%v", err)
		}
		gp, _ := gotParams["guest_policy"].(map[string]any)
		if gp["kind"] != assistant.GuestMeeting || gp["strip_builtin_tools"] != true || gp["isolate_owner_setup"] != true || gp["cwd"] != cwd {
			t.Fatalf("guest /compact guest_policy = %#v", gp)
		}
		if gotTok == "" {
			t.Fatal("guest /compact missing guest_token")
		}
		// One-time token must be removed after the call finishes.
		n.runtimes.mu.Lock()
		remaining := len(n.runtimes.guestStarts)
		n.runtimes.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("guestStarts len after /compact = %d, want 0", remaining)
		}
	})

	t.Run("guest /compact on runtime without caps.guest_isolation returns errGuestAgent before starting", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-compact-no-cap", map[string]any{"guest_isolation": false})

		const sid = "agy-guest-compact-nocap-1"
		cwd := filepath.Join(n.dir, "guest-meeting", "rec-compact-nocap")
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			RuntimeAssistant: true,
			Guest:            []string{"agent_read"},
			GuestKind:        assistant.GuestMeeting,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		_, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, true, false, false)
		if !errors.Is(err, assistantguest.ErrAgent) {
			t.Fatalf("expected errGuestAgent, got: %v", err)
		}
		if got := fr.got("session.send"); len(got) != 0 {
			t.Fatalf("session.send called %d times on unsupported runtime, want 0", len(got))
		}
		if n.runtimes.activeCompaction(sid) != nil {
			t.Fatal("active compaction recorded on unsupported guest runtime")
		}
	})

	t.Run("corrupted room record without guest tools fails closed before compaction", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-compact-corrupt", map[string]any{"guest_isolation": true})

		const (
			sid   = "agy-guest-compact-corrupt-1"
			recID = "22222222-3333-4444-5555-666666666666"
		)
		roomCwd := assistantguest.AssistantDirOf(n.dir, n.home, testLegacyGuestMeetingDir+"/"+recID)
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              roomCwd,
			RuntimeAssistant: true,
			// Simulates a room record that lost Guest and GuestKind.
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: roomCwd, Status: proto.StatusIdle}})

		_, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, true, false, false)
		if !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("expected errRoomRecord, got: %v", err)
		}
		if got := fr.got("session.send"); len(got) != 0 {
			t.Fatalf("session.send called %d times on corrupted room record, want 0", len(got))
		}
	})

	t.Run("empty tools in session.attest_guest is rejected", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-empty-tools", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)

		const sid = "agy-guest-empty-tools-1"
		tok := "tok-empty-tools"
		n.runtimes.beginGuestStart(conn, tok, assistant.GuestMeeting, []string{"meeting_lines", "meeting_earlier"}, agyAgent, filepath.Join(n.dir, "guest-meeting", "r1"), "room-1", sid)
		defer n.runtimes.endGuestStart(tok)

		var attRes map[string]any
		err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
			"session_id":  sid,
			"kind":        assistant.GuestMeeting,
			"tools":       []string{},
			"guest_token": tok,
			"worker_pid":  workerPID,
		}, &attRes)
		if err == nil || !strings.Contains(err.Error(), "guest tools mismatch") {
			t.Fatalf("expected guest tools mismatch for empty tools, got: %v", err)
		}
	})

	t.Run("queued guest session.send retains guest_token until drained or revoked on close", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-queued", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)

		const (
			sid    = "agy-guest-queued-1"
			roomID = "room-guest-queued-1"
		)
		cwd := filepath.Join(n.dir, "guest-meeting", "rec-queued-1")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			AppMode:          proto.ModeDefault,
			RuntimeAssistant: true,
			Guest:            []string{"meeting_lines", "meeting_earlier"},
			GuestKind:        assistant.GuestMeeting,
			GuestRoomID:      roomID,
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusWorking}})

		var mu sync.Mutex
		var queuedTok string
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				queuedTok, _ = p["guest_token"].(string)
				mu.Unlock()
				return map[string]any{"ok": true, "queued": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued follow-up", mode: proto.ModeDefault}, modelExecution{}); err != nil {
			t.Fatalf("queued guest admitAssistant failed: %v", err)
		}
		mu.Lock()
		tok := queuedTok
		mu.Unlock()
		if tok == "" {
			t.Fatal("queued guest session.send missing guest_token")
		}
		// Companion drains the queued message later and re-attests with sorted tools.
		var attRes map[string]any
		if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
			"session_id":  sid,
			"kind":        assistant.GuestMeeting,
			"tools":       []string{"meeting_earlier", "meeting_lines"},
			"guest_token": tok,
			"worker_pid":  workerPID,
		}, &attRes); err != nil {
			t.Fatalf("delayed attestation for queued guest send failed: %v", err)
		}
		// Token must be deleted after consumption (no replay).
		if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
			"session_id":  sid,
			"kind":        assistant.GuestMeeting,
			"tools":       []string{"meeting_earlier", "meeting_lines"},
			"guest_token": tok,
			"worker_pid":  workerPID,
		}, &attRes); err == nil {
			t.Fatal("consumed guest_token must not be replayable")
		}
		// Queue another message and verify assistantInterruptRuntime revokes the pending guest token.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued second", mode: proto.ModeDefault}, modelExecution{}); err != nil {
			t.Fatalf("second queued guest admitAssistant failed: %v", err)
		}
		mu.Lock()
		tok2 := queuedTok
		mu.Unlock()
		if err := n.assistantInterruptRuntime(context.Background(), sid); err != nil {
			t.Fatalf("assistantInterruptRuntime failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
			"session_id":  sid,
			"kind":        assistant.GuestMeeting,
			"tools":       []string{"meeting_earlier", "meeting_lines"},
			"guest_token": tok2,
			"worker_pid":  workerPID,
		}, &attRes); err == nil {
			t.Fatal("guest_token revoked by assistantInterruptRuntime must be rejected")
		}
		// Queue a third message and verify session.close revokes it AND deleted state cannot be resurrected.
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, cwd: cwd, launcher: agyAgent, text: "queued third", mode: proto.ModeDefault}, modelExecution{}); err != nil {
			t.Fatalf("third queued guest admitAssistant failed: %v", err)
		}
		mu.Lock()
		tok3 := queuedTok
		mu.Unlock()
		if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
			t.Fatalf("session.close failed: %v", err)
		}
		if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
			"session_id":  sid,
			"kind":        assistant.GuestMeeting,
			"tools":       []string{"meeting_earlier", "meeting_lines"},
			"guest_token": tok3,
			"worker_pid":  workerPID,
		}, &attRes); err == nil {
			t.Fatal("guest_token revoked by session.close must be rejected")
		}
	})

	t.Run("missing st.Cwd with room row.Cwd fails closed and n.state==nil does not panic", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-guest-missing-cwd", map[string]any{"guest_isolation": true})

		const (
			sid   = "agy-guest-missing-cwd-1"
			recID = "33333333-4444-5555-6666-777777777777"
		)
		roomCwd := assistantguest.AssistantDirOf(n.dir, n.home, testLegacyGuestMeetingDir+"/"+recID)
		// Session state missing Cwd/Guest/GuestKind while companion lists roomCwd.
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: agyAgent, RuntimeAssistant: true})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: roomCwd, Status: proto.StatusIdle}})

		if _, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, true, false, false); !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("compact with room row.Cwd and missing state err = %v, want errRoomRecord", err)
		}
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: sid, launcher: agyAgent, text: "hi", mode: proto.ModeDefault}, modelExecution{}); !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("send with room row.Cwd and missing state err = %v, want errRoomRecord", err)
		}
		if got := fr.got("session.send"); len(got) != 0 {
			t.Fatalf("session.send called %d times on corrupted room, want 0", len(got))
		}

		// n.state == nil must not panic in startRuntimeCompactionLocked.
		nNil := detachedNilStateNode(t, n)
		roomCwdNil := assistantguest.AssistantDirOf(nNil.dir, nNil.home, testLegacyGuestMeetingDir+"/"+recID)
		nNil.runtimes.setSessions(conn, []proto.Session{{SessionID: "agy-nil-state-room", Agent: agyAgent, Cwd: roomCwdNil, Status: proto.StatusIdle}})
		if _, err := nNil.startRuntimeCompactionLocked(context.Background(), conn, "agy-nil-state-room", true, false, false); !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("n.state==nil room compact err = %v, want errRoomRecord", err)
		}
	})

	t.Run("non-room guest with empty GuestKind compacts and sends with full isolation", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		assistantHub(hub)
		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-non-room-guest", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)

		const sid = "agy-non-room-guest-1"
		cwd := assistantguest.AssistantDirOf(n.dir, n.home, ".persona/guest")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		recordtest.Put(n.state, sid, recordtest.Row{
			Launcher:         agyAgent,
			Cwd:              cwd,
			RuntimeAssistant: true,
			Guest:            []string{"read_only"},
			GuestKind:        "",
		})
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: sid, Agent: agyAgent, Cwd: cwd, Status: proto.StatusIdle}})

		var seen map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.send" {
				var p map[string]any
				_ = json.Unmarshal(raw, &p)
				seen = p
				gp, _ := p["guest_policy"].(map[string]any)
				tok, _ := p["guest_token"].(string)
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  sid,
					"kind":        gp["kind"],
					"tools":       []string{"read_only"},
					"guest_token": tok,
					"worker_pid":  workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}

		if _, err := n.startRuntimeCompactionLocked(context.Background(), conn, sid, true, false, false); err != nil {
			t.Fatalf("non-room guest compact failed: %v", err)
		}
		gp, _ := seen["guest_policy"].(map[string]any)
		if seen["guest_token"] == nil || gp == nil || gp["kind"] != assistant.GuestDefault {
			t.Fatalf("non-room guest compact guest_token/guest_policy = %#v, want kind=%q", seen, assistant.GuestDefault)
		}
	})
}

func TestNonRoomGuestRuntimeDefaultsKindToGuest(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no local peer process lookup")
	}

	t.Run("empty guest.kind defaults to guest on start, send, modes, and resume while returning guest_runtime=true", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		if err := os.MkdirAll(n.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		assistantHub(hub)

		var hubMu sync.Mutex
		var mcpCalls []map[string]any
		hub.mu.Lock()
		prevAnswer := hub.answer
		hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
			if method == "mcp.call" {
				var p map[string]any
				_ = json.Unmarshal(params, &p)
				hubMu.Lock()
				mcpCalls = append(mcpCalls, p)
				hubMu.Unlock()
				return proto.TextResult("posted", false), nil, true
			}
			if prevAnswer != nil {
				return prevAnswer(method, params)
			}
			return map[string]any{"ok": true}, nil, true
		}
		hub.mu.Unlock()

		fr, conn := dialBuiltinAgyForInbox(t, n, "builtin-non-room-default-kind", map[string]any{"guest_isolation": true})
		workerPID := spawnTestWorkerChild(t)

		const (
			placeholderID = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
			runtimeID     = "agy-guest-20011"
		)
		prepAny, err := n.guestPaths(nil).Prepare(mustHistoryJSON(t, map[string]any{
			"dir":       ".persona/guest",
			"claude_md": "# Guest instructions",
		}))
		if err != nil {
			t.Fatalf("assistantGuestPrepare: %v", err)
		}
		guestCwd := prepAny.(map[string]any)["cwd"].(string)

		var mu sync.Mutex
		var startPolicy map[string]any
		var sendPolicies []map[string]any
		var modesPolicy map[string]any
		fr.answer = func(method string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			switch method {
			case "session.start":
				gp, _ := p["guest_policy"].(map[string]any)
				kind, _ := gp["kind"].(string)
				if strings.TrimSpace(kind) == "" {
					return nil, &rpc.Error{Code: "guest_policy_error", Message: "Guest policy requires a valid kind"}
				}
				var tools []string
				for _, x := range gp["tools"].([]any) {
					tools = append(tools, x.(string))
				}
				mu.Lock()
				startPolicy = gp
				mu.Unlock()
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  runtimeID,
					"kind":        kind,
					"tools":       tools,
					"guest_token": p["guest_token"],
					"worker_pid":  workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{
					"session": proto.Session{
						SessionID:      runtimeID,
						Agent:          agyAgent,
						Cwd:            guestCwd,
						Status:         proto.StatusIdle,
						PermissionMode: proto.ModeDefault,
					},
				}, nil
			case "session.send":
				gp, _ := p["guest_policy"].(map[string]any)
				kind, _ := gp["kind"].(string)
				if strings.TrimSpace(kind) == "" {
					return nil, &rpc.Error{Code: "guest_policy_error", Message: "Guest policy requires a valid kind"}
				}
				var tools []string
				for _, x := range gp["tools"].([]any) {
					tools = append(tools, x.(string))
				}
				mu.Lock()
				sendPolicies = append(sendPolicies, gp)
				mu.Unlock()
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  runtimeID,
					"kind":        kind,
					"tools":       tools,
					"guest_token": p["guest_token"],
					"worker_pid":  workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			case "session.modes":
				gp, _ := p["guest_policy"].(map[string]any)
				kind, _ := gp["kind"].(string)
				if strings.TrimSpace(kind) == "" {
					return nil, &rpc.Error{Code: "guest_policy_error", Message: "Guest policy requires a valid kind"}
				}
				var tools []string
				for _, x := range gp["tools"].([]any) {
					tools = append(tools, x.(string))
				}
				mu.Lock()
				modesPolicy = gp
				mu.Unlock()
				var attRes map[string]any
				if err := fr.peer.Call(context.Background(), "session.attest_guest", map[string]any{
					"session_id":  runtimeID,
					"kind":        kind,
					"tools":       tools,
					"guest_token": p["guest_token"],
					"worker_pid":  workerPID,
				}, &attRes); err != nil {
					return nil, err
				}
				return map[string]any{"permission_mode": proto.ModeDefault}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}

		// Non-room guest wire payload omits guest.kind (""), matching bot_group, bot_handoff, and extension guests.
		resRaw, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd":            guestCwd,
			"text":           "Teammate question",
			"new_session_id": placeholderID,
			"is_main":        false,
			"launcher":       agyAgent,
			"guest":          map[string]any{"tools": []string{"bot_group_reply", "lark_chats"}},
		})
		if err != nil {
			t.Fatalf("non-room guest assistant.send failed: %v", err)
		}
		var resMap map[string]any
		if err := json.Unmarshal(resRaw, &resMap); err != nil {
			t.Fatalf("unmarshal assistant.send result: %v", err)
		}
		if resMap["session_id"] != runtimeID || resMap["guest_runtime"] != true {
			t.Fatalf("assistant.send result = %#v, want session_id=%s guest_runtime=true", resMap, runtimeID)
		}
		mu.Lock()
		gotStartPolicy := startPolicy
		gotSendCount := len(sendPolicies)
		gotFirstSendPolicy := sendPolicies[0]
		mu.Unlock()
		if gotStartPolicy["kind"] != assistant.GuestDefault {
			t.Fatalf("start guest_policy.kind = %#v, want %q", gotStartPolicy["kind"], assistant.GuestDefault)
		}
		if gotSendCount != 1 || gotFirstSendPolicy["kind"] != assistant.GuestDefault {
			t.Fatalf("first send guest_policy = %#v, want kind=%q", gotFirstSendPolicy, assistant.GuestDefault)
		}
		st, ok := recordtest.Get(n.state, runtimeID)
		if !ok || st.GuestKind != assistant.GuestDefault || st.GuestRoomID != placeholderID {
			t.Fatalf("persisted guest state = (%+v, ok=%v), want GuestKind=%q GuestRoomID=%q", st, ok, assistant.GuestDefault, placeholderID)
		}

		// Follow-up resume send (even if legacy persisted state had empty GuestKind) defaults kind to "guest".
		restartWithOlder := func() { // the record as a node from before guests had a kind stored it
			older := st
			older.GuestKind = ""
			n.state = newRecords()
			recordtest.Load(n.state, map[string]recordtest.Row{runtimeID: older})
			if kind := recordtest.Of(n.state, runtimeID).GuestKind; kind != "" {
				t.Fatalf("the older record has the kind %q", kind)
			}
		}
		restartWithOlder()
		if _, err := n.admitAssistant(context.Background(), assistantMessage{id: runtimeID, cwd: guestCwd, launcher: agyAgent, text: "Follow-up question", mode: proto.ModeDefault}, modelExecution{}); err != nil {
			t.Fatalf("follow-up guest admitAssistant failed: %v", err)
		}
		mu.Lock()
		gotResumeSendPolicy := sendPolicies[len(sendPolicies)-1]
		mu.Unlock()
		if gotResumeSendPolicy["kind"] != assistant.GuestDefault {
			t.Fatalf("resume send guest_policy.kind = %#v, want %q", gotResumeSendPolicy["kind"], assistant.GuestDefault)
		}

		// session.modes on legacy empty GuestKind also defaults kind to "guest".
		restartWithOlder()
		n.runtimes.setSessions(conn, []proto.Session{{SessionID: runtimeID, Agent: agyAgent, Cwd: guestCwd, Status: proto.StatusIdle}})
		if err := n.setModes(context.Background(), runtimeID, "", "low"); err != nil {
			t.Fatalf("setModes on non-room guest with empty GuestKind failed: %v", err)
		}
		mu.Lock()
		gotModesPolicy := modesPolicy
		mu.Unlock()
		if gotModesPolicy["kind"] != assistant.GuestDefault {
			t.Fatalf("setModes guest_policy.kind = %#v, want %q", gotModesPolicy["kind"], assistant.GuestDefault)
		}

		// MCP callback from runtime maps runtimeID -> placeholderID for Hub resolution.
		var callRes proto.ToolResult
		if err := fr.peer.Call(context.Background(), "mcp.call", map[string]any{
			"session_id": runtimeID,
			"assistant":  true,
			"name":       "bot_group_reply",
			"args":       map[string]any{"text": "hi"},
		}, &callRes); err != nil || callRes.IsError {
			t.Fatalf("guest mcp.call failed: %+v, err=%v", callRes, err)
		}
		hubMu.Lock()
		if len(mcpCalls) != 1 || mcpCalls[0]["session_id"] != placeholderID || mcpCalls[0]["guest"] != true {
			t.Fatalf("hub mcp.calls = %#v, want session_id=%s guest=true", mcpCalls, placeholderID)
		}
		hubMu.Unlock()
	})

	t.Run("isRoom validation still requires guestMeeting and unknown wire guest.kind stays rejected", func(t *testing.T) {
		n, _ := runtimeNode(t)
		n.dir = filepath.Join(n.home, ".persona")
		roomCwd := assistantguest.AssistantDirOf(n.dir, n.home, testLegacyGuestMeetingDir+"/44444444-5555-4666-8777-888888888888")
		if err := n.guestPaths(nil).ValidateRuntimePolicy(true, "", []string{"meeting_lines"}, roomCwd); !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("validateGuestRuntimePolicy(isRoom=true, kind=\"\") = %v, want errRoomRecord", err)
		}
		if err := n.guestPaths(nil).ValidateRuntimePolicy(true, assistant.GuestDefault, []string{"meeting_lines"}, roomCwd); !errors.Is(err, assistantguest.ErrRoomRecord) {
			t.Fatalf("validateGuestRuntimePolicy(isRoom=true, kind=%q) = %v, want errRoomRecord", assistant.GuestDefault, err)
		}
		if err := n.guestPaths(nil).ValidateRuntimePolicy(false, "", []string{"bot_group_reply"}, assistantguest.AssistantDirOf(n.dir, n.home, ".persona/guest")); err != nil {
			t.Fatalf("validateGuestRuntimePolicy(isRoom=false, kind=\"\") = %v, want nil", err)
		}
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd":   assistantguest.AssistantDirOf(n.dir, n.home, ".persona/guest"),
			"text":  "hi",
			"guest": map[string]any{"tools": []string{"bot_group_reply"}, "kind": "unknown_kind"},
		}); err == nil || !strings.Contains(err.Error(), `unknown guest kind "unknown_kind"`) {
			t.Fatalf("assistant.send with unknown wire guest.kind = %v, want unknown guest kind error", err)
		}
	})
}

// detachedNilStateNode returns an unattached nil-state Node sharing live's thread-safe runtime wiring.
func detachedNilStateNode(t *testing.T, live *Node) *Node {
	t.Helper()
	n, _ := testNode(t)
	n.state, n.runtimes, n.runtimeHost, n.peer, n.hosts, n.claudeDirs = nil, live.runtimes, live.runtimeHost, live.peer, live.hosts, live.claudeDirs
	n.transcriptMetaCache.ClearMetaAndScans()
	resetSettingsBook(n)
	return n
}
