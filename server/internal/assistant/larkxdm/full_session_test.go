package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartFullSessionOpensNormalSessionAndExposesReplyTool(t *testing.T) {
	s, h, _ := newTestService("all_confirm")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "sess_runtime_full" }

	turn := basePhase1Turn()
	turn.Mode = "all_confirm"
	turn.Review = "model_and_rules"
	turn.FullSession = true
	turn.OwnerNote = "GLOBAL NOTE"
	turn.VisitorRules = "ONLY ANSWER PROJECT ALPHA"

	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 {
		t.Fatalf("startReqs = %d, want 1", len(h.startReqs))
	}
	req := h.startReqs[0]
	if !req.fullSession {
		t.Fatal("expected FullSession=true on StartGuest call")
	}
	if len(req.tools) != 0 {
		t.Fatalf("full session should not pass guest tools: %+v", req)
	}
	if req.purpose != models.PurposeLarkxGuest {
		t.Fatalf("full session purpose = %q, want %q", req.purpose, models.PurposeLarkxGuest)
	}
	if !strings.Contains(req.prompt, "ONLY ANSWER PROJECT ALPHA") || !strings.Contains(req.prompt, "larkx_guest_reply") {
		t.Fatalf("full-session prompt missing rules or reply instruction:\n%s", req.prompt)
	}
	if strings.Contains(req.prompt, "GLOBAL NOTE") {
		t.Fatalf("visitor rule should override global owner note:\n%s", req.prompt)
	}
	if !s.HasFullSession(context.Background(), "sess_runtime_full") {
		t.Fatal("HasFullSession must be true for the runtime session id")
	}
	if s.HasFullSession(context.Background(), "sess_unrelated") {
		t.Fatal("HasFullSession must be false for unrelated ordinary sessions")
	}
}

func TestStartFullSessionReusesWithinIdleAndResetsOnToggle(t *testing.T) {
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("sess_%d", seq)
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_f1"
	turn1.FullSession = true
	if err := s.Start(context.Background(), turn1); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || h.startReqs[0].sessionID != "sess_1" {
		t.Fatalf("turn1 start = %+v", h.startReqs)
	}
	// Mark turn1 sent so turn2 is accepted without hitting guest_busy.
	args, _ := json.Marshal(map[string]string{"request_id": "om_f1", "text": "Project Alpha is on track."})
	if res := s.ReplyCallBySession(context.Background(), "sess_1", ReplyTool, args); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// Turn 2 with FullSession still on reuses sess_1 via SendOnce.
	turn2 := turn1
	turn2.RequestID = "om_f2"
	if err := s.Start(context.Background(), turn2); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || len(h.starts) != 2 {
		t.Fatalf("turn2 should reuse full session via SendOnce: startReqs=%d starts=%d", len(h.startReqs), len(h.starts))
	}
	if !s.HasFullSession(context.Background(), "sess_1") {
		t.Fatal("sess_1 should remain active full session")
	}

	// Complete turn2, then flip FullSession off: must start a fresh isolated session and drop HasFullSession for sess_1.
	args2, _ := json.Marshal(map[string]string{"request_id": "om_f2", "text": "Still on track."})
	if res := s.ReplyCallBySession(context.Background(), "sess_1", ReplyTool, args2); res.IsError {
		t.Fatalf("turn2 reply failed: %+v", res)
	}
	turn3 := turn1
	turn3.RequestID = "om_iso"
	turn3.FullSession = false
	if err := s.Start(context.Background(), turn3); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].fullSession || h.startReqs[1].sessionID != "sess_2" {
		t.Fatalf("toggle off should open a fresh isolated session: %+v", h.startReqs)
	}
	if s.HasFullSession(context.Background(), "sess_1") || s.HasFullSession(context.Background(), "sess_2") {
		t.Fatal("neither old full session nor new isolated session should report HasFullSession")
	}
}

func TestStartFullSessionWorkspaceGrantStaysIsolated(t *testing.T) {
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")

	turn := basePhase1Turn()
	turn.FullSession = true
	turn.WorkspaceRevision = "rev_1"
	turn.WorkspaceTools = []string{"workspace_code_read"}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || h.startReqs[0].fullSession {
		t.Fatalf("workspace grant must stay on isolated research path: %+v", h.startReqs)
	}
	if s.HasFullSession(context.Background(), h.startReqs[0].sessionID) {
		t.Fatal("workspace research guest must not report HasFullSession")
	}
}

func TestReplyCallBySessionReviewsAndSendsOrHolds(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("all_confirm")
	delete(s.book.records, "u_guest/oc_dm")

	turn := assistantwire.LarkxDMGuestTurn{
		RequestID: "om_confirm", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is the status?", Mode: "all_confirm", Review: "model_and_rules",
		FullSession: true, MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"request_id": "om_confirm", "text": "Status is green as of today."})
	res := s.ReplyCallBySession(ctx, "sess_new", ReplyTool, args)
	if res.IsError {
		t.Fatalf("all_confirm reply returned error: %+v", res)
	}
	if h.decisions != 1 || len(h.answerSends()) != 0 {
		t.Fatalf("expected 1 owner confirmation card and 0 draft sends, got decisions=%d sends=%+v", h.decisions, h.sends)
	}
	if len(h.noticeSends()) != 1 {
		t.Fatalf("held turn must send one visitor placeholder: %+v", h.sends)
	}
	// Approving the decision card delivers the stored draft.
	s.DecisionDecided(ctx, "larkx_dm:om_confirm", "send")
	answers := h.answerSends()
	if len(answers) != 1 || answers[0]["text"] != "Status is green as of today." {
		t.Fatalf("approved draft not sent: %+v", answers)
	}
}

func TestReplyCallBySessionRejectsUnknownAndIsolatedSessions(t *testing.T) {
	ctx := context.Background()
	s, _, rec := newTestService("auto")
	args, _ := json.Marshal(map[string]string{"request_id": rec.RequestID, "text": "hello"})

	if res := s.ReplyCallBySession(ctx, rec.SessionID, ReplyTool, args); !res.IsError {
		t.Fatalf("isolated guest session must not be accepted via ReplyCallBySession: %+v", res)
	}
	if res := s.ReplyCallBySession(ctx, "sess_other", ReplyTool, args); !res.IsError {
		t.Fatalf("unrelated ordinary session must be refused: %+v", res)
	}
	if res := s.ReplyCallBySession(ctx, "sess_other", "other_tool", args); !res.IsError {
		t.Fatalf("non-reply tool must be refused: %+v", res)
	}
}

func TestStartRebindsWhenBoundFullSessionArchivedOrMissing(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("sess_%d", seq)
	}
	archived := map[string]bool{}
	h.sessionReusable = func(_ context.Context, _, session string) bool {
		return !archived[session]
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_arch_1"
	turn1.FullSession = true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || h.startReqs[0].sessionID != "sess_1" || h.startReqs[0].purpose != models.PurposeLarkxGuest {
		t.Fatalf("turn1 start = %+v", h.startReqs)
	}
	args1, _ := json.Marshal(map[string]string{"request_id": "om_arch_1", "text": "Answer one."})
	if res := s.ReplyCallBySession(ctx, "sess_1", ReplyTool, args1); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// Still active within idle window: reuses sess_1 via SendOnce.
	turn2 := turn1
	turn2.RequestID = "om_arch_2"
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 || len(h.starts) != 2 {
		t.Fatalf("active session should reuse via SendOnce: startReqs=%d starts=%d", len(h.startReqs), len(h.starts))
	}
	args2, _ := json.Marshal(map[string]string{"request_id": "om_arch_2", "text": "Answer two."})
	if res := s.ReplyCallBySession(ctx, "sess_1", ReplyTool, args2); res.IsError {
		t.Fatalf("turn2 reply failed: %+v", res)
	}

	// Owner archives/deletes sess_1: next visitor request within idle window opens a fresh full session.
	archived["sess_1"] = true
	turn3 := turn1
	turn3.RequestID = "om_arch_3"
	if err := s.Start(ctx, turn3); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 2 {
		t.Fatalf("archived session must start fresh via StartGuest: startReqs=%+v", h.startReqs)
	}
	req3 := h.startReqs[1]
	if !req3.fullSession || req3.sessionID != "sess_2" || req3.purpose != models.PurposeLarkxGuest {
		t.Fatalf("fresh full session = %+v, want sess_2 fullSession=true purpose=%q", req3, models.PurposeLarkxGuest)
	}
	if s.HasFullSession(ctx, "sess_1") {
		t.Fatal("archived sess_1 must no longer report HasFullSession")
	}
	if !s.HasFullSession(ctx, "sess_2") {
		t.Fatal("fresh sess_2 must report HasFullSession")
	}
}

func TestStartRebindsWhenBoundIsolatedSessionArchivedOrMissing(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("iso_%d", seq)
	}
	archived := map[string]bool{}
	h.sessionReusable = func(_ context.Context, _, session string) bool {
		return !archived[session]
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_iso_1"
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	args1, _ := json.Marshal(map[string]string{"request_id": "om_iso_1", "text": "Isolated answer."})
	if res := s.ReplyCall(ctx, "u_p1/oc_p1", "iso_1", ReplyTool, args1); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	archived["iso_1"] = true
	turn2 := turn1
	turn2.RequestID = "om_iso_2"
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].sessionID != "iso_2" || h.startReqs[1].fullSession {
		t.Fatalf("archived isolated session must open fresh iso_2: %+v", h.startReqs)
	}
}

func TestStartRebindsWhenBusySessionArchivedOrMissing(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("busy_%d", seq)
	}
	archived := map[string]bool{}
	h.sessionReusable = func(_ context.Context, _, session string) bool {
		return !archived[session]
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_busy_1"
	turn1.FullSession = true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}

	// While busy_1 is active and still in stateAsked, a new message gets CodeGuestBusy.
	turn2 := turn1
	turn2.RequestID = "om_busy_2"
	err := s.Start(ctx, turn2)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeGuestBusy {
		t.Fatalf("expected CodeGuestBusy while session active, got %#v", err)
	}

	// Once the owner archives/deletes busy_1, the next visitor turn unbinds and starts fresh.
	archived["busy_1"] = true
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatalf("archived busy session should rebind cleanly, got %v", err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].sessionID != "busy_2" {
		t.Fatalf("expected fresh busy_2 start, got %+v", h.startReqs)
	}
}

func TestSessionLiveReusableTable(t *testing.T) {
	cases := []struct {
		name                                        string
		lookupErr, missing, present, archived, gone bool
		want                                        bool
	}{
		{"lookup error keeps binding", true, true, false, false, false, true},
		{"confirmed missing unbinds", false, true, false, false, false, false},
		{"unknown presence keeps binding", false, false, false, false, false, true},
		{"present active keeps binding", false, false, true, false, false, true},
		{"present archived unbinds", false, false, true, true, false, false},
		{"present deleted unbinds", false, false, true, false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SessionLiveReusable(tc.lookupErr, tc.missing, tc.present, tc.archived, tc.gone); got != tc.want {
				t.Fatalf("SessionLiveReusable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartSendErrorPreservesExistingFullSessionAndReplyTool(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("sess_%d", seq)
	}
	h.startReturnID = func(testStartCall) string { return "agy-6cf11b57-e504-4729-86be-bd4fac4abbd1" }

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_turn1"
	turn1.FullSession = true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	args1, _ := json.Marshal(map[string]string{"request_id": "om_turn1", "text": "Done."})
	if res := s.ReplyCallBySession(ctx, "agy-6cf11b57-e504-4729-86be-bd4fac4abbd1", ReplyTool, args1); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// Turn 2 hits a SendOnce timeout (e.g. during pre-input auto-compact) on the live bound session.
	h.sendErr = context.DeadlineExceeded
	turn2 := turn1
	turn2.RequestID = "om_turn2"
	if err := s.Start(ctx, turn2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("turn2 err = %v, want DeadlineExceeded", err)
	}
	if !s.HasFullSession(ctx, "agy-6cf11b57-e504-4729-86be-bd4fac4abbd1") {
		t.Fatal("HasFullSession must stay true after a SendOnce error on an existing bound session")
	}

	// Retrying the same request reuses the existing bound session via SendOnce instead of allocating a fresh ID.
	h.sendErr = nil
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatalf("turn2 retry failed: %v", err)
	}
	if len(h.startReqs) != 1 {
		t.Fatalf("retry must reuse existing session via SendOnce, got startReqs=%d", len(h.startReqs))
	}
	if !s.HasFullSession(ctx, "agy-6cf11b57-e504-4729-86be-bd4fac4abbd1") {
		t.Fatal("existing full session binding must remain intact after retry")
	}
	args2, _ := json.Marshal(map[string]string{"request_id": "om_turn2", "text": "Recovered answer."})
	if res := s.ReplyCallBySession(ctx, "agy-6cf11b57-e504-4729-86be-bd4fac4abbd1", ReplyTool, args2); res.IsError {
		t.Fatalf("turn2 reply failed after retry: %+v", res)
	}
}

func TestReplySucceedsAfterSendOnceTimeoutOnExistingSession(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "agy-live-1" }

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_t1"
	turn1.FullSession = true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	args1, _ := json.Marshal(map[string]string{"request_id": "om_t1", "text": "ok"})
	if res := s.ReplyCallBySession(ctx, "agy-live-1", ReplyTool, args1); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// SendOnce times out on the hub, but the node still delivers the prompt to agy-live-1 and no retry arrives.
	h.sendErr = context.DeadlineExceeded
	turn2 := turn1
	turn2.RequestID = "om_t2"
	if err := s.Start(ctx, turn2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("turn2 err = %v, want DeadlineExceeded", err)
	}
	// Wrong request_id is still rejected.
	badArgs, _ := json.Marshal(map[string]string{"request_id": "om_t1", "text": "stale"})
	if res := s.ReplyCallBySession(ctx, "agy-live-1", ReplyTool, badArgs); !res.IsError {
		t.Fatalf("mismatched request_id must still be rejected: %+v", res)
	}
	// Exact matching request_id succeeds and delivers once.
	args2, _ := json.Marshal(map[string]string{"request_id": "om_t2", "text": "Delivered after slow compact."})
	if res := s.ReplyCallBySession(ctx, "agy-live-1", ReplyTool, args2); res.IsError {
		t.Fatalf("matching reply after SendOnce timeout must succeed: %+v", res)
	}
	if len(h.sends) != 2 || h.sends[1]["text"] != "Delivered after slow compact." {
		t.Fatalf("sends = %+v, want 2nd message delivered", h.sends)
	}
}

func TestStartSendErrorStillRebindsIfSessionGoneOnRetry(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("123e4567-e89b-12d3-a456-42661417400%d", seq)
	}
	h.startReturnID = func(req testStartCall) string {
		if seq == 1 {
			return "agy-123e4567-e89b-12d3-a456-426614174001"
		}
		return req.sessionID
	}

	turn1 := basePhase1Turn()
	turn1.RequestID = "om_g1"
	turn1.FullSession = true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	args1, _ := json.Marshal(map[string]string{"request_id": "om_g1", "text": "ok"})
	if res := s.ReplyCallBySession(ctx, "agy-123e4567-e89b-12d3-a456-426614174001", ReplyTool, args1); res.IsError {
		t.Fatalf("turn1 reply failed: %+v", res)
	}

	// SendOnce fails because the bound session actually vanished on the node.
	h.sendErr = errors.New("session not found")
	turn2 := turn1
	turn2.RequestID = "om_g2"
	if err := s.Start(ctx, turn2); err == nil {
		t.Fatal("expected SendOnce error")
	}

	// On retry, SessionReusable reports the old session gone -> fresh UUID is allocated and StartGuest runs.
	h.sendErr = nil
	h.sessionReusable = func(_ context.Context, _, session string) bool {
		return session != "agy-123e4567-e89b-12d3-a456-426614174001"
	}
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatalf("retry after gone session failed: %v", err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].sessionID != "123e4567-e89b-12d3-a456-426614174002" {
		t.Fatalf("expected fresh UUID start after gone session, got %+v", h.startReqs)
	}
	if s.HasFullSession(ctx, "agy-123e4567-e89b-12d3-a456-426614174001") {
		t.Fatal("gone session must no longer report HasFullSession")
	}
	if !s.HasFullSession(ctx, "123e4567-e89b-12d3-a456-426614174002") {
		t.Fatal("new session must report HasFullSession")
	}
}

func TestStartNewSessionErrorClearsMachineBinding(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	seq := 0
	h.nextSessionID = func() string {
		seq++
		return fmt.Sprintf("123e4567-e89b-12d3-a456-42661417410%d", seq)
	}
	h.startErr = errors.New("start failed")

	turn := basePhase1Turn()
	turn.RequestID = "om_new_fail"
	turn.FullSession = true
	if err := s.Start(ctx, turn); err == nil {
		t.Fatal("expected StartGuest error")
	}
	if rec := s.book.records["u_p1/oc_p1"]; rec == nil || rec.MachineID != "" {
		t.Fatalf("failed fresh start must clear MachineID, got %+v", rec)
	}

	h.startErr = nil
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("retry after failed fresh start failed: %v", err)
	}
	if len(h.startReqs) != 2 || h.startReqs[1].sessionID != "123e4567-e89b-12d3-a456-426614174102" {
		t.Fatalf("retry after failed fresh start must allocate fresh UUID, got %+v", h.startReqs)
	}
}
