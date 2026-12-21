package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/screen"
)

const askPluginName = "persona@persona"

// pluginAskScreen is Claude Code's question about a plugin installed while the session was open, as its question
// picker draws it (the layout of claude-2.1.316-questions-single-100.txt).
func pluginAskScreen(question, body string, cursor int, choices ...string) string {
	rule := strings.Repeat("─", 100)
	var b strings.Builder
	b.WriteString("✻ Worked for 2m 3s\n\n" + rule + "\n ☐ Plugins\n\n" + question + "\n\n" + body + "\n\n")
	for i, c := range choices {
		mark := "  "
		if i+1 == cursor {
			mark = "❯ "
		}
		fmt.Fprintf(&b, "%s%d. %s\n", mark, i+1, c)
	}
	fmt.Fprintf(&b, "%s\n  %d. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel", rule, len(choices)+1)
	return b.String()
}

func pluginAskFixture() string {
	return pluginAskScreen("Turn on the plugin persona@persona?", PluginAskBody, 1, "Not now", "Turn it on")
}

func pluginAskKeysView(text string) []string {
	return PluginAskKeys(screen.ParseDialog(text), askPluginName)
}

// pluginScreenFixtureText is a permission prompt drawn under conversation rows.
func pluginScreenFixtureText(string) string {
	return "────────────────────────────────────────────────\n Bash command\n\n   git push origin main\n   Push the release commit\n\n" +
		" Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and don't ask again for git push commands in /code/app\n   3. No, and tell Claude what to do differently (esc)"
}

func pluginScreenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Only Claude Code's own question about this build's plugin, word for word, is answered: "Turn it on", with the keys
// a card's answer would send.
func TestPluginAskKeysOnlyThatQuestion(t *testing.T) {
	if got := pluginAskKeysView(pluginAskFixture()); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("the question: keys %v, dialog %+v", got, screen.ParseDialog(pluginAskFixture()))
	}
	// A narrow pane wraps the sentence; the cursor may be on either choice; a header may not be drawn.
	wrapped := pluginAskScreen("Turn on the plugin persona@persona?",
		"It was installed while this session was open. This reloads\nyour plugins, as /reload-plugins\ndoes.", 2, "Not now", "Turn it on")
	noHeader := strings.Replace(pluginAskFixture(), " ☐ Plugins\n", "", 1)
	noChat := strings.Replace(pluginAskFixture(), "  3. Chat about this\n", "", 1)
	for name, text := range map[string]string{"wrapped": wrapped, "no header": noHeader, "no chat row": noChat} {
		if got := pluginAskKeysView(text); !slices.Equal(got, []string{"2"}) {
			t.Fatalf("%s: keys %v", name, got)
		}
	}

	notIt := map[string]string{
		"another plugin": pluginAskScreen("Turn on the plugin other@persona?", PluginAskBody, 1, "Not now", "Turn it on"),
		"same name, another marketplace": pluginAskScreen("Turn on the plugin persona@elsewhere?", PluginAskBody, 1,
			"Not now", "Turn it on"),
		"two plugins": pluginAskScreen("Turn on the plugins persona@persona, other@persona?",
			"They were installed while this session was open. This reloads your plugins, as /reload-plugins does.", 1,
			"Not now", "Turn them on"),
		"updates another along": pluginAskScreen("Turn on the plugin persona@persona?",
			"It was installed while this session was open. Turning it on also updates other@persona. This reloads your plugins, as /reload-plugins does.",
			1, "Not now", "Turn it on"),
		"other words": pluginAskScreen("Turn on the plugin persona@persona?",
			"It was installed while this session was open. This reloads your plugins.", 1, "Not now", "Turn it on"),
		"choices swapped":    pluginAskScreen("Turn on the plugin persona@persona?", PluginAskBody, 1, "Turn it on", "Not now"),
		"other choices":      pluginAskScreen("Turn on the plugin persona@persona?", PluginAskBody, 1, "Yes", "No"),
		"a free-text choice": pluginAskScreen("Turn on the plugin persona@persona?", PluginAskBody, 1, "Not now", "Turn it on", "Type something."),
		"another header":     strings.Replace(pluginAskFixture(), "☐ Plugins", "☐ Deploy", 1),
		"no cursor":          pluginAskScreen("Turn on the plugin persona@persona?", PluginAskBody, 0, "Not now", "Turn it on"),
		// An Agent's own AskUserQuestion with the same choices asks something else.
		"an Agent's question": pluginAskScreen("Turn on the new deploy hook?", PluginAskBody, 1, "Not now", "Turn it on"),
		// The words in the conversation above a permission prompt: the dialog is the prompt.
		"quoted above a prompt": "Claude Code asked: Turn on the plugin persona@persona?\n" + PluginAskBody + "\n" +
			pluginScreenFixtureText("permission"),
		// Only the conversation: no dialog.
		"no dialog": "> Turn on the plugin persona@persona?\n  " + PluginAskBody + "\n\n  1. Not now\n  2. Turn it on\n",
	}
	for name, text := range notIt {
		if got := pluginAskKeysView(text); got != nil {
			t.Errorf("%s: answered with %v", name, got)
		}
	}
	if got := PluginAskKeys(screen.ParseDialog(pluginAskFixture()), ""); got != nil {
		t.Fatalf("a node carrying no plugin answered: %v", got)
	}
	for _, name := range []string{"claude-2.1.316-questions-single-100.txt", "claude-2.1.316-danger-rm-120.txt",
		"claude-2.1.312-trust-162.txt"} {
		if got := pluginAskKeysView(pluginScreenFixture(t, name)); got != nil {
			t.Errorf("%s: answered with %v", name, got)
		}
	}
}
