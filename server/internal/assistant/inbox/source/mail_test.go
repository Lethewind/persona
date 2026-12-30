package source

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A pre-upgrade INBOX baseline has no known UIDVALIDITY. Keep its existing lower-page recovery at migration.
func TestInboxMailFolderBaselineUpgrade(t *testing.T) {
	d := NewDesk(nil, nil, nil)
	d.KnowBaselines(map[string]uint32{"acc": 9000})
	b := &Pass{d: d}
	f := assistantwire.InboxMailFolder{Name: "INBOX", UIDValidity: 12, Messages: []assistantwire.InboxMailSummary{{UID: 50}}}
	if baseline, since, gen := b.mailBaseline("acc", f); baseline != 50 || since || gen != 0 {
		t.Fatalf("upgraded baseline = %d, %v, generation %d", baseline, since, gen)
	}
	f.Messages = nil // With the same known validity, an empty page can also mean a user cleared the mailbox.
	if baseline, since, gen := b.mailBaseline("acc", f); baseline != 50 || !since || gen != 0 {
		t.Fatalf("cleared mailbox reset its baseline: %d, %v, generation %d", baseline, since, gen)
	}
}
