//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChannelReceiveDefaultsOnlyApplyToNewConversation(t *testing.T) {
	s, f, node := admissionChannelService(t, true, nil)
	f.setSessions("worker")
	close(node.release)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "channel-default"})
	putTierProfiles(t, s, "performance",
		map[string]models.ModelTier{"focus": {Launcher: "claude", Model: "inactive-model"}},
		map[string]models.ModelTier{
			"focus": {Launcher: "claude", Model: "focus-model", Effort: "high", Aliases: []string{"focused"}},
			"other": {Launcher: "claude", Model: "other-model"},
		})

	receiveDBAdmission(t, s, channel.Message{
		ID: "first", Text: "start a focused conversation", Thread: "topic", MachineID: "worker", CandidateMachines: []string{"server"},
		DefaultTags: []string{" work ", " ", "work", "focus"}, Tier: " @focused ",
	})
	waitAdmissionDrained(t, s)
	id := boundThread(s, "topic")
	if id == "" || id == "m1" {
		t.Fatalf("new thread conversation = %q", id)
	}
	requireChannelTags(t, s, id, "work", "focus")
	pick, ok, err := s.models().ReadModelPick(t.Context(), "worker", id)
	if err != nil || !ok || pick.Model != "focus-model" || pick.Effort != "high" {
		t.Fatalf("stored model pick = %+v, found = %t, err = %v", pick, ok, err)
	}
	if _, err := s.setConversationTags(t.Context(), "worker", id, []string{"manual"}, titleByUser); err != nil {
		t.Fatal(err)
	}
	receiveDBAdmission(t, s, channel.Message{
		ID: "second", Text: "continue the conversation", Thread: "topic", DefaultTags: []string{"replacement"}, Tier: "other", CandidateMachines: []string{"server"},
	})
	receiveDBAdmission(t, s, channel.Message{
		ID: "main", Text: "message the main conversation", DefaultTags: []string{"replacement"}, Tier: "focus", MachineID: "worker",
	})
	waitAdmissionDrained(t, s)
	requireChannelTags(t, s, id, "manual")
	requireChannelTags(t, s, "m1")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 || f.sends[0]["model"] != "focus-model" || f.sends[0]["effort"] != "high" ||
		!strings.Contains(fmt.Sprint(f.sends[0]["text"]), "start a focused conversation") {
		t.Fatalf("new conversation starts = %+v", f.sends)
	}
	if len(f.sentOnce) != 2 {
		t.Fatalf("expected two continuations, got %+v", f.sentOnce)
	}
	for _, send := range f.sentOnce {
		if sid := send["session_id"]; sid != id && sid != "m1" || (sid == id) != (send["model"] == "focus-model") {
			t.Fatalf("unexpected continuation model or destination: %+v", send)
		}
	}
}

func TestChannelReceiveFallbackDeliversFirstMessage(t *testing.T) {
	cases := []struct {
		name, tier, machine, want string
		candidates                []string
	}{
		{"unknown tier and computers", "unknown", "missing", "server", []string{"missing", "offline"}},
		{"launcher and explicit computer unavailable", "unavailable", "offline", "worker", []string{"offline", " worker "}},
		{"all candidates unavailable", "", "", "server", []string{"offline", "missing"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f, node := admissionChannelService(t, true, nil)
			f.setSessions("worker")
			f.setSessions("offline")
			f.mu.Lock()
			f.down = map[string]bool{"offline": true}
			f.mu.Unlock()
			close(node.release)
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "channel-default"})
			putTierProfiles(t, s, "economy", map[string]models.ModelTier{
				"unavailable": {Launcher: "absent-launcher", Model: "never-picked"},
			}, nil)
			receiveDBAdmission(t, s, channel.Message{
				ID: "first", Text: "deliver the original request", Thread: "topic",
				Tier: tc.tier, DefaultTags: []string{"keep"}, MachineID: tc.machine, CandidateMachines: tc.candidates,
			})
			waitAdmissionDrained(t, s)
			id := boundThread(s, "topic")
			requireChannelTags(t, s, id, "keep")
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.ContainsFunc(f.sessions[tc.want], func(sess proto.Session) bool { return sess.SessionID == id }) ||
				len(f.sends) != 1 || f.sends[0]["model"] != "channel-default" ||
				!strings.Contains(fmt.Sprint(f.sends[0]["text"]), "deliver the original request") {
				t.Fatalf("expected one start on %s with the default model and original request: %+v", tc.want, f.sends)
			}
		})
	}
}

func TestChannelReceiveDefaultsIgnoreFirstMainConversation(t *testing.T) {
	s, f, node := admissionChannelService(t, true, nil)
	f.setSessions("worker")
	close(node.release)
	setSettings(t, s, func(v *Settings) { v.Main = "" })
	setModel(t, s, models.PurposeMain, ModelBinding{Provider: "launcher.claude", Model: "main-default"})
	putTierProfiles(t, s, "economy", map[string]models.ModelTier{
		"focus": {Launcher: "claude", Model: "focus-model"},
	}, nil)
	receiveDBAdmission(t, s, channel.Message{
		ID: "first", Text: "start the main conversation", DefaultTags: []string{"private"}, Tier: "focus", MachineID: "worker",
	})
	waitAdmissionDrained(t, s)
	id := s.settings(t.Context()).Main
	if id == "" || id == "m1" {
		t.Fatalf("main conversation was not started: %q", id)
	}
	requireChannelTags(t, s, id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sessions["worker"]) != 0 || len(f.sends) != 1 || f.sends[0]["model"] != "main-default" {
		t.Fatalf("new main conversation starts = %+v", f.sends)
	}
}

func requireChannelTags(t *testing.T, s *Service, id string, want ...string) {
	t.Helper()
	var records convtags.Records
	_, err := s.store().Setting(t.Context(), convtags.BookKey, &records)
	var got []string
	if rec := records[id]; rec != nil {
		got = rec.Tags
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("stored tags for %s = %v, want %v, err = %v", id, got, want, err)
	}
}

func TestChannelReceiveConcurrentFirstThreadMessages(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveDBAdmission(t, s, channel.Message{ID: "first", Text: "synthetic request", Thread: "chat_example:root_example"})
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	receiveDBAdmission(t, s, channel.Message{ID: "second", Text: "synthetic request", Thread: "chat_example:root_example"})
	// A second start while the first is unresolved proves the routing race. On a
	// serialized implementation the observation deadline expires instead.
	select {
	case <-h.second:
	case <-time.After(200 * time.Millisecond):
	}
	release.Do(func() { close(h.release) })
	waitUntil(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sends)+len(f.sentOnce) >= 2 })
	if got := h.starts.Load(); got != 1 {
		t.Fatalf("same thread started %d conversations, want one start and one continuation", got)
	}
}

func TestChannelReceiveDualTopicKeepsOrderWhenAliasArrives(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receive := func(id, thread, topic string) {
		t.Helper()
		m := channel.Message{ID: id, Text: "topic request", Thread: thread,
			ChatID: "oc_group", ChatKind: channel.ChatKindTopic, TopicID: topic}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
			t.Fatal(err)
		}
	}
	receive("first", "oc_group:omt_topic", "")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	// The second message bridges the keys before a structured-only message follows it.
	receive("second", "oc_group:omt_topic", "omt_topic")
	receive("third", "", "omt_topic")
	select {
	case <-h.second:
	case <-time.After(200 * time.Millisecond):
	}
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if h.starts.Load() != 1 || len(f.sentOnce) != 2 {
		t.Fatalf("topic across alias discovery: starts=%d continuations=%d, want 1 and 2", h.starts.Load(), len(f.sentOnce))
	}
	for _, send := range f.sentOnce {
		if send["session_id"] != "s1" {
			t.Fatalf("continuation sent to %v, want s1", send["session_id"])
		}
	}
}

func receiveAdmissionMessage(t *testing.T, s *Service, id, text, thread string) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"id": id, "text": text, "thread": thread, "forward": "synthetic preceding context", "quote": "synthetic quoted message"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
}

func TestChannelOrdinaryReceiptsReserveTheSameOrderedRoute(t *testing.T) {
	s, _, _ := admissionChannelService(t, true, nil)
	ctx := context.Background()
	first, err := s.admitChannelMessage(ctx, "examplechat", channel.Message{ID: "first"}, "")
	if err != nil || first == nil {
		t.Fatalf("first ordinary receipt: %v %v", first, err)
	}
	second, err := s.admitChannelMessage(ctx, "examplechat", channel.Message{ID: "second", Thread: " "}, "")
	if err != nil || second == nil || first.reservation.Done() == nil || second.reservation.Prev() != first.reservation.Done() {
		t.Fatalf("the second ordinary receipt did not follow the first: %v %v", second, err)
	}
	topic, err := s.admitChannelMessage(ctx, "examplechat", channel.Message{ID: "topic", Thread: "independent"}, "")
	if err != nil || topic == nil || topic.reservation.Prev() != nil {
		t.Fatalf("an independent topic waited on the ordinary route: %v %v", topic, err)
	}
}

func TestChannelReceiveThreadNewFollowsInFlightStart(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveAdmissionMessage(t, s, "first", "first request", "topic")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	receiveAdmissionMessage(t, s, "new", "/new", "topic")
	receiveAdmissionMessage(t, s, "later", "later request", "topic")
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	bound := boundThread(s, "topic")
	f.mu.Lock()
	defer f.mu.Unlock()
	if h.starts.Load() != 2 || len(f.sends) != 2 || len(f.sentOnce) != 0 {
		t.Fatalf("/new did not start the following request afresh: starts=%d sends=%d continuations=%d", h.starts.Load(), len(f.sends), len(f.sentOnce))
	}
	if bound != "s2" {
		t.Fatalf("binding after /new: %q, want second conversation", bound)
	}
}

func TestChannelReceiveLegacyResetOrdersStructuredTopic(t *testing.T) {
	s, f, hub := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(hub.release) })
	receive := func(m channel.Message) {
		t.Helper()
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ChannelReceive(t.Context(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
			t.Fatal(err)
		}
	}
	dual := testDualThreadMessage()
	dual.ID, dual.Text = "dual", "/new"
	receive(dual)
	waitAdmissionDrained(t, s)
	before := s.storedThreadBindingForTest("examplechat", testTopicThreadKey)

	structured := dual
	structured.ID, structured.Text, structured.Thread = "structured", "first delivery", ""
	receive(structured)
	select {
	case <-hub.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("structured delivery did not reach the node")
	}
	tail := func() <-chan struct{} {
		s.chans.mu.Lock()
		defer s.chans.mu.Unlock()
		return s.chans.bindings.Tail(channelpace.NewBindingKey(before.channel, before.topic, before.channelGeneration))
	}
	start := tail()
	receive(channel.Message{ID: "legacy-reset", Text: "/new", Thread: testLegacyThreadKey})
	if reset := tail(); start == nil || reset == nil || reset == start {
		t.Fatal("legacy /new did not join the structured delivery's queue")
	}
	structured.ID, structured.Text = "after-reset", "fresh delivery"
	receive(structured)
	release.Do(func() { close(hub.release) })
	waitAdmissionDrained(t, s)

	after := s.storedThreadBindingForTest("examplechat", testLegacyThreadKey)
	if after.topic != before.topic || after.generation != before.generation+1 {
		t.Fatalf("reset changed the topic identity or missed a generation: before=%+v after=%+v", before, after)
	}
	if hub.starts.Load() != 2 || f.sent() != 2 || boundThread(s, testTopicThreadKey) != "s2" || boundThread(s, testLegacyThreadKey) != "s2" {
		t.Fatalf("expected both formats to resolve to the fresh conversation after two starts, got %d", hub.starts.Load())
	}
	if s.refreshThreadBinding(before, "server", "s1") || boundThread(s, testLegacyThreadKey) != "s2" {
		t.Fatal("the previous generation replaced the fresh conversation")
	}
}

func TestChannelReceiveOtherThreadDoesNotWait(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveAdmissionMessage(t, s, "first", "first request", "topic-a")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	receiveAdmissionMessage(t, s, "other", "independent request", "topic-b")
	select {
	case <-h.second:
	case <-time.After(5 * time.Second):
		t.Fatal("another topic waited for the blocked topic")
	}
	waitUntil(t, func() bool { return boundThread(s, "topic-b") != "" })
	receiveAdmissionMessage(t, s, "plain", "unthreaded request", "")
	waitUntil(t, func() bool { return lastSendOnceSession(f) == "m1" })
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	if boundThread(s, "topic-a") == boundThread(s, "topic-b") {
		t.Fatal("independent topics share a conversation")
	}
}

func TestChannelReceiveThreadStartFailureReleasesNext(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	h.failFirst = true
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveAdmissionMessage(t, s, "failed", "failed request", "topic")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	receiveAdmissionMessage(t, s, "retry", "next request", "topic")
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	if h.starts.Load() != 2 || f.sent() != 1 || boundThread(s, "topic") == "" {
		t.Fatalf("failed start held the next message: starts=%d successful=%d binding=%q", h.starts.Load(), f.sent(), boundThread(s, "topic"))
	}
}

func TestChannelReceiveThreadRoutingCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		threads bool
		thread  string
	}{
		{"no capability", false, "topic"}, {"no key", true, ""}, {"blank key", true, "   "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := threadsChannelService(t, tc.threads)
			receiveAdmissionMessage(t, s, "legacy", "original request", tc.thread)
			waitUntil(t, func() bool { return lastSendOnceSession(f) == "m1" })
			waitAdmissionDrained(t, s)
			if f.sent() != 0 || boundThread(s, "topic") != "" {
				t.Fatal("legacy input opened a thread conversation")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.sentOnce) != 1 {
				t.Fatalf("legacy input delivered %d times", len(f.sentOnce))
			}
			text, _ := f.sentOnce[0]["text"].(string)
			if !strings.Contains(text, "original request") || !strings.Contains(text, "synthetic preceding context") || !strings.Contains(text, "synthetic quoted message") {
				t.Fatalf("context missing from delivery: %q", text)
			}
		})
	}
}

func TestChannelReceiveUnbindDiscardsQueuedThreadMessage(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveAdmissionMessage(t, s, "first", "in flight", "topic")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	receiveAdmissionMessage(t, s, "old", "queued before unbind", "topic")
	if err := s.ChannelUnbound(context.Background(), ChannelUnbound{Channel: "examplechat"}); err != nil {
		t.Fatal(err)
	}
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if h.starts.Load() != 1 || len(f.sentOnce) != 0 {
		t.Fatalf("queued old input delivered after unbind: starts=%d continuations=%d", h.starts.Load(), len(f.sentOnce))
	}
}

func TestChannelReceiveSameThreadKeyInOtherChannelDoesNotWait(t *testing.T) {
	s, f, h := admissionChannelService(t, true, nil)
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		var views []channel.View
		for _, id := range []string{"examplechat", "otherchat"} {
			views = append(views, channel.View{ID: id, Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{Threads: true, Asks: channel.AsksNone}})
		}
		return map[string]any{"channels": views}, nil
	})
	s.forgetChannelList()
	var release sync.Once
	defer release.Do(func() { close(h.release) })
	receiveAdmissionMessage(t, s, "first", "first channel request", "same-key")
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	raw, _ := json.Marshal(map[string]string{"id": "other", "text": "another channel request", "thread": "same-key"})
	if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "otherchat", Message: raw}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.second:
	case <-time.After(5 * time.Second):
		t.Fatal("another channel waited for the blocked channel")
	}
	waitUntil(t, func() bool { return boundThreadFor(s, "otherchat", "same-key") != "" })
	release.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	other := boundThreadFor(s, "otherchat", "same-key")
	if other == "" || other == boundThread(s, "same-key") {
		t.Fatal("channels with equal thread keys share a conversation")
	}
}

func TestChannelReceiveClaimReservesBeforePersistence(t *testing.T) {
	var s *Service
	var once sync.Once
	observed, release := make(chan bool, 1), make(chan struct{})
	st := &memOver{memStore: &memStore{}}
	st.insertChannelAdmission = func(ctx context.Context, row db.ChannelAdmission, settings map[string]any) (int64, error) {
		if row.MessageID == "first" {
			once.Do(func() {
				// saveChannelStateLocked holds the book lock: the durable claim must already have its queue position.
				observed <- s.chans.bindings.PendingCount() == 1
				<-release
			})
		}
		return st.memStore.InsertChannelAdmission(ctx, row, settings)
	}
	s, _, h := admissionChannelService(t, true, st)
	var claimRelease, startRelease sync.Once
	defer claimRelease.Do(func() { close(release) })
	defer startRelease.Do(func() { close(h.release) })
	receive := func(id, text string) <-chan error {
		done := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(map[string]string{"id": id, "text": text, "thread": "topic"})
			done <- s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw})
		}()
		return done
	}
	first := receive("first", "first request")
	select {
	case reserved := <-observed:
		if !reserved {
			t.Error("seen claim persisted before thread admission was reserved")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claim never reached persistence")
	}
	later := receive("reset", "/new")
	claimRelease.Do(func() { close(release) })
	for _, done := range []<-chan error{first, later} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("receipt blocked after claim persistence")
		}
	}
	select {
	case <-h.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never started")
	}
	startRelease.Do(func() { close(h.release) })
	waitAdmissionDrained(t, s)
	if got := boundThread(s, "topic"); got != "" {
		t.Fatalf("later /new was overtaken by the accepted request: %q", got)
	}
}

func TestChannelReceiveFailedClaimCanBeRedelivered(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	st := s.store().(*memStore)
	if _, _, err := s.threadBindingForTest(t.Context(), "examplechat", channel.Message{Thread: "topic"}); err != nil {
		t.Fatal(err)
	}
	st.FailPuts(errors.New("synthetic claim write failure"))
	raw := []byte(`{"id":"retryable","text":"request","thread":"topic"}`)
	if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err == nil {
		t.Fatal("failed durable claim was acknowledged")
	}
	s.chans.mu.Lock()
	reserved := s.chans.bindings.PendingCount()
	seen := slices.Contains(s.chans.st.Seen["examplechat"], "retryable")
	s.chans.mu.Unlock()
	if reserved != 0 || seen || f.sent() != 0 {
		t.Fatalf("failed claim left admission state: reserved=%d seen=%v starts=%d", reserved, seen, f.sent())
	}
	st.FailPuts(nil)
	if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	if err := s.ChannelReceive(context.Background(), ChannelReceive{Channel: "examplechat", Message: raw}); err != nil {
		t.Fatal(err)
	}
	waitAdmissionDrained(t, s)
	if f.sent() != 1 || boundThread(s, "topic") == "" {
		t.Fatal("redelivery did not start exactly one conversation")
	}
}

func TestChannelReceiveOldStartCannotBindNewGeneration(t *testing.T) {
	for _, threads := range []bool{true, false} {
		t.Run(fmt.Sprintf("threads=%v", threads), func(t *testing.T) {
			s, _, h := admissionChannelService(t, threads, nil)
			if !threads {
				s.chans.mu.Lock()
				s.loadChannelsLocked(context.Background())
				err := s.saveChannelsLocked("examplechat", channelPrefs{Target: &channel.Target{Kind: channel.TargetNew}})
				s.chans.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			var release sync.Once
			defer release.Do(func() { close(h.release) })
			receiveAdmissionMessage(t, s, "old", "old account request", "same-key")
			select {
			case <-h.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("old start never reached node")
			}
			if err := s.ChannelUnbound(context.Background(), ChannelUnbound{Channel: "examplechat"}); err != nil {
				t.Fatal(err)
			}
			receiveAdmissionMessage(t, s, "fresh", "new account request", "same-key")
			select {
			case <-h.second:
			case <-time.After(5 * time.Second):
				t.Fatal("new generation waited for the old node RPC")
			}
			binding := func() string {
				if threads {
					return boundThread(s, "same-key")
				}
				s.chans.mu.Lock()
				defer s.chans.mu.Unlock()
				target := s.channelPrefLocked("examplechat").Target
				if target != nil && target.Kind == channel.TargetConversation {
					return target.SessionID
				}
				return ""
			}
			waitUntil(t, func() bool { return binding() != "" })
			fresh := binding()
			release.Do(func() { close(h.release) })
			waitAdmissionDrained(t, s)
			if got := binding(); got != fresh {
				t.Fatalf("late old start replaced the new binding: got %q want %q", got, fresh)
			}
			runs := s.channelRuns("examplechat")
			if len(runs) != 1 || runs[0].SessionID != fresh || runs[0].ReplyTo != "fresh" {
				t.Fatalf("late old start restored channel run state: %+v", runs)
			}
		})
	}
}
