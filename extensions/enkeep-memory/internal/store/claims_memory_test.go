package store

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func liveHeapAlloc() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func TestClaimsSyntheticMemoryBudgetTypicalAndWorstCase(t *testing.T) {
	// 1. Typical workload: 5,000 synthetic garden/library/kitchen entries, each
	//    with 1-2 groups, 1-2 units, and 1-3 sighting days.
	const typicalCount = 5000
	typicalEntries := make([]*entry.Entry, typicalCount)
	projects := []string{"Greenhouse", "ReadingRoom", "Pantry", "HerbBed", "ArchiveShelf"}
	spaces := []string{"greenhouse", "library", "kitchen"}
	workspaces := []string{"garden-ws", "reading-ws", "kitchen-ws"}

	for i := 0; i < typicalCount; i++ {
		proj := projects[i%len(projects)]
		sp := spaces[i%len(spaces)]
		ws := workspaces[i%len(workspaces)]
		ref := fmt.Sprintf("chats/%s-%03d", sp, i%250)
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		typicalEntries[i] = &entry.Entry{
			ID:     fmt.Sprintf("e-typ-%04d", i),
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("synthetic garden checklist %04d", i),
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: proj}},
			Status: entry.Stable,
			Origin: entry.Behavior,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcChat,
				Ref:          ref,
				Day:          day,
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Authority:    entry.AuthDirectSelfStatement,
				Space:        sp,
				Workspace:    ws,
			}},
		}
		InternEntry(typicalEntries[i])
	}

	baseTypical := liveHeapAlloc()
	var typicalJSONBytes int64
	for i, e := range typicalEntries {
		cl := entry.NewClaims()
		sp := spaces[i%len(spaces)]
		ws := workspaces[i%len(workspaces)]
		proj := projects[i%len(projects)]
		ref1 := fmt.Sprintf("chats/%s-%03d", sp, i%250)
		day1 := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		coord := entry.ClaimCoord{
			S:   entry.SrcChat,
			Sp:  sp,
			Ws:  ws,
			Cls: string(entry.SessionDirectHuman),
			Au:  string(entry.AuthDirectSelfStatement),
			Ro:  "user",
		}
		o1, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true},
			"", "", ref1, day1, false, []entry.ClaimCoord{coord},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(o1); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			day2 := fmt.Sprintf("2026-11-%02d", ((i+1)%28)+1)
			o2, err := entry.NewClaimObs(
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true},
				"", "", ref1, day2, false, []entry.ClaimCoord{coord},
			)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = cl.Observe(o2)
		}
		cl.SetSeen(e.Evidence)
		b, _ := json.Marshal(cl)
		typicalJSONBytes += int64(len(b))
		// Decode fresh copy from JSON to simulate Store.Open allocations before interning.
		var decoded entry.Claims
		if err := json.Unmarshal(b, &decoded); err != nil {
			t.Fatal(err)
		}
		e.Claims = &decoded
		InternEntry(e)
	}
	afterTypical := liveHeapAlloc()
	var typicalDelta int64
	if afterTypical > baseTypical {
		typicalDelta = int64(afterTypical - baseTypical)
	}
	t.Logf("typical (n=%d): json=%.2f MiB (%.0f B/entry), heapDelta=%.2f MiB (%.0f B/entry)",
		typicalCount,
		float64(typicalJSONBytes)/(1<<20), float64(typicalJSONBytes)/float64(typicalCount),
		float64(typicalDelta)/(1<<20), float64(typicalDelta)/float64(typicalCount))
	if typicalDelta > 15<<20 {
		t.Fatalf("typical 5,000-entry claims heap delta exceeded 15 MiB budget: %.2f MiB", float64(typicalDelta)/(1<<20))
	}
	runtime.KeepAlive(typicalEntries)
	typicalEntries = nil

	// 2. Worst-case workload: 1,000 entries each spoken daily across a full year
	//    rotating across 5 units x 3 coordinates (73 alternating runs per unit/coord).
	const worstCount = 1000
	templateClaims := entry.NewClaims()
	worstKey := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
		Ss: entry.ClaimStated,
		D:  true,
	}
	worstUnits := []string{
		"chats/garden-u1", "chats/garden-u2", "chats/garden-u3", "chats/garden-u4", "chats/garden-u5",
	}
	worstCoords := []entry.ClaimCoord{
		{S: entry.SrcChat, Sp: "greenhouse", Ws: "garden-ws-a", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"},
		{S: entry.SrcChat, Sp: "library", Ws: "reading-ws-b", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"},
		{S: entry.SrcChat, Sp: "kitchen", Ws: "kitchen-ws-c", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"},
	}
	startDay := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 365; d++ {
		day := startDay.AddDate(0, 0, d).Format("2006-01-02")
		unit := worstUnits[d%len(worstUnits)]
		obs, err := entry.NewClaimObs(worstKey, "", "", unit, day, false, worstCoords)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := templateClaims.Observe(obs); err != nil {
			t.Fatal(err)
		}
	}
	templateJSON, err := json.Marshal(templateClaims)
	if err != nil {
		t.Fatal(err)
	}

	worstEntries := make([]*entry.Entry, worstCount)
	for i := 0; i < worstCount; i++ {
		worstEntries[i] = &entry.Entry{
			ID:     fmt.Sprintf("e-worst-%04d", i),
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("daily greenhouse routine %04d", i),
			Status: entry.Stable,
			Origin: entry.Behavior,
		}
		InternEntry(worstEntries[i])
	}
	baseWorst := liveHeapAlloc()
	for _, e := range worstEntries {
		var decoded entry.Claims
		if err := json.Unmarshal(templateJSON, &decoded); err != nil {
			t.Fatal(err)
		}
		e.Claims = &decoded
		InternEntry(e)
	}
	afterWorst := liveHeapAlloc()
	var worstDelta int64
	if afterWorst > baseWorst {
		worstDelta = int64(afterWorst - baseWorst)
	}
	worstTotalJSON := int64(len(templateJSON)) * worstCount
	t.Logf("worst-case (n=%d, 5 units x 3 coords x 365 alternating days): json=%.2f MiB (%d B/entry), heapDelta=%.2f MiB (%.0f B/entry)",
		worstCount,
		float64(worstTotalJSON)/(1<<20), len(templateJSON),
		float64(worstDelta)/(1<<20), float64(worstDelta)/float64(worstCount))
	if worstDelta > 15<<20 {
		t.Fatalf("worst-case 1,000-entry claims heap delta exceeded 15 MiB budget: %.2f MiB", float64(worstDelta)/(1<<20))
	}
	runtime.KeepAlive(worstEntries)
}

func TestInternEntryInternsClaimsStrings(t *testing.T) {
	cl := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		"", "", "chats/garden-shared", "2026-12-01", true,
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
	if _, err := cl.Observe(obs); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cl)
	if err != nil {
		t.Fatal(err)
	}

	var c1, c2 entry.Claims
	if err := json.Unmarshal(raw, &c1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &c2); err != nil {
		t.Fatal(err)
	}
	e1 := &entry.Entry{ID: "e-1", Claims: &c1}
	e2 := &entry.Entry{ID: "e-2", Claims: &c2}
	InternEntry(e1)
	InternEntry(e2)

	g1, g2 := e1.Claims.G[0], e2.Claims.G[0]
	if unsafe.StringData(g1.K.Ss) != unsafe.StringData(g2.K.Ss) ||
		unsafe.StringData(g1.K.Sc[0].K) != unsafe.StringData(g2.K.Sc[0].K) ||
		unsafe.StringData(g1.K.Sc[0].N) != unsafe.StringData(g2.K.Sc[0].N) ||
		unsafe.StringData(g1.P[0].S) != unsafe.StringData(g2.P[0].S) ||
		unsafe.StringData(g1.P[0].Sp) != unsafe.StringData(g2.P[0].Sp) ||
		unsafe.StringData(g1.P[0].Ws) != unsafe.StringData(g2.P[0].Ws) ||
		unsafe.StringData(g1.P[0].Cls) != unsafe.StringData(g2.P[0].Cls) ||
		unsafe.StringData(g1.P[0].Au) != unsafe.StringData(g2.P[0].Au) ||
		unsafe.StringData(g1.P[0].Ro) != unsafe.StringData(g2.P[0].Ro) ||
		unsafe.StringData(g1.U[0].R) != unsafe.StringData(g2.U[0].R) ||
		unsafe.StringData(g1.U[0].X[0].D) != unsafe.StringData(g2.U[0].X[0].D) ||
		unsafe.StringData(g1.U[0].C) != unsafe.StringData(g2.U[0].C) {
		t.Fatal("InternEntry did not share backing string pointers across decoded Claims")
	}

	after, err := json.Marshal(e1.Claims)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Fatalf("InternEntry mutated Claims JSON:\ngot =%s\nwant=%s", after, raw)
	}
}
