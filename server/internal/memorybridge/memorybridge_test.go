package memorybridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"pgregory.net/rapid"
)

type fakeMemory struct {
	mu            sync.Mutex
	briefCalls    int
	feedbackCalls int
	briefErr      error
	feedbackErr   error
	briefResult   wire.MemoryTensionBriefResult
	feedbackMode  string
	zeroReceipt   bool
	feedback      []wire.MemoryLedgerFeedbackParams
	briefParams   []wire.MemoryTensionBriefParams
}

func (f *fakeMemory) MemoryTensionBrief(_ context.Context, _ string, p wire.MemoryTensionBriefParams) (wire.MemoryTensionBriefResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.briefCalls++
	f.briefParams = append(f.briefParams, p)
	return f.briefResult, f.briefErr
}

func (f *fakeMemory) MemoryLedgerFeedback(_ context.Context, _ string, p wire.MemoryLedgerFeedbackParams) (wire.MemoryLedgerFeedbackResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.feedbackCalls++
	f.feedback = append(f.feedback, p)
	if f.feedbackErr != nil {
		return wire.MemoryLedgerFeedbackResult{}, f.feedbackErr
	}
	mode := f.feedbackMode
	if mode == "" {
		mode = "shadow"
	}
	if f.zeroReceipt {
		return wire.MemoryLedgerFeedbackResult{BatchID: p.BatchID, Mode: "on"}, nil
	}
	return wire.MemoryLedgerFeedbackResult{
		BatchID:  p.BatchID,
		Mode:     mode,
		Accepted: len(p.Events),
	}, nil
}

func (f *fakeMemory) feedbackCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.feedbackCalls
}

func (f *fakeMemory) firstFeedback(t *testing.T) wire.MemoryLedgerFeedbackParams {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.feedback) == 0 {
		t.Fatal("no feedback request")
	}
	return f.feedback[0]
}

type fakeReceipts struct {
	mu        sync.Mutex
	values    map[string]json.RawMessage
	readErr   error
	writeErr  error
	readCalls int
}

func newFakeReceipts() *fakeReceipts {
	return &fakeReceipts{values: map[string]json.RawMessage{}}
}

func (s *fakeReceipts) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readCalls++
	if s.readErr != nil {
		return false, s.readErr
	}
	raw, ok := s.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *fakeReceipts) PutSetting(_ context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		return s.writeErr
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.values[key] = raw
	return nil
}

var testNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func newTestService(mem Memory, store ReceiptStore, opts ...Option) *Service {
	base := []Option{
		WithClock(func() time.Time { return testNow }),
		WithSpaceHidden(func(_ context.Context, space string) bool { return space == "hidden" }),
		WithSourceAuthorizer(func(_ context.Context, _ string, refs []string) bool {
			for _, ref := range refs {
				if ref == "chats/denied" {
					return false
				}
			}
			return true
		}),
	}
	base = append(base, opts...)
	return New(func() Memory { return mem }, store, nil, base...)
}

func testDomain(space string) string {
	switch space {
	case "":
		return "general"
	case "health", "life":
		return space
	default:
		return "work"
	}
}

func readGrant(t *testing.T, space, conversation string) SpaceGrant {
	t.Helper()
	grant, err := AuthorizeRead(nil, space, testDomain(space), conversation, true, true, false, false, false)
	if err != nil {
		t.Fatalf("authorize read: %v", err)
	}
	return grant
}

func testGrant(space, conversation string, private bool) SpaceGrant {
	return SpaceGrant{space: space, domain: testDomain(space), conversationID: conversation, ownerPrivate: private, valid: true}
}

func testDecision(t *testing.T, grant SpaceGrant, resolution string, verified bool) Decision {
	t.Helper()
	quote := ""
	if verified {
		quote = resolution
	}
	d, err := NewDecision(grant, "topic-1", "Keep the release scope", resolution, quote, verified, testNow.Add(-time.Minute))
	if err != nil {
		t.Fatalf("new decision: %v", err)
	}
	return d
}

func stringPointer(s string) *string { return &s }

func TestAuthorizeReadFailClosed(t *testing.T) {
	tests := []struct {
		name         string
		requested    *string
		space        string
		domain       string
		conversation string
		known        bool
		ownerDevice  bool
		guest        bool
		background   bool
		outward      bool
		wantAllowed  bool
		wantPrivate  bool
	}{
		{name: "owner main", space: "", conversation: "conv-main", known: true, ownerDevice: true, wantAllowed: true, wantPrivate: true},
		{name: "matching work space", requested: stringPointer("work"), space: "work", conversation: "conv-1", known: true, ownerDevice: true, wantAllowed: true},
		{name: "life space is private", space: "life", conversation: "conv-1", known: true, ownerDevice: true, wantAllowed: true, wantPrivate: true},
		{name: "outward life is not private", space: "life", conversation: "conv-1", known: true, ownerDevice: true, outward: true, wantAllowed: true},
		{name: "cross space", requested: stringPointer("other"), space: "work", conversation: "conv-1", known: true, ownerDevice: true},
		{name: "unknown space", space: "work", conversation: "conv-1", known: false, ownerDevice: true},
		{name: "answer only", space: "work", conversation: "conv-1", known: true},
		{name: "guest conversation", space: "work", conversation: "conv-1", known: true, ownerDevice: true, guest: true},
		{name: "background conversation", space: "work", conversation: "conv-1", known: true, ownerDevice: true, background: true},
		{name: "missing conversation", space: "work", conversation: " ", known: true, ownerDevice: true},
		{name: "health slug", space: "health", conversation: "conv-1", known: true, ownerDevice: true},
		{name: "health configured domain", space: "work", domain: "health", conversation: "conv-1", known: true, ownerDevice: true},
		{name: "unknown future domain", space: "work", domain: "future-domain", conversation: "conv-1", known: true, ownerDevice: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			domain := tc.domain
			if domain == "" {
				domain = testDomain(tc.space)
			}
			grant, err := AuthorizeRead(tc.requested, tc.space, domain, tc.conversation, tc.known, tc.ownerDevice, tc.guest, tc.background, tc.outward)
			if tc.wantAllowed {
				if err != nil || !grant.valid {
					t.Fatalf("allowed request refused: %v", err)
				}
				if grant.ownerPrivate != tc.wantPrivate {
					t.Fatalf("ownerPrivate=%v, want %v", grant.ownerPrivate, tc.wantPrivate)
				}
				return
			}
			if !errors.Is(err, ErrSpaceDenied) || grant.valid {
				t.Fatalf("refused request returned grant=%+v err=%v", grant, err)
			}
		})
	}
}

func TestAuthorizeSystemSpaceRejectsGuestsAndBackground(t *testing.T) {
	if _, err := AuthorizeSystemSpace("work", "work", "conv-1", true, false, false, false); err != nil {
		t.Fatalf("normal delayed trigger: %v", err)
	}
	for _, tc := range []struct {
		name       string
		guest      bool
		background bool
		space      string
		domain     string
	}{
		{name: "guest", guest: true, space: "work", domain: "work"},
		{name: "background", background: true, space: "work", domain: "work"},
		{name: "health slug", space: "health", domain: "health"},
		{name: "health domain", space: "work", domain: "health"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := AuthorizeSystemSpace(tc.space, tc.domain, "conv-1", true, tc.guest, tc.background, false); !errors.Is(err, ErrSpaceDenied) {
				t.Fatalf("got %v, want ErrSpaceDenied", err)
			}
		})
	}
}

func TestBriefFiltersAndCapsAnalogies(t *testing.T) {
	valid := func(id string) wire.MemoryTensionBriefAnalogy {
		return wire.MemoryTensionBriefAnalogy{FrameID: wire.MemoryFrameID(id), OriginSpace: "work", OriginDomain: "work",
			MismatchRisk: "may not transfer", SourceRefs: []string{"chats/allowed"}}
	}
	mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
		Mode:   "on",
		Status: wire.MemoryTensionBriefStatusOk,
		Analogies: []wire.MemoryTensionBriefAnalogy{
			{FrameID: "hidden-origin", OriginSpace: "hidden", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "denied-ref", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/denied"}},
			{FrameID: "no-ref", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk"},
			{FrameID: "life", OriginSpace: "work", OriginDomain: "life", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "health-domain", OriginSpace: "work", OriginDomain: "health", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "missing-risk", OriginSpace: "work", OriginDomain: "work", SourceRefs: []string{"chats/allowed"}},
			valid("keep-1"), valid("keep-2"), valid("keep-3"),
		},
	}}
	svc := newTestService(mem, newFakeReceipts())
	grant := readGrant(t, "work", "conv-1")
	result, status, err := svc.Brief(context.Background(), grant, "Should we keep the current release scope?")
	if err != nil || status != BriefOK {
		t.Fatalf("brief status=%q err=%v", status, err)
	}
	if len(result.Analogies) != 2 || result.Analogies[0].FrameID != "keep-1" || result.Analogies[1].FrameID != "keep-2" {
		t.Fatalf("unexpected capped/filtered analogies: %+v", result.Analogies)
	}
	params := mem.briefParams[0]
	if params.Space != "work" || string(params.SessionID) != "conv-1" || params.Domain != wire.MemoryBriefDomainWork || params.IsOwnerPrivateSpace {
		t.Fatalf("unexpected request coordinates: %+v", params)
	}
}

func TestBriefWithoutSourceAuthorizerDowngradesToNoAnalogy(t *testing.T) {
	mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
		Mode:   "on",
		Status: wire.MemoryTensionBriefStatusOk,
		Analogies: []wire.MemoryTensionBriefAnalogy{
			{FrameID: "unknown-scheme", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"opaque-handle"}},
		},
	}}
	svc := newTestService(mem, newFakeReceipts(), WithSourceAuthorizer(nil))
	result, status, err := svc.Brief(context.Background(), readGrant(t, "work", "conv-1"), "current question")
	if err != nil || status != BriefOK {
		t.Fatalf("status=%q err=%v", status, err)
	}
	if len(result.Analogies) != 0 || result.Status != wire.MemoryTensionBriefStatusNoAnalogy || result.Bytes == 0 {
		t.Fatalf("unverified result was not downgraded: %+v", result)
	}
}

func TestBriefLifeVisibilityFollowsPrivateSpace(t *testing.T) {
	analogies := []wire.MemoryTensionBriefAnalogy{
		{FrameID: "life", OriginSpace: "work", OriginDomain: "life", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
		{FrameID: "work", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
	}
	mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{Mode: "on", Status: wire.MemoryTensionBriefStatusOk, Analogies: analogies}}
	svc := newTestService(mem, newFakeReceipts())
	result, _, err := svc.Brief(context.Background(), testGrant("work", "conv-1", false), "current question")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Analogies) != 1 || result.Analogies[0].FrameID != "work" {
		t.Fatalf("life entry leaked into a named work space: %+v", result.Analogies)
	}

	privateMem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{Mode: "on", Status: wire.MemoryTensionBriefStatusOk, Analogies: analogies}}
	privateSvc := newTestService(privateMem, newFakeReceipts())
	privateResult, _, err := privateSvc.Brief(context.Background(), readGrant(t, "", "conv-main"), "current question")
	if err != nil {
		t.Fatal(err)
	}
	if len(privateResult.Analogies) != 2 {
		t.Fatalf("private main lost an authorized life analogy: %+v", privateResult.Analogies)
	}
}

func TestBriefPropagatesCallerScene(t *testing.T) {
	cases := []struct {
		name      string
		space     string
		domain    string
		outward   bool
		wantScene wire.MemoryCallerScene
		wantPriv  bool
	}{
		{name: "main conversation", space: "", domain: "", outward: false, wantScene: wire.MemoryCallerSceneOwnerMain, wantPriv: true},
		{name: "owner private life space", space: "life-space", domain: "life", outward: false, wantScene: wire.MemoryCallerSceneOwnerPrivateSpace, wantPriv: true},
		{name: "named work space", space: "team-ops", domain: "work", outward: false, wantScene: wire.MemoryCallerSceneWorkSpace, wantPriv: false},
		{name: "outward main fails closed to outward", space: "", domain: "", outward: true, wantScene: wire.MemoryCallerSceneOutward, wantPriv: false},
		{name: "outward life space fails closed to outward", space: "life-space", domain: "life", outward: true, wantScene: wire.MemoryCallerSceneOutward, wantPriv: false},
		{name: "outward work space uses outward", space: "team-ops", domain: "work", outward: true, wantScene: wire.MemoryCallerSceneOutward, wantPriv: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{Mode: "on", Status: wire.MemoryTensionBriefStatusNoAnalogy}}
			svc := newTestService(mem, newFakeReceipts())
			grant, err := AuthorizeRead(nil, tc.space, tc.domain, "conv-scene", true, true, false, false, tc.outward)
			if err != nil {
				t.Fatalf("AuthorizeRead: %v", err)
			}
			if _, status, err := svc.Brief(context.Background(), grant, "Should we expand the release window?"); err != nil || status != BriefOK {
				t.Fatalf("Brief status=%q err=%v", status, err)
			}
			if len(mem.briefParams) != 1 {
				t.Fatalf("brief calls = %d, want 1", len(mem.briefParams))
			}
			got := mem.briefParams[0]
			if got.CallerScene != tc.wantScene || got.IsOwnerPrivateSpace != tc.wantPriv {
				t.Fatalf("Brief params caller_scene=%q is_owner_private_space=%v, want %q / %v",
					got.CallerScene, got.IsOwnerPrivateSpace, tc.wantScene, tc.wantPriv)
			}
		})
	}

	// A raw grant without a valid caller scene fails closed to work_space (never empty).
	mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{Mode: "on", Status: wire.MemoryTensionBriefStatusNoAnalogy}}
	svc := newTestService(mem, newFakeReceipts())
	if _, status, err := svc.Brief(context.Background(), testGrant("team-ops", "conv-raw", false), "Should we expand the release window?"); err != nil || status != BriefOK {
		t.Fatalf("raw grant Brief status=%q err=%v", status, err)
	}
	if len(mem.briefParams) != 1 || mem.briefParams[0].CallerScene != wire.MemoryCallerSceneWorkSpace {
		t.Fatalf("raw grant caller_scene = %+v, want work_space", mem.briefParams)
	}
}

func TestBriefRejectsUnknownAndNonOKStatus(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     wire.MemoryTensionBriefStatus
		wantStatus string
	}{
		{name: "unknown future", status: "future-status", wantStatus: BriefDegraded},
		{name: "no analogy", status: wire.MemoryTensionBriefStatusNoAnalogy, wantStatus: BriefOK},
		{name: "shadow empty", status: wire.MemoryTensionBriefStatusShadowEmpty, wantStatus: BriefOK},
		{name: "degraded", status: wire.MemoryTensionBriefStatusDegraded, wantStatus: BriefOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
				Mode: "on", Status: tc.status,
				Analogies: []wire.MemoryTensionBriefAnalogy{{FrameID: "must-not-render", OriginSpace: "work", OriginDomain: "work",
					MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}}},
			}}
			svc := newTestService(mem, newFakeReceipts())
			result, status, err := svc.Brief(context.Background(), readGrant(t, "work", "conv-1"), "current question")
			if err != nil || status != tc.wantStatus {
				t.Fatalf("status=%q err=%v", status, err)
			}
			if len(result.Analogies) != 0 || result.Bytes == 0 {
				t.Fatalf("non-ok status kept analogies or stale bytes: %+v", result)
			}
		})
	}
}

func TestBriefDowngradeAndModeCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		mode       string
		wantStatus string
		wantCalls  int
	}{
		{name: "missing provider", err: extmgr.ErrMemoryProviderMissing, wantStatus: BriefDisabled, wantCalls: 1},
		{name: "undeclared", err: extmgr.ErrMemoryMethodUndeclared, wantStatus: BriefDisabled, wantCalls: 1},
		{name: "unknown method", err: extmgr.ErrMemoryMethodUnknown, wantStatus: BriefDisabled, wantCalls: 1},
		{name: "timeout", err: errors.New("deadline exceeded"), wantStatus: BriefDegraded, wantCalls: 1},
		{name: "off", mode: "off", wantStatus: BriefDisabled, wantCalls: 1},
		{name: "unknown future mode", mode: "future-mode", wantStatus: BriefDegraded, wantCalls: 1},
		{name: "shadow", mode: "shadow", wantStatus: BriefOK, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := &fakeMemory{briefErr: tc.err, briefResult: wire.MemoryTensionBriefResult{
				Mode:      tc.mode,
				Status:    wire.MemoryTensionBriefStatusOk,
				Analogies: []wire.MemoryTensionBriefAnalogy{{FrameID: "a", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}}},
			}}
			svc := newTestService(mem, newFakeReceipts())
			result, status, err := svc.Brief(context.Background(), readGrant(t, "work", "conv-1"), "current question")
			if err != nil || status != tc.wantStatus {
				t.Fatalf("status=%q err=%v, want %q", status, err, tc.wantStatus)
			}
			if mem.briefCalls != tc.wantCalls {
				t.Fatalf("calls=%d want %d", mem.briefCalls, tc.wantCalls)
			}
			if status != BriefOK && len(result.Analogies) != 0 {
				t.Fatalf("non-OK mode kept analogies: %+v", result.Analogies)
			}
		})
	}
}

func TestBriefDeniesHiddenHealthAndShortFork(t *testing.T) {
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	if _, _, err := svc.Brief(context.Background(), readGrant(t, "hidden", "conv-1"), "current question"); !errors.Is(err, ErrSpaceDenied) {
		t.Fatalf("hidden space err=%v", err)
	}
	if _, _, err := svc.Brief(context.Background(), testGrant("health", "conv-1", true), "current question"); !errors.Is(err, ErrSpaceDenied) {
		t.Fatalf("health space err=%v", err)
	}
	if _, _, err := svc.Brief(context.Background(), readGrant(t, "work", "conv-1"), "ok"); !errors.Is(err, ErrInvalidFork) {
		t.Fatalf("short fork err=%v", err)
	}
	if mem.briefCalls != 0 {
		t.Fatalf("provider called for refused requests: %d", mem.briefCalls)
	}
}

func TestFeedbackReplayIsIdempotentAcrossServiceRestart(t *testing.T) {
	mem := &fakeMemory{}
	store := newFakeReceipts()
	svc := newTestService(mem, store)
	grant := readGrant(t, "work", "conv-1")
	decision := testDecision(t, grant, "Ship the smaller patch.", false)

	sent, replayed, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision})
	if err != nil || sent != 1 || replayed != 0 {
		t.Fatalf("first record sent=%d replayed=%d err=%v", sent, replayed, err)
	}
	first := mem.firstFeedback(t)
	if first.Trigger != wire.MemoryFeedbackTrigger(TriggerTopicClose) || len(first.Events) != 1 {
		t.Fatalf("unexpected first batch: %+v", first)
	}
	if first.Auth.HubVerified || first.Auth.ActorRole != wire.MemoryFeedbackActorRoleAssistant {
		t.Fatalf("unverified decision claimed owner provenance: %+v", first.Auth)
	}
	event := first.Events[0]
	if event.EventType != wire.MemoryFeedbackEventTypeConfirmedDecision || event.OriginSpace != "work" ||
		len(event.IdempotencyKey) < 16 || event.ConfirmedDecision.Proposition != "Ship the smaller patch." {
		t.Fatalf("unexpected event: %+v", event)
	}

	sent, replayed, err = svc.Record(context.Background(), TriggerTopicClose, []Decision{decision})
	if err != nil || sent != 0 || replayed != 1 || mem.feedbackCount() != 1 {
		t.Fatalf("replay sent=%d replayed=%d calls=%d err=%v", sent, replayed, mem.feedbackCount(), err)
	}

	restarted := newTestService(mem, store)
	sent, replayed, err = restarted.Record(context.Background(), TriggerPreCompact, []Decision{decision})
	if err != nil || sent != 0 || replayed != 1 || mem.feedbackCount() != 1 {
		t.Fatalf("restart replay sent=%d replayed=%d calls=%d err=%v", sent, replayed, mem.feedbackCount(), err)
	}

	changed := testDecision(t, grant, "Ship the larger patch with a feature flag.", false)
	sent, replayed, err = restarted.Record(context.Background(), TriggerTopicClose, []Decision{changed})
	if err != nil || sent != 1 || replayed != 0 {
		t.Fatalf("changed conclusion sent=%d replayed=%d err=%v", sent, replayed, err)
	}
	second := mem.feedback[1]
	if second.Events[0].IdempotencyKey == event.IdempotencyKey || second.BatchID == first.BatchID {
		t.Fatalf("changed conclusion reused identity: first=%+v second=%+v", first, second)
	}
}

func TestRecordDeduplicatesRepeatedDecisionInOneBatch(t *testing.T) {
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "One event per conclusion.", false)
	sent, replayed, err := svc.Record(context.Background(), TriggerPreCompact, []Decision{decision, decision})
	if err != nil || sent != 1 || replayed != 1 {
		t.Fatalf("sent=%d replayed=%d err=%v", sent, replayed, err)
	}
	if len(mem.firstFeedback(t).Events) != 1 {
		t.Fatalf("duplicate event was sent in one batch")
	}
}

func TestRecordOnlyAllowsDelayedTriggers(t *testing.T) {
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "Resolve the release question.", false)
	if _, _, err := svc.Record(context.Background(), "explicit_confirm", []Decision{decision}); !errors.Is(err, ErrInvalidTrigger) {
		t.Fatalf("explicit_confirm err=%v", err)
	}
	if _, _, err := svc.Record(context.Background(), TriggerPreCompact, []Decision{decision}); err != nil {
		t.Fatalf("pre_compact: %v", err)
	}
	if got := mem.firstFeedback(t).Trigger; got != wire.MemoryFeedbackTrigger(TriggerPreCompact) {
		t.Fatalf("trigger=%q", got)
	}
}

func TestVerifiedOwnerFeedbackRequiresQuote(t *testing.T) {
	grant := readGrant(t, "work", "conv-1")
	if _, err := NewDecision(grant, "topic-1", " \n\t ", "resolution", "", false, testNow); !errors.Is(err, ErrInvalidDecision) {
		t.Fatalf("blank normalized title err=%v", err)
	}
	if _, err := NewDecision(grant, "topic-1", "title", "resolution", "", true, testNow); !errors.Is(err, ErrOwnerQuoteRequired) {
		t.Fatalf("missing quote err=%v", err)
	}
	if _, err := NewDecision(grant, "topic-1", "title", "resolution", " \n\t ", true, testNow); !errors.Is(err, ErrOwnerQuoteRequired) {
		t.Fatalf("blank normalized quote err=%v", err)
	}
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	decision := testDecision(t, grant, "Owner chose the smaller patch.", true)
	if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); err != nil {
		t.Fatal(err)
	}
	params := mem.firstFeedback(t)
	if !params.Auth.HubVerified || params.Auth.ActorRole != wire.MemoryFeedbackActorRoleOwner ||
		params.Auth.OriginType != wire.MemoryFeedbackOriginTypeDirectUserTurn || params.Events[0].OwnerQuote == "" {
		t.Fatalf("verified provenance not carried: %+v %+v", params.Auth, params.Events[0])
	}
}

func TestZeroReceiptIsNotCompletion(t *testing.T) {
	mem := &fakeMemory{zeroReceipt: true}
	svc := newTestService(mem, newFakeReceipts())
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "A valid conclusion.", false)
	if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); !errors.Is(err, extmgr.ErrMemoryResponseInvalid) {
		t.Fatalf("zero receipt err=%v", err)
	}
	if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); !errors.Is(err, extmgr.ErrMemoryResponseInvalid) {
		t.Fatalf("retry did not run after zero receipt: %v", err)
	}
	if mem.feedbackCount() != 2 {
		t.Fatalf("calls=%d, want a retry after the invalid receipt", mem.feedbackCount())
	}
}

func TestSessionGateIsPerConversationAndCancelable(t *testing.T) {
	svc := newTestService(&fakeMemory{}, newFakeReceipts())
	releaseOne, err := svc.acquireSession(context.Background(), "conv-1")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOne()
	releaseTwo, err := svc.acquireSession(context.Background(), "conv-2")
	if err != nil {
		t.Fatalf("unrelated conversation blocked: %v", err)
	}
	releaseTwo()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.acquireSession(ctx, "conv-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait err=%v", err)
	}
}

func TestProviderFailureRetriesSameBatchAndEventKeys(t *testing.T) {
	mem := &fakeMemory{feedbackErr: errors.New("deadline exceeded")}
	store := newFakeReceipts()
	svc := newTestService(mem, store)
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "Retry the same conclusion.", false)
	if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); err == nil {
		t.Fatal("expected provider error")
	}
	first := mem.firstFeedback(t)
	mem.mu.Lock()
	mem.feedbackErr = nil
	mem.mu.Unlock()
	sent, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision})
	if err != nil || sent != 1 {
		t.Fatalf("retry sent=%d err=%v", sent, err)
	}
	second := mem.feedback[1]
	if second.BatchID != first.BatchID || second.Events[0].IdempotencyKey != first.Events[0].IdempotencyKey {
		t.Fatalf("retry changed identity: first=%s/%s second=%s/%s",
			first.BatchID, first.Events[0].IdempotencyKey, second.BatchID, second.Events[0].IdempotencyKey)
	}
}

func TestUndeclaredProviderAndOffModeAreSilentAndCompatible(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		mode string
	}{
		{name: "undeclared", err: extmgr.ErrMemoryMethodUndeclared},
		{name: "unknown", err: extmgr.ErrMemoryMethodUnknown},
		{name: "missing", err: extmgr.ErrMemoryProviderMissing},
		{name: "off", mode: "off"},
		{name: "future mode", mode: "future"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := &fakeMemory{feedbackErr: tc.err, feedbackMode: tc.mode}
			svc := newTestService(mem, newFakeReceipts())
			decision := testDecision(t, readGrant(t, "work", "conv-1"), "Compatibility conclusion.", false)
			if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); err != nil {
				t.Fatalf("silent downgrade returned error: %v", err)
			}
		})
	}
}

func TestReceiptReadFailureStopsBeforeProviderCall(t *testing.T) {
	mem := &fakeMemory{}
	store := newFakeReceipts()
	store.readErr = errors.New("database unavailable")
	svc := newTestService(mem, store)
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "Do not dispatch without an audit read.", false)
	if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("err=%v, want ErrAuditUnavailable", err)
	}
	if mem.feedbackCount() != 0 {
		t.Fatalf("provider called %d times without receipt read", mem.feedbackCount())
	}
}

func TestRecordSkipsHiddenAndHealthSpaces(t *testing.T) {
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	for _, grant := range []SpaceGrant{
		readGrant(t, "hidden", "conv-1"),
		testGrant("health", "conv-1", true),
		testGrant("life", "conv-1", false),
	} {
		decision := testDecision(t, grant, "A conclusion that must not leave this space.", false)
		if _, _, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision}); err != nil {
			t.Fatalf("skip must be silent: %v", err)
		}
	}
	if mem.feedbackCount() != 0 {
		t.Fatalf("provider called for blocked spaces: %d", mem.feedbackCount())
	}
}

func TestConcurrentReplayDispatchesOnce(t *testing.T) {
	mem := &fakeMemory{}
	svc := newTestService(mem, newFakeReceipts())
	decision := testDecision(t, readGrant(t, "work", "conv-1"), "Only one concurrent dispatch.", false)
	const callers = 12
	start := make(chan struct{})
	results := make(chan struct {
		sent, replayed int
		err            error
	}, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			sent, replayed, err := svc.Record(context.Background(), TriggerTopicClose, []Decision{decision})
			results <- struct {
				sent     int
				replayed int
				err      error
			}{sent, replayed, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	sent, replayed := 0, 0
	for result := range results {
		if result.err != nil {
			t.Errorf("concurrent record: %v", result.err)
		}
		sent += result.sent
		replayed += result.replayed
	}
	if mem.feedbackCount() != 1 || sent != 1 || replayed != callers-1 {
		t.Fatalf("calls=%d sent=%d replayed=%d", mem.feedbackCount(), sent, replayed)
	}
}

func TestBriefFailsClosedOnUnknownPaddedAndExplicitLifeOrigins(t *testing.T) {
	mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
		Mode:   "on",
		Status: wire.MemoryTensionBriefStatusOk,
		Analogies: []wire.MemoryTensionBriefAnalogy{
			{FrameID: "padded-life-domain", OriginSpace: "work", OriginDomain: " life ", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "explicit-life-space", OriginSpace: "life", OriginDomain: "life", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "unknown-domain", OriginSpace: "work", OriginDomain: "medical", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "life-personal-only", OriginSpace: "space-diary", OriginDomain: "work", LifePersonalOnly: true, MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "padded-hidden-space", OriginSpace: "hidden ", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "unset-life-slug-defaults-work", OriginSpace: "life", OriginDomain: "", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
			{FrameID: "valid-work", OriginSpace: "work", OriginDomain: "work", MismatchRisk: "risk", SourceRefs: []string{"chats/allowed"}},
		},
	}}
	svc := newTestService(mem, newFakeReceipts())
	result, status, err := svc.Brief(context.Background(), readGrant(t, "work", "conv-1"), "Should we cut scope for the release?")
	if err != nil || status != BriefOK {
		t.Fatalf("Brief status=%q err=%v", status, err)
	}
	if len(result.Analogies) != 2 || result.Analogies[0].FrameID != "unset-life-slug-defaults-work" || result.Analogies[1].FrameID != "valid-work" {
		t.Fatalf("unexpected analogies survived non-private gate: %+v", result.Analogies)
	}

	// Unset "LIFE" / "life-space" slugs default to "work" (non-private), while explicit domain "life" is ownerPrivate.
	unsetGrant, err := AuthorizeRead(nil, "LIFE", "", "conv-life-unset", true, true, false, false, false)
	if err != nil || !unsetGrant.valid || unsetGrant.domain != "work" || unsetGrant.ownerPrivate {
		t.Fatalf("AuthorizeRead(LIFE, '') = (%+v, %v), want valid work non-private grant", unsetGrant, err)
	}
	explicitGrant, err := AuthorizeRead(nil, "life-space", "life", "conv-life-explicit", true, true, false, false, false)
	if err != nil || !explicitGrant.valid || explicitGrant.domain != "life" || !explicitGrant.ownerPrivate {
		t.Fatalf("AuthorizeRead(life-space, 'life') = (%+v, %v), want valid life private grant", explicitGrant, err)
	}
}

func TestBriefOriginDomainAndSpaceBoundaryRapid(t *testing.T) {
	spaceChoices := []string{"", "work", "life", "LIFE", "health", "HEALTH", "hidden", " hidden", "hidden ", " work "}
	domainChoices := []string{"", "general", "work", "life", "LIFE", " life ", "health", " health ", "medical", "finance", "future"}
	rapid.Check(t, func(rt *rapid.T) {
		grantSpace := rapid.SampledFrom([]string{"", "work", "life", "life-space"}).Draw(rt, "grant_space")
		grantDomain := rapid.SampledFrom([]string{"", "work", "life"}).Draw(rt, "grant_domain")
		outward := rapid.Bool().Draw(rt, "outward")
		grant, err := AuthorizeRead(nil, grantSpace, grantDomain, "conv-rapid", true, true, false, false, outward)
		if err != nil {
			rt.Fatalf("AuthorizeRead(%q, %q, outward=%v): %v", grantSpace, grantDomain, outward, err)
		}

		n := rapid.IntRange(1, 6).Draw(rt, "n_analogies")
		analogies := make([]wire.MemoryTensionBriefAnalogy, n)
		for i := range n {
			analogies[i] = wire.MemoryTensionBriefAnalogy{
				FrameID:          wire.MemoryFrameID(string(rune('a' + i))),
				OriginSpace:      rapid.SampledFrom(spaceChoices).Draw(rt, "origin_space"),
				OriginDomain:     rapid.SampledFrom(domainChoices).Draw(rt, "origin_domain"),
				LifePersonalOnly: rapid.Bool().Draw(rt, "life_personal_only"),
				MismatchRisk:     "mismatch risk",
				SourceRefs:       []string{"chats/allowed"},
			}
		}
		mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
			Mode:      "on",
			Status:    wire.MemoryTensionBriefStatusOk,
			Analogies: analogies,
		}}
		svc := newTestService(mem, newFakeReceipts())
		result, status, err := svc.Brief(context.Background(), grant, "Should we split this work?")
		if err != nil || status != BriefOK {
			rt.Fatalf("Brief status=%q err=%v", status, err)
		}
		if len(result.Analogies) > briefAnalogyMost {
			rt.Fatalf("Brief returned %d analogies, exceeds cap %d", len(result.Analogies), briefAnalogyMost)
		}
		for _, kept := range result.Analogies {
			if kept.OriginSpace != strings.TrimSpace(kept.OriginSpace) {
				rt.Fatalf("Brief kept whitespace-padded origin space: %+v", kept)
			}
			if strings.EqualFold(kept.OriginSpace, "hidden") || strings.EqualFold(kept.OriginSpace, "health") {
				rt.Fatalf("Brief leaked blocked/hidden origin space: %+v", kept)
			}
			d := strings.ToLower(strings.TrimSpace(kept.OriginDomain))
			if d != "" && d != "general" && d != "work" && d != "life" {
				rt.Fatalf("Brief leaked unknown/blocked origin domain: %+v", kept)
			}
			isLife := kept.LifePersonalOnly || d == "life"
			if isLife && !grant.ownerPrivate {
				rt.Fatalf("Brief leaked life analogy into non-private grant (space=%q domain=%q outward=%v): %+v", grantSpace, grantDomain, outward, kept)
			}
		}
	})
}

func TestOneLineAndClipBytesInvalidUTF8PreservesCJK(t *testing.T) {
	grant := readGrant(t, "work", "conv-utf8")

	t.Run("long invalid UTF-8 CJK preserves text in helpers, NewDecision, and Brief", func(t *testing.T) {
		longInput := "\xff" + strings.Repeat("决定保留方案A ", 30)
		if len(longInput) <= 240 {
			t.Fatalf("test input too short: %d", len(longInput))
		}

		for _, tc := range []struct {
			name string
			got  string
		}{
			{name: "oneLine", got: oneLine(longInput, 240)},
			{name: "clipBytes", got: clipBytes(longInput, 240)},
		} {
			if !utf8.ValidString(tc.got) {
				t.Fatalf("%s returned invalid UTF-8: %x", tc.name, tc.got)
			}
			if len(tc.got) == 0 || len(tc.got) > 240 {
				t.Fatalf("%s length=%d, want (0, 240]", tc.name, len(tc.got))
			}
			if !strings.HasPrefix(tc.got, "决定保留方案A") {
				t.Fatalf("%s=%q, want prefix %q", tc.name, tc.got, "决定保留方案A")
			}
		}

		dec, err := NewDecision(grant, "topic-utf8", "保留方案A标题", longInput, longInput, true, testNow)
		if err != nil {
			t.Fatalf("NewDecision failed on CJK with isolated invalid byte: %v", err)
		}
		prop := dec.proposition()
		if !utf8.ValidString(prop) || len(prop) == 0 || len(prop) > 240 || !strings.HasPrefix(prop, "决定保留方案A") {
			t.Fatalf("unexpected proposition=%q (valid=%v, len=%d)", prop, utf8.ValidString(prop), len(prop))
		}

		mem := &fakeMemory{briefResult: wire.MemoryTensionBriefResult{
			Mode:   "on",
			Status: wire.MemoryTensionBriefStatusNoAnalogy,
		}}
		svc := newTestService(mem, newFakeReceipts())
		if _, status, err := svc.Brief(context.Background(), grant, longInput); err != nil || status != BriefOK {
			t.Fatalf("Brief status=%q err=%v", status, err)
		}
		if len(mem.briefParams) != 1 {
			t.Fatalf("brief calls=%d, want 1", len(mem.briefParams))
		}
		fork := mem.briefParams[0].CurrentFork
		if !utf8.ValidString(fork) || len(fork) == 0 || len(fork) > briefMaxForkBytes || !strings.HasPrefix(fork, "决定保留方案A") {
			t.Fatalf("unexpected CurrentFork=%q (valid=%v, len=%d)", fork, utf8.ValidString(fork), len(fork))
		}
	})

	t.Run("short invalid UTF-8 strips invalid bytes without replacement", func(t *testing.T) {
		shortInput := "\xff决定方案\xfe"
		if len(shortInput) > 240 {
			t.Fatalf("test input unexpectedly > 240: %d", len(shortInput))
		}
		for _, tc := range []struct {
			name string
			got  string
		}{
			{name: "oneLine", got: oneLine(shortInput, 240)},
			{name: "clipBytes", got: clipBytes(shortInput, 240)},
		} {
			if !utf8.ValidString(tc.got) {
				t.Fatalf("%s returned invalid UTF-8: %x", tc.name, tc.got)
			}
			if tc.got != "决定方案" {
				t.Fatalf("%s=%q (%x), want %q", tc.name, tc.got, tc.got, "决定方案")
			}
		}
	})

	t.Run("pure invalid UTF-8 collapses to empty and fails validation", func(t *testing.T) {
		pureInvalid := "\xff\xfe"
		if got := oneLine(pureInvalid, 240); got != "" {
			t.Fatalf("oneLine(%x)=%q, want empty", pureInvalid, got)
		}
		if got := clipBytes(pureInvalid, 240); got != "" {
			t.Fatalf("clipBytes(%x)=%q, want empty", pureInvalid, got)
		}
		if _, err := NewDecision(grant, "topic-invalid", "有效标题", pureInvalid, "", false, testNow); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("NewDecision(resolution=%x) err=%v, want ErrInvalidDecision", pureInvalid, err)
		}
		if _, err := NewDecision(grant, "topic-invalid", pureInvalid, "有效结论", "", false, testNow); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("NewDecision(title=%x) err=%v, want ErrInvalidDecision", pureInvalid, err)
		}

		mem := &fakeMemory{}
		svc := newTestService(mem, newFakeReceipts())
		if _, _, err := svc.Brief(context.Background(), grant, pureInvalid); !errors.Is(err, ErrInvalidFork) {
			t.Fatalf("Brief(fork=%x) err=%v, want ErrInvalidFork", pureInvalid, err)
		}
		if mem.briefCalls != 0 {
			t.Fatalf("provider called %d times for pure invalid fork", mem.briefCalls)
		}
	})

	t.Run("3-byte CJK and 4-byte emoji boundary cuts never produce partial runes", func(t *testing.T) {
		cases := []struct {
			name     string
			input    string
			maxBytes int
			want     string
		}{
			{name: "zero maxBytes", input: "决定", maxBytes: 0, want: ""},
			{name: "negative maxBytes", input: "决定", maxBytes: -1, want: ""},
			{name: "3-byte CJK cut inside first rune", input: "决定方案", maxBytes: 2, want: ""},
			{name: "3-byte CJK exact first rune", input: "决定方案", maxBytes: 3, want: "决"},
			{name: "3-byte CJK cut inside second rune", input: "决定方案", maxBytes: 5, want: "决"},
			{name: "3-byte CJK exact two runes", input: "决定方案", maxBytes: 6, want: "决定"},
			{name: "3-byte CJK trims trailing space after cut", input: "决定 方案", maxBytes: 8, want: "决定"},
			{name: "4-byte emoji cut inside first rune", input: "🚀🔥🎯决定", maxBytes: 3, want: ""},
			{name: "4-byte emoji exact first rune", input: "🚀🔥🎯决定", maxBytes: 4, want: "🚀"},
			{name: "4-byte emoji cut inside second rune", input: "🚀🔥🎯决定", maxBytes: 7, want: "🚀"},
			{name: "4-byte emoji exact two runes", input: "🚀🔥🎯决定", maxBytes: 8, want: "🚀🔥"},
			{name: "4-byte emoji plus CJK cut inside CJK", input: "🚀🔥🎯决定", maxBytes: 14, want: "🚀🔥🎯"},
			{name: "4-byte emoji plus CJK exact rune", input: "🚀🔥🎯决定", maxBytes: 15, want: "🚀🔥🎯决"},
			{name: "mixed invalid byte and 4-byte emoji boundary", input: "\xff🚀\xfe🔥决定方案", maxBytes: 10, want: "🚀🔥"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				for _, fn := range []struct {
					name string
					call func(string, int) string
				}{
					{name: "clipBytes", call: clipBytes},
					{name: "oneLine", call: oneLine},
				} {
					got := fn.call(tc.input, tc.maxBytes)
					if !utf8.ValidString(got) {
						t.Fatalf("%s(%q, %d) returned invalid UTF-8: %x", fn.name, tc.input, tc.maxBytes, got)
					}
					if tc.maxBytes >= 0 && len(got) > tc.maxBytes {
						t.Fatalf("%s(%q, %d) len=%d > maxBytes", fn.name, tc.input, tc.maxBytes, len(got))
					}
					if strings.ContainsRune(got, utf8.RuneError) {
						t.Fatalf("%s(%q, %d) contains replacement char: %q", fn.name, tc.input, tc.maxBytes, got)
					}
					if got != tc.want {
						t.Fatalf("%s(%q, %d)=%q, want %q", fn.name, tc.input, tc.maxBytes, got, tc.want)
					}
				}
			})
		}
	})
}

var benchmarkClipBytesSink string

func BenchmarkClipBytes(b *testing.B) {
	cases := []struct {
		name     string
		input    string
		maxBytes int
	}{
		{name: "valid_short_cjk", input: "决定保留方案A并继续观察", maxBytes: 240},
		{name: "valid_long_cjk", input: strings.Repeat("决定保留方案A ", 30), maxBytes: 240},
		{name: "invalid_prefix_long_cjk", input: "\xff" + strings.Repeat("决定保留方案A ", 30), maxBytes: 240},
		{name: "invalid_mixed_cjk_emoji", input: "\xff决定方案\xfe🚀🔥🎯" + strings.Repeat("保留方案A ", 25), maxBytes: 240},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				benchmarkClipBytesSink = clipBytes(tc.input, tc.maxBytes)
			}
		})
	}
}
