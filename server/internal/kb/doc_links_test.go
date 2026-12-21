package kb

import (
	"context"
	"strings"
	"testing"
	"time"
)

const (
	kbDocxToken    = "abcdefghijklmnopqrstuvwxyz1"
	kbWikiToken    = "bcdefghijklmnopqrstuvwxyz12"
	kbBaseToken    = "cdefghijklmnopqrstuvwxyz123"
	kbSheetToken   = "abcdefghijklmnopqrstuv"
	kbSheet27Token = "abcdefghijklmnopqrstuvwxyz1"
)

func TestIngestDocumentLinkGuards(t *testing.T) {
	if len(kbDocxToken) != 27 || len(kbWikiToken) != 27 || len(kbBaseToken) != 27 || len(kbSheetToken) != 22 {
		t.Fatal("test token constants must match the documented lengths")
	}
	link := func(kind, token string) string {
		return "https://tenant.feishu.cn/" + kind + "/" + token
	}
	cases := []struct {
		name   string
		text   string
		wantID string
	}{
		{"uppercase path", "https://TENANT.FEISHU.CN/DOCX/" + kbDocxToken, kbDocxToken},
		{"root domain and prefix", "HTTPS://larksuite.com/space/drive/docx/" + kbDocxToken, kbDocxToken},
		{"adjacent text", link("wiki", kbWikiToken) + "\u4e2d", kbWikiToken},
		{"foreign suffix", "https://feishu.cn.example.com/docx/" + kbDocxToken, ""},
		{"docx 27", "notes " + link("docx", kbDocxToken), kbDocxToken},
		{"wiki 27", "notes " + link("wiki", kbWikiToken), kbWikiToken},
		{"base 27", "notes " + link("base", kbBaseToken), kbBaseToken},
		{"legacy sheet 22", "notes " + link("sheets", kbSheetToken), kbSheetToken},
		{"current sheet 27", "notes " + link("sheets", kbSheet27Token), kbSheet27Token},
		{"file 27", "notes " + link("file", kbDocxToken), kbDocxToken},
		{"query and anchor", link("wiki", kbWikiToken) + "?from=message#heading", kbWikiToken},
		{"sentence punctuation", link("docx", kbDocxToken) + ").", kbDocxToken},
		{"non-ASCII adjacent text", link("docx", kbDocxToken) + "é", kbDocxToken},
		{"end of line", link("base", kbBaseToken) + "\nnext line", kbBaseToken},
		{"short docx rejected", link("docx", "a1b2c3"), ""},
		{"short wiki rejected", link("wiki", "wikcnShort"), ""},
		{"short base rejected", link("base", "bascnShort"), ""},
		{"truncated 26-character token rejected", link("docx", kbDocxToken[:26]), ""},
		{"unicode ellipsis rejected", link("docx", kbDocxToken) + "…", ""},
		{"ascii ellipsis in middle rejected", link("wiki", kbWikiToken) + "... quoted preview", ""},
		{"encoded unicode ellipsis rejected", link("base", kbBaseToken) + "%E2%80%A6", ""},
		{"encoded ascii ellipsis rejected", link("docx", kbDocxToken) + "%2E%2E%2E", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().Add(-time.Hour)
			n, err := e.Ingest(context.Background(), named("example"), SourceChat{ID: "thread", Name: "Example"}, []SourceMessage{{
				ID: "message-1", At: at, SenderName: "Example Sender", Text: c.text,
			}})
			if err != nil || n != 1 {
				t.Fatalf("Ingest = %d, %v; want one archived line", n, err)
			}
			if c.wantID == "" {
				if ids := docIDs(s); len(ids) != 0 {
					t.Fatalf("rejected link wrote document stubs %v", ids)
				}
				return
			}
			it, ok := s.Item(KindDoc, c.wantID)
			if !ok {
				t.Fatalf("document stub %q was not written; ids %v", c.wantID, docIDs(s))
			}
			if !it.At.Equal(at) || it.Where != "example-thread" {
				t.Fatalf("stub sighting = at %v where %q, want %v and example-thread", it.At, it.Where, at)
			}
		})
	}
}

func TestReplayedLiveMessageBackfillsDocStubWithoutWritingAgain(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	original := SourceMessage{ID: "message-1", At: at, SenderName: "Example Sender", Text: "original body"}
	ingestMessages(t, e, "example", "thread", 1, original)
	before, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := before.Lines["message-1"].Hash
	if beforeHash == "" {
		t.Fatal("first ingest did not record the message line hash")
	}

	replayed := original
	replayed.Text = "replayed preview https://tenant.feishu.cn/docx/" + kbDocxToken
	ingestMessages(t, e, "example", "thread", 0, replayed)

	assertArchiveCounts(t, s, "example-thread", 1, 1)
	archive := s.Since("example-thread", time.Time{}, 1<<20)
	if !strings.Contains(archive, "original body") || strings.Contains(archive, "replayed preview") {
		t.Fatalf("replay changed the archived body: %q", archive)
	}
	if _, ok := s.Item(KindDoc, kbDocxToken); !ok {
		t.Fatal("duplicate replay did not backfill the document stub")
	}
	after, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.IDs) != 1 || after.Lines["message-1"].Hash != beforeHash {
		t.Fatalf("replay changed the idempotent receipt: before %+v after %+v", before, after)
	}
}

func TestAlignedLiveDuplicateBackfillsDocStubAndReceipt(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	ingestMessages(t, e, "example", "thread", 1, SourceMessage{
		ID: "baseline", At: at.Add(-time.Minute), SenderName: "Example Sender", Text: "baseline",
	})
	e.Align = func(Source, SourceChat, SourceMessage) bool { return true }
	dup := SourceMessage{
		ID: "aligned-1", At: at, SenderName: "Example Sender",
		Text: "duplicate https://tenant.feishu.cn/wiki/" + kbWikiToken,
	}
	ingestMessages(t, e, "example", "thread", 0, dup)
	assertArchiveCounts(t, s, "example-thread", 1, 1)
	if _, ok := s.Item(KindDoc, kbWikiToken); !ok {
		t.Fatal("aligned duplicate did not backfill the document stub")
	}
	r, err := s.receipts("example", "thread", "example-thread")
	if err != nil {
		t.Fatal(err)
	}
	if _, seen := r.IDs["aligned-1"]; !seen {
		t.Fatalf("aligned duplicate receipt was not recorded: %+v", r.IDs)
	}
}

func TestReplayedTruncatedLinkStillWritesNoStub(t *testing.T) {
	for _, text := range []string{
		"preview https://tenant.feishu.cn/docx/a1b2c3",
		"preview https://tenant.feishu.cn/wiki/" + kbWikiToken + "…",
		"preview https://tenant.feishu.cn/base/" + kbBaseToken + "... more",
	} {
		t.Run(text, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().Add(-time.Hour)
			original := SourceMessage{ID: "message-1", At: at, SenderName: "Example Sender", Text: "original body"}
			ingestMessages(t, e, "example", "thread", 1, original)
			replayed := original
			replayed.Text = text
			ingestMessages(t, e, "example", "thread", 0, replayed)
			if ids := docIDs(s); len(ids) != 0 {
				t.Fatalf("truncated replay link wrote stubs %v", ids)
			}
			assertArchiveCounts(t, s, "example-thread", 1, 1)
		})
	}
}

func TestHistoryImportStillSkipsDocumentStubs(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	c := &Chat{ID: "example-thread", Source: "example", SourceID: "thread", Name: "Example"}
	added, err := e.WriteHistory(context.Background(), c, []SourceMessage{{
		ID: "history-1", At: at, SenderName: "Example Sender",
		Text: "history https://tenant.feishu.cn/docx/" + kbDocxToken,
	}}, HistoryWrite{})
	if err != nil || added != 1 {
		t.Fatalf("WriteHistory = %d, %v; want one line", added, err)
	}
	if ids := docIDs(s); len(ids) != 0 {
		t.Fatalf("history import unexpectedly wrote document stubs %v", ids)
	}
}

func TestMessageDocLinksLimitsOnlyValidLinks(t *testing.T) {
	valid := "https://tenant.feishu.cn/docx/" + kbDocxToken
	for _, invalid := range []string{
		"https://example.com/docx/" + kbDocxToken, valid + "…", valid + "...more", valid[:len(valid)-1],
	} {
		if got := messageDocLinks(strings.Repeat(invalid+" ", 5) + valid); len(got) != 1 || got[0] != valid {
			t.Errorf("five invalid candidates %q hid the valid link: %v", invalid, got)
		}
	}
	if got := messageDocLinks(strings.Repeat(valid+" ", 5) + "https://larkoffice.com/wiki/" + kbWikiToken); len(got) != 5 || got[4] != valid {
		t.Errorf("want only the first five valid links, got %v", got)
	}
}

func TestMessageDocLinksLegacyTokenLengths(t *testing.T) {
	for _, path := range []string{"docs", "doc", "slides", "mindnotes", "file", "minutes"} {
		for _, n := range []int{1, 5, 15, 16, 22, 27} {
			u := "https://tenant.feishu.cn/" + path + "/" + kbDocxToken[:n]
			got := messageDocLinks(u)
			if n < 16 && len(got) != 0 || n >= 16 && (len(got) != 1 || got[0] != u) {
				t.Errorf("unexpected links for %s: %v", u, got)
			}
		}
	}
}

func TestMinutesKindUsesParsedPath(t *testing.T) {
	s, e := replayStore(t)
	at := time.Now().Add(-time.Hour)
	ingestMessages(t, e, "example", "thread", 1, SourceMessage{
		ID: "minutes", At: at, Text: "https://larkoffice.com/MINUTES/" + kbDocxToken,
	})
	if _, ok := s.Item(KindMeeting, kbDocxToken); !ok {
		t.Fatal("uppercase minutes path did not create a meeting")
	}
	if _, ok := s.Item(KindDoc, kbDocxToken); ok {
		t.Fatal("minutes path also created a document")
	}
	e.noteDoc("https://feishu.cn/docx/"+kbWikiToken+"?next=/minutes/", &Chat{ID: "example-thread"}, at)
	if _, ok := s.Item(KindDoc, kbWikiToken); !ok {
		t.Fatal("minutes in a query changed the document kind")
	}
}

func TestLiveBatchDuplicateBackfillsOnce(t *testing.T) {
	for _, mode := range []string{"picks", "mine window", "mine receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, e := replayStore(t)
			at := time.Now().Add(-time.Hour)
			original := SourceMessage{ID: "peer", At: at, SenderName: "Peer", Text: "original"}
			replay := original
			replay.Text = "duplicate HTTPS://TENANT.FEISHU.CN/DOCX/" + kbDocxToken + " https://feishu.cn/base/" + kbBaseToken + "…"
			batch := []SourceMessage{original}
			if mode != "picks" {
				selection := Defaults()
				e.Selection = func() *Selection { return &selection }
				if selection.Evaluate(e.Retention(), ChatFacts{Source: "example", Kind: "group"}, MessageFactsOf(original)).Store {
					t.Fatal("peer should only be stored in the owner's context")
				}
				owner := SourceMessage{ID: "owner", Mine: true, At: at.Add(-time.Minute), Text: "anchor"}
				batch = []SourceMessage{owner, original}
			}
			want := len(batch)
			if mode == "mine receipt" {
				ingestMessages(t, e, "example", "thread", want, batch...)
				ingestMessages(t, e, "example", "thread", 0, replay)
			} else {
				ingestMessages(t, e, "example", "thread", want, append(batch, replay)...)
			}
			archive := assertArchiveCounts(t, s, "example-thread", want, want)
			if strings.Count(archive, "original") != 1 || strings.Contains(archive, "duplicate") {
				t.Fatalf("duplicate changed archived body: %q", archive)
			}
			r, err := s.receipts("example", "thread", "example-thread")
			if err != nil || len(r.IDs) != want || r.Lines[original.ID].Hash == "" {
				t.Fatalf("unexpected receipts: %+v, %v", r, err)
			}
			if it, ok := s.Item(KindDoc, kbDocxToken); !ok || it.Where != "example-thread" || !it.At.Equal(at) {
				t.Fatalf("missing or misattributed duplicate link: %+v", it)
			}
			if _, ok := s.Item(KindDoc, kbBaseToken); ok {
				t.Fatal("duplicate created a stub for a truncated link")
			}
		})
	}
}

func TestAlignedDocNeedsStoredChat(t *testing.T) {
	s, e := replayStore(t)
	e.Align = func(_ Source, _ SourceChat, m SourceMessage) bool { return m.ID == "aligned" }
	at := time.Now().Add(-time.Hour)
	dup := SourceMessage{ID: "aligned", At: at, Text: "https://feishu.cn/wiki/" + kbWikiToken}
	for range 2 {
		ingestMessages(t, e, "example", "thread", 0, dup)
		if _, ok := s.Chat("example-thread"); ok {
			t.Fatal("alignment created an empty chat")
		}
		if _, ok := s.Item(KindDoc, kbWikiToken); ok {
			t.Fatal("alignment created a stub without a stored chat")
		}
	}
	ingestMessages(t, e, "example", "thread", 1, dup, SourceMessage{ID: "new", At: at, Text: "new body"})
	if it, ok := s.Item(KindDoc, kbWikiToken); !ok || it.Where != "example-thread" {
		t.Fatalf("mixed batch did not attribute the link to its stored chat: %+v", it)
	}
	r, err := s.receipts("example", "thread", "example-thread")
	if err != nil || len(r.IDs) != 2 || len(r.Lines) != 1 || !r.IDs[dup.ID].Equal(at) {
		t.Fatalf("mixed batch receipts: %+v, %v", r, err)
	}
}

func TestReplayedLinkUsesItemMetadataCache(t *testing.T) {
	s, e := replayStore(t)
	m := SourceMessage{ID: "message", At: time.Now().Add(-time.Hour), Text: "original"}
	ingestMessages(t, e, "example", "thread", 1, m)
	s.SetItemMetaCacheLimits(1024, 16<<20)
	item := metaCacheTestItem(KindDoc, kbDocxToken)
	if err := s.PutItem(item); err != nil {
		t.Fatal(err)
	}
	s.itemMeta.drop(s.entityPath(KindDoc, kbDocxToken))
	before := s.itemMeta.reads.Load()
	m.Text = "https://feishu.cn/docx/" + kbDocxToken
	for range 2 {
		ingestMessages(t, e, "example", "thread", 0, m, m)
	}
	if reads := s.itemMeta.reads.Load() - before; reads != 1 {
		t.Fatalf("metadata reads = %d, want one cold read across repeated batches", reads)
	}
	if got, ok := s.Item(KindDoc, kbDocxToken); !ok || got.Content != item.Content {
		t.Fatal("replay replaced stored document content")
	}
}

func TestReplayRespectsRetentionAndDocumentSelection(t *testing.T) {
	s, e := replayStore(t)
	selection := Defaults()
	e.Selection = func() *Selection { return &selection }
	m := SourceMessage{ID: "stored", Mine: true, At: time.Now().AddDate(0, 0, -5), Text: "original"}
	ingestMessages(t, e, "example", "thread", 1, m)
	selection.SetItem(SelectionItem{Source: "example", Kind: ItemDoc, ID: kbDocxToken, Read: false})
	selection.SetItem(SelectionItem{Source: "example", Kind: ItemDoc, ID: kbWikiToken, Read: true, Store: true, Days: intp(1)})
	m.Text = "https://feishu.cn/docx/" + kbDocxToken + " https://feishu.cn/wiki/" + kbWikiToken
	ingestMessages(t, e, "example", "thread", 0, m)
	e.TextDays = 1
	m.Text = "https://feishu.cn/base/" + kbBaseToken
	ingestMessages(t, e, "example", "thread", 0, m)
	if ids := docIDs(s); len(ids) != 0 {
		t.Fatalf("replay restored excluded or expired documents: %v", ids)
	}
}
