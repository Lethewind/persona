package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// shelfDir is a folder with a GBK txt, an epub (in a subfolder) and things that are not books.
func shelfDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel string, b []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("测试小说.txt", gbk(t, zhNovel(3, 30)))
	write("古文/古文三篇.epub", makeEPUB3(t))
	write("notes.md", []byte("not a book"))
	write(".hidden/secret.txt", []byte("hidden"))
	return dir
}

func newApp(t *testing.T, books, data string) *App {
	t.Helper()
	clock := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	return &App{Lib: &Library{Dir: books}, Store: &Store{Path: filepath.Join(data, "progress.json")}, PageChars: 600,
		Now: func() time.Time { clock = clock.Add(time.Minute); return clock }}
}

func req(state, action string, v int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: pageShelf, State: state, Action: action, Placement: "nav_page", Size: "full", UIVersion: v}}
}

func render(t *testing.T, a *App, state string) *wire.View {
	t.Helper()
	v, err := a.Render(context.Background(), req(state, "", 3))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v, false)
	return v
}

func act(t *testing.T, a *App, v *wire.View, action string) *wire.View {
	t.Helper()
	res, err := a.Action(context.Background(), req(v.State, action, 3))
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || res.View == nil {
		t.Fatalf("%s: no view (%+v)", action, res)
	}
	checkView(t, res.View, false)
	return res.View
}

// checkView holds a View to what the hub accepts (the SDK's check, the same schema the hub validates against).
func checkView(t *testing.T, v *wire.View, compact bool) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := exttest.CheckView(raw, compact); err != nil {
		t.Fatalf("view not drawable: %v\n%s", err, raw)
	}
}

func rows(v *wire.View) []wire.Component {
	var out []wire.Component
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == "row" {
				out = append(out, c)
			}
		}
	}
	return out
}

func hasButton(v *wire.View, title string) bool {
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == "button" && strings.HasPrefix(c.Title, title) {
				return true
			}
		}
	}
	return false
}

// pageSec is a reading page's text: the last section (the bar of buttons is above it).
func pageSec(v *wire.View) wire.Section { return v.Sections[len(v.Sections)-1] }

// pageText is a reading page's words, without the indents and line breaks.
func pageText(v *wire.View) string {
	var b strings.Builder
	for _, c := range pageSec(v).Items {
		b.WriteString(strings.NewReplacer(indent, "", "\n", "").Replace(c.Text))
	}
	return b.String()
}

func TestShelfListsBooks(t *testing.T) {
	a := newApp(t, shelfDir(t), t.TempDir())
	v := render(t, a, "")
	r := rows(v)
	if len(r) != 2 {
		t.Fatalf("want 2 books, got %+v", r)
	}
	if r[0].Title != "古文三篇" || r[0].Subtitle != "佚名 · EPUB" || r[1].Title != "测试小说" || r[1].Subtitle != "张三 · TXT" || r[1].Value != "未读" {
		t.Fatalf("rows %+v", r)
	}
}

func TestReadPageTurnTOCAndResume(t *testing.T) {
	books, data := shelfDir(t), t.TempDir()
	a := newApp(t, books, data)
	shelf := render(t, a, "")
	novel := rows(shelf)[1]

	v := act(t, a, shelf, novel.Action.ID)
	if v.Title != "测试小说" || pageSec(v).Title != "开头" {
		t.Fatalf("opened at %q / %q", v.Title, pageSec(v).Title)
	}
	// 开头 is one page: Next goes on into 第一章
	v = act(t, a, v, "next")
	if pageSec(v).Title != "第一章 风起" || !strings.HasPrefix(pageSec(v).Footer, "本章 1/") {
		t.Fatalf("at %q %q", pageSec(v).Title, pageSec(v).Footer)
	}
	first := pageText(v)
	v = act(t, a, v, "next")
	if !strings.HasPrefix(pageSec(v).Footer, "本章 2/") || pageText(v) == first {
		t.Fatalf("page 2: %q", pageSec(v).Footer)
	}
	if n := len([]rune(pageText(v))); n > 600+600/10 {
		t.Fatalf("page has %d runes", n)
	}
	back := act(t, a, v, "prev")
	if pageText(back) != first {
		t.Fatal("prev did not come back")
	}
	v = act(t, a, back, "next") // page 2 again: where we leave it
	page2 := pageText(v)

	toc := act(t, a, v, "toc")
	tr := rows(toc)
	if len(tr) != 4 || tr[1].Title != "第一章 风起" || tr[1].Badge == nil || tr[1].Badge.Text != "在读" {
		t.Fatalf("toc %+v", tr)
	}
	ch3 := act(t, a, toc, tr[3].Action.ID)
	if pageSec(ch3).Title != "第三章 风起" {
		t.Fatalf("toc jump to %q", pageSec(ch3).Title)
	}
	// prev across a chapter: the last page of 第二章
	last2 := act(t, a, ch3, "prev")
	if pageSec(last2).Title != "第二章 风起" || strings.HasPrefix(pageSec(last2).Footer, "本章 1/") {
		t.Fatalf("prev across chapter: %q %q", pageSec(last2).Title, pageSec(last2).Footer)
	}
	// back to 第一章 page 2 through the table of contents and next
	toc = act(t, a, last2, "toc")
	v = act(t, a, toc, rows(toc)[1].Action.ID)
	v = act(t, a, v, "next")
	if pageText(v) != page2 {
		t.Fatal("not on page 2")
	}

	// a new process (the hub restarted the extension): the shelf puts the novel first and opens it where it was
	b := newApp(t, books, data)
	shelf = render(t, b, "")
	if shelf.Sections[1].Title != "最近在读" || rows(shelf)[0].Title != "测试小说" || rows(shelf)[0].Value == "未读" {
		t.Fatalf("shelf after reading: %+v", shelf.Sections)
	}
	if !hasButton(shelf, "继续读《测试小说》") {
		t.Fatal("no continue button")
	}
	v = act(t, b, shelf, rows(shelf)[0].Action.ID)
	if pageSec(v).Title != "第一章 风起" || pageText(v) != page2 {
		t.Fatalf("resumed at %q %q", pageSec(v).Title, pageSec(v).Footer)
	}

	// the last-read book moves to the top
	epub := rows(shelf)[1]
	act(t, b, shelf, epub.Action.ID)
	shelf = render(t, b, "")
	if rows(shelf)[0].Title != "古文三篇" || rows(shelf)[1].Title != "测试小说" {
		t.Fatalf("order %+v", rows(shelf))
	}
}

func TestEndsOfBook(t *testing.T) {
	a := newApp(t, shelfDir(t), t.TempDir())
	shelf := render(t, a, "")
	v := act(t, a, shelf, rows(shelf)[0].Action.ID) // 古文三篇, at its start
	res, err := a.Action(context.Background(), req(v.State, "prev", 3))
	if err != nil || res.Toast != "已经是第一页" {
		t.Fatalf("%+v %v", res, err)
	}
	for i := 0; i < 10 && pageSec(v).Title != "陋室铭"; i++ {
		v = act(t, a, v, "next")
	}
	if pageSec(v).Title != "陋室铭" || !hasButton(v, "下一页") || !strings.Contains(pageSec(v).Footer, "100%") || !strings.Contains(pageText(v), "全书完") {
		t.Fatalf("end: %q %q", pageSec(v).Title, pageSec(v).Footer)
	}
	res, err = a.Action(context.Background(), req(v.State, "next", 3))
	if err != nil || res.View != nil || !strings.Contains(res.Toast, "最后一页") {
		t.Fatalf("next at the end: %+v %v", res, err)
	}
}

func TestMissingFolderAndBook(t *testing.T) {
	a := newApp(t, filepath.Join(t.TempDir(), "nope"), t.TempDir())
	v := render(t, a, "")
	if !strings.Contains(v.Sections[0].Items[1].Text, "personad extension sandbox bookshelf off") {
		t.Fatalf("%+v", v)
	}
	a = newApp(t, shelfDir(t), t.TempDir())
	v = render(t, a, State{View: "read", Book: "000000000000"}.encode())
	if v.Sections[0].Title != "找不到这本书" {
		t.Fatalf("%+v", v)
	}
	// a book whose file is not a real epub
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "bad.epub"), []byte("junk"), 0o644)
	a = newApp(t, dir, t.TempDir())
	shelf := render(t, a, "")
	v = act(t, a, shelf, rows(shelf)[0].Action.ID)
	if !strings.HasPrefix(v.Sections[0].Title, "打不开") {
		t.Fatalf("%+v", v.Sections[0])
	}
}

func TestOnlyReadsBooks(t *testing.T) {
	books := shelfDir(t)
	before := snapshot(t, books)
	a := newApp(t, books, t.TempDir())
	shelf := render(t, a, "")
	for _, r := range rows(shelf) {
		v := act(t, a, shelf, r.Action.ID)
		act(t, a, v, "next")
		act(t, a, v, "toc")
	}
	if after := snapshot(t, books); after != before {
		t.Fatalf("book folder changed:\n%s\n%s", before, after)
	}
}

// snapshot is every file's path, size, mode, time and hash.
func snapshot(t *testing.T, dir string) string {
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		info, _ := d.Info()
		b.WriteString(p + " " + info.Mode().String() + " " + info.ModTime().String())
		if !d.IsDir() {
			raw, _ := os.ReadFile(p)
			h := sha256.Sum256(raw)
			b.Write(h[:])
		}
		b.WriteString("\n")
		return nil
	})
	return b.String()
}

func TestCard(t *testing.T) {
	books, data := shelfDir(t), t.TempDir()
	a := newApp(t, books, data)
	cardReq := func(v int) *ext.UIRequest {
		return &ext.UIRequest{UIParams: wire.UIParams{Contribution: cardID, Placement: "overview_card", Size: "compact", UIVersion: v}}
	}
	v, _ := a.Card(context.Background(), cardReq(3))
	checkView(t, v, true)
	if !strings.Contains(v.Sections[0].Items[0].Text, "还没开始读") {
		t.Fatalf("%+v", v)
	}
	shelf := render(t, a, "")
	r := act(t, a, shelf, rows(shelf)[1].Action.ID)
	r = act(t, a, r, "next")
	v, _ = a.Card(context.Background(), cardReq(3))
	checkView(t, v, true)
	row := v.Sections[0].Items[0]
	if row.Title != "《测试小说》" || row.Action == nil || row.Action.Push == nil || row.Action.Push.UI != pageShelf {
		t.Fatalf("card %+v", row)
	}
	// the push opens the page where the book was left
	cont := render(t, a, row.Action.Push.State)
	if pageText(cont) != pageText(r) {
		t.Fatal("card does not continue where left")
	}
	v, _ = a.Card(context.Background(), cardReq(2))
	checkView(t, v, true)
	if v.Sections[0].Items[0].Action != nil {
		t.Fatal("a push for an app before UI v3")
	}
}

func TestPageCharsSetting(t *testing.T) {
	books := shelfDir(t)
	a := newApp(t, books, t.TempDir())
	a.PageChars = 300
	shelf := render(t, a, "")
	v := act(t, a, shelf, rows(shelf)[1].Action.ID)
	v = act(t, a, v, "next")
	// pages are filled by lines: 300 characters are 8 lines of 40, which hold four of the novel's 54-character
	// paragraphs (two lines each)
	if n, want := len([]rune(pageText(v))), MeasureFor(300, pageLineChars).Lines; n > 300 || want != 8 || strings.Count(pageSec(v).Items[0].Text, "\n") != 3 {
		t.Fatalf("page of %d runes (%d lines) with page_chars 300: %q", n, want, pageSec(v).Items[0].Text)
	}
}

func TestExpandDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := ExpandDir("~/Books"); got != filepath.Join(home, "Books") && !strings.HasSuffix(got, "/Books") {
		t.Fatalf("%q", got)
	}
	if got := ExpandDir("/srv/books/"); got != "/srv/books" {
		t.Fatalf("%q", got)
	}
}

// TestConformance runs the program over the process protocol the way the hub does: handshake, every ui
// contribution drawn in its slot and checked, snake_case keys, exit when the hub goes away. Then it pages through
// a book with ui.action calls and changes the folder through the settings.
func TestConformance(t *testing.T) {
	books := shelfDir(t)
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `, "page_chars": 600}`)
	exttest.Check(t, manifest, exttest.Serve(t, program(&App{})), cfg)

	h := exttest.Start(t, manifest, exttest.Serve(t, program(&App{})), cfg)
	var shelf wire.View
	if err := h.Call("ui.render", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 3}, &shelf); err != nil {
		t.Fatal(err)
	}
	if len(rows(&shelf)) != 2 {
		t.Fatalf("shelf over the protocol: %+v", shelf)
	}
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 3,
		State: shelf.State, Action: rows(&shelf)[0].Action.ID}, &res); err != nil {
		t.Fatal(err)
	}
	if res.View == nil || res.View.Title != "古文三篇" {
		t.Fatalf("open over the protocol: %+v", res)
	}
	// an app of UI version 1 gets a page it can draw too
	if err := h.Call("ui.action", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 1,
		State: res.View.State, Action: "next"}, &res); err != nil || res.View == nil {
		t.Fatalf("v1 next: %+v %v", res, err)
	}
}

func TestSettingsChangeFolder(t *testing.T) {
	other := t.TempDir()
	_ = os.WriteFile(filepath.Join(other, "另一本.txt"), []byte("第一章 甲\n正文\n第二章 乙\n正文"), 0o644)
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(other) + `}`)
	h := exttest.Start(t, manifest, exttest.Serve(t, program(&App{})), cfg)
	var shelf wire.View
	if err := h.Call("ui.render", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 3}, &shelf); err != nil {
		t.Fatal(err)
	}
	if r := rows(&shelf); len(r) != 1 || r[0].Title != "另一本" {
		t.Fatalf("%+v", shelf)
	}
	if !strings.Contains(shelf.Sections[len(shelf.Sections)-1].Footer, other) {
		t.Fatal("footer does not name the folder")
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }
