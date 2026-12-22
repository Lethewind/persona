package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const coldAsOf = "2026-11-30"

func coldTestEntry(id string, status entry.Status, last string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Judgement, Grain: entry.Action, Status: status,
		Text: "synthetic note " + id, Origin: entry.Behavior,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-alpha", Day: last, N: 1, Who: entry.WhoSelf, Quote: "synthetic quote for " + id}},
		First:    last, Last: last, Updated: last + "T00:00:00Z",
	}
}

// coldFixture is a small state with one entry per rule of the cold selection.
func coldFixture(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	defer st.Unlock()
	st.S.ActiveDays = []string{"2026-10-01", coldAsOf}
	add := func(e *entry.Entry) { st.S.Entries[e.ID] = e }
	add(coldTestEntry("e-stable", entry.Stable, "2026-09-01"))
	retired := coldTestEntry("e-retired", entry.Retired, "2026-09-02")
	retired.MergedInto = "e-stable"
	add(retired)
	add(coldTestEntry("e-dormant", entry.Dormant, "2026-09-03"))
	add(coldTestEntry("e-cand-old", entry.Candidate, "2026-09-04"))
	add(coldTestEntry("e-cand-low", entry.Candidate, "2026-11-28"))
	high := coldTestEntry("e-cand-high", entry.Candidate, "2026-11-29")
	high.Flags = []string{"signal:correction"}
	add(high)
	pinned := coldTestEntry("e-cand-pinned", entry.Candidate, "2026-09-05")
	pinned.Pinned = true
	add(pinned)
	member := coldTestEntry("e-member", entry.Dormant, "2026-09-06")
	add(member)
	class := coldTestEntry("e-class", entry.Stable, "2026-09-07")
	class.Grain = entry.Class
	class.Members = []string{"e-member"}
	add(class)
	add(coldTestEntry("e-kept", entry.Dormant, "2026-09-08"))
	st.S.Digests["chats/team-alpha@2026-11-28"] = &Digest{Chat: "chats/team-alpha", Day: "2026-11-28", Key: "k1",
		Points: []Point{{Text: "synthetic point", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1}}}}, Items: []string{"i-1"}}
	st.SetColdKeep(func(*State) map[string]bool { return map[string]bool{"e-kept": true} })
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	return st, dir
}

func entryJSON(t *testing.T, e *entry.Entry) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestColdTierRoundTripIsLossless(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	before := map[string]string{}
	for id, e := range st.S.Entries {
		before[id] = entryJSON(t, e)
	}
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	rep := st.LastRetier()
	st.Unlock()
	wantCold := []string{"e-cand-low", "e-cand-old", "e-dormant", "e-member", "e-retired"}
	if rep == nil || rep.ColdEntries != len(wantCold) {
		t.Fatalf("retier report = %+v, want %d cold", rep, len(wantCold))
	}
	for _, id := range wantCold {
		if st.S.Entries[id] != nil {
			t.Fatalf("%s still hot after re-tiering", id)
		}
	}
	for _, id := range []string{"e-stable", "e-cand-high", "e-cand-pinned", "e-class", "e-kept"} {
		if st.S.Entries[id] == nil {
			t.Fatalf("%s left the hot tier", id)
		}
	}
	if st.S.Entries["e-class"].MemberSummary == nil {
		t.Fatal("e-class missing MemberSummary after member moved to cold")
	}
	if st.S.MinReaderVersion != CurrentReaderVersion {
		t.Fatalf("MinReaderVersion = %d, want %d", st.S.MinReaderVersion, CurrentReaderVersion)
	}
	if d := st.S.Digests["chats/team-alpha@2026-11-28"]; d == nil || d.Points != nil || d.Items != nil || d.Key != "k1" {
		t.Fatalf("digest body not externalized with its key kept: %+v", d)
	}

	// A fresh open reads the hot tier only; Load (offline) and AcquireCold (a pass) see every entry again.
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(re.S.Entries) != len(before)-len(wantCold) || !re.HasColdTier() || re.ColdLoaded() {
		t.Fatalf("reopen: %d hot entries, tier %v loaded %v", len(re.S.Entries), re.HasColdTier(), re.ColdLoaded())
	}
	full, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range before {
		e := full.Entries[id]
		if e == nil {
			t.Fatalf("Load lost %s", id)
		}
		if got := entryJSON(t, e); got != want {
			t.Fatalf("Load changed %s:\n got %s\nwant %s", id, got, want)
		}
	}
	if d := full.Digests["chats/team-alpha@2026-11-28"]; d == nil || len(d.Points) != 1 || len(d.Items) != 1 {
		t.Fatalf("Load lost the digest body: %+v", d)
	}
	re.SetColdKeep(func(*State) map[string]bool { return map[string]bool{"e-kept": true} })
	re.Lock()
	rel, err := re.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	if len(re.S.Entries) != len(before) {
		t.Fatalf("AcquireCold: %d entries, want %d", len(re.S.Entries), len(before))
	}
	gen := re.ColdManifest().Generation
	rel()
	if err := re.ColdErr(); err != nil {
		t.Fatal(err)
	}
	if r := re.LastRetier(); r == nil || !r.Unchanged || re.ColdManifest().Generation != gen {
		t.Fatalf("an unchanged release rewrote the tier: %+v", r)
	}
	re.Unlock()
}

// A cold entry comes back with its evidence list exactly as state.json held it: absent stays absent (null), empty
// stays empty ([]), through Load, AcquireCold and the single-entry lookup alike.
func TestColdTierKeepsAbsentAndEmptyEvidence(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	noEv := coldTestEntry("e-dormant-noev", entry.Dormant, "2026-09-09")
	noEv.Evidence = nil
	emptyEv := coldTestEntry("e-dormant-emptyev", entry.Dormant, "2026-09-10")
	emptyEv.Evidence = []entry.Evidence{}
	st.S.Entries[noEv.ID], st.S.Entries[emptyEv.ID] = noEv, emptyEv
	want := map[string]string{noEv.ID: entryJSON(t, noEv), emptyEv.ID: entryJSON(t, emptyEv)}
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	if st.S.Entries[noEv.ID] != nil || st.S.Entries[emptyEv.ID] != nil {
		t.Fatal("the dormant entries stayed hot")
	}
	st.Unlock()
	check := func(how string, get func(id string) *entry.Entry) {
		t.Helper()
		for id, w := range want {
			e := get(id)
			if e == nil {
				t.Fatalf("%s lost %s", how, id)
			}
			if got := entryJSON(t, e); got != w {
				t.Fatalf("%s changed %s:\n got %s\nwant %s", how, id, got, w)
			}
		}
	}
	full, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	check("Load", func(id string) *entry.Entry { return full.Entries[id] })
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	check("FaultIn", func(id string) *entry.Entry {
		re.Lock()
		defer re.Unlock()
		e, err := re.FaultIn(id)
		if err != nil {
			t.Fatal(err)
		}
		return e
	})
	re2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re2.Lock()
	rel, err := re2.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	check("AcquireCold", func(id string) *entry.Entry { return re2.S.Entries[id] })
	rel()
	re2.Unlock()
}

// A write outside a pass that brought the cold tier in (EnsureColdFor) is committed by Save as a re-tiering: the tier
// leaves memory, state.json is the hot one again, and hot ∪ cold still holds every entry as it was.
func TestColdTierSaveOutsidePassRetiers(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	before := map[string]string{}
	for id, e := range st.S.Entries {
		before[id] = entryJSON(t, e)
	}
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	hot := len(st.S.Entries)
	if err := st.EnsureColdFor("e-dormant"); err != nil {
		t.Fatal(err)
	}
	if !st.ColdLoaded() || len(st.S.Entries) != len(before) {
		t.Fatalf("EnsureColdFor: loaded %v with %d entries", st.ColdLoaded(), len(st.S.Entries))
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if st.ColdLoaded() || len(st.S.Entries) != hot {
		t.Fatalf("Save outside a pass: loaded %v with %d hot entries, want %d", st.ColdLoaded(), len(st.S.Entries), hot)
	}
	st.Unlock()
	full, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range before {
		if e := full.Entries[id]; e == nil || entryJSON(t, e) != want {
			t.Fatalf("after the re-tiering save %s is %v", id, e)
		}
	}
}

func TestColdTierHotWinsAndForgetDoesNotResurrect(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	// A crash after a pass saved state.json with the cold tier loaded leaves an id in both tiers: hot wins.
	rel, err := st.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["e-dormant"].Text = "edited while loaded"
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	relRe, err := re.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	if got := re.S.Entries["e-dormant"].Text; got != "edited while loaded" {
		t.Fatalf("hot copy lost to the cold one: %q", got)
	}
	// Forget a cold entry: after RetierHeld neither tier holds it, and the old segment files are gone.
	oldMan := re.ColdManifest()
	delete(re.S.Entries, "e-cand-old")
	if err := re.RetierHeld(); err != nil {
		t.Fatal(err)
	}
	relRe()
	re.Unlock()
	_ = rel
	full, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if full.Entries["e-cand-old"] != nil {
		t.Fatal("a forgotten cold entry came back")
	}
	if full.Entries["e-dormant"] == nil || full.Entries["e-dormant"].Text != "edited while loaded" {
		t.Fatalf("e-dormant after re-tiering: %+v", full.Entries["e-dormant"])
	}
	newMan := re.ColdManifest()
	for _, seg := range oldMan.Segments {
		if slices.ContainsFunc(newMan.Segments, func(s ColdSegment) bool { return s.File == seg.File }) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ColdDirName, seg.File)); !os.IsNotExist(err) {
			t.Fatalf("old segment %s left behind (%v)", seg.File, err)
		}
	}
}

func TestColdTierStateKeepsOlderShapeAndFilesArePrivate(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The hot state.json is a plain State: every top-level key is one the State type has always had.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	ty := reflect.TypeOf(State{})
	for i := range ty.NumField() {
		if tag := strings.Split(ty.Field(i).Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			known[tag] = true
		}
	}
	for k := range top {
		if !known[k] {
			t.Fatalf("state.json has a key an older binary does not know: %q", k)
		}
	}
	var plain State
	if err := json.Unmarshal(raw, &plain); err != nil {
		t.Fatalf("state.json does not decode as a plain State: %v", err)
	}
	if plain.Entries["e-stable"] == nil || plain.Entries["e-dormant"] != nil {
		t.Fatal("plain decode does not see the hot tier")
	}
	files := []string{filepath.Join(dir, "state.json"), filepath.Join(dir, ColdDirName, ColdManifestName)}
	for _, seg := range st.ColdManifest().Segments {
		files = append(files, filepath.Join(dir, ColdDirName, seg.File))
	}
	for _, p := range files {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v, want 0600", p, fi.Mode().Perm())
		}
	}
}

func TestColdTierRejectsTamperedSegmentAndRehydrates(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	var entriesSeg string
	for _, seg := range st.ColdManifest().Segments {
		if seg.Kind == "entries" {
			entriesSeg = filepath.Join(dir, ColdDirName, seg.File)
		}
	}
	good, err := os.ReadFile(entriesSeg)
	if err != nil {
		t.Fatal(err)
	}
	bad := []byte(strings.Replace(string(good), "synthetic note", "Synthetic note", 1))
	if err := os.WriteFile(entriesSeg, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	if _, err := re.AcquireCold(); err == nil {
		t.Fatal("a tampered segment was loaded")
	}
	re.Unlock()
	if err := os.WriteFile(entriesSeg, good, 0o600); err != nil {
		t.Fatal(err)
	}
	re2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re2.Lock()
	if err := re2.Rehydrate(); err != nil {
		t.Fatal(err)
	}
	re2.Unlock()
	if _, err := os.Stat(filepath.Join(dir, ColdDirName, ColdManifestName)); !os.IsNotExist(err) {
		t.Fatalf("manifest left after rehydrate: %v", err)
	}
	var plain State
	raw, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if err := json.Unmarshal(raw, &plain); err != nil {
		t.Fatal(err)
	}
	if len(plain.Entries) != 10 || plain.Digests["chats/team-alpha@2026-11-28"] == nil || len(plain.Digests["chats/team-alpha@2026-11-28"].Points) != 1 {
		t.Fatalf("rehydrated state.json: %d entries, digest %+v", len(plain.Entries), plain.Digests["chats/team-alpha@2026-11-28"])
	}
}

func TestColdTierFaultInAndEnsure(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	if err := st.Retier(coldAsOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Lock()
	defer re.Unlock()
	e, err := re.FaultIn("e-dormant")
	if err != nil || e == nil || len(e.Evidence) != 1 || re.S.Entries["e-dormant"] == nil {
		t.Fatalf("FaultIn: %+v %v", e, err)
	}
	if v, ok, err := re.Entries().Entry("e-cand-old"); err != nil || !ok || v.ID != "e-cand-old" {
		t.Fatalf("EntryView cold lookup: %v %v %v", v, ok, err)
	}
	if err := re.EnsureColdFor("e-stable"); err != nil || re.ColdLoaded() {
		t.Fatalf("EnsureColdFor a hot id loaded the tier: %v", err)
	}
	if err := re.EnsureColdFor("e-retired"); err != nil || !re.ColdLoaded() || re.S.Entries["e-retired"] == nil {
		t.Fatalf("EnsureColdFor a cold id: %v loaded %v", err, re.ColdLoaded())
	}
	if got := re.S.TemplateQuotes(); len(got) != 0 {
		t.Fatalf("no template quotes expected, got %v", got)
	}
}

func TestColdTierSmallStateStaysSingleFile(t *testing.T) {
	st, dir := coldFixture(t)
	st.Lock()
	rel, err := st.AcquireCold()
	if err != nil {
		t.Fatal(err)
	}
	rel()
	st.Unlock()
	if st.HasColdTier() {
		t.Fatal("a release wrote a cold tier for a small state")
	}
	if _, err := os.Stat(filepath.Join(dir, ColdDirName)); !os.IsNotExist(err) {
		t.Fatalf("cold directory created for a small state: %v", err)
	}
}

func TestColdEligibleRules(t *testing.T) {
	cases := []struct {
		name string
		e    *entry.Entry
		want bool
	}{
		{"stable stays", coldTestEntry("a", entry.Stable, "2026-01-01"), false},
		{"dormant goes", coldTestEntry("b", entry.Dormant, "2026-11-29"), true},
		{"old candidate goes", coldTestEntry("c", entry.Candidate, "2026-10-01"), true},
		{"recent low-signal candidate goes", coldTestEntry("d", entry.Candidate, "2026-11-29"), true},
		{"recent repeated self-correction stays", func() *entry.Entry {
			e := coldTestEntry("e", entry.Candidate, "2026-11-29")
			e.Type = "correction"
			e.Count = 2
			return e
		}(), false},
		{"recent single correction-typed candidate goes", func() *entry.Entry {
			e := coldTestEntry("e2", entry.Candidate, "2026-11-29")
			e.Type = "correction"
			return e
		}(), true},
		{"recent correction signal stays", func() *entry.Entry {
			e := coldTestEntry("e3", entry.Candidate, "2026-11-29")
			e.Flags = []string{"signal:correction"}
			return e
		}(), false},
		{"recent durable stays", func() *entry.Entry {
			e := coldTestEntry("f", entry.Candidate, "2026-11-29")
			e.Flags = []string{"durable"}
			return e
		}(), false},
		{"stable people stays", func() *entry.Entry {
			e := coldTestEntry("g-stable", entry.Stable, "2026-01-01")
			e.Facet = entry.People
			return e
		}(), false},
		{"dormant people goes cold", func() *entry.Entry {
			e := coldTestEntry("g-dormant", entry.Dormant, "2026-01-01")
			e.Facet = entry.People
			return e
		}(), true},
		{"retired people goes cold", func() *entry.Entry {
			e := coldTestEntry("g-retired", entry.Retired, "2026-01-01")
			e.Facet = entry.People
			return e
		}(), true},
		{"ledger-linked stays", func() *entry.Entry {
			e := coldTestEntry("h", entry.Dormant, "2026-01-01")
			e.LedgerRef = "R-1"
			return e
		}(), false},
		{"deleted stays", func() *entry.Entry {
			e := coldTestEntry("i", entry.Retired, "2026-01-01")
			e.Deleted = true
			return e
		}(), false},
	}
	for _, c := range cases {
		if got := ColdEligible(c.e, coldAsOf); got != c.want {
			t.Errorf("%s: ColdEligible = %v, want %v", c.name, got, c.want)
		}
	}
}
