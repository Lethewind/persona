package ai_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMessagesEffortForModelWhitespaceAndCase(t *testing.T) {
	models := []proto.ProviderModel{
		{ID: "acme/off-list", Efforts: []string{" Low ", " High "}, AllEfforts: []string{" Off ", " Low "}},
		{ID: "acme/none-list", Efforts: []string{" High "}, AllEfforts: []string{" NONE ", " HIGH "}},
		{ID: "acme/low-only", Efforts: []string{" Low ", " High "}},
	}
	for _, tc := range []struct {
		name, model, effort, want string
	}{
		{"whitespace-only effort returns empty", "acme/off-list", "   ", ""},
		{"mixed-case Off in AllEfforts preserves off", "acme/off-list", " Off ", "Off"},
		{"mixed-case NONE in AllEfforts preserves off", "acme/none-list", " OFF ", "OFF"},
		{"non-off catalog keeps whitespace off", "acme/low-only", " off ", "off"},
		{"trimmed explicit high matches folded catalog", "acme/low-only", " HIGH ", "HIGH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ai.MessagesEffortForModel(models, tc.model, tc.effort); got != tc.want {
				t.Fatalf("ai.MessagesEffortForModel(%q, %q) = %q, want %q", tc.model, tc.effort, got, tc.want)
			}
		})
	}
}
