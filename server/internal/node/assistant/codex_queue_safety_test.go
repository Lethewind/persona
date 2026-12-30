package assistant

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A steer reaches the running turn independently of the queue delete.
// Lose the reply to either operation once, while retaining the wire state.
type pendingQueue struct {
	codexWire
	lost, pending, client string
	unknown               bool
	steers                []string
}

func (w *pendingQueue) ThreadSnapshot() (string, string, string) { return "thread", "turn", "" }
func (w *pendingQueue) TurnStarted(string)                       { panic("unexpected start") }
func (w *pendingQueue) DisplayedQueue() (string, *QueueRecovery) {
	return CodexQueueRevision("thread", w.entries), &w.recovery
}
func (w *pendingQueue) RememberTexts(string, []string, string)    {}
func (w *pendingQueue) EditState(string) (string, *QueueRecovery) { return w.pending, &w.recovery }
func (w *pendingQueue) SendNowDoubt(string) (string, string, bool) {
	return w.pending, w.client, w.unknown
}
func (w *pendingQueue) SetSendNowDoubt(_, id, cid string, unknown bool) {
	w.pending, w.client, w.unknown = id, cid, unknown
}
func (w *pendingQueue) rpc(ctx context.Context, method string, p json.RawMessage, out any) error {
	if method == "turn/steer" {
		var req struct{ Input []json.RawMessage }
		if err := json.Unmarshal(p, &req); err != nil {
			return err
		}
		w.steers = append(w.steers, NewCodexQueueEntry("", "", req.Input).Text())
	}
	if w.lost == method {
		w.lost = ""
		return context.DeadlineExceeded
	}
	if method == "turn/steer" {
		return nil
	}
	if method == "thread/queue/delete" && out == nil {
		out = new(json.RawMessage)
	}
	return w.call(ctx, method, p, out)
}

func wantPendingDelivery(t *testing.T, err error) {
	t.Helper()
	e, ok := err.(*rpc.Error)
	var data struct{ Delivered string }
	if !ok || e.Code != "send_now_in_doubt" || json.Unmarshal(e.Data, &data) != nil || data.Delivered != "unknown" {
		t.Fatalf("want unknown delivery, got %v", err)
	}
}

func TestCodexSendNowLostSteerReceipt(t *testing.T) {
	w := &pendingQueue{lost: "turn/steer"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	for range 2 {
		wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	}
	if !w.unknown || !slices.Equal(w.steers, []string{"A"}) || len(w.writes) != 0 || len(w.entries) != 2 {
		t.Fatalf("steers=%v writes=%v pending=%q", w.steers, w.writes, w.pending)
	}
	// An absent submission cannot prove delivery or authorize steering B on this retry.
	w.entries = w.entries[1:]
	wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	if w.pending != "" || len(w.steers) != 1 || len(w.writes) != 0 {
		t.Fatalf("retry changed the next row: %+v", w)
	}
}

func TestCodexSendNowExplicitRejectionClearsPending(t *testing.T) {
	w := &pendingQueue{}
	w.entries = []CodexQueueEntry{wireEntry("a", "A")}
	rejected := &nodekit.CodexError{Message: "turn ended"}
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		if m == "turn/steer" {
			return rejected
		}
		return w.rpc(ctx, m, p, out)
	}
	if err := CodexSendNow(t.Context(), call, w); err != rejected || w.pending != "" || len(w.writes) != 0 {
		t.Fatalf("rejected steer: %v %+v", err, w)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil || len(w.entries) != 0 || len(w.steers) != 1 {
		t.Fatalf("retry: %v %+v", err, w)
	}
}

func TestCodexQueueReorderAfterSteer(t *testing.T) {
	w := &pendingQueue{lost: "thread/queue/delete"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	_, err := CodexEditQueue(t.Context(), w.rpc, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	wantPendingDelivery(t, err)
	if w.pending != "id-a" || w.unknown || len(w.writes) != 0 {
		t.Fatalf("lost pending removal: %+v", w)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.steers, []string{"A"}) || !slices.Equal(wireTags(w.entries), []string{"b"}) || w.pending != "" {
		t.Fatalf("steers=%v remaining=%v", w.steers, wireTags(w.entries))
	}
}

func TestCodexQueueReorderNeverDropsKeptInputs(t *testing.T) {
	w := &pendingQueue{lost: "thread/queue/add"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}
	_, err := CodexEditQueue(t.Context(), w.rpc, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	if w.lost != "" || refusalCode(err) != "queue_edit_in_doubt" || len(w.writes) != 0 || !slices.Equal(wireTags(w.entries), []string{"a", "b"}) {
		t.Fatalf("error=%v writes=%v remaining=%v", err, w.writes, wireTags(w.entries))
	}
}

func TestCodexQueueDeleteRequiresOriginalSubmission(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("old", "check")}}
	expected, _ := w.listed()
	revision := CodexQueueRevision("thread", w.entries)
	w.entries = []CodexQueueEntry{wireEntry("new", "check")}
	for _, stale := range []string{revision, "", CodexQueueRevision("other", w.entries)} {
		_, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{}, expected, stale)
		want := "queue_changed"
		if stale == "" {
			want = "queue_attachment_identity_required"
		}
		if refusalCode(err) != want || len(w.writes) != 0 || !slices.Equal(wireTags(w.entries), []string{"new"}) {
			t.Fatalf("stale delete: %v remaining=%v", err, wireTags(w.entries))
		}
	}
	_, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{}, expected, CodexQueueRevision("thread", w.entries))
	if err != nil || len(w.entries) != 0 {
		t.Fatalf("current delete: %v remaining=%v", err, wireTags(w.entries))
	}
}

// Fail one step of a mixed reorder and deletion. The omitted C stays until
// both moves have finished. A timeout can happen on either side of a write.
func TestCodexQueueMoveFailureWindows(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   int
		mode string
		want string
	}{
		{"lost add receipt", 1, "after", "abc"},
		{"missing add id", 1, "empty", "abc"},
		{"cleanup unavailable", 1, "offline", "abcb"},
		{"taken before removal", 2, "taken", "ac"},
		{"taken and undo failed", 2, "undo", "acb"},
		{"missing delete receipt", 2, "empty", "abcb"},
		{"delete still pending", 2, "before", "abcb"},
		{"delete committed", 2, "after", "acb"},
		{"second add failed", 3, "before", "acb"},
		{"second delete pending", 4, "before", "acba"},
		{"second delete committed", 4, "after", "cba"},
		{"omitted deletion failed", 5, "before", "cba"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B"), wireEntry("c", "C")}}
			step := 0
			call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
				if m == "thread/queue/list" {
					if step > 0 && tc.mode == "offline" {
						return context.DeadlineExceeded
					}
					return w.call(ctx, m, p, out)
				}
				step++
				if step == tc.at {
					switch tc.mode {
					case "before":
						return context.DeadlineExceeded
					case "after", "offline":
						if err := w.call(ctx, m, p, out); err != nil {
							t.Fatal(err)
						}
						return context.DeadlineExceeded
					case "empty":
						if m == "thread/queue/add" {
							if err := w.call(ctx, m, p, new(json.RawMessage)); err != nil {
								t.Fatal(err)
							}
						}
						return nil
					case "taken", "undo":
						w.entries = slices.Delete(w.entries, 1, 2)
					}
				} else if step > tc.at && tc.mode == "undo" {
					return context.DeadlineExceeded
				}
				return w.call(ctx, m, p, out)
			}
			_, err := CodexEditQueue(t.Context(), call, w, "thread", []int{1, 0}, []string{"A", "B", "C"}, CodexQueueRevision("thread", w.entries))
			if got := strings.Join(wireTags(w.entries), ""); refusalCode(err) != "queue_edit_in_doubt" || got != tc.want {
				t.Fatalf("step=%d err=%v queue=%s want=%s", step, err, got, tc.want)
			}
			if len(w.entries) == 4 {
				_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0, 1, 2}, ListedCodexQueueTexts(w.entries), CodexQueueRevision("thread", w.entries))
				if err != nil || len(w.entries) != 3 {
					t.Fatalf("remove extra copy: %v %v", err, wireTags(w.entries))
				}
			}
		})
	}
}

func TestCodexQueueExtraPictureCanBeRemoved(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "A"), wireEntry("p", ""), wireEntry("b", "B")}}
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		// Lose the second append reply and time out withdrawing its copy.
		// The original ID is the only safe survivor in this direction.
		if m == "thread/queue/add" && w.added == 1 {
			if err := w.call(ctx, m, p, out); err != nil {
				t.Fatal(err)
			}
			return context.DeadlineExceeded
		}
		if m == "thread/queue/delete" && strings.Contains(string(p), "again-2") {
			return context.DeadlineExceeded
		}
		return w.call(ctx, m, p, out)
	}
	_, err := CodexEditQueue(t.Context(), call, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
	shown := ListedCodexQueueTexts(w.entries)
	if refusalCode(err) != "queue_edit_in_doubt" || !slices.Equal(shown, []string{"A", "B", "📎"}) {
		t.Fatalf("error=%v shown=%q", err, shown)
	}
	_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0, 1}, shown, CodexQueueRevision("thread", w.entries))
	if err != nil || strings.Join(wireTags(w.entries), "") != "apb" || w.entries[1].ID() != "id-p" {
		t.Fatalf("error=%v entries=%v", err, w.entries)
	}
}

func TestCodexQueueLegacyTextBesideAttachment(t *testing.T) {
	w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "photo"), NewCodexQueueEntry("plain", "", []json.RawMessage{json.RawMessage(`{"type":"text","text":"same"}`)})}}
	_, err := CodexEditQueue(t.Context(), w.call, w, "thread", nil, []string{"photo", "same"}, "")
	if refusalCode(err) != "queue_attachment_identity_required" || len(w.writes) != 0 {
		t.Fatalf("mixed delete: %v %v", err, w.writes)
	}
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	if !strings.Contains(rec.Body.String(), "附件") {
		t.Fatalf("missing attachment guidance: %s", rec.Body.String())
	} // i18n-ignore
	_, err = CodexEditQueue(t.Context(), w.call, w, "thread", []int{0}, []string{"photo", "same"}, "")
	if err != nil || len(w.entries) != 1 || w.entries[0].ID() != "id-a" {
		t.Fatalf("legacy text: %v %v", err, w.entries)
	}
}

type pausedPending struct{ *pendingQueue }

func (w pausedPending) ThreadSnapshot() (string, string, string) { return "thread", "", "turn" }

func TestCodexPendingHeadAllowsOtherEditsAndExit(t *testing.T) {
	w := &pendingQueue{lost: "turn/steer"}
	w.entries = []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B"), wireEntry("c", "C")}
	wantPendingDelivery(t, CodexSendNow(t.Context(), w.rpc, w))
	err := CodexSendNow(t.Context(), w.rpc, pausedPending{w})
	wantPendingDelivery(t, err)
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	if !strings.Contains(rec.Body.String(), "取回编辑") {
		t.Fatal(rec.Body.String())
	} // i18n-ignore
	edit := func(keep []int, revision string) error {
		_, err := CodexEditQueue(t.Context(), w.rpc, w, "thread", keep, ListedCodexQueueTexts(w.entries), revision)
		return err
	}
	rev := func() string { return CodexQueueRevision("thread", w.entries) }
	wantPendingDelivery(t, edit([]int{1, 0, 2}, rev()))
	wantPendingDelivery(t, edit([]int{1, 2}, ""))
	if len(w.writes) != 0 {
		t.Fatal(w.writes)
	}
	if err := edit([]int{0, 2, 1}, rev()); err != nil {
		t.Fatal(err)
	}
	if err := edit([]int{0, 1}, rev()); err != nil {
		t.Fatal(err)
	}
	if w.pending != "id-a" || w.entries[0].ID() != w.pending || strings.Join(wireTags(w.entries), "") != "ac" {
		t.Fatal(w.entries)
	}
	if err := edit([]int{1}, rev()); err != nil || w.pending != "" || len(w.steers) != 1 {
		t.Fatalf("exit: %v pending=%s steers=%v", err, w.pending, w.steers)
	}
	if err := CodexSendNow(t.Context(), w.rpc, w); err != nil || !slices.Equal(w.steers, []string{"A", "C"}) {
		t.Fatalf("send: %v %v", err, w.steers)
	}
}

func TestCodexSendNowNeverMatchesPaperclipCaption(t *testing.T) {
	for _, caption := range []string{"B", "📎"} {
		w := &pendingQueue{}
		pic := wireEntry("p", "")
		w.entries = []CodexQueueEntry{pic, NewCodexQueueEntry("other", "", pic.Inputs()), wireEntry("later", caption)}
		err := CodexSendNow(t.Context(), w.rpc, w)
		rec := httptest.NewRecorder()
		apierr.Call(zhWriter{rec}, err)
		if !strings.Contains(rec.Body.String(), "队首") {
			t.Fatal(rec.Body.String())
		} // i18n-ignore
		if refusalCode(err) != "send_now_unrecognized" || len(w.steers)+len(w.writes) != 0 || len(w.entries) != 3 {
			t.Fatalf("err=%v steers=%v entries=%v", err, w.steers, w.entries)
		}
	}
}

func TestCodexQueuePullbackLostDeleteReturnsDraft(t *testing.T) {
	w := &pendingQueue{pending: "id-a", unknown: true}
	w.entries = []CodexQueueEntry{wireEntry("a", "original")}
	call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
		err := w.call(ctx, m, p, out)
		if m == "thread/queue/delete" && err == nil {
			return context.DeadlineExceeded
		}
		return err
	}
	_, err := CodexEditQueue(t.Context(), call, w, "thread", nil, []string{"original"}, CodexQueueRevision("thread", w.entries))
	if refusalCode(err) != "queue_edit_in_doubt" || len(w.entries) != 0 || w.pending != "" {
		t.Fatalf("delete: %v %+v", err, w)
	}
	rec := httptest.NewRecorder()
	apierr.Call(zhWriter{rec}, err)
	var body struct{ Queue []string }
	if json.Unmarshal(rec.Body.Bytes(), &body) != nil || !slices.Equal(body.Queue, []string{"original"}) {
		t.Fatal(rec.Body.String())
	}
}

func TestCodexQueueLegacyAmbiguousText(t *testing.T) {
	plain := func(id string) CodexQueueEntry {
		return NewCodexQueueEntry(id, "", []json.RawMessage{json.RawMessage(`{"type":"text","text":"same"}`)})
	}
	w := &codexWire{entries: []CodexQueueEntry{plain("old")}}
	stale := CodexQueueRevision("thread", w.entries)
	w.entries = []CodexQueueEntry{plain("new")}
	if _, err := CodexEditQueue(t.Context(), w.call, w, "thread", nil, []string{"same"}, stale); refusalCode(err) != "queue_changed" {
		t.Fatal(err)
	}
	w.entries = append(w.entries, plain("next"))
	for _, expected := range [][]string{nil, {"same", "same"}} {
		if _, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{1}, expected, ""); refusalCode(err) != "queue_text_ambiguous" || len(w.writes) != 0 {
			t.Fatalf("err=%v writes=%v", err, w.writes)
		}
	}
	if _, err := CodexEditQueue(t.Context(), w.call, w, "thread", []int{1}, nil, CodexQueueRevision("thread", w.entries)); err != nil || len(w.entries) != 1 || w.entries[0].ID() != "next" {
		t.Fatalf("versioned delete: %v %v", err, w.entries)
	}
}

func TestCodexQueueMoveRecoveryOnRefresh(t *testing.T) {
	for _, mode := range []string{"late", "late after consumption", "offline", "reject", "delete timeout", "delete committed", "undo offline"} {
		t.Run(mode, func(t *testing.T) {
			w := &codexWire{entries: []CodexQueueEntry{wireEntry("a", "A"), wireEntry("b", "B")}}
			var delayed json.RawMessage
			var offline bool
			call := func(ctx context.Context, m string, p json.RawMessage, out any) error {
				if offline {
					return context.DeadlineExceeded
				}
				if m == "thread/queue/add" && strings.HasPrefix(mode, "late") {
					delayed = slices.Clone(p)
					return context.DeadlineExceeded
				}
				if m == "thread/queue/delete" && strings.Contains(string(p), "id-b") {
					switch mode {
					case "reject":
						return &nodekit.CodexError{Message: "denied"}
					case "delete timeout":
						return context.DeadlineExceeded
					case "undo offline":
						offline = true
						return &nodekit.CodexError{Message: "denied"}
					case "delete committed":
						if err := w.call(ctx, m, p, out); err != nil {
							t.Fatal(err)
						}
						return context.DeadlineExceeded
					}
				}
				err := w.call(ctx, m, p, out)
				if m == "thread/queue/add" && mode == "offline" {
					offline = true
					return context.DeadlineExceeded
				}
				return err
			}
			_, err := CodexEditQueue(t.Context(), call, w, "thread", []int{1, 0}, []string{"A", "B"}, CodexQueueRevision("thread", w.entries))
			if refusalCode(err) != "queue_edit_in_doubt" {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			apierr.Call(zhWriter{rec}, err)
			var body struct{ Error string }
			if json.Unmarshal(rec.Body.Bytes(), &body) != nil || !strings.Contains(body.Error, "2") {
				t.Fatal(rec.Body.String())
			}
			if mode == "reject" && (len(w.entries) != 2 || w.entries[1].ID() != "id-b") {
				t.Fatal(w.entries)
			}
			if delayed != nil {
				if _, _, _, err := w.recovery.snapshot(t.Context(), w.call, "thread"); err != nil {
					t.Fatal(err)
				}
				if mode == "late after consumption" {
					w.entries = w.entries[:1]
				}
				if err := w.call(t.Context(), "thread/queue/add", delayed, new(json.RawMessage)); err != nil {
					t.Fatal(err)
				}
			}
			shown, _, _, err := w.recovery.snapshot(t.Context(), w.call, "thread")
			want := []string{"A", "B"}
			if mode == "late after consumption" {
				want = want[:1]
			}
			if err != nil || !slices.Equal(shown, want) || len(w.entries) != len(want) || len(w.recovery.moves) != 0 {
				t.Fatalf("err=%v entries=%v pending=%d", err, w.entries, len(w.recovery.moves))
			}
		})
	}
}
