package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Whether a reading treats an entry as a fact about the user comes from the
// entry itself wherever one is at hand; the context's PersonFact applies only
// to a store read without its entry. Every expectation is written by hand;
// the data is synthetic.

var personAlpha = Place{System: SystemPersona, Project: "project-alpha"}

// alphaEntry is an entry scoped to project-alpha, seen once there. As a self
// fact (a persona role stated by the user in their own words) it is a fact
// about the user; otherwise it is an ordinary behaviour entry.
func alphaEntry(id, unit string, selfFact bool) *entry.Entry {
	e := &entry.Entry{
		ID: id, Count: 1, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{{Source: "S1", Ref: unit, Day: "2026-12-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	if selfFact {
		e.Facet = entry.Persona
		e.Type = "role"
		e.Evidence[0].Who = entry.WhoSelf
		e.Evidence[0].Quote = "synth-quote"
	}
	return e
}

// alphaStore is a readable store for alphaEntry: one group stated for
// project-alpha.
func alphaStore(t *testing.T, e *entry.Entry) *entry.Claims {
	t.Helper()
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, unit: e.Evidence[0].Ref, day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

// expectPersonPlace checks every group of r: a fact about the user has an
// unlimited place with project-alpha kept as a citation only; any other entry
// is limited to project-alpha.
func expectPersonPlace(t *testing.T, label string, r ClaimsReading, person bool) {
	t.Helper()
	if len(r.Groups) == 0 {
		t.Fatalf("%s: no group read", label)
	}
	for i, g := range r.Groups {
		p := g.App.Place
		if g.Input.PersonFact != person {
			t.Fatalf("%s: group %d PersonFact=%v, want %v", label, i, g.Input.PersonFact, person)
		}
		if person {
			if p.Value != TriUnlimited || len(p.LimitedTo) != 0 {
				t.Fatalf("%s: group %d place %q limited=%+v, want unlimited with no node", label, i, p.Value, p.LimitedTo)
			}
			if !containsPlace(p.UsedAt, personAlpha) || !hasReason(p.Basis, "person_fact_scope_as_citation") {
				t.Fatalf("%s: group %d used=%+v basis=%v, want project-alpha as a citation", label, i, p.UsedAt, p.Basis)
			}
			continue
		}
		if p.Value != TriLimited || len(p.LimitedTo) != 1 || placeKey(p.LimitedTo[0]) != placeKey(personAlpha) {
			t.Fatalf("%s: group %d place %q limited=%+v, want limited to project-alpha", label, i, p.Value, p.LimitedTo)
		}
		if hasReason(p.Basis, "person_fact_scope_as_citation") {
			t.Fatalf("%s: group %d basis=%v, want the project scope binding", label, i, p.Basis)
		}
	}
}

func shownIn(r ClaimsReading, project string) bool {
	return MatchClaims(r, sessProject(project, now15)).Shown
}

// An entry that is a fact about the user reads as one even when the caller's
// context says it is not: the project scope is a citation only and the place
// is unlimited, through the legacy freeze and through a stored group alike.
func TestReadEntryClaimsPersonFactFromEntry(t *testing.T) {
	e := alphaEntry("synth-pf", "chats/synth-pf1", true)
	if !entryPersonFact(e) {
		t.Fatal("the synthetic entry must be a fact about the user")
	}
	ctx := ClaimsContext{ID: e.ID, PersonFact: false}

	legacy := ReadEntryClaims(e, nil, "", ctx)
	if legacy.Fallback != entry.ClaimsUnreadableAbsent {
		t.Fatalf("legacy fallback %q", legacy.Fallback)
	}
	expectPersonPlace(t, "legacy freeze", legacy, true)
	if !shownIn(legacy, "project-alpha") || !shownIn(legacy, "project-gamma") {
		t.Fatal("legacy freeze: a fact about the user must be shown in every project")
	}

	stored := ReadEntryClaims(e, alphaStore(t, e), "", ctx)
	if stored.Fallback != "" {
		t.Fatalf("stored fallback %q", stored.Fallback)
	}
	expectPersonPlace(t, "stored group", stored, true)

	// The other way round: an ordinary entry stays bound to its project even
	// when the caller's context says it is a fact about the user.
	plain := alphaEntry("synth-pn", "chats/synth-pn1", false)
	r := ReadEntryClaims(plain, nil, "", ClaimsContext{ID: plain.ID, PersonFact: true})
	expectPersonPlace(t, "plain entry, context true", r, false)
	if !shownIn(r, "project-alpha") || shownIn(r, "project-gamma") {
		t.Fatal("plain entry: shown in project-alpha only")
	}
}

// A member read from its own entry takes whether it is a fact about the user
// from that entry: a self-fact member of a parent that is not one is
// unlimited.
func TestClaimsMemberPersonFactParentFalseMemberTrue(t *testing.T) {
	m := alphaEntry("synth-pm1", "chats/synth-pm1", true)
	parent := ClaimsContext{ID: "synth-pp1", PersonFact: false}

	r := ReadClaimsMembers([]ClaimsMember{{Entry: m}}, parent)
	expectPersonPlace(t, "member legacy freeze", r, true)
	if !shownIn(r, "project-alpha") || !shownIn(r, "project-gamma") {
		t.Fatal("self-fact member: shown in every project")
	}

	stored := ReadClaimsMembers([]ClaimsMember{{Entry: m, Claims: alphaStore(t, m)}}, parent)
	expectPersonPlace(t, "member stored group", stored, true)
}

// An ordinary member of a parent that is a fact about the user stays bound to
// its project; only a member read without its entry takes the parent's value.
func TestClaimsMemberPersonFactParentTrueMemberFalse(t *testing.T) {
	m := alphaEntry("synth-pm2", "chats/synth-pm2", false)
	parent := ClaimsContext{ID: "synth-pp2", PersonFact: true}

	r := ReadClaimsMembers([]ClaimsMember{{Entry: m}}, parent)
	expectPersonPlace(t, "member legacy freeze", r, false)
	if !shownIn(r, "project-alpha") || shownIn(r, "project-gamma") {
		t.Fatal("ordinary member: shown in project-alpha only")
	}

	stored := ReadClaimsMembers([]ClaimsMember{{Entry: m, Claims: alphaStore(t, m)}}, parent)
	expectPersonPlace(t, "member stored group", stored, false)

	// Without its entry there is nothing to derive from: the parent's value.
	bare := ReadClaimsMembers([]ClaimsMember{{Claims: alphaStore(t, m)}}, parent)
	expectPersonPlace(t, "member without entry", bare, true)
}

// A core-profile entry is a fact about the user even when it is not a self
// fact (no persona facet, no line of the user's own).
func TestReadEntryClaimsPersonFactCoreProfile(t *testing.T) {
	e := alphaEntry("synth-cp", "chats/synth-cp1", false)
	e.MemoryClass = entry.ClassCoreProfile
	if entry.SelfFact(e) || !entryPersonFact(e) {
		t.Fatal("the synthetic entry must be a core-profile entry that is not a self fact")
	}
	ctx := ClaimsContext{ID: e.ID, PersonFact: false}

	legacy := ReadEntryClaims(e, nil, "", ctx)
	expectPersonPlace(t, "core profile, legacy freeze", legacy, true)
	if !shownIn(legacy, "project-alpha") || !shownIn(legacy, "project-gamma") {
		t.Fatal("core profile: shown in every project")
	}
	expectPersonPlace(t, "core profile, stored group", ReadEntryClaims(e, alphaStore(t, e), "", ctx), true)

	m := ReadClaimsMembers([]ClaimsMember{{Entry: e}}, ClaimsContext{ID: "synth-cpp", PersonFact: false})
	expectPersonPlace(t, "core-profile member", m, true)
}

// A "this one occasion" group binds to the unit it was seen in, unless the
// entry is a fact about the user: then no node binds and the place is
// unlimited.
func TestReadEntryClaimsPersonFactOneOff(t *testing.T) {
	oneOff := func(t *testing.T, e *entry.Entry) *entry.Claims {
		t.Helper()
		c := buildClaims(t, obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachOneOff}, unit: e.Evidence[0].Ref, day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
		c.Seen = entry.ClaimsSeenDigest(e.Evidence)
		return c
	}

	plain := alphaEntry("synth-oo", "chats/synth-oo1", false)
	r := ReadEntryClaims(plain, oneOff(t, plain), "", ClaimsContext{ID: plain.ID, PersonFact: true})
	if r.Fallback != "" || len(r.Groups) != 1 {
		t.Fatalf("plain one-off: fallback %q groups %d", r.Fallback, len(r.Groups))
	}
	task := Place{System: SystemPersona, Project: "project-alpha", Task: "chats/synth-oo1"}
	p := r.Groups[0].App.Place
	if r.Groups[0].Input.PersonFact || p.Value != TriLimited || len(p.LimitedTo) != 1 || placeKey(p.LimitedTo[0]) != placeKey(task) {
		t.Fatalf("plain one-off: person=%v place %q limited=%+v, want limited to the unit in project-alpha", r.Groups[0].Input.PersonFact, p.Value, p.LimitedTo)
	}

	self := alphaEntry("synth-op", "chats/synth-op1", true)
	r = ReadEntryClaims(self, oneOff(t, self), "", ClaimsContext{ID: self.ID, PersonFact: false})
	if r.Fallback != "" || len(r.Groups) != 1 {
		t.Fatalf("self one-off: fallback %q groups %d", r.Fallback, len(r.Groups))
	}
	p = r.Groups[0].App.Place
	if !r.Groups[0].Input.PersonFact || p.Value != TriUnlimited || len(p.LimitedTo) != 0 {
		t.Fatalf("self one-off: person=%v place %q limited=%+v, want unlimited with no node", r.Groups[0].Input.PersonFact, p.Value, p.LimitedTo)
	}
	if !hasReason(p.Basis, "reach_one_off_task") || !hasReason(p.Basis, "person_fact_place_unlimited") {
		t.Fatalf("self one-off: basis %v", p.Basis)
	}
}

// A member without its entry two levels down reads with the top-level
// context's PersonFact, not with that of the member it sits under.
func TestClaimsNestedMemberWithoutEntryUsesTopContext(t *testing.T) {
	inner := alphaEntry("synth-ni", "chats/synth-ni1", false)

	// Top false, the outer member a self fact: the inner store reads false.
	outerSelf := alphaEntry("synth-no1", "chats/synth-no1", true)
	r := ReadClaimsMembers([]ClaimsMember{{Entry: outerSelf, Members: []ClaimsMember{{Claims: alphaStore(t, inner)}}}}, ClaimsContext{ID: "synth-nt1", PersonFact: false})
	if len(r.Groups) != 2 {
		t.Fatalf("top false: groups %d, want 2", len(r.Groups))
	}
	expectPersonPlace(t, "top false, outer self-fact member", ClaimsReading{Groups: r.Groups[:1]}, true)
	expectPersonPlace(t, "top false, inner member without entry", ClaimsReading{Groups: r.Groups[1:]}, false)

	// Top true, the outer member ordinary: the inner store reads true.
	outerPlain := alphaEntry("synth-no2", "chats/synth-no2", false)
	r = ReadClaimsMembers([]ClaimsMember{{Entry: outerPlain, Members: []ClaimsMember{{Claims: alphaStore(t, inner)}}}}, ClaimsContext{ID: "synth-nt2", PersonFact: true})
	if len(r.Groups) != 2 {
		t.Fatalf("top true: groups %d, want 2", len(r.Groups))
	}
	expectPersonPlace(t, "top true, outer ordinary member", ClaimsReading{Groups: r.Groups[:1]}, false)
	expectPersonPlace(t, "top true, inner member without entry", ClaimsReading{Groups: r.Groups[1:]}, true)
}
