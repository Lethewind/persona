package adbnode

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

func TestClipboardSetRejectedHyperOSNoShellImpl(t *testing.T) {
	// Real 2026-12-17 HyperOS OS3.0 / Android 16 reading: exit 0 but the
	// clipboard service has no ShellCommand handler.
	res := adbwire.Result{OK: true, ExitCode: 0, Stderr: "No shell command implementation.\n"}
	if !clipboardSetRejected(res) {
		t.Fatal("'No shell command implementation' must be treated as rejection")
	}
	// A normal success line must not be rejected.
	ok := adbwire.Result{OK: true, ExitCode: 0, Stdout: "clipboard set"}
	if clipboardSetRejected(ok) {
		t.Fatal("plain clipboard success output must not be rejected")
	}
}

func TestTextContainsAllWhitespaceInsensitive(t *testing.T) {
	canon := "【为什么有基础包和全套】\n基础包解决「写出一份合格的年终总结」。"
	// ROM/search field may collapse newlines or wrap with spaces.
	got := "【为什么有基础包和全套】 基础包解决「写出一份合格的年终总结」。"
	if !textContainsAll(got, canon) {
		t.Fatal("normalized containment should match across whitespace changes")
	}
	if textContainsAll("完全不同的内容", canon) {
		t.Fatal("unrelated readback must not match")
	}
}

func TestInputTextCallerCoordinateWhenMenuAbsentFromTree(t *testing.T) {
	t.Setenv("FAKE_UI_MODE", "nomenu")
	t.Setenv("FAKE_CLIPBOARD_UNSUPPORTED", "1")
	r := newTestRunner(t, "nomenu")
	// Clipboard is provided externally (e.g. by the Persona phone channel);
	// the tree has no Paste node but the agent supplies a screenshot coordinate.
	rep := r.InputText(context.Background(), TextOptions{
		Serial: "d", Text: "中文验收文本", X: 679, Y: 262,
		ClipboardExternal: true, PasteX: 190, PasteY: 550, UseADBKeyboard: false,
	})
	if !rep.OK {
		t.Fatalf("coordinate fallback should succeed: %+v steps=%+v", rep.Result, rep.Steps)
	}
	if rep.Path != "menu_coord" {
		t.Fatalf("path = %q want menu_coord", rep.Path)
	}
	if rep.Menu == nil || rep.Menu.X != 190 || rep.Menu.Y != 550 {
		t.Fatalf("menu target wrong: %+v", rep.Menu)
	}
	if rep.Clipboard != "external" {
		t.Fatalf("clipboard = %q want external", rep.Clipboard)
	}
}

func TestInputTextClipboardUnsupportedFailsFastWithoutStalePaste(t *testing.T) {
	t.Setenv("FAKE_CLIPBOARD_UNSUPPORTED", "1")
	r := newTestRunner(t, "menu")
	rep := r.InputText(context.Background(), TextOptions{
		Serial: "d", Text: "中文验收文本", X: 679, Y: 262, UseADBKeyboard: false,
	})
	if rep.OK {
		t.Fatalf("expected failure when clipboard shell is unsupported, got %+v", rep)
	}
	if rep.Error != "clipboard_unsupported" {
		t.Fatalf("error = %q want clipboard_unsupported", rep.Error)
	}
	var joined strings.Builder
	for _, s := range rep.Steps {
		joined.WriteString(s.Name)
		joined.WriteByte(' ')
	}
	if strings.Contains(joined.String(), "tap_paste") {
		t.Fatalf("must not tap paste after clipboard failure: %+v", rep.Steps)
	}
}
