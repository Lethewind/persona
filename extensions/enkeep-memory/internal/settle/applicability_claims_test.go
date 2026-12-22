package settle

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Read-path cases for the claims store. Every
// expectation is written by hand from the design; the data is synthetic.

type obsSpec struct {
	key  entry.ClaimKey
	sit  string
	exc  string
	unit string
	day  string
	chg  bool
	rows []entry.ClaimCoord
}

func buildClaims(t *testing.T, specs ...obsSpec) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	for _, s := range specs {
		o, err := entry.NewClaimObs(s.key, s.sit, s.exc, s.unit, s.day, s.chg, s.rows)
		if err != nil {
			t.Fatalf("NewClaimObs: %v", err)
		}
		if _, err := c.Observe(o); err != nil {
			t.Fatalf("Observe: %v", err)
		}
	}
	return c
}

func mainRow() entry.ClaimCoord {
	return entry.ClaimCoord{S: "S1", Cls: string(entry.SessionDirectHuman), Ro: "user"}
}

func wsRow(ws string) entry.ClaimCoord {
	return entry.ClaimCoord{S: "S1", Ws: ws, Cls: string(entry.SessionDirectHuman), Ro: "user"}
}

func agentRow(ws string) entry.ClaimCoord {
	return entry.ClaimCoord{S: "S3", Ws: ws, Cls: string(entry.SessionCodingAgent), Ro: "user"}
}

func scGlobal() []entry.ClaimScope { return []entry.ClaimScope{{K: entry.ScopeGlobal}} }

func scProject(n string) []entry.ClaimScope {
	return []entry.ClaimScope{{K: entry.ScopeProject, N: n}}
}

func sessMain(now string) SessionFacts {
	return SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Actor: ActorMain, Now: now}
}

func sessProject(p, now string) SessionFacts {
	return SessionFacts{Place: Place{System: SystemPersona, Project: p}, Actor: ActorWorker, Now: now}
}

func readOne(t *testing.T, c *entry.Claims, ctx ClaimsContext) ClaimsReading {
	t.Helper()
	return ReadClaims(c, ctx)
}

type want struct {
	shown bool
	cite  bool
}

func expectMatch(t *testing.T, label string, r ClaimsReading, f SessionFacts, w want) MatchResult {
	t.Helper()
	got := MatchClaims(r, f)
	if got.Shown != w.shown || (got.Shown && got.Cite != w.cite) {
		t.Fatalf("%s: shown=%v cite=%v (reason %q %q), want shown=%v cite=%v",
			label, got.Shown, got.Cite, got.Reason, got.Detail, w.shown, w.cite)
	}
	return got
}

const now15 = "2026-12-15"

// --- LegacyDefaultGlobal per group ---

func TestClaimsChannelAboutMeDefaultGlobalIsUnlimited(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimDefaulted, B: entry.ClaimBornAboutMe},
		unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	r := readOne(t, c, ClaimsContext{ID: "synth-e1"})
	if v := r.Groups[0].App.Place.Value; v != TriUnlimited {
		t.Fatalf("about-me default global: place %s, want unlimited", v)
	}
	expectMatch(t, "beta", r, sessProject("project-beta", now15), want{shown: true, cite: false})
}

func TestClaimsDirectStatedGlobalOnlyWhenStated(t *testing.T) {
	cases := []struct {
		ss   string
		d    bool
		want TriState
	}{
		{entry.ClaimStated, true, TriUnlimited},
		{entry.ClaimStated, false, TriUnstated},
		{entry.ClaimPre21, true, TriUnstated},
		{entry.ClaimDefaulted, true, TriUnstated},
		{entry.ClaimLegacy, true, TriUnstated},
	}
	for _, tc := range cases {
		c := buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: tc.ss, D: tc.d},
			unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		})
		r := readOne(t, c, ClaimsContext{ID: "synth-e2"})
		if v := r.Groups[0].App.Place.Value; v != tc.want {
			t.Fatalf("ss=%s d=%v: place %s want %s", tc.ss, tc.d, v, tc.want)
		}
	}
}

func TestClaimsLegacyGroups(t *testing.T) {
	// A legacy about-me group whose rows all come from the channel (written
	// at freeze) is unlimited.
	about := &entry.Entry{
		ID: "synth-l1", Count: 1, Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Role: "user"}},
	}
	c, err := entry.LegacyClaims(about, entry.ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	r := readOne(t, c, ClaimsContext{ID: about.ID})
	if v := r.Groups[0].App.Place.Value; v != TriUnlimited {
		t.Fatalf("legacy about-me: %s", v)
	}
	// Counter-example: an about-me host merged with a behaviour row whose
	// entry scope became global. The global may have come from either side,
	// so the group reads as unknown: carried, with the tail outside W.
	merged := &entry.Entry{
		ID: "synth-l3", Count: 2, Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Role: "user"},
			{Source: "S1", Ref: "chats/synth-w", Day: "2026-11-02", Workspace: "project-w", SessionClass: entry.SessionDirectHuman, Role: "user"},
		},
	}
	cm, err := entry.LegacyClaims(merged, entry.ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	rm := readOne(t, cm, ClaimsContext{ID: merged.ID})
	if v := rm.Groups[0].App.Place.Value; v != TriUnstated || rm.Groups[0].Group.K.B != "" {
		t.Fatalf("merged about-me host: %s born %q, want unstated without born", v, rm.Groups[0].Group.K.B)
	}
	expectMatch(t, "merged beta", rm, sessProject("project-beta", now15), want{shown: true, cite: true})
	expectMatch(t, "merged w", rm, sessProject("project-w", now15), want{shown: true, cite: false})
	// A legacy behaviour global (no channel) is unknown: carried with the tail
	// outside the place it was said, without it inside.
	beh := &entry.Entry{
		ID: "synth-l2", Count: 1, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: "S1", Ref: "chats/synth-w", Day: "2026-11-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	c2, _ := entry.LegacyClaims(beh, "")
	r2 := readOne(t, c2, ClaimsContext{ID: beh.ID})
	if v := r2.Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("legacy behaviour global: %s", v)
	}
	expectMatch(t, "beta", r2, sessProject("project-beta", now15), want{shown: true, cite: true})
	expectMatch(t, "alpha", r2, sessProject("project-alpha", now15), want{shown: true, cite: false})
}

func TestClaimsSeedChannelNeedsCurrentSystem(t *testing.T) {
	seedRow := entry.ClaimCoord{S: "seed"}
	key := entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed}
	own := buildClaims(t, obsSpec{key: key, unit: "seed/persona/synth-s1", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow}})
	if v := readOne(t, own, ClaimsContext{}).Groups[0].App.Place.Value; v != TriUnlimited {
		t.Fatalf("current-system confirmed seed global: %s", v)
	}
	ext := buildClaims(t, obsSpec{key: key, unit: "seed/legacy-platform/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow}})
	if v := readOne(t, ext, ClaimsContext{}).Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("external confirmed seed global must be unknown: %s", v)
	}
	other := entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedOther}
	hyp := buildClaims(t, obsSpec{key: other, unit: "seed/persona/synth-s3", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow}})
	if v := readOne(t, hyp, ClaimsContext{}).Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("unconfirmed seed global must be unknown: %s", v)
	}
}

func TestClaimsDegradedGroupKeepsConcreteScope(t *testing.T) {
	// Forgetting a unit of a legacy group only drops the global's basis; a
	// concrete project limit stays bound.
	mk := func(scopes []entry.Scope, origin entry.Origin, born string) *entry.Claims {
		e := &entry.Entry{
			ID: "synth-dg", Count: 2, Origin: origin, Scopes: scopes,
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chats/synth-d1", Day: "2026-11-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"},
				{Source: "S1", Ref: "chats/synth-d2", Day: "2026-11-02", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"},
			},
		}
		c, err := entry.LegacyClaims(e, born)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ForgetUnit("chats/synth-d1"); err != nil {
			t.Fatal(err)
		}
		if !c.G[0].Dg {
			t.Fatalf("legacy group must be degraded after forgetting")
		}
		return c
	}
	limited := readOne(t, mk([]entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}}, entry.Behavior, ""), ClaimsContext{})
	if v := limited.Groups[0].App.Place.Value; v != TriLimited {
		t.Fatalf("degraded project group: %s, want limited", v)
	}
	expectMatch(t, "beta", limited, sessProject("project-beta", now15), want{shown: false})
	global := readOne(t, mk([]entry.Scope{{Kind: entry.ScopeGlobal}}, entry.SelfReport, entry.ClaimBornAboutMe), ClaimsContext{})
	if v := global.Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("degraded about-me global: %s, want unknown", v)
	}
}

func TestClaimsEvidenceRebuiltWithoutQuoteOrSpeaker(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated},
		unit: "chats/synth-c1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha"), mainRow()},
	})
	in := ClaimGroupInput(c.G[0], ClaimsContext{ID: "synth-e3"})
	want := []entry.Evidence{
		{Source: "S1", Day: "2026-12-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"},
		{Source: "S1", Ref: "chats/synth-c1", Day: "2026-12-01", SessionClass: entry.SessionDirectHuman, Role: "user"},
	}
	if !reflect.DeepEqual(in.Evidence, want) {
		t.Fatalf("rebuilt evidence\n got %+v\nwant %+v", in.Evidence, want)
	}
	// The three readings never use the quote, the speaker or the line number:
	// the same rows with those filled give the same result.
	full := in
	full.Evidence = append([]entry.Evidence{}, in.Evidence...)
	for i := range full.Evidence {
		full.Evidence[i].Quote = "synthetic quote"
		full.Evidence[i].Speaker = "synth-speaker"
		full.Evidence[i].N = 7
		full.Evidence[i].Seq = 3
	}
	a, b := ComputeApplicability(in), ComputeApplicability(full)
	b.Citations, a.Citations = nil, nil // citations carry the line number for display only
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("quote/speaker/line changed the readings:\n%+v\n%+v", a, b)
	}
}

// --- exclusions in two grades, OR across groups, members ---

func notHere(id, project string) ApplicabilityCorrection {
	return ApplicabilityCorrection{ID: id, Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Project: project}}
}

func TestClaimsUserExclusionBeatsDirectStatement(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-b2", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-beta")}},
	)
	r := readOne(t, c, ClaimsContext{ID: "synth-e4", Corrections: []ClaimsCorrection{{Event: notHere("x1", "project-beta")}}})
	got := expectMatch(t, "beta", r, sessProject("project-beta", now15), want{shown: false})
	if got.Reason != HidePlaceCorrected {
		t.Fatalf("reason %q", got.Reason)
	}
	expectMatch(t, "alpha", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
}

func TestClaimsReadingExclusionYieldsToDirectStatement(t *testing.T) {
	indirect := obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-a1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}}
	direct := obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-b1", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-beta")}}
	corr := []ClaimsCorrection{{Event: notHere("r1", "project-beta"), Reading: true}}

	// Reading-grade "not at beta" plus a later direct statement at beta: carried at beta.
	r := readOne(t, buildClaims(t, indirect, direct), ClaimsContext{ID: "synth-e5", Corrections: corr})
	expectMatch(t, "beta with direct group", r, sessProject("project-beta", now15), want{shown: true, cite: false})
	// Without the direct group the reading-grade exclusion holds.
	r2 := readOne(t, buildClaims(t, indirect), ClaimsContext{ID: "synth-e5", Corrections: corr})
	expectMatch(t, "beta without direct group", r2, sessProject("project-beta", now15), want{shown: false})
	// The same exclusion as user grade holds even after the direct statement.
	userCorr := []ClaimsCorrection{{Event: notHere("u1", "project-beta")}}
	r3 := readOne(t, buildClaims(t, indirect, direct), ClaimsContext{ID: "synth-e5", Corrections: userCorr})
	expectMatch(t, "beta user grade", r3, sessProject("project-beta", now15), want{shown: false})
	// ...unless the user revokes it.
	revoked := append(userCorr, ClaimsCorrection{Event: ApplicabilityCorrection{ID: "u2", Type: ApplicabilityRevoke, Revokes: "u1"}})
	r4 := readOne(t, buildClaims(t, indirect, direct), ClaimsContext{ID: "synth-e5", Corrections: revoked})
	expectMatch(t, "beta revoked", r4, sessProject("project-beta", now15), want{shown: true, cite: false})
}

func TestClaimsOrAcrossGroups(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated}, unit: "chats/synth-a1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated}, unit: "chats/synth-b1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-beta")}},
	)
	r := readOne(t, c, ClaimsContext{ID: "synth-e6"})
	expectMatch(t, "alpha", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
	expectMatch(t, "beta", r, sessProject("project-beta", now15), want{shown: true, cite: false})
	expectMatch(t, "gamma", r, sessProject("project-gamma", now15), want{shown: false})
	expectMatch(t, "main", r, sessMain(now15), want{shown: true, cite: false})
}

func TestClaimsMembers(t *testing.T) {
	m1 := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated}, unit: "chats/synth-m1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	m2 := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-m2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-beta")}})
	dead := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-m3", day: "2026-12-03", rows: []entry.ClaimCoord{mainRow()}})
	members := []ClaimsMember{
		{Claims: m1},
		{Claims: m2},
		{Claims: dead, Dead: true},
	}
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-class"})
	expectMatch(t, "alpha", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
	expectMatch(t, "beta", r, sessProject("project-beta", now15), want{shown: true, cite: false})
	// The dead member's global does not count.
	expectMatch(t, "gamma", r, sessProject("project-gamma", now15), want{shown: false})

	// A member excluded by the user at beta does not count at beta.
	members[1].Corrections = []ClaimsCorrection{{Event: notHere("m2x", "project-beta")}}
	r2 := ReadClaimsMembers(members, ClaimsContext{ID: "synth-class"})
	expectMatch(t, "beta member excluded", r2, sessProject("project-beta", now15), want{shown: false})
	expectMatch(t, "alpha unaffected", r2, sessProject("project-alpha", now15), want{shown: true, cite: false})
	// A member's own "applies here too" does not travel up.
	members[1].Corrections = []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "m2w", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-gamma"}}}}
	r3 := ReadClaimsMembers(members, ClaimsContext{ID: "synth-class"})
	expectMatch(t, "gamma member widen ignored", r3, sessProject("project-gamma", now15), want{shown: false})
	// The class entry's own correction applies to the whole entry.
	members[1].Corrections = nil
	r4 := ReadClaimsMembers(members, ClaimsContext{ID: "synth-class", Corrections: []ClaimsCorrection{{Event: notHere("cx", "project-alpha")}}})
	expectMatch(t, "alpha entry excluded", r4, sessProject("project-alpha", now15), want{shown: false})

	// Members up to claimsMemberMaxDepth (6) levels are read; deeper nesting is capped.
	three := []ClaimsMember{{Members: []ClaimsMember{{Members: []ClaimsMember{{Claims: dead}}}}}}
	if r3Lvl := ReadClaimsMembers(three, ClaimsContext{ID: "synth-three"}); len(r3Lvl.Groups) != 1 || r3Lvl.NoGroupReason != NoGroupNone {
		t.Fatalf("third-level member not read: groups=%d reason=%q", len(r3Lvl.Groups), r3Lvl.NoGroupReason)
	}
	six := []ClaimsMember{{Members: []ClaimsMember{{Members: []ClaimsMember{{Members: []ClaimsMember{{Members: []ClaimsMember{{Members: []ClaimsMember{{Claims: dead}}}}}}}}}}}}
	if r6Lvl := ReadClaimsMembers(six, ClaimsContext{ID: "synth-six"}); len(r6Lvl.Groups) != 1 || r6Lvl.NoGroupReason != NoGroupNone {
		t.Fatalf("sixth-level member not read: groups=%d reason=%q", len(r6Lvl.Groups), r6Lvl.NoGroupReason)
	}
	seven := []ClaimsMember{{Members: six}}
	r7Lvl := ReadClaimsMembers(seven, ClaimsContext{ID: "synth-seven"})
	if r7Lvl.NoGroupReason != NoGroupUnstated || len(r7Lvl.Groups) != 1 || r7Lvl.Groups[0].App.Place.Value != TriUnstated {
		t.Fatalf("seventh-level member must not expose stored unlimited group: reason=%q groups=%+v", r7Lvl.NoGroupReason, r7Lvl.Groups)
	}
	two := []ClaimsMember{{Members: []ClaimsMember{{Claims: dead}}}}
	if r6 := ReadClaimsMembers(two, ClaimsContext{ID: "synth-two"}); len(r6.Groups) != 1 {
		t.Fatalf("second-level member not read: %d groups", len(r6.Groups))
	}
}

// --- supersession (constant switch, default off) ---

func supersessionClaims(t *testing.T, chg bool, reaffirm string, limitedUntil string, sameCond bool) *entry.Claims {
	t.Helper()
	everywhere := obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, sit: "when replying", unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}}
	lkey := entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}
	if limitedUntil != "" {
		lkey.T = &entry.ClaimTime{U: limitedUntil}
	}
	lsit := "when replying"
	if !sameCond {
		lsit = "when reviewing"
	}
	limited := obsSpec{key: lkey, sit: lsit, unit: "chats/synth-a1", day: "2026-12-05", chg: chg, rows: []entry.ClaimCoord{wsRow("project-alpha")}}
	specs := []obsSpec{everywhere, limited}
	if reaffirm != "" {
		again := everywhere
		again.day = reaffirm
		specs = append(specs, again)
	}
	return buildClaims(t, specs...)
}

func TestClaimsSupersessionDefaultOff(t *testing.T) {
	if ClaimsSupersession {
		t.Fatalf("supersession must default to off")
	}
	r := ReadClaims(supersessionClaims(t, true, "", "", true), ClaimsContext{ID: "synth-s"})
	expectMatch(t, "beta, switch off", r, sessProject("project-beta", now15), want{shown: true, cite: false})
}

func TestClaimsSupersessionOn(t *testing.T) {
	on := func(c *entry.Claims) ClaimsReading { return readClaims(c, ClaimsContext{ID: "synth-s"}, true) }

	r := on(supersessionClaims(t, true, "", "", true))
	expectMatch(t, "beta superseded", r, sessProject("project-beta", now15), want{shown: false})
	expectMatch(t, "alpha on the limited line", r, sessProject("project-alpha", now15), want{shown: true, cite: false})

	// Counter-example A: said again at alpha without the change mark.
	expectMatch(t, "no change mark", on(supersessionClaims(t, false, "", "", true)), sessProject("project-beta", now15), want{shown: true, cite: false})
	// Counter-example B: the everywhere group was reaffirmed on 12-20, after the 12-05 change.
	expectMatch(t, "reaffirmed later", on(supersessionClaims(t, true, "2026-12-20", "", true)), sessProject("project-beta", "2026-12-21"), want{shown: true, cite: false})
	// Different conditions never supersede.
	expectMatch(t, "different condition", on(supersessionClaims(t, true, "", "", false)), sessProject("project-beta", now15), want{shown: true, cite: false})
	// Once the limited group expires the everywhere group is back.
	exp := on(supersessionClaims(t, true, "", "2026-12-10", true))
	expectMatch(t, "limited expired", exp, sessProject("project-beta", now15), want{shown: true, cite: false})
	expectMatch(t, "limited still running", exp, sessProject("project-beta", "2026-12-08"), want{shown: false})
}

// --- time per place ---

func TestClaimsTimeTable(t *testing.T) {
	plain := func(ws, unit, day string, d bool) obsSpec {
		return obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: d}, unit: unit, day: day, rows: []entry.ClaimCoord{wsRow(ws)}}
	}
	until := func(ws, unit, day, end string, d bool) obsSpec {
		s := plain(ws, unit, day, d)
		s.key.T = &entry.ClaimTime{U: end}
		return s
	}
	from := func(ws, unit, day, start string, d bool) obsSpec {
		s := plain(ws, unit, day, d)
		s.key.T = &entry.ClaimTime{F: start}
		return s
	}

	// project-w1 said without an end, project-w2 later "until 12-20".
	r := ReadClaims(buildClaims(t,
		plain("project-w1", "chats/synth-w1", "2026-12-01", true),
		until("project-w2", "chats/synth-w2", "2026-12-05", "2026-12-20", true),
	), ClaimsContext{ID: "synth-t1"})
	expectMatch(t, "no end said at project-w1: carried after the other end", r, sessProject("project-w1", "2026-12-25"), want{shown: true, cite: false})
	expectMatch(t, "project-w2 before its end", r, sessProject("project-w2", "2026-12-15"), want{shown: true, cite: false})
	expectMatch(t, "project-w2 after its end", r, sessProject("project-w2", "2026-12-25"), want{shown: false})
	expectMatch(t, "elsewhere before the latest end", r, sessProject("project-w3", "2026-12-15"), want{shown: true, cite: true})
	expectMatch(t, "elsewhere after the latest end (accepted trade-off)", r, sessProject("project-w3", "2026-12-25"), want{shown: false})

	// user "until 12-20" on 12-10; an assistant summary repeats it on 12-25.
	r2 := ReadClaims(buildClaims(t,
		until("project-w1", "chats/synth-r2a", "2026-12-10", "2026-12-20", true),
		plain("project-w1", "chats/synth-r2b", "2026-12-25", false),
	), ClaimsContext{ID: "synth-t2"})
	expectMatch(t, "an assistant summary does not restart an ended window", r2, sessProject("project-w1", "2026-12-26"), want{shown: false})

	// user "until 12-20" on 12-10, user again without an end on 12-25.
	r3 := ReadClaims(buildClaims(t,
		until("project-w1", "chats/synth-r3a", "2026-12-10", "2026-12-20", true),
		plain("project-w1", "chats/synth-r3b", "2026-12-25", true),
	), ClaimsContext{ID: "synth-t3"})
	expectMatch(t, "gap between the end and the restatement", r3, sessProject("project-w1", "2026-12-22"), want{shown: false})
	expectMatch(t, "a direct restatement restarts the window", r3, sessProject("project-w1", "2026-12-26"), want{shown: true, cite: false})

	// user "from 12-20" (said 12-10), user plainly again on 12-15.
	r4 := ReadClaims(buildClaims(t,
		from("project-w1", "chats/synth-r4a", "2026-12-10", "2026-12-20", true),
		plain("project-w1", "chats/synth-r4b", "2026-12-15", true),
	), ClaimsContext{ID: "synth-t4"})
	expectMatch(t, "before a start, not yet restated", r4, sessProject("project-w1", "2026-12-14"), want{shown: false})
	expectMatch(t, "a plain restatement replaces a future start", r4, sessProject("project-w1", "2026-12-16"), want{shown: true, cite: false})

	// user "from now on" on 12-01; an assistant summary says "until 12-20" on 12-10.
	long := obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Lt: true}}, unit: "chats/synth-r5a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-w1")}}
	r5 := ReadClaims(buildClaims(t, long, until("project-w1", "chats/synth-r5b", "2026-12-10", "2026-12-20", false)), ClaimsContext{ID: "synth-t5"})
	expectMatch(t, "a summary end does not cut a direct lasting statement", r5, sessProject("project-w1", "2026-12-25"), want{shown: true, cite: false})

	// user "until 12-20" on 12-10, the user plainly again on 12-15,
	// inside the window. A plain restatement restarts: carried after 12-20.
	r6 := ReadClaims(buildClaims(t,
		until("project-w1", "chats/synth-r6a", "2026-12-10", "2026-12-20", true),
		plain("project-w1", "chats/synth-r6b", "2026-12-15", true),
	), ClaimsContext{ID: "synth-t6"})
	expectMatch(t, "restated inside the window", r6, sessProject("project-w1", "2026-12-18"), want{shown: true, cite: false})
	expectMatch(t, "restated inside the window, after the end", r6, sessProject("project-w1", "2026-12-25"), want{shown: true, cite: false})
}

func TestReadEntryClaimsFallsBackToLegacy(t *testing.T) {
	e := &entry.Entry{
		ID: "synth-fb", Count: 1, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{{Source: "S1", Ref: "chats/synth-f1", Day: "2026-12-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	// No stored groups: read through the legacy freeze.
	r := ReadEntryClaims(e, nil, "", ClaimsContext{ID: e.ID})
	if r.Fallback != entry.ClaimsUnreadableAbsent || len(r.Groups) != 1 || r.Groups[0].Group.K.Ss != entry.ClaimLegacy {
		t.Fatalf("fallback: %q %d", r.Fallback, len(r.Groups))
	}
	// Stored groups whose digest no longer matches the evidence: legacy too.
	stale := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-f1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	stale.Seen = "e1-0000000000000000"
	r2 := ReadEntryClaims(e, stale, "", ClaimsContext{ID: e.ID})
	if r2.Fallback != entry.ClaimsUnreadableSeen || r2.Groups[0].Group.K.Ss != entry.ClaimLegacy {
		t.Fatalf("stale fallback: %q", r2.Fallback)
	}
	// Matching digest: the stored groups are read.
	stale.Seen = entry.ClaimsSeenDigest(e.Evidence)
	r3 := ReadEntryClaims(e, stale, "", ClaimsContext{ID: e.ID})
	if r3.Fallback != "" || r3.Groups[0].Group.K.Ss != entry.ClaimStated {
		t.Fatalf("stored read: %q", r3.Fallback)
	}
}

func TestClaimGroupInputCarriesKeyFields(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key: entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Project-Alpha"}}, Ss: entry.ClaimStated, D: true, R: entry.ReachProject,
			To: []string{"worker"}, T: &entry.ClaimTime{F: "2027-01-01", U: "2027-02-01", Todo: "synth-todo-1", Lt: true, H: "weeks"},
		},
		unit: "agents/synth-a1", day: "2026-12-01", rows: []entry.ClaimCoord{agentRow("project-alpha")},
	})
	in := ClaimGroupInput(c.G[0], ClaimsContext{ID: "synth-in", TodoClosed: map[string]string{"synth-todo-1": "2027-01-20"}})
	if in.ID != "synth-in#"+c.G[0].ID {
		t.Fatalf("id %q", in.ID)
	}
	if len(in.Scopes) != 1 || in.Scopes[0] != (entry.Scope{Kind: entry.ScopeProject, Name: "Project-Alpha"}) {
		t.Fatalf("scopes %+v", in.Scopes)
	}
	if in.Reach != entry.ReachProject || in.Horizon != "weeks" || !in.TimeUnlimitedStated {
		t.Fatalf("reach/horizon/long-term: %+v", in)
	}
	if in.Vt == nil || in.Vt.F != "2027-01-01" || in.Vt.T != "2027-02-01" {
		t.Fatalf("vt %+v", in.Vt)
	}
	if in.TodoEnd == nil || in.TodoEnd.TodoID != "synth-todo-1" || in.TodoEnd.ResolvedAt != "2027-01-20" {
		t.Fatalf("todo %+v", in.TodoEnd)
	}
	if !reflect.DeepEqual(in.AddressedActors, []ActorRole{ActorWorker}) {
		t.Fatalf("actors %+v", in.AddressedActors)
	}
	// Long-term without a direct statement is not a stated unlimited time.
	c.G[0].K.D = false
	if ClaimGroupInput(c.G[0], ClaimsContext{}).TimeUnlimitedStated {
		t.Fatalf("lt without d must not state unlimited time")
	}
}

// --- 5 fold for the Hub ---

func foldNoViolation(t *testing.T, label string, w WireApplicability) {
	t.Helper()
	if len(w.Violations) != 0 {
		t.Fatalf("%s: self-check violations %v (fold %+v)", label, w.Violations, w)
	}
}

func hasReason(rs []string, r string) bool {
	for _, x := range rs {
		if x == r {
			return true
		}
	}
	return false
}

func indirectAt(ws, unit, day string) obsSpec {
	return obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: unit, day: day, rows: []entry.ClaimCoord{wsRow(ws)}}
}

func TestFoldProvenance(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"))
	r := ReadClaims(c, ClaimsContext{ID: "synth-f1"})
	w := FoldForWire(r, nil, now15, false)
	foldNoViolation(t, "provenance", w)
	if w.Where.Mode != WireModeUnstated || !reflect.DeepEqual(w.Where.Places, []WirePlace{{Kind: WirePlaceProject, ID: "project-alpha", Name: "project-alpha"}}) {
		t.Fatalf("where %+v", w.Where)
	}
	// Adding a direct global group makes it any, with no places.
	c2 := buildClaims(t,
		indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"),
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-main", day: "2026-12-02", rows: []entry.ClaimCoord{mainRow()}},
	)
	w2 := FoldForWire(ReadClaims(c2, ClaimsContext{ID: "synth-f1"}), nil, now15, false)
	foldNoViolation(t, "provenance+global", w2)
	if w2.Where.Mode != WireModeAny || len(w2.Where.Places) != 0 {
		t.Fatalf("where %+v", w2.Where)
	}
}

func TestFoldCurrentSystemProjectLimit(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("Project-Alpha"), Ss: entry.ClaimStated}, unit: "chats/synth-a1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-f2"}), nil, now15, false)
	foldNoViolation(t, "project limit", w)
	want := []WirePlace{{Kind: WirePlaceProject, ID: "project-alpha", Name: "Project-Alpha"}}
	if w.Where.Mode != WireModeLimited || !reflect.DeepEqual(w.Where.Places, want) || len(w.Inexact) != 0 {
		t.Fatalf("fold %+v", w)
	}
	task := SessionFacts{Place: Place{System: SystemPersona, Project: "project-alpha", Task: "agents/synth-t1"}, Actor: ActorWorker, Now: now15}
	if !WireMatch(w, task) || WireMatch(w, sessProject("project-beta", now15)) || !WireMatch(w, sessMain(now15)) {
		t.Fatalf("wire match: task %v beta %v main %v", WireMatch(w, task), WireMatch(w, sessProject("project-beta", now15)), WireMatch(w, sessMain(now15)))
	}
}

func TestFoldExternalSystemLimitSendsSystemNodeOnly(t *testing.T) {
	ext := entry.ClaimCoord{S: "legacy-platform", Ws: "some-workspace"}
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("some-workspace"), Ss: entry.ClaimStated}, unit: "threads/synth-x1", day: "2026-12-01", rows: []entry.ClaimCoord{ext}})
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-f3"}), nil, now15, false)
	foldNoViolation(t, "external", w)
	if w.Where.Mode != WireModeLimited || !reflect.DeepEqual(w.Where.Places, []WirePlace{{Kind: WirePlaceSystem, ID: "legacy-platform"}}) {
		t.Fatalf("where %+v", w.Where)
	}
	for _, p := range w.Where.Places {
		if p.Kind == WirePlaceProject {
			t.Fatalf("an external project node would be read as a current-system project: %+v", p)
		}
	}
	if !hasReason(w.Inexact, FoldInexactExternalInner) {
		t.Fatalf("inexact %v", w.Inexact)
	}
	if WireMatch(w, sessMain(now15)) || WireMatch(w, sessProject("some-workspace", now15)) {
		t.Fatalf("current-system sessions must not carry an external limit")
	}
}

func TestFoldSystemUnknownLimitIsUnstated(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-x"), Ss: entry.ClaimStated},
		unit: "chats/synth-u1",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{wsRow("project-x"), {S: "legacy-platform", Ws: "project-x"}},
	})
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-f4"}), nil, now15, false)
	foldNoViolation(t, "system unknown", w)
	if w.Where.Mode != WireModeUnstated || !hasReason(w.Inexact, FoldInexactSystemUnknown) {
		t.Fatalf("fold %+v", w)
	}
}

func TestFoldUsedPlaceProjection(t *testing.T) {
	cases := []struct {
		name string
		row  entry.ClaimCoord
		unit string
		want []WirePlace
	}{
		{"main origin -> system node", mainRow(), "chats/synth-main", []WirePlace{{Kind: WirePlaceSystem, ID: HubSystemPersona}}},
		{"located origin -> finest level only", entry.ClaimCoord{S: "S1", Sp: "space-one", Ws: "project-alpha", Cls: string(entry.SessionDirectHuman), Ro: "user"}, "chats/synth-c16", []WirePlace{{Kind: WirePlaceProject, ID: "project-alpha", Name: "project-alpha"}}},
		{"unlocated origin -> task node", entry.ClaimCoord{S: "S3", Cls: string(entry.SessionCodingAgent), Ro: "user"}, "agents/synth-c28", []WirePlace{{Kind: WirePlaceTask, ID: "agents/synth-c28", Name: "agents/synth-c28"}}},
		{"external unlocated origin -> system node", entry.ClaimCoord{S: "legacy-platform"}, "threads/synth-x9", []WirePlace{{Kind: WirePlaceSystem, ID: "legacy-platform"}}},
	}
	for _, tc := range cases {
		c := buildClaims(t, obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: tc.unit, day: "2026-12-01", rows: []entry.ClaimCoord{tc.row}})
		w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-proj"}), nil, now15, false)
		foldNoViolation(t, tc.name, w)
		if w.Where.Mode != WireModeUnstated || !reflect.DeepEqual(w.Where.Places, tc.want) {
			t.Fatalf("%s: %+v", tc.name, w.Where)
		}
	}

	// Space + project + task widening on an unstated group must project to its
	// finest node (the task), never promoted to the enclosing project.
	widePlace := Place{System: SystemPersona, Space: "space-one", Project: "project-alpha", Task: "agents/synth-t12"}
	gotNode, ok := wireUsedNode(widePlace, nil)
	wantTaskNode := WirePlace{Kind: WirePlaceTask, ID: "agents/synth-t12", Name: "agents/synth-t12"}
	if !ok || !reflect.DeepEqual(gotNode, wantTaskNode) {
		t.Fatalf("wireUsedNode(space+project+task) = (%+v, %v), want (%+v, true)", gotNode, ok, wantTaskNode)
	}
	cWide := buildClaims(t, obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-b1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-beta")}})
	wideCorr := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID:    "w-task-proj-1",
		At:    "2026-12-02T00:00:00Z",
		Type:  ApplicabilityHereToo,
		Place: &widePlace,
	}}}
	wWide := FoldForWire(ReadClaims(cWide, ClaimsContext{ID: "synth-proj-task", Corrections: wideCorr}), wideCorr, now15, false)
	foldNoViolation(t, "space+project+task widening", wWide)
	wantWidePlaces := []WirePlace{
		{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"},
		wantTaskNode,
	}
	if wWide.Where.Mode != WireModeUnstated || !reflect.DeepEqual(wWide.Where.Places, wantWidePlaces) {
		t.Fatalf("space+project+task widening: where=%+v, want %+v", wWide.Where, wantWidePlaces)
	}
}

func TestFoldUnstatedExternalOriginMarksExternalInner(t *testing.T) {
	cases := []struct {
		name string
		row  entry.ClaimCoord
		unit string
	}{
		{
			name: "located external origin",
			row:  entry.ClaimCoord{S: "legacy-platform", Ws: "project-greenhouse"},
			unit: "threads/synth-ext-1",
		},
		{
			name: "bare non-main external origin",
			row:  entry.ClaimCoord{S: "legacy-platform"},
			unit: "threads/synth-ext-2",
		},
	}
	wantPlaces := []WirePlace{{Kind: WirePlaceSystem, ID: "legacy-platform"}}
	wantInexact := []string{FoldInexactExternalInner}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Ss: entry.ClaimStated},
				unit: tc.unit,
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{tc.row},
			})
			w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ext-inner"}), nil, now15, false)
			foldNoViolation(t, tc.name, w)
			if w.Where.Mode != WireModeUnstated || !reflect.DeepEqual(w.Where.Places, wantPlaces) {
				t.Fatalf("%s: where=%+v, want unstated %+v", tc.name, w.Where, wantPlaces)
			}
			if !reflect.DeepEqual(w.Inexact, wantInexact) {
				t.Fatalf("%s: inexact=%v, want %v", tc.name, w.Inexact, wantInexact)
			}
		})
	}
}

func TestFoldUnstatedIncludesLimitNodes(t *testing.T) {
	c := buildClaims(t,
		indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"),
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated}, unit: "chats/synth-b1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-beta")}},
	)
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-f5"}), nil, now15, false)
	foldNoViolation(t, "unstated+limited", w)
	want := []WirePlace{
		{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"},
		{Kind: WirePlaceProject, ID: "project-alpha", Name: "project-alpha"},
	}
	if w.Where.Mode != WireModeUnstated || !reflect.DeepEqual(w.Where.Places, want) {
		t.Fatalf("where %+v", w.Where)
	}
}

func TestFoldTooManyLimitNodes(t *testing.T) {
	var specs []obsSpec
	for i := 0; i < 33; i++ {
		p := "project-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		specs = append(specs, obsSpec{key: entry.ClaimKey{Sc: scProject(p), Ss: entry.ClaimStated}, unit: "chats/synth-" + p, day: "2026-12-01", rows: []entry.ClaimCoord{wsRow(p)}})
	}
	w := FoldForWire(ReadClaims(buildClaims(t, specs...), ClaimsContext{ID: "synth-f6"}), nil, now15, false)
	foldNoViolation(t, "33 limits", w)
	if w.Where.Mode != WireModeUnstated || len(w.Where.Places) != 32 || !hasReason(w.Inexact, FoldInexactTooManyPlaces) {
		t.Fatalf("mode %s places %d inexact %v", w.Where.Mode, len(w.Where.Places), w.Inexact)
	}
}

func TestFoldReadingExclusionThreeCases(t *testing.T) {
	read := []ClaimsCorrection{{Event: notHere("r1", "project-beta"), Reading: true}}
	beta := WirePlace{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}

	// 1. No direct group carries at beta or below: the exclusion is sent.
	c1 := buildClaims(t, indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"))
	w1 := FoldForWire(ReadClaims(c1, ClaimsContext{ID: "synth-x", Corrections: read}), read, now15, false)
	foldNoViolation(t, "reading exclusion sent", w1)
	if !reflect.DeepEqual(w1.Where.Excluded, []WirePlace{beta}) {
		t.Fatalf("reading exclusion sent: excluded %+v", w1.Where.Excluded)
	}
	if WireMatch(w1, sessProject("project-beta", now15)) {
		t.Fatalf("reading exclusion sent: wire must not carry at beta")
	}

	// 2. A direct group carries at beta: not sent.
	c2 := buildClaims(t,
		indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"),
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-b1", day: "2026-12-10", rows: []entry.ClaimCoord{wsRow("project-beta")}},
	)
	w2 := FoldForWire(ReadClaims(c2, ClaimsContext{ID: "synth-x", Corrections: read}), read, now15, false)
	foldNoViolation(t, "direct group at beta", w2)
	if len(w2.Where.Excluded) != 0 || !WireMatch(w2, sessProject("project-beta", now15)) {
		t.Fatalf("direct group at beta: excluded %+v", w2.Where.Excluded)
	}

	// 3. A direct group carries only below the excluded node: not sent, inexact.
	spaceRead := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "r2", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-one"}}, Reading: true}}
	c3 := buildClaims(t,
		indirectAt("project-alpha", "chats/synth-a1", "2026-12-01"),
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject},
			unit: "chats/synth-s1",
			day:  "2026-12-10",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-one", Ws: "project-gamma", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	)
	w3 := FoldForWire(ReadClaims(c3, ClaimsContext{ID: "synth-x", Corrections: spaceRead}), spaceRead, now15, false)
	foldNoViolation(t, "direct group below", w3)
	if len(w3.Where.Excluded) != 0 || !hasReason(w3.Inexact, FoldInexactReadingBelow) {
		t.Fatalf("direct group below: excluded %+v inexact %v", w3.Where.Excluded, w3.Inexact)
	}
}

func TestFoldUserExclusions(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
	)
	user := []ClaimsCorrection{
		{Event: notHere("u1", "project-beta")},
		{Event: ApplicabilityCorrection{ID: "u2", Type: ApplicabilityNotHere, Place: &Place{System: "legacy-platform", Project: "some-workspace"}}},
		{Event: ApplicabilityCorrection{ID: "u3", Type: ApplicabilityNotHere, Place: &Place{System: "other-platform"}}},
	}
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ux", Corrections: user}), user, now15, false)
	foldNoViolation(t, "user exclusions", w)
	want := []WirePlace{{Kind: WirePlaceSystem, ID: "other-platform"}, {Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}}
	if w.Where.Mode != WireModeAny || !reflect.DeepEqual(w.Where.Excluded, want) || !hasReason(w.Inexact, FoldInexactExclusionDrop) {
		t.Fatalf("fold %+v", w)
	}
}

func TestFoldWhoAndWhen(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"worker"}, T: &entry.ClaimTime{U: "2026-12-20"}}, unit: "chats/synth-a1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"main"}, T: &entry.ClaimTime{U: "2026-12-20"}}, unit: "chats/synth-a2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	)
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ww"}), nil, now15, false)
	foldNoViolation(t, "who/when", w)
	if w.Who.Mode != WireModeLimited || !reflect.DeepEqual(w.Who.Executors, []string{"main", "worker"}) {
		t.Fatalf("who %+v", w.Who)
	}
	if w.When.Mode != WireModeLimited || w.When.End == nil || w.When.End.Date != "2026-12-20" || len(w.Deadlines) != 0 {
		t.Fatalf("when %+v deadlines %+v", w.When, w.Deadlines)
	}
}

func TestFoldWhenDiffersByPlace(t *testing.T) {
	// Table row 1: project-w1 without an end, project-w2 later "until 12-20". The places
	// disagree, so the widest window goes out and the ends are listed.
	plain := obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true}, unit: "chats/synth-w1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-w1")}}
	until := obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}}, unit: "chats/synth-w2", day: "2026-12-05", rows: []entry.ClaimCoord{wsRow("project-w2")}}
	w := FoldForWire(ReadClaims(buildClaims(t, plain, until), ClaimsContext{ID: "synth-wd"}), nil, now15, false)
	foldNoViolation(t, "deadlines", w)
	if w.When.Mode != WireModeUnstated || !hasReason(w.Inexact, FoldInexactDeadlines) || len(w.Deadlines) == 0 {
		t.Fatalf("when %+v inexact %v deadlines %+v", w.When, w.Inexact, w.Deadlines)
	}
	for _, d := range w.Deadlines {
		if d.When.End == nil || d.When.End.Date != "2026-12-20" {
			t.Fatalf("deadline %+v", d)
		}
	}
}

func TestFoldSupersessionIsRecordedAsWider(t *testing.T) {
	// The wire has no supersession: the everywhere group goes out as any, and
	// the self-check records that the fold is wider where it is suppressed.
	off := FoldForWire(ReadClaims(supersessionClaims(t, true, "", "", true), ClaimsContext{ID: "synth-s"}), nil, now15, false)
	foldNoViolation(t, "switch off", off)
	if off.Where.Mode != WireModeAny || len(off.Inexact) != 0 {
		t.Fatalf("switch off: %+v", off)
	}
	on := FoldForWire(readClaims(supersessionClaims(t, true, "", "", true), ClaimsContext{ID: "synth-s"}, true), nil, now15, false)
	foldNoViolation(t, "switch on", on)
	if on.Where.Mode != WireModeAny || !hasReason(on.Inexact, FoldInexactWider) {
		t.Fatalf("switch on: %+v", on)
	}
}

func TestClaimsMemberCorrectionsMergedByTime(t *testing.T) {
	m := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mt1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	memberX := ApplicabilityCorrection{ID: "mx", At: "2026-12-01T10:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Project: "project-alpha"}}
	entryW := ApplicabilityCorrection{ID: "ew", At: "2026-12-10T10:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-alpha"}}
	members := []ClaimsMember{{Claims: m, Corrections: []ClaimsCorrection{{Event: memberX}}}}
	// The member was excluded at alpha on 12-01; the class entry said "applies
	// here too" at alpha on 12-10. In log order the later widening wins.
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-mt", Corrections: []ClaimsCorrection{{Event: entryW}}})
	expectMatch(t, "later entry widening", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
	// The other way round: the entry widened first, the member was excluded later.
	memberX.At, entryW.At = "2026-12-10T10:00:00Z", "2026-12-01T10:00:00Z"
	members[0].Corrections = []ClaimsCorrection{{Event: memberX}}
	r2 := ReadClaimsMembers(members, ClaimsContext{ID: "synth-mt", Corrections: []ClaimsCorrection{{Event: entryW}}})
	expectMatch(t, "later member exclusion", r2, sessProject("project-alpha", now15), want{shown: false})
	// No times: the entry's own event goes after the member's.
	memberX.At, entryW.At = "", ""
	members[0].Corrections = []ClaimsCorrection{{Event: memberX}}
	r3 := ReadClaimsMembers(members, ClaimsContext{ID: "synth-mt", Corrections: []ClaimsCorrection{{Event: entryW}}})
	expectMatch(t, "untimed: entry after member", r3, sessProject("project-alpha", now15), want{shown: true, cite: false})
}

func TestClaimsLegacySeedGroupIsUnknown(t *testing.T) {
	e := &entry.Entry{
		ID: "synth-ls", Count: 1, Origin: entry.Seed, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/persona/synth-s1", Day: "2026-11-01"}},
	}
	c, err := entry.LegacyClaims(e, entry.ClaimBornSeedConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	r := readOne(t, c, ClaimsContext{ID: e.ID})
	if r.Groups[0].Group.K.B != entry.ClaimBornSeedConfirmed {
		t.Fatalf("the raw channel is still recorded: %+v", r.Groups[0].Group.K)
	}
	if v := r.Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("legacy confirmed seed global: %s, want unknown", v)
	}
}

func TestReadEntryClaimsLegacyFreezeRefused(t *testing.T) {
	e := &entry.Entry{
		ID: "synth-lr", Count: 1, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		ValidTo:  "when the release ships",
		Evidence: []entry.Evidence{{Source: "S1", Ref: "chats/synth-lr1", Day: "2026-12-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	if _, err := entry.LegacyClaims(e, ""); !errors.Is(err, entry.ErrClaimKeyDomain) {
		t.Fatalf("a legacy date outside the domain must be refused: %v", err)
	}
	r := ReadEntryClaims(e, nil, "", ClaimsContext{ID: e.ID})
	if r.Fallback != ClaimsFallbackEntryFields || len(r.Groups) != 1 {
		t.Fatalf("fallback %q groups %d", r.Fallback, len(r.Groups))
	}
	if v := r.Groups[0].App.Place.Value; v != TriUnstated {
		t.Fatalf("entry-field reading of a behaviour global: %s", v)
	}
	expectMatch(t, "alpha", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
}

func reincludedClaims(t *testing.T, widens int) (ClaimsReading, []ClaimsCorrection) {
	t.Helper()
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-main", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	cs := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "x1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Project: "project-beta"}}}}
	for i := 0; i < widens; i++ {
		task := "agents/synth-t" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		cs = append(cs, ClaimsCorrection{Event: ApplicabilityCorrection{ID: "w-" + task, At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-beta", Task: task}}})
	}
	return ReadClaims(c, ClaimsContext{ID: "synth-re", Corrections: cs}), cs
}

func TestFoldReincludedBelowExclusion(t *testing.T) {
	r, cs := reincludedClaims(t, 1)
	beta := WirePlace{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}
	task := WirePlace{Kind: WirePlaceTask, ID: "agents/synth-taa", Name: "agents/synth-taa"}
	atTask := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-taa"}, Actor: ActorWorker, Now: now15}
	atOther := SessionFacts{Place: Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-tzz"}, Actor: ActorWorker, Now: now15}
	expectMatch(t, "per group at the reopened task", r, atTask, want{shown: true, cite: false})

	// The Hub reads reincluded: the exclusion goes out with the reopened node.
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "reincluded", w)
	if !reflect.DeepEqual(w.Where.Excluded, []WirePlace{beta}) || !reflect.DeepEqual(w.Where.Reincluded, []WirePlace{task}) {
		t.Fatalf("excluded %+v reincluded %+v", w.Where.Excluded, w.Where.Reincluded)
	}
	if !WireMatch(w, atTask) || WireMatch(w, atOther) || WireMatch(w, sessProject("project-beta", now15)) {
		t.Fatalf("wire: task %v other %v beta %v", WireMatch(w, atTask), WireMatch(w, atOther), WireMatch(w, sessProject("project-beta", now15)))
	}

	// The Hub does not read it yet: the exclusion is not sent, inexact.
	w2 := FoldForWire(r, cs, now15, false)
	foldNoViolation(t, "no reincluded", w2)
	if len(w2.Where.Excluded) != 0 || len(w2.Where.Reincluded) != 0 || !hasReason(w2.Inexact, FoldInexactExclusionDrop) {
		t.Fatalf("fallback: %+v", w2)
	}
	if !WireMatch(w2, atTask) {
		t.Fatalf("fallback must carry at the reopened task")
	}
}

func TestFoldReincludedOverLimitIsNotCut(t *testing.T) {
	r, cs := reincludedClaims(t, 33)
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "33 reopened nodes", w)
	if len(w.Where.Excluded) != 0 || len(w.Where.Reincluded) != 0 || !hasReason(w.Inexact, FoldInexactExclusionDrop) {
		t.Fatalf("over the limit: excluded %d reincluded %d inexact %v", len(w.Where.Excluded), len(w.Where.Reincluded), w.Inexact)
	}
}

func TestWireMatchCollapsesInnerWhiteSpace(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("Project  Alpha"), Ss: entry.ClaimStated}, unit: "chats/synth-ws1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project  alpha")}})
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ws"}), nil, now15, false)
	foldNoViolation(t, "double space", w)
	if w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project alpha" {
		t.Fatalf("where %+v", w.Where)
	}
	if !WireMatch(w, sessProject("Project  Alpha", now15)) || !WireMatch(w, sessProject("project alpha", now15)) {
		t.Fatalf("the Hub compares names with inner white space collapsed")
	}
	if WireMatch(w, sessProject("project-alpha", now15)) {
		t.Fatalf("a different name must not match")
	}
}

// --- Correction lift and exclusion edge cases ---

func sessAt(p Place, actor ActorRole, now string) SessionFacts {
	return SessionFacts{Place: p, Actor: actor, Now: now}
}

func projectPlace(p string) *Place { return &Place{System: SystemPersona, Project: p} }

// A member's own "applies here too" lifts its own earlier exclusion, and
// a revocation acts inside its own log only.
func TestClaimsMemberLogStaysItsOwn(t *testing.T) {
	m := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-ml1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	alpha := sessProject("project-alpha", now15)

	// Excluded at alpha, then reopened at alpha by the member itself: carried.
	lifted := []ClaimsMember{{Claims: m, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "m1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}},
		{Event: ApplicabilityCorrection{ID: "m2", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-alpha")}},
	}}}
	expectMatch(t, "member lift", ReadClaimsMembers(lifted, ClaimsContext{ID: "synth-ml"}), alpha, want{shown: true, cite: false})

	// A member revocation does not reach the entry's own exclusion.
	entryX := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "c1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}}}
	memberRevoke := []ClaimsMember{{Claims: m, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "m3", At: "2026-12-03T00:00:00Z", Type: ApplicabilityRevoke, Revokes: "c1"}},
	}}}
	expectMatch(t, "member revoke stays in its log", ReadClaimsMembers(memberRevoke, ClaimsContext{ID: "synth-ml", Corrections: entryX}), alpha, want{shown: false})

	// The entry's revocation does not reach a member event that shares its id.
	beta := sessProject("project-beta", now15)
	memberX := []ClaimsMember{{Claims: m, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "k1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-beta")}},
	}}}
	entryLog := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "k1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-gamma")}},
		{Event: ApplicabilityCorrection{ID: "k2", At: "2026-12-04T00:00:00Z", Type: ApplicabilityRevoke, Revokes: "k1"}},
	}
	r := ReadClaimsMembers(memberX, ClaimsContext{ID: "synth-ml", Corrections: entryLog})
	expectMatch(t, "entry revoke stays in its log", r, beta, want{shown: false})
	expectMatch(t, "entry revoke still revokes its own", r, sessProject("project-gamma", now15), want{shown: true, cite: false})
}

// A member whose store version is unknown is read through the legacy
// freeze of its entry; without its entry it adds nothing.
func TestClaimsMemberUnknownVersionReadsLegacy(t *testing.T) {
	newer := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mv1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	newer.V = entry.ClaimsVersion + 1
	e := &entry.Entry{
		ID: "synth-mv", Count: 1, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{{Source: "S1", Ref: "chats/synth-mv1", Day: "2026-12-01", Workspace: "project-alpha", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	r := ReadClaimsMembers([]ClaimsMember{{Entry: e, Claims: newer}}, ClaimsContext{ID: "synth-mvc"})
	expectMatch(t, "legacy alpha", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
	expectMatch(t, "legacy gamma", r, sessProject("project-gamma", now15), want{shown: false})
	// Without Entry, an unknown-version store adds no stored group (does not
	// expose its TriUnlimited global), falling back to synthesized NoGroupUnstated.
	r2 := ReadClaimsMembers([]ClaimsMember{{Claims: newer}}, ClaimsContext{ID: "synth-mvc"})
	if r2.NoGroupReason != NoGroupUnstated || len(r2.Groups) != 1 || r2.Groups[0].App.Place.Value != TriUnstated {
		t.Fatalf("unknown version without entry: reason=%q groups=%+v, want NoGroupUnstated with 1 TriUnstated group", r2.NoGroupReason, r2.Groups)
	}
}

// A group that does not count here (another role) never ends the window
// of one that does.
func TestClaimsTimeOnlyFromCountingGroups(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"worker"}, T: &entry.ClaimTime{U: "2026-12-10"}}, unit: "chats/synth-tc1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"main"}}, unit: "chats/synth-tc2", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	)
	r := ReadClaims(c, ClaimsContext{ID: "synth-tc"})
	at := Place{System: SystemPersona, Project: "project-alpha"}
	expectMatch(t, "main at alpha", r, sessAt(at, ActorMain, now15), want{shown: true, cite: false})
	expectMatch(t, "worker at alpha", r, sessAt(at, ActorWorker, now15), want{shown: false})
}

// A bare seed origin is not the system root, so a seed group does not
// cover every place for the time reading.
func TestClaimsBareSeedOriginCoversNothing(t *testing.T) {
	seedGroup := obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, B: entry.ClaimBornSeedOther, T: &entry.ClaimTime{U: "2026-12-10"}},
		unit: "seed/legacy-platform/synth-s1", day: "2026-11-20", rows: []entry.ClaimCoord{{S: "seed"}}}
	c := buildClaims(t, seedGroup, indirectAt("project-alpha", "chats/synth-bs1", "2026-12-01"))
	r := ReadClaims(c, ClaimsContext{ID: "synth-bs", Seed: &entry.SeedInfo{Source: SystemPersona, ID: "synth-s1"}})
	var seedRead *ClaimGroupReading
	for i := range r.Groups {
		if r.Groups[i].Group.K.B == entry.ClaimBornSeedOther {
			seedRead = &r.Groups[i]
		}
	}
	bare := false
	if seedRead != nil {
		for _, u := range seedRead.App.Place.UsedAt {
			bare = bare || u == Place{System: SystemPersona}
		}
	}
	if !bare {
		t.Fatalf("precondition: the seed group has a bare current-system origin: %+v", seedRead)
	}
	expectMatch(t, "alpha after the seed window", r, sessProject("project-alpha", now15), want{shown: true, cite: false})
}

// More than 32 exclusions. Reading-grade ones go first (the finest
// first); user-grade ones are never cut, and alone over 32 they are reported.
func TestFoldExclusionsOverLimit(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-ol1", "2026-12-01"))
	var cs []ClaimsCorrection
	for i := 1; i <= 30; i++ {
		cs = append(cs, ClaimsCorrection{Event: notHere(fmtID("u", i), fmtID("project-u", i))})
	}
	for i := 1; i <= 5; i++ {
		cs = append(cs, ClaimsCorrection{Event: notHere(fmtID("r", i), fmtID("project-r", i)), Reading: true})
	}
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ol", Corrections: cs}), cs, now15, true)
	foldNoViolation(t, "35 exclusions", w)
	if w.NoSend || w.NoSendReason != "" || len(w.Where.Excluded) != 32 || !hasReason(w.Inexact, FoldInexactTooManyExcluded) {
		t.Fatalf("nosend=%v reason=%q excluded=%d inexact=%v", w.NoSend, w.NoSendReason, len(w.Where.Excluded), w.Inexact)
	}
	ids := map[string]bool{}
	for _, n := range w.Where.Excluded {
		ids[n.ID] = true
	}
	if !ids["project-r01"] || !ids["project-r02"] || ids["project-r03"] || ids["project-r04"] || ids["project-r05"] || !ids["project-u30"] {
		t.Fatalf("reading-grade exclusions must go first, the last in order first: %+v", w.Where.Excluded)
	}
	wantReading := []WirePlace{
		{Kind: WirePlaceProject, ID: "project-r01", Name: "project-r01"},
		{Kind: WirePlaceProject, ID: "project-r02", Name: "project-r02"},
	}
	if !reflect.DeepEqual(w.ReadingExcluded, wantReading) {
		t.Fatalf("ReadingExcluded = %+v, want %+v", w.ReadingExcluded, wantReading)
	}

	var user32 []ClaimsCorrection
	for i := 1; i <= 32; i++ {
		user32 = append(user32, ClaimsCorrection{Event: notHere(fmtID("u", i), fmtID("project-u", i))})
	}
	w32 := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ol", Corrections: user32}), user32, now15, true)
	foldNoViolation(t, "exact 32 user exclusions", w32)
	if w32.NoSend || w32.NoSendReason != "" || len(w32.Where.Excluded) != 32 || hasReason(w32.Inexact, FoldInexactTooManyExcluded) || len(w32.ReadingExcluded) != 0 {
		t.Fatalf("exact 32 user exclusions must be sent: nosend=%v reason=%q excluded=%d reading=%v inexact=%v",
			w32.NoSend, w32.NoSendReason, len(w32.Where.Excluded), w32.ReadingExcluded, w32.Inexact)
	}

	user33 := append(append([]ClaimsCorrection{}, user32...), ClaimsCorrection{Event: notHere("u33", "project-u33")})
	w2 := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ol", Corrections: user33}), user33, now15, true)
	foldNoViolation(t, "user-grade over 32 must have empty Violations", w2)
	if !w2.NoSend || w2.NoSendReason != FoldNoSendUserExclusionsOver32 ||
		w2.Where.Mode != "" || len(w2.Where.Excluded) != 0 ||
		w2.Who.Mode != "" || w2.When.Mode != "" ||
		len(w2.ReadingExcluded) != 0 || len(w2.ReadingReincluded) != 0 || len(w2.ReincludedParents) != 0 {
		t.Fatalf("user-grade over 32 must set NoSend with reason %q, empty Violations, and cleared blocks/sidecars: nosend=%v reason=%q where=%+v who=%+v when=%+v reading=%v/%v/%v violations=%v",
			FoldNoSendUserExclusionsOver32, w2.NoSend, w2.NoSendReason, w2.Where, w2.Who, w2.When, w2.ReadingExcluded, w2.ReadingReincluded, w2.ReincludedParents, w2.Violations)
	}
	if WireMatch(w2, sessProject("project-alpha", now15)) || WireCite(w2, sessProject("project-beta", now15)) {
		t.Fatal("user_exclusions_over_32 NoSend block must carry nowhere")
	}
	rawNoSend, err := json.Marshal(w2)
	if err != nil {
		t.Fatalf("marshal NoSend block: %v", err)
	}
	var noSendKeys map[string]json.RawMessage
	if err := json.Unmarshal(rawNoSend, &noSendKeys); err != nil {
		t.Fatalf("unmarshal NoSend keys: %v", err)
	}
	if len(noSendKeys) != 3 || noSendKeys["where"] == nil || noSendKeys["who"] == nil || noSendKeys["when"] == nil {
		t.Fatalf("NoSendReason must not serialize on the wire; got keys %v", noSendKeys)
	}
}

func TestHubSystemPersonaPinned(t *testing.T) {
	if HubSystemPersona != "persona" {
		t.Fatalf("HubSystemPersona = %q, want %q", HubSystemPersona, "persona")
	}
	if SystemPersona != "persona" {
		t.Fatalf("SystemPersona = %q, want %q", SystemPersona, "persona")
	}
}

func fmtID(prefix string, i int) string {
	return prefix + string(rune('0'+i/10)) + string(rune('0'+i%10))
}

// A user-grade event has the last word over a reading-grade one, and a
// reading-grade revocation cannot cancel a user-grade event.
func TestClaimsGradeOrderAndRevocation(t *testing.T) {
	c := buildClaims(t, indirectAt("project-beta", "chats/synth-go1", "2026-12-01"))
	alpha := sessProject("project-alpha", now15)

	later := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "u1", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}},
		{Event: ApplicabilityCorrection{ID: "r1", Type: ApplicabilityHereToo, Place: projectPlace("project-alpha")}, Reading: true},
	}
	r := ReadClaims(c, ClaimsContext{ID: "synth-go", Corrections: later})
	expectMatch(t, "user exclusion before a reading widening", r, alpha, want{shown: false})
	w := FoldForWire(r, later, now15, true)
	foldNoViolation(t, "grade order", w)
	if WireMatch(w, alpha) {
		t.Fatalf("wire must not carry at alpha")
	}

	revoke := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "u1", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}},
		{Event: ApplicabilityCorrection{ID: "r2", Type: ApplicabilityRevoke, Revokes: "u1"}, Reading: true},
	}
	r2 := ReadClaims(c, ClaimsContext{ID: "synth-go", Corrections: revoke})
	expectMatch(t, "reading revoke of a user exclusion", r2, alpha, want{shown: false})
	w2 := FoldForWire(r2, revoke, now15, true)
	foldNoViolation(t, "reading revoke", w2)
	if len(w2.Where.Excluded) != 1 {
		t.Fatalf("the user exclusion still goes out: %+v", w2.Where)
	}

	// A user revocation may cancel a reading-grade exclusion.
	userRevoke := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "r3", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}, Reading: true},
		{Event: ApplicabilityCorrection{ID: "u4", Type: ApplicabilityRevoke, Revokes: "r3"}},
	}
	expectMatch(t, "user revoke of a reading exclusion", ReadClaims(c, ClaimsContext{ID: "synth-go", Corrections: userRevoke}), alpha, want{shown: true, cite: true})
}

// A group excluded everywhere is not folded as unstated; with no group
// left the entry is not sent.
func TestFoldSkipsGroupsExcludedEverywhere(t *testing.T) {
	m1 := buildClaims(t, indirectAt("project-alpha", "chats/synth-ea1", "2026-12-01"))
	m2 := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-beta"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-eb1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-beta")}})
	all := ApplicabilityCorrection{ID: "x-all", Type: ApplicabilityNotHere, All: true}
	members := []ClaimsMember{{Claims: m1, Corrections: []ClaimsCorrection{{Event: all}}}, {Claims: m2}}
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-ea"})
	w := FoldForWire(r, nil, now15, true)
	foldNoViolation(t, "member excluded everywhere", w)
	if w.NoSend || w.NoSendReason != "" || w.Where.Mode != WireModeLimited || !reflect.DeepEqual(w.Where.Places, []WirePlace{{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}}) {
		t.Fatalf("fold %+v", w)
	}
	if WireMatch(w, sessProject("project-gamma", now15)) {
		t.Fatalf("the excluded member must not widen the fold")
	}

	entryAll := []ClaimsCorrection{{Event: all}}
	w2 := FoldForWire(ReadClaims(m2, ClaimsContext{ID: "synth-ea", Corrections: entryAll}), entryAll, now15, true)
	foldNoViolation(t, "place excluded everywhere", w2)
	if !w2.NoSend || w2.NoSendReason != FoldNoSendExcludedEverywhere || w2.Where.Mode != "" || WireMatch(w2, sessProject("project-beta", now15)) {
		t.Fatalf("place excluded everywhere: nosend=%v reason=%q fold=%+v", w2.NoSend, w2.NoSendReason, w2)
	}

	actorAll := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "x-actor-all", Type: ApplicabilityNotHere, Dimension: CorrectionDimensionActor, All: true}}}
	wActor := FoldForWire(ReadClaims(m2, ClaimsContext{ID: "synth-ea-actor", Corrections: actorAll}), actorAll, now15, true)
	foldNoViolation(t, "actor excluded everywhere", wActor)
	if !wActor.NoSend || wActor.NoSendReason != FoldNoSendExcludedEverywhere || wActor.Where.Mode != "" {
		t.Fatalf("actor excluded everywhere: nosend=%v reason=%q fold=%+v", wActor.NoSend, wActor.NoSendReason, wActor)
	}

	w3 := FoldForWire(ClaimsReading{ID: "synth-empty"}, nil, now15, true)
	foldNoViolation(t, "no groups", w3)
	if !w3.NoSend || w3.NoSendReason != FoldNoSendNoGroups || w3.Where.Mode != "" {
		t.Fatalf("entry without groups: nosend=%v reason=%q fold=%+v", w3.NoSend, w3.NoSendReason, w3)
	}
}

// A legacy group keeps the seed record: its project scope still binds.
func TestClaimsLegacyGroupKeepsSeed(t *testing.T) {
	e := &entry.Entry{
		ID: "synth-lseed", Count: 2, Origin: entry.Seed, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "old-ws"}},
		Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/legacy-platform/synth-s2", Day: "2026-11-01"}},
	}
	c, err := entry.LegacyClaims(e, entry.ClaimBornSeedConfirmed)
	if err != nil {
		t.Fatal(err)
	}
	if c.G[0].K.B != "" || c.G[0].Tr != 1 {
		t.Fatalf("precondition: a truncated legacy group keeps no channel: %+v", c.G[0])
	}
	r := readOne(t, c, ClaimsContext{ID: e.ID, Seed: &entry.SeedInfo{Source: "legacy-platform", ID: "synth-s2"}})
	a := r.Groups[0].App
	if a.Place.Value != TriLimited || !reflect.DeepEqual(a.Place.LimitedTo, []Place{{System: "legacy-platform", Project: "old-ws"}}) {
		t.Fatalf("the seed binds the project scope: %+v", a.Place)
	}
	expectMatch(t, "main conversation", r, sessMain(now15), want{shown: false})
}

// A project limited inside one space goes out as the bare project; a
// same-name project in another space reads like it, and the fold says so.
func TestFoldSameNameProjectInAnotherSpace(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject}, unit: "chats/synth-sn1", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-work", Ws: "project-alpha", Cls: string(entry.SessionDirectHuman), Ro: "user"}}})
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sn"}), nil, now15, true)
	foldNoViolation(t, "one space", w)
	if !hasReason(w.Inexact, FoldInexactSameNameProject) {
		t.Fatalf("inexact %v (where %+v)", w.Inexact, w.Where)
	}
}

// The fold's candidate places include the correction log's places.
func TestFoldCandidatesIncludeCorrectionPlaces(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-cp1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	read := []ClaimsCorrection{{Event: notHere("r1", "project-zeta"), Reading: true}}
	r := ReadClaims(c, ClaimsContext{ID: "synth-cp", Corrections: read})
	found := false
	for _, p := range claimCandidateSessions(r, read) {
		if p.Project == "project-zeta" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a correction-only place must be a candidate")
	}
}

// The widest window does not depend on the order, and a group with both
// an end date and a closed to-do ends at whichever comes first.
func TestFoldWhenOrderAndDeadline(t *testing.T) {
	a := []WireWhen{{Mode: WireModeUnstated}, {Mode: WireModeAny}}
	b := []WireWhen{{Mode: WireModeAny}, {Mode: WireModeUnstated}}
	if wireWidest(a).Mode != WireModeAny || wireWidest(b).Mode != WireModeAny {
		t.Fatalf("any wins in either order: %+v %+v", wireWidest(a), wireWidest(b))
	}
	key := entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20", Todo: "todo-synth-1"}}
	c := buildClaims(t, obsSpec{key: key, unit: "chats/synth-dl1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	closed := ReadClaims(c, ClaimsContext{ID: "synth-dl", TodoClosed: map[string]string{"todo-synth-1": "2026-12-10"}})
	expectMatch(t, "after the to-do closed", closed, sessProject("project-alpha", now15), want{shown: false})
	w := FoldForWire(closed, nil, now15, true)
	foldNoViolation(t, "closed to-do", w)
	if w.When.End == nil || w.When.End.Date != "2026-12-10" || WireMatch(w, sessProject("project-alpha", now15)) {
		t.Fatalf("when %+v", w.When)
	}
	open := ReadClaims(c, ClaimsContext{ID: "synth-dl"})
	w2 := FoldForWire(open, nil, now15, true)
	foldNoViolation(t, "open to-do", w2)
	if w2.When.End == nil || *w2.When.End != (WireWhenEnd{Date: "2026-12-20", Event: "todo_closed", Ref: "todo-synth-1"}) {
		t.Fatalf("when %+v", w2.When)
	}
}

// A reading-grade actor exclusion is reported on its own.
func TestFoldReadingActorExclusion(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-ra1", "2026-12-01"))
	cs := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "r1", Type: ApplicabilityNotHere, Actor: ActorWorker}, Reading: true}}
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-ra", Corrections: cs}), cs, now15, true)
	if !hasReason(w.Inexact, FoldInexactReadingActor) || hasReason(w.Inexact, FoldInexactActorExclusion) {
		t.Fatalf("inexact %v", w.Inexact)
	}
}

// A legacy group that lost its units and with them its binding.
func TestFoldLegacyGroupLostBinding(t *testing.T) {
	e := &entry.Entry{
		ID: "synth-lb", Count: 2, Origin: entry.Behavior, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-old"}},
		Evidence: []entry.Evidence{{Source: "S1", Ref: "chats/synth-lb1", Day: "2026-11-01", Workspace: "project-old", SessionClass: entry.SessionDirectHuman, Role: "user"}},
	}
	c, err := entry.LegacyClaims(e, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := ReadClaims(c, ClaimsContext{ID: e.ID}); r.Groups[0].App.Place.Value != TriLimited {
		t.Fatalf("precondition: bound before forgetting: %+v", r.Groups[0].App.Place)
	}
	if _, err := c.ForgetUnit("chats/synth-lb1"); err != nil {
		t.Fatal(err)
	}
	w := FoldForWire(ReadClaims(c, ClaimsContext{ID: e.ID}), nil, now15, true)
	if !hasReason(w.Inexact, FoldInexactLegacyLostBinding) {
		t.Fatalf("inexact %v (groups %d)", w.Inexact, len(c.G))
	}
}

// Nearest-wins reincluded (Hub generation with where.reincluded): X ⊃ Y ⊃ Z
// with X excluded, Y reopened, Z excluded again.
func TestFoldReincludedNearestWins(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-nw1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	x := &Place{System: SystemPersona, Space: "space-one"}
	y := &Place{System: SystemPersona, Space: "space-one", Project: "project-beta"}
	z := &Place{System: SystemPersona, Space: "space-one", Project: "project-beta", Task: "agents/synth-z"}
	cs := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "x", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: x}},
		{Event: ApplicabilityCorrection{ID: "y", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: y}},
		{Event: ApplicabilityCorrection{ID: "z", At: "2026-12-04T00:00:00Z", Type: ApplicabilityNotHere, Place: z}},
	}
	r := ReadClaims(c, ClaimsContext{ID: "synth-nw", Corrections: cs})
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "nearest", w)
	wantExcl := []WirePlace{{Kind: WirePlaceSpace, ID: "space-one", Name: "space-one"}, {Kind: WirePlaceTask, ID: "agents/synth-z", Name: "agents/synth-z"}}
	wantRe := []WirePlace{{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}}
	if !reflect.DeepEqual(w.Where.Excluded, wantExcl) || !reflect.DeepEqual(w.Where.Reincluded, wantRe) {
		t.Fatalf("excluded %+v reincluded %+v", w.Where.Excluded, w.Where.Reincluded)
	}
	if hasReason(w.Inexact, FoldInexactExclusionDrop) {
		t.Fatalf("nothing dropped: %v", w.Inexact)
	}
	inY := Place{System: SystemPersona, Space: "space-one", Project: "project-beta", Task: "agents/synth-other"}
	inX := Place{System: SystemPersona, Space: "space-one", Project: "project-gamma"}
	for _, tc := range []struct {
		label string
		f     SessionFacts
		shown bool
	}{
		{"at Z", sessAt(*z, ActorWorker, now15), false},
		{"in Y outside Z", sessAt(inY, ActorWorker, now15), true},
		{"in X outside Y", sessAt(inX, ActorWorker, now15), false},
		{"outside X", sessProject("project-gamma", now15), true},
	} {
		expectMatch(t, "per group "+tc.label, r, tc.f, want{shown: tc.shown, cite: false})
		if WireMatch(w, tc.f) != tc.shown {
			t.Fatalf("wire %s: want %v", tc.label, tc.shown)
		}
	}
	// The Hub generation without the field: the reopened exclusion is not sent.
	w2 := FoldForWire(r, cs, now15, false)
	foldNoViolation(t, "nearest, no field", w2)
	if len(w2.Where.Reincluded) != 0 || !hasReason(w2.Inexact, FoldInexactExclusionDrop) ||
		!reflect.DeepEqual(w2.Where.Excluded, []WirePlace{{Kind: WirePlaceTask, ID: "agents/synth-z", Name: "agents/synth-z"}}) {
		t.Fatalf("fallback %+v", w2.Where)
	}
}

// When nearest-wins still differs from the per-group reading, the fold falls
// back to not sending the reopened exclusion. Here X is the whole system: at
// a session with no place below the system the per-group reading cannot tell
// whether the reopened Y covers it and carries, while the Hub's exclusion
// covers it and Y does not.
func TestFoldReincludedFallsBackWhenStillNarrower(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-nf1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	cs := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "x", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona}}},
		{Event: ApplicabilityCorrection{ID: "y", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-beta")}},
	}
	r := ReadClaims(c, ClaimsContext{ID: "synth-nf", Corrections: cs})
	unlocated := sessAt(Place{System: SystemPersona}, ActorWorker, now15)
	expectMatch(t, "per group, no place below the system", r, unlocated, want{shown: true, cite: false})
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "fallback", w)
	if len(w.Where.Excluded) != 0 || len(w.Where.Reincluded) != 0 || !hasReason(w.Inexact, FoldInexactExclusionDrop) {
		t.Fatalf("fallback %+v inexact %v", w.Where, w.Inexact)
	}
}

// The same node in both lists: the exclusion wins the tie.
func TestWireMatchSameNodeBothListsExcludes(t *testing.T) {
	beta := WirePlace{Kind: WirePlaceProject, ID: "project-beta", Name: "project-beta"}
	w := WireApplicability{Where: WireWhere{Mode: WireModeAny, Excluded: []WirePlace{beta}, Reincluded: []WirePlace{beta}}, Who: WireWho{Mode: WireModeAny}, When: WireWhen{Mode: WireModeAny}}
	if WireMatch(w, sessProject("project-beta", now15)) || WireMatch(w, sessAt(Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-t"}, ActorWorker, now15)) {
		t.Fatalf("an exclusion wins a tie")
	}
	if !WireMatch(w, sessProject("project-gamma", now15)) {
		t.Fatalf("elsewhere carried")
	}
}

// Widen Y first, exclude its ancestor X later: by the replay the exclusion
// removes the earlier widening, so Y is excluded and not sent as reincluded.
func TestFoldWidenThenExcludeAncestor(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-wx1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	cs := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "y", At: "2026-12-02T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-y"}}},
		{Event: ApplicabilityCorrection{ID: "x", At: "2026-12-03T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-beta")}},
	}
	r := ReadClaims(c, ClaimsContext{ID: "synth-wx", Corrections: cs})
	atY := sessAt(Place{System: SystemPersona, Project: "project-beta", Task: "agents/synth-y"}, ActorWorker, now15)
	expectMatch(t, "per group at Y", r, atY, want{shown: false})
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "widen then exclude", w)
	if len(w.Where.Reincluded) != 0 || len(w.Where.Excluded) != 1 || WireMatch(w, atY) {
		t.Fatalf("where %+v", w.Where)
	}
}

// --- Window folding and actor isolation edge cases ---

func shownAt(r ClaimsReading, f SessionFacts) bool { return MatchClaims(r, f).Shown }

// The fold reads the window for every role: a group that only counts for
// one role must not end the window of another role's group on the wire.
func TestFoldWindowPerActor(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"worker"}, T: &entry.ClaimTime{U: "2026-12-10"}}, unit: "chats/synth-tc1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, To: []string{"main"}}, unit: "chats/synth-tc2", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-alpha")}},
	)
	r := ReadClaims(c, ClaimsContext{ID: "synth-tc"})
	w := FoldForWire(r, nil, now15, true)
	foldNoViolation(t, "window per actor", w)
	at := Place{System: SystemPersona, Project: "project-alpha"}
	if !WireMatch(w, sessAt(at, ActorMain, now15)) {
		t.Fatalf("the main role's open window must reach the wire: %+v", w.When)
	}
}

// A node below the system root belongs to this system: on the wire it never
// matches a same-name project in another system.
func TestWireMatchNodesBelongToThisSystem(t *testing.T) {
	excl := WireApplicability{
		Where: WireWhere{Mode: WireModeAny, Excluded: []WirePlace{{Kind: WirePlaceProject, ID: "project-beta"}}},
		Who:   WireWho{Mode: WireModeAny}, When: WireWhen{Mode: WireModeAny},
	}
	other := Place{System: "legacy-platform", Project: "project-beta"}
	if !WireMatch(excl, sessAt(other, ActorWorker, now15)) {
		t.Fatalf("this system's exclusion must not hide another system's project")
	}
	if WireMatch(excl, sessProject("project-beta", now15)) {
		t.Fatalf("this system's exclusion hides its own project")
	}
	limited := WireApplicability{
		Where: WireWhere{Mode: WireModeLimited, Places: []WirePlace{{Kind: WirePlaceProject, ID: "project-alpha"}}},
		Who:   WireWho{Mode: WireModeAny}, When: WireWhen{Mode: WireModeAny},
	}
	if WireMatch(limited, sessAt(Place{System: "legacy-platform", Project: "project-alpha"}, ActorWorker, now15)) {
		t.Fatalf("this system's limit must not admit another system's project")
	}
}

// The self-check looks at the groups the fold folded: a group excluded
// everywhere does not turn a legal reading-grade exclusion into a violation.
func TestFoldSelfCheckSkipsGroupsExcludedEverywhere(t *testing.T) {
	g1 := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-sl1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	g2 := buildClaims(t, indirectAt("project-alpha", "chats/synth-sl2", "2026-12-02"))
	members := []ClaimsMember{
		{Claims: g1, Corrections: []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "m1", At: "2026-12-03T00:00:00Z", Type: ApplicabilityNotHere, All: true}}}},
		{Claims: g2},
	}
	cs := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "r1", At: "2026-12-04T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}, Reading: true}}
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-sl", Corrections: cs})
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "dead member group", w)
	if !reflect.DeepEqual(w.Where.Excluded, []WirePlace{{Kind: WirePlaceProject, ID: "project-alpha", Name: "project-alpha"}}) {
		t.Fatalf("the reading-grade exclusion must be sent: %+v", w.Where)
	}
}

// An entry event without a time is placed by the next timed event of its own
// log, so an old widening never overrides a newer member exclusion.
func TestClaimsMemberMergeUntimedEvents(t *testing.T) {
	m := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mu1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	members := []ClaimsMember{{Claims: m, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "m1", At: "2026-12-10T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}},
	}}}
	own := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "e1", Type: ApplicabilityNotHere, Place: projectPlace("project-gamma")}},
		{Event: ApplicabilityCorrection{ID: "e2", At: "2026-12-01T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-alpha")}},
	}
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-mu", Corrections: own})
	expectMatch(t, "alpha: the newer member exclusion holds", r, sessProject("project-alpha", now15), want{shown: false})
	expectMatch(t, "gamma: the entry exclusion holds", r, sessProject("project-gamma", now15), want{shown: false})
	expectMatch(t, "beta", r, sessProject("project-beta", now15), want{shown: true, cite: false})
}

// A member's "applies here too" only lifts the member's own exclusion: it
// never adds a place to the member group's limit.
func TestClaimsMemberWidenStaysInRange(t *testing.T) {
	gamma := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-gamma"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mw1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-gamma")}})
	workAlpha := &Place{System: SystemPersona, Space: "space-work", Project: "project-alpha"}
	reopen := []ClaimsMember{{Claims: gamma, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "m1", At: "2026-12-01T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-work"}}},
		{Event: ApplicabilityCorrection{ID: "m2", At: "2026-12-02T00:00:00Z", Type: ApplicabilityHereToo, Place: workAlpha}},
	}}}
	r := ReadClaimsMembers(reopen, ClaimsContext{ID: "synth-mw"})
	if shownAt(r, sessAt(*workAlpha, ActorWorker, now15)) {
		t.Fatalf("the member widening must not carry the gamma group to work/alpha")
	}
	if !shownAt(r, sessProject("project-gamma", now15)) {
		t.Fatalf("the gamma group still counts at gamma")
	}
	// Excluded everywhere, then reopened outside the group's range: nowhere.
	nowhere := []ClaimsMember{{Claims: gamma, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "m3", At: "2026-12-01T00:00:00Z", Type: ApplicabilityNotHere, All: true}},
		{Event: ApplicabilityCorrection{ID: "m4", At: "2026-12-02T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-alpha")}},
	}}}
	r2 := ReadClaimsMembers(nowhere, ClaimsContext{ID: "synth-mw"})
	if shownAt(r2, sessProject("project-alpha", now15)) || shownAt(r2, sessProject("project-gamma", now15)) {
		t.Fatalf("excluded everywhere and reopened outside its range: the group counts nowhere")
	}
	// A member widening with nothing to reopen is dropped and recorded.
	lone := []ClaimsMember{{Claims: gamma, Corrections: []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "h1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-beta")}},
	}}}
	r3 := ReadClaimsMembers(lone, ClaimsContext{ID: "synth-mw"})
	if !reflect.DeepEqual(r3.MemberWidensDropped, []string{"h1"}) {
		t.Fatalf("dropped member widenings: %v", r3.MemberWidensDropped)
	}
	if shownAt(r3, sessProject("project-beta", now15)) {
		t.Fatalf("a dropped member widening carries nothing")
	}
}

// The user's explicit exclusion of the main space hides the entry from the
// main conversation, in the reading and on the wire alike.
func TestClaimsMainSpaceExclusion(t *testing.T) {
	c := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-ms1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	cs := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "x1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "main"}}}}
	r := ReadClaims(c, ClaimsContext{ID: "synth-ms", Corrections: cs})
	expectMatch(t, "main conversation", r, sessMain(now15), want{shown: false})
	if !shownAt(r, sessProject("project-beta", now15)) {
		t.Fatalf("a project outside the main space is still carried")
	}
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "main space", w)
	if WireMatch(w, sessMain(now15)) {
		t.Fatalf("the wire must hide the main conversation too: %+v", w.Where)
	}
	// The main space names come from the context, not a fixed string.
	home := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "x2", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "home"}}}}
	rh := ReadClaims(c, ClaimsContext{ID: "synth-ms", Corrections: home, MainSpaceNames: []string{"home"}})
	expectMatch(t, "main conversation, main space named home", rh, sessMain(now15), want{shown: false})
	rd := ReadClaims(c, ClaimsContext{ID: "synth-ms", Corrections: home})
	if !shownAt(rd, sessMain(now15)) {
		t.Fatalf("home is not a main space by default")
	}
	// A deeper widening at the main conversation's own task reopens it.
	task := append(append([]ClaimsCorrection{}, cs...), ClaimsCorrection{Event: ApplicabilityCorrection{ID: "x3", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Space: "main", Task: "chats/synth-main-task"}}})
	rt := ReadClaims(c, ClaimsContext{ID: "synth-ms", Corrections: task})
	mainTask := sessMain(now15)
	mainTask.Place.Task = "chats/synth-main-task"
	if !shownAt(rt, mainTask) {
		t.Fatalf("a deeper widening at the main conversation's own task reopens it")
	}
}

// Dropping reading-grade exclusions over 32 also drops the reincluded nodes
// they reopened: the Hub never gets an orphan.
func TestFoldOverLimitDropsOrphanReincluded(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-or1", "2026-12-01"))
	var cs []ClaimsCorrection
	for i := 1; i <= 32; i++ {
		cs = append(cs, ClaimsCorrection{Event: notHere(fmtID("u", i), fmtID("project-u", i))})
	}
	cs = append(cs,
		ClaimsCorrection{Event: ApplicabilityCorrection{ID: "r1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "space-r"}}, Reading: true},
		ClaimsCorrection{Event: ApplicabilityCorrection{ID: "h1", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &Place{System: SystemPersona, Space: "space-r", Project: "project-y"}}},
	)
	r := ReadClaims(c, ClaimsContext{ID: "synth-or", Corrections: cs})
	w := FoldForWire(r, cs, now15, true)
	if len(w.Where.Excluded) != 32 || len(w.Where.Reincluded) != 0 || !hasReason(w.Inexact, FoldInexactTooManyExcluded) {
		t.Fatalf("excluded %d reincluded %+v inexact %v", len(w.Where.Excluded), w.Where.Reincluded, w.Inexact)
	}
	for _, x := range w.Where.Excluded {
		if x.ID == "space-r" {
			t.Fatalf("the reading-grade exclusion goes first: %+v", w.Where.Excluded)
		}
	}
}

// The self-check is a real safety net: a wire that hides somewhere the
// per-group reading carries is reported, here as a planted exclusion and as a
// planted elapsed end.
func TestFoldSelfCheckCatchesPlantedNarrowing(t *testing.T) {
	c := buildClaims(t,
		indirectAt("project-alpha", "chats/synth-pn1", "2026-12-01"),
		indirectAt("project-zeta", "chats/synth-pn2", "2026-12-02"),
	)
	r := ReadClaims(c, ClaimsContext{ID: "synth-pn"})
	w := FoldForWire(r, nil, now15, true)
	foldNoViolation(t, "clean fold", w)

	bad := w
	bad.Violations, bad.Inexact = nil, nil
	bad.Where.Excluded = append(append([]WirePlace{}, w.Where.Excluded...), WirePlace{Kind: WirePlaceProject, ID: "project-zeta"})
	claimsFoldSelfCheck(&bad, r, nil, now15)
	if !hasReason(bad.Violations, FoldViolationNarrower) {
		t.Fatalf("a planted exclusion must be caught: %v", bad.Violations)
	}

	late := w
	late.Violations, late.Inexact = nil, nil
	late.When = WireWhen{Mode: WireModeLimited, End: &WireWhenEnd{Date: "2026-12-05"}}
	claimsFoldSelfCheck(&late, r, nil, now15)
	if !hasReason(late.Violations, FoldViolationNarrower) {
		t.Fatalf("a planted elapsed end must be caught, also at the other-space samples: %v", late.Violations)
	}
}

// The user's own "applies here too" after their own exclusion wins over a
// reading-grade exclusion of the same place, whatever the log order.
func TestClaimsUserWidenBeatsReadingExclusion(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-gw1", "2026-12-01"))
	cs := []ClaimsCorrection{
		{Event: ApplicabilityCorrection{ID: "u1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}},
		{Event: ApplicabilityCorrection{ID: "u2", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: projectPlace("project-alpha")}},
		{Event: ApplicabilityCorrection{ID: "r1", At: "2026-12-04T00:00:00Z", Type: ApplicabilityNotHere, Place: projectPlace("project-alpha")}, Reading: true},
	}
	r := ReadClaims(c, ClaimsContext{ID: "synth-gw", Corrections: cs})
	if !shownAt(r, sessProject("project-alpha", now15)) {
		t.Fatalf("the user's later widening must beat the reading-grade exclusion")
	}
}

// A member store whose groups are malformed adds no stored group when it is
// read without its entry: it is classified as a live unstructured leaf
// (NoGroupUnstated with a single TriUnstated group, never misclassified as
// user-rejected and never exposing the malformed store's TriUnlimited scope).
func TestClaimsMemberMalformedStoreAddsNothing(t *testing.T) {
	m := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mm1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}})
	m.G[0].U[0].X[0].D = "2026-12-01:1"
	r := ReadClaimsMembers([]ClaimsMember{{Claims: m}}, ClaimsContext{ID: "synth-mm"})
	if r.NoGroupReason != NoGroupUnstated || len(r.Groups) != 1 || r.Groups[0].App.Place.Value != TriUnstated {
		t.Fatalf("malformed member store: reason=%q groups=%+v, want NoGroupUnstated with 1 TriUnstated group", r.NoGroupReason, r.Groups)
	}
	// Alongside a valid sibling, the malformed member contributes 0 stored groups.
	valid := buildClaims(t, obsSpec{key: entry.ClaimKey{Sc: scProject("project-alpha"), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mm2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-alpha")}})
	rPair := ReadClaimsMembers([]ClaimsMember{{Claims: m}, {Claims: valid}}, ClaimsContext{ID: "synth-mm-pair"})
	if rPair.NoGroupReason != NoGroupNone || len(rPair.Groups) != 1 {
		t.Fatalf("malformed + valid sibling: reason=%q groups=%d, want NoGroupNone with 1 group", rPair.NoGroupReason, len(rPair.Groups))
	}
}

// A main-space exclusion names this system's main conversation only: on the
// wire it never hides the main conversation of another system the entry
// knows, so the fold's self-check reports no false narrowing there.
func TestWireMainSpaceExclusionStaysInThisSystem(t *testing.T) {
	c := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "chats/synth-mx1", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true}, unit: "threads/synth-mx2", day: "2026-12-02", rows: []entry.ClaimCoord{{S: "legacy-platform", Sp: "space-one", Ws: "some-workspace", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
	)
	cs := []ClaimsCorrection{{Event: ApplicabilityCorrection{ID: "x1", At: "2026-12-03T00:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona, Space: "main"}}}}
	r := ReadClaims(c, ClaimsContext{ID: "synth-mx", Corrections: cs})
	w := FoldForWire(r, cs, now15, true)
	foldNoViolation(t, "main space exclusion with an external system", w)
	extMain := SessionFacts{Place: Place{System: "legacy-platform"}, MainConversation: true, Actor: ActorMain, Now: now15}
	if !shownAt(r, extMain) || !WireMatch(w, extMain) {
		t.Fatalf("another system's main conversation stays carried: reading %v wire %v", shownAt(r, extMain), WireMatch(w, extMain))
	}
	if shownAt(r, sessMain(now15)) || WireMatch(w, sessMain(now15)) {
		t.Fatalf("this system's main conversation is hidden on both sides")
	}
}

// Seed-only groups never widen applicability through the direct-user flag on
// any reading dimension (place global, time unlimited, reading-grade
// exclusions, direct carry), while current-system confirmed seeds still pass
// through the birth-channel check and mixed groups containing a non-seed
// direct sighting keep their direct-user standing.
func TestClaimsSeedGroupDirectFlagDoesNotWiden(t *testing.T) {
	seedCoord := entry.ClaimCoord{S: "seed"}

	// Rows 1-8: ClaimGroupLegacyDefaultGlobal (true = unknown, false = unlimited).
	legacyCases := []struct {
		name  string
		specs []obsSpec
		want  bool
	}{
		{
			name: "1_external_seed_confirmed_stated",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, B: entry.ClaimBornSeedConfirmed},
				unit: "seed/legacy-platform/synth-s1", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: true,
		},
		{
			name: "2_persona_seed_confirmed_stated",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, B: entry.ClaimBornSeedConfirmed},
				unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: false,
		},
		{
			name: "3_persona_seed_other_stated",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, B: entry.ClaimBornSeedOther},
				unit: "seed/persona/synth-s3", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: true,
		},
		{
			name: "4_empty_birth_all_seed_coords_stated",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
				unit: "seed/persona/synth-s4", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: true,
		},
		{
			name: "5_empty_birth_non_seed_direct_stated",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
				unit: "chats/synth-c5", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
			}},
			want: false,
		},
		{
			name: "6_persona_seed_confirmed_legacy",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimLegacy, D: true, B: entry.ClaimBornSeedConfirmed},
				unit: "seed/persona/synth-s6", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: true,
		},
		{
			name: "7_empty_birth_mixed_seed_and_chat_coords_same_group",
			specs: []obsSpec{
				{
					key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
					unit: "seed/persona/synth-s7", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
				},
				{
					key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
					unit: "chats/synth-c7", day: "2026-12-02", rows: []entry.ClaimCoord{mainRow()},
				},
			},
			want: false,
		},
		{
			name: "8_persona_seed_confirmed_defaulted",
			specs: []obsSpec{{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimDefaulted, D: true, B: entry.ClaimBornSeedConfirmed},
				unit: "seed/persona/synth-s8", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
			}},
			want: true,
		},
	}
	for _, tc := range legacyCases {
		t.Run(tc.name, func(t *testing.T) {
			c := buildClaims(t, tc.specs...)
			if len(c.G) != 1 {
				t.Fatalf("expected 1 claim group, got %d", len(c.G))
			}
			if got := ClaimGroupLegacyDefaultGlobal(c.G[0]); got != tc.want {
				t.Fatalf("ClaimGroupLegacyDefaultGlobal = %v, want %v (group=%+v)", got, tc.want, c.G[0])
			}
		})
	}

	// Row 9: persona confirmed seed with T.Lt=true and D=true -> TimeUnlimitedStated must be false.
	t.Run("9_seed_lt_does_not_set_time_unlimited_stated", func(t *testing.T) {
		c := buildClaims(t, obsSpec{
			key: entry.ClaimKey{
				Sc: scGlobal(),
				Ss: entry.ClaimStated,
				D:  true,
				B:  entry.ClaimBornSeedConfirmed,
				T:  &entry.ClaimTime{Lt: true},
			},
			unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
		})
		in := ClaimGroupInput(c.G[0], ClaimsContext{ID: "synth-seed-9"})
		if in.TimeUnlimitedStated {
			t.Fatal("seed group with T.Lt=true and D=true must have TimeUnlimitedStated=false")
		}
	})

	// Row 10: non-seed direct group with T.Lt=true and D=true -> TimeUnlimitedStated must be true.
	t.Run("10_non_seed_direct_lt_sets_time_unlimited_stated", func(t *testing.T) {
		c := buildClaims(t, obsSpec{
			key: entry.ClaimKey{
				Sc: scGlobal(),
				Ss: entry.ClaimStated,
				D:  true,
				T:  &entry.ClaimTime{Lt: true},
			},
			unit: "chats/synth-c5", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		})
		in := ClaimGroupInput(c.G[0], ClaimsContext{ID: "synth-seed-10"})
		if !in.TimeUnlimitedStated {
			t.Fatal("non-seed direct group with T.Lt=true and D=true must have TimeUnlimitedStated=true")
		}
	})

	// Row 11: persona confirmed seed receives a reading-grade not_here correction.
	t.Run("11_seed_receives_reading_grade_not_here", func(t *testing.T) {
		c := buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, B: entry.ClaimBornSeedConfirmed},
			unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
		})
		corr := ClaimsCorrection{
			Event: ApplicabilityCorrection{
				ID:    "r-seed-11",
				At:    "2026-12-05T00:00:00Z",
				Type:  ApplicabilityNotHere,
				Place: projectPlace("project-alpha"),
			},
			Reading: true,
		}
		in := ClaimGroupInput(c.G[0], ClaimsContext{ID: "synth-seed-11", Corrections: []ClaimsCorrection{corr}})
		found := false
		for _, ev := range in.Corrections {
			if ev.ID == "r-seed-11" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("seed group must receive reading-grade not_here correction, got %+v", in.Corrections)
		}
	})

	// Row 12: single-group ClaimsReading containing only the persona confirmed seed -> directCarryNone.
	t.Run("12_seed_does_not_count_as_direct_carry", func(t *testing.T) {
		c := buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, B: entry.ClaimBornSeedConfirmed},
			unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedCoord},
		})
		r := readOne(t, c, ClaimsContext{ID: "synth-seed-12"})
		if got := claimDirectCarryAt(r, *projectPlace("project-alpha")); got != directCarryNone {
			t.Fatalf("claimDirectCarryAt on seed-only reading = %v, want directCarryNone", got)
		}
	})
}

func TestWireCiteRules(t *testing.T) {
	anyWire := WireApplicability{
		Where: WireWhere{Mode: WireModeAny},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(anyWire, sessProject("project-greenhouse", now15)) || WireCite(anyWire, sessMain(now15)) {
		t.Fatal("any mode must never request a citation tail")
	}

	limitedWire := WireApplicability{
		Where: WireWhere{Mode: WireModeLimited, Places: []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse"}}},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(limitedWire, sessProject("project-greenhouse", now15)) || WireCite(limitedWire, sessMain(now15)) {
		t.Fatal("limited mode must never request a citation tail")
	}

	noSendWire := WireApplicability{NoSend: true, Where: WireWhere{Mode: WireModeUnstated, Places: []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse"}}}}
	if WireCite(noSendWire, sessProject("project-pantry", now15)) {
		t.Fatal("no-send block must never request a citation tail")
	}

	emptyPlaces := WireApplicability{
		Where: WireWhere{Mode: WireModeUnstated},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(emptyPlaces, sessProject("project-pantry", now15)) {
		t.Fatal("unstated without places must not request a citation tail")
	}

	projWire := WireApplicability{
		Where: WireWhere{
			Mode:     WireModeUnstated,
			Places:   []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse"}},
			Excluded: []WirePlace{{Kind: WirePlaceProject, ID: "project-cellar"}},
		},
		Who:  WireWho{Mode: WireModeAny},
		When: WireWhen{Mode: WireModeAny},
	}
	cases := []struct {
		name string
		f    SessionFacts
		want bool
	}{
		{"same project", sessProject("project-greenhouse", now15), false},
		{"case-insensitive match", sessProject("Project-Greenhouse", now15), false},
		{"task under same project", sessAt(Place{System: SystemPersona, Project: "project-greenhouse", Task: "agents/synth-water"}, ActorWorker, now15), false},
		{"sibling project", sessProject("project-pantry", now15), true},
		{"main conversation", sessMain(now15), true},
		{"unlocated non-main", sessAt(Place{System: SystemPersona}, ActorWorker, now15), true},
		{"same name in external system", sessAt(Place{System: "legacy-platform", Project: "project-greenhouse"}, ActorWorker, now15), true},
		{"excluded project not carried", sessProject("project-cellar", now15), false},
	}
	for _, tc := range cases {
		if got := WireCite(projWire, tc.f); got != tc.want {
			t.Fatalf("%s: WireCite = %v, want %v", tc.name, got, tc.want)
		}
	}

	spaceProjWire := WireApplicability{
		Where: WireWhere{Mode: WireModeUnstated, Places: []WirePlace{{Kind: WirePlaceProject, ID: "project greenhouse"}}},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(spaceProjWire, sessProject("Project  Greenhouse", now15)) {
		t.Fatal("inner whitespace must collapse when suppressing citation tail")
	}
	if !WireCite(spaceProjWire, sessProject("project-greenhouse", now15)) {
		t.Fatal("different punctuation must still request a citation tail")
	}

	rootWire := WireApplicability{
		Where: WireWhere{Mode: WireModeUnstated, Places: []WirePlace{{Kind: WirePlaceSystem, ID: HubSystemPersona}}},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(rootWire, sessMain(now15)) ||
		WireCite(rootWire, sessProject("project-pantry", now15)) ||
		WireCite(rootWire, sessAt(Place{System: SystemPersona}, ActorWorker, now15)) {
		t.Fatal("current-system root provenance covers every current-system session")
	}
	if !WireCite(rootWire, sessAt(Place{System: "legacy-platform", Project: "project-pantry"}, ActorWorker, now15)) {
		t.Fatal("current-system root provenance must still cite in another system")
	}

	taskWire := WireApplicability{
		Where: WireWhere{Mode: WireModeUnstated, Places: []WirePlace{{Kind: WirePlaceTask, ID: "agents/synth-seedling"}}},
		Who:   WireWho{Mode: WireModeAny},
		When:  WireWhen{Mode: WireModeAny},
	}
	if WireCite(taskWire, sessAt(Place{System: SystemPersona, Task: "agents/synth-seedling"}, ActorWorker, now15)) ||
		WireCite(taskWire, sessAt(Place{System: SystemPersona, Project: "project-greenhouse", Task: "agents/synth-seedling"}, ActorWorker, now15)) {
		t.Fatal("same task must not request a citation tail")
	}
	if !WireCite(taskWire, sessProject("project-greenhouse", now15)) || !WireCite(taskWire, sessMain(now15)) {
		t.Fatal("task provenance must cite at parent project and main conversation")
	}
}

// The self-check guards citation-tail parity as well as carry/hide: planted
// corruptions that keep Shown identical everywhere but change Cite are caught
// as FoldViolationCiteMismatch.
func TestFoldSelfCheckCatchesPlantedCiteMismatch(t *testing.T) {
	c := buildClaims(t,
		indirectAt("project-greenhouse", "chats/synth-cm1", "2026-12-01"),
		indirectAt("project-pantry", "chats/synth-cm2", "2026-12-02"),
	)
	r := ReadClaims(c, ClaimsContext{ID: "synth-cm"})
	clean := FoldForWire(r, nil, now15, true)
	foldNoViolation(t, "clean two-place fold", clean)
	for _, tc := range []struct {
		label string
		f     SessionFacts
		cite  bool
	}{
		{"greenhouse", sessProject("project-greenhouse", now15), false},
		{"pantry", sessProject("project-pantry", now15), false},
		{"orchard", sessProject("project-orchard", now15), true},
		{"main", sessMain(now15), true},
	} {
		expectMatch(t, tc.label, r, tc.f, want{shown: true, cite: tc.cite})
		if got := WireCite(clean, tc.f); got != tc.cite {
			t.Fatalf("clean fold WireCite(%s) = %v, want %v", tc.label, got, tc.cite)
		}
	}

	// 1. Planted spurious system root suppresses needed tails everywhere while
	// keeping Shown identical.
	withRoot := clean
	withRoot.Violations, withRoot.Inexact = nil, nil
	withRoot.Where.Places = append(append([]WirePlace{}, clean.Where.Places...), WirePlace{Kind: WirePlaceSystem, ID: HubSystemPersona})
	claimsFoldSelfCheck(&withRoot, r, nil, now15)
	if !hasReason(withRoot.Violations, FoldViolationCiteMismatch) || hasReason(withRoot.Violations, FoldViolationNarrower) {
		t.Fatalf("planted system root must fail cite check only: %v", withRoot.Violations)
	}

	// 2. Planted spurious project not mentioned anywhere in the reading
	// suppresses a required tail at that project.
	withSpurious := clean
	withSpurious.Violations, withSpurious.Inexact = nil, nil
	withSpurious.Where.Places = append(append([]WirePlace{}, clean.Where.Places...), WirePlace{Kind: WirePlaceProject, ID: "project-orchard", Name: "project-orchard"})
	claimsFoldSelfCheck(&withSpurious, r, nil, now15)
	if !hasReason(withSpurious.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted unrelated project must fail cite check: %v", withSpurious.Violations)
	}

	// 3. Planted mode flip from unstated to any drops every tail while keeping
	// Shown true everywhere.
	asAny := clean
	asAny.Violations, asAny.Inexact = nil, nil
	asAny.Where.Mode = WireModeAny
	asAny.Where.Places = nil
	claimsFoldSelfCheck(&asAny, r, nil, now15)
	if !hasReason(asAny.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted unstated->any flip must fail cite check: %v", asAny.Violations)
	}

	// 4. Planted missing provenance place adds an unexpected tail at pantry.
	dropOne := clean
	dropOne.Violations, dropOne.Inexact = nil, nil
	dropOne.Where.Places = []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse", Name: "project-greenhouse"}}
	claimsFoldSelfCheck(&dropOne, r, nil, now15)
	if !hasReason(dropOne.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted dropped provenance place must fail cite check: %v", dropOne.Violations)
	}

	// 5. Clearing all provenance places on an unstated fold with real origins
	// drops every tail.
	clearAll := clean
	clearAll.Violations, clearAll.Inexact = nil, nil
	clearAll.Where.Places = nil
	claimsFoldSelfCheck(&clearAll, r, nil, now15)
	if !hasReason(clearAll.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted empty places must fail cite check: %v", clearAll.Violations)
	}

	// 6. Planted mode flip from any to unstated adds spurious tails.
	cAny := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-cm-any", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	rAny := ReadClaims(cAny, ClaimsContext{ID: "synth-cm-any"})
	wAny := FoldForWire(rAny, nil, now15, true)
	foldNoViolation(t, "clean any fold", wAny)
	badAny := wAny
	badAny.Violations, badAny.Inexact = nil, nil
	badAny.Where.Mode = WireModeUnstated
	badAny.Where.Places = []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse"}}
	claimsFoldSelfCheck(&badAny, rAny, nil, now15)
	if !hasReason(badAny.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted any->unstated flip must fail cite check: %v", badAny.Violations)
	}

	// 7. Dropping a limited group's place from an unstated+limited fold must
	// still be caught at that limited project.
	cMix := buildClaims(t,
		indirectAt("project-greenhouse", "chats/synth-cm-u1", "2026-12-01"),
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated}, unit: "chats/synth-cm-l1", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")}},
	)
	rMix := ReadClaims(cMix, ClaimsContext{ID: "synth-cm-mix"})
	wMix := FoldForWire(rMix, nil, now15, true)
	foldNoViolation(t, "clean unstated+limited fold", wMix)
	dropLimit := wMix
	dropLimit.Violations, dropLimit.Inexact = nil, nil
	dropLimit.Where.Places = []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse", Name: "project-greenhouse"}}
	claimsFoldSelfCheck(&dropLimit, rMix, nil, now15)
	if !hasReason(dropLimit.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("dropping a limited group's place from an unstated fold must fail cite check: %v", dropLimit.Violations)
	}
}

func TestFoldSelfCheckCiteLegitimateInexactCases(t *testing.T) {
	// 1. A space-qualified project origin loses its space coordinate on the
	// wire provenance node, so a hypothetical same-name project in another
	// space suppresses the tail on the wire: recorded as
	// FoldInexactCiteNodeWithoutSpace (not FoldInexactSameNameProject and not
	// a violation).
	cSpace := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "chats/synth-ci1", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	})
	rSpace := ReadClaims(cSpace, ClaimsContext{ID: "synth-ci-space"})
	wSpace := FoldForWire(rSpace, nil, now15, true)
	foldNoViolation(t, "space-qualified project origin without space on wire", wSpace)
	if !reflect.DeepEqual(wSpace.Inexact, []string{FoldInexactCiteNodeWithoutSpace}) {
		t.Fatalf("expected [%s], got %v", FoldInexactCiteNodeWithoutSpace, wSpace.Inexact)
	}
	otherKitchen := sessAt(Place{System: SystemPersona, Space: "space-kitchen", Project: "project-greenhouse"}, ActorWorker, now15)
	expectMatch(t, "other space per-group cites", rSpace, otherKitchen, want{shown: true, cite: true})
	if WireCite(wSpace, otherKitchen) {
		t.Fatal("wire project node without space does not cite in another space with the same project name")
	}

	// 2. Task-level "applies here too" on an unstated entry projects to its
	// task node (not promoted to project), keeping Cite exact at the project.
	cTask := buildClaims(t, indirectAt("project-greenhouse", "chats/synth-ci2", "2026-12-01"))
	taskCorr := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID:    "w-task-1",
		At:    "2026-12-02T00:00:00Z",
		Type:  ApplicabilityHereToo,
		Place: &Place{System: SystemPersona, Space: "space-garden", Project: "project-pantry", Task: "agents/synth-water"},
	}}}
	rTask := ReadClaims(cTask, ClaimsContext{ID: "synth-ci-task", Corrections: taskCorr})
	wTask := FoldForWire(rTask, taskCorr, now15, true)
	foldNoViolation(t, "task-level widening on unstated entry", wTask)
	pantrySess := sessAt(Place{System: SystemPersona, Space: "space-garden", Project: "project-pantry"}, ActorWorker, now15)
	waterSess := sessAt(Place{System: SystemPersona, Space: "space-garden", Project: "project-pantry", Task: "agents/synth-water"}, ActorWorker, now15)
	expectMatch(t, "pantry outside widened task cites", rTask, pantrySess, want{shown: true, cite: true})
	if !WireCite(wTask, pantrySess) {
		t.Fatalf("wire must still cite at pantry outside widened task: %+v", wTask.Where)
	}
	expectMatch(t, "widened task does not cite", rTask, waterSess, want{shown: true, cite: false})
	if WireCite(wTask, waterSess) {
		t.Fatalf("wire must not cite at widened task: %+v", wTask.Where)
	}

	// 3. Actor-coupled unstated provenance: different actors share one where
	// block, recorded as FoldInexactActorPlace (not generic CiteDiffers);
	// planting an unrelated place is still caught.
	cActor := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{"main"}}, unit: "chats/synth-ci3a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{"worker"}}, unit: "chats/synth-ci3b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")}},
	)
	rActor := ReadClaims(cActor, ClaimsContext{ID: "synth-ci-actor"})
	wActor := FoldForWire(rActor, nil, now15, true)
	foldNoViolation(t, "actor-coupled unstated provenance", wActor)
	if !reflect.DeepEqual(wActor.Inexact, []string{FoldInexactActorPlace}) {
		t.Fatalf("expected [%s], got %v", FoldInexactActorPlace, wActor.Inexact)
	}
	badActor := wActor
	badActor.Violations, badActor.Inexact = nil, nil
	badActor.Where.Places = append(append([]WirePlace{}, wActor.Where.Places...), WirePlace{Kind: WirePlaceProject, ID: "project-orchard"})
	claimsFoldSelfCheck(&badActor, rActor, nil, now15)
	if !hasReason(badActor.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("planted unrelated project on actor-coupled fold must still fail: %v", badActor.Violations)
	}

	// 4. Bare current-system seed origin cannot be projected to a wire node
	// without falsely acting as the main root: recorded as inexact, no violation.
	bareSeed := &entry.Entry{
		ID: "synth-ci-seed", Count: 1, Origin: entry.Seed,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Seed:   &entry.SeedInfo{Source: SystemPersona, ID: "synth-seed-bare"},
	}
	lc, err := entry.LegacyClaims(bareSeed, "")
	if err != nil {
		t.Fatal(err)
	}
	rSeed := ReadClaims(lc, ClaimsContext{ID: bareSeed.ID, Seed: bareSeed.Seed})
	wSeed := FoldForWire(rSeed, nil, now15, true)
	foldNoViolation(t, "bare current-system seed origin", wSeed)
	if wSeed.Where.Mode != WireModeUnstated || len(wSeed.Where.Places) != 0 || !hasReason(wSeed.Inexact, FoldInexactCiteDiffers) {
		t.Fatalf("bare seed fold: where=%+v inexact=%v", wSeed.Where, wSeed.Inexact)
	}

	// 5. Unstated + limited fold: main conversation gets an extra conservative
	// tail on the wire, recorded as inexact with zero violations.
	cMix := buildClaims(t,
		indirectAt("project-greenhouse", "chats/synth-ci5a", "2026-12-01"),
		obsSpec{key: entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated}, unit: "chats/synth-ci5b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")}},
	)
	rMix := ReadClaims(cMix, ClaimsContext{ID: "synth-ci-mix"})
	wMix := FoldForWire(rMix, nil, now15, true)
	foldNoViolation(t, "unstated+limited fold", wMix)
	if !hasReason(wMix.Inexact, FoldInexactCiteDiffers) {
		t.Fatalf("expected %s, got %v", FoldInexactCiteDiffers, wMix.Inexact)
	}
	expectMatch(t, "main per-group no tail", rMix, sessMain(now15), want{shown: true, cite: false})
	if !WireCite(wMix, sessMain(now15)) {
		t.Fatal("wire unstated+limited adds conservative tail at main conversation")
	}
	if WireCite(wMix, sessProject("project-pantry", now15)) {
		t.Fatal("wire unstated+limited must not cite at pantry")
	}
	if !WireCite(wMix, sessProject("project-orchard", now15)) {
		t.Fatal("wire unstated+limited must cite at orchard")
	}
}

func TestFoldSelfCheckUnverifiedLoserActorPlaceCoupling(t *testing.T) {
	// Counterexample 1: two unstated groups at different projects, one with
	// unrestricted actor and one restricted to worker. At (project-pantry,
	// empty actor), both count, the unrestricted group wins claimResultBetter
	// (0 < 1 unverified) and wants a citation tail, while the worker group's
	// pantry node suppresses the tail on the shared wire where block.
	c1 := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-ul1a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated, To: []string{"worker"}}, unit: "chats/synth-ul1b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")}},
	)
	r1 := ReadClaims(c1, ClaimsContext{ID: "synth-ul-1"})
	pantryUnknownActor := sessAt(Place{System: SystemPersona, Project: "project-pantry"}, "", now15)
	got1 := expectMatch(t, "counterexample 1 empty-actor pantry cites", r1, pantryUnknownActor, want{shown: true, cite: true})
	if got1.ActorUnverified || got1.PlaceUnverified {
		t.Fatalf("counterexample 1 winner must be verified, got %+v", got1)
	}
	w1 := FoldForWire(r1, nil, now15, true)
	foldNoViolation(t, "counterexample 1 clean fold", w1)
	if !reflect.DeepEqual(w1.Inexact, []string{FoldInexactActorPlace}) {
		t.Fatalf("counterexample 1 inexact = %v, want [%s]", w1.Inexact, FoldInexactActorPlace)
	}
	if WireCite(w1, pantryUnknownActor) {
		t.Fatal("counterexample 1 wire suppresses tail at pantry")
	}

	// Reverse case 1a: replace pantry with project-cellar not in the reading;
	// coupling cannot explain a bogus place, so FoldViolationCiteMismatch fires.
	bad1a := w1
	bad1a.Violations, bad1a.Inexact = nil, nil
	bad1a.Where.Places = []WirePlace{
		{Kind: WirePlaceProject, ID: "project-greenhouse", Name: "project-greenhouse"},
		{Kind: WirePlaceProject, ID: "project-cellar", Name: "project-cellar"},
	}
	claimsFoldSelfCheck(&bad1a, r1, nil, now15)
	if !hasReason(bad1a.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("counterexample 1 with bogus cellar node must fail: %v", bad1a.Violations)
	}

	// Reverse case 1b: drop greenhouse from wire places on the same shape.
	bad1b := w1
	bad1b.Violations, bad1b.Inexact = nil, nil
	bad1b.Where.Places = []WirePlace{
		{Kind: WirePlaceProject, ID: "project-pantry", Name: "project-pantry"},
	}
	claimsFoldSelfCheck(&bad1b, r1, nil, now15)
	if !hasReason(bad1b.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("counterexample 1 missing greenhouse node must fail: %v", bad1b.Violations)
	}

	// Counterexample 2: one global worker-only group plus one unstated group
	// observed at greenhouse. The fold emits where.mode=any (no tail), while
	// at (main conversation, empty actor) the unstated group wins (0 < 1
	// unverified) and wants a tail.
	c2 := buildClaims(t,
		obsSpec{key: entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, To: []string{"worker"}}, unit: "chats/synth-ul2a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()}},
		obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-ul2b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-greenhouse")}},
	)
	r2 := ReadClaims(c2, ClaimsContext{ID: "synth-ul-2"})
	mainUnknownActor := SessionFacts{Place: Place{System: SystemPersona}, MainConversation: true, Actor: "", Now: now15}
	got2 := expectMatch(t, "counterexample 2 empty-actor main cites", r2, mainUnknownActor, want{shown: true, cite: true})
	if got2.ActorUnverified || got2.PlaceUnverified {
		t.Fatalf("counterexample 2 winner must be verified, got %+v", got2)
	}
	w2 := FoldForWire(r2, nil, now15, true)
	foldNoViolation(t, "counterexample 2 clean fold", w2)
	if w2.Where.Mode != WireModeAny {
		t.Fatalf("counterexample 2 mode = %q, want %q", w2.Where.Mode, WireModeAny)
	}
	if !reflect.DeepEqual(w2.Inexact, []string{FoldInexactActorPlace}) {
		t.Fatalf("counterexample 2 inexact = %v, want [%s]", w2.Inexact, FoldInexactActorPlace)
	}
	if WireCite(w2, mainUnknownActor) {
		t.Fatal("counterexample 2 wire mode=any never cites")
	}

	// Reverse case 2: flip where.mode from any to unstated keeping only
	// greenhouse; worker sessions at main lose the unlimited no-tail rule.
	bad2 := w2
	bad2.Violations, bad2.Inexact = nil, nil
	bad2.Where = WireWhere{
		Mode:   WireModeUnstated,
		Places: []WirePlace{{Kind: WirePlaceProject, ID: "project-greenhouse", Name: "project-greenhouse"}},
	}
	claimsFoldSelfCheck(&bad2, r2, nil, now15)
	if !hasReason(bad2.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("counterexample 2 flipped from any to unstated must fail: %v", bad2.Violations)
	}

	// Pure place-dimension unverified loss must not be classified as
	// actor-place coupling (it stays in the fallback cite-differs bucket).
	sameActorApp := Applicability{Actor: ActorApplicability{Value: TriUnstated}}
	workerApp := Applicability{Actor: ActorApplicability{Value: TriLimited, LimitedTo: []ActorRole{ActorWorker}}}
	if claimSuppressIsActorPlaceCoupled(true, workerApp, MatchResult{Shown: true, PlaceUnverified: true}, true, claimActorKey(sameActorApp), MatchResult{Shown: true}) {
		t.Fatal("pure PlaceUnverified loss must not classify as FoldInexactActorPlace")
	}
	if !claimSuppressIsActorPlaceCoupled(true, workerApp, MatchResult{Shown: true, ActorUnverified: true}, true, claimActorKey(sameActorApp), MatchResult{Shown: true}) {
		t.Fatal("ActorUnverified loss with distinct actor key must classify as FoldInexactActorPlace")
	}
}

func TestFoldSelfCheckBareSeedIndependentOfProjection(t *testing.T) {
	// Genuine bare current-system seed origin has no representable wire node
	// and remains excused without violation.
	bareSeed := &entry.Entry{
		ID: "synth-bs-seed", Count: 1, Origin: entry.Seed,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Seed:   &entry.SeedInfo{Source: SystemPersona, ID: "synth-seed-bs"},
	}
	lc, err := entry.LegacyClaims(bareSeed, "")
	if err != nil {
		t.Fatal(err)
	}
	wSeed := FoldForWire(ReadClaims(lc, ClaimsContext{ID: bareSeed.ID, Seed: bareSeed.Seed}), nil, now15, true)
	foldNoViolation(t, "genuine bare seed", wSeed)
	if wSeed.Where.Mode != WireModeUnstated || len(wSeed.Where.Places) != 0 || !reflect.DeepEqual(wSeed.Inexact, []string{FoldInexactCiteDiffers}) {
		t.Fatalf("genuine bare seed: where=%+v inexact=%v", wSeed.Where, wSeed.Inexact)
	}

	// Inject a broken wireUsedNode that drops every used-at origin. The bare-
	// seed check inspects the reading's own place facts directly rather than
	// calling wireUsedNode, so concrete project/space/task and external origins
	// must all trigger FoldViolationCiteMismatch instead of being silently
	// excused, and a main-conversation root must not pass as unrepresentable.
	orig := wireUsedNodeFn
	wireUsedNodeFn = func(Place, map[string]bool) (WirePlace, bool) { return WirePlace{}, false }
	defer func() { wireUsedNodeFn = orig }()

	rMain := ReadClaims(buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "chats/synth-bs-main",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{mainRow()},
	}), ClaimsContext{ID: "synth-bs-main"})
	if claimLiveOriginsAllUnrepresentable(claimLiveGroups(rMain)) {
		t.Fatal("main conversation root origin must not be classified as unrepresentable")
	}

	cases := []struct {
		name string
		spec obsSpec
	}{
		{
			name: "concrete project origin",
			spec: obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-bs1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")}},
		},
		{
			name: "concrete space origin",
			spec: obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "chats/synth-bs2", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}}},
		},
		{
			name: "unlocated task origin",
			spec: obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "agents/synth-bs3", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "S3", Cls: string(entry.SessionCodingAgent), Ro: "user"}}},
		},
		{
			name: "external system origin",
			spec: obsSpec{key: entry.ClaimKey{Ss: entry.ClaimStated}, unit: "threads/synth-bs4", day: "2026-12-01", rows: []entry.ClaimCoord{{S: "legacy-platform", Ws: "project-greenhouse"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ReadClaims(buildClaims(t, tc.spec), ClaimsContext{ID: "synth-bs-broken"})
			w := FoldForWire(r, nil, now15, true)
			if len(w.Where.Places) != 0 {
				t.Fatalf("%s: broken projection expected empty places, got %+v", tc.name, w.Where.Places)
			}
			if !hasReason(w.Violations, FoldViolationCiteMismatch) {
				t.Fatalf("%s: broken projection must fail with %s, got violations=%v inexact=%v", tc.name, FoldViolationCiteMismatch, w.Violations, w.Inexact)
			}
		})
	}
}

func TestFoldSelfCheckTruncatedOver32StillCatchesUnrelatedCiteBugs(t *testing.T) {
	// Clean >32 unstated fold: 35 distinct projects truncate cleanly to 32
	// places with FoldInexactTooManyPlaces and zero violations.
	var specs []obsSpec
	for i := 0; i < 35; i++ {
		p := "project-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		specs = append(specs, obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "chats/synth-tr-" + p,
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{wsRow(p)},
		})
	}
	r35 := ReadClaims(buildClaims(t, specs...), ClaimsContext{ID: "synth-tr-35"})
	w35 := FoldForWire(r35, nil, now15, true)
	foldNoViolation(t, "clean 35-project unstated fold", w35)
	if w35.Where.Mode != WireModeUnstated || len(w35.Where.Places) != 32 || !reflect.DeepEqual(w35.Inexact, []string{FoldInexactTooManyPlaces}) {
		t.Fatalf("clean 35-project fold: mode=%s places=%d inexact=%v", w35.Where.Mode, len(w35.Where.Places), w35.Inexact)
	}

	// 1. Tampered full-cap slice with a duplicate node (still len 32, no
	// bogus place name): one kept project loses its node without genuine
	// truncation, so FoldViolationCiteMismatch must fire.
	dup := w35
	dup.Violations, dup.Inexact = nil, nil
	dup.Where.Places = append([]WirePlace{}, w35.Where.Places...)
	dup.Where.Places[0] = dup.Where.Places[1]
	claimsFoldSelfCheck(&dup, r35, nil, now15)
	if !hasReason(dup.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("duplicate-padded 32-place slice must fail with %s, got %v", FoldViolationCiteMismatch, dup.Violations)
	}

	// 2. Projection bug on a >32-place entry: an unlocated task origin maps to
	// an already-present project ("project-aa") instead of its task id. No
	// spurious place is introduced (so missing-cite checks see nothing wrong);
	// only the extra-cite check at the task session sees the error, and the
	// narrowed truncation check must still report FoldViolationCiteMismatch.
	taskSpecs := append([]obsSpec{}, specs[:34]...)
	taskSpecs = append(taskSpecs, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "agents/synth-tr-task",
		day:  "2026-12-10",
		rows: []entry.ClaimCoord{{S: "S3", Cls: string(entry.SessionCodingAgent), Ro: "user"}},
	})
	rTask35 := ReadClaims(buildClaims(t, taskSpecs...), ClaimsContext{ID: "synth-tr-task"})
	wBadTask := func() WireApplicability {
		orig := wireUsedNodeFn
		wireUsedNodeFn = func(p Place, mainRoots map[string]bool) (WirePlace, bool) {
			if p.Task == "agents/synth-tr-task" {
				return WirePlace{Kind: WirePlaceProject, ID: "project-aa", Name: "project-aa"}, true
			}
			return orig(p, mainRoots)
		}
		defer func() { wireUsedNodeFn = orig }()
		return FoldForWire(rTask35, nil, now15, true)
	}()
	if len(wBadTask.Where.Places) != 32 {
		t.Fatalf("mangled task under >32 truncation expected 32 places, got %d", len(wBadTask.Where.Places))
	}
	if !hasReason(wBadTask.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("mangled task id under >32 truncation must fail with %s, got violations=%v inexact=%v", FoldViolationCiteMismatch, wBadTask.Violations, wBadTask.Inexact)
	}

	// 3. 35 projects plus an unlimited group: flipping mode from any to
	// unstated with 32 valid project nodes is unrelated to truncation and must
	// still report FoldViolationCiteMismatch.
	specsWithAny := append([]obsSpec{}, specs...)
	specsWithAny = append(specsWithAny, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-tr-any",
		day:  "2026-12-10",
		rows: []entry.ClaimCoord{mainRow()},
	})
	rAny35 := ReadClaims(buildClaims(t, specsWithAny...), ClaimsContext{ID: "synth-tr-any"})
	wAny35 := FoldForWire(rAny35, nil, now15, true)
	foldNoViolation(t, "35 projects + unlimited clean fold", wAny35)
	if wAny35.Where.Mode != WireModeAny {
		t.Fatalf("35 projects + unlimited mode = %q, want %q", wAny35.Where.Mode, WireModeAny)
	}
	badAny := wAny35
	badAny.Violations, badAny.Inexact = nil, nil
	badAny.Where = WireWhere{
		Mode:   WireModeUnstated,
		Places: append([]WirePlace{}, w35.Where.Places...),
	}
	claimsFoldSelfCheck(&badAny, rAny35, nil, now15)
	if !hasReason(badAny.Violations, FoldViolationCiteMismatch) {
		t.Fatalf("unlimited group flipped to truncated unstated must fail with %s, got %v", FoldViolationCiteMismatch, badAny.Violations)
	}
}

func TestFoldSidecarMetadataAndWireJSONUnchanged(t *testing.T) {
	c := buildClaims(t, indirectAt("project-alpha", "chats/synth-sc1", "2026-12-01"))
	placeEvent := func(id string, typ ApplicabilityCorrectionType, p Place) ApplicabilityCorrection {
		cp := p
		return ApplicabilityCorrection{ID: id, At: "2026-12-02T00:00:00Z", Type: typ, Place: &cp}
	}

	// 1. Mixed user-grade and reading-grade exclusions + reincluded nodes,
	// plus wire JSON byte-identity check (sidecars never serialized).
	mixedCorr := []ClaimsCorrection{
		{Event: placeEvent("u-ex-garden", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden"})},
		{Event: placeEvent("u-re-greenhouse", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-garden", Project: "project-greenhouse"})},
		{Event: placeEvent("r-ex-kitchen", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-kitchen"}), Reading: true},
		{Event: placeEvent("r-re-pantry", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-kitchen", Project: "project-pantry"}), Reading: true},
	}
	wMixed := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-mixed", Corrections: mixedCorr}), mixedCorr, now15, true)
	foldNoViolation(t, "mixed sidecar fold", wMixed)

	gardenNode := WirePlace{Kind: WirePlaceSpace, ID: "space-garden", Name: "space-garden"}
	kitchenNode := WirePlace{Kind: WirePlaceSpace, ID: "space-kitchen", Name: "space-kitchen"}
	greenhouseNode := WirePlace{Kind: WirePlaceProject, ID: "project-greenhouse", Name: "project-greenhouse"}
	pantryNode := WirePlace{Kind: WirePlaceProject, ID: "project-pantry", Name: "project-pantry"}

	if !reflect.DeepEqual(wMixed.Where.Excluded, []WirePlace{gardenNode, kitchenNode}) {
		t.Fatalf("mixed Where.Excluded = %+v", wMixed.Where.Excluded)
	}
	if !reflect.DeepEqual(wMixed.ReadingExcluded, []WirePlace{kitchenNode}) {
		t.Fatalf("mixed ReadingExcluded = %+v, want [%+v]", wMixed.ReadingExcluded, kitchenNode)
	}
	if !reflect.DeepEqual(wMixed.Where.Reincluded, []WirePlace{greenhouseNode, pantryNode}) {
		t.Fatalf("mixed Where.Reincluded = %+v", wMixed.Where.Reincluded)
	}
	if !reflect.DeepEqual(wMixed.ReadingReincluded, []WirePlace{pantryNode}) {
		t.Fatalf("mixed ReadingReincluded = %+v, want [%+v]", wMixed.ReadingReincluded, pantryNode)
	}
	wantMixedParents := []WireReincludeParent{
		{Node: greenhouseNode, Excluded: []WirePlace{gardenNode}},
		{Node: pantryNode, Excluded: []WirePlace{kitchenNode}},
	}
	if !reflect.DeepEqual(wMixed.ReincludedParents, wantMixedParents) {
		t.Fatalf("mixed ReincludedParents = %+v, want %+v", wMixed.ReincludedParents, wantMixedParents)
	}

	rawWithSidecars, err := json.Marshal(wMixed)
	if err != nil {
		t.Fatalf("marshal wMixed: %v", err)
	}
	stripped := wMixed
	stripped.ReadingExcluded = nil
	stripped.ReadingReincluded = nil
	stripped.ReincludedParents = nil
	rawWithoutSidecars, err := json.Marshal(stripped)
	if err != nil {
		t.Fatalf("marshal stripped: %v", err)
	}
	if string(rawWithSidecars) != string(rawWithoutSidecars) {
		t.Fatalf("sidecar fields must not alter wire JSON:\nwith:    %s\nwithout: %s", rawWithSidecars, rawWithoutSidecars)
	}
	var topKeys map[string]json.RawMessage
	if err := json.Unmarshal(rawWithSidecars, &topKeys); err != nil {
		t.Fatalf("unmarshal top keys: %v", err)
	}
	if len(topKeys) != 3 || topKeys["where"] == nil || topKeys["who"] == nil || topKeys["when"] == nil {
		t.Fatalf("wire JSON top keys = %v, want only where/who/when", topKeys)
	}

	// 2. Single reincluded node reopening two parent exclusions (space + project).
	multiParentCorr := []ClaimsCorrection{
		{Event: placeEvent("u-ex-sp", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden"})},
		{Event: placeEvent("u-ex-pr", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden", Project: "project-greenhouse"})},
		{Event: placeEvent("u-re-tk", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-garden", Project: "project-greenhouse", Task: "agents/synth-t1"})},
	}
	wMulti := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-multi", Corrections: multiParentCorr}), multiParentCorr, now15, true)
	foldNoViolation(t, "multi-parent reincluded", wMulti)
	taskNode := WirePlace{Kind: WirePlaceTask, ID: "agents/synth-t1", Name: "agents/synth-t1"}
	if len(wMulti.ReadingExcluded) != 0 || len(wMulti.ReadingReincluded) != 0 {
		t.Fatalf("all-user fold must have empty reading sidecars: excl=%+v reinc=%+v", wMulti.ReadingExcluded, wMulti.ReadingReincluded)
	}
	wantMultiParents := []WireReincludeParent{
		{Node: taskNode, Excluded: []WirePlace{gardenNode, greenhouseNode}},
	}
	if !reflect.DeepEqual(wMulti.ReincludedParents, wantMultiParents) {
		t.Fatalf("multi-parent ReincludedParents = %+v, want %+v", wMulti.ReincludedParents, wantMultiParents)
	}

	// 3. Over-32 exclusions dropping reading-grade first keeps all three
	// sidecar fields mutually consistent with surviving Where.Excluded and
	// Where.Reincluded: dropped reading exclusions disappear from
	// ReadingExcluded and ReincludedParents, orphaned reincluded children
	// disappear from Where.Reincluded/ReadingReincluded/ReincludedParents, and
	// surviving children retain only surviving parents.
	var capCorr []ClaimsCorrection
	capCorr = append(capCorr,
		ClaimsCorrection{Event: placeEvent("u-ex-garden", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden"})},
		ClaimsCorrection{Event: placeEvent("u-re-shared", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-garden", Project: "project-z-drop1", Task: "agents/synth-shared"})},
	)
	for i := 1; i <= 29; i++ {
		capCorr = append(capCorr, ClaimsCorrection{Event: notHere(fmtID("u", i), fmtID("project-u", i))})
	}
	// Four reading exclusions (total 34 > 32): the two space nodes survive,
	// while the two finer project nodes are dropped.
	capCorr = append(capCorr,
		ClaimsCorrection{Event: placeEvent("r-ex-kitchen", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-kitchen"}), Reading: true},
		ClaimsCorrection{Event: placeEvent("r-re-pantry", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-kitchen", Project: "project-pantry"}), Reading: true},
		ClaimsCorrection{Event: placeEvent("r-ex-meadow", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-meadow"}), Reading: true},
		ClaimsCorrection{Event: placeEvent("r-ex-drop1", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden", Project: "project-z-drop1"}), Reading: true},
		ClaimsCorrection{Event: placeEvent("r-ex-drop2", ApplicabilityNotHere, Place{System: SystemPersona, Project: "project-z-drop2"}), Reading: true},
		ClaimsCorrection{Event: placeEvent("r-re-orphan", ApplicabilityHereToo, Place{System: SystemPersona, Project: "project-z-drop2", Task: "agents/synth-orphan"}), Reading: true},
	)
	wCap := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-cap", Corrections: capCorr}), capCorr, now15, true)
	foldNoViolation(t, "over-32 sidecar consistency", wCap)
	if wCap.NoSend || len(wCap.Where.Excluded) != 32 || !hasReason(wCap.Inexact, FoldInexactTooManyExcluded) {
		t.Fatalf("over-32 cap: nosend=%v excluded=%d inexact=%v", wCap.NoSend, len(wCap.Where.Excluded), wCap.Inexact)
	}
	meadowNode := WirePlace{Kind: WirePlaceSpace, ID: "space-meadow", Name: "space-meadow"}
	sharedNode := WirePlace{Kind: WirePlaceTask, ID: "agents/synth-shared", Name: "agents/synth-shared"}
	if !reflect.DeepEqual(wCap.ReadingExcluded, []WirePlace{kitchenNode, meadowNode}) {
		t.Fatalf("over-32 ReadingExcluded = %+v, want [%+v, %+v]", wCap.ReadingExcluded, kitchenNode, meadowNode)
	}
	if !reflect.DeepEqual(wCap.Where.Reincluded, []WirePlace{pantryNode, sharedNode}) {
		t.Fatalf("over-32 Where.Reincluded = %+v, want [%+v, %+v]", wCap.Where.Reincluded, pantryNode, sharedNode)
	}
	if !reflect.DeepEqual(wCap.ReadingReincluded, []WirePlace{pantryNode}) {
		t.Fatalf("over-32 ReadingReincluded = %+v, want [%+v]", wCap.ReadingReincluded, pantryNode)
	}
	wantCapParents := []WireReincludeParent{
		{Node: pantryNode, Excluded: []WirePlace{kitchenNode}},
		{Node: sharedNode, Excluded: []WirePlace{gardenNode}},
	}
	if !reflect.DeepEqual(wCap.ReincludedParents, wantCapParents) {
		t.Fatalf("over-32 ReincludedParents = %+v, want %+v", wCap.ReincludedParents, wantCapParents)
	}

	// 4. When both a user exclusion and a reading exclusion project onto the
	// same wire node (same-name project in two spaces), the wire node stays
	// user-grade and is omitted from ReadingExcluded.
	sameNodeCorr := []ClaimsCorrection{
		{Event: placeEvent("u-ex-pantry", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden", Project: "project-pantry"})},
		{Event: placeEvent("r-ex-pantry", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-kitchen", Project: "project-pantry"}), Reading: true},
	}
	wSame := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-same", Corrections: sameNodeCorr}), sameNodeCorr, now15, true)
	foldNoViolation(t, "user+reading same wire node", wSame)
	if !reflect.DeepEqual(wSame.Where.Excluded, []WirePlace{pantryNode}) {
		t.Fatalf("same wire node Excluded = %+v, want [%+v]", wSame.Where.Excluded, pantryNode)
	}
	if len(wSame.ReadingExcluded) != 0 {
		t.Fatalf("wire node backed by user exclusion must not appear in ReadingExcluded: %+v", wSame.ReadingExcluded)
	}

	// 5. Combo: same wire node backed by both user and reading exclusions when
	// total distinct exclusions exceed 32. The shared node ("project-z-shared")
	// sorts after the pure reading exclusions so it would be cut first if
	// misclassified as reading-grade; it must survive as user-grade while the
	// finest pure reading node ("project-r02") is dropped.
	var sameOver32 []ClaimsCorrection
	for i := 1; i <= 30; i++ {
		sameOver32 = append(sameOver32, ClaimsCorrection{Event: notHere(fmtID("su", i), fmtID("project-u", i))})
	}
	sameOver32 = append(sameOver32,
		ClaimsCorrection{Event: placeEvent("su-shared", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden", Project: "project-z-shared"})},
		ClaimsCorrection{Event: placeEvent("sr-shared", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-kitchen", Project: "project-z-shared"}), Reading: true},
		ClaimsCorrection{Event: notHere("sr-01", "project-r01"), Reading: true},
		ClaimsCorrection{Event: notHere("sr-02", "project-r02"), Reading: true},
	)
	wSameOver32 := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-same32", Corrections: sameOver32}), sameOver32, now15, true)
	foldNoViolation(t, "user+reading same node over 32", wSameOver32)
	if wSameOver32.NoSend || len(wSameOver32.Where.Excluded) != 32 || !hasReason(wSameOver32.Inexact, FoldInexactTooManyExcluded) {
		t.Fatalf("user+reading over 32: nosend=%v excluded=%d inexact=%v", wSameOver32.NoSend, len(wSameOver32.Where.Excluded), wSameOver32.Inexact)
	}
	sharedProjNode := WirePlace{Kind: WirePlaceProject, ID: "project-z-shared", Name: "project-z-shared"}
	r01Node := WirePlace{Kind: WirePlaceProject, ID: "project-r01", Name: "project-r01"}
	r02Node := WirePlace{Kind: WirePlaceProject, ID: "project-r02", Name: "project-r02"}
	foundShared, foundR02 := false, false
	for _, x := range wSameOver32.Where.Excluded {
		if x == sharedProjNode {
			foundShared = true
		}
		if x == r02Node {
			foundR02 = true
		}
	}
	if !foundShared || foundR02 {
		t.Fatalf("shared user+reading node must survive over-32 cap and drop pure reading node instead: foundShared=%v foundR02=%v", foundShared, foundR02)
	}
	if !reflect.DeepEqual(wSameOver32.ReadingExcluded, []WirePlace{r01Node}) {
		t.Fatalf("user+reading over 32 ReadingExcluded = %+v, want [%+v]", wSameOver32.ReadingExcluded, r01Node)
	}
	if WireMatch(wSameOver32, sessAt(Place{System: SystemPersona, Space: "space-garden", Project: "project-z-shared"}, ActorWorker, now15)) {
		t.Fatal("wire must still exclude shared user+reading node under over-32 cap")
	}

	// 6. Case-differing reincluded nodes under two spaces whose sorted excl
	// order reverses addExcl insertion order keep the Name from re consistently
	// across Where.Reincluded and ReincludedParents.
	caseCorr := []ClaimsCorrection{
		{Event: placeEvent("u-ex-meadow", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-meadow"})},
		{Event: placeEvent("u-re-mixed", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-meadow", Project: "Project-Mixed"})},
		{Event: placeEvent("r-ex-garden", ApplicabilityNotHere, Place{System: SystemPersona, Space: "space-garden"}), Reading: true},
		{Event: placeEvent("r-re-mixed", ApplicabilityHereToo, Place{System: SystemPersona, Space: "space-garden", Project: "project-mixed"}), Reading: true},
	}
	wCase := FoldForWire(ReadClaims(c, ClaimsContext{ID: "synth-sc-case", Corrections: caseCorr}), caseCorr, now15, true)
	foldNoViolation(t, "case-differing reincluded name", wCase)
	mixedNode := WirePlace{Kind: WirePlaceProject, ID: "project-mixed", Name: "Project-Mixed"}
	if !reflect.DeepEqual(wCase.Where.Reincluded, []WirePlace{mixedNode}) {
		t.Fatalf("case-differing Where.Reincluded = %+v, want [%+v]", wCase.Where.Reincluded, mixedNode)
	}
	if len(wCase.ReadingReincluded) != 0 {
		t.Fatalf("user-backed mixed reincluded node must not appear in ReadingReincluded: %+v", wCase.ReadingReincluded)
	}
	wantCaseParents := []WireReincludeParent{
		{Node: mixedNode, Excluded: []WirePlace{gardenNode, meadowNode}},
	}
	if !reflect.DeepEqual(wCase.ReincludedParents, wantCaseParents) {
		t.Fatalf("case-differing ReincludedParents = %+v, want %+v", wCase.ReincludedParents, wantCaseParents)
	}
}

func TestClaimsMainSpaceExclusionKeepsNonMainProjectSession(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-main-proj",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{mainRow()},
	})
	exclMain := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID:    "u-ex-main-space",
		At:    "2026-12-02T00:00:00Z",
		Type:  ApplicabilityNotHere,
		Place: &Place{System: SystemPersona, Space: "main"},
	}}}
	r := ReadClaims(c, ClaimsContext{ID: "synth-main-ex", Corrections: exclMain})
	w := FoldForWire(r, exclMain, now15, true)
	foldNoViolation(t, "main-space exclusion with non-main project session", w)

	mainSess := sessMain(now15)
	expectMatch(t, "main conversation hidden by main-space exclusion", r, mainSess, want{shown: false})
	if WireMatch(w, mainSess) {
		t.Fatal("wire must hide entry in main conversation when main space is excluded")
	}

	// A non-main project-bound session with empty Space, its project slug,
	// its task id, and MainConversation=false: main-space exclusion must not
	// hide it on either per-group or wire match.
	projSess := SessionFacts{
		Place:            Place{System: SystemPersona, Space: "", Project: "project-greenhouse", Task: "chats/synth-proj-1"},
		MainConversation: false,
		Actor:            ActorLeader,
		Now:              now15,
	}
	expectMatch(t, "non-main project session still carried", r, projSess, want{shown: true, cite: false})
	if !WireMatch(w, projSess) {
		t.Fatal("wire must still carry entry in non-main project session when only main space is excluded")
	}
}

// TestFoldLegacyEntriesWithoutCorrectionsMatchBaselineJSON pins the exact
// serialized wire JSON, NoSend, Violations, and Inexact outputs for legacy
// entries (no stored Claims, no corrections) against baseline semantics.
// Every wantJSON and wantInexact expectation is hand-written.
func TestFoldLegacyEntriesWithoutCorrectionsMatchBaselineJSON(t *testing.T) {
	cases := []struct {
		name        string
		entry       *entry.Entry
		wantJSON    string
		wantInexact []string
	}{
		{
			name: "main_conversation_origin",
			entry: &entry.Entry{
				ID: "synth-leg-main", Count: 1, Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-main-1", Day: "2026-12-01",
					SessionClass: entry.SessionDirectHuman, Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"unstated","places":[{"kind":"system","id":"persona"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "project_origin",
			entry: &entry.Entry{
				ID: "synth-leg-proj", Count: 1, Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-proj-1", Day: "2026-12-01",
					Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"unstated","places":[{"kind":"project","id":"project-greenhouse","name":"project-greenhouse"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "project_origin_in_space",
			entry: &entry.Entry{
				ID: "synth-leg-sp-proj", Count: 1, Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-sp-1", Day: "2026-12-01",
					Space: "space-garden", Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user",
				}},
			},
			wantJSON: `{"where":{"mode":"unstated","places":[{"kind":"project","id":"project-greenhouse","name":"project-greenhouse"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			// Intentionally added vs baseline: the wire JSON is unchanged, and
			// the citation self-check now reports cite_node_without_space
			// because a wire project provenance node drops its space coordinate
			// (distinct from same_name_project_in_two_spaces, which is reserved
			// for two-space readings or carry/hide widening).
			wantInexact: []string{FoldInexactCiteNodeWithoutSpace},
		},
		{
			name: "unlocated_agent_origin",
			entry: &entry.Entry{
				ID: "synth-leg-agent", Count: 1, Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: "S3", Ref: "agents/synth-leg-agent-1", Day: "2026-12-01",
					SessionClass: entry.SessionCodingAgent, Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"unstated","places":[{"kind":"task","id":"agents/synth-leg-agent-1","name":"agents/synth-leg-agent-1"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "external_system_origin",
			entry: &entry.Entry{
				ID: "synth-leg-ext", Count: 1, Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: "legacy-platform", Ref: "threads/synth-leg-ext-1", Day: "2026-12-01",
					Workspace: "project-orchard", Role: "user",
				}},
			},
			wantJSON: `{"where":{"mode":"unstated","places":[{"kind":"system","id":"legacy-platform"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			// Intentionally added vs baseline: the wire JSON is unchanged (system
			// node only), and foldWhere plus the citation self-check now record
			// external_system_widened_inside because projecting an external origin
			// with inner coordinates to the whole system suppresses tails across
			// the rest of that external system.
			wantInexact: []string{FoldInexactExternalInner},
		},
		{
			name: "bare_seed",
			entry: &entry.Entry{
				ID: "synth-leg-seed", Count: 1, Origin: entry.Seed,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Seed:   &entry.SeedInfo{Source: SystemPersona, ID: "synth-leg-seed-1"},
			},
			wantJSON: `{"where":{"mode":"unstated"},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			// Intentionally added vs baseline: the wire JSON is unchanged (no
			// representable wire place node, so places is omitted), and the new
			// citation self-check records fold_cite_differs_at_some_session
			// because empty places emits no wire tail while the reading wants one.
			wantInexact: []string{FoldInexactCiteDiffers},
		},
		{
			name: "global_scope_channel",
			entry: &entry.Entry{
				ID: "synth-leg-global", Count: 1, Origin: entry.SelfReport,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAbout, Ref: "about/synth-leg-global-1", Day: "2026-12-01",
					Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"any"},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "global_scope_legacy_default",
			entry: &entry.Entry{
				ID: "synth-leg-global-def", Count: 1, Origin: entry.Behavior,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-gdef-1", Day: "2026-12-01",
					Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"unstated","places":[{"kind":"project","id":"project-greenhouse","name":"project-greenhouse"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "project_scope",
			entry: &entry.Entry{
				ID: "synth-leg-pscope", Count: 1, Origin: entry.Behavior,
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "Project-Pantry"}},
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-ps-1", Day: "2026-12-01",
					Workspace: "project-pantry", SessionClass: entry.SessionDirectHuman, Role: "user",
				}},
			},
			wantJSON:    `{"where":{"mode":"limited","places":[{"kind":"project","id":"project-pantry","name":"Project-Pantry"}]},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
		{
			name: "person_fact",
			entry: &entry.Entry{
				ID: "synth-leg-person", Count: 1, Origin: entry.Behavior,
				Facet:  entry.Persona,
				Type:   "role",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-greenhouse"}},
				Evidence: []entry.Evidence{{
					Source: "S1", Ref: "chats/synth-leg-pf-1", Day: "2026-12-01",
					Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman,
					Who: entry.WhoSelf, Role: "user", Quote: "synth-quote",
				}},
			},
			wantJSON:    `{"where":{"mode":"any"},"who":{"mode":"unstated"},"when":{"mode":"unstated"}}`,
			wantInexact: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ReadEntryClaims(tc.entry, nil, entry.ClaimBirthChannel(tc.entry), ClaimsContext{
				ID:   tc.entry.ID,
				Seed: tc.entry.Seed,
			})
			if r.Fallback != entry.ClaimsUnreadableAbsent {
				t.Fatalf("%s: expected legacy fallback %q, got %q", tc.name, entry.ClaimsUnreadableAbsent, r.Fallback)
			}
			for _, hubReinc := range []bool{false, true} {
				w := FoldForWire(r, nil, now15, hubReinc)
				raw, err := json.Marshal(w)
				if err != nil {
					t.Fatalf("%s (hubReinc=%v): marshal: %v", tc.name, hubReinc, err)
				}
				if string(raw) != tc.wantJSON {
					t.Fatalf("%s (hubReinc=%v): wire JSON mismatch\ngot:  %s\nwant: %s", tc.name, hubReinc, raw, tc.wantJSON)
				}
				if w.NoSend {
					t.Fatalf("%s (hubReinc=%v): NoSend = true, want false", tc.name, hubReinc)
				}
				if w.NoSendReason != "" {
					t.Fatalf("%s (hubReinc=%v): NoSendReason = %q, want empty", tc.name, hubReinc, w.NoSendReason)
				}
				if len(w.Violations) != 0 {
					t.Fatalf("%s (hubReinc=%v): Violations = %v, want empty", tc.name, hubReinc, w.Violations)
				}
				if !reflect.DeepEqual(w.Inexact, tc.wantInexact) {
					t.Fatalf("%s (hubReinc=%v): Inexact = %v, want %v", tc.name, hubReinc, w.Inexact, tc.wantInexact)
				}
			}
		})
	}
}

// TestFoldCiteNodeWithoutSpaceDistinctFromSameNameProject pins that
// FoldInexactCiteNodeWithoutSpace (unstated provenance node omits space) and
// FoldInexactSameNameProject (two spaces share one project name in the reading,
// or carry/hide widening across spaces) are recorded independently without
// conflating single-space unstated entries into same_name_project_in_two_spaces.
func TestFoldCiteNodeWithoutSpaceDistinctFromSameNameProject(t *testing.T) {
	// 1. Single-space unstated origin: records ONLY cite_node_without_space.
	cSingleUnstated := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "chats/synth-sp-u1", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	})
	wSingleUnstated := FoldForWire(ReadClaims(cSingleUnstated, ClaimsContext{ID: "synth-sp-u1"}), nil, now15, true)
	foldNoViolation(t, "single-space unstated origin", wSingleUnstated)
	if wSingleUnstated.NoSend || !reflect.DeepEqual(wSingleUnstated.Inexact, []string{FoldInexactCiteNodeWithoutSpace}) {
		t.Fatalf("single-space unstated: nosend=%v inexact=%v, want [%s]", wSingleUnstated.NoSend, wSingleUnstated.Inexact, FoldInexactCiteNodeWithoutSpace)
	}

	// 2. Two spaces sharing one project name on a limited entry: records ONLY
	// same_name_project_in_two_spaces (never cite_node_without_space).
	cTwoSpacesLimited := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject},
			unit: "chats/synth-sp-l1", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject},
			unit: "chats/synth-sp-l2", day: "2026-12-02",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-kitchen", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	)
	wTwoSpacesLimited := FoldForWire(ReadClaims(cTwoSpacesLimited, ClaimsContext{ID: "synth-sp-l"}), nil, now15, true)
	foldNoViolation(t, "two-space limited same project", wTwoSpacesLimited)
	if wTwoSpacesLimited.NoSend || wTwoSpacesLimited.Where.Mode != WireModeLimited || !reflect.DeepEqual(wTwoSpacesLimited.Inexact, []string{FoldInexactSameNameProject}) {
		t.Fatalf("two-space limited: nosend=%v mode=%s inexact=%v, want [%s]", wTwoSpacesLimited.NoSend, wTwoSpacesLimited.Where.Mode, wTwoSpacesLimited.Inexact, FoldInexactSameNameProject)
	}

	// 3. Single-space limited entry (baseline carry/hide widening across
	// spaces): records ONLY same_name_project_in_two_spaces.
	cSingleLimited := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, R: entry.ReachProject},
		unit: "chats/synth-sp-l3", day: "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	})
	wSingleLimited := FoldForWire(ReadClaims(cSingleLimited, ClaimsContext{ID: "synth-sp-l3"}), nil, now15, true)
	foldNoViolation(t, "single-space limited", wSingleLimited)
	if wSingleLimited.NoSend || wSingleLimited.Where.Mode != WireModeLimited || !reflect.DeepEqual(wSingleLimited.Inexact, []string{FoldInexactSameNameProject}) {
		t.Fatalf("single-space limited: nosend=%v mode=%s inexact=%v, want [%s]", wSingleLimited.NoSend, wSingleLimited.Where.Mode, wSingleLimited.Inexact, FoldInexactSameNameProject)
	}

	// 4. Two spaces sharing one project name on an unstated entry: genuinely
	// triggers both reasons independently.
	cTwoSpacesUnstated := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "chats/synth-sp-u2", day: "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-garden", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "chats/synth-sp-u3", day: "2026-12-02",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-kitchen", Ws: "project-greenhouse", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		},
	)
	wTwoSpacesUnstated := FoldForWire(ReadClaims(cTwoSpacesUnstated, ClaimsContext{ID: "synth-sp-u2"}), nil, now15, true)
	foldNoViolation(t, "two-space unstated same project", wTwoSpacesUnstated)
	wantBoth := []string{FoldInexactCiteNodeWithoutSpace, FoldInexactSameNameProject}
	if wTwoSpacesUnstated.NoSend || !reflect.DeepEqual(wTwoSpacesUnstated.Inexact, wantBoth) {
		t.Fatalf("two-space unstated: nosend=%v inexact=%v, want %v", wTwoSpacesUnstated.NoSend, wTwoSpacesUnstated.Inexact, wantBoth)
	}
}

func TestReadClaimsMembersNoGroupPrecedenceAndUnstatedFlow(t *testing.T) {
	mainSess := sessMain(now15)

	// 1. All members user-rejected -> empty + NoGroupUserRejected; MatchClaims
	// returns HideUserRejected (never HidePlaceMismatch); FoldForWire blocks.
	rRej := ReadClaimsMembers([]ClaimsMember{
		{ID: "synth-rej-1", Dead: true, DeadCause: DeadCauseUserRejected},
		{ID: "synth-rej-2", Dead: true, DeadCause: DeadCauseUserRejected},
	}, ClaimsContext{ID: "synth-nogroup-rej"})
	if rRej.NoGroupReason != NoGroupUserRejected || len(rRej.Groups) != 0 {
		t.Fatalf("user_rejected reading: reason=%q groups=%d", rRej.NoGroupReason, len(rRej.Groups))
	}
	mRej := MatchClaims(rRej, mainSess)
	if mRej.Shown || mRej.Reason != HideUserRejected || mRej.Reason == HidePlaceMismatch {
		t.Fatalf("MatchClaims(user_rejected) = %+v, want Shown=false Reason=HideUserRejected", mRej)
	}
	wRej := FoldForWire(rRej, nil, now15, true)
	if !wRej.NoSend || wRej.NoSendReason != NoGroupUserRejected {
		t.Fatalf("FoldForWire(user_rejected) = (NoSend=%v Reason=%q), want true/%q", wRej.NoSend, wRej.NoSendReason, NoGroupUserRejected)
	}
	if exp, notYet := ClaimsAllExpired(rRej, nil, now15); exp || notYet {
		t.Fatalf("ClaimsAllExpired(user_rejected) = (%v, %v), want (false, false)", exp, notYet)
	}
	if blocked, reason := ExportPrecheckReading(rRej, nil, now15); !blocked || reason != NoGroupUserRejected {
		t.Fatalf("ExportPrecheckReading(user_rejected) = (%v, %q), want (true, %q)", blocked, reason, NoGroupUserRejected)
	}

	// 2. All dead members expired -> empty + NoGroupExpired; ClaimsAllExpired=(true,false).
	rExp := ReadClaimsMembers([]ClaimsMember{
		{ID: "synth-exp-1", Dead: true, DeadCause: DeadCauseExpired},
		{ID: "synth-exp-2", Dead: true, DeadCause: DeadCauseExpired},
	}, ClaimsContext{ID: "synth-nogroup-exp"})
	if rExp.NoGroupReason != NoGroupExpired || len(rExp.Groups) != 0 {
		t.Fatalf("expired reading: reason=%q groups=%d", rExp.NoGroupReason, len(rExp.Groups))
	}
	mExp := MatchClaims(rExp, mainSess)
	if mExp.Shown || mExp.Reason != HideExpired {
		t.Fatalf("MatchClaims(expired) = %+v, want Shown=false Reason=HideExpired", mExp)
	}
	wExp := FoldForWire(rExp, nil, now15, true)
	if !wExp.NoSend || wExp.NoSendReason != NoGroupExpired {
		t.Fatalf("FoldForWire(expired) = (NoSend=%v Reason=%q), want true/%q", wExp.NoSend, wExp.NoSendReason, NoGroupExpired)
	}
	if exp, notYet := ClaimsAllExpired(rExp, nil, now15); !exp || notYet {
		t.Fatalf("ClaimsAllExpired(expired) = (%v, %v), want (true, false)", exp, notYet)
	}
	if blocked, reason := ExportPrecheckReading(rExp, nil, now15); !blocked || reason != string(HideExpired) {
		t.Fatalf("ExportPrecheckReading(expired) = (%v, %q), want (true, %q)", blocked, reason, HideExpired)
	}

	// 3. Mixed dead causes: user_rejected strictly beats expired.
	rMixed := ReadClaimsMembers([]ClaimsMember{
		{ID: "synth-mix-exp", Dead: true, DeadCause: DeadCauseExpired},
		{ID: "synth-mix-rej", Dead: true, DeadCause: DeadCauseUserRejected},
	}, ClaimsContext{ID: "synth-nogroup-mixed"})
	if rMixed.NoGroupReason != NoGroupUserRejected || len(rMixed.Groups) != 0 {
		t.Fatalf("mixed dead reading: reason=%q groups=%d, want NoGroupUserRejected/0", rMixed.NoGroupReason, len(rMixed.Groups))
	}

	// 4. Live leaf with empty structured claims -> NoGroupUnstated with 1
	// synthesized TriUnstated group; MatchClaims Shown=true, ClaimsAllExpired=(false,false),
	// FoldForWire emits WireModeUnstated, ExportPrecheckReading allows.
	emptyStore := entry.NewClaims()
	emptyStore.SetSeen(nil)
	liveNoClaims := &entry.Entry{
		ID: "synth-live-empty", Status: entry.Stable, Grain: entry.Action,
		Origin: entry.Behavior, Claims: emptyStore,
	}
	rUnstated := ReadEntryClaims(liveNoClaims, liveNoClaims.Claims, "", ClaimsContext{ID: liveNoClaims.ID})
	if rUnstated.NoGroupReason != NoGroupUnstated || len(rUnstated.Groups) != 1 || rUnstated.Groups[0].App.Place.Value != TriUnstated {
		t.Fatalf("live empty claims: reason=%q groups=%+v, want NoGroupUnstated/1 TriUnstated", rUnstated.NoGroupReason, rUnstated.Groups)
	}
	mUnstated := MatchClaims(rUnstated, mainSess)
	if !mUnstated.Shown {
		t.Fatalf("MatchClaims(NoGroupUnstated, main) = %+v, want Shown=true", mUnstated)
	}
	if exp, notYet := ClaimsAllExpired(rUnstated, nil, now15); exp || notYet {
		t.Fatalf("ClaimsAllExpired(NoGroupUnstated) = (%v, %v), want (false, false)", exp, notYet)
	}
	wUnstated := FoldForWire(rUnstated, nil, now15, true)
	foldNoViolation(t, "synthesized unstated", wUnstated)
	if wUnstated.NoSend || wUnstated.Where.Mode != WireModeUnstated {
		t.Fatalf("FoldForWire(NoGroupUnstated) = (NoSend=%v Where=%+v), want NoSend=false unstated", wUnstated.NoSend, wUnstated.Where)
	}
	if blocked, reason := ExportPrecheckReading(rUnstated, nil, now15); blocked || reason != "" {
		t.Fatalf("ExportPrecheckReading(NoGroupUnstated) = (%v, %q), want (false, empty)", blocked, reason)
	}

	// 5. Path-scoped cycle detection in collectMembers terminates cleanly.
	cyclic := []ClaimsMember{{
		ID: "synth-cyc-a",
		Members: []ClaimsMember{{
			ID: "synth-cyc-b",
			Members: []ClaimsMember{{
				ID: "synth-cyc-a",
			}},
		}},
	}}
	rCyc := ReadClaimsMembers(cyclic, ClaimsContext{ID: "synth-cyc"})
	if rCyc.NoGroupReason != NoGroupUnstated || len(rCyc.Groups) != 1 {
		t.Fatalf("cyclic live containers without leaf: reason=%q groups=%d", rCyc.NoGroupReason, len(rCyc.Groups))
	}
}
