//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func prepareAssistant(t *testing.T, n *Node, payload any) string {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	res, err := n.handle(t.Context(), "assistant.prepare", raw)
	if err != nil {
		t.Fatalf("assistant.prepare failed: %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("unexpected prepare result: %T", res)
	}
	cwd, _ := m["cwd"].(string)
	if cwd == "" {
		t.Fatalf("empty cwd in prepare result")
	}
	return cwd
}

func TestAssistantPrepareExtensionGuidesIndexedAndDigestStability(t *testing.T) {
	n := newTestNode(t)
	base := "# Persona Base Instructions\n\nKeep Tier-0 guardrails intact.\n"

	// Build 10 large extensions (> 40 KiB inline) so inline would exceed 19 KiB and split,
	// whereas indexed stays comfortably below 19 KiB with zero rule fragments and empty remainder.
	var inlineExt, claudeIdx, agentsIdx strings.Builder
	claudeIdx.WriteString("\n\n<!-- persona extension guides index -->\n## Extension Guides (Read on Demand)\n")
	agentsIdx.WriteString("\n\n<!-- persona extension guides index -->\n## Extension Guides (Read on Demand)\n")
	guidesV1 := make([]nodeproto.ExtensionGuideFile, 0, 10)
	guidesV2 := make([]nodeproto.ExtensionGuideFile, 0, 10)
	for i := range 10 {
		name := fmt.Sprintf("ext-%02d.md", i)
		bodyV1 := fmt.Sprintf("# Ext %02d\n\n%s", i, strings.Repeat("Detailed tool usage guidance version one.\n", 100))
		bodyV2 := fmt.Sprintf("# Ext %02d\n\n%s", i, strings.Repeat("Detailed tool usage guidance version two updated.\n", 110))
		inlineExt.WriteString(fmt.Sprintf("\n\n<!-- plugin ext-%02d -->\n%s\n", i, bodyV1))
		claudeIdx.WriteString(fmt.Sprintf("- `ext-%02d`: Summary %02d -> `.claude/skills/persona-ext-guides/references/%s`\n", i, i, name))
		agentsIdx.WriteString(fmt.Sprintf("- `ext-%02d`: Summary %02d -> `.agents/skills/persona-ext-guides/references/%s`\n", i, i, name))
		guidesV1 = append(guidesV1, nodeproto.ExtensionGuideFile{FileName: name, Content: bodyV1})
		guidesV2 = append(guidesV2, nodeproto.ExtensionGuideFile{FileName: name, Content: bodyV2})
	}

	fullMD := base + inlineExt.String()
	indexedClaude := base + claudeIdx.String()
	indexedAgents := base + agentsIdx.String()
	if len(fullMD) <= assistantInstructionChunkBytes {
		t.Fatalf("expected inline fullMD > 19 KiB, got %d", len(fullMD))
	}
	if len(indexedClaude) >= assistantInstructionChunkBytes {
		t.Fatalf("expected indexedClaude < 19 KiB, got %d", len(indexedClaude))
	}

	cwd := prepareAssistant(t, n, map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": fullMD,
		"non_claude_instructions": nodeproto.AssistantInstructionVariants{
			Full: fullMD,
		},
		"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
			Guides:   guidesV1,
			ClaudeMD: indexedClaude,
			NonClaude: nodeproto.AssistantInstructionVariants{
				Full: indexedAgents,
			},
		},
	})

	// Verify CLAUDE.md and AGENTS.md received the compact indexed text with zero split/remainder.
	gotClaude, err := os.ReadFile(filepath.Join(cwd, "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotClaude) != indexedClaude {
		t.Fatalf("CLAUDE.md mismatch: got %d bytes, want %d", len(gotClaude), len(indexedClaude))
	}
	gotAgents, err := os.ReadFile(filepath.Join(cwd, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAgents) != indexedAgents {
		t.Fatalf("AGENTS.md mismatch: got %d bytes, want %d", len(gotAgents), len(indexedAgents))
	}
	for _, nonClaude := range []bool{false, true} {
		rem, err := assistantInstructionRemainder(cwd, nonClaude)
		if err != nil || rem != "" {
			t.Fatalf("expected empty remainder (nonClaude=%v), got len=%d err=%v", nonClaude, len(rem), err)
		}
	}

	// Verify both .claude and .agents reference files and managed markers exist.
	for _, rt := range []string{".claude", ".agents"} {
		markerPath := filepath.Join(cwd, rt, "skills", extGuidesSkillDir, extGuidesMarkerFile)
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("missing marker %s: %v", markerPath, err)
		}
		ref0, err := os.ReadFile(filepath.Join(cwd, rt, "skills", extGuidesSkillDir, extGuidesRefSubdir, "ext-00.md"))
		if err != nil || string(ref0) != guidesV1[0].Content {
			t.Fatalf("unexpected %s ref0: err=%v", rt, err)
		}
	}

	// Prefix cache protection: updating only the materialized guide bodies keeps instructionsDigest identical.
	digestBefore := instructionsDigest(cwd)
	prepareAssistant(t, n, map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": fullMD,
		"non_claude_instructions": nodeproto.AssistantInstructionVariants{
			Full: fullMD,
		},
		"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
			Guides:   guidesV2,
			ClaudeMD: indexedClaude,
			NonClaude: nodeproto.AssistantInstructionVariants{
				Full: indexedAgents,
			},
		},
	})
	digestAfter := instructionsDigest(cwd)
	if digestBefore != digestAfter {
		t.Fatalf("instructionsDigest changed on materialized body update: %s -> %s", digestBefore, digestAfter)
	}
	for _, rt := range []string{".claude", ".agents"} {
		ref0, err := os.ReadFile(filepath.Join(cwd, rt, "skills", extGuidesSkillDir, extGuidesRefSubdir, "ext-00.md"))
		if err != nil || string(ref0) != guidesV2[0].Content {
			t.Fatalf("ref0 in %s was not updated to v2: err=%v", rt, err)
		}
	}

	// Ensure runtime skill sync leaves persona-ext-guides intact.
	n.assistantRuntimeSkills(cwd)
	if _, err := os.Stat(filepath.Join(cwd, ".claude", "skills", extGuidesSkillDir, extGuidesRefSubdir, "ext-00.md")); err != nil {
		t.Fatalf("assistantRuntimeSkills removed managed extension guide: %v", err)
	}

	// Removing one extension cleans up its stale reference file.
	prepareAssistant(t, n, map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": fullMD,
		"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
			Guides:   guidesV2[:1],
			ClaudeMD: indexedClaude,
			NonClaude: nodeproto.AssistantInstructionVariants{
				Full: indexedAgents,
			},
		},
	})
	if _, err := os.Stat(filepath.Join(cwd, ".claude", "skills", extGuidesSkillDir, extGuidesRefSubdir, "ext-01.md")); !os.IsNotExist(err) {
		t.Fatalf("expected stale ext-01.md to be removed, err=%v", err)
	}

	// Switching back to inline (no extension_instructions_index) restores full inline and cleans up managed dirs.
	prepareAssistant(t, n, map[string]any{
		"dir":       ".persona/assistant",
		"claude_md": base + "\ninline-only\n",
	})
	for _, rt := range []string{".claude", ".agents"} {
		if _, err := os.Stat(filepath.Join(cwd, rt, "skills", extGuidesSkillDir)); !os.IsNotExist(err) {
			t.Fatalf("expected %s managed ext guides dir to be cleaned up on inline revert, err=%v", rt, err)
		}
	}
}

func TestAssistantPrepareExtensionGuidesFallbackOnConflictsSymlinksAndTraversal(t *testing.T) {
	t.Run("unmanaged_directory_preserves_user_files", func(t *testing.T) {
		n := newTestNode(t)
		cwd := prepareAssistant(t, n, map[string]any{"dir": ".persona/assistant", "claude_md": "init"})
		userDir := filepath.Join(cwd, ".claude", "skills", extGuidesSkillDir, extGuidesRefSubdir)
		if err := os.MkdirAll(userDir, 0o700); err != nil {
			t.Fatal(err)
		}
		userFile := filepath.Join(userDir, "demo.md")
		if err := os.WriteFile(userFile, []byte("user owned guide"), 0o600); err != nil {
			t.Fatal(err)
		}

		prepareAssistant(t, n, map[string]any{
			"dir":       ".persona/assistant",
			"claude_md": "FULL INLINE FALLBACK",
			"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
				Guides:   []nodeproto.ExtensionGuideFile{{FileName: "demo.md", Content: "overwritten?"}},
				ClaudeMD: "INDEXED",
			},
		})

		gotMD, _ := os.ReadFile(filepath.Join(cwd, "CLAUDE.md"))
		if string(gotMD) != "FULL INLINE FALLBACK" {
			t.Fatalf("expected inline fallback, got %q", string(gotMD))
		}
		gotUser, _ := os.ReadFile(userFile)
		if string(gotUser) != "user owned guide" {
			t.Fatalf("user-owned file was modified: %q", string(gotUser))
		}
	})

	t.Run("unmanaged_file_inside_managed_dir_preserves_user_file", func(t *testing.T) {
		n := newTestNode(t)
		cwd := prepareAssistant(t, n, map[string]any{
			"dir":       ".persona/assistant",
			"claude_md": "FULL",
			"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
				Guides:   []nodeproto.ExtensionGuideFile{{FileName: "ext-a.md", Content: "guide a"}},
				ClaudeMD: "INDEXED A",
			},
		})
		// User manually drops ext-b.md inside references without it being tracked in the managed marker.
		userFile := filepath.Join(cwd, ".agents", "skills", extGuidesSkillDir, extGuidesRefSubdir, "ext-b.md")
		if err := os.WriteFile(userFile, []byte("handcrafted ext-b"), 0o600); err != nil {
			t.Fatal(err)
		}

		prepareAssistant(t, n, map[string]any{
			"dir":       ".persona/assistant",
			"claude_md": "FULL FALLBACK B",
			"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
				Guides:   []nodeproto.ExtensionGuideFile{{FileName: "ext-b.md", Content: "should not overwrite"}},
				ClaudeMD: "INDEXED B",
			},
		})

		gotMD, _ := os.ReadFile(filepath.Join(cwd, "CLAUDE.md"))
		if string(gotMD) != "FULL FALLBACK B" {
			t.Fatalf("expected inline fallback on unmanaged file conflict, got %q", string(gotMD))
		}
		gotUser, _ := os.ReadFile(userFile)
		if string(gotUser) != "handcrafted ext-b" {
			t.Fatalf("unmanaged file was overwritten: %q", string(gotUser))
		}
	})

	t.Run("symlink_rejected_and_falls_back_to_inline", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink test requires unix")
		}
		n := newTestNode(t)
		cwd := prepareAssistant(t, n, map[string]any{"dir": ".persona/assistant", "claude_md": "init"})
		outside := filepath.Join(t.TempDir(), "outside.md")
		if err := os.WriteFile(outside, []byte("outside user content"), 0o600); err != nil {
			t.Fatal(err)
		}
		skillsDir := filepath.Join(cwd, ".claude", "skills")
		if err := os.MkdirAll(skillsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Dir(outside), filepath.Join(skillsDir, extGuidesSkillDir)); err != nil {
			t.Fatal(err)
		}

		prepareAssistant(t, n, map[string]any{
			"dir":       ".persona/assistant",
			"claude_md": "FULL INLINE SYMLINK FALLBACK",
			"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
				Guides:   []nodeproto.ExtensionGuideFile{{FileName: "outside.md", Content: "unexpected overwrite"}},
				ClaudeMD: "INDEXED",
			},
		})

		gotMD, _ := os.ReadFile(filepath.Join(cwd, "CLAUDE.md"))
		if string(gotMD) != "FULL INLINE SYMLINK FALLBACK" {
			t.Fatalf("expected inline fallback on symlink, got %q", string(gotMD))
		}
		gotOutside, _ := os.ReadFile(outside)
		if string(gotOutside) != "outside user content" {
			t.Fatalf("symlink target was modified: %q", string(gotOutside))
		}
	})

	t.Run("path_traversal_rejected_and_falls_back", func(t *testing.T) {
		n := newTestNode(t)
		for _, badName := range []string{"../escape.md", "sub/file.md", ".hidden.md", "bad.txt", ""} {
			cwd := prepareAssistant(t, n, map[string]any{
				"dir":       ".persona/assistant",
				"claude_md": "FULL INLINE TRAVERSAL FALLBACK",
				"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
					Guides:   []nodeproto.ExtensionGuideFile{{FileName: badName, Content: "nope"}},
					ClaudeMD: "INDEXED",
				},
			})
			gotMD, _ := os.ReadFile(filepath.Join(cwd, "CLAUDE.md"))
			if string(gotMD) != "FULL INLINE TRAVERSAL FALLBACK" {
				t.Fatalf("badName %q did not fall back to inline: %q", badName, string(gotMD))
			}
		}
	})

	t.Run("old_node_ignores_extension_instructions_index", func(t *testing.T) {
		// Simulate an older node's JSON struct that does not know about extension_instructions_index.
		wirePayload, err := json.Marshal(map[string]any{
			"dir":       ".persona/assistant",
			"claude_md": "FULL INLINE FOR OLD NODE",
			"extension_instructions_index": &nodeproto.ExtensionInstructionsIndex{
				Guides:   []nodeproto.ExtensionGuideFile{{FileName: "demo.md", Content: "body"}},
				ClaudeMD: "INDEXED FOR NEW NODE",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var legacy struct {
			Dir      string `json:"dir"`
			ClaudeMD string `json:"claude_md"`
		}
		if err := json.Unmarshal(wirePayload, &legacy); err != nil {
			t.Fatal(err)
		}
		if legacy.ClaudeMD != "FULL INLINE FOR OLD NODE" {
			t.Fatalf("legacy node got %q, want full inline", legacy.ClaudeMD)
		}
	})
}
