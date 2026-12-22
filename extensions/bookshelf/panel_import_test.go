package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func panelReq(state, action string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: panelID, State: state, Action: action, Placement: "side_panel", Size: "full", UIVersion: 15}}
}

func panelRender(t *testing.T, a *App, state string) *wire.View {
	t.Helper()
	v, err := a.PanelRender(context.Background(), panelReq(state, ""))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v, false)
	return v
}

func panelAct(t *testing.T, a *App, v *wire.View, action string) *wire.View {
	t.Helper()
	res, err := a.PanelAction(context.Background(), panelReq(v.State, action))
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("%s: %+v %v", action, res, err)
	}
	checkView(t, res.View, false)
	return res.View
}

// The side panel opens on the book read last, where it was left now, laid out for a narrow column.
func TestPanelResumesTheBookReadLast(t *testing.T) {
	a := newApp(t, shelfDir(t), t.TempDir())
	// nothing read yet: the shelf, with the import button
	v := panelRender(t, a, "")
	if len(rows(v)) != 2 || !hasButton(v, "导入书") {
		t.Fatalf("panel shelf: %+v", v)
	}
	// read the novel on the shelf page, two pages in
	shelf := render(t, a, "")
	var novel string
	for _, r := range rows(shelf) {
		if r.Title == "测试小说" {
			novel = r.Action.ID
		}
	}
	page := act(t, a, act(t, a, act(t, a, shelf, novel), "next"), "next")
	at := decodeState(page.State)

	v = panelRender(t, a, "")
	st := decodeState(v.State)
	if v.Title != "测试小说" || st.Book != at.Book || st.Chapter != at.Chapter || st.Offset > at.Offset {
		t.Fatalf("the panel did not open where the book was left: %+v, left at %+v", st, at)
	}
	if n := utf8.RuneCountInString(pageText(v)); n > panelLines*panelLineChars+60 {
		t.Fatalf("a panel page of %d characters", n)
	}
	if !hasButton(v, "下一页") || hasButton(v, "书架") || !strings.Contains(pageSec(v).Footer, "·") || pageSec(v).Link == nil {
		t.Fatalf("panel words: %+v", v.Sections)
	}
	// turning in the panel saves the place; a remembered state opens at the place saved since
	stale := v.State
	next := panelAct(t, a, v, "next")
	again := panelRender(t, a, stale)
	if again.State != next.State {
		t.Fatalf("a remembered panel state did not follow the book: %s, want %s", again.State, next.State)
	}
	// the shelf in the panel, and a book opened from it stays in the panel's layout
	list := panelAct(t, a, next, "shelf")
	if !hasButton(list, "导入书") || len(rows(list)) != 2 {
		t.Fatalf("panel shelf: %+v", list)
	}
	opened := panelAct(t, a, list, rows(list)[0].Action.ID)
	toc := panelAct(t, a, opened, "toc")
	if !hasButton(toc, "书架") || hasButton(toc, "回书架") {
		t.Fatalf("the panel's table of contents: %+v", toc)
	}
	if decodeState(toc.State).View != "toc" || decodeState(panelRender(t, a, toc.State).State).View != "toc" {
		t.Fatalf("the panel's table of contents: %s", toc.State)
	}
}

func writeFile(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestImportNeverReplacesABook(t *testing.T) {
	books := shelfDir(t)
	lib := &Library{Dir: books}
	up := t.TempDir()
	before, _ := os.ReadFile(filepath.Join(books, "测试小说.txt"))
	src := writeFile(t, up, "a", []byte("第一章 新\n正文"))
	got, err := lib.Import("测试小说.txt", src)
	if err != nil || got != "测试小说 (2).txt" {
		t.Fatalf("same name: %q %v", got, err)
	}
	if after, _ := os.ReadFile(filepath.Join(books, "测试小说.txt")); string(after) != string(before) {
		t.Fatal("the book already there was replaced")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("the upload stays: %v", err)
	}
	got, _ = lib.Import(`C:\down\测试小说.txt`, writeFile(t, up, "b", []byte("x")))
	if got != "测试小说 (3).txt" {
		t.Fatalf("third: %q", got)
	}
	if _, err := lib.Import("scan.pdf", writeFile(t, up, "c", []byte("%PDF"))); err != errNotBook {
		t.Fatalf("a pdf: %v", err)
	}
	big := writeFile(t, up, "d", nil)
	if err := os.Truncate(big, maxBookBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.Import("big.epub", big); err == nil {
		t.Fatal("a book over 200 MB was imported")
	}
	// a folder that is not there yet is made
	fresh := &Library{Dir: filepath.Join(t.TempDir(), "Books")}
	if got, err := fresh.Import(".hidden.epub", writeFile(t, up, "e", makeEPUB3(t))); err != nil || got != "hidden.epub" {
		t.Fatalf("into a new folder: %q %v", got, err)
	}
}

// Import books over the protocol, the way the hub sends it: files in the data directory, the shelf back with them on it.
func TestImportOverTheProtocol(t *testing.T) {
	books := shelfDir(t)
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `}`)
	h := exttest.Start(t, manifest, exttest.Serve(t, program(&App{})), cfg)
	var shelf wire.View
	if err := h.Call("ui.render", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 15}, &shelf); err != nil {
		t.Fatal(err)
	}
	var button *wire.Component
	for _, s := range shelf.Sections {
		for i, c := range s.Items {
			if c.Type == "button" && c.Title == "导入书" {
				button = &s.Items[i]
			}
		}
	}
	if button == nil || button.Action == nil || !button.Action.Upload {
		t.Fatalf("no import button asking for files: %+v", shelf)
	}
	up := t.TempDir()
	files := []wire.UIFile{
		{Name: "新书.txt", Size: 20, Path: writeFile(t, up, "1", []byte("第一章 开头\n新书正文"))},
		{Name: "古文三篇.epub", Size: 0, Path: writeFile(t, up, "2", makeEPUB3(t))},
		{Name: "scan.pdf", Size: 4, Path: writeFile(t, up, "3", []byte("%PDF"))},
	}
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 15,
		State: shelf.State, Action: "import", Files: files}, &res); err != nil {
		t.Fatal(err)
	}
	if res.Toast != "导入了 2 本：新书.txt、古文三篇.epub；没导入：scan.pdf（只能导入 .epub 和 .txt）" {
		t.Fatalf("toast: %q", res.Toast)
	}
	titles := map[string]bool{}
	for _, r := range rows(res.View) {
		titles[r.Title] = true
	}
	if !titles["新书"] || len(rows(res.View)) != 4 {
		t.Fatalf("the shelf after importing: %+v", rows(res.View))
	}
	if _, err := os.Stat(filepath.Join(books, "古文三篇.epub")); err != nil {
		t.Fatalf("the epub of the same name as one in a subfolder: %v", err)
	}
	// an app that does not upload sends the action without files: it is told where to
	if err := h.Call("ui.action", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 11,
		State: shelf.State, Action: "import"}, &res); err != nil || !strings.Contains(res.Toast, "网页版") {
		t.Fatalf("no files: %+v %v", res, err)
	}
}

// The side panel declares the same upload as the shelf page, and its shelf (Continue, Reading) has Import books:
// over the protocol it never replaces a book of the same name and answers the panel's shelf with the new books on it.
func TestPanelImportOverTheProtocol(t *testing.T) {
	var m struct {
		Contributes struct {
			UI []struct {
				ID     string          `json:"id"`
				Upload json.RawMessage `json:"upload"`
			} `json:"ui"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	var shelfUp, panelUp json.RawMessage
	for _, u := range m.Contributes.UI {
		switch u.ID {
		case pageShelf:
			shelfUp = u.Upload
		case panelID:
			panelUp = u.Upload
		}
	}
	if len(panelUp) == 0 || string(panelUp) != string(shelfUp) {
		t.Fatalf("the side panel's upload %s, the shelf's %s", panelUp, shelfUp)
	}

	books := shelfDir(t)
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `}`)
	h := exttest.Start(t, manifest, exttest.Serve(t, program(&App{})), cfg)
	params := func(state, action string, files []wire.UIFile) wire.UIParams {
		return wire.UIParams{Contribution: panelID, Placement: "side_panel", Size: "full", UIVersion: 15, State: state, Action: action, Files: files}
	}
	// read a book so the panel's shelf has Continue and Reading, then go to the panel's shelf
	var page wire.View
	if err := h.Call("ui.render", params("", "", nil), &page); err != nil {
		t.Fatal(err)
	}
	var res wire.ActionResult
	if err := h.Call("ui.action", params(page.State, rows(&page)[0].Action.ID, nil), &res); err != nil || res.View == nil {
		t.Fatalf("open: %+v %v", res, err)
	}
	if err := h.Call("ui.action", params(res.View.State, "shelf", nil), &res); err != nil || res.View == nil {
		t.Fatalf("shelf: %+v %v", res, err)
	}
	shelf := res.View
	var titles []string
	var button *wire.Component
	for _, s := range shelf.Sections {
		titles = append(titles, s.Title)
		for i, c := range s.Items {
			if c.Type == "button" && c.Title == "导入书" {
				button = &s.Items[i]
			}
		}
	}
	if !hasButton(shelf, "继续读") || !slices.Contains(titles, "最近在读") {
		t.Fatalf("the panel's shelf without what is being read: %v", titles)
	}
	if button == nil || button.Action == nil || !button.Action.Upload || button.Action.ID != "import" {
		t.Fatalf("no import button asking for files on the panel's shelf: %+v", shelf)
	}

	before, _ := os.ReadFile(filepath.Join(books, "测试小说.txt"))
	up := t.TempDir()
	files := []wire.UIFile{
		{Name: "测试小说.txt", Size: 20, Path: writeFile(t, up, "1", []byte("第一章 同名\n不该盖掉原书"))},
		{Name: "侧栏新书.txt", Size: 20, Path: writeFile(t, up, "2", []byte("第一章 开头\n侧栏导入"))},
	}
	if err := h.Call("ui.action", params(shelf.State, "import", files), &res); err != nil {
		t.Fatal(err)
	}
	if res.Toast != "导入了 2 本：测试小说 (2).txt、侧栏新书.txt" {
		t.Fatalf("toast: %q", res.Toast)
	}
	if after, _ := os.ReadFile(filepath.Join(books, "测试小说.txt")); string(after) != string(before) {
		t.Fatal("the book already there was replaced")
	}
	got := map[string]bool{}
	for _, r := range rows(res.View) {
		got[r.Title] = true
	}
	if !got["侧栏新书"] || len(rows(res.View)) != 4 || !hasButton(res.View, "导入书") {
		t.Fatalf("the panel's shelf after importing: %+v", res.View)
	}
}
