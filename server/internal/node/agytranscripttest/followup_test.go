package agytranscripttest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type directAgyFixture struct {
	t        *testing.T
	rawID    string
	sid      string
	agyDir   string
	brainDir string
	call     func(method string, params, out any) error
	events   chan directEvent
}

type directEvent struct {
	method string
	params json.RawMessage
}

func newDirectAgyFixture(t *testing.T, rawID string) *directAgyFixture {
	t.Helper()
	home := newAgyFixtureHome(t, "agy")
	brainDir := filepath.Join(home.agyDir, "brain", rawID)
	if err := os.MkdirAll(filepath.Join(brainDir, ".system_generated", "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	events := make(chan directEvent, 64)
	rpc := startNodeRPC(t, nodeRPCOptions{
		onEvent: func(method string, params json.RawMessage) {
			events <- directEvent{method: method, params: append(json.RawMessage(nil), params...)}
		},
	})
	return &directAgyFixture{
		t: t, rawID: rawID, sid: "agy-" + rawID, agyDir: home.agyDir, brainDir: brainDir,
		events: events, call: rpc.call,
	}
}

func (f *directAgyFixture) writeTranscript(lines ...string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".system_generated", "logs", "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeNotices(raw string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-prompt-notices"), []byte(raw), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeSteered(raw string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-steered-inputs"), []byte(raw), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *directAgyFixture) writeRetries(raw string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.brainDir, ".persona-prompt-retries"), []byte(raw), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func retryMarkerJSON(base, inputCount int, text string, startedAt time.Time, retriedAt time.Time, endedAt time.Time) string {
	raw, err := json.Marshal(map[string]any{"version": 1, "retries": []any{map[string]any{
		"base": base, "inputCount": inputCount, "text": text,
		"startedAt": float64(startedAt.UnixMilli()), "retriedAt": float64(retriedAt.UnixMilli()), "endedAt": float64(endedAt.UnixMilli()),
	}}})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func (f *directAgyFixture) items() []proto.Item {
	f.t.Helper()
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 100}, &page); err != nil {
		f.t.Fatalf("session.items: %v", err)
	}
	return page.Items
}

func noticeReceipt(entries ...map[string]any) string {
	raw, err := json.Marshal(map[string]any{"version": 1, "notices": entries})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func noticeEntry(input int, startedAt time.Time, text, noticeText, noticeAt, turnError string) map[string]any {
	notice := map[string]any{"text": noticeText, "ts": noticeAt}
	if turnError != "" {
		notice["error"] = map[string]any{"turn_error": turnError, "turn_error_kind": "user"}
	}
	return map[string]any{
		"input": input, "startedAt": float64(startedAt.UnixMilli()),
		"textHash": hashForTest(text), "notice": notice,
	}
}

func itemIndex(items []proto.Item, pred func(proto.Item) bool) int {
	for i, item := range items {
		if pred(item) {
			return i
		}
	}
	return -1
}

func TestAgyDirectReadRetryDuplicateAndSteeredInputFollowup(t *testing.T) {
	t.Run("automatic retry duplicate is hidden and notice ordinals stay aligned", func(t *testing.T) {
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888811")
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":""}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Recovered."}`,
			`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Next."}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Done."}`,
		)
		f.writeNotices(noticeReceipt(
			noticeEntry(1, at, "Retry me.", "API Error: First turn failed", ts(8*time.Second), "First turn failed"),
			noticeEntry(2, at.Add(4*time.Second), "Next.", "API Error: Second turn failed", ts(9*time.Second), "Second turn failed"),
		))
		f.writeRetries(retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(10*time.Second)))
		items := f.items()
		var retryUsers int
		for _, item := range items {
			if item.Role == "user" && item.Text == "Retry me." {
				retryUsers++
			}
		}
		if retryUsers != 1 {
			t.Fatalf("retry duplicate was not hidden: got %d copies of the prompt in %+v", retryUsers, items)
		}
		recovered := itemIndex(items, func(it proto.Item) bool { return it.Text == "Recovered." })
		next := itemIndex(items, func(it proto.Item) bool { return it.Text == "Next." })
		done := itemIndex(items, func(it proto.Item) bool { return it.Text == "Done." })
		firstNotice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: First turn failed" })
		secondNotice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Second turn failed" })
		if recovered < 0 || next < 0 || done < 0 || firstNotice < 0 || secondNotice < 0 {
			t.Fatalf("missing projected items: %+v", items)
		}
		if !(recovered < firstNotice && firstNotice < next) {
			t.Fatalf("first notice was flushed before the retry turn finished: recovered=%d notice=%d next=%d items=%+v", recovered, firstNotice, next, items)
		}
		if items[firstNotice].Seq != 4 {
			t.Fatalf("first notice seq = %d, want tail seq 4", items[firstNotice].Seq)
		}
		if !(done < secondNotice) || items[secondNotice].Seq != 6 {
			t.Fatalf("second notice did not match input ordinal 2 at tail seq 6: done=%d notice=%d item=%+v", done, secondNotice, items[secondNotice])
		}
	})

	for _, tc := range []struct {
		name       string
		rawSteered bool
	}{
		{name: "raw steered field"},
		{name: "persisted steered marker file"},
	} {
		t.Run("steered input stays in the current turn ("+tc.name+")", func(t *testing.T) {
			f := newDirectAgyFixture(t, map[bool]string{true: "44444444-5555-4666-8777-888888888812", false: "44444444-5555-4666-8777-888888888813"}[tc.rawSteered])
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
			steeredField := ""
			if tc.rawSteered {
				steeredField = `,"steered":true`
			} else {
				f.writeSteered(`[{"ordinal":2,"text":"Steered follow-up."}]`)
			}
			f.writeTranscript(
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Owner request."}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Partial answer."}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT"`+steeredField+`,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Steered follow-up."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steered answer."}`,
				`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Next request."}`,
				`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Done."}`,
			)
			f.writeNotices(noticeReceipt(noticeEntry(1, at, "Owner request.", "API Error: Owner failed", ts(8*time.Second), "Owner failed")))
			items := f.items()
			steered := itemIndex(items, func(it proto.Item) bool { return it.Role == "user" && it.Text == "Steered follow-up." })
			answer := itemIndex(items, func(it proto.Item) bool { return it.Text == "Steered answer." })
			next := itemIndex(items, func(it proto.Item) bool { return it.Role == "user" && it.Text == "Next request." })
			notice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Owner failed" })
			if steered < 0 || answer < 0 || next < 0 || notice < 0 {
				t.Fatalf("missing projected items: %+v", items)
			}
			if !items[steered].Queued {
				t.Fatalf("steered user item was not marked queued: %+v", items[steered])
			}
			if !(steered < answer && answer < notice && notice < next) {
				t.Fatalf("notice was flushed at the steered input instead of the next non-steered boundary: steered=%d answer=%d notice=%d next=%d items=%+v", steered, answer, notice, next, items)
			}
			if items[notice].Seq != 4 {
				t.Fatalf("notice seq = %d, want turn tail seq 4", items[notice].Seq)
			}
		})
	}
}

func TestAgyDirectReadReceiptOnlyUpdateAppearsOnReload(t *testing.T) {
	f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888814")
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	f.writeTranscript(
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Check task."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Working."}`,
	)
	before := f.items()
	if itemIndex(before, func(it proto.Item) bool { return it.Kind == "notice" }) >= 0 {
		t.Fatalf("unexpected notice before receipt write: %+v", before)
	}
	f.writeNotices(noticeReceipt(noticeEntry(1, at, "Check task.", "API Error: Receipt only", ts(5*time.Second), "Receipt only")))
	after := f.items()
	notice := itemIndex(after, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Receipt only" })
	if notice < 0 {
		t.Fatalf("receipt-only update was not reflected by the direct reader: %+v", after)
	}
	if after[notice].Seq != 2 {
		t.Fatalf("notice seq = %d, want tail seq 2", after[notice].Seq)
	}
}

func TestAgyDirectReadRetryEvidenceSafetyAndStateFixes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transcript []string
	}{
		{
			name: "after error",
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Retry me."}`,
				`{"step_index":1,"type":"ERROR_MESSAGE","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:01Z","error":"Request failed"}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"Retry me."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"Recovered."}`,
			},
		},
		{
			name: "after empty reply",
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Retry me."}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":""}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"Retry me."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"Recovered."}`,
			},
		},
	} {
		t.Run("deliberate resend without retry marker stays visible ("+tc.name+")", func(t *testing.T) {
			rawID := map[string]string{"after error": "44444444-5555-4666-8777-888888888821", "after empty reply": "44444444-5555-4666-8777-888888888822"}[tc.name]
			f := newDirectAgyFixture(t, rawID)
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
			f.writeTranscript(tc.transcript...)
			f.writeNotices(noticeReceipt(noticeEntry(2, at.Add(2*time.Second), "Retry me.", "API Error: Second resend failed", ts(5*time.Second), "Second resend failed")))
			items := f.items()
			var resends int
			for _, item := range items {
				if item.Role == "user" && item.Text == "Retry me." {
					resends++
				}
			}
			if resends != 2 {
				t.Fatalf("deliberate resend was hidden: got %d copies in %+v", resends, items)
			}
			notice := itemIndex(items, func(it proto.Item) bool { return it.Kind == "notice" && it.Text == "API Error: Second resend failed" })
			recovered := itemIndex(items, func(it proto.Item) bool { return it.Text == "Recovered." })
			if notice < 0 || recovered < 0 || notice < recovered {
				t.Fatalf("second input notice did not stay at the turn tail after the reply: recovered=%d notice=%d items=%+v", recovered, notice, items)
			}
		})
	}

	t.Run("retry marker stops at steered input and out-of-window duplicate", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
		t.Run("steered input resets owner", func(t *testing.T) {
			f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888823")
			f.writeTranscript(
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
				`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Mid-turn steer."}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Recovered."}`,
			)
			f.writeSteered(`[{"ordinal":2,"text":"Mid-turn steer."}]`)
			f.writeRetries(retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(10*time.Second)))
			items := f.items()
			var resends int
			for _, item := range items {
				if item.Role == "user" && item.Text == "Retry me." {
					resends++
				}
			}
			if resends != 2 {
				t.Fatalf("steered input did not reset retry owner: got %d copies in %+v", resends, items)
			}
		})
		t.Run("out-of-window duplicate kept", func(t *testing.T) {
			f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888824")
			f.writeTranscript(
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
				`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Retry me."}`,
			)
			f.writeRetries(retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(2*time.Second)))
			items := f.items()
			var resends int
			for _, item := range items {
				if item.Role == "user" && item.Text == "Retry me." {
					resends++
				}
			}
			if resends != 2 {
				t.Fatalf("out-of-window duplicate was hidden: got %d copies in %+v", resends, items)
			}
		})
	})
}

func TestAgyDirectReadAutomaticRetryMarkerHidesOnlyExactRetry(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888825")
	f.writeTranscript(
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"Retry me."}`,
		`{"step_index":1,"type":"ERROR_MESSAGE","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(time.Second)+`","error":"UNAUTHENTICATED (code 401): Request is missing required authentication credential."}`,
		`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Retry me."}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Recovered."}`,
	)
	f.writeRetries(retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(10*time.Second)))
	items := f.items()
	var resends int
	for _, item := range items {
		if item.Role == "user" && item.Text == "Retry me." {
			resends++
		}
	}
	if resends != 1 {
		t.Fatalf("automatic retry duplicate was not hidden: got %d copies in %+v", resends, items)
	}
	for _, item := range items {
		if strings.Contains(item.Text, "UNAUTHENTICATED") {
			t.Fatalf("transient 401 step was not hidden with its automatic retry: %+v", item)
		}
	}
}

func TestAgyDirectReadSteeredClearsWakeAndCompactStateFixes(t *testing.T) {
	t.Run("steered input clears wake delivery state", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888831")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"First"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(time.Second)+`","content":"Answer."}`,
			`{"step_index":2,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"wake"}`,
			`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Steer"}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"After steer."}`,
		)
		items := f.items()
		for _, item := range items {
			if item.Wake || strings.HasSuffix(item.ID, "#-1") {
				t.Fatalf("stale wake delivery notice survived steered input: %+v", item)
			}
		}
		steer := itemIndex(items, func(it proto.Item) bool { return it.Role == "user" && it.Text == "Steer" })
		if steer < 0 || !items[steer].Queued {
			t.Fatalf("steered input item missing or not queued: %+v", items)
		}
	})

	t.Run("compact turn resets on steered follow-up", func(t *testing.T) {
		// The summarize path is exercised through the metadata reader used by session.info.
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888832")
		f.writeTranscript(
			`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(0)+`","content":"/compact"}`,
			`{"step_index":1,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"`+ts(time.Second)+`","content":"summary"}`,
			`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","steered":true,"status":"DONE","created_at":"`+ts(2*time.Second)+`","content":"Follow up after compact"}`,
			`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(3*time.Second)+`","content":"Real latest reply."}`,
			`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"`+ts(4*time.Second)+`","content":"Second turn"}`,
			`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"`+ts(5*time.Second)+`","content":"Second reply."}`,
		)
		items := f.items()
		answer := itemIndex(items, func(it proto.Item) bool { return it.Text == "Real latest reply." })
		if answer < 0 {
			t.Fatalf("missing planner reply after steered compact follow-up: %+v", items)
		}
	})

	t.Run("history projection version suffix bumped", func(t *testing.T) {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		f := newDirectAgyFixture(t, "44444444-5555-4666-8777-888888888833")
		f.writeTranscript(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + at.Format(time.RFC3339) + `","content":"Hello"}`)
		var page struct {
			History string `json:"history"`
		}
		if err := f.call("session.items", map[string]any{"session_id": f.sid, "limit": 50}, &page); err != nil {
			t.Fatalf("session.items: %v", err)
		}
		if !strings.HasSuffix(page.History, ":projection-v2") {
			t.Fatalf("history token = %q, want :projection-v2 suffix", page.History)
		}
	})
}

// A non-401 ERROR_MESSAGE between the owner prompt and its verified automatic retry must not stop the
// retry scan (companion withoutRetriedInputs, integrations/antigravity/src/prompt-session.ts): the error
// stays visible while the retried duplicate and any transient-401 step are still hidden.
func TestAgyDirectReadRetryScanSkipsNonTransientError(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	for _, tc := range []struct {
		name       string
		rawID      string
		transcript []string
	}{
		{
			name:  "non-401 error alone",
			rawID: "44444444-5555-4666-8777-888888888826",
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Retry me."}`,
				`{"step_index":1,"type":"ERROR_MESSAGE","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(time.Second) + `","error":"Request failed"}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(2*time.Second) + `","content":"Retry me."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(3*time.Second) + `","content":"Recovered."}`,
			},
		},
		{
			name:  "non-401 error after transient 401",
			rawID: "44444444-5555-4666-8777-888888888827",
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Retry me."}`,
				`{"step_index":1,"type":"ERROR_MESSAGE","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(time.Second) + `","error":"UNAUTHENTICATED (code 401): Request is missing required authentication credential."}`,
				`{"step_index":2,"type":"ERROR_MESSAGE","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(1500*time.Millisecond) + `","error":"Request failed"}`,
				`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(2*time.Second) + `","content":"Retry me."}`,
				`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(3*time.Second) + `","content":"Recovered."}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDirectAgyFixture(t, tc.rawID)
			f.writeTranscript(tc.transcript...)
			f.writeRetries(retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(10*time.Second)))
			items := f.items()
			var resends int
			for _, item := range items {
				if item.Role == "user" && item.Text == "Retry me." {
					resends++
				}
			}
			if resends != 1 {
				t.Fatalf("automatic retry duplicate was not hidden past a non-401 error: got %d copies in %+v", resends, items)
			}
			failure := itemIndex(items, func(it proto.Item) bool { return it.Text == "API Error: Request failed" })
			recovered := itemIndex(items, func(it proto.Item) bool { return it.Text == "Recovered." })
			if failure < 0 || recovered < 0 || failure > recovered {
				t.Fatalf("non-401 error did not stay visible before the recovered reply: failure=%d recovered=%d items=%+v", failure, recovered, items)
			}
			for _, item := range items {
				if strings.Contains(item.Text, "UNAUTHENTICATED") {
					t.Fatalf("transient 401 step was not hidden with its automatic retry: %+v", item)
				}
			}
		})
	}
}

func TestAgyMetaFastPathInvalidatesOnInPlaceSteeredAndRetrySidecarUpdates(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	settled := time.Now().Add(-time.Minute).Truncate(time.Second)

	readTurns := func(t *testing.T, f *directAgyFixture, sid string) int {
		t.Helper()
		var info struct {
			Turns int `json:"turns"`
		}
		if err := f.call("session.info", map[string]any{"session_id": sid}, &info); err != nil {
			t.Fatalf("session.info: %v", err)
		}
		return info.Turns
	}

	for _, tc := range []struct {
		name       string
		parentID   string
		subID      string
		sidecar    string
		initial    string
		updated    string
		transcript []string
	}{
		{
			name:     "in-place steered sidecar update",
			parentID: "44444444-5555-4666-8777-888888888831",
			subID:    "eeeeeeee-5555-4666-8777-888888888831",
			sidecar:  ".persona-steered-inputs",
			initial:  `[]`,
			updated:  `[{"ordinal":2,"text":"Steered follow-up."}]`,
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Owner request."}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(time.Second) + `","content":"Partial answer."}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(2*time.Second) + `","content":"Steered follow-up."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(3*time.Second) + `","content":"Steered answer."}`,
			},
		},
		{
			name:     "in-place retry sidecar update",
			parentID: "44444444-5555-4666-8777-888888888832",
			subID:    "eeeeeeee-5555-4666-8777-888888888832",
			sidecar:  ".persona-prompt-retries",
			initial:  `{"version":1,"retries":[]}`,
			updated:  retryMarkerJSON(-1, 1, "Retry me.", at, at.Add(1500*time.Millisecond), at.Add(10*time.Second)),
			transcript: []string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Retry me."}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(time.Second) + `","content":""}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(2*time.Second) + `","content":"Retry me."}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(3*time.Second) + `","content":"Recovered."}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDirectAgyFixture(t, tc.parentID)
			subSID, _ := f.attachSubagent(tc.subID, tc.transcript...)
			subBrain := filepath.Join(f.agyDir, "brain", tc.subID)
			transcriptPath := filepath.Join(subBrain, ".system_generated", "logs", "transcript.jsonl")
			if err := os.Chtimes(transcriptPath, settled, settled); err != nil {
				t.Fatal(err)
			}
			sidecarPath := filepath.Join(subBrain, tc.sidecar)
			if err := os.WriteFile(sidecarPath, []byte(tc.initial), 0o600); err != nil {
				t.Fatal(err)
			}
			// Warm the stat-cached metadata entry on the settled transcript.
			if got := readTurns(t, f, subSID); got != 2 {
				t.Fatalf("warm-up turns = %d, want 2", got)
			}
			// Overwrite the existing sidecar in place (leaving the brain directory ctime/mtime unchanged).
			if err := os.WriteFile(sidecarPath, []byte(tc.updated), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := readTurns(t, f, subSID); got != 1 {
				t.Fatalf("after %s: turns = %d, want 1 (stale cached metadata returned)", tc.name, got)
			}
		})
	}
}
