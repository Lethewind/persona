package settle

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// applicabilityCaseFile is the declarative synthetic table under
// testdata/applicability/cases.json. Every value is invented English fixture
// data; no real entry, workspace or person appears.
type applicabilityCaseFile struct {
	Cases []applicabilityCase `json:"cases"`
}

type applicabilityCase struct {
	ID       string                       `json:"id"`
	Input    ApplicabilityInput           `json:"input"`
	Want     applicabilityCaseWant        `json:"want"`
	Sessions []applicabilitySessionExpect `json:"sessions"`
}

type applicabilityCaseWant struct {
	PlaceValue         TriState    `json:"place_value"`
	ActorValue         TriState    `json:"actor_value"`
	TimeValue          TriState    `json:"time_value"`
	PlaceLimited       []Place     `json:"place_limited"`
	PlaceNotApplicable []Place     `json:"place_not_applicable"`
	ActorLimited       []ActorRole `json:"actor_limited"`
	ActorSeen          []ActorRole `json:"actor_seen"`
}

type applicabilitySessionExpect struct {
	Name                string       `json:"name"`
	Facts               SessionFacts `json:"facts"`
	WantShown           bool         `json:"want_shown"`
	WantReason          HideReason   `json:"want_reason"`
	WantCite            *bool        `json:"want_cite"`
	WantNoteContains    string       `json:"want_note_contains"`
	WantNoteContainsAll []string     `json:"want_note_contains_all"`
	WantNoteNotContains []string     `json:"want_note_not_contains"`
	WantPlaceUnverified *bool        `json:"want_place_unverified"`
	WantActorUnverified *bool        `json:"want_actor_unverified"`
}

func loadApplicabilityCases(t *testing.T) []applicabilityCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "applicability", "cases.json"))
	if err != nil {
		t.Fatalf("read applicability cases: %v", err)
	}
	var f applicabilityCaseFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse applicability cases: %v", err)
	}
	if len(f.Cases) == 0 {
		t.Fatal("no applicability cases loaded")
	}
	return f.Cases
}

// TestApplicabilityGoldenTable runs every declarative synthetic case and its
// session expectations through ComputeApplicability + Match.
func TestApplicabilityGoldenTable(t *testing.T) {
	for _, tc := range loadApplicabilityCases(t) {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			app := ComputeApplicability(tc.Input)

			if tc.Want.PlaceValue != "" && app.Place.Value != tc.Want.PlaceValue {
				t.Errorf("place value = %q, want %q (basis=%v)", app.Place.Value, tc.Want.PlaceValue, app.Place.Basis)
			}
			if tc.Want.ActorValue != "" && app.Actor.Value != tc.Want.ActorValue {
				t.Errorf("actor value = %q, want %q", app.Actor.Value, tc.Want.ActorValue)
			}
			if tc.Want.TimeValue != "" && app.Time.Value != tc.Want.TimeValue {
				t.Errorf("time value = %q, want %q (basis=%v)", app.Time.Value, tc.Want.TimeValue, app.Time.Basis)
			}
			if tc.Want.PlaceLimited != nil && !reflect.DeepEqual(app.Place.LimitedTo, tc.Want.PlaceLimited) {
				t.Errorf("place limited = %+v, want %+v", app.Place.LimitedTo, tc.Want.PlaceLimited)
			}
			if tc.Want.PlaceNotApplicable != nil && !reflect.DeepEqual(app.Place.NotApplicableAt, tc.Want.PlaceNotApplicable) {
				t.Errorf("place not_applicable = %+v, want %+v", app.Place.NotApplicableAt, tc.Want.PlaceNotApplicable)
			}
			if tc.Want.ActorLimited != nil && !reflect.DeepEqual(app.Actor.LimitedTo, tc.Want.ActorLimited) {
				t.Errorf("actor limited = %+v, want %+v", app.Actor.LimitedTo, tc.Want.ActorLimited)
			}
			if tc.Want.ActorSeen != nil && !reflect.DeepEqual(app.Actor.SeenAt, tc.Want.ActorSeen) {
				t.Errorf("actor seen = %+v, want %+v", app.Actor.SeenAt, tc.Want.ActorSeen)
			}

			for _, se := range tc.Sessions {
				se := se
				t.Run(se.Name, func(t *testing.T) {
					got := Match(app, se.Facts)
					if got.Shown != se.WantShown {
						t.Fatalf("shown = %v, want %v; reason=%q detail=%q", got.Shown, se.WantShown, got.Reason, got.Detail)
					}
					if se.WantReason != "" && got.Reason != se.WantReason {
						t.Errorf("reason = %q, want %q (detail=%q)", got.Reason, se.WantReason, got.Detail)
					}
					if se.WantCite != nil && got.Cite != *se.WantCite {
						t.Errorf("cite = %v, want %v (note=%q)", got.Cite, *se.WantCite, got.CitationNote)
					}
					if se.WantNoteContains != "" && !strings.Contains(got.CitationNote, se.WantNoteContains) {
						t.Errorf("citation note %q does not contain %q", got.CitationNote, se.WantNoteContains)
					}
					for _, sub := range se.WantNoteContainsAll {
						if !strings.Contains(got.CitationNote, sub) {
							t.Errorf("citation note %q does not contain %q", got.CitationNote, sub)
						}
					}
					for _, sub := range se.WantNoteNotContains {
						if strings.Contains(got.CitationNote, sub) {
							t.Errorf("citation note %q unexpectedly contains %q", got.CitationNote, sub)
						}
					}
					if se.WantPlaceUnverified != nil && got.PlaceUnverified != *se.WantPlaceUnverified {
						t.Errorf("place_unverified = %v, want %v", got.PlaceUnverified, *se.WantPlaceUnverified)
					}
					if se.WantActorUnverified != nil && got.ActorUnverified != *se.WantActorUnverified {
						t.Errorf("actor_unverified = %v, want %v", got.ActorUnverified, *se.WantActorUnverified)
					}
					// Every Match result must marshal deterministically.
					if _, err := json.Marshal(got); err != nil {
						t.Fatalf("marshal match result: %v", err)
					}
				})
			}
		})
	}
}

// TestPlaceProjectLimitAcrossLine verifies cross-project and main-conversation
// place-limit matching.
func TestPlaceProjectLimitAcrossLine(t *testing.T) {
	in := ApplicabilityInput{
		ID:            "synth-a-rule",
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		KnownProjects: []string{"project-alpha"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-a-chat", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Workspace: "project-alpha",
		}},
	}
	app := ComputeApplicability(in)
	if app.Place.Value != TriLimited {
		t.Fatalf("place value = %q, want limited", app.Place.Value)
	}
	wantNode := Place{System: SystemPersona, Project: "project-alpha"}
	if !containsPlace(app.Place.LimitedTo, wantNode) {
		t.Fatalf("LimitedTo = %+v, want node %+v", app.Place.LimitedTo, wantNode)
	}

	main := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Actor: ActorMain, Now: "2026-12-06"}
	if got := Match(app, main); !got.Shown {
		t.Errorf("main conversation must carry the project-A rule: %s %s", got.Reason, got.Detail)
	}
	beta := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Actor: ActorMain, Now: "2026-12-06"}
	got := Match(app, beta)
	if got.Shown || got.Reason != HidePlaceMismatch {
		t.Errorf("B-project session: shown=%v reason=%q, want hidden place_mismatch", got.Shown, got.Reason)
	}
	alphaTask := SessionFacts{
		Place: Place{System: SystemPersona, Project: "project-alpha", Task: "chats/synth-a-task"},
		Actor: ActorWorker, Now: "2026-12-06",
	}
	if got := Match(app, alphaTask); !got.Shown {
		t.Errorf("A-project task session must carry the rule: %s %s", got.Reason, got.Detail)
	}
}

// TestUnstatedShowsWithCitation proves the locked "unknown does not exclude"
// rule and the line-tail provenance content.
func TestUnstatedShowsWithCitation(t *testing.T) {
	in := ApplicabilityInput{
		ID: "synth-unstated",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-c3", Day: "2026-11-20", N: 7,
			Who: entry.WhoSelf, Role: "user", Workspace: "project-alpha",
		}},
	}
	app := ComputeApplicability(in)
	if app.Place.Value != TriUnstated {
		t.Fatalf("place value = %q, want unstated", app.Place.Value)
	}
	sess := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Now: "2026-12-06"}
	got := Match(app, sess)
	if !got.Shown {
		t.Fatalf("unstated rule must be shown: %s %s", got.Reason, got.Detail)
	}
	if !got.Cite {
		t.Fatal("expected Cite=true for unstated place reach")
	}
	for _, want := range []string{SystemPersona, "project-alpha", "2026-11-20", "chats/synth-c3"} {
		if !strings.Contains(got.CitationNote, want) {
			t.Errorf("citation note %q missing %q", got.CitationNote, want)
		}
	}
	if len(got.Citations) != 1 || got.Citations[0].Source != entry.SrcAssistant {
		t.Fatalf("citations = %+v", got.Citations)
	}
}

// TestDirectUserEverywhereAndCorrectionSequence covers narrowing, widening,
// revocation and the direct "it is the same everywhere" statement.
func TestCorrectionNarrowWidenRevokeAndUniversal(t *testing.T) {
	base := ApplicabilityInput{
		ID: "synth-corr",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-corr", Day: "2026-11-22",
			Who: entry.WhoSelf, Role: "user", Workspace: "project-alpha",
		}},
	}
	beta := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Now: "2026-12-06"}
	gamma := SessionFacts{Place: Place{System: SystemPersona, Project: "project-gamma"}, Now: "2026-12-06"}
	alpha := SessionFacts{Place: Place{System: SystemPersona, Project: "project-alpha"}, Now: "2026-12-06"}

	// Before any correction: unstated -> shown everywhere.
	baseApp := ComputeApplicability(base)
	if got := Match(baseApp, beta); !got.Shown {
		t.Fatalf("base beta should show: %s", got.Reason)
	}

	// Narrow: user says "not here" at project-beta.
	narrow := base
	narrow.Corrections = []ApplicabilityCorrection{{
		ID: "k1", At: "2026-12-06", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona, Project: "project-beta"},
	}}
	narrowApp := ComputeApplicability(narrow)
	if !containsPlace(narrowApp.Place.NotApplicableAt, Place{System: SystemPersona, Project: "project-beta"}) {
		t.Fatalf("NotApplicableAt = %+v", narrowApp.Place.NotApplicableAt)
	}
	if got := Match(narrowApp, beta); got.Shown || got.Reason != HidePlaceCorrected {
		t.Errorf("narrowed beta: shown=%v reason=%q want place_corrected", got.Shown, got.Reason)
	}
	if got := Match(narrowApp, alpha); !got.Shown {
		t.Errorf("narrow correction at beta must not silence alpha: %s", got.Reason)
	}
	main := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Now: "2026-12-06"}
	if got := Match(narrowApp, main); !got.Shown {
		t.Errorf("project-level correction must not silence main: %s", got.Reason)
	}

	// Widen: user says "applies here too" at project-gamma; the place joins
	// the used set but does not invent a universal threshold.
	widen := narrow
	widen.Corrections = append(widen.Corrections, ApplicabilityCorrection{
		ID: "k2", At: "2026-12-06", Type: ApplicabilityHereToo,
		Place: &Place{System: SystemPersona, Project: "project-gamma"},
	})
	widenApp := ComputeApplicability(widen)
	if !containsPlace(widenApp.Place.UsedAt, Place{System: SystemPersona, Project: "project-gamma"}) {
		t.Fatalf("UsedAt = %+v, want gamma growth node", widenApp.Place.UsedAt)
	}
	if widenApp.Place.Value != TriUnstated {
		t.Errorf("one extra sighting must not flip value to unlimited: %q", widenApp.Place.Value)
	}
	if got := Match(widenApp, gamma); !got.Shown {
		t.Errorf("widened gamma should show: %s", got.Reason)
	}

	// Revoke the narrow event: beta is back.
	revoked := widen
	revoked.Corrections = append(revoked.Corrections, ApplicabilityCorrection{
		ID: "k3", At: "2026-12-07", Type: ApplicabilityRevoke, Revokes: "k1",
	})
	revokedApp := ComputeApplicability(revoked)
	if len(revokedApp.Place.NotApplicableAt) != 0 {
		t.Fatalf("after revoke NotApplicableAt = %+v, want empty", revokedApp.Place.NotApplicableAt)
	}
	if got := Match(revokedApp, beta); !got.Shown {
		t.Errorf("beta must show after revoke: %s %s", got.Reason, got.Detail)
	}

	// Direct user "it is the same everywhere" -> unlimited, including another
	// system (no positive place node remains to conflict).
	universal := base
	universal.Corrections = []ApplicabilityCorrection{{
		ID: "u1", At: "2026-12-06", Type: ApplicabilityHereToo, All: true, DirectUser: true,
	}}
	universalApp := ComputeApplicability(universal)
	if universalApp.Place.Value != TriUnlimited {
		t.Fatalf("direct universal correction value = %q, want unlimited", universalApp.Place.Value)
	}
	otherSystem := SessionFacts{Place: Place{System: "legacy-platform", Project: "ws"}, Now: "2026-12-06"}
	if got := Match(universalApp, otherSystem); !got.Shown {
		t.Errorf("direct unlimited must match another system: %s", got.Reason)
	}

	// An active all-place narrow correction excludes every session.
	allNarrow := base
	allNarrow.Corrections = []ApplicabilityCorrection{{
		ID: "n1", At: "2026-12-06", Type: ApplicabilityNotHere, All: true,
	}}
	allNarrowApp := ComputeApplicability(allNarrow)
	if !allNarrowApp.Place.ExcludeAll {
		t.Fatal("ExcludeAll not set")
	}
	if got := Match(allNarrowApp, alpha); got.Shown || got.Reason != HidePlaceCorrected {
		t.Errorf("all-place narrow: shown=%v reason=%q", got.Shown, got.Reason)
	}
}

// TestActorLimitedToWorker covers the who-is-doing dimension and the rule that
// session class alone is recorded as SeenAt but does not narrow without an
// explicit addressee.
func TestActorLimitedToWorker(t *testing.T) {
	limited := ApplicabilityInput{
		ID:              "synth-actor",
		AddressedActors: []ActorRole{ActorWorker},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/synth-agent-1", Day: "2026-12-02",
			SessionClass: entry.SessionDispatchedTask,
		}},
	}
	app := ComputeApplicability(limited)
	if app.Actor.Value != TriLimited || !reflect.DeepEqual(app.Actor.LimitedTo, []ActorRole{ActorWorker}) {
		t.Fatalf("actor = %+v", app.Actor)
	}
	worker := SessionFacts{Place: Place{System: SystemPersona}, Actor: ActorWorker, Now: "2026-12-06"}
	if got := Match(app, worker); !got.Shown {
		t.Errorf("worker session should show: %s", got.Detail)
	}
	for _, actor := range []ActorRole{ActorMain, ActorLeader, ActorBackground} {
		sess := SessionFacts{Place: Place{System: SystemPersona}, Actor: actor, Now: "2026-12-06"}
		got := Match(app, sess)
		if got.Shown || got.Reason != HideActorMismatch {
			t.Errorf("actor %s: shown=%v reason=%q want actor_mismatch", actor, got.Shown, got.Reason)
		}
	}

	// Evidence-only session class: SeenAt records the worker class but the
	// actor value stays unstated and matching does not exclude the main.
	evidenceOnly := ApplicabilityInput{
		ID: "synth-actor-seen",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAgent, Ref: "agents/synth-agent-2", Day: "2026-12-02",
			SessionClass: entry.SessionCodingAgent,
		}},
	}
	eoApp := ComputeApplicability(evidenceOnly)
	if eoApp.Actor.Value != TriUnstated {
		t.Fatalf("evidence-only actor value = %q, want unstated", eoApp.Actor.Value)
	}
	if !reflect.DeepEqual(eoApp.Actor.SeenAt, []ActorRole{ActorWorker}) {
		t.Fatalf("SeenAt = %+v", eoApp.Actor.SeenAt)
	}
	main := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Actor: ActorMain, Now: "2026-12-06"}
	if got := Match(eoApp, main); !got.Shown {
		t.Errorf("session class alone must not narrow actor: %s", got.Reason)
	}

	// An actor correction is a hard exclusion even when the value is unstated.
	corrected := evidenceOnly
	corrected.Corrections = []ApplicabilityCorrection{{
		ID: "ac1", Type: ApplicabilityNotHere, Actor: ActorWorker,
	}}
	cApp := ComputeApplicability(corrected)
	workerSess := SessionFacts{Place: Place{System: SystemPersona}, Actor: ActorWorker, Now: "2026-12-06"}
	if got := Match(cApp, workerSess); got.Shown || got.Reason != HideActorCorrected {
		t.Errorf("actor correction: shown=%v reason=%q", got.Shown, got.Reason)
	}
}

// TestTimeDeadlinesAndRoughMarkers covers date expiry (half-open), the
// to-do reference slot and the rule that coarse duration words never create
// a deadline.
func TestTimeDeadlinesAndRoughMarkers(t *testing.T) {
	withDeadline := ApplicabilityInput{
		ID:       "synth-deadline",
		Vt:       &entry.ValidTime{F: "2026-01-01", T: "2026-11-30", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-d", Day: "2026-01-02"}},
	}
	app := ComputeApplicability(withDeadline)
	for _, tc := range []struct {
		now       string
		wantShown bool
	}{
		{"2026-11-29", true},
		{"2026-11-30", false}, // exclusive end at day precision
		{"2026-12-01", false},
	} {
		sess := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Now: tc.now}
		got := Match(app, sess)
		if got.Shown != tc.wantShown {
			t.Errorf("deadline now=%s shown=%v reason=%q want %v", tc.now, got.Shown, got.Reason, tc.wantShown)
		}
	}

	// Month precision end.
	monthEnd := ApplicabilityInput{
		ID:       "synth-month-end",
		Vt:       &entry.ValidTime{T: "2026-11", P: entry.VTPrecMonth},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-m", Day: "2026-10-01"}},
	}
	mApp := ComputeApplicability(monthEnd)
	if got := Match(mApp, SessionFacts{Place: Place{System: SystemPersona}, Now: "2026-12-01"}); got.Shown || got.Reason != HideExpired {
		t.Errorf("month end: shown=%v reason=%q", got.Shown, got.Reason)
	}

	// Rough horizon ("weeks") plus a seed effective marker: a from-bound is
	// taken, but no to-bound is invented.
	rough := ApplicabilityInput{
		ID:       "synth-rough",
		Horizon:  entry.HorizonWeeks,
		Seed:     &entry.SeedInfo{Source: "synth-source", ID: "s1", Effective: "2026-10-01", Expiring: "recent"},
		Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/synth-source/s1", Day: "2026-10-01"}},
	}
	rApp := ComputeApplicability(rough)
	if rApp.Time.Vt == nil || rApp.Time.Vt.F != "2026-10-01" || rApp.Time.Vt.T != "" {
		t.Fatalf("time vt = %+v", rApp.Time.Vt)
	}
	if rApp.Time.RoughHorizon != entry.HorizonWeeks || rApp.Time.SeedExpiring != "recent" {
		t.Fatalf("rough markers = %q/%q", rApp.Time.RoughHorizon, rApp.Time.SeedExpiring)
	}
	if got := Match(rApp, SessionFacts{Place: Place{System: SystemPersona}, Now: "2027-01-01"}); !got.Shown {
		t.Errorf("rough duration must not expire: %s", got.Reason)
	}

	// Todo reference unresolved vs resolved.
	todo := ApplicabilityInput{
		ID:       "synth-todo",
		TodoEnd:  &TodoEndRef{TodoID: "todo-synth-7"},
		Evidence: []entry.Evidence{{Source: entry.SrcTodo, Ref: "todos/todo-synth-7", Day: "2026-11-25"}},
	}
	tApp := ComputeApplicability(todo)
	if got := Match(tApp, SessionFacts{Place: Place{System: SystemPersona}, Now: "2026-12-10"}); !got.Shown {
		t.Errorf("unresolved todo reference must not expire: %s", got.Reason)
	}
	todo.TodoEnd.ResolvedAt = "2026-12-10"
	tApp2 := ComputeApplicability(todo)
	if got := Match(tApp2, SessionFacts{Place: Place{System: SystemPersona}, Now: "2026-12-09"}); !got.Shown {
		t.Errorf("before todo close should show: %s", got.Reason)
	}
	if got := Match(tApp2, SessionFacts{Place: Place{System: SystemPersona}, Now: "2026-12-10"}); got.Shown || got.Reason != HideExpired {
		t.Errorf("on todo close day: shown=%v reason=%q want expired", got.Shown, got.Reason)
	}
}

// TestOldStateFixtureLoadsAndStable loads a synthetic old state.json shape
// (entries map keyed by id, the persisted store.State layout) and verifies
// the pure function gives stable results from the loaded entries.
func TestOldStateFixtureLoadsAndStable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "applicability", "old_state.json"))
	if err != nil {
		t.Fatalf("read old state fixture: %v", err)
	}
	var state struct {
		Version int                     `json:"version"`
		Entries map[string]*entry.Entry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("unmarshal old state: %v", err)
	}
	if len(state.Entries) != 3 {
		t.Fatalf("loaded %d entries, want 3", len(state.Entries))
	}

	// 1) Legacy default global: the adapter is told the global scope is the
	// old default fill; it must compute unstated and keep the seed
	// origin as a citation place. KnownProjects is nil so legacy workspace
	// entries below rely strictly on evidence Workspace / Seed rules.
	legacyGlobal := state.Entries["synth-old-global-default"]
	if legacyGlobal == nil {
		t.Fatal("missing synth-old-global-default")
	}
	in := ApplicabilityFromEntry(legacyGlobal, true, nil, nil)
	app1 := ComputeApplicability(in)
	app2 := ComputeApplicability(in)
	b1, err := json.Marshal(app1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(app2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("recompute bytes differ:\n%s\n%s", b1, b2)
	}
	if app1.Place.Value != TriUnstated {
		t.Errorf("legacy default global value = %q, want unstated", app1.Place.Value)
	}
	if !containsPlaceWithSystem(app1.Place.UsedAt, "legacy-archive") {
		t.Errorf("UsedAt = %+v, want legacy-archive origin", app1.Place.UsedAt)
	}
	main := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Actor: ActorMain, Now: "2026-12-06"}
	got := Match(app1, main)
	if !got.Shown || !got.Cite || !strings.Contains(got.CitationNote, "legacy-archive") {
		t.Errorf("legacy global entry match: shown=%v cite=%v note=%q reason=%q", got.Shown, got.Cite, got.CitationNote, got.Reason)
	}

	// 2) Old workspace-scoped entry under another system: hidden even in the
	// current main conversation (the six legacy cases of the design).
	legacyWS := state.Entries["synth-old-workspace-rule"]
	wsApp := ComputeApplicability(ApplicabilityFromEntry(legacyWS, false, nil, nil))
	if wsApp.Place.Value != TriLimited {
		t.Errorf("legacy workspace value = %q, want limited", wsApp.Place.Value)
	}
	if got := Match(wsApp, main); got.Shown || got.Reason != HidePlaceMismatch {
		t.Errorf("legacy workspace in main: shown=%v reason=%q want place_mismatch", got.Shown, got.Reason)
	}
	if got := Match(wsApp, SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Now: "2026-12-06"}); got.Shown || got.Reason != HidePlaceMismatch {
		t.Errorf("legacy workspace in beta: shown=%v reason=%q", got.Shown, got.Reason)
	}

	// 3) Current project entry with leverage and stamped session class.
	current := state.Entries["synth-current-project-rule"]
	curApp := ComputeApplicability(ApplicabilityFromEntry(current, false, nil, nil))
	if curApp.Place.Value != TriLimited {
		t.Errorf("current project value = %q, want limited", curApp.Place.Value)
	}
	if !reflect.DeepEqual(curApp.Actor.SeenAt, []ActorRole{ActorMain}) {
		t.Errorf("actor seen = %+v, want [main]", curApp.Actor.SeenAt)
	}
	if got := Match(curApp, SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Now: "2026-12-06"}); got.Shown || got.Reason != HidePlaceMismatch {
		t.Errorf("current project rule in beta: shown=%v reason=%q", got.Shown, got.Reason)
	}
	if got := Match(curApp, main); !got.Shown {
		t.Errorf("current project rule in main should show: %s", got.Reason)
	}
}

// TestComputeByteIdenticalAndOrderIndependent locks the determinism contract:
// same input recomputes to byte-identical JSON, and reordering evidence rows
// (which only feed sorted sets/citations) does not change the bytes.
func TestComputeByteIdenticalAndOrderIndependent(t *testing.T) {
	in := ApplicabilityInput{
		ID:            "synth-determinism",
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		KnownProjects: []string{"project-alpha"},
		Reach:         entry.ReachProject,
		Horizon:       entry.HorizonLasting,
		Vt:            &entry.ValidTime{F: "2026-01-01", T: "2027-01-01", P: entry.VTPrecDay},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "chats/synth-det-2", Day: "2026-12-02", N: 2, SessionClass: entry.SessionDirectHuman, Workspace: "project-alpha"},
			{Source: entry.SrcAgent, Ref: "agents/synth-det-1", Day: "2026-12-01", N: 5, SessionClass: entry.SessionDispatchedTask, Workspace: "project-alpha"},
			{Source: "legacy-archive", Ref: "archive/det-3", Day: "2026-11-30", Workspace: "project-alpha"},
		},
		Corrections: []ApplicabilityCorrection{
			{ID: "c1", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-gamma"}},
		},
	}
	first := ComputeApplicability(in)
	bFirst, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		b, err := json.Marshal(ComputeApplicability(in))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, bFirst) {
			t.Fatalf("recompute %d bytes differ", i)
		}
	}

	reordered := in
	reordered.Evidence = []entry.Evidence{in.Evidence[2], in.Evidence[0], in.Evidence[1]}
	bReordered, err := json.Marshal(ComputeApplicability(reordered))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bReordered, bFirst) {
		t.Fatalf("evidence reorder changed output bytes:\nfirst=%s\nreordered=%s", bFirst, bReordered)
	}

	m1, _ := json.Marshal(Match(first, SessionFacts{Place: Place{System: SystemPersona, Project: "project-alpha"}, Actor: ActorWorker, Now: "2026-12-06"}))
	m2, _ := json.Marshal(Match(first, SessionFacts{Place: Place{System: SystemPersona, Project: "project-alpha"}, Actor: ActorWorker, Now: "2026-12-06"}))
	if !bytes.Equal(m1, m2) {
		t.Fatal("Match output not byte-identical")
	}
}

// TestSystemOfSourceTable locks the source-prefix -> system classification.
func TestSystemOfSourceTable(t *testing.T) {
	cases := []struct {
		source string
		ref    string
		want   string
	}{
		{entry.SrcAssistant, "chats/x", SystemPersona},
		{entry.SrcAgent, "agents/x", SystemPersona},
		{entry.SrcRecording, "recordings/x", SystemPersona},
		{entry.SrcLedger, "ledger/x", SystemPersona},
		{"S13", "chats/x", SystemPersona},
		{"s1", "chats/x", SystemPersona},
		{"seed", "seed/legacy-archive/rule-1", "legacy-archive"},
		{"", "seed/other-archive/rule-2", "other-archive"},
		{"seed", "seed/Enk-Archive/rule-3", "enk-archive"},
		{"legacy-archive", "archive/x", "legacy-archive"},
		{"Legacy-Archive", "archive/x", "legacy-archive"},
		{"", "chats/synth-x", SystemPersona},
		{"", "Chats/synth-y", SystemPersona},
		{"", "archive/old-x", "ref:archive"},
		{"", "Archive/old-y", "ref:archive"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := SystemOfSource(tc.source, tc.ref); got != tc.want {
			t.Errorf("SystemOfSource(%q,%q) = %q, want %q", tc.source, tc.ref, got, tc.want)
		}
	}
}

// TestRenderCitationNoteStableAndDeduped checks the deterministic tail
// rendering and deduplication.
func TestRenderCitationNoteStableAndDeduped(t *testing.T) {
	cs := []Citation{
		{System: SystemPersona, Place: Place{System: SystemPersona, Project: "project-alpha"}, Day: "2026-11-20", Ref: "chats/a"},
		{System: SystemPersona, Place: Place{System: SystemPersona, Project: "project-alpha"}, Day: "2026-11-20", Ref: "chats/a"},
		{System: "legacy-platform", Place: Place{System: "legacy-platform"}, Day: "2026-11-10", Ref: "archive/b"},
	}
	note := RenderCitationNote(cs)
	if strings.Count(note, "chats/a") != 1 {
		t.Errorf("duplicate citation not deduped in %q", note)
	}
	if !strings.Contains(note, "legacy-platform") || !strings.Contains(note, "project-alpha") {
		t.Errorf("note %q missing coordinates", note)
	}
	if RenderCitationNote(cs) != note {
		t.Error("citation note rendering not stable")
	}
	if RenderCitationNote(nil) != "" {
		t.Error("empty citations must render empty note")
	}
}

func containsPlace(set []Place, want Place) bool {
	for _, p := range set {
		if placeKey(p) == placeKey(want) {
			return true
		}
	}
	return false
}

func containsPlaceWithSystem(set []Place, system string) bool {
	for _, p := range set {
		if normCoord(p.System) == normCoord(system) {
			return true
		}
	}
	return false
}

// TestCitationTailBySessionLine verifies that for an unstated place reach,
// the line-tail citation is decided per current session against the UsedAt set.
// Six synthetic place geometries are covered:
//
//	① evidence at project A; session at A or a task under A -> no note;
//	② same evidence; session at project B -> note naming A;
//	③ same evidence; session in the main conversation -> note naming A
//	   (A is below main and does not wrap the main occasion);
//	④ evidence at the main/top origin; session at any same-system project
//	   -> no note;
//	⑤ evidence entirely in another system; any current persona session
//	   -> note naming the foreign system;
//	⑥ an "applies here too" correction at B suppresses the note in B but
//	   not in C; revoking that correction restores the B note.
func TestCitationTailBySessionLine(t *testing.T) {
	now := "2026-12-06"
	root := Place{System: SystemPersona}

	atA := ApplicabilityInput{
		ID: "synth-cite-a",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-cite-a", Day: "2026-12-01",
			Who: entry.WhoSelf, Role: "user", Workspace: "project-alpha",
		}},
	}
	appA := ComputeApplicability(atA)
	if appA.Place.Value != TriUnstated {
		t.Fatalf("setup: place value = %q, want unstated", appA.Place.Value)
	}
	if !containsPlace(appA.Place.UsedAt, Place{System: SystemPersona, Project: "project-alpha"}) {
		t.Fatalf("UsedAt = %+v, want project-alpha anchor", appA.Place.UsedAt)
	}

	// ① A project session and a task under A: shown, no tail citation.
	for name, sess := range map[string]SessionFacts{
		"a-project": {Place: Place{System: SystemPersona, Project: "project-alpha"}, Now: now},
		"a-task":    {Place: Place{System: SystemPersona, Project: "project-alpha", Task: "chats/synth-cite-a-task"}, Now: now},
	} {
		got := Match(appA, sess)
		if !got.Shown {
			t.Errorf("① %s: hidden %s %s", name, got.Reason, got.Detail)
		}
		if got.Cite {
			t.Errorf("① %s: cite=true note=%q, want no citation (evidenced here)", name, got.CitationNote)
		}
		if got.CiteReason != CiteReasonEvidencedHere {
			t.Errorf("① %s: cite_reason=%q, want %q", name, got.CiteReason, CiteReasonEvidencedHere)
		}
	}

	// ② B project session: shown with the A origin note.
	bSess := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta"}, Now: now}
	gotB := Match(appA, bSess)
	if !gotB.Shown || !gotB.Cite || gotB.CiteReason != CiteReasonUnstatedOrigin {
		t.Fatalf("② B: shown=%v cite=%v reason=%q", gotB.Shown, gotB.Cite, gotB.CiteReason)
	}
	if !strings.Contains(gotB.CitationNote, "project-alpha") {
		t.Errorf("② B citation note %q missing project-alpha", gotB.CitationNote)
	}

	// ③ Main conversation: the A node is below main and does not wrap it.
	mainSess := SessionFacts{Place: root, MainConversation: true, Actor: ActorMain, Now: now}
	gotMain := Match(appA, mainSess)
	if !gotMain.Shown || !gotMain.Cite {
		t.Fatalf("③ main: shown=%v cite=%v", gotMain.Shown, gotMain.Cite)
	}
	if !strings.Contains(gotMain.CitationNote, "project-alpha") {
		t.Errorf("③ main citation note %q missing project-alpha", gotMain.CitationNote)
	}

	// ④ Evidence at the main/top origin (no location stamp) wraps every
	// same-system project session.
	atMain := ApplicabilityInput{
		ID: "synth-cite-main",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-main-chat", Day: "2026-11-20",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		}},
	}
	appMain := ComputeApplicability(atMain)
	if !containsPlace(appMain.Place.UsedAt, root) {
		t.Fatalf("main-origin UsedAt = %+v, want root %+v", appMain.Place.UsedAt, root)
	}
	for _, proj := range []string{"project-alpha", "project-beta", "project-gamma"} {
		sess := SessionFacts{Place: Place{System: SystemPersona, Project: proj}, Now: now}
		got := Match(appMain, sess)
		if !got.Shown || got.Cite || got.CiteReason != CiteReasonEvidencedHere {
			t.Errorf("④ project %s: shown=%v cite=%v reason=%q note=%q", proj, got.Shown, got.Cite, got.CiteReason, got.CitationNote)
		}
	}

	// ⑤ Evidence entirely in another system: persona sessions cite it.
	atLegacy := ApplicabilityInput{
		ID:       "synth-cite-legacy",
		Evidence: []entry.Evidence{{Source: "legacy-platform", Ref: "archive/cite-x", Day: "2026-11-10"}},
	}
	appLegacy := ComputeApplicability(atLegacy)
	gotLegacy := Match(appLegacy, bSess)
	if !gotLegacy.Shown || !gotLegacy.Cite {
		t.Fatalf("⑤ legacy vs B: shown=%v cite=%v", gotLegacy.Shown, gotLegacy.Cite)
	}
	if !strings.Contains(gotLegacy.CitationNote, "legacy-platform") {
		t.Errorf("⑤ B citation note %q missing legacy-platform", gotLegacy.CitationNote)
	}
	gotLegacyMain := Match(appLegacy, mainSess)
	if !gotLegacyMain.Shown || !gotLegacyMain.Cite || !strings.Contains(gotLegacyMain.CitationNote, "legacy-platform") {
		t.Errorf("⑤ legacy vs main: shown=%v cite=%v note=%q reason=%q", gotLegacyMain.Shown, gotLegacyMain.Cite, gotLegacyMain.CitationNote, gotLegacyMain.Reason)
	}

	// ⑥ "Applies here too" at B grows UsedAt: B loses the note, C keeps it;
	// revoking the widen restores the B note.
	widenB := atA
	widenB.Corrections = []ApplicabilityCorrection{{
		ID: "w1", At: "2026-12-06", Type: ApplicabilityHereToo,
		Place: &Place{System: SystemPersona, Project: "project-beta"},
	}}
	appWiden := ComputeApplicability(widenB)
	if !containsPlace(appWiden.Place.UsedAt, Place{System: SystemPersona, Project: "project-beta"}) {
		t.Fatalf("widen UsedAt = %+v, missing B node", appWiden.Place.UsedAt)
	}
	gotBW := Match(appWiden, bSess)
	if !gotBW.Shown || gotBW.Cite || gotBW.CiteReason != CiteReasonEvidencedHere {
		t.Errorf("⑥ B after widen: shown=%v cite=%v reason=%q", gotBW.Shown, gotBW.Cite, gotBW.CiteReason)
	}
	bTaskSess := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta", Task: "chats/b-task"}, Now: now}
	if gotBTask := Match(appWiden, bTaskSess); !gotBTask.Shown || gotBTask.Cite || gotBTask.CiteReason != CiteReasonEvidencedHere {
		t.Errorf("⑥ B task after widen: shown=%v cite=%v reason=%q", gotBTask.Shown, gotBTask.Cite, gotBTask.CiteReason)
	}
	cSess := SessionFacts{Place: Place{System: SystemPersona, Project: "project-gamma"}, Now: now}
	gotC := Match(appWiden, cSess)
	if !gotC.Shown || !gotC.Cite || !strings.Contains(gotC.CitationNote, "project-alpha") || !strings.Contains(gotC.CitationNote, "project-beta") {
		t.Errorf("⑥ C after B widen: shown=%v cite=%v note=%q want both alpha and beta", gotC.Shown, gotC.Cite, gotC.CitationNote)
	}

	revoked := widenB
	revoked.Corrections = append(append([]ApplicabilityCorrection{}, widenB.Corrections...), ApplicabilityCorrection{
		ID: "w2", At: "2026-12-07", Type: ApplicabilityRevoke, Revokes: "w1",
	})
	appRevoked := ComputeApplicability(revoked)
	if containsPlace(appRevoked.Place.UsedAt, Place{System: SystemPersona, Project: "project-beta"}) {
		t.Fatalf("after revoke UsedAt = %+v still contains B", appRevoked.Place.UsedAt)
	}
	gotBR := Match(appRevoked, bSess)
	if !gotBR.Shown || !gotBR.Cite || gotBR.CiteReason != CiteReasonUnstatedOrigin {
		t.Errorf("⑥ B after revoke: shown=%v cite=%v reason=%q, want citation restored", gotBR.Shown, gotBR.Cite, gotBR.CiteReason)
	}
	if strings.Contains(gotBR.CitationNote, "project-beta") {
		t.Errorf("⑥ B after revoke: note %q still contains revoked project-beta", gotBR.CitationNote)
	}
	gotCR := Match(appRevoked, cSess)
	if !gotCR.Shown || !gotCR.Cite || !strings.Contains(gotCR.CitationNote, "project-alpha") || strings.Contains(gotCR.CitationNote, "project-beta") {
		t.Errorf("⑥ C after revoke: shown=%v cite=%v note=%q want alpha only", gotCR.Shown, gotCR.Cite, gotCR.CitationNote)
	}
}
