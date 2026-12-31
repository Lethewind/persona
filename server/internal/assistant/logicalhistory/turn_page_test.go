package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// wholeWindowStore reads every row the limit allows, whatever turns the reader wants.
type wholeWindowStore struct{ *db.DB }

func (s wholeWindowStore) ConversationItems(ctx context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	return s.DB.ConversationItems(logread.WithTurnWindow(ctx, 0), machine, session, history, after, through, limit, newest)
}

// wholeWindow is p as it was read before turn windows: every row up to the limit, each page encoded by durable
// history and decoded again by the logical conversation.
func wholeWindow(t *testing.T, p *turnPages) *turnPages {
	t.Helper()
	q := newTurnPages(t, p.conv.SessionID)
	q.logical = New(turnPageHost{q.logical.host.(turnPageHost).fakeHost, func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
		return q.durable.Answer(durablehistory.WithPageTaker(ctx, nil), machine, method, raw)
	}})
	q.logical.host.(turnPageHost).SetStore(wholeWindowStore{q.store})
	return q
}

func (p *turnPages) answers(t *testing.T, params map[string]any) (logical, durable string) {
	t.Helper()
	page, err := p.call(t.Context(), params)
	if err != nil {
		t.Fatalf("%v: %v", params, err)
	}
	raw, _ := json.Marshal(params)
	stored, handled, err := p.durable.Answer(t.Context(), "box", assistantwire.DeviceSessionItems, raw)
	if err != nil || !handled {
		t.Fatalf("%v: durable history left the read to the source (%v)", params, err)
	}
	return string(page), string(stored)
}

func TestTurnPagesAnswerWhatTheWholeWindowDid(t *testing.T) {
	for name, turn := range map[string]int{"short": 9, "batch": 32, "long": 700, "none": 0} {
		t.Run(name, func(t *testing.T) {
			const lines = 800
			p := newTurnPages(t, "same-"+name)
			items := turnItems(1, lines, turn)
			for i := range items { // patrol rounds between the owner's turns, for the background fold
				if items[i].Kind == proto.KindToolUse && items[i].Seq%11 == 0 {
					items[i] = proto.Item{ID: items[i].ID, Seq: items[i].Seq, Role: "user", Kind: proto.KindText, Text: "Patrol",
						Source: &proto.MessageSource{Kind: proto.SourcePatrol}}
				}
			}
			p.put(t, 0, lines, items)
			old := wholeWindow(t, p)
			for _, turns := range []int{1, 3, 40} {
				for _, before := range []int{0, 1, 34, 702, 737, lines + 1} {
					for _, extra := range []map[string]any{{}, {"fold_background": true}, {"fold_work": true}, {"timeline_meta": true, "fold_classes": "patrol"}} {
						params := map[string]any{"turns": turns, "lazy_images": true}
						if before > 0 {
							params["before_seq"] = before
						}
						for k, v := range extra {
							params[k] = v
						}
						page, stored := p.answers(t, params)
						wantPage, wantStored := old.answers(t, params)
						if page != wantPage {
							t.Fatalf("%v: logical page\n%.600s\nwant\n%.600s", params, page, wantPage)
						}
						if stored != wantStored {
							t.Fatalf("%v: stored page\n%.600s\nwant\n%.600s", params, stored, wantStored)
						}
					}
				}
			}
		})
	}
}

// Readers page while a writer appends turns: a page never misses a turn stored before it was asked for, and its rows
// are whole lines without a gap.
func TestTurnPagesSeeEveryStoredTurn(t *testing.T) {
	const first, appends, step = 600, 40, 10
	p := newTurnPages(t, "live")
	p.put(t, 0, first, turnItems(1, first, step))
	var stored atomic.Int64
	stored.Store(first)
	done := make(chan struct{})
	var wg sync.WaitGroup
	var pages atomic.Int64
	for range 4 {
		wg.Go(func() {
			for more := true; more; {
				select {
				case <-done:
					more = false // one last read, of the final end
				default:
				}
				end := int(stored.Load())
				raw, err := p.call(t.Context(), map[string]any{"turns": 3, "lazy_images": true})
				if errors.Is(err, errNoSource) {
					continue // the history moved between two batches: the read goes to the source, as before
				}
				var page durablehistory.Page
				if err == nil {
					err = json.Unmarshal(raw, &page)
				}
				if err != nil {
					t.Errorf("read: %v", err)
					return
				}
				if page.ToSeq == nil || *page.ToSeq < end || page.HasMore == nil || !*page.HasMore || page.Items[0].Role != "user" {
					t.Errorf("page ends at %v of %d", page.ToSeq, end)
					return
				}
				for i := 1; i < len(page.Items); i++ {
					if d := page.Items[i].Seq - page.Items[i-1].Seq; d < 0 || d > 1 {
						t.Errorf("rows %d and %d are neighbours", page.Items[i-1].Seq, page.Items[i].Seq)
						return
					}
				}
				pages.Add(1)
			}
		})
	}
	for i := range appends {
		from := first + i*step
		p.put(t, from, from+step, turnItems(from+1, from+step, step))
		stored.Store(int64(from + step))
	}
	close(done)
	wg.Wait()
	if pages.Load() == 0 {
		t.Fatal("no reader finished a page")
	}
}

// A replaced generation is never answered from the rows of the old one.
func TestTurnPageFollowsAReplacedHistory(t *testing.T) {
	p := newTurnPages(t, "replaced")
	p.put(t, 0, 900, turnItems(1, 900, 20))
	if _, err := p.call(t.Context(), map[string]any{"turns": 2, "lazy_images": true}); err != nil {
		t.Fatal(err)
	}
	if err := p.store.PutConversationPage(t.Context(), db.ConversationPage{MachineID: "box", SessionID: "replaced", History: "h1", ExpectedHistory: "h1", Revision: 901,
		FromSeq: 899, ThroughSeq: 900, Tail: true, Items: []proto.Item{{ID: "900#0", Seq: 900, Role: "assistant", Kind: proto.KindText, Text: "Corrected"}}}); err != nil {
		t.Fatal(err)
	}
	raw, err := p.call(t.Context(), map[string]any{"turns": 2, "lazy_images": true})
	var page durablehistory.Page
	if err != nil || json.Unmarshal(raw, &page) != nil {
		t.Fatalf("read after a correction: %v", err)
	}
	corrected := false
	for _, it := range page.Items {
		corrected = corrected || it.Text == "Corrected"
	}
	if !corrected {
		t.Fatal("the page shows the line as it was before its correction")
	}
}

func bytesPerCall(t *testing.T, p *turnPages, params map[string]any) uint64 {
	t.Helper()
	const runs = 5
	var before, after runtime.MemStats
	for i := range runs + 1 {
		if i == 1 { // the first call pays for the connection and its prepared statements
			runtime.ReadMemStats(&before)
		}
		if _, err := p.call(t.Context(), params); err != nil {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / runs
}

// What a turn page allocates follows its turns, not the history stored behind them.
func TestTurnPageAllocationsDoNotGrowWithTheConversation(t *testing.T) {
	sizes := map[int]uint64{}
	for _, lines := range []int{400, 5000} {
		p := newTurnPages(t, fmt.Sprintf("alloc-%d", lines))
		p.put(t, 0, lines, turnItems(1, lines, 20))
		params := map[string]any{"turns": 1, "lazy_images": true}
		sizes[lines] = bytesPerCall(t, p, params)
		if lines == 5000 {
			whole := bytesPerCall(t, wholeWindow(t, p), params)
			t.Logf("last turn of %d lines: %d bytes a page, %d reading the whole window", lines, sizes[lines], whole)
			if whole < 8*sizes[lines] {
				t.Errorf("a turn page allocates %d bytes, the whole window %d: want at least 8 times less", sizes[lines], whole)
			}
		}
	}
	if sizes[5000] > 2*sizes[400] {
		t.Errorf("a turn page allocates %d bytes over 5,000 lines and %d over 400", sizes[5000], sizes[400])
	}
}
