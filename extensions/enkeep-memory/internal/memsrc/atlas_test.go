package memsrc

import (
	"strings"
	"testing"
)

func selfCardAtlasFullInput() AtlasInput {
	return AtlasInput{
		Lang: "en",
		Timeline: []AtlasTimelineRow{
			{Year: "2023", RawCount: 40, RecordCount: 12, Handles: []string{"i-2023-a", "i-2023-b"}, SensitiveCategories: []string{"health"}},
			{Year: "2024", RawCount: 120, RecordCount: 34, Handles: []string{"i-2024-a", "i-2024-b", "i-2024-c"}},
			{Year: "2025", RawCount: 210, RecordCount: 58, Handles: []string{"i-2025-a"}},
		},
		Entities: []AtlasEntityDir{
			{Name: "Synthville Library", Aliases: []string{"Library"}, Kind: "org"},
			{Name: "Psi Fauxley", Aliases: []string{"Psi"}, Kind: "person"},
			{Name: "Synth Team A", Kind: "org"},
			{Name: "Quiet Cafe", Aliases: []string{"Cafe"}, Kind: "entity"},
		},
		Projects: []AtlasProjectRow{
			{Name: "Synth Project A", Active: 3, Archived: 1},
			{Name: "Synth Migration", Active: 1, Archived: 4},
			{Name: "Reading Club", Active: 0, Archived: 2},
		},
		RuleClusters: []AtlasRuleCluster{
			{Name: "communication", Count: 12},
			{Name: "verification", Count: 9},
			{Name: "action", Count: 7},
			{Name: "routing", Count: 4},
			{Name: "guardrail", Count: 3},
			{Name: "general-a", Count: 2},
			{Name: "general-b", Count: 2},
			{Name: "general-c", Count: 1},
			{Name: "general-d", Count: 1},
			{Name: "general-e", Count: 1},
			{Name: "general-f", Count: 1},
			{Name: "general-g", Count: 1},
		},
		SlotValues: []string{"Theta Fixturely", "1901", "Synth Employer A", "synth-level-e"},
	}
}

func TestBuildAtlasMapSectionsAndCaps(t *testing.T) {
	m := BuildAtlasMap(selfCardAtlasFullInput())
	if m.Bytes > AtlasMaxBytes {
		t.Fatalf("atlas bytes %d exceed %d", m.Bytes, AtlasMaxBytes)
	}
	var nTimeline, nEntity, nProject, nCluster, nTools int
	for _, l := range m.Lines {
		switch l.Section {
		case "timeline":
			nTimeline++
		case "entity":
			nEntity++
		case "project":
			nProject++
		case "cluster":
			nCluster++
		case "tools":
			nTools++
		default:
			t.Errorf("unknown atlas section %q", l.Section)
		}
	}
	if nTimeline != 3 {
		t.Errorf("timeline rows = %d, want 3", nTimeline)
	}
	if nEntity != 4 {
		t.Errorf("entity rows = %d, want 4", nEntity)
	}
	if nProject != 3 {
		t.Errorf("project rows = %d, want 3", nProject)
	}
	if nCluster != AtlasMaxRuleClusters {
		t.Errorf("cluster rows = %d, want cap %d", nCluster, AtlasMaxRuleClusters)
	}
	if nTools != AtlasToolGuideLines {
		t.Errorf("tool guide lines = %d, want %d", nTools, AtlasToolGuideLines)
	}
	// Tool guide lines are the fixed last two rows: the first explains the
	// index/recall workflow, the second names the rule inspection surfaces.
	guides := m.Lines[len(m.Lines)-2:]
	if guides[0].Section != "tools" || !strings.Contains(guides[0].Text, "Data guide") ||
		!strings.Contains(guides[0].Text, "recall") {
		t.Errorf("first tool guide line wrong: %+v", guides[0])
	}
	if guides[1].Section != "tools" || !strings.Contains(guides[1].Text, "enkeep_rule_list") {
		t.Errorf("second tool guide line wrong: %+v", guides[1])
	}
	// Timeline skeleton carries year + counts + handles + category placeholder.
	var row2024 string
	for _, l := range m.Lines {
		if l.Section == "timeline" && strings.HasPrefix(l.Text, "2024") {
			row2024 = l.Text
		}
	}
	if row2024 == "" || !strings.Contains(row2024, "120") || !strings.Contains(row2024, "34") ||
		!strings.Contains(row2024, "i-2024-a") {
		t.Fatalf("2024 timeline row missing skeleton fields: %q", row2024)
	}
	var row2023 string
	for _, l := range m.Lines {
		if l.Section == "timeline" && strings.HasPrefix(l.Text, "2023") {
			row2023 = l.Text
		}
	}
	if !strings.Contains(row2023, "sensitive:health") {
		t.Fatalf("sensitive category must appear as placeholder only: %q", row2023)
	}
}

func TestAtlasInvariantInterceptsInjectedSlotValues(t *testing.T) {
	in := selfCardAtlasFullInput()
	// Deliberately inject core slot values into every dynamic section to prove
	// the build-time cleaning and the independent zero-hit invariant.
	in.SlotValues = []string{"Zephyr-7", "SynthOrg", "Acme", "1901"}
	in.Entities = append(in.Entities, AtlasEntityDir{Name: "Zephyr-7", Aliases: []string{"Zephyr"}, Kind: "org"})
	in.Timeline = append(in.Timeline, AtlasTimelineRow{Year: "2026", RawCount: 5, RecordCount: 2, Handles: []string{"evt-Zephyr-7-01"}})
	in.Projects = append(in.Projects, AtlasProjectRow{Name: "SynthOrg", Active: 1})
	in.RuleClusters = append(in.RuleClusters, AtlasRuleCluster{Name: "SynthOrg cluster", Count: 5})
	in.Entities = append(in.Entities, AtlasEntityDir{Name: "ACME Corp", Kind: "org"})

	m := BuildAtlasMap(in)
	texts := make([]string, len(m.Lines))
	for i, l := range m.Lines {
		texts[i] = l.Text
	}
	// The exit gate's independent scan must find zero leaks in the final map.
	if hits := ScanSlotLeaks(texts, in.SlotValues); len(hits) != 0 {
		t.Fatalf("slot-leak scan found %d hits: %+v", len(hits), hits)
	}
	joined := strings.Join(texts, "\n")
	for _, banned := range []string{"Zephyr-7", "SynthOrg", "Acme", "ACME", "1901"} {
		if strings.Contains(joined, banned) {
			t.Errorf("atlas output still contains slot value %q", banned)
		}
	}
	if len(m.BlockedLeaks) == 0 {
		t.Error("builder must record intercepted leaks for observability")
	}
	if !strings.Contains(joined, atlasRedaction) {
		t.Error("expected masking markers for filtered lines")
	}
	// The entity row that directly named a slot value is dropped, not rendered.
	for _, l := range m.Lines {
		if l.Section == "entity" && strings.Contains(l.Text, "Zephyr") {
			t.Errorf("slot-valued entity directory row must be dropped: %q", l.Text)
		}
	}
}

func TestAtlasScannerLiteralAndCaseInsensitiveASCII(t *testing.T) {
	hits := ScanSlotLeaks([]string{"year 2024 skeleton", "clean line"}, []string{"2024"})
	if len(hits) != 1 || hits[0].Line != 0 {
		t.Fatalf("literal scan hits = %+v", hits)
	}
	hits = ScanSlotLeaks([]string{"project ACME migration"}, []string{"acme"})
	if len(hits) != 1 {
		t.Fatalf("case-insensitive ASCII scan hits = %+v", hits)
	}
	if hits := ScanSlotLeaks([]string{"no match here"}, []string{""}); len(hits) != 0 {
		t.Fatalf("empty value must not match: %+v", hits)
	}
}

func TestAtlasBudgetTruncationKeepsToolLines(t *testing.T) {
	in := AtlasInput{Lang: "en", SlotValues: []string{"core-value-x"}}
	for y := 2000; y < 2030; y++ {
		in.Timeline = append(in.Timeline, AtlasTimelineRow{
			Year: itoa(y), RawCount: y, RecordCount: y / 2,
			Handles: []string{"handle-one-" + strings.Repeat("h", 40), "handle-two"},
		})
	}
	for i := 0; i < 30; i++ {
		in.Entities = append(in.Entities, AtlasEntityDir{Name: "Entity-" + itoa(i) + "-" + strings.Repeat("e", 30), Kind: "person"})
		in.Projects = append(in.Projects, AtlasProjectRow{Name: "Project-" + itoa(i) + "-" + strings.Repeat("p", 30), Active: i})
	}
	for i := 0; i < 10; i++ {
		in.RuleClusters = append(in.RuleClusters, AtlasRuleCluster{Name: "cluster-" + itoa(i) + "-" + strings.Repeat("c", 30), Count: i + 1})
	}
	m := BuildAtlasMap(in)
	if m.Bytes > AtlasMaxBytes {
		t.Fatalf("atlas %d bytes exceeds hard cap %d", m.Bytes, AtlasMaxBytes)
	}
	if len(m.Lines) < 2 || m.Lines[len(m.Lines)-1].Section != "tools" || m.Lines[len(m.Lines)-2].Section != "tools" {
		t.Fatal("the two tool guide lines must remain the final rows after truncation")
	}
}

func TestBuildAtlasMapZhToolLines(t *testing.T) {
	m := BuildAtlasMap(AtlasInput{Lang: "zh-Hans"})
	if len(m.Lines) != 2 {
		t.Fatalf("empty atlas should still emit the 2 tool lines, got %d", len(m.Lines))
	}
	for _, l := range m.Lines {
		if !strings.Contains(l.Text, "取数指引") {
			t.Errorf("zh tool line missing guide prefix: %q", l.Text)
		}
	}
}
