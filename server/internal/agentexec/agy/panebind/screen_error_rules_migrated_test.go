package panebind_test

// Migrated from server/internal/node/agyscreenerror_test.go (#33387, W10-1c2).
// TestParseAgyScreenError is the pure screen-error parsing table: the root
// parseAgyScreenError wrapper is a thin call over
// panebind.ParseAgyScreenErrorPlain with the same 32/3 gap/wrap constants and
// screen.Plain normalization. Assertions and table rows are preserved verbatim;
// only root aliases resolve to the exported domain API and the screen fixture
// helpers/constants are re-homed here with the migScr prefix. The Node/pane/read
// mock suites stay in the node root package.

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	migScrTestID      = "11111111-2222-4333-8444-555555555555"
	migScrOtherTestID = "22222222-3333-4444-8555-666666666666"

	migScrQuota      = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 90h39m31s."
	migScrThirdParty = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s."

	// Same values as the root agyScreenErrorGap/agyScreenErrorWrap constants.
	migScrErrorGap  = 32
	migScrErrorWrap = 3
)

// migScrErrorScreen is a sanitized agy screen after a turn the model service refused: the earlier exchange, the warning
// and its Error ID, then the input box and status row the CLI draws under them.
func migScrErrorScreen(conversation string, index int, warning ...string) string {
	if len(warning) == 0 {
		warning = []string{"⚠ " + migScrQuota}
	}
	rows := []string{"● The report is in place.", "", "> what is next?", ""}
	rows = append(rows, warning...)
	rows = append(rows, "Error ID: "+conversation+"-"+strconv.Itoa(index), "",
		"╭──────────────────────────╮", "│ >                        │", "╰──────────────────────────╯", "  gemini · ~/work")
	return strings.Join(rows, "\n")
}

func TestParseAgyScreenError(t *testing.T) {
	const input = 203 // the turn's input is step index 202
	for _, tc := range []struct {
		name, text string
		index      int
		message    string
	}{
		{name: "individual quota", text: migScrErrorScreen(migScrTestID, 203), index: 203, message: migScrQuota},
		{name: "third-party quota, emoji warning sign", text: migScrErrorScreen(migScrTestID, 203, "⚠️ "+migScrThirdParty),
			index: 203, message: migScrThirdParty},
		{name: "colored rows", text: migScrErrorScreen(migScrTestID, 204, "\x1b[33m⚠ "+migScrQuota+"\x1b[0m"), index: 204,
			message: migScrQuota},
		{name: "wrapped message", text: migScrErrorScreen(migScrTestID, 203, "⚠ Individual quota reached. Please upgrade your",
			"subscription to increase your limits. Resets in 90h39m31s."), index: 203, message: migScrQuota},
		{name: "the newest error counts", text: migScrErrorScreen(migScrTestID, 181) + "\n" + migScrErrorScreen(migScrTestID, 203),
			index: 203, message: migScrQuota},
		{name: "another conversation", text: migScrErrorScreen(migScrOtherTestID, 203)},
		{name: "an earlier turn's error", text: migScrErrorScreen(migScrTestID, 181)},
		{name: "an earlier turn's error is the newest", text: migScrErrorScreen(migScrTestID, 203) + "\n" + migScrErrorScreen(migScrTestID, 181)},
		{name: "the input's own index", text: migScrErrorScreen(migScrTestID, 202)},
		{name: "too far after the input", text: migScrErrorScreen(migScrTestID, 203+migScrErrorGap)},
		{name: "no warning sign", text: migScrErrorScreen(migScrTestID, 203, migScrQuota)},
		{name: "a blank row before the Error ID", text: migScrErrorScreen(migScrTestID, 203, "⚠ "+migScrQuota, "")},
		{name: "the warning sign alone", text: migScrErrorScreen(migScrTestID, 203, "⚠", migScrQuota)},
		{name: "wrapped onto too many rows", text: migScrErrorScreen(migScrTestID, 203, "⚠ Individual quota", "reached.", "Please",
			"upgrade.", "Resets in 1h.")},
		{name: "an Error ID with more after it", text: strings.Replace(migScrErrorScreen(migScrTestID, 203), "-203", "-203 (copied)", 1)},
		{name: "an Error ID on the top row", text: "Error ID: " + migScrTestID + "-203\n> next"},
		{name: "no error", text: "● The report is in place.\n\n> what is next?\n\n│ > │"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index, message, ok := panebind.ParseAgyScreenErrorPlain(
				screen.Plain(strings.ReplaceAll(tc.text, "\r\n", "\n")),
				migScrTestID, input, migScrErrorGap, migScrErrorWrap)
			if ok != (tc.message != "") || index != tc.index || message != tc.message {
				t.Fatalf("parseAgyScreenError = %d %q %v, want %d %q", index, message, ok, tc.index, tc.message)
			}
		})
	}
}
