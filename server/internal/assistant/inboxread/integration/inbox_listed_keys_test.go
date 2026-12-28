package integration_test

import (
	"github.com/nwverse/persona/server/internal/assistant"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxview/inboxviewtest"
	"github.com/nwverse/persona/server/internal/connector"
)

// listed() lists every key of a filled item but inboxviewtest.ListedDrops, adds none, and computes the keys it owns (status, now,
// version, mutes, conversation, the connector's avatar_url, the offers). Two items: one open (in a section) and one done.
func TestListedKeys(t *testing.T) {
	open := filledInboxItem(t)
	open.DoneAt, open.MergedInto = nil, "" // open(): in a section, so listed() writes status
	done := filledInboxItem(t)
	done.DoneBy = "user" // a known filing, so listed() writes its now key
	// An open chat reply drafted for a source position the item has since moved past: listed() writes target_stale
	// (#20076). The filled item's reply is a mail one, which has its own target check and never writes it.
	stale := filledInboxItem(t)
	stale.DoneAt, stale.MergedInto = nil, ""
	stale.Mail, stale.Suggestion.MailTarget = nil, nil
	stale.Suggestion.Kind, stale.Suggestion.Handback = assistant.SuggestReply, false
	mailReply := []string{"suggestion.target_stale"}
	for _, c := range []struct {
		name  string
		it    *assistant.InboxItem
		drops []string // past inboxviewtest.ListedDrops
	}{
		{"open", open, mailReply},
		{"done", done, append([]string{"status"}, mailReply...)}, // a done item has no section
		{"stale_reply", stale, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			inboxviewtest.CheckListedPaths(t, c.it, c.it.Listed, c.drops, inboxviewtest.ListedDrops, inboxviewtest.ListedDropsOpenPRs)
		})
	}
	// Every entry still names something: an item without the path no longer has it to leave out.
	inboxviewtest.CheckKnownDrops(t, filledInboxItem(t), inboxviewtest.ListedDrops)
	inboxviewtest.RequireJSONPaths(t, open.Listed(), "status", "now", "version", "mutes", "conversation", "connector.avatar_url", "can_reply", "can_draft", "suggestion.actions")
}

func TestInboxVisibilityReview12ListedRedactsVisibilityContentRefs(t *testing.T) {
	refs := []assistant.InboxMergeRef{{ID: "synthetic-private-member", Source: "synthetic-private", Title: "SYNTHETIC-PRIVATE-TITLE"}}
	it := &assistant.InboxItem{ID: "synthetic-survivor", VisibilityContentRefs: refs}
	listed := it.Listed()
	if listed.VisibilityContentRefs != nil {
		t.Errorf("listed() exposed visibility content refs: %+v", listed.VisibilityContentRefs)
	}
	if len(it.VisibilityContentRefs) != 1 || it.VisibilityContentRefs[0] != refs[0] {
		t.Errorf("listed() changed the stored item's visibility content refs: %+v", it.VisibilityContentRefs)
	}
}

// filledInboxItem sets every exported field at every depth (TestListedKeys) plus values listed() reads.
func filledInboxItem(t *testing.T) *assistant.InboxItem {
	t.Helper()
	it := &assistant.InboxItem{}
	inboxviewtest.FillExported(t, it)
	// Exercise private storage keys alongside all public keys in this synthetic row.
	it.Suggestion.SetDraftAttribution(false, "ext-example", "Example")
	it.Suggestion.PublishedByExtension, it.Suggestion.PublishedByExtensionName = "x", "x"
	it.Connector.Tags[0].Key = connector.TagRepo // mutesOf offers only a repository, chat or sender
	if len(it.SuggestionAttempts) > 0 {
		// An attempt for another version than the current suggestion's: the agent's draft is listed (with a confirmed
		// attempt for it, listed() withholds the old clients' draft; inbox_suggestion_attempt_test.go has that case).
		it.SuggestionAttempts[0].Version = it.Suggestion.Version + 1
	}
	return it
}
