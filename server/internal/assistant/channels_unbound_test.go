//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChannelUnboundClearsWaitingBeforeRebind(t *testing.T) {
	for _, ix := range []proto.Interaction{
		{ID: "permission", Kind: proto.IxPermission},
		{ID: "question", Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which option?"}}},
	} {
		t.Run(ix.ID, func(t *testing.T) {
			ctx := context.Background()
			s, f, _, resolves := newTextAskService(t, ix)
			t.Cleanup(func() { _ = s.channels().Unbound("examplechat") })
			over := ix
			over.ID = "ended before"
			if err := s.store().PutSetting(ctx, channelbook.StateKey, map[string]any{
				"runs": []*channel.Run{{ID: "old-turn", Channel: "examplechat"}, {ID: "other-turn", Channel: "otherchat"}},
				"asks": []*channel.Ask{channel.NewAsk("examplechat", ix, time.Now()), channel.NewAsk("examplechat", over, time.Now()), channel.NewAsk("otherchat", ix, time.Now())},
				"seen": map[string][]string{"examplechat": {"old-message"}},
			}); err != nil {
				t.Fatal(err)
			}
			s.channelBook.Store(nil)
			s.channels().CardEnded(ctx, channelPorts{s}, over, "ended", false)
			b := &BusHub{svc: s, helloed: make(chan struct{})}
			close(b.helloed)
			if _, err := b.request(ctx, assistantwire.MethodChannelUnbound, json.RawMessage(`{"channel":"examplechat"}`)); err != nil {
				t.Fatal(err)
			}
			if w := s.channels().Waiting("examplechat"); w.Answers != 0 || w.Asks != 0 {
				t.Fatalf("signed-out channel still waits: %+v", w)
			}
			if w := s.channels().Waiting("otherchat"); w.Answers != 1 || w.Asks != 1 {
				t.Fatalf("another channel was changed: %+v", w)
			}
			// Reload from storage: clearing must survive an assistant restart, and message deduplication stays intact.
			reloaded := newServiceOn(t, f, s.store())
			if w := reloaded.channels().Waiting("examplechat"); w.Answers != 0 || w.Asks != 0 {
				t.Fatalf("old binding restored after restart: %+v", w)
			}
			if first, err := reloaded.claimChannelMessage("examplechat", "old-message"); err != nil || first {
				t.Fatalf("deduplication lost: first=%v, err=%v", first, err)
			}
			// The fake channel is connected again, with the original card still pending on the hub.
			s.channelReceive("examplechat", channel.Message{ID: "new-message", Text: "ok"}, "new-owner-action")
			if len(*resolves) != 0 {
				t.Fatalf("ordinary message answered the previous binding's card: %v", *resolves)
			}
			if text := sendOnceText(f); !strings.Contains(text, "ok") {
				t.Fatalf("ordinary message did not reach the conversation: %q", text)
			}
		})
	}
}

func TestChannelUnboundWhileQuestionIsBeingSent(t *testing.T) {
	s, f, _, _ := newTextAskService(t)
	ctx := context.Background()
	// Unbind inside the send, before askInChannel records its successful delivery. No sleeps or timing assumptions.
	f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) {
		return map[string]any{}, s.ChannelUnbound(ctx, ChannelUnbound{Channel: "examplechat"})
	})
	s.channels().Ask(ctx, channelPorts{s}, "examplechat", proto.Interaction{ID: "old-permission", Kind: proto.IxPermission})
	if w := s.channels().Waiting("examplechat"); w.Asks != 0 {
		t.Fatalf("an in-flight question restored the old binding: %+v", w)
	}
	// A genuinely new question after rebinding is still recorded normally.
	f.answerApp(AppChannels, ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	s.channels().Ask(ctx, channelPorts{s}, "examplechat", proto.Interaction{ID: "new-permission", Kind: proto.IxPermission})
	if w := s.channels().Waiting("examplechat"); w.Asks != 1 {
		t.Fatalf("new binding cannot receive questions: %+v", w)
	}
}

func TestChannelUnboundReportsStorageFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("read", func(t *testing.T) {
		st := &memStore{}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		st.FailSettings(errors.New("synthetic state read failure"))
		if err := s.ChannelUnbound(ctx, ChannelUnbound{Channel: "examplechat"}); err == nil {
			t.Fatal("unread state reported cleared")
		}
		if n := st.Puts(); n != 0 {
			t.Fatalf("overwrote unread state with %d writes", n)
		}
	})
	t.Run("write", func(t *testing.T) {
		st := &memStore{}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		if err := st.PutSetting(ctx, channelbook.StateKey, map[string]any{
			"runs": []*channel.Run{{ID: "old-run", Channel: "examplechat", MachineID: "server", SessionID: "s1"}},
			"asks": []*channel.Ask{channel.NewAsk("examplechat", proto.Interaction{ID: "old-ask", Kind: proto.IxPermission}, time.Now())},
		}); err != nil {
			t.Fatal(err)
		}
		st.FailPuts(db.ErrWriterLeaseLost)
		if err := s.ChannelUnbound(ctx, ChannelUnbound{Channel: "examplechat"}); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("failed state write reported cleared: %v", err)
		}
		w := s.channels().Waiting("examplechat")
		runs, asks := w.Answers, w.Asks
		if runs != 1 || asks != 1 {
			t.Fatalf("failed unbind rolled memory to runs=%d asks=%d, want 1 and 1", runs, asks)
		}
		st.FailPuts(nil)
		if err := s.ChannelUnbound(ctx, ChannelUnbound{Channel: "examplechat"}); err != nil {
			t.Fatalf("cleanup cannot be retried: %v", err)
		}
	})
}
