package memoryapp

import (
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskSceneAllowsOnlyItsOwnTaskStandingMemory(t *testing.T) {
	entry := proto.AssistantEntry{ID: "memory-extension:task-rule", Where: &proto.AssistantEntryWhere{Mode: proto.AssistantEntryApplicabilityLimited,
		Places: []proto.AssistantEntryPlace{{Kind: proto.AssistantEntryPlaceTask, ID: "task-a"}}}}
	base := NewScene("", "", nil, "")
	own := CurrentPlace("persona", "", "", "task-a")
	other := CurrentPlace("persona", "", "", "task-b")
	if base.Applicable(entry, true, true, own, false, "worker", time.Now(), nil) {
		t.Fatal("ordinary conversation admitted task-only standing memory")
	}
	if !base.ForTask().Applicable(entry, true, true, own, false, "worker", time.Now(), nil) || base.ForTask().Applicable(entry, true, true, other, false, "worker", time.Now(), nil) {
		t.Fatal("dedicated task context did not preserve exact task scope")
	}
}

func TestTaskSceneWithoutAProjectRetainsGeneralSharedRules(t *testing.T) {
	general := Entry{record: wire.MemoryEntry{Layer: "interaction_rule", Text: "Use concise paragraphs"}}
	project := Entry{record: wire.MemoryEntry{Subjects: []string{"scope:project:alpha"}}}
	ordinary := NewScene("", "", nil, "")
	if !ordinary.Includes(project) || !ordinary.ForTask().Includes(general) || ordinary.ForTask().Includes(project) {
		t.Fatal("task scene dropped shared rules or inherited an unbound project's memory")
	}
	if !NewScene("", "", []string{"alpha"}, "").ForTask().Includes(project) || NewScene("", "", []string{"beta"}, "").ForTask().Includes(project) {
		t.Fatal("bound project filtering changed")
	}
}

func TestTaskSceneSelectionSharesGeneralMemoryAndExcludesOtherTasks(t *testing.T) {
	records := []Entry{
		{record: wire.MemoryEntry{ID: "shared-rule", Text: "SHARED_RULE_USE_SHORT_PARAGRAPHS", Layer: "interaction_rule", Standing: true}},
		{record: wire.MemoryEntry{ID: "task-a-rule", Text: "TASK_A_SCOPED_MEMORY", Layer: "interaction_rule", Standing: true, Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "task", ID: "task-a"}}}}},
		{record: wire.MemoryEntry{ID: "project-b-rule", Text: "PROJECT_B_SCOPED_MEMORY", Layer: "interaction_rule", Standing: true, Subjects: []string{"scope:project:project-b"}}},
	}
	for i, entry := range records {
		entry.record.Status = "active"
		validated, ok, _ := FromWire(entry.record)
		if !ok {
			t.Fatal("invalid scope fixture")
		}
		records[i] = validated
	}
	for _, id := range []string{"task-a", "task-b"} {
		scene := NewScene("", "", []string{"project-a"}, "").ForTask()
		f := NewAssembly(scene, RoleStanding, "").WithSource("", true, nil, false).WithMemory(true, CurrentPlace("persona", "", "project-a", id), false, "worker", time.Now(), "English", nil).WithBudget(4096, false)
		entries, _ := SelectEntries(scene.Entries(records, "English"), f, knownGeneral, func(info sceneuse.InfoUse, sc sceneuse.Scene) sceneuse.UsageRule {
			return sceneuse.BaseUsage(info, sc, nil)
		})
		var text strings.Builder
		for _, entry := range entries {
			text.WriteString(entry.Text)
		}
		if !strings.Contains(text.String(), "SHARED_RULE_USE_SHORT_PARAGRAPHS") || strings.Contains(text.String(), "PROJECT_B_SCOPED_MEMORY") || strings.Contains(text.String(), "TASK_A_SCOPED_MEMORY") != (id == "task-a") || text.Len() > 4096 {
			t.Fatalf("task memory crossed scope or budget: task=%s text=%s", id, text.String())
		}
	}
}
