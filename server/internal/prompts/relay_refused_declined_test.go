package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The notice that tells a conversation the owner declined the message it sent an Agent, which that Agent's Claude Code
// held for approval (#25941): in each language, saying the user chose not to deliver it, never that the Agent refused.
func TestRelayRefusedOwnerDeclinedGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang string }{{"zh-Hans", ""}, {"en", "English"}, {"ja", "日本語"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Language: tc.lang, Tool: "agent_send", ID: "0d000000-0000-4000-8000-00000000000a",
				Title: "Order service refactor", Code: "owner_declined", Excerpt: "Pause the database migration you are running now"})
			path := filepath.Join("testdata", "relay_refused.owner_declined."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
			if strings.Contains(got, "refused it") || strings.Contains(got, "拒收") || strings.Contains(got, "拒否") {
				t.Fatalf("the Agent is said to have refused it: %s", got)
			}
		})
	}
}

// The notice that tells a conversation that the Antigravity conversation it wrote to refused the message because it
// was made under a sign-in its computer no longer uses (#36759): in each language, saying why every later message is
// refused too and that the work goes on in a new conversation.
func TestRelayRefusedChannelRequiredGoldens(t *testing.T) {
	for _, tc := range []struct{ name, lang, words string }{{"zh-Hans", "", "新对话"}, {"en", "English", "new conversation"}, {"ja", "日本語", "新しい会話"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderRelayRefused(RelayRefused{Language: tc.lang, Tool: "conversation_send", ID: "0d000000-0000-4000-8000-00000000000b",
				Title: "Release follow-up", Code: "channel_required", Excerpt: "Wake up and report where the release stands"})
			path := filepath.Join("testdata", "relay_refused.channel_required."+tc.name+".golden")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil || got != string(want) {
				t.Fatalf("%s: got\n%s\nwant (%v)\n%s", path, got, err, want)
			}
			if !strings.Contains(got, "Antigravity") || !strings.Contains(got, tc.words) {
				t.Fatalf("the notice does not say why or what to do: %s", got)
			}
		})
	}
}
