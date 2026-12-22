package transcript

import (
	"context"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// wtoken is the part of the history token for a latest withdrawn message on line uuid.
func wtoken(uuid string) string { return fmt.Sprintf(".w%08x", crc32.ChecksumIEEE([]byte(uuid))) }

// withdrawnOf lists the words of the items marked withdrawn, in order.
func withdrawnOf(items []proto.Item) []string {
	var out []string
	for _, it := range items {
		if it.Withdrawn {
			out = append(out, it.Text)
		}
	}
	return out
}

func wantWithdrawn(t *testing.T, items []proto.Item, words ...string) {
	t.Helper()
	if got := withdrawnOf(items); strings.Join(got, "|") != strings.Join(words, "|") {
		t.Fatalf("withdrawn %q, want %q", got, words)
	}
}

// What Claude Code 2.1.337 wrote for a message taken back before any reply and then a new one (#24231): the first
// message with its attachments under it and nothing else, the next beside it.
func takenBackThenSent() *tline {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "能不能用这个打包？", 4)
	l.attachment("x2", "u2", "environment", 4)
	l.attachment("y2", "x2", "prompt_snapshot", 4)
	l.user("u3", "t1", "换个问题", 5)
	l.reply("a3", "u3", "好", 6)
	return l
}

func TestAMessageWithANewOneBesideItWasWithdrawn(t *testing.T) {
	f := NewFile(writeLines(t, takenBackThenSent()))
	_, span, err := f.RefreshSpan()
	if err != nil {
		t.Fatal(err)
	}
	want(t, allItems(f), "一", "答一", "能不能用这个打包？", "换个问题", "好")
	wantWithdrawn(t, allItems(f), "能不能用这个打包？")
	if !strings.HasSuffix(span.History, wtoken("u2")) || strings.Contains(span.History, ".r") {
		t.Fatalf("history %q: one withdrawn message, no branch gone back over", span.History)
	}
	if _, _, _, ok := f.Unanswered(); ok {
		t.Fatal("the newest message was answered")
	}
}

// The same lines arriving one batch at a time, as a watched session reads them: the mark reaches the items the client
// already has (the batch carries a new token) as well as the stored ones.
func TestWithdrawnMarkReachesItemsAlreadyRead(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "二", 4)
	l.attachment("x2", "u2", "environment", 4)
	p := writeLines(t, l)
	f := NewFile(p)
	_, span1, _ := f.RefreshSpan()
	wantWithdrawn(t, allItems(f))
	more := &tline{}
	more.user("u3", "t1", "三", 5)
	appendLines(t, p, more)
	fresh, span2, _ := f.RefreshSpan()
	want(t, fresh, "三")
	wantWithdrawn(t, fresh)
	wantWithdrawn(t, allItems(f), "二")
	if span2.History != span1.History+wtoken("u2") {
		t.Fatalf("history %q → %q", span1.History, span2.History)
	}
}

// A conversation's first message has no parent, and on 2.1.337 neither has the one sent again after it was taken back
// (nor any after it).
func TestFirstMessageWithdrawnAtTheRoot(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.attachment("x1", "u1", "environment", 1)
	l.user("u2", "", "一改", 2)
	l.reply("a2", "u2", "答", 3)
	f := NewFile(writeLines(t, l))
	f.RefreshSpan()
	want(t, allItems(f), "一", "一改", "答")
	wantWithdrawn(t, allItems(f), "一")
}

// Not withdrawn: a message answered (that is a rewind, hidden as before), one whose turn was interrupted after it
// started (the interrupt line grew from it, a queued message went on from that line), one with a model error, one
// with a reply that was only thinking.
func TestOnlyAMessageWithNothingUnderItIsWithdrawn(t *testing.T) {
	cases := map[string]func(l *tline){
		"answered": func(l *tline) {
			l.reply("a2", "u2", "答二", 5)
		},
		"interrupted": func(l *tline) {
			l.reply("a2", "u2", "1 2 3", 5)
			l.user("i2", "a2", "[Request interrupted by user]", 6)
		},
		"interrupted before a reply, a message queued": func(l *tline) {
			l.user("i2", "u2", "[Request interrupted by user]", 5)
		},
		"model error": func(l *tline) {
			l.apiError("e2", "u2", 5)
		},
		"thinking only": func(l *tline) {
			l.thinking("k2", "u2", 5)
		},
		"a notice": func(l *tline) {
			l.turnEnd("d2", "u2", 5)
		},
	}
	for name, under := range cases {
		t.Run(name, func(t *testing.T) {
			l := &tline{}
			l.user("u1", "", "一", 1)
			l.reply("a1", "u1", "答一", 2)
			l.turnEnd("t1", "a1", 3)
			l.user("u2", "t1", "二", 4)
			l.attachment("x2", "u2", "environment", 4)
			under(l)
			f := NewFile(writeLines(t, l))
			f.RefreshSpan()
			if _, _, _, ok := f.Unanswered(); ok {
				t.Fatal("Unanswered: something grew from the message")
			}
			if _, ok := f.Withdraw("u2"); ok {
				t.Fatal("Withdraw took a message something grew from")
			}
			l.user("u3", "t1", "三", 9)
			g := NewFile(writeLines(t, l))
			g.RefreshSpan()
			wantWithdrawn(t, allItems(g))
		})
	}
}

// The node tells the file (it saw the words back in the input box): the newest message, with nothing under it, is
// marked, its items and the token say so, and what the node asks first (Unanswered) named it.
func TestNodeToldWithdraw(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "二", 4)
	l.attachment("x2", "u2", "environment", 4)
	p := writeLines(t, l)
	f := NewFile(p)
	_, before, _ := f.RefreshSpan()
	uuid, text, at, ok := f.Unanswered()
	if !ok || uuid != "u2" || text != "二" || at.IsZero() {
		t.Fatalf("Unanswered %q %q %v %v", uuid, text, at, ok)
	}
	if _, ok := f.Withdraw("u1"); ok {
		t.Fatal("an answered message was withdrawn")
	}
	span, ok := f.Withdraw("u2")
	if !ok || span.History != before.History+wtoken("u2") {
		t.Fatalf("Withdraw: %v %q (before %q)", ok, span.History, before.History)
	}
	wantWithdrawn(t, allItems(f), "二")
	if !f.IsWithdrawn("u2") {
		t.Fatal("IsWithdrawn")
	}
	if _, _, _, ok := f.Unanswered(); ok {
		t.Fatal("a withdrawn message is not waiting for an answer")
	}
	if _, ok := f.Withdraw("u2"); ok {
		t.Fatal("withdrawn twice")
	}
	// The message sent next hangs beside it: the file now says the same by itself, and the mark stays one.
	more := &tline{}
	more.user("u3", "t1", "二", 6)
	appendLines(t, p, more)
	_, after, _ := f.RefreshSpan()
	wantWithdrawn(t, allItems(f), "二")
	if after.History != span.History {
		t.Fatalf("history %q → %q", span.History, after.History)
	}
}

// A wrong verdict is taken back by itself: Claude went on from the message after all.
func TestWithdrawTakenBackWhenClaudeAnswers(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "二", 4)
	l.attachment("x2", "u2", "environment", 4)
	p := writeLines(t, l)
	f := NewFile(p)
	_, before, _ := f.RefreshSpan()
	if _, ok := f.Withdraw("u2"); !ok {
		t.Fatal("Withdraw")
	}
	more := &tline{}
	more.reply("a2", "x2", "答二", 5)
	appendLines(t, p, more)
	fresh, span, _ := f.RefreshSpan()
	want(t, fresh, "答二")
	wantWithdrawn(t, allItems(f))
	if span.History != before.History {
		t.Fatalf("history %q, want %q again", span.History, before.History)
	}
}

// Something written elsewhere since (a line that did not grow from the message) leaves the file unsure: no verdict.
func TestWithdrawNeedsTheMessageToBeTheEnd(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "二", 4)
	l.awaySummary("s1", "t1", 5)
	f := NewFile(writeLines(t, l))
	f.RefreshSpan()
	if _, _, _, ok := f.Unanswered(); ok {
		t.Fatal("Unanswered with a line written beside the message")
	}
	if _, ok := f.Withdraw("u2"); ok {
		t.Fatal("Withdraw with a line written beside the message")
	}
}

// The mark is on every item of the message: its words and its pictures.
func TestWithdrawnMarksEveryItemOfTheMessage(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "一", 1)
	l.reply("a1", "u1", "答一", 2)
	l.turnEnd("t1", "a1", 3)
	l.userBlocks("u2", "t1", []map[string]any{
		{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
		{"type": "text", "text": "看这张图"},
	}, 4)
	l.user("u3", "t1", "算了", 5)
	f := NewFile(writeLines(t, l))
	f.RefreshSpan()
	var marked, pictures int
	for _, it := range allItems(f) {
		if uuidOf(it.ID) != "u2" {
			if it.Withdrawn {
				t.Fatalf("item %s %q marked", it.ID, it.Text)
			}
			continue
		}
		if !it.Withdrawn {
			t.Fatalf("item %s (%s) of the withdrawn message not marked", it.ID, it.Kind)
		}
		marked++
		if it.Kind == proto.KindImage {
			pictures++
		}
	}
	if marked != 2 || pictures != 1 {
		t.Fatalf("%d items marked, %d pictures", marked, pictures)
	}
}

func TestWithdrawnSyncedAcrossColdScanAndLoadOlder(t *testing.T) {
	pad := strings.Repeat("x", 900)

	t.Run("cold_scan_then_loadOlder_marks_cross_window_withdrawal", func(t *testing.T) {
		defer func(w int64) { windowBytes = w }(windowBytes)
		l := &tline{}
		l.user("u1", "", "first", 1)
		l.reply("a1", "u1", pad, 2)
		l.turnEnd("t1", "a1", 3)
		l.user("u2", "t1", "taken back across window", 4)
		l.attachment("x2", "u2", "environment", 4)
		// Replacement sibling arrives in the tail window while u2 stays in the cold prefix.
		l.user("u3", "t1", "replacement", 5)
		l.reply("a3", "u3", pad, 6)
		p := writeLines(t, l)

		windowBytes = 1200
		f := NewFile(p)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		baseBefore := f.base
		f.mu.Unlock()
		if baseBefore == 0 {
			t.Fatal("expected paged tail window with f.base > 0")
		}
		if _, err := f.CompactUserInputs(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		flipsLeft := len(f.tree.flips)
		coldInstalled := f.coldInputs != nil
		f.mu.Unlock()
		if !coldInstalled {
			t.Fatal("expected coldInputs to be installed")
		}
		if flipsLeft != 0 {
			t.Errorf("installColdScan left %d undrained flips", flipsLeft)
		}
		if !f.IsWithdrawn("u2") {
			t.Fatal("expected u2 to be withdrawn in tree after cold scan")
		}
		wantWithdrawn(t, allItems(f), "taken back across window")
	})

	t.Run("cold_scan_then_loadOlder_clears_cross_window_unwithdrawal", func(t *testing.T) {
		defer func(w int64) { windowBytes = w }(windowBytes)
		l := &tline{}
		l.user("u1", "", "first", 1)
		l.reply("a1", "u1", pad, 2)
		l.turnEnd("t1", "a1", 3)
		// Within the cold chunk alone, u3 beside u2 makes u2 look withdrawn.
		l.user("u2", "t1", "answered later", 4)
		l.attachment("x2", "u2", "environment", 4)
		l.user("u3", "t1", "sibling", 5)
		l.reply("a3", "u3", pad, 6)
		// A later reply in the tail window grows from u2, taking back the withdrawal.
		l.reply("a2", "x2", pad, 7)
		p := writeLines(t, l)

		windowBytes = 1200
		f := NewFile(p)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		baseBefore := f.base
		f.mu.Unlock()
		if baseBefore == 0 {
			t.Fatal("expected paged tail window with f.base > 0")
		}
		if _, err := f.CompactUserInputs(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if f.IsWithdrawn("u2") {
			t.Fatal("expected u2 to be un-withdrawn once tail reply is in tree")
		}
		wantWithdrawn(t, allItems(f))
	})

	t.Run("loadOlder_without_cold_scan_syncs_cross_window_unwithdrawal", func(t *testing.T) {
		defer func(w int64) { windowBytes = w }(windowBytes)
		l := &tline{}
		l.user("u1", "", "first", 1)
		l.reply("a1", "u1", pad, 2)
		l.turnEnd("t1", "a1", 3)
		l.user("u2", "t1", "answered later", 4)
		l.attachment("x2", "u2", "environment", 4)
		l.user("u3", "t1", "sibling", 5)
		l.reply("a3", "u3", pad, 6)
		l.reply("a2", "x2", pad, 7)
		p := writeLines(t, l)

		windowBytes = 1200
		f := NewFile(p)
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		baseBefore := f.base
		f.mu.Unlock()
		if baseBefore == 0 {
			t.Fatal("expected paged tail window with f.base > 0")
		}
		wantWithdrawn(t, allItems(f))
		if f.IsWithdrawn("u2") {
			t.Fatal("expected u2 to be un-withdrawn after loadOlder")
		}
	})
}

func TestWithdrawSurvivesManualRewindRevocationRebuild(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "first", 1)
	l.reply("a1", "u1", "answer one", 2)
	l.turnEnd("t1", "a1", 3)
	l.user("u2", "t1", "second", 4)
	l.reply("a2", "u2", "answer two", 5)
	p := writeLines(t, l)

	f := NewFile(p)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.RewoundAt("u2"); !ok {
		t.Fatal("RewoundAt(u2) failed")
	}

	// A new unanswered message arrives and is marked withdrawn via the node's terminal check.
	withdrawn := &tline{}
	withdrawn.user("u3", "", "taken back", 6)
	withdrawn.attachment("x3", "u3", "environment", 6)
	appendLines(t, p, withdrawn)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Withdraw("u3"); !ok {
		t.Fatal("Withdraw(u3) failed")
	}
	if !f.IsWithdrawn("u3") {
		t.Fatal("expected u3 to be withdrawn before revocation")
	}

	// Claude continues under the manually rewound turn a2, revoking the manual rewind root u2
	// and forcing File.refreshSpan to rebuild from the beginning.
	revoked := &tline{}
	revoked.reply("a2b", "a2", "continued after all", 7)
	appendLines(t, p, revoked)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}

	want(t, allItems(f), "first", "answer one", "second", "answer two", "taken back", "continued after all")
	if !f.IsWithdrawn("u3") {
		t.Fatal("expected u3 to stay withdrawn after manual rewind revocation rebuild")
	}
	wantWithdrawn(t, allItems(f), "taken back")
}
