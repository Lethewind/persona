package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestFoldWorkStaleFallbackAfterLivePushWithoutRefolding(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}

	// Live pushes create an unfolded entry with raw tool calls and narration.
	raw := []proto.Item{
		userItem(1, "turn-1"),
		assistantItem(2, "reply-1"),
		userItem(3, "turn-2"),
		{ID: "n4#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "narration", Narration: true},
		{ID: "t5#0", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read", ToolInput: []byte(`{"path":"a"}`)},
		{ID: "t6#0", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
		assistantItem(7, "reply-2"),
		userItem(8, "turn-3"),
		assistantItem(9, "reply-3"),
	}
	c.ApplyPush(k, s, NewSpan("h1", ptr(0), ptr(9), nil), false, raw)

	foldQ := QueryFrom(url.Values{"turns": {"2"}, "fold_work": {"1"}, "lazy_images": {"1"}})

	// Online fresh Lookup must still miss so the node performs authoritative folding.
	if _, ok := c.Lookup(k, s, foldQ); ok {
		t.Fatal("online Lookup must not serve raw entry for fold_work=1")
	}

	// Offline/unavailable stale fallback serves the latest 2 turns unfolded (zero refolding),
	// marked stale=true, fallback=true, partial=true.
	got, ok := c.Stale(k, s, foldQ)
	if !ok {
		t.Fatal("Stale fallback must rescue fold_work=1 from an unfolded push tail")
	}
	if !got.Stale() || !got.Fallback() || !got.Partial() || !got.HasMore() {
		t.Fatalf("flags = stale:%v fallback:%v partial:%v hasMore:%v, want all true",
			got.Stale(), got.Fallback(), got.Partial(), got.HasMore())
	}
	want := raw[2:] // turns 2 and 3 (seq 3..9), completely unfolded
	if !reflect.DeepEqual(got.Items(), want) {
		t.Fatalf("stale fold fallback items = %+v, want %+v", got.Items(), want)
	}
	for _, it := range got.Items() {
		if it.Kind == proto.KindFold {
			t.Fatalf("hub must never synthesize KindFold items during stale fallback: %+v", it)
		}
	}

	// Stale fallback for fold_work=1 when fewer turns than requested exist falls back to cloned items.
	foldMany := QueryFrom(url.Values{"turns": {"5"}, "fold_work": {"1"}, "lazy_images": {"1"}})
	c.ApplyPush(k, s, NewSpan("h1", ptr(3), ptr(10), nil), true, []proto.Item{assistantItem(10, "more")})
	gotPartial, ok := c.Stale(k, s, foldMany)
	if !ok || !gotPartial.Stale() || !gotPartial.Fallback() || !gotPartial.Partial() || len(gotPartial.Items()) == 0 {
		t.Fatalf("partial tail fold_work fallback = %+v, ok=%v", gotPartial, ok)
	}

	// fold_work=1 with before_seq > 0 stays rejected.
	if _, ok := c.Stale(k, s, Query{turns: 2, foldWork: true, beforeSeq: 5}); ok {
		t.Fatal("stale fold_work with before_seq > 0 must be rejected")
	}
}

func TestServeStaleBoundsLargeBurstEntryWhenNotAtEnd(t *testing.T) {
	// P1-1 regression: when !e.atEnd during burst output, stale fallback must still
	// honor turns and limit (preserving Seq groups) instead of dumping up to 2000 items.
	var c Cache
	k := keyOf("m", "s-burst")
	s := Session{listed: true, rev: 1}

	var all []proto.Item
	seq := 0
	for turn := 1; turn <= 10; turn++ {
		seq++
		all = append(all, userItem(seq, "prompt"))
		for j := range 19 {
			seq++
			if j == 18 {
				all = append(all, assistantItem(seq, "reply"))
			} else {
				all = append(all, proto.Item{ID: fmt.Sprintf("step-%d", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "step"})
			}
		}
	}
	// moreAfter=true leaves e.atEnd=false.
	c.ApplyPush(k, s, NewSpan("h1", ptr(0), ptr(seq), nil), true, all)

	// 1. turns=2 under fold_work=1 must return strictly the last 2 turns (40 items), not 200.
	gotTurns, ok := c.Stale(k, s, Query{turns: 2, foldWork: true, lazyImages: true})
	if !ok || !gotTurns.Stale() || !gotTurns.Fallback() || !gotTurns.Partial() || !gotTurns.HasMore() {
		t.Fatalf("burst stale turns=2 flags: ok=%v %+v", ok, gotTurns)
	}
	if len(gotTurns.Items()) != 40 || gotTurns.Items()[0].Seq != 161 || gotTurns.Items()[39].Seq != 200 {
		t.Fatalf("burst stale turns=2 got %d items [%d..%d], want 40 [161..200]",
			len(gotTurns.Items()), gotTurns.Items()[0].Seq, gotTurns.Items()[len(gotTurns.Items())-1].Seq)
	}

	// 2. limit=10 under fold_work=1 and unfolded must return strictly the last 10 items.
	for _, fold := range []bool{true, false} {
		gotLim, ok := c.Stale(k, s, Query{limit: 10, foldWork: fold, lazyImages: true})
		if !ok || !gotLim.Stale() || !gotLim.Fallback() || !gotLim.Partial() || !gotLim.HasMore() {
			t.Fatalf("burst stale limit=10 (fold=%v) flags: ok=%v %+v", fold, ok, gotLim)
		}
		if len(gotLim.Items()) != 10 || gotLim.Items()[0].Seq != 191 || gotLim.Items()[9].Seq != 200 {
			t.Fatalf("burst stale limit=10 (fold=%v) got %d items, want 10 [191..200]", fold, len(gotLim.Items()))
		}
	}
}

func TestFoldWorkStaleFallbackPreservesFoldedAndLazyGuards(t *testing.T) {
	var c Cache
	k := keyOf("m", "s-folded")
	s := Session{listed: true, rev: 1}
	c.Store(k, s, Query{turns: 1, foldWork: true}, latestPage("h1", false, userItem(1, "q"), assistantItem(2, "a")))

	// Mismatched e.folded == true entry MUST still be rejected.
	if _, ok := c.Stale(k, s, Query{turns: 2, foldWork: true}); ok {
		t.Fatal("folded entry must still reject mismatched turns on Stale")
	}
	if _, ok := c.Stale(k, s, Query{turns: 1}); ok {
		t.Fatal("folded entry must still reject unfolded request on Stale")
	}

	// Lazy placeholder entry MUST still reject non-lazy fold_work request on Stale.
	kLazy := keyOf("m", "s-lazy")
	lazyImg := proto.Item{ID: "img#0", Seq: 1, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}}
	c.ApplyPush(kLazy, s, NewSpan("h1", ptr(0), ptr(2), nil), false, []proto.Item{lazyImg, assistantItem(2, "a")})
	if _, ok := c.Stale(kLazy, s, Query{turns: 1, foldWork: true, lazyImages: false}); ok {
		t.Fatal("lazy entry must reject non-lazy fold_work Stale request")
	}
	if p, ok := c.Stale(kLazy, s, Query{turns: 1, foldWork: true, lazyImages: true}); !ok || !p.Stale() {
		t.Fatalf("lazy entry must serve lazy fold_work Stale request: ok=%v p=%+v", ok, p)
	}
}

func TestNodeUnavailableRecognizesQuarantinedRuntimeAndTimeout(t *testing.T) {
	quarantined := &rpc.Error{
		Code:    "runtime_away",
		Message: "Antigravity runtime is temporarily unresponsive (quarantined)",
		Data:    json.RawMessage(`{"delivered":"none","reason":"runtime_quarantined"}`),
	}
	if !NodeUnavailable(quarantined) {
		t.Fatal("NodeUnavailable must return true for quarantined runtime_away error")
	}
	if !NodeUnavailable(context.DeadlineExceeded) {
		t.Fatal("NodeUnavailable must return true for context.DeadlineExceeded")
	}
	if NodeUnavailable(&rpc.Error{Code: "conversation_deleted", Message: "deleted"}) {
		t.Fatal("NodeUnavailable must return false for conversation_deleted")
	}
	if NodeUnavailable(context.Canceled) {
		t.Fatal("NodeUnavailable must return false for context.Canceled")
	}
}

func TestBacklogQueryParamsNextAndFetchFailsafe(t *testing.T) {
	// BacklogQuery & BacklogParams for initial vs catch-up.
	qInit := BacklogQuery(0, 0, true, true)
	if qInit.Kind() != "latest" || !qInit.foldWork || !qInit.lazyImages || qInit.turns != BacklogInitialTurns {
		t.Fatalf("initial BacklogQuery = %+v", qInit)
	}
	pInit := BacklogParams("s1", 0, 0, true, true)
	if pInit["session_id"] != "s1" || pInit["turns"] != BacklogInitialTurns || pInit["fold_work"] != true || pInit["lazy_images"] != true {
		t.Fatalf("initial BacklogParams = %+v", pInit)
	}
	qCatch := BacklogQuery(10, 25, false, true)
	if qCatch.Kind() != "after" || !qCatch.after || qCatch.afterSeq != 25 || qCatch.foldWork {
		t.Fatalf("catchup BacklogQuery = %+v", qCatch)
	}
	pCatch := BacklogParams("s1", 10, 25, false, true)
	if pCatch["after_seq"] != 25 || pCatch["turns"] != nil || pCatch["fold_work"] != nil {
		t.Fatalf("catchup BacklogParams = %+v", pCatch)
	}

	// BacklogNext progression and page cap.
	to := 50
	pageMore := Page{items: []proto.Item{assistantItem(45, "a")}, moreAfter: true, span: Span{toSeq: &to}}
	if next, more, capped := BacklogNext(10, 0, BacklogMaxPages, pageMore); !more || capped || next != 50 {
		t.Fatalf("BacklogNext normal = (%d, %v, %v), want (50, true, false)", next, more, capped)
	}
	if next, more, capped := BacklogNext(10, BacklogMaxPages-1, BacklogMaxPages, pageMore); more || !capped || next != 0 {
		t.Fatalf("BacklogNext capped = (%d, %v, %v), want (0, false, true)", next, more, capped)
	}

	var c Cache
	k := NewKey("m1", "s1")
	sess := NewSession(true, false, false, 1)

	// 1. Successful initial backlog warms the cache.
	warmItems := []proto.Item{userItem(1, "hello"), assistantItem(2, "world")}
	got, err := c.BacklogFetch(k, sess, "s1", 0, 0, 0, true, true, func(_ map[string]any, out *Page) error {
		*out = latestPage("h1", false, warmItems...)
		return nil
	})
	if err != nil || got.Stale() || len(got.Items()) != 2 {
		t.Fatalf("initial warm BacklogFetch = (%+v, %v)", got, err)
	}

	// Live delta push (from=2, to=3) replaces the folded cache entry with an unfolded tail.
	c.ApplyPush(k, sess, NewSpan("h1", ptr(2), ptr(3), nil), false, []proto.Item{assistantItem(3, "live")})

	// 2. Quarantined runtime fails initial WS backlog -> falls back to stale unfolded tail instead of error.
	quarantinedErr := &rpc.Error{Code: "runtime_away", Message: "quarantined"}
	stalePage, err := c.BacklogFetch(k, sess, "s1", 0, 0, 0, true, true, func(_ map[string]any, _ *Page) error {
		return quarantinedErr
	})
	if err != nil {
		t.Fatalf("BacklogFetch should rescue NodeUnavailable with stale page, got err: %v", err)
	}
	if !stalePage.Stale() || !stalePage.Fallback() || !stalePage.Partial() || len(stalePage.Items()) != 1 || stalePage.Items()[0].Seq != 3 {
		t.Fatalf("stale backlog page = %+v", stalePage)
	}

	// 3. Definite protocol error (not_found) must NOT fall back to stale cache.
	notFoundErr := &rpc.Error{Code: "not_found", Message: "gone"}
	if _, err := c.BacklogFetch(k, sess, "s1", 0, 0, 0, true, true, func(_ map[string]any, _ *Page) error {
		return notFoundErr
	}); !errors.Is(err, notFoundErr) {
		t.Fatalf("expected not_found error, got %v", err)
	}

	// 4. Ticket fencing: clear/rewind/delete landing while remote fetch is in flight blocks stale fallback!
	if _, err := c.BacklogFetch(k, sess, "s1", 0, 0, 0, true, true, func(_ map[string]any, _ *Page) error {
		c.Invalidate("m1", "s1")
		// Even if a fresh entry appears after clear, the pre-clear ticket must not serve stale.
		c.ApplyPush(k, sess, NewSpan("h2", ptr(0), ptr(1), nil), false, []proto.Item{assistantItem(1, "after-clear")})
		return context.DeadlineExceeded
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("invalidated ticket must refuse stale fallback, got err=%v", err)
	}

	// 5. Concurrent BacklogFetch + ApplyPush + Invalidate race stress.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 1; i <= 30; i++ {
				if id%2 == 0 {
					c.ApplyPush(k, sess, NewSpan("h2", ptr(0), ptr(i), nil), false, []proto.Item{assistantItem(i, "x")})
					if i%10 == 0 {
						c.Invalidate("m1", "s1")
					}
				} else {
					_, _ = c.BacklogFetch(k, sess, "s1", 0, 0, 0, true, true, func(_ map[string]any, _ *Page) error {
						return context.DeadlineExceeded
					})
				}
			}
		}(g)
	}
	wg.Wait()
}
