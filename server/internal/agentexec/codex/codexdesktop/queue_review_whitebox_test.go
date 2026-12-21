package codexdesktop

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// These Send-now review scenarios moved verbatim in behavior from
// server/internal/node/codex_queue_review_test.go (#33387, W10-1a3). The node
// tests keep the *Node/RPC wiring; the same Driver state machine is exercised
// here through the node-free Remote/Host ports with identical scripts and
// assertion intent (steer/delete/start counts and refusal codes).

func workingReviewThread() ThreadInfo {
	return NewThreadInfo("thread-1", "", proto.StatusWorking, "review-turn", "", false)
}

func TestCodexSendNowScansEveryQueuePageBeforeUnique(t *testing.T) {
	r := &queueFakeRemote{responses: map[string]func(map[string]any) (any, error){}}
	var deleted bool
	r.responses["thread/queue/list"] = func(p map[string]any) (any, error) {
		if p["cursor"] == "page2" {
			return map[string]any{"data": []any{queuedEntryFixture("duplicate", "same queued text")}}, nil
		}
		data := []any{}
		if !deleted {
			data = append(data, queuedEntryFixture("first", "same queued text"))
		}
		return map[string]any{"data": data, "nextCursor": "page2"}, nil
	}
	r.responses["thread/queue/delete"] = func(map[string]any) (any, error) {
		deleted = true
		return map[string]any{}, nil
	}
	r.responses["turn/steer"] = func(map[string]any) (any, error) {
		return map[string]any{"turnId": "review-turn"}, nil
	}
	d := newQueueNowDriver(r, workingReviewThread())
	err := d.SendCodexQueuedNow(context.Background(), "sess-1")
	if err == nil {
		t.Fatal("cross-page duplicate must refuse")
	}
	if code := rpcCode(err); code != "send_now_unrecognized" {
		t.Fatalf("code = %q, want send_now_unrecognized: %v", code, err)
	}
	if r.count("turn/steer") != 0 || r.count("thread/queue/delete") != 0 {
		t.Fatalf("cross-page duplicate must refuse without steer/delete: steer=%d delete=%d",
			r.count("turn/steer"), r.count("thread/queue/delete"))
	}
}

func TestCodexSendNowPaginatesThenSteersAndDeletesUnique(t *testing.T) {
	r := &queueFakeRemote{responses: map[string]func(map[string]any) (any, error){}}
	var deleted bool
	r.responses["thread/queue/list"] = func(p map[string]any) (any, error) {
		if p["cursor"] == "page2" {
			return map[string]any{"data": []any{queuedEntryFixture("q2", "second page unrelated")}}, nil
		}
		data := []any{}
		if !deleted {
			data = append(data, queuedEntryFixture("q1", "only wanted text"))
		}
		return map[string]any{"data": data, "nextCursor": "page2"}, nil
	}
	r.responses["thread/queue/delete"] = func(p map[string]any) (any, error) {
		deleted = true
		if p["queuedSubmissionId"] != "q1" {
			t.Fatalf("delete id = %v, want q1", p["queuedSubmissionId"])
		}
		return map[string]any{"deleted": true}, nil
	}
	r.responses["turn/steer"] = func(p map[string]any) (any, error) {
		if p["expectedTurnId"] != "review-turn" {
			t.Fatalf("steer expectedTurnId = %v, want review-turn", p["expectedTurnId"])
		}
		return map[string]any{"turnId": "review-turn"}, nil
	}
	d := newQueueNowDriver(r, workingReviewThread())
	if err := d.SendCodexQueuedNow(context.Background(), "sess-1"); err != nil {
		t.Fatalf("unique paged entry must send: %v", err)
	}
	if r.count("turn/steer") != 1 || r.count("thread/queue/delete") != 1 {
		t.Fatalf("want one steer and one delete, got steer=%d delete=%d",
			r.count("turn/steer"), r.count("thread/queue/delete"))
	}
}

func TestCodexSendNowRefusesWhenTurnJustEndedWithoutStartingOne(t *testing.T) {
	r := &queueFakeRemote{
		responses:  map[string]func(map[string]any) (any, error){},
		turnState:  func(context.Context, string) (string, bool, bool) { return "", false, false },
		threadView: nil,
	}
	ended := NewThreadInfo("thread-1", "", proto.StatusDone, "", "ended-turn", false)
	r.threadView = &ended
	r.responses["thread/queue/list"] = func(map[string]any) (any, error) {
		return map[string]any{"data": []any{queuedEntryFixture("q1", "queued while it worked")}}, nil
	}
	d := newQueueNowDriver(r, ended)
	err := d.SendCodexQueuedNow(context.Background(), "sess-1")
	if err == nil {
		t.Fatal("a queue Send now with no active turn must refuse")
	}
	if code := rpcCode(err); code != "send_now_unsupported" {
		t.Fatalf("code = %q, want send_now_unsupported: %v", code, err)
	}
	if got := r.count("turn/steer") + r.count("turn/start") + r.count("thread/queue/delete"); got != 0 {
		t.Fatalf("ended turn must not steer/start/delete, calls=%d", got)
	}
}

func TestCodexSendNowRefusesEntryWithNonTextInput(t *testing.T) {
	r := &queueFakeRemote{responses: map[string]func(map[string]any) (any, error){}}
	mixed := map[string]any{"id": "media1", "input": []any{
		map[string]any{"type": "text", "text": "look at this"},
		map[string]any{"type": "localImage", "path": "/tmp/x.png"},
	}}
	r.responses["thread/queue/list"] = func(map[string]any) (any, error) {
		return map[string]any{"data": []any{mixed}}, nil
	}
	d := newQueueNowDriver(r, workingReviewThread())
	err := d.SendCodexQueuedNow(context.Background(), "sess-1")
	if err == nil {
		t.Fatal("an entry with non-text input must be refused")
	}
	if code := rpcCode(err); code != "send_now_unsupported" {
		t.Fatalf("code = %q, want send_now_unsupported: %v", code, err)
	}
	if r.count("turn/steer") != 0 || r.count("thread/queue/delete") != 0 {
		t.Fatalf("mixed entry must not steer/delete, steer=%d delete=%d",
			r.count("turn/steer"), r.count("thread/queue/delete"))
	}
}

func TestCodexSendNowStartsPausedQueueAfterInterrupt(t *testing.T) {
	r := &queueFakeRemote{responses: map[string]func(map[string]any) (any, error){}}
	var started bool
	mixed := map[string]any{"id": "q-media", "input": []any{
		map[string]any{"type": "text", "text": "resume"},
		map[string]any{"type": "localImage", "path": "/tmp/a.png"},
	}}
	r.responses["thread/queue/list"] = func(map[string]any) (any, error) {
		if started {
			return map[string]any{"data": []any{}}, nil
		}
		return map[string]any{"data": []any{mixed}}, nil
	}
	r.responses["thread/queue/start"] = func(p map[string]any) (any, error) {
		started = true
		if p["queuedSubmissionId"] != "q-media" {
			t.Fatalf("start id = %v, want q-media", p["queuedSubmissionId"])
		}
		return map[string]any{"turn": map[string]any{"id": "t-next"}}, nil
	}
	paused := NewThreadInfo("thread-1", "", proto.StatusWorking, "", "", true)
	d := newQueueNowDriver(r, paused)
	if err := d.SendCodexQueuedNow(context.Background(), "sess-1"); err != nil {
		t.Fatalf("sendCodexQueuedNow after interrupt failed: %v", err)
	}
	if r.count("thread/queue/start") != 1 || r.count("turn/steer") != 0 || r.count("thread/queue/delete") != 0 {
		t.Fatalf("want queue/start only, got start=%d steer=%d del=%d",
			r.count("thread/queue/start"), r.count("turn/steer"), r.count("thread/queue/delete"))
	}
	if len(r.applyStart) != 1 || r.applyStart[0] != "thread-1:t-next" {
		t.Fatalf("ApplyQueueStart = %v, want thread-1:t-next", r.applyStart)
	}
}
