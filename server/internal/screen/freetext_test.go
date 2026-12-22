package screen

import (
	"strings"
	"testing"
)

// planChatScreen is a plan-style confirmation that numbers "Chat about this" right under its last choice, with no rule
// between them (the shape scripts/mock's MOCK_SCREEN_CHAT draws).
const planChatScreen = `────────────────────────────────────────────────
 Ready to code?

 Here is Claude's plan: convert HEIC before export.

 ❯ 1. Yes, and auto-accept edits
   2. Yes, and manually approve edits
   3. No, keep planning
   4. Chat about this`

// Which choice of a Claude Code picker is "Chat about this" and which is AskUserQuestion's free-text field is read from
// what Claude Code draws, never from the place alone (#38023). Its question about a plugin installed while the session
// was open uses the same picker with no field: "Turn it on", the choice above "Chat about this", was taken for the
// field with typed text in it, and the card showed it as a row to type into.
func TestFreeTextFieldFromWhatIsDrawn(t *testing.T) {
	plugin := fixture(t, "claude-2.1.353-plugin-ask-63.txt")
	rule := strings.Repeat("─", 63) + "\n"
	ruleAt := strings.LastIndex(plugin, rule)
	single := fixture(t, "claude-2.1.316-single-100.txt")
	singleTyped := fixture(t, "claude-2.1.316-single-typed-100.txt")
	questions := fixture(t, "claude-2.1.316-questions-single-100.txt")
	cases := []struct {
		name, screen string
		kinds        string // a letter per choice: "." a choice, "f" the free-text field, "c" "Chat about this"
		text         string // what the field holds
	}{
		{"plugin question", plugin, "..c", ""},
		{"plugin question, cursor on Turn it on",
			strings.Replace(strings.Replace(plugin, "❯ 1. Not now", "  1. Not now", 1), "  2. Turn it on", "❯ 2. Turn it on", 1),
			"..c", ""},
		{"plugin question, no rule above Chat about this", plugin[:ruleAt] + plugin[ruleAt+len(rule):], "..c", ""},
		{"plugin question, no Chat about this", strings.Replace(plugin, rule+"  3. Chat about this\n", "", 1), "..", ""},
		{"plan-style confirmation", planChatScreen, "...c", ""},
		{"permission prompt", permissionScreen, "...", ""},
		{"dangerous command prompt", fixture(t, "claude-2.1.316-danger-rm-120.txt"), "..", ""},
		{"question with previews", fixture(t, "claude-2.1.303-questions-preview-198.txt"), "...", ""},
		{"one question", single, "..fc", ""},
		{"one question, typed into", singleTyped, "..fc", "示例文字"},
		{"one question, typed into, the hint wrapped",
			strings.Replace(singleTyped, "ctrl+g to edit in Vim", "ctrl+g to\nedit in Vim", 1), "..fc", "示例文字"},
		{"several questions", questions, "..fc", ""},
		{"several questions, typed into, cursor elsewhere",
			strings.Replace(questions, "  3. Type something.", "  3. 先发预览", 1), "..fc", "先发预览"},
		{"multi-select", fixture(t, "claude-2.1.316-multiselect-100.txt"), "....fc", ""},
		{"multi-select, typed into", fixture(t, "claude-2.1.316-multiselect-typed-100.txt"), "....fc", "示例自由回答"},
		{"multi-select, cursor on Submit", fixture(t, "claude-2.1.316-multiselect-on-submit-100.txt"), "....fc", ""},
		{"choices named like the field and the chat row",
			strings.Replace(strings.Replace(single, "1. 预览", "1. Type something", 1), "  2. 正式", "  2. Chat about this first", 1),
			"..fc", ""},
	}
	for _, c := range cases {
		d := ParseDialog(c.screen)
		if d == nil {
			t.Errorf("%s: no dialog", c.name)
			continue
		}
		var kinds strings.Builder
		text := ""
		for _, o := range d.Options {
			switch o.Kind {
			case KindTypeSomething:
				kinds.WriteByte('f')
				text = o.Text
			case KindChat:
				kinds.WriteByte('c')
			default:
				kinds.WriteByte('.')
			}
		}
		if kinds.String() != c.kinds || text != c.text {
			t.Errorf("%s: kinds %q text %q, want %q %q; options %+v", c.name, kinds.String(), text, c.kinds, c.text, d.Options)
		}
	}

	// The card the plugin question makes: its two choices under their own labels, its words as Claude Code shows them.
	d := ParseDialog(plugin)
	if d.Header != "Plugins" || d.Cursor != "1" || d.Options[1].Label != "Turn it on" || d.Options[1].Text != "" ||
		d.Question != "Turn on the plugin persona@persona? It was installed while this session was open. Turning it on "+
			"also updates helper@example-plugins. This reloads your plugins, as /reload-plugins does." {
		t.Fatalf("plugin question %+v", d)
	}
}
