package turnresume

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ledgerOnly embeds the Ledger interface (nil) and overrides only the token
// edge DispatchValid calls, so it satisfies the interface without a full DB.
type ledgerOnly struct {
	Ledger
	check func(context.Context, string, string, string, string) (bool, error)
}

func (l *ledgerOnly) TurnResumeDispatchCurrent(ctx context.Context, _ db.TurnResumeFence, _ string) (bool, error) {
	return l.check(ctx, "", "", "", "")
}

func TestDispatchValidGuardsSegmentEpochAndToken(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{SegmentID: "seg-2", Epoch: 7}, token: "tok"}
	if DispatchValid(context.Background(), nil, d, "seg-2", 7) {
		t.Fatal("nil store must be invalid")
	}
	l := &ledgerOnly{check: func(context.Context, string, string, string, string) (bool, error) { return true, nil }}
	if !DispatchValid(context.Background(), l, d, "seg-2", 7) {
		t.Fatal("matching segment/epoch with valid token must pass")
	}
	if DispatchValid(context.Background(), l, d, "seg-9", 7) {
		t.Fatal("wrong segment must fail")
	}
	if DispatchValid(context.Background(), l, d, "seg-2", 8) {
		t.Fatal("wrong epoch must fail")
	}
	if DispatchValid(context.Background(), l, nil, "seg-2", 7) {
		t.Fatal("nil dispatch must fail")
	}
}

func TestConfigFingerprintEmptyConversation(t *testing.T) {
	// A conversation with no active segment has no route to fingerprint; the
	// helper must return nil deterministically rather than panic.
	c := &db.LogicalConversation{}
	if fp := turnConfigFingerprint(c); fp != nil {
		t.Fatalf("expected nil fingerprint without an active segment, got %d bytes", len(fp))
	}
}

func TestDispatchAccessors(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{ClientMsgID: "m1"}, token: "t"}
	if d.Fence().ClientMsgID != "m1" || d.Token() != "t" {
		t.Fatal("accessors did not return fence/token")
	}
	ctx := WithDispatch(context.Background(), d)
	if DispatchFrom(ctx) != d {
		t.Fatal("dispatch not carried by context")
	}
	if DispatchFrom(context.Background()) != nil {
		t.Fatal("missing dispatch must be nil")
	}
}

func TestResumeStallManualWaitsForLiveProcess(t *testing.T) {
	// A live or unclassifiable continuation must never be declared dead by the
	// 30s clock: the real incident marked a 16-minute model request manual at 30s.
	for _, state := range []string{
		proto.ExecutionRunning, proto.ExecutionStarting, proto.ExecutionUnknown, "",
	} {
		if resumeStallManual(state, 10*time.Minute) {
			t.Fatalf("state %q with a live/unknown process must not stall-manual", state)
		}
	}
	// A gone process still gets the grace window, then is handed to manual recovery.
	if resumeStallManual(proto.ExecutionStopped, 10*time.Second) {
		t.Fatal("stopped process inside the grace window must wait")
	}
	if !resumeStallManual(proto.ExecutionStopped, turnResumeStallAfterGone+time.Second) {
		t.Fatal("stopped process past the grace window must be manual")
	}
	if !resumeStallManual(proto.ExecutionOffline, turnResumeStallAfterGone+time.Second) {
		t.Fatal("offline process past the grace window must be manual")
	}
}

type fakeTurnStore struct {
	platform.Store
	conv         *db.LogicalConversation
	ownerGen     int64
	stopGen      int64
	latest       string
	rows         map[string]*db.TurnExecution
	systemCalls  int
	ownerCalls   int
	claimCalls   int
	finishStates map[string]string
}

func newFakeTurnStore(conv *db.LogicalConversation) *fakeTurnStore {
	return &fakeTurnStore{
		conv:         conv,
		rows:         map[string]*db.TurnExecution{},
		finishStates: map[string]string{},
	}
}

func (s *fakeTurnStore) LogicalConversation(_ context.Context, _, _ string) (*db.LogicalConversation, error) {
	return s.conv, nil
}
func (s *fakeTurnStore) LogicalConversations(_ context.Context) ([]db.LogicalConversation, error) {
	if s.conv == nil {
		return nil, nil
	}
	return []db.LogicalConversation{*s.conv}, nil
}
func (s *fakeTurnStore) TurnExecutionExists(_ context.Context, _, _, id string) (bool, error) {
	_, ok := s.rows[id]
	return ok, nil
}
func (s *fakeTurnStore) RecordOwnerTurnInput(_ context.Context, machine, session, id string, epoch int64, hash, fp []byte) error {
	s.ownerCalls++
	s.ownerGen++
	s.latest = id
	seg, _ := s.conv.Active()
	s.rows[id] = &db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: id, Epoch: epoch,
		SegmentID: seg.ID, SegmentMachine: seg.MachineID, SegmentSession: seg.SessionID,
		OwnerGeneration: s.ownerGen, StopGeneration: s.stopGen, OwnerTextHash: hash,
		ConfigFingerprint: fp, State: db.TurnPending,
	}
	return nil
}
func (s *fakeTurnStore) RecordSystemTurnInput(_ context.Context, machine, session, id string, epoch int64, hash, fp []byte) error {
	s.systemCalls++
	for k, r := range s.rows {
		if !transcript.IsSystemTurnID(k) && (r.State == db.TurnPending || r.State == db.TurnRunning || r.State == db.TurnRecoverable || r.State == db.TurnResuming) {
			return nil
		}
	}
	s.ownerGen++
	s.latest = id
	seg, _ := s.conv.Active()
	s.rows[id] = &db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: id, Epoch: epoch,
		SegmentID: seg.ID, SegmentMachine: seg.MachineID, SegmentSession: seg.SessionID,
		OwnerGeneration: s.ownerGen, StopGeneration: s.stopGen, OwnerTextHash: hash,
		ConfigFingerprint: fp, State: db.TurnPending,
	}
	return nil
}
func (s *fakeTurnStore) RecordTurnStop(_ context.Context, _, _ string) error {
	s.stopGen++
	return nil
}
func (s *fakeTurnStore) RecoverableTurns(_ context.Context, _, _ string, _ int) ([]db.TurnExecution, error) {
	var out []db.TurnExecution
	for _, r := range s.rows {
		out = append(out, *r)
	}
	return out, nil
}
func (s *fakeTurnStore) ConversationTurnControls(_ context.Context, _, _ string) (int64, int64, string, error) {
	return s.ownerGen, s.stopGen, s.latest, nil
}
func (s *fakeTurnStore) MarkTurnCheckpoint(_ context.Context, t db.TurnExecution, seq int64, ref, state, reason string) (bool, error) {
	r := s.rows[t.ClientMsgID]
	if r == nil {
		return false, nil
	}
	r.CheckpointSeq, r.CheckpointRef, r.State, r.Reason = seq, ref, state, reason
	return true, nil
}
func (s *fakeTurnStore) ClaimTurnResume(_ context.Context, f db.TurnResumeFence, token string, _ time.Duration) (*db.TurnResumeClaim, error) {
	s.claimCalls++
	r := s.rows[f.ClientMsgID]
	if r == nil || r.AutoResumeCount >= 1 {
		return &db.TurnResumeClaim{Reason: db.TurnClaimBudget, Permanent: true}, nil
	}
	r.State, r.AutoResumeCount, r.ClaimToken = db.TurnResuming, r.AutoResumeCount+1, token
	return &db.TurnResumeClaim{Turn: r}, nil
}
func (s *fakeTurnStore) TurnResumeDispatchCurrent(_ context.Context, f db.TurnResumeFence, token string) (bool, error) {
	r := s.rows[f.ClientMsgID]
	return r != nil && r.ClaimToken == token && s.latest == f.ClientMsgID && s.ownerGen == f.OwnerGeneration && s.stopGen == f.StopGeneration, nil
}
func (s *fakeTurnStore) TurnResumeCheckByToken(_ context.Context, _, _, id, token string) (bool, error) {
	r := s.rows[id]
	return r != nil && r.ClaimToken == token, nil
}
func (s *fakeTurnStore) FinishTurnExecution(_ context.Context, _, _, id, _, state, reason string) (bool, error) {
	r := s.rows[id]
	if r == nil {
		return false, nil
	}
	r.State, r.Reason = state, reason
	s.finishStates[id] = state
	return true, nil
}
func (s *fakeTurnStore) Setting(_ context.Context, _ string, _ any) (bool, error) { return false, nil }

type fakeTurnHost struct {
	platform.Base
	store       *fakeTurnStore
	execution   proto.AssistantExecution
	items       []proto.Item
	fullItems   map[string]proto.Item
	historyRow  proto.Session
	historyOK   bool
	adopted     bool
	sentMethods []string
	sentParams  []map[string]any
	appCalls    int
}

func (h *fakeTurnHost) Store() platform.Store               { return h.store }
func (h *fakeTurnHost) Lang(context.Context) i18n.Lang      { return i18n.Lang("en") }
func (h *fakeTurnHost) Logf(string, ...any)                 {}
func (h *fakeTurnHost) SameMachine(a, b string) bool        { return a == b }
func (h *fakeTurnHost) IsAssistantRow(r proto.Session) bool { return r.Assistant }
func (h *fakeTurnHost) LogicalChanged()                     {}
func (h *fakeTurnHost) MainRoute(context.Context) (string, string) {
	return "", ""
}
func (h *fakeTurnHost) DefaultLauncher(context.Context) string               { return "agy" }
func (h *fakeTurnHost) LauncherAgent(context.Context, string, string) string { return "agy" }
func (h *fakeTurnHost) HistorySession(_ context.Context, _, _ string) (proto.Session, bool) {
	return h.historyRow, h.historyOK
}
func (h *fakeTurnHost) PhysicalLogicalConversation(_ context.Context, _, _ string) (*db.LogicalConversation, error) {
	return h.store.conv, nil
}
func (h *fakeTurnHost) AdoptOrdinary(_ context.Context, machine, id string, row proto.Session) (*db.LogicalConversation, error) {
	h.adopted = true
	engine := proto.AssistantExecutionIdentity(proto.SessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	h.store.conv = &db.LogicalConversation{
		MachineID: machine, SessionID: id, Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: machine, SessionID: id, State: "active", Engine: engine, Launcher: row.Launcher,
		}},
	}
	return h.store.conv, nil
}
func (h *fakeTurnHost) ReadOnlyPhysical(_ context.Context, _, method string, params any) (json.RawMessage, error) {
	switch method {
	case "assistant.execution":
		return json.Marshal(h.execution)
	case assistantwire.DeviceSessionItems:
		return json.Marshal(turnResumePage{Items: h.items})
	case "session.item":
		p, _ := params.(map[string]any)
		id, _ := p["id"].(string)
		if full, ok := h.fullItems[id]; ok {
			return json.Marshal(full)
		}
		return json.Marshal(proto.Item{})
	default:
		return nil, nil
	}
}
func (h *fakeTurnHost) Call(_ context.Context, _, method string, params, _ any) error {
	h.sentMethods = append(h.sentMethods, method)
	if m, ok := params.(map[string]any); ok {
		h.sentParams = append(h.sentParams, m)
	}
	return nil
}
func (h *fakeTurnHost) AppCall(_ context.Context, _, _ string, _, _ any) error {
	h.appCalls++
	return nil
}

// legacyTurnResumeSessionEngineAgent is the rule engine.go carried before it
// moved to proto; it is the differential oracle for the owner adoption gate.
func legacyTurnResumeSessionEngineAgent(row proto.Session) string {
	if row.Agent == "" && row.SourceKind != proto.SourceRuntime {
		return "claude"
	}
	return row.Agent
}

// TestSessionEngineAgentOwnerGateDifferential pins the exact expression
// owner.go uses before adopting a history row, plus the segment the fake
// AdoptOrdinary writes next to it: the shared proto rule must keep admitting
// old rows and explicit engines while refusing a Runtime-empty row.
func TestSessionEngineAgentOwnerGateDifferential(t *testing.T) {
	external := proto.ExternalLauncherName("adapter", "target")
	cases := []struct {
		name       string
		row        proto.Session
		wantEngine string
		wantID     string
		adoptable  bool
	}{
		{
			name:       "old non-runtime empty agent defaults to claude",
			row:        proto.Session{Assistant: true},
			wantEngine: "claude",
			wantID:     "claude",
			adoptable:  true,
		},
		{
			name:       "runtime empty agent is refused even with an instance",
			row:        proto.Session{Assistant: true, SourceKind: proto.SourceRuntime, SourceInstanceID: "engine-one"},
			wantEngine: "",
			wantID:     "",
			adoptable:  false,
		},
		{
			name:       "runtime agent keeps its runtime identity",
			row:        proto.Session{Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "antigravity", Launcher: "agy"},
			wantEngine: "agy",
			wantID:     "agy|runtime:antigravity",
			adoptable:  true,
		},
		{
			name:       "explicit codex agent and launcher",
			row:        proto.Session{Assistant: true, Agent: "codex", Launcher: "codex"},
			wantEngine: "codex",
			wantID:     "codex",
			adoptable:  true,
		},
		{
			name:       "explicit external launcher folds into the identity suffix",
			row:        proto.Session{Assistant: true, Agent: "claude", Launcher: external},
			wantEngine: "claude",
			wantID:     "claude|external:" + external,
			adoptable:  true,
		},
		{
			name:       "native launcher is preserved but not folded into identity",
			row:        proto.Session{Assistant: true, Agent: "claude", Launcher: "gw"},
			wantEngine: "claude",
			wantID:     "claude",
			adoptable:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := proto.SessionEngineAgent(tc.row)
			if engine != tc.wantEngine {
				t.Fatalf("SessionEngineAgent = %q, want %q", engine, tc.wantEngine)
			}
			if engine != legacyTurnResumeSessionEngineAgent(tc.row) {
				t.Fatalf("proto rule %q diverges from legacy turnresume rule %q for %+v",
					engine, legacyTurnResumeSessionEngineAgent(tc.row), tc.row)
			}
			// Mirrors owner.go's adoption gate and the fake AdoptOrdinary segment.
			id := proto.AssistantExecutionIdentity(engine, tc.row.SourceKind, tc.row.SourceInstanceID, tc.row.Launcher)
			if id != tc.wantID {
				t.Fatalf("execution identity = %q, want %q", id, tc.wantID)
			}
			if (id != "") != tc.adoptable {
				t.Fatalf("adoptable = %v, want %v (identity %q)", id != "", tc.adoptable, id)
			}
			host := &fakeTurnHost{store: newFakeTurnStore(nil)}
			if _, err := host.AdoptOrdinary(context.Background(), "m1", "s1", tc.row); err != nil {
				t.Fatalf("AdoptOrdinary: %v", err)
			}
			segments := host.store.conv.Segments
			if len(segments) != 1 {
				t.Fatalf("segments = %d, want 1", len(segments))
			}
			if segments[0].Engine != id {
				t.Fatalf("segment engine = %q, want identity %q", segments[0].Engine, id)
			}
			if segments[0].Launcher != tc.row.Launcher {
				t.Fatalf("segment launcher = %q, want row launcher %q", segments[0].Launcher, tc.row.Launcher)
			}
		})
	}
}

func TestRecoverOneSupportsAgyAndCodexEngines(t *testing.T) {
	engines := []struct {
		name      string
		row       proto.Session
		execution proto.AssistantExecution
	}{
		{
			name: "agy runtime",
			row: proto.Session{
				Assistant: true, Agent: "agy", SourceKind: proto.SourceRuntime,
				SourceInstanceID: "antigravity", Launcher: "agy",
			},
			execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy"},
		},
		{
			name: "codex native",
			row: proto.Session{
				Assistant: true, Agent: "codex", Launcher: "codex",
			},
			execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native", Harness: "codex"},
		},
	}
	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeTurnStore(nil)
			host := &fakeTurnHost{
				store:      store,
				execution:  tc.execution,
				historyRow: tc.row,
				historyOK:  true,
				items: []proto.Item{
					{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: "larkx:om_1"},
					{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
					{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
				},
			}
			comp := New(host)
			comp.RecordOwner(context.Background(), "m1", "s1", "larkx:om_1", "check logs", map[string]any{"launcher": tc.row.Launcher})
			if !host.adopted || store.ownerCalls != 1 {
				t.Fatalf("expected adoption and record for %s: adopted=%v ownerCalls=%d", tc.name, host.adopted, store.ownerCalls)
			}
			comp.RecoverOne(context.Background(), *store.rows["larkx:om_1"])
			if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce {
				t.Fatalf("expected one DeviceSessionSendOnce continuation, got %v", host.sentMethods)
			}
			gotID, _ := host.sentParams[0]["client_msg_id"].(string)
			if !transcript.IsAutoResumeContinuationID(gotID) {
				t.Fatalf("continuation client_msg_id = %q, want turn-resume: prefix", gotID)
			}
		})
	}
}

func TestRecoverOneAbsorbedOwnerInput(t *testing.T) {
	const text = "check the build log"
	for _, tc := range []struct {
		engine   string
		ownerID  string
		echoedID string
	}{
		{engine: "claude", ownerID: "owner-1", echoedID: "owner-1"},
		{engine: "agy", ownerID: "larkx:om_1"},
	} {
		t.Run(tc.engine, func(t *testing.T) {
			conv := &db.LogicalConversation{
				MachineID: "m1", SessionID: "logical", Epoch: 2,
				Segments: []logwire.Segment{{
					ID: "seg-2", MachineID: "m1", SessionID: "physical", State: "active", Engine: tc.engine, Launcher: tc.engine,
				}},
			}
			store := newFakeTurnStore(conv)
			host := &fakeTurnHost{
				store:     store,
				execution: proto.AssistantExecution{State: proto.ExecutionStopped},
				items: []proto.Item{
					{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: tc.echoedID, Queued: true},
					{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
				},
			}
			ctx := context.Background()
			comp := New(host)
			comp.RecordOwner(ctx, conv.MachineID, conv.SessionID, tc.ownerID, text, nil)
			row := store.rows[tc.ownerID]
			if row == nil {
				t.Fatal("owner input was not recorded")
			}
			comp.RecoverOne(ctx, *row)
			comp.RecoverOne(ctx, *row)
			if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce || store.claimCalls != 1 {
				t.Fatalf("want one claimed continuation, got sends=%v claims=%d state=%q reason=%q", host.sentMethods, store.claimCalls, row.State, row.Reason)
			}
			if row.CheckpointSeq != 11 || row.AutoResumeCount != 1 || host.sentParams[0]["session_id"] != conv.SessionID {
				t.Fatalf("unexpected checkpoint, budget, or target: seq=%d count=%d target=%v", row.CheckpointSeq, row.AutoResumeCount, host.sentParams[0]["session_id"])
			}
		})
	}
}

func TestRecoverOneWaitsWhenAgyRuntimeOffline(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "agy-1", Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: "m1", SessionID: "agy-1", State: "active", Engine: "agy|runtime:antigravity", Launcher: "agy",
		}},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{State: proto.ExecutionOffline, Source: "runtime", Harness: "agy"},
		items:     []proto.Item{{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "hi", ClientMsgID: "m-1"}},
	}
	comp := New(host)
	comp.RecordOwner(context.Background(), "m1", "agy-1", "m-1", "hi", nil)
	comp.RecoverOne(context.Background(), *store.rows["m-1"])
	if store.claimCalls != 0 || len(host.sentMethods) != 0 {
		t.Fatalf("offline runtime must wait without consuming budget: claims=%d sends=%v", store.claimCalls, host.sentMethods)
	}
}

func TestRecordManagerCallSystemTurnsAndExclusions(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "agy-main", Epoch: 1,
		Segments: []logwire.Segment{{
			ID: "seg-1", MachineID: "m1", SessionID: "agy-main", State: "active", Engine: "agy|runtime:antigravity", Launcher: "agy",
		}},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "runtime", Harness: "agy"},
	}
	comp := New(host)

	// Exclusions must never enter the ledger.
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "/compact keep summary",
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "keep warm", "cache_keepalive": true,
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceSessionSendOnce, map[string]any{
		"session_id": "agy-main", "text": "continue", "client_msg_id": transcript.AutoResumeClientIDPrefix + "tok",
	}, nil, true)
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": "not accepted",
	}, nil, false)
	if store.systemCalls != 0 {
		t.Fatalf("excluded sends must not record system turns: systemCalls=%d", store.systemCalls)
	}

	// A background supervision round IS recorded: its relay head is retired on
	// acceptance, so a kill mid-generation has no queue replay. Recover it while
	// it is the latest turn, before a newer send advances the fence.
	roundText := prompts.RelayMessageText("📋 督办：检查任务\n这是 Persona 的督办消息\n"+prompts.SuperviseRoundMarker,
		&proto.MessageSource{Kind: proto.SourceSupervision}, "sup-round-1")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": roundText, "once_id": "sup-round-1", "supervise_round": true,
	}, nil, true)
	roundKey := transcript.SystemTurnClientIDPrefix + "sup-round-1"
	if store.rows[roundKey] == nil {
		t.Fatalf("expected supervise_round %q in ledger", roundKey)
	}
	host.items = []proto.Item{
		{ID: "uR#0", Seq: 18, Role: "user", Kind: proto.KindText, Text: roundText},
		{ID: "aR#0", Seq: 19, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-r", ToolName: "mcp__persona__supervision_finish"},
	}
	comp.RecoverOne(context.Background(), *store.rows[roundKey])
	if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce {
		t.Fatalf("expected one continuation for dangling supervision round, got %v", host.sentMethods)
	}

	// Supervision relay IS recorded and recovered once; truncated long prompt hydrates cleanly.
	relayText := prompts.RelayMessageText("📋 督办：检查任务\n这是 Persona 的督办消息", &proto.MessageSource{Kind: proto.SourceSupervision}, "sup-relay-1")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": relayText, "once_id": "sup-relay-1",
	}, nil, true)
	key := transcript.SystemTurnClientIDPrefix + "sup-relay-1"
	if store.rows[key] == nil {
		t.Fatalf("expected system turn %q in ledger", key)
	}
	host.items = []proto.Item{
		{ID: "u1#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: relayText},
	}
	comp.RecoverOne(context.Background(), *store.rows[key])
	if len(host.sentMethods) != 2 || host.sentMethods[1] != assistantwire.DeviceSessionSendOnce {
		t.Fatalf("expected one continuation for interrupted supervision turn, got %v", host.sentMethods)
	}

	// A round that already finished with a silent supervision_finish settles done
	// and is never continued.
	silentRound := prompts.RelayMessageText("📋 督办：静默收尾\n这是 Persona 的督办消息\n"+prompts.SuperviseRoundMarker,
		&proto.MessageSource{Kind: proto.SourceSupervision}, "sup-round-2")
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": silentRound, "once_id": "sup-round-2", "supervise_round": true,
	}, nil, true)
	silentKey := transcript.SystemTurnClientIDPrefix + "sup-round-2"
	host.items = []proto.Item{
		{ID: "uS#0", Seq: 40, Role: "user", Kind: proto.KindText, Text: silentRound},
		{ID: "aS#0", Seq: 41, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "fin-s", ToolName: "mcp__persona__supervision_finish"},
		{ID: "rS#0", Seq: 42, Role: "user", Kind: proto.KindToolResult, ToolUseID: "fin-s", Text: `{"visibility":"silent"}`},
	}
	comp.RecoverOne(context.Background(), *store.rows[silentKey])
	if store.rows[silentKey].State != db.TurnDone {
		t.Fatalf("silent finished supervision round state=%q, want done", store.rows[silentKey].State)
	}
	if len(host.sentMethods) != 2 {
		t.Fatalf("silent supervision round must not be continued, sends=%d", len(host.sentMethods))
	}

	// Long clipped scheduled prompt without client_msg_id hydrates via session.item and matches hash.
	longPrompt := "⏰ 定时任务：请检查线上告警并汇总"
	longHash := sha256.Sum256([]byte(longPrompt))
	store.rows[key].State = db.TurnDone
	comp.RecordManagerCall(context.Background(), "m1", assistantwire.DeviceAssistantSend, map[string]any{
		"session_id": "agy-main", "text": longPrompt, "once_id": "sched-long-1",
	}, nil, true)
	schedKey := transcript.SystemTurnClientIDPrefix + "sched-long-1"
	if string(store.rows[schedKey].OwnerTextHash) != string(longHash[:]) {
		t.Fatalf("unexpected hash stored for scheduled turn")
	}
	host.items = []proto.Item{
		{ID: "u-long#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: "⏰ 定时任务...", FullSize: len(longPrompt)},
	}
	host.fullItems = map[string]proto.Item{
		"u-long#0": {ID: "u-long#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: longPrompt},
	}
	comp.RecoverOne(context.Background(), *store.rows[schedKey])
	if len(host.sentMethods) != 3 {
		t.Fatalf("expected hydrated scheduled turn continuation, got %d sends", len(host.sentMethods))
	}
}
