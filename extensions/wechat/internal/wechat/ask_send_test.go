package wechat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wechat/internal/wechat/ilink"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func rebindAskRig(r *rig, peer string) {
	r.bot.mu.Lock()
	oldClient := r.bot.client
	r.bot.mu.Unlock()
	r.bot.bound(context.Background(), ilink.Credentials{Token: "BT2", BotID: "bot2@im.bot", UserID: peer, BaseURL: ilink.AuthOrigin})
	eventually(r.t, "the new binding's poller", func() bool {
		r.bot.mu.Lock()
		defer r.bot.mu.Unlock()
		return r.bot.client != nil && r.bot.client != oldClient
	})
	r.ilink.say(peer, "new owner's message")
	eventually(r.t, "the new binding's owner message", func() bool { return len(r.hub.got()) == 2 })
}

func TestProactiveAskWithRejectedContext(t *testing.T) {
	ownerWrites := func(r *rig) {
		r.ilink.say(owner, "fresh owner message")
		eventually(r.t, "a new owner context", func() bool { return len(r.hub.got()) == 2 })
	}
	for _, tc := range []struct {
		name         string
		reason       string
		update       func(*rig)
		delivered    bool
		refusedAgain bool
		rebound      bool
	}{
		{
			name:      "new owner context recovers a bare refusal",
			update:    ownerWrites,
			delivered: true,
		},
		{
			name:      "new owner context recovers prepare failed",
			reason:    "prepare failed",
			update:    ownerWrites,
			delivered: true,
		},
		{
			name:         "replacement context is refused too",
			reason:       "prepare failed",
			update:       ownerWrites,
			refusedAgain: true,
		},
		{
			name:   "stranger does not supply a replacement context",
			reason: "unknown error",
			update: func(r *rig) {
				r.ilink.say("stranger@im.wechat", "stranger message")
				r.sentTo("stranger@im.wechat", "")
			},
		},
		{
			name:   "frequency limit does not trigger an immediate resend",
			reason: "freq limit",
			update: ownerWrites,
		},
		{
			name:    "changed binding cannot supply a replacement context",
			reason:  "prepare failed",
			update:  func(r *rig) { rebindAskRig(r, "other@im.wechat") },
			rebound: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRigWithILink(t, true, &fakeILink{t: t})
			r.ilink.say(owner, "old owner message")
			eventually(t, "the old owner message", func() bool { return len(r.hub.got()) == 1 })
			oldContext := r.secrets.state(t).Context

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			requested := make(chan map[string]any, 1)
			release := make(chan struct{})
			response := map[string]any{"ret": -2}
			if tc.reason != "" {
				response["errmsg"] = tc.reason
			}
			r.ilink.answer("/ilink/bot/sendmessage", fakeAnswer{body: response, before: func(ctx context.Context, body map[string]any) {
				requested <- body["msg"].(map[string]any)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}})
			if tc.refusedAgain {
				r.ilink.answer("/ilink/bot/sendmessage", fakeAnswer{body: response})
			}

			p := &program{bot: r.bot}
			ask := wire.ChannelSendParams{Contribution: ID, Ref: "ask:synthetic-card", Text: "Approve the example action?", Kind: wire.ChannelSendKindAsk}
			params := mustJSON(ask)
			finished := make(chan error, 1)
			go func() {
				_, err := p.channel(ctx, "send", params)
				finished <- err
			}()
			var first map[string]any
			select {
			case first = <-requested:
			case err := <-finished:
				t.Fatalf("channel.send finished before making the request: %v", err)
			case <-ctx.Done():
				t.Fatal("channel.send did not make its first request")
			}
			if first["context_token"] != oldContext || first["to_user_id"] != owner {
				t.Fatalf("first request did not use the bound owner's stored context: %v", first)
			}
			tc.update(r)
			before := r.tally()
			close(release)
			var err error
			select {
			case err = <-finished:
			case <-ctx.Done():
				t.Fatal("channel.send did not finish")
			}
			switch {
			case tc.delivered:
				if err != nil {
					t.Fatalf("same channel.send with an updated context: %v", err)
				}
				if _, err := p.channel(ctx, "send", params); err != nil {
					t.Fatalf("duplicate channel.send: %v", err)
				}
			case tc.rebound:
				var rpcErr *ext.Error
				if !errors.As(err, &rpcErr) || rpcErr.Code != wire.ChannelErrorCodeCannotSend {
					t.Fatalf("old binding's send should return cannot_send: %v", err)
				}
			default:
				key := "chat.send_context"
				if tc.reason == "freq limit" {
					key = "chat.send_failed"
				}
				if err == nil || err.Error() != tr(defaultLang, key) {
					t.Fatalf("want %q, got %v", tr(defaultLang, key), err)
				}
			}

			r.ilink.mu.Lock()
			ids := slices.Clone(r.ilink.clientIDs)
			r.ilink.mu.Unlock()
			var deliveries []sentText
			for _, msg := range r.ilink.texts() {
				if msg.Text == ask.Text {
					deliveries = append(deliveries, msg)
				}
			}
			if !tc.delivered {
				wantRetries := 0
				if tc.refusedAgain {
					wantRetries = 1
				}
				if got := len(ids) - before.sends; got != wantRetries || len(deliveries) != 0 {
					t.Fatalf("got %d retries and %d deliveries, want %d retries and no deliveries", got, len(deliveries), wantRetries)
				}
				return
			}
			if len(ids) != 2 || ids[0] != ids[1] || !strings.HasPrefix(ids[0], "persona-") {
				t.Fatalf("the retry should reuse the original client_id: %v", ids)
			}
			fresh := r.secrets.state(t).Context
			if fresh == oldContext || !slices.Equal(deliveries, []sentText{{To: owner, Context: fresh, Text: ask.Text}}) {
				t.Fatalf("want a single card delivered in the updated owner context, got %v", deliveries)
			}
		})
	}
}

func TestSendWithRefreshedImageContext(test *testing.T) {
	for _, scenario := range []struct {
		name       string
		withText   bool
		refuseText bool
		reason     string
	}{
		{name: "image only"},
		{name: "text then a refused image", withText: true, reason: "  Prepare Failed  "},
		{name: "image uses the context refreshed by text", withText: true, refuseText: true, reason: "unknown error"},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			fixture := newRigWithILink(test, true, &fakeILink{t: test})
			fixture.ilink.say(owner, "old owner message")
			eventually(test, "the old owner message", func() bool { return len(fixture.hub.got()) == 1 })
			oldContext := fixture.secrets.state(test).Context
			picture := testPicture(1)
			send := wire.ChannelSendParams{Contribution: ID, Ref: "answer:picture", Kind: wire.ChannelSendKindAnswer, Images: []wire.ChannelBlob{picture}}
			wantCalls := tally{sends: 2, uploadURLs: 1, cdn: 1}
			if scenario.withText {
				send.Text = "A picture for you"
				wantCalls.sends++
			}

			const sendPath = "/ilink/bot/sendmessage"
			refusedAt := 0
			if scenario.withText && !scenario.refuseText {
				fixture.ilink.answer(sendPath, fakeAnswer{})
				refusedAt = 1
			}
			response := map[string]any{"ret": -2}
			if scenario.reason != "" {
				response["errmsg"] = scenario.reason
			}
			requested := make(chan map[string]any, 1)
			release := make(chan struct{})
			fixture.ilink.answer(sendPath, fakeAnswer{body: response, before: func(ctx context.Context, body map[string]any) {
				requested <- body["msg"].(map[string]any)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			plugin := &program{bot: fixture.bot}
			params := mustJSON(send)
			finished := make(chan error, 1)
			go func() {
				_, err := plugin.channel(ctx, "send", params)
				finished <- err
			}()
			var refused map[string]any
			select {
			case refused = <-requested:
			case err := <-finished:
				test.Fatalf("channel.send finished before the expected refusal: %v", err)
			case <-ctx.Done():
				test.Fatal("channel.send did not make the request to refuse")
			}
			item := refused["item_list"].([]any)[0].(map[string]any)
			if _, isText := item["text_item"]; isText != scenario.refuseText || refused["context_token"] != oldContext || refused["to_user_id"] != owner {
				test.Fatalf("unexpected request to refuse: %v", refused)
			}
			fixture.ilink.say(owner, "fresh owner message")
			eventually(test, "a new owner context", func() bool { return len(fixture.hub.got()) == 2 })
			freshContext := fixture.secrets.state(test).Context
			if freshContext == "" || freshContext == oldContext {
				test.Fatal("the new owner message did not refresh the stored context")
			}
			close(release)
			select {
			case err := <-finished:
				if err != nil {
					test.Fatalf("channel.send with a fresh context: %v", err)
				}
			case <-ctx.Done():
				test.Fatal("channel.send did not finish")
			}

			if got := fixture.tally(); got != wantCalls {
				test.Fatalf("got calls %+v, want %+v", got, wantCalls)
			}
			fixture.ilink.mu.Lock()
			ids := slices.Clone(fixture.ilink.clientIDs)
			fixture.ilink.mu.Unlock()
			if ids[refusedAt+1] != refused["client_id"] {
				test.Fatalf("the retry did not reuse the refused request's client_id: %v", ids)
			}
			pictures, plain := fixture.ilink.sentPictures(test)
			if len(pictures) != 1 || pictures[0].To != owner || pictures[0].Context != freshContext || !samePicture(plain[0], picture) {
				test.Fatalf("want one picture delivered in the fresh owner context, got %v", pictures)
			}
			var wantTexts []sentText
			if scenario.withText {
				textContext := oldContext
				if scenario.refuseText {
					textContext = freshContext
				}
				wantTexts = []sentText{{To: owner, Context: textContext, Text: send.Text}}
			}
			if got := fixture.ilink.texts(); !slices.Equal(got, wantTexts) {
				test.Fatalf("got texts %v, want %v and no skipped-image notice", got, wantTexts)
			}
		})
	}
}

func TestProactiveAskResumesAfterOwnerWrites(t *testing.T) {
	r := newRigWithILink(t, true, &fakeILink{t: t})
	r.ilink.say(owner, "old owner message")
	eventually(t, "the old owner message", func() bool { return len(r.hub.got()) == 1 })
	oldContext := r.secrets.state(t).Context
	r.ilink.answer("/ilink/bot/sendmessage", fakeAnswer{}, fakeAnswer{body: map[string]any{"ret": -2}})
	send := programSender(&program{bot: r.bot})
	firstPart := strings.Repeat("a", MaxText-9) + "\n"
	secondPart := "Approve the example action?"
	ask := wire.ChannelSendParams{Ref: "ask:synthetic-card", Text: firstPart + secondPart, Kind: wire.ChannelSendKindAsk}
	err := send(ask)
	if err == nil || err.Error() != tr(defaultLang, "chat.send_context") {
		t.Fatalf("want an actionable send failure, got %v", err)
	}
	if got := r.secrets.state(t).Context; got != oldContext {
		t.Fatal("an ambiguous iLink refusal discarded the stored context")
	}
	if strings.Contains(err.Error(), oldContext) || strings.Contains(err.Error(), secondPart) {
		t.Fatal("the failure disclosed private data")
	}

	r.ilink.say(owner, "fresh owner message")
	eventually(t, "the new owner message", func() bool { return len(r.hub.got()) == 2 })
	if err := send(ask); err != nil {
		t.Fatal(err)
	}
	r.ilink.mu.Lock()
	ids := slices.Clone(r.ilink.clientIDs)
	r.ilink.mu.Unlock()
	if len(ids) != 3 || ids[0] == ids[1] || ids[1] != ids[2] {
		t.Fatalf("want only the failed part retried with the same client_id, got %v", ids)
	}
	want := []sentText{
		{To: owner, Context: oldContext, Text: firstPart},
		{To: owner, Context: r.secrets.state(t).Context, Text: secondPart},
	}
	if got := r.ilink.texts(); !slices.Equal(got, want) {
		t.Fatalf("want one delivery per part in the corresponding owner context, got %d deliveries", len(got))
	}
}

func TestLateMessageFromPreviousBindingDoesNotReplaceOwnerContext(t *testing.T) {
	r := newRigWithILink(t, true, &fakeILink{t: t})
	r.ilink.say(owner, "old owner message")
	eventually(t, "the old owner message", func() bool { return len(r.hub.got()) == 1 })
	r.bot.mu.Lock()
	oldClient, oldCreds := r.bot.client, *r.bot.st.Creds
	r.bot.mu.Unlock()
	const newOwner = "other@im.wechat"
	rebindAskRig(r, newOwner)
	newContext := r.secrets.state(t).Context

	ctx := context.Background()
	r.bot.handle(ctx, oldClient, oldCreds, ilink.Message{ID: "message:old", From: owner, ContextToken: "old-poll-context", Text: "old poll message"})
	if got := r.secrets.state(t).Context; got != newContext {
		t.Fatalf("a poll from the previous binding replaced the new owner's context: %q", got)
	}
}
