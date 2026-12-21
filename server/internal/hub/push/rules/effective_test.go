package rules

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func TestNormalizeManager(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{name: "trimmed", in: "  manager-a  ", want: "manager-a"},
		{name: "empty is assistant", in: "", want: assistantwire.AssistantID},
		{name: "whitespace is assistant", in: "   ", want: assistantwire.AssistantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeManager(tc.in); got != tc.want {
				t.Fatalf("NormalizeManager(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSnapshotResolveForManager(t *testing.T) {
	base, err := pushburst.ParseConfig([]byte(`{"version":1,"enabled":true,"actions":{"P1":"push"}}`))
	if err != nil {
		t.Fatal(err)
	}
	layerCfg, err := pushburst.ParseConfig([]byte(`{"version":1,"actions":{"P2":"push"}}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot{
		Base: &base,
		Layer: &Layer{
			Source:  "extension:one",
			Manager: "manager-a",
			Config:  layerCfg,
		},
	}

	if got := snapshot.ResolveForManager(" manager-a "); !got.Enabled || got.Actions.P2 != "push" || got.By["actions.P2"] != "extension:one" {
		t.Fatalf("owning manager resolution = %+v", got)
	}
	if got := snapshot.ResolveForManager("manager-b"); got.Actions.P2 != "silence" || got.By["actions.P2"] != "default" {
		t.Fatalf("other manager resolution = %+v", got)
	}
	if got := snapshot.ResolveForManager(""); got.Actions.P2 != "silence" || got.By["actions.P2"] != "default" {
		t.Fatalf("default manager resolution = %+v", got)
	}
}

func TestSnapshotResolveWithoutLayer(t *testing.T) {
	base, err := pushburst.ParseConfig([]byte(`{"version":1,"enabled":false}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot{Base: &base}
	if got := snapshot.ResolveForManager("manager-a"); got.Enabled {
		t.Fatalf("base-only resolution enabled = true, want false: %+v", got)
	}
}
