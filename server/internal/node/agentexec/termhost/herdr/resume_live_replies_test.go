package herdr

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestClaudeCommandLineSkipLiveRepliesPreservesGuardrails(t *testing.T) {
	const (
		hooksDir   = "/home/owner/.persona/claude-hooks"
		displayDir = "/home/owner/.persona/claude-live-replies"
		roDir      = "/home/owner/.persona/ro-hooks"
		skillsDir  = "/home/owner/.persona/skills-plugin"
		sid        = "33333333-3333-4333-8333-333333333301"
	)

	// Default: Display plugin is included alongside Hooks and ReadonlyHooksPlugin.
	normal := testClaudeLine(Launch{
		Launcher:         "claude",
		Hooks:            hooksDir,
		Display:          displayDir,
		DispatchReadonly: true,
		Plugins:          true,
	}, "--session-id "+sid)
	if !strings.Contains(normal, "--plugin-dir "+displayDir) {
		t.Fatalf("default ClaudeCommandLine missing live replies plugin: %s", normal)
	}
	if !strings.Contains(normal, "--plugin-dir "+hooksDir) || !strings.Contains(normal, "--plugin-dir "+roDir) {
		t.Fatalf("default ClaudeCommandLine missing hooks/readonly plugin: %s", normal)
	}

	// Defense in depth: SkipLiveReplies suppresses Display even if a caller populates Display,
	// while preserving Hooks, ReadonlyHooksPlugin, and skills Plugins.
	light := testClaudeLine(Launch{
		Launcher:         "claude",
		Hooks:            hooksDir,
		Display:          displayDir,
		SkipLiveReplies:  true,
		DispatchReadonly: true,
		Plugins:          true,
	}, "--session-id "+sid)
	if strings.Contains(light, displayDir) {
		t.Fatalf("SkipLiveReplies ClaudeCommandLine leaked live replies plugin: %s", light)
	}
	if !strings.Contains(light, "--plugin-dir "+hooksDir) || !strings.Contains(light, "--plugin-dir "+roDir) || !strings.Contains(light, "--plugin-dir "+skillsDir) {
		t.Fatalf("SkipLiveReplies ClaudeCommandLine dropped non-display plugins: %s", light)
	}
}

func TestRapidClaudeCommandLineSkipLiveRepliesInvariants(t *testing.T) {
	const (
		hooksDir   = "/home/owner/.persona/claude-hooks"
		displayDir = "/home/owner/.persona/claude-live-replies"
		roDir      = "/home/owner/.persona/ro-hooks"
		sid        = "33333333-3333-4333-8333-333333333302"
	)
	rapid.Check(t, func(rt *rapid.T) {
		hasHooks := rapid.Bool().Draw(rt, "hasHooks")
		hasDisplay := rapid.Bool().Draw(rt, "hasDisplay")
		skipLive := rapid.Bool().Draw(rt, "skipLive")
		readonly := rapid.Bool().Draw(rt, "readonly")
		visitor := rapid.Bool().Draw(rt, "visitor")
		plugins := rapid.Bool().Draw(rt, "plugins")

		spec := Launch{
			Launcher:         "claude",
			DispatchReadonly: readonly,
			Visitor:          visitor,
			Plugins:          plugins,
			SkipLiveReplies:  skipLive,
		}
		if hasHooks {
			spec.Hooks = hooksDir
		}
		if hasDisplay {
			spec.Display = displayDir
		}

		cmd := testClaudeLine(spec, "--session-id "+sid)
		wantDisplay := hasDisplay && !skipLive
		if strings.Contains(cmd, "--plugin-dir "+displayDir) != wantDisplay {
			rt.Fatalf("display presence = %v, want %v in %s", !wantDisplay, wantDisplay, cmd)
		}
		if strings.Contains(cmd, "--plugin-dir "+hooksDir) != hasHooks {
			rt.Fatalf("hooks presence changed under skipLive=%v: %s", skipLive, cmd)
		}
		wantReadonly := hasHooks && readonly
		if strings.Contains(cmd, "--plugin-dir "+roDir) != wantReadonly {
			rt.Fatalf("readonly presence changed under skipLive=%v: %s", skipLive, cmd)
		}
	})
}
