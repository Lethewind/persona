package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

// ReplyGuardState is what a reply's guard checks of the item (nil: gone). The caller holds the Inbox's lock.
func ReplyGuardState(it *InboxItem) *inboxcontext.ReplyState {
	if it == nil {
		return nil
	}
	state := inboxcontext.NewReplyState(!it.Open())
	if g := CurrentSuggestion(it); g != nil {
		state = state.Suggested(g.Version, g.Kind, g.Handback, !g.ReplyPublicationPending && !g.ReplyPublicationFailed)
		if g.SourceOf != SuggestionReplyTarget(it) {
			state = state.Moved(it.Mail != nil || g.MailTarget != nil)
		}
	}
	return &state
}

// SameReplySuggestion reports whether two cards name the same physical reply. ignoreDraftingProvenance also ignores
// who drafted them.
func SameReplySuggestion(a, b *InboxSuggestion, ignoreDraftingProvenance bool) bool {
	if a == nil || b == nil || a.Kind != SuggestReply || b.Kind != SuggestReply || a.Handback || b.Handback {
		return false
	}
	x, y := *a, *b
	// Notes only explain the card; due dates, directories and machines do not execute on a reply. Changing one
	// cannot turn the same actual uncertain send into a new version with another send identity.
	x.Note, y.Note, x.Due, y.Due, x.Cwd, y.Cwd, x.MachineID, y.MachineID = "", "", "", "", "", "", "", ""
	if ignoreDraftingProvenance {
		// Only an on-demand draft may project an earlier uncertain physical send onto its own card. Ordinary new
		// suggestions keep Conversation and Owner as distinct explicit intents and must never inherit that outcome.
		x.Conversation, y.Conversation, x.Owner, y.Owner = nil, nil, nil, nil
	}
	// Classification snapshots authorize a card; they do not identify the physical reply. A policy revision must not
	// turn the same recipient, text and send ID into a new operation after an uncertain outcome.
	x.ReplyCategory, y.ReplyCategory, x.ReplyMode, y.ReplyMode = "", "", "", ""
	x.ReplyClassifiedOf, y.ReplyClassifiedOf, x.ReplyPolicyRev, y.ReplyPolicyRev = "", "", "", ""
	x.ReplyReviewed, y.ReplyReviewed = false, false
	x.ReplyInstruction, y.ReplyInstruction = "", ""
	x.ReplyPublicationFailed, y.ReplyPublicationFailed = false, false
	// On-demand drafts inherit physical send deduplication regardless of which caller asked /draft to mirror them,
	// while explicit extension publishes keep their extension provenance distinct.
	x.onDemandExtension, y.onDemandExtension = "", ""
	x.onDemandExtensionName, y.onDemandExtensionName = "", ""
	if x.OnDemand {
		x.PublishedByExtension, x.PublishedByExtensionName = "", ""
	}
	if y.OnDemand {
		y.PublishedByExtension, y.PublishedByExtensionName = "", ""
	}
	x.OnDemand, y.OnDemand = false, false
	x.ReplyPublicationPending, y.ReplyPublicationPending = false, false
	if !slices.Equal(x.Changes, y.Changes) || !slices.Equal(x.Mentions, y.Mentions) {
		return false
	}
	x.Changes, y.Changes = nil, nil
	x.Mentions, y.Mentions = nil, nil
	x.Links, y.Links = nil, nil
	x.ReplyPolicy, y.ReplyPolicy = nil, nil
	x.LintReport, y.LintReport, x.TelemetryLintReport, y.TelemetryLintReport, x.ComposeAnnotated, y.ComposeAnnotated = nil, nil, nil, nil, false, false
	x.Version, y.Version, x.At, y.At, x.ToneCard, x.DraftSeq, y.DraftSeq, x.DraftSeqKnown, y.DraftSeqKnown = 0, 0, time.Time{}, time.Time{}, y.ToneCard, 0, 0, false, false // the card and watermark are no part of the reply
	return reflect.DeepEqual(x, y)
}

// CopySuggestion is a deep copy of the fields a card stores.
func CopySuggestion(g *InboxSuggestion) *InboxSuggestion {
	if g == nil {
		return nil
	}
	raw, _ := json.Marshal(g)
	var out InboxSuggestion
	_ = json.Unmarshal(raw, &out)
	return &out
}
