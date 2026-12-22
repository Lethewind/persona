package curate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const syntheticPrivacyMarker = "synthetic-private-marker"

func syntheticPrivacyDoc(lines []norm.Line) Unit {
	return Unit{
		Ref:    "docs/synthetic-privacy-doc",
		Entity: "docs",
		Meta: kbsrc.Meta{
			ID:   "synthetic-privacy-doc",
			Kind: "doc",
			Name: "Synthetic Privacy Doc",
		},
		Lines: lines,
	}
}

func decideSyntheticPrivacyUnit(t *testing.T, u *Unit, cfg triage.Config) triage.Decision {
	t.Helper()
	d := triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines}, cfg)
	d.Chat = u.Ref
	return d
}

// TestAdmitSmallDayReappliesLinePrivacy covers the small-day admission path:
// promoting an otherwise undecided unit must not restore raw lines that the
// triage privacy filter removed.
func TestAdmitSmallDayReappliesLinePrivacy(t *testing.T) {
	newConfig := func() triage.Config {
		return triage.Config{
			AdmitAllBelow: 1 << 20,
			Private:       []string{syntheticPrivacyMarker},
		}
	}

	t.Run("partially private unit admits only ordinary lines", func(t *testing.T) {
		cfg := newConfig()
		u := syntheticPrivacyDoc([]norm.Line{
			{N: 1, Body: "ordinary first planning note"},
			{N: 2, Body: "this line carries " + syntheticPrivacyMarker + " and must stay hidden"},
			{N: 3, Body: "ordinary final planning note"},
		})
		d := decideSyntheticPrivacyUnit(t, &u, cfg)
		if d.Action != triage.AI {
			t.Fatalf("setup decision action = %q, want AI", d.Action)
		}
		ds := []triage.Decision{d}

		if !admitSmallDay(ds, []Unit{u}, cfg) {
			t.Fatal("small-day shortcut did not activate")
		}
		d = ds[0]
		if d.Action != triage.Include || d.Rule != triage.RSmall {
			t.Fatalf("promoted decision = %s/%s, want include/RSmall", d.Rule, d.Action)
		}
		if !d.Shown[1] || !d.Shown[3] {
			t.Fatalf("ordinary lines not shown: %v", d.Shown)
		}
		if d.Shown[2] {
			t.Fatalf("privacy-matched line was marked shown: %v", d.Shown)
		}
	})

	t.Run("fully private unit stays dropped with no shown lines", func(t *testing.T) {
		cfg := newConfig()
		u := syntheticPrivacyDoc([]norm.Line{
			{N: 1, Body: "first " + syntheticPrivacyMarker + " line"},
			{N: 2, Body: "second " + syntheticPrivacyMarker + " line"},
		})
		d := decideSyntheticPrivacyUnit(t, &u, cfg)
		if d.Rule != triage.RPrivate || d.Action != triage.Drop {
			t.Fatalf("setup decision = %s/%s, want P0_private/drop", d.Rule, d.Action)
		}
		ds := []triage.Decision{d}

		admitSmallDay(ds, []Unit{u}, cfg)
		d = ds[0]
		if d.Action != triage.Drop || d.Rule != triage.RPrivate {
			t.Fatalf("fully private decision changed to %s/%s", d.Rule, d.Action)
		}
		if len(d.Shown) != 0 {
			t.Fatalf("fully private decision has shown lines: %v", d.Shown)
		}
	})

	t.Run("unit without privacy matches is admitted whole", func(t *testing.T) {
		cfg := newConfig()
		u := syntheticPrivacyDoc([]norm.Line{
			{N: 1, Body: "ordinary first planning note"},
			{N: 2, Body: "ordinary second planning note"},
		})
		d := decideSyntheticPrivacyUnit(t, &u, cfg)
		ds := []triage.Decision{d}

		admitSmallDay(ds, []Unit{u}, cfg)
		d = ds[0]
		if d.Action != triage.Include || d.Rule != triage.RSmall {
			t.Fatalf("promoted decision = %s/%s, want include/RSmall", d.Rule, d.Action)
		}
		if !d.Shown[1] || !d.Shown[2] {
			t.Fatalf("ordinary lines not fully shown: %v", d.Shown)
		}
	})

	t.Run("zero visible lines fail closed even with an inconsistent upstream decision", func(t *testing.T) {
		cfg := newConfig()
		u := syntheticPrivacyDoc([]norm.Line{
			{N: 1, Body: syntheticPrivacyMarker},
		})
		d := triage.Decision{
			Chat:   u.Ref,
			Rule:   triage.DDoc,
			Action: triage.AI,
			Shown:  map[int]bool{1: true},
		}
		ds := []triage.Decision{d}

		admitSmallDay(ds, []Unit{u}, cfg)
		d = ds[0]
		if d.Action != triage.Drop || d.Rule != triage.RPrivate {
			t.Fatalf("zero-visible decision = %s/%s, want P0_private/drop", d.Rule, d.Action)
		}
		if len(d.Shown) != 0 || d.Tokens != 0 {
			t.Fatalf("zero-visible decision retained extraction state: shown=%v tokens=%d", d.Shown, d.Tokens)
		}
	})
}

// TestBuildStanceUnitsPrivateDefense forces Shown to include privacy-matched
// lines, simulating an upstream admission regression. None of those lines may
// survive into the stance body or the speaker-attributed line slices.
func TestBuildStanceUnitsPrivateDefense(t *testing.T) {
	u := Unit{
		Ref:    "chats/synthetic-privacy-room",
		Entity: "chats",
		Meta: kbsrc.Meta{
			ID:   "synthetic-privacy-room",
			Kind: "group",
			Name: "Synthetic Privacy Room",
		},
		Lines: []norm.Line{
			{N: 1, Speaker: "owner", Body: "ordinary owner judgement"},
			{N: 2, Speaker: "owner", Body: "owner line with " + syntheticPrivacyMarker},
			{N: 3, Speaker: "other", Body: "other line with " + syntheticPrivacyMarker},
			{N: 4, Speaker: "other", Body: "ordinary other reply"},
		},
		Who: map[int]string{
			1: entry.WhoSelf,
			2: entry.WhoSelf,
			3: "person:synthetic-other",
			4: "person:synthetic-other",
		},
	}
	d := triage.Decision{
		Chat:   u.Ref,
		Rule:   triage.RPin,
		Action: triage.Include,
		Shown:  map[int]bool{1: true, 2: true, 3: true, 4: true},
	}
	byRef := map[string]*Unit{u.Ref: &u}

	got := buildStanceUnitsFromAdmitted("2026-12-16", []triage.Decision{d}, byRef, defaultDailyStanceMaxUnits, []string{syntheticPrivacyMarker})
	if len(got) != 1 {
		t.Fatalf("stance units = %d, want 1", len(got))
	}
	su := got[0]
	if strings.Contains(su.Body, syntheticPrivacyMarker) {
		t.Errorf("privacy-matched text leaked into stance body: %q", su.Body)
	}
	if !strings.Contains(su.Body, "ordinary owner judgement") || !strings.Contains(su.Body, "ordinary other reply") {
		t.Errorf("ordinary lines missing from stance body: %q", su.Body)
	}
	if len(su.OwnerLines) != 1 || strings.Contains(strings.Join(su.OwnerLines, "\n"), syntheticPrivacyMarker) {
		t.Errorf("owner lines leaked privacy text: %q", su.OwnerLines)
	}
	if len(su.OtherLines) != 1 || strings.Contains(strings.Join(su.OtherLines, "\n"), syntheticPrivacyMarker) {
		t.Errorf("other lines leaked privacy text: %q", su.OtherLines)
	}

	uPrivateOnly := u
	uPrivateOnly.Ref = "chats/synthetic-privacy-only"
	uPrivateOnly.Lines = []norm.Line{{N: 1, Speaker: "owner", Body: syntheticPrivacyMarker}}
	dPrivateOnly := triage.Decision{
		Chat:   uPrivateOnly.Ref,
		Rule:   triage.RPin,
		Action: triage.Include,
		Shown:  map[int]bool{1: true},
	}
	if got := buildStanceUnitsFromAdmitted("2026-12-16", []triage.Decision{dPrivateOnly}, map[string]*Unit{uPrivateOnly.Ref: &uPrivateOnly}, defaultDailyStanceMaxUnits, []string{syntheticPrivacyMarker}); len(got) != 0 {
		t.Fatalf("private-only unit produced %d stance unit(s)", len(got))
	}
}
