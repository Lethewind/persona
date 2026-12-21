package panebind_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
)

const testConversation = "a489e5d4-d97e-4a1e-a56b-7e2262c8ddea"

// Only agy-<conversation> with the whole rest a lower-case conversation id is a companion id: anything around the id
// or an upper-case id is not, so what ConversationID returns is always exactly a conversation id.
func TestConversationIDIsTheWholeID(t *testing.T) {
	if got, ok := panebind.ConversationID("agy-"+testConversation, "agy"); !ok || got != testConversation {
		t.Fatalf("agy-<conversation> = %q, %v", got, ok)
	}
	for _, id := range []string{
		"agy-b-" + testConversation,
		"agy-" + testConversation + "-x",
		"agy-" + strings.ToUpper(testConversation),
		"agy-x/" + testConversation,
		testConversation,
	} {
		if got, ok := panebind.ConversationID(id, "agy"); ok {
			t.Errorf("%q read as conversation %q", id, got)
		}
	}
}

// A presence lock or brain directory names a conversation only when its whole name is one.
func TestPresenceAndBrainNamesAreWholeIDs(t *testing.T) {
	if got := panebind.PresenceConversation([]string{"/x/presence/b-" + testConversation + ".lock"}); got != "" {
		t.Fatalf("presence/b-<conversation>.lock = %q, want none", got)
	}
	if got := panebind.PresenceConversation([]string{"/x/presence/" + strings.ToUpper(testConversation) + ".lock"}); got != "" {
		t.Fatalf("an upper-case presence lock = %q, want none", got)
	}
	if got := panebind.PresenceConversation([]string{"/x/presence/" + testConversation + ".lock"}); got != testConversation {
		t.Fatalf("presence/<conversation>.lock = %q", got)
	}
	got := panebind.BrainConversations([]string{"/x/brain/b-" + testConversation + "/f", "/x/brain/" + testConversation + "/f"})
	if !slices.Equal(got, []string{testConversation}) {
		t.Fatalf("brain directories = %v, want only the whole id", got)
	}
}
