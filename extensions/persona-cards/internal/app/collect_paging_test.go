package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona/sdk/go/wire"
)

// These tests reproduce the ranking crowding reported for the owner's history: a knowledge base whose ranked
// "chats" head is full of tracker entries (neither dm nor group) ahead of the real dm/group chats. Every entry,
// name and line here is invented synthetic data; nothing refers to a real chat or person.

type pagingListCall struct {
	kind   string
	limit  int
	offset int
	since  string
}

// pagingHub is a fake hub whose kb.list answers paginate the one ordered chat list, exactly like the wire
// contract (limit/offset, next_offset, since applied before paging). It also answers kb.day for the chats read.
type pagingHub struct {
	t           *testing.T
	chats       []wire.KBEntry
	days        map[string]map[string]wire.KBDayResult
	listCalls   []pagingListCall
	dayCalls    []string
	foreverJunk bool
	// page, when set, answers successive chats pages instead of slicing h.chats (non-snapshot/stuck tests).
	page func(call int, p wire.KBListParams) (items []wire.KBEntry, nextOffset *int)
}

func newPagingHub(t *testing.T, chats []wire.KBEntry) *pagingHub {
	return &pagingHub{t: t, chats: chats, days: map[string]map[string]wire.KBDayResult{}}
}

func (h *pagingHub) Call(_ context.Context, method string, params, out any) error {
	switch method {
	case "kb.list":
		p, ok := params.(wire.KBListParams)
		if !ok {
			return fmt.Errorf("kb.list params type %T", params)
		}
		h.listCalls = append(h.listCalls, pagingListCall{kind: p.Kind, limit: p.Limit, offset: p.Offset, since: p.Since})
		res := out.(*wire.KBListResult)
		if p.Kind != "chats" {
			*res = wire.KBListResult{Items: []wire.KBEntry{}, Total: 0}
			return nil
		}
		if h.page != nil {
			items, next := h.page(len(h.listCalls)-1, p)
			*res = wire.KBListResult{Items: items, Total: len(items), NextOffset: next}
			return nil
		}
		if h.foreverJunk {
			// A hub that never reaches the end: every page is full of tracker entries and offset advances.
			limit := p.Limit
			if limit <= 0 {
				limit = pageKB
			}
			items := make([]wire.KBEntry, limit)
			for i := range items {
				items[i] = pagingJunkEntry(p.Offset + i)
			}
			next := p.Offset + len(items)
			*res = wire.KBListResult{Items: items, Total: -1, NextOffset: &next}
			return nil
		}
		// The hub applies since before total/offset/slicing: drop entries older than since first.
		chats := h.chats
		if p.Since != "" {
			since, err := time.Parse(time.RFC3339, p.Since)
			if err != nil {
				return err
			}
			filtered := chats[:0]
			for _, e := range chats {
				if !e.Updated.Before(since) {
					filtered = append(filtered, e)
				}
			}
			chats = filtered
		}
		start := p.Offset
		if start < 0 {
			start = 0
		}
		if start > len(chats) {
			start = len(chats)
		}
		end := start + p.Limit
		if p.Limit <= 0 || end > len(chats) {
			end = len(chats)
		}
		items := chats[start:end]
		*res = wire.KBListResult{Items: items, Total: len(chats)}
		if end < len(chats) {
			next := end
			res.NextOffset = &next
		}
		return nil
	case "kb.day":
		p, ok := params.(wire.KBDayParams)
		if !ok {
			return fmt.Errorf("kb.day params type %T", params)
		}
		h.dayCalls = append(h.dayCalls, p.ID)
		res := out.(*wire.KBDayResult)
		if d, ok := h.days[p.ID][p.Day]; ok {
			*res = d
			return nil
		}
		*res = wire.KBDayResult{Day: p.Day, Messages: []wire.KBDayMessage{}, SentOrigin: "available"}
		return nil
	case "kb.owner":
		*out.(*wire.KBOwner) = wire.KBOwner{Name: "Synth Owner"}
		return nil
	default:
		return fmt.Errorf("unexpected hub method %s", method)
	}
}

// pagingJunkEntry is a tracker-style chat entry chatKind rejects (an issue/PR archive).
func pagingJunkEntry(i int) wire.KBEntry {
	return wire.KBEntry{
		Kind:       "chats",
		ID:         fmt.Sprintf("synth-issue-%04d", i),
		Name:       fmt.Sprintf("Synth Tracker %04d", i),
		Extra:      "issue",
		Source:     "github",
		Importance: "P1",
		Relevance:  90,
		Updated:    at("2026-12-01", 0),
	}
}

func pagingRealChat(i int, kind string) (wire.KBEntry, string) {
	id := fmt.Sprintf("synth-%s-%02d", kind, i)
	day := "2026-12-05"
	c := wire.KBEntry{
		Kind: "chats", ID: id, Name: fmt.Sprintf("Synth %s chat %02d", kind, i),
		Extra: kind, Source: "lark", Updated: at(day, 10), Relevance: 40,
	}
	return c, day
}

// addOwnerDay gives one real chat a single provable owner line carrying a unique synthetic marker.
func (h *pagingHub) addOwnerDay(c wire.KBEntry, day, marker string) {
	h.days[c.ID] = map[string]wire.KBDayResult{
		day: {
			Day: day, Prev: "", SentOrigin: "available",
			Messages: []wire.KBDayMessage{{N: 1, Text: fmt.Sprintf("10:00 我: 合成测试短句 %s 请查收", marker)}},
		},
	}
}

func pagingState(h *pagingHub, maxChats int) state {
	return state{
		hub:     h,
		cfg:     Config{MaxChats: maxChats},
		lang:    i18n.ZhHans,
		tz:      time.UTC,
		granted: map[string]bool{"kb.read": true, "sent.read": true},
	}
}

func dayCallCount(h *pagingHub, id string) int {
	n := 0
	for _, got := range h.dayCalls {
		if got == id {
			n++
		}
	}
	return n
}

// TestCollectAsOwnerPagesPastCrowdingEntries reproduces the regression: more than a full page of tracker entries
// sort ahead of the dm/group chats. The owner lines in the later chats must still be collected, the skipped entries
// counted, every page carry the exact since window, and paging use the wire offsets. An out-of-window entry is
// filtered by the fake hub and never read.
func TestCollectAsOwnerPagesPastCrowdingEntries(t *testing.T) {
	h := newPagingHub(t, nil)
	const junkN, realN = 220, 8
	chats := make([]wire.KBEntry, 0, junkN+realN+1)
	for i := 0; i < junkN; i++ {
		chats = append(chats, pagingJunkEntry(i))
	}
	markers := make([]string, realN)
	for i := 0; i < realN; i++ {
		kind := "dm"
		if i%2 == 1 {
			kind = "group"
		}
		c, day := pagingRealChat(i, kind)
		marker := fmt.Sprintf("marker%02dalpha", i)
		markers[i] = marker
		h.addOwnerDay(c, day, marker)
		chats = append(chats, c)
	}
	// An old chat outside the months window: the hub's since filter must remove it before paging.
	old := wire.KBEntry{Kind: "chats", ID: "synth-dm-old", Name: "Synth Old Direct", Extra: "dm", Source: "lark", Updated: at("2026-01-15", 10)}
	h.days[old.ID] = map[string]wire.KBDayResult{"2026-01-15": {Day: "2026-01-15", SentOrigin: "available", Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 我: oldmarkerzzz"}}}}
	chats = append(chats, old)
	h.chats = chats

	since := at("2026-06-01", 0)
	s := pagingState(h, 40)
	wm := &watermarks{Chats: map[string]string{}}
	rep := &scanReport{Counts: map[string]int{}}
	lines, err := collectAsOwner(context.Background(), s, since, wm, false, rep)
	if err != nil {
		t.Fatalf("collectAsOwner: %v", err)
	}
	joined := ""
	for _, l := range lines {
		joined += l.Text + "\n"
	}
	for _, m := range markers {
		if !strings.Contains(joined, m) {
			t.Errorf("owner line from a later chat missing %q; got %d lines", m, len(lines))
		}
	}
	if strings.Contains(joined, "oldmarkerzzz") {
		t.Error("an out-of-window chat was read despite the since filter")
	}
	if len(lines) != realN {
		t.Errorf("collected %d owner lines, want %d (one per real chat)", len(lines), realN)
	}
	if got := rep.Counts["chats_skipped_kind"]; got != junkN {
		t.Errorf("chats_skipped_kind = %d, want %d", got, junkN)
	}
	if dayCallCount(h, old.ID) != 0 {
		t.Errorf("out-of-window chat was read %d times", dayCallCount(h, old.ID))
	}
	if len(h.listCalls) != 2 {
		t.Fatalf("kb.list calls = %d, want 2 pages: %+v", len(h.listCalls), h.listCalls)
	}
	wantSince := rfc3339(since)
	for i, c := range h.listCalls {
		if c.since != wantSince {
			t.Errorf("page %d since = %q, want exact %q", i, c.since, wantSince)
		}
		if c.limit != pageKB {
			t.Errorf("page %d limit = %d, want %d", i, c.limit, pageKB)
		}
	}
	if h.listCalls[0].offset != 0 {
		t.Errorf("first offset = %d, want 0", h.listCalls[0].offset)
	}
	if h.listCalls[1].offset != pageKB {
		t.Errorf("second page offset = %d, want %d (the first full page)", h.listCalls[1].offset, pageKB)
	}
	if len(h.dayCalls) != realN {
		t.Errorf("kb.day chats read = %d, want %d", len(h.dayCalls), realN)
	}
}

// TestSkippedEntriesDoNotConsumeMaxChats keeps MaxChats on the dm/group chats only: with tracker entries ahead
// and MaxChats 5, exactly the first five real chats are read.
func TestSkippedEntriesDoNotConsumeMaxChats(t *testing.T) {
	h := newPagingHub(t, nil)
	const junkN, realN, maxChats = 45, 8, 5
	chats := make([]wire.KBEntry, 0, junkN+realN)
	for i := 0; i < junkN; i++ {
		chats = append(chats, pagingJunkEntry(i))
	}
	for i := 0; i < realN; i++ {
		kind := "dm"
		if i%2 == 1 {
			kind = "group"
		}
		c, day := pagingRealChat(i, kind)
		h.addOwnerDay(c, day, fmt.Sprintf("quota%02d", i))
		chats = append(chats, c)
	}
	h.chats = chats

	s := pagingState(h, maxChats)
	wm := &watermarks{Chats: map[string]string{}}
	rep := &scanReport{Counts: map[string]int{}}
	lines, err := collectAsOwner(context.Background(), s, at("2026-06-01", 0), wm, false, rep)
	if err != nil {
		t.Fatalf("collectAsOwner: %v", err)
	}
	if len(lines) != maxChats {
		t.Fatalf("kept %d lines, want %d: skipped entries must not consume MaxChats", len(lines), maxChats)
	}
	for i := 0; i < maxChats; i++ {
		if !strings.Contains(lines[i].Text, fmt.Sprintf("quota%02d", i)) {
			t.Errorf("line %d = %q, want quota%02d (the first %d real chats in rank order)", i, lines[i].Text, i, maxChats)
		}
	}
	for i := maxChats; i < realN; i++ {
		for _, l := range lines {
			if strings.Contains(l.Text, fmt.Sprintf("quota%02d", i)) {
				t.Errorf("chat %d beyond MaxChats was read", i)
			}
		}
	}
	if got := rep.Counts["chats_skipped_kind"]; got != junkN {
		t.Errorf("chats_skipped_kind = %d, want %d", got, junkN)
	}
	if len(h.dayCalls) != maxChats {
		t.Errorf("kb.day calls = %d, want %d", len(h.dayCalls), maxChats)
	}
}

// TestKbListChatsStaysBounded proves an endless stream of tracker entries stops at maxChatEntriesScanned with a
// fixed number of full pages and is flagged truncated.
func TestKbListChatsStaysBounded(t *testing.T) {
	h := newPagingHub(t, nil)
	h.foreverJunk = true
	res, err := kbListChats(context.Background(), h, time.Time{}, 40, 0)
	if err != nil {
		t.Fatalf("kbListChats: %v", err)
	}
	if len(res.Chats) != 0 {
		t.Errorf("chats = %d, want none", len(res.Chats))
	}
	if res.Skipped != maxChatEntriesScanned {
		t.Errorf("skipped = %d, want the bound %d", res.Skipped, maxChatEntriesScanned)
	}
	if res.Scanned != maxChatEntriesScanned {
		t.Errorf("scanned = %d, want %d", res.Scanned, maxChatEntriesScanned)
	}
	if !res.Truncated {
		t.Error("an endless list hitting the cap must be reported truncated")
	}
	wantCalls := maxChatEntriesScanned / pageKB
	if len(h.listCalls) != wantCalls {
		t.Errorf("kb.list calls = %d, want exactly %d (the scan cap / page size)", len(h.listCalls), wantCalls)
	}
	for i, c := range h.listCalls {
		if c.limit != pageKB {
			t.Errorf("call %d limit = %d, want %d", i, c.limit, pageKB)
		}
		if c.offset != i*pageKB {
			t.Errorf("call %d offset = %d, want %d", i, c.offset, i*pageKB)
		}
	}
}

// TestCollectAsOwnerReportsTruncation turns the helper's truncated flag into the report diagnostic.
func TestCollectAsOwnerReportsTruncation(t *testing.T) {
	h := newPagingHub(t, nil)
	h.foreverJunk = true
	s := pagingState(h, 40)
	rep := &scanReport{Counts: map[string]int{}}
	if _, err := collectAsOwner(context.Background(), s, at("2026-06-01", 0), &watermarks{Chats: map[string]string{}}, false, rep); err != nil {
		t.Fatalf("collectAsOwner: %v", err)
	}
	if rep.Counts["chats_scan_truncated"] != 1 {
		t.Errorf("chats_scan_truncated = %d, want 1", rep.Counts["chats_scan_truncated"])
	}
	if rep.Counts["chats_skipped_kind"] != maxChatEntriesScanned {
		t.Errorf("chats_skipped_kind = %d, want %d", rep.Counts["chats_skipped_kind"], maxChatEntriesScanned)
	}
}

// TestKbListChatsStopsOnNonAdvancingOffset pins the stuck-page guard: a hub that returns the same next_offset
// must be walked exactly once instead of spinning to the entry cap.
func TestKbListChatsStopsOnNonAdvancingOffset(t *testing.T) {
	h := newPagingHub(t, nil)
	h.page = func(_ int, p wire.KBListParams) ([]wire.KBEntry, *int) {
		stuck := p.Offset // next page starts where this one did
		return []wire.KBEntry{pagingJunkEntry(0)}, &stuck
	}
	res, err := kbListChats(context.Background(), h, time.Time{}, 40, 0)
	if err != nil {
		t.Fatalf("kbListChats: %v", err)
	}
	if len(h.listCalls) != 1 {
		t.Fatalf("kb.list calls = %d, want 1 (non-advancing offset must stop the walk)", len(h.listCalls))
	}
	if res.Scanned != 1 || res.Skipped != 1 {
		t.Errorf("scanned=%d skipped=%d, want 1/1", res.Scanned, res.Skipped)
	}
	if res.Truncated {
		t.Error("a stuck offset stops normally, not as truncation")
	}
}

// TestKbListChatsDeduplicatesAcrossPages simulates a non-snapshot ranking that repeats an entry on the next page.
// The duplicate is counted but not appended and cannot satisfy want; each ID is returned once.
func TestKbListChatsDeduplicatesAcrossPages(t *testing.T) {
	d1, _ := pagingRealChat(0, "dm")
	d2, _ := pagingRealChat(1, "dm")
	d3, _ := pagingRealChat(2, "dm")
	h := newPagingHub(t, nil)
	h.page = func(call int, _ wire.KBListParams) ([]wire.KBEntry, *int) {
		switch call {
		case 0:
			next := 2
			return []wire.KBEntry{d1, d2}, &next
		default:
			next := 4
			// d1 was already returned on page one and reappears after the ranking shifted.
			return []wire.KBEntry{d1, d3}, &next
		}
	}
	res, err := kbListChats(context.Background(), h, time.Time{}, 3, 0)
	if err != nil {
		t.Fatalf("kbListChats: %v", err)
	}
	if res.Duplicates != 1 {
		t.Errorf("duplicates = %d, want 1", res.Duplicates)
	}
	if res.Scanned != 4 {
		t.Errorf("scanned = %d, want 4 (duplicate still inspected)", res.Scanned)
	}
	got := map[string]int{}
	for _, c := range res.Chats {
		got[c.ID]++
	}
	if len(res.Chats) != 3 {
		t.Fatalf("selected %d chats, want 3 unique (the duplicate must not consume a slot)", len(res.Chats))
	}
	for id, n := range got {
		if n != 1 {
			t.Errorf("chat %s returned %d times, want 1", id, n)
		}
	}
	for _, wantID := range []string{d1.ID, d2.ID, d3.ID} {
		if got[wantID] != 1 {
			t.Errorf("want unique %s in %v", wantID, got)
		}
	}
}

// TestCollectAsOwnerReadsDuplicatedChatOnce runs the shifting-page scenario through collectAsOwner and asserts
// kb.day is called exactly once per unique chat and the duplicate does not displace a later chat.
func TestCollectAsOwnerReadsDuplicatedChatOnce(t *testing.T) {
	c1, day1 := pagingRealChat(0, "dm")
	c2, day2 := pagingRealChat(1, "dm")
	c3, day3 := pagingRealChat(2, "group")
	h := newPagingHub(t, nil)
	h.addOwnerDay(c1, day1, "dup-one")
	h.addOwnerDay(c2, day2, "dup-two")
	h.addOwnerDay(c3, day3, "dup-three")
	h.page = func(call int, _ wire.KBListParams) ([]wire.KBEntry, *int) {
		switch call {
		case 0:
			next := 2
			return []wire.KBEntry{c1, c2}, &next
		default:
			next := 4
			return []wire.KBEntry{c1, c3}, &next
		}
	}
	s := pagingState(h, 3)
	rep := &scanReport{Counts: map[string]int{}}
	lines, err := collectAsOwner(context.Background(), s, at("2026-06-01", 0), &watermarks{Chats: map[string]string{}}, false, rep)
	if err != nil {
		t.Fatalf("collectAsOwner: %v", err)
	}
	for id, want := range map[string]int{c1.ID: 1, c2.ID: 1, c3.ID: 1} {
		if n := dayCallCount(h, id); n != want {
			t.Errorf("kb.day for %s called %d times, want %d", id, n, want)
		}
	}
	if len(h.dayCalls) != 3 {
		t.Errorf("total kb.day calls = %d, want 3 unique chats", len(h.dayCalls))
	}
	joined := ""
	for _, l := range lines {
		joined += l.Text + "\n"
	}
	for _, m := range []string{"dup-one", "dup-two", "dup-three"} {
		if !strings.Contains(joined, m) {
			t.Errorf("missing unique chat line %q", m)
		}
	}
	if rep.Counts["chats_duplicate_page"] != 1 {
		t.Errorf("chats_duplicate_page = %d, want 1", rep.Counts["chats_duplicate_page"])
	}
}

// TestScrubberForSeesDmNamesPastCrowding checks the scrubber's chat list uses the paging fix: dm/group names
// survive a tracker-heavy head, rejected names keep the old group-scrubbing treatment under a bounded budget, and
// rejected entries are not selected as chats.
func TestScrubberForSeesDmNamesPastCrowding(t *testing.T) {
	h := newPagingHub(t, nil)
	const junkN = maxPeopleForScrubber + 20
	chats := make([]wire.KBEntry, 0, junkN+6)
	// An alpha tracker near the front is within the rejected-name budget and keeps the old group treatment.
	near := wire.KBEntry{Kind: "chats", ID: "synth-issue-near", Name: "SynthTrackerNear", Extra: "issue", Source: "github", Updated: at("2026-12-01", 0)}
	chats = append(chats, near)
	for i := 0; i < junkN; i++ {
		chats = append(chats, pagingJunkEntry(i))
	}
	// A tracker far past the rejected budget is inspected for crowding but not registered as a name.
	far := wire.KBEntry{Kind: "chats", ID: "synth-issue-far", Name: "SynthTrackerFar", Extra: "issue", Source: "github", Updated: at("2026-12-01", 0)}
	chats = append(chats, far)
	dm := wire.KBEntry{Kind: "chats", ID: "synth-dm-00", Name: "Synth Contact Dana", Extra: "dm", Source: "lark", Updated: at("2026-12-05", 10)}
	group := wire.KBEntry{Kind: "chats", ID: "synth-group-00", Name: "Synth Team Group", Extra: "group", Source: "lark", Updated: at("2026-12-05", 10)}
	chats = append(chats, dm, group)
	h.chats = chats

	listed, err := kbListChats(context.Background(), h, time.Time{}, maxPeopleForScrubber, maxOtherChatNamesForScrubber)
	if err != nil {
		t.Fatalf("kbListChats: %v", err)
	}
	if len(listed.Chats) != 2 {
		t.Fatalf("selected chats = %d, want exactly the dm and group", len(listed.Chats))
	}
	if len(listed.Rejected) != maxOtherChatNamesForScrubber {
		t.Errorf("retained rejected names = %d, want bounded %d", len(listed.Rejected), maxOtherChatNamesForScrubber)
	}
	if listed.Skipped != junkN+2 { // near + far + junkN numeric trackers
		t.Errorf("skipped = %d, want %d", listed.Skipped, junkN+2)
	}

	s := pagingState(h, 40)
	scrub := scrubberFor(context.Background(), s)
	out := scrub.Text("ask Synth Contact Dana in Synth Team Group now")
	for _, secret := range []string{"Synth Contact Dana", "Synth Team Group"} {
		if strings.Contains(out, secret) {
			t.Errorf("scrubber left the chat name %q in %q", secret, out)
		}
	}
	// Old treatment preserved: a top-ranked rejected tracker name is scrubbed as a group name.
	if kept := scrub.Text("see SynthTrackerNear here"); strings.Contains(kept, "SynthTrackerNear") {
		t.Errorf("top rejected name should keep being scrubbed (old group-list treatment), got %q", kept)
	}
	// The bounded budget drops far rejected names rather than registering thousands of titles.
	if kept := scrub.Text("see SynthTrackerFar here"); !strings.Contains(kept, "SynthTrackerFar") {
		t.Errorf("a beyond-budget rejected name is not registered and should stay verbatim, got %q", kept)
	}
}

// TestScrubberForScrubsUnknownKindNames is the SHOULD-1 regression: before the paging change every non-dm chat
// name (channels, mail, bots) was added to the group scrubber; the fix must keep that coverage.
func TestScrubberForScrubsUnknownKindNames(t *testing.T) {
	h := newPagingHub(t, nil)
	channel := wire.KBEntry{Kind: "chats", ID: "synth-channel-00", Name: "Synth Channel Relay", Extra: "channel", Source: "lark", Updated: at("2026-12-05", 10)}
	mail := wire.KBEntry{Kind: "chats", ID: "synth-mail-00", Name: "Synth Mailbox Digest", Extra: "mail", Source: "imap", Updated: at("2026-12-05", 10)}
	bot := wire.KBEntry{Kind: "chats", ID: "synth-bot-00", Name: "Synth Notice Bot", Extra: "bot", Source: "lark", Updated: at("2026-12-05", 10)}
	dm := wire.KBEntry{Kind: "chats", ID: "synth-dm-01", Name: "Synth Contact Dana", Extra: "dm", Source: "lark", Updated: at("2026-12-05", 10)}
	h.chats = []wire.KBEntry{channel, mail, bot, dm}

	s := pagingState(h, 40)
	scrub := scrubberFor(context.Background(), s)
	out := scrub.Text("post in Synth Channel Relay, read Synth Mailbox Digest, ask Synth Notice Bot, ping Synth Contact Dana")
	for _, secret := range []string{"Synth Channel Relay", "Synth Mailbox Digest", "Synth Notice Bot", "Synth Contact Dana"} {
		if strings.Contains(out, secret) {
			t.Errorf("unknown/dm chat name %q was not scrubbed: %q", secret, out)
		}
	}
}
