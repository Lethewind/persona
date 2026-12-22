package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic neutral English fixtures only.

type rawMapModel struct {
	calls int
	fn    func(ctx context.Context, call int, r model.Request, in mapInput) (string, error)
}

func (m *rawMapModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.calls++
	var in mapInput
	_ = json.Unmarshal([]byte(r.User), &in)
	text, err := m.fn(ctx, m.calls, r, in)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: text, Model: "stub-ledger-raw"}, nil
}

func makeSyntheticEntry(id, text string, origin entry.Origin) *entry.Entry {
	return &entry.Entry{
		ID:      id,
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Type:    "rule",
		Text:    text,
		Status:  entry.Stable,
		Origin:  origin,
		Count:   3,
		First:   "2026-11-10",
		Last:    "2026-11-18",
		Updated: "2026-11-18T00:00:00Z",
	}
}

func TestMapDefaultsBatchAndMaxTokens(t *testing.T) {
	if defaultMapBatchSize != 15 {
		t.Fatalf("defaultMapBatchSize = %d, want 15", defaultMapBatchSize)
	}
	if defaultMapMaxTokens != 12000 {
		t.Fatalf("defaultMapMaxTokens = %d, want 12000", defaultMapMaxTokens)
	}

	distinctRules := []string{
		"Provide a short planting summary before transplanting young tomato starts",
		"Always list rollback steps alongside production configuration changes",
		"Cite exact bed rows and plant counts when recording orchard frost damage",
		"Check fragile seedlings before moving shared greenhouse benches or shelves",
		"Prefer streaming parsers over loading multi-gigabyte archives into RAM",
		"Keep error messages actionable by stating what failed and what to check",
		"Avoid repeating unchanged compost layers in follow-up garden bed rebuilds",
		"Validate input schemas before dispatching remote procedure requests",
		"Separate formatting cleanups from functional bug fixes in pull requests",
		"Use neutral synthetic fixtures in every public unit test suite",
		"Preserve user-authored wording verbatim when refreshing standing rules",
		"Confirm maintenance windows prior to restarting stateful services",
		"Check leaning tomato stems early instead of staking them late",
		"Include concrete harvest weights when summarizing weekly orchard picks",
		"Bound retry loops with explicit backoff or deterministic fallbacks",
		"Clean up temporary staging directories immediately after checksum checks",
	}

	st := &store.State{Entries: map[string]*entry.Entry{}}
	for i, text := range distinctRules {
		id := fmt.Sprintf("e-def-%02d", i+1)
		st.Entries[id] = makeSyntheticEntry(id, text, entry.SelfReport)
	}

	var batchSizes []int
	var maxTokensSeen []int
	m := &rawMapModel{fn: func(_ context.Context, _ int, r model.Request, in mapInput) (string, error) {
		batchSizes = append(batchSizes, len(in.Candidates))
		maxTokensSeen = append(maxTokensSeen, r.MaxTokens)
		out := mapOutput{Merges: []mapMerge{}, Compacts: []mapCompact{}}
		for _, c := range in.Candidates {
			out.Mappings = append(out.Mappings, mapAssignment{
				EntryID:     c.ID,
				Action:      "new",
				Kind:        "rule",
				Polarity:    "check",
				Text:        c.Text,
				CompactText: "Check " + c.ID + " before changes",
			})
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}}

	s := NewState()
	res, err := Map(context.Background(), st, s, MapOptions{
		Model:   m,
		Lang:    "en",
		AsOfDay: "2026-11-20",
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if !slices.Equal(batchSizes, []int{15, 1}) {
		t.Fatalf("batch sizes = %v, want [15 1]", batchSizes)
	}
	if !slices.Equal(maxTokensSeen, []int{12000, 12000}) {
		t.Fatalf("MaxTokens seen = %v, want [12000 12000]", maxTokensSeen)
	}
	if res.Created != 16 || len(res.LinkedRefs) != 16 {
		t.Fatalf("unexpected mapping result: created=%d linked=%d", res.Created, len(res.LinkedRefs))
	}
}

func TestMapAdaptiveSplitOnTruncatedJSON(t *testing.T) {
	entries := []*entry.Entry{
		makeSyntheticEntry("e-split-1", "Summarize seed packet options and sowing trade-offs on one card before planting", entry.SelfReport),
		makeSyntheticEntry("e-split-2", "State exact soil temperatures and germination dates after sowing trays", entry.SelfReport),
		makeSyntheticEntry("e-split-3", "Check for thick gloves before handling thorny blackberry canes in the patch", entry.SelfReport),
		makeSyntheticEntry("e-split-4", "Keep bundles small when drying herbs through humid late-summer weeks", entry.SelfReport),
	}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for _, e := range entries {
		st.Entries[e.ID] = e
	}

	s := NewState()
	locked := Record(s, ObservationEvent{
		EntryID:       "e-locked-t0",
		Text:          "Preserve user-authored wording verbatim",
		Day:           "2026-11-01",
		Origin:        OriginUserAuthored,
		UserConfirmed: true,
	}, "2026-11-18")
	s.EditRuleText(locked.RuleID, "User-edited locked rule text", "2026-11-01")

	var callSizes []int
	m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
		callSizes = append(callSizes, len(in.Candidates))
		if len(in.Candidates) > 2 {
			return `{"mappings":[{"entry_id":`, nil
		}
		out := mapOutput{
			Merges:   []mapMerge{},
			Compacts: []mapCompact{{RuleID: locked.RuleID, CompactText: "Attempt to overwrite locked text"}},
		}
		for _, c := range in.Candidates {
			out.Mappings = append(out.Mappings, mapAssignment{
				EntryID:     c.ID,
				Action:      "new",
				Kind:        "rule",
				Polarity:    "communicate",
				Text:        c.Text,
				CompactText: c.Text,
			})
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}}

	var logs []string
	res, err := Map(context.Background(), st, s, MapOptions{
		Model:     m,
		Lang:      "en",
		AsOfDay:   "2026-11-20",
		BatchSize: 4,
		Logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		t.Fatalf("Map failed on recoverable truncated JSON: %v", err)
	}
	if !slices.Equal(callSizes, []int{4, 2, 2}) {
		t.Fatalf("expected binary split call sizes [4 2 2], got %v", callSizes)
	}
	if res.Candidates != 4 || res.Created != 4 || len(res.LinkedRefs) != 4 {
		t.Fatalf("expected all 4 candidates archived without drops: res=%+v", res)
	}
	for _, e := range entries {
		ruleID := res.LinkedRefs[e.ID]
		if ruleID == "" || s.Rules[ruleID] == nil {
			t.Fatalf("candidate %s missing linked rule: ruleID=%q", e.ID, ruleID)
		}
		if e.LedgerRef != ruleID {
			t.Fatalf("candidate %s LedgerRef = %q, want %q", e.ID, e.LedgerRef, ruleID)
		}
	}
	if s.Rules[locked.RuleID].CompactText != "User-edited locked rule text" {
		t.Fatalf("UserEdited T0 lock overwritten during split: %q", s.Rules[locked.RuleID].CompactText)
	}
	foundSplitLog := false
	for _, line := range logs {
		if strings.Contains(line, "splitting into 2 + 2") {
			foundSplitLog = true
			break
		}
	}
	if !foundSplitLog {
		t.Fatalf("expected split log message, got logs=%v", logs)
	}

	// Second call with unchanged state must remain idempotent and skip model calls.
	res2, err := Map(context.Background(), st, s, MapOptions{
		Model:   m,
		Lang:    "en",
		AsOfDay: "2026-11-20",
	})
	if err != nil || !res2.SkippedUnchanged || m.calls != 3 {
		t.Fatalf("expected idempotent unchanged skip: res2=%+v calls=%d err=%v", res2, m.calls, err)
	}
}

func TestMapDeterministicFallbackOnPersistentTruncation(t *testing.T) {
	t.Run("single_candidate_fallback", func(t *testing.T) {
		e1 := makeSyntheticEntry("e-fb-1", "Summarize concrete soil trade-offs before choosing a fertilizer blend", entry.SelfReport)
		e2 := makeSyntheticEntry("e-fb-2", "Cite exact bed rows and frost dates when recording winter damage", entry.SelfReport)
		st := &store.State{
			Entries: map[string]*entry.Entry{
				e1.ID: e1,
				e2.ID: e2,
			},
		}
		s := NewState()

		var callSizes []int
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
			callSizes = append(callSizes, len(in.Candidates))
			return `{"mappings":[{"entry_id":`, nil
		}}

		var logs []string
		res, err := Map(context.Background(), st, s, MapOptions{
			Model:           m,
			Lang:            "en",
			AsOfDay:         "2026-11-20",
			BatchSize:       2,
			ReadOnlyEntries: true,
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if err != nil {
			t.Fatalf("Map must degrade deterministically instead of failing: %v", err)
		}
		if !slices.Equal(callSizes, []int{2, 1, 1}) {
			t.Fatalf("expected split to single items [2 1 1], got %v", callSizes)
		}
		if res.Candidates != 2 || res.Created != 2 || len(res.LinkedRefs) != 2 {
			t.Fatalf("expected both candidates accounted deterministically: res=%+v", res)
		}
		for _, e := range []*entry.Entry{e1, e2} {
			ruleID := res.LinkedRefs[e.ID]
			if ruleID == "" || s.Rules[ruleID] == nil {
				t.Fatalf("candidate %s missing fallback rule in ledger: ruleID=%q", e.ID, ruleID)
			}
			if e.LedgerRef != "" {
				t.Fatalf("ReadOnlyEntries=true must not mutate entry.LedgerRef: %q", e.LedgerRef)
			}
			if s.Rules[ruleID].CompactText == "" {
				t.Fatalf("expected deterministic CompactText on active rule %s", ruleID)
			}
		}
		if s.MappedSig == "" {
			t.Fatalf("expected MappedSig to be committed after deterministic fallback")
		}
		foundSplit, foundFallback := false, false
		for _, line := range logs {
			if strings.Contains(line, "splitting into 1 + 1") {
				foundSplit = true
			}
			if strings.Contains(line, "falling back to deterministic accounting") {
				foundFallback = true
			}
		}
		if !foundSplit || !foundFallback {
			t.Fatalf("expected split and fallback warning logs, got %v", logs)
		}

		// Subsequent Map call must recognize both entries as already mapped and skip cleanly.
		res2, err := Map(context.Background(), st, s, MapOptions{
			Model:           m,
			Lang:            "en",
			AsOfDay:         "2026-11-20",
			ReadOnlyEntries: true,
		})
		if err != nil || !res2.SkippedUnchanged || m.calls != 3 {
			t.Fatalf("expected second Map pass to skip unchanged: res2=%+v calls=%d err=%v", res2, m.calls, err)
		}
	})

	t.Run("compact_only_batch_fallback", func(t *testing.T) {
		s := NewState()
		active := Record(s, ObservationEvent{
			EntryID:       "e-existing-1",
			Text:          "Provide explicit rollback steps alongside any deployment checklist",
			Day:           "2026-11-10",
			Origin:        OriginSeedConfirmed,
			UserConfirmed: true,
		}, "2026-11-18")
		s.Rules[active.RuleID].CompactText = ""

		locked := Record(s, ObservationEvent{
			EntryID:       "e-existing-locked",
			Text:          "Keep user-edited wording unchanged",
			Day:           "2026-11-10",
			Origin:        OriginUserAuthored,
			UserConfirmed: true,
		}, "2026-11-18")
		s.EditRuleText(locked.RuleID, "Locked user wording", "2026-11-10")

		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			return `{"compacts":[{"rule_id":`, nil
		}}

		var logs []string
		res, err := Map(context.Background(), &store.State{}, s, MapOptions{
			Model:   m,
			Lang:    "en",
			AsOfDay: "2026-11-20",
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if err != nil {
			t.Fatalf("compact-only pass must fall back deterministically: %v", err)
		}
		if res.Compacted != 1 || s.Rules[active.RuleID].CompactText == "" {
			t.Fatalf("expected deterministic CompactText to fill active rule: res=%+v compact=%q",
				res, s.Rules[active.RuleID].CompactText)
		}
		if s.Rules[locked.RuleID].CompactText != "Locked user wording" {
			t.Fatalf("UserEdited T0 lock was overwritten: %q", s.Rules[locked.RuleID].CompactText)
		}
		foundLog := false
		for _, line := range logs {
			if strings.Contains(line, "compact-only batch") {
				foundLog = true
				break
			}
		}
		if !foundLog {
			t.Fatalf("expected compact-only fallback warning log, got %v", logs)
		}
	})
}

func TestMapPropagatesCancellationAndTransportErrors(t *testing.T) {
	newFixture := func() (*store.State, *State) {
		e1 := makeSyntheticEntry("e-err-1", "Confirm deployment window before running production upgrades", entry.SelfReport)
		e2 := makeSyntheticEntry("e-err-2", "Weigh harvested plums before pricing the market baskets", entry.SelfReport)
		return &store.State{Entries: map[string]*entry.Entry{e1.ID: e1, e2.ID: e2}}, NewState()
	}

	t.Run("pre_canceled_context", func(t *testing.T) {
		st, s := newFixture()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			t.Fatal("model must not be called when context is already canceled")
			return "", nil
		}}

		res, err := Map(ctx, st, s, MapOptions{Model: m, Lang: "en", AsOfDay: "2026-11-20"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if m.calls != 0 || len(res.LinkedRefs) != 0 || s.MappedSig != "" {
			t.Fatalf("unexpected state mutation on canceled ctx: calls=%d linked=%d sig=%q", m.calls, len(res.LinkedRefs), s.MappedSig)
		}
	})

	t.Run("canceled_during_call_even_with_truncated_reply", func(t *testing.T) {
		st, s := newFixture()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			cancel()
			return `{"mappings":[{"entry_id":`, nil
		}}

		res, err := Map(ctx, st, s, MapOptions{Model: m, Lang: "en", AsOfDay: "2026-11-20"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if m.calls != 1 || len(res.LinkedRefs) != 0 || s.MappedSig != "" {
			t.Fatalf("must not split or degrade when ctx is canceled: calls=%d linked=%d sig=%q", m.calls, len(res.LinkedRefs), s.MappedSig)
		}
	})

	t.Run("model_returns_context_canceled", func(t *testing.T) {
		st, s := newFixture()
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			return "", context.Canceled
		}}

		res, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "en", AsOfDay: "2026-11-20"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if m.calls != 1 || len(res.LinkedRefs) != 0 || s.MappedSig != "" {
			t.Fatalf("must not degrade on returned context.Canceled: calls=%d linked=%d sig=%q", m.calls, len(res.LinkedRefs), s.MappedSig)
		}
	})

	t.Run("infrastructure_and_unavailable_errors", func(t *testing.T) {
		infraErr := errors.New("upstream gateway timeout")
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "transport_timeout", err: infraErr},
			{name: "model_unavailable", err: model.ErrUnavailable},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st, s := newFixture()
				m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
					return "", tc.err
				}}

				res, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "en", AsOfDay: "2026-11-20"})
				if !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want %v", err, tc.err)
				}
				if m.calls != 1 || len(res.LinkedRefs) != 0 || s.MappedSig != "" {
					t.Fatalf("must not split or degrade on real error: calls=%d linked=%d sig=%q", m.calls, len(res.LinkedRefs), s.MappedSig)
				}
			})
		}
	})

	t.Run("model_refused_keeps_existing_behavior", func(t *testing.T) {
		st, s := newFixture()
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			return "", model.ErrRefused
		}}
		var logs []string
		res, err := Map(context.Background(), st, s, MapOptions{
			Model:   m,
			Lang:    "en",
			AsOfDay: "2026-11-20",
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		})
		if err != nil {
			t.Fatalf("model.ErrRefused should continue gracefully, got err=%v", err)
		}
		if m.calls != 1 || len(res.LinkedRefs) != 0 {
			t.Fatalf("unexpected result on refusal: calls=%d linked=%d", m.calls, len(res.LinkedRefs))
		}
		if len(logs) == 0 || !strings.Contains(logs[0], "model declined batch") {
			t.Fatalf("expected declined batch log, got %v", logs)
		}
	})
}

func TestMapAttach_DoesNotFlipPolarityOrMarkRejectedOnlyAsViolation(t *testing.T) {
	e := makeSyntheticEntry("e-map-rej", "Check bakery oven timers before unloading trays", entry.Behavior)
	e.Rejected = "unload trays without checking oven timers"
	e.Evidence = []entry.Evidence{{
		Source: entry.SrcAssistant,
		Ref:    "chats/bakery-1",
		Day:    "2026-11-18",
		Role:   "user",
		Who:    entry.WhoSelf,
		Quote:  "Check the oven timers before unloading trays",
	}}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	s := NewState()
	r := &LedgerRule{
		ID:                 "lr-map-restrict",
		Kind:               KindRule,
		Scope:              "global",
		Origin:             OriginExtracted,
		Status:             StatusActive,
		Text:               "Always verify bakery oven timers before unloading trays",
		PermissionPolarity: PermissionRestrictOrVerify,
		FirstSeen:          "2026-11-01",
		LastEvidenceAt:     "2026-11-01",
	}
	s.Rules[r.ID] = r

	var sawIsViolation bool
	m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
		if len(in.Candidates) != 1 {
			return "", fmt.Errorf("expected 1 candidate, got %d", len(in.Candidates))
		}
		sawIsViolation = in.Candidates[0].IsViolation
		out := mapOutput{
			Mappings: []mapAssignment{{
				EntryID:            e.ID,
				Action:             "attach",
				RuleID:             r.ID,
				Rel:                RelReinforce,
				PermissionPolarity: PermissionGrantOrRelax,
			}},
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}}

	res, err := Map(context.Background(), st, s, MapOptions{
		Model:   m,
		Lang:    "en",
		AsOfDay: "2026-11-20",
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if res.Attached != 1 {
		t.Fatalf("expected 1 attached entry, got %+v", res)
	}
	if sawIsViolation {
		t.Fatal("map candidate with non-correction Type and Rejected field was marked IsViolation=true")
	}
	if r.PermissionPolarity != PermissionRestrictOrVerify {
		t.Fatalf("map attach grant hint flipped restrictive rule polarity to %q", r.PermissionPolarity)
	}
	if r.ViolationCount != 0 {
		t.Fatalf("non-correction attach incremented ViolationCount to %d", r.ViolationCount)
	}
}

func TestMapPermissionPolarityHints_NeutralTextAdoptsGrant(t *testing.T) {
	const asOf = "2026-11-20"
	const ruleText = "Group jam jars by shelf color"

	newNeutralEntry := func(id string) *entry.Entry {
		e := makeSyntheticEntry(id, ruleText, entry.Behavior)
		e.Evidence = []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/pantry-" + id,
			Day:    "2026-11-18",
			Role:   "user",
			Who:    entry.WhoSelf,
			Quote:  ruleText,
		}}
		return e
	}

	t.Run("attach_existing_rule", func(t *testing.T) {
		e := newNeutralEntry("e-map-neutral-attach")
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()
		r := &LedgerRule{
			ID:             "lr-map-neutral-attach",
			Kind:           KindRule,
			Scope:          "global",
			Origin:         OriginExtracted,
			Status:         StatusActive,
			Text:           ruleText,
			FirstSeen:      "2026-11-01",
			LastEvidenceAt: "2026-11-01",
		}
		s.Rules[r.ID] = r

		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
			out := mapOutput{Mappings: []mapAssignment{{
				EntryID:            e.ID,
				Action:             "attach",
				RuleID:             r.ID,
				Rel:                RelReinforce,
				PermissionPolarity: PermissionGrantOrRelax,
			}}}
			b, _ := json.Marshal(out)
			return string(b), nil
		}}

		res, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "en", AsOfDay: asOf})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if res.Attached != 1 {
			t.Fatalf("expected 1 attached entry, got %+v", res)
		}
		if r.PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("neutral rule text with a grant hint got polarity %q, want %q",
				r.PermissionPolarity, PermissionGrantOrRelax)
		}
	})

	t.Run("new_rule", func(t *testing.T) {
		e := newNeutralEntry("e-map-neutral-new")
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()

		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
			out := mapOutput{Mappings: []mapAssignment{{
				EntryID:            e.ID,
				Action:             "new",
				Kind:               "rule",
				Scope:              "global",
				Polarity:           "act",
				Text:               ruleText,
				CompactText:        ruleText,
				PermissionPolarity: PermissionGrantOrRelax,
			}}}
			b, _ := json.Marshal(out)
			return string(b), nil
		}}

		res, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "en", AsOfDay: asOf})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if res.Created != 1 {
			t.Fatalf("expected 1 created rule, got %+v", res)
		}
		var created *LedgerRule
		for _, r := range s.Rules {
			if r != nil && r.MergedInto == "" {
				created = r
				break
			}
		}
		if created == nil {
			t.Fatal("created rule not found in ledger state")
		}
		if created.PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("new neutral rule with a grant hint got polarity %q, want %q",
				created.PermissionPolarity, PermissionGrantOrRelax)
		}
	})
}
