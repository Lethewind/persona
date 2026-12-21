//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type a2aSessionsEnv struct {
	Sessions    []assistantwire.A2ASessionPeer `json:"sessions"`
	Computers   []a2aComputer                  `json:"computers"`
	CatalogOnly bool                           `json:"catalog_only"`
	Scope       string                         `json:"scope"`
	Effective   string                         `json:"scope_effective"`
	Total       int                            `json:"session_total"`
	Returned    int                            `json:"session_returned"`
	Truncated   bool                           `json:"session_truncated"`
	Hint        string                         `json:"truncation_hint"`
	Limit       int                            `json:"dispatch_limit"`
}

func decodeA2AEnv(t *testing.T, s *Service, from a2aRef, args map[string]any) (a2aSessionsEnv, string) {
	t.Helper()
	res := spaceA2ACall(t, s, from, "a2a_sessions", args)
	raw := resultText(res)
	var env a2aSessionsEnv
	if res.IsError || json.Unmarshal([]byte(raw), &env) != nil {
		t.Fatalf("a2a_sessions %v: err=%v raw=%s", args, res.IsError, raw)
	}
	return env, raw
}

func launchSpaceSubagent(t *testing.T, s *Service, st *memA2AStore, cfg assistantwire.A2AConfig, from a2aRef, args map[string]any) (string, a2aRef) {
	t.Helper()
	res := spaceA2ACall(t, s, from, "a2a_send", args)
	var view a2aTaskView
	if res.IsError || json.Unmarshal([]byte(resultText(res)), &view) != nil {
		t.Fatalf("launch: err=%v raw=%s", res.IsError, resultText(res))
	}
	processMemA2A(t, s, st, cfg, view.ID)
	var task *a2aTask
	waitFor(t, "space launch started", func() bool {
		var err error
		task, err = decodeA2A(st.A2AGet(t.Context(), view.ID))
		return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
	})
	return view.ID, task.Target()
}

// Space conversations participate in A2A with parity and may launch subagents under <space>/work/:
// they discover and message non-sensitive peers/main/other spaces, while DenyMainRead spaces stay hidden and
// another space still cannot inspect or cancel someone else's task.
func TestA2ASpaceParityAndWorkdirRoot(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Peer reply."})
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		row.Cwd, _ = args["cwd"].(string)
		return nil
	}
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, space) || !s.a2aAllowed(ctx, cfg, space) {
		t.Fatal("a space conversation is not an eligible A2A endpoint")
	}

	// Peer discovery includes main, other non-sensitive space, and runtime peer, but never DenyMainRead qa-money.
	// scope=all keeps the legacy cross-space directory for this parity assertion; the default for a Space caller is
	// space-scoped and is covered by TestA2ASessionsDefaultSpaceScope.
	listed, listedRaw := decodeA2AEnv(t, s, space, map[string]any{"presets": true, "scope": "all"})
	if listed.Scope != "all" || listed.Total < 3 || listed.Returned != len(listed.Sessions) {
		t.Fatalf("scope=all envelope = %+v", listed)
	}
	if len(listed.Computers) == 0 || !strings.Contains(listedRaw, peer.Session) ||
		!strings.Contains(listedRaw, main.Session) || !strings.Contains(listedRaw, other.Session) ||
		strings.Contains(listedRaw, "space-money-0001") {
		t.Fatalf("space a2a_sessions = %s", listedRaw)
	}
	// Peer and main discover qa-notes, never DenyMainRead qa-money.
	for _, from := range []a2aRef{peer, main} {
		out := resultText(spaceA2ACall(t, s, from, "a2a_sessions", map[string]any{"scope": "all"}))
		if !strings.Contains(out, space.Session) || strings.Contains(out, "space-money-0001") {
			t.Errorf("%s a2a_sessions = %s", from.Session, out)
		}
	}

	// Space can message peer, main, and other non-sensitive spaces, and read non-assistant peers.
	for _, target := range []a2aRef{peer, main, other} {
		if r := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": target.Machine, "session_id": target.Session,
			"message_id": "space-peer-" + target.Session, "text": "Hello from qa-notes."}); r.IsError {
			t.Errorf("send from space to %s failed: %s", target.Session, resultText(r))
		}
	}
	if r := spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": peer.Machine, "session_id": peer.Session}); r.IsError || !strings.Contains(resultText(r), "Peer reply.") {
		t.Errorf("space a2a_read peer = %s (err=%v)", resultText(r), r.IsError)
	}
	// Assistant conversations remain private to a2a_read (use conversation_read), and DenyMainRead space is opaque.
	if r := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": space.Machine, "session_id": space.Session}); !r.IsError || resultText(r) != errA2AReadAssistant.Error() {
		t.Errorf("peer a2a_read space = %q, want %q", resultText(r), errA2AReadAssistant)
	}
	if r := spaceA2ACall(t, s, peer, "a2a_send", map[string]any{"machine_id": "mac", "session_id": "space-money-0001", "message_id": "peer-money", "text": "Hi"}); !r.IsError {
		t.Errorf("peer messaged DenyMainRead space: %s", resultText(r))
	}
	if r := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": "mac", "session_id": "space-money-0001"}); !r.IsError || resultText(r) != errA2ANoSession.Error() {
		t.Errorf("peer a2a_read DenyMainRead = %q, want %q", resultText(r), errA2ANoSession)
	}

	// Launching a subagent under <space>/work/x succeeds, is visible to the caller, and delivers replies back.
	workCwd := "/home/me/.persona/tracks/qa-notes/work/sub"
	taskID, child := launchSpaceSubagent(t, s, st.memA2AStore, cfg, space, map[string]any{"machine_id": "box", "cwd": workCwd, "launcher": "codex",
		"message_id": "space-launch-work", "text": "Draft a synthetic checklist."})
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Cwd: workCwd, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": child.Machine, "session_id": child.Session}); r.IsError {
		t.Errorf("space could not a2a_read its own work/ subagent: %s", resultText(r))
	}
	if out := s.describeAgentsFor(ctx, space.Machine, space.Session, "all", "", "", ""); !strings.Contains(out, child.Session) {
		t.Errorf("agents_list omitted work/ subagent %s:\n%s", child.Session, out)
	}
	for _, tool := range []string{"a2a_get", "a2a_cancel"} {
		if r := spaceA2ACall(t, s, other, tool, map[string]any{"task_id": taskID}); !r.IsError {
			t.Errorf("other space %s of task: %s", tool, resultText(r))
		}
	}
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+taskID+`","message_id":"child-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("child report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, taskID)
	if sent := h.sentCalls(); len(sent) <= before || !strings.Contains(string(sent[len(sent)-1].Params), "Checklist ready.") {
		t.Fatalf("reply not delivered to space conversation: %d -> %d", before, len(sent))
	}
}

// Workdir root refusal and permission cap: assistant/space root folders and non-work subdirs stay refused.
func TestA2ASpaceWorkdirAndPermissionGuards(t *testing.T) {
	s, h, _, space, _, _, _ := spaceA2AFixture(t)
	h.fakeModel(t)
	for _, cwd := range []string{"/home/me/.persona/assistant", "/home/me/.persona/tracks/qa-notes", "/home/me/.persona/tracks/qa-other/work", "/home/me/.persona/health"} {
		if res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": cwd,
			"message_id": "space-into-track-" + strings.ReplaceAll(cwd, "/", "_"), "text": "Work in a blocked folder."}); !res.IsError || !strings.Contains(resultText(res), errA2ATrackDir.Error()) {
			t.Errorf("launch into %s = %s, want errA2ATrackDir", cwd, resultText(res))
		}
	}
	if !errors.Is(errA2ATrackDir, errA2AUnavailable) {
		t.Error("errA2ATrackDir must wrap errA2AUnavailable")
	}
	money := a2aRef{Machine: "mac", Session: "space-money-0001"}
	if _, err := validateA2ALaunchTarget(s, t.Context(), s.a2aConfig(t.Context()), money, a2aRef{Machine: "box"}, "", &a2aLaunch{}); err == nil {
		t.Fatal("sensitive Space caller launched with an omitted cwd")
	}
	for _, mode := range []string{"acceptEdits", "auto", "bypassPermissions"} {
		if res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "permission_mode": mode,
			"message_id": "space-escalate-" + mode, "text": "Escalate."}); !res.IsError {
			t.Errorf("unattested escalation %s succeeded: %s", mode, resultText(res))
		}
	}
	if len(h.starts) != 0 {
		t.Fatalf("refused requests started Agents: %+v", h.starts)
	}
}

func TestA2AOmittedCwdReusesOneSpaceWorkDir(t *testing.T) {
	s, h, _, _, _, _, _ := spaceA2AFixture(t)
	dev := Device{ID: "box", Home: "/home/me", DataDir: "/home/me/.persona"}
	devs := overDevs(newFleetDevs())
	devs.add("box", "box")
	devs.nodeAnnounced = func(_, capability string) bool {
		return capability == nodeproto.TrackSpaces || capability == nodeproto.TrackSpaceMD
	}
	s.devs = devs
	h.answerNode(DeviceAssistantPrepare, func(string, json.RawMessage) (any, error) { return map[string]any{}, nil })
	var ids []nodeproto.ScratchID
	dirs := map[nodeproto.ScratchID]bool{}
	h.answerNode(nodeproto.MethodWorkspaceSpacePrepare, func(_ string, raw json.RawMessage) (any, error) {
		var req nodeproto.SpaceWorkspaceRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		ids = append(ids, req.TodoID)
		created := !dirs[req.TodoID]
		dirs[req.TodoID] = true
		return nodeproto.SpaceWorkspaceResult{Created: created, Reused: !created}, nil
	})
	track, _ := s.spaceTrack(t.Context(), "qa-notes")
	cwd := spacework.SpaceDir(dev.DataDir, dev.Home, track.DirName) + "/work"
	for range 2 {
		if err := s.ensureSpaceWorkdir(t.Context(), dev, "qa-notes", cwd); err != nil {
			t.Fatal(err)
		}
	}
	if len(ids) != 2 || ids[0] != ids[1] || len(dirs) != 1 {
		t.Fatalf("two launches used IDs %v and created %d directories, want one reused ID", ids, len(dirs))
	}
}

// A space whose information is sensitive by default (finance) still asks the owner before anything leaves it.
func TestA2ASensitiveSpaceLaunchWaitsForTheOwner(t *testing.T) {
	s, h, _, _, _, main, _ := spaceA2AFixture(t)
	h.fakeModel(t)
	money := a2aRef{"mac", "space-money-0001"}
	if !s.trackPolicy(t.Context(), "qa-money").ConfirmOutbound {
		t.Fatal("the finance space's hand-offs are not confirmed")
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"launch", map[string]any{"machine_id": "box", "cwd": "/code/app", "message_id": "money-launch-1", "text": "Summarize a synthetic monthly budget."}},
		{"send_main", map[string]any{"machine_id": main.Machine, "session_id": main.Session, "message_id": "money-main-1", "text": "Share synthetic budget with main."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Its deadline runs out once the owner is asked (or it refused), not after half a second: nobody answers.
			ctx := expiringContext{context.WithoutCancel(t.Context()), make(chan struct{})}
			expire := sync.OnceFunc(func() { close(ctx.done) })
			defer expire() // should the wait fail
			raw, _ := json.Marshal(tc.args)
			done := make(chan proto.ToolResult, 1)
			go func() { done <- s.mcpCall(ctx, money.Machine, money.Session, "a2a_send", raw, false) }()
			waitFor(t, "the owner asked, or the send refused", func() bool {
				return len(done) > 0 || slices.ContainsFunc(s.pendingQuestions(), func(ix proto.Interaction) bool { return ix.OwnerProposal })
			})
			expire()
			res := <-done
			if got := resultText(res); !res.IsError || strings.Contains(got, errA2AUnavailable.Error()) ||
				!strings.Contains(got, "nothing was sent") && !strings.Contains(got, context.DeadlineExceeded.Error()) {
				t.Fatalf("unconfirmed %s = %s", tc.name, got)
			}
		})
	}
	if len(h.starts) != 0 {
		t.Fatalf("unconfirmed launch started an Agent: %+v", h.starts)
	}
}

// expiringContext carries a context's values and runs out (context.DeadlineExceeded) when done closes, so a test ends a
// call's deadline once the call is known to wait. Made WithoutCancel, contexts derived from it follow this Done.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c expiringContext) Done() <-chan struct{} { return c.done }

func (c expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

const (
	rawMainCwd  = "/home/u/.persona/assistant"
	rawNotesCwd = "/home/u/.persona/tracks/qa-notes"
	rawOtherCwd = "/home/u/.persona/tracks/qa-other"
)

func nodeRows(h *a2aTestHub, space, other, main a2aRef) {
	h.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Cwd: rawNotesCwd, Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Cwd: rawOtherCwd, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Cwd: rawMainCwd, Status: proto.StatusIdle, Agent: "claude"},
	}
}

func a2aToolsListed(t *testing.T, s *Service, ref a2aRef, callerCwd string) []string {
	t.Helper()
	ctx := withNodeCallerCwd(t.Context(), ref.Machine, ref.Session, callerCwd)
	out := s.sessionMCPToolsSince(ctx, ref.Machine, ref.Session, true, false, "")
	out["tools"] = s.withToolLoading(ctx, ref.Session, out["tools"].([]proto.Tool), true)
	var names []string
	for _, tool := range out["tools"].([]proto.Tool) {
		if assistantwire.IsA2ATool(tool.Name) {
			names = append(names, tool.Name)
			if !tool.WorkGuideTool {
				t.Errorf("%s is not a work tool of %s", tool.Name, ref.Session)
			}
		}
	}
	return names
}

// Node-listed space conversations (Assistant=false, directory only) and first-turn unlisted sessions get all A2A
// tools, can launch subagents and receive replies, while archived and subagent rows stay excluded from peers.
func TestA2ASpaceNodeListedAndFirstTurn(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		return nil
	}
	nodeRows(h, space, other, main)
	cfg := s.a2aConfig(ctx)
	if got := a2aToolsListed(t, s, space, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("A2A tools = %v", got)
	}
	fresh := a2aRef{"mac", "space-new-0001"}
	if got := a2aToolsListed(t, s, fresh, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("first-turn A2A tools = %v", got)
	}
	// Main conversation listed with Assistant=false by its node is still private to a2a_read.
	if res := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": main.Machine, "session_id": main.Session}); !res.IsError {
		t.Errorf("peer read main conversation: %s", resultText(res))
	}
	open := proto.Session{SessionID: space.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Send: true, StopCause: proto.StopIdle}}
	archived := open
	archived.Archived = true
	if !a2aResumeAllowed(open, false) || a2aResumeAllowed(archived, false) {
		t.Fatal("a2aResumeAllowed should allow open space session and refuse archived")
	}
	taskID, child := launchSpaceSubagent(t, s, st.memA2AStore, cfg, space, map[string]any{"machine_id": "box", "cwd": "/code/app", "launcher": "codex",
		"message_id": "raw-launch-1", "text": "Compare two synthetic itineraries."})
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+taskID+`","message_id":"raw-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, taskID)
	if len(h.sentCalls()) <= before {
		t.Fatal("reply not delivered to node-listed space conversation")
	}
}

// A Space caller's a2a_sessions defaults to its bounded Space; scope=all restores the global directory.
func TestA2ASessionsDefaultSpaceScope(t *testing.T) {
	s, h, _, space, other, main, peer := spaceA2AFixture(t)
	h.sessions["mac"] = append(h.sessions["mac"], proto.Session{SessionID: "qa-notes-peer", Assistant: true, Space: "qa-notes", Status: proto.StatusIdle, Agent: "claude"})
	env, raw := decodeA2AEnv(t, s, space, map[string]any{"presets": true})
	if env.Scope != "space" || env.Effective != "space" || env.Limit != 3 ||
		env.Total != 1 || env.Returned != 1 || env.Truncated || len(env.Sessions) != 1 || env.Sessions[0].SessionID != "qa-notes-peer" {
		t.Fatalf("space-scoped envelope = %+v", env)
	}
	for _, id := range []string{other.Session, main.Session, peer.Session, "space-money-0001"} {
		if strings.Contains(raw, id) {
			t.Errorf("default Space scope leaked cross-scope session %s", id)
		}
	}
	if bad := spaceA2ACall(t, s, space, "a2a_sessions", map[string]any{"scope": "galaxy"}); !bad.IsError {
		t.Fatalf("unknown scope must be refused: %s", resultText(bad))
	}
	catEnv, _ := decodeA2AEnv(t, s, space, map[string]any{"catalog_only": true})
	if !catEnv.CatalogOnly || len(catEnv.Sessions) != 0 || len(catEnv.Computers) == 0 || catEnv.Scope != "space" {
		t.Fatalf("catalog_only envelope=%+v", catEnv)
	}
}

func TestA2ASessionsRoundRobinAndByteCap(t *testing.T) {
	s, h, _, _, _, main, _ := spaceA2AFixture(t)
	machines, counts := []string{"alpha", "beta", "gamma", "delta", "epsilon", "theta", "zeta"}, []int{60, 50, 35, 30, 20, 15, 4}
	h.devices = []Device{{ID: "mac", Name: "mac", Online: true, Reachable: true}}
	for i, mid := range machines {
		h.devices = append(h.devices, Device{ID: mid, Name: mid, Online: true, Reachable: true})
		agent := "claude"
		if mid == "zeta" {
			agent = "antigravity-desktop"
		}
		for j := range counts[i] {
			h.sessions[mid] = append(h.sessions[mid], proto.Session{SessionID: fmt.Sprintf("%s-s-%02d", mid, j), Title: "Session " + mid, Status: proto.StatusIdle, Agent: agent, SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
		}
	}
	env, _ := decodeA2AEnv(t, s, main, map[string]any{})
	if !env.Truncated || env.Total < 214 || !strings.Contains(env.Hint, "machine_id") || !strings.Contains(env.Hint, "session_limit") {
		t.Fatalf("non-presets truncated envelope = %+v", env)
	}
	seen := map[string]bool{}
	for _, p := range env.Sessions {
		seen[p.MachineID] = true
	}
	for _, mid := range machines {
		if !seen[mid] {
			t.Errorf("online machine %q missing without machine_id", mid)
		}
	}
	var only []assistantwire.A2ASessionPeer
	if res := spaceA2ACall(t, s, main, "a2a_sessions", map[string]any{"machine_id": "zeta"}); res.IsError || json.Unmarshal([]byte(resultText(res)), &only) != nil || len(only) != 4 || only[0].Agent != "antigravity-desktop" {
		t.Fatalf("machine_id=zeta = %s", resultText(res))
	}
	h.sessions, h.devices = map[string][]proto.Session{"mac": h.sessions["mac"]}, []Device{{ID: "mac", Name: "mac", Online: true, Reachable: true}, {ID: "alpha", Name: "alpha", Online: true, Reachable: true}}
	for j := range 25 {
		h.sessions["alpha"] = append(h.sessions["alpha"], proto.Session{SessionID: fmt.Sprintf("long-%02d", j), Title: strings.Repeat("x", 600), Status: proto.StatusIdle, Agent: "claude", SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	}
	if bEnv, _ := decodeA2AEnv(t, s, main, map[string]any{"machine_id": "alpha", "presets": true}); !bEnv.Truncated || bEnv.Total != 25 || bEnv.Returned >= 25 || bEnv.Hint == "" {
		t.Fatalf("byte-capped presets envelope = %+v", bEnv)
	}
}
