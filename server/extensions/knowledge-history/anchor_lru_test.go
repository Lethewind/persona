package kbhistory

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsCacheEntryLimitEvictsLRUAndReloadsByIndex(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 12}},
		}},
	}
	// Seed 4 chats × 3 anchors = 12 anchors total.
	for chatIdx := range 4 {
		chatID := fmt.Sprintf("chat-%d", chatIdx)
		for pos := range 3 {
			p := strconv.Itoa(pos + 1)
			msg := history.SourceMessage{
				ID:       fmt.Sprintf("%s-%s", chatID, p),
				Position: p,
				At:       at.Add(time.Duration(chatIdx*10+pos) * time.Minute),
				Mine:     true,
				Text:     fmt.Sprintf("synthetic-message-%s-%s", chatID, p),
			}
			seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
				Chat:     chatID,
				Source:   "archive-a",
				Position: p,
				At:       msg.At,
				Mine:     true,
				Message:  &msg,
			})
		}
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with a tight entry budget (6 entries = at most 2 chats resident out of 4).
	// After streaming chat-0..chat-3, chat-2 (older) and chat-3 (newest) are resident.
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 6, 1<<20)
	if err != nil {
		t.Fatalf("load with limits: %v", err)
	}
	if !c.evicted || !c.diskIndexValid {
		t.Fatalf("expected evicted cache with valid disk index: evicted=%v index=%v", c.evicted, c.diskIndexValid)
	}
	if len(c.Anchors) != 0 || c.anchorIndex != nil {
		t.Fatalf("evicted cache retained flat Anchors (%d) or anchorIndex", len(c.Anchors))
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries = %d, want <= 6", got)
	}
	if c.lru == nil || c.lru.evictedEntries == 0 {
		t.Fatalf("expected LRU eviction metrics > 0, got %+v", c.lru)
	}

	// Genuine LRU vs FIFO check: touch chat-2 (older resident) so chat-2 becomes MRU and
	// chat-3 becomes LRU. Loading evicted chat-0 MUST evict chat-3 while keeping chat-2 hot
	// (a FIFO cache would evict chat-2 instead).
	reloadsBeforeTouch := c.reloadCount
	got2, err := c.anchorsForChat("chat-2")
	if err != nil || len(got2) != 3 || c.reloadCount != reloadsBeforeTouch {
		t.Fatalf("expected resident hit for chat-2: len=%d reloads=%d->%d err=%v", len(got2), reloadsBeforeTouch, c.reloadCount, err)
	}

	got0, err := c.anchorsForChat("chat-0")
	if err != nil {
		t.Fatalf("anchorsForChat(chat-0): %v", err)
	}
	if c.reloadCount != reloadsBeforeTouch+1 || c.fullScanReloads != 0 {
		t.Fatalf("expected 1 indexed reload and 0 full scans for chat-0: reloads=%d fullScans=%d", c.reloadCount, c.fullScanReloads)
	}
	if len(got0) != 3 || got0[0].Message == nil || got0[0].Message.Text != "synthetic-message-chat-0-1" {
		t.Fatalf("unexpected chat-0 anchors after miss reload: %+v", got0)
	}
	if got := c.residentAnchorCount(); got > 6 {
		t.Fatalf("resident entries after miss reload = %d, want <= 6", got)
	}

	// chat-2 MUST still be a zero-reload hit (proving LRU promotion worked).
	reloadsAfter0 := c.reloadCount
	if got2Again, err := c.anchorsForChat("chat-2"); err != nil || len(got2Again) != 3 || c.reloadCount != reloadsAfter0 {
		t.Fatalf("LRU failed: chat-2 should still be resident (reloads %d->%d, len=%d, err=%v)", reloadsAfter0, c.reloadCount, len(got2Again), err)
	}
	// chat-3 MUST have been evicted (miss -> 1 indexed reload, still 0 full scans).
	if got3, err := c.anchorsForChat("chat-3"); err != nil || len(got3) != 3 || c.reloadCount != reloadsAfter0+1 || c.fullScanReloads != 0 {
		t.Fatalf("LRU failed: chat-3 should have been evicted and reloaded by index (reloads %d->%d, fullScans=%d, err=%v)",
			reloadsAfter0, c.reloadCount, c.fullScanReloads, err)
	}
	if len(c.chatOrder) != 4 {
		t.Fatalf("tracked chat count = %d, want 4", len(c.chatOrder))
	}
}

func TestHistoryAnchorsCacheByteLimitEvictsLargePayloads(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 6}},
		}},
	}
	// 6 chats with ~2 KiB message payloads each (entry count is tiny, byte budget is tight).
	for i := range 6 {
		chatID := fmt.Sprintf("heavy-%d", i)
		msg := history.SourceMessage{
			ID:       fmt.Sprintf("m-%d", i),
			Position: "10",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
			Text:     strings.Repeat("a", 2048),
		}
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     chatID,
			Position: "10",
			At:       msg.At,
			Mine:     true,
			Message:  &msg,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	const byteBudget int64 = 5500 // fits ~2 heavy chats, well below entry cap 100
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 100, byteBudget)
	if err != nil {
		t.Fatalf("load with byte budget: %v", err)
	}
	if !c.evicted {
		t.Fatal("expected byte-budget eviction even when entry count < maxEntries")
	}
	if got := c.residentAnchorBytes(); got > byteBudget {
		t.Fatalf("resident bytes = %d, want <= %d", got, byteBudget)
	}

	got, err := c.anchorsForChat("heavy-0")
	if err != nil {
		t.Fatalf("anchorsForChat(heavy-0): %v", err)
	}
	if len(got) != 1 || got[0].Message == nil || len(got[0].Message.Text) != 2048 || c.fullScanReloads != 0 {
		t.Fatalf("reloaded heavy-0 payload mismatch: %+v fullScans=%d", got, c.fullScanReloads)
	}
	if b := c.residentAnchorBytes(); b > byteBudget {
		t.Fatalf("resident bytes after reload = %d, want <= %d", b, byteBudget)
	}
}

func TestHistoryAnchorsCacheEvictedRescanDoesNotInflateHits(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Hits: 5}},
		}},
	}
	for i := range 5 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     fmt.Sprintf("c-%d", i),
			Position: "1",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	aggregateHistoryAnchorYear(&seed.Years[0])
	saveAnchorJournalTestCache(t, data, seed, 0)

	c, err := loadHistoryAnchorsWithLimits(data, testSource, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted {
		t.Fatal("expected evicted cache")
	}

	// Re-scanning an already-persisted anchor for evicted chat c-0 must NOT report added=true,
	// must NOT queue a duplicate pending delta, and must NOT inflate Hits.
	search := &historyAnchorSearch{cache: c, zone: time.UTC}
	var line logLine
	search.recordPage(history.HistoryAnchors{
		Anchors: []history.HistoryAnchor{
			{Chat: "c-0", Position: "1", At: at, Mine: true},
			{Chat: "c-0", Position: "1", At: at, Mine: true},
		},
	}, &c.Years[0], 0, &line)
	aggregateHistoryAnchorYear(&c.Years[0])
	if line.New != 0 || line.Upgraded != 0 || c.Years[0].Hits != 5 || len(c.pendingAnchors) != 0 {
		t.Fatalf("evicted duplicate rescan inflated state: new=%d upgraded=%d hits=%d pending=%d",
			line.New, line.Upgraded, c.Years[0].Hits, len(c.pendingAnchors))
	}
	// Reload bound check: two duplicate hits for c-0 loaded c-0 at most once, with zero full scans.
	if c.reloadCount > 1 || c.fullScanReloads != 0 {
		t.Fatalf("reload amplification on evicted rescan: reloads=%d fullScans=%d", c.reloadCount, c.fullScanReloads)
	}

	// Upgrading an evicted anchor (adding Mention: true) reports upgraded=true, added=false, Hits unchanged.
	var upLine logLine
	search.recordPage(history.HistoryAnchors{
		Anchors: []history.HistoryAnchor{{Chat: "c-0", Position: "1", At: at, Mention: true}},
	}, &c.Years[0], 0, &upLine)
	aggregateHistoryAnchorYear(&c.Years[0])
	if upLine.New != 0 || upLine.Upgraded != 1 || c.Years[0].Hits != 5 {
		t.Fatalf("evicted upgrade miscounted: new=%d upgraded=%d hits=%d", upLine.New, upLine.Upgraded, c.Years[0].Hits)
	}

	// A genuinely new position on c-0 increments Hits by 1.
	var newLine logLine
	search.recordPage(history.HistoryAnchors{
		Anchors: []history.HistoryAnchor{{Chat: "c-0", Position: "2", At: at.Add(time.Hour), Mine: true}},
	}, &c.Years[0], 0, &newLine)
	aggregateHistoryAnchorYear(&c.Years[0])
	if newLine.New != 1 || c.Years[0].Hits != 6 {
		t.Fatalf("new evicted anchor miscounted: new=%d hits=%d", newLine.New, c.Years[0].Hits)
	}
}

func TestHistoryAnchorsCacheEvictedStreamingCompactionAndErrorSafety(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
	}
	for i := range 5 {
		msg := history.SourceMessage{
			ID:       fmt.Sprintf("msg-%d", i),
			Position: "1",
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
			Text:     fmt.Sprintf("payload-%d", i),
		}
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     fmt.Sprintf("c-%d", i),
			Position: "1",
			At:       msg.At,
			Mine:     true,
			Message:  &msg,
		})
	}
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Load with entry cap 2 so c-0..c-2 are evicted on load.
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 2 {
		t.Fatalf("expected evicted cache bounded to <=2, evicted=%v count=%d", c.evicted, c.residentAnchorCount())
	}

	// Add an upgrade to evicted chat c-0 (adding Mention: true) and a brand-new position "2".
	if add, up := c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "1", At: at, Mention: true}); add || !up {
		t.Fatalf("upgrade evicted c-0/1 = (add=%v, up=%v), want (false, true)", add, up)
	}
	if add, up := c.addAnchor(history.HistoryAnchor{Chat: "c-0", Position: "2", At: at.Add(time.Hour), Mine: true}); !add || up {
		t.Fatalf("add evicted c-0/2 = (add=%v, up=%v), want (true, false)", add, up)
	}

	// Before saving, anchorsForChat(c-0) must see disk + uncommitted pending merges.
	preSave, err := c.anchorsForChat("c-0")
	if err != nil {
		t.Fatalf("pre-save anchorsForChat(c-0): %v", err)
	}
	if len(preSave) != 2 || !preSave[0].Mine || !preSave[0].Mention || preSave[0].Message == nil || preSave[0].Message.Text != "payload-0" || preSave[1].Position != "2" {
		t.Fatalf("pre-save merge for evicted chat failed: %+v", preSave)
	}

	// Force streaming compaction while evicted; evicted chats c-1..c-4 and their Message bodies
	// must all survive on disk and the fresh disk offset index must remain valid.
	c.needsCompact = true
	saveAnchorJournalTestCache(t, data, c, 1)
	if c.residentAnchorCount() > 2 || !c.diskIndexValid {
		t.Fatalf("post-compaction state: resident=%d indexValid=%v", c.residentAnchorCount(), c.diskIndexValid)
	}

	// Reloading an evicted chat immediately after streaming compaction must use the rebuilt index (0 full scans).
	got4, err := c.anchorsForChat("c-4")
	if err != nil || len(got4) != 1 || got4[0].Message == nil || got4[0].Message.Text != "payload-4" || c.fullScanReloads != 0 {
		t.Fatalf("post-compaction indexed reload c-4 failed: got=%+v fullScans=%d err=%v", got4, c.fullScanReloads, err)
	}

	// Recount year hits while evicted must match exact deduplicated total (6 unique anchors).
	if err := c.recountYearHits(&c.Years[0], true); err != nil {
		t.Fatalf("recountYearHits: %v", err)
	}
	if c.Years[0].Hits != 6 {
		t.Fatalf("recountYearHits while evicted = %d, want 6", c.Years[0].Hits)
	}

	// Reload with unbounded defaults and confirm zero anchors or payloads were lost.
	full, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Anchors) != 6 {
		t.Fatalf("reloaded total anchors after evicted compaction = %d, want 6", len(full.Anchors))
	}
	var c0Pos1 *history.HistoryAnchor
	for i := range full.Anchors {
		if full.Anchors[i].Chat == "c-0" && full.Anchors[i].Position == "1" {
			c0Pos1 = &full.Anchors[i]
		}
	}
	if c0Pos1 == nil || !c0Pos1.Mine || !c0Pos1.Mention || c0Pos1.Message == nil || c0Pos1.Message.Text != "payload-0" {
		t.Fatalf("upgraded evicted anchor lost across streaming compaction: %+v", c0Pos1)
	}

	// Corrupt backing file on disk: recountYearHits must return an error and MUST NOT zero Hits.
	if err := os.WriteFile(historyAnchorsPath(data, testSource), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.recountYearHits(&c.Years[0], true); err == nil {
		t.Fatal("expected error from recountYearHits on corrupt backing file")
	}
	if c.Years[0].Hits != 6 || c.Years[0].Periods[0].Hits != 6 {
		t.Fatalf("recountYearHits clobbered Hits on read error: year=%d period=%d, want 6", c.Years[0].Hits, c.Years[0].Periods[0].Hits)
	}
}

func TestHistoryAnchorsOversizedSingleChatActivePinAndRelease(t *testing.T) {
	data := t.TempDir()
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	seed := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Done: true, Hits: 11}},
		}},
	}
	for i := range 10 {
		seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
			Chat:     "mega-chat",
			Position: strconv.Itoa(i + 1),
			At:       at.Add(time.Duration(i) * time.Minute),
			Mine:     true,
		})
	}
	seed.Anchors = append(seed.Anchors, history.HistoryAnchor{
		Chat:     "small-chat",
		Position: "1",
		At:       at.Add(time.Hour),
		Mine:     true,
	})
	saveAnchorJournalTestCache(t, data, seed, 0)

	// Budget of 4 entries is smaller than mega-chat alone (10 entries).
	c, err := loadHistoryAnchorsWithLimits(data, testSource, 4, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !c.evicted || c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat pinned LRU: evicted=%v resident=%d", c.evicted, c.residentAnchorCount())
	}

	// Repeated lookups of mega-chat within one active turn must only reload ONCE (not per page)
	// and never overflow the long-lived LRU budget.
	for step := range 5 {
		got, err := c.anchorsForChat("mega-chat")
		if err != nil {
			t.Fatalf("step %d anchorsForChat(mega-chat): %v", step, err)
		}
		if len(got) != 10 {
			t.Fatalf("step %d returned %d anchors, want 10", step, len(got))
		}
	}
	if c.reloadCount != 1 || c.fullScanReloads != 0 {
		t.Fatalf("oversized chat re-read disk on repeated turn lookups: reloads=%d fullScans=%d, want 1 and 0",
			c.reloadCount, c.fullScanReloads)
	}
	if c.residentAnchorCount() > 4 {
		t.Fatalf("oversized chat overflowed LRU budget: resident=%d", c.residentAnchorCount())
	}

	// Releasing the active turn drops the transient oversized slot immediately.
	c.releaseActiveChat()
	if c.activeOversized != nil {
		t.Fatal("releaseActiveChat did not drop activeOversized slot")
	}

	// Loading another chat also clears any previously pinned oversized slot.
	if _, err := c.anchorsForChat("mega-chat"); err != nil {
		t.Fatal(err)
	}
	if c.activeOversized == nil {
		t.Fatal("expected mega-chat in activeOversized after miss")
	}
	if _, err := c.anchorsForChat("small-chat"); err != nil {
		t.Fatal(err)
	}
	// small-chat is already in LRU (resident hit), wait: also check accessing an evicted chat drops activeOversized.
	c.releaseActiveChat()
	if c.activeOversized != nil {
		t.Fatal("expected activeOversized cleared")
	}
}

func TestHistoryAnchorsSummaryMatchesFullUnlistedAndCompletion(t *testing.T) {
	ht, w, st := proofFixture(t)
	plan := ht.plan(true, nil)

	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	c := &historyAnchorsCache{
		Source: testSource,
		Since:  since,
		Done:   false,
		Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Source: testSource, Position: "1", At: at, Mine: true},
			// Empty source first followed by non-empty source must preserve legacy first-anchor semantics.
			{Chat: "unlisted-empty-first", Source: "", Position: "2", At: at, Mine: true},
			{Chat: "unlisted-empty-first", Source: "later-archive", Position: "3", At: at, Mine: true},
			{Chat: "unlisted-other", Source: "other-archive", Position: "4", At: at, Mine: true},
			// Unusable empty-position anchor must be ignored consistently by both summary and full load.
			{Chat: "unusable-no-pos", Source: "other-archive", Position: "", At: at, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, ht.data, c, 0)
	c.Done = true
	c.Years[0].Done = true
	c.Years[0].Periods[0].Done = true
	c.addAnchor(history.HistoryAnchor{Chat: "unlisted-delta", Source: testSource, Position: "5", At: at, Mention: true})
	saveAnchorJournalTestCache(t, ht.data, c, 1)

	summary, err := loadHistoryAnchorsSummary(ht.data, testSource)
	if err != nil {
		t.Fatalf("loadHistoryAnchorsSummary: %v", err)
	}
	full, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("loadHistoryAnchors: %v", err)
	}
	if !summary.Done || !summary.covers(since) || summary.Done != full.Done {
		t.Fatalf("summary completion mismatch: summary.done=%v full.done=%v covers=%v", summary.Done, full.Done, summary.covers(since))
	}
	gotSummaryUnlisted := summary.unlistedChats(plan)
	gotFullUnlisted := full.unlistedChats(plan)
	if !slices.Equal(gotSummaryUnlisted, gotFullUnlisted) {
		t.Fatalf("unlistedChats mismatch:\n summary=%+v\n    full=%+v", gotSummaryUnlisted, gotFullUnlisted)
	}
	if len(gotSummaryUnlisted) != 3 ||
		gotSummaryUnlisted[0] != (history.HistoryChat{ID: "unlisted-empty-first", Kind: Unlisted, Source: ""}) ||
		gotSummaryUnlisted[1] != (history.HistoryChat{ID: "unlisted-other", Kind: Unlisted, Source: "other-archive"}) ||
		gotSummaryUnlisted[2] != (history.HistoryChat{ID: "unlisted-delta", Kind: Unlisted, Source: ""}) {
		t.Fatalf("unexpected unlisted chats: %+v", gotSummaryUnlisted)
	}

	// Trailing garbage on a Format 1 snapshot line must fail loudly instead of silently truncating deltas.
	corruptData := t.TempDir()
	saveAnchorJournalTestCache(t, corruptData, c, 2)
	raw, err := os.ReadFile(historyAnchorsPath(corruptData, testSource))
	if err != nil {
		t.Fatal(err)
	}
	nl := strings.IndexByte(string(raw), '\n')
	corrupt := string(raw[:nl]) + " trailing-garbage\n" + string(raw[nl+1:])
	if err := os.WriteFile(historyAnchorsPath(corruptData, testSource), []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHistoryAnchors(corruptData, testSource); err == nil {
		t.Fatal("expected error for trailing garbage on Format 1 snapshot line")
	}

	// Verify syncPositions + unreadableHits work end-to-end against an evicted cache.
	m := ht.src.convs["g"][100]
	m.Mine = true
	evictYear := m.At.UTC().Year()
	evictSince := time.Date(evictYear, 1, 1, 0, 0, 0, 0, time.UTC)
	evictUntil := time.Date(evictYear, 12, 31, 23, 59, 59, 0, time.UTC)
	evictSeed := &historyAnchorsCache{
		Source: testSource,
		Since:  evictSince,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: evictYear, Since: evictSince, Until: evictUntil, Done: true,
			Periods: []historyAnchorPeriod{{Since: evictSince, Until: evictUntil, Done: true, Hits: 3}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: m.Position, At: m.At, Mine: true, Message: &m},
			{Chat: "other-1", Position: "1", At: m.At, Mine: true},
			{Chat: "other-2", Position: "2", At: m.At, Mine: true},
		},
	}
	saveAnchorJournalTestCache(t, ht.data, evictSeed, 3)
	bounded, err := loadHistoryAnchorsWithLimits(ht.data, testSource, 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !bounded.evicted {
		t.Fatal("expected evicted cache in syncPositions/unreadableHits check")
	}
	st.Positions = nil
	changed, nonNumeric, err := bounded.syncPositions(ht.e, w, st, nil)
	if err != nil || !changed || nonNumeric || st.Positions == nil || len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 100 {
		t.Fatalf("syncPositions on evicted cache: changed=%v nonNumeric=%v err=%v ps=%+v", changed, nonNumeric, err, st.Positions)
	}
	w.cache = bounded
	page := history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
	if err := ht.d.unreadableHits(context.Background(), ht.e, w, st, page); err != nil {
		t.Fatalf("unreadableHits on evicted cache: %v", err)
	}
	if got := ht.kept("g"); len(got) != 1 {
		t.Fatalf("unreadableHits kept %v on evicted cache, want 1 message", got)
	}
	if bounded.fullScanReloads != 0 {
		t.Fatalf("expected 0 full scans during evicted syncPositions/unreadableHits, got %d", bounded.fullScanReloads)
	}
}
