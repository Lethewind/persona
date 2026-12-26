package permconfirm_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestBindWorkspaceBoundaries(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "decision", SourceMachine: "box", ExecutionMode: "acceptEdits", ExecutionWorkspace: "/home/user/app", ExecutionRole: "dev", ExecutionAgent: "claude", ExecutionLauncher: "approved"}
	for _, test := range []struct {
		name, home, run, mode, path string
		valid                       bool
	}{
		{"matching", "/home/user", "~/app", "existing", "~/app", true},
		{"no home", "", "~/app", "existing", "~/app", false},
		{"other checkout", "/home/user", "~/app", "existing", "~/elsewhere", false},
		{"other resolved path", "/home/user", "/other", "existing", "~/app", false},
		{"new checkout", "/home/user", "~/app", "new", "", false},
		{"relative home", "home/user", "~/app", "existing", "~/app", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd := "~/app"
			original := &assistantwire.TaskWorkspace{Mode: test.mode, Existing: test.path}
			workspace := original
			err := permconfirm.BindWorkspace(grant, test.home, "", "", "", "", test.run, "", "", "", nil, &cwd, &workspace)
			if test.valid {
				if err != nil || cwd != grant.ExecutionWorkspace || workspace.Existing != cwd || original.Existing != test.path {
					t.Fatalf("normalized %q %+v: %v", cwd, workspace, err)
				}
			} else if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) || cwd != "~/app" || workspace != original || original.Existing != test.path {
				t.Fatalf("changed target %q %+v: %v", cwd, workspace, err)
			}
		})
	}
	summary := permconfirm.ExecutionSummary(grant)
	for _, field := range []string{`machine="box"`, `workspace="/home/user/app"`, `tier="dev"`, `launcher="approved"`, `permission="acceptEdits"`} {
		if !strings.Contains(summary, field) {
			t.Fatalf("missing %s in %s", field, summary)
		}
	}
	if permconfirm.ExecutionSummary(db.TodoDecisionRow{}) != "" {
		t.Fatal("legacy decision gained an execution target")
	}
}

func TestExecutionSelection(t *testing.T) {
	resolved := assistantwire.ResolvedLaunchWire{Runtime: "claude", Channel: "approved-channel", LegacyLauncher: "approved", Preset: "dev"}
	if err := permconfirm.CheckSelection("claude", "approved-channel", resolved); err != nil {
		t.Fatal(err)
	}
	for _, choice := range [][2]string{{"codex", "approved-channel"}, {"claude", "other"}, {"", "approved"}} {
		if !errors.Is(permconfirm.CheckSelection(choice[0], choice[1], resolved), permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("accepted %v", choice)
		}
	}
	for _, raw := range []string{`{"mode":"existing"}`, `{"mode":"existing","existing":"~/app","new":{}}`, `{"mode":"existing","existing":"~/app","scratch":true}`, `{"mode":"new","existing":"~/app"}`} {
		var workspace assistantwire.TaskWorkspace
		if json.Unmarshal([]byte(raw), &workspace) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
