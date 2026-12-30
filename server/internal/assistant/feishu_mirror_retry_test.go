//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/proto"
)

// A morning brief whose first card's reply was lost goes again with the same key: Feishu lands a key once, so the owner does
// not see it twice.
func TestFeishuMirrorRetryKeepsItsKey(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(n int) error {
		if n == 1 {
			return errLost
		}
		return nil
	})
	w.s.feishuMirror(context.Background(), "server", "m1")
	want := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "m1"}
	// The transport records an attempt before returning the message ID needed to bind its thread.
	waitFor(t, "retried card bound to its original conversation", func() bool {
		return w.s.larkModule().Route("om_card", "") == want
	})
	keys := w.tried()
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("keys %q", keys)
	}
}

// One that keeps failing is tried feishuMirrorRetries more times, then given up.
func TestFeishuMirrorGivesUpAfterItsTries(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(int) error { return errLost })
	synctest.Test(t, func(t *testing.T) {
		w.s.feishuMirror(context.Background(), "server", "m1")
		waitFor(t, "all tries", func() bool { return len(w.tried()) == 1+feishuMirrorRetries })
		elapse(100 * time.Millisecond)
		if got := len(w.tried()); got != 1+feishuMirrorRetries {
			t.Fatalf("tried %d times", got)
		}
	})
}

// A refusal Feishu will repeat (the card's content, a permission) is not tried again.
func TestFeishuMirrorRefusedIsNotTriedAgain(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(int) error { return &botcard.APIError{Op: "send", Code: 230002, Msg: "bot not in chat"} })
	synctest.Test(t, func(t *testing.T) {
		w.s.feishuMirror(context.Background(), "server", "m1")
		elapse(100 * time.Millisecond)
		if got := len(w.tried()); got != 1 {
			t.Fatalf("tried %d times", got)
		}
	})
}

// The main conversation's mirror needs sync: with sync turned off between tries (pushes still on), it stops.
func TestFeishuMirrorRetryLooksAtItsOwnSwitch(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(int) error { return errLost })
	synctest.Test(t, func(t *testing.T) {
		w.s.feishuMirror(context.Background(), "server", "m1")
		w.setFeatures(FeishuFeatures{Main: true, Pushes: true})
		elapse(150 * time.Millisecond)
		if got := len(w.tried()); got != 1 {
			t.Fatalf("tried %d times after sync went off", got)
		}
	})
}

// A newer turn meanwhile: the old answer is not sent under it.
func TestFeishuMirrorRetryDropsAnOldTurn(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(int) error { return errLost })
	synctest.Test(t, func(t *testing.T) {
		w.s.feishuMirror(context.Background(), "server", "m1")
		w.f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "早报"}, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "今天三件事"},
			proto.Item{Role: "user", Kind: proto.KindText, Text: "再说说第二件"}, proto.Item{Role: "assistant", Kind: proto.KindText, Text: "第二件是……"})
		elapse(150 * time.Millisecond)
		if got := len(w.tried()); got != 1 {
			t.Fatalf("tried %d times after a newer turn", got)
		}
	})
}

// Two runs that asked and answered alike (a task's "no change" twice within Feishu's hour) are two sends: the turn is
// in the key, so Feishu does not drop the second as a repeat.
func TestFeishuMirrorKeyIsPerTurn(t *testing.T) {
	needsLarkLayer(t) // the chat is the lark module's
	w := mirrorRetryHub(t, func(int) error { return nil })
	for _, id := range []string{"a1", "a2"} {
		w.f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "早报"}, proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: "无变动"})
		w.s.feishuMirror(context.Background(), "server", "m1")
	}
	if keys := w.tried(); len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("keys %q", keys)
	}
}

func TestFeishuMirrorKeySurvivesCompaction(t *testing.T) {
	needsLarkLayer(t)
	w := mirrorRetryHub(t, func(int) error { return nil })
	items := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "What changed?"},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "The checks passed."},
	}
	w.f.setItems(items...)
	w.s.feishuMirror(t.Context(), "server", "m1")
	retry := w.s.larkMirror("server", "m1", "", true, items[1].Text, items[1].ID, nil).StillDue
	w.f.setItems(append(items,
		proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "Context compacted"},
		proto.Item{ID: "n2", Role: "system", Kind: proto.KindNotice, Text: "Resumed from compacted context"})...)
	if !retry(t.Context(), false) {
		t.Fatal("compaction made a retry of the original answer stale")
	}
	w.s.feishuMirror(t.Context(), "server", "m1")
	if keys := w.tried(); len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Fatalf("mirror UUID changed after compaction: %q", keys)
	}
}
