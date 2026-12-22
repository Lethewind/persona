package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestE2EBuiltBinary runs the built program (not the test binary) on a real folder of books over the process
// protocol, the way the hub starts it, in two processes sharing one data directory (a restart in between).
// Opt in: BOOKSHELF_E2E_DIR=~/Books [BOOKSHELF_E2E_BIN=<program>] go test -run E2E -v .
func TestE2EBuiltBinary(t *testing.T) {
	books := os.Getenv("BOOKSHELF_E2E_DIR")
	if books == "" {
		t.Skip("set BOOKSHELF_E2E_DIR to a folder of books")
	}
	// BOOKSHELF_E2E_BIN: an already built program (the one the hub installed); else build this one
	bin := os.Getenv("BOOKSHELF_E2E_BIN")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "bookshelf")
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
	}
	data := t.TempDir()
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `, "page_chars": 600}`)
	start := func() *exttest.Host {
		return exttest.StartWith(t, manifest, exttest.Program(t, bin), func(p *wire.InitializeParams) {
			p.Config = cfg
			p.Extension.DataDir = data
		})
	}
	call := func(h *exttest.Host, state, action string) *wire.View {
		t.Helper()
		p := wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 3, State: state, Action: action}
		if action == "" {
			var v wire.View
			if err := h.Call("ui.render", p, &v); err != nil {
				t.Fatal(err)
			}
			checkView(t, &v, false)
			return &v
		}
		var res wire.ActionResult
		if err := h.Call("ui.action", p, &res); err != nil {
			t.Fatal(err)
		}
		if res.View == nil {
			t.Fatalf("%s: %+v", action, res)
		}
		checkView(t, res.View, false)
		return res.View
	}
	show := func(label string, v *wire.View) {
		var b strings.Builder
		b.WriteString(label + " | " + v.Title)
		for _, s := range v.Sections {
			if s.Title != "" || s.Footer != "" {
				b.WriteString(" | [" + s.Title + "] " + s.Footer)
			}
			for _, c := range s.Items {
				switch c.Type {
				case "row":
					b.WriteString(" | row " + c.Title + " · " + c.Subtitle + " · " + c.Value)
				case "button":
					b.WriteString(" | btn " + c.Title)
				case "text":
					b.WriteString(" | " + clip(c.Text, 24))
				}
			}
		}
		t.Log(b.String())
	}

	h := start()
	shelf := call(h, "", "")
	show("书架", shelf)
	where := map[string]string{}
	for _, r := range rows(shelf) {
		v := call(h, shelf.State, r.Action.ID)
		show("打开 "+r.Title, v)
		toc := call(h, v.State, "toc")
		show("目录", toc)
		tr := rows(toc)
		if len(tr) < 2 {
			t.Fatalf("%s: toc %d chapters", r.Title, len(tr))
		}
		v = call(h, toc.State, tr[1].Action.ID)
		show("跳到第 2 章", v)
		v = call(h, v.State, "next")
		show("下一页", v)
		v = call(h, v.State, "prev")
		show("上一页", v)
		v = call(h, v.State, "next")
		show("再下一页（离开在这）", v)
		where[r.Title] = pageSec(v).Title + " " + pageSec(v).Footer
	}
	var card wire.View
	if err := h.Call("ui.render", wire.UIParams{Contribution: cardID, Placement: "overview_card", Size: "compact", UIVersion: 3}, &card); err != nil {
		t.Fatal(err)
	}
	checkView(t, &card, true)
	show("总览卡片", &card)

	// a second process: the shelf, most recent first, and each book reopens where it was left
	h2 := start()
	shelf = call(h2, "", "")
	show("重启后书架", shelf)
	for _, r := range rows(shelf) {
		v := call(h2, shelf.State, r.Action.ID)
		got := pageSec(v).Title + " " + pageSec(v).Footer
		show("重启后打开 "+r.Title, v)
		if got != where[r.Title] {
			t.Fatalf("%s reopened at %q, left at %q", r.Title, got, where[r.Title])
		}
	}
	raw, _ := os.ReadFile(filepath.Join(data, "progress.json"))
	t.Logf("progress.json:\n%s", raw)
}
