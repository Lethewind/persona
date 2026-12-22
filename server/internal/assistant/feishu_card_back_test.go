//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// feishuCardsOn has ft's Feishu bot take every card, and records the cards it posts and updates (in order).
func feishuCardsOn(ft *fleetTest) func() (posts int, updates []string) {
	ft.f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, AllCards: true}}, nil
	})
	ft.f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return map[string]any{"message_id": "om_card"}, nil
	})
	ft.f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	return func() (int, []string) {
		var updates []string
		for _, call := range ft.f.appParams(AppFeishu, FeishuUpdateCard) {
			updates = append(updates, call["card"].(string))
		}
		return len(ft.f.appParams(AppFeishu, FeishuPost)), updates
	}
}

// waitFeishu waits up to d for ok to hold on what the bot posted and updated.
func waitFeishu(seen func() (int, []string), d time.Duration, ok func(int, []string) bool) (int, []string) {
	deadline := time.Now().Add(d)
	for {
		p, u := seen()
		if ok(p, u) || time.Now().After(deadline) {
			return p, u
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Detach only after the post has returned its message ID (#4583).
func waitCardKept(t *testing.T, ft *fleetTest) {
	t.Helper()
	waitFor(t, "the Feishu card's message id kept", func() bool {
		for _, c := range chatCards(ft.s) {
			if c.MessageID != "" {
				return true
			}
		}
		return false
	})
}

// The node's connection drops and comes back while the agent still waits on the same dialog: the Feishu card closed
// as "Ended" asks it again, in the same message, not as a second card (#4583).
func TestFeishuCardBackAfterTheNodeReconnects(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	ft, n := newCardFleet(t, false)
	seen := feishuCardsOn(ft)
	n.setScreen(pickModel)
	blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
	waitCardKept(t, ft)
	ft.s.NodeDetached("mac") // the session still shows blocked: the card comes back at once
	if back, _ := waitCards(ft.s, 1, 2*time.Second); len(back) != 1 {
		t.Fatalf("the card did not come back: %v", back)
	}
	posts, updates := waitFeishu(seen, 2*time.Second, func(_ int, u []string) bool { return len(u) >= 2 })
	if len(updates) < 2 || !strings.Contains(updates[0], "已结束") {
		t.Fatalf("the Feishu card was not closed, then asked again: %d posts, updates %q", posts, updates)
	}
	if last := updates[len(updates)-1]; strings.Contains(last, "已结束") || !strings.Contains(last, "gpt-6") {
		t.Fatalf("the Feishu card does not ask again: %s", last)
	}
	if posts != 1 {
		t.Fatalf("a second Feishu card: %d posts", posts)
	}
}

// The agent moved on while its node was away: the card does not come back, and its Feishu card stays "Ended".
func TestFeishuCardThatEndedWhileTheNodeWasAwayStaysClosed(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	synctest.Test(t, func(t *testing.T) {
		ft, n := newCardFleet(t, false)
		endFleetQueue(t, ft.s) // in a bubble: the window passes on the fake clock, once the card's close and reopen settled
		seen := feishuCardsOn(ft)
		n.setScreen(pickModel)
		blockSession(ft, proto.Session{SessionID: "s1", Agent: "claude"})
		waitCardKept(t, ft)
		ft.d.setSessions("mac", []proto.Session{{SessionID: "s1", Agent: "claude", Status: proto.StatusUnknown}})
		ft.s.NodeDetached("mac")
		ft.sessions("mac", proto.Session{SessionID: "s1", Agent: "claude", Status: proto.StatusWorking}) // back, moved on
		posts, updates := waitFeishu(seen, 500*time.Millisecond, func(_ int, u []string) bool { return len(u) >= 2 })
		if posts != 1 || len(updates) != 1 || !strings.Contains(updates[0], "已结束") {
			t.Fatalf("an ended card was asked again: %d posts, updates %q", posts, updates)
		}
	})
}

func TestFeishuCodexScreenSurvivesListGaps(t *testing.T) {
	needsLarkLayer(t)
	synctest.Test(t, func(t *testing.T) {
		ft, n := newCardFleet(t, false)
		endFleetQueue(t, ft.s)
		seen := feishuCardsOn(ft)
		row := proto.Session{SessionID: "s1", Agent: "codex", PaneID: "w1:p1"}
		n.setScreen(pickModel)
		blockSession(ft, row)
		waitCardKept(t, ft)
		for _, text := range []string{"node-error", "", pickModel} {
			ft.s.syncScreenInteractions("mac", []proto.Session{{SessionID: "s1", Agent: "codex", SourceKind: "codex_history", Status: proto.StatusOffline}})
			elapse(5 * time.Second)
			n.setScreen(text)
			blockSession(ft, row)
			elapse(2 * screenCardCodexWait)
		}
		if posts, edits := seen(); posts != 1 || len(edits) != 0 {
			t.Fatalf("one unresolved dialog caused %d posts and %d edits", posts, len(edits))
		}
		ft.s.syncScreenInteractions("mac", nil)
		elapse(30 * time.Second)
		ft.s.expireLocalInteractions(time.Now())
		synctest.Wait()
		if posts, edits := seen(); posts != 1 || len(edits) != 1 || !strings.Contains(edits[0], "已结束") {
			t.Fatalf("real end: %d posts, edits %q", posts, edits)
		}
	})
}
