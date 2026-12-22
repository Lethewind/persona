package curate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type syntheticKB struct {
	owner   wire.KBOwner
	recent  []wire.KBEntry
	listed  map[string][]wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *syntheticKB) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	return s.listed[kind], nil
}

func (s *syntheticKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	d, ok := s.details[kind+"/"+id]
	if !ok {
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	return d, nil
}

func (s *syntheticKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	r, ok := s.days[chat+"@"+day]
	if !ok {
		return wire.KBDayResult{}, kbsrc.ErrNotFound
	}
	return r, nil
}

func (s *syntheticKB) Recent(_ context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	return s.recent, nil
}

func (s *syntheticKB) Update(_ context.Context, _ wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return map[string]json.RawMessage{}, nil
}

func (s *syntheticKB) Owner(_ context.Context) (wire.KBOwner, error) {
	return s.owner, nil
}

func TestRecordingStrictExtractionPriority(t *testing.T) {
	minutesStructured := json.RawMessage(`{
		"title": "Project Apollo Sync",
		"when": "2026-11-28 10:00",
		"where": "Room A",
		"attendees": ["Psi Synthex（本人）", "Kappa Fauxley"],
		"summary": "Aligned on storage rollout plan.",
		"points": [{"text": "Split migration into two phases", "who": "Kappa Fauxley"}],
		"decisions": [{"text": "Freeze shared types first", "who": "Psi Synthex"}],
		"actions": [{"what": "Write benchmark report", "who": "Kappa Fauxley", "due_date": "2026-12-03"}],
		"open": [{"text": "Confirm backup retention window"}]
	}`)
	minutesMarkdownOnly := json.RawMessage(`{
		"title": "Retro Notes",
		"attendees": ["Kappa Fauxley"],
		"markdown": "## Summary\n- Shipped v1 cleanly\n- Follow up on metrics"
	}`)
	recapJSON := json.RawMessage(`{
		"title": "Daily Recap",
		"summary": "Reviewed deployment checklist and design notes.",
		"entries": [{"time": "14:00", "title": "Sync", "text": "Confirmed canary metrics"}],
		"todos": [{"what": "Verify staging backup", "who": "Kappa Fauxley", "due_date": "2026-12-01"}]
	}`)

	kb := &syntheticKB{
		owner: wire.KBOwner{Name: "Psi Synthex", Aliases: []string{"Psi"}},
		details: map[string]wire.KBDetail{
			"recordings/rec-1-minutes": {
				Kind:    "recordings",
				ID:      "rec-1-minutes",
				Meta:    json.RawMessage(`{"id":"rec-1-minutes","started_at":"2026-11-28T10:00:00Z","revision":2,"minutes_version":2}`),
				Minutes: minutesStructured,
				Recap:   recapJSON,
				Summary: "OLD_SUMMARY_MUST_NOT_APPEAR",
				Recent:  "RAW_TRANSCRIPT_MUST_NOT_APPEAR",
			},
			"recordings/rec-2-minutes-md": {
				Kind:    "recordings",
				ID:      "rec-2-minutes-md",
				Meta:    json.RawMessage(`{"id":"rec-2-minutes-md","started_at":"2026-11-28T11:00:00Z","revision":1,"minutes_version":1}`),
				Minutes: minutesMarkdownOnly,
				Recent:  "RAW_TRANSCRIPT_MUST_NOT_APPEAR",
			},
			"recordings/rec-3-recap": {
				Kind:    "recordings",
				ID:      "rec-3-recap",
				Meta:    json.RawMessage(`{"id":"rec-3-recap","started_at":"2026-11-28T12:00:00Z","revision":1}`),
				Recap:   recapJSON,
				Summary: "OLD_SUMMARY_MUST_NOT_APPEAR",
				Recent:  "RAW_TRANSCRIPT_MUST_NOT_APPEAR",
			},
			"recordings/rec-4-summary": {
				Kind:    "recordings",
				ID:      "rec-4-summary",
				Meta:    json.RawMessage(`{"id":"rec-4-summary","started_at":"2026-11-28T13:00:00Z","revision":1}`),
				Summary: "Standalone recording summary line",
				Recent:  "RAW_TRANSCRIPT_MUST_NOT_APPEAR",
			},
			"recordings/rec-5-transcript": {
				Kind:   "recordings",
				ID:     "rec-5-transcript",
				Meta:   json.RawMessage(`{"id":"rec-5-transcript","started_at":"2026-11-28T14:00:00Z","revision":1}`),
				Recent: "Fallback transcript line one\nFallback transcript line two",
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	ctx := context.Background()

	joined := func(id string) string {
		t.Helper()
		u, ok, err := c.unit(ctx, "recordings", wire.KBEntry{Kind: "recordings", ID: id}, "2026-11-28")
		if err != nil || !ok {
			t.Fatalf("unit(%s): ok=%v err=%v", id, ok, err)
		}
		var b strings.Builder
		for _, l := range u.Lines {
			b.WriteString(l.Body)
			b.WriteByte('\n')
		}
		return b.String()
	}

	// 1. Structured Minutes wins; Recap/Summary/Recent are excluded.
	s1 := joined("rec-1-minutes")
	for _, want := range []string{"标题：Project Apollo Sync", "参会人：Psi Synthex（本人）, Kappa Fauxley", "要点：Split migration into two phases (who: Kappa Fauxley)", "决议：Freeze shared types first (who: Psi Synthex)", "行动项：Write benchmark report [截止：2026-12-03] (who: Kappa Fauxley)", "待定：Confirm backup retention window"} {
		if !strings.Contains(s1, want) {
			t.Errorf("rec-1 missing %q in:\n%s", want, s1)
		}
	}
	for _, forbidden := range []string{"Daily Recap", "OLD_SUMMARY_MUST_NOT_APPEAR", "RAW_TRANSCRIPT_MUST_NOT_APPEAR"} {
		if strings.Contains(s1, forbidden) {
			t.Errorf("rec-1 must not include lower-priority content %q", forbidden)
		}
	}

	// 2. Markdown-only Minutes wins over Recent transcript.
	s2 := joined("rec-2-minutes-md")
	if !strings.Contains(s2, "Shipped v1 cleanly") || !strings.Contains(s2, "参会人：Kappa Fauxley") || strings.Contains(s2, "RAW_TRANSCRIPT_MUST_NOT_APPEAR") {
		t.Errorf("rec-2 unexpected content:\n%s", s2)
	}

	// 3. Recap wins over Summary and Recent.
	s3 := joined("rec-3-recap")
	for _, want := range []string{"摘要：Reviewed deployment checklist", "记录：[14:00] Sync：Confirmed canary metrics", "待办：Verify staging backup [截止：2026-12-01] (who: Kappa Fauxley)"} {
		if !strings.Contains(s3, want) {
			t.Errorf("rec-3 missing %q in:\n%s", want, s3)
		}
	}
	if strings.Contains(s3, "OLD_SUMMARY_MUST_NOT_APPEAR") || strings.Contains(s3, "RAW_TRANSCRIPT_MUST_NOT_APPEAR") {
		t.Errorf("rec-3 leaked lower-priority text:\n%s", s3)
	}

	// 4. Summary wins over Recent.
	s4 := joined("rec-4-summary")
	if !strings.Contains(s4, "Standalone recording summary line") || strings.Contains(s4, "RAW_TRANSCRIPT_MUST_NOT_APPEAR") {
		t.Errorf("rec-4 unexpected content:\n%s", s4)
	}

	// 5. Recent transcript used strictly as fallback when Minutes, Recap, and Summary are all empty.
	s5 := joined("rec-5-transcript")
	if !strings.Contains(s5, "Fallback transcript line one") || !strings.Contains(s5, "Fallback transcript line two") {
		t.Errorf("rec-5 missing fallback transcript:\n%s", s5)
	}
}

func TestRecordingVersionCursorScanAndHistoricalUpgrade(t *testing.T) {
	histStarted := time.Date(2026, 7, 16, 10, 0, 0, 0, time.UTC)
	kb := &syntheticKB{
		owner: wire.KBOwner{Name: "Psi Synthex", Aliases: []string{"Psi"}},
		listed: map[string][]wire.KBEntry{
			"recordings": {
				{Kind: "recordings", ID: "rec-hist-1", Name: "July Architecture Sync", Updated: histStarted},
				{Kind: "recordings", ID: "rec-hist-2", Name: "Already Digested Sync", Updated: histStarted},
				{Kind: "recordings", ID: "rec-priv", Name: "Private Note", Tags: []string{"private"}, Updated: histStarted},
			},
		},
		details: map[string]wire.KBDetail{
			"recordings/rec-hist-1": {
				Kind:    "recordings",
				ID:      "rec-hist-1",
				Meta:    json.RawMessage(`{"id":"rec-hist-1","title":"July Architecture Sync","started_at":"2026-07-16T10:00:00Z","updated":"2026-11-20T08:00:00Z","revision":2,"minutes_version":1,"writer":{"ext":"meeting-notes","sum":"sum-v1"}}`),
				Minutes: json.RawMessage(`{"title":"July Architecture Sync","points":[{"text":"Initial draft notes"}]}`),
			},
			"recordings/rec-hist-2": {
				Kind:    "recordings",
				ID:      "rec-hist-2",
				Meta:    json.RawMessage(`{"id":"rec-hist-2","title":"Already Digested Sync","started_at":"2026-07-16T12:00:00Z","updated":"2026-11-20T09:00:00Z","revision":1,"minutes_version":1,"writer":{"sum":"sum-steady"}}`),
				Minutes: json.RawMessage(`{"title":"Already Digested Sync","points":[{"text":"Steady notes"}]}`),
			},
			"recordings/rec-priv": {
				Kind:    "recordings",
				ID:      "rec-priv",
				Meta:    json.RawMessage(`{"id":"rec-priv","private":true,"started_at":"2026-07-16T14:00:00Z","revision":1}`),
				Summary: "Private recording",
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Pre-seed cursor for rec-hist-2 so only rec-hist-1 is missing a cursor.
	CommitRecordingCursor(st.S, "rec-hist-2", "1|1|sum-steady|2026-11-20T09:00:00Z")

	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	ctx := context.Background()

	// Run 1: kb.recent is empty for 2026-11-30, yet historical rec-hist-1 is picked up with original StartedAt day.
	units, err := c.units(ctx, "2026-11-30")
	if err != nil {
		t.Fatalf("run 1 units: %v", err)
	}
	if len(units) != 1 || units[0].Ref != "recordings/rec-hist-1" {
		t.Fatalf("run 1 units = %+v, want only rec-hist-1", units)
	}
	u := units[0]
	if u.Day != "2026-07-16" {
		t.Errorf("historical recording Day = %q, want original StartedAt 2026-07-16", u.Day)
	}
	wantRev1 := "2|1|sum-v1|2026-11-20T08:00:00Z"
	if u.PrevRev != "" || u.CurrRev != wantRev1 || u.Meta.SourceRev != wantRev1 || u.Meta.MinutesVersion != 1 || u.IsRecordingUpgrade() {
		t.Errorf("run 1 rev mismatch: prev=%q curr=%q metaRev=%q minVer=%d upgrade=%v",
			u.PrevRev, u.CurrRev, u.Meta.SourceRev, u.Meta.MinutesVersion, u.IsRecordingUpgrade())
	}

	// Commit cursor -> Run 2 skips rec-hist-1 cleanly.
	CommitRecordingUnit(st.S, u)
	if st.S.Cursors[RecordingCursorKey("rec-hist-1")] != wantRev1 {
		t.Fatalf("cursor not committed: %v", st.S.Cursors)
	}
	units, err = c.units(ctx, "2026-11-30")
	if err != nil || len(units) != 0 {
		t.Fatalf("run 2 expected 0 units after cursor commit, got %d (%v)", len(units), err)
	}

	// Simulate historical minutes rewrite (minutes_version 1 -> 2, writer.sum sum-v1 -> sum-v2).
	kb.details["recordings/rec-hist-1"] = wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-hist-1",
		Meta:    json.RawMessage(`{"id":"rec-hist-1","title":"July Architecture Sync","started_at":"2026-07-16T10:00:00Z","updated":"2026-11-30T10:10:10Z","revision":3,"minutes_version":2,"writer":{"ext":"meeting-notes","sum":"sum-v2"}}`),
		Minutes: json.RawMessage(`{"title":"July Architecture Sync","decisions":[{"text":"Adopted v2 rewritten decision"}]}`),
	}
	units, err = c.units(ctx, "2026-11-30")
	if err != nil || len(units) != 1 {
		t.Fatalf("run 3 expected upgraded rec-hist-1, got %d (%v)", len(units), err)
	}
	u2 := units[0]
	wantRev2 := "3|2|sum-v2|2026-11-30T10:10:10Z"
	if u2.Day != "2026-07-16" || u2.PrevRev != wantRev1 || u2.CurrRev != wantRev2 || u2.Meta.MinutesVersion != 2 || !u2.IsRecordingUpgrade() {
		t.Errorf("run 3 upgrade mismatch: day=%q prev=%q curr=%q minVer=%d upgrade=%v",
			u2.Day, u2.PrevRev, u2.CurrRev, u2.Meta.MinutesVersion, u2.IsRecordingUpgrade())
	}
	CommitRecordingUnit(st.S, u2)

	// Mark rec-hist-1 dirty and add a dirty-only recording without StartedAt (falls back to run day).
	MarkRecordingDirty(st.S, "rec-hist-1", "kb.changed")
	MarkRecordingDirty(st.S, "rec-dirty-only", "kb.changed")
	kb.details["recordings/rec-dirty-only"] = wire.KBDetail{
		Kind:    "recordings",
		ID:      "rec-dirty-only",
		Meta:    json.RawMessage(`{"id":"rec-dirty-only","revision":1}`),
		Summary: "Dirty-only recording summary",
	}
	units, err = c.units(ctx, "2026-11-30")
	if err != nil || len(units) != 2 {
		t.Fatalf("run 4 expected 2 dirty recordings, got %d (%v)", len(units), err)
	}
	if units[0].Ref != "recordings/rec-dirty-only" || units[0].Day != "2026-11-30" {
		t.Errorf("dirty-only fallback day mismatch: %+v", units[0])
	}
	CommitRecordingUnit(st.S, units[1])
	if _, stillDirty := st.S.DirtyRecordings["rec-hist-1"]; stillDirty {
		t.Errorf("CommitRecordingUnit did not clear DirtyRecordings for rec-hist-1")
	}

	// Turning K11 off suppresses recording collection.
	st.S.Switches[entry.K11Recordings] = entry.SwitchSetting{Value: "off", By: "user"}
	units, err = c.units(ctx, "2026-11-30")
	if err != nil || len(units) != 0 {
		t.Fatalf("K11 off expected 0 recordings, got %d (%v)", len(units), err)
	}
}

func TestRecordingUnitAttendeeResolutionAndAuthority(t *testing.T) {
	kb := &syntheticKB{
		owner: wire.KBOwner{Name: "Psi Synthex", Aliases: []string{"Psi"}},
		listed: map[string][]wire.KBEntry{
			"people": {
				{Kind: "people", ID: "p-kappa", Name: "Kappa Fauxley"},
			},
		},
		details: map[string]wire.KBDetail{
			"people/p-kappa": {
				Kind: "people",
				ID:   "p-kappa",
				Meta: json.RawMessage(`{"id":"p-kappa","name":"Kappa Fauxley"}`),
			},
			"recordings/rec-attr-1": {
				Kind: "recordings",
				ID:   "rec-attr-1",
				Meta: json.RawMessage(`{"id":"rec-attr-1","started_at":"2026-11-28T10:00:00Z","revision":1,"minutes_version":2}`),
				Minutes: json.RawMessage(`{
					"title": "Design Review",
					"attendees": ["Psi Synthex（本人）", "Kappa Fauxley", "Photon Sampleton"],
					"points": [
						{"text": "Keep strict file ownership boundaries（本人）"},
						{"text": "Handle index caching on read", "who": "Kappa Fauxley"},
						{"text": "Prepare benchmark script", "who": "Photon Sampleton"}
					],
					"decisions": [{"text": "Release after fast CI passes"}]
				}`),
			},
		},
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	u, ok, err := c.unit(context.Background(), "recordings", wire.KBEntry{Kind: "recordings", ID: "rec-attr-1"}, "2026-11-28")
	if err != nil || !ok {
		t.Fatalf("unit: ok=%v err=%v", ok, err)
	}
	foundSelf, foundKappa, foundPhoton, foundUnattr := false, false, false, false
	for _, l := range u.Lines {
		switch {
		case strings.Contains(l.Body, "strict file ownership"):
			if u.Who[l.N] == entry.WhoSelf && u.WhoAuthority[l.N] == entry.AuthDirectSelfStatement {
				foundSelf = true
			}
		case strings.Contains(l.Body, "index caching"):
			if u.Who[l.N] == "person:p-kappa" && u.WhoAuthority[l.N] == entry.AuthReportedByOther && u.WhoReportedBy[l.N] == "Kappa Fauxley" {
				foundKappa = true
			}
		case strings.Contains(l.Body, "benchmark script"):
			if u.Who[l.N] == "person:attendee-photonsampleton" && u.WhoAuthority[l.N] == entry.AuthReportedByOther && u.WhoReportedBy[l.N] == "Photon Sampleton" {
				foundPhoton = true
			}
		case strings.Contains(l.Body, "fast CI passes"):
			if u.Who[l.N] == "" && u.WhoAuthority[l.N] == entry.AuthReportedByOther && u.WhoReportedBy[l.N] == "recordings/rec-attr-1" {
				foundUnattr = true
			}
		}
	}
	if !foundSelf || !foundKappa || !foundPhoton || !foundUnattr {
		t.Fatalf("attribution flags self=%v kappa=%v photon=%v unattr=%v; lines=%+v who=%v auth=%v by=%v",
			foundSelf, foundKappa, foundPhoton, foundUnattr, u.Lines, u.Who, u.WhoAuthority, u.WhoReportedBy)
	}
}

func TestMetaOnlyDocsMeetingsEventsRendered(t *testing.T) {
	day := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	longContent := strings.Repeat("正文段落内容测试。", 2000) // 18,000 runes > 12,000 cap
	kb := &syntheticKB{
		recent: []wire.KBEntry{
			{Kind: "docs", ID: "doc-1", Name: "Storage Spec", Updated: day},
			{Kind: "meetings", ID: "mtg-1", Name: "Sprint Planning", Updated: day},
			{Kind: "events", ID: "evt-1", Name: "1:1 with Kappa", Updated: day},
		},
		details: map[string]wire.KBDetail{
			"docs/doc-1": {
				Kind: "docs",
				ID:   "doc-1",
				Meta: mustJSON(map[string]any{
					"id":       "doc-1",
					"title":    "Storage Spec",
					"at":       "2026-11-28T09:00:00Z",
					"where":    "chat-arch",
					"url":      "https://docs.example/storage",
					"projects": []string{"project-apollo"},
					"signals":  []string{"authored", "mentions"},
					"note":     "Core design note",
					"content":  longContent,
				}),
			},
			"meetings/mtg-1": {
				Kind: "meetings",
				ID:   "mtg-1",
				Meta: json.RawMessage(`{"id":"mtg-1","title":"Sprint Planning","at":"2026-11-28T10:00:00Z","where":"Room B","note":"Finalize Q4 milestones","projects":["project-apollo"]}`),
			},
			"events/evt-1": {
				Kind: "events",
				ID:   "evt-1",
				Meta: json.RawMessage(`{"id":"evt-1","title":"1:1 with Kappa","at":"2026-11-28T15:00:00Z","where":"Calendar","note":"Discuss onboarding roadmap"}`),
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	units, err := c.units(context.Background(), "2026-11-28")
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	if len(units) != 3 {
		t.Fatalf("expected 3 meta-only units (docs/meetings/events), got %d", len(units))
	}

	byRef := map[string]Unit{}
	for _, u := range units {
		byRef[u.Ref] = u
	}

	docU := byRef["docs/doc-1"]
	if len(docU.Lines) == 0 || docU.Meta.Name != "Storage Spec" || len(docU.Meta.Signals) != 2 {
		t.Fatalf("doc unit not populated: %+v", docU)
	}
	totalRunes := 0
	var docText strings.Builder
	for _, l := range docU.Lines {
		totalRunes += utf8.RuneCountInString(l.Body)
		docText.WriteString(l.Body + "\n")
	}
	if totalRunes > maxMetaEntityRunes+20 {
		t.Errorf("doc runes %d exceeded safe cap %d", totalRunes, maxMetaEntityRunes)
	}
	for _, want := range []string{"标题：Storage Spec", "地点：chat-arch", "链接：https://docs.example/storage", "项目：project-apollo", "信号：authored, mentions", "备注：Core design note", "正文："} {
		if !strings.Contains(docText.String(), want) {
			t.Errorf("doc missing %q", want)
		}
	}

	if mtgU := byRef["meetings/mtg-1"]; len(mtgU.Lines) == 0 || !strings.Contains(mtgU.Lines[0].Body, "Sprint Planning") {
		t.Errorf("meeting unit missing lines: %+v", mtgU.Lines)
	}
	if evtU := byRef["events/evt-1"]; len(evtU.Lines) == 0 || evtU.Meta.Note != "Discuss onboarding roadmap" {
		t.Errorf("event unit missing lines/note: %+v", evtU)
	}
}

type stubConvReader struct {
	convs []convsrc.Conversation
	turns map[string][]convsrc.Turn
}

func (r stubConvReader) Conversations(_ context.Context, _, _ time.Time) ([]convsrc.Conversation, error) {
	return r.convs, nil
}

func (r stubConvReader) Messages(_ context.Context, id string, _, _ time.Time) ([]convsrc.Turn, error) {
	return r.turns[id], nil
}

func TestConvsrcSpacePropagationThroughCurator(t *testing.T) {
	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	reader := stubConvReader{
		convs: []convsrc.Conversation{
			{ID: "workout-synth-2", Title: "SPACE:health 训练占位复盘", Updated: at, Origin: "task", Space: "health"},
			{ID: "ext-fin-1", Title: "预算追踪", Updated: at, Origin: "extension", Space: "finance"},
		},
		turns: map[string][]convsrc.Turn{
			"workout-synth-2": {{At: at, User: true, Text: "今天完成占位训练项目，占位指标稳定"}},
			"ext-fin-1":       {{At: at, User: true, Text: "下月检查一下周期订阅账单"}},
		},
	}
	withConv := convsrc.With(&syntheticKB{}, reader, time.UTC)
	wrapped := srcs.With(withConv, hubapi.None{}, time.UTC)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: wrapped, Collect: wrapped, St: st, Cfg: Defaults(), Loc: time.UTC}
	units, err := c.units(context.Background(), "2026-11-28")
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	byRef := map[string]Unit{}
	for _, u := range units {
		byRef[u.Ref] = u
	}

	hu, ok := byRef["chats/persona-workout-synth-2"]
	if !ok || hu.Meta.Space != "health" {
		t.Fatalf("health unit space = %q (ok=%v), want health", hu.Meta.Space, ok)
	}
	fu, ok := byRef["chats/persona-ext-fin-1"]
	if !ok || fu.Meta.Space != "finance" {
		t.Fatalf("finance unit space = %q (ok=%v), want finance", fu.Meta.Space, ok)
	}

	// Confirm downstream TagSpace hits BySpaceDefault for health and keeps sensitive entries out of global resident.
	he := &entry.Entry{Facet: entry.World, Text: "完成占位训练复盘"}
	he.TagSpace(hu.Meta.Space)
	if he.OriginSpace != "health" || len(he.Categories) != 1 || he.Categories[0].Name != entry.CatHealth || he.Categories[0].By != entry.BySpaceDefault {
		t.Fatalf("health TagSpace unexpected: origin=%q cats=%+v", he.OriginSpace, he.Categories)
	}
	if he.Resident(nil) {
		t.Fatal("health-space entry must never enter global resident block")
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
