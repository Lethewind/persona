package inboxview_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSourcePreviewChecksOnlySuspectText(t *testing.T) {
	const sample = "--part_example Content-Type: text/plain"
	if got := inboxview.SourcePreview("Notes", func() bool { t.Fatal("scanned history for ordinary text"); return true }); got != "Notes" {
		t.Errorf("ordinary text became %q", got)
	}
	if got := inboxview.SourcePreview(sample, func() bool { return false }); got != sample {
		t.Errorf("chat example became %q", got)
	}
	if got := inboxview.SourcePreview(sample, func() bool { return true }); got != "" {
		t.Errorf("mail header exposed: %q", got)
	}
}

func TestMailAddressesKeepsRecipientOrder(t *testing.T) {
	recipients := []assistantwire.MailAddress{{Name: "First", Email: "x@example.com"}, {Email: "y@example.com"}}
	if got := inboxview.MailAddresses(recipients); got != "x@example.com, y@example.com" || inboxview.MailAddresses(nil) != "" {
		t.Errorf("recipient list %q", got)
	}
}
