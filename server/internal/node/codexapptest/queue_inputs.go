package codexapptest

import (
	"reflect"
	"strings"
	"testing"
)

// CheckSteer verifies the single text follow-up, turn, thread and removal.
func (q *Queue) CheckSteer(t *testing.T, thread string) {
	t.Helper()
	_, deleted, _, steers, _ := q.Snapshot()
	if len(steers) != 1 {
		t.Fatalf("steers = %d, want 1", len(steers))
	}
	if steers[0]["expectedTurnId"] != "turn-1" || steers[0]["threadId"] != thread {
		t.Fatalf("steer params = %+v", steers[0])
	}
	input, _ := steers[0]["input"].([]any)
	first, _ := input[0].(map[string]any)
	if first["text"] != "first follow-up" {
		t.Fatalf("steer text = %v", first["text"])
	}
	if len(deleted) != 1 || deleted[0] != "qa" {
		t.Fatalf("deleted = %v, want [qa]", deleted)
	}
}

// The synthetic mixed submission keeps its text, image reference and video/file
// reference as one ordered input list. Send now must steer that exact list, never
// rebuild text from the caption or read the referenced path (#44285).
func (q *Queue) CheckMixedSteer(t *testing.T, send func() error) {
	t.Helper()
	wantInputs := []map[string]any{
		{"type": "text", "text": "look at this", "text_elements": []any{}},
		{"type": "localImage", "path": "/synthetic/queued-shot.png"},
		{"type": "text", "text": "video reference: /synthetic/clip.mp4"},
	}
	q.SeedInputs(map[string]any{
		"id":                  "qa",
		"clientUserMessageId": "client-qa",
		"input":               wantInputs,
	})

	if err := send(); err != nil {
		t.Fatal(err)
	}
	_, deleted, _, steers, _ := q.Snapshot()
	if len(steers) != 1 {
		t.Fatalf("steers = %d, want 1", len(steers))
	}
	gotInputs, _ := steers[0]["input"].([]any)
	if !reflect.DeepEqual(gotInputs, QueueInputs(wantInputs)) {
		t.Fatalf("steer input = %#v, want original items %#v", gotInputs, wantInputs)
	}
	if steers[0]["clientUserMessageId"] != "client-qa" {
		t.Fatalf("steer client id = %v, want client-qa", steers[0]["clientUserMessageId"])
	}
	if len(deleted) != 1 || deleted[0] != "qa" {
		t.Fatalf("deleted = %v, want [qa]", deleted)
	}
}

// Consecutive interruptions each carry their own image and caption; both entries
// steer in order and are removed once, and a repeated click finds nothing left.
func (q *Queue) CheckConsecutiveSteers(t *testing.T, send func() error, refusalCode func(error) string) {
	t.Helper()
	first := []map[string]any{
		{"type": "text", "text": "first caption"},
		{"type": "localImage", "path": "/synthetic/first.png"},
	}
	second := []map[string]any{
		{"type": "text", "text": "second caption"},
		{"type": "localImage", "path": "/synthetic/second.png"},
	}
	q.SeedInputs(
		map[string]any{"id": "qa", "input": first},
		map[string]any{"id": "qb", "input": second},
	)

	if err := send(); err != nil {
		t.Fatalf("first send now: %v", err)
	}
	if err := send(); err != nil {
		t.Fatalf("second send now: %v", err)
	}
	_, deleted, _, steers, _ := q.Snapshot()
	if len(steers) != 2 {
		t.Fatalf("steers = %d, want 2", len(steers))
	}
	for i, want := range [][]map[string]any{first, second} {
		got, _ := steers[i]["input"].([]any)
		if !reflect.DeepEqual(got, QueueInputs(want)) {
			t.Fatalf("steer[%d] input = %#v, want %#v", i, got, want)
		}
	}
	if !reflect.DeepEqual(deleted, []string{"qa", "qb"}) {
		t.Fatalf("deleted = %v, want [qa qb]", deleted)
	}

	// A repeated click after both entries are gone must not steer again.
	if err := send(); refusalCode(err) != "nothing_queued" {
		t.Fatalf("repeat click = %v, want nothing_queued", err)
	}
	if _, _, _, steersAfter, _ := q.Snapshot(); len(steersAfter) != 2 {
		t.Fatalf("repeat click steered again: %d", len(steersAfter))
	}
}

// An item Send now cannot forward keeps the whole submission queued: no steer,
// no delete, and the stable localized code names no raw type or content.
func (q *Queue) CheckUnsupportedInput(t *testing.T, send func() error, refusalCode func(error) string) {
	t.Helper()
	q.SeedInputs(map[string]any{
		"id": "qa",
		"input": []map[string]any{
			{"type": "text", "text": "caption"},
			{"type": "audio", "path": "/synthetic/voice.wav"},
		},
	})

	err := send()
	if refusalCode(err) != "send_now_input_unsupported" {
		t.Fatalf("unsupported input = %v, want send_now_input_unsupported", err)
	}
	msg := err.Error()
	for _, leaked := range []string{"audio", "voice.wav", "caption", "/synthetic"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("refusal leaks %q: %q", leaked, msg)
		}
	}
	entries, deleted, _, steers, _ := q.Snapshot()
	if len(steers) != 0 || len(deleted) != 0 || len(entries) != 1 || entries[0]["id"] != "qa" {
		t.Fatalf("queue mutated after refusal: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
	}
}

// Several identical captions cannot be told apart; Send now must refuse before
// steering so the wrong submission is never delivered.
func (q *Queue) CheckAmbiguousInput(t *testing.T, send func() error, refusalCode func(error) string) {
	t.Helper()
	q.SeedInputs(
		map[string]any{"id": "qa", "input": []map[string]any{{"type": "text", "text": "same"}, {"type": "localImage", "path": "/synthetic/a.png"}}},
		map[string]any{"id": "qb", "input": []map[string]any{{"type": "text", "text": "same"}, {"type": "localImage", "path": "/synthetic/b.png"}}},
	)

	if err := send(); refusalCode(err) != "send_now_unrecognized" {
		t.Fatalf("ambiguous match = %v, want send_now_unrecognized", err)
	}
	entries, deleted, _, steers, _ := q.Snapshot()
	if len(steers) != 0 || len(deleted) != 0 || len(entries) != 2 {
		t.Fatalf("ambiguity mutated queue: entries=%#v deleted=%v steers=%v", entries, deleted, steers)
	}
}

// On a paused thread the stored submission starts by id, so mixed inputs stay intact.
func (q *Queue) CheckMixedStart(t *testing.T, send func() error) {
	t.Helper()
	q.SeedInputs(map[string]any{
		"id": "qa",
		"input": []map[string]any{
			{"type": "text", "text": "waiting after interrupt"},
			{"type": "localImage", "path": "/synthetic/paused.png"},
		},
	})

	if err := send(); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, starts := q.Snapshot()
	if len(starts) != 1 || starts[0]["queuedSubmissionId"] != "qa" {
		t.Fatalf("starts = %+v, want qa", starts)
	}
}
