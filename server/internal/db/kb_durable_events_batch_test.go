package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func kbTestPage(stream kbwire.EventStreamID, from, n int, tag string) []kbwire.DurableEvent {
	at := time.Date(2026, 12, 2, 8, 0, 0, 123000, time.UTC)
	out := make([]kbwire.DurableEvent, n)
	for i := range out {
		pos := from + i
		out[i] = kbwire.DurableEvent{StreamID: stream, Position: kbwire.EventPosition(pos),
			EventID: kbwire.SourceEventID(fmt.Sprintf("ev_%s_%d", tag, pos)), Kind: kbwire.SourceCommitted, ObservedAt: at,
			SourceRefs: []kbwire.DurableSourceRef{{SourceID: "src", SourceRevision: kbwire.SourceRevision(fmt.Sprintf("rev_%s_%d", tag, pos)),
				SourceEpoch: "ep", ChatID: "chat", Digest: "dg_" + tag, ObservedAt: at}}}
	}
	return out
}

// A page is all or nothing: an identical replay succeeds without new rows, and one conflicting receipt fails the page
// with the position of the first conflict while none of the page's new positions stay behind.
func TestAppendKBDurableEventsReplayAndConflict(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const stream = kbwire.EventStreamID("stream_test")
	count := func() int {
		var n int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM kb_source_events WHERE stream_id = $1`, string(stream)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	page := kbTestPage(stream, 1, 6, "a")
	if err := d.AppendKBDurableEvents(ctx, stream, page); err != nil {
		t.Fatal(err)
	}
	if err := d.AppendKBDurableEvents(ctx, stream, page); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	if n := count(); n != 6 {
		t.Fatalf("rows after replay = %d, want 6", n)
	}
	// Two conflicts, a replay and new rows on both sides of the first conflict.
	mixed := kbTestPage(stream, 7, 1, "a")
	mixed = append(mixed, page[0])
	mixed = append(mixed, kbTestPage(stream, 3, 2, "b")...)
	mixed = append(mixed, kbTestPage(stream, 8, 2, "a")...)
	err := d.AppendKBDurableEvents(ctx, stream, mixed)
	if err == nil || err.Error() != "conflicting source event at position 3" {
		t.Fatalf("conflicting page: %v", err)
	}
	if n := count(); n != 6 {
		t.Fatalf("rows after conflicting page = %d, want 6", n)
	}
	// the same position twice in one page: identical is a replay, different is a conflict
	dup := append(kbTestPage(stream, 7, 1, "a"), kbTestPage(stream, 7, 1, "a")...)
	if err := d.AppendKBDurableEvents(ctx, stream, dup); err != nil {
		t.Fatalf("duplicate identical position: %v", err)
	}
	bad := append(kbTestPage(stream, 8, 1, "a"), kbTestPage(stream, 8, 1, "c")...)
	if err := d.AppendKBDurableEvents(ctx, stream, bad); err == nil || !strings.Contains(err.Error(), "position 8") {
		t.Fatalf("duplicate conflicting position: %v", err)
	}
	if n := count(); n != 7 {
		t.Fatalf("rows = %d, want 7", n)
	}
	// invalid input is rejected before anything is written
	inv := kbTestPage(stream, 20, 2, "a")
	inv[1].SourceRefs[0].Digest = ""
	if err := d.AppendKBDurableEvents(ctx, stream, inv); err == nil || err.Error() != "inconsistent source event references" {
		t.Fatalf("invalid page: %v", err)
	}
	// A different position with a reused event ID violates the unique index.
	reused := kbTestPage(stream, 20, 2, "a")
	reused[1].EventID = page[0].EventID
	var pgErr *pgconn.PgError
	err = d.AppendKBDurableEvents(ctx, stream, reused)
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected the original unique violation, got %v", err)
	}
	if n := count(); n != 7 {
		t.Fatalf("rows after invalid page = %d, want 7", n)
	}
}
