package kb

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// A concurrent reaction update (which acquires chatMu + lockArchive, not ingestMu)
// landing during dropChatLines's unlocked scan must not be overwritten when
// dropChatLines commits its drops.
func TestDropChatLinesPreservesConcurrentReactionUpdate(t *testing.T) {
	e := testEngine(t, nil)
	ctx := context.Background()
	e.Store.zone = time.UTC

	src := named("larksync")
	sc := SourceChat{ID: "oc_rx_race", Name: "Team Room", Kind: "group"}
	chatID := ChatID(src.Name(), sc.ID)

	now := time.Now().UTC().Truncate(time.Minute)
	t1 := time.Date(now.Year(), now.Month(), now.Day(), 10, 5, 10, 0, time.UTC)
	t2 := time.Date(now.Year(), now.Month(), now.Day(), 10, 6, 10, 0, time.UTC)
	day := t1.Format("2006-01-02")

	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{ID: "m-dup", SenderID: "u1", SenderName: "Alice", Text: "duplicate message to drop", At: t1},
		{ID: "m-keep", SenderID: "u2", SenderName: "Bob", Text: "kept message receiving reaction", At: t2},
	}); err != nil || n != 2 {
		t.Fatalf("ingest: n=%d err=%v", n, err)
	}

	reacted := false
	dropped, err := e.dropChatLines(chatID, func(_, _ string, dl dayLine, _ string, _ bool, _ time.Time) bool {
		if !reacted {
			reacted = true
			if _, rerr := e.updateMessageReactions(src, sc, time.Time{}, []SourceMessage{{
				ID:               "m-keep",
				At:               t2,
				Text:             "kept message receiving reaction\n[Reactions] Alice: THUMBSUP(Like)",
				Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u1", UserName: "Alice"}}}},
				ReactionsUpdated: true,
			}}, true); rerr != nil {
				t.Errorf("concurrent updateMessageReactions: %v", rerr)
			}
		}
		return strings.Contains(dl.text, "duplicate message to drop")
	})
	if err != nil {
		t.Fatalf("dropChatLines: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("dropped = %d, want 1", dropped)
	}

	raw, err := os.ReadFile(e.Store.path(KindChat, chatID, "messages", day+".md"))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	md := string(raw)
	if strings.Contains(md, "duplicate message to drop") {
		t.Fatalf("duplicate line was not dropped:\n%s", md)
	}
	if !strings.Contains(md, "kept message receiving reaction") || !strings.Contains(md, "THUMBSUP") {
		t.Fatalf("concurrent reaction update was clobbered by dropChatLines:\n%s", md)
	}
}

// A concurrent PruneSelected (which acquires chatMu + lockArchive, not ingestMu)
// deleting expired day files and receipts during dropChatLines's unlocked scan must
// not have its pruned day files or receipts resurrected by dropChatLines.
func TestDropChatLinesDoesNotResurrectConcurrentlyPrunedMessages(t *testing.T) {
	e := testEngine(t, nil)
	ctx := context.Background()
	e.Store.zone = time.UTC

	src := named("larksync")
	sc := SourceChat{ID: "oc_prune_race", Name: "Retention Room", Kind: "group"}
	chatID := ChatID(src.Name(), sc.ID)

	now := time.Now().UTC().Truncate(time.Minute)
	oldTime := now.AddDate(0, 0, -40)
	oldDay := oldTime.Format("2006-01-02")
	curTime := now.Add(-time.Hour)
	curDay := curTime.Format("2006-01-02")

	// Seed expired day (40 days old) and current day within 365-day ingest retention.
	e.TextDays = 365
	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{ID: "m-old-drop", SenderID: "u1", SenderName: "Alice", Text: "old duplicate", At: oldTime},
		{ID: "m-old-other", SenderID: "u2", SenderName: "Bob", Text: "old expired message", At: oldTime.Add(time.Minute)},
		{ID: "m-cur-drop", SenderID: "u1", SenderName: "Alice", Text: "current duplicate", At: curTime},
		{ID: "m-cur-keep", SenderID: "u2", SenderName: "Bob", Text: "current survivor", At: curTime.Add(time.Minute)},
	}); err != nil || n != 4 {
		t.Fatalf("ingest: n=%d err=%v", n, err)
	}

	pruned := false
	dropped, err := e.dropChatLines(chatID, func(_, _ string, dl dayLine, _ string, _ bool, _ time.Time) bool {
		if !pruned {
			pruned = true
			e.Store.PruneSelected(now, nil, Retention{TextDays: 7})
		}
		return strings.Contains(dl.text, "duplicate")
	})
	if err != nil {
		t.Fatalf("dropChatLines: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("dropped = %d, want 1 (only current duplicate; old day was already pruned)", dropped)
	}

	if _, err := os.Stat(e.Store.path(KindChat, chatID, "messages", oldDay+".md")); !os.IsNotExist(err) {
		t.Fatalf("pruned expired day file %s was resurrected by dropChatLines (stat err=%v)", oldDay, err)
	}
	ids := receiptIDs(t, e.Store, chatID)
	if _, ok := ids["m-old-other"]; ok {
		t.Fatalf("pruned receipt m-old-other was resurrected by dropChatLines: %+v", ids)
	}
	raw, err := os.ReadFile(e.Store.path(KindChat, chatID, "messages", curDay+".md"))
	if err != nil {
		t.Fatalf("read current day: %v", err)
	}
	if strings.Contains(string(raw), "current duplicate") || !strings.Contains(string(raw), "current survivor") {
		t.Fatalf("unexpected current day contents:\n%s", raw)
	}
}

// A concurrent Rezone (which acquires lockArchive, not ingestMu) shifting day files
// into a new timezone during dropChatLines's unlocked scan must not leave stale
// old-timezone day files written back into the rezoned chat.
func TestDropChatLinesSurvivesConcurrentRezone(t *testing.T) {
	e := testEngine(t, nil)
	ctx := context.Background()
	e.Store.zone = time.UTC
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load Asia/Shanghai: %v", err)
	}

	src := named("larksync")
	sc := SourceChat{ID: "oc_rezone_race", Name: "Timezone Room", Kind: "group"}
	chatID := ChatID(src.Name(), sc.ID)

	// 23:30 UTC crosses midnight into the next calendar day in Asia/Shanghai (07:30 +08).
	baseDay := time.Now().UTC().AddDate(0, 0, -2)
	t1 := time.Date(baseDay.Year(), baseDay.Month(), baseDay.Day(), 23, 30, 10, 0, time.UTC)
	t2 := time.Date(baseDay.Year(), baseDay.Month(), baseDay.Day(), 23, 31, 10, 0, time.UTC)
	utcDay := t1.In(time.UTC).Format("2006-01-02")
	shDay := t1.In(shanghai).Format("2006-01-02")
	if utcDay == shDay {
		t.Fatalf("expected midnight crossing between UTC (%s) and Shanghai (%s)", utcDay, shDay)
	}

	if n, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{ID: "m-tz-drop", SenderID: "u1", SenderName: "Alice", Text: "tz duplicate to drop", At: t1},
		{ID: "m-tz-keep", SenderID: "u2", SenderName: "Bob", Text: "tz survivor to keep", At: t2},
	}); err != nil || n != 2 {
		t.Fatalf("ingest: n=%d err=%v", n, err)
	}

	rezoned := false
	dropped, err := e.dropChatLines(chatID, func(_, _ string, dl dayLine, _ string, _ bool, _ time.Time) bool {
		if !rezoned {
			rezoned = true
			if _, rerr := e.Store.Rezone(shanghai); rerr != nil {
				t.Errorf("concurrent Rezone: %v", rerr)
			}
		}
		return strings.Contains(dl.text, "tz duplicate to drop")
	})
	if err != nil {
		t.Fatalf("dropChatLines: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("dropped = %d, want 1", dropped)
	}

	if _, err := os.Stat(e.Store.path(KindChat, chatID, "messages", utcDay+".md")); !os.IsNotExist(err) {
		t.Fatalf("stale pre-rezone UTC day file %s was recreated after Rezone (stat err=%v)", utcDay, err)
	}
	raw, err := os.ReadFile(e.Store.path(KindChat, chatID, "messages", shDay+".md"))
	if err != nil {
		t.Fatalf("read rezoned Shanghai day %s: %v", shDay, err)
	}
	md := string(raw)
	if strings.Contains(md, "tz duplicate to drop") {
		t.Fatalf("duplicate line was not dropped from rezoned day file:\n%s", md)
	}
	if !strings.Contains(md, "07:31 Bob: tz survivor to keep") {
		t.Fatalf("rezoned survivor missing or corrupted:\n%s", md)
	}
}
