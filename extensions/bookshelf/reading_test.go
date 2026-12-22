package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// mixedChapter has what makes page lengths uneven when pages are cut by characters: runs of one-line dialogue, a
// paragraph longer than a page, Latin text.
func mixedChapter() Chapter {
	var ps []string
	for i := 0; i < 12; i++ {
		ps = append(ps, fmt.Sprintf("“第%d句。”", i))
	}
	ps = append(ps, strings.Repeat("一段很长很长的叙述，绵延不绝。", 60)) // 900 runes
	for i := 0; i < 6; i++ {
		ps = append(ps, strings.Repeat("中等长度的段落，", 9))
	}
	ps = append(ps, strings.Repeat("A quick brown fox jumps over the lazy dog. ", 20))
	for i := 0; i < 8; i++ {
		ps = append(ps, "“嗯。”")
	}
	ps = append(ps, strings.Repeat("收尾。", 30))
	return Chapter{Title: "混排", Paragraphs: ps}
}

// shownLines is how many lines a page's text takes in lines of lineChars, counted from the text drawn (indents and
// all) rather than by Paginate's own count.
func shownLines(text string, lineChars int) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		u := 0
		for _, r := range line {
			u += width(r)
		}
		n += lines(u, lineChars*2)
	}
	return n
}

// Every page but a chapter's last takes the page's lines, give or take one, whatever the paragraphs are like; no text
// is lost or repeated; each page starts at the character offset it claims.
func TestPagesAreEven(t *testing.T) {
	c := mixedChapter()
	flat := []rune(strings.Join(c.Paragraphs, "\n") + "\n")
	for _, m := range []Measure{{LineChars: panelLineChars, Lines: panelLines}, MeasureFor(600, pageLineChars), MeasureFor(1500, pageLineChars)} {
		pages := Paginate(c, m)
		if len(pages) < 2 {
			t.Fatalf("%+v: %d pages", m, len(pages))
		}
		var got []string
		for i, p := range pages {
			n := shownLines(p.Text(), m.LineChars)
			if n > m.Lines || (i+1 < len(pages) && n < m.Lines-1) {
				t.Errorf("%+v: page %d takes %d lines: %q", m, i, n, p.Text())
			}
			if !strings.HasPrefix(string(flat[p.Start:]), p.Paragraphs[0]) {
				t.Errorf("%+v: page %d starts at %d, not at its text", m, i, p.Start)
			}
			if utf8.RuneCountInString(p.Text()) > 3100 {
				t.Errorf("page %d of %d runes", i, utf8.RuneCountInString(p.Text()))
			}
			if p.Cont && strings.HasPrefix(p.Text(), " ") {
				t.Errorf("page %d goes on with a space: %q", i, clip(p.Text(), 20))
			}
			got = append(got, p.Paragraphs...)
		}
		// dialogue opening with a CJK quote is indented like any Chinese paragraph
		if !strings.HasPrefix(pages[0].Text(), indent+"“第0句") {
			t.Errorf("dialogue not indented: %q", clip(pages[0].Text(), 12))
		}
		if joined, want := strings.Join(got, ""), strings.Join(c.Paragraphs, ""); joined != want {
			t.Fatalf("%+v: text lost or repeated", m)
		}
	}
	// a page of the widest setting still goes out as View strings the hub takes
	for _, p := range Paginate(c, MeasureFor(1500, pageLineChars)) {
		for _, s := range pieces(p.Text(), textMost) {
			if utf8.RuneCountInString(s) > textMost {
				t.Fatalf("piece of %d runes", utf8.RuneCountInString(s))
			}
		}
	}
}

// novelApp is an app over a shelf of one novel whose chapters take several pages.
func novelApp(t *testing.T) (*App, string, *Book) {
	t.Helper()
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "长篇.txt"), []byte(zhNovel(4, 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, books, t.TempDir())
	list, err := a.Lib.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	b, err := a.Lib.Open(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return a, list[0].ID, b
}

type turner struct {
	t     *testing.T
	a     *App
	panel bool
	ui    int
}

func (r turner) do(state, action string) (*wire.ActionResult, *wire.View) {
	r.t.Helper()
	q := req(state, action, r.ui)
	if r.panel {
		q = panelReq(state, action)
		q.UIVersion = r.ui
	}
	var res *wire.ActionResult
	var err error
	if r.panel {
		res, err = r.a.PanelAction(context.Background(), q)
	} else {
		res, err = r.a.Action(context.Background(), q)
	}
	if err != nil || res == nil {
		r.t.Fatalf("%s: %+v %v", action, res, err)
	}
	if res.View != nil {
		checkView(r.t, res.View, false)
	}
	return res, res.View
}

// The bar of buttons is the first thing on every reading page, the same buttons in the same order from the book's
// first page to its last, so it never moves; Next and Previous go on across chapters, and only say so at the book's ends.
func TestReadBarStaysPutAndTurnsAcrossChapters(t *testing.T) {
	for _, tc := range []turner{{panel: true, ui: 18}, {panel: false, ui: 18}, {panel: false, ui: 3}} {
		t.Run(fmt.Sprintf("panel=%v,ui=%d", tc.panel, tc.ui), func(t *testing.T) {
			a, id, b := novelApp(t)
			tc.t, tc.a = t, a
			_, v := tc.do("", "open:"+id)
			bar := v.Sections[0].Items
			var titles []string
			for _, c := range bar {
				titles = append(titles, c.Title)
			}
			want := []string{"上一页", "下一页"}
			if tc.ui < 8 {
				want = append(want, "目录")
			} else if l := pageSec(v).Link; l == nil || l.Title != "目录" || l.Action.ID != "toc" {
				t.Fatalf("no 目录 beside the chapter's title: %+v", pageSec(v))
			}
			if !reflect.DeepEqual(titles, want) || len(v.Sections) != 2 {
				t.Fatalf("bar %v, sections %d", titles, len(v.Sections))
			}
			if res, _ := tc.do(v.State, "prev"); res.Toast != "已经是第一页" {
				t.Fatalf("prev on the first page: %+v", res)
			}

			type at struct {
				ch       int
				page, of int
				text     string
			}
			var seen []at
			for i := 0; ; i++ {
				if i > 500 {
					t.Fatal("never reached the end")
				}
				if !reflect.DeepEqual(v.Sections[0].Items, bar) {
					t.Fatalf("the bar changed on page %d: %+v", i, v.Sections[0].Items)
				}
				st := decodeState(v.State)
				var p, n int
				footer := pageSec(v).Footer
				if _, err := fmt.Sscanf(strings.TrimPrefix(footer, "本章 "), "%d/%d", &p, &n); err != nil {
					t.Fatalf("footer %q: %v", footer, err)
				}
				if pageSec(v).Title != clip(b.Chapters[st.Chapter].Title, 60) {
					t.Fatalf("title %q in chapter %d", pageSec(v).Title, st.Chapter)
				}
				seen = append(seen, at{st.Chapter, p, n, pageText(v)})
				res, next := tc.do(v.State, "next")
				if next == nil {
					if !strings.Contains(res.Toast, "最后一页") || st.Chapter != len(b.Chapters)-1 || p != n {
						t.Fatalf("stopped at chapter %d page %d/%d: %+v", st.Chapter, p, n, res)
					}
					break
				}
				v = next
			}
			// next went through every page in order: a chapter's last page, then the next chapter's first
			for i := 1; i < len(seen); i++ {
				prev, cur := seen[i-1], seen[i]
				switch {
				case cur.ch == prev.ch && cur.page == prev.page+1:
				case cur.ch == prev.ch+1 && prev.page == prev.of && cur.page == 1:
				default:
					t.Fatalf("next from %+v went to %+v", prev, cur)
				}
			}
			if seen[len(seen)-1].ch != len(b.Chapters)-1 {
				t.Fatal("did not reach the last chapter")
			}
			// and back: Previous walks the same pages in reverse, from a chapter's first page to the last page before it
			for i := len(seen) - 2; i >= 0; i-- {
				_, v = tc.do(v.State, "prev")
				if !reflect.DeepEqual(v.Sections[0].Items, bar) {
					t.Fatal("the bar changed going back")
				}
				if got := pageText(v); got != seen[i].text {
					t.Fatalf("prev to page %d of chapter %d: %q, want %q", seen[i].page, seen[i].ch, clip(got, 20), clip(seen[i].text, 20))
				}
			}
		})
	}
}

// The table of contents marks the chapter being read and how far into it; its chapter buttons go to a chapter's start.
func TestTOCMarksTheChapterAndMovesByChapter(t *testing.T) {
	a, id, b := novelApp(t)
	tc := turner{t: t, a: a, ui: 18}
	_, v := tc.do("", "open:"+id)
	_, v = tc.do(v.State, "ch:2")
	_, v = tc.do(v.State, "next")
	_, toc := tc.do(v.State, "toc")
	var marked []wire.Component
	for _, r := range rows(toc) {
		if r.Badge != nil {
			marked = append(marked, r)
		}
	}
	if len(marked) != 1 || marked[0].Key != "c2" || !strings.HasPrefix(marked[0].Value, "2/") {
		t.Fatalf("marked %+v", marked)
	}
	if toc.Sections[0].Items[0].Title != "继续读" || !hasButton(toc, "下一章") || !hasButton(toc, "上一章") {
		t.Fatalf("toc bar %+v", toc.Sections[0])
	}
	_, back := tc.do(toc.State, "back")
	if pageText(back) != pageText(v) {
		t.Fatal("继续读 did not come back to the page")
	}
	_, next := tc.do(toc.State, "chnext")
	if st := decodeState(next.State); st.Chapter != 3 || st.Offset != 0 {
		t.Fatalf("下一章 to %+v", st)
	}
	_, prev := tc.do(toc.State, "chprev")
	if st := decodeState(prev.State); st.Chapter != 1 || st.Offset != 0 {
		t.Fatalf("上一章 to %+v", st)
	}
	_, end := tc.do(next.State, fmt.Sprintf("ch:%d", len(b.Chapters)-1))
	_, last := tc.do(end.State, "toc")
	if res, _ := tc.do(last.State, "chnext"); res.Toast != "已经是最后一章" {
		t.Fatalf("下一章 at the last: %+v", res)
	}
}

// Progress written by 0.2.1 (a chapter and the offset of a 600-character page's start, pages cut by characters) opens
// on the page holding that character, on the full page and in the panel; the offset is kept as it was, so going back
// and forth between the two layouts never walks it back.
func TestOldProgressKeepsItsPlace(t *testing.T) {
	a, id, b := novelApp(t)
	e, _, _ := a.Lib.Find(id)
	// 0.2.1's pages of the novel's chapter 2 (its own Paginate: paragraphs to 600 characters) started at multiples of
	// 11 paragraphs of 54 characters and their separators; the fourth page's start:
	const chapter = 2
	old := 3 * 11 * (utf8.RuneCountInString(b.Chapters[chapter].Paragraphs[0]) + 1)
	saved := map[string]any{"books": map[string]any{id: map[string]any{
		"title": b.Title, "rel": e.Rel, "chapter": chapter, "offset": old, "page": 3,
		"chapter_title": b.Chapters[chapter].Title, "percent": 0.5, "updated": "2026-12-14T10:00:00Z",
	}}}
	raw, _ := json.Marshal(saved)
	if err := os.WriteFile(a.Store.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	flat := []rune(strings.Join(b.Chapters[chapter].Paragraphs, "\n") + "\n")
	holds := func(v *wire.View) {
		t.Helper()
		st := decodeState(v.State)
		if st.Chapter != chapter || st.Offset != old {
			t.Fatalf("opened at %+v, left at chapter %d offset %d", st, chapter, old)
		}
		// the page shows the character the reader had reached
		next := string(flat[old : old+10])
		if !strings.Contains(pageText(v), next) {
			t.Fatalf("page %q does not hold %q", clip(pageText(v), 30), next)
		}
		if p, _ := a.Store.Get(id); p.Chapter != chapter || p.Offset != old {
			t.Fatalf("saved %+v", p)
		}
	}
	// the shelf's continue, the panel opening on the book read last, a panel state the browser remembered from 0.2.1
	shelf := render(t, a, "")
	holds(act(t, a, shelf, rows(shelf)[0].Action.ID))
	for i := 0; i < 3; i++ {
		holds(panelRender(t, a, ""))
		holds(panelRender(t, a, fmt.Sprintf(`{"v":"read","b":%q,"c":%d,"o":%d}`, id, chapter, old)))
		holds(render(t, a, fmt.Sprintf(`{"v":"read","b":%q,"c":%d,"o":%d}`, id, chapter, old)))
	}
	// an offset past the chapter's end (the book was edited) opens its last page
	v := render(t, a, fmt.Sprintf(`{"v":"read","b":%q,"c":%d,"o":%d}`, id, chapter, len(flat)+500))
	if !strings.HasPrefix(pageSec(v).Footer, "本章 ") || decodeState(v.State).Offset >= len(flat) {
		t.Fatalf("past the end: %q %+v", pageSec(v).Footer, decodeState(v.State))
	}
}

// The side panel's page fills a column about 480 x 800 px (0.3.0's took 16 lines of 26 and drew about 11): 24 lines
// of 30 characters, every page but a chapter's last.
func TestPanelPageFillsTheColumn(t *testing.T) {
	a, id, b := novelApp(t)
	tc := turner{t: t, a: a, panel: true, ui: 18}
	_, v := tc.do("", "open:"+id)
	_, v = tc.do(v.State, "ch:2")
	pages := Paginate(b.Chapters[2], Measure{LineChars: panelLineChars, Lines: panelLines})
	if len(pages) < 3 {
		t.Fatalf("%d pages", len(pages))
	}
	for i, p := range pages[:len(pages)-1] {
		if n := shownLines(p.Text(), panelLineChars); n < panelLines-1 || n > panelLines {
			t.Fatalf("page %d takes %d lines", i, n)
		}
	}
	if n := utf8.RuneCountInString(pageText(v)); n < 600 {
		t.Fatalf("a panel page of %d characters", n)
	}
}

// More text / Less text / Default on the table of contents change the page's length in that layout only, keep it across
// restarts, and the page being read stays the one holding the character reached.
func TestPageLengthAdjusts(t *testing.T) {
	a, id, b := novelApp(t)
	panel := turner{t: t, a: a, panel: true, ui: 18}
	_, v := panel.do("", "open:"+id)
	_, v = panel.do(v.State, "ch:2")
	_, v = panel.do(v.State, "next")
	_, v = panel.do(v.State, "next")
	at := decodeState(v.State)
	flat := []rune(strings.Join(b.Chapters[2].Paragraphs, "\n") + "\n")
	reached := string(flat[at.Offset : at.Offset+10])

	footer := func(toc *wire.View) string {
		for _, s := range toc.Sections {
			if s.Title == "页长" {
				return s.Footer
			}
		}
		t.Fatalf("no 页长 on the table of contents: %+v", toc.Sections)
		return ""
	}
	_, toc := panel.do(v.State, "toc")
	if !strings.Contains(footer(toc), "每页 24 行") || hasButton(toc, "默认") {
		t.Fatalf("toc 页长 %q", footer(toc))
	}
	res, toc := panel.do(toc.State, "len:+")
	if res.Toast != "每页 28 行" || !strings.Contains(footer(toc), "每页 28 行") || !hasButton(toc, "默认") {
		t.Fatalf("多一点: %q %q", res.Toast, footer(toc))
	}
	_, back := panel.do(toc.State, "back")
	if st := decodeState(back.State); st.Chapter != 2 || st.Offset != at.Offset || !strings.Contains(pageText(back), reached) {
		t.Fatalf("after 多一点 at %+v, was %+v", st, at)
	}
	pages := Paginate(b.Chapters[2], Measure{LineChars: panelLineChars, Lines: 28})
	if got := pages[PageOf(pages, at.Offset)].Paragraphs[0]; !strings.Contains(pageText(back), got) {
		t.Fatal("the page is not laid out in 28 lines")
	}

	// the full page keeps its own length
	page := turner{t: t, a: a, ui: 18}
	_, full := page.do(back.State, "toc")
	if !strings.Contains(footer(full), "整页每页 15 行") {
		t.Fatalf("full page 页长 %q", footer(full))
	}

	// kept across a restart; the ends say so; Default goes back to the settings
	a2 := &App{Lib: a.Lib, Store: &Store{Path: a.Store.Path}, PageChars: 600, Now: a.Now}
	panel2 := turner{t: t, a: a2, panel: true, ui: 18}
	_, toc = panel2.do(back.State, "toc")
	if !strings.Contains(footer(toc), "每页 28 行") {
		t.Fatalf("after a restart %q", footer(toc))
	}
	for i := 0; i < 5; i++ {
		var next *wire.View
		if res, next = panel2.do(toc.State, "len:+"); next != nil {
			toc = next
		}
	}
	if res.Toast != "已经是最长" || !strings.Contains(footer(toc), "每页 40 行") {
		t.Fatalf("most: %q %q", res.Toast, footer(toc))
	}
	for i := 0; i < 9; i++ {
		var next *wire.View
		if res, next = panel2.do(toc.State, "len:-"); next != nil {
			toc = next
		}
	}
	if res.Toast != "已经是最短" || !strings.Contains(footer(toc), "每页 8 行") {
		t.Fatalf("least: %q %q", res.Toast, footer(toc))
	}
	a2.PanelLines = 32 // the settings' default
	res, toc = panel2.do(toc.State, "len:0")
	if res.Toast != "每页 32 行" || hasButton(toc, "默认") || a2.Store.Pref("panel_lines") != 0 {
		t.Fatalf("默认: %q %q", res.Toast, footer(toc))
	}
	_, back = panel2.do(toc.State, "back")
	if st := decodeState(back.State); st.Offset != at.Offset || !strings.Contains(pageText(back), reached) {
		t.Fatalf("after 默认 at %+v", st)
	}
	// the books' progress is still there next to the choice
	if p, ok := (&Store{Path: a.Store.Path}).Get(id); !ok || p.Chapter != 2 || p.Offset != at.Offset {
		t.Fatalf("progress %+v %v", p, ok)
	}
}

// A progress file from 0.2.x / 0.3.0 (books only) reads as before, and saving a choice keeps the books in it.
func TestStoreKeepsBooksAndPrefs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	if err := os.WriteFile(path, []byte(`{"books": {"x": {"title": "t", "chapter": 3, "offset": 120}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: path}
	if err := s.SetPref("panel_lines", 28); err != nil {
		t.Fatal(err)
	}
	again := &Store{Path: path}
	if p, ok := again.Get("x"); !ok || p.Chapter != 3 || p.Offset != 120 || again.Pref("panel_lines") != 28 {
		t.Fatalf("%+v %v %d", p, ok, again.Pref("panel_lines"))
	}
}
