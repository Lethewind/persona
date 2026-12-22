package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// What the extension draws (Persona docs/extensions/extensions.md, declarative UI and UI slots):
//   - the nav_page "shelf": the bookshelf, a book's page, or its table of contents, which one by the View's state; its
//     Import books button takes .epub / .txt files from the user (upload, "Files from the user") into the books folder;
//   - the side_panel "reader": the same pages laid out for a narrow column beside any page of the web, opening on the
//     book read last where it was left; its shelf has the same Import books button (the manifest declares the same upload);
//   - the overview_card "reading": the book read last and how far, continuing it on apps that push pages (UI v3).
//
// Buttons answer ui.action with the next View (so every app version can page through), never a push, except the
// card's "continue".

const (
	pageShelf = "shelf"
	panelID   = "reader"
	cardID    = "reading"
	// panelLineChars: the side panel's lines hold about this many characters (its column is 360–600 px wide, the text
	// 13 px: 480 px holds 32; the hub does not say which width). panelLines: its lines to a page unless the settings or
	// the reader say otherwise, what fills a panel about 700 px high (a 13-inch laptop's browser) without scrolling.
	panelLineChars = 30
	panelLines     = 24
	// linesLeast, linesMost, linesStep: how far the page's length goes, and by how much Less text / More text change it.
	linesLeast, linesMost, linesStep = 8, 40, 4
	// pageLineChars: a full page's lines hold about this many characters.
	pageLineChars = 40
	// textMost: a page's text goes out in pieces of at most this many characters (a View string holds 2000).
	textMost = 1900
	// panelRows: the side panel's shelf lists at most this many books.
	panelRows = 50
	// tocGroup: a table of contents shows this many chapters at a time.
	tocGroup = 100
	// shelfRows: a shelf lists at most this many books (a page holds 300 items).
	shelfRows = 250
)

// State is the page's state: which view, which book, where.
type State struct {
	View    string `json:"v,omitempty"` // "", "read", "toc"
	Book    string `json:"b,omitempty"`
	Chapter int    `json:"c,omitempty"`
	Offset  int    `json:"o,omitempty"`
	Group   int    `json:"g,omitempty"`
}

// App answers the pages.
type App struct {
	Lib       *Library
	Store     *Store
	PageChars int
	// PanelLines: the side panel's lines to a page, from the settings (0: panelLines).
	PanelLines int
	Now        func() time.Time
	// Panel: drawing the side panel's pages (panel), compact for a narrow column.
	Panel bool
	// t: the words of the request's locale (zh-Hans when unset).
	t *texts
}

// in is the app answering a request in locale's words.
func (a *App) in(locale string) *App {
	p := *a
	p.t = textsFor(locale)
	return &p
}

// tx is the words to use: the request's, else zh-Hans.
func (a *App) tx() *texts {
	if a.t == nil {
		return zhHans
	}
	return a.t
}

// panel is the app drawing the side panel's pages: narrower lines and shorter words, the same books and progress.
func (a *App) panel() *App {
	p := *a
	p.Panel = true
	return &p
}

// PanelRender draws the side panel: a book opens where it was left now (it may have been read on another page since),
// with nothing chosen yet the book read last; no book read yet, the shelf.
func (a *App) PanelRender(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	pa := a.in(r.Locale).panel()
	st := decodeState(r.State)
	switch {
	case st.View == "toc" && st.Book != "":
		return pa.toc(st), nil
	case st.View == "read" && st.Book != "":
		return pa.read(pa.resume(st.Book), r.UIVersion), nil
	case st.View == "":
		if id := a.lastRead(); id != "" {
			return pa.read(pa.resume(id), r.UIVersion), nil
		}
	}
	return pa.shelf(), nil
}

// PanelAction answers the side panel's buttons as the shelf page's, laid out for the panel.
func (a *App) PanelAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	return a.in(r.Locale).panel().Action(ctx, r)
}

// lastRead is the book read last that is still in the folder; "" when none.
func (a *App) lastRead() string {
	for _, id := range a.Store.Recent() {
		if _, ok, err := a.Lib.Find(id); err == nil && ok {
			return id
		}
	}
	return ""
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func decodeState(s string) State {
	var st State
	if s != "" {
		_ = json.Unmarshal([]byte(s), &st)
	}
	return st
}

func (st State) encode() string { return ext.EncodeState(st) }

// Render draws the shelf page for its state.
func (a *App) Render(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	if a.t == nil {
		a = a.in(r.Locale)
	}
	st := decodeState(r.State)
	switch st.View {
	case "read":
		return a.read(st, r.UIVersion), nil
	case "toc":
		return a.toc(st), nil
	}
	return a.shelf(), nil
}

// Action answers the shelf page's buttons with the view they lead to.
func (a *App) Action(_ context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	if a.t == nil {
		a = a.in(r.Locale)
	}
	t := a.tx()
	st := decodeState(r.State)
	id, arg, _ := strings.Cut(r.Action, ":")
	view := func(v *wire.View) (*wire.ActionResult, error) { return &wire.ActionResult{View: v}, nil }
	switch id {
	case "import":
		return a.importBooks(r.Files), nil
	case "shelf":
		return view(a.shelf())
	case "open":
		return view(a.read(a.resume(arg), r.UIVersion))
	case "next", "prev":
		next, ok := a.turn(st, id == "next")
		if !ok {
			return &wire.ActionResult{Toast: map[bool]string{true: t.lastPage, false: t.firstPage}[id == "next"]}, nil
		}
		return view(a.read(next, r.UIVersion))
	case "toc":
		e, b, err := a.book(st.Book)
		if err != nil || e.ID == "" {
			return view(a.shelf())
		}
		return view(a.toc(State{View: "toc", Book: st.Book, Chapter: st.Chapter, Offset: st.Offset, Group: min(st.Chapter, len(b.Chapters)-1) / tocGroup}))
	case "group":
		g, _ := strconv.Atoi(arg)
		st.Group = g
		return view(a.toc(st))
	case "ch":
		c, _ := strconv.Atoi(arg)
		return view(a.read(State{View: "read", Book: st.Book, Chapter: c}, r.UIVersion))
	case "len":
		// Less text / More text / Default on the table of contents: the page's length in this layout, kept for next time; the
		// page being read is found again by its character, so it does not move
		n := a.defaultLines()
		switch arg {
		case "+":
			n = min(a.lines()+linesStep, linesMost)
		case "-":
			n = max(a.lines()-linesStep, linesLeast)
		}
		if n == a.lines() && arg != "0" {
			return &wire.ActionResult{Toast: map[bool]string{true: t.longest, false: t.shortest}[arg == "+"]}, nil
		}
		keep := n
		if arg == "0" {
			keep = 0
		}
		if err := a.Store.SetPref(a.linesPref(), keep); err != nil {
			log.Printf("save page length: %v", err)
			return &wire.ActionResult{Toast: t.notSaved + err.Error()}, nil
		}
		return &wire.ActionResult{View: a.toc(st), Toast: fmt.Sprintf(t.linesNow, n)}, nil
	case "chnext", "chprev":
		// the next (or previous) chapter's first page, from the table of contents
		c := st.Chapter + map[bool]int{true: 1, false: -1}[id == "chnext"]
		if _, b, err := a.book(st.Book); err == nil && b != nil && (c < 0 || c >= len(b.Chapters)) {
			return &wire.ActionResult{Toast: map[bool]string{true: t.lastChapter, false: t.firstChapter}[id == "chnext"]}, nil
		}
		return view(a.read(State{View: "read", Book: st.Book, Chapter: c}, r.UIVersion))
	case "back":
		st.View = "read"
		return view(a.read(st, r.UIVersion))
	}
	return nil, nil
}

// resume is where a book was left, or its start.
func (a *App) resume(id string) State {
	st := State{View: "read", Book: id}
	if p, ok := a.Store.Get(id); ok {
		st.Chapter, st.Offset = p.Chapter, p.Offset
	}
	return st
}

// book finds and parses the book of id; an empty Entry when it is gone.
func (a *App) book(id string) (Entry, *Book, error) {
	e, ok, err := a.Lib.Find(id)
	if err != nil || !ok {
		return Entry{}, nil, err
	}
	b, err := a.Lib.Open(e)
	if err != nil {
		return e, nil, err
	}
	return e, b, nil
}

// measure is how this app lays out a page: lines as wide as its column, as many as the reader chose with Less text /
// More text, else as the settings say (the side panel's lines, the full page's characters).
func (a *App) measure() Measure {
	if a.Panel {
		return Measure{LineChars: panelLineChars, Lines: a.lines()}
	}
	return Measure{LineChars: pageLineChars, Lines: a.lines()}
}

// linesPref is where the reader's choice of this layout's page length is kept.
func (a *App) linesPref() string {
	if a.Panel {
		return "panel_lines"
	}
	return "page_lines"
}

// defaultLines is this layout's lines to a page by the settings.
func (a *App) defaultLines() int {
	if a.Panel {
		if a.PanelLines >= linesLeast && a.PanelLines <= linesMost {
			return a.PanelLines
		}
		return panelLines
	}
	return MeasureFor(a.PageChars, pageLineChars).Lines
}

// lines is this layout's lines to a page: the reader's choice, else the settings'.
func (a *App) lines() int {
	if n := a.Store.Pref(a.linesPref()); n >= linesLeast && n <= linesMost {
		return n
	}
	return a.defaultLines()
}

// clamp puts a position inside the book: a chapter that exists, the start of the page holding the offset. Progress is
// kept as a character offset, so a page size or layout that changed (an upgrade, the setting, the panel) opens on the
// page holding the same text.
func (a *App) clamp(b *Book, st State) (State, []Page, int) {
	st.Chapter = min(max(st.Chapter, 0), len(b.Chapters)-1)
	pages := Paginate(b.Chapters[st.Chapter], a.measure())
	st.Offset = max(st.Offset, 0)
	pi := PageOf(pages, st.Offset)
	if st.Offset >= b.Chapters[st.Chapter].Runes() {
		st.Offset = pages[pi].Start
	}
	// the offset stays the one reached, not the start of its page: switching between layouts never walks it back
	return st, pages, pi
}

// turn is the page after (or before) st, across chapters; false at either end of the book.
func (a *App) turn(st State, forward bool) (State, bool) {
	_, b, err := a.book(st.Book)
	if err != nil || b == nil || len(b.Chapters) == 0 {
		return st, true // draws the failure
	}
	st, pages, pi := a.clamp(b, st)
	st.View = "read"
	switch {
	case forward && pi+1 < len(pages):
		st.Offset = pages[pi+1].Start
	case forward && st.Chapter+1 < len(b.Chapters):
		st.Chapter, st.Offset = st.Chapter+1, 0
	case !forward && pi > 0:
		st.Offset = pages[pi-1].Start
	case !forward && st.Chapter > 0:
		prev := Paginate(b.Chapters[st.Chapter-1], a.measure())
		st.Chapter, st.Offset = st.Chapter-1, prev[len(prev)-1].Start
	default:
		return st, false
	}
	return st, true
}

func (a *App) dirNote() string {
	return fmt.Sprintf(a.tx().dirNote, a.Lib.Dir)
}

// problem is a page that says what went wrong and offers the way back.
func (a *App) problem(title, detail string) *wire.View {
	t := a.tx()
	return &wire.View{Title: t.shelf, Sections: []wire.Section{{Title: title, Items: []wire.Component{
		{Type: "text", Text: detail, Style: "secondary"},
		{Type: "button", Title: t.backToShelf, Action: &wire.Action{ID: "shelf"}},
	}}}}
}

func (a *App) noDirText() string { return fmt.Sprintf(a.tx().noDir, a.Lib.Dir) }

func percent(r float64) string {
	if r > 0 && r < 0.01 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", r*100)
}

// shelf is the list of books: the ones being read first (most recent first), then the rest by title.
func (a *App) shelf() *wire.View {
	t := a.tx()
	list, err := a.Lib.List()
	if errors.Is(err, ErrNoDir) {
		return &wire.View{Title: t.shelf, Sections: a.withImport([]wire.Section{{Items: []wire.Component{
			{Type: "text", Text: t.noBooks, Style: "headline"},
			{Type: "text", Text: a.noDirText(), Style: "secondary"},
			{Type: "button", Title: t.refresh, Action: &wire.Action{ID: "shelf"}},
		}}})}
	}
	if err != nil {
		log.Printf("list %s: %v", a.Lib.Dir, err)
		return a.problem(t.unreadable, err.Error())
	}
	if len(list) == 0 {
		return &wire.View{Title: t.shelf, Sections: a.withImport([]wire.Section{{Items: []wire.Component{
			{Type: "text", Text: t.emptyShelf, Style: "headline"},
			{Type: "text", Text: a.dirNote(), Style: "secondary"},
			{Type: "button", Title: t.refresh, Action: &wire.Action{ID: "shelf"}},
		}}})}
	}
	byID := map[string]Entry{}
	for _, e := range list {
		byID[e.ID] = e
	}
	var reading, rest []wire.Component
	seen := map[string]bool{}
	for _, id := range a.Store.Recent() {
		e, ok := byID[id]
		if !ok {
			continue
		}
		p, _ := a.Store.Get(id)
		seen[id] = true
		sub := e.Author
		if p.ChapterTitle != "" {
			sub = join(" · ", e.Author, p.ChapterTitle)
		}
		reading = append(reading, wire.Component{Type: "row", Key: "b-" + id, Title: e.Title, Subtitle: sub,
			Value: percent(p.Percent), Action: &wire.Action{ID: "open:" + id}})
	}
	for _, e := range list {
		if seen[e.ID] {
			continue
		}
		rest = append(rest, wire.Component{Type: "row", Key: "b-" + e.ID, Title: e.Title,
			Subtitle: join(" · ", e.Author, strings.ToUpper(e.Format)), Value: t.unread, Action: &wire.Action{ID: "open:" + e.ID}})
	}
	v := &wire.View{Title: t.shelf, State: State{}.encode()}
	footer := a.dirNote()
	most := shelfRows
	if a.Panel {
		most, footer = panelRows, ""
	}
	if n := len(reading) + len(rest); n > most {
		footer = fmt.Sprintf(t.listedOf, n, most) + footer
		if len(reading) > most {
			reading = reading[:most]
		}
		rest = rest[:max(0, most-len(reading))]
	}

	if len(reading) > 0 {
		first := reading[0]
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{
			{Type: "button", Title: fmt.Sprintf(t.continueBook, t.title(first.Title)), Action: first.Action},
		}})
		v.Sections = append(v.Sections, wire.Section{Title: t.recent, Items: reading})
	}
	if len(rest) > 0 {
		v.Sections = append(v.Sections, wire.Section{Title: t.unread, Items: rest})
	}
	v.Sections = a.withImport(v.Sections)
	v.Sections[len(v.Sections)-1].Footer = footer
	return v
}

func join(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// read draws one page of a book and saves it as where the book was left.
func (a *App) read(st State, uiVersion int) *wire.View {
	t := a.tx()
	e, b, err := a.book(st.Book)
	switch {
	case errors.Is(err, ErrNoDir):
		return a.problem(t.noDirTitle, a.noDirText())
	case err != nil && e.ID == "":
		return a.problem(t.cannotOpen, err.Error())
	case e.ID == "":
		return a.problem(t.bookGone, t.bookGoneDetail)
	case err != nil:
		log.Printf("open %s: %v", e.Rel, err)
		return a.problem(fmt.Sprintf(t.cannotOpenBook, t.title(e.Title)), err.Error())
	case len(b.Chapters) == 0:
		return a.problem(fmt.Sprintf(t.noText, t.title(e.Title)), "")
	}
	st, pages, pi := a.clamp(b, st)
	st.View = "read"
	ch := b.Chapters[st.Chapter]
	// how far: to the end of this page
	end := ch.Runes()
	if pi+1 < len(pages) {
		end = pages[pi+1].Start
	}
	pct := b.Percent(st.Chapter, end)
	if err := a.Store.Put(e.ID, Progress{Title: b.Title, Rel: e.Rel, Chapter: st.Chapter, Offset: st.Offset,
		Page: pi, ChapterTitle: ch.Title, Percent: pct, Updated: a.now()}); err != nil {
		log.Printf("save progress: %v", err)
	}

	return &wire.View{Title: b.Title, State: st.encode(), Sections: []wire.Section{
		{Items: a.readNav(uiVersion)},
		a.pageSection(b, st, pages, pi, pct, uiVersion),
	}}
}

// readNav is the reading page's bar, above the text so it stays where it is whatever the page's length: the same
// buttons on every page, Next going on into the next chapter at a chapter's end and Previous back into the one before
// (at either end of the book they say so), the table of contents beside them. An app before UI version 8 gets the
// table of contents here; a newer one finds it beside the chapter's title.
func (a *App) readNav(uiVersion int) []wire.Component {
	t := a.tx()
	nav := []wire.Component{
		{Type: "button", Key: "nav-prev", Title: t.prev, Action: &wire.Action{ID: "prev"}},
		{Type: "button", Key: "nav-next", Title: t.next, Action: &wire.Action{ID: "next"}},
	}
	if uiVersion < 8 {
		nav = append(nav, wire.Component{Type: "button", Key: "nav-toc", Title: t.toc, Action: &wire.Action{ID: "toc"}})
	}
	if uiVersion < 3 {
		for i := range nav {
			nav[i].Key = ""
		}
	}
	return nav
}

// pageSection is a page's text under its chapter's title (the table of contents beside it), and where it is in the
// chapter and the book under it.
func (a *App) pageSection(b *Book, st State, pages []Page, pi int, pct float64, uiVersion int) wire.Section {
	t := a.tx()
	ch := b.Chapters[st.Chapter]
	var text []wire.Component
	for i, s := range pieces(pages[pi].Text(), textMost) {
		c := wire.Component{Type: "text", Text: s, Style: "body"}
		if uiVersion >= 3 {
			c.Key = fmt.Sprintf("t%d-%d-%d", st.Chapter, st.Offset, i)
		}
		text = append(text, c)
	}
	end := pi+1 == len(pages) && st.Chapter+1 == len(b.Chapters)
	if end {
		text = append(text, wire.Component{Type: "text", Text: t.theEnd, Style: "caption"})
	}
	title, footer := clip(ch.Title, 60), fmt.Sprintf(t.pageFoot, pi+1, len(pages), percent(pct))
	if a.Panel {
		// a narrow column: the chapter's title on one line, the place in the book in a few characters
		title, footer = clip(ch.Title, 20), fmt.Sprintf(t.panelFoot, pi+1, len(pages), percent(pct))
	}
	sec := wire.Section{Title: title, Footer: footer, Items: text}
	if uiVersion >= 8 {
		sec.Link = &wire.SectionLink{Title: t.toc, Action: wire.Action{ID: "toc"}}
	}
	return sec
}

// pieces cuts s into strings of at most n runes, between lines where it can.
func pieces(s string, n int) []string {
	var out []string
	for utf8.RuneCountInString(s) > n {
		rs := []rune(s)
		cut := n
		if i := strings.LastIndex(string(rs[:n]), "\n"); i > 0 {
			cut = utf8.RuneCountInString(s[:i])
		}
		out = append(out, string(rs[:cut]))
		s = strings.TrimPrefix(string(rs[cut:]), "\n")
	}
	return append(out, s)
}

// toc is a book's chapters, a group of tocGroup at a time, the one being read marked with how far into it: a chapter
// opens at its start. Above it, the way back to the page and the chapter before or after (the reading page keeps only
// the page turns), and the shelf.
func (a *App) toc(st State) *wire.View {
	e, b, err := a.book(st.Book)
	if err != nil || e.ID == "" || b == nil || len(b.Chapters) == 0 {
		return a.shelf()
	}
	t := a.tx()
	groups := (len(b.Chapters) + tocGroup - 1) / tocGroup
	g := min(max(st.Group, 0), groups-1)
	st.View, st.Group = "toc", g
	var rows []wire.Component
	for i := g * tocGroup; i < min(len(b.Chapters), (g+1)*tocGroup); i++ {
		r := wire.Component{Type: "row", Key: "c" + strconv.Itoa(i), Title: clip(b.Chapters[i].Title, 80), Action: &wire.Action{ID: "ch:" + strconv.Itoa(i)}}
		if i == st.Chapter {
			_, pages, pi := a.clamp(b, State{Chapter: st.Chapter, Offset: st.Offset})
			r.Badge = &wire.Badge{Text: t.reading, Tone: "positive"}
			r.Value = fmt.Sprintf(t.chapterPages, pi+1, len(pages))
		}
		rows = append(rows, r)
	}
	sec := wire.Section{Title: t.toc, Items: rows}
	if groups > 1 {
		sec.Title = fmt.Sprintf(t.tocRange, g*tocGroup+1, min(len(b.Chapters), (g+1)*tocGroup), len(b.Chapters))
		var more []wire.Component
		if g > 0 {
			more = append(more, wire.Component{Type: "button", Title: t.earlier, Action: &wire.Action{ID: "group:" + strconv.Itoa(g-1)}})
		}
		if g+1 < groups {
			more = append(more, wire.Component{Type: "button", Title: t.later, Action: &wire.Action{ID: "group:" + strconv.Itoa(g+1)}})
		}
		sec.Items = append(sec.Items, more...)
	}
	shelfTitle := t.backToShelf
	if a.Panel {
		shelfTitle = t.shelf
	}
	nav := []wire.Component{
		{Type: "button", Title: t.continueReading, Action: &wire.Action{ID: "back"}},
		{Type: "button", Title: t.chPrev, Action: &wire.Action{ID: "chprev"}},
		{Type: "button", Title: t.chNext, Action: &wire.Action{ID: "chnext"}},
		{Type: "button", Title: shelfTitle, Action: &wire.Action{ID: "shelf"}},
	}
	return &wire.View{Title: b.Title, State: st.encode(), Sections: []wire.Section{{Items: nav}, a.lengthSection(), sec}}
}

// lengthSection is how long a page is, with Less text / More text (and Default once changed): the hub does not say how tall the
// column is, so the reader fits the page to it.
func (a *App) lengthSection() wire.Section {
	t := a.tx()
	n := a.lines()
	items := []wire.Component{
		{Type: "button", Key: "len-less", Title: t.less, Action: &wire.Action{ID: "len:-"}},
		{Type: "button", Key: "len-more", Title: t.more, Action: &wire.Action{ID: "len:+"}},
	}
	if a.Store.Pref(a.linesPref()) != 0 {
		items = append(items, wire.Component{Type: "button", Key: "len-default", Title: t.byDefault, Action: &wire.Action{ID: "len:0"}})
	}
	where := t.wholePage
	if a.Panel {
		where = t.sidePanel
	}
	return wire.Section{Title: t.length, Items: items,
		Footer: fmt.Sprintf(t.lengthFoot, where, n, n*a.measure().LineChars, a.defaultLines())}
}

// clip shortens s to n runes.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Card is the overview card: the book read last, how far, and (UI v3) a row that opens it where it was left.
func (a *App) Card(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	t := textsFor(r.Locale)
	list, err := a.Lib.List()
	if err != nil {
		return &wire.View{Sections: []wire.Section{{Items: []wire.Component{
			{Type: "text", Text: fmt.Sprintf(t.cardNoDir, a.Lib.Dir), Style: "secondary"}}}}}, nil
	}
	byID := map[string]Entry{}
	for _, e := range list {
		byID[e.ID] = e
	}
	for _, id := range a.Store.Recent() {
		e, ok := byID[id]
		if !ok {
			continue
		}
		p, _ := a.Store.Get(id)
		row := wire.Component{Type: "row", Title: t.title(clip(e.Title, 30)), Subtitle: clip(p.ChapterTitle, 40), Value: percent(p.Percent)}
		if r.UIVersion >= 3 {
			row.Action = &wire.Action{ID: "continue", Push: &wire.Push{UI: pageShelf, State: a.resume(id).encode(), Title: e.Title}}
		}
		return &wire.View{Sections: []wire.Section{{Footer: fmt.Sprintf(t.cardBooks, len(list)), Items: []wire.Component{
			row,
			{Type: "progress", Label: t.cardRead, Ratio: ratio(p.Percent), Detail: percent(p.Percent)},
		}}}}, nil
	}
	return &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		{Type: "text", Text: fmt.Sprintf(t.cardNotStarted, len(list)), Style: "secondary"}}}}}, nil
}

func ratio(r float64) *float64 {
	r = min(max(r, 0), 1)
	return &r
}
