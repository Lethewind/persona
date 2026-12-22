package memsrc

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// referenceGroupOfLinear is the pre-optimization linear NFKC reference used to
// prove 100% semantic equivalence across all edge cases.
func referenceGroupOfLinear(st *store.State, e *entry.Entry) string {
	if e == nil {
		return ""
	}
	name := strings.TrimSpace(e.Type)
	if name == "" {
		return ""
	}
	for i := 0; i < 8 && st != nil; i++ {
		q := norm.Q(name)
		j := slices.IndexFunc(st.Types[e.Facet], func(t entry.TypeDef) bool { return norm.Q(t.Name) == q })
		if j < 0 || st.Types[e.Facet][j].Renamed == "" {
			break
		}
		name = st.Types[e.Facet][j].Renamed
	}
	return string(e.Facet) + ":" + norm.Q(name)
}

func TestGroupOf_RenameChainsCyclesNFKCFacetIsolationAndShadowing(t *testing.T) {
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stFile.Close()

	stFile.Lock()
	stFile.S.Types = map[entry.Facet][]entry.TypeDef{
		entry.Workflow: {
			// 3-hop chain with mixed case and full-width NFKC characters.
			{Name: "Draft_Flow", Renamed: "Review-Flow"},
			{Name: "Ｒｅｖｉｅｗ　Ｆｌｏｗ", Renamed: "Final_Flow"},
			{Name: "Final_Flow", Renamed: "CanonicalFlow"},
			// 2-cycle.
			{Name: "Ping", Renamed: "Pong"},
			{Name: "Pong", Renamed: "Ping"},
			// 3-cycle (tests exact 8-hop landing).
			{Name: "TriA", Renamed: "TriB"},
			{Name: "TriB", Renamed: "TriC"},
			{Name: "TriC", Renamed: "TriA"},
			// Self-loop.
			{Name: "SelfLoop", Renamed: "SelfLoop"},
			// 10-hop chain (exceeds 8-hop cap).
			{Name: "Hop0", Renamed: "Hop1"},
			{Name: "Hop1", Renamed: "Hop2"},
			{Name: "Hop2", Renamed: "Hop3"},
			{Name: "Hop3", Renamed: "Hop4"},
			{Name: "Hop4", Renamed: "Hop5"},
			{Name: "Hop5", Renamed: "Hop6"},
			{Name: "Hop6", Renamed: "Hop7"},
			{Name: "Hop7", Renamed: "Hop8"},
			{Name: "Hop8", Renamed: "Hop9"},
			{Name: "Hop9", Renamed: "Hop10"},
			// First un-renamed occurrence must shadow a later renamed duplicate.
			{Name: "ShadowedType", Renamed: ""},
			{Name: "shadowed_type", Renamed: "ShouldNotApply"},
		},
		entry.Judgement: {
			// Same name in a different facet must stay isolated.
			{Name: "Draft_Flow", Renamed: "JudgementOnlyTarget"},
		},
		entry.Tools: {
			// Facet with zero renames.
			{Name: "Hammer", Renamed: ""},
			{Name: "Chisel", Renamed: ""},
		},
	}
	proj := stFile.ReadProjection(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	stFile.Unlock()

	bare := &store.State{Types: proj.Types}

	probes := []*entry.Entry{
		{Facet: entry.Workflow, Type: ""},
		{Facet: entry.Workflow, Type: "   "},
		{Facet: entry.Workflow, Type: "..."},
		{Facet: entry.Workflow, Type: "draft_flow"},
		{Facet: entry.Workflow, Type: "Ｄｒａｆｔ-Ｆｌｏｗ"},
		{Facet: entry.Workflow, Type: "Review Flow"},
		{Facet: entry.Workflow, Type: "CanonicalFlow"},
		{Facet: entry.Workflow, Type: "Ping"},
		{Facet: entry.Workflow, Type: "TriA"},
		{Facet: entry.Workflow, Type: "SelfLoop"},
		{Facet: entry.Workflow, Type: "Hop0"},
		{Facet: entry.Workflow, Type: "ShadowedType"},
		{Facet: entry.Workflow, Type: "UnknownType"},
		{Facet: entry.Judgement, Type: "Draft_Flow"},
		{Facet: entry.Judgement, Type: "Ping"},
		{Facet: entry.Tools, Type: "Hammer"},
		{Facet: entry.Tools, Type: "Wrench"},
	}

	var bareCtx pageRenderCtx
	for _, e := range probes {
		want := referenceGroupOfLinear(proj, e)
		if got := GroupOf(proj, e); got != want {
			t.Errorf("cached GroupOf(%s, %q) = %q, want %q", e.Facet, e.Type, got, want)
		}
		if got := GroupOf(bare, e); got != want {
			t.Errorf("bare GroupOf(%s, %q) = %q, want %q", e.Facet, e.Type, got, want)
		}
		if got := bareCtx.groupOf(bare, e); got != want {
			t.Errorf("pageRenderCtx.groupOf(%s, %q) = %q, want %q", e.Facet, e.Type, got, want)
		}
	}

	// Nil state and nil entry safety.
	if got := GroupOf(nil, &entry.Entry{Facet: entry.Workflow, Type: "Alpha"}); got != "workflow:alpha" {
		t.Fatalf("GroupOf(nil, e) = %q, want workflow:alpha", got)
	}
	if got := GroupOf(proj, nil); got != "" {
		t.Fatalf("GroupOf(proj, nil) = %q, want empty", got)
	}

	// Verify InvalidateTypeRenameCache picks up in-place Renamed mutation.
	stFile.Lock()
	if got := GroupOf(stFile.S, &entry.Entry{Facet: entry.Tools, Type: "Hammer"}); got != "tools:hammer" {
		stFile.Unlock()
		t.Fatalf("before rename got %q, want tools:hammer", got)
	}
	stFile.S.Types[entry.Tools][0].Renamed = "Mallet"
	stFile.S.InvalidateTypeRenameCache()
	if got := GroupOf(stFile.S, &entry.Entry{Facet: entry.Tools, Type: "Hammer"}); got != "tools:mallet" {
		stFile.Unlock()
		t.Fatalf("after invalidate got %q, want tools:mallet", got)
	}

	// Equal-length slice replacement across GC cycles must miss cache via typed
	// *entry.TypeDef first-element pointer without explicit invalidation.
	for i := 0; i < 32; i++ {
		target := fmt.Sprintf("TargetTool%02d", i)
		stFile.S.Types[entry.Tools] = []entry.TypeDef{
			{Name: "Hammer", Renamed: target},
			{Name: "Chisel", Renamed: ""},
		}
		runtime.GC()
		want := "tools:" + norm.Q(target)
		if got := GroupOf(stFile.S, &entry.Entry{Facet: entry.Tools, Type: "Hammer"}); got != want {
			stFile.Unlock()
			t.Fatalf("iter %d equal-length slice replacement got %q, want %q", i, got, want)
		}
	}
	stFile.Unlock()
}

func TestGroupOf_LargeTypesConcurrentRaceSafety(t *testing.T) {
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stFile.Close()

	stFile.Lock()
	judgements := make([]entry.TypeDef, 6000)
	for i := range judgements {
		judgements[i] = entry.TypeDef{Name: fmt.Sprintf("synth_judgement_type_%04d", i)}
	}
	judgements[10].Renamed = "synth_judgement_target"
	tools := make([]entry.TypeDef, 6000)
	for i := range tools {
		tools[i] = entry.TypeDef{Name: fmt.Sprintf("synth_tool_type_%04d", i)}
	}
	stFile.S.Types = map[entry.Facet][]entry.TypeDef{
		entry.Judgement: judgements,
		entry.Tools:     tools,
	}
	proj := stFile.ReadProjection(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	stFile.Unlock()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				e1 := &entry.Entry{Facet: entry.Judgement, Type: "synth_judgement_type_0010"}
				if got := GroupOf(proj, e1); got != "judgement:synthjudgementtarget" {
					t.Errorf("worker %d: renamed got %q", worker, got)
					return
				}
				e2 := &entry.Entry{Facet: entry.Tools, Type: fmt.Sprintf("synth_tool_type_%04d", (worker*200+i)%len(tools))}
				want2 := fmt.Sprintf("tools:synthtooltype%04d", (worker*200+i)%len(tools))
				if got := GroupOf(proj, e2); got != want2 {
					t.Errorf("worker %d: plain got %q, want %q", worker, got, want2)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
