package searchindex

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
)

// BenchmarkNewTokenWhileCatchingUp is one new history token of a conversation of 20 frozen segments of 500 messages,
// for an index that has read half of the last one. pages/op is how much of the conversation was read again.
func BenchmarkNewTokenWhileCatchingUp(b *testing.B) {
	const segments, size, read = 20, 500, 9_750
	r := newFrozenRig(b)
	end := size
	r.logical.Segments = nil
	for i := range segments {
		r.logical.Segments = append(r.logical.Segments, logwire.Segment{ID: fmt.Sprint("s", i), Ordinal: i + 1, MachineID: "m",
			SessionID: fmt.Sprint("p", i), SourceHistory: "frozen", Offset: i * size, FrozenEnd: &end, State: "retired"})
	}
	r.logical.Segments = append(r.logical.Segments, logwire.Segment{ID: "live", Ordinal: segments + 1, MachineID: "m",
		SessionID: "live", SourceHistory: "live", Offset: segments * size, State: "active"})
	r.feed.page = 200
	r.feed.items["long"] = longConversation(read, "word")
	next := func(history string) {
		r.logical.History, r.feed.history["long"] = history, history
		r.bump()
		r.sweepTo(b, history, read)
	}
	next("start")
	next("warm") // what is remembered from here on are the segments above
	r.feed.reads = nil
	pages := 0
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		next(fmt.Sprint("t", i))
		pages += len(r.feed.reads)
		r.feed.reads = r.feed.reads[:0]
	}
	b.ReportMetric(float64(pages)/float64(b.N), "pages/op")
}
