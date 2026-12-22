package adbnode

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

// TextOptions drives the verified Chinese-input flow.
type TextOptions struct {
	Serial string
	Text   string
	// X/Y is the target field center. When zero, the flow skips the initial
	// tap and long-press at a caller-supplied coordinate is required by the
	// menu path.
	X int
	Y int
	// LongPressMs overrides the default press duration.
	LongPressMs int
	// TryKey279First attempts KEYCODE_PASTE before the long-press menu. It is
	// off by default for the known Xianyu custom field (279 is a no-op there).
	TryKey279First bool
	// UseADBKeyboard enables the ADBKeyboard broadcast fallback.
	UseADBKeyboard bool
	// PasteX/PasteY is an optional explicit coordinate for the Paste item
	// when the ROM renders the floating menu outside the uiautomator tree
	// (observed on HyperOS OS3.0 + Sogou IME). The coordinate must come from a
	// screenshot read by the agent; the flow never guesses menu positions.
	PasteX int
	PasteY int
	// ClipboardExternal says the caller already wrote opt.Text to the phone
	// clipboard through another channel, so SetClipboard must be skipped.
	ClipboardExternal bool
	TimeoutS          int
}

// TextReport is the structured outcome of the input flow.
type TextReport struct {
	adbwire.Result
	Clipboard string       `json:"clipboard_method,omitempty"`
	Path      string       `json:"path"` // menu|menu_coord|key279|adbkeyboard|failed
	Menu      *menuTarget  `json:"menu,omitempty"`
	Readback  string       `json:"readback,omitempty"`
	Steps     []StepRecord `json:"steps,omitempty"`
}

// StepRecord records one internal step for audit/debugging.
type StepRecord struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// InputText runs the ordered fallback chain. The primary path is the verified
// 12-16 procedure: clipboard -> long-press field -> tap system Paste menu.
func (r *Runner) InputText(ctx context.Context, opt TextOptions) TextReport {
	rep := TextReport{Path: "failed"}
	if strings.TrimSpace(opt.Text) == "" {
		rep.Result = adbwire.Result{OK: false, Error: "bad_args", Message: "text is empty"}
		return rep
	}
	if opt.X <= 0 || opt.Y <= 0 {
		rep.Result = adbwire.Result{OK: false, Error: "bad_args", Message: "x/y target coordinates are required for the long-press menu path"}
		return rep
	}

	// Step 1: clipboard. Callers that already placed the text on the phone
	// clipboard through another channel (e.g. the Persona phone app while it is
	// foreground) skip the broken `cmd clipboard` path and mark it external.
	if opt.ClipboardExternal {
		rep.Clipboard = "external"
		rep.Steps = append(rep.Steps, StepRecord{Name: "clipboard", OK: true, Detail: "set by caller/another channel"})
	} else {
		cb := r.SetClipboard(ctx, opt.Serial, opt.Text)
		rep.Clipboard = cb.Method
		rep.Steps = append(rep.Steps, StepRecord{Name: "clipboard", OK: cb.OK, Detail: cb.Message})
		if !cb.OK {
			// Without a phone-side clipboard the menu path cannot paste; try IME.
			if opt.UseADBKeyboard {
				return r.inputViaADBKeyboard(ctx, opt, rep)
			}
			rep.Result = cb.Result
			return rep
		}
	}

	// Optional fast path for standard fields.
	if opt.TryKey279First {
		k := r.Key(ctx, opt.Serial, 279)
		rep.Steps = append(rep.Steps, StepRecord{Name: "key279", OK: k.OK})
		if k.OK {
			if rb, ok := r.readFocusedText(ctx, opt.Serial); ok {
				rep.Readback = rb
				if !textContainsAll(rb, opt.Text) {
					rep.Steps = append(rep.Steps, StepRecord{Name: "readback", OK: false, Detail: "key279 field readback mismatch"})
					// Fall through to the long-press menu path instead of
					// reporting a false success.
				} else {
					rep.Steps = append(rep.Steps, StepRecord{Name: "readback", OK: true, Detail: fmt.Sprintf("%d chars", len([]rune(rb)))})
					rep.Path = "key279"
					rep.Result = adbwire.Result{OK: true, ExitCode: 0}
					return rep
				}
			} else {
				// No readback available; the key event itself succeeded.
				rep.Path = "key279"
				rep.Result = adbwire.Result{OK: true, ExitCode: 0}
				return rep
			}
		}
	}

	// Step 2: focus the field, then long-press.
	tap := r.Tap(ctx, opt.Serial, opt.X, opt.Y)
	rep.Steps = append(rep.Steps, StepRecord{Name: "focus_tap", OK: tap.OK, Detail: tap.Message})
	if err := r.Sleep(ctx, 250*time.Millisecond); err != nil {
		rep.Result = adbwire.Result{OK: false, Error: "canceled", Message: err.Error()}
		return rep
	}
	lp := r.LongPress(ctx, opt.Serial, opt.X, opt.Y, opt.LongPressMs)
	rep.Steps = append(rep.Steps, StepRecord{Name: "long_press", OK: lp.OK, Detail: lp.Message})
	if !lp.OK {
		rep.Result = lp
		return rep
	}

	// Step 3: wait for the system action menu, then locate Paste in the tree.
	if err := r.Sleep(ctx, pasteMenuWait); err != nil {
		rep.Result = adbwire.Result{OK: false, Error: "canceled", Message: err.Error()}
		return rep
	}
	xmlRes := r.UIXML(ctx, opt.Serial)
	rep.Steps = append(rep.Steps, StepRecord{Name: "ui_dump", OK: xmlRes.OK, Detail: clip(xmlRes.Message, 160)})
	if !xmlRes.OK {
		rep.Result = xmlRes
		return rep
	}
	menu, menuErr := FindPasteMenu(xmlRes.Stdout)
	if menuErr != nil && opt.PasteX > 0 && opt.PasteY > 0 {
		// The ROM's floating Paste toolbar is not exposed to uiautomator
		// (HyperOS OS3.0 + Sogou IME). A screenshot-derived coordinate supplied
		// by the caller is the supported fallback; we still tapped/long-pressed
		// to make the toolbar appear.
		menu = &menuTarget{X: opt.PasteX, Y: opt.PasteY, Label: "粘贴", Source: "caller_coordinate"}
		menuErr = nil
		rep.Steps = append(rep.Steps, StepRecord{Name: "find_paste_menu", OK: true, Detail: fmt.Sprintf("caller coordinate@%d,%d (menu absent from UI tree)", opt.PasteX, opt.PasteY)})
	}
	if menuErr != nil {
		rep.Steps = append(rep.Steps, StepRecord{Name: "find_paste_menu", OK: false, Detail: menuErr.Error()})
		// Retry once: some ROMs render the menu slightly later.
		if sleepErr := r.Sleep(ctx, 700*time.Millisecond); sleepErr == nil {
			xml2 := r.UIXML(ctx, opt.Serial)
			if xml2.OK {
				if m2, e2 := FindPasteMenu(xml2.Stdout); e2 == nil {
					menu = m2
					menuErr = nil
				}
			}
		}
		if menuErr != nil && opt.PasteX > 0 && opt.PasteY > 0 {
			menu = &menuTarget{X: opt.PasteX, Y: opt.PasteY, Label: "粘贴", Source: "caller_coordinate_retry"}
			menuErr = nil
			rep.Steps = append(rep.Steps, StepRecord{Name: "find_paste_menu", OK: true, Detail: fmt.Sprintf("caller coordinate@%d,%d", opt.PasteX, opt.PasteY)})
		}
		if menuErr != nil {
			rep.Result = adbwire.Result{
				OK: false, Error: "paste_menu_not_found",
				Message: "long-press did not expose a Paste menu in the UI tree and no paste_coordinate was supplied; the ROM floating toolbar may be invisible to uiautomator",
			}
			if opt.UseADBKeyboard {
				return r.inputViaADBKeyboard(ctx, opt, rep)
			}
			return rep
		}
	}
	rep.Menu = menu
	if rep.Steps[len(rep.Steps)-1].Name != "find_paste_menu" || !rep.Steps[len(rep.Steps)-1].OK {
		rep.Steps = append(rep.Steps, StepRecord{Name: "find_paste_menu", OK: true, Detail: fmt.Sprintf("%s@%d,%d", menu.Label, menu.X, menu.Y)})
	}

	// Step 4: tap the menu item.
	pt := r.Tap(ctx, opt.Serial, menu.X, menu.Y)
	rep.Steps = append(rep.Steps, StepRecord{Name: "tap_paste", OK: pt.OK, Detail: pt.Message})
	if !pt.OK {
		rep.Result = pt
		return rep
	}
	if err := r.Sleep(ctx, 600*time.Millisecond); err != nil {
		rep.Result = adbwire.Result{OK: false, Error: "canceled", Message: err.Error()}
		return rep
	}
	rep.Path = "menu"
	if menu.Source == "caller_coordinate" || menu.Source == "caller_coordinate_retry" {
		rep.Path = "menu_coord"
	}

	// Step 5: read the focused field back from the UI tree when possible.
	// Some custom/floating fields do not expose text in the dump; a missing
	// readback is non-fatal but recorded so callers can verify by screenshot.
	if rb, ok := r.readFocusedText(ctx, opt.Serial); ok {
		rep.Readback = rb
		rep.Steps = append(rep.Steps, StepRecord{Name: "readback", OK: true, Detail: fmt.Sprintf("%d chars", len([]rune(rb)))})
		if !textContainsAll(rb, opt.Text) {
			rep.Result = adbwire.Result{OK: false, Error: "paste_readback_mismatch",
				Message: "paste action completed but focused field readback does not contain the expected text; verify by screenshot"}
			return rep
		}
	} else {
		rep.Steps = append(rep.Steps, StepRecord{Name: "readback", OK: false, Detail: "focused text not exposed in UI tree; screenshot verification required"})
	}
	rep.Result = adbwire.Result{OK: true, ExitCode: 0}
	return rep
}

// readFocusedText dumps the hierarchy and returns the text of the focused
// EditText (or the longest non-empty focused node).
func (r *Runner) readFocusedText(ctx context.Context, serial string) (string, bool) {
	res := r.UIXML(ctx, serial)
	if !res.OK {
		return "", false
	}
	var h uiHierarchy
	if err := xml.Unmarshal([]byte(res.Stdout), &h); err != nil {
		return "", false
	}
	var best string
	var walk func(n uiNode)
	walk = func(n uiNode) {
		if n.Focused == "true" && strings.TrimSpace(n.Text) != "" {
			if len([]rune(n.Text)) > len([]rune(best)) {
				best = n.Text
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range h.Nodes {
		walk(n)
	}
	if best == "" {
		// Fallback: any EditText with text (search fields often keep focus but
		// the focused attribute may be absent on ROM variants).
		var edit string
		var walk2 func(n uiNode)
		walk2 = func(n uiNode) {
			if strings.Contains(n.Class, "EditText") && len([]rune(n.Text)) > len([]rune(edit)) {
				edit = n.Text
			}
			for _, c := range n.Children {
				walk2(c)
			}
		}
		for _, n := range h.Nodes {
			walk2(n)
		}
		best = edit
	}
	return best, strings.TrimSpace(best) != ""
}

// textContainsAll reports whether readback contains the expected text after
// newline/space normalization. The settings search field may collapse the
// multi-line canonical body, so compare whitespace-insensitively.
func textContainsAll(readback, expected string) bool {
	norm := func(s string) string {
		return strings.Join(strings.Fields(s), "")
	}
	return strings.Contains(norm(readback), norm(expected)) || norm(readback) == norm(expected)
}

// inputViaADBKeyboard sends base64 text through the ADBKeyboard broadcast.
// The IME must already be installed and selected; the hub/tool setup guides
// the owner through that once.
func (r *Runner) inputViaADBKeyboard(ctx context.Context, opt TextOptions, rep TextReport) TextReport {
	// A broadcast with no registered receiver can still print
	// "Broadcast completed: result=0", so verify the IME package exists first.
	pre := r.Shell(ctx, opt.Serial, []string{"pm", "list", "packages", "com.android.adbkeyboard"}, 15, 4096)
	if !pre.OK || !strings.Contains(pre.Stdout, "package:com.android.adbkeyboard") {
		rep.Steps = append(rep.Steps, StepRecord{Name: "adbkeyboard_preflight", OK: false, Detail: clip(pre.Stdout+pre.Stderr, 160)})
		rep.Path = "failed"
		rep.Result = adbwire.Result{OK: false, Error: "adbkeyboard_unavailable", Message: "ADBKeyboard IME is not installed; install/select it or provide a screenshot-derived paste_coordinate with a working clipboard"}
		return rep
	}
	b64 := B64(opt.Text)
	cmd := fmt.Sprintf("am broadcast -a ADB_INPUT_B64 --es msg %s", shellSingleQuote(b64))
	res := r.Shell(ctx, opt.Serial, []string{cmd}, 20, 4096)
	rep.Steps = append(rep.Steps, StepRecord{Name: "adbkeyboard", OK: res.OK, Detail: clip(res.Stdout+res.Stderr, 200)})
	if !res.OK || strings.Contains(strings.ToLower(res.Stdout), "result=-1") {
		rep.Path = "failed"
		rep.Result = adbwire.Result{OK: false, Error: "adbkeyboard_failed", Message: "ADBKeyboard broadcast failed; install/select the ADBKeyboard IME or use the long-press menu path"}
		return rep
	}
	if rb, ok := r.readFocusedText(ctx, opt.Serial); ok {
		rep.Readback = rb
		rep.Steps = append(rep.Steps, StepRecord{Name: "readback", OK: true, Detail: fmt.Sprintf("%d chars", len([]rune(rb)))})
		if !textContainsAll(rb, opt.Text) {
			rep.Path = "failed"
			rep.Result = adbwire.Result{OK: false, Error: "paste_readback_mismatch", Message: "ADBKeyboard broadcast returned success but field readback does not contain the expected text"}
			return rep
		}
	}
	rep.Path = "adbkeyboard"
	rep.Result = adbwire.Result{OK: true, ExitCode: 0}
	return rep
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
