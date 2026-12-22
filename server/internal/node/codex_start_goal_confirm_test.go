//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cxTranscriptView is Codex's Ctrl+T pager: a view over the composer, which hides the input box from a screen read.
const cxTranscriptView = "T R A N S C R I P T\n  • Working on the task\n\n  q to quit\n"

// codexStartedForGoal starts a new Codex without a goal, so the thread and its rollout exist, then forgets the calls the
// start made: a test drives the native goal step itself and reads back only what that step typed or pressed.
func codexStartedForGoal(t *testing.T) (*Node, *fakeHerdr) {
	t.Helper()
	withCodexGoalWait(t, 300*time.Millisecond) // its cleanup restores codexConfirm too
	codexConfirm = time.Second                 // two or three screen looks (codexStep), short enough for -count
	n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
	n.logger = log.New(io.Discard, "", 0)
	f.setScreen("w1:p2", cxEmpty)
	startCodexWithGoal(t, n, "")
	if n.codexPath(startThread) == "" {
		t.Fatal("the new thread's rollout is not found")
	}
	f.reset()
	return n, f
}

// codexGoalEffects is every call the goal step made that could change the terminal: typing, keys, pastes.
func codexGoalEffects(f *fakeHerdr) []string {
	return f.trace(effectMethods...)
}

// onGoalTyped runs fn right after /goal is typed into w1:p2, before any submission look: the screen and rollout
// state that look meets is fixed by then, with no sleep.
func onGoalTyped(f *fakeHerdr, fn func()) {
	f.after(func(c herdrCall) {
		if c.Method == "agent.prompt" && strings.HasPrefix(str(c.Params["text"]), "/goal ") {
			fn()
		}
	})
}

// codexGoalEventAt is a thread_goal_updated line for thread, written when its goal was updated (at updatedAt).
func codexGoalEventAt(thread, objective string, updatedAt time.Time) []byte {
	line, _ := json.Marshal(map[string]any{"timestamp": updatedAt.UTC().Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]any{"type": "thread_goal_updated", "threadId": thread, "goal": map[string]any{
			"threadId": thread, "objective": objective, "status": "active",
			"tokensUsed": 0, "timeUsedSeconds": 0, "createdAt": updatedAt.Unix(), "updatedAt": updatedAt.Unix()}}})
	return line
}

// #22747: the rollout recorded this goal while the screen never showed an empty composer, because the command
// stayed in the box or another view (the transcript pager) covered it. The rollout is the confirmation: the goal is
// set, without waiting the composer out, and nothing more is typed or pressed.
func TestCodexStartGoalConfirmedFromRolloutWithoutAnEmptyComposer(t *testing.T) {
	const goal = "CI is green"
	for _, tc := range []struct{ name, screen string }{
		{"command stays in the box", cxBox("/goal " + goal)},
		{"another view covers the composer", cxTranscriptView},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f := codexStartedForGoal(t)
			onGoalTyped(f, func() {
				f.setScreen("w1:p2", tc.screen)
				appendCodexRollout(t, n, codexGoalEvent(goal))
			})
			out := n.codexStartGoal(context.Background(), startThread, "w1:p2", goal, func() {})
			if !out.set {
				t.Fatalf("the goal this thread's rollout recorded was not confirmed: %+v", out)
			}
			if got := codexGoalEffects(f); len(got) != 1 || !strings.Contains(got[0], `"/goal `+goal+`"`) {
				t.Fatalf("typed or pressed %v", got)
			}
		})
	}
}

// Only this thread's rollout, recording a goal updated after /goal went in, confirms it: a goal from before the command
// or a goal another thread's rollout recorded leaves the submission uncertain, with no text fallback after it.
func TestCodexStartGoalUnrelatedRolloutEventsDoNotConfirm(t *testing.T) {
	const goal = "CI is green"
	for _, tc := range []struct {
		name  string
		event func(t *testing.T, n *Node)
	}{
		{"an older goal in this thread", func(t *testing.T, n *Node) {
			appendCodexRollout(t, n, codexGoalEventAt(startThread, goal, time.Now().Add(-time.Minute)))
		}},
		{"a new goal in another thread", func(t *testing.T, n *Node) {
			const other = "019a0000-0000-7000-8000-00000000beef"
			dir := filepath.Dir(n.codexPath(startThread))
			meta, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "session_meta",
				"payload": map[string]any{"id": other, "cwd": "/tmp/other", "cli_version": startRolloutVersion}})
			body := string(meta) + "\n" + string(codexGoalEventAt(other, goal, time.Now())) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-02T10-00-01-"+other+".jsonl"), []byte(body), 0o600); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f := codexStartedForGoal(t)
			onGoalTyped(f, func() {
				f.setScreen("w1:p2", cxTranscriptView)
				tc.event(t, n)
			})
			out := n.codexStartGoal(context.Background(), startThread, "w1:p2", goal, func() {})
			if out.set || out.fallback {
				t.Fatalf("an unrelated goal event decided the submission: %+v", out)
			}
			if got := codexGoalEffects(f); len(got) != 1 {
				t.Fatalf("typed or pressed %v", got)
			}
		})
	}
}

// The whole start, recovery included: a goal confirmed only by the rollout sends no text goal after it, and a
// submission neither the screen nor the rollout confirms leaves the box alone. A draft that is not the command (the
// user's own words) is never cleared, submitted or typed onto, and no second /goal follows.
func TestCodexStartGoalRecoveryNeverSubmitsTwice(t *testing.T) {
	const goal = "CI is green"
	for _, tc := range []struct {
		name   string
		screen string
		record bool
	}{
		{"recorded with the command in the box", cxBox("/goal " + goal), true},
		{"recorded behind another view", cxTranscriptView, true},
		{"unconfirmed with an unrelated draft", cxBox("half a message of the user's own"), false},
		{"unconfirmed behind another view", cxTranscriptView, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCodexGoalWait(t, 300*time.Millisecond)
			codexConfirm = time.Second
			n, f, _, _ := codexStartHerdr(t, 100*time.Millisecond)
			n.logger = log.New(io.Discard, "", 0)
			f.setScreen("w1:p2", cxEmpty)
			codexTextGoalAnswers(t, n, f, goal) // a text fallback would be read back: none may be sent
			onGoalTyped(f, func() {
				f.setScreen("w1:p2", tc.screen)
				if tc.record {
					appendCodexRollout(t, n, codexGoalEvent(goal))
				}
			})

			startCodexWithGoal(t, n, goal)
			effects := codexGoalEffects(f)
			at := -1
			for i, c := range effects {
				if strings.Contains(c, `"/goal `+goal+`"`) {
					at = i
				}
			}
			if at < 0 || at != len(effects)-1 {
				t.Fatalf("typed or pressed after /goal (or none typed): %v", effects)
			}
			if prompts := f.trace("agent.prompt"); len(prompts) != 1 {
				t.Fatalf("prompts %v", prompts)
			}
		})
	}
}
