package inboxtranslate

import (
	"github.com/nwverse/persona/server/internal/assistant/translatesegment"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// MailPassCandidate is the background translation pass's pure selection rule for one inbox item and target: it
// reports whether the pass should translate that mail into target now. The root pass owns the book, its lock and the
// writes; this decision needs no Service, database or model client, which is why it has its own table test.
//
// The item must be a mail that is still open, with at least one UID, and whose body is at its current revision
// (bodyCurrent is BodyOf == Last). It must not already keep a translation of that revision made by the model
// fingerprint. Finally, titlePreview (the item's Title plus Preview joined as the pass joins them) must be in another
// writing system than target, the same script rule the interactive translation routes use.
func MailPassCandidate(mail bool, open bool, uidCount int, bodyCurrent bool,
	stored *assistantwire.InboxTranslation, last, fingerprint, titlePreview, target string) bool {
	if !mail || !open || uidCount <= 0 || !bodyCurrent {
		return false
	}
	if stored != nil && stored.Of == last && stored.ModelFingerprint == fingerprint {
		return false
	}
	return translatesegment.ForeignScript(titlePreview, target)
}
