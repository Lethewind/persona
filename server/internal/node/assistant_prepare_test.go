//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestAssistantPreparePerDirectory(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	for _, custom := range []bool{false, true} {
		name := "default data directory"
		if custom {
			name = "custom data directory"
		}
		t.Run(name, func(t *testing.T) {
			n, _ := testNode(t)
			n.dir, n.bin, n.logger = filepath.Join(n.home, ".persona"), "/opt/example/personad", log.New(io.Discard, "", 0)
			if custom {
				n.dir = t.TempDir()
			}
			if err := os.MkdirAll(n.dir, 0o700); err != nil { // a node's state directory is there before anything is prepared in it
				t.Fatal(err)
			}
			const firstDir, secondDir = ".persona/assistant", ".persona/managers/second/assistant"
			first := prepareAssistantForTest(t, n, firstDir, []string{"example"}, map[string]string{"shared": "example"})
			second := prepareAssistantForTest(t, n, secondDir, []string{"other"}, map[string]string{"shared": "other"})
			if n.assistantBin(first) != filepath.Join(n.dir, "assistant-bin") {
				t.Fatal("the default assistant's command directory changed")
			}
			if n.assistantBin(first) == n.assistantBin(second) {
				t.Fatal("the assistants share a command directory")
			}
			check := func(cwd, connector string) {
				t.Helper()
				if got := n.signedInConnectors(cwd); !slices.Equal(got, []string{connector}) {
					t.Fatalf("connectors for %s: %v", cwd, got)
				}
				if got := n.connectorCLIs(cwd); len(got) != 1 || got["shared"] != connector {
					t.Fatalf("command lines for %s: %v", cwd, got)
				}
				b, err := os.ReadFile(filepath.Join(n.assistantBin(cwd), "shared"))
				if err != nil || !strings.Contains(string(b), " tool --cli "+connector+" ") {
					t.Fatalf("wrapper for %s: %q, %v", cwd, b, err)
				}
			}
			// A later sync and process launch must still use the first directory's prepare.
			n.syncAssistantSkills(first)
			for _, cwd := range []string{first, second} {
				env, release := n.assistantLarkEnv(cwd, "")
				release()
				wantPath := n.assistantBin(cwd) + string(os.PathListSeparator) + os.Getenv("PATH")
				if opGuardActive(n.dir) {
					wantPath = n.assistantBin(cwd) + string(os.PathListSeparator) + prependPathList(os.Getenv("PATH"), opGuardBinDir(n.dir))
				}
				if !slices.Contains(env, "PERSONA_ASSISTANT_BIN="+n.assistantBin(cwd)) ||
					!slices.Contains(env, "PATH="+wantPath) {
					t.Fatalf("the process does not use its own command directory: %v", env)
				}
			}
			check(first, "example")
			check(second, "other")
			// Callers receive snapshots, not the map's mutable slices and maps.
			n.signedInConnectors(first)[0] = "changed"
			n.connectorCLIs(first)["shared"] = "changed"
			check(first, "example")
			prepareAssistantForTest(t, n, firstDir, nil, nil)
			if n.mayCall(first, "example_list") || len(n.connectorCLIs(first)) != 0 {
				t.Fatal("signed-out connectors remain available")
			}
			if _, err := os.Stat(filepath.Join(n.assistantBin(first), "shared")); !os.IsNotExist(err) {
				t.Fatalf("signed-out command remains: %v", err)
			}
			check(second, "other")
		})
	}
}

func TestAssistantPrepareSymlinkDirectory(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNodeBeforePrepareHome(t)
	n.dir, n.bin, n.logger = filepath.Join(n.home, "state"), "/opt/example/personad", log.New(io.Discard, "", 0)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(n.dir, filepath.Join(n.home, ".persona")); err != nil {
		t.Fatal(err)
	}
	cwd := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, map[string]string{"ex": "example"})
	real := filepath.Join(n.dir, "assistant")
	if !n.mayCall(real, "example_list") || n.connectorCLIs(real)["ex"] != "example" || n.assistantBin(real) != n.assistantBin(cwd) {
		t.Fatal("the resolved session directory lost its prepare state or command path")
	}
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	if n.mayCall(cwd, "example_list") || len(n.connectorCLIs(cwd)) != 0 {
		t.Fatal("preparing through the alias did not replace the same directory's state")
	}
}

func TestAssistantPrepareScopesSkillConsumers(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	old := assistantskills.Requires
	assistantskills.Requires = map[string]string{"persona-office": "example"}
	t.Cleanup(func() { assistantskills.Requires = old })
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	first := prepareAssistantForTest(t, n, ".persona/assistant", []string{"example"}, nil)
	second := prepareAssistantForTest(t, n, ".persona/managers/second/assistant", nil, nil)
	for _, cwd := range []string{first, second} {
		checkSkill := func(root string) {
			t.Helper()
			_, err := os.Stat(filepath.Join(cwd, root, "skills", "persona-office", "SKILL.md"))
			if cwd == first && err != nil || cwd == second && !os.IsNotExist(err) {
				t.Fatalf("skill presence for %s/%s: %v", cwd, root, err)
			}
		}
		n.assistantRuntimeSkills(cwd)
		checkSkill(".agents")
		n.syncAssistantSkills(cwd)
		checkSkill(".agents")
		checkSkill(".claude")
		_, release := n.assistantLarkEnv(cwd, "")
		release()
		checkSkill(".claude")
	}
	for _, cwd := range []string{"", first, second, filepath.Join(n.dir, "unprepared")} {
		params, _ := json.Marshal(map[string]any{"cwd": cwd})
		out, err := n.handle(context.Background(), "skills.list", params)
		if err != nil {
			t.Fatal(err)
		}
		skills := out.(map[string]any)["skills"].([]assistantskills.Skill)
		hasOffice := slices.ContainsFunc(skills, func(s assistantskills.Skill) bool { return s.Name == "persona-office" })
		if hasOffice != (cwd == "" || cwd == first) {
			t.Fatalf("skills.list for %q: %v", cwd, skills)
		}
	}
}

func TestAssistantSettingsSkillDefaultCapability(t *testing.T) {
	node, _ := testNode(t)
	info := node.info(t.Context())
	const capability = "assistant_settings_skill_default"
	if !slices.Contains(info.Capabilities, capability) || slices.Contains(nodeproto.Required, capability) {
		t.Fatalf("node.info must advertise %q as optional", capability)
	}
}

func TestAssistantPrepareSettingsSkill(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	const mainDir, otherDir = ".persona/assistant", ".persona/managers/other/assistant"
	main := prepareAssistantForTest(t, n, mainDir, nil, nil)
	other := prepareAssistantForTest(t, n, otherDir, nil, nil)
	prepareMain := func(flag any) {
		t.Helper()
		params, err := json.Marshal(map[string]any{"dir": mainDir, "claude_md": "# Example", "settings_v2": flag})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.handle(t.Context(), "assistant.prepare", params); err != nil {
			t.Fatal(err)
		}
	}
	check := func(cwd string, want bool) {
		t.Helper()
		out, err := n.handle(t.Context(), "skills.list", mustJSON(map[string]any{"cwd": cwd}))
		if err != nil {
			t.Fatal(err)
		}
		skills := out.(map[string]any)["skills"].([]assistantskills.Skill)
		listed := slices.ContainsFunc(skills, func(skill assistantskills.Skill) bool {
			return skill.Name == "persona-settings" && skill.Source == "builtin"
		})
		if listed != want {
			t.Fatalf("skills.list for %s: built-in persona-settings listed=%t, want %t", cwd, listed, want)
		}
		for _, root := range []string{".claude", ".agents"} {
			at := filepath.Join(cwd, root, "skills", "persona-settings")
			if !want {
				if _, err := os.Lstat(at); !os.IsNotExist(err) {
					t.Fatalf("disabled guide remains at %s: %v", at, err)
				}
				continue
			}
			if _, err := os.Stat(filepath.Join(at, "references", "preferences.md")); err != nil {
				t.Fatalf("settings guide is missing at %s: %v", at, err)
			}
		}
	}
	check(main, true)
	enabled := &assistantProc{agent: "claude", cwd: main, instructions: instructionsDigest(main)}
	prepareMain(false)
	check(main, false)
	check(other, true)
	if !enabled.instructionsStale() {
		t.Fatal("disabling the guide did not invalidate the warm process")
	}
	disabled := &assistantProc{agent: "claude", cwd: main, instructions: instructionsDigest(main)}
	prepareMain(true)
	check(main, true)
	if !disabled.instructionsStale() || enabled.instructionsStale() {
		t.Fatal("explicit true must restore the same instructions as an omitted flag")
	}
	prepareMain(false)
	prepareMain(nil)
	check(main, true)
}

func TestSkillsListPreparedDirectoryFallback(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	old := assistantskills.Requires
	assistantskills.Requires = map[string]string{"persona-office": "example"}
	t.Cleanup(func() { assistantskills.Requires = old })
	const defaultDir = ".persona/assistant"
	const otherDir = ".persona/managers/other/assistant"
	const thirdDir = ".persona/managers/third/assistant"
	for _, tc := range []struct {
		name     string
		prepared map[string]bool // directory → example connector signed in
		cwd      string
		want     bool
	}{
		{name: "nothing prepared"},
		{name: "only non-default prepared", prepared: map[string]bool{otherDir: true}, want: true},
		{name: "only non-default signed out", prepared: map[string]bool{otherDir: false}},
		{name: "only default prepared", prepared: map[string]bool{defaultDir: true}, want: true},
		{name: "default preferred", prepared: map[string]bool{defaultDir: true, otherDir: false}, want: true},
		{name: "prepared empty default preferred", prepared: map[string]bool{defaultDir: false, otherDir: true}},
		{name: "multiple non-default directories", prepared: map[string]bool{otherDir: true, thirdDir: true}},
		{name: "explicit non-default", prepared: map[string]bool{defaultDir: false, otherDir: true}, cwd: otherDir, want: true},
		{name: "explicit unprepared default", prepared: map[string]bool{otherDir: true}, cwd: defaultDir},
		{name: "explicit unprepared directory", prepared: map[string]bool{otherDir: true}, cwd: thirdDir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := testNode(t)
			n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
			for dir, signedIn := range tc.prepared {
				var connectors []string
				if signedIn {
					connectors = []string{"example"}
				}
				prepareAssistantForTest(t, n, dir, connectors, nil)
			}
			params := map[string]any{}
			if tc.cwd != "" {
				params["cwd"] = n.assistantDirOf(tc.cwd)
			}
			raw, _ := json.Marshal(params)
			out, err := n.handle(context.Background(), "skills.list", raw)
			if err != nil {
				t.Fatal(err)
			}
			skills := out.(map[string]any)["skills"].([]assistantskills.Skill)
			hasOffice := slices.ContainsFunc(skills, func(s assistantskills.Skill) bool { return s.Name == "persona-office" })
			if hasOffice != tc.want {
				t.Fatalf("skills.list: %v, want connector skill present: %v", skills, tc.want)
			}
		})
	}
}

func TestWorkGuidePrepareAndRollback(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	other := prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	for _, guide := range []string{"", "short instructions", ""} {
		params, _ := json.Marshal(map[string]any{"dir": ".persona/managers/second/assistant", "claude_md": "full instructions", "work_guide_md": guide})
		out, err := n.handle(t.Context(), "assistant.prepare", params)
		if err != nil {
			t.Fatal(err)
		}
		cwd := out.(map[string]any)["cwd"].(string)
		n.assistantRuntimeSkills(cwd)
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			want := "full instructions"
			if guide != "" {
				want = guide
			}
			got, err := os.ReadFile(filepath.Join(cwd, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s: %q, %v", name, got, err)
			}
		}
		claude := filepath.Join(cwd, ".claude", "skills", "persona-work")
		codex := filepath.Join(cwd, ".agents", "skills", "persona-work")
		if guide != "" {
			target, err := os.Readlink(codex)
			if err != nil || filepath.Clean(filepath.Join(filepath.Dir(codex), target)) != claude {
				t.Fatalf("expected a link to the canonical guide, got %q, %v", target, err)
			}
		} else if _, err := os.Lstat(codex); !os.IsNotExist(err) {
			t.Fatalf("guide link after rollback: %v", err)
		}
		for _, root := range []string{".claude", ".agents"} {
			for _, dir := range []string{cwd, other} {
				path := filepath.Join(dir, root, "skills", "persona-work", "references", "delegate.md")
				_, err := os.Stat(path)
				if guide != "" && dir == cwd {
					if err != nil {
						t.Fatal(err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("unexpected guide at %s: %v", path, err)
				}
			}
		}
	}
}

// A resumed process can start before the reconnected manager prepares this directory again.
func TestViewsGuidePrepareAndLegacyFallback(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	for _, tc := range []struct {
		name, full, work, views, want string
	}{
		{name: "old manager", full: "full views", want: "full views"},
		{name: "views ready", full: "full views", views: "short views", want: "short views"},
		{name: "both guides ready", full: "full both", work: "short work with full views", views: "short both", want: "short both"},
		{name: "old manager with work guide", full: "full both", work: "short work with full views", want: "short work with full views"},
		{name: "views only after rollback", full: "full both", views: "short views", want: "short views"},
		{name: "old manager after rollback", full: "full both", want: "full both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params, _ := json.Marshal(map[string]any{"dir": ".persona/assistant", "claude_md": tc.full, "work_guide_md": tc.work, "views_guide_md": tc.views})
			out, err := n.handle(t.Context(), "assistant.prepare", params)
			if err != nil {
				t.Fatal(err)
			}
			cwd := out.(map[string]any)["cwd"].(string)
			for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
				got, err := os.ReadFile(filepath.Join(cwd, name))
				if err != nil || string(got) != tc.want {
					t.Fatalf("%s: %q, %v; want %q", name, got, err, tc.want)
				}
			}
		})
	}
}

func TestViewsGuidePrepareKeepsFullInstructionsForALocalSkillCollision(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	custom := filepath.Join(n.dir, "assistant", ".agents", "skills", "persona-views", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(custom), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(custom, []byte("custom"), 0o600); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full instructions", "views_guide_md": "short instructions"})
	if _, err := n.handle(t.Context(), "assistant.prepare", params); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{custom: "custom", filepath.Join(n.dir, "assistant", "AGENTS.md"): "full instructions"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", path, got, err)
		}
	}
}

func TestViewsGuideRuntimeReplacementRestoresFullInstructions(t *testing.T) {
	user := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", user)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full instructions", "views_guide_md": "short instructions"})
	out, err := n.handle(t.Context(), "assistant.prepare", params)
	if err != nil {
		t.Fatal(err)
	}
	cwd := out.(map[string]any)["cwd"].(string)
	assertInstructions := func(want string) {
		t.Helper()
		for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
			got, err := os.ReadFile(filepath.Join(cwd, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s: %q, %v; want %q", name, got, err, want)
			}
		}
	}
	assertInstructions("short instructions")

	personal := filepath.Join(user, "persona-views")
	if err := os.MkdirAll(personal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(personal, "SKILL.md"), []byte("incomplete personal guide"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A restart drops only the in-memory prepare map. The same gate used before every runtime send must recognize
	// the managed directory from its on-disk mode and restore the saved full text.
	n.assistantPrepared = nil
	if !n.assistantInstructionDirectoryPrepared(cwd) {
		t.Fatal("the on-disk instruction mode did not restore the managed fallback identity")
	}
	n.assistantRuntimeSkillsForSend(cwd)
	assertInstructions("full instructions")

	// Rediscovery alone must not switch a running directory back to compact text.
	if err := os.RemoveAll(personal); err != nil {
		t.Fatal(err)
	}
	n.assistantRuntimeSkills(cwd)
	n.assistantRuntimeSkills(cwd)
	if !assistantskills.ViewsGuideReady(cwd) {
		t.Fatal("the managed guide was not rediscovered")
	}
	assertInstructions("full instructions")
	if _, err := n.handle(t.Context(), "assistant.prepare", params); err != nil {
		t.Fatal(err)
	}
	assertInstructions("short instructions")

	ordinary := t.TempDir()
	for name, text := range map[string]string{assistantInstructionMode: assistantInstructionModeViews, assistantInstructionFallback: "user text"} {
		if err := os.WriteFile(filepath.Join(ordinary, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n.assistantInstructionDirectoryPrepared(ordinary) {
		t.Fatal("lookalike files made an ordinary user task directory eligible for Persona's fallback")
	}
}

func TestWorkGuideSurvivesNodeRestart(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	for _, guide := range []string{"read the guide", ""} {
		params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full", "work_guide_md": guide})
		out, err := n.handle(t.Context(), "assistant.prepare", params)
		if err != nil {
			t.Fatal(err)
		}
		cwd := out.(map[string]any)["cwd"].(string)
		n.assistantPrepared = nil
		args := n.codexAssistantArgs("test", false)
		if index := slices.Index(args, "mcp_tool_list_changed"); index < 1 || args[index-1] != "--enable" {
			t.Fatal("wrong Codex discovery mode", args)
		}
		_, release, _ := n.assistantLarkEnvNamed(cwd, "resumed")
		release()
		for _, runtime := range []string{".claude", ".agents"} {
			dir := filepath.Join(cwd, runtime, "skills")
			_, err := os.Stat(filepath.Join(dir, "persona-work", "references", "record.md"))
			if guide != "" && err != nil || guide == "" && !os.IsNotExist(err) {
				t.Fatalf("guide=%q resumed %s: %v", guide, runtime, err)
			}
		}
	}
}

func TestWorkGuidePrepareAppliesFeatureChanges(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	params := map[string]any{"dir": ".persona/assistant", "claude_md": "full", "work_guide_md": "compact"}
	for _, announce := range []bool{true, false} {
		if announce {
			params["work_guide_features"] = map[string]bool{"tasks_kernel": true, "personal_todos": true, "task_workspace": true}
		} else {
			delete(params, "work_guide_features") // prepare from an older manager
		}
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		cwd := out.(map[string]any)["cwd"].(string)
		n.assistantPrepared = nil
		n.assistantRuntimeSkills(cwd)
		for _, runtime := range []string{".claude", ".agents"} {
			dir := filepath.Join(cwd, runtime, "skills", "persona-work", "references")
			for file, tools := range map[string][]string{"record.md": {"personal_todo_create"}, "progress.md": {"task_gates", "workspace_task_trace"}} {
				body, err := os.ReadFile(filepath.Join(dir, file))
				if err != nil {
					t.Fatal(err)
				}
				for _, tool := range tools {
					if strings.Contains(string(body), tool) != announce {
						t.Errorf("%s/%s presence of %s did not match the manager's announcement (%t)", runtime, file, tool, announce)
					}
				}
			}
		}
	}
}

func TestWorkGuidePrepareWithLocalCodexSkill(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	cwd := prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	at := filepath.Join(cwd, ".agents", "skills", "persona-work")
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(at, "SKILL.md")
	if err := os.WriteFile(custom, []byte("custom"), 0o600); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(map[string]string{"dir": ".persona/assistant", "claude_md": "full instructions", "work_guide_md": "short instructions"})
	if _, err := n.handle(t.Context(), "assistant.prepare", params); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{custom: "custom", filepath.Join(cwd, "AGENTS.md"): "full instructions"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", path, got, err)
		}
	}
}
