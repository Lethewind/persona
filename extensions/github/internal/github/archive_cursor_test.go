package github

import (
	"context"
	"testing"
)

func TestSignedOutArchiveLeavesTheCursorUntouched(t *testing.T) {
	c := New(Config{}, "", nil)
	raw := `{"since":"2026-11-02T10:00:00Z","threads":{"example-org/example-repo#12":"2026-11-02T10:00:00Z"}}`
	batches, next, more, err := c.Changes(context.Background(), raw, 20)
	if err != nil || more || len(batches) != 0 || next != raw {
		t.Fatalf("signed-out archive changed state: batches=%d more=%v next=%q err=%v", len(batches), more, next, err)
	}
}
