//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func queuedNow(p *assistantProc) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return queuedTexts(p.queuedLocked())
}

// Claude Code notes a queued message without its words in the transcript; the node lists what it wrote and claude
// said it queued, until claude starts it (#4342).
func TestAssistantQueueFollowsCommandLifecycle(t *testing.T) {
	n, p, f := queueTestProc(t, "first", "second")
	if err := p.writeInput(assistantInput{text: "never queued", content: []map[string]any{{"type": "text", "text": "never queued"}}}); err != nil {
		t.Fatal(err)
	}
	lines := f.userLines()
	if len(lines) != 3 || lines[0].id == "" || lines[0].id == lines[1].id {
		t.Fatalf("user lines %+v, want each with an id of its own", lines)
	}
	list := n.assistantSessions()
	if len(list) != 1 || !slices.Equal(list[0].Queued, []string{"first", "second"}) {
		t.Fatalf("listed %+v, want first and second queued", list)
	}
	lifecycle(n, p, lines[0].id, "started")
	lifecycle(n, p, lines[2].id, "started")
	if got := queuedNow(p); !slices.Equal(got, []string{"second"}) {
		t.Fatalf("queue %q after first started", got)
	}
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
	if list := n.assistantSessions(); len(list[0].Queued) != 0 {
		t.Fatalf("an idle conversation lists %q queued", list[0].Queued)
	}
}

// Taking one out cancels only that one; moving one cancels from the first moved on and writes them again in the new
// order, with new ids and their content.
func TestAssistantEditQueueTouchesOnlyWhatChanges(t *testing.T) {
	n, p, f := queueTestProc(t, "a", "b", "c")
	ids := []string{}
	for _, l := range f.userLines() {
		ids = append(ids, l.id)
	}
	answer, err := n.assistantEditQueue(context.Background(), queueTestID, []int{0, 2})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answer.Queue, []string{"a", "b", "c"}) {
		t.Fatalf("answer %q, want the queue it changed", answer.Queue)
	}
	if reqs := f.requests(); len(reqs) != 1 || reqs[0]["subtype"] != "cancel_async_message" || reqs[0]["message_uuid"] != ids[1] {
		t.Fatalf("requests %v, want b's cancel only", reqs)
	}
	if len(f.userLines()) != 3 {
		t.Fatal("taking one out wrote messages again")
	}
	if got := queuedNow(p); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("queue %q", got)
	}

	if _, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0}); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()[1:]
	if len(reqs) != 2 || reqs[0]["message_uuid"] != ids[0] || reqs[1]["message_uuid"] != ids[2] {
		t.Fatalf("requests %v, want a's and c's cancels", reqs)
	}
	again := f.userLines()[3:]
	if len(again) != 2 || again[0].text != "c" || again[1].text != "a" || again[0].id == ids[2] || again[1].id == ids[0] {
		t.Fatalf("written again %+v, want c then a with new ids", again)
	}
	for _, l := range again {
		lifecycle(n, p, l.id, "queued")
	}
	if got := queuedNow(p); !slices.Equal(got, []string{"c", "a"}) {
		t.Fatalf("queue %q after the move", got)
	}
}

// A message claude took in meanwhile is never written twice; taking it out says it went in already.
func TestAssistantEditQueueLeavesWhatClaudeTook(t *testing.T) {
	n, _, f := queueTestProc(t, "a", "b")
	lines := f.userLines()
	f.taken[lines[0].id] = true
	_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1})
	if refusalCode(err) != "queue_taken" {
		t.Fatalf("taking out a taken message = %v, want queue_taken", err)
	}
	if _, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0}); err != nil {
		t.Fatalf("moving = %v", err)
	}
	again := f.userLines()[2:]
	if len(again) != 1 || again[0].text != "b" {
		t.Fatalf("written again %+v, want b only (a was taken)", again)
	}
	if _, err := n.assistantEditQueue(context.Background(), queueTestID, []int{5}); refusalCode(err) != "queue_changed" {
		t.Fatalf("an index past the queue = %v, want queue_changed", err)
	}
}

// Pulled back, a message's photos come back with it for the composer.
func TestAssistantEditQueueAnswersPhotos(t *testing.T) {
	n, p, f := queueTestProc(t, "words")
	img := proto.Image{Mime: "image/png", Data: "iVBORw0KGgo="}
	if err := p.writeInput(assistantInput{text: "with a photo", images: []proto.Image{img}, content: []map[string]any{{"type": "text", "text": "with a photo"}}}); err != nil {
		t.Fatal(err)
	}
	lines := f.userLines()
	lifecycle(n, p, lines[len(lines)-1].id, "queued")
	answer, err := n.assistantEditQueue(context.Background(), queueTestID, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Images) != 2 || len(answer.Images[0]) != 0 || len(answer.Images[1]) != 1 || answer.Images[1][0] != img {
		t.Fatalf("images %+v", answer.Images)
	}
}

// Send now is Claude Code's own: an interrupt with send_now. Nothing waiting is said so, and a Claude Code without
// these requests refuses.
func TestAssistantSendNow(t *testing.T) {
	n, p, f := queueTestProc(t, "a")
	f.sendNow = "stopped"
	if err := n.assistantSendNow(context.Background(), queueTestID); err != nil {
		t.Fatal(err)
	}
	if reqs := f.requests(); len(reqs) != 1 || reqs[0]["subtype"] != "interrupt" || reqs[0]["send_now"] != true {
		t.Fatalf("requests %v", reqs)
	}
	f.sendNow = "nothing_waiting"
	if err := n.assistantSendNow(context.Background(), queueTestID); refusalCode(err) != "nothing_queued" {
		t.Fatalf("nothing waiting = %v", err)
	}
	f.refuse = "unsupported control request: cancel_async_message"
	if _, err := n.assistantEditQueue(context.Background(), queueTestID, nil); refusalCode(err) != "assistant_control_failed" {
		t.Fatalf("an old Claude Code = %v", err)
	}
	lifecycle(n, p, f.userLines()[0].id, "started")
	before := len(f.requests())
	if err := n.assistantSendNow(context.Background(), queueTestID); refusalCode(err) != "nothing_queued" || len(f.requests()) != before {
		t.Fatalf("an empty queue = %v, and asked claude anyway", err)
	}
	p.agent = "codex"
	if _, err := n.assistantEditQueue(context.Background(), queueTestID, nil); refusalCode(err) != "queue_unsupported" {
		t.Fatalf("codex = %v", err)
	}
}

func waitForPushedQueue(t *testing.T, fh *fakeHub, want []string) {
	t.Helper()
	waitFor(t, "pushed queue update", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		s, ok := fh.pushedSessions[queueTestID]
		return ok && slices.Equal(s.Queued, want)
	})
}

// When cancelling queued messages fails mid-reorder, already-cancelled kept messages must be written back so they are
// not lost, deleted messages must stay deleted, and the updated queue must still be published to clients.
func TestAssistantEditQueueRestoresCancelledMessagesOnPartialError(t *testing.T) {
	t.Run("reorder_restores_cancelled_kept", func(t *testing.T) {
		n, p, f := queueTestProc(t, "a", "b", "c")
		fh := withFakeHub(t, n)
		n.notifySessions()
		waitForPushedQueue(t, fh, []string{"a", "b", "c"})

		ids := []string{}
		for _, l := range f.userLines() {
			ids = append(ids, l.id)
		}
		f.mu.Lock()
		f.queueAtOnce = true
		f.onControl = func(req map[string]any) {
			if req["message_uuid"] == ids[0] {
				f.mu.Lock()
				f.refuse = "cancel failed"
				f.mu.Unlock()
			}
		}
		f.mu.Unlock()

		_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0, 2})
		if refusalCode(err) != "assistant_control_failed" {
			t.Fatalf("edit error = %v, want assistant_control_failed", err)
		}
		again := f.userLines()[3:]
		if len(again) != 1 || again[0].text != "a" || again[0].id == ids[0] {
			t.Fatalf("written again = %+v, want a restored with a new id", again)
		}
		if got := queuedNow(p); !slices.Equal(got, []string{"b", "c", "a"}) {
			t.Fatalf("queue = %q, want [b c a]", got)
		}
		waitForPushedQueue(t, fh, []string{"b", "c", "a"})
	})

	t.Run("reorder_and_delete_does_not_restore_deleted", func(t *testing.T) {
		n, p, f := queueTestProc(t, "a", "b", "c")
		fh := withFakeHub(t, n)
		n.notifySessions()
		waitForPushedQueue(t, fh, []string{"a", "b", "c"})

		ids := []string{}
		for _, l := range f.userLines() {
			ids = append(ids, l.id)
		}
		f.mu.Lock()
		f.queueAtOnce = true
		f.onControl = func(req map[string]any) {
			if req["message_uuid"] == ids[1] {
				f.mu.Lock()
				f.refuse = "cancel failed"
				f.mu.Unlock()
			}
		}
		f.mu.Unlock()

		_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{2, 0})
		if refusalCode(err) != "assistant_control_failed" {
			t.Fatalf("edit error = %v, want assistant_control_failed", err)
		}
		again := f.userLines()[3:]
		if len(again) != 1 || again[0].text != "a" || again[0].id == ids[0] {
			t.Fatalf("written again = %+v, want only kept a restored", again)
		}
		if got := queuedNow(p); !slices.Equal(got, []string{"c", "a"}) {
			t.Fatalf("queue = %q, want [c a]", got)
		}
		waitForPushedQueue(t, fh, []string{"c", "a"})
	})

	t.Run("delete_only_partial_error_publishes_update", func(t *testing.T) {
		n, p, f := queueTestProc(t, "a", "b", "c")
		fh := withFakeHub(t, n)
		n.notifySessions()
		waitForPushedQueue(t, fh, []string{"a", "b", "c"})

		ids := []string{}
		for _, l := range f.userLines() {
			ids = append(ids, l.id)
		}
		f.mu.Lock()
		f.onControl = func(req map[string]any) {
			if req["message_uuid"] == ids[1] {
				f.mu.Lock()
				f.refuse = "cancel failed"
				f.mu.Unlock()
			}
		}
		f.mu.Unlock()

		_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{0})
		if refusalCode(err) != "assistant_control_failed" {
			t.Fatalf("edit error = %v, want assistant_control_failed", err)
		}
		if got := queuedNow(p); !slices.Equal(got, []string{"a", "c"}) {
			t.Fatalf("queue = %q, want [a c]", got)
		}
		waitForPushedQueue(t, fh, []string{"a", "c"})
	})
}

// If rewriting a cancelled message fails on an idle process, p.busy must not stay stuck true and the session update
// must still be published.
func TestAssistantEditQueueRewriteErrorRestoresIdleBusyAndNotifies(t *testing.T) {
	n, p, f := queueTestProc(t, "a", "b")
	fh := withFakeHub(t, n)
	n.notifySessions()
	waitForPushedQueue(t, fh, []string{"a", "b"})

	ids := []string{}
	for _, l := range f.userLines() {
		ids = append(ids, l.id)
	}
	f.mu.Lock()
	f.onControl = func(req map[string]any) {
		if req["message_uuid"] == ids[1] {
			p.mu.Lock()
			p.busy = false
			p.mu.Unlock()
			f.mu.Lock()
			f.failUsers = errors.New("broken pipe")
			f.mu.Unlock()
		}
	}
	f.mu.Unlock()

	_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0})
	if err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("edit error = %v, want broken pipe", err)
	}
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if busy {
		t.Fatal("p.busy stayed true after writeQueuedAgain failed on an idle process")
	}
	waitFor(t, "finished session update with empty queue", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		s, ok := fh.pushedSessions[queueTestID]
		return ok && s.Status == proto.StatusDone && len(s.Queued) == 0
	})
}
