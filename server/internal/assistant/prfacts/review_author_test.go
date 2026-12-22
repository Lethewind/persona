package prfacts_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
)

// A bot is told by its user type or its login's suffix, and only an owner, member or collaborator writes to the
// repository, whatever the case and spacing.
func TestReviewAuthorKind(t *testing.T) {
	if !prfacts.BotReviewAuthor("ci-helper[bot]", "") || !prfacts.BotReviewAuthor("helper", " bot ") || prfacts.BotReviewAuthor("someone", "User") {
		t.Error("a bot author is misread")
	}
	if !prfacts.WriteAssociation(" member ") || !prfacts.WriteAssociation("OWNER") || prfacts.WriteAssociation("CONTRIBUTOR") || prfacts.WriteAssociation("") {
		t.Error("a write association is misread")
	}
}
