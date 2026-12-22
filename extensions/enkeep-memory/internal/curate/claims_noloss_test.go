package curate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func fillReflectCurateValue(v reflect.Value, depth int) {
	if !v.CanSet() || depth > 8 {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("synth-library")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(2)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(2)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.25)
	case reflect.Slice:
		sl := reflect.MakeSlice(v.Type(), 1, 1)
		fillReflectCurateValue(sl.Index(0), depth+1)
		v.Set(sl)
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), 1)
		k := reflect.New(v.Type().Key()).Elem()
		val := reflect.New(v.Type().Elem()).Elem()
		fillReflectCurateValue(k, depth+1)
		fillReflectCurateValue(val, depth+1)
		m.SetMapIndex(k, val)
		v.Set(m)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillReflectCurateValue(p.Elem(), depth+1)
		v.Set(p)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fillReflectCurateValue(v.Field(i), depth+1)
			}
		}
	}
}

func makeFullClaimsEntryForNoLoss(t *testing.T, id string) *entry.Entry {
	t.Helper()
	e := &entry.Entry{}
	fillReflectCurateValue(reflect.ValueOf(e).Elem(), 0)
	e.ID = id
	e.Facet = entry.Interaction
	e.Grain = entry.Action
	e.Status = entry.Candidate
	e.Origin = entry.Behavior
	e.Evidence = []entry.Evidence{
		{
			Source:       entry.SrcChat,
			Ref:          "chats/garden-club",
			Day:          "2026-12-01",
			N:            1,
			Seq:          1,
			Speaker:      "gardener",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        "check greenhouse vents at sunrise",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Workspace:    "garden-ws",
			Space:        "greenhouse",
		},
	}
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		"sunrise check",
		"",
		"chats/garden-club",
		"2026-12-01",
		false,
		[]entry.ClaimCoord{{
			S:   entry.SrcChat,
			Sp:  "greenhouse",
			Ws:  "garden-ws",
			Cls: string(entry.SessionDirectHuman),
			Au:  string(entry.AuthDirectSelfStatement),
			Ro:  "user",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatal(err)
	}
	c.SetSeen(e.Evidence)
	e.Claims = c

	rv := reflect.ValueOf(e).Elem()
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		if !sf.IsExported() {
			continue
		}
		if rv.Field(i).IsZero() {
			t.Fatalf("Entry.%s is zero in reflective fixture", sf.Name)
		}
	}
	return e
}

func assertClaimsByteEqual(t *testing.T, label string, got, want *entry.Claims) {
	t.Helper()
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s marshal got: %v", label, err)
	}
	wb, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s marshal want: %v", label, err)
	}
	if string(gb) != string(wb) {
		t.Fatalf("%s Claims mismatch:\ngot =%s\nwant=%s", label, gb, wb)
	}
}

func TestStoreAndReplayClaimsNoLoss(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")

	full := makeFullClaimsEntryForNoLoss(t, "e-noloss-full")
	wantClaims := full.Claims.Clone()

	// 1. Store.Save + Store.Open + State.Clone + ReadProjection + InternEntry.
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Entries[full.ID] = full
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	clonedState, err := st.S.Clone(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	proj := st.S.ReadProjection(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
	st.Unlock()

	assertClaimsByteEqual(t, "State.Clone", clonedState.Entries[full.ID].Claims, wantClaims)
	assertClaimsByteEqual(t, "State.ReadProjection", proj.Entries[full.ID].Claims, wantClaims)

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "Store.Open", reopened.S.Entries[full.ID].Claims, wantClaims)
	store.InternEntry(reopened.S.Entries[full.ID])
	assertClaimsByteEqual(t, "store.InternEntry", reopened.S.Entries[full.ID].Claims, wantClaims)

	// 2. Cold tier: RetierStreaming -> LookupColdOnly -> FaultInBatch.
	coldEntry := &entry.Entry{
		ID:       "e-noloss-cold",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "archive potting soil receipts in the garden binder",
		Status:   entry.Dormant,
		Origin:   entry.Behavior,
		First:    "2026-09-01",
		Last:     "2026-09-01",
		Count:    1,
		Updated:  "2026-09-01T08:00:00Z",
		Evidence: full.Evidence,
		Claims:   wantClaims.Clone(),
	}
	reopened.Lock()
	reopened.S.Entries[coldEntry.ID] = coldEntry
	if err := reopened.RetierStreaming("2026-12-06"); err != nil {
		reopened.Unlock()
		t.Fatalf("RetierStreaming: %v", err)
	}
	reopened.Unlock()

	reopened2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, inHot := reopened2.S.Entries[coldEntry.ID]; inHot {
		t.Fatal("expected coldEntry to be tiered off hot Entries")
	}
	coldFound, ok, err := reopened2.LookupColdOnly(coldEntry.ID)
	if err != nil || !ok || coldFound == nil {
		t.Fatalf("LookupColdOnly = (%v, %v, %v)", coldFound, ok, err)
	}
	assertClaimsByteEqual(t, "LookupColdOnly", coldFound.Claims, wantClaims)

	faulted, err := reopened2.FaultInBatch(map[string]bool{coldEntry.ID: true})
	if err != nil || faulted[coldEntry.ID] == nil {
		t.Fatalf("FaultInBatch = (%v, %v)", faulted, err)
	}
	assertClaimsByteEqual(t, "FaultInBatch", faulted[coldEntry.ID].Claims, wantClaims)

	// 3. ReplayEntries on v1 full, v2 full, and v2 field patch events.
	v1Raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries([]entry.Event{
		{V: 1, At: "2026-12-01T08:00:00Z", Kind: entry.EvCreate, Entry: full.ID, Data: v1Raw},
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-02T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: full.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{Text: entry.StrPtr("updated wording")}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "ReplayEntries v1+v2patch", replayed[full.ID].Claims, wantClaims)

	// 4. LiveDelta overlay must merge incoming Claims onto an existing entry with Claims.
	baseEntry := &entry.Entry{
		ID:       "e-noloss-overlay",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "water herbs before noon",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		First:    "2026-12-01",
		Last:     "2026-12-01",
		Count:    1,
		Updated:  "2026-12-01T08:00:00Z",
		Evidence: full.Evidence,
		Claims:   wantClaims.Clone(),
	}
	incEv := []entry.Evidence{
		{
			Source:       entry.SrcChat,
			Ref:          "chats/kitchen-notes",
			Day:          "2026-12-05",
			N:            4,
			Seq:          1,
			Speaker:      "cook",
			Who:          entry.WhoSelf,
			Role:         "user",
			Quote:        "water kitchen herbs before noon",
			SessionClass: entry.SessionDirectHuman,
			Authority:    entry.AuthDirectSelfStatement,
			Workspace:    "kitchen-ws",
			Space:        "kitchen",
		},
	}
	incClaims := entry.NewClaims()
	incObs, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Kitchen"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		"noon check",
		"",
		"chats/kitchen-notes",
		"2026-12-05",
		false,
		[]entry.ClaimCoord{{
			S:   entry.SrcChat,
			Sp:  "kitchen",
			Ws:  "kitchen-ws",
			Cls: string(entry.SessionDirectHuman),
			Au:  string(entry.AuthDirectSelfStatement),
			Ro:  "user",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := incClaims.Observe(incObs); err != nil {
		t.Fatal(err)
	}
	incClaims.SetSeen(incEv)

	incEntry := &entry.Entry{
		ID:       baseEntry.ID,
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     baseEntry.Text,
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		First:    "2026-12-05",
		Last:     "2026-12-05",
		Count:    1,
		Updated:  "2026-12-05T09:00:00Z",
		Evidence: incEv,
		Claims:   incClaims,
	}
	baseState := &store.State{
		Entries: map[string]*entry.Entry{baseEntry.ID: baseEntry},
	}
	snap := &store.LiveDeltaSnapshot{
		Gen:    1,
		MaxSeq: 1,
		Events: []store.LiveDeltaEvent{
			{
				Seq:     1,
				EventID: "ld-noloss-1",
				Kind:    store.LiveDeltaFastObserve,
				At:      "2026-12-05T09:00:00Z",
				Day:     "2026-12-05",
				Entry:   incEntry,
			},
		},
	}
	overlaid, _, _ := store.ApplyLiveDeltaOverlay(baseState, snap)
	gotOverlay := overlaid.Entries[baseEntry.ID]
	if gotOverlay == nil || gotOverlay.Claims == nil {
		t.Fatal("ApplyLiveDeltaOverlay dropped Claims")
	}
	if ok, why := gotOverlay.Claims.ReadableFor(gotOverlay.Evidence); !ok {
		t.Fatalf("ApplyLiveDeltaOverlay Claims not readable for merged evidence: %s", why)
	}
	if !gotOverlay.Claims.HasUnitDay("chats/garden-club", "2026-12-01") || !gotOverlay.Claims.HasUnitDay("chats/kitchen-notes", "2026-12-05") {
		t.Fatalf("ApplyLiveDeltaOverlay did not merge both units' claims: %+v", gotOverlay.Claims)
	}
}

func TestStoreLegacyStateWithoutClaimsByteIdentical(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Entries["e-legacy-1"] = &entry.Entry{
		ID:       "e-legacy-1",
		Facet:    entry.World,
		Grain:    entry.Action,
		Text:     "seed packets are stored in the cedar chest",
		Domain:   entry.Life,
		Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:    "2026-11-20",
		Last:     "2026-11-20",
		Count:    1,
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Updated:  "2026-11-20T09:00:00Z",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/garden-club", Day: "2026-11-20", N: 1, Speaker: "gardener", Who: entry.WhoSelf, Role: "user", Quote: "seed packets are in the cedar chest"}},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	before, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.S.Entries["e-legacy-1"].Claims != nil {
		t.Fatal("legacy entry must remain Claims=nil after Open")
	}
	reopened.Lock()
	if err := reopened.Save(); err != nil {
		reopened.Unlock()
		t.Fatal(err)
	}
	reopened.Unlock()

	after, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("legacy state without claims changed across Open+Save:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestEventPatchClaimsReplayByteIdentical(t *testing.T) {
	ev1 := entry.Evidence{
		Source:       entry.SrcChat,
		Ref:          "chats/garden-club",
		Day:          "2026-12-01",
		N:            1,
		Seq:          1,
		Speaker:      "gardener",
		Who:          entry.WhoSelf,
		Role:         "user",
		Quote:        "mist greenhouse ferns before sunrise",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
		Workspace:    "garden-ws",
		Space:        "greenhouse",
	}
	ev2 := entry.Evidence{
		Source:       entry.SrcChat,
		Ref:          "chats/library-desk",
		Day:          "2026-12-02",
		N:            2,
		Seq:          1,
		Speaker:      "librarian",
		Who:          entry.WhoSelf,
		Role:         "user",
		Quote:        "file botanical charts by season",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
		Workspace:    "reading-ws",
		Space:        "library",
		Era:          entry.EraHistory,
	}
	ev3 := entry.Evidence{
		Source:       entry.SrcChat,
		Ref:          "chats/garden-club",
		Day:          "2026-12-03",
		N:            3,
		Seq:          1,
		Speaker:      "gardener",
		Who:          entry.WhoSelf,
		Role:         "user",
		Quote:        "check potting bench before noon",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
		Workspace:    "garden-ws",
		Space:        "greenhouse",
	}

	kGarden := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true}
	kLib := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "ReadingRoom"}}, Ss: entry.ClaimStated, D: true}
	coordG := entry.ClaimCoord{S: entry.SrcChat, Sp: "greenhouse", Ws: "garden-ws", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}
	coordL := entry.ClaimCoord{S: entry.SrcChat, Sp: "library", Ws: "reading-ws", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user", Era: entry.EraHistory}

	o1, err := entry.NewClaimObs(kGarden, "", "", ev1.Ref, ev1.Day, false, []entry.ClaimCoord{coordG})
	if err != nil {
		t.Fatal(err)
	}
	o2, err := entry.NewClaimObs(kLib, "", "", ev2.Ref, ev2.Day, false, []entry.ClaimCoord{coordL})
	if err != nil {
		t.Fatal(err)
	}
	o3, err := entry.NewClaimObs(kGarden, "", "", ev3.Ref, ev3.Day, false, []entry.ClaimCoord{coordG})
	if err != nil {
		t.Fatal(err)
	}

	direct := entry.NewClaims()
	p1, err := direct.Observe(o1)
	if err != nil {
		t.Fatal(err)
	}
	direct.SetSeen([]entry.Evidence{ev1})
	baseEntry := &entry.Entry{
		ID:       "e-patch-parity",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "mist greenhouse ferns before sunrise",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		First:    "2026-12-01",
		Last:     "2026-12-01",
		Count:    1,
		Updated:  "2026-12-01T08:00:00Z",
		Evidence: []entry.Evidence{ev1},
		Claims:   direct.Clone(),
	}

	// Apply directly: observe o2, observe o3, forget day (garden-club, Dec 01), forget era history.
	p2, err := direct.Observe(o2)
	if err != nil {
		t.Fatal(err)
	}
	p3, err := direct.Observe(o3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := direct.ForgetDay(ev1.Ref, ev1.Day); err != nil {
		t.Fatal(err)
	}
	if _, err := direct.ForgetEra(entry.EraHistory); err != nil {
		t.Fatal(err)
	}
	direct.SetSeen([]entry.Evidence{ev3})

	// Replay the exact same sequence through v2 EventPatch records.
	evs := []entry.Event{
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-01T08:00:00Z",
			Kind:  entry.EvCreate,
			Entry: baseEntry.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{Entry: baseEntry}),
		},
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-02T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: baseEntry.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{EvAdd: []entry.Evidence{ev2}, ClObs: []entry.ClaimObs{p2}}),
		},
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-03T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: baseEntry.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{EvAdd: []entry.Evidence{ev3}, ClObs: []entry.ClaimObs{p3}}),
		},
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-04T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: baseEntry.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{
				EvSet:    []entry.Evidence{ev2, ev3},
				ClForget: []entry.ClaimForget{{R: ev1.Ref, Day: ev1.Day}},
			}),
		},
		{
			V:     entry.EventVersionV2,
			At:    "2026-12-05T08:00:00Z",
			Kind:  entry.EvObserve,
			Entry: baseEntry.ID,
			Patch: entry.MarshalPatch(&entry.EventPatch{
				EvSet:    []entry.Evidence{ev3},
				ClForget: []entry.ClaimForget{{Era: entry.EraHistory}},
			}),
		},
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "EventPatch replay vs direct", replayed[baseEntry.ID].Claims, direct)
	if ok, why := replayed[baseEntry.ID].Claims.ReadableFor(replayed[baseEntry.ID].Evidence); !ok {
		t.Fatalf("replayed claims not readable: %s", why)
	}

	// Verify ClSet replaces Claims verbatim and IsEmpty handles all three fields.
	if (&entry.EventPatch{ClObs: []entry.ClaimObs{p1}}).IsEmpty() {
		t.Fatal("EventPatch with ClObs must not be empty")
	}
	if (&entry.EventPatch{ClForget: []entry.ClaimForget{{Era: entry.EraHistory}}}).IsEmpty() {
		t.Fatal("EventPatch with ClForget must not be empty")
	}
	if (&entry.EventPatch{ClSet: direct}).IsEmpty() {
		t.Fatal("EventPatch with ClSet must not be empty")
	}
	replaced := direct.Clone()
	replaced.Reject()
	evs = append(evs, entry.Event{
		V:     entry.EventVersionV2,
		At:    "2026-12-06T08:00:00Z",
		Kind:  entry.EvObserve,
		Entry: baseEntry.ID,
		Patch: entry.MarshalPatch(&entry.EventPatch{ClSet: replaced}),
	})
	replayed2, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "EventPatch ClSet", replayed2[baseEntry.ID].Claims, replaced)
}
