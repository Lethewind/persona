package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/compactliveness"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

const compactWorking = "• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n"

type compactTestHost struct {
	bareHost
	screen string
	err    error
}

func (h *compactTestHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return h.screen, h.err
}

func newCompactTestNode(screen string, err error) (*Node, *compactTestHost) {
	h := &compactTestHost{bareHost: bareHost{kind: host.Herdr}, screen: screen, err: err}
	a := host.Agent{Agent: "codex", PaneID: "w1:p1", AgentStatus: proto.StatusIdle}
	return &Node{hosts: host.NewRegistry(h), panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": a}, nil)}, h
}

func TestCompactLivenessLiveScreenNotQuit(t *testing.T) {
	for _, text := range []string{cxReady, compactWorking} {
		n, _ := newCompactTestNode(text, nil)
		deleteLiveAgent(n, "s1")
		if compactliveness.NewTracker(1).Observe(n.compactLivenessObservation(t.Context(), "s1", "w1:p1", false)) {
			t.Fatalf("live screen counted as exit: %q", text)
		}
	}
}

// A Claude Code no list names any more is read by its own transcript and screen: its input box says that it lives.
func TestCompactLivenessUnlistedClaudeWithItsBox(t *testing.T) {
	for screen, gone := range map[string]bool{"\n❯ \n  ? for shortcuts\n": false, "$ \n": true} {
		n, _ := newCompactTestNode(screen, nil)
		p := filepath.Join(t.TempDir(), "s1.jsonl")
		st := statFile(t, p, "")
		n.localTranscripts.Paths().SetNow("s1", p)
		n.transcriptMetaCache.Metas().Replace(map[string]quickMeta{p: {mtime: st.ModTime(), claudeTurn: true, turnClosed: true}})
		deleteLiveAgent(n, "s1")
		if got := compactliveness.NewTracker(1).Observe(n.compactLivenessObservation(t.Context(), "s1", "w1:p1", false)); got != gone {
			t.Errorf("gone on %q = %t, want %t", screen, got, gone)
		}
	}
}

func TestCompactLivenessTerminalConfirmed(t *testing.T) {
	transient := errors.New("socket busy")
	for _, err := range []error{&herdr.Error{Code: "pane_not_found"}, host.ErrNotRunning, errTerminalFinished, transient} {
		n, _ := newCompactTestNode("", err)
		deleteLiveAgent(n, "s1")
		obs := n.compactLivenessObservation(t.Context(), "s1", "w1:p1", false)
		if gone := compactliveness.NewTracker(4).Observe(obs); gone != (err != transient) {
			t.Fatalf("read error %v: gone = %v", err, gone)
		}
	}
}

func TestCompactTurnCollisionFromRollout(t *testing.T) {
	for _, age := range []time.Duration{0, 2 * time.Minute} {
		dir, at := t.TempDir(), time.Now().Add(-age)
		start := `{"timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"t1","turn_attribution":{"turn_trigger":"goal"}}}`
		p := writeCodexTestRollout(t, dir, "s1", dir, "codex-tui", nil, at, start)
		n := &Node{home: dir}
		n.localTranscripts.Paths().SetNow("s1", p)
		if (codexCLI{plainCLI{n}}).turnFresh("s1") != (age == 0) || n.compactTurnCollisionNow(t.Context(), "s1", "") != (age == 0) {
			t.Fatalf("unexpected freshness or collision for open turn aged %s", age)
		}
	}
}

// Each CLI reads its own screen: a turn at work collides with a /compact, Codex's own compaction does not, and a CLI
// without a command of its own is not compacted.
func TestCompactSignsAreTheCLIsOwn(t *testing.T) {
	for _, tc := range []struct {
		agent, screen              string
		compactable, collides, own bool
	}{
		{"claude", "✻ Herding… (12s · ↓ 3.2k tokens · esc to interrupt)\n\n❯ \n", true, true, true},
		{"codex", compactWorking, true, true, false},
		{"codex", "• Compacting context (3s • esc to interrupt)\n\n› Ask Codex to do anything\n\n  gpt-6 xhigh · /tmp/proj\n", true, false, false},
		{"codex", cxReady, true, false, false},
		{cursorAgent, "", false, false, false},
		{"", "", false, false, false},
	} {
		n, _ := newCompactTestNode(tc.screen, nil)
		n.panes = panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: tc.agent, PaneID: "w1:p1", AgentStatus: proto.StatusIdle}}, nil)
		compactable, _ := n.compactableRuntime("s1")
		if collides := n.compactTurnCollisionNow(t.Context(), "s1", ""); compactable != tc.compactable || collides != tc.collides {
			t.Errorf("%s on %q: compactable=%t collides=%t, want %t and %t", tc.agent, tc.screen, compactable, collides, tc.compactable, tc.collides)
		}
		if _, own := n.compactorOf("s1").(claudeCLI); own != tc.own {
			t.Errorf("%s: read as Claude Code's = %t, want %t", tc.agent, own, tc.own)
		}
	}
}

func TestCompactLockedDefersActiveTurnWithoutTyping(t *testing.T) {
	n, _ := newCompactTestNode(cxReady, nil)
	setAgentStatus(n, "s1", proto.StatusWorking)
	if err := n.compactLocked(t.Context(), "s1"); !errors.Is(err, compactliveness.ErrTurnActive) {
		t.Fatalf("compactLocked with an active turn = %v, want ErrTurnActive", err)
	}
}

func TestWaitTurnEndUsesCollisionEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, _ := newCompactTestNode("", nil) // Only the agent row knows the pane.
		h := &readinessFrames{stateless: stateless{screenHost{bareHost: bareHost{kind: host.Herdr}}}, frames: []string{compactWorking, cxReady}}
		n.hosts = host.NewRegistry(h)
		start := time.Now()
		if err := n.waitTurnEnd(t.Context(), "s1"); err != nil || time.Since(start) != compactPoll || len(h.reads) != 2 {
			t.Fatalf("wait = %v in %s, want one poll between working and ready, reads %v", err, time.Since(start), h.reads)
		}
	})
}

func TestCodexComposerReadyConfirmedExitKeepsQuitClass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, _ := newCompactTestNode("", &herdr.Error{Code: "pane_not_found"})
		done := make(chan error, 1)
		go func() { done <- n.compactorOf("s1").composerReady(t.Context(), "s1") }()
		synctest.Wait()
		deleteLiveAgent(n, "s1")
		if err := <-done; !errors.As(err, new(*compactliveness.ConfirmedQuitError)) || compactliveness.ClassifyError(err) != compactliveness.ClassQuit {
			t.Fatalf("expected a confirmed quit, got %T: %v", err, err)
		}
	})
}

func TestSendAfterTurnReleasesInputDuringRetryWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, h := newCompactTestNode("", nil)
		p := filepath.Join(t.TempDir(), "s1.jsonl")
		st := statFile(t, p, "")
		n.localTranscripts.Paths().SetNow("s1", p)
		n.transcriptMetaCache.Metas().Replace(map[string]quickMeta{p: {mtime: st.ModTime(), contextTokens: 99000, contextWindow: 100000}})
		done := make(chan time.Time, 1)
		go func() { n.sendAfterTurn("s1", "held", nil, sendOpts{}); done <- time.Now() }()
		synctest.Wait() // The attempt owns input while waiting for the composer.
		if release, ok := n.execution().Writes().TryTake("s1"); ok {
			release()
			t.Error("attempt did not reserve input")
		}
		h.screen = cxReady
		setAgentStatus(n, "s1", proto.StatusWorking)
		retry := <-time.After(compactPoll)
		synctest.Wait() // The collision has sent the holder back to waitTurnEnd.
		release, ok := n.execution().Writes().TryTake("s1")
		deleteLiveAgent(n, "s1")
		if end := <-done; !ok || !end.After(retry) {
			t.Fatalf("input available = %t at %v, holder ended at %v", ok, retry, end)
		}
		release()
	})
}

// compactTypingHost records a compaction in the transcript when /compact is typed.
type compactTypingHost struct {
	compactTestHost
	transcript string
}

func (h *compactTypingHost) Prompt(_ context.Context, _ host.PaneRef, text string) error {
	if text != "/compact" {
		return nil
	}
	return os.WriteFile(h.transcript, []byte(`{"type":"compacted","payload":{"message":""}}`+"\n"), 0o600)
}
