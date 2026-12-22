package rulebook

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type mockHub struct {
	mu           sync.Mutex
	configs      []Config
	entries      []hubapi.LedgerEntry
	nextID       int
	listCalls    int
	rbCalls      int
	writeCalls   int
	withdrawCall int
	rbErr        error
	listErr      error
	writeErr     func(attempt int, req hubapi.LedgerWriteRequest) error
	withdrawErr  func(attempt int, req hubapi.LedgerWithdrawRequest) error
}

func newMockHub(cfg Config, initial ...hubapi.LedgerEntry) *mockHub {
	return &mockHub{
		configs: []Config{cfg},
		entries: cloneEntries(initial),
		nextID:  len(initial) + 1,
	}
}

func (m *mockHub) Rulebooks(context.Context) ([]Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rbCalls++
	if m.rbErr != nil {
		return nil, m.rbErr
	}
	return cloneConfigs(m.configs), nil
}

func (m *mockHub) LedgerRaw(_ context.Context, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls++
	if m.listErr != nil {
		return nil, m.listErr
	}
	replaced := map[string]bool{}
	for _, e := range m.entries {
		if e.Supersedes != "" && e.Status != "wrong" {
			replaced[e.Supersedes] = true
		}
	}
	var out []hubapi.LedgerEntry
	for _, e := range m.entries {
		if q.Type != "" && e.Type != q.Type {
			continue
		}
		if q.Tag != "" && !slices.Contains(e.Tags, q.Tag) {
			continue
		}
		cp := cloneEntry(e)
		if replaced[cp.ID] && cp.Status == "active" {
			cp.Status = "superseded"
		}
		if q.Status == "active" && cp.Status != "active" {
			continue
		}
		out = append(out, cp)
	}
	return out, nil
}

func (m *mockHub) WriteEntry(_ context.Context, req hubapi.LedgerWriteRequest) (hubapi.LedgerWriteResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writeCalls++
	if m.writeErr != nil {
		if err := m.writeErr(m.writeCalls, req); err != nil {
			return hubapi.LedgerWriteResult{}, err
		}
	}
	e := cloneEntry(req.Entry)
	e.ID = fmt.Sprintf("e-%d", m.nextID)
	m.nextID++
	if e.Status == "" {
		e.Status = "active"
	}
	if e.At.IsZero() {
		e.At = time.Date(2026, 12, 1, 10, 0, m.nextID, 0, time.UTC)
	}
	m.entries = append(m.entries, e)
	// Simulate Hub retiring any consolidated replace_ids in the same transaction.
	for _, rid := range req.ReplaceIDs {
		term := hubapi.LedgerEntry{
			ID:         fmt.Sprintf("e-%d", m.nextID),
			Type:       "rule",
			Text:       "consolidated into " + e.ID,
			Supersedes: rid,
			Status:     "superseded",
			At:         e.At,
			Tags:       slices.Clone(e.Tags),
			Rule:       &hubapi.LedgerRule{Rulebook: e.Rule.Rulebook, Key: e.Rule.Key, Group: e.Rule.Group, SupersedeNote: "consolidated into " + e.ID},
		}
		m.nextID++
		m.entries = append(m.entries, term)
	}
	return hubapi.LedgerWriteResult{Entry: e, ID: e.ID, HeadID: e.ID, ReplacedIDs: req.ReplaceIDs}, nil
}

func (m *mockHub) WithdrawEntry(_ context.Context, req hubapi.LedgerWithdrawRequest) (hubapi.LedgerWithdrawResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.withdrawCall++
	if m.withdrawErr != nil {
		if err := m.withdrawErr(m.withdrawCall, req); err != nil {
			return hubapi.LedgerWithdrawResult{}, err
		}
	}
	// Mark target entry status directly or append terminal successor.
	var target hubapi.LedgerEntry
	for i := range m.entries {
		if m.entries[i].ID == req.ID {
			if req.Status == "wrong" {
				m.entries[i].Status = "wrong"
			} else {
				m.entries[i].Status = "superseded"
			}
			target = m.entries[i]
			break
		}
	}
	term := hubapi.LedgerEntry{
		ID:         fmt.Sprintf("w-%d", m.nextID),
		Type:       "rule",
		Text:       target.Text,
		Supersedes: req.ID,
		Status:     req.Status,
		At:         time.Date(2026, 12, 1, 11, 0, m.nextID, 0, time.UTC),
		Tags:       slices.Clone(target.Tags),
	}
	if target.Rule != nil {
		rc := *target.Rule
		rc.SupersedeNote = req.Reason
		term.Rule = &rc
	}
	m.nextID++
	m.entries = append(m.entries, term)
	return hubapi.LedgerWithdrawResult{Entry: term, ID: term.ID, HeadID: term.ID}, nil
}

type stubModel struct {
	calls int
	resp  string
	err   error
}

func (s *stubModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	s.calls++
	if s.err != nil {
		return model.Response{}, s.err
	}
	return model.Response{Text: s.resp}, nil
}

func demoConfig() Config {
	return Config{
		Slug:     "demo-handbook",
		Title:    "Demo Handbook",
		Groups:   []string{"ops", "release", "security"},
		MaxLines: 150,
		MaxBytes: 16384,
	}
}

func makeRuleEntry(id, key, group, text string, priority int) hubapi.LedgerEntry {
	return hubapi.LedgerEntry{
		ID:     id,
		Type:   "rule",
		Text:   text,
		Status: "active",
		By:     "enkeep",
		Trust:  "agent",
		At:     time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Tags:   []string{"rulebook:demo-handbook"},
		Rule: &hubapi.LedgerRule{
			Rulebook: "demo-handbook",
			Key:      key,
			Group:    group,
			Priority: priority,
		},
	}
}

func TestSecretInterception(t *testing.T) {
	ctx := context.Background()
	hub := newMockHub(demoConfig())
	sm := &stubModel{resp: `{"relation":"complementary","target_ids":[],"reason":"new"}`}
	svc := NewService(hub, sm, time.UTC)

	secretCases := []UpsertRequest{
		{Rulebook: "demo-handbook", Group: "ops", Text: "Use token " + "sk-ant-" + strings.Repeat("x", 32) + " for staging."},
		{Rulebook: "demo-handbook", Group: "ops", Text: "Keep logs clean.", Quote: "Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123def456"},
		{Rulebook: "demo-handbook", Group: "ops", Text: "Rotate keys.", ProvenanceNote: "password=superSecretValue99"},
		{Rulebook: "demo-handbook", Group: "ops", Text: "SSH policy.", CompactText: "-----BEGIN OPENSSH PRIVATE KEY-----"},
	}
	for i, req := range secretCases {
		if _, err := svc.Upsert(ctx, req); !errors.Is(err, ErrSecretDetected) {
			t.Fatalf("case %d: got %v, want ErrSecretDetected", i, err)
		}
	}
	if _, err := svc.Retire(ctx, RetireRequest{
		Rulebook: "demo-handbook",
		IDs:      []string{"e-1"},
		Reason:   "leaked api_key=abcDEF1234567890",
	}); !errors.Is(err, ErrSecretDetected) {
		t.Fatalf("retire secret: got %v, want ErrSecretDetected", err)
	}
	if hub.writeCalls != 0 || sm.calls != 0 {
		t.Fatalf("secret rejection must perform zero writes (%d) and zero model calls (%d)", hub.writeCalls, sm.calls)
	}
}

func TestThreeTierDedupAndLLMDegradation(t *testing.T) {
	ctx := context.Background()
	r1 := makeRuleEntry("e-1", "release.review", "release", "Require code review before every release.", 80)
	hub := newMockHub(demoConfig(), r1)
	svc := NewService(hub, nil, time.UTC)

	// Tier 1d: exact normalized match (case + punctuation change only) -> noop, zero writes.
	res, err := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "require code review before every release!!!",
		Priority: 80,
	})
	if err != nil || res.Action != ActionNoop || res.MatchedTier != "exact_norm" || hub.writeCalls != 0 {
		t.Fatalf("Tier 1d noop: res=%+v err=%v writes=%d", res, err, hub.writeCalls)
	}

	// Tier 1c: key match with updated text -> auto-supersede e-1.
	res, err = svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "release.review",
		Group:    "release",
		Text:     "Require two code reviews before every production release.",
		Priority: 85,
	})
	if err != nil || res.Action != ActionSuperseded || res.MatchedTier != "key" || res.Supersedes != "e-1" {
		t.Fatalf("Tier 1c supersede: res=%+v err=%v", res, err)
	}
	headID := res.Entry.ID

	// Tier 2: high bigram/Jaccard similarity (>= 0.72) without specifying key -> auto-supersedes headID and inherits key.
	res, err = svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "Require two code reviews before every production release tag.",
		Priority: 85,
	})
	if err != nil || res.Action != ActionSuperseded || res.MatchedTier != "jaccard" || res.Supersedes != headID || res.Entry.Key != "release.review" {
		t.Fatalf("Tier 2 jaccard supersede: res=%+v err=%v", res, err)
	}

	// Tier 3 offline degradation: Model == nil -> degrades cleanly to deterministic rule layer and creates new rule.
	res, err = svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "Archive deployment checksums after each successful rollout.",
		Priority: 60,
	})
	if err != nil || res.Action != ActionCreated || !res.LLMDegraded || res.LLMDegradeReason != "model_unavailable" {
		t.Fatalf("Tier 3 nil model degradation: res=%+v err=%v", res, err)
	}
	rolloutID := res.Entry.ID

	// Tier 3 with model error (ErrUnavailable) -> still degrades safely without blocking writes.
	svc.Model = &stubModel{err: model.ErrUnavailable}
	res, err = svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "Publish release notes to the changelog before announcing.",
		Priority: 55,
	})
	if err != nil || res.Action != ActionCreated || !res.LLMDegraded {
		t.Fatalf("Tier 3 unavailable model degradation: res=%+v err=%v", res, err)
	}

	// Tier 3 with active small model returning "supersedes" for a semantically rewritten rule.
	svc.Model = &stubModel{resp: fmt.Sprintf(`{"relation":"supersedes","target_ids":[%q],"reason":"updates rollout checksum policy"}`, rolloutID)}
	res, err = svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "Keep signed SHA-256 manifests for thirty days post deployment.",
		Priority: 65,
	})
	if err != nil || res.Action != ActionSuperseded || res.MatchedTier != "llm" || !res.LLMUsed || res.Supersedes != rolloutID {
		t.Fatalf("Tier 3 llm supersede: res=%+v err=%v", res, err)
	}

	// Tier 3 returning "ambiguous_conflict" across two existing rules -> returns structured conflict error without writing.
	writesBefore := hub.writeCalls
	// Refresh active IDs for the two current active heads in release.
	listRes, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook", Status: "active"})
	if err != nil || len(listRes.Entries) < 2 {
		t.Fatalf("List active: %+v %v", listRes, err)
	}
	svc.Model = &stubModel{resp: fmt.Sprintf(`{"relation":"ambiguous_conflict","target_ids":[%q,%q],"reason":"overlaps two active policies"}`, listRes.Entries[0].ID, listRes.Entries[1].ID)}
	confRes, confErr := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Group:    "release",
		Text:     "Combine all release checks and artifact verification into one gate.",
	})
	if !errors.Is(confErr, ErrAmbiguousConflict) || confRes.Action != ActionConflict || len(confRes.Conflicts) != 2 {
		t.Fatalf("Tier 3 conflict: res=%+v err=%v", confRes, confErr)
	}
	if hub.writeCalls != writesBefore {
		t.Fatal("ambiguous conflict must not write to Hub")
	}

	// Multi-rule consolidation via replace_ids resolves the conflict cleanly.
	consolRes, err := svc.Upsert(ctx, UpsertRequest{
		Rulebook:   "demo-handbook",
		Key:        "release.unified-gate",
		Group:      "release",
		Text:       "Run code review and artifact verification in one release gate.",
		ReplaceIDs: []string{listRes.Entries[0].ID, listRes.Entries[1].ID},
	})
	if err != nil || consolRes.Action != ActionConsolidated || consolRes.Supersedes != listRes.Entries[0].ID || len(consolRes.ReplacedIDs) != 1 {
		t.Fatalf("consolidation: res=%+v err=%v", consolRes, err)
	}
}

func TestHardBudgetRejectionGlobalAndSection(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	soon := now.AddDate(0, 0, 3)

	e1 := makeRuleEntry("e-1", "ops.one", "ops", "Run health probes before traffic cutover.", 95)
	e2 := makeRuleEntry("e-2", "ops.two", "ops", "Keep canary logs during rollout window.", 30)
	e2.ExpiresAt = &soon
	e3 := makeRuleEntry("e-3", "ops.three", "ops", "Keep canary metrics during rollout window.", 40)

	// Tight global line limit: header (4 lines) + blank + section heading (1) + 3 rules = 9 lines.
	cfg := demoConfig()
	cfg.MaxLines = 9
	cfg.MaxBytes = 4096
	hub := newMockHub(cfg, e1, e2, e3)
	svc := NewService(hub, nil, time.UTC)
	svc.Now = func() time.Time { return now }

	// Adding a 4th rule would make 10 lines > 9: must reject without truncating and emit retire/merge suggestions.
	res, err := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "ops.four",
		Group:    "ops",
		Text:     "Record rollback timestamps in the deployment ledger.",
		SkipLLM:  true,
	})
	var berr *BudgetExceededError
	if !errors.Is(err, ErrBudgetExceeded) || !errors.As(err, &berr) || res.Action != ActionBudgetExceeded {
		t.Fatalf("global budget rejection: res=%+v err=%v", res, err)
	}
	if berr.Report.LineExcess != 1 || berr.Report.Lines != 10 || berr.Report.MaxLines != 9 {
		t.Fatalf("budget report = %+v", berr.Report)
	}
	if len(berr.Report.Suggestions) == 0 {
		t.Fatalf("expected actionable retire/merge suggestions, got %+v", berr.Report)
	}
	if berr.Report.Suggestions[0].EntryID != "e-2" || berr.Report.Suggestions[0].Action != "retire" {
		t.Fatalf("expected expiring entry e-2 suggested first, got %+v", berr.Report.Suggestions)
	}
	if hub.writeCalls != 0 {
		t.Fatal("over-budget upsert must never write to Hub")
	}

	// Target section line budget check (global generous, section "ops" capped at 4 lines = heading + 3 rules).
	cfg.MaxLines = 150
	hub.configs = []Config{cfg}
	svc.InvalidateCache("")
	svc.SectionMaxLines = map[string]int{"ops": 4}
	resSec, errSec := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "ops.four",
		Group:    "ops",
		Text:     "Record rollback timestamps in the deployment ledger.",
		SkipLLM:  true,
	})
	if !errors.Is(errSec, ErrBudgetExceeded) || resSec.Budget.Section != "ops" || resSec.Budget.SectionLineExcess != 1 {
		t.Fatalf("section budget rejection: res=%+v err=%v", resSec, errSec)
	}
	// Adding into a different section ("security") succeeds cleanly!
	resOther, errOther := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "security.rotate",
		Group:    "security",
		Text:     "Rotate service certificates every ninety days.",
		SkipLLM:  true,
	})
	if errOther != nil || resOther.Action != ActionCreated {
		t.Fatalf("other section upsert should succeed: res=%+v err=%v", resOther, errOther)
	}
}

func TestDeterministicRenderAndHistory(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	past := now.Add(-24 * time.Hour)
	future := now.AddDate(0, 0, 10)

	cfg := demoConfig()
	a := makeRuleEntry("e-3", "ops.z-item", "ops", "Check disk usage weekly.", 50)
	b := makeRuleEntry("e-1", "ops.a-hard", "ops", "Never store plaintext secrets.", 95)
	b.Rule.ProvenanceNote = "12-01 owner instruction"
	c := makeRuleEntry("e-2", "release.freeze", "release", "Hold non-critical releases.", 70)
	c.ExpiresAt = &future
	c.Rule.UntilCondition = "until release window reopens"
	d := makeRuleEntry("e-4", "custom.extra", "zebra", "Verify custom group ordering.", 50)
	expired := makeRuleEntry("e-5", "ops.old-temp", "ops", "Temporary debug logging enabled.", 40)
	expired.ExpiresAt = &past
	superseded := makeRuleEntry("e-0", "ops.a-hard", "ops", "Avoid secrets in config.", 90)
	superseded.Status = "superseded"

	set1 := []hubapi.LedgerEntry{d, a, expired, c, b, superseded}
	set2 := []hubapi.LedgerEntry{b, c, superseded, a, d, expired}

	r1 := RenderActive(cfg, set1, RenderOptions{Revision: 6, Now: now, IncludeHistory: true})
	r2 := RenderActive(cfg, set2, RenderOptions{Revision: 6, Now: now, IncludeHistory: true})

	if r1.ActiveMarkdown != r2.ActiveMarkdown || r1.ActiveSHA256 != r2.ActiveSHA256 {
		t.Fatalf("non-deterministic render:\n---1---\n%s\n---2---\n%s", r1.ActiveMarkdown, r2.ActiveMarkdown)
	}
	if r1.ActiveCount != 4 || r1.HistoryCount != 2 {
		t.Fatalf("counts: active=%d history=%d, want 4 and 2", r1.ActiveCount, r1.HistoryCount)
	}
	// Verify configured group order ("ops" before "release" before extra "zebra") and priority order inside "ops".
	idxOps := strings.Index(r1.ActiveMarkdown, "## ops")
	idxRel := strings.Index(r1.ActiveMarkdown, "## release")
	idxZeb := strings.Index(r1.ActiveMarkdown, "## zebra")
	if !(idxOps >= 0 && idxOps < idxRel && idxRel < idxZeb) {
		t.Fatalf("unexpected group order:\n%s", r1.ActiveMarkdown)
	}
	idxHard := strings.Index(r1.ActiveMarkdown, "Never store plaintext secrets.")
	idxDisk := strings.Index(r1.ActiveMarkdown, "Check disk usage weekly.")
	if !(idxHard >= 0 && idxHard < idxDisk) {
		t.Fatalf("priority 95 rule must render before priority 50:\n%s", r1.ActiveMarkdown)
	}
	if !strings.Contains(r1.ActiveMarkdown, "expires 2026-12-11; until: until release window reopens") {
		t.Fatalf("missing expiry/until metadata:\n%s", r1.ActiveMarkdown)
	}
	if !strings.Contains(r1.HistoryMarkdown, ManagedHistoryStart) || !strings.Contains(r1.HistoryMarkdown, "[expired]") || !strings.Contains(r1.HistoryMarkdown, "[superseded]") {
		t.Fatalf("unexpected history markdown:\n%s", r1.HistoryMarkdown)
	}
}

func TestConflict409SingleRetry(t *testing.T) {
	ctx := context.Background()
	v1 := makeRuleEntry("e-1", "ops.deploy", "ops", "Deploy during business hours.", 70)
	v2 := makeRuleEntry("e-2", "ops.deploy", "ops", "Deploy during maintenance windows.", 70)
	v2.Supersedes = "e-1"

	hub := newMockHub(demoConfig(), v1)
	hub.writeErr = func(attempt int, req hubapi.LedgerWriteRequest) error {
		if attempt == 1 {
			// Simulate another writer advancing head to e-2 before our first attempt.
			hub.entries = append(hub.entries, v2)
			return &hubapi.ConflictError{CurrentHeadID: "e-2", Message: "superseded concurrently"}
		}
		if req.ExpectedHeadID != "e-2" || req.Entry.Supersedes != "e-2" {
			return fmt.Errorf("retry did not re-anchor to e-2: expected=%q supersedes=%q", req.ExpectedHeadID, req.Entry.Supersedes)
		}
		return nil
	}

	svc := NewService(hub, nil, time.UTC)
	res, err := svc.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "ops.deploy",
		Group:    "ops",
		Text:     "Deploy only with green staging checks.",
		Priority: 80,
		SkipLLM:  true,
	})
	if err != nil || !res.RetriedConflict || res.Supersedes != "e-2" || hub.writeCalls != 2 {
		t.Fatalf("409 single retry: res=%+v err=%v writeCalls=%d", res, err, hub.writeCalls)
	}

	// Persistent 409 on retry must stop after 1 retry (2 total calls) and surface ConflictError.
	hub2 := newMockHub(demoConfig(), v1)
	hub2.writeErr = func(attempt int, _ hubapi.LedgerWriteRequest) error {
		return &hubapi.ConflictError{CurrentHeadID: "e-1", Message: "persistent conflict"}
	}
	svc2 := NewService(hub2, nil, time.UTC)
	_, err = svc2.Upsert(ctx, UpsertRequest{
		Rulebook: "demo-handbook",
		Key:      "ops.deploy",
		Group:    "ops",
		Text:     "Another update.",
		SkipLLM:  true,
	})
	if !errors.Is(err, hubapi.ErrConflict) || hub2.writeCalls != 2 {
		t.Fatalf("double 409: err=%v writeCalls=%d, want ErrConflict with 2 calls", err, hub2.writeCalls)
	}
}

func TestConflict409SingleUseOwnerUIToken(t *testing.T) {
	ctx := context.Background()
	v1 := makeRuleEntry("e-1", "ops.deploy", "ops", "Deploy during business hours.", 70)
	v2 := makeRuleEntry("e-2", "ops.deploy", "ops", "Deploy during maintenance windows.", 70)
	v2.Supersedes = "e-1"

	// 1. When a single-use owner_ui_token hits 409 and the refreshed head differs, surface ConflictError
	// without issuing a second write that would fail permission_denied on the spent token.
	hub := newMockHub(demoConfig(), v1)
	hub.writeErr = func(attempt int, _ hubapi.LedgerWriteRequest) error {
		if attempt == 1 {
			hub.entries = append(hub.entries, v2)
			return &hubapi.ConflictError{CurrentHeadID: "e-2", Message: "superseded concurrently"}
		}
		return &hubapi.LedgerDenied{Scope: hubapi.LedgerWriteScope}
	}
	svc := NewService(hub, nil, time.UTC)
	_, err := svc.Upsert(ctx, UpsertRequest{
		Rulebook:     "demo-handbook",
		Key:          "ops.deploy",
		Group:        "ops",
		Text:         "Deploy only with green staging checks.",
		Priority:     80,
		OwnerUIToken: "single-use-tok-1",
		SkipLLM:      true,
	})
	var ce *hubapi.ConflictError
	if !errors.As(err, &ce) || ce.CurrentHeadID != "e-2" || hub.writeCalls != 1 {
		t.Fatalf("owner_ui_token 409: err=%v writeCalls=%d, want ConflictError(e-2) with 1 call", err, hub.writeCalls)
	}

	// 2. If the refreshed head already matches the submitted payload, return noop without a second write.
	hubSame := newMockHub(demoConfig(), v1)
	hubSame.writeErr = func(attempt int, _ hubapi.LedgerWriteRequest) error {
		hubSame.entries = append(hubSame.entries, v2)
		return &hubapi.ConflictError{CurrentHeadID: "e-2", Message: "superseded concurrently"}
	}
	svcSame := NewService(hubSame, nil, time.UTC)
	res, err := svcSame.Upsert(ctx, UpsertRequest{
		Rulebook:     "demo-handbook",
		Key:          "ops.deploy",
		Group:        "ops",
		Text:         "Deploy during maintenance windows.",
		Priority:     70,
		OwnerUIToken: "single-use-tok-2",
		SkipLLM:      true,
	})
	if err != nil || res.Action != ActionNoop || hubSame.writeCalls != 1 {
		t.Fatalf("owner_ui_token 409 noop: res=%+v err=%v writeCalls=%d", res, err, hubSame.writeCalls)
	}

	// 3. Retire with single-use owner_ui_token also surfaces ConflictError without resending the spent token.
	hubRet := newMockHub(demoConfig(), v1)
	hubRet.withdrawErr = func(attempt int, _ hubapi.LedgerWithdrawRequest) error {
		return &hubapi.ConflictError{CurrentHeadID: "e-2", Message: "superseded concurrently"}
	}
	svcRet := NewService(hubRet, nil, time.UTC)
	_, err = svcRet.Retire(ctx, RetireRequest{
		Rulebook:     "demo-handbook",
		IDs:          []string{"e-1"},
		Reason:       "obsolete",
		OwnerUIToken: "single-use-tok-3",
	})
	if !errors.Is(err, hubapi.ErrConflict) || hubRet.withdrawCall != 1 {
		t.Fatalf("owner_ui_token retire 409: err=%v withdrawCalls=%d, want ErrConflict with 1 call", err, hubRet.withdrawCall)
	}
}

func TestCacheInvalidationOnEntriesChanged(t *testing.T) {
	ctx := context.Background()
	hub := newMockHub(demoConfig(), makeRuleEntry("e-1", "ops.one", "ops", "Initial policy.", 60))
	svc := NewService(hub, nil, time.UTC)

	// First list populates in-memory cache; second list serves from cache.
	r1, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook"})
	if err != nil || r1.ActiveCount != 1 || hub.listCalls != 1 {
		t.Fatalf("first list: count=%d calls=%d err=%v", r1.ActiveCount, hub.listCalls, err)
	}
	r2, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook"})
	if err != nil || r2.ActiveCount != 1 || hub.listCalls != 1 {
		t.Fatalf("cached list should not hit hub: calls=%d err=%v", hub.listCalls, err)
	}

	// Simulate an external write in Hub followed by event.assistant.entries.changed invalidating cache.
	hub.entries = append(hub.entries, makeRuleEntry("e-2", "ops.two", "ops", "Second policy.", 65))
	svc.InvalidateCache("demo-handbook")

	r3, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook"})
	if err != nil || r3.ActiveCount != 2 || hub.listCalls != 2 {
		t.Fatalf("post-invalidation list: count=%d calls=%d err=%v", r3.ActiveCount, hub.listCalls, err)
	}
	if st := svc.Cache.Stats(); st.Invalidations != 1 || st.Hits < 1 {
		t.Fatalf("cache stats = %+v", st)
	}
}

func TestRetireAndIdempotentImport(t *testing.T) {
	ctx := context.Background()
	hub := newMockHub(demoConfig())
	svc := NewService(hub, nil, time.UTC)

	spec := ImportSpec{
		Rulebook: "demo-handbook",
		Items: []ImportItem{
			{Key: "ops.smoke", Group: "ops", Text: "Run smoke checks before cutover.", Priority: 85, ExtID: "import:demo:ops.smoke:v1"},
			{Key: "ops.smoke-dup", Group: "ops", Text: "Run smoke checks before cutover!", Priority: 85}, // exact norm dup in batch
			{Key: "release.tag", Group: "release", Text: "Tag every release commit.", Priority: 70, ExtID: "import:demo:release.tag:v1"},
		},
	}

	// Dry-run previews batch counts, detects intra-batch duplicate, and writes nothing to Hub.
	dryRep, err := svc.Import(ctx, spec, ImportOptions{DryRun: true, SkipLLM: true})
	if err != nil || !dryRep.DryRun || dryRep.Created != 2 || dryRep.Skipped != 1 || dryRep.Failed != 0 || hub.writeCalls != 0 {
		t.Fatalf("dry import: rep=%+v err=%v writes=%d", dryRep, err, hub.writeCalls)
	}
	if !strings.Contains(dryRep.Render.ActiveMarkdown, "Tag every release commit.") || !dryRep.Budget.WithinBudget {
		t.Fatalf("dry render: %+v", dryRep.Render)
	}

	// First apply creates 2 rules and skips the intra-batch duplicate.
	apply1, err := svc.Import(ctx, spec, ImportOptions{DryRun: false, SkipLLM: true})
	if err != nil || apply1.Created != 2 || apply1.Skipped != 1 || apply1.Failed != 0 || hub.writeCalls != 2 {
		t.Fatalf("apply 1: rep=%+v err=%v writes=%d", apply1, err, hub.writeCalls)
	}

	// Second apply is 100% idempotent (0 created, 0 superseded, 3 skipped, 0 additional writes).
	apply2, err := svc.Import(ctx, spec, ImportOptions{DryRun: false, SkipLLM: true})
	if err != nil || apply2.Created != 0 || apply2.Superseded != 0 || apply2.Skipped != 3 || hub.writeCalls != 2 {
		t.Fatalf("apply 2 idempotency: rep=%+v err=%v writes=%d", apply2, err, hub.writeCalls)
	}

	// Retire by key moves the rule out of active set and invalidates cache.
	retRes, err := svc.Retire(ctx, RetireRequest{
		Rulebook: "demo-handbook",
		Keys:     []string{"release.tag"},
		Reason:   "replaced by automated pipeline",
	})
	if err != nil || len(retRes.Retired) != 1 || retRes.Status != "superseded" {
		t.Fatalf("Retire: res=%+v err=%v", retRes, err)
	}
	after, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook", Status: "active"})
	if err != nil || after.ActiveCount != 1 {
		t.Fatalf("after retire active count = %d, err = %v", after.ActiveCount, err)
	}
}

func TestWaitingHubAndNoScopeDegradation(t *testing.T) {
	ctx := context.Background()
	hub := newMockHub(demoConfig())
	hub.rbErr = &hubapi.WaitingHub{Change: "I6"}
	svc := NewService(hub, nil, time.UTC)

	if _, err := svc.ListRulebooks(ctx); !errors.Is(err, hubapi.ErrWaitingHub) {
		t.Fatalf("waiting hub: got %v, want ErrWaitingHub", err)
	}

	hub.rbErr = &hubapi.LedgerDenied{Scope: hubapi.LedgerScope}
	if _, err := svc.List(ctx, ListOptions{Rulebook: "demo-handbook"}); !errors.Is(err, hubapi.ErrNoScope) {
		t.Fatalf("no scope: got %v, want ErrNoScope", err)
	}
}
