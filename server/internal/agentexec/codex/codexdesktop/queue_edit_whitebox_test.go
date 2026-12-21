package codexdesktop

import (
	"context"
	"slices"
	"testing"
)

// Queue-edit scenarios moved in behavior from
// server/internal/node/codex_queue_edit_test.go (#33387, W10-1a3). The node
// route/session.handle wrapper stays in the root; the Driver.EditCodexQueue
// decision and wire calls are exercised here directly with the same table.
func TestCodexQueueEditUnderAppServerRoute(t *testing.T) {
	for _, tc := range []struct {
		name     string
		expected []string
		keep     []int
		deleted  string
		code     string
	}{
		{"delete", []string{"one", "two"}, []int{1}, "q1", ""},
		{"edit", []string{"one", "two"}, []int{0}, "q2", ""},
		{"stale queue", []string{"old", "two"}, []int{1}, "", "queue_changed"},
		{"old client", nil, []int{1}, "", "queue_edit_unsupported"},
		{"multiple removals", []string{"one", "two"}, []int{}, "", "queue_edit_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &queueFakeRemote{responses: map[string]func(map[string]any) (any, error){}}
			var deleted string
			r.responses["thread/queue/list"] = func(p map[string]any) (any, error) {
				if p["cursor"] == "next" {
					return map[string]any{"data": []any{queuedEntryFixture("q2", "two")}}, nil
				}
				return map[string]any{"data": []any{queuedEntryFixture("q1", "one")}, "nextCursor": "next"}, nil
			}
			r.responses["thread/queue/delete"] = func(p map[string]any) (any, error) {
				if p["threadId"] != "thread-1" {
					t.Errorf("deleted from wrong thread: %v", p["threadId"])
				}
				deleted, _ = p["queuedSubmissionId"].(string)
				return map[string]any{"deleted": true}, nil
			}
			d := newQueueNowDriver(r, NewThreadInfo("thread-1", "", "", "", "", false))
			queue, err := d.EditCodexQueue(context.Background(), "sess-1", tc.keep, tc.expected)
			if tc.code != "" {
				if code := rpcCode(err); code != tc.code {
					t.Fatalf("want %s, got %v", tc.code, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(queue, tc.expected) {
				t.Fatalf("want original queue %v, got %v", tc.expected, queue)
			}
			if deleted != tc.deleted || r.count("thread/queue/delete") != boolCount(tc.deleted != "") || r.count("turn/steer") != 0 {
				t.Fatalf("want %d deletes of %q and no steer, got submission %q",
					boolCount(tc.deleted != ""), tc.deleted, deleted)
			}
		})
	}
}

func boolCount(v bool) int {
	if v {
		return 1
	}
	return 0
}
