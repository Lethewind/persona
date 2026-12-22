package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// l10n/en.json translates every setting and every page the manifest declares, and nothing else.
func TestEnglishL10nManifest(t *testing.T) {
	raw, err := os.ReadFile("l10n/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var tr struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		Configuration map[string]struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"configuration"`
		UI map[string]string `json:"ui"`
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatal(err)
	}
	if tr.Name == "" || tr.Description == "" {
		t.Fatalf("no name or description: %+v", tr)
	}
	var m struct {
		Contributes struct {
			UI []struct {
				ID string `json:"id"`
			} `json:"ui"`
		} `json:"contributes"`
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(tr.Configuration) != len(m.Configuration.Properties) {
		t.Fatalf("settings: %d translated, %d declared", len(tr.Configuration), len(m.Configuration.Properties))
	}
	for key := range m.Configuration.Properties {
		if c, ok := tr.Configuration[key]; !ok || c.Title == "" || c.Description == "" {
			t.Errorf("setting %s is not translated", key)
		}
	}
	if len(tr.UI) != len(m.Contributes.UI) {
		t.Fatalf("pages: %d translated, %d declared", len(tr.UI), len(m.Contributes.UI))
	}
	for _, u := range m.Contributes.UI {
		if tr.UI[u.ID] == "" {
			t.Errorf("page %s is not translated", u.ID)
		}
	}
	han := regexp.MustCompile(`\p{Han}`)
	if han.Match(raw) {
		t.Errorf("l10n/en.json has Chinese text")
	}
}

// The program answers the manifest without the source-only fields an older hub refuses.
func TestPackagedManifestDropsSourceFields(t *testing.T) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"icon", "tags", "replaces"} {
		if _, ok := m[f]; ok {
			t.Errorf("runtime manifest still has %q", f)
		}
	}
}

// Both languages have every word: a missing one would show as an empty button or title.
func TestTextsComplete(t *testing.T) {
	for name, tx := range map[string]*texts{"zh-Hans": zhHans, "en": english} {
		v := reflect.ValueOf(*tx)
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if (f.Kind() == reflect.String && f.String() == "") || (f.Kind() == reflect.Func && f.IsNil()) {
				t.Errorf("%s: %s is empty", name, v.Type().Field(i).Name)
			}
		}
		if han := regexp.MustCompile(`\p{Han}`); name == "en" {
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.Kind() == reflect.String && han.MatchString(f.String()) {
					t.Errorf("en: %s has Chinese text: %q", v.Type().Field(i).Name, f.String())
				}
			}
		}
	}
	for locale, want := range map[string]*texts{"": zhHans, "zh-Hans": zhHans, "zh_CN": zhHans, "zh-Hant-TW": zhHans,
		"en": english, "en-US": english, "ja": english} {
		if textsFor(locale) != want {
			t.Errorf("textsFor(%q) is the wrong language", locale)
		}
	}
}

func enReq(contribution, placement, state, action string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Contribution: contribution, State: state, Action: action,
		Placement: placement, Size: "full", UIVersion: 15, Locale: "en"}}
}

// An English app gets the shelf, a page, the table of contents, the side panel and the card in English; the books'
// own titles and text stay as they are.
func TestEnglishPages(t *testing.T) {
	a := newApp(t, shelfDir(t), t.TempDir())
	ctx := context.Background()
	han := regexp.MustCompile(`\p{Han}`)
	// words of the page's own that must not be Chinese: titles of buttons and sections, footers, badges, toasts
	own := func(v *wire.View) []string {
		var out []string
		for _, s := range v.Sections {
			out = append(out, s.Footer)
			if s.Link != nil {
				out = append(out, s.Link.Title)
			}
			for _, c := range s.Items {
				if c.Type == "button" && c.Action != nil && !strings.HasPrefix(c.Action.ID, "open:") {
					out = append(out, c.Title)
				}
				if c.Badge != nil {
					out = append(out, c.Badge.Text)
				}
				if c.Type == "progress" {
					out = append(out, c.Label)
				}
			}
		}
		return out
	}
	check := func(what string, v *wire.View) {
		t.Helper()
		checkView(t, v, false)
		for _, s := range own(v) {
			if han.MatchString(s) {
				t.Errorf("%s: %q is not English", what, s)
			}
		}
	}

	shelf, err := a.Render(ctx, enReq(pageShelf, "nav_page", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	check("shelf", shelf)
	if shelf.Title != "Bookshelf" || !hasButton(shelf, "Import books") {
		t.Fatalf("shelf: %+v", shelf)
	}
	var open string
	for _, r := range rows(shelf) {
		if r.Value != "Unread" {
			t.Errorf("unread book's value: %q", r.Value)
		}
		open = r.Action.ID
	}
	res, err := a.Action(ctx, enReq(pageShelf, "nav_page", shelf.State, open))
	if err != nil || res.View == nil {
		t.Fatalf("open: %+v %v", res, err)
	}
	page := res.View
	check("page", page)
	if !hasButton(page, "Previous") || !hasButton(page, "Next") || pageSec(page).Link.Title != "Contents" {
		t.Fatalf("page: %+v", page)
	}
	res, err = a.Action(ctx, enReq(pageShelf, "nav_page", page.State, "prev"))
	if err != nil || res.Toast != "This is the first page" {
		t.Fatalf("first page toast: %+v %v", res, err)
	}
	res, err = a.Action(ctx, enReq(pageShelf, "nav_page", page.State, "toc"))
	if err != nil || res.View == nil {
		t.Fatalf("toc: %+v %v", res, err)
	}
	check("toc", res.View)
	if !hasButton(res.View, "Continue reading") || !hasButton(res.View, "More text") {
		t.Fatalf("toc: %+v", res.View)
	}
	res, err = a.Action(ctx, enReq(pageShelf, "nav_page", res.View.State, "len:+"))
	if err != nil || !strings.HasSuffix(res.Toast, "lines a page") {
		t.Fatalf("length toast: %+v %v", res, err)
	}

	panel, err := a.PanelRender(ctx, enReq(panelID, "side_panel", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	check("panel", panel)
	if !hasButton(panel, "Next") {
		t.Fatalf("panel: %+v", panel)
	}

	card, err := a.Card(ctx, enReq(cardID, "overview_card", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	check("card", card)
	if !strings.HasSuffix(card.Sections[0].Footer, " books") {
		t.Fatalf("card: %+v", card)
	}
}

// Importing in English says what came in and why the rest did not, over the protocol.
func TestEnglishImportOverTheProtocol(t *testing.T) {
	books := shelfDir(t)
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `}`)
	h := exttest.Start(t, manifest, exttest.Serve(t, program(&App{})), cfg)
	up := t.TempDir()
	files := []wire.UIFile{
		{Name: "new.txt", Size: 20, Path: writeFile(t, up, "1", []byte("CHAPTER I\nA new book."))},
		{Name: "scan.pdf", Size: 4, Path: writeFile(t, up, "2", []byte("%PDF"))},
	}
	var res wire.ActionResult
	if err := h.Call("ui.action", wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 15,
		Locale: "en", Action: "import", Files: files}, &res); err != nil {
		t.Fatal(err)
	}
	if res.Toast != "Imported 1: new.txt; Not imported: scan.pdf (only .epub and .txt can be imported)" {
		t.Fatalf("toast: %q", res.Toast)
	}
	if res.View == nil || res.View.Title != "Bookshelf" {
		t.Fatalf("view: %+v", res.View)
	}
}
