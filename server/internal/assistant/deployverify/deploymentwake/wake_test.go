package deploymentwake

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestValidTarget(t *testing.T) {
	if !ValidTarget("") || !ValidTarget(TargetMain) {
		t.Fatal("empty and main must be valid")
	}
	if ValidTarget("some-conversation-id") {
		t.Fatal("arbitrary target must be invalid")
	}
}

func baseReport() assistantwire.DeploymentFailure {
	return assistantwire.DeploymentFailure{
		Batch: "b", Stage: "s", Log: "/tmp/l.log", Fingerprint: "fp", Summary: "boom",
	}
}

func TestValidateBounds(t *testing.T) {
	if err := Validate(baseReport()); err != nil {
		t.Fatalf("valid report: %v", err)
	}
	cases := map[string]func(*assistantwire.DeploymentFailure){
		"empty batch":       func(f *assistantwire.DeploymentFailure) { f.Batch = "" },
		"empty stage":       func(f *assistantwire.DeploymentFailure) { f.Stage = "" },
		"empty log":         func(f *assistantwire.DeploymentFailure) { f.Log = "" },
		"empty fingerprint": func(f *assistantwire.DeploymentFailure) { f.Fingerprint = "" },
		"empty summary":     func(f *assistantwire.DeploymentFailure) { f.Summary = "" },
		"long batch":        func(f *assistantwire.DeploymentFailure) { f.Batch = strings.Repeat("a", 201) },
		"long summary":      func(f *assistantwire.DeploymentFailure) { f.Summary = strings.Repeat("a", 4001) },
		"too many prs": func(f *assistantwire.DeploymentFailure) {
			for i := 0; i < 51; i++ {
				f.PRs = append(f.PRs, "#1")
			}
		},
		"long pr": func(f *assistantwire.DeploymentFailure) {
			f.PRs = []string{strings.Repeat("x", 501)}
		},
	}
	for name, mutate := range cases {
		f := baseReport()
		mutate(&f)
		if err := Validate(f); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestResolveMainMachineGate(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	if to, ok := ResolveMain("main-1", "box", "box", same); !ok || to != "main-1" {
		t.Fatalf("routing machine should resolve main, got %q %v", to, ok)
	}
	if _, ok := ResolveMain("main-1", "box", "other", same); ok {
		t.Fatal("non-routing machine must not address main")
	}
	if _, ok := ResolveMain("", "box", "box", same); ok {
		t.Fatal("empty main must be refused")
	}
	if _, ok := ResolveMain("main-1", "box", "box", nil); ok {
		t.Fatal("nil machine comparator must be refused")
	}
}

func TestIdentityPartsSeparateRoutes(t *testing.T) {
	mainID := IdentityParts("box", TargetMain, "fp")
	taskID := IdentityParts("box", "todo_1", "fp")
	if len(mainID) != 3 || mainID[1] != TargetMain {
		t.Fatalf("bad main identity %v", mainID)
	}
	if strings.Join(mainID, "|") == strings.Join(taskID, "|") {
		t.Fatal("main and task routes with the same fingerprint must not collide")
	}
}
