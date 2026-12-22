package curate

// Applicability provenance-extraction tests. Every fixture here is
// synthetic: English invented sentences, "synth-" ids
// and placeholder names. The tests are offline and make zero model calls.
//
// Default scope writing stays byte-identical to the legacy path (an empty model scope is
// still filled with [global] by scopesOf) while adding the transitional
// Entry.ScopeDefaulted marker, set only for daily/21+ answers whose
// model scope names no place. The roster byte-baseline with the expanded
// mixed population is compared in roster_baseline_test.go.

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

// e2Line builds one synthetic line the way production parsers represent it.
func e2Line(n int, body string) norm.Line {
	return norm.Line{N: n, Speaker: norm.Me, Body: body}
}

// e2ProvenanceUnit is the tag-rich synthetic direct-human chat used by the
// request-wiring and shared-source tests.
func e2ProvenanceUnit() (*Unit, triage.Decision) {
	u := &Unit{
		Ref:    "chats/synth-e2-chat",
		Entity: "chats",
		Day:    "2026-12-06",
		Meta: kbsrc.Meta{ID: "synth-e2-chat", Kind: "dm", Name: "Synth E2 DM", Space: "synth-space",
			Tags: []string{"workspace:synth-ws", "session_class:direct_human"}, People: []string{"synth-member"}},
		Lines: []norm.Line{e2Line(1, "synthetic line about the rollback rule")},
		Who:   map[int]string{1: entry.WhoSelf},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	return u, d
}

// TestScopesOfDefaultGlobalMatchesMain pins default scope writing:
// an empty/blank scope (or a time-only token that globalScope still classifies
// as global) fills [ScopeGlobal], with the Tools+object anchor preserved. The
// ScopeDefaulted marker is tested separately.
func TestScopesOfDefaultGlobalMatchesMain(t *testing.T) {
	knownTable := &known{byName: map[string][]string{"synth-project-alpha": []string{"projects/synth-proj-a"}}}
	cases := []struct {
		name   string
		f      entry.Facet
		scope  string
		object string
		k      *known
		want   []entry.Scope
	}{
		{"empty interaction defaults global", entry.Interaction, "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"blank scope defaults global", entry.Judgement, "   ", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"empty workflow defaults global even with object", entry.Workflow, "", "synth-object", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"empty tools scope anchors the required object", entry.Tools, "", "synth-machine", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "synth-machine"}}},
		{"empty tools scope without object defaults global", entry.Tools, "", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"explicit global stays global", entry.Interaction, "global", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"chinese global token stays global", entry.Interaction, "全局", "", nil,
			[]entry.Scope{{Kind: entry.ScopeGlobal}}},
		{"global on tools with object still anchors object", entry.Tools, "global", "synth-machine", nil,
			[]entry.Scope{{Kind: entry.ScopeObject, Name: "synth-machine"}}},
		{"runtime name maps to runtime", entry.Interaction, "dsh", "", &known{},
			[]entry.Scope{{Kind: entry.ScopeRuntime, Name: "dsh"}}},
		{"known project name maps to project", entry.Interaction, "synth-project-alpha", "", knownTable,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "synth-project-alpha"}}},
		{"unknown named scope defaults to project", entry.Interaction, "synth-new-project", "", nil,
			[]entry.Scope{{Kind: entry.ScopeProject, Name: "synth-new-project"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := scopesOf(tc.f, tc.scope, tc.object, tc.k); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("scopesOf(%s,%q,%q) = %#v, want %#v", tc.f, tc.scope, tc.object, got, tc.want)
			}
		})
	}
}

// TestUnitProvenanceSharedSource verifies the live model-input block is
// derived through the shared package from the same values the evidence
// stamping writes (the stamping itself keeps the main unitCode/
// UnitSessionClass/unitWorkspace path unchanged).
func TestUnitProvenanceSharedSource(t *testing.T) {
	u, _ := e2ProvenanceUnit()
	st := &store.State{}
	c := &Curator{St: &store.Store{S: st}}
	prov := unitProvenance(u, st)
	if prov == nil {
		t.Fatal("expected non-nil provenance for the tag-rich unit")
	}
	wantProv := schema.Provenance{
		System:       entry.SrcChat, // chats/<id> -> S8 via the shared strict table
		Space:        "synth-space",
		Workspace:    "synth-ws",
		SessionClass: string(entry.SessionDirectHuman),
	}
	if *prov != wantProv {
		t.Fatalf("unitProvenance = %+v, want %+v", *prov, wantProv)
	}

	ev := []obsEvidence{{
		Evidence: store.Evidence{
			N: 1, Speaker: "我", Quote: "synthetic line about the rollback rule",
		},
		who: entry.WhoSelf,
	}}
	got := c.entryEvidenceWith(u, nil, nil, false, ev, nil)
	if len(got) != 1 {
		t.Fatalf("evidence rows = %d, want 1", len(got))
	}
	x := got[0]
	if x.Source != prov.System || x.Space != prov.Space || x.Workspace != prov.Workspace ||
		string(x.SessionClass) != prov.SessionClass {
		t.Fatalf("evidence provenance %q/%q/%q/%q does not match input provenance %+v",
			x.Source, x.Space, x.Workspace, x.SessionClass, *prov)
	}

	// Agent-session fallback: workspace from the registered session's project
	// directory basename and the rich classifier's session class.
	au := &Unit{
		Ref:    "agents/synth-agent-1",
		Entity: "agents",
		Day:    "2026-12-06",
		Meta:   kbsrc.Meta{ID: "synth-agent-1", Kind: "agent", Name: "Synth Coding Agent"},
		Lines:  []norm.Line{e2Line(1, "synthetic task line")},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	st2 := &store.State{SeenSessions: map[string]*store.SeenSession{
		"synth-agent-1": {Project: "/synthetic-root/projects/synth-proj-beta", SessionClass: entry.SessionCodingAgent},
	}}
	ap := unitProvenance(au, st2)
	if ap == nil {
		t.Fatal("expected agent provenance")
	}
	if ap.System != entry.SrcAgent || ap.Workspace != "synth-proj-beta" ||
		ap.SessionClass != string(entry.SessionCodingAgent) || ap.Space != "" {
		t.Fatalf("agent provenance = %+v, want S3 / synth-proj-beta / coding_agent / empty space", *ap)
	}

	// A unit with no identifiable reference yields no block (no guessed S8).
	empty := &Unit{Ref: "", Meta: kbsrc.Meta{}}
	if p := unitProvenance(empty, &store.State{}); p != nil {
		t.Fatalf("empty unit must yield nil provenance, got %+v", p)
	}
	// Empty ref with Kind=="segments" is identifiable -> S4 / coding_agent.
	seg := &Unit{Ref: "", Meta: kbsrc.Meta{Kind: "segments"}}
	if p := unitProvenance(seg, &store.State{}); p == nil || p.System != entry.SrcTools || p.SessionClass != string(entry.SessionCodingAgent) {
		t.Fatalf("segments kind with empty ref = %+v, want S4 / coding_agent", p)
	}
	// Plain chat with by_persona tag stays SessionClass=="" (matches preclean; Derive must not re-derive).
	dmByPersona := &Unit{Ref: "chats/synth-dm", Meta: kbsrc.Meta{Kind: "dm", Tags: []string{"by_persona"}}}
	if p := unitProvenance(dmByPersona, &store.State{}); p == nil || p.System != entry.SrcChat || p.SessionClass != "" {
		t.Fatalf("plain chat with by_persona = %+v, want S8 / empty session_class", p)
	}
}

// TestUnitCodeMatchesMain verifies unitCode returns the expected legacy
// source code for every branch, including empty ref with kind=segments,
// bare IDs without a slash, leading spaces, and unknown prefixes.
func TestUnitCodeMatchesMain(t *testing.T) {
	cases := []struct {
		ref  string
		kind string
		want string
	}{
		{"chats/persona-synth-1", "", entry.SrcAssistant},
		{"chats/persona-synth-1", "segments", entry.SrcAssistant},
		{"agents/synth-agent-1", "", entry.SrcAgent},
		{"agents/synth-agent-1", "segments", entry.SrcAgent},
		{"segments/synth-seg-1", "", entry.SrcTools},
		{"chats/synth-seg", "segments", entry.SrcTools},
		{"", "segments", entry.SrcTools},
		{"asks/synth-ask-1", "", entry.SrcAsk},
		{"todos/synth-todo-1", "", entry.SrcTodo},
		{"about/synth-about", "", entry.SrcAbout},
		{"memory/synth-mem", "", entry.SrcMemory},
		{"recordings/synth-rec", "", entry.SrcRecording},
		{"ledger/synth-ledger", "", entry.SrcLedger},
		{"chats/synth-dm", "", entry.SrcChat},
		{"persona-bare-id", "", entry.SrcChat},  // bare ID without chats/ prefix -> S8 on main
		{"synth-bare-chat", "", entry.SrcChat},  // bare ID -> S8 on main
		{"", "", entry.SrcChat},                 // empty -> S8 fallback on main
		{"external/synth-x", "", entry.SrcChat}, // unknown prefix -> S8 fallback on main
		{" chats/persona-1", "", entry.SrcChat}, // leading space -> did not match prefix on main
		{"", " segments ", entry.SrcChat},       // padded kind -> did not match == "segments" on main
	}
	for _, tc := range cases {
		u := &Unit{Ref: tc.ref, Meta: kbsrc.Meta{Kind: tc.kind}}
		if got := unitCode(u); got != tc.want {
			t.Errorf("unitCode(ref=%q, kind=%q) = %q, want %q (main parity)", tc.ref, tc.kind, got, tc.want)
		}
	}
}

// TestDigestRequestCarriesProvenance drives the real request builder and
// decodes the JSON the model would receive.
func TestDigestRequestCarriesProvenance(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	u, d := e2ProvenanceUnit()
	owner := []string{"Synth Owner"}
	b := c.builder(u.Day, owner)
	req, key := c.digestRequest(b, u, d, owner, nil)
	if key == "" {
		t.Fatal("digestRequest returned an empty ledger key")
	}
	if req.System != prompts.Daily {
		t.Fatal("request system prompt is not the embedded daily prompt")
	}
	if !schema.DailyAtLeast(schema.DailyPrompt, 21) {
		t.Fatalf("DailyPrompt = %q, want daily/21 or later", schema.DailyPrompt)
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		t.Fatalf("decode request user JSON: %v\n%s", err, req.User)
	}
	if in.Provenance == nil {
		t.Fatalf("request JSON has no provenance block: %s", req.User)
	}
	want := &schema.Provenance{
		System:       entry.SrcChat,
		Space:        "synth-space",
		Workspace:    "synth-ws",
		SessionClass: string(entry.SessionDirectHuman),
	}
	if !reflect.DeepEqual(in.Provenance, want) {
		t.Fatalf("request provenance = %+v, want %+v", in.Provenance, want)
	}
	for _, fragment := range []string{`"provenance":{`, `"system":"S8"`, `"space":"synth-space"`,
		`"workspace":"synth-ws"`, `"session_class":"direct_human"`} {
		if !bytes.Contains([]byte(req.User), []byte(fragment)) {
			t.Errorf("request JSON missing %s in %s", fragment, req.User)
		}
	}
}

// TestCheckObservationDefaultsEmptyScopeToGlobal drives one scope-less
// observation through checkObservation: the entry keeps the default global
// scope (Scopes == [global]); the ScopeDefaulted marker is attached later
// by ingestObservations from the answer's prompt version (covered by
// TestReplayPromptVersionMarkerAndOrigin).
func TestCheckObservationDefaultsEmptyScopeToGlobal(t *testing.T) {
	c := &Curator{Cfg: Config{Language: "en"}}
	u := &Unit{
		Ref:    "chats/persona-synth-e2",
		Entity: "chats",
		Day:    "2026-12-06",
		Meta:   kbsrc.Meta{Kind: "assistant", Name: "Synth E2 Assistant Chat", Space: "synth-space", Tags: []string{"workspace:synth-ws"}},
		Lines:  []norm.Line{e2Line(1, "Before merging, show me the rollback plan first.")},
		Who:    map[int]string{1: entry.WhoSelf},
	}
	w := &verify.Window{
		Chat:  u.Ref,
		Day:   u.Day,
		Kind:  "assistant",
		All:   map[int]norm.Line{1: u.Lines[0]},
		Shown: map[int]bool{1: true},
	}
	o := schema.Observation{
		Facet:      string(entry.Interaction),
		Text:       "Before merging a change, the assistant must show the rollback plan first.",
		Situation:  "A change is ready to merge",
		Choice:     "Show the rollback plan and wait for approval before merging",
		Domain:     entry.Work,
		Confidence: "high",
		Evidence:   []schema.Evidence{{N: 1, Quote: "show me the rollback plan first"}},
		Impact:     schema.ObsImpact{Moment: "every_turn", Action: "Show the rollback plan before merging"},
	}
	r := c.checkObservation(w, u, nil, triage.TierOwn, o)
	if r.rej != "" {
		t.Fatalf("scope-less observation rejected: %s %s", r.rej, r.note)
	}
	if r.e == nil {
		t.Fatal("checkObservation returned no entry")
	}
	wantScopes := []entry.Scope{{Kind: entry.ScopeGlobal}}
	if !reflect.DeepEqual(r.e.Scopes, wantScopes) {
		t.Fatalf("scopes = %+v, want main default %+v", r.e.Scopes, wantScopes)
	}
	if r.e.ScopeDefaulted {
		t.Fatal("checkObservation must not set the marker without the answer prompt version")
	}
}

// TestReplayPromptVersionMarkerAndOrigin verifies replay prompt-version handling:
// the same scope-less answer replayed as daily/20 keeps the legacy
// OriginVersion and never sets ScopeDefaulted (byte-stable legacy entries),
// while a daily/21 ingestion sets the marker and labels the entry with the
// answer's own version.
func TestReplayPromptVersionMarkerAndOrigin(t *testing.T) {
	answer := func() string {
		b, err := json.Marshal(schema.DailyOutput{
			Observations: []schema.Observation{{
				Facet:      string(entry.Interaction),
				Text:       "Before merging a change, the assistant must show the rollback plan first.",
				Situation:  "A change is ready to merge",
				Choice:     "Show the rollback plan and wait for approval before merging",
				Domain:     entry.Work,
				Confidence: "high",
				Evidence:   []schema.Evidence{{N: 1, Quote: "show me the rollback plan first"}},
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "Show the rollback plan before merging"},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	runIngest := func(promptVer string) *entry.Entry {
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en" // synthetic English answer; avoid the zh-Hans default language gate
		u := &Unit{
			Ref:    "chats/persona-synth-e2",
			Entity: "chats",
			Day:    "2026-12-06",
			Meta:   kbsrc.Meta{Kind: "assistant", Name: "Synth E2 Assistant Chat"},
			Lines:  []norm.Line{e2Line(1, "Before merging, show me the rollback plan first.")},
			Who:    map[int]string{1: entry.WhoSelf},
		}
		d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
		b := c.builder(u.Day, []string{"Synth Owner"})
		done := &store.Done{Key: "e2-replay-" + promptVer, Step: "daily", Prompt: promptVer, Ruleset: schema.Ruleset, Day: u.Day}
		run := &store.Run{ID: "e2-replay-" + promptVer, Kind: "daily", Counts: map[string]int{}}
		// ingest records rejections in run/state and returns no error; the
		// produced entry is asserted below.
		c.ingest(b, u, d, []string{"Synth Owner"}, nil, answer(), done, run, nil)
		for _, e := range c.St.S.Entries {
			if e.Facet == entry.Interaction && e.Text != "" {
				return e
			}
		}
		t.Fatalf("no interaction entry produced for %s", promptVer)
		return nil
	}

	old := runIngest("daily/20")
	if old.OriginVersion != "daily/20@"+schema.Ruleset {
		t.Fatalf("daily/20 replay OriginVersion = %q, want daily/20@%s", old.OriginVersion, schema.Ruleset)
	}
	if old.ScopeDefaulted {
		t.Fatal("daily/20 replay must not set the transition marker")
	}
	if !reflect.DeepEqual(old.Scopes, []entry.Scope{{Kind: entry.ScopeGlobal}}) {
		t.Fatalf("daily/20 replay scopes = %+v", old.Scopes)
	}
	oldJSON, _ := json.Marshal(old)
	if bytes.Contains(oldJSON, []byte("scope_defaulted")) {
		t.Fatalf("legacy daily/20 entry JSON must omit the marker: %s", oldJSON)
	}

	cur := runIngest("daily/21")
	if cur.OriginVersion != "daily/21@"+schema.Ruleset {
		t.Fatalf("daily/21 OriginVersion = %q", cur.OriginVersion)
	}
	if !cur.ScopeDefaulted {
		t.Fatal("daily/21 scope-less answer must set ScopeDefaulted")
	}
	curJSON, _ := json.Marshal(cur)
	if !bytes.Contains(curJSON, []byte(`"scope_defaulted":true`)) {
		t.Fatalf("daily/21 entry JSON must carry the marker: %s", curJSON)
	}
}

// TestRosterMarkerInvisibleToWire proves the ScopeDefaulted marker does
// not change any byte of the Hub roster: rendering the expanded baseline
// state with every global-scope entry marked defaulted yields the identical
// wire Result as the same state without markers (the marker is internal state
// and is not mapped into the memsrc wire DTO).
func TestRosterMarkerInvisibleToWire(t *testing.T) {
	memsrc.ClearPagePoolCache()
	stPlain := e2BaselineRosterState()
	resPlain, _, err := memsrc.HubPageWith(stPlain, nil, e2BaselineExtras(), e2BaselineParams())
	if err != nil {
		t.Fatal(err)
	}
	memsrc.ClearPagePoolCache()
	stMarked := e2BaselineRosterState()
	for _, e := range stMarked.Entries {
		if hasGlobalScope(e.Scopes) {
			e.ScopeDefaulted = true
		}
	}
	resMarked, _, err := memsrc.HubPageWith(stMarked, nil, e2BaselineExtras(), e2BaselineParams())
	if err != nil {
		t.Fatal(err)
	}
	plainJSON, _ := json.Marshal(resPlain)
	markedJSON, _ := json.Marshal(resMarked)
	if !bytes.Equal(plainJSON, markedJSON) {
		t.Fatalf("ScopeDefaulted changed roster bytes:\nplain=%s\nmarked=%s", plainJSON, markedJSON)
	}
}
