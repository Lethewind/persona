package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectRoleHeadingMatchesKnowledgeMaps(t *testing.T) {
	for _, tc := range []struct{ language, heading string }{
		{"English", "## My role"},
		{"日本語", "## " + string([]rune{0x79c1, 0x306e, 0x5f79, 0x5272})},
		{"", "## " + string([]rune{0x6211, 0x7684, 0x89d2, 0x8272})},
	} {
		rendered := RenderKBProject(KBOwner{Language: tc.language, Owner: "Synthetic Owner"})
		if !strings.Contains(rendered, tc.heading) {
			t.Errorf("project prompt %q lacks stable role heading %q", tc.language, tc.heading)
		}
	}
	// Every client folds the role section by the legacy Chinese heading even when its own labels are localized.
	marker := string([]rune{0x6211, 0x7684, 0x89d2, 0x8272})
	for _, path := range []string{
		"web/src/lib/kb-map.ts",
		"apple/Persona/Views/Knowledge/KBTopics.swift",
		"android/module/knowledge-ui/src/main/kotlin/persona/module/knowledge/KnowledgeMap.kt",
		"harmony/entry/src/main/ets/core/KnowledgeMapOutline.ts",
	} {
		repoRoot := filepath.Join("..", "..", "..")
		clientRoot := strings.Split(filepath.ToSlash(path), "/")[0]
		if _, err := os.Stat(filepath.Join(repoRoot, clientRoot)); err != nil {
			if os.IsNotExist(err) {
				t.Skipf("client root %s/ is not checked out, so the cross-client heading contract cannot run", clientRoot)
			}
			t.Fatalf("stat client root %s/: %v", clientRoot, err)
		}
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(path)))
		if err != nil {
			t.Fatalf("read knowledge map contract %s: %v", path, err)
		}
		if !strings.Contains(string(raw), marker) {
			t.Errorf("%s no longer recognizes the stable project role heading", path)
		}
	}
}

func TestProjectSharedChatScope(t *testing.T) {
	for _, tc := range []struct{ language, heading, scope, people string }{
		{"English", "# Related chats", "Ignore other projects", "People"},
		{"日本語", "# 関連する会話", "別プロジェクトの話は除外", "関係者"},
		{"", "# 相关会话", "忽略同群其他项目", "相关的人"},
	} {
		system := RenderKBProject(KBOwner{Language: tc.language})
		input := RenderKBProjectInput(KBProjectInput{Language: tc.language, Name: "Atlas", Goal: "Ship maps", Chats: []KBProjectChat{{ID: "shared", Summary: "Atlas ships maps. Beacon tracks orders."}}})
		for _, part := range []string{tc.heading, tc.scope, tc.people, "summary", "tags", "keywords"} {
			if !strings.Contains(system, part) {
				t.Errorf("%q scope missing %q", tc.language, part)
			}
		}
		for _, part := range []string{"Atlas", "Ship maps", tc.heading, "Beacon tracks orders."} {
			if !strings.Contains(input, part) {
				t.Errorf("%q input missing %q", tc.language, part)
			}
		}
	}
}
