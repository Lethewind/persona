//go:build !node_shard || node_claude

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeGatewayDefaultMode(t *testing.T) {
	t.Run("managed gateway defaults to ask-each-time when unset", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("managed gateway overrides settings auto mode to default", func(t *testing.T) {
		n, home := testNode(t)
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"permissions":{"defaultMode":"auto"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("managed gateway respects explicit non-auto settings defaultMode", func(t *testing.T) {
		n, home := testNode(t)
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"permissions":{"defaultMode":"acceptEdits"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Model:   "example-fast",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty so acceptEdits applies", got)
		}
	})

	t.Run("managed gateway with explicit classifier server keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Env:     "CLAUDE_CODE_AUTO_MODE_SERVER=https://classifier.example.com",
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("managed gateway with explicit permission arg keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{
			Name:    "gw",
			BaseURL: "https://gateway.example.com",
			Args:    []string{"--permission-mode", proto.ModePlan},
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "gw", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("direct Anthropic managed launcher keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		for _, base := range []string{"", "https://api.anthropic.com"} {
			l := proto.ManagedLauncher{Name: "direct", BaseURL: base}
			if got := n.claudeGatewayDefaultMode(context.Background(), "direct", home, "", l, true); got != "" {
				t.Fatalf("base %q: claudeGatewayDefaultMode = %q, want empty", base, got)
			}
		}
	})

	t.Run("managed non-Claude launcher keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		l := proto.ManagedLauncher{Name: "cx", Agent: "codex", BaseURL: "https://gateway.example.com"}
		if got := n.claudeGatewayDefaultMode(context.Background(), "cx", home, "", l, true); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})

	t.Run("unmanaged claude with gateway in settings defaults to ask-each-time", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://gateway.example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := n.claudeGatewayDefaultMode(context.Background(), "claude", home, "", proto.ManagedLauncher{}, false); got != proto.ModeDefault {
			t.Fatalf("claudeGatewayDefaultMode = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("unmanaged plain claude without gateway keeps launcher default", func(t *testing.T) {
		n, home := testNode(t)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		t.Setenv("CLAUDE_CODE_AUTO_MODE_SERVER", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		if got := n.claudeGatewayDefaultMode(context.Background(), "claude", home, "", proto.ManagedLauncher{}, false); got != "" {
			t.Fatalf("claudeGatewayDefaultMode = %q, want empty", got)
		}
	})
}
