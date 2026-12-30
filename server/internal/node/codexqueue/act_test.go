package codexqueue

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// queueWire answers a thread's queue calls as its app-server does, and keeps what was asked.
type queueWire struct {
	mu      sync.Mutex
	asked   []string
	answers map[string]func(params map[string]any) (any, error)
}

func (w *queueWire) call(_ context.Context, method string, params, result any) error {
	b, _ := json.Marshal(params)
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	w.mu.Lock()
	w.asked = append(w.asked, method)
	answer := w.answers[method]
	w.mu.Unlock()
	if answer == nil {
		return nil
	}
	reply, err := answer(p)
	if err != nil || result == nil {
		return err
	}
	b, _ = json.Marshal(reply)
	return json.Unmarshal(b, result)
}

func (w *queueWire) count(method string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, m := range w.asked {
		if m == method {
			n++
		}
	}
	return n
}

func queued(id, text string) map[string]any {
	return map[string]any{"id": id, "clientUserMessageId": "client-" + id, "input": []map[string]any{{"type": "text", "text": text}}}
}

func withPicture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}, {"type": "localImage", "path": "/tmp/x.png"}}}
}

func refusedAs(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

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
		{"reorder", []string{"one", "two", "three"}, []int{2, 0}, "", "queue_edit_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deleted string
			w := &queueWire{answers: map[string]func(map[string]any) (any, error){
				"thread/queue/list": func(p map[string]any) (any, error) {
					if p["cursor"] == "next" {
						return map[string]any{"data": []any{queued("q2", "two")}}, nil
					}
					return map[string]any{"data": []any{queued("q1", "one")}, "nextCursor": "next"}, nil
				},
				"thread/queue/delete": func(p map[string]any) (any, error) {
					if p["threadId"] != "thread-1" {
						t.Errorf("deleted from wrong thread: %v", p["threadId"])
					}
					deleted, _ = p["queuedSubmissionId"].(string)
					return map[string]any{"deleted": true}, nil
				},
			}}
			queue := NewThread(w.call, "thread-1")
			edit, err := PlanEdit(tc.keep, tc.expected)
			var entry Entry
			if err == nil {
				entry, err = edit.Find(t.Context(), queue)
			}
			if err == nil {
				err = queue.Delete(t.Context(), entry)
			}
			if code := refusedAs(err); code != tc.code || tc.code == "" && err != nil {
				t.Fatalf("want %q, got %v", tc.code, err)
			}
			if deleted != tc.deleted || w.count("turn/steer") != 0 {
				t.Fatalf("deleted %q, want %q and no steer", deleted, tc.deleted)
			}
			if tc.code == "" && !slices.Equal(edit.Left(), []string{tc.expected[tc.keep[0]]}) {
				t.Fatalf("left %v after keeping %v of %v", edit.Left(), tc.keep, tc.expected)
			}
		})
	}
}

func TestCodexQueueEditThatDeletedNothingSaysTheQueueChanged(t *testing.T) {
	w := &queueWire{answers: map[string]func(map[string]any) (any, error){
		"thread/queue/delete": func(map[string]any) (any, error) { return map[string]any{"deleted": false}, nil },
	}}
	if err := NewThread(w.call, "thread-1").Delete(t.Context(), NewTextEntry("q1", "one")); refusedAs(err) != "queue_changed" {
		t.Fatalf("want queue_changed, got %v", err)
	}
}

func notTaken(t *testing.T) func(string) {
	return func(id string) { t.Errorf("the turn is said to have %q", id) }
}

func TestCodexSendNowScansEveryQueuePageBeforeUnique(t *testing.T) {
	w := &queueWire{answers: map[string]func(map[string]any) (any, error){
		"thread/queue/list": func(p map[string]any) (any, error) {
			if p["cursor"] == "page2" {
				return map[string]any{"data": []any{queued("duplicate", "same queued text")}}, nil
			}
			return map[string]any{"data": []any{queued("first", "same queued text")}, "nextCursor": "page2"}, nil
		},
	}}
	_, err := NewThread(w.call, "thread-1").Steer(t.Context(), displayedRevision("first", "duplicate"), "review-turn", notTaken(t))
	if refusedAs(err) != "send_now_unrecognized" {
		t.Fatalf("a duplicate on another page must refuse: %v", err)
	}
	if w.count("turn/steer") != 0 || w.count("thread/queue/delete") != 0 {
		t.Fatalf("refused, yet asked %v", w.asked)
	}
}

func TestCodexSendNowPaginatesThenSteersAndDeletesUnique(t *testing.T) {
	var deleted bool
	var order []string
	w := &queueWire{}
	w.answers = map[string]func(map[string]any) (any, error){
		"thread/queue/list": func(p map[string]any) (any, error) {
			if p["cursor"] == "page2" {
				return map[string]any{"data": []any{queued("q2", "second page unrelated")}}, nil
			}
			data := []any{}
			if !deleted {
				data = append(data, queued("q1", "only wanted text"))
			}
			return map[string]any{"data": data, "nextCursor": "page2"}, nil
		},
		"thread/queue/delete": func(p map[string]any) (any, error) {
			deleted = true
			order = append(order, "delete")
			if p["queuedSubmissionId"] != "q1" {
				t.Errorf("delete id = %v, want q1", p["queuedSubmissionId"])
			}
			return map[string]any{"deleted": true}, nil
		},
		"turn/steer": func(p map[string]any) (any, error) {
			order = append(order, "steer")
			if p["expectedTurnId"] != "review-turn" {
				t.Errorf("steer expectedTurnId = %v, want review-turn", p["expectedTurnId"])
			}
			input, _ := json.Marshal(p["input"])
			if string(input) != `[{"text":"only wanted text","text_elements":[],"type":"text"}]` {
				t.Errorf("steer input = %s", input)
			}
			return map[string]any{"turnId": "review-turn"}, nil
		},
	}
	left, err := NewThread(w.call, "thread-1").Steer(t.Context(), displayedRevision("q1", "q2"), "review-turn", func(id string) { order = append(order, "took "+id) })
	if err != nil || len(left) != 1 || left[0].Text() != "second page unrelated" {
		t.Fatalf("left %v: %v", left, err)
	}
	if want := []string{"steer", "took client-q1", "delete"}; !slices.Equal(order, want) {
		t.Fatalf("did %v, want %v", order, want)
	}
}

// Once the turn has the message, an entry that may still be queued is said to be in doubt: it is not sent again.
func TestCodexSendNowInDoubtWhenTheEntryStays(t *testing.T) {
	for name, del := range map[string]func(map[string]any) (any, error){
		"delete refused": func(map[string]any) (any, error) { return nil, &nodekit.CodexError{Code: -32000, Message: "busy"} },
		"still listed":   func(map[string]any) (any, error) { return map[string]any{"deleted": true}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			w := &queueWire{answers: map[string]func(map[string]any) (any, error){
				"thread/queue/list":   func(map[string]any) (any, error) { return map[string]any{"data": []any{queued("q1", "one")}}, nil },
				"thread/queue/delete": del,
			}}
			_, err := NewThread(w.call, "thread-1").Steer(t.Context(), displayedRevision("q1"), "review-turn", func(string) {})
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "send_now_in_doubt" || string(re.Data) != `{"delivered":"unknown"}` || strings.Contains(re.Message, "-32000") {
				t.Fatalf("got %v", err)
			}
			if w.count("turn/steer") != 1 {
				t.Fatalf("asked %v", w.asked)
			}
		})
	}
}

func TestCodexSendNowRefusesEntryWithNonTextInput(t *testing.T) {
	w := &queueWire{answers: map[string]func(map[string]any) (any, error){
		"thread/queue/list": func(map[string]any) (any, error) {
			return map[string]any{"data": []any{withPicture("media1", "look at this")}}, nil
		},
	}}
	_, err := NewThread(w.call, "thread-1").Steer(t.Context(), displayedRevision("media1"), "review-turn", notTaken(t))
	if refusedAs(err) != "send_now_unsupported" || w.count("turn/steer") != 0 || w.count("thread/queue/delete") != 0 {
		t.Fatalf("asked %v: %v", w.asked, err)
	}
}

func TestCodexSendNowStartsPausedQueueAfterInterrupt(t *testing.T) {
	var started bool
	w := &queueWire{answers: map[string]func(map[string]any) (any, error){
		"thread/queue/list": func(map[string]any) (any, error) {
			if started {
				return map[string]any{"data": []any{}}, nil
			}
			return map[string]any{"data": []any{withPicture("q-media", "resume")}}, nil
		},
		"thread/queue/start": func(p map[string]any) (any, error) {
			started = true
			if p["queuedSubmissionId"] != "q-media" {
				t.Errorf("start id = %v, want q-media", p["queuedSubmissionId"])
			}
			return map[string]any{"turn": map[string]any{"id": "t-next"}}, nil
		},
	}}
	var turns []string
	left, err := NewThread(w.call, "thread-1").Start(t.Context(), displayedRevision("q-media"), func(_, turn string) { turns = append(turns, turn) })
	if err != nil || len(left) != 0 || !slices.Equal(turns, []string{"t-next"}) {
		t.Fatalf("left %v, started %v: %v", left, turns, err)
	}
	if w.count("turn/steer") != 0 || w.count("thread/queue/delete") != 0 {
		t.Fatalf("asked %v", w.asked)
	}
}

// The entry a steer takes is the only one of its text with an id, and plain text; a picture on any that reads the same
// refuses it.
func TestRapidPlanSteer(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "60")
	rapid.Check(t, func(rt *rapid.T) {
		texts := []string{"alpha", "beta", "gamma"}
		want := rapid.SampledFrom(texts).Draw(rt, "want")
		var entries []Entry
		matches, unsafe := 0, false
		for i := range rapid.IntRange(0, 8).Draw(rt, "entries") {
			e := Entry{input: []entryInput{{Type: "text", Text: rapid.SampledFrom(texts).Draw(rt, "text")}}}
			picture := rapid.Bool().Draw(rt, "picture")
			if picture {
				e.input = append(e.input, entryInput{Type: "localImage"})
			}
			if rapid.Bool().Draw(rt, "id") {
				e.id = "id-" + strings.Repeat("a", i+1)
				if e.input[0].Text == want {
					matches++
					unsafe = unsafe || picture
				}
			}
			entries = append(entries, e)
		}
		got, err := planSteer(want, entries)
		switch {
		case unsafe || len(entries) == 0:
			if err == nil || err.Code != "send_now_unsupported" {
				rt.Fatalf("want send_now_unsupported, got %v", err)
			}
		case matches == 1 && entries[0].HasID() && entries[0].Text() == want:
			if err != nil || got.Text() != want || !got.HasID() {
				rt.Fatalf("got %+v, %v", got, err)
			}
		default:
			if err == nil || err.Code != "send_now_unrecognized" {
				rt.Fatalf("want send_now_unrecognized for %d matches, got %v", matches, err)
			}
		}
	})
}

func TestRapidEditRemovesTheOneNotKept(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "60")
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 9).Draw(rt, "n")
		target := rapid.IntRange(0, n-1).Draw(rt, "target")
		shown, keep, left, entries := make([]string, n), []int{}, []string{}, make([]Entry, n)
		for i := range shown {
			shown[i] = "msg-" + strings.Repeat("x", i)
			entries[i] = NewTextEntry("id"+strings.Repeat("a", i+1), shown[i])
			if i != target {
				keep, left = append(keep, i), append(left, shown[i])
			}
		}
		list := func(entries []Entry) Thread {
			return NewThread(func(_ context.Context, _ string, _, result any) error {
				result.(*queueListPage).Data = entries
				return nil
			}, "thread-1")
		}
		edit, err := PlanEdit(keep, shown)
		if err != nil || !slices.Equal(edit.Left(), left) {
			rt.Fatalf("left %v, want %v: %v", edit.Left(), left, err)
		}
		if got, err := edit.Find(rt.Context(), list(entries)); err != nil || got.ID() != entries[target].ID() {
			rt.Fatalf("found %+v: %v", got, err)
		}
		if _, err := edit.Find(rt.Context(), list(entries[:n-1])); refusedAs(err) != "queue_changed" {
			rt.Fatalf("a shorter queue: %v", err)
		}
		entries[target].input = append(entries[target].input, entryInput{Type: "localImage"})
		if _, err := edit.Find(rt.Context(), list(entries)); refusedAs(err) != "queue_edit_unsupported" {
			rt.Fatalf("a picture would be lost: %v", err)
		}
	})
}

func displayedRevision(ids ...string) string {
	var entries []Entry
	for _, id := range ids {
		entries = append(entries, NewTextEntry(id, "visible"))
	}
	return Revision("thread-1", entries)
}

func TestSendNowRequiresDisplayedFirstSubmission(t *testing.T) {
	for _, paused := range []bool{false, true} {
		for name, data := range map[string][]any{
			"same text":        {queued("b", "same")},
			"inserted":         {queued("b", "other"), queued("a", "same")},
			"missing id":       {queued("", "same")},
			"missing revision": {queued("a", "same")},
		} {
			t.Run(name, func(t *testing.T) {
				w := &queueWire{answers: map[string]func(map[string]any) (any, error){
					"thread/queue/list": func(map[string]any) (any, error) { return map[string]any{"data": data}, nil },
				}}
				q := NewThread(w.call, "thread-1")
				rev := displayedRevision("a")
				if name == "missing revision" {
					rev = ""
				}
				var err error
				if paused {
					_, err = q.Start(t.Context(), rev, func(string, string) { t.Fatal("started") })
				} else {
					_, err = q.Steer(t.Context(), rev, "turn", notTaken(t))
				}
				if refusedAs(err) != "send_now_unrecognized" || w.count("thread/queue/list") != 1 || len(w.asked) != 1 {
					t.Fatalf("paused=%t calls=%v err=%v", paused, w.asked, err)
				}
			})
		}
	}
}
