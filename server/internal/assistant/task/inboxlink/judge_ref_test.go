package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// Judging and a recheck keep the original object identity: a replacement under the same id is not accepted as the
// judged item and does not overwrite a recheck's listing.
func TestJudgingAndRecheckRejectReplacement(t *testing.T) {
	first := &record.InboxItem{ID: "github:pr1", Last: "a", Title: "first-title", Source: "github", Kind: "issue",
		Agent: &record.InboxAgent{TodoID: "task-1"}}
	b := reachBook(t, first)
	l := ruledLinker(b)

	ref := forwardRef(b, first)
	j, ok := l.Judging(ref)
	if !ok {
		t.Fatal("Judging did not take the eligible item")
	}
	if !l.Judges(j) {
		t.Fatal("Judges rejected the current object")
	}

	r, err := l.Recheck("github:pr1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Status() != RecheckExisting {
		t.Fatalf("status = %q, want %q", r.Status(), RecheckExisting)
	}

	next := &record.InboxItem{ID: "github:pr1", Last: "b", Title: "second-title", Source: "github", Kind: "issue",
		Agent: &record.InboxAgent{TodoID: "task-2"}}
	b.Publish(next.ID, next)

	if l.Judges(j) {
		t.Fatal("Judges accepted a replacement object")
	}
	relisted := l.Relisted(r)
	if got := relisted.Listed().Title; got != "first-title" {
		t.Fatalf("Relisted adopted the replacement, Title = %q, want %q", got, "first-title")
	}
	if relisted.Ref().ID() != "github:pr1" {
		t.Fatalf("Ref id = %q", relisted.Ref().ID())
	}

	// A recheck started after the replacement works on the new object.
	current, err := l.Recheck("github:pr1")
	if err != nil {
		t.Fatal(err)
	}
	if current.Listed().Title != "second-title" {
		t.Fatalf("current recheck Title = %q, want %q", current.Listed().Title, "second-title")
	}
}
