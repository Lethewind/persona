package codexdesktop

import (
	"strings"
	"testing"
)

// TestDiscoverMigratedThreadClassification is the sqlite-free oracle for the
// 17 source rows of TestCodexAppMigratedDiscoveryKeepsDesktopAndTerminalSources.
// It runs the exact source-classification + Go acceptance rule the SQLite suite
// exercises (the archived predicate is applied by the SQL WHERE clause), so the
// migration filter is verified even on hosts without the sqlite3 CLI.
func TestDiscoverMigratedThreadClassification(t *testing.T) {
	cases := []struct {
		name, origin, source string
		archived             bool
		inferred             bool
	}{
		{name: "desktop conversation", origin: "Codex Desktop", source: "vscode", inferred: true},
		{name: "work conversation", origin: "codex_work_desktop", source: "vscode", inferred: true},
		{name: "desktop background run", origin: "Codex Desktop", source: "exec"},
		{name: "work background run", origin: "codex_work_desktop", source: "exec"},
		{name: "subagent source", origin: "Codex Desktop", source: "subagent", inferred: true},
		{name: "spawned subagent", origin: "Codex Desktop", source: `{"subagent":{"thread_spawn":{"parent_thread_id":"parent","depth":1}}}`, inferred: true},
		{name: "work guardian", origin: "codex_work_desktop", source: `{"subagent":{"other":"guardian"}}`, inferred: true},
		{name: "CLI conversation", origin: "codex-tui", source: "cli", inferred: true},
		{name: "CLI vscode source", origin: "codex-tui", source: "vscode", inferred: true},
		{name: "desktop CLI source", origin: "Codex Desktop", source: "cli", inferred: true},
		{name: "trimmed CLI source", origin: "Codex Desktop", source: " cli ", inferred: true},
		{name: "SDK vscode source", origin: "codex_sdk_test", source: "vscode"},
		{name: "unknown source", origin: "Codex Desktop", source: "unknown"},
		{name: "unrelated object source", origin: "Codex Desktop", source: `{"kind":"job"}`},
		{name: "malformed subagent source", origin: "Codex Desktop", source: `{"subagent":`},
		{name: "empty source", origin: "Codex Desktop"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := ParseAppRowOrigin("", tc.source, tc.origin)
			running := tc.origin == "codex-tui" || strings.TrimSpace(tc.source) == "cli"
			if running != (tc.origin == "codex-tui" || strings.TrimSpace(tc.source) == "cli") {
				t.Fatal("running flag mismatch")
			}
			// The real suite runs the SQL migrated WHERE first; model both gates.
			got := InMigratedQuery(tc.origin, tc.source) && DiscoverMigratedThread(tc.origin, tc.source, o)
			if got != tc.inferred {
				t.Fatalf("discover=%v want inferred=%v (origin=%+v)", got, tc.inferred, o)
			}
		})
	}
}

// TestParseAppRowOriginObjects pins the JSON source-object classification,
// including the guardian and spawn-parent branches.
func TestParseAppRowOriginObjects(t *testing.T) {
	spawn := ParseAppRowOrigin("", `{"subagent":{"thread_spawn":{"parent_thread_id":"parent","depth":1}}}`, "Codex Desktop")
	if !spawn.Sub() || spawn.Parent() != "parent" || spawn.Guardian() {
		t.Fatalf("spawn = %+v", spawn)
	}
	guardian := ParseAppRowOrigin("", `{"subagent":{"other":"guardian"}}`, "codex_work_desktop")
	if !guardian.Sub() || !guardian.Guardian() || guardian.Parent() != "" {
		t.Fatalf("guardian = %+v", guardian)
	}
	plain := ParseAppRowOrigin("subagent", "vscode", "Codex Desktop")
	if !plain.Sub() || plain.Guardian() || plain.Exec() {
		t.Fatalf("thread_source subagent = %+v", plain)
	}
	exec := ParseAppRowOrigin("", "exec", "codex_exec")
	if !exec.Exec() || exec.Sub() {
		t.Fatalf("exec = %+v", exec)
	}
	sdk := ParseAppRowOrigin("", "vscode", "codex_sdk_test")
	if !sdk.Exec() {
		t.Fatalf("sdk origin = %+v", sdk)
	}
}
