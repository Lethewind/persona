//go:build !node_shard || node_host

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// docOf is the fake's layout document as JSON-decoded maps.
func docOf(t *testing.T, hc *fakeHC) map[string]any {
	t.Helper()
	hc.mu.Lock()
	b, _ := json.Marshal(hc.doc)
	hc.mu.Unlock()
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func layoutSpaces(d map[string]any) []map[string]any {
	var out []map[string]any
	for _, s := range d["spaces"].([]any) {
		out = append(out, s.(map[string]any))
	}
	return out
}

func layoutTabs(space map[string]any) []map[string]any {
	var out []map[string]any
	for _, t := range space["tabs"].([]any) {
		out = append(out, t.(map[string]any))
	}
	return out
}

// A start on a Herdr App machine opens a shell the way the app does (kept, its terminal identity, the app's labels)
// as a new tab of the app's space for the directory, written into the layout document with everything else in it
// kept; the launcher goes into it through the start file. A start whose claude never comes up closes that terminal.
func TestHerdrCoreStartsInTheAppsSpace(t *testing.T) {
	n, _, hc, home := hcNode(t)
	n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake shell never runs claude
	proj := mkdir(t, filepath.Join(home, "proj"))
	hc.doc = appDoc(proj)
	hc.setTerminals(hcTerminal("t1", "", "", 50, "zsh", proj, "S1", "T1", "proj / 1"))
	const id = "0e000000-0000-4000-8000-000000002532"

	_, err := request(t, n, "session.start", map[string]any{"session_id": id, "cwd": proj, "prompt": "hi"})
	if err == nil {
		t.Fatal("started without a claude")
	}
	runs := hc.trace("terminal.run")
	if len(runs) != 1 {
		t.Fatalf("terminal.run %v (%v)", runs, err)
	}
	var run map[string]any
	_ = json.Unmarshal([]byte(strings.TrimPrefix(runs[0], "terminal.run ")), &run)
	labels, _ := run["labels"].(map[string]any)
	env, _ := run["env"].(map[string]any)
	if run["cwd"] != proj || run["keep"] != true || run["no_parent"] != true || run["argv"] != nil ||
		labels[herdrSpaceLabel] != "S1" || !strings.HasPrefix(str(labels[herdrTabLabel]), "tb") ||
		labels[herdrWhereLabel] != "proj / 2" || labels[herdrSeenLabel] != "0" ||
		env["TERM"] != "xterm-256color" || env["TERM_PROGRAM"] != "ghostty" {
		t.Errorf("terminal.run %s", runs[0])
	}

	d := docOf(t, hc)
	sp := layoutSpaces(d)
	if len(sp) != 1 || d["sidebar"] == nil {
		t.Fatalf("document %v", d)
	}
	tabs := layoutTabs(sp[0])
	if len(tabs) != 2 || tabs[0]["id"] != "T1" || tabs[1]["id"] != labels[herdrTabLabel] || tabs[1]["name"] != "agent-1" {
		t.Fatalf("tabs %v", tabs)
	}
	root := tabs[1]["root"].(map[string]any)
	block := root["children"].([]any)[0].(map[string]any)
	if root["id"] != tabs[1]["id"] || root["type"] != "row" || block["type"] != "block" ||
		!strings.HasPrefix(str(block["id"]), "p") || block["content"].(map[string]any)["terminal"] != "t101" {
		t.Errorf("new tab %v", tabs[1])
	}

	sends := hc.trace("terminal.send")
	if len(sends) != 1 || !strings.Contains(sends[0], `"terminal":"t101"`) || !strings.Contains(sends[0], `"text":". `) ||
		!strings.Contains(sends[0], startScriptPrefix) {
		t.Errorf("terminal.send %v", sends)
	}
	if k := hc.trace("terminal.kill"); len(k) != 1 || !strings.Contains(k[0], "t101") {
		t.Errorf("failed start's terminal not closed: %v", k)
	}
}

// A new space for a directory the app has none for, added to the document as the app adds one (its folder, no name);
// a conflict (the app wrote the document meanwhile) redoes the change on what the app wrote. Its tab and the space
// are then renamed in the document.
func TestHerdrCoreNewSpaceAfterAConflict(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/elsewhere")
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 { // the app adds a space of its own first
			d := appDoc("/elsewhere")
			d["spaces"] = append(d["spaces"].([]any), map[string]any{"id": "S9", "name": "app", "folder": "", "tabs": []any{}})
			hc.doc, hc.docVer = d, hc.docVer+1
			return hcFail{"conflict"}
		}
		if v, _ := p["version"].(float64); v != hc.docVer {
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	h := hcHost(hc)
	ctx := context.Background()
	c, err := h.CreateSpace(ctx, "/work/api", "api")
	if err != nil {
		t.Fatal(err)
	}
	sp := layoutSpaces(docOf(t, hc))
	if sets != 2 || len(sp) != 3 || sp[1]["id"] != "S9" {
		t.Fatalf("doc.set %d times, spaces %v", sets, sp)
	}
	if sp[2]["id"] != c.SpaceID || !strings.HasPrefix(c.SpaceID, "sp") || len(c.SpaceID) != 34 || sp[2]["folder"] != "/work/api" ||
		sp[2]["name"] != "" || len(layoutTabs(sp[2])) != 1 || layoutTabs(sp[2])[0]["id"] != c.SlotID || c.Pane.ID != "t101" {
		t.Errorf("created %+v in %v", c, sp[2])
	}

	if err := h.RenameSlot(ctx, c.SlotID, "review"); err != nil {
		t.Fatal(err)
	}
	if err := h.RenameSpace(ctx, c.SpaceID, "backend"); err != nil {
		t.Fatal(err)
	}
	sp = layoutSpaces(docOf(t, hc))
	if sp[2]["name"] != "backend" || layoutTabs(sp[2])[0]["name"] != "review" || sp[0]["name"] != "" {
		t.Errorf("renamed: %v", sp)
	}
	if err := h.RenameSlot(ctx, "tb-gone", "x"); err == nil {
		t.Error("renamed a tab the app does not have")
	}
	if err := h.RenameSpace(ctx, dirSpace+"/work", "x"); !errors.Is(err, host.ErrUnsupported) {
		t.Errorf("rename of a directory group: %v", err)
	}
}

// Without a layout document the node knows (none: the app never ran on this core; or another form), nothing is
// written: the shell starts unplaced, in its directory's group. Renaming is unsupported there.
func TestHerdrCoreUnknownLayoutIsNotWritten(t *testing.T) {
	for name, doc := range map[string]any{
		"none":           nil,
		"spaces not set": map[string]any{"spaces": map[string]any{}},
		"tab without id": map[string]any{"spaces": []any{map[string]any{"id": "S1", "folder": "/x", "tabs": []any{map[string]any{"root": map[string]any{}}}}}},
	} {
		hc := newFakeHC(t)
		hc.doc = doc
		h := hcHost(hc)
		c, err := h.CreateSlot(context.Background(), "", "/work/api", "agent-1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.SpaceID != dirSpace+"/work/api" || c.SlotID != "" || c.Pane.ID != "t101" {
			t.Errorf("%s: created %+v", name, c)
		}
		if r := hc.trace("terminal.run"); len(r) != 1 || strings.Contains(r[0], "labels") {
			t.Errorf("%s: terminal.run %v", name, r)
		}
		if s := hc.trace("doc.set"); len(s) != 0 {
			t.Errorf("%s: wrote %v", name, s)
		}
		if err := h.RenameSpace(context.Background(), "S1", "x"); !errors.Is(err, host.ErrUnsupported) {
			t.Errorf("%s: rename %v", name, err)
		}
	}
}

// A space the app no longer has is refused before anything starts; a document the core would not take ends the
// terminal made for it.
func TestHerdrCoreStartRefusals(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/x")
	h := hcHost(hc)
	if _, err := h.CreateSlot(context.Background(), "S404", "/x", "agent-1"); !errors.Is(err, host.ErrNotDelivered) {
		t.Errorf("gone space: %v", err)
	}
	if r := hc.trace("terminal.run"); len(r) != 0 {
		t.Errorf("started %v", r)
	}

	hc.handle("doc.set", func(map[string]any) any { return hcFail{"unavailable"} })
	if _, err := h.CreateSlot(context.Background(), "S1", "/x", "agent-1"); err == nil {
		t.Error("a terminal the document did not take")
	}
	if k := hc.trace("terminal.kill"); len(k) != 1 || !strings.Contains(k[0], "t101") {
		t.Errorf("not ended: %v", k)
	}
}

// Run submits the command only to a shell: with anything else in front (claude, a finished terminal) nothing is typed.
func TestHerdrCoreRunOnlyIntoAShell(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	hc.setTerminals(hcTerminal("t1", "", "", 50, "zsh", "/x", "", "", ""), hcTerminal("t2", "claude-code", "idle", 60, "claude", "/x", "", "", ""))
	ref := func(id string) host.PaneRef { return host.PaneRef{Kind: host.HerdrCore, ID: id} }
	if err := h.Run(context.Background(), ref("t1"), "claude --session-id x"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"t2", "t9"} {
		if err := h.Run(context.Background(), ref(p), "claude"); !errors.Is(err, host.ErrNotDelivered) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if s := hc.trace("terminal.send"); len(s) != 1 || !strings.Contains(s[0], `"terminal":"t1"`) {
		t.Errorf("terminal.send %v", s)
	}
}

// space.rename and a session's tab name write the app's layout document.
func TestHerdrCoreRename(t *testing.T) {
	n, _, hc, home := hcNode(t)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 4242, sidA)
	hc.doc = appDoc(hcCwd)
	hc.setTerminals(hcTerminal("t1", "claude-code", "idle", 4242, "claude", hcCwd, "S1", "T1", "hcproj / 1"))
	if m := byID(listSessions(t, n)); m[sidA].SlotID != "T1" {
		t.Fatalf("not listed: %v", m)
	}
	if _, err := request(t, n, "space.rename", map[string]any{"workspace_id": "S1", "name": "backend"}); err != nil {
		t.Fatal(err)
	}
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": sidA, "tab_name": "review"}); err != nil {
		t.Fatal(err)
	}
	sp := layoutSpaces(docOf(t, hc))
	if sp[0]["name"] != "backend" || layoutTabs(sp[0])[0]["name"] != "review" {
		t.Errorf("document %v", sp)
	}
}

func TestHerdrCoreUnknownForegroundRefusesStart(t *testing.T) {
	for _, foreground := range []any{nil, map[string]any{}, map[string]any{"name": "unknown"}} {
		hc := newFakeHC(t)
		term := hcTerminal("t1", "", "", 50, "zsh", "/work", "", "", "")
		term["foreground"] = foreground
		hc.setTerminals(term)
		err := hcHost(hc).Run(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "true start")
		if !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.send")) != 0 {
			t.Errorf("foreground %v: error %v, sends %v", foreground, err, hc.trace("terminal.send"))
		}
	}
}

func TestHerdrCoreExplicitSpaceNeedsLayout(t *testing.T) {
	for name, doc := range map[string]any{"missing": nil, "unknown": map[string]any{"spaces": "new format"}} {
		t.Run(name, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = doc
			created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work/api", "agent")
			if created != nil || !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.run", "doc.set")) != 0 {
				t.Fatalf("created %+v, error %v, calls %v", created, err, hc.trace())
			}
		})
	}
}

func TestHerdrCoreSpaceFolderIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, folder, title, cwd string
		spaces                   int
	}{
		{"renamed", "/work/api", "Backend", "/work/api", 1},
		{"same basename", "/first/api", "api", "/second/api", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, hc, _ := hcNode(t)
			hc.doc = appDoc(tc.folder)
			layoutSpaces(hc.doc.(map[string]any))[0]["name"] = tc.title
			h := hcHost(hc)
			ctx := context.Background()
			ws, err := n.workspaceFor(ctx, h, tc.cwd)
			if err != nil {
				t.Fatal(err)
			}
			created, err := n.newTab(ctx, h, tc.cwd, ws, "agent", "")
			if err != nil {
				t.Fatal(err)
			}
			spaces := layoutSpaces(docOf(t, hc))
			if len(spaces) != tc.spaces {
				t.Fatalf("spaces %v", spaces)
			}
			for _, space := range spaces {
				if space["id"] == created.SpaceID && space["folder"] != tc.cwd {
					t.Errorf("started in %v for %s", space, tc.cwd)
				}
			}
		})
	}
}

func TestHerdrCoreConcurrentSpaceReused(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = map[string]any{"spaces": []any{}}
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 {
			hc.doc, hc.docVer = appDoc("/work/api"), hc.docVer+1
			hc.terms[0]["labels"].(map[string]any)[herdrSeenLabel] = "7" // the app has already shown the terminal
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	created, err := hcHost(hc).CreateSpace(context.Background(), "/work/api", "api")
	if err != nil {
		t.Fatal(err)
	}
	spaces := layoutSpaces(docOf(t, hc))
	if len(spaces) != 1 || created.SpaceID != "S1" || len(layoutTabs(spaces[0])) != 2 {
		t.Fatalf("created %+v, spaces %v", created, spaces)
	}
	term, err := hcHost(hc).RawTerminal(context.Background(), created.Pane.ID)
	if err != nil {
		t.Fatal(err)
	}
	if term.Labels[herdrSpaceLabel] != "S1" || term.Labels[herdrTabLabel] != created.SlotID || term.Labels[herdrWhereLabel] != "api / 2" || term.Labels[herdrSeenLabel] != "7" {
		t.Errorf("labels %v", term.Labels)
	}
}

func TestHerdrCoreStartUsesCoreShell(t *testing.T) {
	for _, tc := range []struct{ node, core string }{{"/bin/zsh", "/usr/bin/fish"}, {"/usr/bin/fish", "/bin/zsh"}} {
		t.Run(filepath.Base(tc.core), func(t *testing.T) {
			n, _, hc, home := hcNode(t)
			withPaneShell(t, tc.node)
			n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond
			proj := mkdir(t, filepath.Join(home, "project"))
			hc.doc = appDoc(proj)
			hc.handle("terminal.run", func(p map[string]any) any {
				term := hcTerminal("t101", "", "", 50, tc.core, proj, "", "", "")
				term["argv"], term["labels"] = []string{tc.core}, p["labels"]
				hc.setTerminals(term)
				return term
			})
			var line, script string
			hc.handle("terminal.send", func(p map[string]any) any {
				line = str(p["text"])
				files, _ := filepath.Glob(filepath.Join(n.dir, startScriptPrefix+"*"))
				if len(files) == 1 {
					b, err := os.ReadFile(files[0])
					if err != nil {
						return hcFail{"unavailable"}
					}
					script = string(b)
				}
				return map[string]any{}
			})
			_, _ = request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": proj})
			prefix := ". "
			fish := filepath.Base(tc.core) == "fish"
			if fish {
				prefix = "source "
			}
			if !strings.HasPrefix(line, prefix) || script == "" || strings.Contains(script, "\nunset ") == fish {
				t.Errorf("core %s, node %s: line %q, script %q", tc.core, tc.node, line, script)
			}
		})
	}
}

func TestHerdrCoreShellForProbeAndAdoptedPane(t *testing.T) {
	for _, shell := range []string{"/bin/zsh", "/usr/bin/fish"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			hc := newFakeHC(t)
			hc.handle("terminal.run", func(map[string]any) any {
				term := hcTerminal("t1", "", "", 50, shell, "/work", "", "", "")
				term["argv"] = []string{shell}
				return term
			})
			created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if probe := (&Node{}).probeFor(ctx, startID, "claude", paneShells(ctx, created)); probe.paneShell != filepath.Base(shell) {
				t.Errorf("probe shell %q", probe.paneShell)
			}
			ctx = withAdoptedPane(ctx, created, []string{"/bin/bash"})
			if shells := paneShells(ctx, created); len(shells) != 1 || shells[0] != "/bin/bash" {
				t.Errorf("adopted shell %v", shells)
			}
		})
	}
}

func TestHerdrCoreExplicitSpaceStaysSelectedOnConflict(t *testing.T) {
	hc := newFakeHC(t)
	hc.doc = appDoc("/elsewhere")
	sets := 0
	hc.handle("doc.set", func(p map[string]any) any {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		sets++
		if sets == 1 {
			doc := appDoc("/work/api")
			layoutSpaces(doc)[0]["id"] = "S2"
			doc["spaces"] = append(doc["spaces"].([]any), layoutSpaces(appDoc("/elsewhere"))[0])
			hc.doc, hc.docVer = doc, hc.docVer+1
			return hcFail{"conflict"}
		}
		hc.doc, hc.docVer = p["value"], hc.docVer+1
		return map[string]any{"version": hc.docVer}
	})
	created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work/api", "agent")
	if err != nil {
		t.Fatal(err)
	}
	spaces := layoutSpaces(docOf(t, hc))
	if created.SpaceID != "S1" || len(layoutTabs(spaces[0])) != 1 || len(layoutTabs(spaces[1])) != 2 {
		t.Fatalf("created %+v, spaces %v", created, spaces)
	}
}

func TestHerdrCorePlacementCleanupErrors(t *testing.T) {
	for _, kind := range []string{"unavailable", "still live"} {
		t.Run(kind, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = appDoc("/work")
			hc.handle("doc.set", func(map[string]any) any { return hcFail{"conflict"} })
			hc.handle("terminal.kill", func(map[string]any) any {
				if kind == "still live" {
					return map[string]any{"state": "live"}
				}
				return hcFail{kind}
			})
			created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
			if created != nil || err == nil || !strings.Contains(err.Error(), "conflict") || !strings.Contains(err.Error(), "cleanup of t101 failed") {
				t.Fatalf("created %+v, error %v", created, err)
			}
			if len(hc.trace("doc.set")) != layoutTries || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("terminal.send")) != 0 {
				t.Errorf("calls %v", hc.trace())
			}
		})
	}
}

func TestHerdrCoreUnknownOpenedShellIsClosed(t *testing.T) {
	for _, argv := range [][]string{nil, {"unknown"}} {
		hc := newFakeHC(t)
		hc.doc = appDoc("/work")
		hc.handle("terminal.run", func(map[string]any) any { return map[string]any{"address": "t1", "argv": argv} })
		created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
		if created != nil || !errors.Is(err, host.ErrNotDelivered) || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("terminal.send", "doc.set")) != 0 {
			t.Errorf("argv %v: created %+v, error %v, calls %v", argv, created, err, hc.trace())
		}
	}
}

func TestHerdrCorePlacementChangesBeforeCommit(t *testing.T) {
	for _, scenario := range []string{"space removed", "layout removed", "label refused"} {
		t.Run(scenario, func(t *testing.T) {
			hc := newFakeHC(t)
			hc.doc = appDoc("/work")
			hc.handle("terminal.run", func(p map[string]any) any {
				hc.mu.Lock()
				defer hc.mu.Unlock()
				switch scenario {
				case "space removed":
					hc.doc = map[string]any{"spaces": []any{}}
				case "layout removed":
					hc.doc = nil
				case "label refused":
					layoutSpaces(hc.doc.(map[string]any))[0]["name"] = "Renamed"
				}
				term := hcTerminal("t1", "", "", 50, "zsh", "/work", "", "", "")
				term["labels"] = p["labels"]
				return term
			})
			hc.handle("terminal.label", func(map[string]any) any { return hcFail{"unavailable"} })
			created, err := hcHost(hc).CreateSlot(context.Background(), "S1", "/work", "agent")
			if created != nil || err == nil || len(hc.trace("terminal.kill")) != 1 || len(hc.trace("doc.set", "terminal.send")) != 0 {
				t.Errorf("created %+v, error %v, calls %v", created, err, hc.trace())
			}
		})
	}
}
