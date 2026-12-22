//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/proto"
)

func laterSendsCount(s *Service) int {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.st.LaterSends)
}

func storedRelayState(t *testing.T, st Store) relayState {
	t.Helper()
	var rs relayState
	if _, err := st.Setting(context.Background(), relayKey, &rs); err != nil {
		t.Fatalf("read stored relay state: %v", err)
	}
	return rs
}

func setIdleConv1(f *fakeHub) {
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
}

func sendOwnerText(t *testing.T, s *Service, text, id string) string {
	t.Helper()
	sent, err := requestSendParams(t, s, "server", "conv1", map[string]any{"text": text, "client_msg_id": id})
	if err != nil {
		t.Fatalf("MethodSendParams(%q): %v", id, err)
	}
	out, _ := sent["text"].(string)
	return out
}

func reportConv1(s *Service, id, outcome string) {
	s.ConversationSent(context.Background(), ConversationSent{MachineID: "server", SessionID: "conv1", ClientMsgID: id, Outcome: outcome})
}

func keepConv1Later(t *testing.T, s *Service, text string) {
	t.Helper()
	if _, ok := s.keepRelayLater("conv1", relayMsg{From: "conv2", FromTitle: "Lead", Text: text, At: time.Now().UTC()}); !ok {
		t.Fatalf("could not keep quiet note %q", text)
	}
}

func keepUndeliveredConv1(t *testing.T, s *Service, text, id, code string, triedAt time.Time) {
	t.Helper()
	if _, err := s.keptMessages().KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": text, "client_msg_id": id},
		Human: true, Code: code, TriedAt: triedAt,
	}); err != nil {
		t.Fatal(err)
	}
}

func sentTextFor(f *fakeHub, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	sentText := ""
	for _, c := range f.calls {
		if c.Method != DeviceSessionSend {
			continue
		}
		var a map[string]any
		_ = json.Unmarshal(c.Params, &a)
		if a["client_msg_id"] == id {
			sentText, _ = a["text"].(string)
		}
	}
	return sentText
}

// Sending a user message to a managed assistant conversation carries queued wake:false relays in front as a
// <persona-context> block, consumes them (and deletes its owner: LaterSends reservation) only once the node accepts
// the message, and publishes a snapshot that clears queuedRelays without starting any extra manager turn.
func TestOwnerSendCarriesAndDrainsQuietRelay(t *testing.T) {
	st, relay := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	f.known["conv2"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Release Lead"},
	)
	if _, err := s.toolConversationSend(context.Background(), "conv2", []byte(`{"id":"conv1","text":"Quiet sync: PR is green.","wake":false}`)); err != nil {
		t.Fatal(err)
	}
	if labels, ok := s.queuedRelays(); !ok || len(labels["conv1"]) != 1 || !strings.Contains(labels["conv1"][0], "Quiet sync: PR is green.") {
		t.Fatalf("queuedRelays before owner send = %v, %v", labels, ok)
	}
	if got := snapshotQueuedFor(f.lastSnapshot(), "conv1"); len(got) != 1 {
		t.Fatalf("snapshot queued before owner send = %v, want 1", got)
	}

	payload := sendOwnerText(t, s, "Check the latest status.", "owner-msg-1")
	if !strings.Contains(payload, `<persona-context kind="context" title="没有叫醒你的消息" url="">`) ||
		!strings.Contains(payload, "Quiet sync: PR is green.") ||
		!strings.HasSuffix(payload, "\nCheck the latest status.") {
		t.Fatalf("owner send payload did not prepend quiet relay context:\n%s", payload)
	}
	// User-visible body extraction and chat search keep only what the user typed, never raw <persona-context> markup.
	if got := strings.TrimSpace(stripContext(payload)); got != "Check the latest status." {
		t.Fatalf("stripContext = %q, want user text only", got)
	}
	if indexed, ok := searchtext.IndexText(proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "owner-msg-1", Text: payload}); !ok || indexed != "Check the latest status." {
		t.Fatalf("searchtext.IndexText = %q, %v; want user text only", indexed, ok)
	}
	// Quiet context carries another conversation's words: secret hand-off Always rules must not bypass approval,
	// while missing-reply recovery still recognizes the owner's message.
	if s.humanSent.has("conv1", "owner-msg-1", payload, false, "line-1") {
		t.Fatal("quiet relay carry must downgrade humanSent to reply-only")
	}
	if !s.humanSent.claimReply("conv1", proto.Item{ID: "line-1#0", ClientMsgID: "owner-msg-1", Text: payload}) {
		t.Fatal("missing-reply recovery stopped matching an owner message carrying quiet context")
	}

	// While in-flight: Later is still kept and the owner: carry reservation is persisted in LaterSends.
	if n := len(laterFor(s, "conv1")); n != 1 {
		t.Fatalf("quiet relay dropped before ConversationDelivered (%d left)", n)
	}
	if n := laterSendsCount(s); n != 1 {
		t.Fatalf("LaterSends while in-flight = %d, want 1", n)
	}

	f.mu.Lock()
	snapsBefore := len(f.snaps)
	f.mu.Unlock()
	writesBeforeSettle := relay.writes()

	reportConv1(s, "owner-msg-1", assistantwire.ConversationDelivered)

	if n := len(laterFor(s, "conv1")); n != 0 {
		t.Fatalf("quiet relay still waiting after ConversationDelivered: %d", n)
	}
	// Confirmed delivery deletes the owner: reservation in the same single save that drops Later.
	if n := laterSendsCount(s); n != 0 {
		t.Fatalf("LaterSends after ConversationDelivered = %d, want 0", n)
	}
	if got := relay.writes() - writesBeforeSettle; got != 1 {
		t.Fatalf("settlement relay writes = %d, want 1 combined save", got)
	}
	persisted := storedRelayState(t, st)
	if len(persisted.Later) != 0 || len(persisted.LaterSends) != 0 {
		t.Fatalf("persisted relay state not cleared after delivery: Later=%+v LaterSends=%+v", persisted.Later, persisted.LaterSends)
	}
	if labels, ok := s.queuedRelays(); !ok || len(labels["conv1"]) != 0 {
		t.Fatalf("queuedRelays after delivery = %v, %v; want empty", labels, ok)
	}
	f.mu.Lock()
	snapsAfter := len(f.snaps)
	f.mu.Unlock()
	if snapsAfter <= snapsBefore {
		t.Fatalf("expected snapshot publish after draining quiet relay (before=%d after=%d)", snapsBefore, snapsAfter)
	}
	if got := snapshotQueuedFor(f.lastSnapshot(), "conv1"); len(got) != 0 {
		t.Fatalf("snapshot queued after delivery = %v, want empty", got)
	}
	if n := f.sentTo("conv1"); n != 0 {
		t.Fatalf("manager started %d extra turn(s), want 0", n)
	}
}

// Reproduces the high-rate owner messaging scenario: 300 delivered owner sends with nothing queued write nothing to
// LaterSends, trigger zero relay state saves, and keep the serialized relay state at 2 B ("{}").
func TestOwnerSendEmptyQueueZeroRelayWritesAndNoBloat(t *testing.T) {
	st, relay := newCountingRelayStore()
	if err := st.memStore.PutSetting(context.Background(), relayKey, relayState{}); err != nil {
		t.Fatal(err)
	}
	if got := len(relay.raw()); got != 2 {
		t.Fatalf("initial relay state size = %d B, want 2 B", got)
	}
	s, f := newQuietServiceOn(t, st)
	setIdleConv1(f)

	const sends = 300
	for i := range sends {
		id := fmt.Sprintf("owner-empty-%03d", i)
		if got := sendOwnerText(t, s, "Routine user message", id); got != "Routine user message" {
			t.Fatalf("send %d altered text: %q", i, got)
		}
		reportConv1(s, id, assistantwire.ConversationDelivered)
	}
	if got := relay.writes(); got != 0 {
		t.Fatalf("relay state written %d times across %d empty-queue owner sends, want 0", got, sends)
	}
	if got := laterSendsCount(s); got != 0 {
		t.Fatalf("LaterSends = %d after %d empty-queue owner sends, want 0", got, sends)
	}
	if raw := relay.raw(); len(raw) != 2 || string(raw) != "{}" {
		t.Fatalf("relay state bloated to %d B (%q), want 2 B (\"{}\")", len(raw), string(raw))
	}
	reloaded, _ := newQuietServiceOn(t, st)
	reloaded.relays.mu.Lock()
	ok, reloadedCount := reloaded.relayLocked(context.Background()), len(reloaded.relays.st.LaterSends)
	reloaded.relays.mu.Unlock()
	if !ok || reloadedCount != 0 {
		t.Fatalf("reloaded LaterSends = %d (ok=%v), want 0", reloadedCount, ok)
	}
}

// Failed, unknown, refused, and slash-command owner sends must never drop queued wake:false messages.
func TestOwnerSendFailureAndCommandsKeepQuietRelay(t *testing.T) {
	s, f := newQuietService(t)
	f.known["conv2"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	if _, err := s.toolConversationSend(context.Background(), "conv2", []byte(`{"id":"conv1","text":"Keep me safe.","wake":false}`)); err != nil {
		t.Fatal(err)
	}

	// Failed send keeps Later.
	_ = sendOwnerText(t, s, "First try", "fail-1")
	reportConv1(s, "fail-1", assistantwire.ConversationFailed)
	if n := len(laterFor(s, "conv1")); n != 1 {
		t.Fatalf("failed send dropped quiet relay (%d left)", n)
	}

	// Unknown outcome keeps Later (at worst read twice, never lost).
	_ = sendOwnerText(t, s, "Second try", "unknown-1")
	reportConv1(s, "unknown-1", assistantwire.ConversationUnknown)
	if n := len(laterFor(s, "conv1")); n != 1 {
		t.Fatalf("unknown outcome dropped quiet relay (%d left)", n)
	}

	// Slash command carries nothing and clears nothing.
	if got := sendOwnerText(t, s, "/compact", "cmd-1"); got != "/compact" {
		t.Fatalf("slash command carried quiet relay: %q", got)
	}
	reportConv1(s, "cmd-1", assistantwire.ConversationDelivered)
	if n := len(laterFor(s, "conv1")); n != 1 {
		t.Fatalf("slash command dropped quiet relay (%d left)", n)
	}

	// Refused SendParams leaves Later untouched.
	if _, err := requestSendParams(t, s, "server", "conv1", map[string]any{"text": "Bad model", "model": "not a model id!", "client_msg_id": "bad-1"}); err == nil {
		t.Fatal("expected invalid model refusal")
	}
	if n := len(laterFor(s, "conv1")); n != 1 {
		t.Fatalf("refused SendParams dropped quiet relay (%d left)", n)
	}
}

// Retrying an owner send under the same client_msg_id:
//   - when attempt 1 carried quiet relays, retries reuse that exact reservation across manager restarts, never consume
//     later arrivals, and delete the owner: reservation once delivered;
//   - when attempt 1 had nothing queued, zero relay writes occur; a retry after a refused-before-typing failure safely
//     picks up newly arrived quiet relays, whereas an owner Retry of an in-doubt kept send (TriedAt set) does not pick
//     up newly arrived quiet relays because the node may still deduplicate client_msg_id.
func TestOwnerSendRetryIdempotentAndPreservesNewQuietRelays(t *testing.T) {
	t.Run("with_initial_quiet_relay", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		keepConv1Later(t, s, "Original quiet note.")

		firstText := sendOwnerText(t, s, "Owner prompt", "owner-retry-1")
		if !strings.Contains(firstText, "Original quiet note.") {
			t.Fatalf("first send missing original quiet note: %q", firstText)
		}

		// First attempt fails; a new quiet relay arrives before the retry.
		reportConv1(s, "owner-retry-1", assistantwire.ConversationFailed)
		keepConv1Later(t, s, "Arrived during retry.")

		// Restart the manager between attempt 1 and attempt 2.
		again, fAgain := newQuietServiceOn(t, st)
		setIdleConv1(fAgain)
		if retryText := sendOwnerText(t, again, "Owner prompt", "owner-retry-1"); retryText != firstText {
			t.Fatalf("retry payload changed:\nfirst=%q\nretry=%q", firstText, retryText)
		}

		// Restart again before session.assistant_sent arrives to verify durable settlement and owner: key cleanup.
		settled, fSettled := newQuietServiceOn(t, st)
		setIdleConv1(fSettled)
		reportConv1(settled, "owner-retry-1", assistantwire.ConversationDelivered)

		if left := laterFor(settled, "conv1"); len(left) != 1 || left[0].Text != "Arrived during retry." {
			t.Fatalf("retry consumed the wrong quiet messages: %+v", left)
		}
		if n := laterSendsCount(settled); n != 0 {
			t.Fatalf("owner: reservation lingered after retry delivery: %d", n)
		}

		// Next send with a fresh client_msg_id carries and drains the newly arrived quiet message and cleans up LaterSends.
		nextText := sendOwnerText(t, settled, "Follow up", "owner-retry-2")
		if !strings.Contains(nextText, "Arrived during retry.") || strings.Contains(nextText, "Original quiet note.") {
			t.Fatalf("next send payload = %q", nextText)
		}
		reportConv1(settled, "owner-retry-2", assistantwire.ConversationDelivered)
		if len(laterFor(settled, "conv1")) != 0 || laterSendsCount(settled) != 0 {
			t.Fatalf("next send did not clear Later/LaterSends: Later=%+v LaterSends=%d", laterFor(settled, "conv1"), laterSendsCount(settled))
		}
		if labels, ok := settled.queuedRelays(); !ok || len(labels["conv1"]) != 0 {
			t.Fatalf("queuedRelays still non-empty: %v, %v", labels, ok)
		}
	})

	t.Run("initially_empty_after_failed_send", func(t *testing.T) {
		st, relay := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)

		if firstText := sendOwnerText(t, s, "Owner prompt", "empty-fail-1"); firstText != "Owner prompt" {
			t.Fatalf("unexpected context on empty Later: %q", firstText)
		}
		if relay.writes() != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("empty-queue send wrote relay state: writes=%d LaterSends=%d", relay.writes(), laterSendsCount(s))
		}

		// Refused before typing: nothing reached the node. A quiet relay arrives before the retry.
		reportConv1(s, "empty-fail-1", assistantwire.ConversationFailed)
		keepConv1Later(t, s, "Arrived before retry.")

		retryText := sendOwnerText(t, s, "Owner prompt", "empty-fail-1")
		if !strings.Contains(retryText, "Arrived before retry.") || !strings.HasSuffix(retryText, "\nOwner prompt") {
			t.Fatalf("retry after refused empty send should carry newly queued note: %q", retryText)
		}
		reportConv1(s, "empty-fail-1", assistantwire.ConversationDelivered)
		if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("after delivery: Later=%+v LaterSends=%d", laterFor(s, "conv1"), laterSendsCount(s))
		}
	})

	t.Run("initially_empty_in_doubt_owner_retry", func(t *testing.T) {
		st, relay := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)

		// Attempt 1 had nothing queued and ended with unknown outcome; hub keeps it with CodeDeliveryUnknown (TriedAt set).
		_ = sendOwnerText(t, s, "Did this land?", "empty-doubt-1")
		if relay.writes() != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("empty-queue send wrote relay state: writes=%d LaterSends=%d", relay.writes(), laterSendsCount(s))
		}
		reportConv1(s, "empty-doubt-1", assistantwire.ConversationUnknown)
		keepUndeliveredConv1(t, s, "Did this land?", "empty-doubt-1", assistantwire.CodeDeliveryUnknown, time.Now().Add(-time.Second))

		// A quiet relay arrives after attempt 1; manager restarts; owner clicks Retry.
		keepConv1Later(t, s, "Must not be swallowed by in-doubt retry.")
		again, fAgain := newQuietServiceOn(t, st)
		setIdleConv1(fAgain)
		if code := ownerRetry(again, "empty-doubt-1"); code != http.StatusOK {
			t.Fatalf("ownerRetry status = %d, want 200", code)
		}
		again.undeliveredPass(context.Background(), time.Now().Add(time.Minute))

		if sentText := sentTextFor(fAgain, "empty-doubt-1"); sentText != "Did this land?" {
			t.Fatalf("in-doubt OwnerRetry attached quiet relay: %q", sentText)
		}
		if left := laterFor(again, "conv1"); len(left) != 1 || left[0].Text != "Must not be swallowed by in-doubt retry." {
			t.Fatalf("in-doubt OwnerRetry disturbed Later: %+v", left)
		}
		if n := laterSendsCount(again); n != 0 {
			t.Fatalf("in-doubt OwnerRetry created LaterSends entry: %d", n)
		}
	})
}

// Unnamed owner sends (no client_msg_id) lack a durable settlement key so they leave relayState.Later untouched
// instead of risking non-idempotent duplicate carry, and non-assistant Agent sessions never attach or consume quiet
// relays even if SendParams is invoked.
func TestOwnerSendWithoutClientMsgIDAndNonAssistantGuard(t *testing.T) {
	st, relay := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "agent1", MachineID: "server", Assistant: false, PaneID: "%1", Status: proto.StatusIdle},
	)
	keepConv1Later(t, s, "Needs named delivery.")
	if _, ok := s.keepRelayLater("agent1", relayMsg{From: "conv2", FromTitle: "Lead", Text: "Must stay untouched.", At: time.Now().UTC()}); !ok {
		t.Fatal("could not keep agent1 note")
	}
	writesBefore := relay.writes()

	// Non-assistant Agent session is unaffected.
	agentParams, err := requestSendParams(t, s, "server", "agent1", map[string]any{"text": "Run tests", "client_msg_id": "agent-1"})
	if err != nil {
		t.Fatalf("agent MethodSendParams: %v", err)
	}
	if agentParams["text"] != "Run tests" {
		t.Fatalf("non-assistant session got quiet relay context: %q", agentParams["text"])
	}
	s.ConversationSent(context.Background(), ConversationSent{MachineID: "server", SessionID: "agent1", ClientMsgID: "agent-1", Outcome: assistantwire.ConversationDelivered})
	if len(laterFor(s, "agent1")) != 1 {
		t.Fatal("non-assistant session modified relayState.Later")
	}

	// Repeated unnamed owner sends (no client_msg_id) neither attach quiet context nor mutate Later/LaterSends.
	for i := range 12 {
		want := fmt.Sprintf("Hello without id %d", i)
		out, err := requestSendParams(t, s, "server", "conv1", map[string]any{"text": want})
		if err != nil || out["text"] != want {
			t.Fatalf("unnamed send %d: %+v, %v", i, out, err)
		}
		reportConv1(s, "", assistantwire.ConversationDelivered)
	}
	if len(laterFor(s, "conv1")) != 1 || laterSendsCount(s) != 0 || relay.writes() != writesBefore {
		t.Fatalf("unnamed sends disturbed relay state: Later=%d LaterSends=%d extraWrites=%d",
			len(laterFor(s, "conv1")), laterSendsCount(s), relay.writes()-writesBefore)
	}

	// Next named owner send carries and drains the quiet relay cleanly.
	if named := sendOwnerText(t, s, "Named follow-up", "named-1"); !strings.Contains(named, "Needs named delivery.") {
		t.Fatalf("named send after unnamed sends: %q", named)
	}
	reportConv1(s, "named-1", assistantwire.ConversationDelivered)
	if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
		t.Fatalf("named send did not clear Later/LaterSends: Later=%d LaterSends=%d", len(laterFor(s, "conv1")), laterSendsCount(s))
	}
}

// Reusing a previously failed client_msg_id for a non-carrying send (slash command, public turn) or delivering a send
// that degraded during a relay read outage must never drop quiet messages that were not actually carried.
func TestOwnerSendReusedClientMsgIDNonCarryingDoesNotDropQuietRelay(t *testing.T) {
	t.Run("slash_command_reuses_failed_id", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		keepConv1Later(t, s, "Do not drop on /compact.")

		// Attempt 1 reserves Q1, then fails before typing.
		_ = sendOwnerText(t, s, "First try", "reuse-1")
		reportConv1(s, "reuse-1", assistantwire.ConversationFailed)
		if laterSendsCount(s) != 1 {
			t.Fatalf("expected 1 reservation after failed send, got %d", laterSendsCount(s))
		}

		// Client reuses reuse-1 for a slash command: carries nothing, clears stale reservation without touching Later.
		if cmd := sendOwnerText(t, s, "/compact", "reuse-1"); cmd != "/compact" {
			t.Fatalf("reused slash command = %q", cmd)
		}
		if laterSendsCount(s) != 0 {
			t.Fatalf("stale reservation survived non-carrying reuse: %d", laterSendsCount(s))
		}
		reportConv1(s, "reuse-1", assistantwire.ConversationDelivered)
		if left := laterFor(s, "conv1"); len(left) != 1 || left[0].Text != "Do not drop on /compact." {
			t.Fatalf("slash command delivery dropped uncarried quiet relay: %+v", left)
		}

		// Next real send still carries and drains Q1.
		if next := sendOwnerText(t, s, "Continue", "fresh-1"); !strings.Contains(next, "Do not drop on /compact.") {
			t.Fatalf("next send = %q", next)
		}
		reportConv1(s, "fresh-1", assistantwire.ConversationDelivered)
		if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("next send did not clear state: Later=%d LaterSends=%d", len(laterFor(s, "conv1")), laterSendsCount(s))
		}
	})

	t.Run("public_turn_reuses_failed_id", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		keepConv1Later(t, s, "Do not drop on public turn.")

		_ = sendOwnerText(t, s, "Private try", "reuse-pub-1")
		reportConv1(s, "reuse-pub-1", assistantwire.ConversationFailed)

		pub, err := requestSendParams(t, s, "server", "conv1", map[string]any{"text": "Public turn", "public": true, "client_msg_id": "reuse-pub-1"})
		if err != nil || pub["text"] != "Public turn" {
			t.Fatalf("reused public turn = %+v, %v", pub, err)
		}
		reportConv1(s, "reuse-pub-1", assistantwire.ConversationDelivered)
		if left := laterFor(s, "conv1"); len(left) != 1 || left[0].Text != "Do not drop on public turn." {
			t.Fatalf("public turn delivery dropped uncarried quiet relay: %+v", left)
		}
	})

	t.Run("kept_undelivered_reservation_survives_stale_slash_command", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		keepConv1Later(t, s, "Kept in doubt.")

		_ = sendOwnerText(t, s, "Original kept", "kept-reuse-1")
		reportConv1(s, "kept-reuse-1", assistantwire.ConversationUnknown)
		keepUndeliveredConv1(t, s, "Original kept", "kept-reuse-1", assistantwire.CodeDeliveryUnknown, time.Now().Add(-time.Second))

		// A stale SendParams with the same ID as a slash command must not discard the kept undelivered reservation.
		_ = sendOwnerText(t, s, "/status", "kept-reuse-1")
		if laterSendsCount(s) != 1 {
			t.Fatalf("kept undelivered reservation was cleared early: %d", laterSendsCount(s))
		}

		// Once undeliveredLook finds the kept message landed, it drains both Later and LaterSends.
		f.setItems(proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "kept-reuse-1", Text: "Original kept", TS: time.Now()})
		s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("undeliveredLook did not drain kept-reuse-1: Later=%d LaterSends=%d", len(laterFor(s, "conv1")), laterSendsCount(s))
		}
	})

	t.Run("read_outage_degrade_recovery_before_delivered_does_not_drop_later", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		seed, fSeed := newQuietServiceOn(t, st)
		setIdleConv1(fSeed)
		keepConv1Later(t, seed, "Must survive degraded retry.")
		// Attempt 1 persists a reservation for degrade-reuse-1 and fails before typing.
		_ = sendOwnerText(t, seed, "Try 1", "degrade-reuse-1")
		reportConv1(seed, "degrade-reuse-1", assistantwire.ConversationFailed)

		// Manager restarts during a transient relay read outage; attempt 2 degrades and sends without quiet relays.
		st.FailKey(relayKey, errors.New("transient read failure"))
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		if degraded := sendOwnerText(t, s, "Try 2", "degrade-reuse-1"); degraded != "Try 2" {
			t.Fatalf("degraded retry = %q", degraded)
		}

		// Storage recovers before ConversationDelivered arrives: must NOT drop Q1 (which Try 2 never carried).
		st.FailKey(relayKey, nil)
		reportConv1(s, "degrade-reuse-1", assistantwire.ConversationDelivered)
		if left := laterFor(s, "conv1"); len(left) != 1 || left[0].Text != "Must survive degraded retry." {
			t.Fatalf("degraded delivery dropped uncarried quiet relay: %+v", left)
		}
		if laterSendsCount(s) != 0 {
			t.Fatalf("stale reservation not cleared after degraded delivery: %d", laterSendsCount(s))
		}

		// Next owner send carries and drains Q1 cleanly.
		if next := sendOwnerText(t, s, "Try 3", "after-degrade-1"); !strings.Contains(next, "Must survive degraded retry.") {
			t.Fatalf("post-recovery send = %q", next)
		}
		reportConv1(s, "after-degrade-1", assistantwire.ConversationDelivered)
		if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("post-recovery send left state: Later=%d LaterSends=%d", len(laterFor(s, "conv1")), laterSendsCount(s))
		}
	})
}

// An owner send that failed, was kept in undelivered, and later succeeded via deliverKept (or landed detection)
// reuses its original client_msg_id reservation, clears only the reserved quiet relays, and deletes its owner:
// reservation from LaterSends. Deleting a kept message also forgets its owner: reservation without dropping Later.
func TestOwnerSendUndeliveredRetryAndLandedDrainQuietRelay(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	setIdleConv1(f)
	ctx := context.Background()

	keepConv1Later(t, s, "Before outage.")
	// Hub prepared send "kept-1" (reserving Q1), node failed, hub reported ConversationFailed and kept raw message.
	_ = sendOwnerText(t, s, "Resume work", "kept-1")
	reportConv1(s, "kept-1", assistantwire.ConversationFailed)
	keepUndeliveredConv1(t, s, "Resume work", "kept-1", "machine_offline", time.Time{})

	// Q2 arrives while kept-1 waits.
	keepConv1Later(t, s, "During outage.")

	// Automatic undelivered retry delivers kept-1 carrying only Q1, then clears Q1 and owner:kept-1 from LaterSends.
	s.undeliveredPass(ctx, time.Now().Add(time.Hour))
	sentText := sentTextFor(f, "kept-1")
	if !strings.Contains(sentText, "Before outage.") || strings.Contains(sentText, "During outage.") || !strings.HasSuffix(sentText, "\nResume work") {
		t.Fatalf("deliverKept payload = %q", sentText)
	}
	if left := laterFor(s, "conv1"); len(left) != 1 || left[0].Text != "During outage." {
		t.Fatalf("after deliverKept, Later = %+v; want only Q2", left)
	}
	if n := laterSendsCount(s); n != 0 {
		t.Fatalf("after deliverKept, LaterSends = %d; want 0", n)
	}

	// Now simulate an unknown-outcome send ("kept-2") that actually landed in the transcript.
	_ = sendOwnerText(t, s, "Check landed", "kept-2")
	reportConv1(s, "kept-2", assistantwire.ConversationUnknown)
	keepUndeliveredConv1(t, s, "Check landed", "kept-2", assistantwire.CodeDeliveryUnknown, time.Now().Add(-time.Second))
	f.setItems(proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: "kept-2", Text: "Check landed", TS: time.Now()})
	s.undeliveredPass(ctx, time.Now().Add(time.Hour))
	if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
		t.Fatalf("landed check did not clear Q2 and owner:kept-2: Later=%+v LaterSends=%d", laterFor(s, "conv1"), laterSendsCount(s))
	}

	// Deleting a kept undelivered message forgets its owner: reservation while preserving Later.
	keepConv1Later(t, s, "Survives delete.")
	_ = sendOwnerText(t, s, "Will delete", "kept-del")
	reportConv1(s, "kept-del", assistantwire.ConversationFailed)
	keepUndeliveredConv1(t, s, "Will delete", "kept-del", "machine_offline", time.Time{})
	if laterSendsCount(s) != 1 {
		t.Fatalf("expected 1 reservation before delete, got %d", laterSendsCount(s))
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/kept-del", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete kept message: %d %s", rec.Code, rec.Body)
	}
	if laterSendsCount(s) != 0 {
		t.Fatalf("deleting kept message left owner: reservation: %d", laterSendsCount(s))
	}
	if left := laterFor(s, "conv1"); len(left) != 1 || left[0].Text != "Survives delete." {
		t.Fatalf("deleting kept message disturbed Later: %+v", left)
	}
}

// Unsettled owner: reservations expire after ownerLaterKeep (24h, matching undeliveredGiveUp), while manager
// assistant.send once_id reservations stay until relayLaterKeep (7d).
func TestOwnerRelayLaterExpiresSoonerThanManagerOnceID(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Now().UTC()
	ownerFresh := keptwatch.CarryKey("conv1", keptwatch.OwnerOnce("fresh-owner"))
	ownerStale := keptwatch.CarryKey("conv1", keptwatch.OwnerOnce("stale-owner"))
	managerOnce := keptwatch.CarryKey("conv1", "manager-once-1")

	b := &s.relays
	b.mu.Lock()
	s.relayLocked(context.Background())
	b.st.LaterSends = map[string]relayLaterSend{
		ownerFresh:  {At: now.Add(-ownerLaterKeep + time.Hour), Text: "fresh"},
		ownerStale:  {At: now.Add(-ownerLaterKeep - time.Hour), Text: "stale"},
		managerOnce: {At: now.Add(-ownerLaterKeep - time.Hour), Text: "manager"},
	}
	s.pruneRelayLaterLocked(now)
	_, hasFresh := b.st.LaterSends[ownerFresh]
	_, hasStale := b.st.LaterSends[ownerStale]
	_, hasManager := b.st.LaterSends[managerOnce]
	b.mu.Unlock()
	if !hasFresh || hasStale || !hasManager {
		t.Fatalf("unexpected prune result: fresh=%v stale=%v manager=%v", hasFresh, hasStale, hasManager)
	}

	b.mu.Lock()
	s.pruneRelayLaterLocked(now.Add(relayLaterKeep))
	_, hasManagerAfterWeek := b.st.LaterSends[managerOnce]
	b.mu.Unlock()
	if hasManagerAfterWeek {
		t.Fatal("manager once_id reservation survived past relayLaterKeep (7d)")
	}
}

// When nothing is queued or relay state cannot be read, an owner's own message is never blocked by relay storage
// failures; when quiet messages ARE waiting and saving the carry reservation fails, the send still fails closed.
func TestOwnerSendStorageResilienceVsCarryFailClosed(t *testing.T) {
	t.Run("empty_queue_ignores_write_failure", func(t *testing.T) {
		st, relay := newCountingRelayStore()
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		st.FailPuts(errors.New("database read-only"))

		if got := sendOwnerText(t, s, "Still works when relay store is read-only", "empty-readonly-1"); got != "Still works when relay store is read-only" {
			t.Fatalf("unexpected text: %q", got)
		}
		if relay.writes() != 0 {
			t.Fatalf("empty-queue send attempted %d relay writes, want 0", relay.writes())
		}
	})

	t.Run("unreadable_relay_state_degrades_without_losing_later", func(t *testing.T) {
		st, _ := newCountingRelayStore()
		seed, _ := newQuietServiceOn(t, st)
		keepConv1Later(t, seed, "Safe while unreadable.")

		// Fresh service started while relay state is unreadable: owner message goes through without quiet context.
		st.FailKey(relayKey, errors.New("corrupt relay setting"))
		s, f := newQuietServiceOn(t, st)
		setIdleConv1(f)
		s.relays.mu.Lock()
		loaded := s.relays.loaded
		s.relays.mu.Unlock()
		if loaded {
			t.Fatal("expected relay state to stay unloaded while relayKey fails to read")
		}

		if got := sendOwnerText(t, s, "User message during relay outage", "unreadable-1"); got != "User message during relay outage" {
			t.Fatalf("unexpected text during relay read outage: %q", got)
		}
		reportConv1(s, "unreadable-1", assistantwire.ConversationDelivered)

		// Once relay storage recovers, the queued message is still intact and carried by the next owner send.
		st.FailKey(relayKey, nil)
		nextText := sendOwnerText(t, s, "After recovery", "recovered-1")
		if !strings.Contains(nextText, "Safe while unreadable.") || !strings.HasSuffix(nextText, "\nAfter recovery") {
			t.Fatalf("queued quiet relay was lost during read outage: %q", nextText)
		}
		reportConv1(s, "recovered-1", assistantwire.ConversationDelivered)
		if len(laterFor(s, "conv1")) != 0 || laterSendsCount(s) != 0 {
			t.Fatalf("post-recovery delivery left stale state: Later=%+v LaterSends=%d", laterFor(s, "conv1"), laterSendsCount(s))
		}
	})
}

// Storage failure while reserving quiet relay context stops before returning params to the hub.
func TestOwnerSendCarrySaveFailureRefusesBeforeNodeWrite(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	setIdleConv1(f)
	keepConv1Later(t, s, "Must reserve first.")
	st.FailPuts(errors.New("database unavailable"))
	if _, err := requestSendParams(t, s, "server", "conv1", map[string]any{"text": "Go", "client_msg_id": "fail-save-1"}); err == nil {
		t.Fatal("expected error when carry reservation could not be saved")
	}
	st.FailPuts(nil)
	if len(laterFor(s, "conv1")) != 1 {
		t.Fatal("failed reservation save lost quiet relay")
	}
}

// assistant.main_background_holds_turn: a background message into the main conversation is kept beside the chat, so it
// starts no round there; what waits on a decision or carries the owner's words still goes in at once, and with the
// switch off every message is sent as before. A kept message goes in with the next message the conversation gets
// anyway, as every wake: false message does.
func TestMainBackgroundHoldsTurnKeepsBackgroundWorkOutOfTheMainRound(t *testing.T) {
	background := []relayMsg{
		{From: "conv2", FromTitle: "Planning", Tool: "conversation_send", Text: "routine report"},
		{From: "supervise", Tool: superviseTool, Text: "📋 督办"},
		{From: "task1", FromTitle: "任务「x」", Tool: noticeTool, State: "done", Text: "done"},
		{From: "s1", Tool: spawnNoticeTool, Text: "spawned ended"},
	}
	atOnce := []relayMsg{
		{From: "supervise", Tool: superviseTool, Urgent: true, Text: "needs you"},
		{From: "s2", Tool: spawnNoticeTool, State: "failed", Text: "spawned failed"},
		{From: "conv2", Tool: "conversation_send", Quote: &relayRequest{BriefRequest: BriefRequest{Text: "the owner said"}}, Text: "handed over"},
		{From: "conv2", Tool: "conversation_send", Handover: "h1", Text: "handed over"},
		{From: "s1", Tool: "notify_user", Text: "the owner asked to be told"},
		{From: "conv2", Tool: "conversation_send", Priority: "urgent", Text: "urgent notice"},
	}
	for _, on := range []bool{true, false} {
		t.Run(map[bool]string{true: "switch on", false: "off (the default)"}[on], func(t *testing.T) {
			s, f := newQuietServiceOn(t, &memStore{})
			if on {
				setSettings(t, s, func(v *Settings) { v.MainBackgroundHoldsTurn = ptr(true) })
			}
			f.mu.Lock()
			f.known["conv2"] = true
			f.mu.Unlock()
			f.setSessions("server",
				proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			)
			ctx := context.Background()
			relay := func(msg relayMsg) {
				msg.At = time.Now().UTC()
				if err := s.tryDirectRelay(ctx, "server", "conv1", &msg); err != nil {
					t.Fatalf("%s: %v", msg.Tool, err)
				}
			}
			for _, msg := range background {
				relay(msg)
			}
			kept, ok := s.queuedRelays()
			if !ok {
				t.Fatal("the relay state could not be read")
			}
			wantKept, wantRounds := 0, len(background)
			if on {
				wantKept, wantRounds = len(background), 0
			}
			if got := len(kept["conv1"]); got != wantKept {
				t.Fatalf("kept beside the main chat = %d (%v), want %d", got, kept["conv1"], wantKept)
			}
			if got := len(f.notices()); got != wantRounds {
				t.Fatalf("%d background messages started a round in the main conversation, want %d", got, wantRounds)
			}
			before := len(f.notices())
			for _, msg := range atOnce {
				relay(msg)
			}
			if got, keptAfter := len(f.notices())-before, len(laterFor(s, "conv1")); got != len(atOnce) || keptAfter != 0 {
				t.Fatalf("at-once relays: started=%d (want %d), kept=%d (want 0)", got, len(atOnce), keptAfter)
			}
		})
	}
}

// Outbox-owned supervision digests (TodoDeliveryID != "") stay on the durable queue/transcript path even when
// assistant.main_background_holds_turn is on, so activeTodoDeliveries keeps fencing replayTodoOutbox until receipt
// confirmation and no duplicate replay loop or unacked outbox leak occurs.
func TestMainBackgroundHoldsTurnExemptsTodoDeliveryOutbox(t *testing.T) {
	ctx := t.Context()
	st := newCASTestStore()
	s, f := newQuietServiceOn(t, st)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	setSettings(t, s, func(v *Settings) { v.MainBackgroundHoldsTurn = ptr(true) })
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", busy)
	todo := createRequestAndPiece(t, s, "conv1", "Routine review", "", "", nil)
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
		v.Supervisor, v.State, v.DoneWhen = "conv1", reviewPending, []string{"done"}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	g := superviseSignal{Todo: todo.ID, Kind: sigReview, Key: "round-1", Detail: "routine review"}
	if g.waitsOnDecision() {
		t.Fatal("test signal must be non-urgent so only TodoDeliveryID exempts it from holdMainBackground")
	}
	key := wakeDeliveryKey(g)
	if err := s.enqueueTodoWake(ctx, g); err != nil {
		t.Fatal(err)
	}
	setSuperviseTimingsForTest(s, shortSuperviseTimings)
	s.sendDigest(ctx)
	setSuperviseTimingsForTest(s, heldSuperviseTimings())
	if s.queuedFor("conv1") != 1 || len(laterFor(s, "conv1")) != 0 {
		t.Fatalf("busy main queue=%d later=%d, want 1 and 0", s.queuedFor("conv1"), len(laterFor(s, "conv1")))
	}
	if err := s.replayTodoOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pendingKinds(s, todo.ID)) != 0 {
		t.Fatalf("replayTodoOutbox re-emitted queued outbox wake: %v", pendingKinds(s, todo.ID))
	}
	f.setSessions("server", idle)
	drainRelayTest(t, s, idle)
	if len(laterFor(s, "conv1")) != 0 || s.queuedFor("conv1") != 0 || len(f.notices()) != 1 {
		t.Fatalf("after drain: later=%d queue=%d notices=%d, want 0, 0, 1", len(laterFor(s, "conv1")), s.queuedFor("conv1"), len(f.notices()))
	}
	box := todoruntime.NewOutbox(st)
	if e, found, err := box.Lookup(ctx, key); err != nil || !found || e.State() != todoruntime.Acked() {
		t.Fatalf("outbox envelope = %+v (found=%v err=%v), want acked", e, found, err)
	}
	if err := s.replayTodoOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	setSuperviseTimingsForTest(s, shortSuperviseTimings)
	s.sendDigest(ctx)
	setSuperviseTimingsForTest(s, heldSuperviseTimings())
	if len(laterFor(s, "conv1")) != 0 || len(f.notices()) != 1 || len(pendingKinds(s, todo.ID)) != 0 {
		t.Fatalf("post-ack replay produced duplicate: later=%d notices=%d pending=%v", len(laterFor(s, "conv1")), len(f.notices()), pendingKinds(s, todo.ID))
	}
	direct := relayMsg{From: "supervise", Tool: superviseTool, Text: "outbox-owned direct", TodoDeliveryID: "delivery-direct", At: time.Now().UTC()}
	if held, err := s.holdMainBackground(ctx, "conv1", direct); held || err != nil || len(laterFor(s, "conv1")) != 0 {
		t.Fatalf("holdMainBackground unexpectedly held TodoDeliveryID message (later=%d)", len(laterFor(s, "conv1")))
	}
}
