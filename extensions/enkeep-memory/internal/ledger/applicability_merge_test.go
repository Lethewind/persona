package ledger

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func readLedgerJSONL[T any](t *testing.T, path string) []T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var v T
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

func TestApplicabilityMergeLedgerCompactsPreserveConditions(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	// 1. Prompt selection + model compact validation (drops condition -> falls back to full + exception;
	//    long verbatim-condition compact -> retained without 80-rune truncation).
	{
		st := &store.State{}
		s := NewState()
		s.Rules["lr-cond-1"] = &LedgerRule{
			ID:             "lr-cond-1",
			Kind:           KindRule,
			Scope:          "project:ProjectAlpha",
			Status:         StatusActive,
			Text:           "When modifying shared config files in ProjectAlpha, present a rollback plan first.",
			Exception:      "Emergency security patches may apply first and report after.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		s.Rules["lr-cond-2"] = &LedgerRule{
			ID:             "lr-cond-2",
			Kind:           KindRule,
			Scope:          "global",
			Status:         StatusActive,
			Text:           "In garden plots when the neighbor asks for fresh plums, pick directly in-season with full baskets and labels rather than pointing only to stored jars.",
			Exception:      "Pumpkins heavier than 2 kg may be left as a pickup note alongside the basket.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-12",
			LastEvidenceAt: "2026-12-02",
		}
		s.Rules["lr-cond-3"] = &LedgerRule{
			ID:             "lr-cond-3",
			Kind:           KindRule,
			Scope:          "global",
			Status:         StatusActive,
			Text:           "In garden plots when the neighbor asks for fresh plums, always gather a generous direct basket with complete labels and clear weights rather than pointing to stored jars.",
			Exception:      "Pumpkins heavier than 2 kg may be left as a pickup note alongside the basket.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-12",
			LastEvidenceAt: "2026-12-02",
		}
		var seenPrompt string
		longPreservingCompact := "In garden plots when the neighbor asks for fresh plums, pick directly with baskets and labels (Except: Pumpkins heavier than 2 kg may be left as a pickup note alongside the basket)."
		m := &rawMapModel{fn: func(_ context.Context, _ int, r model.Request, _ mapInput) (string, error) {
			seenPrompt = r.System
			out := mapOutput{
				Compacts: []mapCompact{
					{RuleID: "lr-cond-1", CompactText: "Present a rollback plan first."},
					{RuleID: "lr-cond-2", CompactText: "In garden plots, pick directly with full baskets and labels."},
					{RuleID: "lr-cond-3", CompactText: longPreservingCompact},
				},
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		}}
		if _, err := Map(context.Background(), st, s, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
			ApplicabilityMerge: ApplicabilityMergeOn,
		}); err != nil {
			t.Fatalf("Map on: %v", err)
		}
		if seenPrompt != mapScopedPrompt {
			t.Fatal("expected map_scoped.md prompt under applicability_merge=on")
		}
		r1 := s.Rules["lr-cond-1"].CompactText
		if !strings.Contains(r1, "ProjectAlpha") || !strings.Contains(r1, "Emergency security patches") {
			t.Fatalf("lr-cond-1 lost condition or exception: %q", r1)
		}
		r2 := s.Rules["lr-cond-2"].CompactText
		if strings.HasSuffix(r2, "…") || !strings.Contains(r2, "asks for fresh plums") || !strings.Contains(r2, "2 kg") {
			t.Fatalf("lr-cond-2 lost condition or was truncated: %q", r2)
		}
		r3 := s.Rules["lr-cond-3"].CompactText
		if r3 != longPreservingCompact {
			t.Fatalf("lr-cond-3 long verbatim-condition compact should stay intact without 80-rune truncation:\ngot:  %q\nwant: %q", r3, longPreservingCompact)
		}
	}

	// 2. Offline deterministic compaction under on mode preserves full text and exception without 65-rune clipping.
	{
		s := NewState()
		s.Rules["lr-off-1"] = &LedgerRule{
			ID:             "lr-off-1",
			Kind:           KindRule,
			Scope:          "project:ProjectAlpha",
			Status:         StatusActive,
			Text:           "在项目ProjectAlpha修改共享配置文件前，先给出完整回滚方案并等待确认，不要直接覆盖线上配置。",
			Exception:      "紧急安全热修可先执行后补报。",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		if _, err := Map(context.Background(), &store.State{}, s, MapOptions{
			Lang: "zh-Hans", Now: fixedNow, AsOfDay: "2026-12-06",
			ApplicabilityMerge: ApplicabilityMergeOn,
		}); err != nil {
			t.Fatalf("offline Map on: %v", err)
		}
		got := s.Rules["lr-off-1"].CompactText
		if strings.HasSuffix(got, "…") || !strings.Contains(got, "ProjectAlpha") || !strings.Contains(got, "紧急安全热修") {
			t.Fatalf("offline compact dropped condition/exception: %q", got)
		}
	}

	// 3. Shadow mode leaves legacy truncation effective and appends a per-run snapshot with byte delta.
	{
		dir := t.TempDir()
		s := NewState()
		s.Rules["lr-sh-1"] = &LedgerRule{
			ID:             "lr-sh-1",
			Kind:           KindRule,
			Scope:          "project:ProjectAlpha",
			Status:         StatusActive,
			Text:           "When modifying shared config files in ProjectAlpha, present a full rollback plan before making any edits.",
			Exception:      "Emergency security patches may apply first and report after.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		if _, err := Map(context.Background(), &store.State{}, s, MapOptions{
			Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06",
			ApplicabilityMerge: ApplicabilityMergeShadow,
			StateDir:           dir,
		}); err != nil {
			t.Fatalf("offline Map shadow: %v", err)
		}
		if len([]rune(s.Rules["lr-sh-1"].CompactText)) > compactMaxRunes {
			t.Fatalf("shadow mode must preserve legacy truncation, got %q", s.Rules["lr-sh-1"].CompactText)
		}
		shadowPath := filepath.Join(dir, ApplicabilityMergeShadowFile)
		fi, err := os.Stat(shadowPath)
		if err != nil {
			t.Fatalf("stat ledger shadow file: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("shadow perm = %#o, want 0600", perm)
		}
		snaps := readLedgerJSONL[LedgerShadowSnapshot](t, shadowPath)
		if len(snaps) != 1 {
			t.Fatalf("expected 1 shadow snapshot line, got %d", len(snaps))
		}
		if snaps[0].CompactsConditionsPreserved != 1 || snaps[0].FallbackBytesDelta <= 0 {
			t.Fatalf("unexpected ledger shadow snapshot: %+v", snaps[0])
		}
	}
}

func TestLedgerCompactGuardChineseAndPoles(t *testing.T) {
	// 1. Chinese leading/mid/trailing/single-clause condition counterexamples MUST fall back to full.
	mustFallback := []struct {
		name      string
		full      string
		exception string
		candidate string
	}{
		{
			name:      "zh_leading_drops_qualifier",
			full:      "处理花园月季的修剪时，先核对浇水记录",
			candidate: "修剪前先核对浇水记录",
		},
		{
			name:      "zh_trailing_condition_dropped",
			full:      "先核对浇水记录，再修剪花园月季",
			candidate: "先核对浇水记录",
		},
		{
			name:      "zh_single_clause_condition_dropped",
			full:      "改共享配置前先发回滚方案",
			candidate: "先发回滚方案",
		},
		{
			name:      "zh_mid_clause_condition_dropped",
			full:      "提交代码，仅在主干分支触发，必须附带回滚步骤",
			candidate: "提交代码必须附带回滚步骤",
		},
		{
			name:      "zh_single_clause_no_keyword_cue_dropped",
			full:      "送给邻居的果酱贴手写标签",
			candidate: "贴手写标签",
		},
		{
			name:      "zh_two_clause_unlabeled_topic_dropped",
			full:      "送给邻居的果酱，先撇浮沫再装罐",
			candidate: "先撇浮沫再装罐",
		},
		{
			name:      "en_trailing_when_clause_dropped",
			full:      "Present a rollback plan first when modifying shared config files",
			candidate: "Present a rollback plan first",
		},
		{
			name:      "separate_exception_paraphrased",
			full:      "在生产环境执行变更，先发回滚方案",
			exception: "紧急安全修复除外",
			candidate: "在生产环境执行变更，先发回滚方案（安全问题可跳过）",
		},
	}
	for _, tc := range mustFallback {
		got, fellBack := ensureConditionPreservingCompact(tc.full, tc.exception, tc.candidate)
		want := fullRuleWithException(tc.full, tc.exception)
		if !fellBack || got != want {
			t.Fatalf("%s: fellBack=%v got=%q, want fallback %q", tc.name, fellBack, got, want)
		}
	}

	// 2. Chinese compact that keeps condition clause verbatim and shortens only non-condition action passes.
	{
		full := "在生产环境执行变更，先详细整理并发送完整回滚方案和检查清单"
		cand := "在生产环境执行变更，先发回滚方案"
		got, fellBack := ensureConditionPreservingCompact(full, "", cand)
		if fellBack || got != cand {
			t.Fatalf("verbatim Chinese condition + shortened action should pass: fellBack=%v got=%q", fellBack, got)
		}
	}

	// 3. Deterministic Poles path under on mode must also pass guard (3rd pole or exception -> full).
	{
		s := NewState()
		s.Rules["lr-poles-3"] = &LedgerRule{
			ID:        "lr-poles-3",
			Kind:      KindRule,
			Scope:     "global",
			Status:    StatusActive,
			Text:      "Routine checks run automatically; staging deploys ask first; production deploys require two approvals.",
			Exception: "Emergency security patches may proceed immediately.",
			Poles: []Pole{
				{When: "routine checks", Choice: "run automatically"},
				{When: "staging deploys", Choice: "ask first"},
				{When: "production deploys", Choice: "two approvals"},
			},
			Origin:    OriginUserAuthored,
			FirstSeen: "2026-11-10",
		}
		s.Rules["lr-poles-2-exc"] = &LedgerRule{
			ID:        "lr-poles-2-exc",
			Kind:      KindRule,
			Scope:     "global",
			Status:    StatusActive,
			Text:      "Execute routine checks automatically, ask before publishing release tags.",
			Exception: "Emergency security fixes may apply first.",
			Poles: []Pole{
				{When: "routine checks", Choice: "execute directly"},
				{When: "release tags", Choice: "ask first"},
			},
			Origin:    OriginUserAuthored,
			FirstSeen: "2026-11-10",
		}
		ensureDeterministicCompactsScoped(s)
		if got := s.Rules["lr-poles-3"].CompactText; !strings.Contains(got, "two approvals") || !strings.Contains(got, "Emergency security patches") {
			t.Fatalf("3-pole rule lost 3rd pole or exception: %q", got)
		}
		if got := s.Rules["lr-poles-2-exc"].CompactText; !strings.Contains(got, "Emergency security fixes") {
			t.Fatalf("2-pole rule with exception lost exception: %q", got)
		}
	}
}

func TestLedgerSemanticMergeSuggestOnlyUnderOnAndShadowTelemetry(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	makeSetup := func(historyOnly bool) (*store.State, *State, model.Model) {
		era := ""
		if historyOnly {
			era = entry.EraHistory
		}
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-1": {
					ID: "e-1", Facet: entry.Interaction, Grain: entry.Action,
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/m1", Day: "2026-11-10", Workspace: "ProjectAlpha", Era: era}},
				},
				"e-2": {
					ID: "e-2", Facet: entry.Interaction, Grain: entry.Action,
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/m2", Day: "2026-11-12", Workspace: "ProjectBeta", Era: era}},
				},
			},
		}
		s := NewState()
		s.Rules["lr-keep"] = &LedgerRule{
			ID: "lr-keep", Kind: KindRule, Scope: "project:ProjectAlpha", Status: StatusActive,
			Text:   "When editing shared config in ProjectAlpha, present a rollback plan first.",
			Origin: OriginUserAuthored, EvidenceIDs: []string{"e-1"}, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-12-01",
		}
		s.Rules["lr-drop"] = &LedgerRule{
			ID: "lr-drop", Kind: KindRule, Scope: "project:ProjectBeta", Status: StatusActive,
			Text:   "Before changing staging config in ProjectBeta, present rollback instructions.",
			Origin: OriginUserAuthored, EvidenceIDs: []string{"e-2"}, FirstSeen: "2026-11-12", LastEvidenceAt: "2026-12-02",
		}
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			b, _ := json.Marshal(mapOutput{
				Merges: []mapMerge{{
					KeepID:      "lr-keep",
					DropIDs:     []string{"lr-drop"},
					Text:        "Present a rollback plan before config edits.",
					CompactText: "Present rollback plan.",
					Reason:      "similar rollback guidance",
				}},
			})
			return string(b), nil
		}}
		return st, s, m
	}

	// 1. On mode (live rules): NEVER rewrites keep.Text or retires lr-drop; writes deduped evidence + suggestion.
	{
		dir := t.TempDir()
		st, s, m := makeSetup(false)
		origKeep := s.Rules["lr-keep"].Text
		for pass := 0; pass < 2; pass++ {
			if _, err := Map(context.Background(), st, s, MapOptions{
				Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
				ApplicabilityMerge: ApplicabilityMergeOn, StateDir: dir,
			}); err != nil {
				t.Fatalf("Map on pass %d: %v", pass, err)
			}
		}
		if s.Rules["lr-keep"].Text != origKeep {
			t.Fatalf("on mode rewrote keep.Text: %q -> %q", origKeep, s.Rules["lr-keep"].Text)
		}
		if s.Rules["lr-drop"].Status != StatusActive || s.Rules["lr-drop"].MergedInto != "" {
			t.Fatalf("on mode retired drop rule: status=%q merged=%q", s.Rules["lr-drop"].Status, s.Rules["lr-drop"].MergedInto)
		}
		evs := readLedgerJSONL[PeriodicEvidenceRecord](t, filepath.Join(dir, PeriodicEvidenceFile))
		sugs := readLedgerJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile))
		if len(evs) != 1 || len(sugs) != 1 {
			t.Fatalf("expected 1 deduped evidence and 1 deduped suggestion across 2 runs, got ev=%d sug=%d", len(evs), len(sugs))
		}
		if sugs[0].Action != "merge_ledger_rules" || sugs[0].ProvenanceTotal != 2 {
			t.Fatalf("unexpected ledger suggestion: %+v", sugs[0])
		}
	}

	// 2. On mode (history-only rules): emits evidence but ZERO suggestions.
	{
		dir := t.TempDir()
		st, s, m := makeSetup(true)
		if _, err := Map(context.Background(), st, s, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
			ApplicabilityMerge: ApplicabilityMergeOn, StateDir: dir,
		}); err != nil {
			t.Fatalf("Map on history: %v", err)
		}
		evs := readLedgerJSONL[PeriodicEvidenceRecord](t, filepath.Join(dir, PeriodicEvidenceFile))
		sugs := readLedgerJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile))
		if len(evs) != 1 || len(sugs) != 0 {
			t.Fatalf("history-only ledger merge: want 1 evidence and 0 suggestions, got ev=%d sug=%d", len(evs), len(sugs))
		}
	}

	// 3. Shadow mode: executes legacy merge and records semantic_merges_deferred in shadow JSONL.
	{
		dir := t.TempDir()
		st, s, m := makeSetup(false)
		if _, err := Map(context.Background(), st, s, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
			ApplicabilityMerge: ApplicabilityMergeShadow, StateDir: dir,
		}); err != nil {
			t.Fatalf("Map shadow: %v", err)
		}
		if s.Rules["lr-drop"].Status != StatusRetired {
			t.Fatalf("shadow mode must execute legacy merge, got status=%q", s.Rules["lr-drop"].Status)
		}
		snaps := readLedgerJSONL[LedgerShadowSnapshot](t, filepath.Join(dir, ApplicabilityMergeShadowFile))
		if len(snaps) != 1 || snaps[0].SemanticMergesDeferred != 1 {
			t.Fatalf("expected 1 shadow snapshot with semantic_merges_deferred=1, got %+v", snaps)
		}
	}

	// 4. ENKEEP_APPLICABILITY_MERGE=on coerces ledger to shadow (uses legacy mapPrompt,
	//    executes legacy merge, writes shadow JSONL, writes NO periodic suggestions, and
	//    increments ApplicabilityMergeOnCoercedCount).
	{
		t.Setenv(ApplicabilityMergeEnv, "on")
		before := ApplicabilityMergeOnCoercedCount()
		dir := t.TempDir()
		st, s, _ := makeSetup(false)
		var seenPrompt string
		m := &rawMapModel{fn: func(_ context.Context, _ int, r model.Request, _ mapInput) (string, error) {
			seenPrompt = r.System
			b, _ := json.Marshal(mapOutput{
				Merges: []mapMerge{{
					KeepID:      "lr-keep",
					DropIDs:     []string{"lr-drop"},
					Text:        "Present a rollback plan before config edits.",
					CompactText: "Present rollback plan.",
					Reason:      "similar rollback guidance",
				}},
			})
			return string(b), nil
		}}
		if _, err := Map(context.Background(), st, s, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
			ApplicabilityMerge: ApplicabilityMergeOff, StateDir: dir,
		}); err != nil {
			t.Fatalf("Map env=on: %v", err)
		}
		if seenPrompt != mapPrompt {
			t.Fatal("env=on must coerce ledger to shadow and keep legacy mapPrompt")
		}
		if s.Rules["lr-drop"].Status != StatusRetired {
			t.Fatalf("env=on must execute shadow (legacy merge), got status=%q", s.Rules["lr-drop"].Status)
		}
		if ApplicabilityMergeOnCoercedCount() <= before {
			t.Fatalf("ledger ApplicabilityMergeOnCoercedCount did not increment: before=%d after=%d", before, ApplicabilityMergeOnCoercedCount())
		}
		if sugs := readLedgerJSONL[PeriodicSuggestionRecord](t, filepath.Join(dir, PeriodicSuggestionsFile)); len(sugs) != 0 {
			t.Fatalf("env=on coerced to shadow must not emit periodic suggestions, got %d", len(sugs))
		}
		snaps := readLedgerJSONL[LedgerShadowSnapshot](t, filepath.Join(dir, ApplicabilityMergeShadowFile))
		if len(snaps) != 1 || snaps[0].SemanticMergesDeferred != 1 {
			t.Fatalf("expected 1 shadow snapshot from ledger env=on coercion, got %+v", snaps)
		}
	}
}

// TestLedgerShadowMatchesOffByteIdentical verifies that both offline and
// model-assisted ledger.Map produce byte-identical ledger State and store
// Entries across off, shadow, and ENKEEP_APPLICABILITY_MERGE=on, while proving
// shadow actually executed and emitted non-empty telemetry snapshots.
func TestLedgerShadowMatchesOffByteIdentical(t *testing.T) {
	fixedNow := func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	runBoth := func(optMode, envMode string) (offlineState, modelState, modelEntries []byte, snaps []LedgerShadowSnapshot) {
		t.Setenv(ApplicabilityMergeEnv, envMode)
		dir := t.TempDir()

		// 1. Offline deterministic compaction path.
		sOff := NewState()
		sOff.Rules["lr-off"] = &LedgerRule{
			ID: "lr-off", Kind: KindRule, Scope: "project:ProjectAlpha", Status: StatusActive,
			Text:           "When modifying shared config files in ProjectAlpha, present a full rollback plan before making any edits.",
			Exception:      "Emergency security patches may apply first and report after.",
			Origin:         OriginUserAuthored,
			FirstSeen:      "2026-11-10",
			LastEvidenceAt: "2026-12-01",
		}
		if _, err := Map(context.Background(), &store.State{}, sOff, MapOptions{
			Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06",
			ApplicabilityMerge: optMode, StateDir: dir,
		}); err != nil {
			t.Fatalf("offline Map(%s/%s): %v", optMode, envMode, err)
		}
		offlineState, _ = json.Marshal(sOff)

		// 2. Model-assisted compact + semantic merge path.
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"e-1": {
					ID: "e-1", Facet: entry.Interaction, Grain: entry.Action,
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/m1", Day: "2026-11-10", Workspace: "ProjectAlpha"}},
				},
				"e-2": {
					ID: "e-2", Facet: entry.Interaction, Grain: entry.Action,
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/m2", Day: "2026-11-12", Workspace: "ProjectBeta"}},
				},
			},
		}
		sMod := NewState()
		sMod.Rules["lr-keep"] = &LedgerRule{
			ID: "lr-keep", Kind: KindRule, Scope: "project:ProjectAlpha", Status: StatusActive,
			Text:   "When editing shared config in ProjectAlpha, present a rollback plan first.",
			Origin: OriginUserAuthored, EvidenceIDs: []string{"e-1"}, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-12-01",
		}
		sMod.Rules["lr-drop"] = &LedgerRule{
			ID: "lr-drop", Kind: KindRule, Scope: "project:ProjectBeta", Status: StatusActive,
			Text:   "Before changing staging config in ProjectBeta, present rollback instructions.",
			Origin: OriginUserAuthored, EvidenceIDs: []string{"e-2"}, FirstSeen: "2026-11-12", LastEvidenceAt: "2026-12-02",
		}
		m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, _ mapInput) (string, error) {
			b, _ := json.Marshal(mapOutput{
				Merges: []mapMerge{{
					KeepID:      "lr-keep",
					DropIDs:     []string{"lr-drop"},
					Text:        "Present a rollback plan before config edits.",
					CompactText: "Present rollback plan.",
					Reason:      "similar rollback guidance",
				}},
			})
			return string(b), nil
		}}
		if _, err := Map(context.Background(), st, sMod, MapOptions{
			Model: m, Lang: "en", Now: fixedNow, AsOfDay: "2026-12-06", Force: true,
			ApplicabilityMerge: optMode, StateDir: dir,
		}); err != nil {
			t.Fatalf("model Map(%s/%s): %v", optMode, envMode, err)
		}
		modelState, _ = json.Marshal(sMod)
		modelEntries, _ = json.Marshal(st.Entries)
		snaps = readLedgerJSONL[LedgerShadowSnapshot](t, filepath.Join(dir, ApplicabilityMergeShadowFile))
		return offlineState, modelState, modelEntries, snaps
	}

	offA, offB, offE, offSnaps := runBoth(ApplicabilityMergeOff, "")
	if len(offSnaps) != 0 {
		t.Fatalf("off mode wrote unexpected shadow snapshots: %+v", offSnaps)
	}
	for _, tc := range []struct {
		name, optMode, envMode string
	}{
		{"shadow", ApplicabilityMergeShadow, ""},
		{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
	} {
		gotA, gotB, gotE, snaps := runBoth(tc.optMode, tc.envMode)
		if !bytes.Equal(offA, gotA) {
			t.Fatalf("%s offline ledger state diverged from off:\noff: %s\ngot: %s", tc.name, string(offA), string(gotA))
		}
		if !bytes.Equal(offB, gotB) {
			t.Fatalf("%s model ledger state diverged from off:\noff: %s\ngot: %s", tc.name, string(offB), string(gotB))
		}
		if !bytes.Equal(offE, gotE) {
			t.Fatalf("%s store entries diverged from off:\noff: %s\ngot: %s", tc.name, string(offE), string(gotE))
		}
		sawCompact, sawMerge := false, false
		for _, sn := range snaps {
			if sn.CompactsConditionsPreserved >= 1 {
				sawCompact = true
			}
			if sn.SemanticMergesDeferred >= 1 {
				sawMerge = true
			}
		}
		if !sawCompact || !sawMerge {
			t.Fatalf("%s shadow must prove execution (compact=%v merge=%v): %+v", tc.name, sawCompact, sawMerge, snaps)
		}
	}
}
