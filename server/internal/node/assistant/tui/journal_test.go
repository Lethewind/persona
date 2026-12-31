//go:build !node_shard || node_assistant

package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func newSessionOwner(t *testing.T) (*Owner, *tuisubmittest.Session, *tuisubmit.Cooldown) {
	t.Helper()
	resetCooldown(t)
	h := newFakeHost(t, map[string]recordtest.Row{testSessionID: {Launcher: "claude", RuntimeAssistant: true}})
	o := New(h.dir, h.store, h)
	s := tuisubmittest.NewSession(t, testSessionID, o.inputPath(testSessionID))
	return o, s, Cooldown()
}

func sessionSubmit(t *testing.T, s *tuisubmittest.Session) func(context.Context, *tuisubmittest.Bridge) {
	t.Helper()
	return func(ctx context.Context, k *tuisubmittest.Bridge) {
		b := &bridge{
			spec:         Spec{specWire: specWire{Session: testSessionID, ConfigDirs: []string{k.Config}}},
			out:          tuisubmit.NewStream(tuisubmittest.Notices(k)),
			stderr:       io.Discard,
			dir:          t.TempDir(),
			tr:           tuisubmit.NewTranslator(),
			inputJournal: k.Journal,
			inputPane:    k.Pane,
			replayInputs: k.Replay,
			typeText:     k.TypeText,
		}
		b.submitLoop(ctx, k.Lines)
	}
}

// The process ends while it still holds messages: the journal survives and the next bridge replays them.
func TestTUIOwnerInputsExitAndFailedReplay(t *testing.T) {
	_, s, _ := newSessionOwner(t)
	submit := sessionSubmit(t, s)
	t.Run("exit", func(t *testing.T) {
		s.CheckWaitingSurvives(submit)
	})
	t.Run("failed replay", func(t *testing.T) {
		s.CheckFailedReplay(submit)
	})
}

// A fallback bridge takes the newer owner message even after older input is left in the journal.
func TestTUIOwnerInputsFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	o, s, _ := newSessionOwner(t)
	t.Setenv("PATH", t.TempDir()) // no tmux
	s.CheckFallback(func(started time.Time, line []byte) {
		spec, _ := json.Marshal(Spec{specWire: specWire{
			Session:      testSessionID,
			ConfigDirs:   []string{s.Config()},
			Print:        []string{"/bin/sh", "-c", "read -r l"},
			InputJournal: o.inputPath(testSessionID),
			Started:      started,
		}})
		AssistantTUI(nil, nil, io.MultiReader(bytes.NewReader(append(spec, '\n')), bytes.NewReader(line), tuisubmittest.Open(t)), io.Discard, io.Discard)
	})
}

// An owner message into a process that tracks no journal settles the older waiting input at once.
func TestTUIOwnerInputsPrintMode(t *testing.T) {
	o, s, _ := newSessionOwner(t)
	p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID, Agent: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	s.CheckPassed(func() {
		o.PassInputs(WithOwnerInput(t.Context(), "newer"), t.Context(), t.Context(), p)
	})
}
