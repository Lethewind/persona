package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

func boolPtr(b bool) *bool { return &b }

// The soft-match version excludes the internal trust marker: flipping it must not change the summary hash, while
// real content changes must.
func TestVersionIgnoresTrustMarker(t *testing.T) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	it := &record.InboxItem{ID: "i1", Title: "title", Source: "example", SourceTrusted: boolPtr(true)}
	ledgertest.Look(book).Items()[it.ID] = it
	l := ruledLinker(book)

	base := l.Version([]string{"i1"})
	it.SourceTrusted = boolPtr(false)
	if got := l.Version([]string{"i1"}); got != base {
		t.Fatalf("marker false changed the soft version: %q vs %q", got, base)
	}
	it.SourceTrusted = nil
	if got := l.Version([]string{"i1"}); got != base {
		t.Fatalf("marker nil changed the soft version: %q vs %q", got, base)
	}
	it.Title = "changed body"
	if got := l.Version([]string{"i1"}); got == base {
		t.Fatal("a real body change must change the soft version")
	}
}
