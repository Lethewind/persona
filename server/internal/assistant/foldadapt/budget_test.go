package foldadapt

import (
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestBudgetSizesBoundary(t *testing.T) {
	scene := toolfold.SceneAgent
	tool := proto.Tool{Name: "example", InputSchema: []byte(`{}`)}
	tool.Description = strings.Repeat("x", toolfold.SceneBudget(scene)-Sizes([]proto.Tool{tool})[tool.Name])
	tools := []proto.Tool{tool}
	if got := BudgetSizes(tools, scene, true, false); !maps.Equal(got, Sizes(tools)) {
		t.Fatalf("exact fit lost coverage: %v", got)
	}
	tools[0].Description += "x"
	if BudgetSizes(tools, scene, true, false) != nil {
		t.Fatal("over-budget list retained sizes")
	}
	// An earlier, oversized definition must not force a small replacement to fold.
	tool.Description = "short"
	tools = append(tools, tool)
	if !maps.Equal(BudgetSizes(tools, scene, true, false), Sizes(tools)) {
		t.Fatal("last definition must win")
	}
	tools[1].Description = strings.Repeat("x", toolfold.SceneBudget(scene)/2)
	if BudgetSizes(tools, scene, true, false) != nil {
		t.Fatal("each occurrence counts toward the budget")
	}
}

// On 32-bit systems the repeated last definition can overflow Decide's int
// even though the input contains only one large description.
func TestBudgetSizesRepeatedTotal(t *testing.T) {
	tools := make([]proto.Tool, 2048)
	for i := range tools {
		tools[i].Name = "example"
	}
	tools[len(tools)-1].Description = strings.Repeat("x", 1<<20)
	scene := toolfold.SceneAgent
	plan := func(sizes map[string]int) toolfold.Plan {
		return toolfold.Decide(toolfold.NewInput(scene, Names(tools), toolfold.WithFolding(true), toolfold.WithSizes(sizes)))
	}
	if !reflect.DeepEqual(plan(BudgetSizes(tools, scene, true, false)), plan(Sizes(tools))) {
		t.Fatal("repeated last definition changed the loading plan")
	}
}

func TestBudgetSizesPreservePlan(t *testing.T) {
	tools := prompts.WireTools(prompts.ToolNames(), false)
	for _, scene := range toolfold.AllScenes() {
		for _, list := range [][]proto.Tool{nil, tools[:3], tools} {
			for _, mode := range []struct{ folding, loadAll bool }{{false, false}, {true, true}, {true, false}} {
				decide := func(sizes map[string]int) toolfold.Plan {
					return toolfold.Decide(toolfold.NewInput(scene, Names(list),
						toolfold.WithFolding(mode.folding), toolfold.WithLoadAll(mode.loadAll),
						toolfold.WithDeferring(true), toolfold.WithGuide(true), toolfold.WithTaskKernel(true),
						toolfold.WithPinOverrides([]string{"machines_list", "secret_run"}, []string{"ask_user"}),
						toolfold.WithSizes(sizes)))
				}
				sizes := BudgetSizes(list, scene, mode.folding, mode.loadAll)
				if !reflect.DeepEqual(decide(sizes), decide(Sizes(list))) {
					t.Errorf("%s: plan changed for %d tools, mode %+v", scene, len(list), mode)
				}
			}
		}
	}
}

func BenchmarkBudgetSizes(b *testing.B) {
	tools := prompts.WireTools(prompts.ToolNames(), false)
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneAgent, toolfold.SceneGuest} {
		b.Run(scene.Name(), func(b *testing.B) {
			b.Run("full", func(b *testing.B) {
				for b.Loop() {
					Sizes(tools)
				}
			})
			b.Run("budget", func(b *testing.B) {
				for b.Loop() {
					BudgetSizes(tools, scene, true, false)
				}
			})
		})
	}
}
