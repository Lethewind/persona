package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"
)

// The chat search index (#6282, 0511): pages and cursors written together, a rewritten transcript starting over, a
// search that wants every word in one message, at most n newest of each chat, newest first, with each chat's count.
func TestAssistantSearchIndex(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	t0 := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	row := func(seq int, role, body string) SearchItemRow {
		return SearchItemRow{Seq: seq, ItemID: fmt.Sprintf("i%d#0", seq), Role: role, TS: t0.Add(time.Duration(seq) * time.Minute), Body: body, Folded: body}
	}
	if err := d.PutSearchItems(ctx, "server", "trip", "h1", 4, []SearchItemRow{
		row(1, "user", "我想去青石巷 bluelane 看看"), row(2, "assistant", "紫藤茶馆 在巷口 bluelane"), row(4, "user", "bluelane again"),
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSearchItems(ctx, "server", "old", "", 1, []SearchItemRow{row(3, "assistant", "旧的 bluelane")}, false); err != nil {
		t.Fatal(err)
	}
	// written again (a page read twice): the same rows, not two of each
	if err := d.PutSearchItems(ctx, "server", "trip", "h1", 4, []SearchItemRow{row(4, "user", "bluelane again")}, false); err != nil {
		t.Fatal(err)
	}
	cursors, err := d.SearchCursors(ctx)
	if err != nil || len(cursors) != 2 {
		t.Fatalf("cursors %+v, %v", cursors, err)
	}
	for _, c := range cursors {
		if c.SessionID == "trip" && (c.History != "h1" || c.AfterSeq != 4) {
			t.Fatalf("trip cursor %+v", c)
		}
	}
	search := func(words []string, chats ...string) []string {
		t.Helper()
		machines := make([]string, len(chats))
		for i := range chats {
			machines[i] = "server"
		}
		rows, err := d.SearchAssistantItems(ctx, machines, chats, words, 2)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%s/%d of %d", r.SessionID, r.Seq, r.Hits))
		}
		return out
	}
	if got := fmt.Sprint(search([]string{"bluelane"}, "trip", "old")); got != "[trip/4 of 3 old/3 of 1 trip/2 of 3]" {
		t.Fatalf("bluelane: %s", got)
	}
	if got := fmt.Sprint(search([]string{"bluelane"}, "old")); got != "[old/3 of 1]" {
		t.Fatalf("only the chats asked for: %s", got)
	}
	if got := fmt.Sprint(search([]string{"紫藤", "bluelane"}, "trip")); got != "[trip/2 of 1]" {
		t.Fatalf("two words in one message: %s", got)
	}
	if got := search([]string{"紫藤", "看看"}, "trip"); got != nil {
		t.Fatalf("words from two messages: %v", got)
	}
	if got := search([]string{"bluelane"}); got != nil {
		t.Fatalf("no chats: %v", got)
	}

	// rewritten: the page starts the chat over
	if err := d.PutSearchItems(ctx, "server", "trip", "h2", 1, []SearchItemRow{row(1, "user", "重新开始")}, true); err != nil {
		t.Fatal(err)
	}
	if got := search([]string{"bluelane"}, "trip"); got != nil {
		t.Fatalf("after a reset: %v", got)
	}
	if err := d.DropSearchConversation(ctx, "server", "old"); err != nil {
		t.Fatal(err)
	}
	if got := search([]string{"bluelane"}, "old"); got != nil {
		t.Fatalf("after dropping: %v", got)
	}
	if err := d.PurgeSearch(ctx); err != nil {
		t.Fatal(err)
	}
	if cursors, _ := d.SearchCursors(ctx); len(cursors) != 0 {
		t.Fatalf("after purging: %+v", cursors)
	}

	// a reset (search-reindex, #6340): counted, and queued as an online staged rebuild that leaves the live index
	// serving searches until its stage swaps in
	if n, err := d.SearchReset(ctx); err != nil || n != 0 {
		t.Fatalf("resets before the first: %d, %v", n, err)
	}
	if err := d.PutSearchItems(ctx, "server", "trip", "h2", 1, []SearchItemRow{row(1, "user", "bluelane once more")}, false); err != nil {
		t.Fatal(err)
	}
	for want := int64(1); want <= 2; want++ {
		if err := d.ResetSearch(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := d.SearchReset(ctx); err != nil || n != want {
			t.Fatalf("resets %d (%v), want %d", n, err, want)
		}
	}
	if got := search([]string{"bluelane"}, "trip"); len(got) != 1 || got[0] != "trip/1 of 1" {
		t.Fatalf("reset emptied the live index: %v", got)
	}
	if cursors, _ := d.SearchCursors(ctx); len(cursors) != 1 || cursors[0].SessionID != "trip" {
		t.Fatalf("live cursors after a reset: %+v", cursors)
	}
	rb, ok, err := d.SearchRebuildState(ctx)
	if err != nil || !ok || rb.TargetReset != 2 || rb.Generation != "reset-2" {
		t.Fatalf("rebuild state after resets: %+v ok=%v err=%v", rb, ok, err)
	}
	if err := d.PurgeSearch(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.SearchRebuildState(ctx); ok {
		t.Fatal("purge left a rebuild state")
	}
	if n, _ := d.SearchReset(ctx); n != 2 {
		t.Fatalf("a purge counted as a reset: %d", n)
	}
}

// 0513 (#7072) empties the index built before replies were kept without Markdown, and counts a reset as
// `assistant search-reindex` does, so a running manager reads every conversation again; over a database with no index
// it writes nothing (a new manager's own database stays empty until the move fills it).
func TestAssistantSearchPlainMigrationEmptiesTheIndex(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	sql, err := fs.ReadFile(migrations, "migrations/manager/0513_assistant_search_plain.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	if n, err := d.SearchReset(ctx); err != nil || n != 0 {
		t.Fatalf("no index, yet resets %d, %v", n, err)
	}
	row := SearchItemRow{Seq: 1, ItemID: "i1#0", Role: "assistant", TS: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC), Body: "**粗**", Folded: "**粗**"}
	if err := d.PutSearchItems(ctx, "server", "trip", "h1", 1, []SearchItemRow{row}, false); err != nil {
		t.Fatal(err)
	}
	before, err := d.SearchReset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	cursors, err := d.SearchCursors(ctx)
	if err != nil || len(cursors) != 0 {
		t.Fatalf("cursors %+v, %v", cursors, err)
	}
	if hits, err := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"粗"}, 5); err != nil || len(hits) != 0 {
		t.Fatalf("hits %+v, %v", hits, err)
	}
	if n, err := d.SearchReset(ctx); err != nil || n != before+1 {
		t.Fatalf("resets %d (before %d), %v", n, before, err)
	}
}

// 0514 (#7195) rewinds each conversation whose indexed replies may still hold markup to just before the first of them,
// so a manager reads it again from there; the user's words, other conversations and the rows themselves stay, the
// resets' count does not move, and over a database with no index it writes nothing.
func TestAssistantSearchStrongMigrationRewindsOnlyWhatMayChange(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	sql, err := fs.ReadFile(migrations, "migrations/manager/0514_assistant_search_strong.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	if cursors, err := d.SearchCursors(ctx); err != nil || len(cursors) != 0 {
		t.Fatalf("no index, yet cursors %+v, %v", cursors, err)
	}
	at := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	row := func(seq int, role, body string) SearchItemRow {
		return SearchItemRow{Seq: seq, ItemID: fmt.Sprintf("i%d#0", seq), Role: role, TS: at, Body: body, Folded: body}
	}
	put := func(session string, after int, rows ...SearchItemRow) {
		t.Helper()
		if err := d.PutSearchItems(ctx, "server", session, "h1", after, rows, false); err != nil {
			t.Fatal(err)
		}
	}
	put("bold", 20, row(3, "user", "**不是** Markdown"), row(5, "assistant", "没有标记"), row(8, "assistant", "**先跑 go vet 再提交**"), row(12, "assistant", "a_b"))
	put("plain", 9, row(2, "user", "*星*"), row(4, "assistant", "没有标记"))
	put("first", 3, row(1, "assistant", "[文档]"))
	put("behind", 6, row(7, "assistant", "~~旧~~")) // its cursor is already before the row: left as it is
	before, err := d.SearchReset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // once is enough: a second run changes nothing
		if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	cursors, err := d.SearchCursors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, c := range cursors {
		got[c.SessionID] = c.AfterSeq
	}
	if want := map[string]int{"bold": 7, "plain": 9, "first": 0, "behind": 6}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("cursors %v, want %v", got, want)
	}
	if hits, err := d.SearchAssistantItems(ctx, []string{"server", "server"}, []string{"bold", "plain"}, []string{"没有标记"}, 5); err != nil || len(hits) != 2 {
		t.Fatalf("rows went: %+v, %v", hits, err)
	}
	if n, err := d.SearchReset(ctx); err != nil || n != before {
		t.Fatalf("resets %d (before %d), %v", n, before, err)
	}
}

// Incremental indexing keeps row checksums and the rolling prefix hash, prunes only the diverged tail, and swaps a
// staged full rebuild into the live generation atomically while deleting conversations from both generations.
func TestAssistantSearchIncrementalAndStagedRebuild(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	at := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	chain := ""
	mk := func(seq int, word string) SearchItemRow {
		r := SearchItemRow{Seq: seq, ItemID: fmt.Sprintf("i%d#0", seq), Role: "user", TS: at.Add(time.Duration(seq) * time.Minute),
			Body: fmt.Sprintf("%s %d", word, seq), Folded: fmt.Sprintf("%s %d", word, seq)}
		r.Checksum = SearchRowChecksum(r.Seq, r.ItemID, r.Role, r.Body, r.Folded)
		chain = SearchPrefixHash(chain, r.Checksum)
		r.PrefixHash = chain
		return r
	}
	// The Go checksum formulas match the SQL migration backfill expression byte for byte.
	var sqlChecksum, sqlPrefix string
	if err := d.pool.QueryRow(ctx, `SELECT encode(sha256(convert_to($1::text || chr(31) || $2 || chr(31) || $3 || chr(31) || $4 || chr(31) || $5, 'UTF8')), 'hex')`,
		"1", "i1#0", "user", "alpha 1", "alpha 1").Scan(&sqlChecksum); err != nil {
		t.Fatal(err)
	}
	if goChecksum := SearchRowChecksum(1, "i1#0", "user", "alpha 1", "alpha 1"); sqlChecksum != goChecksum {
		t.Fatalf("SQL checksum %s != Go %s", sqlChecksum, goChecksum)
	}
	if err := d.pool.QueryRow(ctx, `SELECT encode(sha256(convert_to($1 || chr(31) || $2, 'UTF8')), 'hex')`, "prev", sqlChecksum).Scan(&sqlPrefix); err != nil {
		t.Fatal(err)
	}
	if goPrefix := SearchPrefixHash("prev", sqlChecksum); sqlPrefix != goPrefix {
		t.Fatalf("SQL prefix %s != Go %s", sqlPrefix, goPrefix)
	}

	var rows []SearchItemRow
	for seq := 1; seq <= 5; seq++ {
		rows = append(rows, mk(seq, "alpha"))
	}
	if err := d.PutSearchPage(ctx, "server", "trip", "h1", 5, chain, rows); err != nil {
		t.Fatal(err)
	}
	got, err := d.SearchIndexRowsAfter(ctx, "server", "trip", -1, "", 10)
	if err != nil || len(got) != 5 {
		t.Fatalf("rows after: %+v %v", got, err)
	}
	if got[4].Checksum == "" || got[4].PrefixHash != chain {
		t.Fatalf("stored fingerprints: %+v", got[4])
	}
	if got[0].Checksum != SearchRowChecksum(1, "i1#0", "user", "alpha 1", "alpha 1") {
		t.Fatalf("stored checksum mismatch: %+v", got[0])
	}
	// The last row at or before a seq, of this conversation and generation only.
	if r, ok, err := d.SearchLastRowThrough(ctx, false, "server", "trip", 3); err != nil || !ok || r.Seq != 3 || r.ItemID != "i3#0" || r.PrefixHash != got[2].PrefixHash {
		t.Fatalf("last row through 3: %+v %v %v", r, ok, err)
	}
	if r, ok, err := d.SearchLastRowThrough(ctx, false, "server", "trip", 99); err != nil || !ok || r.Seq != 5 {
		t.Fatalf("last row through 99: %+v %v %v", r, ok, err)
	}
	for _, none := range []struct {
		staging bool
		session string
		seq     int
	}{{false, "trip", 0}, {true, "trip", 3}, {false, "other", 3}} {
		if r, ok, err := d.SearchLastRowThrough(ctx, none.staging, "server", none.session, none.seq); err != nil || ok {
			t.Fatalf("last row of %+v: %+v %v %v", none, r, ok, err)
		}
	}
	// Tail revision: prune seq >= 4, keep the verified prefix and its prefix hash.
	if err := d.PruneSearchTail(ctx, "server", "trip", "h2", 4, got[2].PrefixHash); err != nil {
		t.Fatal(err)
	}
	cursors, err := d.SearchCursors(ctx)
	if err != nil || len(cursors) != 1 || cursors[0].History != "h2" || cursors[0].AfterSeq != 3 || cursors[0].PrefixHash != got[2].PrefixHash {
		t.Fatalf("cursor after prune: %+v %v", cursors, err)
	}
	remaining, _ := d.SearchIndexRowsAfter(ctx, "server", "trip", -1, "", 10)
	if len(remaining) != 3 || remaining[2].Seq != 3 {
		t.Fatalf("rows after prune: %+v", remaining)
	}
	// Resume forward from divergeSeq-1 with the new tail.
	chain = remaining[2].PrefixHash
	r4 := mk(4, "beta")
	if err := d.PutSearchPage(ctx, "server", "trip", "h2", 4, chain, []SearchItemRow{r4}); err != nil {
		t.Fatal(err)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"beta"}, 5); len(hits) != 1 || hits[0].Seq != 4 {
		t.Fatalf("new tail hit: %+v", hits)
	}

	// Staged rebuild: the live generation keeps serving while the stage builds; deletion removes both; swap replaces
	// the live generation in one transaction.
	if err := d.PutSearchPage(ctx, "server", "gone", "h1", 1, chain, []SearchItemRow{{Seq: 1, ItemID: "g1", Role: "user", Body: "gamma", Folded: "gamma"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSearchPage(ctx, "server", "offline", "h1", 1, "offlineprefix", []SearchItemRow{{Seq: 1, ItemID: "o1", Role: "user", Body: "omega offline", Folded: "omega offline"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSearchPage(ctx, "server", "partial", "h1", 2, "partialprefix", []SearchItemRow{
		{Seq: 1, ItemID: "p1", Role: "user", Body: "oldpartial one", Folded: "oldpartial one"},
		{Seq: 2, ItemID: "p2", Role: "user", Body: "oldpartial two", Folded: "oldpartial two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.ResetSearch(ctx); err != nil { // create rebuild request (increments reset count)
		t.Fatal(err)
	}
	rb, ok, err := d.SearchRebuildState(ctx)
	if err != nil || !ok || rb.TargetReset != 1 || rb.Generation != "reset-1" {
		t.Fatalf("rebuild state %+v ok=%v err=%v", rb, ok, err)
	}
	if err := d.PutSearchStagePage(ctx, rb.Generation, "server", "trip", "h3", 1, "stageprefix", []SearchItemRow{{Seq: 1, ItemID: "s1", Role: "user", Body: "delta", Folded: "delta", Checksum: SearchRowChecksum(1, "s1", "user", "delta", "delta"), PrefixHash: "stageprefix"}}); err != nil {
		t.Fatal(err)
	}
	// A partial stage read of a conversation that is not caught up must not replace its complete live generation.
	if err := d.PutSearchStagePage(ctx, rb.Generation, "server", "partial", "h2", 1, "newpartialprefix", []SearchItemRow{{Seq: 1, ItemID: "np1", Role: "user", Body: "partialnew", Folded: "partialnew"}}); err != nil {
		t.Fatal(err)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"delta"}, 5); len(hits) != 0 {
		t.Fatalf("staged row visible before swap: %+v", hits)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"beta"}, 5); len(hits) != 1 {
		t.Fatalf("live row lost during rebuild: %+v", hits)
	}
	if err := d.PutSearchStagePage(ctx, rb.Generation, "server", "gone", "h1", 1, "goneStage", []SearchItemRow{{Seq: 1, ItemID: "gs1", Role: "user", Body: "gamma", Folded: "gamma"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.DropSearchConversation(ctx, "server", "gone"); err != nil {
		t.Fatal(err)
	}
	if rows, _ := d.SearchStageIndexRowsAfter(ctx, "server", "gone", -1, "", 10); len(rows) != 0 {
		t.Fatalf("deletion left staged rows: %+v", rows)
	}
	if rows, _ := d.SearchIndexRowsAfter(ctx, "server", "gone", -1, "", 10); len(rows) != 0 {
		t.Fatalf("deletion left live rows: %+v", rows)
	}
	// Complete the stage with a caught-up cursor, then swap atomically.
	if err := d.PutSearchStagePage(ctx, rb.Generation, "server", "trip", "h3", 2, "stageprefix2", nil); err != nil {
		t.Fatal(err)
	}
	// A staged conversation deleted in the ledger must not be resurrected by the swap.
	if err := d.PutConversationDeletion(ctx, "server", "gone", []byte(`{"machine":"server","id":"gone","at":"2026-11-14T09:00:00Z"}`)); err != nil {
		t.Fatal(err)
	}
	caught := []SearchConversationKey{{MachineID: "server", SessionID: "trip"}}
	// A swap for a stale generation or reset count is refused without publishing the stage or clearing the record.
	if err := d.SwapSearchStage(ctx, rb.Generation, rb.TargetReset+1, caught); !errors.Is(err, ErrSearchRebuildStale) {
		t.Fatalf("stale swap error = %v, want ErrSearchRebuildStale", err)
	}
	if cur, ok, _ := d.SearchRebuildState(ctx); !ok || cur != rb {
		t.Fatalf("stale swap changed rebuild state: %+v ok=%v", cur, ok)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"beta"}, 5); len(hits) != 1 {
		t.Fatalf("stale swap disturbed the live generation: %+v", hits)
	}
	if err := d.SwapSearchStage(ctx, rb.Generation, rb.TargetReset, caught); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.SearchRebuildState(ctx); ok {
		t.Fatal("swap left rebuild state")
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"delta"}, 5); len(hits) != 1 {
		t.Fatalf("staged generation not live after swap: %+v", hits)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"beta"}, 5); len(hits) != 0 {
		t.Fatalf("old live row survived swap: %+v", hits)
	}
	if rows, _ := d.SearchStageIndexRowsAfter(ctx, "server", "trip", -1, "", 10); len(rows) != 0 {
		t.Fatalf("stage not cleared by swap: %+v", rows)
	}
	// The live conversation that was absent from the staged rebuild was carried over instead of wiped.
	if rows, _ := d.SearchIndexRowsAfter(ctx, "server", "offline", -1, "", 10); len(rows) != 1 || rows[0].Body != "omega offline" {
		t.Fatalf("live conversation absent from the stage was lost by swap: %+v", rows)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"offline"}, []string{"omega"}, 5); len(hits) != 1 {
		t.Fatalf("preserved live conversation not searchable after swap: %+v", hits)
	}
	// The partially staged, non-caught-up conversation lost its partial stage and kept its complete live rows.
	if rows, _ := d.SearchIndexRowsAfter(ctx, "server", "partial", -1, "", 10); len(rows) != 2 || rows[0].Body != "oldpartial one" || rows[1].Body != "oldpartial two" {
		t.Fatalf("partial stage replaced the complete live generation: %+v", rows)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"partial"}, []string{"partialnew"}, 5); len(hits) != 0 {
		t.Fatalf("partial staged row became live after swap: %+v", hits)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"partial"}, []string{"oldpartial"}, 5); len(hits) != 2 {
		t.Fatalf("preserved complete live rows not searchable after swap: %+v", hits)
	}

	// A second reset creates a newer generation; a swap attempted for the first is stale and leaves the new
	// generation's stage and record untouched, then the new generation swaps normally.
	if err := d.ResetSearch(ctx); err != nil {
		t.Fatal(err)
	}
	rb2, ok, err := d.SearchRebuildState(ctx)
	if err != nil || !ok || rb2.TargetReset != 2 || rb2.Generation != "reset-2" {
		t.Fatalf("second rebuild state %+v ok=%v err=%v", rb2, ok, err)
	}
	if err := d.PutSearchStagePage(ctx, rb2.Generation, "server", "trip", "h4", 1, "epsilonprefix", []SearchItemRow{{Seq: 1, ItemID: "e1", Role: "user", Body: "epsilon", Folded: "epsilon", Checksum: SearchRowChecksum(1, "e1", "user", "epsilon", "epsilon"), PrefixHash: "epsilonprefix"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.SwapSearchStage(ctx, rb.Generation, rb.TargetReset, caught); !errors.Is(err, ErrSearchRebuildStale) {
		t.Fatalf("old-generation swap error = %v, want ErrSearchRebuildStale", err)
	}
	if cur, ok, _ := d.SearchRebuildState(ctx); !ok || cur != rb2 {
		t.Fatalf("old-generation swap cleared the newer rebuild record: %+v ok=%v", cur, ok)
	}
	if rows, _ := d.SearchStageIndexRowsAfter(ctx, "server", "trip", -1, "", 10); len(rows) != 1 || rows[0].Body != "epsilon" {
		t.Fatalf("old-generation swap touched the newer stage: %+v", rows)
	}
	if err := d.SwapSearchStage(ctx, rb2.Generation, rb2.TargetReset, caught); err != nil {
		t.Fatal(err)
	}
	if hits, _ := d.SearchAssistantItems(ctx, []string{"server"}, []string{"trip"}, []string{"epsilon"}, 5); len(hits) != 1 {
		t.Fatalf("new generation not live after swap: %+v", hits)
	}
}

// The Go runtime self-heal computes each cursor's prefix hash from the last indexed row at or before its after_seq
// (0514 could rewind after_seq while keeping later rows), including the empty prefix before any row. It needs no
// rewrite of existing data in a migration.
func TestAssistantSearchCursorPrefixSelfHeal(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	at := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	mk := func(seq int, word string, prev string) (SearchItemRow, string) {
		r := SearchItemRow{Seq: seq, ItemID: fmt.Sprintf("i%d#0", seq), Role: "user", TS: at, Body: fmt.Sprintf("%s %d", word, seq), Folded: fmt.Sprintf("%s %d", word, seq)}
		r.Checksum = SearchRowChecksum(r.Seq, r.ItemID, r.Role, r.Body, r.Folded)
		r.PrefixHash = SearchPrefixHash(prev, r.Checksum)
		return r, r.PrefixHash
	}
	chain := ""
	var rows []SearchItemRow
	var prefixes []string
	for seq := 1; seq <= 3; seq++ {
		r, next := mk(seq, "rewound", chain)
		rows = append(rows, r)
		prefixes = append(prefixes, next)
		chain = next
	}
	if err := d.PutSearchPage(ctx, "server", "rewound", "h1", 3, chain, rows); err != nil {
		t.Fatal(err)
	}
	// Simulate the stale stored hash after a 0514-style rewind: after_seq=2 but prefix_hash from row 3.
	if _, err := d.pool.Exec(ctx, `UPDATE assistant_search_cursors SET after_seq = 2, prefix_hash = $1 WHERE machine_id = 'server' AND session_id = 'rewound'`, prefixes[2]); err != nil {
		t.Fatal(err)
	}
	// A cursor rewound before every indexed row must report the empty prefix.
	emptyRow, emptyChain := mk(4, "later", "")
	if err := d.PutSearchPage(ctx, "server", "beforerows", "h1", 1, emptyChain, []SearchItemRow{emptyRow}); err != nil {
		t.Fatal(err)
	}
	// The staged generation self-heals the same way.
	if err := d.BeginSearchRebuild(ctx, "selfheal", 1); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSearchStagePage(ctx, "selfheal", "server", "staged", "h1", 3, chain, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE assistant_search_stage_cursors SET after_seq = 2, prefix_hash = $1 WHERE machine_id = 'server' AND session_id = 'staged'`, prefixes[2]); err != nil {
		t.Fatal(err)
	}
	cursors, err := d.SearchCursors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]SearchCursorRow{}
	for _, c := range cursors {
		got[c.SessionID] = c
	}
	if c := got["rewound"]; c.AfterSeq != 2 || c.PrefixHash != prefixes[1] {
		t.Fatalf("rewound cursor after self-heal %+v, want prefix %s", c, prefixes[1])
	}
	if c := got["beforerows"]; c.AfterSeq != 1 || c.PrefixHash != "" {
		t.Fatalf("cursor before rows after self-heal %+v, want empty prefix", c)
	}
	stage, err := d.SearchStageCursors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stage) != 1 || stage[0].SessionID != "staged" || stage[0].AfterSeq != 2 || stage[0].PrefixHash != prefixes[1] {
		t.Fatalf("staged cursor after self-heal %+v, want prefix %s", stage, prefixes[1])
	}
}

func TestSearchAssistantItemsAny(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	mk := func(seq int, role, body string) SearchItemRow {
		return SearchItemRow{Seq: seq, ItemID: fmt.Sprintf("m%d#0", seq), Role: role, TS: t0.Add(time.Duration(seq) * time.Minute), Body: body, Folded: body}
	}
	// chat-both has one older message matching 2 terms and one newer message matching 1 term;
	// SearchAssistantItemsAny must rank the 2-term hit ahead of the newer 1-term hit.
	if err := d.PutSearchItems(ctx, "server", "chat-both", "h1", 2, []SearchItemRow{
		mk(1, "user", "fallback provider degradation chain"),
		mk(2, "assistant", "routine provider status"),
	}, false); err != nil {
		t.Fatal(err)
	}
	// chat-cjk matches CJK bigrams split across wording ("可信披露的协议").
	if err := d.PutSearchItems(ctx, "server", "chat-cjk", "h1", 1, []SearchItemRow{
		mk(1, "user", "讨论可信披露的协议与边界"),
	}, false); err != nil {
		t.Fatal(err)
	}
	// chat-other matches only 1 term.
	if err := d.PutSearchItems(ctx, "server", "chat-other", "h1", 1, []SearchItemRow{
		mk(1, "assistant", "only provider mentioned here"),
	}, false); err != nil {
		t.Fatal(err)
	}

	// Strict AND fails on "fallback" + "provider" for chat-other, and fails on "可信披露协议" for chat-cjk,
	// whereas SearchAssistantItemsAny recalls and ranks by distinct term count DESC.
	rows, err := d.SearchAssistantItemsAny(ctx,
		[]string{"server", "server", "server"},
		[]string{"chat-both", "chat-other", "chat-cjk"},
		[]string{"fallback", "provider", "fallback", ""},
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("SearchAssistantItemsAny len = %d, want 2: %+v", len(rows), rows)
	}
	if rows[0].SessionID != "chat-both" || rows[0].Seq != 1 || rows[0].Hits != 2 {
		t.Fatalf("top hit = %+v, want chat-both seq=1 hits=2", rows[0])
	}
	if rows[1].SessionID != "chat-other" || rows[1].Seq != 1 {
		t.Fatalf("second hit = %+v, want chat-other seq=1", rows[1])
	}

	// CJK bigram recall finds "可信披露的协议" when searching non-overlapping bigrams.
	cjkRows, err := d.SearchAssistantItemsAny(ctx,
		[]string{"server", "server"},
		[]string{"chat-both", "chat-cjk"},
		[]string{"可信", "披露", "协议"},
		1,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(cjkRows) != 1 || cjkRows[0].SessionID != "chat-cjk" {
		t.Fatalf("CJK OR recall = %+v, want chat-cjk", cjkRows)
	}

	// Edge guards: empty inputs or non-positive perConversation return nil without error.
	if got, err := d.SearchAssistantItemsAny(ctx, []string{"server"}, []string{"chat-both"}, []string{""}, 1); err != nil || len(got) != 0 {
		t.Fatalf("empty terms = (%+v, %v), want nil, nil", got, err)
	}
	if got, err := d.SearchAssistantItemsAny(ctx, []string{"server"}, []string{"chat-both"}, []string{"fallback"}, 0); err != nil || len(got) != 0 {
		t.Fatalf("perConversation=0 = (%+v, %v), want nil, nil", got, err)
	}
}
