//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func findCursorACPSessionRow(t *testing.T, n *Node, sid string) *proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		return nil
	}
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil
	}
	for i := range res.Sessions {
		if res.Sessions[i].SessionID == sid {
			return &res.Sessions[i]
		}
	}
	return nil
}

func fetchCursorACPSessionItems(t *testing.T, n *Node, sid string) []proto.Item {
	t.Helper()
	raw, err := nodeCall(t, n, "session.items", map[string]any{
		"session_id": sid,
	})
	if err != nil {
		t.Fatalf("session.items(%s) failed: %v", sid, err)
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal session.items: %v", err)
	}
	return res.Items
}

func TestCursorACPInterruptPreservesQueueAndDrainsInOrder(t *testing.T) {
	n, workDir := setupCursorACPQueueTest(t, "11111111-2222-4333-8444-555555555555")

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "HOLD_UNTIL_CANCEL first",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})

	// Enqueue two follow-up prompts while busy.
	for _, msg := range []string{"second message", "third message"} {
		resRaw, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": sid,
			"text":       msg,
		})
		if err != nil {
			t.Fatalf("session.send(%q) failed: %v", msg, err)
		}
		var sendRes struct {
			Queued bool `json:"queued"`
		}
		if err := json.Unmarshal(resRaw, &sendRes); err != nil || !sendRes.Queued {
			t.Fatalf("session.send(%q) = %s, want queued=true", msg, string(resRaw))
		}
	}

	// Verify capabilities and visible queue on the published session row.
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		if row == nil || row.Capabilities == nil {
			return false
		}
		return row.Capabilities.QueueEdit != nil && *row.Capabilities.QueueEdit &&
			row.Capabilities.QueueSendNow != nil && *row.Capabilities.QueueSendNow &&
			slices.Equal(row.Queued, []string{"second message", "third message"})
	})

	// Interrupt the active turn: queued messages MUST survive and run in order.
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{
		"session_id": sid,
	}); err != nil {
		t.Fatalf("session.interrupt failed: %v", err)
	}

	// Wait until both queued messages finish and the session settles with an empty queue.
	waitCursorACPCondition(t, 10*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		if row == nil || len(row.Queued) != 0 {
			return false
		}
		if row.Status != proto.StatusDone && row.Status != proto.StatusIdle {
			return false
		}
		items := fetchCursorACPSessionItems(t, n, sid)
		var replies []string
		for _, it := range items {
			if it.Role == "assistant" && it.Kind == "text" {
				replies = append(replies, it.Text)
			}
		}
		return slices.Contains(replies, "echo:second message") && slices.Contains(replies, "echo:third message")
	})

	items := fetchCursorACPSessionItems(t, n, sid)
	secondIdx, thirdIdx := -1, -1
	for i, it := range items {
		if it.Role == "assistant" && it.Kind == "text" {
			if it.Text == "echo:second message" {
				secondIdx = i
			}
			if it.Text == "echo:third message" {
				thirdIdx = i
			}
		}
	}
	if secondIdx < 0 || thirdIdx < 0 || secondIdx >= thirdIdx {
		t.Fatalf("queued messages did not drain in order: secondIdx=%d thirdIdx=%d items=%+v", secondIdx, thirdIdx, items)
	}
}

func TestCursorACPQueueEditDeleteReorderClearAndSendNow(t *testing.T) {
	n, workDir := setupCursorACPQueueTest(t, "22222222-3333-4444-8555-666666666666")

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "HOLD_UNTIL_CANCEL initial",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})

	// Empty queue edit / send_now return nothing_queued.
	if _, err := nodeCall(t, n, "session.queue.edit", map[string]any{
		"session_id": sid,
		"keep":       []int{},
	}); err == nil || !strings.Contains(err.Error(), "nothing") {
		t.Fatalf("empty queue.edit err = %v, want nothing_queued", err)
	}
	if _, err := nodeCall(t, n, "session.queue.send_now", map[string]any{
		"session_id": sid,
	}); err == nil || !strings.Contains(err.Error(), "nothing") {
		t.Fatalf("empty queue.send_now err = %v, want nothing_queued", err)
	}

	// Queue three items: alpha, beta, gamma.
	for _, msg := range []string{"alpha", "beta", "gamma"} {
		if _, err := nodeCall(t, n, "session.send", map[string]any{
			"session_id": sid,
			"text":       msg,
		}); err != nil {
			t.Fatalf("session.send(%q): %v", msg, err)
		}
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && slices.Equal(row.Queued, []string{"alpha", "beta", "gamma"})
	})

	// Out-of-range index returns queue_changed without mutating the queue.
	if _, err := nodeCall(t, n, "session.queue.edit", map[string]any{
		"session_id": sid,
		"keep":       []int{0, 99},
	}); err == nil || !strings.Contains(err.Error(), "queue changed") {
		t.Fatalf("out-of-range queue.edit err = %v, want queue_changed", err)
	}

	// Delete "beta" and reorder to ["gamma", "alpha"] via keep=[2, 0].
	editRaw, err := nodeCall(t, n, "session.queue.edit", map[string]any{
		"session_id": sid,
		"keep":       []int{2, 0},
	})
	if err != nil {
		t.Fatalf("session.queue.edit([2,0]): %v", err)
	}
	var editRes proto.QueueEdit
	if err := json.Unmarshal(editRaw, &editRes); err != nil {
		t.Fatalf("unmarshal editRes: %v", err)
	}
	if !slices.Equal(editRes.Queue, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("editRes.Queue = %v, want prior queue [alpha beta gamma]", editRes.Queue)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && slices.Equal(row.Queued, []string{"gamma", "alpha"})
	})

	// Explicit clear via keep=[] empties the queue.
	if _, err := nodeCall(t, n, "session.queue.edit", map[string]any{
		"session_id": sid,
		"keep":       []int{},
	}); err != nil {
		t.Fatalf("session.queue.edit([]): %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && len(row.Queued) == 0
	})

	// Enqueue "urgent" and send_now to preempt the active HOLD_UNTIL_CANCEL turn.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "urgent",
	}); err != nil {
		t.Fatalf("session.send(urgent): %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && slices.Equal(row.Queued, []string{"urgent"})
	})

	sendNowRaw, err := nodeCall(t, n, "session.queue.send_now", map[string]any{
		"session_id": sid,
	})
	if err != nil {
		t.Fatalf("session.queue.send_now failed: %v", err)
	}
	var sendNowRes struct {
		Sent bool `json:"sent"`
	}
	if err := json.Unmarshal(sendNowRaw, &sendNowRes); err != nil || !sendNowRes.Sent {
		t.Fatalf("session.queue.send_now = %s, want sent=true", string(sendNowRaw))
	}

	waitCursorACPCondition(t, 10*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		if row == nil || len(row.Queued) != 0 || (row.Status != proto.StatusDone && row.Status != proto.StatusIdle) {
			return false
		}
		for _, it := range fetchCursorACPSessionItems(t, n, sid) {
			if it.Role == "assistant" && it.Kind == "text" && it.Text == "echo:urgent" {
				return true
			}
		}
		return false
	})
}
