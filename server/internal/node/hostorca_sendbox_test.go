//go:build !node_shard || node_host

package node

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/screen"
)

// A message to Claude Code in an Orca terminal whose input box shows text (#19340), against the fake runtime with
// Claude's box as Claude Code 2.1.331 keeps it on Orca 1.4.284 (orcaBoxShown). Orca reads no colors, so the box probe
// (boxprobe.go) tells Claude's grey suggestion from a draft typed at the computer: the suggestion lets the message in,
// a draft refuses it as herdr does (input_draft with the draft's text), and "clear and send" (clear_draft) clears only
// that draft, confirmed gone, before the message goes in.

const orcaPrompted = pasteStart + "hello" + pasteEnd

func orcaSend(t *testing.T, n *Node, extra map[string]any) error {
	t.Helper()
	req := map[string]any{"session_id": sidA, "text": "hello"}
	for k, v := range extra {
		req[k] = v
	}
	_, err := request(t, n, "session.send", req)
	return err
}

// Claude's suggestion in the box: probed (the sentinel and its backspace), then the message is pasted over it and
// submitted, as before the probe.
func TestOrcaSendOverClaudesSuggestion(t *testing.T) {
	fastBoxProbe(t)
	withSubmitGrace(t, 20*time.Millisecond)
	n, o, _ := orcaSession(t)
	orcaBoxReads(o, "run the tests", "", nil)
	if err := orcaSend(t, n, nil); err != nil {
		t.Fatal(err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|"+orcaPrompted+"|\r" {
		t.Fatalf("typed %q", w)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
	// An empty box is not probed: one read, then the paste.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "", "", nil)
	if err := orcaSend(t, n, nil); err != nil {
		t.Fatal(err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != orcaPrompted+"|\r" {
		t.Fatalf("empty box: typed %q", w)
	}
	if reads := o.Trace("terminal.read"); len(reads) != 1 {
		t.Errorf("empty box: %d screen reads", len(reads))
	}
}

// A draft typed at the computer: the message is refused with the draft's text, clearable when it fills one row, the
// draft left as it was (only the probe's sentinel and backspace typed). Sent again while the box shows the same draft,
// it is refused with nothing typed. Before the probe the message went in after the draft and both were submitted.
func TestOrcaSendRefusesADraft(t *testing.T) {
	fastBoxProbe(t)
	for _, c := range []struct {
		draft, shown string
		clearable    bool
	}{
		{"fix the flaky test", "fix the flaky test", true},
		{"fix the test   ", "fix the test", true},
		{"修复这个测试", "修复这个测试", true},
		{"line one\nline two", "line one\nline two", false},
		{strings.Repeat("g", 116) + "\ng", strings.Repeat("g", 116) + "\ng", false}, // a long line Orca shows wrapped
	} {
		t.Run(c.shown, func(t *testing.T) {
			n, o, _ := orcaSession(t)
			orcaBoxReads(o, "run the tests", c.draft, nil)
			err := orcaSend(t, n, nil)
			code, data := refusalOf(t, err)
			if code != screen.InputDraft || data["draft"] != c.shown || data["delivered"] != deliveredNone {
				t.Fatalf("refusal %q %v: %v", code, data, err)
			}
			if got, ok := data["clearable"]; ok != c.clearable || ok && got != c.shown {
				t.Fatalf("clearable %v (%v), want %v", got, ok, c.clearable)
			}
			if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f" || orcaBoxShown(w, "run the tests", c.draft) != c.shown {
				t.Fatalf("typed %q into a draft", w)
			}
			if err := orcaSend(t, n, nil); refusalCode(err) != screen.InputDraft {
				t.Fatalf("again: %v", err)
			}
			if w := orcaWritten(o); len(w) != 2 {
				t.Fatalf("probed the same draft again: %q", w)
			}
			if inv := o.Invalid(); len(inv) != 0 {
				t.Errorf("params Orca would refuse: %v", inv)
			}
		})
	}
}

// "Clear and send": the box is probed again (the memory of the refused draft is not trusted), the draft cleared with
// ctrl+k ctrl+u, the box probed once more (Claude's suggestion is back), and only then the message goes in.
func TestOrcaSendClearsTheDraftItWasToldTo(t *testing.T) {
	fastBoxProbe(t)
	withSubmitGrace(t, 20*time.Millisecond)
	const draft = "fix the flaky test"
	n, o, _ := orcaSession(t)
	orcaBoxReads(o, "run the tests", draft, nil)
	if refusalCode(orcaSend(t, n, nil)) != screen.InputDraft {
		t.Fatal("the draft was not refused")
	}
	o.Reset()
	orcaBoxReads(o, "run the tests", draft, nil)
	if err := orcaSend(t, n, map[string]any{"clear_draft": draft}); err != nil {
		t.Fatalf("clear and send: %v", err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|\x0b|\x15|z|\x7f|"+orcaPrompted+"|\r" {
		t.Fatalf("typed %q", w)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
	// No suggestion comes back: the empty box is enough.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "", draft, nil)
	if err := orcaSend(t, n, map[string]any{"clear_draft": draft}); err != nil {
		t.Fatalf("clear and send: %v", err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|\x0b|\x15|"+orcaPrompted+"|\r" {
		t.Fatalf("no suggestion: typed %q", w)
	}
	// The box holds something other than the draft the user saw: refused with what is there now, nothing cleared.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "run the tests", draft+" and the docs", nil)
	err := orcaSend(t, n, map[string]any{"clear_draft": draft})
	if code, data := refusalOf(t, err); code != screen.InputDraft || data["draft"] != draft+" and the docs" {
		t.Fatalf("another draft: %q %v", code, data)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f" {
		t.Fatalf("another draft: typed %q", w)
	}
	// A draft of two rows is never cleared (ctrl+u would take only the last): refused, untouched.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "run the tests", "line one\nline two", nil)
	if refusalCode(orcaSend(t, n, map[string]any{"clear_draft": "line one\nline two"})) != screen.InputDraft {
		t.Fatal("a draft of two rows was not refused")
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f" {
		t.Fatalf("two rows: typed %q", w)
	}
	// Claude's suggestion after all (the person cleared the draft and the suggestion reads the same): sent, nothing
	// cleared.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, draft, "", nil)
	if err := orcaSend(t, n, map[string]any{"clear_draft": draft}); err != nil {
		t.Fatalf("suggestion: %v", err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|"+orcaPrompted+"|\r" {
		t.Fatalf("suggestion: typed %q", w)
	}
	// The clear does not take (the box ignores the keys): refused as unclear, nothing sent.
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "run the tests", draft, nil)
	o.Handle("terminal.read", func(map[string]any) any {
		var w []string
		for _, s := range orcaWritten(o) {
			if s != "\x0b" && s != "\x15" {
				w = append(w, s)
			}
		}
		return orcaRead(orcaClaudeScreen(orcaManualFooter), orcaBoxShown(w, "run the tests", draft))
	})
	err = orcaSend(t, n, map[string]any{"clear_draft": draft})
	if code, data := refusalOf(t, err); code != screen.InputDraft || data["draft"] != draft {
		t.Fatalf("ignored clear: %q %v", code, data)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|\x0b|\x15" {
		t.Fatalf("ignored clear: typed %q", w)
	}
}

// A box the probe cannot read (it ignores the sentinel: vim's NORMAL state) refuses the message with its text, the
// sentinel not erased on a guess; a permission dialog Orca reports refuses it as a dialog. An Orca that lists terminals
// without their process is not probed: the message goes in as before the probe.
func TestOrcaSendWhenTheProbeCannotTell(t *testing.T) {
	fastBoxProbe(t)
	withSubmitGrace(t, 20*time.Millisecond)
	n, o, _ := orcaSession(t)
	o.Handle("terminal.read", func(map[string]any) any { return orcaRead(orcaClaudeScreen(orcaManualFooter), "fix it") })
	err := orcaSend(t, n, nil)
	if code, data := refusalOf(t, err); code != screen.InputDraft || data["draft"] != "fix it" || data["clearable"] != nil ||
		!strings.Contains(err.Error(), i18n.T(i18n.Default, "rpc-errors.input_box_unclear", i18n.Args{"draft": "fix it"})) {
		t.Fatalf("unclear box: %q %v: %v", code, data, err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z" {
		t.Fatalf("unclear box: typed %q", w)
	}

	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "run the tests", "", nil)
	o.SetAgentStatus("term_1", true, "permission")
	if code, _ := refusalOf(t, orcaSend(t, n, nil)); code != screen.DialogOpen {
		t.Fatalf("permission dialog: %q", code)
	}
	if w := orcaWritten(o); len(w) != 0 {
		t.Fatalf("permission dialog: typed %q", w)
	}

	n, o, _ = orcaSession(t)
	term := orcaTerm("term_1", "tab1", "leaf1", "claude")
	delete(term, "incarnationId")
	o.SetTerminals(term)
	if m := byID(listSessions(t, n)); m[sidA].PaneID != "orca:tab1:leaf1" {
		t.Fatalf("without incarnations: not listed: %v", m)
	}
	o.Reset()
	orcaBoxReads(o, "run the tests", "", nil)
	if err := orcaSend(t, n, nil); err != nil {
		t.Fatalf("without incarnations: %v", err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != orcaPrompted+"|\r" {
		t.Fatalf("without incarnations: typed %q", w)
	}
}

// Renaming a live Claude types /rename into its box after the same check (#19353): over Claude's suggestion it goes in,
// a draft refuses it with nothing but the probe typed (before, /rename went in after the draft and both were sent).
func TestOrcaRenameChecksTheBox(t *testing.T) {
	fastBoxProbe(t)
	withSubmitGrace(t, 20*time.Millisecond)
	rename := func(n *Node) error {
		_, err := request(t, n, "session.rename", map[string]any{"session_id": sidA, "title": "fix the build"})
		return err
	}
	n, o, _ := orcaSession(t)
	orcaBoxReads(o, "run the tests", "", nil)
	if err := rename(n); err != nil {
		t.Fatal(err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f|"+pasteStart+"/rename fix the build"+pasteEnd+"|\r" {
		t.Fatalf("typed %q", w)
	}
	n, o, _ = orcaSession(t)
	orcaBoxReads(o, "run the tests", "fix the flaky test", nil)
	err := rename(n)
	if code, data := refusalOf(t, err); code != screen.InputDraft || data["draft"] != "fix the flaky test" {
		t.Fatalf("rename over a draft: %q %v: %v", code, data, err)
	}
	if w := orcaWritten(o); strings.Join(w, "|") != "z|\x7f" {
		t.Fatalf("typed %q into a draft", w)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
}
