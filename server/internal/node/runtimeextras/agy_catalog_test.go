package runtimeextras_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyModelList(t *testing.T) {
	output := "Loading models...\r\nprogress message\tignored\r\n" +
		"\tmissing ID\r\nmissing-name\t\r\n" +
		"example-high\tExample High\r\nexample-high\tDuplicate\r\n" +
		"example\t\tExample Model\textra column\r\nexample-low\tExample Low\r\n" +
		"example-max\tExample (Max)\r\nexample-xhigh\tExample (XHigh)\r\nexample-medium\tExample (Medium)\r\nplain\tPlain Model"
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	want := []proto.AgentModel{
		{ID: "example-high", Name: "Example High", Efforts: efforts, DefaultEffort: "high"},
		{ID: "example", Name: "Example Model", Efforts: efforts},
		{ID: "example-low", Name: "Example Low", Efforts: efforts, DefaultEffort: "low"},
		{ID: "example-max", Name: "Example (Max)", Efforts: efforts, DefaultEffort: "max"},
		{ID: "example-xhigh", Name: "Example (XHigh)", Efforts: efforts, DefaultEffort: "xhigh"},
		{ID: "example-medium", Name: "Example (Medium)", Efforts: efforts, DefaultEffort: "medium"},
		{ID: "plain", Name: "Plain Model"},
	}
	got, _, err := runtimeextras.AgyModelList(strings.NewReader(output))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("agy models = %+v, %v; want %+v", got, err, want)
	}
}

func TestAgyModelWindowParsingAndDiscovery(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"1000000", 1_000_000},
		{"1,048,576", 1_048_576},
		{"200_000", 200_000},
		{"200k", 200_000},
		{"256K", 256_000},
		{"1m", 1_000_000},
		{"2M", 2_000_000},
		{"context_window=1000000", 1_000_000},
		{"ctx=200k", 200_000},
		{"window:512k tokens", 512_000},
		{"extra column", 0},
		{"", 0},
		{"0", 0},
		{"-100000", 0},
		{"512", 0},
		{"1.5m", 0},
	} {
		if got := transcriptindex.ParseAgyModelWindow(tc.raw); got != tc.want {
			t.Errorf("transcriptindex.ParseAgyModelWindow(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}

	output := "Loading models...\n" +
		"gemini-4-neon-high\tGemini 4 Neon (High)\t1000000\n" +
		"gemini-4-neon-low\tGemini 4 Neon (Low)\t1m\n" +
		"example\tExample Model\textra column\n" +
		"custom-ctx\tCustom\tdesc\tcontext_window=256k\n"
	models, windows, err := runtimeextras.AgyModelList(strings.NewReader(output))
	if err != nil {
		t.Fatalf("runtimeextras.AgyModelList: %v", err)
	}
	if len(models) != 4 {
		t.Fatalf("models = %+v", models)
	}
	wantWindows := map[string]int{
		"gemini-4-neon-high": 1_000_000,
		"gemini-4-neon-low":  1_000_000,
		"custom-ctx":         256_000,
	}
	if !reflect.DeepEqual(windows, wantWindows) {
		t.Fatalf("windows = %v, want %v", windows, wantWindows)
	}
	for _, model := range models {
		if model.ContextWindow != wantWindows[model.ID] {
			t.Errorf("%s catalog window = %d, want %d", model.ID, model.ContextWindow, wantWindows[model.ID])
		}
	}
}

func TestAgyCatalogOrchestratorSpec(t *testing.T) {
	raw := strings.Join([]string{
		"gemini-4-neon-high\tGemini 4 Neon (High)\t262144",
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)",
		"gemini-4-hydrogen-medium\tGemini 4 Hydrogen (Medium)",
		"gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
	}, "\n")
	models, windows, err := runtimeextras.AgyModelList(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("runtimeextras.AgyModelList: %v", err)
	}
	if windows["gemini-4-neon-high"] != 262144 {
		t.Fatalf("unexpected context window map: %v", windows)
	}
	var orchModel, regModel *proto.AgentModel
	for i := range models {
		if models[i].ID == "gemini-pro-orchestrator-neon" {
			orchModel = &models[i]
		} else if models[i].ID == "gemini-4-neon-high" {
			regModel = &models[i]
		}
	}
	if orchModel == nil || orchModel.Orchestrator == nil ||
		orchModel.Orchestrator.DefaultPlanner != "gemini-4-neon-high" ||
		orchModel.Orchestrator.DefaultExecutor != "gemini-4-hydrogen-high" ||
		len(orchModel.Efforts) != 0 || orchModel.DefaultEffort != "" {
		t.Fatalf("unexpected orchestrator catalog row: %+v", orchModel)
	}
	if regModel == nil || regModel.Orchestrator != nil || !slices.Equal(regModel.Efforts, []string{"high", "xhigh"}) {
		t.Fatalf("unexpected regular model row: %+v", regModel)
	}
}
