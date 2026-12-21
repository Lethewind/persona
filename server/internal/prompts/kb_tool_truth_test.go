package prompts

import (
	"strings"
	"testing"
)

// TestKBToolTruthfulnessGuard keeps the missing-tool policy in every owner-facing prompt profile
// that can run shell commands. The point is not to make the knowledge base reachable; it is to
// stop the Agent from inventing an outage or replacing the MCP tool with a raw personad pipe.
func TestKBToolTruthfulnessGuard(t *testing.T) {
	cases := []struct {
		name   string
		render func() string
		want   []string
	}{
		{"direct", func() string {
			return RenderAssistantClaudeMD(directClaudeMDFixture("", ""))
		}, []string{"未拿到知识库工具", "连不上", "JSON-RPC", "personad"}},
		{"standard-zh", func() string {
			return RenderAssistantClaudeMD(AssistantClaudeMD{Language: "zh-Hans"})
		}, []string{"缺失须明说", "谎称故障", "JSON-RPC", "personad"}},
		{"standard-en", func() string {
			return RenderAssistantClaudeMD(AssistantClaudeMD{Language: "English"})
		}, []string{"say so", "fake an outage", "JSON-RPC", "personad"}},
		{"standard-ja", func() string {
			return RenderAssistantClaudeMD(AssistantClaudeMD{Language: "日本語"})
		}, []string{"正直に述べ", "障害の嘘", "JSON-RPC", "personad"}},
		{"space-zh", func() string {
			return RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{Language: "zh-Hans"})
		}, []string{"缺失须明说", "谎称故障", "JSON-RPC", "personad"}},
		{"space-en", func() string {
			return RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{Language: "English"})
		}, []string{"say so", "fake an outage", "JSON-RPC", "personad"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.render()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("prompt misses %q:\n%s", want, got)
				}
			}
			for _, tool := range []string{"kb_search", "kb_get"} {
				if !strings.Contains(got, tool) {
					t.Errorf("prompt does not name %s:\n%s", tool, got)
				}
			}
		})
	}
}
