package larksync

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// docxBlocks is a small document: a heading, a paragraph with a bold run and a link, a bullet, two numbered items, a
// to-do, code, a quote, a divider and a 2×2 table.
func docxBlocks(id string) []any {
	text := func(s string) map[string]any {
		return map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": s}}}}
	}
	return []any{
		map[string]any{"block_id": id, "block_type": 1, "children": []string{"h", "p", "b", "o1", "o2", "td", "c", "q", "dv", "tb"}, "page": text("Title")},
		map[string]any{"block_id": "h", "parent_id": id, "block_type": 4, "heading2": text("Goals")},
		map[string]any{"block_id": "p", "parent_id": id, "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "Ship "}},
			map[string]any{"text_run": map[string]any{"content": "now", "text_element_style": map[string]any{"bold": true}}},
			map[string]any{"text_run": map[string]any{"content": " spec", "text_element_style": map[string]any{"link": map[string]any{"url": "https%3A%2F%2Fexample.com%2Fspec"}}}},
		}}},
		map[string]any{"block_id": "b", "parent_id": id, "block_type": 12, "bullet": text("one")},
		map[string]any{"block_id": "o1", "parent_id": id, "block_type": 13, "ordered": text("first")},
		map[string]any{"block_id": "o2", "parent_id": id, "block_type": 13, "ordered": text("second")},
		map[string]any{"block_id": "td", "parent_id": id, "block_type": 17, "todo": map[string]any{"elements": text("done it")["elements"], "style": map[string]any{"done": true}}},
		map[string]any{"block_id": "c", "parent_id": id, "block_type": 14, "code": text("go test ./...")},
		map[string]any{"block_id": "q", "parent_id": id, "block_type": 15, "quote": text("wise words")},
		map[string]any{"block_id": "dv", "parent_id": id, "block_type": 22, "divider": map[string]any{}},
		map[string]any{"block_id": "tb", "parent_id": id, "block_type": 31, "children": []string{"c1", "c2", "c3", "c4"},
			"table": map[string]any{"cells": []string{"c1", "c2", "c3", "c4"}, "property": map[string]any{"column_size": 2, "row_size": 2}}},
		map[string]any{"block_id": "c1", "parent_id": "tb", "block_type": 32, "children": []string{"t1"}},
		map[string]any{"block_id": "c2", "parent_id": "tb", "block_type": 32, "children": []string{"t2"}},
		map[string]any{"block_id": "c3", "parent_id": "tb", "block_type": 32, "children": []string{"t3"}},
		map[string]any{"block_id": "c4", "parent_id": "tb", "block_type": 32, "children": []string{"t4"}},
		map[string]any{"block_id": "t1", "parent_id": "c1", "block_type": 2, "text": text("Name")},
		map[string]any{"block_id": "t2", "parent_id": "c2", "block_type": 2, "text": text("Owner")},
		map[string]any{"block_id": "t3", "parent_id": "c3", "block_type": 2, "text": text("Sync")},
		map[string]any{"block_id": "t4", "parent_id": "c4", "block_type": 2, "text": text("Team | A")},
	}
}

const wantDocxMarkdown = "## Goals\n\n" +
	"Ship **now** [spec](https://example.com/spec)\n\n" +
	"- one\n1. first\n2. second\n- [x] done it\n\n" +
	"```\ngo test ./...\n```\n\n" +
	"> wise words\n\n" +
	"---\n\n" +
	"| Name | Owner |\n| --- | --- |\n| Sync | Team \\| A |"

func TestRenderDocx(t *testing.T) {
	raw, _ := json.Marshal(docxBlocks("dox000000000004xxxxxxxxxxxx"))
	var blocks []docxBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		t.Fatal(err)
	}
	if got := renderDocx("dox000000000004xxxxxxxxxxxx", blocks); got != wantDocxMarkdown {
		t.Fatalf("markdown:\n%s\nwant:\n%s", got, wantDocxMarkdown)
	}
}

func TestRenderDocxBackticksAndCombinedStyles(t *testing.T) {
	raw, _ := json.Marshal([]any{
		map[string]any{"block_id": "doxB", "block_type": 1, "children": []string{"p1", "c1"}},
		map[string]any{"block_id": "p1", "parent_id": "doxB", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "`flag`", "text_element_style": map[string]any{"inline_code": true}}},
			map[string]any{"text_run": map[string]any{"content": " and "}},
			map[string]any{"text_run": map[string]any{"content": "a`b", "text_element_style": map[string]any{"inline_code": true}}},
			map[string]any{"text_run": map[string]any{"content": " — "}},
			map[string]any{"text_run": map[string]any{"content": "urgent", "text_element_style": map[string]any{"bold": true, "italic": true}}},
			map[string]any{"text_run": map[string]any{"content": " "}},
			map[string]any{"text_run": map[string]any{"content": "old", "text_element_style": map[string]any{"bold": true, "strikethrough": true}}},
		}}},
		map[string]any{"block_id": "c1", "parent_id": "doxB", "block_type": 14, "code": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "```go\nfmt.Println(1)\n```"}},
		}}},
	})
	var blocks []docxBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		t.Fatal(err)
	}
	want := "`` `flag` `` and ``a`b`` — ***urgent*** ~~**old**~~\n\n````\n```go\nfmt.Println(1)\n```\n````"
	if got := renderDocx("doxB", blocks); got != want {
		t.Fatalf("markdown:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderDocxURLDecoding(t *testing.T) {
	raw, _ := json.Marshal([]any{
		map[string]any{"block_id": "doxU", "block_type": 1, "children": []string{"p1", "p2", "p3", "p4", "p5", "p6"}},
		map[string]any{"block_id": "p1", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "search", "text_element_style": map[string]any{"link": map[string]any{"url": "https%3A%2F%2Fexample.com%2Fsearch%3Fq%3Dgo+lang"}}}},
		}}},
		map[string]any{"block_id": "p2", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "spec", "text_element_style": map[string]any{"link": map[string]any{"url": "https%3A%2F%2Fexample.com%2Fdocs%2Fmy%2520spec%3Fa%3D1%25262%26c%3Dc%2B%2B"}}}},
		}}},
		map[string]any{"block_id": "p3", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "raw", "text_element_style": map[string]any{"link": map[string]any{"url": "https://example.com/docs/c++?title=Q1%20Plan&next=https%3A%2F%2Fa.example%2Fx%26y"}}}},
		}}},
		map[string]any{"block_id": "p4", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"mention_doc": map[string]any{"title": "Q1 Plan", "url": "https://my.feishu.cn/docx/dox000000000001xxxxxxxxxxxx?from=a+b&title=Q1%20Plan"}},
		}}},
		map[string]any{"block_id": "p5", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"mention_doc": map[string]any{"title": "Encoded", "url": "https%3A%2F%2Fmy.feishu.cn%2Fdocx%2Fdox2%3Fq%3Da+b"}},
		}}},
		map[string]any{"block_id": "p6", "parent_id": "doxU", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "mail", "text_element_style": map[string]any{"link": map[string]any{"url": "mailto%3auser%2Btag%40example.com"}}}},
		}}},
	})
	var blocks []docxBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"[search](https://example.com/search?q=go+lang)",
		"[spec](https://example.com/docs/my%20spec?a=1%262&c=c++)",
		"[raw](https://example.com/docs/c++?title=Q1%20Plan&next=https%3A%2F%2Fa.example%2Fx%26y)",
		"[Q1 Plan](https://my.feishu.cn/docx/dox000000000001xxxxxxxxxxxx?from=a+b&title=Q1%20Plan)",
		"[Encoded](https://my.feishu.cn/docx/dox2?q=a+b)",
		"[mail](mailto:user+tag@example.com)",
	}, "\n\n")
	if got := renderDocx("doxU", blocks); got != want {
		t.Fatalf("markdown:\n%s\n\nwant:\n%s", got, want)
	}
}

func TestMarkdownTablesAndBound(t *testing.T) {
	got := markdownTable([][]any{{"a", "b", ""}, {1.5, true, ""}, {"", "", ""}})
	if want := "| a | b |\n| --- | --- |\n| 1.5 | true |\n"; got != want {
		t.Errorf("table = %q, want %q", got, want)
	}
	rich := []any{map[string]any{"text": "Hel", "type": "text"}, map[string]any{"text": "lo", "type": "text"}}
	got = recordsTable([]map[string]any{{"Name": rich, "Tags": []any{"x", "y"}, "Owner": []any{map[string]any{"name": "Sam"}}}})
	if want := "| Name | Owner | Tags |\n| --- | --- | --- |\n| Hello | Sam | x, y |\n"; got != want {
		t.Errorf("records = %q, want %q", got, want)
	}
	long := strings.Repeat("é", 100)
	if b := bound(long, 51); len(b) > 51 || !strings.HasSuffix(b, truncatedMark) || !strings.HasPrefix(b, "é") {
		t.Errorf("bound = %q (%d bytes)", b, len(b))
	}
}

// docPlatform answers a Drive holding docx doxA, sheet shtS and bitable bscB, and a wiki space whose node wikN wraps
// doxA and whose node wikM wraps docx doxM. Newest edits first: "old" (edited 100 days ago, before any backfill
// window) ends the root's listing once a complete walk is done. rev is doxA's revision (changed by the test between
// runs).
type docPlatform struct {
	*fakeOpen
	rev, blocks atomic.Int64
}

func newDocPlatform(t *testing.T, clk *fakeClock) *docPlatform {
	p := &docPlatform{fakeOpen: newFakeOpen(t, clk)}
	p.rev.Store(1)
	edited := secs(testNow.Add(-10 * time.Minute))
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("order_by") != "EditedTime" || q.Get("direction") != "DESC" {
			t.Errorf("drive query %v", q)
		}
		switch q.Get("folder_token") {
		case "":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "dox000000000004xxxxxxxxxxxx", "name": "Plan", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000004xxxxxxxxxxxx", "modified_time": edited},
				map[string]any{"token": "fldF", "name": "Folder", "type": "folder", "modified_time": edited},
				map[string]any{"token": "never", "name": "Never read", "type": "docx", "modified_time": edited},
				map[string]any{"token": "old", "name": "Old", "type": "docx", "modified_time": secs(testNow.Add(-100 * 24 * time.Hour))},
			}})
		case "fldF":
			writeData(w, map[string]any{"files": []any{
				map[string]any{"token": "sht000000000004xxxxxxx", "name": "Numbers", "type": "sheet", "url": "https://tenant.feishu.cn/sheets/sht000000000004xxxxxxx", "modified_time": edited},
				map[string]any{"token": "cutB", "name": "Base", "type": "shortcut", "modified_time": edited,
					"shortcut_info": map[string]string{"target_type": "bitable", "target_token": "bscB"}},
			}})
		default:
			t.Errorf("folder %q", q.Get("folder_token"))
		}
	})
	p.handle("/open-apis/docx/v1/documents/dox000000000004xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"document": map[string]any{"revision_id": p.rev.Load(), "title": "Plan"}})
	})
	p.handle("/open-apis/docx/v1/documents/dox000000000004xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		p.blocks.Add(1)
		blocks := docxBlocks("dox000000000004xxxxxxxxxxxx")
		if p.rev.Load() > 1 {
			blocks = blocks[:2] // revision 2 is only its heading
		}
		writeData(w, map[string]any{"items": blocks})
	})
	p.data("/open-apis/sheets/v3/spreadsheets/sht000000000004xxxxxxx/sheets/query", map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "Q1", "resource_type": "sheet"}}})
	p.data("/open-apis/sheets/v2/spreadsheets/sht000000000004xxxxxxx/values/s1!A1:T200", map[string]any{"valueRange": map[string]any{"values": [][]any{{"Month", "Sales"}, {"Jan", 10}}}})
	p.data("/open-apis/bitable/v1/apps/bscB/tables", map[string]any{"items": []any{map[string]any{"table_id": "tbl1", "name": "Tasks"}}})
	p.handle("/open-apis/bitable/v1/apps/bscB/tables/tbl1/records/search", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("bitable search method = %s, want POST", r.Method)
		}
		writeData(w, map[string]any{"items": []any{map[string]any{"fields": map[string]any{
			"Task": []any{map[string]any{"text": "Write tests", "type": "text"}},
			"Done": true,
		}}}})
	})
	p.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{map[string]any{"space_id": "sp1"}}})
	p.handle("/open-apis/wiki/v2/spaces/sp1/nodes", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("parent_node_token") {
		case "":
			writeData(w, map[string]any{"items": []any{
				map[string]any{"node_token": "wikN", "obj_token": "dox000000000004xxxxxxxxxxxx", "obj_type": "docx", "title": "Plan", "has_child": true, "obj_edit_time": edited},
			}})
		case "wikN":
			writeData(w, map[string]any{"items": []any{
				map[string]any{"node_token": "wik000000000007xxxxxxxxxxxx", "obj_token": "doxM", "obj_type": "docx", "title": "Child", "obj_edit_time": edited},
			}})
		default:
			t.Errorf("wiki parent %q", r.URL.Query().Get("parent_node_token"))
		}
	})
	p.data("/open-apis/docx/v1/documents/doxM", map[string]any{"document": map[string]any{"revision_id": 4, "title": "Child"}})
	p.data("/open-apis/docx/v1/documents/doxM/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "doxM", "block_type": 1, "children": []string{"x"}},
		map[string]any{"block_id": "x", "parent_id": "doxM", "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": "child body"}}}}},
	}})
	p.data("/open-apis/docx/v1/documents/old", map[string]any{"document": map[string]any{"revision_id": 7, "title": "Old"}})
	p.data("/open-apis/docx/v1/documents/old/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "old", "block_type": 1, "children": []string{"o"}},
		map[string]any{"block_id": "o", "parent_id": "old", "block_type": 2, "text": map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": "old body"}}}}},
	}})
	// "never" cannot be read: no permission on that one document. It is kept as its title only.
	p.handle("/open-apis/docx/v1/documents/never", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	p.handle("/open-apis/docx/v1/documents/never/blocks", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	p.handle("/open-apis/docx/v1/documents/never/raw_content", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	return p
}

func docByKey(docs []larksyncwire.Doc, key string) (larksyncwire.Doc, bool) {
	for _, d := range docs {
		if d.Key == key {
			return d, true
		}
	}
	return larksyncwire.Doc{}, false
}

// A full run reads the documents before the chats, and with chats in the tier each group stops by its share of the
// budget. A chat backlog that could take the whole run (every page a minute, always more) leaves Drive and the wiki
// read, stops by 80% of the budget, and the minutes its messages link to are still read in the last 20%; message
// search, past the chats' share, waits for the next run (the fake fails any path without a handler).
func TestFullRunReadsDocumentsBeforeChatsAndSharesTheBudget(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierFull)
	b.Budget = 10 * time.Minute
	chatsUntil := testNow.Add(8 * time.Minute)
	p.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_busy", "name": "Busy"}}})
	var pages atomic.Int32
	var docsBeforeChats, readLate atomic.Bool
	p.handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		n := pages.Add(1)
		if n == 1 {
			docsBeforeChats.Store(p.count("/open-apis/drive/v1/files") > 0 && p.count("/open-apis/wiki/v2/spaces") > 0)
		}
		if !clk.now().Before(chatsUntil) {
			readLate.Store(true)
		}
		clk.advance(time.Minute)
		text := "chatter"
		if n == 1 {
			text = "notes: https://tenant.feishu.cn/minutes/obcnM10000000000"
		}
		id := "om_" + strconv.Itoa(int(n))
		writeData(w, map[string]any{"items": []any{textMsg(id, "oc_busy", "ou_peer", text, testNow.Add(-24*time.Hour+time.Duration(n)*time.Minute))},
			"has_more": true, "page_token": "p" + strconv.Itoa(int(n)+1)})
	})
	p.data("/open-apis/minutes/v1/minutes/obcnM10000000000", map[string]any{"minute": map[string]any{"title": "Standup", "create_time": msgTime(testNow.Add(-2 * time.Hour)), "url": "https://tenant.feishu.cn/minutes/obcnM10000000000"}})
	p.handle("/open-apis/minutes/v1/minutes/obcnM10000000000/transcript", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Speaker 1: hello\n"))
	})

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Partial {
		t.Error("not partial, want the chat backlog and message search left for the next run")
	}
	if !docsBeforeChats.Load() {
		t.Error("the chats were read before Drive and the wiki")
	}
	for _, key := range []string{larksyncwire.KeyDoc + "dox000000000004xxxxxxxxxxxx", larksyncwire.KeyDoc + "doxM", larksyncwire.KeyMinute + "obcnM10000000000"} {
		if d, ok := docByKey(res.Docs, key); !ok || d.Body == "" {
			t.Errorf("%s = %+v (found %v), want read despite the chat backlog", key, d, ok)
		}
	}
	if readLate.Load() || pages.Load() != 8 || len(res.Messages) != 8 {
		t.Errorf("chat pages read %d (late %v), messages %d: want 8 pages, all before 80%% of the budget", pages.Load(), readLate.Load(), len(res.Messages))
	}
	if res.Cursors["im:oc_busy"] == "" {
		t.Errorf("cursors = %v, want the busy chat's finished pages kept", res.Cursors)
	}
}

// The documents' share applies only with chats in the tier. A Drive document that takes 7 minutes of a 10-minute
// budget stops the documents of a full_with_im run (past its 6-minute share: the wiki waits and the chat is read),
// while a docs_standard run, which reads no chats, goes on to the wiki in the same run.
func TestDocumentsShareAppliesOnlyWithChats(t *testing.T) {
	for _, tier := range []string{larksyncwire.TierDocs, larksyncwire.TierFull} {
		t.Run(tier, func(t *testing.T) {
			clk := &fakeClock{t: testNow}
			p := newDocPlatform(t, clk)
			s := newTestSyncer(t, clk)
			b := binding(p.fakeOpen, "primary~a1", tier)
			b.Budget = 10 * time.Minute
			p.handle("/open-apis/docx/v1/documents/dox000000000004xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
				clk.advance(7 * time.Minute)
				writeData(w, map[string]any{"document": map[string]any{"revision_id": p.rev.Load(), "title": "Plan"}})
			})
			if tier == larksyncwire.TierFull {
				p.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_a"}}})
				p.data("/open-apis/im/v1/messages", map[string]any{"items": []any{textMsg("om_1", "oc_a", "ou_peer", "hi", testNow.Add(-time.Hour))}})
				emptySearch(p.fakeOpen)
			}

			res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
			if err != nil {
				t.Fatal(err)
			}
			_, wiki := docByKey(res.Docs, larksyncwire.KeyDoc+"doxM") // doxM is only in the wiki
			if tier == larksyncwire.TierDocs {
				if res.Partial || !wiki {
					t.Errorf("partial %v, wiki doc read %v: want the wiki read in the same run", res.Partial, wiki)
				}
				return
			}
			if !res.Partial || wiki || p.count("/open-apis/wiki/v2/spaces") != 0 {
				t.Errorf("partial %v, wiki doc read %v, wiki listed %d times: want the wiki left for the next run", res.Partial, wiki, p.count("/open-apis/wiki/v2/spaces"))
			}
			if len(res.Messages) != 1 || res.Cursors["im:oc_a"] == "" {
				t.Errorf("messages %+v cursors %v, want the chat read after the documents' share", res.Messages, res.Cursors)
			}
		})
	}
}

// Mock suite A, module part: one run reads every kind of document; the same docx reached through Drive and through
// a wiki node is one Doc with both sources, keyed by its obj_token and known by its node token too.
func TestDocumentsDriveWikiAndContent(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	idx := newMemIndex()

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	a, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000004xxxxxxxxxxxx")
	if !ok {
		t.Fatalf("docs = %+v", res.Docs)
	}
	if a.Kind != "docs" || a.ObjType != "docx" || a.Revision != 1 || a.Title != "Plan" || a.Body != wantDocxMarkdown || a.BodyHash != hashOf(wantDocxMarkdown) {
		t.Errorf("dox000000000004xxxxxxxxxxxx = %+v", a)
	}
	if a.URL != "https://tenant.feishu.cn/docx/dox000000000004xxxxxxxxxxxx" || !slices.Equal(a.Aliases, []string{"wikN"}) {
		t.Errorf("dox000000000004xxxxxxxxxxxx url %q aliases %v, want its own link and the node token", a.URL, a.Aliases)
	}
	if got := entries(a.Sources); !slices.Equal(got, []string{b.Key + "/drive", b.Key + "/wiki"}) {
		t.Errorf("dox000000000004xxxxxxxxxxxx sources = %v", got)
	}
	if p.blocks.Load() != 1 || p.count("/open-apis/docx/v1/documents/dox000000000004xxxxxxxxxxxx") != 1 {
		t.Errorf("dox000000000004xxxxxxxxxxxx read %d times, meta %d times, want once each", p.blocks.Load(), p.count("/open-apis/docx/v1/documents/dox000000000004xxxxxxxxxxxx"))
	}
	m, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxM")
	if !ok || m.URL != "https://tenant.feishu.cn/wiki/wik000000000007xxxxxxxxxxxx" || !slices.Equal(m.Aliases, []string{"wik000000000007xxxxxxxxxxxx"}) || m.Body != "child body" || m.Revision != 4 {
		t.Errorf("doxM = %+v", m)
	}
	sh, _ := docByKey(res.Docs, larksyncwire.KeyDoc+"sht000000000004xxxxxxx")
	if want := "## Q1\n\n| Month | Sales |\n| --- | --- |\n| Jan | 10 |\n"; sh.Body != want {
		t.Errorf("sheet body = %q, want %q", sh.Body, want)
	}
	bt, _ := docByKey(res.Docs, larksyncwire.KeyDoc+"bscB")
	if want := "## Tasks\n\n| Done | Task |\n| --- | --- |\n| true | Write tests |\n"; bt.Body != want || bt.ObjType != "bitable" {
		t.Errorf("bitable = %+v", bt)
	}
	nv, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"never")
	if !ok || nv.Body != "" || nv.Revision != 0 || nv.Title != "Never read" {
		t.Errorf("unreadable doc = %+v, want its title at revision 0", nv)
	}
	if od, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"old"); !ok || od.Body != "old body" || od.Revision != 7 {
		t.Errorf("a document older than any backfill window = %+v, want read by the first complete walk", od)
	}
	if res.Cursors["drive"] != secs(testNow.Add(-10*time.Minute)) || res.Cursors["wiki:sp1"] != secs(testNow.Add(-10*time.Minute)) ||
		res.Cursors["drive:full"] != "1" || res.Cursors["wiki:sp1:full"] != "1" {
		t.Errorf("cursors = %v", res.Cursors)
	}
	rec, ok := idx.get(larksyncwire.KeyDoc + "dox000000000004xxxxxxxxxxxx")
	if !ok || rec.Revision != 1 || rec.BodyHash != a.BodyHash || rec.Kind != "doc" || len(rec.Sources) != 2 {
		t.Errorf("index record = %+v", rec)
	}
}

// Mock suite A, module part: the revision state machine across runs and bindings. Revision 1 is new; revision 2 is
// newer and handed over again; a binding that still reads revision 1 (late) hands nothing over and only adds its
// source; the same revision through another binding only adds its source.
func TestRevisionsAcrossRunsAndBindings(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	bA := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	bB := binding(p.fakeOpen, "sync2~a2", larksyncwire.TierDocs)
	bB.AccountID = "feishu:tenant_y:ou_other"
	key := larksyncwire.KeyDoc + "dox000000000004xxxxxxxxxxxx"
	idx := newMemIndex()

	res, err := s.Run(t.Context(), bA, staticToken("tok"), nil, idx)
	if _, ok := docByKey(res.Docs, key); err != nil || !ok {
		t.Fatalf("run 1: %v %+v", err, res.Docs)
	}
	cursors := res.Cursors

	p.rev.Store(2)
	res, err = s.Run(t.Context(), bA, staticToken("tok"), cursors, idx)
	d, ok := docByKey(res.Docs, key)
	if err != nil || !ok || d.Revision != 2 || d.Body != "## Goals" {
		t.Fatalf("run 2 (newer): %v %+v", err, d)
	}
	if rec, _ := idx.get(key); rec.Revision != 2 {
		t.Fatalf("index after run 2 = %+v", rec)
	}
	if _, again := docByKey(res.Docs, larksyncwire.KeyDoc+"doxM"); again {
		t.Error("an unchanged document was handed over again")
	}

	// Binding B still sees revision 1.
	p.rev.Store(1)
	blocks := p.blocks.Load()
	res, err = s.Run(t.Context(), bB, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := docByKey(res.Docs, key); ok {
		t.Fatal("a stale revision was handed over")
	}
	if p.blocks.Load() != blocks {
		t.Error("a stale revision's body was read")
	}
	rec, _ := idx.get(key)
	if rec.Revision != 2 || rec.BodyHash != hashOf("## Goals") {
		t.Errorf("a stale revision overwrote the index: %+v", rec)
	}
	if got := entries(rec.Sources); !slices.Equal(got, []string{bA.Key + "/drive", bA.Key + "/wiki", bB.Key + "/drive", bB.Key + "/wiki"}) {
		t.Errorf("sources = %v", got)
	}

	// The same revision through B again: nothing handed over, nothing new to write for doxA.
	p.rev.Store(2)
	res, err = s.Run(t.Context(), bB, staticToken("tok"), nil, idx)
	if _, ok := docByKey(res.Docs, key); err != nil || ok {
		t.Fatalf("same revision: %v %+v", err, res.Docs)
	}
	if got, _ := idx.get(key); len(got.Sources) != 4 || got.Revision != 2 {
		t.Errorf("record = %+v", got)
	}
}

// An index that stages (the manager's) gets the records through Stage, never Put: the manager writes them with the
// cursors and the handed-over content in one transaction.
func TestRunStagesIndexRecordsWhenTheIndexCan(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	idx := &stagingIndex{memIndex: newMemIndex(), t: t}
	res, err := s.Run(t.Context(), binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs), staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.staged) != len(res.Docs) || len(idx.recs) != 0 {
		t.Fatalf("staged %d records for %d docs, index holds %d", len(idx.staged), len(res.Docs), len(idx.recs))
	}
}

// Minutes are found through links in messages (and Drive), read with their transcript, and keyed by their token.
func TestMinutesFromAMessageLink(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_a"}}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_a", "ou_peer", "notes: https://tenant.feishu.cn/minutes/obcnM10000000000.", testNow.Add(-time.Hour)),
	}})
	emptySearch(f)
	f.data("/open-apis/drive/v1/files", map[string]any{"files": []any{
		map[string]any{"token": "obcnM20000000000", "name": "Standup", "type": "minutes", "url": "https://tenant.feishu.cn/minutes/obcnM20000000000", "modified_time": secs(testNow.Add(-time.Hour))},
	}})
	f.data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})
	created := testNow.Add(-2 * time.Hour)
	for _, tok := range []string{"obcnM10000000000", "obcnM20000000000"} {
		f.data("/open-apis/minutes/v1/minutes/"+tok, map[string]any{"minute": map[string]any{"title": "Meeting " + tok, "create_time": msgTime(created), "url": "https://tenant.feishu.cn/minutes/" + tok}})
		f.handle("/open-apis/minutes/v1/minutes/"+tok+"/transcript", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("need_speaker") != "true" || r.URL.Query().Get("file_format") != "txt" {
				t.Errorf("transcript query %v", r.URL.Query())
			}
			_, _ = w.Write([]byte("Speaker 1: hello\n"))
		})
	}

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	m1, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM10000000000")
	if !ok || m1.Kind != "meetings" || m1.ObjType != "minutes" || m1.Body != "Speaker 1: hello" || m1.Revision != created.Unix() || m1.Title != "Meeting obcnM10000000000" {
		t.Fatalf("minute 1 = %+v (docs %+v)", m1, res.Docs)
	}
	if got := entries(m1.Sources); !slices.Equal(got, []string{b.Key + "/message_link"}) {
		t.Errorf("minute 1 sources = %v", got)
	}
	m2, ok := docByKey(res.Docs, larksyncwire.KeyMinute+"obcnM20000000000")
	if !ok || !slices.Equal(entries(m2.Sources), []string{b.Key + "/drive"}) {
		t.Errorf("minute 2 = %+v", m2)
	}
}

// Cloud document links shared in messages (including docs outside the owner's Drive root) are followed with the user
// token: docx/sheet/bitable/wiki convert to Markdown, readable text files (.md/.txt) download into the body, non-text
// files keep metadata only, all deduplicate by obj_token + revision and record message_link in sources[].
func TestLinkedCloudDocsInMessages(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	idx := newMemIndex()

	edited := secs(testNow.Add(-10 * time.Minute))
	var docxRev atomic.Int64
	docxRev.Store(3)

	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_dm", "name": "Peer", "chat_mode": "p2p"},
	}})
	cardContent, _ := json.Marshal(map[string]any{
		"header": map[string]any{"title": map[string]any{"content": "Shared doc"}},
		"elements": []any{
			map[string]any{"tag": "action", "actions": []any{
				map[string]any{"tag": "button", "url": "https://my.feishu.cn/docx/dox000000000008xxxxxxxxxxxx"},
			}},
		},
	})
	cardMsg := map[string]any{
		"message_id":  "om_card",
		"chat_id":     "oc_dm",
		"msg_type":    "interactive",
		"create_time": msgTime(testNow.Add(-25 * time.Minute)),
		"sender":      map[string]string{"id": "ou_peer", "sender_type": "user"},
		"body":        map[string]string{"content": string(cardContent)},
	}
	shareText := "Cloud docs shared:\n" +
		"1. https://my.feishu.cn/docx/dox000000000050xxxxxxxxxxxx，请查收\n" +
		"2. https://my.feishu.cn/file/boxMd10000000000\n" +
		"3. https://my.feishu.cn/file/boxTxt1000000000\n" +
		"4. https://my.feishu.cn/file/boxPdf1000000000\n" +
		"5. https://my.feishu.cn/sheets/sht000000000006xxxxxxx?sheet=s1\n" +
		"6. https://my.feishu.cn/base/bsc000000000001xxxxxxxxxxxx\n" +
		"7. https://my.feishu.cn/wiki/wik000000000013xxxxxxxxxxxx\n"
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_share", "oc_dm", "ou_peer", shareText, testNow.Add(-30*time.Minute)),
		cardMsg,
	}})
	emptySearch(f)
	emptyDocs(f) // My Space root is empty: all linked docs are shared from elsewhere.

	f.handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "wik000000000013xxxxxxxxxxxx" {
			t.Errorf("unexpected wiki token %q", r.URL.Query().Get("token"))
		}
		writeData(w, map[string]any{"node": map[string]any{
			"node_token":    "wik000000000013xxxxxxxxxxxx",
			"obj_token":     "doxWiki1",
			"obj_type":      "docx",
			"title":         "Shared Wiki Doc",
			"obj_edit_time": edited,
		}})
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequestDocs []struct {
				DocToken string `json:"doc_token"`
				DocType  string `json:"doc_type"`
			} `json:"request_docs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		all := map[string]map[string]any{
			"dox000000000050xxxxxxxxxxxx": {"doc_token": "dox000000000050xxxxxxxxxxxx", "doc_type": "docx", "title": "Shared Report", "latest_modify_time": edited, "url": "https://my.feishu.cn/docx/dox000000000050xxxxxxxxxxxx"},
			"dox000000000008xxxxxxxxxxxx": {"doc_token": "dox000000000008xxxxxxxxxxxx", "doc_type": "docx", "title": "Card Doc", "latest_modify_time": edited, "url": "https://my.feishu.cn/docx/dox000000000008xxxxxxxxxxxx"},
			"boxMd10000000000":            {"doc_token": "boxMd10000000000", "doc_type": "file", "title": "summary.md", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxMd10000000000"},
			"boxTxt1000000000":            {"doc_token": "boxTxt1000000000", "doc_type": "file", "title": "notes.TXT", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxTxt1000000000"},
			"boxPdf1000000000":            {"doc_token": "boxPdf1000000000", "doc_type": "file", "title": "slides.pdf", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxPdf1000000000"},
			"sht000000000006xxxxxxx":      {"doc_token": "sht000000000006xxxxxxx", "doc_type": "sheet", "title": "Metrics", "latest_modify_time": edited, "url": "https://my.feishu.cn/sheets/sht000000000006xxxxxxx"},
			"bsc000000000001xxxxxxxxxxxx": {"doc_token": "bsc000000000001xxxxxxxxxxxx", "doc_type": "bitable", "title": "Tracker", "latest_modify_time": edited, "url": "https://my.feishu.cn/base/bsc000000000001xxxxxxxxxxxx"},
		}
		var metas []any
		for _, rd := range body.RequestDocs {
			if m, ok := all[rd.DocToken]; ok {
				metas = append(metas, m)
			}
		}
		writeData(w, map[string]any{"metas": metas})
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000050xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"document": map[string]any{"revision_id": docxRev.Load(), "title": "Shared Report"}})
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000050xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "dox000000000050xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": "dox000000000050xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": "shared docx body"}},
			}}},
		}})
	})
	for _, pair := range [][2]string{{"dox000000000008xxxxxxxxxxxx", "card docx body"}, {"doxWiki1", "wiki docx body"}} {
		id, text := pair[0], pair[1]
		f.data("/open-apis/docx/v1/documents/"+id, map[string]any{"document": map[string]any{"revision_id": 2, "title": id}})
		f.data("/open-apis/docx/v1/documents/"+id+"/blocks", map[string]any{"items": []any{
			map[string]any{"block_id": id, "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": id, "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": text}},
			}}},
		}})
	}
	f.handle("/open-apis/drive/v1/files/boxMd10000000000/download", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("\xef\xbb\xbf# Daily Notes\n\nAll good.\n"))
	})
	f.handle("/open-apis/drive/v1/files/boxTxt1000000000/download", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("plain text line"))
	})
	f.data("/open-apis/sheets/v3/spreadsheets/sht000000000006xxxxxxx/sheets/query", map[string]any{"sheets": []any{
		map[string]any{"sheet_id": "s1", "title": "Summary", "resource_type": "sheet"},
	}})
	f.data("/open-apis/sheets/v2/spreadsheets/sht000000000006xxxxxxx/values/s1!A1:T200", map[string]any{"valueRange": map[string]any{"values": [][]any{{"Key", "Val"}, {"A", 1}}}})
	f.data("/open-apis/bitable/v1/apps/bsc000000000001xxxxxxxxxxxx/tables", map[string]any{"items": []any{map[string]any{"table_id": "t1", "name": "Items"}}})
	f.data("/open-apis/bitable/v1/apps/bsc000000000001xxxxxxxxxxxx/tables/t1/records/search", map[string]any{"items": []any{map[string]any{"fields": map[string]any{"Name": "Row1"}}}})

	res, err := s.Run(t.Context(), b, staticToken("user-tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	for _, hdr := range f.authHeaders() {
		if hdr != "Bearer user-tok" {
			t.Fatalf("unexpected auth header %q", hdr)
		}
	}

	d1, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000050xxxxxxxxxxxx")
	if !ok || d1.ObjType != "docx" || d1.Title != "Shared Report" || d1.Body != "shared docx body" || d1.Revision != 3 || d1.URL != "https://my.feishu.cn/docx/dox000000000050xxxxxxxxxxxx" {
		t.Fatalf("dox000000000050xxxxxxxxxxxx = %+v", d1)
	}
	if got := entries(d1.Sources); !slices.Equal(got, []string{b.Key + "/message_link"}) {
		t.Errorf("dox000000000050xxxxxxxxxxxx sources = %v", got)
	}
	dc, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000008xxxxxxxxxxxx")
	if !ok || dc.Body != "card docx body" {
		t.Fatalf("dox000000000008xxxxxxxxxxxx = %+v", dc)
	}
	dw, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"doxWiki1")
	if !ok || dw.Body != "wiki docx body" || !slices.Equal(dw.Aliases, []string{"wik000000000013xxxxxxxxxxxx"}) || !slices.Equal(entries(dw.Sources), []string{b.Key + "/message_link"}) {
		t.Fatalf("doxWiki1 = %+v", dw)
	}
	md, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"boxMd10000000000")
	if !ok || md.ObjType != "file" || md.Title != "summary.md" || md.Body != "# Daily Notes\n\nAll good." || md.Note != "" {
		t.Fatalf("boxMd10000000000 = %+v", md)
	}
	txt, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"boxTxt1000000000")
	if !ok || txt.Body != "plain text line" {
		t.Fatalf("boxTxt1000000000 = %+v", txt)
	}
	pdf, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"boxPdf1000000000")
	if !ok || pdf.ObjType != "file" || pdf.Title != "slides.pdf" || pdf.Body != "" || !strings.Contains(pdf.Note, "non-text") {
		t.Fatalf("boxPdf1000000000 = %+v", pdf)
	}
	if n := f.count("/open-apis/drive/v1/files/boxPdf1000000000/download"); n != 0 {
		t.Errorf("non-text pdf was downloaded %d times", n)
	}
	sh, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"sht000000000006xxxxxxx")
	if !ok || !strings.Contains(sh.Body, "## Summary") {
		t.Fatalf("sht000000000006xxxxxxx = %+v", sh)
	}
	bt, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"bsc000000000001xxxxxxxxxxxx")
	if !ok || !strings.Contains(bt.Body, "Row1") {
		t.Fatalf("bsc000000000001xxxxxxxxxxxx = %+v", bt)
	}

	// Second run with the same revisions: deduplicated by obj_token + revision, zero downloads repeated.
	mdBefore := f.count("/open-apis/drive/v1/files/boxMd10000000000/download")
	blocksBefore := f.count("/open-apis/docx/v1/documents/dox000000000050xxxxxxxxxxxx/blocks")
	res2, err := s.Run(t.Context(), b, staticToken("user-tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Docs) != 0 {
		t.Fatalf("second run emitted duplicate docs: %+v", res2.Docs)
	}
	if f.count("/open-apis/drive/v1/files/boxMd10000000000/download") != mdBefore || f.count("/open-apis/docx/v1/documents/dox000000000050xxxxxxxxxxxx/blocks") != blocksBefore {
		t.Errorf("unchanged linked docs were re-downloaded")
	}

	// Revision bump on doxShare1: only doxShare1 is re-read and emitted.
	docxRev.Store(4)
	res3, err := s.Run(t.Context(), b, staticToken("user-tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Docs) != 1 || res3.Docs[0].Key != larksyncwire.KeyDoc+"dox000000000050xxxxxxxxxxxx" || res3.Docs[0].Revision != 4 {
		t.Fatalf("revision bump docs = %+v", res3.Docs)
	}
}

// Unreadable linked documents (403 forbidden, download/export disabled, wiki forbidden, oversized file) record their
// reason in Note at revision 0 without blocking other documents in the same run; once permission is granted later, the
// readable revision replaces the stub.
func TestLinkedCloudDocsUnreadableRecordedWithoutBlocking(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	idx := newMemIndex()

	edited := secs(testNow.Add(-5 * time.Minute))
	var allowDoc atomic.Bool

	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_dm", "name": "Peer", "chat_mode": "p2p"},
	}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_dm", "ou_peer",
			"1. https://my.feishu.cn/docx/dox000000000003xxxxxxxxxxxx\n"+
				"2. https://my.feishu.cn/file/boxNoExport00000\n"+
				"3. https://my.feishu.cn/wiki/wik000000000002xxxxxxxxxxxx\n"+
				"4. https://my.feishu.cn/file/boxHuge000000000\n"+
				"5. https://my.feishu.cn/docx/dox000000000039xxxxxxxxxxxx",
			testNow.Add(-10*time.Minute)),
	}})
	emptySearch(f)
	emptyDocs(f)

	f.handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 131006, "permission denied")
	})
	f.handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, map[string]any{
			"metas": []any{
				map[string]any{"doc_token": "boxNoExport00000", "doc_type": "file", "title": "secret.md", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxNoExport00000"},
				map[string]any{"doc_token": "boxHuge000000000", "doc_type": "file", "title": "huge.txt", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxHuge000000000"},
				map[string]any{"doc_token": "dox000000000039xxxxxxxxxxxx", "doc_type": "docx", "title": "Readable Doc", "latest_modify_time": edited, "url": "https://my.feishu.cn/docx/dox000000000039xxxxxxxxxxxx"},
			},
			"failed_list": []any{
				map[string]any{"token": "dox000000000003xxxxxxxxxxxx", "code": 1061004},
			},
		})
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx", func(w http.ResponseWriter, _ *http.Request) {
		if !allowDoc.Load() {
			writeCode(w, http.StatusForbidden, 1770032, "forbidden")
			return
		}
		writeData(w, map[string]any{"document": map[string]any{"revision_id": 5, "title": "Unlocked Doc"}})
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx/blocks", func(w http.ResponseWriter, _ *http.Request) {
		if !allowDoc.Load() {
			writeCode(w, http.StatusForbidden, 1770032, "forbidden")
			return
		}
		writeData(w, map[string]any{"items": []any{
			map[string]any{"block_id": "dox000000000003xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": "dox000000000003xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": "now readable"}},
			}}},
		}})
	})
	f.handle("/open-apis/docx/v1/documents/dox000000000003xxxxxxxxxxxx/raw_content", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1770032, "forbidden")
	})
	f.handle("/open-apis/drive/v1/files/boxNoExport00000/download", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusForbidden, 1061004, "export disabled")
	})
	f.handle("/open-apis/drive/v1/files/boxHuge000000000/download", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "99999999")
		w.WriteHeader(http.StatusOK)
	})
	f.data("/open-apis/docx/v1/documents/dox000000000039xxxxxxxxxxxx", map[string]any{"document": map[string]any{"revision_id": 2, "title": "Readable Doc"}})
	f.data("/open-apis/docx/v1/documents/dox000000000039xxxxxxxxxxxx/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "dox000000000039xxxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
		map[string]any{"block_id": "p1", "parent_id": "dox000000000039xxxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "still read"}},
		}}},
	}})

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("per-document unreadable errors should not fail the run: %+v", res.Errors)
	}
	for _, want := range []struct{ key, substr string }{
		{larksyncwire.KeyDoc + "dox000000000003xxxxxxxxxxxx", "forbidden"},
		{larksyncwire.KeyDoc + "boxNoExport00000", "export disabled"},
		{larksyncwire.KeyDoc + "wik000000000002xxxxxxxxxxxx", "permission denied"},
		{larksyncwire.KeyDoc + "boxHuge000000000", "too large"},
	} {
		d, ok := docByKey(res.Docs, want.key)
		if !ok || d.Revision != 0 || d.Body != "" || !strings.Contains(d.Note, want.substr) {
			t.Errorf("%s = %+v, want rev 0 and Note containing %q", want.key, d, want.substr)
		}
	}
	okDoc, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"dox000000000039xxxxxxxxxxxx")
	if !ok || okDoc.Body != "still read" || okDoc.Note != "" {
		t.Fatalf("dox000000000039xxxxxxxxxxxx = %+v", okDoc)
	}

	// Once permission is granted later, dox403 supersedes the revision-0 stub cleanly.
	allowDoc.Store(true)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	unlocked, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"dox000000000003xxxxxxxxxxxx")
	if !ok || unlocked.Revision != 5 || unlocked.Body != "now readable" || unlocked.Note != "" {
		t.Fatalf("unlocked dox000000000003xxxxxxxxxxxx = %+v", unlocked)
	}
}

// Drive file download rate limits (1061045) back off and retry, and a missing scope on one linked doc type reports
// ErrKindScope without blocking other link types in the same run.
func TestLinkedCloudDocsDownloadRateLimitAndScopeIsolation(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)

	edited := secs(testNow.Add(-5 * time.Minute))
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_1", "ou_peer",
			"https://my.feishu.cn/sheets/sht000000000005xxxxxxx https://my.feishu.cn/file/boxRetry10000000",
			testNow.Add(-5*time.Minute)),
	}})
	emptySearch(f)
	emptyDocs(f)
	f.data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{
		map[string]any{"doc_token": "sht000000000005xxxxxxx", "doc_type": "sheet", "title": "Sheet", "latest_modify_time": edited},
		map[string]any{"doc_token": "boxRetry10000000", "doc_type": "file", "title": "memo.md", "latest_modify_time": edited},
	}})
	f.handle("/open-apis/sheets/v3/spreadsheets/sht000000000005xxxxxxx/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
		writeCode(w, http.StatusBadRequest, 99991672, "missing sheets scope")
	})
	var dlCalls atomic.Int32
	f.handle("/open-apis/drive/v1/files/boxRetry10000000/download", func(w http.ResponseWriter, _ *http.Request) {
		if dlCalls.Add(1) == 1 {
			writeCode(w, http.StatusTooManyRequests, codeDriveDownloadRateLimited, "rate limited")
			return
		}
		_, _ = w.Write([]byte("after retry"))
	})

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || !isScopeGap(res.Errors[0]) || res.Errors[0].Resource != scopeGapResource+"sheet" {
		t.Fatalf("errors = %+v, want a sheet scope gap", res.Errors)
	}
	md, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"boxRetry10000000")
	if !ok || md.Body != "after retry" || dlCalls.Load() != 2 {
		t.Fatalf("boxRetry10000000 = %+v (calls %d)", md, dlCalls.Load())
	}
}

// sheetsScopeRefused is the platform's answer to a sheets read without a sheets scope (code 99991679).
const sheetsScopeRefused = "scope Unauthorized. You do not have permission to perform the requested operation on the resource. " +
	"Please request user re-authorization and try again. required one of these privileges under the user identity: " +
	"[sheets:spreadsheet, drive:drive, sheets:spreadsheet:readonly]"

// A Drive walk refused the sheets scope passes sheets over instead of failing Drive: every other document still
// counts and the cursors move, no other sheet is asked for that run, the refused sheet waits in the pending-link
// queue and the run reports one sheet scope gap. Once the authorization changes the sheet is read from the queue.
func TestDriveSheetScopeSkipsOnlySheets(t *testing.T) {
	clk := &fakeClock{t: testNow}
	p := newDocPlatform(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(p.fakeOpen, "primary~a1", larksyncwire.TierDocs)
	b.AuthorizedAt = testNow.Add(-time.Hour)
	b.GrantedScopes = slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(sc string) bool { return sc == "sheets:spreadsheet:read" })
	idx := newMemIndex()
	edited := secs(testNow.Add(-10 * time.Minute))
	p.handle("/open-apis/drive/v1/files", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("folder_token") != "" {
			t.Errorf("folder %q", r.URL.Query().Get("folder_token"))
		}
		// shtT comes after the refused shtS: it must not be asked for (the fake fails any path without a handler).
		writeData(w, map[string]any{"files": []any{
			map[string]any{"token": "sht000000000004xxxxxxx", "name": "Numbers", "type": "sheet", "url": "https://tenant.feishu.cn/sheets/sht000000000004xxxxxxx", "modified_time": edited},
			map[string]any{"token": "dox000000000004xxxxxxxxxxxx", "name": "Plan", "type": "docx", "url": "https://tenant.feishu.cn/docx/dox000000000004xxxxxxxxxxxx", "modified_time": edited},
			map[string]any{"token": "sht000000000007xxxxxxx", "name": "More numbers", "type": "sheet", "url": "https://tenant.feishu.cn/sheets/sht000000000007xxxxxxx", "modified_time": edited},
			map[string]any{"token": "cutB", "name": "Base", "type": "shortcut", "modified_time": edited,
				"shortcut_info": map[string]string{"target_type": "bitable", "target_token": "bscB"}},
		}})
	})
	var sheetsAllowed atomic.Bool
	p.handle("/open-apis/sheets/v3/spreadsheets/sht000000000004xxxxxxx/sheets/query", func(w http.ResponseWriter, _ *http.Request) {
		if !sheetsAllowed.Load() {
			writeCode(w, http.StatusBadRequest, 99991679, sheetsScopeRefused)
			return
		}
		writeData(w, map[string]any{"sheets": []any{map[string]any{"sheet_id": "s1", "title": "Q1", "resource_type": "sheet"}}})
	})

	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Partial || len(res.Errors) != 1 || !isScopeGap(res.Errors[0]) || res.Errors[0].Resource != scopeGapResource+"sheet" ||
		!strings.Contains(res.Errors[0].Detail, "sheets:spreadsheet:readonly") {
		t.Fatalf("partial %v errors %+v, want only a sheet scope gap naming the sheets scope", res.Partial, res.Errors)
	}
	for _, key := range []string{"dox000000000004xxxxxxxxxxxx", "bscB", "doxM"} {
		if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+key); !ok || d.Body == "" {
			t.Errorf("%s = %+v (found %v), want read despite the refused sheet", key, d, ok)
		}
	}
	for _, key := range []string{"sht000000000004xxxxxxx", "sht000000000007xxxxxxx"} {
		if d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+key); ok {
			t.Errorf("%s handed over without its content: %+v", key, d)
		}
	}
	if n := p.count("/open-apis/sheets/v3/spreadsheets/sht000000000004xxxxxxx/sheets/query"); n != 1 {
		t.Errorf("refused sheet asked %d times, want once", n)
	}
	if res.Cursors["drive"] != edited || res.Cursors["drive:full"] != "1" {
		t.Errorf("cursors = %v, want the Drive walk complete", res.Cursors)
	}
	q := parsePendingLinksState(res.Cursors[larksyncwire.PendingLinksCursor])
	queued := map[string]pendingLink{}
	for _, it := range q.Items {
		queued[it.Token] = it
	}
	for _, tok := range []string{"sht000000000004xxxxxxx", "sht000000000007xxxxxxx"} {
		if it := queued[tok]; it.Status != linkStatusScopeMissing || it.ObjType != "sheet" || it.Title == "" || it.RetryAfter == 0 {
			t.Errorf("%s queued as %+v, want scope_missing with its title and a retry time", tok, it)
		}
	}

	// The owner adds the sheets scope: the next run reads both sheets from the queue and reports no gap.
	clk.advance(10 * time.Minute)
	sheetsAllowed.Store(true)
	p.data("/open-apis/sheets/v3/spreadsheets/sht000000000007xxxxxxx/sheets/query", map[string]any{"sheets": []any{}})
	b.AuthorizedAt = clk.now()
	b.GrantedScopes = larksyncwire.ScopesFor(larksyncwire.TierDocs)
	cursors := mergeTestCursors(nil, res.Cursors)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Errors) != 0 {
		t.Fatalf("after the scope was added: errors %+v", res2.Errors)
	}
	if d, ok := docByKey(res2.Docs, larksyncwire.KeyDoc+"sht000000000004xxxxxxx"); !ok || !strings.Contains(d.Body, "| Jan | 10 |") {
		t.Fatalf("sht000000000004xxxxxxx after the scope was added = %+v (found %v)", d, ok)
	}
	if q := parsePendingLinksState(mergeTestCursors(cursors, res2.Cursors)[larksyncwire.PendingLinksCursor]); len(q.Items) != 0 {
		t.Fatalf("queue after recovery = %+v, want empty", q.Items)
	}
}

// ModeIM runs only IM chats, p2p discovery, and linked cloud docs / minutes in new messages — never Drive or Wiki walks.
func TestIMIncrementalModeSkipsDriveAndWikiAndFollowsLinks(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	b.Mode = larksyncwire.ModeIM

	cursorAt := testNow.Add(-20 * time.Minute)
	edited := secs(testNow.Add(-2 * time.Minute))
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_team", "name": "Team", "chat_mode": "group"},
	}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_new", "oc_team", "ou_peer", "new file: https://my.feishu.cn/file/boxInc1000000000", testNow.Add(-2*time.Minute)),
	}})
	f.handle("/open-apis/search/v2/message", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["chat_type"] != searchChatTypeP2P {
			t.Errorf("ModeIM should only run p2p discovery search, got body %v", body)
		}
		writeData(w, map[string]any{"items": []any{}})
	})
	// Note: /open-apis/drive/v1/files and /open-apis/wiki/v2/spaces are intentionally NOT registered on fakeOpen,
	// so any call to them fails the test.
	f.data("/open-apis/drive/v1/metas/batch_query", map[string]any{"metas": []any{
		map[string]any{"doc_token": "boxInc1000000000", "doc_type": "file", "title": "update.md", "latest_modify_time": edited, "url": "https://my.feishu.cn/file/boxInc1000000000"},
	}})
	f.handle("/open-apis/drive/v1/files/boxInc1000000000/download", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("incremental body"))
	})

	cursors := map[string]string{
		"im:oc_team": msgTime(cursorAt),
		"search:p2p": secs(cursorAt),
	}
	res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, newMemIndex())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].ID != "om_new" {
		t.Fatalf("messages = %+v", res.Messages)
	}
	d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+"boxInc1000000000")
	if !ok || d.Body != "incremental body" || !slices.Equal(entries(d.Sources), []string{b.Key + "/message_link"}) {
		t.Fatalf("linked doc = %+v", d)
	}
	if f.count("/open-apis/drive/v1/files") != 0 || f.count("/open-apis/wiki/v2/spaces") != 0 {
		t.Errorf("Drive or Wiki was walked in ModeIM")
	}

	// ModeIM on a docs_standard binding does nothing at all.
	bDocs := binding(f, "primary~docs", larksyncwire.TierDocs)
	bDocs.Mode = larksyncwire.ModeIM
	resDocs, err := s.Run(t.Context(), bDocs, staticToken("tok"), nil, newMemIndex())
	if err != nil || len(resDocs.Messages) != 0 || len(resDocs.Docs) != 0 {
		t.Fatalf("docs_standard ModeIM = %+v, %v", resDocs, err)
	}
}

func TestSkipWikiSpace(t *testing.T) {
	cases := []struct {
		name  string
		space apiWikiSpace
		want  bool
	}{
		{name: "public team space", space: apiWikiSpace{SpaceID: "sp1", SpaceType: "team", Visibility: "public"}, want: true},
		{name: "public team space case and whitespace", space: apiWikiSpace{SpaceID: "sp2", SpaceType: " TEAM ", Visibility: " Public "}, want: true},
		{name: "private team space", space: apiWikiSpace{SpaceID: "sp3", SpaceType: "team", Visibility: "private"}, want: true},
		{name: "private team space case and whitespace", space: apiWikiSpace{SpaceID: "sp3b", SpaceType: " Team ", Visibility: " Private "}, want: true},
		{name: "team space with omitted visibility", space: apiWikiSpace{SpaceID: "sp10", SpaceType: "team"}, want: true},
		{name: "personal space public", space: apiWikiSpace{SpaceID: "sp4", SpaceType: "person", Visibility: "public"}, want: false},
		{name: "personal space private", space: apiWikiSpace{SpaceID: "sp5", SpaceType: "person", Visibility: "private"}, want: false},
		{name: "personal space omitted visibility", space: apiWikiSpace{SpaceID: "sp6", SpaceType: "person"}, want: false},
		{name: "personal space explicit personal type", space: apiWikiSpace{SpaceID: "sp6b", SpaceType: "personal", Visibility: "private"}, want: false},
		{name: "my_library public", space: apiWikiSpace{SpaceID: "sp7", SpaceType: "my_library", Visibility: "public"}, want: false},
		{name: "my_library private", space: apiWikiSpace{SpaceID: "sp8", SpaceType: "my_library", Visibility: "private"}, want: false},
		{name: "omitted space_type with public visibility", space: apiWikiSpace{SpaceID: "sp9", Visibility: "public"}, want: false},
		{name: "legacy fixture with omitted fields", space: apiWikiSpace{SpaceID: "sp11"}, want: false},
	}
	for _, tc := range cases {
		if got := skipWikiSpace(tc.space); got != tc.want {
			t.Errorf("%s (%+v): skipWikiSpace = %v, want %v", tc.name, tc.space, got, tc.want)
		}
	}
}

// readWiki skips full-tree and incremental walks of all team wiki spaces (space_type=="team", whether visibility is
// public, private, or omitted) across paginated space listings without touching their nodes or advancing pre-existing
// cursors, while still walking personal ("person", "my_library") and legacy omitted-field spaces. Team wiki pages that
// the owner edited/opened or created still enter through time-windowed document search (open_time + creator_ids) and
// team wiki pages linked in messages still enter via readLinkedDocs.
func TestReadWikiSkipsTeamSpacesAcrossPagesAndKeepsExplicitLinks(t *testing.T) {
	clk := &fakeClock{t: testNow}
	f := newFakeOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", larksyncwire.TierFull)
	idx := newMemIndex()

	edited := secs(testNow.Add(-15 * time.Minute))
	f.data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_1", "name": "Team", "chat_mode": "group"},
	}})
	f.data("/open-apis/im/v1/messages", map[string]any{"items": []any{
		textMsg("om_1", "oc_1", "ou_peer", "Please read https://tenant.feishu.cn/wiki/wik000000000010xxxxxxxxxxxx and https://tenant.feishu.cn/wiki/wik000000000009xxxxxxxxxxxx", testNow.Add(-10*time.Minute)),
	}})
	emptySearch(f)
	// Time-windowed doc_wiki/search returns team wiki documents the owner edited (via open_time) and created (via
	// creator_ids + create_time, covering docs created without a client open where last_open_time == 0), without
	// walking the skipped team spaces' /nodes trees.
	w0Start := testNow.Add(-docSearchWindow).Unix()
	f.handle(docSearchPath, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("search body: %v", err)
		}
		ws, we, mode := docSearchRange(t, body)
		inRecentWindow := (ws == w0Start && we == testNow.Unix()) || (we > testNow.Unix() && ws >= testNow.Add(-2*time.Hour).Unix())
		if !inRecentWindow {
			writeData(w, map[string]any{"res_units": []any{}})
			return
		}
		switch mode {
		case "open_time":
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("WIKI", "wik000000000015xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/wiki/wik000000000015xxxxxxxxxxxx", testNow.Add(-15*time.Minute)),
			}})
		case "creator":
			writeData(w, map[string]any{"res_units": []any{
				searchUnitOf("WIKI", "wik000000000014xxxxxxxxxxxx", "DOCX", "https://tenant.feishu.cn/wiki/wik000000000014xxxxxxxxxxxx", testNow.Add(-15*time.Minute)),
			}})
		default:
			writeData(w, map[string]any{"res_units": []any{}})
		}
	})
	f.data("/open-apis/drive/v1/files", map[string]any{"files": []any{}})

	// Three pages of wiki spaces, including a middle page with ONLY skipped team spaces to verify pagination continues
	// to subsequent pages. Team spaces intentionally have NO /nodes handlers registered on fakeOpen, so any attempt to
	// walk them (full or incremental) fails the test immediately.
	f.handle("/open-apis/wiki/v2/spaces", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page_token") {
		case "":
			writeData(w, map[string]any{
				"has_more":   true,
				"page_token": "p2",
				"items": []any{
					map[string]any{"space_id": "sp_pub1", "name": "Company Handbook", "space_type": "team", "visibility": "public"},
					map[string]any{"space_id": "sp_pub_case", "name": "Shared Engineering Wiki", "space_type": "TEAM", "visibility": "Public"},
					map[string]any{"space_id": "sp_priv", "name": "Project Private", "space_type": "team", "visibility": "private"},
				},
			})
		case "p2":
			writeData(w, map[string]any{
				"has_more":   true,
				"page_token": "p3",
				"items": []any{
					map[string]any{"space_id": "sp_pub2", "name": "Regional Benefits", "space_type": "team", "visibility": "public"},
				},
			})
		case "p3":
			writeData(w, map[string]any{
				"has_more": false,
				"items": []any{
					map[string]any{"space_id": "sp_person", "name": "Personal Notes", "space_type": "person", "visibility": "public"},
					map[string]any{"space_id": "sp_mylib", "name": "My Library", "space_type": "my_library", "visibility": "private"},
					map[string]any{"space_id": "sp_legacy", "name": "Legacy Space"},
					map[string]any{"space_id": "sp_team_novis", "name": "Team Without Visibility", "space_type": "team"},
					map[string]any{"space_id": "sp_pub_notype", "name": "Public Without Type", "visibility": "public"},
				},
			})
		default:
			t.Errorf("unexpected wiki spaces page_token %q", r.URL.Query().Get("page_token"))
		}
	})

	keptSpaces := []struct {
		spaceID, nodeToken, docToken, title, body string
	}{
		{"sp_person", "wikPerson", "doxPerson", "Personal Doc", "personal body"},
		{"sp_mylib", "wikMyLib", "doxMyLib", "My Library Doc", "my library body"},
		{"sp_legacy", "wikLegacy", "doxLegacy", "Legacy Doc", "legacy body"},
		{"sp_pub_notype", "wikPubNoType", "doxPubNoType", "Pub No Type Doc", "pub no type body"},
	}
	registerDocx := func(id, title, body string) {
		f.data("/open-apis/docx/v1/documents/"+id, map[string]any{"document": map[string]any{"revision_id": 1, "title": title}})
		f.data("/open-apis/docx/v1/documents/"+id+"/blocks", map[string]any{"items": []any{
			map[string]any{"block_id": id, "block_type": 1, "children": []string{"p1"}},
			map[string]any{"block_id": "p1", "parent_id": id, "block_type": 2, "text": map[string]any{"elements": []any{
				map[string]any{"text_run": map[string]any{"content": body}},
			}}},
		}})
	}
	for _, ks := range keptSpaces {
		ks := ks
		f.data("/open-apis/wiki/v2/spaces/"+ks.spaceID+"/nodes", map[string]any{"items": []any{
			map[string]any{"node_token": ks.nodeToken, "obj_token": ks.docToken, "obj_type": "docx", "title": ks.title, "obj_edit_time": edited},
		}})
		registerDocx(ks.docToken, ks.title, ks.body)
	}

	// Explicitly linked and search-discovered pages belonging to skipped public and private team spaces.
	f.handle("/open-apis/wiki/v2/spaces/get_node", func(w http.ResponseWriter, r *http.Request) {
		switch tok := r.URL.Query().Get("token"); tok {
		case "wik000000000010xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"space_id": "sp_pub1", "node_token": "wik000000000010xxxxxxxxxxxx", "obj_token": "doxPubLinked",
				"obj_type": "docx", "title": "Linked Public Wiki Page", "obj_edit_time": edited,
			}})
		case "wik000000000009xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"space_id": "sp_priv", "node_token": "wik000000000009xxxxxxxxxxxx", "obj_token": "doxPrivLinked",
				"obj_type": "docx", "title": "Linked Private Wiki Page", "obj_edit_time": edited,
			}})
		case "wik000000000015xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"space_id": "sp_priv", "node_token": "wik000000000015xxxxxxxxxxxx", "obj_token": "doxTeamEdited",
				"obj_type": "docx", "title": "Owner Edited Team Wiki Doc", "obj_edit_time": edited,
			}})
		case "wik000000000014xxxxxxxxxxxx":
			writeData(w, map[string]any{"node": map[string]any{
				"space_id": "sp_pub1", "node_token": "wik000000000014xxxxxxxxxxxx", "obj_token": "doxTeamCreated",
				"obj_type": "docx", "title": "Owner Created Team Wiki Doc", "obj_edit_time": edited,
			}})
		default:
			t.Errorf("unexpected get_node token = %q", tok)
		}
	})
	registerDocx("doxPubLinked", "Linked Public Wiki Page", "linked public wiki body")
	registerDocx("doxPrivLinked", "Linked Private Wiki Page", "linked private wiki body")
	registerDocx("doxTeamEdited", "Owner Edited Team Wiki Doc", "owner edited team wiki body")
	registerDocx("doxTeamCreated", "Owner Created Team Wiki Doc", "owner created team wiki body")

	skippedSpaces := []string{"sp_pub1", "sp_pub_case", "sp_priv", "sp_pub2", "sp_team_novis"}
	res, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || res.Partial {
		t.Fatalf("errors %+v partial %v", res.Errors, res.Partial)
	}
	if got := f.count("/open-apis/wiki/v2/spaces"); got != 3 {
		t.Errorf("wiki spaces listed %d times, want 3 pages", got)
	}

	for _, skipped := range skippedSpaces {
		if f.count("/open-apis/wiki/v2/spaces/"+skipped+"/nodes") != 0 {
			t.Errorf("skipped team space %s had /nodes called", skipped)
		}
		if _, ok := res.Cursors["wiki:"+skipped]; ok {
			t.Errorf("skipped team space %s unexpectedly wrote cursor", skipped)
		}
		if _, ok := res.Cursors["wiki:"+skipped+fullSuffix]; ok {
			t.Errorf("skipped team space %s unexpectedly wrote :full cursor", skipped)
		}
	}

	for _, ks := range keptSpaces {
		d, ok := docByKey(res.Docs, larksyncwire.KeyDoc+ks.docToken)
		if !ok || d.Body != ks.body || !slices.Equal(d.Aliases, []string{ks.nodeToken}) || !slices.Equal(entries(d.Sources), []string{b.Key + "/wiki"}) {
			t.Errorf("%s doc = %+v (ok=%v)", ks.spaceID, d, ok)
		}
		if res.Cursors["wiki:"+ks.spaceID] != edited || res.Cursors["wiki:"+ks.spaceID+fullSuffix] != "1" {
			t.Errorf("%s cursors = (%q, %q), want (%q, \"1\")", ks.spaceID, res.Cursors["wiki:"+ks.spaceID], res.Cursors["wiki:"+ks.spaceID+fullSuffix], edited)
		}
	}

	for tok, body := range map[string]string{"doxPubLinked": "linked public wiki body", "doxPrivLinked": "linked private wiki body"} {
		linked, ok := docByKey(res.Docs, larksyncwire.KeyDoc+tok)
		if !ok || linked.Body != body || !slices.Equal(entries(linked.Sources), []string{b.Key + "/message_link"}) {
			t.Fatalf("explicitly linked team wiki doc %s = %+v (ok=%v)", tok, linked, ok)
		}
	}
	for _, want := range []struct{ tok, alias, body string }{
		{"doxTeamEdited", "wik000000000015xxxxxxxxxxxx", "owner edited team wiki body"},
		{"doxTeamCreated", "wik000000000014xxxxxxxxxxxx", "owner created team wiki body"},
	} {
		found, ok := docByKey(res.Docs, larksyncwire.KeyDoc+want.tok)
		if !ok || found.Body != want.body || !slices.Equal(found.Aliases, []string{want.alias}) || !slices.Equal(entries(found.Sources), []string{b.Key + "/doc_search"}) {
			t.Fatalf("search-discovered team wiki doc %s = %+v (ok=%v)", want.tok, found, ok)
		}
	}

	// Second (incremental) run with pre-existing legacy cursors for team spaces (public & private):
	// team spaces must not have /nodes listed and their existing cursors must not advance.
	prevCursors := map[string]string{}
	for k, v := range res.Cursors {
		prevCursors[k] = v
	}
	oldTeamCursor := secs(testNow.Add(-48 * time.Hour))
	for _, legacy := range []string{"sp_pub1", "sp_priv"} {
		prevCursors["wiki:"+legacy] = oldTeamCursor
		prevCursors["wiki:"+legacy+fullSuffix] = "1"
	}
	clk.advance(time.Hour)
	res2, err := s.Run(t.Context(), b, staticToken("tok"), prevCursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Errors) != 0 || res2.Partial || len(res2.Docs) != 0 {
		t.Fatalf("second run = errors %+v partial %v docs %+v", res2.Errors, res2.Partial, res2.Docs)
	}
	for _, skipped := range skippedSpaces {
		if f.count("/open-apis/wiki/v2/spaces/"+skipped+"/nodes") != 0 {
			t.Errorf("second run called /nodes for skipped team space %s", skipped)
		}
		if _, ok := res2.Cursors["wiki:"+skipped]; ok {
			t.Errorf("second run advanced cursor for skipped team space %s", skipped)
		}
		if _, ok := res2.Cursors["wiki:"+skipped+fullSuffix]; ok {
			t.Errorf("second run advanced :full cursor for skipped team space %s", skipped)
		}
	}
}
