package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReplyPreview returns a bounded single-line preview for replyTo in target from open, non-excluded items matching the
// channel's family (family names that of a channel or a source), enforcing the visibility boundary fail closed and
// breaking ties deterministically by UpdatedAt descending, then ID ascending. It reads copies of the coordinates under
// the lock and never hands items out.
func (b *Book) ReplyPreview(family func(string) string, channel, target, replyTo string, visCfg *assistantwire.InboxVisibilityConfig) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return inboxreconcile.SelectInboxReplyPreview(b.items, family(channel), target, replyTo,
		func(it *record.InboxItem) (id string, open bool, itemFamily string, excluded bool, source, feed, connThread, last, replyMarker, summary, contextText string, updatedAt time.Time) {
			if it == nil {
				return "", false, "", true, "", "", "", "", "", "", "", time.Time{}
			}
			feed, replyMarker, connThread = it.ReplyCoordinates()
			return it.ID, it.Open(), family(it.Source),
				b.visibilityWithMembersExcludedLocked(it, visCfg), it.Source,
				feed, connThread, it.Last, replyMarker, it.Summary, it.Context, it.UpdatedAt
		}, b.messageTarget)
}

// messageTarget resolves a stored connector thread through the source rules the root registered.
func (b *Book) messageTarget(source, thread string) (string, bool) {
	if b.targets == nil {
		return "", false
	}
	return b.targets.MessageTarget(source, thread)
}

// TargetKey is the chat the item is answered in, as its source's rules read the thread; a source without rules keeps the
// generic connector coordinates.
func (b *Book) TargetKey(it *record.InboxItem) record.TargetKey {
	target, known := "", false
	if it != nil && it.Connector != nil {
		target, known = b.messageTarget(it.Source, it.Connector.Thread)
	}
	return record.TargetKeyOf(it, target, known)
}

// ReplyDestination is the item's outbound reply route, as its source's rules read the thread.
func (b *Book) ReplyDestination(it *record.InboxItem) (record.ReplyDestination, bool) {
	target := ""
	if it != nil && it.Connector != nil {
		target, _ = b.messageTarget(it.Source, it.Connector.Thread)
	}
	return record.ReplyDestinationOf(it, target)
}
