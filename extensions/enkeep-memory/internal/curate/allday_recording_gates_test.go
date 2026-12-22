package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestExtractRecordingContentDayRecapTimelineAndActions(t *testing.T) {
	// Realistic day-recap JSON structure: 1-line summary + timeline[] + actions[] + gaps[],
	// paired with a 1-line Summary. Extraction must keep full timeline points and actions (>2 lines).
	recap := json.RawMessage(`{
		"day": "2026-12-08",
		"summary": "Completed storage gateway design sync and CI runner capacity check.",
		"markdown": "## Day Recap\n- Storage gateway sync\n- CI runner capacity",
		"timeline": [
			{
				"from": "09:30",
				"to": "10:15",
				"kind": "meeting",
				"title": "Storage Gateway Design Sync",
				"meeting": "synth-mtg-001",
				"points": [
					"Split write-ahead log compaction from request serving",
					"Target p99 write latency under 15ms on staging cluster"
				]
			},
			{
				"from": "14:00",
				"to": "14:40",
				"kind": "work",
				"title": "CI Runner Capacity Review",
				"points": [
					"Add two build workers before release freeze",
					"Archive stale container layers nightly"
				]
			}
		],
		"actions": [
			{
				"at": "10:12",
				"id": "act-1",
				"what": "Publish gateway compaction benchmark report",
				"who": "Kappa Fauxley",
				"by": "2026-12-10"
			},
			{
				"at": "14:35",
				"id": "act-2",
				"what": "Configure nightly layer pruning cron job"
			}
		],
		"gaps": [
			{
				"from": "12:00",
				"to": "13:30",
				"reason": "no_audio"
			}
		]
	}`)

	detail := wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-synth-day-101",
		Meta:    json.RawMessage(`{"id":"rec-synth-day-101","kind":"day","started_at":"2026-12-08T09:00:00Z"}`),
		Recap:   recap,
		Summary: "Completed storage gateway design sync and CI runner capacity check.",
		Recent:  "RAW_TRANSCRIPT_SHOULD_NOT_BE_NEEDED",
	}

	lines, _, _, startedAt := extractRecordingContent(detail, time.UTC)
	if len(lines) <= 2 {
		t.Fatalf("extractRecordingContent returned %d lines (%v), want > 2 lines", len(lines), lines)
	}
	if startedAt.Format("2006-01-02") != "2026-12-08" {
		t.Errorf("startedAt = %s, want 2026-12-08", startedAt.Format("2006-01-02"))
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"摘要：Completed storage gateway design sync and CI runner capacity check.",
		"记录：[09:30-10:15] Storage Gateway Design Sync",
		"要点：Split write-ahead log compaction from request serving",
		"要点：Target p99 write latency under 15ms on staging cluster",
		"记录：[14:00-14:40] CI Runner Capacity Review",
		"要点：Add two build workers before release freeze",
		"行动项：[10:12] Publish gateway compaction benchmark report [截止：2026-12-10] (who: Kappa Fauxley)",
		"行动项：[14:35] Configure nightly layer pruning cron job",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("extracted day recap missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "RAW_TRANSCRIPT_SHOULD_NOT_BE_NEEDED") {
		t.Errorf("rich structured recap should not append raw Recent transcript:\n%s", joined)
	}
}

func TestExtractRecordingContentLegacyEntriesAndMinimalSummarySupplement(t *testing.T) {
	// 1. Legacy entries[] + todos[] remain backward-compatible.
	legacyDetail := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-synth-legacy-102",
		Meta: json.RawMessage(`{"id":"rec-synth-legacy-102","kind":"day"}`),
		Recap: json.RawMessage(`{
			"title": "Build Sync Recap",
			"summary": "Verified release pipeline stages.",
			"entries": [{"time": "11:00", "title": "Pipeline", "text": "Canary rollout passed smoke checks"}],
			"todos": [{"what": "Update deployment playbook", "who": "Kappa Fauxley", "due_date": "2026-12-12"}]
		}`),
	}
	legacyLines, _, title, _ := extractRecordingContent(legacyDetail, time.UTC)
	if title != "Build Sync Recap" {
		t.Errorf("legacy title = %q, want Build Sync Recap", title)
	}
	legacyJoined := strings.Join(legacyLines, "\n")
	for _, want := range []string{
		"标题：Build Sync Recap",
		"摘要：Verified release pipeline stages.",
		"记录：[11:00] Pipeline：Canary rollout passed smoke checks",
		"待办：Update deployment playbook [截止：2026-12-12] (who: Kappa Fauxley)",
	} {
		if !strings.Contains(legacyJoined, want) {
			t.Errorf("legacy recap missing %q in:\n%s", want, legacyJoined)
		}
	}

	// 2. Minimal 1-line Recap summary with no structured timeline/actions/entries falls back
	// to multi-line markdown when present.
	mdRecapDetail := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-synth-md-103",
		Meta: json.RawMessage(`{"id":"rec-synth-md-103","kind":"day"}`),
		Recap: json.RawMessage(`{
			"day": "2026-12-08",
			"summary": "Brief one-line recap stub.",
			"markdown": "## Timeline\n- 10:00 Reviewed cache eviction policy\n- 15:00 Audited shard rebalancing logs"
		}`),
	}
	mdLines, _, _, _ := extractRecordingContent(mdRecapDetail, time.UTC)
	if len(mdLines) <= 2 {
		t.Fatalf("markdown fallback returned %d lines (%v), want > 2", len(mdLines), mdLines)
	}
	if !strings.Contains(strings.Join(mdLines, "\n"), "Reviewed cache eviction policy") {
		t.Errorf("markdown fallback missing detail lines: %v", mdLines)
	}

	// 3. Minimal 1-line Recap summary with no structured blocks and no markdown supplements
	// with Recent transcript excerpt (protected by maxRecordingTextRunes).
	recapStubDetail := wire.KBDetail{
		Kind:   "recordings",
		ID:     "rec-synth-stub-104",
		Meta:   json.RawMessage(`{"id":"rec-synth-stub-104","kind":"day"}`),
		Recap:  json.RawMessage(`{"day":"2026-12-08","summary":"Short recap summary."}`),
		Recent: "09:10 discussed query planner indexing\n09:15 confirmed read replica lag dropped\n09:20 agreed to schedule load test",
	}
	stubLines, _, _, _ := extractRecordingContent(recapStubDetail, time.UTC)
	if len(stubLines) <= 2 {
		t.Fatalf("minimal recap stub returned %d lines (%v), want > 2 with Recent supplement", len(stubLines), stubLines)
	}
	if !strings.Contains(strings.Join(stubLines, "\n"), "confirmed read replica lag dropped") {
		t.Errorf("minimal recap stub missing Recent supplement: %v", stubLines)
	}

	// 4. All-day recording with no Recap and only 1-line Summary supplements with Recent.
	daySummaryOnly := wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-synth-day-sum-105",
		Meta:    json.RawMessage(`{"id":"rec-synth-day-sum-105","kind":"day"}`),
		Summary: "One-line summary for all-day recording.",
		Recent:  "10:00 inspected telemetry ingestion queue\n10:05 tuned batch flush interval to 500ms",
	}
	daySumLines, _, _, _ := extractRecordingContent(daySummaryOnly, time.UTC)
	if len(daySumLines) <= 2 {
		t.Fatalf("all-day 1-line summary returned %d lines (%v), want > 2 with Recent supplement", len(daySumLines), daySumLines)
	}
	if !strings.Contains(strings.Join(daySumLines, "\n"), "tuned batch flush interval") {
		t.Errorf("all-day 1-line summary missing Recent supplement: %v", daySumLines)
	}
}

func TestExtractRecordingContentDayRecapRuneCap(t *testing.T) {
	// Construct a large day recap with many timeline blocks exceeding maxRecordingTextRunes.
	var items []string
	for i := 0; i < 160; i++ {
		pt := fmt.Sprintf("Event %03d benchmark note: %s", i, strings.Repeat("x", 120))
		items = append(items, fmt.Sprintf(`{"from":"09:00","to":"09:05","kind":"work","title":"Block %03d","points":[%q]}`, i, pt))
	}
	rawRecap := fmt.Sprintf(`{"day":"2026-12-08","summary":"High-volume engineering day.","timeline":[%s]}`, strings.Join(items, ","))
	detail := wire.KBDetail{
		Kind:  "recordings",
		ID:    "rec-synth-cap-106",
		Meta:  json.RawMessage(`{"id":"rec-synth-cap-106","kind":"day"}`),
		Recap: json.RawMessage(rawRecap),
	}
	lines, _, _, _ := extractRecordingContent(detail, time.UTC)
	if len(lines) <= 2 {
		t.Fatalf("capped recap returned %d lines, want > 2", len(lines))
	}
	totalRunes := utf8.RuneCountInString(strings.Join(lines, "\n"))
	if totalRunes > maxRecordingTextRunes+20 {
		t.Errorf("capped recap runes = %d, exceeds maxRecordingTextRunes (%d)", totalRunes, maxRecordingTextRunes)
	}
}

func TestRecordingFactAboutOwnerGateFourBranches(t *testing.T) {
	owner := []string{"Psi Synthex", "Psi"}

	recUnit := &Unit{
		Ref:    "recordings/synth-day-gate-01",
		Entity: "recordings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-gate-01", Kind: "day"},
		Who: map[int]string{
			1: "",
			2: entry.WhoSelf,
			3: "person:kb-other",
		},
	}
	if !speaker.IsAllDayRecording(speakerUnit(recUnit)) {
		t.Fatal("precondition: speakerUnit(recUnit) must satisfy speaker.IsAllDayRecording")
	}

	// Branch 1: Recording + About refers to owner (name, alias, "self", "本人", "people/self")
	// + only unattributed or third-party lines -> deterministic reject RejRecordingSelfFactNoSelfSpeaker.
	for _, about := range []string{"Psi Synthex", "Psi", "self", "本人", "people/self"} {
		it := schema.Item{About: about, Claim: "下季度负责存储网关迁移排期"}
		if got := recordingFactAboutOwnerGate(recUnit, it, []store.Evidence{{N: 1}}, owner); got != RejRecordingSelfFactNoSelfSpeaker {
			t.Errorf("branch 1 (unattributed, about=%q): got %q, want %q", about, got, RejRecordingSelfFactNoSelfSpeaker)
		}
		if got := recordingFactAboutOwnerGate(recUnit, it, []store.Evidence{{N: 3}}, owner); got != RejRecordingSelfFactNoSelfSpeaker {
			t.Errorf("branch 1 (other speaker, about=%q): got %q, want %q", about, got, RejRecordingSelfFactNoSelfSpeaker)
		}
		if it.About != about {
			t.Errorf("gate must never clear or mutate About: got %q, want %q", it.About, about)
		}
	}

	// Branch 2: Recording + About refers to owner + at least one cited line has u.Who[n] == WhoSelf -> allow.
	itOwner := schema.Item{About: "Psi Synthex", Claim: "下季度负责存储网关迁移排期"}
	if got := recordingFactAboutOwnerGate(recUnit, itOwner, []store.Evidence{{N: 1}, {N: 2}}, owner); got != "" {
		t.Errorf("branch 2 (mixed with self line): got %q, want empty", got)
	}
	itSelf := schema.Item{About: "self", Claim: "下季度负责存储网关迁移排期"}
	if got := recordingFactAboutOwnerGate(recUnit, itSelf, []store.Evidence{{N: 2}}, owner); got != "" {
		t.Errorf("branch 2 (self label + self line): got %q, want empty", got)
	}

	// Branch 3: Recording + About is external project or third party + unattributed line -> allow.
	for _, about := range []string{"project-x", "Storage Gateway", "Kappa Fauxley", "projects/px"} {
		itExt := schema.Item{About: about, Claim: "下月切换到新的索引分片方案"}
		if got := recordingFactAboutOwnerGate(recUnit, itExt, []store.Evidence{{N: 1}}, owner); got != "" {
			t.Errorf("branch 3 (external about=%q): got %q, want empty", about, got)
		}
	}

	// Branch 4: Non-recording unit does not trigger the gate even when About refers to owner
	// and cited line is unattributed.
	chatUnit := &Unit{
		Ref:    "chats/synth-dm-gate-01",
		Entity: "chats",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-dm-gate-01", Kind: "dm"},
		Who:    map[int]string{1: ""},
	}
	if got := recordingFactAboutOwnerGate(chatUnit, itOwner, []store.Evidence{{N: 1}}, owner); got != "" {
		t.Errorf("branch 4 (non-recording chat): got %q, want empty", got)
	}
}

func TestIngestRecordingFactAboutOwnerGateRejectsAndAccounts(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	u := &Unit{
		Ref:    "recordings/synth-day-ingest-01",
		Entity: "recordings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-ingest-01", Kind: "day"},
		Lines: []norm.Line{
			{N: 1, Speaker: "", Body: "会议讨论提到 Psi Synthex 下季度接手镜像构建流水线维护，project-x 下周三开启压测"},
			{N: 2, Speaker: norm.Me, Body: "确认下季度负责存储网关迁移排期"},
		},
		Who: map[int]string{
			1: "",
			2: entry.WhoSelf,
		},
	}
	d := triage.Decision{
		Chat:  u.Ref,
		Shown: map[int]bool{1: true, 2: true},
		Tier:  triage.TierOwn,
	}

	// Fact 1: about owner, cites only unattributed line 1 (which mentions owner name, so itemGate
	// would otherwise pass it). Must be rejected with RejRecordingSelfFactNoSelfSpeaker.
	fBlocked := schema.Item{
		About:        "Psi Synthex",
		Kind:         "role",
		Claim:        "下季度接手镜像构建流水线维护",
		Moment:       "kb_lookup",
		Impact:       "查询镜像构建维护归属时给出负责人安排",
		ImpactObject: "镜像构建流水线",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: 1, Quote: "Psi Synthex 下季度接手镜像构建流水线维护"}},
	}
	// Fact 2: about owner, cites unattributed line 1 + self-attributed line 2 -> allowed.
	fAllowedSelf := schema.Item{
		About:        "Psi Synthex",
		Kind:         "role",
		Claim:        "下季度负责存储网关迁移排期",
		Moment:       "kb_lookup",
		Impact:       "规划存储网关迁移节点时同步排期负责人",
		ImpactObject: "存储网关迁移",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence: []schema.Evidence{
			{N: 1, Quote: "Psi Synthex 下季度接手镜像构建流水线维护"},
			{N: 2, Quote: "确认下季度负责存储网关迁移排期"},
		},
	}
	// Fact 3: about external project, cites only unattributed line 1 -> allowed.
	fAllowedProject := schema.Item{
		About:        "project-x",
		Kind:         "status",
		Claim:        "project-x 下周三开启压测",
		Moment:       "kb_lookup",
		Impact:       "安排发布窗口时核对 project-x 的压测日期",
		ImpactObject: "project-x",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: 1, Quote: "project-x 下周三开启压测"}},
	}

	d8ingest(t, c, u, d, schema.DailyOutput{
		Facts: []schema.Item{fBlocked, fAllowedSelf, fAllowedProject},
	}, nil)

	if got := rejected(c, fBlocked.Claim); got != RejRecordingSelfFactNoSelfSpeaker {
		t.Fatalf("blocked owner recording fact rejected = %q, want %q (all rejections=%+v)", got, RejRecordingSelfFactNoSelfSpeaker, c.St.S.Rejections)
	}
	if kept(c, fBlocked.Claim) || entryWith(c, fBlocked.Claim) != nil {
		t.Errorf("blocked owner recording fact must not be persisted")
	}
	if !kept(c, fAllowedSelf.Claim) || entryWith(c, fAllowedSelf.Claim) == nil {
		t.Errorf("self-cited owner recording fact should be persisted; rejected=%q", rejected(c, fAllowedSelf.Claim))
	}
	if !kept(c, fAllowedProject.Claim) || entryWith(c, fAllowedProject.Claim) == nil {
		t.Errorf("external project recording fact should be persisted; rejected=%q", rejected(c, fAllowedProject.Claim))
	}
}

func TestAllDayRecordingCorrectionStaysChannelASR(t *testing.T) {
	correctionQuote := "搞错了，部署窗口不是周三，是周四"
	u := &Unit{
		Ref:    "recordings/synth-day-asr-01",
		Entity: "recordings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-asr-01", Kind: "day"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: correctionQuote}},
		Who:    map[int]string{1: entry.WhoSelf},
	}

	// Variant 1: correction cue regex hit on an all-day recording self line.
	ev := deriveOneEvidence(t, u, correctionQuote, false)
	if ev.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("all-day recording correction authority = %q, want %q", ev.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: u.Entity}); ch != entry.ChannelASR {
		t.Fatalf("all-day recording channel = %q, want %q (C3 ceiling)", ch, entry.ChannelASR)
	}

	// Variant 2: explicit isCorrection=true on a non-standard-Ref all-day recording.
	// isRecordingUnit must still detect it via Kind="day" and cap authority at AuthDirectSelfStatement.
	uNonStd := &Unit{
		Ref:    "archive/synth-day-asr-02",
		Entity: "",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-asr-02", Kind: "day"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: correctionQuote}},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	if !isRecordingUnit(uNonStd) {
		t.Fatal("isRecordingUnit must detect non-standard-ref all-day recording via Kind=day")
	}
	ev2 := deriveOneEvidence(t, uNonStd, correctionQuote, true)
	if ev2.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("non-standard-ref day recording authority = %q, want %q", ev2.Authority, entry.AuthDirectSelfStatement)
	}
	// When Entity is "recordings" (standard recording unit), ChannelOf also enforces C3 even on a non-standard Ref.
	uNonStdRec := *uNonStd
	uNonStdRec.Entity = "recordings"
	ev3 := deriveOneEvidence(t, &uNonStdRec, correctionQuote, true)
	if ev3.Authority != entry.AuthDirectSelfStatement {
		t.Fatalf("non-standard-ref recording entity authority = %q, want %q", ev3.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev3, entry.UnitMeta{Kind: uNonStdRec.Entity}); ch != entry.ChannelASR {
		t.Fatalf("non-standard-ref recording entity channel = %q, want %q", ch, entry.ChannelASR)
	}
}

func TestMeetingsEntityWithDayTagNotRecordingUnit(t *testing.T) {
	u := &Unit{
		Ref:    "meetings/synth-mtg-day-01",
		Entity: "meetings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-mtg-day-01", Kind: "day", Tags: []string{"全天"}},
	}
	if speaker.IsAllDayRecording(speakerUnit(u)) {
		t.Fatal("speaker.IsAllDayRecording(meetings, kind=day, tag=全天) = true, want false")
	}
	if isRecordingUnit(u) {
		t.Fatal("isRecordingUnit(meetings, kind=day, tag=全天) = true, want false")
	}
}

func TestExtractRecordingContentFlexiblePointsNonArrayGapsAndMinimalStructuredMarkdown(t *testing.T) {
	// 1. timeline[].points as single string, array of objects, single object, and null,
	// paired with a non-array gaps field so none of these shapes drop events or break recap decoding.
	detail := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-synth-flex-201",
		Meta: json.RawMessage(`{"id":"rec-synth-flex-201","kind":"day"}`),
		Recap: json.RawMessage(`{
			"day": "2026-12-08",
			"summary": "Reviewed cluster failover and storage replication.",
			"gaps": {"reason": "non_array_gap_payload"},
			"timeline": [
				{
					"from": "09:00",
					"to": "09:30",
					"kind": "work",
					"title": "Single String Points Block",
					"points": "Verified leader election timeout\nChecked quorum recovery logs"
				},
				{
					"from": "10:00",
					"to": "10:30",
					"kind": "meeting",
					"title": "Object Array Points Block",
					"points": [
						{"text": "Trimmed stale snapshots on replica-2", "who": "Kappa Fauxley"},
						{"text": "Confirmed WAL flush interval"}
					]
				},
				{
					"from": "11:00",
					"to": "11:20",
					"kind": "work",
					"title": "Single Object Point Block",
					"points": {"text": "Updated staging alert rule", "who": "Kappa Fauxley"}
				},
				{
					"from": "15:00",
					"to": "15:20",
					"kind": "work",
					"title": "Null Points Block",
					"points": null
				}
			]
		}`),
	}
	lines, _, _, _ := extractRecordingContent(detail, time.UTC)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"记录：[09:00-09:30] Single String Points Block",
		"要点：Verified leader election timeout",
		"要点：Checked quorum recovery logs",
		"记录：[10:00-10:30] Object Array Points Block",
		"要点：Trimmed stale snapshots on replica-2 (who: Kappa Fauxley)",
		"要点：Confirmed WAL flush interval",
		"记录：[11:00-11:20] Single Object Point Block",
		"要点：Updated staging alert rule (who: Kappa Fauxley)",
		"记录：[15:00-15:20] Null Points Block",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("flexible recap missing %q in:\n%s", want, joined)
		}
	}

	// 2. Minimal structured recap (<=2 lines: 1-line summary + 1 point-less timeline title)
	// prefers multi-line markdown over noisy raw Recent transcript.
	minStructDetail := wire.KBDetail{
		Kind: "recordings",
		ID:   "rec-synth-minstruct-202",
		Meta: json.RawMessage(`{"id":"rec-synth-minstruct-202","kind":"day"}`),
		Recap: json.RawMessage(`{
			"day": "2026-12-08",
			"summary": "Brief recap headline.",
			"gaps": "none",
			"timeline": [{"from": "09:30", "to": "10:00", "title": "Storage Sync"}],
			"markdown": "## Day Recap\n- 09:30 Storage Sync: validated compaction queue depth\n- 14:00 Pipeline Review: adjusted retry backoff\n- 16:00 Action: publish rollout checklist"
		}`),
		Recent: "RAW_TRANSCRIPT_MUST_NOT_APPEAR",
	}
	minLines, _, _, _ := extractRecordingContent(minStructDetail, time.UTC)
	if len(minLines) <= 2 {
		t.Fatalf("minimal structured recap with markdown returned %d lines (%v), want > 2", len(minLines), minLines)
	}
	minJoined := strings.Join(minLines, "\n")
	if !strings.Contains(minJoined, "validated compaction queue depth") {
		t.Errorf("expected multi-line markdown content in:\n%s", minJoined)
	}
	if strings.Contains(minJoined, "RAW_TRANSCRIPT_MUST_NOT_APPEAR") {
		t.Errorf("minimal structured recap with rich markdown should not append raw Recent:\n%s", minJoined)
	}
}

func TestRecordingFactAboutOwnerGateResolvesOwnerPersonID(t *testing.T) {
	owner := []string{"Psi Synthex", "Psi"}
	k := &known{
		people: map[string]string{
			"p-owner-1": "Psi Synthex",
			"p-other-1": "Kappa Fauxley",
		},
	}
	recUnit := &Unit{
		Ref:    "recordings/synth-day-pid-01",
		Entity: "recordings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-pid-01", Kind: "day"},
		Who: map[int]string{
			1: "",
			2: entry.WhoSelf,
		},
	}

	for _, about := range []string{"people/p-owner-1", "person:p-owner-1"} {
		it := schema.Item{About: about, Claim: "下季度负责存储网关迁移排期"}
		if got := recordingFactAboutOwnerGateWithKnown(recUnit, k, it, []store.Evidence{{N: 1}}, owner); got != RejRecordingSelfFactNoSelfSpeaker {
			t.Errorf("owner person ID %q without self speaker: got %q, want %q", about, got, RejRecordingSelfFactNoSelfSpeaker)
		}
		if got := recordingFactAboutOwnerGateWithKnown(recUnit, k, it, []store.Evidence{{N: 1}, {N: 2}}, owner); got != "" {
			t.Errorf("owner person ID %q with self speaker: got %q, want empty", about, got)
		}
	}

	itOther := schema.Item{About: "people/p-other-1", Claim: "下季度负责监控告警改造"}
	if got := recordingFactAboutOwnerGateWithKnown(recUnit, k, itOther, []store.Evidence{{N: 1}}, owner); got != "" {
		t.Errorf("third-party person ID should be allowed: got %q", got)
	}

	// End-to-end ingest check with k.people mapping p-owner-1 -> owner name.
	c, _ := newCurator(t, nil, "shadow")
	u := &Unit{
		Ref:    "recordings/synth-day-pid-02",
		Entity: "recordings",
		Day:    "2026-12-08",
		Meta:   kbsrc.Meta{ID: "synth-day-pid-02", Kind: "day"},
		Lines:  []norm.Line{{N: 1, Speaker: "", Body: "会议讨论提到 Psi Synthex 下季度接手配置中心迁移"}},
		Who:    map[int]string{1: ""},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	fOwnerID := schema.Item{
		About:        "people/p-owner-1",
		Kind:         "role",
		Claim:        "下季度接手配置中心迁移",
		Moment:       "kb_lookup",
		Impact:       "查询配置中心迁移排期时核对负责人安排",
		ImpactObject: "配置中心迁移",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: 1, Quote: "Psi Synthex 下季度接手配置中心迁移"}},
	}
	raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{fOwnerID}})
	run := &store.Run{ID: "run-pid", Counts: map[string]int{}}
	done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
	c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)
	if got := rejected(c, fOwnerID.Claim); got != RejRecordingSelfFactNoSelfSpeaker {
		t.Fatalf("ingest with people/<owner-id> rejected = %q, want %q (all=%+v)", got, RejRecordingSelfFactNoSelfSpeaker, c.St.S.Rejections)
	}
	if kept(c, fOwnerID.Claim) || entryWith(c, fOwnerID.Claim) != nil {
		t.Errorf("blocked people/<owner-id> recording fact must not be persisted")
	}
}

func TestRecordingUnitEndToEndWearableMemoAndDayRecap(t *testing.T) {
	kb := &syntheticKB{
		owner: wire.KBOwner{Name: "Psi Synthex", Aliases: []string{"Psi"}},
		details: map[string]wire.KBDetail{
			"recordings/rec-wearable-memo": {
				Kind:    "recordings",
				ID:      "rec-wearable-memo",
				Meta:    json.RawMessage(`{"id":"rec-wearable-memo","source":"wearable","kind":"memo","started_at":"2026-12-08T08:30:00Z","revision":1}`),
				Summary: "Short ambient capture summary.",
				Recent:  "会议讨论提到 Psi Synthex 下季度接手缓存集群巡检\n同事确认预发节点带宽已经扩容\n计划周四演练读写分离切换",
			},
			"recordings/rec-day-full": {
				Kind: "recordings",
				ID:   "rec-day-full",
				Meta: json.RawMessage(`{"id":"rec-day-full","kind":"day","started_at":"2026-12-08T09:00:00Z","revision":1}`),
				Recap: json.RawMessage(`{
					"day": "2026-12-08",
					"summary": "Reviewed deployment pipeline and load test schedule.",
					"timeline": [
						{
							"from": "09:30",
							"to": "10:15",
							"kind": "meeting",
							"title": "Release Pipeline Sync",
							"points": [
								"会议讨论提到 Psi Synthex 下季度接手镜像构建流水线维护，project-x 下周三开启压测",
								"确认回滚脚本在预发环境验证通过"
							]
						}
					],
					"actions": [
						{"at": "10:10", "id": "act-1", "what": "更新发布检查清单", "by": "2026-12-10"}
					]
				}`),
				Summary: "Reviewed deployment pipeline and load test schedule.",
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	ctx := context.Background()

	// Path 1: meta.source="wearable" + kind="memo" must unify across extractRecordingContent,
	// speakerUnit -> speaker.Resolve (whole=false, 0 WhoSelf), and ingestWithTrack gate.
	uWear, ok, err := c.recordingUnit(ctx, wire.KBEntry{Kind: "recordings", ID: "rec-wearable-memo"}, "2026-12-08", true)
	if err != nil || !ok {
		t.Fatalf("recordingUnit(rec-wearable-memo): ok=%v err=%v", ok, err)
	}
	if !speaker.IsAllDayRecording(speakerUnit(&uWear)) {
		t.Fatal("wearable memo unit must satisfy speaker.IsAllDayRecording via speakerUnit")
	}
	if len(uWear.Lines) <= 2 {
		t.Fatalf("wearable memo unit got %d lines, want > 2 (supplemented with Recent)", len(uWear.Lines))
	}
	wearTargetN := 0
	for _, l := range uWear.Lines {
		if uWear.Who[l.N] != "" {
			t.Errorf("wearable memo line %d (%q): who=%q, want empty (whole=false)", l.N, l.Body, uWear.Who[l.N])
		}
		if uWear.WhoAuthority[l.N] != entry.AuthReportedByOther {
			t.Errorf("wearable memo line %d: authority=%q, want %q", l.N, uWear.WhoAuthority[l.N], entry.AuthReportedByOther)
		}
		if strings.Contains(l.Body, "缓存集群巡检") {
			wearTargetN = l.N
		}
	}
	if wearTargetN == 0 {
		t.Fatalf("wearable memo unit missing expected Recent line: %+v", uWear.Lines)
	}
	dWear := triage.Decision{Chat: uWear.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
	for _, l := range uWear.Lines {
		dWear.Shown[l.N] = true
	}
	fWearBlocked := schema.Item{
		About:        "Psi Synthex",
		Kind:         "role",
		Claim:        "下季度接手缓存集群巡检",
		Moment:       "kb_lookup",
		Impact:       "查询缓存集群巡检安排时核对值守负责人",
		ImpactObject: "缓存集群巡检",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: wearTargetN, Quote: "Psi Synthex 下季度接手缓存集群巡检"}},
	}
	d8ingest(t, c, &uWear, dWear, schema.DailyOutput{Facts: []schema.Item{fWearBlocked}}, nil)
	if got := rejected(c, fWearBlocked.Claim); got != RejRecordingSelfFactNoSelfSpeaker {
		t.Fatalf("wearable memo owner fact rejected = %q, want %q", got, RejRecordingSelfFactNoSelfSpeaker)
	}
	if kept(c, fWearBlocked.Claim) {
		t.Errorf("wearable memo blocked owner fact must not be persisted")
	}

	// Path 2: kind="day" with recap.json timeline[] + actions[] end-to-end through recordingUnit -> d8ingest.
	uDay, ok, err := c.recordingUnit(ctx, wire.KBEntry{Kind: "recordings", ID: "rec-day-full"}, "2026-12-08", true)
	if err != nil || !ok {
		t.Fatalf("recordingUnit(rec-day-full): ok=%v err=%v", ok, err)
	}
	if !speaker.IsAllDayRecording(speakerUnit(&uDay)) {
		t.Fatal("day recap unit must satisfy speaker.IsAllDayRecording via speakerUnit")
	}
	if len(uDay.Lines) <= 2 {
		t.Fatalf("day recap unit got %d lines, want > 2", len(uDay.Lines))
	}
	dayTargetN := 0
	for _, l := range uDay.Lines {
		if uDay.Who[l.N] != "" {
			t.Errorf("day recap line %d (%q): who=%q, want empty", l.N, l.Body, uDay.Who[l.N])
		}
		if uDay.WhoAuthority[l.N] != entry.AuthReportedByOther {
			t.Errorf("day recap line %d: authority=%q, want %q", l.N, uDay.WhoAuthority[l.N], entry.AuthReportedByOther)
		}
		if strings.Contains(l.Body, "镜像构建流水线维护") {
			dayTargetN = l.N
		}
	}
	if dayTargetN == 0 {
		t.Fatalf("day recap unit missing expected timeline point line: %+v", uDay.Lines)
	}
	dDay := triage.Decision{Chat: uDay.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
	for _, l := range uDay.Lines {
		dDay.Shown[l.N] = true
	}
	fDayBlocked := schema.Item{
		About:        "Psi Synthex",
		Kind:         "role",
		Claim:        "下季度接手镜像构建流水线维护",
		Moment:       "kb_lookup",
		Impact:       "查询镜像构建维护归属时给出负责人安排",
		ImpactObject: "镜像构建流水线",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: dayTargetN, Quote: "Psi Synthex 下季度接手镜像构建流水线维护"}},
	}
	fDayProject := schema.Item{
		About:        "project-x",
		Kind:         "status",
		Claim:        "project-x 下周三开启压测",
		Moment:       "kb_lookup",
		Impact:       "安排发布窗口时核对 project-x 的压测日期",
		ImpactObject: "project-x",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: dayTargetN, Quote: "project-x 下周三开启压测"}},
	}
	d8ingest(t, c, &uDay, dDay, schema.DailyOutput{Facts: []schema.Item{fDayBlocked, fDayProject}}, nil)
	if got := rejected(c, fDayBlocked.Claim); got != RejRecordingSelfFactNoSelfSpeaker {
		t.Fatalf("day recap owner fact rejected = %q, want %q", got, RejRecordingSelfFactNoSelfSpeaker)
	}
	if kept(c, fDayBlocked.Claim) {
		t.Errorf("day recap blocked owner fact must not be persisted")
	}
	if !kept(c, fDayProject.Claim) {
		t.Errorf("day recap external project fact should be persisted; rejected=%q", rejected(c, fDayProject.Claim))
	}
}
