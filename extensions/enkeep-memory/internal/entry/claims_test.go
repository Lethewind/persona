package entry

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The expected values in this file are written by hand from the claims v1
// format rules; the golden ids in testdata/claims are computed independently
// (see the "how" field there). Nothing is recorded from the implementation.

type claimsGoldenFile struct {
	Keys []struct {
		Name      string   `json:"name"`
		Day       string   `json:"day"`
		Key       ClaimKey `json:"key"`
		Sit       string   `json:"sit"`
		Exc       string   `json:"exc"`
		Canonical string   `json:"canonical"`
		ID        string   `json:"id"`
		Names     []string `json:"names"`
		// TodoHex, when set, replaces key.t.todo with these raw bytes, so a
		// sample can hold a byte that is not valid UTF-8.
		TodoHex string `json:"todo_hex"`
	} `json:"keys"`
	Conds []struct {
		Sit string `json:"sit"`
		Exc string `json:"exc"`
		C   string `json:"c"`
	} `json:"conds"`
	Seen []struct {
		Evidence []Evidence `json:"evidence"`
		Seen     string     `json:"seen"`
	} `json:"seen"`
}

func loadClaimsGolden(t *testing.T) claimsGoldenFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claims", "key_ids.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var g claimsGoldenFile
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	if len(g.Keys) < 9 {
		t.Fatalf("golden needs at least 5 key samples, has %d", len(g.Keys))
	}
	return g
}

func TestClaimKeyGolden(t *testing.T) {
	g := loadClaimsGolden(t)
	for _, tc := range g.Keys {
		t.Run(tc.Name, func(t *testing.T) {
			k := tc.Key
			k.C = ClaimCond(tc.Sit, tc.Exc)
			if tc.TodoHex != "" {
				raw, err := hex.DecodeString(tc.TodoHex)
				if err != nil {
					t.Fatal(err)
				}
				k.T = &ClaimTime{Todo: string(raw)}
			}
			nk, names, err := NormalizeClaimKey(k, tc.Day)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(CanonicalClaimKey(nk)); got != tc.Canonical {
				t.Fatalf("canonical\n got %s\nwant %s", got, tc.Canonical)
			}
			if got := ClaimGroupID(nk); got != tc.ID {
				t.Fatalf("id got %s want %s", got, tc.ID)
			}
			if !reflect.DeepEqual(names, tc.Names) {
				t.Fatalf("names got %q want %q", names, tc.Names)
			}
			// Normalizing twice is a no-op, so a stored key re-hashes to its id.
			again, _, err := NormalizeClaimKey(nk, tc.Day)
			if err != nil {
				t.Fatal(err)
			}
			if ClaimGroupID(again) != tc.ID {
				t.Fatalf("normalization is not idempotent")
			}
		})
	}
}

func TestClaimCondGolden(t *testing.T) {
	g := loadClaimsGolden(t)
	for _, tc := range g.Conds {
		if got := ClaimCond(tc.Sit, tc.Exc); got != tc.C {
			t.Fatalf("ClaimCond(%q,%q) = %q want %q", tc.Sit, tc.Exc, got, tc.C)
		}
	}
	// The two cells are kept apart: moving text from one to the other changes the hash.
	if ClaimCond("a", "b") == ClaimCond("ab", "") {
		t.Fatalf("situation and exception must not run together")
	}
}

func TestClaimsSeenGolden(t *testing.T) {
	g := loadClaimsGolden(t)
	for _, tc := range g.Seen {
		if got := ClaimsSeenDigest(tc.Evidence); got != tc.Seen {
			t.Fatalf("seen got %s want %s", got, tc.Seen)
		}
	}
}

func TestClaimName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  Project   Alpha ", "project alpha"},
		{"project\talpha", "project alpha"},
		{"Cafe\u0301", "caf\u00e9"},
		{"caf\u00e9", "caf\u00e9"},
		{"   ", ""},
		{"SYNTH-Space  One", "synth-space one"},
	}
	for _, tc := range cases {
		if got := ClaimName(tc.in); got != tc.want {
			t.Fatalf("ClaimName(%q) = %q want %q", tc.in, got, tc.want)
		}
	}
}

func TestClaimRefKind(t *testing.T) {
	cases := []struct{ in, want string }{
		{"chats/synth-c1", "chats"},
		{"seed/persona/synth-1", "seed/persona"},
		{"SEED/Legacy-Platform/x/y", "seed/legacy-platform"},
		{"Chats/synth-C1", "chats"},
		{"agents/synth-a1/items/3", "agents"},
		{"bare", "bare"},
		{"", ""},
		{" chats/synth-c2 ", "chats"},
	}
	for _, tc := range cases {
		if got := ClaimRefKind(tc.in); got != tc.want {
			t.Fatalf("ClaimRefKind(%q) = %q want %q", tc.in, got, tc.want)
		}
	}
}

func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(s)); err != nil {
		t.Fatalf("compact: %v", err)
	}
	return b.String()
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

var alphaKey = ClaimKey{Sc: []ClaimScope{{K: ScopeProject, N: "Project-Alpha"}}, Ss: ClaimStated, R: ReachProject}

func userRow(sp, ws string) ClaimCoord {
	return ClaimCoord{S: "S1", Sp: sp, Ws: ws, Cls: string(SessionDirectHuman), Ro: "user"}
}

// sampleObservations is the hand-built sequence behind sampleClaimsJSON.
func sampleObservations(t *testing.T) []ClaimObs {
	t.Helper()
	mk := func(k ClaimKey, sit, exc, unit, day string, chg bool, rows ...ClaimCoord) ClaimObs {
		o, err := NewClaimObs(k, sit, exc, unit, day, chg, rows)
		if err != nil {
			t.Fatalf("NewClaimObs: %v", err)
		}
		return o
	}
	globalKey := ClaimKey{Sc: []ClaimScope{{K: ScopeGlobal}}, Ss: ClaimStated, D: true, T: &ClaimTime{Lt: true}}
	return []ClaimObs{
		mk(alphaKey, "", "", "chats/synth-c1", "2026-12-01", true,
			userRow("", "project-alpha"), userRow("", "project-alpha"), userRow("space-one", "project-alpha")),
		mk(alphaKey, "", "", "chats/synth-c2", "2026-12-03", false, userRow("", "project-alpha")),
		mk(alphaKey, "", "", "chats/synth-c1", "2026-12-05", false, userRow("space-one", "project-alpha")),
		mk(globalKey, "", "", "chats/synth-main", "2026-12-02", false, userRow("", "")),
	}
}

const sampleClaimsJSON = `{"v":1,"seen":"","g":[
 {"id":"g1-261d9914bd528ae3","k":{"sc":[{"k":"global"}],"ss":"stated","d":true,"t":{"lt":true}},
  "p":[{"s":"S1","rk":"chats","t":"chats/synth-main","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-main","x":[{"i":0,"d":"2026-12-02:0"}]}]},
 {"id":"g1-fca40251e319362b","k":{"sc":[{"k":"project","n":"project-alpha"}],"ss":"stated","r":"project"},"sn":["Project-Alpha"],
  "p":[{"s":"S1","rk":"chats","ws":"project-alpha","cls":"direct_human","ro":"user"},
       {"s":"S1","rk":"chats","sp":"space-one","ws":"project-alpha","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-c1","x":[{"i":0,"d":"2026-12-01:0"},{"i":1,"d":"2026-12-01:0,4"}],"c":"2026-12-01:0"},
       {"r":"chats/synth-c2","x":[{"i":0,"d":"2026-12-03:0"}]}]}]}`

func TestClaimsObserveShapeAndPatchReplay(t *testing.T) {
	c := NewClaims()
	var patches []ClaimObs
	for _, o := range sampleObservations(t) {
		p, err := c.Observe(o)
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		patches = append(patches, p)
	}
	if got, want := mustJSON(t, c), compactJSON(t, sampleClaimsJSON); got != want {
		t.Fatalf("claims\n got %s\nwant %s", got, want)
	}
	// Only a sighting that opens a group carries the key; later ones are bare increments.
	if patches[0].K == nil || patches[1].K != nil || patches[2].K != nil || patches[3].K == nil {
		t.Fatalf("patch keys: %v %v %v %v", patches[0].K, patches[1].K, patches[2].K, patches[3].K)
	}
	if patches[0].SN == nil || patches[1].SN != nil {
		t.Fatalf("names travel with the opening patch only")
	}
	// Replaying the patches gives the same bytes as writing directly.
	r := NewClaims()
	for _, p := range patches {
		if err := r.Apply(p); err != nil {
			t.Fatalf("Apply: %v", err)
		}
	}
	if got, want := mustJSON(t, r), mustJSON(t, c); got != want {
		t.Fatalf("replay differs\n got %s\nwant %s", got, want)
	}
	// Patches survive a JSON round trip (they go through the event log).
	r2 := NewClaims()
	for _, p := range patches {
		var back ClaimObs
		if err := json.Unmarshal([]byte(mustJSON(t, p)), &back); err != nil {
			t.Fatalf("decode patch: %v", err)
		}
		if err := r2.Apply(back); err != nil {
			t.Fatalf("Apply decoded: %v", err)
		}
	}
	if mustJSON(t, r2) != mustJSON(t, c) {
		t.Fatalf("replay through JSON differs")
	}
	// The group sighting count is the distinct (unit, day) pairs, not the
	// evidence lines; days are derived from the day sets.
	g := c.Group("g1-fca40251e319362b")
	if g == nil || g.Sightings() != 3 || g.FirstDay() != "2026-12-01" || g.LastDay() != "2026-12-05" || g.ChangeDay() != "2026-12-01" {
		t.Fatalf("derived counts wrong: %+v", g)
	}
	if a, z := g.CoordDays(0); a != "2026-12-01" || z != "2026-12-03" {
		t.Fatalf("coordinate 0 days: %s %s", a, z)
	}
	if a, z := g.CoordDays(1); a != "2026-12-01" || z != "2026-12-05" {
		t.Fatalf("coordinate 1 days: %s %s", a, z)
	}
}

func TestClaimsApplyRejects(t *testing.T) {
	c := NewClaims()
	o, err := NewClaimObs(alphaKey, "", "", "chats/synth-c1", "2026-12-01", false, []ClaimCoord{userRow("", "project-alpha")})
	if err != nil {
		t.Fatal(err)
	}
	bare := o
	bare.K = nil
	if err := c.Apply(bare); err == nil {
		t.Fatalf("a bare increment for an unknown group must be refused")
	}
	wrong := o
	wrong.G = "g1-0000000000000000"
	if err := c.Apply(wrong); err == nil {
		t.Fatalf("a key that does not hash to the group id must be refused")
	}
	if _, err := NewClaimObs(alphaKey, "", "", "", "2026-12-01", false, []ClaimCoord{userRow("", "x")}); err == nil {
		t.Fatalf("an observation without a unit must be refused")
	}
	if _, err := NewClaimObs(alphaKey, "", "", "chats/synth-c1", "2026-12-01", false, nil); err == nil {
		t.Fatalf("an observation without rows must be refused")
	}
	if _, err := NewClaimObs(alphaKey, "", "", "chats/synth-c1", "", false, []ClaimCoord{userRow("", "x")}); err == nil {
		t.Fatalf("an observation without a day must be refused")
	}
	for _, day := range []string{"2026-12", "2026-02-30", "soon"} {
		if _, err := NewClaimObs(alphaKey, "", "", "chats/synth-c1", day, false, []ClaimCoord{userRow("", "x")}); err == nil {
			t.Fatalf("an observation day %q that is not a calendar day must be refused", day)
		}
		bad := o
		bad.Day = day
		if err := NewClaims().Apply(bad); err == nil {
			t.Fatalf("a patch day %q that is not a calendar day must be refused", day)
		}
	}
	otherCg := o
	otherCg.Cg = "2026-11-30"
	if err := NewClaims().Apply(otherCg); err == nil {
		t.Fatalf("a change day other than the observation day must be refused")
	}
}

func TestClaimObsTaskCoordinate(t *testing.T) {
	// A located row does not carry the unit; an unlocated row does, and so does
	// every row of a one-off group (the unit is its task node).
	o, err := NewClaimObs(alphaKey, "", "", "agents/synth-a1", "2026-12-01", false,
		[]ClaimCoord{{S: "S3", Ws: "project-alpha"}, {S: "S3"}})
	if err != nil {
		t.Fatal(err)
	}
	if o.Rows[0].T != "" || o.Rows[1].T != "agents/synth-a1" || o.Rows[0].RK != "agents" {
		t.Fatalf("rows: %+v", o.Rows)
	}
	oneOff := ClaimKey{Sc: []ClaimScope{{K: ScopeProject, N: "project-alpha"}}, Ss: ClaimStated, R: ReachOneOff}
	o, err = NewClaimObs(oneOff, "", "", "agents/synth-a1", "2026-12-01", false, []ClaimCoord{{S: "S3", Ws: "project-alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	if o.Rows[0].T != "agents/synth-a1" {
		t.Fatalf("one-off row must carry the unit: %+v", o.Rows[0])
	}
}

func TestClaimsForgetUnit(t *testing.T) {
	c := NewClaims()
	for _, o := range sampleObservations(t) {
		if _, err := c.Observe(o); err != nil {
			t.Fatal(err)
		}
	}
	changed, err := c.ForgetUnit("chats/synth-c1")
	if err != nil || !changed {
		t.Fatalf("forget c1: changed=%v err=%v", changed, err)
	}
	want := `{"v":1,"seen":"","g":[
 {"id":"g1-261d9914bd528ae3","k":{"sc":[{"k":"global"}],"ss":"stated","d":true,"t":{"lt":true}},
  "p":[{"s":"S1","rk":"chats","t":"chats/synth-main","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-main","x":[{"i":0,"d":"2026-12-02:0"}]}]},
 {"id":"g1-fca40251e319362b","k":{"sc":[{"k":"project","n":"project-alpha"}],"ss":"stated","r":"project"},"sn":["Project-Alpha"],
  "p":[{"s":"S1","rk":"chats","ws":"project-alpha","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-c2","x":[{"i":0,"d":"2026-12-03:0"}]}]}]}`
	if got := mustJSON(t, c); got != compactJSON(t, want) {
		t.Fatalf("after forget c1\n got %s\nwant %s", got, compactJSON(t, want))
	}
	if changed, _ := c.ForgetUnit("chats/synth-unknown"); changed {
		t.Fatalf("forgetting an absent unit changes nothing")
	}
	if _, err := c.ForgetUnit("chats/synth-c2"); err != nil {
		t.Fatal(err)
	}
	if c.Group("g1-fca40251e319362b") != nil || len(c.G) != 1 {
		t.Fatalf("a group with no units and no truncated sightings is deleted: %s", mustJSON(t, c))
	}
}

func TestClaimsForgetLegacyGroup(t *testing.T) {
	e := legacySampleEntry(3)
	c, err := LegacyClaims(e, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if c.G[0].Tr != 1 {
		t.Fatalf("tr = Count - unit sightings = 3 - 2 = 1, got %d", c.G[0].Tr)
	}
	if _, err := c.ForgetUnit("about/me"); err != nil {
		t.Fatal(err)
	}
	if len(c.G) != 1 || !c.G[0].Dg || len(c.G[0].U) != 0 || len(c.G[0].P) != 0 {
		t.Fatalf("a legacy group with truncated sightings is kept and degraded: %s", mustJSON(t, c))
	}
	e2 := legacySampleEntry(2)
	c2, _ := LegacyClaims(e2, ClaimBornAboutMe)
	if _, err := c2.ForgetUnit("about/me"); err != nil {
		t.Fatal(err)
	}
	if len(c2.G) != 0 {
		t.Fatalf("a legacy group with no units and tr 0 is deleted: %s", mustJSON(t, c2))
	}
}

func legacySampleEntry(count int) *Entry {
	return &Entry{
		ID:        "synth-legacy-1",
		Count:     count,
		Origin:    SelfReport,
		Scopes:    []Scope{{Kind: ScopeGlobal}},
		Situation: "回复用户时",
		Evidence: []Evidence{
			{Source: SrcAbout, Ref: "about/me", Day: "2026-11-01", Role: "user", Quote: "synthetic line one"},
			{Source: SrcAbout, Ref: "about/me", Day: "2026-11-02", Role: "user"},
		},
	}
}

func TestLegacyClaimsBornChannel(t *testing.T) {
	// All rows from the channel and tr 0: the host channel is written.
	e := legacySampleEntry(2)
	c, err := LegacyClaims(e, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"seen":"` + ClaimsSeenDigest(e.Evidence) + `","g":[
 {"id":"g1-8a2574efd503dff8","k":{"sc":[{"k":"global"}],"ss":"legacy","b":"about_me","c":"813806c3269a3ce9"},"sit":"回复用户时",
  "p":[{"s":"S7","rk":"about","t":"about/me","ro":"user"}],
  "u":[{"r":"about/me","x":[{"i":0,"d":"2026-11-01:0-1"}]}]}]}`
	if got := mustJSON(t, c); got != compactJSON(t, want) {
		t.Fatalf("legacy\n got %s\nwant %s", got, compactJSON(t, want))
	}

	// Counter-example: an about-me
	// host merged with a behaviour sighting in project W. Not every row is
	// from the channel, so b stays empty and the group cannot read as a
	// channel global.
	mixed := legacySampleEntry(3)
	mixed.Evidence = append(mixed.Evidence, Evidence{Source: "S1", Ref: "chats/synth-w", Day: "2026-11-05", Workspace: "project-w", SessionClass: SessionDirectHuman, Role: "user"})
	c2, err := LegacyClaims(mixed, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if c2.G[0].K.B != "" || c2.G[0].ID != "g1-04a6cb3c6cd8eade" {
		t.Fatalf("mixed legacy group must not carry the channel: %s", mustJSON(t, c2))
	}
	// tr > 0 also withholds the channel even when every kept row is from it.
	c3, _ := LegacyClaims(legacySampleEntry(5), ClaimBornAboutMe)
	if c3.G[0].K.B != "" || c3.G[0].Tr != 3 {
		t.Fatalf("truncated legacy group must not carry the channel: %s", mustJSON(t, c3))
	}
	// The rows do not match the claimed channel: no channel.
	c4, _ := LegacyClaims(legacySampleEntry(2), ClaimBornOnboarding)
	if c4.G[0].K.B != "" {
		t.Fatalf("rows from another channel must not grant it")
	}
	// A history-era behaviour row withholds the channel like any other row:
	// it may be the row that brought the global.
	hist := legacySampleEntry(2) // Count holds live sightings only
	hist.Evidence = append(hist.Evidence, Evidence{Source: "S1", Ref: "chats/synth-h", Day: "2026-11-06", Workspace: "project-w", SessionClass: SessionDirectHuman, Role: "user", Era: EraHistory})
	c5, _ := LegacyClaims(hist, ClaimBornAboutMe)
	if c5.G[0].K.B != "" {
		t.Fatalf("a history behaviour row must withhold the channel: %s", mustJSON(t, c5))
	}
}

func TestClaimBornRowsOnly(t *testing.T) {
	about := Evidence{Source: SrcAbout, Ref: "about/me", Day: "2026-11-01"}
	aboutNoRef := Evidence{Source: SrcAbout, Day: "2026-11-01"}
	onboard := Evidence{Ref: "onboarding/workflow", Day: "2026-11-01"}
	seed := Evidence{Source: "seed", Ref: "seed/persona/synth-s1", Day: "2026-11-01"}
	chat := Evidence{Source: "S1", Ref: "chats/synth-c1", Day: "2026-11-01", Workspace: "project-alpha"}
	histChat := chat
	histChat.Era = EraHistory
	histAbout := about
	histAbout.Era = EraHistory
	noRef := Evidence{Day: "2026-11-01"}
	cases := []struct {
		name string
		born string
		ev   []Evidence
		want bool
	}{
		{"about rows", ClaimBornAboutMe, []Evidence{about, aboutNoRef}, true},
		{"about plus behaviour", ClaimBornAboutMe, []Evidence{about, chat}, false},
		{"about plus history behaviour", ClaimBornAboutMe, []Evidence{about, histChat}, false},
		{"only history behaviour rows", ClaimBornAboutMe, []Evidence{histChat}, false},
		{"history about row", ClaimBornAboutMe, []Evidence{about, histAbout}, true},
		{"no rows", ClaimBornAboutMe, nil, false},
		{"row of unknown channel", ClaimBornAboutMe, []Evidence{about, noRef}, false},
		{"onboarding rows", ClaimBornOnboarding, []Evidence{onboard}, true},
		{"onboarding row under about", ClaimBornAboutMe, []Evidence{onboard}, false},
		{"seed rows", ClaimBornSeedConfirmed, []Evidence{seed}, true},
		{"seed other rows", ClaimBornSeedOther, []Evidence{seed}, true},
		{"seed plus behaviour", ClaimBornSeedConfirmed, []Evidence{seed, chat}, false},
		{"no channel", "", []Evidence{about}, false},
	}
	for _, tc := range cases {
		if got := ClaimBornRowsOnly(tc.born, tc.ev); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLegacyClaimsFields(t *testing.T) {
	e := &Entry{
		ID:        "synth-legacy-2",
		Count:     1,
		Scopes:    []Scope{{Kind: ScopeProject, Name: "Project-Beta"}},
		Leverage:  &Leverage{Reach: ReachOneOff, Horizon: "weeks"},
		ValidFrom: "2026-10-01",
		ValidTo:   "2026-12-31",
		Exception: "on release days",
		Evidence: []Evidence{
			{Source: "S3", Ref: "agents/synth-a9", Day: "2026-11-03", Workspace: "project-beta", Chg: true, Era: EraHistory},
		},
	}
	c, err := LegacyClaims(e, "")
	if err != nil {
		t.Fatal(err)
	}
	g := c.G[0]
	if g.K.Ss != ClaimLegacy || g.K.R != ReachOneOff || g.K.T == nil || g.K.T.F != "" || g.K.T.U != "2026-12-31" || g.K.T.H != "weeks" {
		t.Fatalf("legacy key: %+v %+v", g.K, g.K.T)
	}
	if g.K.C != ClaimCond("", "on release days") || g.Exc != "on release days" {
		t.Fatalf("legacy cond: %+v", g)
	}
	if len(g.P) != 1 || g.P[0].T != "agents/synth-a9" || g.P[0].Era != EraHistory || g.U[0].C != "2026-11-03:0" || g.ChangeDay() != "2026-11-03" {
		t.Fatalf("legacy coordinates: %s", mustJSON(t, c))
	}
	if !reflect.DeepEqual(g.SN, []string{"Project-Beta"}) {
		t.Fatalf("legacy names: %q", g.SN)
	}
}

func TestMergeClaims(t *testing.T) {
	a := NewClaims()
	b := NewClaims()
	obs := sampleObservations(t)
	if _, err := a.Observe(obs[0]); err != nil {
		t.Fatal(err)
	}
	o2, err := NewClaimObs(ClaimKey{Sc: []ClaimScope{{K: ScopeProject, N: "project-alpha"}}, Ss: ClaimStated, R: ReachProject}, "", "",
		"chats/synth-c2", "2026-12-03", false, []ClaimCoord{userRow("space-two", "project-alpha"), userRow("", "project-alpha")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Observe(o2); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Observe(obs[3]); err != nil {
		t.Fatal(err)
	}
	m, err := MergeClaims(a, b)
	if err != nil {
		t.Fatal(err)
	}
	// b spells the scope in its key form, so its opening texts (no names)
	// sort first and win, whichever side they come from.
	want := `{"v":1,"seen":"","g":[
 {"id":"g1-261d9914bd528ae3","k":{"sc":[{"k":"global"}],"ss":"stated","d":true,"t":{"lt":true}},
  "p":[{"s":"S1","rk":"chats","t":"chats/synth-main","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-main","x":[{"i":0,"d":"2026-12-02:0"}]}]},
 {"id":"g1-fca40251e319362b","k":{"sc":[{"k":"project","n":"project-alpha"}],"ss":"stated","r":"project"},
  "p":[{"s":"S1","rk":"chats","ws":"project-alpha","cls":"direct_human","ro":"user"},
       {"s":"S1","rk":"chats","sp":"space-one","ws":"project-alpha","cls":"direct_human","ro":"user"},
       {"s":"S1","rk":"chats","sp":"space-two","ws":"project-alpha","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-c1","x":[{"i":0,"d":"2026-12-01:0"},{"i":1,"d":"2026-12-01:0"}],"c":"2026-12-01:0"},
       {"r":"chats/synth-c2","x":[{"i":0,"d":"2026-12-03:0"},{"i":2,"d":"2026-12-03:0"}]}]}]}`
	if got := mustJSON(t, m); got != compactJSON(t, want) {
		t.Fatalf("merge\n got %s\nwant %s", got, compactJSON(t, want))
	}
	// Merge does not alias its inputs.
	if _, err := m.ForgetUnit("chats/synth-c1"); err != nil {
		t.Fatal(err)
	}
	if len(a.G[0].U) != 1 {
		t.Fatalf("merge aliased the input groups")
	}
	// Merge with nil keeps the other side.
	if m2, err := MergeClaims(nil, b); err != nil || mustJSON(t, m2) != mustJSON(t, b) {
		t.Fatalf("merge with nil: %v", err)
	}
}

func TestClaimsReadableFor(t *testing.T) {
	ev := []Evidence{{Source: "S1", Ref: "chats/synth-c1", Day: "2026-12-01"}}
	c := NewClaims()
	c.Seen = ClaimsSeenDigest(ev)
	if ok, why := c.ReadableFor(ev); !ok || why != "" {
		t.Fatalf("matching seen: %v %q", ok, why)
	}
	// An older version appended a row: the digest moves and the groups are not trusted.
	ev2 := append(append([]Evidence{}, ev...), Evidence{Source: "S1", Ref: "chats/synth-c1", Day: "2026-12-02"})
	if ok, why := c.ReadableFor(ev2); ok || why != ClaimsUnreadableSeen {
		t.Fatalf("stale seen: %v %q", ok, why)
	}
	newer := &Claims{V: ClaimsVersion + 1, Seen: c.Seen}
	if ok, why := newer.ReadableFor(ev); ok || why != ClaimsUnreadableVersion {
		t.Fatalf("newer version: %v %q", ok, why)
	}
	var none *Claims
	if ok, why := none.ReadableFor(ev); ok || why != ClaimsUnreadableAbsent {
		t.Fatalf("absent: %v %q", ok, why)
	}
}

func TestClaimsJSONRoundTrip(t *testing.T) {
	var c Claims
	if err := json.Unmarshal([]byte(compactJSON(t, sampleClaimsJSON)), &c); err != nil {
		t.Fatal(err)
	}
	if got := mustJSON(t, &c); got != compactJSON(t, sampleClaimsJSON) {
		t.Fatalf("round trip changed bytes:\n%s", got)
	}
}

func TestNormalizeClaimKeyDomain(t *testing.T) {
	base := func() ClaimKey { return ClaimKey{Sc: []ClaimScope{{K: ScopeGlobal}}, Ss: ClaimStated} }
	withT := func(f, u string) ClaimKey { k := base(); k.T = &ClaimTime{F: f, U: u}; return k }
	bad := []struct {
		name string
		k    ClaimKey
	}{
		{"empty status", ClaimKey{Sc: []ClaimScope{{K: ScopeGlobal}}}},
		{"unknown status", ClaimKey{Ss: "said"}},
		{"start not a date", withT("next week", "")},
		{"end not a date", withT("", "2026-13-01")},
		{"day out of range", withT("", "2026-12-32")},
		{"date-time with an unknown separator", withT("", "2026-12-20_18:00")},
		{"condition upper case", ClaimKey{Ss: ClaimStated, C: "ABCDEF0123456789"}},
		{"condition too short", ClaimKey{Ss: ClaimStated, C: "abc"}},
	}
	for _, tc := range bad {
		if _, _, err := NormalizeClaimKey(tc.k, "2026-12-01"); !errors.Is(err, ErrClaimKeyDomain) {
			t.Fatalf("%s: err %v, want ErrClaimKeyDomain", tc.name, err)
		}
	}
	good := []struct {
		name string
		f, u string
		want ClaimTime
	}{
		{"year and month kept", "2027", "2027-03", ClaimTime{F: "2027", U: "2027-03"}},
		{"date-time cut to the date", "2027-01-05 09:00", "2027-02-01T00:00:00Z", ClaimTime{F: "2027-01-05", U: "2027-02-01"}},
	}
	for _, tc := range good {
		k, _, err := NormalizeClaimKey(withT(tc.f, tc.u), "2026-12-01")
		if err != nil || k.T == nil || *k.T != tc.want {
			t.Fatalf("%s: %+v %v", tc.name, k.T, err)
		}
	}
	if _, err := NewClaimObs(ClaimKey{Sc: []ClaimScope{{K: ScopeGlobal}}}, "", "", "chats/synth-r1", "2026-12-01", false, []ClaimCoord{{S: "S1"}}); !errors.Is(err, ErrClaimKeyDomain) {
		t.Fatalf("an observation with an empty status must be refused: %v", err)
	}
}

func TestClaimsRejectedSightingFallsBack(t *testing.T) {
	ev := []Evidence{{Source: "S1", Ref: "chats/synth-r1", Day: "2026-12-01"}}
	c := NewClaims()
	o, err := NewClaimObs(alphaKey, "", "", "chats/synth-r1", "2026-12-01", false, []ClaimCoord{{S: "S1", Ws: "project-alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(o); err != nil {
		t.Fatal(err)
	}
	c.SetSeen(ev)
	if ok, why := c.ReadableFor(ev); !ok {
		t.Fatalf("one valid group: unreadable %q", why)
	}
	// A second sighting of the same entry is out of the domain: it joins no
	// group and the whole entry goes back to the legacy reading.
	ev2 := append(ev, Evidence{Source: "S1", Ref: "chats/synth-r2", Day: "2026-12-02"})
	if _, err := NewClaimObs(ClaimKey{Ss: ClaimStated, T: &ClaimTime{U: "soon"}}, "", "", "chats/synth-r2", "2026-12-02", false, []ClaimCoord{{S: "S1"}}); !errors.Is(err, ErrClaimKeyDomain) {
		t.Fatalf("want a domain error, got %v", err)
	}
	c.Reject()
	c.SetSeen(ev2)
	if len(c.G) != 1 || c.G[0].Sightings() != 1 {
		t.Fatalf("the refused sighting must join no group: %s", mustJSON(t, c))
	}
	if ok, why := c.ReadableFor(ev2); ok || why != ClaimsUnreadableRejected {
		t.Fatalf("readable %v %q, want the rejected fallback", ok, why)
	}
	// The mark survives later writes and merges.
	m, err := MergeClaims(NewClaims(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Rejected() || !c.Clone().Rejected() {
		t.Fatalf("the rejected mark must be sticky")
	}
}

func TestClaimsReadableForChecksGroups(t *testing.T) {
	ev := []Evidence{{Source: "S1", Ref: "chats/synth-c1", Day: "2026-12-01"}}
	build := func() *Claims {
		c := NewClaims()
		for i, k := range []ClaimKey{alphaKey, {Sc: []ClaimScope{{K: ScopeGlobal}}, Ss: ClaimStated, D: true}} {
			o, err := NewClaimObs(k, "", "", "chats/synth-c1", "2026-12-01", false, []ClaimCoord{{S: "S1", Ws: []string{"project-alpha", ""}[i]}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Observe(o); err != nil {
				t.Fatal(err)
			}
		}
		c.SetSeen(ev)
		return c
	}
	if ok, why := build().ReadableFor(ev); !ok {
		t.Fatalf("well-formed store unreadable: %q", why)
	}
	swapped := build()
	swapped.G[0], swapped.G[1] = swapped.G[1], swapped.G[0]
	dup := build()
	dup.G[1] = dup.G[0]
	wrongID := build()
	wrongID.G[0].K.D = !wrongID.G[0].K.D
	for name, c := range map[string]*Claims{"unsorted": swapped, "duplicate": dup, "id not the key hash": wrongID} {
		if ok, why := c.ReadableFor(ev); ok || why != ClaimsUnreadableGroups {
			t.Fatalf("%s: readable %v %q", name, ok, why)
		}
	}
}

func TestClaimsApplyRefusesOutOfDomainKey(t *testing.T) {
	k := ClaimKey{Ss: "said"}
	o := ClaimObs{G: ClaimGroupID(k), K: &k, R: "chats/synth-x1", Day: "2026-12-01", Rows: []ClaimCoord{{S: "S1"}}}
	if err := NewClaims().Apply(o); err == nil {
		t.Fatalf("a patch whose key is out of the domain must be refused")
	}
}

// Format freeze: the ref kind is lower-cased, so two
// spellings of one reference prefix share a coordinate. The unit keeps its
// own spelling.
func TestClaimsRefKindLowerCaseSharesCoordinate(t *testing.T) {
	c := NewClaims()
	for _, in := range []struct{ unit, day string }{{"Chats/synth-c7", "2026-12-01"}, {"chats/synth-c8", "2026-12-02"}} {
		o, err := NewClaimObs(alphaKey, "", "", in.unit, in.day, false, []ClaimCoord{userRow("", "project-alpha")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(o); err != nil {
			t.Fatal(err)
		}
	}
	want := `{"v":1,"seen":"","g":[
 {"id":"g1-fca40251e319362b","k":{"sc":[{"k":"project","n":"project-alpha"}],"ss":"stated","r":"project"},"sn":["Project-Alpha"],
  "p":[{"s":"S1","rk":"chats","ws":"project-alpha","cls":"direct_human","ro":"user"}],
  "u":[{"r":"Chats/synth-c7","x":[{"i":0,"d":"2026-12-01:0"}]},
       {"r":"chats/synth-c8","x":[{"i":0,"d":"2026-12-02:0"}]}]}]}`
	if got := mustJSON(t, c); got != compactJSON(t, want) {
		t.Fatalf("ref kind case\n got %s\nwant %s", got, compactJSON(t, want))
	}
	// A patch row written with an upper-case kind lands on the same coordinate.
	o, err := NewClaimObs(alphaKey, "", "", "chats/synth-c9", "2026-12-03", false, []ClaimCoord{userRow("", "project-alpha")})
	if err != nil {
		t.Fatal(err)
	}
	o.Rows[0].RK = "CHATS"
	if err := c.Apply(o); err != nil {
		t.Fatal(err)
	}
	if g := c.G[0]; len(g.P) != 1 || len(g.U) != 3 || g.P[0].RK != "chats" {
		t.Fatalf("an upper-case patch kind must share the coordinate: %s", mustJSON(t, c))
	}
}

// Write guards: writes guard a nil store and an unknown version, and a patch
// is cleaned before it is stored, so its unit can be forgotten.
func TestClaimsWriteGuards(t *testing.T) {
	o, err := NewClaimObs(alphaKey, "", "", "chats/synth-c1", "2026-12-01", false, []ClaimCoord{userRow("", "project-alpha")})
	if err != nil {
		t.Fatal(err)
	}
	var none *Claims
	if _, err := none.Observe(o); !errors.Is(err, ErrClaimsNil) {
		t.Fatalf("observe on nil: %v", err)
	}
	if err := none.Apply(o); !errors.Is(err, ErrClaimsNil) {
		t.Fatalf("apply on nil: %v", err)
	}
	for _, v := range []int{0, ClaimsVersion + 1} {
		c := &Claims{V: v, Seen: "e1-0000000000000000", G: []ClaimGroup{}}
		if err := c.Apply(o); !errors.Is(err, ErrClaimsVersion) || len(c.G) != 0 {
			t.Fatalf("apply on version %d: %v %s", v, err, mustJSON(t, c))
		}
		if _, err := c.ForgetUnit("chats/synth-c1"); !errors.Is(err, ErrClaimsVersion) {
			t.Fatalf("forget on version %d: %v", v, err)
		}
		if _, err := c.ForgetDay("chats/synth-c1", "2026-12-01"); !errors.Is(err, ErrClaimsVersion) {
			t.Fatalf("forget day on version %d: %v", v, err)
		}
		if _, err := MergeClaims(c, NewClaims()); !errors.Is(err, ErrClaimsVersion) {
			t.Fatalf("merge of version %d: %v", v, err)
		}
	}
	c := NewClaims()
	dirty := o
	dirty.R = "  chats/synth-c1 "
	dirty.Day = "2026-12-01T09:30:00Z"
	dirty.Cg = "2026-12-01 09:30"
	if err := c.Apply(dirty); err != nil {
		t.Fatal(err)
	}
	u := c.G[0].U[0]
	if u.R != "chats/synth-c1" || len(u.X) != 1 || u.X[0].D != "2026-12-01:0" || u.C != "2026-12-01:0" {
		t.Fatalf("the patch must be stored clean: %s", mustJSON(t, c))
	}
	if changed, err := c.ForgetUnit("chats/synth-c1"); err != nil || !changed || len(c.G) != 0 {
		t.Fatalf("a cleaned unit is forgettable: %v %v %s", changed, err, mustJSON(t, c))
	}
	// Observe returns the cleaned patch, so the event log replays clean values.
	p, err := NewClaims().Observe(dirty)
	if err != nil || p.R != "chats/synth-c1" || p.Day != "2026-12-01" || p.Cg != "2026-12-01" {
		t.Fatalf("observe must return the cleaned patch: %+v %v", p, err)
	}
}

// Forgetting skips a coordinate index out of range instead of touching
// another coordinate.
func TestClaimsForgetIgnoresBadIndexes(t *testing.T) {
	c := NewClaims()
	for _, in := range []struct{ unit, day string }{{"chats/synth-c1", "2026-12-01"}, {"chats/synth-c2", "2026-12-02"}} {
		o, err := NewClaimObs(alphaKey, "", "", in.unit, in.day, false, []ClaimCoord{userRow("", "project-alpha")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(o); err != nil {
			t.Fatal(err)
		}
	}
	c.G[0].U[0].X = []ClaimUnitCoord{{I: -2, D: "2026-12-01:0"}, {I: 7, D: "2026-12-01:0"}}
	if _, err := c.ForgetUnit("chats/synth-c1"); err != nil {
		t.Fatal(err)
	}
	if g := c.G[0]; len(g.P) != 1 || len(g.U) != 1 || g.U[0].R != "chats/synth-c2" {
		t.Fatalf("a bad index must not touch another coordinate: %s", mustJSON(t, c))
	}
}

// Live count: Count holds live sightings only, so only live unit-days
// answer for it, and a live row the freeze cannot keep withholds the channel.
func TestLegacyClaimsLiveCount(t *testing.T) {
	// Two live about-me days, one truncated live sighting (Count 3), and a
	// history about-me row: the history row must not cover the truncation.
	e := legacySampleEntry(3)
	e.Evidence = append(e.Evidence, Evidence{Source: SrcAbout, Ref: "about/me", Day: "2026-11-03", Role: "user", Era: EraHistory})
	c, err := LegacyClaims(e, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if g := c.G[0]; g.Tr != 1 || g.K.B != "" || g.Sightings() != 4 {
		t.Fatalf("history rows must not answer for Count: tr=%d b=%q sightings=%d", g.Tr, g.K.B, g.Sightings())
	}
	// An old about-me row without a ref, Count 0: nothing proves the group
	// saw every sighting, so it keeps no channel.
	bare := &Entry{ID: "synth-legacy-3", Scopes: []Scope{{Kind: ScopeGlobal}},
		Evidence: []Evidence{{Source: SrcAbout, Day: "2026-11-01", Role: "user"}}}
	c2, err := LegacyClaims(bare, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if g := c2.G[0]; g.K.B != "" || len(g.P) != 0 {
		t.Fatalf("a skipped live row must withhold the channel: %s", mustJSON(t, c2))
	}
	// A skipped history row withholds it too, and so does a row whose day is
	// not a calendar day.
	hist := legacySampleEntry(2)
	hist.Evidence = append(hist.Evidence, Evidence{Source: SrcAbout, Day: "2020-01-01", Role: "user", Era: EraHistory})
	c3, err := LegacyClaims(hist, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if g := c3.G[0]; g.K.B != "" || g.Tr != 0 {
		t.Fatalf("a skipped history row must withhold the channel: %s", mustJSON(t, c3))
	}
	month := legacySampleEntry(2)
	month.Evidence[1].Day = "2026-11"
	month.Count = 1
	c4, err := LegacyClaims(month, ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if g := c4.G[0]; g.K.B != "" || g.Sightings() != 1 {
		t.Fatalf("a row without a calendar day must withhold the channel: %s", mustJSON(t, c4))
	}

	// An all-history entry whose Count reflects history evidence rows must not
	// turn those historical rows into truncated live sightings (g.Tr == 0).
	histOnly := &Entry{
		ID:            "h3-synth-hist-count",
		Scopes:        []Scope{{Kind: ScopeGlobal}},
		Count:         2,
		OriginVersion: "daily/23@r1+history-h3",
		Evidence: []Evidence{
			{Source: SrcChat, Ref: "chats/synth-h1", Day: "2019-05-01", Role: "user", Era: EraHistory},
			{Source: SrcChat, Ref: "chats/synth-h1", Day: "2019-05-01", Role: "user", Era: EraHistory},
		},
	}
	c5, err := LegacyClaims(histOnly, "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c5.G[0]; g.Tr != 0 {
		t.Fatalf("all-history entry must not count history evidence as truncated live sightings: tr=%d", g.Tr)
	}

	// Even without history-lane ID/OriginVersion markers, an all-history entry
	// with Count <= len(Evidence) does not invent truncated live sightings.
	plainHistOnly := &Entry{
		ID:     "synth-hist-plain",
		Scopes: []Scope{{Kind: ScopeGlobal}},
		Count:  2,
		Evidence: []Evidence{
			{Source: SrcChat, Ref: "chats/synth-h2", Day: "2019-06-01", Role: "user", Era: EraHistory},
			{Source: SrcChat, Ref: "chats/synth-h2", Day: "2019-06-02", Role: "user", Era: EraHistory},
		},
	}
	c6, err := LegacyClaims(plainHistOnly, "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c6.G[0]; g.Tr != 0 {
		t.Fatalf("plain all-history entry must keep tr=0, got %d", g.Tr)
	}

	// Counter-example: an entry carrying h3- / +history-h3 markers whose live rows
	// were pruned (Count > len(Evidence)) must still preserve its truncated live
	// sighting count in g.Tr rather than zeroing it based on ID/OriginVersion.
	prunedLiveHist := &Entry{
		ID:            "h3-synth-pruned",
		Scopes:        []Scope{{Kind: ScopeGlobal}},
		Count:         5,
		OriginVersion: "daily/23@r1+history-h3",
		Evidence: []Evidence{
			{Source: SrcChat, Ref: "chats/synth-h3", Day: "2019-07-01", Role: "user", Era: EraHistory},
		},
	}
	c7, err := LegacyClaims(prunedLiveHist, "")
	if err != nil {
		t.Fatal(err)
	}
	if g := c7.G[0]; g.Tr != 5 {
		t.Fatalf("all-history entry with Count > len(Evidence) must preserve live truncation in Tr, got tr=%d want 5", g.Tr)
	}
}

// --- Day sets and the algebra of writes ---

type daySetGolden struct {
	Encode []struct {
		Name string   `json:"name"`
		Days []string `json:"days"`
		Want string   `json:"want"`
	} `json:"encode"`
	Ops []struct {
		Name   string `json:"name"`
		From   string `json:"from"`
		Add    string `json:"add"`
		Remove string `json:"remove"`
		Want   string `json:"want"`
	} `json:"ops"`
	Invalid []string `json:"invalid"`
}

func dayNum(t *testing.T, s string) int {
	t.Helper()
	n, ok := claimDayNum(s)
	if !ok {
		t.Fatalf("not a calendar day: %q", s)
	}
	return n
}

func TestClaimDaySetsGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "claims", "day_sets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gf daySetGolden
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatal(err)
	}
	for _, tc := range gf.Encode {
		var d claimDays
		if len(tc.Days) == 3 && tc.Days[1] == "..." {
			for n := dayNum(t, tc.Days[0]); n <= dayNum(t, tc.Days[2]); n++ {
				d = d.add(n)
			}
		} else {
			for _, s := range tc.Days {
				d = d.add(dayNum(t, s))
			}
		}
		if got := d.encode(); got != tc.Want {
			t.Fatalf("%s: encode %q, want %q", tc.Name, got, tc.Want)
		}
		back, ok := decodeClaimDays(tc.Want)
		if !ok || back.encode() != tc.Want {
			t.Fatalf("%s: %q does not decode to itself", tc.Name, tc.Want)
		}
	}
	for _, tc := range gf.Ops {
		d, ok := decodeClaimDays(tc.From)
		if !ok {
			t.Fatalf("%s: %q must decode", tc.Name, tc.From)
		}
		if tc.Add != "" {
			d = d.add(dayNum(t, tc.Add))
		} else {
			d = d.remove(dayNum(t, tc.Remove))
		}
		if got := d.encode(); got != tc.Want {
			t.Fatalf("%s: got %q, want %q", tc.Name, got, tc.Want)
		}
	}
	for _, s := range gf.Invalid {
		if _, ok := decodeClaimDays(s); ok {
			t.Fatalf("%q is not in the unique form and must be refused", s)
		}
	}
	if d, ok := decodeClaimDays(""); !ok || len(d) != 0 {
		t.Fatalf("the empty set is the empty string")
	}
}

func observeAll(t *testing.T, obs []ClaimObs) *Claims {
	t.Helper()
	c := NewClaims()
	for _, o := range obs {
		if _, err := c.Observe(o); err != nil {
			t.Fatalf("Observe: %v", err)
		}
	}
	return c
}

func mergeOK(t *testing.T, a, b *Claims) *Claims {
	t.Helper()
	m, err := MergeClaims(a, b)
	if err != nil {
		t.Fatalf("MergeClaims: %v", err)
	}
	return m
}

func permutations(n int) [][]int {
	if n == 1 {
		return [][]int{{0}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int{}, p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

// Writes are idempotent and commute: these properties are what the day sets
// are for.
func TestClaimsWriteAlgebra(t *testing.T) {
	obs := sampleObservations(t)
	base := mustJSON(t, observeAll(t, obs))
	if base != compactJSON(t, sampleClaimsJSON) {
		t.Fatalf("base store differs from the sample")
	}

	// The same observation twice equals once.
	twice := observeAll(t, append(append([]ClaimObs{}, obs...), obs...))
	if got := mustJSON(t, twice); got != base {
		t.Fatalf("observing twice\n got %s\nwant %s", got, base)
	}
	// Any order gives the same bytes.
	for _, perm := range permutations(len(obs)) {
		var order []ClaimObs
		for _, i := range perm {
			order = append(order, obs[i])
		}
		if got := mustJSON(t, observeAll(t, order)); got != base {
			t.Fatalf("order %v\n got %s\nwant %s", perm, got, base)
		}
	}
	// Merge with itself, both ways round, and in either grouping.
	a := observeAll(t, obs[:2])
	b := observeAll(t, obs[2:3])
	c := observeAll(t, obs[3:])
	if got := mustJSON(t, mergeOK(t, a, a)); got != mustJSON(t, a) {
		t.Fatalf("Merge(a, a) != a\n got %s\nwant %s", got, mustJSON(t, a))
	}
	if ab, ba := mustJSON(t, mergeOK(t, a, b)), mustJSON(t, mergeOK(t, b, a)); ab != ba {
		t.Fatalf("Merge(a, b) != Merge(b, a)\n%s\n%s", ab, ba)
	}
	left := mustJSON(t, mergeOK(t, mergeOK(t, a, b), c))
	right := mustJSON(t, mergeOK(t, a, mergeOK(t, b, c)))
	if left != right || left != base {
		t.Fatalf("merge is not associative or not the union\n left %s\nright %s\n base %s", left, right, base)
	}
	// An overlapping merge (both sides saw unit c1 on 12-01) counts it once.
	if got := mustJSON(t, mergeOK(t, observeAll(t, obs[:3]), observeAll(t, obs))); got != base {
		t.Fatalf("overlapping merge\n got %s\nwant %s", got, base)
	}
}

func TestClaimsForgetDay(t *testing.T) {
	obs := sampleObservations(t)
	c := observeAll(t, obs)
	changed, err := c.ForgetDay("chats/synth-c1", "2026-12-01")
	if err != nil || !changed {
		t.Fatalf("forget day: %v %v", changed, err)
	}
	want := `{"v":1,"seen":"","g":[
 {"id":"g1-261d9914bd528ae3","k":{"sc":[{"k":"global"}],"ss":"stated","d":true,"t":{"lt":true}},
  "p":[{"s":"S1","rk":"chats","t":"chats/synth-main","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-main","x":[{"i":0,"d":"2026-12-02:0"}]}]},
 {"id":"g1-fca40251e319362b","k":{"sc":[{"k":"project","n":"project-alpha"}],"ss":"stated","r":"project"},"sn":["Project-Alpha"],
  "p":[{"s":"S1","rk":"chats","ws":"project-alpha","cls":"direct_human","ro":"user"},
       {"s":"S1","rk":"chats","sp":"space-one","ws":"project-alpha","cls":"direct_human","ro":"user"}],
  "u":[{"r":"chats/synth-c1","x":[{"i":1,"d":"2026-12-05:0"}]},
       {"r":"chats/synth-c2","x":[{"i":0,"d":"2026-12-03:0"}]}]}]}`
	if got := mustJSON(t, c); got != compactJSON(t, want) {
		t.Fatalf("after forgetting 12-01 of c1\n got %s\nwant %s", got, compactJSON(t, want))
	}
	if g := c.Group("g1-fca40251e319362b"); g.Sightings() != 2 || g.ChangeDay() != "" || g.FirstDay() != "2026-12-03" {
		t.Fatalf("derived values after forgetting a day: %+v", g)
	}
	// Observing the forgotten day again restores the store byte for byte.
	if _, err := c.Observe(obs[0]); err != nil {
		t.Fatal(err)
	}
	if got := mustJSON(t, c); got != compactJSON(t, sampleClaimsJSON) {
		t.Fatalf("forget then observe again\n got %s\nwant %s", got, compactJSON(t, sampleClaimsJSON))
	}
	// Forgetting a day the unit was not seen on changes nothing.
	if changed, err := c.ForgetDay("chats/synth-c1", "2026-12-02"); err != nil || changed {
		t.Fatalf("forgetting an absent day: %v %v", changed, err)
	}
	if _, err := c.ForgetDay("chats/synth-c1", "2026-12"); err == nil {
		t.Fatalf("a forget day that is not a calendar day must be refused")
	}
	// ForgetUnit equals ForgetDay on each of the unit's days.
	byUnit := observeAll(t, obs)
	if _, err := byUnit.ForgetUnit("chats/synth-c1"); err != nil {
		t.Fatal(err)
	}
	byDay := observeAll(t, obs)
	for _, d := range []string{"2026-12-01", "2026-12-05"} {
		if _, err := byDay.ForgetDay("chats/synth-c1", d); err != nil {
			t.Fatal(err)
		}
	}
	if mustJSON(t, byUnit) != mustJSON(t, byDay) {
		t.Fatalf("ForgetUnit != ForgetDay on every day\n%s\n%s", mustJSON(t, byUnit), mustJSON(t, byDay))
	}
	// A legacy group that loses one day is degraded, and keeps the others.
	lc, err := LegacyClaims(legacySampleEntry(2), ClaimBornAboutMe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lc.ForgetDay("about/me", "2026-11-01"); err != nil {
		t.Fatal(err)
	}
	if g := lc.G[0]; !g.Dg || g.Sightings() != 1 || g.U[0].X[0].D != "2026-11-02:0" {
		t.Fatalf("legacy forget day: %s", mustJSON(t, lc))
	}
}

// The integrity check refuses any group that is not in its unique form; it
// never repairs one.
func TestClaimsReadableForRefusesMalformedGroups(t *testing.T) {
	ev := []Evidence{{Source: "S1", Ref: "chats/synth-c1", Day: "2026-12-01"}}
	build := func() *Claims {
		c := observeAll(t, sampleObservations(t))
		c.SetSeen(ev)
		return c
	}
	if ok, why := build().ReadableFor(ev); !ok {
		t.Fatalf("the sample store must be readable: %q", why)
	}
	alpha := func(c *Claims) *ClaimGroup { return c.Group("g1-fca40251e319362b") }
	bogus := ClaimKey{Ss: "bogus"}
	cases := map[string]func(c *Claims){
		"day set not starting at 0":     func(c *Claims) { alpha(c).U[0].X[0].D = "2026-12-01:1" },
		"touching runs":                 func(c *Claims) { alpha(c).U[0].X[1].D = "2026-12-01:0,1" },
		"empty day set":                 func(c *Claims) { alpha(c).U[1].X[0].D = "" },
		"change day not a unit day":     func(c *Claims) { alpha(c).U[0].C = "2026-12-02:0" },
		"index out of range":            func(c *Claims) { alpha(c).U[1].X[0].I = 5 },
		"indexes not ascending":         func(c *Claims) { u := &alpha(c).U[0]; u.X[0], u.X[1] = u.X[1], u.X[0] },
		"coordinates not sorted":        func(c *Claims) { g := alpha(c); g.P[0], g.P[1] = g.P[1], g.P[0] },
		"orphan coordinate":             func(c *Claims) { g := alpha(c); g.U = g.U[1:] },
		"unit without coordinates":      func(c *Claims) { alpha(c).U[1].X = []ClaimUnitCoord{} },
		"units not sorted":              func(c *Claims) { g := alpha(c); g.U[0], g.U[1] = g.U[1], g.U[0] },
		"unit reference not clean":      func(c *Claims) { alpha(c).U[1].R = "chats/synth-c2 " },
		"coordinate not clean":          func(c *Claims) { alpha(c).P[0].RK = "Chats" },
		"negative truncated count":      func(c *Claims) { alpha(c).Tr = -1 },
		"key out of domain with its id": func(c *Claims) { g := alpha(c); g.K = bogus; g.ID = ClaimGroupID(bogus) },
	}
	for name, mutate := range cases {
		c := build()
		mutate(c)
		if ok, why := c.ReadableFor(ev); ok || why != ClaimsUnreadableGroups {
			t.Fatalf("%s: readable %v %q", name, ok, why)
		}
	}
}
