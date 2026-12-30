package codexqueue

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type submission struct {
	id, text   string
	attachment bool
}

func (s submission) HasID() bool    { return s.id != "" }
func (s submission) Text() string   { return s.text }
func (s submission) TextOnly() bool { return !s.attachment }

// validatingSubmission retains raw inputs and opts into the steer validation seam.
type validatingSubmission struct {
	submission
	valid *rpc.Error
}

func (v validatingSubmission) SteerInputsValid() *rpc.Error { return v.valid }

func TestPlanCodexQueuedNow(t *testing.T) {
	entries := []submission{
		{id: "q1", text: "first queued note"},
		{id: "q2", text: "second queued note"},
	}
	got, err := PlanCodexQueuedNow("first queued note", entries)
	if err != nil {
		t.Fatalf("unique match: %v", err)
	}
	if got.id != "q1" {
		t.Fatalf("wanted q1, got %q", got.id)
	}

	// The screen prefix and surrounding whitespace Persona's parse leaves are normalized.
	got, err = PlanCodexQueuedNow("  ↳ second queued note\n", entries)
	if err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("later normalized match: id=%q err=%v", got.id, err)
	}

	// A one-line truncated projection matches the longer stored text by prefix.
	long := strings.Repeat("abcdefghij ", 10)
	truncated := long[:40]
	got, err = PlanCodexQueuedNow(truncated, []submission{{id: "qlong", text: long}})
	if err != nil || got.id != "qlong" {
		t.Fatalf("prefix match: id=%q err=%v", got.id, err)
	}

	if _, err := PlanCodexQueuedNow("first queued note", []submission(nil)); err == nil || err.Code != "send_now_unsupported" {
		t.Fatalf("empty persistent queue must be unsupported, got %v", err)
	}
	if _, err := PlanCodexQueuedNow("", entries); err == nil || err.Code != "nothing_queued" {
		t.Fatalf("empty wanted text must be nothing_queued, got %v", err)
	}
	if _, err := PlanCodexQueuedNow("not in the queue", entries); err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("no match must be unrecognized, got %v", err)
	}

	dup := []submission{
		{id: "a", text: "same text"},
		{id: "b", text: "same text"},
	}
	if _, err := PlanCodexQueuedNow("same text", dup); err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("ambiguous match must be unrecognized, got %v", err)
	}

	mixed := []submission{{id: "a", text: "caption", attachment: true}}
	if _, err := PlanCodexQueuedNow("caption", mixed); err == nil || err.Code != "send_now_unsupported" {
		t.Fatalf("attachment must stay queued, got %v", err)
	}

	// Entries without an id are never selected (delete could not target them).
	noID := []submission{{id: "", text: "same text"}}
	if _, err := PlanCodexQueuedNow("same text", noID); err == nil {
		t.Fatal("entry without id must not match")
	}

	// An entry that retains raw inputs opts into validation instead of the
	// text-only guard; a failed validation still refuses before steering.
	mixedSupported := []validatingSubmission{{submission: submission{id: "q-img", text: "caption", attachment: true}}}
	if got, err := PlanCodexQueuedNow("caption", mixedSupported); err != nil || got.id != "q-img" {
		t.Fatalf("validated mixed entry = (%+v, %v), want q-img", got, err)
	}
	mixedUnsupported := []validatingSubmission{{
		submission: submission{id: "q-audio", text: "caption", attachment: true},
		valid:      &rpc.Error{Code: "send_now_input_unsupported", Message: "unsupported input"},
	}}
	if _, err := PlanCodexQueuedNow("caption", mixedUnsupported); err == nil || err.Code != "send_now_input_unsupported" {
		t.Fatalf("invalidated mixed entry = %v, want send_now_input_unsupported", err)
	}
}

func TestPlanCodexQueuedStart(t *testing.T) {
	if _, err := PlanCodexQueuedStart("anything", []submission(nil)); err == nil || err.Code != "nothing_queued" {
		t.Fatalf("empty queue = %v, want nothing_queued", err)
	}
	mixed := []submission{{id: "q-img", text: "caption", attachment: true}}
	if got, err := PlanCodexQueuedStart("caption", mixed); err != nil || got.id != "q-img" {
		t.Fatalf("attachment start = (%+v, %v), want q-img", got, err)
	}
	imageOnly := []submission{{id: "q-only", text: "", attachment: true}}
	if got, err := PlanCodexQueuedStart("", imageOnly); err != nil || got.id != "q-only" {
		t.Fatalf("single image-only start = (%+v, %v), want q-only", got, err)
	}
	dup := []submission{{id: "a", text: "same"}, {id: "b", text: "same"}}
	if _, err := PlanCodexQueuedStart("same", dup); err == nil || err.Code != "send_now_unrecognized" {
		t.Fatalf("duplicate start = %v, want send_now_unrecognized", err)
	}
}

func TestCodexQueueTextMatches(t *testing.T) {
	cases := []struct {
		name string
		p, s string
		want bool
	}{
		{"equal", "hello", "hello", true},
		{"screen prefix", "↳ hello", "hello", true},
		{"whitespace", "  hello\n", "hello", true},
		{"different", "hello", "world", false},
		{"empty", "", "hello", false},
		{"short unrelated prefix rejected", "abc", "abcdefghijklmnop", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexQueueTextMatches(tc.p, tc.s); got != tc.want {
				t.Fatalf("match(%q,%q)=%v want %v", tc.p, tc.s, got, tc.want)
			}
		})
	}
}
