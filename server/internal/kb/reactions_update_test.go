package kb

import (
	"context"
	"os"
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
}
