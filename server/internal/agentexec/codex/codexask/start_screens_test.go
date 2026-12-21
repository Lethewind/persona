package codexask_test

import (
	"crypto/rand"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// randomUUID mirrors the node package's random v4 id used in the original case.
func randomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Screens of Codex 0.153.4 in a fresh herdr tab (2026-11-12), the directory replaced.
const (
	cxUpdateOffer = "\n  ✨ Update available! 0.153.4 -> 0.167.1\n\n  Release notes: https://github.com/openai/codex/releases/latest\n\n" +
		"› 1. Update now (runs `sh -c 'curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh'`)\n" +
		"  2. Skip\n  3. Skip until next version\n\n  Press enter to continue\n"
	cxTrust0153 = "  Welcome to Codex, OpenAI's command-line coding agent\n\n> You are in /tmp/proj\n\n" +
		"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection. Trusting the directory allows\n" +
		"  project-local config, hooks, and exec policies to load.\n\n› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n"
	cxLoading = "╭──────────────────────────────────────╮\n│ >_ OpenAI Codex (v0.153.4)           │\n│                                      │\n" +
		"│ model:     loading   /model to change │\n│ directory: /tmp/proj                 │\n╰──────────────────────────────────────╯\n\n\n" +
		"› Ask Codex to do anything\n\n  ? for shortcuts\n"
	cxMCP = "│ model:     gpt-6 xhigh   /model to change │\n│ directory: /tmp/proj                     │\n" +
		"╰──────────────────────────────────────────╯\n\n• Starting MCP servers (1/3): codex_apps (0s • esc to interrupt)\n\n" +
		"› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
	cxReady = "│ model:     gpt-6 xhigh   /model to change │\n│ directory: /tmp/proj                     │\n" +
		"╰──────────────────────────────────────────╯\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"
)

func TestCodexStartScreens(t *testing.T) {
	if keys := codexask.SkipUpdateKeys(cxUpdateOffer); !slices.Equal(keys, []string{"escape"}) {
		t.Errorf("update offer keys %v", keys)
	}
	if codexask.SkipUpdateKeys(cxTrust0153) != nil || codexask.SkipUpdateKeys(cxReady) != nil {
		t.Error("skip keys for a screen without the offer")
	}
	if keys := codexstart.TrustKeys(cxTrust0153); !slices.Equal(keys, []string{"enter"}) {
		t.Errorf("trust keys %v", keys)
	}
	if !codexask.LoadingRE.MatchString(cxLoading) || codexask.LoadingRE.MatchString(cxReady) || codexask.LoadingRE.MatchString(cxMCP) {
		t.Error("loading")
	}
	if !codexask.BusyStarting(cxMCP) || codexask.BusyStarting(cxReady) {
		t.Error("MCP servers starting")
	}
}

func TestCodexMessageShown(t *testing.T) {
	screen := "• Done.\n\n› fix the flaky test in the scheduler and\n  run the suite twice\n  第二行\n\n• Working (1s • esc to interrupt)\n\n› Ask Codex to do anything\n"
	for _, c := range []struct {
		message string
		want    bool
	}{
		{"fix the flaky test in the scheduler and run the suite twice\n第二行", true},
		{"fix the flaky test in the scheduler and run the suite twice", false}, // a prefix is not the message
		{"run the suite twice", false},
		{"Ask Codex to do anything", true}, // the box counts: it can only make a match ambiguous
		{"  ", false},
	} {
		if got := codexask.MessageShown(screen, c.message); got != c.want {
			t.Errorf("%q: %v", c.message, got)
		}
	}
}

func TestCodexWaitIDs(t *testing.T) {
	id := codexask.WaitID()
	const startThread = "01a19a00-0000-7000-8000-00000000c0de"
	if !codexask.IsWaitID(id) || !nodeclient.ValidSessionID(id) || codexask.IsWaitID(startThread) || codexask.IsWaitID(randomUUID()) {
		t.Fatalf("%q", id)
	}
}
