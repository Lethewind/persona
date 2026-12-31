//go:build !node_shard || node_host

package node

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/testkit"
)

// Characterization tests of the TUI driving (session.modes: permission mode, effort) and the screen reads
// (session.screen, session.screen.before, the suggestion shown in the list) against herdr: the keys pressed and the
// reads made, in order.

func TestHerdrTUISetModePressesShiftTabUntilTheFooterShowsIt(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""),
		claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/m", ""))
	cycleModes(t, f, "w1:p1", "default")
	if err := setModes(t, n, sidA, "plan", ""); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace(), []string{
		readVisible("w1:p1"), // check for an approval before entering the mode cycle
		readVisible("w1:p1"), shiftTab("w1:p1"),
		readVisible("w1:p1"), shiftTab("w1:p1"),
		readVisible("w1:p1"),
	})

	// Already there: preflight and footer, no keys.
	f.reset()
	if err := setModes(t, n, sidA, "plan", ""); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace(), []string{readVisible("w1:p1"), readVisible("w1:p1")})

	// No footer (a dialog in front): refused after one read, nothing pressed.
	f.reset()
	f.setScreen("w1:p2", screenFixture(t, "claude-2.1.312-trust-162.txt"))
	if err := setModes(t, n, sidB, "plan", ""); rpcCode(err) != screen.DialogOpen {
		t.Fatalf("err %v", err)
	}
	assertTrace(t, f.trace(), []string{readVisible("w1:p2")})
}

// bypassPermissions is not in a running session's cycle: len(cycle)+1 tries, then the error says so (the TUI is
// left in whatever mode the last press reached).
func TestHerdrTUISetModeGivesUpOnBypass(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
	cycleModes(t, f, "w1:p1", "auto")
	err := setModes(t, n, sidA, "bypassPermissions", "")
	if err == nil || !strings.Contains(err.Error(), "全部放行") {
		t.Fatalf("err %v", err)
	}
	want := []string{readVisible("w1:p1")}
	for range 6 { // a full TUI mode cycle plus one extra shift+tab
		want = append(want, readVisible("w1:p1"), shiftTab("w1:p1"))
	}
	want = append(want, readVisible("w1:p1")) // what the last key did: the list shows the mode the terminal is left in
	assertTrace(t, f.trace(), want)
}

func effortSent(pane string, rights int) []string {
	keys := []string{"left", "left", "left", "left", "left", "left"}
	for range rights {
		keys = append(keys, "right")
	}
	return []string{
		call("session.snapshot", nil),
		readVisible(pane), // approval can precede the host status
		readANSI(pane),    // the box, colored: Claude's grey suggestion is not a draft
		call("pane.send_text", map[string]any{"pane_id": pane, "text": "/effort"}),
		readVisible(pane), // no dialog before Enter
		sendKeys(pane, "enter"),
		readVisible(pane), // the picker
		sendKeys(pane, keys...),
		readVisible(pane), // confirm only if the picker is still visible
	}
}

// The older list picker: to the left end, one right per level, "s" for this session only.
func TestHerdrTUISetEffortWithTheListPicker(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/e", ""))
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
	done := empty + "\n  ⎿  Set effort level to high (this session only)\n"
	f.screenSteps("w1:p1", func(c herdrCall) bool { return isKeys("enter")(c) || isKeys("s")(c) }, empty, listPicker, done)
	if err := setModes(t, n, sidA, "", "high"); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace(), append(effortSent("w1:p1", 2), sendKeys("w1:p1", "s"), readVisible("w1:p1")))
}

// The slider (Claude Code 2.1.2xx): the same walk, Enter confirms. An effort set in the environment wins: an error.
func TestHerdrTUISetEffortWithTheSlider(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/e", ""))
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
	overridden := empty + "\n  ⎿  CLAUDE_CODE_EFFORT_LEVEL=low overrides this session's effort\n"
	f.screenSteps("w1:p1", isKeys("enter"), empty, slider, overridden)
	err := setModes(t, n, sidA, "", "max")
	if err == nil || !strings.Contains(err.Error(), "CLAUDE_CODE_EFFORT_LEVEL=low") {
		t.Fatalf("err %v", err)
	}
	assertTrace(t, f.trace(), append(effortSent("w1:p1", 4), sendKeys("w1:p1", "enter"), readVisible("w1:p1")))
}

func TestHerdrTUISetEffortWithThe330Slider(t *testing.T) {
	for _, tt := range []struct {
		name, opened, selected, effort, key, outcome string
		rights                                       int
	}{
		{"s applies a savable level", slider330Enter, slider330Save, "medium", "s", "◐ medium · /effort", 1},
		{"enter applies a session-only level", slider330Save, slider330Enter, "max", "enter", "◈ max · /effort", 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const pane = "w1:p1"
			n, f, _ := herdrNode(t)
			seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, pane, "w1:t1", "w1", "/tmp/e", ""))
			empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
			done := empty + "\n  " + tt.outcome + "\n"
			f.screenSteps(pane, isKeys(), empty, tt.opened, tt.selected, done)
			if err := setModes(t, n, sidA, "", tt.effort); err != nil {
				t.Fatal(err)
			}
			assertTrace(t, f.trace(), append(effortSent(pane, tt.rights),
				sendKeys(pane, tt.key), readVisible(pane)))
		})
	}
}

// A draft in the box: refused after one read. A picker that never opens: 15 reads, then the screen is watched
// for a picker that comes up late (#34199): only reads, nothing more pressed while none shows.
func TestHerdrTUISetEffortRefusesADraftAndNeverEscapesWithoutAPicker(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/e", ""),
		claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/e", ""))
	f.setScreen("w1:p1", screenFixture(t, "claude-2.1.312-typed-162.txt"))
	if err := setModes(t, n, sidA, "", "low"); err == nil {
		t.Fatal("typed /effort after a draft")
	}
	assertTrace(t, f.trace(), []string{call("session.snapshot", nil), readVisible("w1:p1"), readANSI("w1:p1")})

	f.reset()
	f.setScreen("w1:p2", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	if err := setModes(t, n, sidB, "", "low"); err == nil || !strings.Contains(err.Error(), "/effort") {
		t.Fatalf("err %v", err)
	}
	want := effortSent("w1:p2", 0)[:6]
	for range 15 {
		want = append(want, readVisible("w1:p2"))
	}

	got := f.trace()
	if len(got) <= len(want) {
		t.Fatalf("no watch for a late picker: %v", got)
	}
	assertTrace(t, got[:len(want)], want)
	for _, c := range got[len(want):] {
		if c != readVisible("w1:p2") {
			t.Fatalf("while watching for a late picker: %s", c)
		}
	}
}

// The grey next-message suggestion Claude Code shows after a turn is not a draft: the effort changes over it (#1434).
// Words typed over it are, and are left alone.
func TestHerdrTUISetEffortOverASuggestion(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/e", ""),
		claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/e", ""))
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-suggestion-171.txt"), screenFixture(t, "claude-2.1.312-suggestion-171.ansi"))
	done := screenFixture(t, "claude-2.1.312-empty-162.txt") + "\n  ⎿  Set effort level to high (this session only)\n"
	steps := []string{listPicker, done}
	f.after(func(c herdrCall) {
		if str(c.Params["pane_id"]) == "w1:p1" && (isKeys("enter")(c) || isKeys("s")(c)) && len(steps) > 0 {
			f.setScreen("w1:p1", steps[0])
			steps = steps[1:]
		}
	})
	if err := setModes(t, n, sidA, "", "high"); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace(), append(effortSent("w1:p1", 2), sendKeys("w1:p1", "s"), readVisible("w1:p1")))

	f.reset()
	f.setScreens("w1:p2", screenFixture(t, "claude-2.1.312-suggestion-typed-171.txt"), screenFixture(t, "claude-2.1.312-suggestion-typed-171.ansi"))
	if err := setModes(t, n, sidB, "", "low"); err == nil || !strings.Contains(err.Error(), "还没发出的文字") {
		t.Fatalf("err %v", err)
	}
	assertTrace(t, f.trace(), []string{call("session.snapshot", nil), readVisible("w1:p2"), readANSI("w1:p2")})
}

// While Persona drives the effort picker herdr reports the agent blocked; the list shows it idle until the change is
// done, then as herdr says.
func TestHerdrTUIDrivingShowsBlockedAsIdle(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/e", ""))
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
	f.screenSteps("w1:p1", func(c herdrCall) bool { return isKeys("enter")(c) || isKeys("s")(c) }, empty, listPicker,
		empty+"\n  ⎿  Set effort level to low (this session only)\n")
	opened := make(chan struct{})
	var once sync.Once
	f.after(func(c herdrCall) {
		if isKeys("enter")(c) {
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusBlocked, "w1:p1", "w1:t1", "w1", "/tmp/e", "")}, nil))
			once.Do(func() { close(opened) })
		}
	})
	done := make(chan error, 1)
	go func() { done <- setModes(t, n, sidA, "", "low") }()
	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("the picker was never opened")
	}
	if s := byID(listSessions(t, n))[sidA]; s.Status != proto.StatusIdle {
		t.Errorf("while driving: %s", s.Status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := byID(listSessions(t, n))[sidA]; s.Status != proto.StatusBlocked {
		t.Errorf("after: %s", s.Status)
	}
}

// Both a standalone effort and a legacy explicit queue request wait while
// Claude is busy or blocked. Neither touches the dialog.
func TestHerdrModesRefusals(t *testing.T) {
	n, f, home := herdrNode(t)
	writeRollout(t, home, sidC, "/tmp/x", time.Now(), time.Now())
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/e", ""),
		claudeAgent(sidB, proto.StatusBlocked, "w1:p2", "w1:t2", "w1", "/tmp/e", ""))
	for _, id := range []string{sidA, sidB} {
		if err := setModes(t, n, id, "", "low"); err != nil || n.books().Picks().EffortChange(id).Target() != "low" {
			t.Fatalf("standalone effort did not queue: %v", err)
		}
		reply, err := request(t, n, "session.modes", map[string]any{"session_id": id, "effort": "high", "queue_effort": true})
		if err != nil || reply["pending_effort"] != "high" {
			t.Errorf("%s: queued effort reply = %v, %v", id, reply, err)
		}
	}
	if err := setModes(t, n, sidC, "plan", ""); err == nil || !strings.Contains(err.Error(), "Codex / TRAE CLI") {
		t.Errorf("codex: %v", err)
	}
	if err := setModes(t, n, sidA, "sideways", ""); err == nil {
		t.Error("unknown mode")
	}
	if got := drove(f); len(got) != 0 {
		t.Fatalf("touched terminal: %v", got)
	}
	for _, id := range []string{sidA, sidB} {
		if got := n.books().Picks().EffortChange(id).Target(); got != "high" {
			t.Errorf("%s: pending effort %q", id, got)
		}
	}
}

// session.screen: source is visible unless "recent"; lines are clamped (visible ≤ 400, recent ≤ 20000, ≤ 0 → 60);
// ansi reads with the escapes kept; the status is herdr's for the agent. A session herdr does not have: offline.
func TestHerdrScreenReads(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/s", ""))
	f.setScreen("w1:p1", "hello")
	for _, c := range []struct {
		lines  int
		source string
		ansi   bool
	}{{0, "", false}, {10, "visible", false}, {1000, "visible", false}, {0, "recent", false}, {50000, "recent", false},
		{-5, "scrollback", false}, {30, "recent", true}} {
		format := ""
		if c.ansi {
			format = "ansi"
		}
		res, err := request(t, n, "session.screen", map[string]any{"session_id": sidA, "lines": c.lines, "source": c.source, "format": format})
		if err != nil || res["text"] != "hello" || res["status"] != proto.StatusWorking {
			t.Fatalf("%+v: %v %v", c, res, err)
		}
	}
	read := func(source string, lines int) string {
		return call("pane.read", map[string]any{"pane_id": "w1:p1", "source": source, "lines": lines})
	}
	assertTrace(t, f.trace(), []string{
		read("visible", 60), read("visible", 10), read("visible", 400), read("recent", 60), read("recent", 20000),
		read("visible", 60),
		call("pane.read", map[string]any{"pane_id": "w1:p1", "source": "recent", "lines": 30, "format": "ansi", "strip_ansi": false}),
	})

	f.reset()
	res, err := request(t, n, "session.screen", map[string]any{"session_id": sidB})
	if err != nil || res["text"] != "" || res["status"] != proto.StatusOffline {
		t.Fatalf("offline: %v %v", res, err)
	}
	assertTrace(t, f.trace(), []string{call("session.snapshot", nil)})
}

func numbered(from, to int) string {
	var b strings.Builder
	for i := from; i <= to; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

// session.screen.before: one read of herdr's whole scrollback (1000 lines), the page right before the anchor (the
// match nearest len-loaded when it repeats); at_limit once the page reaches the start of a full scrollback; with ansi
// a second read gives the same rows with colors, used only when the row counts agree.
func TestHerdrScreenBefore(t *testing.T) {
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/s", ""))
	before := func(anchor []string, lines, loaded int, ansi bool) map[string]any {
		t.Helper()
		format := ""
		if ansi {
			format = "ansi"
		}
		res, err := request(t, n, "session.screen.before", map[string]any{"session_id": sidA, "anchor": anchor, "lines": lines,
			"loaded": loaded, "format": format})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	recent := call("pane.read", map[string]any{"pane_id": "w1:p1", "source": "recent", "lines": 1000})
	recentANSI := call("pane.read", map[string]any{"pane_id": "w1:p1", "source": "recent", "lines": 1000, "format": "ansi", "strip_ansi": false})

	f.setScreen("w1:p1", numbered(1, 30))
	got := before([]string{"line 21", "line 22"}, 5, 10, false)
	if got["text"] != "line 16\nline 17\nline 18\nline 19\nline 20" || got["has_more"] != true || got["at_limit"] != false {
		t.Fatalf("page %v", got)
	}
	// Default 200 lines: from the top, nothing more, a short pane is not at herdr's limit.
	got = before([]string{"line 3"}, 0, 28, false)
	if got["text"] != "line 1\nline 2" || got["has_more"] != false || got["at_limit"] != false {
		t.Fatalf("top %v", got)
	}
	assertTrace(t, f.trace(), []string{recent, recent})

	// A full scrollback: reaching its top is at_limit; an anchor not found is an empty page. Redraws repeat the
	// anchor: the copy nearest len-loaded is the one.
	f.reset()
	f.setScreen("w1:p1", numbered(1, 1000))
	got = before([]string{"line 5"}, 200, 996, false)
	if got["has_more"] != false || got["at_limit"] != true || !strings.HasPrefix(str(got["text"]), "line 1\n") {
		t.Fatalf("limit %v", got)
	}
	got = before([]string{"not there"}, 200, 0, false)
	if got["text"] != "" || got["has_more"] != false || got["at_limit"] != true {
		t.Fatalf("missing anchor %v", got)
	}
	f.setScreen("w1:p1", "a\nX\nb\nc\nX\nd\n")
	if got = before([]string{"X"}, 1, 5, false); got["text"] != "a" {
		t.Fatalf("near the top: %v", got)
	}
	if got = before([]string{"X"}, 1, 2, false); got["text"] != "c" {
		t.Fatalf("near the end: %v", got)
	}
	assertTrace(t, f.trace(), []string{recent, recent, recent, recent})

	// ansi: the colored rows when they line up with the plain ones.
	f.reset()
	f.setScreens("w1:p1", "a\nb\nc\n", "\x1b[1ma\x1b[0m\r\n\x1b[2mb\x1b[0m\r\nc\r\n")
	if got = before([]string{"c"}, 5, 1, true); got["text"] != "\x1b[1ma\x1b[0m\n\x1b[2mb\x1b[0m" {
		t.Fatalf("ansi %q", got["text"])
	}
	f.setScreens("w1:p1", "a\nb\nc\n", "new\r\na\r\nb\r\nc\r\n") // output arrived between the reads
	if got = before([]string{"c"}, 5, 1, true); got["text"] != "a\nb" {
		t.Fatalf("misaligned ansi %q", got["text"])
	}
	// The same count of rows, shifted (a full scrollback that dropped its oldest row as output arrived, or a host that
	// trimmed a colored blank last row only in one read): the rows' text differs, so the plain page stands.
	f.setScreens("w1:p1", "a\nb\nc\n", "\x1b[1mb\x1b[0m\r\nc\r\nd\r\n")
	if got = before([]string{"c"}, 5, 1, true); got["text"] != "a\nb" {
		t.Fatalf("shifted ansi %q", got["text"])
	}
	// Trailing white space herdr's plain read drops (the no-break space after an empty box's prompt mark, an
	// ideographic space) does not make aligned rows look shifted: the colors stay.
	f.setScreens("w1:p1", "a\n❯\nc\n", "\x1b[1ma　\x1b[0m\r\n\x1b[2m❯ \x1b[0m\r\nc\r\n")
	if got = before([]string{"c"}, 5, 1, true); got["text"] != "\x1b[1ma　\x1b[0m\n\x1b[2m❯ \x1b[0m" {
		t.Fatalf("trailing unicode space ansi %q", got["text"])
	}
	assertTrace(t, f.trace(), []string{recent, recentANSI, recent, recentANSI, recent, recentANSI, recent, recentANSI})

	// A session herdr does not have: looked for once, refused.
	f.reset()
	if _, err := request(t, n, "session.screen.before", map[string]any{"session_id": sidB, "anchor": []string{"x"}}); err == nil {
		t.Fatal("paged a session that is not running")
	}
	assertTrace(t, f.trace(), []string{call("session.snapshot", nil)})
}

// A turn that ends (working → idle in the list) reads the screen with colors until Claude's grey suggestion shows,
// and the list carries it; a draft in the box stops the reads at once.
func TestHerdrSuggestionAfterATurnIsListed(t *testing.T) {
	withSuggestReads(t, 0, 10*time.Millisecond, 20*time.Millisecond)
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f,
		claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/g", ""),
		claudeAgent(sidB, proto.StatusWorking, "w1:p2", "w1:t2", "w1", "/tmp/g", ""))
	empty := screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.setScreens("w1:p1", "", empty)
	f.setScreens("w1:p2", "", screenFixture(t, "claude-2.1.312-suggestion-typed-171.ansi"))
	f.after(func(c herdrCall) { // the suggestion shows after the first read
		if c.Method == "pane.read" && c.Params["pane_id"] == "w1:p1" {
			f.setScreens("w1:p1", "", screenFixture(t, "claude-2.1.312-suggestion-171.ansi"))
		}
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", "/tmp/g", ""),
		claudeAgent(sidB, proto.StatusIdle, "w1:p2", "w1:t2", "w1", "/tmp/g", ""),
	}, nil))
	if s := byID(listSessions(t, n))[sidA]; s.Suggestion != "" { // the reads start
		t.Fatalf("at once: %q", s.Suggestion)
	}
	deadline := time.Now().Add(10 * time.Second)
	for byID(listSessions(t, n))[sidA].Suggestion != "add all three to the README" {
		if time.Now().After(deadline) {
			t.Fatalf("no suggestion; reads: %v", f.trace("pane.read"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // past every scheduled read: none may follow
	if s := byID(listSessions(t, n))[sidB]; s.Suggestion != "" {
		t.Errorf("over a draft: %q", s.Suggestion)
	}
	var p1, p2 []string
	for _, c := range f.calls() {
		switch {
		case c.Method == "pane.read" && c.Params["pane_id"] == "w1:p1":
			p1 = append(p1, c.String())
		case c.Method == "pane.read":
			p2 = append(p2, c.String())
		}
	}
	assertTrace(t, p1, []string{readANSI("w1:p1"), readANSI("w1:p1")})
	assertTrace(t, p2, []string{readANSI("w1:p2")})
}

func TestTerminalPicksMergeAtApproval(t *testing.T) {
	testkit.CheckTerminalPicksMergeAtApproval(t, claudeQueue)
}

func TestTerminalStaleIdleNeverAnswersApproval(t *testing.T) {
	testkit.CheckTerminalStaleIdleNeverAnswersApproval(t, claudeQueue)
}

func TestTerminalModelIgnoresStaleAcknowledgement(t *testing.T) {
	testkit.CheckTerminalModelIgnoresStaleAcknowledgement(t, claudeQueue)
}

func TestTerminalModelConfirmationDoesNotReplayOrAnswer(t *testing.T) {
	testkit.CheckTerminalModelConfirmationDoesNotReplayOrAnswer(t, claudeQueue)
}

func TestTerminalEffortRejectsSilentClamp(t *testing.T) {
	testkit.CheckTerminalEffortRejectsSilentClamp(t, claudeQueue)
}

func TestTerminalEffortRechecksCLICatalogBeforeTyping(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	queueTestModel(t, n, "sonnet", "xhigh")
	key := n.home + "\x00claude\x00claude\x00" + n.catalogFingerprint("claude")
	_, err := readLauncherModelsCache(key, true, nil, func() (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "sonnet", Resolved: "claude-sonnet-4-6", Efforts: []string{"low", "medium", "high", "max"}}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.setStatus(proto.StatusIdle)
	if err := n.terminalEdits().ApplyQueuedModelLocked(t.Context(), sidA); rpcCode(err) != "bad_request" || len(f.typed()) != 0 {
		t.Fatalf("unexpected application: %v, typed=%v", err, f.typed())
	}
	if q := n.switching().QueuedModel(sidA); q == nil || q.Error == "" {
		t.Fatal("missing failed model pick")
	}
}

func TestTerminalPermissionWaitsForHookThenApplies(t *testing.T) {
	n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
	knownProcess(t, n, 4101)
	events := modeRestartEvents(t, n)
	n.noteModes(sidA, proto.ModeBypass, "")
	leave := n.enterActiveAsk(context.Background(), proto.Interaction{SessionID: sidA})
	cycleModes(t, f, "w1:p1", "acceptEdits")
	if err := setModes(t, n, sidA, proto.ModeDefault, ""); err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, n, sidA)
	n.execution().Writes().Take(sidA)()
	if m, failed := row.PendingPermission(); m != proto.ModeDefault || failed || len(drove(f)) != 0 {
		t.Fatalf("applied at approval: %v, %v, %v", m, failed, drove(f))
	}
	leave()
	waitFor(t, "permission after approval", func() bool {
		row := rowOf(t, n, sidA)
		m, _ := row.PendingPermission()
		return m == "" && row.PermissionMode == proto.ModeDefault
	})
	if e := outcome(t, events, proto.ModeRestartDone); e.Mode != proto.ModeDefault {
		t.Fatal(e)
	}
}

func TestTerminalPermissionReplacesOrCancelsBypass(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, _, _, _ := switchNode(t, proto.StatusBlocked, nil)
	knownProcess(t, n, 4101)
	n.noteModes(sidA, proto.ModeDefault, "")
	for _, mode := range []string{proto.ModePlan, proto.ModeBypass, "acceptEdits", proto.ModeBypass, proto.ModeDefault} {
		if err := setModes(t, n, sidA, mode, ""); err != nil {
			t.Fatal(err)
		}
		row := rowOf(t, n, sidA)
		pending, failed := row.PendingPermission()
		if failed || row.BypassPending != (mode == proto.ModeBypass) || (mode == proto.ModeBypass || mode == proto.ModeDefault) && pending != "" {
			t.Fatalf("pick %q left pending=%q bypass=%v", mode, pending, row.BypassPending)
		}
	}
	n.switching().TryRestart(sidA)
	if len(drove(f)) > 0 || n.books().Switches().Restarts().Ticket(sidA).Mode() != "" {
		t.Fatal("a cancelled grant ran")
	}
}

func TestTerminalPermissionIsBoundToOriginalProcess(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusBlocked, nil)
	run := knownProcess(t, n, 4101)
	events := modeRestartEvents(t, n)
	if err := setModes(t, n, sidA, "acceptEdits", ""); err != nil {
		t.Fatal(err)
	}
	run(4202, true)
	hookedProcess(n, sidA, 4202, "linux:4202")
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	waitFor(t, "permission dropped after a process replacement", func() bool {
		mode, _ := rowOf(t, n, sidA).PendingPermission()
		return mode == ""
	})
	if e := outcome(t, events, proto.ModeRestartDropped); e.Reason != proto.ModeRestartReasonProcessReplaced || len(drove(f)) != 0 {
		t.Fatalf("event=%+v keys=%v", e, drove(f))
	}
}

func TestTerminalPermissionFailureIsNotAGrant(t *testing.T) {
	n, f, _, cwd, _ := switchNode(t, proto.StatusBlocked, nil)
	n.noteModes(sidA, proto.ModeDefault, "")
	events := modeRestartEvents(t, n)
	if err := setModes(t, n, sidA, proto.ModePlan, ""); err != nil {
		t.Fatal(err)
	}
	f.setScreen("w1:p1", "unrecognized screen")
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	waitFor(t, "failed pick", func() bool {
		row := rowOf(t, n, sidA)
		mode, failed := row.PendingPermission()
		return mode == proto.ModePlan && failed && row.PermissionMode == proto.ModeDefault
	})
	if e := outcome(t, events, proto.ModeRestartFailed); e.Mode != proto.ModePlan || len(drove(f)) > 0 {
		t.Fatal(e)
	}
}

func TestTerminalModeSwitchWaitsOutAHistoryRead(t *testing.T) {
	testkit.CheckTerminalModeSwitchWaitsOutAHistoryRead(t, claudeQueue)
}

func TestTerminalModeSwitchUnseenIsUnknown(t *testing.T) {
	old := paneDialogEvery
	paneDialogEvery = 0
	t.Cleanup(func() { paneDialogEvery = old })
	testkit.CheckTerminalModeSwitchUnseenIsUnknown(t, claudeQueue)
}

func TestTerminalPermissionFailureReadsBackIntermediateMode(t *testing.T) {
	testkit.CheckTerminalPermissionFailureReadsBackIntermediateMode(t, claudeQueue)
}

func TestTerminalPermissionFailedReductionHoldsNextSend(t *testing.T) {
	testkit.CheckTerminalPermissionFailedReductionHoldsNextSend(t, claudeQueue)
}

func TestTerminalPermissionReadonlyCannotGrant(t *testing.T) {
	testkit.CheckTerminalPermissionReadonlyCannotGrant(t, claudeQueue)
}

func TestTerminalRestartNeverQuitsOverDraftOrApproval(t *testing.T) {
	for _, fixture := range []string{"claude-2.1.312-typed-162", "claude-2.1.322-danger-shell-57"} {
		t.Run(fixture, func(t *testing.T) {
			n, f, _, _, _ := switchNode(t, proto.StatusIdle, nil)
			knownProcess(t, n, 4101)
			plain := screenFixture(t, fixture+".txt")
			f.setScreens("w1:p1", plain, plain)
			n.books().Switches().Restarts().Set(sidA, proto.ModeBypass, time.Now(), switchflow.NewProcess(4101, "linux:4101", "", 0))
			n.switching().TryRestart(sidA)
			if n.books().Switches().Restarts().Ticket(sidA).Mode() != proto.ModeBypass || len(drove(f)) != 0 {
				t.Fatalf("did not wait: pending=%q keys=%v", n.books().Switches().Restarts().Ticket(sidA).Mode(), drove(f))
			}
		})
	}
}

func TestTerminalRestartResumesWithMergedPicks(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, _, cwd, _ := switchNode(t, proto.StatusWorking, nil)
	knownProcess(t, n, 4101)
	events := modeRestartEvents(t, n)
	queueTestModel(t, n, "sonnet", "low")
	if err := setModes(t, n, sidA, proto.ModeBypass, ""); err != nil {
		t.Fatal(err)
	}
	queueTestModel(t, n, "opus", "")
	if err := setModes(t, n, sidA, "", "high"); err != nil {
		t.Fatal(err)
	}
	if len(drove(f)) != 0 {
		t.Fatal("typed before rest")
	}
	empty, ansi := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.after(func(c herdrCall) {
		switch {
		case c.Method == "agent.prompt":
			f.setScreens("w1:p1", empty+"\n❯ /model opus\n  ⎿  Set model to Opus\n", ansi)
		case isKeys("enter")(c):
			f.setScreens("w1:p1", listPicker, ansi)
		case isKeys("s")(c):
			f.setScreens("w1:p1", empty+"\n  ⎿  Set effort level to high (this session only)\n", ansi)
		}
	})
	// Ignore the picker keys; only the two quit keys return the pane to the shell.
	quits := 0
	f.after(func(c herdrCall) {
		if isKeys("ctrl+c")(c) {
			quits++
			if quits == 2 {
				f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
			}
		}
	})
	comesUpWhen(f, "w1:p1", func(string) bool { return true })
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	sh := n.books().Switches().Restarts()
	waitFor(t, "restart with merged picks", func() bool {
		repick(sh, sidA, time.Now())
		n.switching().TryRestart(sidA)
		return sh.Ticket(sidA).Mode() == ""
	})
	typed := restartTyped(f)
	for _, want := range []string{"--resume " + sidA, "--model opus", "--effort high", "--permission-mode " + proto.ModeBypass} {
		if !strings.Contains(typed, want) {
			t.Fatalf("missing %q in %q, events=%+v trace=%v", want, typed, events(), drove(f))
		}
	}
	st, _ := recordtest.Get(n.state, sidA)
	if st.PendingModel != nil || st.Model != "opus" || st.ModelEffort != "high" {
		t.Fatalf("resume state = %q %q pending=%+v", st.Model, st.ModelEffort, st.PendingModel)
	}
	t.Logf("confirmed original pane: --resume <same session> --model %s --effort %s --permission-mode %s", st.Model, st.ModelEffort, proto.ModeBypass)
}

func TestTerminalEffortEnvironmentWins(t *testing.T) {
	testkit.CheckTerminalEffortEnvironmentWins(t, claudeQueue)
}

func TestTerminalEffortValidatesThePendingModel(t *testing.T) {
	n, _, _ := modelQueueFixture(t, proto.StatusWorking, true)
	n.setManaged([]proto.ManagedLauncher{{Name: "work", Model: "small", Models: []proto.ProviderModel{{ID: "small", NoEffort: true}, {ID: "large", Efforts: []string{"low", "high"}}}}})
	recordtest.Edit(n.state, sidA, func(s *recordtest.Row) bool { s.Launcher = "work"; s.Model = "small"; return true })
	queueTestModel(t, n, "large", "high")
	if err := setModes(t, n, sidA, "", "xhigh"); err == nil {
		t.Fatal("accepted a missing level")
	}
	if got := assertPendingModel(t, n, "large"); got.Effort != "high" {
		t.Fatal(got)
	}
}
