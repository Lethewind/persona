package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestUpdateMessageReactionsInPlaceIdempotentAndPreservesBody(t *testing.T) {
	e := testEngine(t, nil)
	ctx := context.Background()
	tz := time.UTC
	e.Store.zone = tz
	e.Selection = func() *Selection { sel := Defaults(); return &sel }

	sc := SourceChat{ID: "chat-group-1", Name: "Alice, Bob, Carol", Kind: "group"}
	chatID := ChatID("chat", sc.ID)
	nowDay := time.Now().In(tz)
	t1 := time.Date(nowDay.Year(), nowDay.Month(), nowDay.Day(), 12, 38, 3, 0, tz)
	t2 := time.Date(nowDay.Year(), nowDay.Month(), nowDay.Day(), 12, 54, 45, 0, tz)
	t3 := time.Date(nowDay.Year(), nowDay.Month(), nowDay.Day(), 12, 57, 58, 0, tz)
	dayStr := t1.Format("2006-01-02")

	src := &bytesDownloadSource{
		named: "chat",
		blobs: map[string][]byte{"img/m1": []byte("\x89PNG\r\n\x1a\nfake-png-payload")},
	}

	// Initial ingest: multiline message with attachment + @me message + my confirmation target message.
	n, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{ID: "m1", SenderID: "me", SenderName: "Me", Mine: true, Type: "IMAGE", Text: "Status dashboard link\nhttps://dashboard.example.com/status", Media: []string{"img/m1"}, At: t1},
		{ID: "m2", SenderID: "u-alice", SenderName: "Alice", Mine: false, Mentioned: true, Type: "TEXT", Text: "@Me Can the locale partition distinguish regional sub-locales?", At: t2},
		{ID: "m3", SenderID: "me", SenderName: "Me", Mine: true, Type: "TEXT", Text: "@Alice Yes, the locale_code column separates each regional sub-locale.", At: t3},
	})
	if err != nil || n != 3 {
		t.Fatalf("initial ingest: n=%d err=%v", n, err)
	}

	// Simulate chat already summarized up to t3+1m with Pending=0.
	c, ok := e.Store.Chat(chatID)
	if !ok {
		t.Fatalf("Chat(%s) missing", chatID)
	}
	c.Pending = 0
	c.CoveredUntil = t3.Add(time.Minute)
	if err := e.Store.PutChat(c); err != nil {
		t.Fatalf("PutChat: %v", err)
	}

	// Confirm attachment link exists on m1 before reaction update.
	dayPath := e.Store.path(KindChat, chatID, "messages", dayStr+".md")
	origRaw, err := os.ReadFile(dayPath)
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if !strings.Contains(string(origRaw), "attachments/") {
		t.Fatalf("expected attachment link on m1 in:\n%s", string(origRaw))
	}

	// 1. Post-archive reaction update arrives for m1 (multiline+attachment) and m3 (single-line) in one batch.
	// Note that m1's re-emitted Text omits the local Hub attachment link — Hub must preserve it!
	// Also test batch deduplication for m3 (two entries in one batch, latest wins) and an unknown ID ignored safely.
	n2, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m1", Mine: true, At: t1,
			Text:             "Status dashboard link\n[Reactions] Alice: THUMBSUP(Like)",
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
			ReactionsUpdated: true,
		},
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes\n[Reactions] Alice: OK",
			ReactionsUpdated: true,
		},
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes, the locale_code column separates each regional sub-locale.\n[Reactions] Alice: Get(Got it)",
			Reactions:        []history.SourceReaction{{Key: "Get", Label: "Got it", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}}},
			ReactionsUpdated: true,
		},
		{
			ID: "m-unknown", Mine: false, At: t3,
			ReactionsUpdated: true,
		},
	})
	if err != nil || n2 != 0 {
		t.Fatalf("reaction update ingest: n=%d err=%v", n2, err)
	}

	raw1, err := os.ReadFile(dayPath)
	if err != nil {
		t.Fatalf("read day file after insert: %v", err)
	}
	md1 := string(raw1)
	if !strings.Contains(md1, "attachments/") {
		t.Fatalf("attachment link was lost on reaction update:\n%s", md1)
	}
	if !strings.Contains(md1, "https://dashboard.example.com/status") {
		t.Fatalf("multiline body row was lost on reaction update:\n%s", md1)
	}
	if !strings.Contains(md1, "  [Reactions] Alice: THUMBSUP(Like)\n") {
		t.Fatalf("m1 reaction line missing:\n%s", md1)
	}
	if !strings.Contains(md1, "- 12:57 我: @Alice Yes, the locale_code column separates each regional sub-locale.\n  [Reactions] Alice: Get(Got it)\n") { // i18n-ignore: archive data
		t.Fatalf("m3 reaction line missing:\n%s", md1)
	}
	if strings.Count(md1, "- 12:57 ") != 1 || strings.Count(md1, "- 12:38 ") != 1 {
		t.Fatalf("messages duplicated:\n%s", md1)
	}

	// Verify Pending bumped by 2 and CoveredUntil reopened to <= t1.
	c1, ok := e.Store.Chat(chatID)
	if !ok {
		t.Fatalf("Chat after insert missing")
	}
	if c1.Pending != 2 {
		t.Fatalf("Pending = %d, want 2", c1.Pending)
	}
	if c1.CoveredUntil.After(t1.Truncate(time.Minute)) {
		t.Fatalf("CoveredUntil = %v, want <= %v", c1.CoveredUntil, t1.Truncate(time.Minute))
	}

	// Verify DayWithIdentity still resolves all 3 message IDs unambiguously.
	_, _, _, ident, err := e.DayWithIdentity(chatID, dayStr)
	if err != nil {
		t.Fatalf("DayWithIdentity: %v", err)
	}
	seenRefs := map[string]bool{}
	for _, mi := range ident.Messages {
		if mi.Ambiguous {
			t.Fatalf("unexpected ambiguous identity: %+v", mi)
		}
		seenRefs[mi.Ref] = true
	}
	for _, want := range []string{"m1", "m2", "m3"} {
		if !seenRefs[want] {
			t.Fatalf("DayWithIdentity missing %q after reaction update: %+v", want, ident.Messages)
		}
	}

	// Verify retention ledger keys match the updated day lines.
	ledger, hasLedger, err := e.Store.readLedger(chatID)
	if err != nil {
		t.Fatalf("readLedger: %v", err)
	}
	if !hasLedger {
		t.Fatalf("expected retention ledger to exist when selection is active")
	}
	_, _, dlines := dayLines(md1)
	for _, dl := range dlines {
		if dl.key != "" && strings.Contains(dl.text, "[Reactions]") {
			if _, ok := ledger.Lines[dayStr][dl.key]; !ok {
				t.Fatalf("retention ledger missing updated line key for %q (ledger=%+v)", dl.text, ledger.Lines[dayStr])
			}
		}
	}

	// 2. Idempotent replay of identical reactions -> ZERO writes and ZERO Pending bump.
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes\n[Reactions] Alice: Get(Got it)",
			ReactionsUpdated: true,
		},
	})
	if err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	cReplay, _ := e.Store.Chat(chatID)
	if cReplay.Pending != 2 {
		t.Fatalf("idempotent replay bumped Pending to %d, want 2", cReplay.Pending)
	}

	// 3. Second reaction added on m3 (Get + OK) -> replaces line in place (no duplicate reaction lines).
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes\n[Reactions] Alice: Get(Got it), OK",
			ReactionsUpdated: true,
		},
	})
	if err != nil {
		t.Fatalf("second reaction update: %v", err)
	}
	raw2, _ := os.ReadFile(dayPath)
	md2 := string(raw2)
	if strings.Count(md2, "[Reactions]") != 2 {
		t.Fatalf("expected exactly 2 reaction lines total (m1 + m3), got:\n%s", md2)
	}
	if !strings.Contains(md2, "- 12:57 我: @Alice Yes, the locale_code column separates each regional sub-locale.\n  [Reactions] Alice: Get(Got it), OK\n") { // i18n-ignore: archive data
		t.Fatalf("m3 updated reaction line missing:\n%s", md2)
	}

	// 4. All reactions cancelled on m3 -> removes continuation line cleanly.
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes",
			Reactions:        nil,
			ReactionsUpdated: true,
		},
	})
	if err != nil {
		t.Fatalf("cancel reaction update: %v", err)
	}
	raw3, _ := os.ReadFile(dayPath)
	md3 := string(raw3)
	if strings.Count(md3, "[Reactions]") != 1 {
		t.Fatalf("expected m3 reaction line removed (only m1 left), got:\n%s", md3)
	}
	if strings.Contains(md3, "Get(Got it)") {
		t.Fatalf("cancelled reaction still present:\n%s", md3)
	}

	// 5. Fallback formatting from structured Reactions when Text omits a reaction line (and without ReactionsUpdated).
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text: "@Alice Yes",
			Reactions: []history.SourceReaction{
				{Key: "Get", Label: "Got it", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}},
				{Key: "OK", Label: "OK", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-alice", UserName: "Alice"}}},
			},
		},
	})
	if err != nil {
		t.Fatalf("structured fallback reaction update: %v", err)
	}
	raw4, _ := os.ReadFile(dayPath)
	if !strings.Contains(string(raw4), "  [Reactions] Alice: Get(Got it), OK\n") {
		t.Fatalf("structured fallback formatting failed:\n%s", string(raw4))
	}

	// 6. Legacy Chinese "[表情回复] " prefix interoperability: updating to/from legacy prefix never duplicates rows.
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes\n[表情回复] Alice: THUMBSUP(赞)", // i18n-ignore: archive data
			ReactionsUpdated: true,
		},
	})
	if err != nil {
		t.Fatalf("legacy Chinese prefix update: %v", err)
	}
	raw5, _ := os.ReadFile(dayPath)
	md5 := string(raw5)
	if strings.Count(md5, "[Reactions]") != 1 || strings.Count(md5, "[表情回复]") != 1 { // i18n-ignore: archive data
		t.Fatalf("expected m1=[Reactions] and m3=[表情回复] with no duplicates, got:\n%s", md5)
	}
	// Switching back to English [Reactions] replaces the legacy [表情回复] row cleanly.
	_, err = e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "m3", Mine: true, At: t3,
			Text:             "@Alice Yes\n[Reactions] Alice: DONE",
			ReactionsUpdated: true,
		},
	})
	if err != nil {
		t.Fatalf("switch back from legacy prefix: %v", err)
	}
	raw6, _ := os.ReadFile(dayPath)
	md6 := string(raw6)
	if strings.Contains(md6, "[表情回复]") || !strings.Contains(md6, "  [Reactions] Alice: DONE\n") { // i18n-ignore: archive data
		t.Fatalf("expected legacy prefix replaced cleanly, got:\n%s", md6)
	}
}

func TestInitialIngestStructuredReactionsAndFallbackFormatting(t *testing.T) {
	e := testEngine(t, nil)
	ctx := context.Background()
	tz := time.UTC
	e.Store.zone = tz

	sc := SourceChat{ID: "chat-direct-1", Name: "Bob", Kind: "dm"}
	chatID := ChatID("im", sc.ID)
	t1 := time.Now().UTC().Truncate(time.Minute)
	dayStr := t1.Format("2006-01-02")
	src := named("im")

	// Initial ingest with structured Reactions only (no explicit reaction line in Text).
	n, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "dm-1", SenderID: "me", SenderName: "Me", Mine: true, Type: "TEXT",
			Text: "Ready to ship the release candidate?",
			At:   t1,
			Reactions: []history.SourceReaction{
				{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-bob", UserName: "Bob"}}},
			},
		},
	})
	if err != nil || n != 1 {
		t.Fatalf("initial ingest: n=%d err=%v", n, err)
	}

	dayPath := e.Store.path(KindChat, chatID, "messages", dayStr+".md")
	raw, err := os.ReadFile(dayPath)
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if !strings.Contains(string(raw), "  [Reactions] Bob: THUMBSUP(Like)\n") {
		t.Fatalf("initial structured reactions missing:\n%s", string(raw))
	}

	// Replaying the same message with the same structured Reactions must be a no-op.
	cBefore, _ := e.Store.Chat(chatID)
	if _, err := e.Ingest(ctx, src, sc, []SourceMessage{
		{
			ID: "dm-1", SenderID: "me", SenderName: "Me", Mine: true, Type: "TEXT",
			Text: "Ready to ship the release candidate?",
			At:   t1,
			Reactions: []history.SourceReaction{
				{Key: "THUMBSUP", Label: "Like", Count: 1, Operators: []history.ReactionOperator{{UserID: "u-bob", UserName: "Bob"}}},
			},
		},
	}); err != nil {
		t.Fatalf("replay ingest: %v", err)
	}
	cAfter, _ := e.Store.Chat(chatID)
	if cAfter.Pending != cBefore.Pending {
		t.Fatalf("replay bumped Pending from %d to %d", cBefore.Pending, cAfter.Pending)
	}

	// Large-group (>5 unique operators / truncated count) fallback formatting.
	large := formatFallbackReactionsLine([]history.SourceReaction{
		{
			Key: "THUMBSUP", Label: "Like", Count: 12,
			Operators: []history.ReactionOperator{
				{UserID: "u1", UserName: "Alice"},
				{UserID: "u2", UserName: "Bob"},
				{UserID: "u3", UserName: "Carol"},
				{UserID: "u4", UserName: "Dave"},
			},
		},
	})
	if large != "[Reactions] THUMBSUP(Like) ×12 (Alice, Bob, Carol +9)" {
		t.Fatalf("large fallback = %q", large)
	}

	// Operator-less count fallback and newline sanitization.
	sanitized := formatFallbackReactionsLine([]history.SourceReaction{
		{Key: "DONE\n", Label: "Checked\r\n", Count: 4},
	})
	if sanitized != "[Reactions] DONE(Checked) ×4" {
		t.Fatalf("sanitized fallback = %q", sanitized)
	}

	// Multi-person small group with newline in operator name sanitized cleanly.
	small := formatFallbackReactionsLine([]history.SourceReaction{
		{
			Key: "OK", Label: "ok", Count: 2,
			Operators: []history.ReactionOperator{
				{UserID: "u1", UserName: "Alice\nSmith"},
				{UserID: "u2", UserName: "Bob"},
			},
		},
	})
	if small != "[Reactions] Alice Smith: OK; Bob: OK" {
		t.Fatalf("small fallback = %q", small)
	}

	// Operatorless owner reaction emits an explicit (mine) marker.
	mineOnly := formatFallbackReactionsLine([]history.SourceReaction{
		{Key: "THUMBSUP", Count: 1, Mine: true},
	})
	if mineOnly != "[Reactions] THUMBSUP (mine)" {
		t.Fatalf("mine-only fallback = %q", mineOnly)
	}

	// Truncated non-empty operator group with Mine=true preserves the mine marker.
	mineTruncated := formatFallbackReactionsLine([]history.SourceReaction{
		{
			Key: "THUMBSUP", Count: 12, Mine: true,
			Operators: []history.ReactionOperator{
				{UserID: "u1", UserName: "Alice"},
				{UserID: "u2", UserName: "Bob"},
				{UserID: "u3", UserName: "Carol"},
				{UserID: "u4", UserName: "Dave"},
			},
		},
	})
	if mineTruncated != "[Reactions] THUMBSUP ×12 (mine; Alice, Bob, Carol +9)" {
		t.Fatalf("mine-truncated fallback = %q", mineTruncated)
	}
}

func TestOwnerReactionReferencesInChatSelectionAndIndex(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	dir := st.Dir
	st.zone = time.UTC
	e.Selection = func() *Selection { sel := Defaults(); return &sel }

	src := &bytesDownloadSource{named: "lark"}
	mutedGroup := SourceChat{ID: "g-muted", Name: "Research Group", Kind: "group", Muted: true}
	now := time.Now().UTC().Truncate(time.Minute)
	day := now.Format("2006-01-02")

	// 1. In a muted group where third-party chatter is normally dropped, an owner-reacted message is
	//    archived directly into the chat's normal day file and recorded in Chat.ReactionRefs.
	n, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:         "m-noise",
			SenderID:   "u-bob",
			SenderName: "Bob",
			Type:       "TEXT",
			Text:       "Unrelated chatter",
			At:         now.Add(-2 * time.Minute),
		},
		{
			ID:         "m-marked",
			SenderID:   "u-alice",
			SenderName: "Alice",
			Type:       "TEXT",
			Text:       "Key protocol design note",
			At:         now.Add(-time.Minute),
			Reactions:  []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	})
	if err != nil {
		t.Fatalf("initial ingest: %v", err)
	}
	if n != 1 {
		t.Fatalf("archived count = %d, want 1 (only owner-reacted message)", n)
	}
	chatID := ChatID("lark", "g-muted")
	dayBytes, err := os.ReadFile(filepath.Join(dir, KindChat, chatID, "messages", day+".md"))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	dayText := string(dayBytes)
	if strings.Contains(dayText, "Unrelated chatter") {
		t.Fatalf("unreacted third-party message should be skipped in muted group:\n%s", dayText)
	}
	if !strings.Contains(dayText, "Alice: Key protocol design note\n  [Reactions] THUMBSUP (mine)\n") {
		t.Fatalf("expected archived owner-reacted message with (mine) line, got:\n%s", dayText)
	}
	ch, ok := st.Chat(chatID)
	if !ok || len(ch.ReactionRefs) != 1 {
		t.Fatalf("chat reaction_refs = %+v (ok=%v), want 1 entry", ch, ok)
	}
	ref := ch.ReactionRefs[0]
	if ref.MessageID != "m-marked" || ref.Sender != "Alice" || ref.Snippet != "Key protocol design note" || len(ref.Reactions) != 1 || ref.Reactions[0] != "THUMBSUP" {
		t.Fatalf("unexpected ReactionRef: %+v", ref)
	}

	// 2. WriteIndex emits a ## References section linking directly to the normal chat day file, verified by VerifyIndex.
	changed, err := e.WriteIndex()
	if err != nil || !changed {
		t.Fatalf("WriteIndex = (%v, %v), want (true, nil)", changed, err)
	}
	idxRaw, err := os.ReadFile(filepath.Join(dir, IndexFile))
	if err != nil {
		t.Fatalf("read INDEX.md: %v", err)
	}
	idxText := string(idxRaw)
	wantLink := fmt.Sprintf("(chats/%s/messages/%s.md)", chatID, day)
	if !strings.Contains(idxText, "## References\n") || !strings.Contains(idxText, wantLink) || !strings.Contains(idxText, "THUMBSUP · Alice: Key protocol design note") {
		t.Fatalf("INDEX.md missing References entry:\n%s", idxText)
	}
	if dead, err := e.VerifyIndex(); err != nil || len(dead) != 0 {
		t.Fatalf("VerifyIndex = (%v, %v), want empty", dead, err)
	}

	// 3. Updating reactions in place (adding a second owner reaction, even with empty Text) updates the ref
	//    while preserving the archived snippet, and refreshes INDEX.md automatically.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:               "m-marked",
			At:               now.Add(-time.Minute),
			ReactionsUpdated: true,
			Reactions: []history.SourceReaction{
				{Key: "THUMBSUP", Count: 1, Mine: true},
				{Key: "FIRE", Count: 1, Mine: true},
			},
		},
	}); err != nil {
		t.Fatalf("update reaction ref: %v", err)
	}
	ch, _ = st.Chat(chatID)
	if len(ch.ReactionRefs) != 1 || len(ch.ReactionRefs[0].Reactions) != 2 || ch.ReactionRefs[0].Snippet != "Key protocol design note" {
		t.Fatalf("updated ReactionRefs = %+v", ch.ReactionRefs)
	}
	idxRaw, _ = os.ReadFile(filepath.Join(dir, IndexFile))
	if !strings.Contains(string(idxRaw), "THUMBSUP, FIRE") {
		t.Fatalf("INDEX.md was not refreshed with updated reaction keys:\n%s", string(idxRaw))
	}

	// 4. Replaying the exact same reaction state is strictly idempotent (zero pending bump).
	pendingBefore := ch.Pending
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:               "m-marked",
			At:               now.Add(-time.Minute),
			ReactionsUpdated: true,
			Reactions: []history.SourceReaction{
				{Key: "THUMBSUP", Count: 1, Mine: true},
				{Key: "FIRE", Count: 1, Mine: true},
			},
		},
	}); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	ch, _ = st.Chat(chatID)
	if ch.Pending != pendingBefore {
		t.Fatalf("idempotent replay bumped pending %d -> %d", pendingBefore, ch.Pending)
	}

	// 5. Removing owner's reaction (while keeping someone else's) removes the ref from Chat.ReactionRefs and INDEX.md.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:               "m-marked",
			At:               now.Add(-time.Minute),
			ReactionsUpdated: true,
			Reactions: []history.SourceReaction{
				{Key: "THUMBSUP", Count: 1, Mine: false, Operators: []history.ReactionOperator{{UserID: "u-bob", UserName: "Bob"}}},
			},
		},
	}); err != nil {
		t.Fatalf("remove owner reaction: %v", err)
	}
	ch, _ = st.Chat(chatID)
	if len(ch.ReactionRefs) != 0 {
		t.Fatalf("expected ReactionRefs cleared after owner removed reaction, got %+v", ch.ReactionRefs)
	}
	idxRaw, _ = os.ReadFile(filepath.Join(dir, IndexFile))
	if strings.Contains(string(idxRaw), "## References") {
		t.Fatalf("INDEX.md should omit ## References when none remain:\n%s", string(idxRaw))
	}

	// 6. Late owner reaction on a message previously skipped into mineWindow (m-noise) recovers the staged body,
	//    archives it chronologically, escapes Markdown links in INDEX.md, and passes VerifyIndex.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:         "m-link",
			SenderID:   "u-carol",
			SenderName: "Carol",
			Type:       "TEXT",
			Text:       "Read [secret](../outside.md) and [pic](attachments/missing.png)",
			At:         now.Add(-3 * time.Minute),
		},
	}); err != nil {
		t.Fatalf("stage m-link in mineWindow: %v", err)
	}
	nLate, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:               "m-link",
			At:               now.Add(-3 * time.Minute),
			ReactionsUpdated: true,
			Reactions:        []history.SourceReaction{{Key: "STAR", Count: 1, Mine: true}},
		},
	})
	if err != nil || nLate != 1 {
		t.Fatalf("late reaction on staged window msg = (%d, %v), want (1, nil)", nLate, err)
	}
	if dead, err := e.VerifyIndex(); err != nil || len(dead) != 0 {
		t.Fatalf("VerifyIndex with Markdown link in reacted snippet = (%v, %v), want empty", dead, err)
	}
	if searchable(IndexFile) {
		t.Fatalf("searchable(%q) = true, want false to prevent sensitive chat leaks", IndexFile)
	}

	// 7. cloneChat deep-clones ReactionRefs and nested Reactions slices.
	chA, _ := st.Chat(chatID)
	chA.ReactionRefs[0].Reactions[0] = "MUTATED"
	chB, _ := st.Chat(chatID)
	if chB.ReactionRefs[0].Reactions[0] != "STAR" {
		t.Fatalf("cloneChat leaked ReactionRefs mutation into cache: %+v", chB.ReactionRefs)
	}

	// 8. Replacing owner's reaction with someone else's snapshot (even with ReactionsUpdated=false) clears the ref.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:        "m-link",
			At:        now.Add(-3 * time.Minute),
			Reactions: []history.SourceReaction{{Key: "STAR", Count: 1, Mine: false, Operators: []history.ReactionOperator{{UserID: "u-bob", UserName: "Bob"}}}},
		},
	}); err != nil {
		t.Fatalf("replace snapshot without ReactionsUpdated: %v", err)
	}
	chB, _ = st.Chat(chatID)
	if len(chB.ReactionRefs) != 0 {
		t.Fatalf("expected ref removed on replacement snapshot, got %+v", chB.ReactionRefs)
	}

	// 9. Prune drops expired ReactionRefs from meta.json & INDEX.md, and ForgetSource refreshes chat-only INDEX.md.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:               "m-link",
			At:               now.Add(-3 * time.Minute),
			ReactionsUpdated: true,
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	}); err != nil {
		t.Fatalf("re-mark m-link: %v", err)
	}
	if removed := st.Prune(now.AddDate(0, 0, 10), 1, 1); removed == 0 {
		t.Fatalf("expected Prune to remove expired day")
	}
	chPruned, _ := st.Chat(chatID)
	if len(chPruned.ReactionRefs) != 0 {
		t.Fatalf("expected ReactionRefs pruned with expired day, got %+v", chPruned.ReactionRefs)
	}
	if dead, err := e.VerifyIndex(); err != nil || len(dead) != 0 {
		t.Fatalf("VerifyIndex after Prune = (%v, %v), want empty", dead, err)
	}

	// Re-add a fresh reacted message and forget the chat-only source: INDEX.md must drop it with zero dead links.
	if _, err := e.Ingest(context.Background(), src, mutedGroup, []SourceMessage{
		{
			ID:         "m-forget",
			SenderID:   "u-alice",
			SenderName: "Alice",
			Type:       "TEXT",
			Text:       "To be forgotten",
			At:         now,
			Reactions:  []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	}); err != nil {
		t.Fatalf("ingest m-forget: %v", err)
	}
	if _, err := e.ForgetSourceWithIndex("lark", nil, nil); err != nil {
		t.Fatalf("ForgetSourceWithIndex: %v", err)
	}
	idxRaw, _ = os.ReadFile(filepath.Join(dir, IndexFile))
	if strings.Contains(string(idxRaw), "To be forgotten") || strings.Contains(string(idxRaw), "## References") {
		t.Fatalf("INDEX.md retained forgotten chat ref:\n%s", string(idxRaw))
	}
	if dead, err := e.VerifyIndex(); err != nil || len(dead) != 0 {
		t.Fatalf("VerifyIndex after ForgetSource = (%v, %v), want empty", dead, err)
	}
}

func TestReactionsUpdatedUnseenDoesNotBackfillOthersOrPerturbMineWindow(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	dir := s.Dir
	s.zone = time.UTC
	e.Selection = func() *Selection { sel := Defaults(); return &sel }
	src := &bytesDownloadSource{named: "lark"}
	sc := SourceChat{ID: "chat-unseen-rx", Name: "Team Room", Kind: "group", Muted: true}
	now := time.Now().UTC().Truncate(time.Minute)

	// Stage one ordinary unarchived message in mineWindow and archive one newer anchor so LastAt is set.
	if _, err := e.Ingest(context.Background(), src, sc, []SourceMessage{
		{ID: "m-staged", SenderID: "u-a", SenderName: "Alice", Type: "TEXT", Text: "Staged context", At: now.Add(-10 * time.Minute)},
		{ID: "m-mention", SenderID: "u-b", SenderName: "Bob", Type: "TEXT", Text: "@owner ping", Mentioned: true, At: now.Add(-5 * time.Minute)},
	}); err != nil {
		t.Fatalf("seed ingest: %v", err)
	}

	// Someone else reacts to an older pre-bootstrap message (unseen, Mine: false): must NOT be archived.
	if n, err := e.Ingest(context.Background(), src, sc, []SourceMessage{
		{
			ID:               "m-old-other",
			SenderID:         "u-c",
			SenderName:       "Carol",
			Type:             "TEXT",
			Text:             "Old historical message",
			At:               now.Add(-24 * time.Hour),
			ReactionsUpdated: true,
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: false}},
		},
	}); err != nil || n != 0 {
		t.Fatalf("non-owner ReactionsUpdated on unseen message = (%d, %v), want (0, nil)", n, err)
	}

	// Owner reacts to an older unseen message (even with Mine: true as sender): archives ONLY that message,
	// without flushing unrelated mineWindow messages (m-staged).
	if n, err := e.Ingest(context.Background(), src, sc, []SourceMessage{
		{
			ID:               "m-old-owner-like",
			SenderID:         "u-owner",
			SenderName:       "Owner",
			Mine:             true,
			Type:             "TEXT",
			Text:             "Old important note",
			At:               now.Add(-48 * time.Hour),
			ReactionsUpdated: true,
			Reactions:        []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	}); err != nil || n != 1 {
		t.Fatalf("owner ReactionsUpdated on unseen message = (%d, %v), want (1, nil)", n, err)
	}

	chatID := ChatID("lark", sc.ID)
	c, ok := s.Chat(chatID)
	if !ok {
		t.Fatal("chat not found")
	}
	if len(c.ReactionRefs) != 1 || c.ReactionRefs[0].MessageID != "m-old-owner-like" {
		t.Fatalf("ReactionRefs = %+v, want only m-old-owner-like", c.ReactionRefs)
	}
	// Ensure m-staged was NOT flushed into today's day file and m-old-other was NOT archived.
	todayPath := filepath.Join(dir, "chats", chatID, "messages", now.Format("2006-01-02")+".md")
	todayRaw, _ := os.ReadFile(todayPath)
	if strings.Contains(string(todayRaw), "Staged context") {
		t.Fatalf("out-of-band ReactionsUpdated flushed unrelated mineWindow entry:\n%s", string(todayRaw))
	}
	otherDayPath := filepath.Join(dir, "chats", chatID, "messages", now.Add(-24*time.Hour).Format("2006-01-02")+".md")
	if _, err := os.Stat(otherDayPath); !os.IsNotExist(err) {
		t.Fatalf("non-owner reaction refresh should not create %s", otherDayPath)
	}
}

func TestPruneReactionRefsPreservesHistoryAndDropsAlignmentDeletedLines(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	dir := s.Dir
	s.zone = time.UTC
	src := &bytesDownloadSource{named: "lark"}
	sc := SourceChat{ID: "chat-hist-align", Name: "Mixed Chat", Kind: "group"}
	now := time.Now().UTC().Truncate(time.Minute)
	histAt := now.Add(-48 * time.Hour)
	liveAt := now.Add(-10 * time.Minute)

	// 1. Live ingest creates receipts (.receipts.json) and a live owner-reacted ref.
	if _, err := e.Ingest(context.Background(), src, sc, []SourceMessage{
		{
			ID:         "m-live-dup",
			SenderID:   "u-alice",
			SenderName: "Alice",
			Type:       "TEXT",
			Text:       "Duplicate gateway message",
			At:         liveAt,
			Reactions:  []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	}); err != nil {
		t.Fatalf("live ingest: %v", err)
	}

	// 2. WriteHistory imports an older owner-reacted message (including own+media rendering with custom Owner)
	//    without adding its ID to .receipts.json.
	e.Owner = "CustomOwner"
	chatID := ChatID("lark", sc.ID)
	liveChat, ok := s.Chat(chatID)
	if !ok {
		t.Fatal("chat missing after live ingest")
	}
	if _, err := e.WriteHistory(context.Background(), liveChat, []SourceMessage{
		{
			ID:         "m-hist-gem",
			SenderID:   "u-bob",
			SenderName: "Bob",
			Type:       "TEXT",
			Text:       "Historical decision",
			At:         histAt,
			Reactions:  []history.SourceReaction{{Key: "STAR", Count: 1, Mine: true}},
		},
		{
			ID:         "m-hist-own-media",
			SenderID:   "u-owner",
			SenderName: "CustomOwner",
			Mine:       true,
			Type:       "IMAGE",
			Text:       "Whiteboard capture",
			Media:      []string{"/media/board.png"},
			At:         histAt.Add(time.Minute),
			Reactions:  []history.SourceReaction{{Key: "THUMBSUP", Count: 1, Mine: true}},
		},
	}, HistoryWrite{}); err != nil {
		t.Fatalf("WriteHistory: %v", err)
	}
	if _, err := e.WriteIndex(); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	ch, ok := s.Chat(chatID)
	if !ok || len(ch.ReactionRefs) != 3 {
		t.Fatalf("before prune ReactionRefs = %+v, want 3", ch)
	}

	// 3. PruneSelected while both day files are retained must KEEP both history-backed refs (including own+media)
	//    even when .receipts.json exists and records an ID-only duplicate receipt for m-hist-gem.
	if err := e.receiveOnly(src, sc, time.Time{}, map[string]time.Time{"m-hist-gem": histAt}); err != nil {
		t.Fatalf("receiveOnly m-hist-gem: %v", err)
	}
	sel := Defaults()
	s.PruneSelected(now, &sel, Retention{TextDays: 30, AttachmentDays: 30})
	ch, _ = s.Chat(chatID)
	if len(ch.ReactionRefs) != 3 {
		t.Fatalf("history-backed or ID-only retained ref wrongly pruned: %+v", ch.ReactionRefs)
	}

	// 4. dropChatLines removes m-live-dup (retaining its receipt ID while deleting r.Lines["m-live-dup"]),
	//    removes its ReactionRef immediately, and refreshes INDEX.md.
	dropped, err := e.dropChatLines(chatID, func(_, day string, dl dayLine, _ string, _ bool, _ time.Time) bool {
		return day == liveAt.Format("2006-01-02") && strings.Contains(dl.text, "Duplicate gateway message")
	})
	if err != nil || dropped != 1 {
		t.Fatalf("dropChatLines = (%d, %v), want (1, nil)", dropped, err)
	}
	ch, _ = s.Chat(chatID)
	if len(ch.ReactionRefs) != 2 {
		t.Fatalf("after dropChatLines ReactionRefs = %+v, want 2 history refs", ch.ReactionRefs)
	}
	idxRaw, _ := os.ReadFile(filepath.Join(dir, IndexFile))
	if strings.Contains(string(idxRaw), "Duplicate gateway message") || !strings.Contains(string(idxRaw), "Historical decision") {
		t.Fatalf("INDEX.md not refreshed after dropChatLines:\n%s", string(idxRaw))
	}

	// 5. Even if a stale ref whose r.IDs exists without r.Lines remained on meta.json, pruneChatReactionRefsLocked drops it
	//    when its archived message block is absent from the day file.
	ch.ReactionRefs = append(ch.ReactionRefs, ReactionRef{
		MessageID: "m-live-dup",
		At:        liveAt,
		Sender:    "Alice",
		Snippet:   "Duplicate gateway message",
		Reactions: []string{"THUMBSUP"},
	})
	if err := s.PutChat(ch); err != nil {
		t.Fatalf("PutChat stale ref: %v", err)
	}
	// Recreate the day file with another line so the day file exists while m-live-dup's block is absent.
	if err := os.WriteFile(s.path(KindChat, chatID, "messages", liveAt.Format("2006-01-02")+".md"),
		[]byte("## "+liveAt.Format("2006-01-02")+"\n- "+liveAt.Format("15:04")+" Carol: Other msg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.chatMu.Lock()
	s.lockArchive()
	pruned := s.pruneChatReactionRefsLocked(chatID, time.UTC)
	s.unlockArchive()
	s.chatMu.Unlock()
	if !pruned {
		t.Fatal("pruneChatReactionRefsLocked should prune ref whose block is absent")
	}
	ch, _ = s.Chat(chatID)
	if len(ch.ReactionRefs) != 2 {
		t.Fatalf("after pruneChatReactionRefsLocked ReactionRefs = %+v, want 2 history refs", ch.ReactionRefs)
	}
}
