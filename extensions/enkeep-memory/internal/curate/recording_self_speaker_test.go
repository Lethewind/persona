package curate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestEnrichRecordingAttributionBackfillsSelfSpeakerStrictly(t *testing.T) {
	kb := &syntheticKB{
		owner: wire.KBOwner{
			Name:    "Alex Mercer",
			Aliases: []string{"Alex"},
		},
		listed: map[string][]wire.KBEntry{
			"people": {
				{Kind: "people", ID: "p-jordan", Name: "Jordan Vale"},
			},
		},
		details: map[string]wire.KBDetail{
			"people/p-jordan": {
				Kind: "people",
				ID:   "p-jordan",
				Meta: json.RawMessage(`{"id":"p-jordan","name":"Jordan Vale"}`),
			},
			"recordings/rec-synth-attr-01": {
				Kind: "recordings",
				ID:   "rec-synth-attr-01",
				Meta: json.RawMessage(`{"id":"rec-synth-attr-01","kind":"meeting","started_at":"2026-10-12T09:00:00Z","revision":1,"minutes_version":2}`),
				Minutes: json.RawMessage(`{
					"title": "Harbor Pipeline Sync",
					"attendees": ["Alex Mercer", "Jordan Vale", "Speaker 1 (self)"],
					"points": [
						{"text": "Keep Harbor Pipeline schemas versioned before rollout", "who": "Alex Mercer"},
						{"text": "Run staging smoke checks prior to release cuts", "who": "Alex"},
						{"text": "Store rollback commands alongside migration steps", "who": "Speaker 1"},
						{"text": "Pause legacy webhook retries pending audit", "who": "Jordan Vale"},
						{"text": "Jordan Vale mentioned Alex (self) requested staging logs", "who": "Jordan Vale"},
						{"text": "Split shard rebalancing across two windows", "who": "Alex Mercer, Jordan Vale"},
						{"text": "Inspect cold backup retention policy", "who": "Unknown Speaker"},
						{"text": "Rotate staging build cache on Tuesday"}
					],
					"decisions": [
						{"text": "Ship Harbor Pipeline after canary verification completes", "who": "Alex Mercer"},
						{"text": "Defer legacy worker retirement to next sprint"}
					]
				}`),
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	ctx := context.Background()

	u, ok, err := c.unit(ctx, "recordings", wire.KBEntry{Kind: "recordings", ID: "rec-synth-attr-01"}, "2026-10-12")
	if err != nil || !ok {
		t.Fatalf("unit: ok=%v err=%v", ok, err)
	}

	wantSelf := map[string]bool{
		"Keep Harbor Pipeline schemas versioned": false,
		"Run staging smoke checks":               false,
		"Store rollback commands alongside":      false,
		"Ship Harbor Pipeline after canary":      false,
	}
	wantNotSelf := map[string]bool{
		"Harbor Pipeline Sync":              false,
		"参会人：":                              false,
		"Pause legacy webhook retries":      false,
		"Jordan Vale mentioned Alex (self)": false,
		"Split shard rebalancing":           false,
		"Inspect cold backup retention":     false,
		"Rotate staging build cache":        false,
		"Defer legacy worker retirement":    false,
	}

	for _, l := range u.Lines {
		for sub := range wantSelf {
			if strings.Contains(l.Body, sub) {
				wantSelf[sub] = true
				if u.Who[l.N] != entry.WhoSelf || u.WhoWhy[l.N] != speaker.WhySelf || u.WhoAuthority[l.N] != entry.AuthDirectSelfStatement {
					t.Errorf("self line %d (%q): who=%q why=%q auth=%q, want WhoSelf/WhySelf/AuthDirectSelfStatement",
						l.N, l.Body, u.Who[l.N], u.WhoWhy[l.N], u.WhoAuthority[l.N])
				}
				if l.Speaker != norm.Me {
					t.Errorf("self line %d (%q): Speaker=%q, want %q", l.N, l.Body, l.Speaker, norm.Me)
				}
			}
		}
		for sub := range wantNotSelf {
			if strings.Contains(l.Body, sub) {
				wantNotSelf[sub] = true
				if u.Who[l.N] == entry.WhoSelf {
					t.Errorf("non-self line %d (%q): unexpectedly resolved to WhoSelf", l.N, l.Body)
				}
				if l.Speaker == norm.Me {
					t.Errorf("non-self line %d (%q): Speaker=%q, must never be backfilled as norm.Me", l.N, l.Body, l.Speaker)
				}
				if u.WhoAuthority[l.N] != entry.AuthReportedByOther {
					t.Errorf("non-self line %d (%q): auth=%q, want %q", l.N, l.Body, u.WhoAuthority[l.N], entry.AuthReportedByOther)
				}
			}
		}
	}
	for sub, seen := range wantSelf {
		if !seen {
			t.Errorf("expected self line containing %q was not rendered", sub)
		}
	}
	for sub, seen := range wantNotSelf {
		if !seen {
			t.Errorf("expected non-self line containing %q was not rendered", sub)
		}
	}

	// Pre-set non-person speakers (Ghost / AI) must never be overwritten to norm.Me.
	uGuard := Unit{
		Ref:    "recordings/rec-synth-nonperson-01",
		Entity: "recordings",
		Day:    "2026-10-12",
		Meta:   kbsrc.Meta{ID: "rec-synth-nonperson-01", Kind: "memo"},
		Lines: []norm.Line{
			{N: 1, Speaker: voice.Ghost, Body: "Drafted by agent (who: Alex Mercer)"},
			{N: 2, Speaker: voice.AI, Body: "Assistant recap (self)"},
		},
	}
	c.enrichRecordingAttribution(ctx, &uGuard, nil)
	if uGuard.Lines[0].Speaker != voice.Ghost || uGuard.Who[1] != "" {
		t.Errorf("ghost line mutated: speaker=%q who=%q", uGuard.Lines[0].Speaker, uGuard.Who[1])
	}
	if uGuard.Lines[1].Speaker != voice.AI || uGuard.Who[2] != "" {
		t.Errorf("ai line mutated: speaker=%q who=%q", uGuard.Lines[1].Speaker, uGuard.Who[2])
	}
}

func TestRecordingSelfSpeakerDrivesSelfObservationsAndDecisionPromotion(t *testing.T) {
	t1 := time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)
	day := "2026-10-14"

	const (
		selfObsLine      = "Always freeze Harbor Pipeline schema changes before staging smoke checks pass"
		selfDecisionLine = "Ship Harbor Pipeline v2 release after canary verification completes on Friday"
		otherLine        = "Harbor Pipeline paused legacy webhook retries pending audit"
		emptyWhoLine     = "Harbor Pipeline rotated staging build caches on Tuesday"
		multiSpeakerLine = "Harbor Pipeline deferred shard rebalance to next sprint"
		selfObsText      = "Freeze Harbor Pipeline schema changes before staging smoke checks pass"
		otherObsText     = "Pause legacy webhook retries during Harbor Pipeline audit"
		emptyWhoObsText  = "Rotate Harbor Pipeline staging build caches on Tuesday"
		multiSpkObsText  = "Defer Harbor Pipeline shard rebalance to next sprint"
	)

	kb := &syntheticKB{
		owner: wire.KBOwner{
			Name:    "Alex Mercer",
			Aliases: []string{"Alex"},
		},
		listed: map[string][]wire.KBEntry{
			"people": {
				{Kind: "people", ID: "p-jordan", Name: "Jordan Vale"},
			},
			"recordings": {
				{Kind: "recordings", ID: "rec-synth-mtg-01", Name: "Harbor Pipeline Release Sync", Updated: t1},
			},
		},
		details: map[string]wire.KBDetail{
			"people/p-jordan": {
				Kind: "people",
				ID:   "p-jordan",
				Meta: json.RawMessage(`{"id":"p-jordan","name":"Jordan Vale"}`),
			},
			"recordings/rec-synth-mtg-01": {
				Kind: "recordings",
				ID:   "rec-synth-mtg-01",
				// Deliberately carry wearable + all_day markers on a kind="meeting" recording to verify
				// isAllDayRecordingForExternalWorkGate still strictly excludes kind="meeting".
				Meta: json.RawMessage(`{"id":"rec-synth-mtg-01","title":"Harbor Pipeline Release Sync","kind":"meeting","source":"wearable","tags":["all_day"],"started_at":"2026-10-14T09:00:00Z","revision":1,"minutes_version":2,"updated":"2026-10-14T10:00:00Z"}`),
				Minutes: json.RawMessage(`{
					"title": "Harbor Pipeline Release Sync",
					"attendees": ["Alex Mercer", "Jordan Vale"],
					"points": [
						{"text": "` + selfObsLine + `", "who": "Alex Mercer"},
						{"text": "` + otherLine + `", "who": "Jordan Vale"},
						{"text": "` + emptyWhoLine + `"},
						{"text": "` + multiSpeakerLine + `", "who": "Alex Mercer, Jordan Vale"}
					],
					"decisions": [
						{"text": "` + selfDecisionLine + `", "who": "Alex"}
					]
				}`),
			},
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	cfg := Defaults()
	cfg.Language = "en"

	// Verify pre-conditions on the loaded unit and Done key alignment.
	preCurator := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return t1 }}
	loadedUnit, ok, err := preCurator.unit(context.Background(), "recordings", wire.KBEntry{Kind: "recordings", ID: "rec-synth-mtg-01"}, day)
	if err != nil || !ok {
		t.Fatalf("unit load: ok=%v err=%v", ok, err)
	}
	if isAllDayRecordingForExternalWorkGate(&loadedUnit) {
		t.Fatal("isAllDayRecordingForExternalWorkGate must remain strictly false for kind=meeting")
	}
	shown := map[int]bool{}
	for _, l := range loadedUnit.Lines {
		shown[l.N] = true
	}
	dec := triage.Decision{Chat: loadedUnit.Ref, Shown: shown, Tier: triage.TierEngaged}
	_, reqKey := preCurator.digestRequest(nil, &loadedUnit, dec, []string{"Alex Mercer", "Alex"}, nil)
	if fastKey := dailyDoneKeyWithLang(cfg.Language, &loadedUnit, dec, nil); fastKey != reqKey {
		t.Fatalf("dailyDoneKeyWithLang=%q != digestRequest key=%q", fastKey, reqKey)
	}

	var capturedSpeakers map[string]string
	findLine := func(in map[string]any, substr string) int {
		rawLines, _ := in["lines"].([]any)
		for _, item := range rawLines {
			m, _ := item.(map[string]any)
			txt, _ := m["text"].(string)
			if strings.Contains(txt, substr) {
				if n, ok := m["n"].(float64); ok {
					return int(n)
				}
			}
		}
		return 0
	}

	m := &funcModel{
		answer: func(step string, in map[string]any) any {
			if step != "daily" {
				return map[string]any{}
			}
			capturedSpeakers = map[string]string{}
			rawLines, _ := in["lines"].([]any)
			for _, item := range rawLines {
				lm, _ := item.(map[string]any)
				txt, _ := lm["text"].(string)
				spk, _ := lm["speaker"].(string)
				capturedSpeakers[txt] = spk
			}

			nSelfObs := findLine(in, selfObsLine)
			nSelfDec := findLine(in, selfDecisionLine)
			nOther := findLine(in, otherLine)
			nEmpty := findLine(in, emptyWhoLine)
			nMulti := findLine(in, multiSpeakerLine)

			return schema.DailyOutput{
				Facts: []schema.Item{
					{
						About:        "Harbor Pipeline",
						Kind:         "decision",
						Claim:        selfDecisionLine,
						Moment:       "kb_lookup",
						Impact:       "check Harbor Pipeline release gate before shipping",
						ImpactObject: "Harbor Pipeline",
						Domain:       entry.Work,
						Confidence:   "high",
						Evidence:     []schema.Evidence{{N: nSelfDec, Speaker: "Alex Mercer", Quote: selfDecisionLine}},
					},
					{
						About:        "Harbor Pipeline",
						Kind:         "status",
						Claim:        otherLine,
						Moment:       "kb_lookup",
						Impact:       "track Harbor Pipeline legacy webhook retry status",
						ImpactObject: "Harbor Pipeline",
						Domain:       entry.Work,
						Confidence:   "high",
						Evidence:     []schema.Evidence{{N: nOther, Quote: otherLine}},
					},
					{
						About:        "Harbor Pipeline",
						Kind:         "status",
						Claim:        emptyWhoLine,
						Moment:       "kb_lookup",
						Impact:       "track Harbor Pipeline staging cache rotation",
						ImpactObject: "Harbor Pipeline",
						Domain:       entry.Work,
						Confidence:   "high",
						Evidence:     []schema.Evidence{{N: nEmpty, Quote: emptyWhoLine}},
					},
					{
						About:        "Harbor Pipeline",
						Kind:         "decision",
						Claim:        multiSpeakerLine,
						Moment:       "kb_lookup",
						Impact:       "track Harbor Pipeline shard rebalance schedule",
						ImpactObject: "Harbor Pipeline",
						Domain:       entry.Work,
						Confidence:   "high",
						Evidence:     []schema.Evidence{{N: nMulti, Quote: multiSpeakerLine}},
					},
				},
				Observations: []schema.Observation{
					{
						Facet:      string(entry.Workflow),
						Text:       selfObsText,
						Situation:  "Preparing a Harbor Pipeline rollout",
						Choice:     selfObsText,
						Why:        "Avoid shipping schema changes before staging smoke checks pass",
						Domain:     entry.Work,
						Confidence: "high",
						Impact:     schema.ObsImpact{Moment: "every_turn", Action: "verify staging smoke checks before schema changes"},
						Evidence:   []schema.Evidence{{N: nSelfObs, Speaker: "Alex Mercer", Quote: selfObsLine}},
					},
					{
						Facet:      string(entry.Workflow),
						Text:       otherObsText,
						Situation:  "Auditing Harbor Pipeline webhooks",
						Choice:     otherObsText,
						Domain:     entry.Work,
						Confidence: "high",
						Impact:     schema.ObsImpact{Moment: "every_turn", Action: "pause legacy webhook retries"},
						Evidence:   []schema.Evidence{{N: nOther, Quote: otherLine}},
					},
					{
						Facet:      string(entry.Workflow),
						Text:       emptyWhoObsText,
						Situation:  "Maintaining Harbor Pipeline staging",
						Choice:     emptyWhoObsText,
						Domain:     entry.Work,
						Confidence: "high",
						Impact:     schema.ObsImpact{Moment: "every_turn", Action: "rotate staging build caches"},
						Evidence:   []schema.Evidence{{N: nEmpty, Quote: emptyWhoLine}},
					},
					{
						Facet:      string(entry.Workflow),
						Text:       multiSpkObsText,
						Situation:  "Planning Harbor Pipeline shards",
						Choice:     multiSpkObsText,
						Domain:     entry.Work,
						Confidence: "high",
						Impact:     schema.ObsImpact{Moment: "every_turn", Action: "defer shard rebalance"},
						Evidence:   []schema.Evidence{{N: nMulti, Quote: multiSpeakerLine}},
					},
				},
			}
		},
	}
	var _ model.Model = m

	c := &Curator{
		Src:   kb,
		St:    st,
		Model: m,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return t1 },
	}
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	// Verify model input saw Speaker=norm.Me ONLY for the two verified WhoSelf lines.
	for txt, spk := range capturedSpeakers {
		isSelf := strings.Contains(txt, selfObsLine) || strings.Contains(txt, selfDecisionLine)
		if isSelf && spk != norm.Me {
			t.Errorf("model input self line %q had speaker=%q, want %q", txt, spk, norm.Me)
		}
		if !isSelf && spk == norm.Me {
			t.Errorf("model input non-self line %q had speaker=%q, must not be norm.Me", txt, spk)
		}
	}

	// 1. Single-source owner decision fact passes itemGate, satisfies ownKept, and promotes directly to active.
	if code := rejected(c, selfDecisionLine); code != "" {
		t.Fatalf("owner decision fact rejected with %s (rejections=%+v)", code, c.St.S.Rejections)
	}
	decItem := allDayStoredItem(c, selfDecisionLine)
	if decItem == nil {
		t.Fatalf("owner decision store.Item not found")
	}
	if !ownKept(decItem) {
		t.Fatalf("owner decision store.Item did not satisfy ownKept: evidence=%+v", decItem.Evidence)
	}
	if decItem.Status != "active" {
		t.Fatalf("owner decision store.Item status = %q, want active (flags=%v)", decItem.Status, decItem.Flags)
	}
	if len(decItem.Flags) != 0 {
		t.Errorf("owner decision store.Item unexpected flags: %v", decItem.Flags)
	}

	// 2. Owner self-stated workflow observation passes selfCheck and keeps C3 ASR authority floor.
	if code := obsRejected(c, selfObsText); code != "" {
		t.Fatalf("owner self observation rejected with %s (rejections=%+v)", code, c.St.S.Rejections)
	}
	obsEntry := entryWith(c, selfObsText)
	if obsEntry == nil {
		t.Fatalf("owner self observation entry not persisted")
	}
	if obsEntry.Facet != entry.Workflow {
		t.Errorf("obsEntry.Facet = %q, want %q", obsEntry.Facet, entry.Workflow)
	}
	if len(obsEntry.Evidence) != 1 {
		t.Fatalf("obsEntry.Evidence len = %d, want 1", len(obsEntry.Evidence))
	}
	ev := obsEntry.Evidence[0]
	if ev.Who != entry.WhoSelf || ev.Speaker != norm.Me || ev.Role != voice.RoleUser {
		t.Errorf("obsEntry evidence mismatch: who=%q speaker=%q role=%q", ev.Who, ev.Speaker, ev.Role)
	}
	if ev.Authority != entry.AuthDirectSelfStatement {
		t.Errorf("obsEntry evidence authority = %q, want %q", ev.Authority, entry.AuthDirectSelfStatement)
	}
	if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: "recordings"}); ch != entry.ChannelASR {
		t.Errorf("obsEntry evidence channel = %q, want %q", ch, entry.ChannelASR)
	}

	// 3. Other-speaker and empty-who facts on kind="meeting" remain strictly rejected by
	// NOT_ABOUT_OWNER (external work gate stays closed for meeting recordings).
	for _, claim := range []string{otherLine, emptyWhoLine} {
		if got := rejected(c, claim); got != verify.NotAboutOwner {
			t.Errorf("meeting non-self fact %q rejected = %q, want %q", claim, got, verify.NotAboutOwner)
		}
		if allDayStoredItem(c, claim) != nil {
			t.Errorf("meeting non-self fact %q must not be stored", claim)
		}
	}

	// Multi-speaker line mentions the owner's real name inside "(who: Alex Mercer, Jordan Vale)" so
	// itemGate admits the fact by owner mention, but the line must NOT be backfilled as norm.Me and
	// the single-source decision must remain a candidate (never satisfy ownKept / promote to active).
	multiItem := allDayStoredItem(c, multiSpeakerLine)
	if multiItem == nil {
		t.Fatalf("multi-speaker fact mentioning owner name was unexpectedly missing")
	}
	if ownKept(multiItem) {
		t.Fatalf("multi-speaker decision must not satisfy ownKept: evidence=%+v", multiItem.Evidence)
	}
	if multiItem.Status != "candidate" {
		t.Errorf("multi-speaker decision status = %q, want candidate", multiItem.Status)
	}
	for _, ev := range multiItem.Evidence {
		if ev.Speaker == norm.Me || ev.Role == voice.RoleUser {
			t.Errorf("multi-speaker decision evidence misattributed as owner: %+v", ev)
		}
	}

	// 4. Other-speaker, empty-who, and multi-speaker observations remain strictly rejected as NOT_SELF.
	for _, txt := range []string{otherObsText, emptyWhoObsText, multiSpkObsText} {
		if got := obsRejected(c, txt); got != obsNotSelf {
			t.Errorf("non-self observation %q rejected = %q, want %q", txt, got, obsNotSelf)
		}
		if entryWith(c, txt) != nil {
			t.Errorf("non-self observation %q must not be persisted", txt)
		}
	}
}
