//go:build unix

package tuisubmit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	nativetranscript "github.com/nwverse/persona/server/internal/transcript"
)

func TestTUIInputRecoveryFences(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "transcript.jsonl")
		journal := filepath.Join(dir, "inputs.json")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		open := func() *InputJournal {
			t.Helper()
			j, err := OpenInputJournal(journal)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = j.lock.Close() })
			return j
		}
		appendRows := func(rows ...map[string]any) {
			t.Helper()
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			enc := json.NewEncoder(f)
			for _, row := range rows {
				if err := enc.Encode(row); err != nil {
					t.Fatal(err)
				}
			}
		}
		queue := func(in tuiPendingInput) map[string]any {
			return map[string]any{"type": "queue-operation", "operation": "enqueue", "content": tuiDeliveryMarker(in.Token)}
		}
		j := open()
		inputs := []tuiPendingInput{
			{ID: "first", Token: "token-first", Line: json.RawMessage(`{}`), Sent: time.Now()},
			{ID: "second", Token: "token-second", Line: json.RawMessage(`{}`), Sent: time.Now()},
		}
		for _, in := range inputs {
			if staged, err := j.stage(in, path, CaptureInputPane(41)); !staged || err != nil {
				t.Fatalf("stage %s: %v, %v", in.ID, staged, err)
			}
			appendRows(queue(in))
		}
		if _, err := OpenInputJournal(journal); err == nil {
			t.Fatal("a replacement bridge opened a journal still locked by its predecessor")
		}
		if err := j.lock.Close(); err != nil {
			t.Fatal(err)
		}
		j = open()
		// The old process reads and combines both inputs just before it dies.
		// The parent never received that event or persisted the consumption.
		checks := 0
		retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool {
			checks++
			if checks == 1 {
				return false
			}
			appendRows(map[string]any{"type": "queue-operation", "operation": "dequeue"},
				map[string]any{"type": "user", "uuid": "merged", "message": map[string]any{"content": []map[string]string{
					{"type": "text", "text": tuiDeliveryMarker(inputs[0].Token)},
					{"type": "text", "text": tuiDeliveryMarker(inputs[1].Token)},
				}}})
			return true
		})
		if err != nil || len(retry) != 0 || len(outcomes) != 2 {
			t.Fatalf("merged read: retry %v, outcomes %v, error %v", retry, outcomes, err)
		}
		for i, outcome := range outcomes {
			if outcome.ID != inputs[i].ID || outcome.ModelLine != "merged" || outcome.Status != tuiInputRead {
				t.Fatalf("outcome for input %d = %+v", i, outcome)
			}
		}
	})
}

func TestTUIInputRecoveryDoesNotSpendATryTwice(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "transcript.jsonl")
	journal := filepath.Join(dir, "pending.json")
	if err := os.WriteFile(transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	appendQueue := func(in tuiPendingInput) {
		t.Helper()
		f, err := os.OpenFile(transcript, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := json.NewEncoder(f).Encode(map[string]string{
			"type": "queue-operation", "operation": "enqueue", "content": tuiDeliveryMarker(in.Token),
		}); err != nil {
			t.Fatal(err)
		}
	}
	j, err := OpenInputJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	in := tuiPendingInput{ID: "input", Token: "token", Line: json.RawMessage(`{}`), Sent: time.Now()}
	if ok, err := j.stage(in, transcript, CaptureInputPane(41)); !ok || err != nil {
		t.Fatalf("initial stage: %v, %v", ok, err)
	}
	appendQueue(in)
	dead := func(InputPane) bool { return true }
	retry, _, err := j.recover(t.Context(), dead)
	if len(retry) != 1 || !retry[0].Retried || err != nil {
		t.Fatalf("first restart: %v, %v", retry, err)
	}
	if ok, err := j.stage(retry[0], transcript, CaptureInputPane(42)); !ok || err != nil {
		t.Fatalf("stage replay: %v, %v", ok, err)
	}
	appendQueue(in)
	if err := j.lock.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = OpenInputJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	defer j.lock.Close()
	retry, outcomes, err := j.recover(t.Context(), dead)
	if err != nil || len(retry) != 0 || len(outcomes) != 1 || outcomes[0].ID != in.ID || outcomes[0].Status != tuiInputUnconfirmed {
		t.Fatalf("second restart: retry %v, outcomes %v, error %v", retry, outcomes, err)
	}
}

func TestTUIInputRecoveryPreservesCancellationAndAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, lastOperation string
		stop                bool
		want                tuiInputStatus
	}{
		{"taken back", "remove", false, tuiInputCancelled},
		{"stop before replacement", "", true, tuiInputCancelled},
		{"dequeue before user row", "dequeue", false, tuiInputUnconfirmed},
		{"partial record", "", false, tuiInputUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "transcript.jsonl")
			journal := filepath.Join(dir, "inputs.json")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			j, err := OpenInputJournal(journal)
			if err != nil {
				t.Fatal(err)
			}
			defer j.lock.Close()
			in := tuiPendingInput{ID: "one", Token: "marker", Line: json.RawMessage(`{}`), Sent: time.Now()}
			if ok, err := j.stage(in, path, CaptureInputPane(41)); !ok || err != nil {
				t.Fatalf("stage: %v, %v", ok, err)
			}
			marker := tuiDeliveryMarker(in.Token)
			enqueue, _ := json.Marshal(map[string]string{"type": "queue-operation", "operation": "enqueue", "content": marker})
			data := append(enqueue, '\n')
			if tc.lastOperation != "" {
				next, _ := json.Marshal(map[string]string{"type": "queue-operation", "operation": tc.lastOperation, "content": marker})
				data = append(data, append(next, '\n')...)
			} else if !tc.stop {
				data = append(data, []byte(`{"type":"queue-operation","operation":`)...)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.stop {
				if err := writeTUIInputFile(journal+".stop", []byte(strconv.FormatInt(in.Sent.UnixNano(), 10))); err != nil {
					t.Fatal(err)
				}
			}
			retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool { return true })
			if err != nil || len(retry) != 0 || !slices.EqualFunc(outcomes, []tuiPendingInput{{Status: tc.want}}, func(a, b tuiPendingInput) bool {
				return a.Status == b.Status
			}) {
				t.Fatalf("retry %v, outcomes %v, error %v", retry, outcomes, err)
			}
		})
	}
}

// A dequeue names no message. Persona's own messages share the queue with the owner's, so one of them starting its turn
// must neither hide an owner message still waiting behind it nor make a message that was read look unread. The manager's
// recovery of interrupted turns takes only inputs the transcript shows (AssessTurnResume), so none is taken up twice.
func TestTUIInputRecoveryAmongOtherQueuedMessages(t *testing.T) {
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	first, second := "words of first\n\n"+tuiDeliveryMarker("token-first"), "words of second\n\n"+tuiDeliveryMarker("token-second")
	op := func(operation, content string) map[string]any {
		row := map[string]any{"type": "queue-operation", "operation": operation, "timestamp": at}
		if content != "" {
			row["content"] = content
		}
		return row
	}
	absorbed := func(content string) []map[string]any {
		remove := op("remove", content)
		remove["reason"] = "absorbed_mid_turn"
		return []map[string]any{remove, {"type": "attachment", "uuid": "absorbed", "attachment": map[string]any{
			"type": "queued_command", "commandMode": "prompt", "prompt": content}}}
	}
	user := func(content any) map[string]any {
		return map[string]any{"type": "user", "uuid": "model-input", "timestamp": at.Add(time.Millisecond), "message": map[string]any{"content": content}}
	}
	answer := func(model string, after time.Duration) map[string]any {
		return map[string]any{"type": "assistant", "uuid": "answer", "timestamp": at.Add(after), "message": map[string]any{
			"model": model, "content": []map[string]string{{"type": "text", "text": "working"}}}}
	}
	queued := []map[string]any{user("an earlier message"), op("enqueue", "report before"), op("enqueue", first), op("enqueue", "report between"), op("enqueue", second)}
	reply := answer("claude-haiku-5-5", time.Second)
	const waiting, read, unsure = tuiInputStatus(""), tuiInputRead, tuiInputUnconfirmed
	for _, tc := range []struct {
		name string
		rows []map[string]any
		want [2]tuiInputStatus
	}{
		{"nothing taken", nil, [2]tuiInputStatus{waiting, waiting}},
		{"a report's turn answered", []map[string]any{op("dequeue", ""), user("report before"), reply}, [2]tuiInputStatus{waiting, waiting}},
		{"reports absorbed", append(absorbed("report before"), absorbed("report between")...), [2]tuiInputStatus{waiting, waiting}},
		{"first read, not answered", []map[string]any{op("dequeue", ""), user(first)}, [2]tuiInputStatus{read, unsure}},
		{"first answered", []map[string]any{op("dequeue", ""), user(first), reply}, [2]tuiInputStatus{read, waiting}},
		{"first absorbed", absorbed(first), [2]tuiInputStatus{read, waiting}},
		{"read with a report", []map[string]any{op("dequeue", ""), user("report before\n" + first), reply}, [2]tuiInputStatus{read, waiting}},
		{"a report's turn not answered", []map[string]any{op("dequeue", ""), user("report before")}, [2]tuiInputStatus{unsure, unsure}},
		{"dequeued, then a tool result", []map[string]any{op("dequeue", ""), user([]map[string]string{{"type": "tool_result"}}), reply}, [2]tuiInputStatus{unsure, unsure}},
		{"the turn before still writing", []map[string]any{op("dequeue", ""), user("report before"), answer("claude-haiku-5-5", -time.Second)}, [2]tuiInputStatus{unsure, unsure}},
		{"synthetic answer", []map[string]any{op("dequeue", ""), user("report before"), answer("<synthetic>", time.Second)}, [2]tuiInputStatus{unsure, unsure}},
		{"taken after the answer", []map[string]any{op("dequeue", ""), user("report before"), reply, op("dequeue", "")}, [2]tuiInputStatus{unsure, unsure}},
		{"queue emptied", []map[string]any{op("popAll", ""), user("report before"), reply}, [2]tuiInputStatus{unsure, unsure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "transcript.jsonl")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			j, err := OpenInputJournal(filepath.Join(dir, "inputs.json"))
			if err != nil {
				t.Fatal(err)
			}
			defer j.lock.Close()
			for _, id := range []string{"first", "second"} {
				in := tuiPendingInput{ID: id, Token: "token-" + id, Line: json.RawMessage(`{}`), Sent: time.Now()}
				if ok, err := j.stage(in, path, CaptureInputPane(41)); !ok || err != nil {
					t.Fatalf("stage: %v, %v", ok, err)
				}
			}
			var data []byte
			var meta nativetranscript.Meta
			var items []proto.Item
			for i, row := range append(slices.Clone(queued), tc.rows...) {
				line, _ := json.Marshal(row)
				data = append(append(data, line...), '\n')
				items = append(items, nativetranscript.ParseLine(i+1, line, &meta)...)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]tuiInputStatus{}
			for _, in := range outcomes {
				got[in.ID] = in.Status
			}
			var replayed, want []string
			for _, in := range retry {
				replayed = append(replayed, in.ID)
			}
			for i, id := range []string{"first", "second"} {
				seen := slices.Clone(items)
				for k := range seen {
					if seen[k].Role == "user" && strings.Contains(seen[k].Text, "words of "+id) {
						seen[k].ClientMsgID = id // as the node tags the row it matched to the send
					}
				}
				if _, reason := nativetranscript.AssessTurnResume(seen, false, id); (reason != nativetranscript.TurnResumeNoOwner) != (tc.want[i] == read) {
					t.Errorf("%s (%q): interrupted-turn recovery says %q", id, tc.want[i], reason)
				}
				if tc.want[i] == waiting {
					want = append(want, id)
				} else if got[id] != tc.want[i] {
					t.Errorf("%s = %q, want %q", id, got[id], tc.want[i])
				}
			}
			if !slices.Equal(replayed, want) {
				t.Fatalf("replayed %v, want %v", replayed, want)
			}
		})
	}
}
