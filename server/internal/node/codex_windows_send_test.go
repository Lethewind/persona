//go:build !node_shard || node_codex

package node

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// #19710: on Windows a terminal hands Codex a paste as key presses, which Codex gathers into one paste only once they
// stop coming, and an Enter that comes among them is taken into the paste instead of submitting it. Checked live on
// Windows 11 with Orca 1.4.287 and Codex 0.164: 290 ms after a 15-line paste (when the timed Enter went) the box still
// showed its placeholder; the text came a moment later and stayed there. These fakes play that terminal: the box shows
// the paste only after some looks, and an Enter written before it shows is swallowed. Orca hands the screen back
// without blank rows and Codex hides "? for shortcuts" while its box holds text, so the status row reads right under
// the draft.

const (
	cxWinText   = "First line of a synthetic message.\nSecond line, still the same message.\nThird and last line."
	cxWinStatus = `  gpt-6 low · ~\project`
)

// cxWinTall is a message of 40 lines, most of them short: under Codex's chip size, taller than its box.
func cxWinTall() string {
	all := []string{"A synthetic message of many short lines."}
	for i := 2; i <= 40; i++ {
		all = append(all, fmt.Sprintf("line %d", i))
	}
	return strings.Join(all, "\n")
}

// withCodexWindowsPaste makes the node send to Codex as it does on Windows (on) or elsewhere (off), with short waits.
func withCodexWindowsPaste(t *testing.T, on bool) {
	t.Helper()
	oldOn, oldShow, oldGap := codexWaitsForPaste, codexPasteShowBase, orcaSubmitGap
	codexWaitsForPaste = func() bool { return on }
	codexPasteShowBase, orcaSubmitGap = 300*time.Millisecond, time.Millisecond
	t.Cleanup(func() { codexWaitsForPaste, codexPasteShowBase, orcaSubmitGap = oldOn, oldShow, oldGap })
}

func TestCodexWindowsSendEntersOnceTheBoxShowsThePaste(t *testing.T) {
	rows := func(r ...string) map[string]any { return orcaRead(strings.Join(r, "\n"), "") }
	empty := rows("• Done.", "› Ask Codex to do anything", cxWinStatus, "  ? for shortcuts")
	pending := rows("• Done.", "› Ask Codex to do anything", cxWinStatus) // the keys still coming: nothing in the box yet
	lines := strings.Split(cxWinText, "\n")
	box := rows("• Done.", "› "+lines[0], "  "+lines[1], "  "+lines[2], cxWinStatus)
	chip := rows("• Done.", fmt.Sprintf("› [Pasted Content %d chars]", len([]rune(cxWinText))), cxWinStatus)
	sent := rows("• Done.", "› "+lines[0], "  "+lines[1], "  "+lines[2], "• OK", "› Ask Codex to do anything", cxWinStatus,
		"  ? for shortcuts")
	// A message of many short lines: Codex's box grows only so tall, then shows its last rows (live: lines 5 to 40 of
	// 40, the › on line 5).
	scrolled := []string{"• Done.", "› line 5"}
	for i := 6; i <= 40; i++ {
		scrolled = append(scrolled, fmt.Sprintf("  line %d", i))
	}
	tall := rows(append(scrolled, cxWinStatus)...)

	for _, tc := range []struct {
		name    string
		text    string // "": cxWinText
		windows bool
		shownAs map[string]any // nil: the box never shows the paste
		// submitted: Codex took the message (a turn began); else the send must say delivery is unknown.
		submitted bool
		enter     bool // the writes are the paste, then (enter) one carriage return
	}{
		{"windows, the box shows the paste after a while", "", true, box, true, true},
		{"windows, a long paste shown as a chip", "", true, chip, true, true},
		{"windows, a tall box shows the end of the paste", cxWinTall(), true, tall, true, true},
		{"windows, the box never shows the paste: no enter", "", true, nil, false, false},
		// Off Windows the host's own paste and timed enter go in, byte for byte as before. On this Windows-like terminal
		// the timed enter is swallowed, and the confirmation says so instead of reporting success.
		{"other systems, the host's paste and timed enter", "", false, box, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := cmp.Or(tc.text, cxWinText)
			want := []string{pasteStart + text + pasteEnd}
			if tc.enter {
				want = append(want, "\r")
			}
			withCodexWindowsPaste(t, tc.windows)
			oldStep, oldPoll, oldConfirm := codexStep, codexPoll, codexConfirm
			codexStep, codexPoll, codexConfirm = 5*time.Millisecond, 10*time.Millisecond, 300*time.Millisecond
			if tc.submitted {
				codexConfirm = 5 * time.Second // a confirmed send returns as soon as the box clears
			}
			t.Cleanup(func() { codexStep, codexPoll, codexConfirm = oldStep, oldPoll, oldConfirm })

			n, _, o, procs, home := orcaNode(t)
			writeOrcaCodexRollout(t, home, orcaCwd)
			o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "codex"))
			o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
				orcarttest.Agent("tab1:leaf1", "codex", "done")))
			procs.set("tab1:leaf1", orcaProc{pid: 5154, agent: "codex"})
			n.mu.Lock()
			n.panes["orca:tab1:leaf1"] = cxID
			n.mu.Unlock()
			if err := n.refreshHosts(context.Background()); err != nil {
				t.Fatalf("refreshHosts: %v", err)
			}
			assertCodexLiveWritable(t, n, "orca:tab1:leaf1")
			o.Reset()

			var mu sync.Mutex
			looks, shownLooks, enteredAt := 0, 0, -1
			submitted, swallowed := false, false
			o.Handle("terminal.read", func(map[string]any) any {
				mu.Lock()
				defer mu.Unlock()
				pasted, enters := false, 0
				for _, w := range orcaWritten(o) {
					switch {
					case strings.HasPrefix(w, pasteStart):
						pasted = true
					case w == "\r":
						enters++
					}
				}
				if enters > 0 && !submitted && !swallowed {
					enteredAt = shownLooks
					if shownLooks > 0 {
						submitted = true
					} else {
						swallowed = true
					}
				}
				switch {
				case submitted:
					return sent
				case !pasted:
					return empty
				}
				if looks++; tc.shownAs == nil || looks <= 3 {
					return pending
				}
				shownLooks++
				return tc.shownAs
			})

			_, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": text})
			mu.Lock()
			defer mu.Unlock()
			if got := orcaWritten(o); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("writes %q, want %q", got, want)
			}
			if tc.submitted {
				if err != nil {
					t.Fatalf("send: %v", err)
				}
				if !submitted || enteredAt < 2 {
					t.Fatalf("enter after %d looks showed the paste (submitted %v), want after two", enteredAt, submitted)
				}
				return
			}
			if !maybeDelivered(err) {
				t.Fatalf("send = %v, want delivery unknown: the message may sit in the box", err)
			}
			if submitted {
				t.Fatal("the fake took a submit the node did not confirm")
			}
		})
	}
}

// The same on herdr on Windows: the paste goes in as text and enter is pressed once the box shows it, not through
// agent.prompt or a timed enter.
func TestCodexWindowsSendOnHerdr(t *testing.T) {
	withCodexWindowsPaste(t, true)
	n, f, _ := codexNode(t, proto.StatusIdle)
	f.setScreen(cxPane, cxEmpty)
	var mu sync.Mutex
	pasted, submitted, swallowed, looks := false, false, false, 0
	f.after(func(c herdrCall) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.Method == "pane.send_text":
			pasted = true
		case isKeys("enter")(c):
			if looks > 4 {
				submitted = true
				f.setScreen(cxPane, cxEmpty)
			} else {
				swallowed = true
			}
		case c.Method == "pane.read" && pasted && !submitted && !swallowed:
			if looks++; looks == 3 { // a draft's further lines are indented under its first, as Codex draws them
				f.setScreen(cxPane, cxBox(strings.ReplaceAll(cxWinText, "\n", "\n  ")))
			}
		}
	})
	if _, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": cxWinText}); err != nil {
		t.Fatalf("send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !submitted || swallowed {
		t.Fatalf("submitted %v, swallowed %v: enter must wait for the box to show the paste", submitted, swallowed)
	}
	if calls := f.trace("agent.prompt"); len(calls) != 0 {
		t.Fatalf("agent.prompt used on Windows: %v", calls)
	}
	var pastes []string
	for _, c := range f.calls() {
		if c.Method == "pane.send_text" {
			pastes = append(pastes, str(c.Params["text"]))
		}
	}
	if len(pastes) != 1 || pastes[0] != pasteStart+cxWinText+pasteEnd {
		t.Fatalf("pastes %q, want the message once, bracketed", pastes)
	}
	if got := f.trace("pane.send_keys"); len(got) != 1 {
		t.Fatalf("keys %v, want one enter", got)
	}
}

// codexBoxShows: the whole message is in the box, as the first message's check reads it, with at most Codex's status
// row under it (Orca without blank rows, Codex without its shortcuts hint while the box holds text).
func TestCodexBoxShows(t *testing.T) {
	chip := fmt.Sprintf("[Pasted Content %d chars]", len([]rune(cxWinText)))
	first2 := strings.Join(strings.Split(cxWinText, "\n")[:2], "\n")
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{cxWinText, true},
		{strings.ReplaceAll(cxWinText, " ", "\n "), true}, // rows the pane wrapped
		{cxWinText + "\ngpt-6 low · ~\\project", true},
		{cxWinText + "\ngpt-6 low · /work/project", true},
		{cxWinText + "\ngpt-6 low · C:\\Users\\me\\project", true},
		{cxWinText + "\ngpt-6 low ·\n~\\a\\long\\project\\path", true}, // the status row wrapped
		{chip, true},
		{chip + "\ngpt-6 low · ~\\project", true},
		{"", false},
		{"Ask Codex to do anything\ngpt-6 low · ~\\project", false},
		{first2, false},
		{first2 + "\ngpt-6 low · ~\\project", false},
		{cxWinText + "\nsomething else typed in the box", false},
		{cxWinText + "\nsomething else typed in the box\ngpt-6 low · ~\\project", false}, // not part of the status row
		{"[Pasted Content 12 chars]\ngpt-6 low · ~\\project", false},
	} {
		if got := codexBoxShows(tc.draft, cxWinText); got != tc.want {
			t.Errorf("codexBoxShows(%q) = %v, want %v", tc.draft, got, tc.want)
		}
	}
	// A box too short for the message shows its end, which is enough once it shows that end over enough rows.
	tall := cxWinTall()
	rows := strings.Split(tall, "\n")
	status := "\ngpt-6 low · ~\\project"
	for _, tc := range []struct {
		draft string
		want  bool
	}{
		{strings.Join(rows[4:], "\n") + status, true},                                  // lines 5 to 40
		{"short lines.\n" + strings.Join(rows[1:], "\n"), true},                        // its top row a wrapped line's end
		{strings.Join(rows[37:], "\n") + status, false},                                // three rows: too few to tell
		{strings.Join(rows[4:30], "\n") + status, false},                               // not the end
		{strings.Join(rows[4:], "\n") + "\nline 41" + status, false},                   // more than the message
		{strings.Join(rows[4:20], "\n") + "\n" + strings.Join(rows[30:], "\n"), false}, // a part left out
	} {
		if got := codexBoxShows(tc.draft, tall); got != tc.want {
			t.Errorf("codexBoxShows(%q) = %v, want %v", tc.draft, got, tc.want)
		}
	}
}
