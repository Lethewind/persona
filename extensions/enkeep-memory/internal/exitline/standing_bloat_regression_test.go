package exitline

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func synthUnlimitedReading(id string, sits []string, excludedProject string) *settle.ClaimsReading {
	groups := make([]settle.ClaimGroupReading, 0, len(sits))
	place := settle.PlaceApplicability{Value: settle.TriUnlimited}
	if excludedProject != "" {
		place.NotApplicableAt = []settle.Place{{System: settle.SystemPersona, Project: excludedProject}}
	}
	for _, s := range sits {
		groups = append(groups, settle.ClaimGroupReading{
			Group: entry.ClaimGroup{Sit: s},
			App: settle.Applicability{
				Place: place,
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		})
	}
	return &settle.ClaimsReading{ID: id, Groups: groups}
}

func synthEnSit(i int) string {
	if i < 12 {
		return fmt.Sprintf("only while firing stoneware batch-slot-%02d at peak heat", i)
	}
	return fmt.Sprintf("routine stoneware inspection batch-slot-%02d on upper rack", i)
}

func TestProhibitiveAndProtectedCarrierSituationsBoundedAndRecallPointer(t *testing.T) {
	cases := []struct {
		name       string
		lang       string
		prefix     string
		body       string
		exception  string
		excluded   string
		makeSit    func(i int) string
		wantSuffix string
		wantAbsent string
	}{
		{
			name:       "en_prohibitive_multi_leaf",
			lang:       "en",
			prefix:     "[Hard] ",
			body:       "Never vent kiln chamber valves before cooling completes",
			exception:  "unless emergency thermal relay trips",
			excluded:   "sandbox-kiln",
			makeSit:    synthEnSit,
			wantSuffix: "(45 situations total; see recall)",
			wantAbsent: "batch-slot-44",
		},
		{
			// Chinese locale uses pure synthetic ASCII labels plus repeated filler runes.
			name:       "zh_prohibitive_multi_leaf",
			lang:       "zh",
			prefix:     "[硬] ",
			body:       "Never open kiln valve before cool cycle " + strings.Repeat("甲", 4),
			exception:  "override-" + strings.Repeat("乙", 6),
			excluded:   "sandbox-kiln",
			makeSit:    func(i int) string { return fmt.Sprintf("slot-%02d-%s", i, strings.Repeat("确", 4)) },
			wantSuffix: "等 45 种情形，详见召回",
			wantAbsent: "slot-44",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sits := make([]string, 0, 45)
			for i := 0; i < 45; i++ {
				sits = append(sits, tc.makeSit(i))
			}
			r := synthUnlimitedReading("synth-kiln-"+tc.lang, sits, tc.excluded)
			res := FormatLine(Item{
				ID:                   "synth-kiln-" + tc.lang,
				Lane:                 "contract",
				Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
				Prefix:               tc.prefix,
				Body:                 tc.body,
				Situation:            "",
				Exception:            tc.exception,
				IsSynthesizedCarrier: true,
				ProtectedCore:        true,
				IsConfirmedHard:      true,
				Reading:              r,
			}, Options{Now: "2026-12-14", Lang: tc.lang, MaxBytes: 4096, MaxUTF8Bytes: 4096})

			if res.Dropped {
				t.Fatalf("carrier dropped unexpectedly: %+v", res)
			}
			if !res.MissingCarrierSituation {
				t.Fatalf("expected MissingCarrierSituation=true")
			}
			if !utf8.ValidString(res.Text) || len(res.Text) >= 900 {
				t.Fatalf("expected bounded valid UTF-8 line (< 900 B), got len=%d valid=%v text=%q", len(res.Text), utf8.ValidString(res.Text), res.Text)
			}
			for _, want := range []string{tc.body, tc.exception, tc.excluded, tc.wantSuffix} {
				if !strings.Contains(res.Text, want) {
					t.Fatalf("missing %q in bounded line: %q", want, res.Text)
				}
			}
			if strings.Contains(res.Text, tc.wantAbsent) {
				t.Fatalf("trailing enumerated situation %q leaked into bounded line: %q", tc.wantAbsent, res.Text)
			}
		})
	}
}

func TestSituationMergeDeduplicatesCountsAndRecognizesDeltaSuffixes(t *testing.T) {
	// 1. Identical summary strings deduplicate before hidden-count aggregation (30, not 58).
	dup := "alpha pass; beta pass (30 situations total; see recall)"
	gotDup := formatProtectedSituations([]string{dup, dup}, "en")
	if !strings.Contains(gotDup, "(30 situations total; see recall)") {
		t.Fatalf("identical summaries inflated count: %q", gotDup)
	}
	if strings.Count(gotDup, "situations total") != 1 {
		t.Fatalf("expected single summary suffix: %q", gotDup)
	}

	// 2. Overlapping summaries take max hidden count rather than summing (3 visible + max(48,48) = 51).
	gotOverlap := formatProtectedSituations([]string{
		"alpha pass; beta pass (50 situations total; see recall)",
		"alpha pass; gamma pass (50 situations total; see recall)",
	}, "en")
	if !strings.Contains(gotOverlap, "(51 situations total; see recall)") {
		t.Fatalf("overlapping summaries expected total 51 (max hidden), got %q", gotOverlap)
	}

	// 3. Merging two distinct 20-leaf carriers via FormatLines keeps one suffix and uses max hidden (6 + 17 = 23).
	sitsA := make([]string, 0, 20)
	sitsB := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		sitsA = append(sitsA, fmt.Sprintf("ceramic tray glaze pass alpha-%02d", i))
		sitsB = append(sitsB, fmt.Sprintf("ceramic tray glaze pass beta-%02d", i))
	}
	merged, _ := FormatLines([]Item{
		{
			ID:                   "synth-merge-a",
			Lane:                 "contract",
			Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
			Prefix:               "[Hard] ",
			Body:                 "Never stack damp stoneware mugs onto hot kiln shelves",
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
			Reading:              synthUnlimitedReading("synth-merge-a", sitsA, ""),
		},
		{
			ID:                   "synth-merge-b",
			Lane:                 "contract",
			Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
			Prefix:               "[Hard] ",
			Body:                 "Never stack damp stoneware mugs onto hot kiln shelves",
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
			Reading:              synthUnlimitedReading("synth-merge-b", sitsB, ""),
		},
	}, Options{Now: "2026-12-14", Lang: "en", MaxBytes: 4096, MaxUTF8Bytes: 4096})
	var emitted LineResult
	emittedCount := 0
	for _, r := range merged {
		if !r.Dropped {
			emitted = r
			emittedCount++
		}
	}
	if emittedCount != 1 {
		t.Fatalf("expected 1 emitted merged line, got %d: %+v", emittedCount, merged)
	}
	if strings.Count(emitted.Text, "situations total") != 1 || !strings.Contains(emitted.Text, "(23 situations total; see recall)") {
		t.Fatalf("expected single suffix with total 23, got %q", emitted.Text)
	}

	// 4. Delta suffixes ("+N more" and Chinese "另有 N 项") are parsed instead of treated as literal clauses.
	gotEnDelta := formatProtectedSituations([]string{"pass-a; pass-b; +4 more", "pass-a; pass-c; +2 more"}, "en")
	if strings.Contains(gotEnDelta, "+4 more") || strings.Contains(gotEnDelta, "+2 more") || !strings.Contains(gotEnDelta, "(7 situations total; see recall)") {
		t.Fatalf("english delta suffix not parsed cleanly: %q", gotEnDelta)
	}
	gotZhDelta := formatProtectedSituations([]string{"pass-a；pass-b；另有 5 项", "pass-a；pass-c；另有 3 项"}, "zh")
	if strings.Contains(gotZhDelta, "另有 5 项") || !strings.Contains(gotZhDelta, "等 8 种情形，详见召回") {
		t.Fatalf("chinese delta suffix not parsed cleanly: %q", gotZhDelta)
	}
}

func TestSingleOversizedAndSemicolonFreeSituationsStrictlyBounded(t *testing.T) {
	// 1. Semicolon-free comma/ideographic-comma list > 240 B splits and emits counted recall summary.
	var items []string
	for i := 0; i < 30; i++ {
		items = append(items, fmt.Sprintf("tray-bay-%02d-glaze-check", i))
	}
	gotComma := formatProtectedOwnSituation(strings.Join(items, "、"), "zh")
	if len(gotComma) > protectedBenignSitMaxBytes+64 || !strings.Contains(gotComma, "等 30 种情形，详见召回") {
		t.Fatalf("semicolon-free ideographic-comma list not bounded: len=%d text=%q", len(gotComma), gotComma)
	}

	// 2. Single delimiter-free benign clause (2,000 B) is truncated on a valid UTF-8 rune boundary with recall hint.
	hugeSingle := strings.Repeat("确", 700) // 2,100 UTF-8 bytes
	gotSingle := formatProtectedOwnSituation(hugeSingle, "zh")
	if !utf8.ValidString(gotSingle) || len(gotSingle) > protectedBenignSitMaxBytes+len("（详见召回）") || !strings.Contains(gotSingle, "（详见召回）") {
		t.Fatalf("oversized single benign situation escaped byte bound: len=%d valid=%v text=%q", len(gotSingle), utf8.ValidString(gotSingle), gotSingle)
	}
	// Re-formatting the already truncated single situation is idempotent (no stacked suffix).
	gotAgain := formatProtectedOwnSituation(gotSingle, "zh")
	if strings.Count(gotAgain, "详见召回") != 1 {
		t.Fatalf("re-formatted truncated situation stacked recall suffix: %q", gotAgain)
	}

	// 3. Single delimiter-free restrictive clause is strictly capped at protectedSitTotalMaxBytes + recall hint.
	hugeRestrict := "only during " + strings.Repeat("stoneware-firing-", 80)
	gotRestrict := formatProtectedSituations([]string{hugeRestrict, "other-stage"}, "en")
	if !utf8.ValidString(gotRestrict) || len(gotRestrict) > protectedSitTotalMaxBytes+48 || !strings.Contains(gotRestrict, "(2 situations total; see recall)") {
		t.Fatalf("oversized restrictive situation escaped byte bound: len=%d text=%q", len(gotRestrict), gotRestrict)
	}
}

func TestConfirmedHardCompactionShrinksSituationsAndNeverDropsSilently(t *testing.T) {
	// 1. Direct compactConfirmedHardProtected shrinks semicolon-separated situations while keeping full body and exception.
	zhBody := strings.Repeat("确", 60) + "-keep"
	zhExc := strings.Repeat("甲", 10)
	var zhSits []string
	for i := 0; i < 40; i++ {
		zhSits = append(zhSits, fmt.Sprintf("slot-%02d", i))
	}
	gotZh, omittedZh := compactConfirmedHardProtected(
		"[硬] ",
		zhBody,
		"[已截断]",
		0,
		320,
		[]conditionVariant{{situation: strings.Join(zhSits[:20], "；")}},
		[]string{strings.Join(zhSits[20:], "；")},
		nil,
		[]carrierException{{text: zhExc}},
		nil,
		false,
		false,
		"zh",
	)
	if omittedZh != 0 {
		t.Fatalf("expected omitted=0 when shrinking situations fits, got %d (%q)", omittedZh, gotZh)
	}
	if len(gotZh) > 320 || !utf8.ValidString(gotZh) {
		t.Fatalf("zh compacted line violated cap: len=%d valid=%v text=%q", len(gotZh), utf8.ValidString(gotZh), gotZh)
	}
	for _, want := range []string{zhBody, zhExc, "40 种情形，详见召回"} {
		if !strings.Contains(gotZh, want) {
			t.Fatalf("zh compacted line missing %q: %q", want, gotZh)
		}
	}
	if strings.Contains(gotZh, "[已截断]") {
		t.Fatalf("zh compacted line must not truncate full body: %q", gotZh)
	}

	// 2. Stage 1 fallback: when core fits (236 B) but even count-only marker (279 B) does not fit (cap=250 B),
	// omitted must be 1 so callers audit the dropped situation block (never silent).
	gotTight, omittedTight := compactConfirmedHardProtected(
		"[硬] ",
		zhBody,
		"[已截断]",
		0,
		250,
		nil,
		[]string{strings.Join(zhSits, "；")},
		nil,
		[]carrierException{{text: zhExc}},
		nil,
		false,
		false,
		"zh",
	)
	if omittedTight != 1 || len(gotTight) > 250 || !utf8.ValidString(gotTight) {
		t.Fatalf("stage 1 fallback must count dropped situation block (omitted=1) within cap=250: omitted=%d len=%d text=%q", omittedTight, len(gotTight), gotTight)
	}

	// 3. Stage 2: when body itself must be truncated and situations exist, retain count-only marker when room permits.
	longBody := "verify-glaze-seal " + strings.Repeat("x", 300)
	gotS2, omittedS2 := compactConfirmedHardProtected(
		"[Hard] ",
		longBody,
		"[已截断]",
		0,
		260,
		nil,
		[]string{"pass-a; pass-b; pass-c; pass-d"},
		nil,
		nil,
		nil,
		false,
		false,
		"en",
	)
	if omittedS2 != 0 || len(gotS2) > 260 || !strings.Contains(gotS2, "(4 situations total; see recall)") {
		t.Fatalf("stage 2 should keep count-only recall pointer when body fits minimum: omitted=%d len=%d text=%q", omittedS2, len(gotS2), gotS2)
	}

	// 4. End-to-end FormatLine (en) over tight MaxUTF8Bytes preserves full body and exception with omitted=0.
	enBody := strings.Repeat("verify-glaze-seal ", 10) + "before opening the kiln door"
	enExc := "unless safety supervisor signs override"
	enRes := FormatLine(Item{
		ID:                   "synth-hard-sit-en",
		Lane:                 "contract",
		Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
		Prefix:               "[Hard] ",
		Body:                 enBody,
		Exception:            enExc,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
		IsConfirmedHard:      true,
		Reading:              synthUnlimitedReading("synth-hard-sit-en", []string{"pass-a", "pass-b", "pass-c", "pass-d", "pass-e", "pass-f", "pass-g", "pass-h", "pass-i", "pass-j"}, "demo-shed"),
	}, Options{Now: "2026-12-14", Lang: "en", MaxBytes: 4096, MaxUTF8Bytes: 340})
	if enRes.Dropped || !enRes.HardLineCompacted || enRes.HardLineProtectedTrimmed || enRes.OmittedProtectedCount != 0 {
		t.Fatalf("unexpected flags on en confirmed-hard compaction: %+v", enRes)
	}
	if len(enRes.Text) > 340 || !utf8.ValidString(enRes.Text) {
		t.Fatalf("en compacted line violated cap: len=%d valid=%v text=%q", len(enRes.Text), utf8.ValidString(enRes.Text), enRes.Text)
	}
	for _, want := range []string{enBody, enExc, "demo-shed", "10 situations total; see recall"} {
		if !strings.Contains(enRes.Text, want) {
			t.Fatalf("en compacted line missing %q: %q", want, enRes.Text)
		}
	}
}

func TestMaxBytesRuneVsUTF8ByteCapAcrossLineClasses(t *testing.T) {
	// 2,000 repeated multi-byte runes = 6,000 UTF-8 bytes (> 4,096 B) yet <= 4,096 runes.
	cjk2000 := strings.Repeat("确", 2000)

	// 1. Recall contract (MaxBytes=4096 runes, MaxUTF8Bytes=0): never drops 1,366..4,096 CJK-rune lines.
	regRecall := FormatLine(Item{ID: "synth-reg-recall", Lane: "principle", Body: cjk2000}, Options{MaxBytes: 4096})
	if regRecall.Dropped || regRecall.Text != cjk2000 {
		t.Fatalf("recall path must keep 2,000-rune non-protected line intact: dropped=%v len=%d", regRecall.Dropped, len(regRecall.Text))
	}
	protRecall := FormatLine(Item{
		ID:                   "synth-prot-recall",
		Lane:                 "guardrail",
		Identity:             Identity{Tier: IdentityGuardrail, Status: StatusActive},
		Body:                 "keep",
		Exception:            cjk2000,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
	}, Options{MaxBytes: 4096})
	if protRecall.Dropped || !strings.Contains(protRecall.Text, cjk2000) {
		t.Fatalf("recall path must keep 2,000-rune non-confirmed protected line intact: dropped=%v len=%d", protRecall.Dropped, len(protRecall.Text))
	}

	// 2. Standing contract (MaxBytes=4096 runes, MaxUTF8Bytes=4096 bytes): byte-only overflow NEVER drops whole.
	regStand := FormatLine(Item{ID: "synth-reg-stand", Lane: "principle", Body: cjk2000}, Options{MaxBytes: 4096, MaxUTF8Bytes: 4096})
	if regStand.Dropped || !strings.Contains(regStand.Text, "[已截断]") || len(regStand.Text) > 4096 || !utf8.ValidString(regStand.Text) {
		t.Fatalf("standing non-protected byte-only overflow must truncate without dropping: dropped=%v len=%d valid=%v", regStand.Dropped, len(regStand.Text), utf8.ValidString(regStand.Text))
	}
	protStand := FormatLine(Item{
		ID:                   "synth-prot-stand",
		Lane:                 "guardrail",
		Identity:             Identity{Tier: IdentityGuardrail, Status: StatusActive},
		Prefix:               "[界] ",
		Body:                 "Keep kiln log before firing",
		Exception:            cjk2000,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
	}, Options{MaxBytes: 4096, MaxUTF8Bytes: 4096})
	if protStand.Dropped || !protStand.HardLineCompacted || !protStand.HardLineProtectedTrimmed || len(protStand.Text) > 4096 || !utf8.ValidString(protStand.Text) {
		t.Fatalf("standing non-confirmed protected byte-only overflow must use staged compaction without dropping: %+v", protStand)
	}
	if !strings.Contains(protStand.Text, "Keep kiln log before firing") {
		t.Fatalf("standing non-confirmed protected compaction lost body: %q", protStand.Text)
	}

	// 3. Confirmed-hard across aligned and unaligned UTF-8 byte caps (never drops, always valid UTF-8).
	for _, capBytes := range []int{4096, 100, 11, 2} {
		hard := FormatLine(Item{
			ID:                   fmt.Sprintf("synth-hard-cap-%d", capBytes),
			Lane:                 "contract",
			Identity:             Identity{Tier: IdentityHard, Status: StatusActive},
			Prefix:               "[硬] ",
			Body:                 cjk2000,
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
		}, Options{MaxBytes: 4096, MaxUTF8Bytes: capBytes})
		if hard.Dropped || len(hard.Text) > capBytes || !utf8.ValidString(hard.Text) {
			t.Fatalf("confirmed-hard cap=%d violated: dropped=%v len=%d valid=%v text=%q", capBytes, hard.Dropped, len(hard.Text), utf8.ValidString(hard.Text), hard.Text)
		}
	}

	// 4. Lines truly exceeding 4,096 runes still drop whole when non-protected or non-confirmed protected.
	cjk4200 := strings.Repeat("确", 4200)
	regOverRunes := FormatLine(Item{ID: "synth-reg-over-runes", Lane: "principle", Body: cjk4200}, Options{MaxBytes: 4096, MaxUTF8Bytes: 4096})
	if !regOverRunes.Dropped || regOverRunes.DropReason != DropOverBudget {
		t.Fatalf("non-protected >4,096-rune line must still drop over_budget: %+v", regOverRunes)
	}
	protOverRunes := FormatLine(Item{
		ID:                   "synth-prot-over-runes",
		Lane:                 "guardrail",
		Identity:             Identity{Tier: IdentityGuardrail, Status: StatusActive},
		Body:                 "keep",
		Exception:            cjk4200,
		IsSynthesizedCarrier: true,
		ProtectedCore:        true,
	}, Options{MaxBytes: 4096, MaxUTF8Bytes: 4096})
	if !protOverRunes.Dropped || protOverRunes.DropReason != DropOverBudget {
		t.Fatalf("non-confirmed protected >4,096-rune exception must still drop over_budget: %+v", protOverRunes)
	}

	// 5. Exact-boundary core (coreBytes == MaxUTF8Bytes) drops citation tail instead of treating rem=0 as uncapped.
	cite := settle.Citation{System: settle.SystemPersona, Place: settle.Place{System: settle.SystemPersona, Project: "kiln-a"}, Day: "2026-12-01", Ref: "chats/c1"}
	exactRes := FormatLine(Item{
		ID:                "synth-exact-cap",
		Lane:              "contract",
		Body:              "Check kiln latch",
		UnstatedCitations: []settle.Citation{cite},
	}, Options{Lang: "en", MaxBytes: 4096, MaxUTF8Bytes: len("Check kiln latch")})
	if exactRes.Dropped || !exactRes.TailDropped || exactRes.Text != "Check kiln latch" {
		t.Fatalf("exact-cap core must drop tail rather than append: %+v", exactRes)
	}
}
