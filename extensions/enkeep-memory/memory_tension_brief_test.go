package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type fakeAppBriefModel struct {
	calls atomic.Int32
	mode  string // "ok" | "paused" | "timeout"
}

func (f *fakeAppBriefModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	f.calls.Add(1)
	if !req.StrictModels {
		return model.Response{}, errors.New("StrictModels must be true")
	}
	for _, m := range req.Models {
		if !stance.IsAllowedStanceModel(m) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	if f.mode == "paused" {
		return model.Response{}, model.ErrPaused
	}
	if f.mode == "timeout" {
		return model.Response{}, context.DeadlineExceeded
	}
	switch req.Step {
	case "analogy_match":
		return model.Response{
			Text:      `{"candidates":[{"frame_id":"frm-app-0001","reason":"shared vendor lock-in tension"}]}`,
			Model:     "gemini-2.5-flash",
			InTokens:  80,
			OutTokens: 30,
		}, nil
	case "analogy_gate":
		return model.Response{
			Text: `{
				"evaluations":[{
					"frame_id":"frm-app-0001",
					"pass":true,
					"hard_constraint_conflict":false,
					"shared_structure":"Both weigh external vendor speed against irreversible operational lock-in",
					"mismatch_risk":"Current pilot allows 30-day termination unlike the multi-year precedent",
					"do_not_transfer_if":"Contract guarantees zero-cost data export"
				}],
				"open_slots":["Has legal reviewed the termination clause?"]
			}`,
			Model:     "gemini-2.5-flash",
			InTokens:  120,
			OutTokens: 70,
		}, nil
	default:
		return model.Response{}, errors.New("unexpected step: " + req.Step)
	}
}

func seedAppAnalogyFixture(t *testing.T, dir string, now time.Time) string {
	t.Helper()
	relSV2, err := stancev2.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, posSnap, _, err := stancev2.AppendAndFoldIncrementalLocked(context.Background(), dir, []stancev2.StanceEvent{
		{
			Kind:           stancev2.EventKindExtract,
			Day:            "2026-12-18",
			RecordedAt:     "2026-12-18T10:00:00Z",
			Source:         "S1",
			Ref:            "chats/proj-alpha-dm",
			Domain:         analogy.DomainWork,
			Topic:          "vendor lock-in",
			SpeechAct:      stancev2.ActDecide,
			EpistemicAuth:  stancev2.AuthVerifiedSelf,
			Commitment:     stancev2.CommitHardDecision,
			ReactionQuote:  "Keep core data pipelines internal to preserve audit control.",
			Proposition:    "Keep core data pipelines internal to preserve audit control.",
			LinkerRelation: stancev2.RelNew,
		},
	}, now)
	relSV2()
	if err != nil {
		t.Fatal(err)
	}
	var posID string
	for id := range posSnap.Positions {
		posID = id
	}

	fr := analogy.Frame{
		FrameID:           "frm-app-0001",
		PositionID:        posID,
		Domain:            analogy.DomainWork,
		OriginSpace:       "space-eng",
		OriginProjects:    []string{"proj-alpha"},
		OriginMonth:       "2026-12",
		Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
		TensionA:          "short-term delivery speed",
		TensionB:          "irreversible vendor lock-in",
		BindingConstraint: "regulatory audit trail retention",
		Move:              "keep core pipeline internal",
		Because:           "external-vendor optimizes short-term fees while compliance-auditor binds service-owner to multi-year audit retention",
		WouldFlipIf:       "export SLA is contractually verified",
		Outcome:           analogy.OutcomeHeld,
		Soft:              analogy.NormalizeSoftFeatures(analogy.SoftFeatures{Reversibility: analogy.ReversibilityIrreversible}),
		CompactSummary:    "In-house core vs vendor lock-in under audit retention constraint",
		SourceRefs:        []string{"chats/proj-alpha-dm"},
		Status:            analogy.FrameStatusActive,
		CreatedAt:         now.Format(time.RFC3339),
		UpdatedAt:         now.Format(time.RFC3339),
	}
	relAn, err := analogy.AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := analogy.AppendFrameAndSaveLocked(dir, fr, posID, "fp-app-1", now); err != nil {
		relAn()
		t.Fatal(err)
	}
	relAn()
	return posID
}

func TestMemoryRPC_TensionBriefAndLedgerFeedback_EndToEnd(t *testing.T) {
	t.Setenv(curate.StanceV2Env, "")
	now := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	posID := seedAppAnalogyFixture(t, dir, now)

	mdl := &fakeAppBriefModel{mode: "ok"}
	cfg := curate.Defaults()
	cfg.StanceV2Mode = curate.StanceV2Shadow
	cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	cfg.ModelLong = "claude-sonnet-5-5"
	cfg.ModelShort = "claude-haiku-5-5"
	cfg.ModelLongAbove = 8000

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.tensionBrief.memSampler = func() int64 { return 100 }
	a.c = &curate.Curator{
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Live:  &curate.Live{},
		Model: mdl,
		Now:   func() time.Time { return now },
	}
	a.c.Publish()

	// 1. memory.tension_brief RPC succeeds, <=1536 B, zero summary fields, persists content-free trace.
	briefReq, _ := json.Marshal(analogy.TensionBriefRequest{
		Contribution: memorySourceID,
		SessionID:    "sess-rpc-1",
		Trigger:      analogy.TriggerTopicOpen,
		Domain:       analogy.DomainWork,
		CurrentFork:  "Should we outsource core data pipeline to an external vendor?",
		KnownEvidenceStates: []analogy.KnownEvidenceState{
			{Ref: "docs/sla-draft", BodyState: kbsrc.BodyStatePendingSync},
		},
	})
	out, err := a.memory(context.Background(), "tension_brief", briefReq)
	if err != nil {
		t.Fatalf("memory.tension_brief error: %v", err)
	}
	briefResp, ok := out.(*analogy.TensionBriefResponse)
	if !ok {
		t.Fatalf("unexpected response type %T", out)
	}
	if briefResp.Status != analogy.BriefStatusOK || len(briefResp.Analogies) != 1 || briefResp.Bytes > analogy.TensionBriefMaxBytes {
		t.Fatalf("unexpected memory.tension_brief response: %+v", briefResp)
	}
	rawBrief, _ := json.Marshal(briefResp)
	if analogy.HasForbiddenSummaryKey(rawBrief) {
		t.Fatalf("summary field leaked in RPC response: %s", rawBrief)
	}

	// 2. Connector read tool enkeep_tension_brief returns valid JSON without contribution field required.
	toolArgs, _ := json.Marshal(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_tension_brief",
		"args": map[string]any{
			"domain":       analogy.DomainWork,
			"current_fork": "Should we outsource core data pipeline to an external vendor?",
		},
	})
	toolOut, err := a.connector(context.Background(), "tools.call", toolArgs)
	if err != nil {
		t.Fatalf("connector enkeep_tension_brief: %v", err)
	}
	toolText := toolOut.(map[string]any)["text"].(string)
	if len(toolText) > analogy.TensionBriefMaxBytes || analogy.HasForbiddenSummaryKey([]byte(toolText)) {
		t.Fatalf("enkeep_tension_brief violated cap or zero-summary: %s", toolText)
	}

	// 3. memory.ledger_feedback RPC records negative_transfer + explicit_supersede in shadow mode
	//    without touching state.json.
	fbReq, _ := json.Marshal(analogy.LedgerFeedbackRequest{
		Contribution: memorySourceID,
		BatchID:      "batch-rpc-0001",
		SessionID:    "sess-rpc-1",
		Trigger:      analogy.FeedbackTriggerExplicitConfirm,
		EmittedAt:    now.Format(time.RFC3339),
		Auth: analogy.FeedbackAuth{
			ActorRole:   analogy.FeedbackActorOwner,
			OriginType:  analogy.FeedbackOriginDirectUserTurn,
			HubVerified: true,
		},
		Events: []analogy.LedgerFeedbackEvent{
			{
				IdempotencyKey: "idem-rpc-supersede-0001",
				EventType:      analogy.FeedbackEventExplicitSupersede,
				Domain:         analogy.DomainWork,
				RecordedAt:     now.Format(time.RFC3339),
				OwnerQuote:     "After side-by-side review, allow a managed vendor for non-regulated staging.",
				ExplicitSupersede: &analogy.ExplicitSupersedePayload{
					TargetID:        posID,
					Basis:           stancev2.SupersedeBasisSideBySideConfirmed,
					SideBySideShown: true,
					NewProposition:  "Allow managed vendor for non-regulated staging pipelines only.",
				},
			},
		},
	})
	fbOut, err := a.memory(context.Background(), "ledger_feedback", fbReq)
	if err != nil {
		t.Fatalf("memory.ledger_feedback error: %v", err)
	}
	fbResp := fbOut.(*analogy.LedgerFeedbackResponse)
	if fbResp.AppliedToLive || fbResp.Accepted != 1 {
		t.Fatalf("unexpected ledger_feedback receipt: %+v", fbResp)
	}

	// 4. Verify memory.entries contains ZERO Frame or Ruler items and state.json is untouched.
	entOut, err := a.memory(context.Background(), "entries", json.RawMessage(`{"contribution":"memory","limit":50}`))
	if err != nil {
		t.Fatalf("memory.entries error: %v", err)
	}
	rawEnt, _ := json.Marshal(entOut)
	if strings.Contains(string(rawEnt), "frm-app-0001") {
		t.Fatalf("Frame leaked into memory.entries: %s", rawEnt)
	}
	stateAfter, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if string(stateBefore) != string(stateAfter) {
		t.Fatal("state.json was unexpectedly modified")
	}

	// 5. stance_v2_mode == "off" disables enkeep_tension_brief & memory.tension_brief with ZERO model calls and ZERO writes.
	if err := a.UpdateConfig(json.RawMessage(`{"stance_v2_mode":"off"}`)); err != nil {
		t.Fatalf("UpdateConfig off: %v", err)
	}
	callsBefore := mdl.calls.Load()
	offOut, err := a.connector(context.Background(), "tools.call", toolArgs)
	if err != nil {
		t.Fatalf("enkeep_tension_brief off: %v", err)
	}
	if mdl.calls.Load() != callsBefore {
		t.Fatalf("mode=off unexpectedly called model")
	}
	if !strings.Contains(offOut.(map[string]any)["text"].(string), `"stance_v2_mode_off"`) {
		t.Fatalf("expected disabled warning in mode=off, got %v", offOut)
	}
	fbOffOut, err := a.memory(context.Background(), "ledger_feedback", fbReq)
	if err != nil {
		t.Fatalf("memory.ledger_feedback mode=off err: %v", err)
	}
	fbOffResp := fbOffOut.(*analogy.LedgerFeedbackResponse)
	if fbOffResp.AppliedToLive || fbOffResp.Accepted != 0 || len(fbOffResp.Rejected) != 1 || fbOffResp.Rejected[0].Code != analogy.FeedbackRejectModeOff {
		t.Fatalf("mode=off ledger_feedback must explicitly reject events, got %+v", fbOffResp)
	}
}

func TestStanceV2CLI_TensionBriefAndReport(t *testing.T) {
	t.Setenv(curate.StanceV2Env, "")
	now := time.Date(2026, 12, 19, 17, 30, 0, 0, time.UTC)
	dir := t.TempDir()
	seedAppAnalogyFixture(t, dir, now)

	// Write request JSON input file.
	inPath := filepath.Join(t.TempDir(), "req.json")
	reqBytes, _ := json.Marshal(analogy.TensionBriefRequest{
		Domain:      analogy.DomainWork,
		CurrentFork: "Should we outsource core data pipelines to a vendor?",
		KnownEvidenceStates: []analogy.KnownEvidenceState{
			{Ref: "docs/rfc-1", BodyState: kbsrc.BodyStatePendingSync},
		},
	})
	if err := os.WriteFile(inPath, reqBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. stancev2-tension-brief with default -dry-run=true performs ZERO disk writes.
	tracePath := analogy.AnalogyTracePath(dir)
	var briefBuf bytes.Buffer
	rt := &model.Route{
		Primary:   []string{"gemini-2.5-flash"},
		Long:      "claude-sonnet-5-5",
		Short:     "claude-haiku-5-5",
		LongAbove: 8000,
	}
	err := runStanceV2TensionBriefCommandWithModel(
		[]string{"-state", dir, "-input", inPath, "-dry-run=true", "-json=true"},
		&fakeAppBriefModel{mode: "ok"},
		rt,
		func() time.Time { return now },
		&briefBuf,
	)
	if err != nil {
		t.Fatalf("stancev2-tension-brief dry-run: %v", err)
	}
	if _, serr := os.Stat(tracePath); !os.IsNotExist(serr) {
		t.Fatalf("dry-run unexpectedly created analogy-trace.jsonl")
	}
	var parsedBrief analogy.TensionBriefResponse
	if err := json.Unmarshal(briefBuf.Bytes(), &parsedBrief); err != nil {
		t.Fatalf("decode CLI tension brief: %v", err)
	}
	if parsedBrief.Status != analogy.BriefStatusOK || parsedBrief.Bytes > analogy.TensionBriefMaxBytes {
		t.Fatalf("unexpected CLI brief: %+v", parsedBrief)
	}

	// 2. stancev2-report -days 7 -json is lock-free and writes ZERO bytes to disk.
	var reportBuf bytes.Buffer
	err = runStanceV2ReportCommandAt(
		[]string{"-state", dir, "-days", "7", "-json=true"},
		func() time.Time { return now },
		&reportBuf,
	)
	if err != nil {
		t.Fatalf("stancev2-report: %v", err)
	}
	var parsedRep analogy.HealthReport
	if err := json.Unmarshal(reportBuf.Bytes(), &parsedRep); err != nil {
		t.Fatalf("decode CLI report: %v", err)
	}
	if parsedRep.WindowDays != 7 || parsedRep.ActiveFramesTotal != 1 || !parsedRep.AuditOK {
		t.Fatalf("unexpected CLI report: %+v", parsedRep)
	}
	if _, serr := os.Stat(tracePath); !os.IsNotExist(serr) {
		t.Fatalf("stancev2-report unexpectedly wrote trace file")
	}
}

type blockingAppBriefModel struct {
	started      chan struct{}
	calls        atomic.Int32
	lastDeadline atomic.Int64
}

func (b *blockingAppBriefModel) Complete(ctx context.Context, _ model.Request) (model.Response, error) {
	b.calls.Add(1)
	if dl, ok := ctx.Deadline(); ok {
		b.lastDeadline.Store(dl.UnixNano())
	}
	if b.started != nil {
		select {
		case b.started <- struct{}{}:
		default:
		}
	}
	<-ctx.Done()
	return model.Response{}, ctx.Err()
}

func TestTensionBrief_ConcurrencySaturationRespectsBudgetAndWritesTrace(t *testing.T) {
	t.Setenv(curate.StanceV2Env, "")
	now := time.Now().UTC()

	setupApp := func(t *testing.T, mdl model.Model) (*app, string) {
		t.Helper()
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		seedAppAnalogyFixture(t, dir, now)

		cfg := curate.Defaults()
		cfg.StanceV2Mode = curate.StanceV2Shadow
		cfg.ModelPrimary = []string{"gemini-2.5-flash"}
		cfg.ModelLong = "claude-sonnet-5-5"
		cfg.ModelShort = "claude-haiku-5-5"
		cfg.ModelLongAbove = 8000

		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		a.tensionBrief.memSampler = func() int64 { return 100 }
		a.c = &curate.Curator{
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Live:  &curate.Live{},
			Model: mdl,
		}
		a.c.Publish()
		return a, dir
	}

	waitStarted := func(t *testing.T, ch <-chan struct{}, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			select {
			case <-ch:
			case <-time.After(2 * time.Second):
				t.Fatalf("holder %d/%d did not enter model.Complete within 2s", i+1, n)
			}
		}
	}

	makeReq := func(session string, budgetMS int) json.RawMessage {
		raw, _ := json.Marshal(analogy.TensionBriefRequest{
			Contribution: memorySourceID,
			SessionID:    session,
			Trigger:      analogy.TriggerTopicOpen,
			Domain:       analogy.DomainWork,
			CurrentFork:  "Should we outsource core data pipeline to an external vendor?",
			BudgetMS:     budgetMS,
		})
		return raw
	}

	// Case 1: 2 in-flight calls occupy the semaphore past the 3rd call's deadline;
	// the 3rd call MUST return degraded/analogy_concurrency_saturated within budget_ms
	// + small slack (never 2x budget_ms) and persist a trace whose LatencyMS includes queue wait.
	t.Run("full_saturation_bounds_wall_clock_and_writes_trace", func(t *testing.T) {
		mdl := &blockingAppBriefModel{started: make(chan struct{}, 4)}
		a, dir := setupApp(t, mdl)

		holderCtx, cancelHolders := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = a.memory(holderCtx, "tension_brief", makeReq("sess-sat-holder", 3000))
			}()
		}
		waitStarted(t, mdl.started, 2)

		t0 := time.Now()
		out, err := a.memory(context.Background(), "tension_brief", makeReq("sess-sat-third", 600))
		elapsed := time.Since(t0)

		if err != nil {
			cancelHolders()
			wg.Wait()
			t.Fatalf("3rd call returned error: %v", err)
		}
		resp := out.(*analogy.TensionBriefResponse)
		if resp.Status != analogy.BriefStatusDegraded {
			cancelHolders()
			wg.Wait()
			t.Fatalf("3rd call status = %q, want degraded", resp.Status)
		}
		if len(resp.Warnings) == 0 || resp.Warnings[0] != "analogy_concurrency_saturated" {
			cancelHolders()
			wg.Wait()
			t.Fatalf("3rd call warnings = %v, want analogy_concurrency_saturated", resp.Warnings)
		}
		if elapsed > 1050*time.Millisecond {
			cancelHolders()
			wg.Wait()
			t.Fatalf("3rd call wall-clock elapsed = %v, exceeded budget_ms (600ms) + slack", elapsed)
		}

		// Inspect trace while holders are still blocked so analogy.lock had zero contention.
		traces, _, err := analogy.LoadTracesReadOnly(dir)
		cancelHolders()
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		var found *analogy.AnalogyTraceRecord
		for i := range traces {
			if traces[i].TraceID == resp.TraceID {
				found = &traces[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("saturated degraded trace %s was not persisted to analogy-trace.jsonl", resp.TraceID)
		}
		if found.Status != analogy.BriefStatusDegraded || found.LatencyMS < 500 {
			t.Fatalf("saturated trace = %+v, want status=degraded and latency_ms >= 500", found)
		}
	})

	// Case 2: 3rd call waits ~250ms for a semaphore slot, then enters the engine
	// where the model blocks until callCtx expires. Remaining budget MUST be
	// deducted so callCtx deadline is anchored at t0 + budget_ms (~800ms, never 1050ms+).
	t.Run("queued_then_acquired_deducts_wait_from_engine_budget", func(t *testing.T) {
		mdl := &blockingAppBriefModel{started: make(chan struct{}, 4)}
		a, dir := setupApp(t, mdl)

		holderCtx, cancelHolders := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = a.memory(holderCtx, "tension_brief", makeReq("sess-q-holder", 3000))
			}()
		}
		waitStarted(t, mdl.started, 2)

		// Release holders after ~250ms so the 3rd call acquires a slot with ~550ms remaining.
		time.AfterFunc(250*time.Millisecond, cancelHolders)

		t0 := time.Now()
		out, err := a.memory(context.Background(), "tension_brief", makeReq("sess-q-third", 800))
		elapsed := time.Since(t0)
		wg.Wait()

		if err != nil {
			t.Fatalf("queued 3rd call returned error: %v", err)
		}
		resp := out.(*analogy.TensionBriefResponse)
		if resp.Status != analogy.BriefStatusDegraded {
			t.Fatalf("queued 3rd call status = %q, want degraded", resp.Status)
		}
		if elapsed > 1350*time.Millisecond {
			t.Fatalf("queued 3rd call wall-clock = %v, exceeded budget_ms (800ms) + slack (wait was not deducted)", elapsed)
		}
		if dlNano := mdl.lastDeadline.Load(); dlNano > 0 {
			dlOffset := time.Unix(0, dlNano).Sub(t0)
			if dlOffset > 950*time.Millisecond {
				t.Fatalf("model callCtx deadline offset from t0 = %v, want <= 950ms (budget=800ms)", dlOffset)
			}
		}
		traces, _, err := analogy.LoadTracesReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		var found *analogy.AnalogyTraceRecord
		for i := range traces {
			if traces[i].TraceID == resp.TraceID {
				found = &traces[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("queued 3rd call trace %s not persisted", resp.TraceID)
		}
		if found.LatencyMS < 650 {
			t.Fatalf("queued 3rd call trace latency_ms = %d, expected end-to-end latency including queue wait (>=650ms)", found.LatencyMS)
		}
	})

	// Case 3: 3rd call acquires a slot with < MinRemainingCallBudget left (~70ms)
	// and degrades immediately with ZERO model calls.
	t.Run("acquired_below_min_remaining_budget_skips_model", func(t *testing.T) {
		mdl := &blockingAppBriefModel{started: make(chan struct{}, 4)}
		a, _ := setupApp(t, mdl)

		holderCtx, cancelHolders := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = a.memory(holderCtx, "tension_brief", makeReq("sess-min-holder", 3000))
			}()
		}
		waitStarted(t, mdl.started, 2)

		time.AfterFunc(730*time.Millisecond, cancelHolders)

		t0 := time.Now()
		out, err := a.memory(context.Background(), "tension_brief", makeReq("sess-min-third", 800))
		elapsed := time.Since(t0)
		wg.Wait()

		if err != nil {
			t.Fatalf("3rd call returned error: %v", err)
		}
		resp := out.(*analogy.TensionBriefResponse)
		if resp.Status != analogy.BriefStatusDegraded {
			t.Fatalf("3rd call status = %q, want degraded", resp.Status)
		}
		if len(resp.Warnings) == 0 || resp.Warnings[0] != "analogy_concurrency_saturated" {
			t.Fatalf("3rd call warnings = %v, want analogy_concurrency_saturated", resp.Warnings)
		}
		if mdl.calls.Load() != 2 {
			t.Fatalf("model calls = %d, want 2 (3rd call must skip model when remaining < MinRemainingCallBudget)", mdl.calls.Load())
		}
		if elapsed > 1250*time.Millisecond {
			t.Fatalf("3rd call wall-clock = %v, exceeded budget_ms (800ms) + slack", elapsed)
		}
	})
}
