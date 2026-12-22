package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

const allDayGateClaim = "Nebula Queue moved metadata compaction into the maintenance window."

func newAllDayGateUnit(ref, entity, kind string) *Unit {
	return &Unit{
		Ref:    ref,
		Entity: entity,
		Day:    "2026-12-13",
		Meta:   kbsrc.Meta{ID: "synth-allday-gate", Kind: kind},
		Lines:  []norm.Line{{N: 1, Body: allDayGateClaim}},
		Who:    map[int]string{1: ""},
		WhoAuthority: map[int]entry.SpeakerAuthority{
			1: entry.AuthReportedByOther,
		},
		WhoReportedBy: map[int]string{1: ref},
	}
}

func newAllDayGateItem() schema.Item {
	return schema.Item{
		About:        "Nebula Queue",
		Kind:         "status",
		Claim:        allDayGateClaim,
		Moment:       "kb_lookup",
		Impact:       "answer questions about the Nebula Queue rollout state",
		ImpactObject: "Nebula Queue",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: 1, Quote: allDayGateClaim}},
	}
}

func ingestAllDayGateCase(t *testing.T, u *Unit, it schema.Item) (*Curator, *store.Run) {
	t.Helper()
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	run := d8ingest(t, c, u, d, schema.DailyOutput{Facts: []schema.Item{it}}, nil)
	return c, run
}

func allDayStoredItem(c *Curator, claim string) *store.Item {
	for _, it := range c.St.S.Items {
		if it.Claim == claim {
			return it
		}
	}
	return nil
}

func TestAllDayExternalWorkFactControlledRelease(t *testing.T) {
	tests := []struct {
		name       string
		about      string
		kind       string
		mutateUnit func(*Unit)
	}{
		{name: "unknown project status uses item gate", about: "Nebula Queue", kind: "status"},
		{name: "unknown project dependency uses item gate", about: "Nebula Queue", kind: "dependency"},
		{name: "unknown project decision uses item gate", about: "Nebula Queue", kind: "decision"},
		{name: "unknown project commitment uses item gate", about: "Nebula Queue", kind: "commitment"},
		{name: "known third-party commitment uses item gate", about: "people/pa", kind: "commitment"},
		{name: "known world entity uses world gate", about: "projects/px", kind: "status"},
		{
			name:  "wearable source is also all day",
			about: "Nebula Queue",
			kind:  "decision",
			mutateUnit: func(u *Unit) {
				u.Meta.Kind = "memo"
				u.Meta.Source = "wearable"
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-gate-01", "recordings", "day")
			if tc.mutateUnit != nil {
				tc.mutateUnit(u)
			}
			it := newAllDayGateItem()
			it.About = tc.about
			if tc.kind != "" {
				it.Kind = tc.kind
			}

			c, run := ingestAllDayGateCase(t, u, it)
			if code := rejected(c, it.Claim); code != "" {
				t.Fatalf("external work fact rejected with %s (rejections=%+v)", code, c.St.S.Rejections)
			}
			si := allDayStoredItem(c, it.Claim)
			if si == nil {
				t.Fatal("kept store item not found")
			}
			if si.Status != "candidate" {
				t.Errorf("store item status = %q, want candidate", si.Status)
			}
			if ownKept(si) {
				t.Error("unattributed all-day work fact must never satisfy ownKept")
			}
			e := entryWith(c, it.Claim)
			if e == nil {
				t.Fatal("world entry not persisted")
			}
			if e.Status != entry.Candidate {
				t.Errorf("entry status = %q, want %q", e.Status, entry.Candidate)
			}
			if e.Facet != entry.World || e.Domain != entry.Work {
				t.Errorf("entry facet/domain = %q/%q, want %q/%q", e.Facet, e.Domain, entry.World, entry.Work)
			}
			if e.LedgerRef != "" {
				t.Errorf("all-day external work fact acquired ledger ref %q", e.LedgerRef)
			}
			for _, ev := range e.Evidence {
				if ev.Ref != u.Ref {
					continue
				}
				if ev.Who == entry.WhoSelf {
					t.Error("unattributed all-day evidence must never become self-attributed")
				}
				if ev.Authority != entry.AuthReportedByOther || !ev.Reported {
					t.Errorf("evidence authority/reported = %q/%v, want %q/true", ev.Authority, ev.Reported, entry.AuthReportedByOther)
				}
				if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: "recordings"}); ch.Weight() > entry.ChannelASR.Weight() {
					t.Errorf("evidence channel = %q, above the C3 ASR ceiling", ch)
				}
			}
			if run.Counts["ledger_recorded"] != 0 {
				t.Errorf("ledger_recorded = %d, want 0", run.Counts["ledger_recorded"])
			}
			if len(c.St.S.Rules) != 0 {
				t.Errorf("all-day external work fact created %d rules, want 0", len(c.St.S.Rules))
			}
			for _, other := range c.St.S.Entries {
				if other.Facet != entry.World {
					t.Errorf("unexpected non-world observation facet %q from all-day fact", other.Facet)
				}
			}

			// The daily settle pass must not promote a single reported_by_other quote to stable.
			c.settleAll(u.Day, run)
			settled := entryWith(c, it.Claim)
			if settled == nil {
				t.Fatal("world entry disappeared during settle")
			}
			if settled.Status != entry.Candidate {
				t.Errorf("settled entry status = %q, want %q", settled.Status, entry.Candidate)
			}
			if oneShot(settled) {
				t.Error("reported_by_other all-day work fact must not satisfy oneShot")
			}
			if export.Usable(c.St.S, settled) {
				t.Error("settled all-day external fact became export-usable")
			}
		})
	}
}

func TestAllDayControlledReleaseKeepsNegativeGates(t *testing.T) {
	tests := []struct {
		name       string
		ref        string
		entity     string
		kind       string
		mutateUnit func(*Unit)
		mutateItem func(*schema.Item)
		want       string
	}{
		{
			name: "owner about without self speaker still blocked by gate two",
			mutateItem: func(it *schema.Item) {
				it.About = "Psi Synthex"
			},
			want: RejRecordingSelfFactNoSelfSpeaker,
		},
		{
			name: "owner decision without self speaker still blocked by gate two",
			mutateItem: func(it *schema.Item) {
				it.About = "Psi Synthex"
				it.Kind = "decision"
			},
			want: RejRecordingSelfFactNoSelfSpeaker,
		},
		{
			name: "owner commitment without self speaker still blocked by gate two",
			mutateItem: func(it *schema.Item) {
				it.About = "self"
				it.Kind = "commitment"
			},
			want: RejRecordingSelfFactNoSelfSpeaker,
		},
		{
			name: "sensitive fact keeps the old owner gate",
			mutateItem: func(it *schema.Item) {
				it.Sensitive = "health"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "life domain keeps the old owner gate",
			mutateItem: func(it *schema.Item) {
				it.Domain = entry.Life
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "subjective evaluation is not an objective work fact",
			mutateItem: func(it *schema.Item) {
				it.Kind = "evaluation"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "subjectless decision chatter is not released",
			mutateItem: func(it *schema.Item) {
				it.About = ""
				it.Kind = "decision"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "subjectless status chatter is not released",
			mutateItem: func(it *schema.Item) {
				it.About = "   "
				it.Kind = "status"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "generic team subject is not released",
			mutateItem: func(it *schema.Item) {
				it.About = "team"
				it.Kind = "decision"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "generic discussion subject is not released",
			mutateItem: func(it *schema.Item) {
				it.About = "discussion"
				it.Kind = "status"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "generic group placeholder subject is not released",
			mutateItem: func(it *schema.Item) {
				it.About = "大家"
				it.Kind = "commitment"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "empty domain keeps the old owner gate",
			mutateItem: func(it *schema.Item) {
				it.Domain = ""
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "implicit finance payload is not released",
			mutateItem: func(it *schema.Item) {
				it.Sensitive = ""
				it.Claim = "Nebula Queue salary review changed the rollout window."
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "implicit finance payload in impact object is not released",
			mutateItem: func(it *schema.Item) {
				it.Sensitive = ""
				it.ImpactObject = "credit card statement"
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "implicit health payload is not released",
			mutateItem: func(it *schema.Item) {
				it.Sensitive = ""
				it.Claim = "Nebula Queue on-call review noted insomnia symptoms."
			},
			want: verify.NotAboutOwner,
		},
		{
			name:   "recorded meeting without source marker stays restricted",
			ref:    "recordings/synth-meeting-plain-01",
			entity: "recordings",
			kind:   "meeting",
			want:   verify.NotAboutOwner,
		},
		{
			name:   "wearable source does not release a recorded meeting",
			ref:    "recordings/synth-meeting-wearable-01",
			entity: "recordings",
			kind:   "meeting",
			mutateUnit: func(u *Unit) {
				u.Meta.Source = "wearable"
			},
			want: verify.NotAboutOwner,
		},
		{
			name:   "wearable tag does not release a recorded meeting",
			ref:    "recordings/synth-meeting-tagged-01",
			entity: "recordings",
			kind:   "meeting",
			mutateUnit: func(u *Unit) {
				u.Meta.Tags = []string{"wearable"}
			},
			want: verify.NotAboutOwner,
		},
		{
			name: "agreement-only quote is not an external work fact",
			mutateUnit: func(u *Unit) {
				u.Lines[0].Body = "okay"
			},
			mutateItem: func(it *schema.Item) {
				it.Evidence[0].Quote = "okay"
			},
			want: verify.NotAboutOwner,
		},
		{
			name:   "ordinary group chat status unchanged",
			ref:    "chats/synth-group-gate-01",
			entity: "chats",
			kind:   "group",
			want:   verify.NotAboutOwner,
		},
		{
			name:   "ordinary group chat decision unchanged",
			ref:    "chats/synth-group-gate-02",
			entity: "chats",
			kind:   "group",
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
			},
			want: verify.NotAboutOwner,
		},
		{
			name:   "ordinary group chat commitment unchanged",
			ref:    "chats/synth-group-gate-03",
			entity: "chats",
			kind:   "group",
			mutateItem: func(it *schema.Item) {
				it.Kind = "commitment"
			},
			want: verify.NotAboutOwner,
		},
		{
			name:   "meeting entity with day kind is not all day",
			ref:    "meetings/synth-day-meeting-01",
			entity: "meetings",
			kind:   "day",
			want:   verify.NotAboutOwner,
		},
		{
			name: "assistant line is never released",
			mutateUnit: func(u *Unit) {
				u.Lines[0].Speaker = voice.AI
			},
			want: verify.AssistantSource,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ref, entity, kind := tc.ref, tc.entity, tc.kind
			if ref == "" {
				ref = "recordings/synth-allday-negative-01"
			}
			if entity == "" {
				entity = "recordings"
			}
			if kind == "" {
				kind = "day"
			}
			u := newAllDayGateUnit(ref, entity, kind)
			if tc.mutateUnit != nil {
				tc.mutateUnit(u)
			}
			it := newAllDayGateItem()
			if tc.mutateItem != nil {
				tc.mutateItem(&it)
			}

			c, _ := ingestAllDayGateCase(t, u, it)
			if got := rejected(c, it.Claim); got != tc.want {
				t.Errorf("rejection = %q, want %q (all rejections=%+v)", got, tc.want, c.St.S.Rejections)
			}
			if kept(c, it.Claim) || entryWith(c, it.Claim) != nil {
				t.Error("negative-gate fact must not be persisted")
			}
		})
	}
}

func TestItemGateAllDayContextFailClosedAndClassScope(t *testing.T) {
	w := &verify.Window{
		Chat:  "recordings/synth-context-01",
		Kind:  "day",
		Owner: []string{"Psi Synthex"},
		All:   map[int]norm.Line{1: {N: 1, Body: allDayGateClaim}},
	}
	ev := []store.Evidence{{N: 1, Role: voice.RoleOther, Quote: allDayGateClaim}}
	it := newAllDayGateItem()

	// A caller without unit context cannot prove that this is a genuine all-day recording.
	if got := itemGateWithOptions(w, store.Fact, it, ev, nil, false); got != verify.NotAboutOwner {
		t.Fatalf("gate without context = %q, want fail-closed %q", got, verify.NotAboutOwner)
	}
	ctx := itemGateContext{allDayRecording: true}
	if got := itemGateWithOptions(w, store.Fact, it, ev, nil, false, ctx); got != "" {
		t.Fatalf("gate with all-day context = %q, want release", got)
	}
	for _, kind := range []string{"decision", "commitment", "dependency"} {
		typed := it
		typed.Kind = kind
		if got := itemGateWithOptions(w, store.Fact, typed, ev, nil, false, ctx); got != "" {
			t.Errorf("kind %s with all-day context = %q, want release", kind, got)
		}
		if got := itemGateWithOptions(w, store.Fact, typed, ev, nil, false); got != verify.NotAboutOwner {
			t.Errorf("kind %s without context = %q, want fail-closed %q", kind, got, verify.NotAboutOwner)
		}
	}
	evalItem := it
	evalItem.Kind = "evaluation"
	if got := itemGateWithOptions(w, store.Fact, evalItem, ev, nil, false, ctx); got != verify.NotAboutOwner {
		t.Errorf("evaluation kind released with %q, want %q", got, verify.NotAboutOwner)
	}
	for _, badAbout := range []string{"", "   ", "team", "meeting", "work", "discussion", "x", "大家"} {
		vague := it
		vague.Kind = "decision"
		vague.About = badAbout
		if got := itemGateWithOptions(w, store.Fact, vague, ev, nil, false, ctx); got != verify.NotAboutOwner {
			t.Errorf("vague about %q released with %q, want %q", badAbout, got, verify.NotAboutOwner)
		}
	}
	for _, class := range []string{store.Practice, store.Knowledge} {
		if got := itemGateWithOptions(w, class, it, ev, nil, false, ctx); got != verify.NotAboutOwner {
			t.Errorf("class %s released with %q, want %q", class, got, verify.NotAboutOwner)
		}
	}
	meetingWindow := *w
	meetingWindow.Kind = "meeting"
	if got := itemGateWithOptions(&meetingWindow, store.Fact, it, ev, nil, false, ctx); got != verify.NotAboutOwner {
		t.Errorf("meeting window released with %q, want %q", got, verify.NotAboutOwner)
	}

	finance := it
	finance.Claim = "Nebula Queue salary review changed the rollout window."
	if got := itemGateWithOptions(w, store.Fact, finance, ev, nil, false, ctx); got != verify.NotAboutOwner {
		t.Errorf("implicit finance payload released with %q, want %q", got, verify.NotAboutOwner)
	}
	health := it
	health.Claim = "Nebula Queue on-call review noted insomnia symptoms."
	if got := itemGateWithOptions(w, store.Fact, health, ev, nil, false, ctx); got != verify.NotAboutOwner {
		t.Errorf("implicit health payload released with %q, want %q", got, verify.NotAboutOwner)
	}
}

func TestRecordingUnitAllDayFactSurvivesSettleAsCandidate(t *testing.T) {
	const recID = "rec-synth-settle-01"
	recap := fmt.Sprintf(`{
		"version": 1,
		"revision": 1,
		"generated_at": "2026-12-13T14:00:00Z",
		"final": true,
		"day": "2026-12-13",
		"summary": "Synthetic queue operations recap.",
		"timeline": [{"from": "09:30", "to": "10:15", "kind": "outside", "title": "Queue review", "points": [%q]}]
	}`, allDayGateClaim)
	kb := &syntheticKB{
		owner: wire.KBOwner{Name: "Psi Synthex"},
		details: map[string]wire.KBDetail{
			"recordings/" + recID: {
				Kind:  "recordings",
				ID:    recID,
				Meta:  json.RawMessage(`{"id":"` + recID + `","kind":"day","started_at":"2026-12-13T09:00:00Z","revision":1}`),
				Recap: json.RawMessage(recap),
			},
		},
	}
	c, _ := newCurator(t, nil, "shadow")
	c.Src = kb
	c.Cfg.Language = "en"

	u, ok, err := c.recordingUnit(context.Background(), wire.KBEntry{Kind: "recordings", ID: recID}, "2026-12-13", true)
	if err != nil || !ok {
		t.Fatalf("recordingUnit: ok=%v err=%v", ok, err)
	}
	targetN := 0
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
	for _, line := range u.Lines {
		d.Shown[line.N] = true
		if strings.Contains(line.Body, "Nebula Queue") {
			targetN = line.N
		}
	}
	if targetN == 0 {
		t.Fatalf("rendered recording has no target line: %+v", u.Lines)
	}
	if u.WhoAuthority[targetN] != entry.AuthReportedByOther {
		t.Fatalf("target authority = %q, want %q", u.WhoAuthority[targetN], entry.AuthReportedByOther)
	}

	it := newAllDayGateItem()
	it.Evidence = []schema.Evidence{{N: targetN, Quote: allDayGateClaim}}
	run := d8ingest(t, c, &u, d, schema.DailyOutput{Facts: []schema.Item{it}}, nil)
	if code := rejected(c, it.Claim); code != "" {
		t.Fatalf("recording fact rejected with %s (%+v)", code, c.St.S.Rejections)
	}
	e := entryWith(c, it.Claim)
	if e == nil {
		t.Fatal("recording fact entry not persisted")
	}
	if oneShot(e) {
		t.Fatal("reported_by_other recording quote must not satisfy oneShot")
	}

	c.settleAll(u.Day, run)
	e = entryWith(c, it.Claim)
	if e == nil || e.Status != entry.Candidate {
		t.Fatalf("entry after settle = %+v, want candidate", e)
	}
	if export.Usable(c.St.S, e) {
		t.Fatal("reported_by_other recording fact must not be export-usable after settle")
	}
}

func TestAllDayRecordingBlocksObservationsAndKeepsGroupChatGate(t *testing.T) {
	// Part 1: Unattributed all-day recording observations (personal preferences, judgements,
	// interaction rules) and rules remain blocked and never elevate lines to WhoSelf.
	u := newAllDayGateUnit("recordings/synth-allday-obs-01", "recordings", "day")
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}

	prefText := "Prefers scheduling metadata compaction inside maintenance windows."
	judgeText := "Moves metadata compaction into the maintenance window before rollout."
	interText := "Always verify the Nebula Queue maintenance window before answering."
	out := schema.DailyOutput{
		Observations: []schema.Observation{
			{
				Facet:      string(entry.Persona),
				Text:       prefText,
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "schedule maintenance work during off-peak windows"},
				Evidence:   []schema.Evidence{{N: 1, Quote: allDayGateClaim}},
			},
			{
				Facet:      string(entry.Judgement),
				Text:       judgeText,
				Situation:  "scheduling metadata compaction",
				Choice:     "move compaction into the maintenance window",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "task_start", Action: "check maintenance window timing before compaction", Object: "Nebula Queue"},
				Evidence:   []schema.Evidence{{N: 1, Quote: allDayGateClaim}},
			},
			{
				Facet:      string(entry.Interaction),
				Text:       interText,
				Situation:  "answering Nebula Queue rollout questions",
				Choice:     "check the maintenance window schedule first",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "check maintenance window timing before replying"},
				Evidence:   []schema.Evidence{{N: 1, Quote: allDayGateClaim}},
			},
		},
		Rules: []schema.Rule{
			{
				Text:       "Always check the Nebula Queue maintenance window before deploying.",
				Scope:      "global",
				Hard:       true,
				Durable:    true,
				Confidence: "high",
				Evidence:   []schema.Evidence{{N: 1, Quote: allDayGateClaim}},
			},
		},
	}
	run := d8ingest(t, c, u, d, out, nil)
	if got := obsRejected(c, prefText); got != obsNotSelf {
		t.Errorf("persona observation rejection = %q, want %q (all=%+v)", got, obsNotSelf, c.St.S.Rejections)
	}
	if got := obsRejected(c, judgeText); got != obsNotSelf {
		t.Errorf("judgement observation rejection = %q, want %q (all=%+v)", got, obsNotSelf, c.St.S.Rejections)
	}
	if got := obsRejected(c, interText); got != obsNotToAI {
		t.Errorf("interaction observation rejection = %q, want %q (all=%+v)", got, obsNotToAI, c.St.S.Rejections)
	}
	if len(c.St.S.Entries) != 0 {
		t.Errorf("all-day observations persisted %d entries, want 0", len(c.St.S.Entries))
	}
	if len(c.St.S.Rules) != 0 {
		t.Errorf("all-day recording created %d rules, want 0", len(c.St.S.Rules))
	}
	if run.Counts["ledger_recorded"] != 0 {
		t.Errorf("ledger_recorded = %d, want 0", run.Counts["ledger_recorded"])
	}
	if u.Who[1] == entry.WhoSelf {
		t.Error("unattributed all-day line was mutated to WhoSelf")
	}

	// Part 2: Ordinary multi-person group chat keeps NOT_ABOUT_OWNER rules unchanged:
	// unfiled topics stay blocked while known k.topics still release via k.release.
	k := d8known()
	k.k7 = true
	k.k7group = true
	k.projects["porbit"] = "OrbitSync"
	k.byName[norm.Q("OrbitSync")] = []string{"projects/porbit"}
	k.topics = []string{"OrbitSync"}

	groupUnit := &Unit{
		Ref:    "chats/synth-group-reg-01",
		Entity: "chats",
		Day:    "2026-12-13",
		Meta:   kbsrc.Meta{ID: "synth-group-reg-01", Kind: "group", People: []string{"pa", "pb"}},
		Lines: []norm.Line{
			{N: 1, Speaker: "Kappa Samplo", Body: allDayGateClaim},
			{N: 2, Speaker: "Pulsar Fauxley", Body: "OrbitSync moved shard compaction into the nightly window."},
		},
		Who: map[int]string{1: "person:pa", 2: "person:pb"},
	}
	gd := triage.Decision{Chat: groupUnit.Ref, Shown: map[int]bool{1: true, 2: true}, Tier: triage.TierEngaged}
	cGroup, _ := newCurator(t, nil, "shadow")
	cGroup.Cfg.Language = "en"

	unfiledDecision := newAllDayGateItem()
	unfiledDecision.Kind = "decision"
	knownTopicStatus := schema.Item{
		About:        "projects/porbit",
		Kind:         "status",
		Claim:        "OrbitSync moved shard compaction into the nightly window.",
		Moment:       "kb_lookup",
		Impact:       "check the OrbitSync nightly schedule before running compaction",
		ImpactObject: "OrbitSync",
		Domain:       entry.Work,
		Confidence:   "high",
		Evidence:     []schema.Evidence{{N: 2, Quote: "OrbitSync moved shard compaction into the nightly window."}},
	}
	raw, _ := json.Marshal(schema.DailyOutput{
		Summary: []schema.Point{},
		Facts:   []schema.Item{unfiledDecision, knownTopicStatus},
	})
	gRun := &store.Run{ID: "run-group-reg", Counts: map[string]int{}}
	gDone := &store.Done{Key: "k-" + groupUnit.Ref, Prompt: schema.DailyPrompt, Day: groupUnit.Day}
	cGroup.ingest(cGroup.builder(groupUnit.Day, nil), groupUnit, gd, []string{"Psi Synthex"}, k, string(raw), gDone, gRun, nil)

	if got := rejected(cGroup, unfiledDecision.Claim); got != verify.NotAboutOwner {
		t.Errorf("group chat unfiled decision rejection = %q, want %q", got, verify.NotAboutOwner)
	}
	if kept(cGroup, unfiledDecision.Claim) || entryWith(cGroup, unfiledDecision.Claim) != nil {
		t.Error("group chat unfiled decision must not be persisted")
	}
	if code := rejected(cGroup, knownTopicStatus.Claim); code != "" {
		t.Errorf("group chat known-topic status rejected with %q, want release via k.release", code)
	}
	if !kept(cGroup, knownTopicStatus.Claim) {
		t.Error("group chat known-topic status should still be kept via k.release")
	}
}

func TestAllDayExternalWorkBlocksOwnerInclusiveSubjects(t *testing.T) {
	owner := []string{"Psi Synthex", "墨尘远"}
	k := d8known()

	// All first-person, collective, spoken implicit-self, generic role, and owner-name-fragment
	// subjects (including 2-char given name stripped from >=3-char Chinese owner name) must be rejected.
	blockedSubjects := []string{
		"我们",
		"咱们",
		"我方",
		"我这边",
		"我们组",
		"我们团队",
		"本组",
		"这边",
		"组里",
		"组内",
		"部门",
		"领导",
		"上级",
		"组长",
		"经理",
		"manager",
		"boss",
		"lead",
		"the manager",
		"our team",
		"my team",
		"my manager",
		"OurTeam",
		"MyManager",
		"Psi",
		"Psi 的团队",
		"Psi团队",
		"Psi's team",
		"Synthex Ops",
		"PsiSynthex组",
		"墨尘远",
		"墨尘远团队",
		"尘远",
		"尘远团队",
	}
	for _, kind := range []string{"decision", "commitment", "status"} {
		for _, about := range blockedSubjects {
			t.Run(kind+"_"+about, func(t *testing.T) {
				u := newAllDayGateUnit("recordings/synth-allday-owner-inc-01", "recordings", "day")
				it := newAllDayGateItem()
				it.About = about
				it.Kind = kind

				c, _ := newCurator(t, nil, "shadow")
				c.Cfg.Language = "en"
				d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
				raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{it}})
				run := &store.Run{ID: "run-owner-inc", Counts: map[string]int{}}
				done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
				c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)

				got := rejected(c, it.Claim)
				if got != verify.NotAboutOwner && got != RejRecordingSelfFactNoSelfSpeaker {
					t.Errorf("owner-inclusive subject %q (%s) rejection = %q, want %q or %q", about, kind, got, verify.NotAboutOwner, RejRecordingSelfFactNoSelfSpeaker)
				}
				if kept(c, it.Claim) || entryWith(c, it.Claim) != nil {
					t.Errorf("owner-inclusive subject %q (%s) must not be persisted", about, kind)
				}
			})
		}
	}

	// Non-false-positive controls: valid external work subsystems, cloud regions, and I/O names
	// that contain pronoun-like prefixes or substrings must not be misclassified as owner-inclusive.
	for _, allowed := range []string{
		"MySQL Cluster",
		"Source Gateway",
		"Epsilon Service",
		"US-East region",
		"us-west-2 cluster",
		"I/O scheduler",
		"WE Console",
		"ME Gateway",
		"Our World Data API",
	} {
		t.Run("allowed_"+allowed, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-control-01", "recordings", "day")
			it := newAllDayGateItem()
			it.About = allowed
			it.Kind = "decision"

			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
			raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{it}})
			run := &store.Run{ID: "run-control", Counts: map[string]int{}}
			done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
			c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)

			if code := rejected(c, it.Claim); code != "" {
				t.Errorf("valid external subsystem %q rejected with %q", allowed, code)
			}
			if !kept(c, it.Claim) {
				t.Errorf("valid external subsystem %q should be kept", allowed)
			}
		})
	}
}

func TestAllDayExternalWorkTypedEntityRefBoundaries(t *testing.T) {
	owner := []string{"Psi Synthex"}
	k := d8known()
	k.people["p-owner-1"] = "Psi Synthex"

	// Unknown or generic typed refs must be rejected regardless of casing or separator.
	for _, badRef := range []string{
		"Person:unknown",
		"PEOPLE/everyone",
		"person/someone",
		"people:misc",
		"person:jdoe",
		"people/p_1234",
		"project/none",
		"Project:none",
		"PEOPLE/",
		"person:",
	} {
		t.Run("reject_unknown_"+badRef, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-ref-bad-01", "recordings", "day")
			it := newAllDayGateItem()
			it.About = badRef
			it.Kind = "decision"

			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
			raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{it}})
			run := &store.Run{ID: "run-ref-bad", Counts: map[string]int{}}
			done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
			c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)

			if got := rejected(c, it.Claim); got != verify.NotAboutOwner {
				t.Errorf("unknown/generic ref %q rejection = %q, want %q", badRef, got, verify.NotAboutOwner)
			}
			if kept(c, it.Claim) || entryWith(c, it.Claim) != nil {
				t.Errorf("unknown/generic ref %q must not be persisted", badRef)
			}
		})
	}

	// Owner person refs must be blocked by gate two regardless of casing or separator.
	for _, ownerRef := range []string{
		"PEOPLE/p-owner-1",
		"Person:p-owner-1",
		"person/p-owner-1",
		"people:p-owner-1",
		"Person:self",
		"PEOPLE/本人",
	} {
		t.Run("gate2_owner_"+ownerRef, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-ref-owner-01", "recordings", "day")
			it := newAllDayGateItem()
			it.About = ownerRef
			it.Kind = "decision"

			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
			raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{it}})
			run := &store.Run{ID: "run-ref-owner", Counts: map[string]int{}}
			done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
			c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)

			if got := rejected(c, it.Claim); got != RejRecordingSelfFactNoSelfSpeaker {
				t.Errorf("owner ref %q rejection = %q, want %q", ownerRef, got, RejRecordingSelfFactNoSelfSpeaker)
			}
			if kept(c, it.Claim) || entryWith(c, it.Claim) != nil {
				t.Errorf("owner ref %q must not be persisted", ownerRef)
			}
		})
	}

	// Known non-owner KB refs must be admitted regardless of casing or separator and
	// normalized to canonical "person:<id>" / "project:<id>" subjects upon persistence.
	for _, tc := range []struct {
		ref         string
		wantSubject string
		isPerson    bool
	}{
		{ref: "Person:pa", wantSubject: "person:pa", isPerson: true},
		{ref: "PEOPLE/pa", wantSubject: "person:pa", isPerson: true},
		{ref: "people:pa", wantSubject: "person:pa", isPerson: true},
		{ref: "person/pa", wantSubject: "person:pa", isPerson: true},
		{ref: "Project:px", wantSubject: "project:px"},
		{ref: "PROJECTS/px", wantSubject: "project:px"},
		{ref: "project:px", wantSubject: "project:px"},
		{ref: "projects:px", wantSubject: "project:px"},
		{ref: "project/px", wantSubject: "project:px"},
	} {
		t.Run("allow_known_"+tc.ref, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-ref-ok-01", "recordings", "day")
			if tc.isPerson {
				if got := personOf(u, k, tc.ref); got != tc.wantSubject {
					t.Errorf("personOf(%q) = %q, want %q", tc.ref, got, tc.wantSubject)
				}
			}
			it := newAllDayGateItem()
			it.About = tc.ref
			it.Kind = "decision"

			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
			raw, _ := json.Marshal(schema.DailyOutput{Summary: []schema.Point{}, Facts: []schema.Item{it}})
			run := &store.Run{ID: "run-ref-ok", Counts: map[string]int{}}
			done := &store.Done{Key: "k-" + u.Ref, Prompt: schema.DailyPrompt, Day: u.Day}
			c.ingest(c.builder(u.Day, nil), u, d, owner, k, string(raw), done, run, nil)

			if code := rejected(c, it.Claim); code != "" {
				t.Errorf("known ref %q rejected with %q", tc.ref, code)
			}
			if !kept(c, it.Claim) {
				t.Errorf("known ref %q should be persisted", tc.ref)
			}
			e := entryWith(c, it.Claim)
			if e == nil {
				t.Fatalf("known ref %q persisted entry not found", tc.ref)
			}
			if e.Subject != tc.wantSubject {
				t.Errorf("known ref %q persisted subject = %q, want canonical %q", tc.ref, e.Subject, tc.wantSubject)
			}
		})
	}
}

func TestAllDayExternalWorkBlocksSensitiveWhyAndQuote(t *testing.T) {
	tests := []struct {
		name       string
		mutateUnit func(*Unit)
		mutateItem func(*schema.Item)
	}{
		{
			name: "surface work claim with sensitive health why",
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Why = "Delayed because the lead engineer experienced insomnia symptoms."
			},
		},
		{
			name: "surface work claim with sensitive finance why",
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Why = "Aligned with the quarterly salary payroll freeze."
			},
		},
		{
			name: "surface work claim with sensitive health quote",
			mutateUnit: func(u *Unit) {
				u.Lines[0].Body = "Nebula Queue moved metadata compaction into the maintenance window after discussing insomnia symptoms."
			},
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Evidence[0].Quote = "Nebula Queue moved metadata compaction into the maintenance window after discussing insomnia symptoms."
			},
		},
		{
			name: "surface work claim with sensitive finance quote",
			mutateUnit: func(u *Unit) {
				u.Lines[0].Body = "Nebula Queue moved metadata compaction into the maintenance window after checking wire transfer balance."
			},
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Evidence[0].Quote = "Nebula Queue moved metadata compaction into the maintenance window after checking wire transfer balance."
			},
		},
		{
			name: "nearby line appended by Supply carries sensitive health payload",
			mutateUnit: func(u *Unit) {
				u.Lines = append(u.Lines, norm.Line{
					N:    2,
					Body: "The 14:30 slot works since the lead engineer has insomnia symptoms checked every morning.",
				})
				u.Who[2] = ""
				u.WhoAuthority[2] = entry.AuthReportedByOther
				u.WhoReportedBy[2] = u.Ref
			},
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Claim = "Nebula Queue moved metadata compaction into the 14:30 maintenance window."
				it.Evidence = []schema.Evidence{{N: 1, Quote: allDayGateClaim}}
			},
		},
		{
			name: "same-line window appended by Supply carries sensitive health payload",
			mutateUnit: func(u *Unit) {
				u.Lines[0].Body = "Nebula Queue moved metadata compaction into the maintenance window; the 14:30 slot was chosen after discussing insomnia symptoms."
			},
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Claim = "Nebula Queue moved metadata compaction into the 14:30 maintenance window."
				it.Evidence = []schema.Evidence{{N: 1, Quote: "Nebula Queue moved metadata compaction into the maintenance window"}}
			},
		},
		{
			name: "nearby line appended by Supply carries sensitive finance payload",
			mutateUnit: func(u *Unit) {
				u.Lines = append(u.Lines, norm.Line{
					N:    2,
					Body: "The 14:30 slot follows the wire transfer balance check.",
				})
				u.Who[2] = ""
				u.WhoAuthority[2] = entry.AuthReportedByOther
				u.WhoReportedBy[2] = u.Ref
			},
			mutateItem: func(it *schema.Item) {
				it.Kind = "decision"
				it.Claim = "Nebula Queue moved metadata compaction into the 14:30 maintenance window."
				it.Evidence = []schema.Evidence{{N: 1, Quote: allDayGateClaim}}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := newAllDayGateUnit("recordings/synth-allday-sens-01", "recordings", "day")
			if tc.mutateUnit != nil {
				tc.mutateUnit(u)
			}
			it := newAllDayGateItem()
			if tc.mutateItem != nil {
				tc.mutateItem(&it)
			}

			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
			for _, l := range u.Lines {
				d.Shown[l.N] = true
			}
			d8ingest(t, c, u, d, schema.DailyOutput{Facts: []schema.Item{it}}, nil)
			if got := rejected(c, it.Claim); got != verify.NotAboutOwner {
				t.Errorf("rejection = %q, want %q (all=%+v)", got, verify.NotAboutOwner, c.St.S.Rejections)
			}
			if kept(c, it.Claim) || entryWith(c, it.Claim) != nil {
				t.Error("sensitive why/quote all-day fact must not be persisted")
			}
		})
	}

	// Positive control: benign nearby line appended by Supply still passes the post-Supply scan.
	t.Run("benign nearby line appended by Supply stays admitted", func(t *testing.T) {
		u := newAllDayGateUnit("recordings/synth-allday-sens-ok-01", "recordings", "day")
		u.Lines = append(u.Lines, norm.Line{
			N:    2,
			Body: "The 14:30 slot was confirmed after the staging benchmark completed.",
		})
		u.Who[2] = ""
		u.WhoAuthority[2] = entry.AuthReportedByOther
		u.WhoReportedBy[2] = u.Ref

		it := newAllDayGateItem()
		it.Kind = "decision"
		it.Claim = "Nebula Queue moved metadata compaction into the 14:30 maintenance window."
		it.Evidence = []schema.Evidence{{N: 1, Quote: allDayGateClaim}}

		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true, 2: true}, Tier: triage.TierOwn}
		d8ingest(t, c, u, d, schema.DailyOutput{Facts: []schema.Item{it}}, nil)
		if code := rejected(c, it.Claim); code != "" {
			t.Fatalf("benign Supply-expanded work fact rejected with %q (%+v)", code, c.St.S.Rejections)
		}
		if !kept(c, it.Claim) || entryWith(c, it.Claim) == nil {
			t.Fatal("benign Supply-expanded work fact should be persisted")
		}
	})
}

func TestAllDayExternalWorkFactTwoDayCorroborationSettlesWithoutStandingLeak(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"

	// Day 1: single ambient sighting stays Candidate and is not export-usable.
	u1 := newAllDayGateUnit("recordings/synth-allday-day1", "recordings", "day")
	u1.Day = "2026-12-13"
	d1 := triage.Decision{Chat: u1.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	it1 := newAllDayGateItem()
	it1.Kind = "decision"

	run1 := d8ingest(t, c, u1, d1, schema.DailyOutput{Facts: []schema.Item{it1}}, nil)
	c.MarkActive(u1.Day)
	c.settleAll(u1.Day, run1)

	e := entryWith(c, it1.Claim)
	if e == nil {
		t.Fatal("day 1 entry not persisted")
	}
	if e.Status != entry.Candidate {
		t.Fatalf("day 1 settled status = %q, want %q", e.Status, entry.Candidate)
	}
	if oneShot(e) {
		t.Fatal("single ambient recording quote must not satisfy oneShot")
	}
	if export.Usable(c.St.S, e) {
		t.Fatal("single-day ambient candidate must not be export-usable")
	}

	// Day 2: independent corroboration on a second active day settles via ordinary frequency rules,
	// while preserving reported_by_other provenance and never leaking into rules/ledger/non-world facets.
	u2 := newAllDayGateUnit("recordings/synth-allday-day2", "recordings", "day")
	u2.Day = "2026-12-14"
	d2 := triage.Decision{Chat: u2.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	it2 := newAllDayGateItem()
	it2.Kind = "decision"

	run2 := d8ingest(t, c, u2, d2, schema.DailyOutput{Facts: []schema.Item{it2}}, nil)
	c.MarkActive(u2.Day)
	c.settleAll(u2.Day, run2)

	settled := entryWith(c, it2.Claim)
	if settled == nil {
		t.Fatal("day 2 entry not found after settle")
	}
	if settled.Status != entry.Stable {
		t.Errorf("two-day corroborated status = %q, want %q", settled.Status, entry.Stable)
	}
	if !export.Usable(c.St.S, settled) {
		t.Error("two-day corroborated world entry should become export-usable under ordinary settle rules")
	}
	if settled.Facet != entry.World || settled.Domain != entry.Work {
		t.Errorf("settled facet/domain = %q/%q, want %q/%q", settled.Facet, settled.Domain, entry.World, entry.Work)
	}
	if settled.LedgerRef != "" {
		t.Errorf("settled ambient entry acquired ledger ref %q", settled.LedgerRef)
	}
	if len(settled.Evidence) < 2 {
		t.Fatalf("settled evidence len = %d, want >= 2", len(settled.Evidence))
	}
	for _, ev := range settled.Evidence {
		if ev.Who == entry.WhoSelf {
			t.Error("ambient evidence must never become WhoSelf after two-day settle")
		}
		if ev.Authority != entry.AuthReportedByOther || !ev.Reported {
			t.Errorf("ambient evidence authority/reported = %q/%v, want %q/true", ev.Authority, ev.Reported, entry.AuthReportedByOther)
		}
		if ch := entry.ChannelOf(ev, entry.UnitMeta{Kind: "recordings"}); ch.Weight() > entry.ChannelASR.Weight() {
			t.Errorf("ambient evidence channel = %q, above C3 ASR ceiling", ch)
		}
	}
	if run2.Counts["ledger_recorded"] != 0 || len(c.St.S.Rules) != 0 {
		t.Errorf("two-day ambient fact leaked into rules/ledger: ledger_recorded=%d rules=%d", run2.Counts["ledger_recorded"], len(c.St.S.Rules))
	}
	for _, other := range c.St.S.Entries {
		if other.Facet != entry.World {
			t.Errorf("unexpected non-world facet %q after two-day ambient settle", other.Facet)
		}
	}
}
