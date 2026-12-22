package curate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

type fakeDailyStanceModel struct {
	calls  atomic.Int32
	reply  string
	onCall func(r model.Request)
}

func (f *fakeDailyStanceModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	f.calls.Add(1)
	if f.onCall != nil {
		f.onCall(r)
	}
	if !r.StrictModels {
		return model.Response{}, errors.New("expected StrictModels=true")
	}
	for _, m := range r.Models {
		if !stance.IsAllowedStanceModel(m) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	return model.Response{Text: f.reply, Model: "gemini-2.5-flash", InTokens: 100, OutTokens: 50}, nil
}

func TestStanceLayerConfigAndEnvOverride(t *testing.T) {
	cfg := Defaults()
	if got := cfg.StanceLayerMode(); got != StanceLayerOff {
		t.Fatalf("default StanceLayerMode = %q, want off", got)
	}
	parsed, err := ParseConfig(json.RawMessage(`{"stance_layer":"INVALID"}`))
	if err != nil {
		t.Fatalf("ParseConfig err: %v", err)
	}
	if parsed.StanceLayer != StanceLayerOff {
		t.Fatalf("unknown stance_layer normalized to %q, want off", parsed.StanceLayer)
	}
	parsedOn, err := ParseConfig(json.RawMessage(`{"stance_layer":"shadow"}`))
	if err != nil {
		t.Fatalf("ParseConfig shadow err: %v", err)
	}
	if parsedOn.StanceLayerMode() != StanceLayerShadow {
		t.Fatalf("shadow mode = %q, want shadow", parsedOn.StanceLayerMode())
	}
	t.Setenv(StanceLayerEnv, "on")
	if got := parsedOn.StanceLayerMode(); got != StanceLayerOn {
		t.Fatalf("env override mode = %q, want on", got)
	}
}

func TestResolveStanceRoute_FailsClosedOnGPTOnlyOrEmpty(t *testing.T) {
	cEmpty := &Curator{Cfg: Defaults()}
	cEmpty.Cfg.ModelPrimary = nil
	cEmpty.Cfg.ModelLong = ""
	cEmpty.Cfg.ModelShort = ""
	cEmpty.Cfg.ModelFallback = nil
	if _, err := cEmpty.resolveStanceRoute(); !errors.Is(err, stance.ErrNoAllowedModel) {
		t.Fatalf("empty route err = %v, want ErrNoAllowedModel", err)
	}

	cGPT := &Curator{Cfg: Defaults()}
	cGPT.Cfg.ModelPrimary = []string{"gpt-5.4", "openai/o3"}
	cGPT.Cfg.ModelLong = "o4mini"
	cGPT.Cfg.ModelShort = "codex-latest"
	cGPT.Cfg.ModelFallback = nil
	if _, err := cGPT.resolveStanceRoute(); !errors.Is(err, stance.ErrNoAllowedModel) {
		t.Fatalf("GPT-only route err = %v, want ErrNoAllowedModel", err)
	}
}

func TestBuildStanceUnitsFromAdmitted_ExcludesBlockedNoiseAndSlicesWindow(t *testing.T) {
	tcfg := Defaults().triage()
	tcfg.BlockChats = []string{"Secret Payroll"}
	tcfg.BlockSenders = []string{"blocked-bot@example.com"}
	tcfg.Private = []string{"confidential-token"}
	tcfg.PinChats = []string{"Pinned Private Room"}

	uPinnedAllPrivate := Unit{
		Entity: "chats",
		Ref:    "chats/pinned-private",
		Day:    "2026-12-15",
		Meta:   kbsrc.Meta{ID: "pinned-private", Kind: "group", Name: "Pinned Private Room"},
		Lines: []norm.Line{
			{N: 1, Speaker: "Owner", Body: "Line with confidential-token one"},
			{N: 2, Speaker: "Owner", Body: "Line with confidential-token two"},
		},
	}

	uBlockedChat := Unit{
		Entity: "chats",
		Ref:    "chats/blocked-room",
		Day:    "2026-12-15",
		Meta:   kbsrc.Meta{ID: "blocked-room", Kind: "group", Name: "Secret Payroll"},
		Lines:  []norm.Line{{N: 1, Speaker: "Owner", Body: "Owner opinion in blocked chat"}},
	}
	uBlockedSender := Unit{
		Entity: "chats",
		Ref:    "chats/blocked-sender",
		Day:    "2026-12-15",
		Meta:   kbsrc.Meta{ID: "blocked-sender", Kind: "group", Name: "Alerts"},
		Lines:  []norm.Line{{N: 1, Speaker: "blocked-bot@example.com", Body: "Automated alert"}},
	}
	uPrivate := Unit{
		Entity: "chats",
		Ref:    "chats/private-room",
		Day:    "2026-12-15",
		Meta:   kbsrc.Meta{ID: "private-room", Kind: "dm", Name: "DM"},
		Lines:  []norm.Line{{N: 1, Speaker: "Owner", Body: "Do not share confidential-token anywhere"}},
	}
	uWindow := Unit{
		Entity: "chats",
		Ref:    "chats/group-window",
		Day:    "2026-12-15",
		Meta:   kbsrc.Meta{ID: "group-window", Kind: "group", Name: "Atlas Eng", Projects: []string{"atlas-core"}},
		Lines: []norm.Line{
			{N: 1, Speaker: "Other", Body: "Unshown off-topic chatter"},
			{N: 2, Speaker: "Owner", Body: "Shown owner judgement on atlas-core"},
			{N: 3, Speaker: "Other", Body: "Unshown trailing chatter"},
		},
		Who: map[int]string{
			1: "person:other-1",
			2: entry.WhoSelf,
			3: "person:other-2",
		},
	}

	byRef := map[string]*Unit{
		uBlockedChat.Ref:      &uBlockedChat,
		uBlockedSender.Ref:    &uBlockedSender,
		uPrivate.Ref:          &uPrivate,
		uPinnedAllPrivate.Ref: &uPinnedAllPrivate,
		uWindow.Ref:           &uWindow,
	}

	// Pinned chat where EVERY line matches a Private keyword: triage emits Action=Include
	// with an empty Shown map; buildStanceUnitsFromAdmitted MUST strictly respect !d.Shown[ln.N]
	// and return 0 stance units so no private lines ever reach the model.
	dPinned := triage.Decide(triage.Chat{Entity: uPinnedAllPrivate.Entity, Meta: uPinnedAllPrivate.Meta, Lines: uPinnedAllPrivate.Lines, OwnerNames: []string{"Owner"}}, tcfg)
	dPinned.Chat = uPinnedAllPrivate.Ref
	if dPinned.Action != triage.Include || len(dPinned.Shown) != 0 {
		t.Fatalf("expected pinned all-private triage to yield Include with empty Shown, got action=%q shown=%v", dPinned.Action, dPinned.Shown)
	}
	if got := buildStanceUnitsFromAdmitted("2026-12-15", []triage.Decision{dPinned}, byRef, defaultDailyStanceMaxUnits, tcfg.Private); len(got) != 0 {
		t.Fatalf("pinned all-private chat leaked %d stance unit(s): %+v", len(got), got)
	}

	// Run real triage.Decide on the 3 blocked/private units and confirm none are admitted (0 model calls).
	var blockedAdmitted []triage.Decision
	for _, u := range []*Unit{&uBlockedChat, &uBlockedSender, &uPrivate} {
		d := triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, OwnerNames: []string{"Owner"}}, tcfg)
		d.Chat = u.Ref
		if d.Action == triage.Include || d.Action == triage.Window {
			blockedAdmitted = append(blockedAdmitted, d)
		}
	}
	if len(blockedAdmitted) != 0 {
		t.Fatalf("expected 0 admitted blocked/private units, got %+v", blockedAdmitted)
	}
	if got := buildStanceUnitsFromAdmitted("2026-12-15", blockedAdmitted, byRef, defaultDailyStanceMaxUnits, tcfg.Private); len(got) != 0 {
		t.Fatalf("expected 0 stance units for blocked/private decisions, got %d", len(got))
	}

	// Verify explicit Drop decisions (RBlock/MBulk/RNoise/RNoIntersect) are ignored and Window slices strictly by d.Shown.
	decisions := []triage.Decision{
		{Chat: uBlockedChat.Ref, Action: triage.Drop, Rule: triage.RBlock},
		{Chat: uBlockedSender.Ref, Action: triage.Drop, Rule: triage.MBulk},
		{Chat: uPrivate.Ref, Action: triage.Drop, Rule: triage.RPrivate},
		{Chat: uWindow.Ref, Action: triage.Window, Rule: triage.RActive, Shown: map[int]bool{2: true}},
	}
	sUnits := buildStanceUnitsFromAdmitted("2026-12-15", decisions, byRef, defaultDailyStanceMaxUnits, tcfg.Private)
	if len(sUnits) != 1 {
		t.Fatalf("admitted stance units = %d, want 1", len(sUnits))
	}
	if sUnits[0].Ref != uWindow.Ref {
		t.Fatalf("ref = %q, want %q", sUnits[0].Ref, uWindow.Ref)
	}
	if strings.Contains(sUnits[0].Body, "Unshown") {
		t.Errorf("Window non-shown line leaked into stance body: %q", sUnits[0].Body)
	}
	if !strings.Contains(sUnits[0].Body, "Shown owner judgement") {
		t.Errorf("Window shown line missing from stance body: %q", sUnits[0].Body)
	}

	// Verify maxUnits upfront truncation caps unit collection immediately.
	twoSame := []triage.Decision{
		{Chat: uWindow.Ref, Action: triage.Window, Rule: triage.RActive, Shown: map[int]bool{2: true}},
		{Chat: uWindow.Ref, Action: triage.Window, Rule: triage.RActive, Shown: map[int]bool{2: true}},
	}
	if capped := buildStanceUnitsFromAdmitted("2026-12-15", twoSame, byRef, 1, tcfg.Private); len(capped) != 1 {
		t.Fatalf("maxUnits=1 returned %d units, want 1", len(capped))
	}
}

func TestDailyStancePass_MultiSpeakerOtherRejected_UnlockedModel_ShadowPublishSkip(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	cfg := Defaults()
	cfg.ModelPrimary = []string{"gpt-5.4", "gemini-2.5-flash"}
	cfg.StanceLayer = StanceLayerShadow
	c := &Curator{
		St:   st,
		Cfg:  cfg,
		Live: &Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) },
	}
	c.stancesSnap.memSampler = func() int64 { return 100 }

	u := Unit{
		Ref: "chats/group-101",
		Day: "2026-12-15",
		Meta: kbsrc.Meta{
			Kind:      "group",
			Projects:  []string{"atlas-core"},
			BodyState: kbsrc.BodyStateComplete,
			BodyBytes: 200,
		},
		Lines: []norm.Line{
			{N: 1, Time: "10:00", Speaker: "Owner", Body: "For atlas-core we should keep schemas strictly additive"},
			{N: 2, Time: "10:01", Speaker: "Colleague", Body: "I think we should rewrite the entire API from scratch"},
		},
		Who: map[int]string{
			1: entry.WhoSelf,
			2: "person:colleague-1",
		},
		WhoAuthority: map[int]entry.SpeakerAuthority{
			1: entry.AuthDirectSelfStatement,
		},
	}
	admitted := []triage.Decision{{Chat: u.Ref, Action: triage.Include, Shown: map[int]bool{1: true, 2: true}}}
	sUnits := buildStanceUnitsFromAdmitted("2026-12-15", admitted, map[string]*Unit{u.Ref: &u}, defaultDailyStanceMaxUnits, nil)

	// Prove c.St.Lock() is NOT held while the stance model call is in flight.
	lockAcquiredDuringModel := false
	fm := &fakeDailyStanceModel{
		reply: `{
			"candidates": [
				{
					"layer": "stance",
					"domain": "work",
					"topic": "schema evolution",
					"projects": ["atlas-core"],
					"stance_summary": "Keep atlas-core wire schemas strictly additive",
					"quote": "keep schemas strictly additive",
					"confidence": "high"
				},
				{
					"layer": "stance",
					"domain": "work",
					"topic": "api rewrite",
					"projects": ["atlas-core"],
					"stance_summary": "Rewrite the entire API from scratch",
					"quote": "rewrite the entire API from scratch",
					"confidence": "high"
				}
			]
		}`,
		onCall: func(_ model.Request) {
			st.Lock()
			lockAcquiredDuringModel = true
			st.Unlock()
		},
	}

	rt, err := c.resolveStanceRoute()
	if err != nil {
		t.Fatalf("resolveStanceRoute: %v", err)
	}
	var usage bufferedUsage
	rep, err := c.runDailyStancePassUnlocked(context.Background(), "2026-12-15", dir, sUnits, fm, rt, c.Config(), &usage)
	if err != nil {
		t.Fatalf("runDailyStancePassUnlocked: %v", err)
	}
	if !lockAcquiredDuringModel {
		t.Errorf("expected c.St.Lock() to be free during stance model call")
	}
	if fm.calls.Load() != 1 {
		t.Fatalf("model calls = %d, want 1", fm.calls.Load())
	}
	// Owner quote accepted (1 inserted); colleague quote rejected as other_speaker (1 rejected, NOT stored).
	if rep.Inserted != 1 || rep.Rejected != 1 || rep.RejectBreakdown[stance.RejectOtherSpeaker] != 1 {
		t.Fatalf("unexpected report: inserted=%d rejected=%d breakdown=%+v", rep.Inserted, rep.Rejected, rep.RejectBreakdown)
	}

	// Token usage flushes cleanly into St.S.Usage under a short lock without touching run.Counts.
	st.Lock()
	usage.Flush(st)
	var stanceUsageIn, stanceUsageOut int
	for _, uRec := range st.S.Usage {
		if uRec.Day == "2026-12-15" && uRec.Step == "stance" {
			stanceUsageIn += uRec.In
			stanceUsageOut += uRec.Out
		}
	}
	st.Unlock()
	if stanceUsageIn != 100 || stanceUsageOut != 50 {
		t.Errorf("flushed stance usage = (%d, %d), want (100, 50)", stanceUsageIn, stanceUsageOut)
	}

	// Run summary is persisted strictly inside stances-state.json (never polluting state.json).
	loadedSt, err := stance.Load(dir)
	if err != nil {
		t.Fatalf("stance.Load: %v", err)
	}
	if loadedSt.LastRun == nil || loadedSt.LastRun.Day != "2026-12-15" || loadedSt.LastRun.Inserted != 1 {
		t.Errorf("unexpected stances-state LastRun: %+v", loadedSt.LastRun)
	}

	// Under shadow mode, Publish() MUST skip loading stances-state.json.
	st.Lock()
	c.Publish()
	viewsShadow, genShadow := c.StancesSnapshot()
	st.Unlock()
	if len(viewsShadow) != 0 || genShadow != 0 {
		t.Fatalf("shadow Publish StancesSnapshot = (%d, %d), want (0, 0)", len(viewsShadow), genShadow)
	}

	// Under on mode, Publish() loads and memoizes immutable snapshot.
	c.UpdateConfig(func(cf *Config) { cf.StanceLayer = StanceLayerOn })
	st.Lock()
	c.Publish()
	views1, gen1 := c.StancesSnapshot()
	c.Publish()
	views2, gen2 := c.StancesSnapshot()
	st.Unlock()
	if len(views1) != 1 || gen1 == 0 {
		t.Fatalf("on Publish StancesSnapshot = (%d, %d), want (1, >0)", len(views1), gen1)
	}
	if len(views2) != 1 || gen2 != gen1 {
		t.Fatalf("second Publish without file change bumped gen: %d -> %d", gen1, gen2)
	}
}

func TestDailyStancePass_RespectsBackgroundPausedMemoryGuardAndUnitCap(t *testing.T) {
	// Pin runtime memory budget deterministically (320 MiB soft -> 336 MiB stance yield line)
	// so CI GOMEMLIMIT settings cannot perturb the adaptive threshold.
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	cfg := Defaults()
	cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	cfg.StanceLayer = StanceLayerShadow
	c := &Curator{
		St:   st,
		Cfg:  cfg,
		Live: &Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) },
	}
	rt, _ := c.resolveStanceRoute()
	units := []stance.Unit{
		{Source: "docs", Ref: "docs/u1", Day: "2026-12-15", Body: "First unit body.", HasSummaryOrBody: true, SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true},
		{Source: "docs", Ref: "docs/u2", Day: "2026-12-15", Body: "Second unit body.", HasSummaryOrBody: true, SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true},
	}

	// 1) BackgroundPaused yields before calling model.
	c.UpdateConfig(func(cf *Config) { cf.PauseBackground = true })
	c.stancesSnap.memSampler = func() int64 { return 50 }
	fm := &fakeDailyStanceModel{reply: `{"candidates":[]}`}
	rep, err := c.runDailyStancePassUnlocked(context.Background(), "2026-12-15", dir, units, fm, rt, c.Config(), nil)
	if err != nil {
		t.Fatalf("paused pass err: %v", err)
	}
	if !rep.Yielded || fm.calls.Load() != 0 {
		t.Errorf("expected immediate yield under BackgroundPaused: yielded=%v calls=%d", rep.Yielded, fm.calls.Load())
	}

	// 2) MemoryGuard yields when RSS exceeds adaptive stance threshold (340 > 336).
	c.UpdateConfig(func(cf *Config) { cf.PauseBackground = false })
	c.stancesSnap.memSampler = func() int64 { return 340 }
	repMem, err := c.runDailyStancePassUnlocked(context.Background(), "2026-12-15", dir, units, fm, rt, c.Config(), nil)
	if err != nil {
		t.Fatalf("memory yield err: %v", err)
	}
	if !repMem.Yielded || fm.calls.Load() != 0 {
		t.Errorf("expected memory yield above adaptive stance threshold: yielded=%v calls=%d", repMem.Yielded, fm.calls.Load())
	}

	// 3) Stance pass MUST NOT reuse history_lane.memory_yield_mib: even when
	// history_lane sets an explicit low threshold (128 MiB), RSS 300 MiB sits
	// safely below stance's adaptive 336 MiB line and proceeds without yielding.
	c.UpdateConfig(func(cf *Config) { cf.HistoryLane.MemoryYieldMiB = 128 })
	c.stancesSnap.memSampler = func() int64 { return 300 }
	c.stancesSnap.maxUnitsOverride = 1
	repCap, err := c.runDailyStancePassUnlocked(context.Background(), "2026-12-15", dir, units, fm, rt, c.Config(), nil)
	if err != nil {
		t.Fatalf("unit cap err: %v", err)
	}
	if !repCap.Yielded || !strings.HasPrefix(repCap.YieldReason, "unit_cap") || repCap.Attempted != 1 || fm.calls.Load() != 1 {
		t.Errorf("expected unit_cap yield after 1 call (independent of history_lane.memory_yield_mib): yielded=%v reason=%q attempted=%d calls=%d",
			repCap.Yielded, repCap.YieldReason, repCap.Attempted, fm.calls.Load())
	}

	// 4) ENKEEP_STANCE_MEMORY_YIELD_MIB explicitly overrides the stance yield line.
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "260")
	c.stancesSnap.memSampler = func() int64 { return 270 }
	c.stancesSnap.maxUnitsOverride = 0
	fm2 := &fakeDailyStanceModel{reply: `{"candidates":[]}`}
	repEnvYield, err := c.runDailyStancePassUnlocked(context.Background(), "2026-12-15", dir, units, fm2, rt, c.Config(), nil)
	if err != nil {
		t.Fatalf("env override yield err: %v", err)
	}
	if !repEnvYield.Yielded || fm2.calls.Load() != 0 {
		t.Errorf("expected yield under ENKEEP_STANCE_MEMORY_YIELD_MIB=260 with sample 270: yielded=%v calls=%d",
			repEnvYield.Yielded, fm2.calls.Load())
	}
}

func TestBuildStanceUnitsFromAdmitted_SlimsMetaProjection(t *testing.T) {
	u := Unit{
		Ref: "chats/synth-meta-slim",
		Day: "2026-12-15",
		Meta: kbsrc.Meta{
			Kind:                "group",
			Name:                "Architecture Review",
			Title:               "Synthetic Architecture Review",
			Space:               "eng-space",
			Projects:            []string{"atlas-core"},
			People:              []string{"Alex", "Blair", "Casey", "Devon"},
			Aliases:             []string{"arch-review"},
			Attendees:           []string{"Alex", "Blair"},
			Content:             "Large raw content payload that must not be retained on Meta.",
			BodyState:           kbsrc.BodyStateComplete,
			BodyBytes:           1024,
			BodyFetchedAt:       "2026-12-14T10:00:00Z",
			BodySourceUpdatedAt: "2026-12-15T10:00:00Z",
			ModifiedAt:          "2026-12-15T10:00:00Z",
		},
		Lines: []norm.Line{
			{N: 1, Time: "10:00", Speaker: "Alex", Body: "Keep service boundaries explicit."},
		},
		Who: map[int]string{
			1: entry.WhoSelf,
		},
		WhoAuthority: map[int]entry.SpeakerAuthority{
			1: entry.AuthDirectSelfStatement,
		},
	}
	admitted := []triage.Decision{{Chat: u.Ref, Action: triage.Include, Shown: map[int]bool{1: true}}}
	got := buildStanceUnitsFromAdmitted("2026-12-15", admitted, map[string]*Unit{u.Ref: &u}, defaultDailyStanceMaxUnits, nil)
	if len(got) != 1 || got[0].Meta == nil {
		t.Fatalf("expected 1 stance unit with projected meta, got %+v", got)
	}
	pm := got[0].Meta
	if pm.BodyState != kbsrc.BodyStateComplete || pm.BodyBytes != 1024 || pm.BodyFetchedAt != "2026-12-14T10:00:00Z" ||
		pm.BodySourceUpdatedAt != "2026-12-15T10:00:00Z" || pm.ModifiedAt != "2026-12-15T10:00:00Z" {
		t.Errorf("completeness fields not preserved: %+v", pm)
	}
	if len(pm.People) != 0 || len(pm.Aliases) != 0 || len(pm.Attendees) != 0 ||
		pm.Title != "" || pm.Space != "" || pm.Content != "" || len(pm.Projects) != 0 {
		t.Errorf("non-completeness KB metadata should not be retained on stance unit Meta: %+v", pm)
	}
	if !pm.IsStale() {
		t.Errorf("projected meta should preserve IsStale() semantics")
	}
}
