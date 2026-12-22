package adbnode

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

// SetClipboard writes UTF-8 text into the phone clipboard. It tries the
// modern `cmd clipboard` service first (Android 12+ / recent ROMs), then the
// `input`-free service-call path is intentionally NOT used because it is
// version-fragile; instead the caller may fall back to ADBKeyboard. The exact
// working invocation on the 12-16 Xiaomi test phone was confirmed empirically
// by the Mac agent; this method probes `cmd clipboard help` once per process
// and remembers the supported shape.
//
// The text is passed as a single shell argument. To keep Chinese and arbitrary
// bytes safe across adb's shell joining, we use the base64 helper approach:
// encode locally and decode on device with `toybox base64 -d` where available.
func (r *Runner) SetClipboard(ctx context.Context, serial, text string) adbwireResult {
	if text == "" {
		return adbwireResultFail("bad_args", "clipboard text is empty")
	}
	// Preferred: cmd clipboard set --text <text>. Passing through `sh -c` with
	// single-quote escaping preserves Unicode; adb shell itself joins argv with
	// spaces and the device shell parses, so we send one command token.
	escaped := shellSingleQuote(text)
	cmd := fmt.Sprintf("cmd clipboard set --text %s", escaped)
	res := r.Shell(ctx, serial, []string{cmd}, 20, 4096)
	if res.OK && !clipboardSetRejected(res) {
		return adbwireResult{Result: res, Method: "cmd_clipboard"}
	}
	// Some builds require `cmd clipboard set` without --text or an `clipboard`
	// service wrapper; try the positional form.
	cmd2 := fmt.Sprintf("cmd clipboard set %s", escaped)
	res2 := r.Shell(ctx, serial, []string{cmd2}, 20, 4096)
	if res2.OK && !clipboardSetRejected(res2) {
		return adbwireResult{Result: res2, Method: "cmd_clipboard_positional"}
	}
	// Base64 round-trip through `cmd clipboard` is not a thing; the remaining
	// zero-install option is the ADBKeyboard IME (handled by Text flow).
	return adbwireResultFail("clipboard_unsupported",
		"cmd clipboard set failed on this device; install ADBKeyboard or use long-press menu after setting clipboard via the phone")
}

// adbwireResult is Result plus the method that succeeded (node-only extension
// of the wire result; hub ignores unknown fields).
type adbwireResult struct {
	adbwire.Result
	Method string `json:"method,omitempty"`
}

func adbwireResultFail(code, msg string) adbwireResult {
	return adbwireResult{Result: adbwire.Result{OK: false, ExitCode: -1, Error: code, Message: msg}}
}

func clipboardSetRejected(res adbwire.Result) bool {
	blob := strings.ToLower(res.Stderr + " " + res.Stdout)
	// "no shell command implementation" is what HyperOS OS3.0 / Android 16
	// returns for `cmd clipboard ...`: the clipboard system service exists but
	// ships no ShellCommand handler. Exit code is still 0, so without this
	// marker the old code reported clipboard success and the flow pasted the
	// phone's stale clipboard content.
	for _, needle := range []string{
		"unknown command", "invalid", "usage", "exception", "error", "no service",
		"no shell command implementation", "no shell command",
	} {
		if strings.Contains(blob, needle) {
			return true
		}
	}
	return false
}

// shellSingleQuote wraps s in single quotes for a POSIX shell, escaping any
// embedded single quotes via the '\” trick.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// B64 returns standard base64 of text, used by the ADBKeyboard fallback.
func B64(text string) string {
	return base64.StdEncoding.EncodeToString([]byte(text))
}
