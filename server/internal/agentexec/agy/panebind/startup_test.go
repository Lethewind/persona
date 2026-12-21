package panebind

import (
	"slices"
	"strings"
	"testing"
)

const agyTrustScreen = "Accessing workspace:\n\n/work/example-project\n\nDo you trust the contents of this project?\n\n" +
	"Antigravity CLI requires permission to read, edit, and execute files here.\n\n> Yes, I trust this folder\n  No, exit\n\n" +
	"  ↑/↓ Navigate · enter Confirm\n                                                   auto · Example model · medium\n"

const agyIdleScreen = " Antigravity CLI\n╭──────────────────────────────────────╮\n│ >                                    │\n╰──────────────────────────────────────╯\n ? for shortcuts\n"

func TestAgyColorPickerWithNativePreview(t *testing.T) {
	text := "Welcome to Antigravity CLI\nChoose your color scheme:\n" +
		"> terminal (current)     ╭───────────────╮\n" +
		"  light                  │ > you: sample │\n" +
		"  solarized dark         │ example       │\n" +
		"  colorblind-friendly dark ╰─────────────╯\nKeyboard: ↑/↓ Navigate  enter Save  esc Cancel"
	if !ColorPicker(text) {
		t.Fatal("the preview column hid the native theme selection")
	}
	if ColorPicker(text+"\nAccept the terms?") || ColorPicker(strings.Replace(text, "> terminal (current)", "> Sign in", 1)) {
		t.Fatal("a non-color selection received Enter")
	}
}

// TrustKeys picks "Yes, I trust this folder" wherever the cursor is, and answers no other dialog.
func TestAgyTrustKeys(t *testing.T) {
	moved := strings.Replace(strings.Replace(agyTrustScreen, "> Yes", "  Yes", 1), "  No, exit", "> No, exit", 1)
	other := strings.Replace(agyTrustScreen, "Do you trust the contents of this project?", "Run this command?", 1)
	for name, tc := range map[string]struct {
		screen string
		want   []string
	}{
		"cursor on yes":  {agyTrustScreen, []string{"enter"}},
		"cursor on no":   {moved, []string{"up", "enter"}},
		"another dialog": {other, nil},
		"input box":      {agyIdleScreen, nil},
	} {
		if got := TrustKeys(tc.screen); !slices.Equal(got, tc.want) {
			t.Errorf("%s: keys %v, want %v", name, got, tc.want)
		}
	}
}

const agyEligibilityWarning = "⚠ Eligibility Check\n  ⎿  Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently\n     available in your location.\n"

func TestAgyEligibilityPreemptsInput(t *testing.T) {
	for _, text := range []string{
		"> Explain this Eligibility check failed: message\n",
		"> " + agyEligibilityWarning,
		"> Explain this message\n  " + agyEligibilityWarning,
		agyEligibilityWarning + ". /tmp/agent-start-123.sh\n",
		agyEligibilityWarning + agyIdleScreen,
		agyEligibilityWarning + "> a later turn\n",
		"⚠ Eligibility Check\n  ⎿  Checking…\n",
	} {
		if EligibilityFailed(text) {
			t.Fatalf("mistook a quote or stale failure for a refusal: %q", text)
		}
	}

	for _, text := range []string{
		agyEligibilityWarning,
		strings.Replace(agyEligibilityWarning, "⚠", "⚠️", 1),
		"> message\n" + agyEligibilityWarning + "────────\n>\n────────\n? for shortcuts",
		agyEligibilityWarning + "────────\n> Auto mode\n────────\n? for shortcuts",
	} {
		if !EligibilityFailed(text) {
			t.Errorf("missed refusal: %q", text)
		}
	}
}
