package source

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type botMentionCore struct{}

func (botMentionCore) Store() platform.Store { return nil }
func (botMentionCore) Now() time.Time        { return time.Now() }
func (botMentionCore) Lang() i18n.Lang       { return i18n.Lang("en") }
func (botMentionCore) Logf(string, ...any)   {}

func bmBool(v bool) *bool { return &v }

func botMentionsDesk(items ...*record.InboxItem) *Desk {
	book := ledger.New(botMentionCore{}, nil, nil, nil, nil, nil, nil)
	for _, it := range items {
		ledgertest.Look(book).Items()[it.ID] = it
	}
	return NewDesk(book, nil, nil)
}

func botMentionItem(id string) *record.InboxItem {
	return &record.InboxItem{
		ID: id, Source: "larkcli", Kind: "bot_handoff", Context: "mention",
		SourceTrusted: bmBool(true),
		Connector:     &assistantwire.InboxConnector{Thread: "chat:1"},
	}
}

// Automatic hand-off selection requires the trusted Lark source and excludes items whose content provenance includes
// another source, including after Undo (the foreign text and its source provenance stay on the survivor). Merges within
// one source stay eligible.
func TestBotMentionsSelection(t *testing.T) {
	cases := []struct {
		name string
		it   func() *record.InboxItem
		want bool
	}{
		{"plain trusted larkcli", func() *record.InboxItem { return botMentionItem("plain") }, true},
		{"untrusted same-name row", func() *record.InboxItem {
			it := botMentionItem("untrusted")
			it.SourceTrusted = bmBool(false)
			return it
		}, false},
		{"merged foreign source", func() *record.InboxItem {
			it := botMentionItem("merged")
			it.MergedFrom = []assistantwire.InboxMergeRef{{ID: "old", Source: "example-plugin"}}
			it.ReplyContentSources = []string{"example-plugin"}
			return it
		}, false},
		{"after undo provenance retained", func() *record.InboxItem {
			it := botMentionItem("undone")
			it.ReplyContentSources = []string{"example-plugin"}
			return it
		}, false},
		{"same source merge", func() *record.InboxItem {
			it := botMentionItem("same")
			it.ReplyContentSources = []string{"larkcli"}
			return it
		}, true},
		{"same-source merge downgraded", func() *record.InboxItem {
			it := botMentionItem("downgraded")
			it.SourceTrusted = bmBool(false)
			it.MergedFrom = []assistantwire.InboxMergeRef{{ID: "plugin", Source: "larkcli"}}
			it.ReplyContentSources = []string{"larkcli"}
			return it
		}, false},
		{"other untrusted source", func() *record.InboxItem {
			it := botMentionItem("other")
			it.Source = "example-plugin"
			it.SourceTrusted = bmBool(false)
			return it
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := botMentionsDesk(tc.it())
			got := d.BotMentions(nil)
			if (len(got) == 1) != tc.want {
				t.Fatalf("BotMentions=%v want eligible=%v", got, tc.want)
			}
		})
	}
}

// An equal-body same-source untrusted merge must downgrade before the survivor context is refreshed; the refreshed
// item keeps the member text but is no longer eligible for automatic hand-off.
func TestBotMentionsExcludesSameBodyMergeAfterContextRefresh(t *testing.T) {
	now := time.Now()
	sv := botMentionItem("survivor")
	mem := botMentionItem("member")
	mem.SourceTrusted = bmBool(false)
	mem.Context = sv.Context // equal bodies
	d, book := trustDesk(sv, mem)
	d.collect(func(b *Pass) {
		book.MergeKeeping([]*record.InboxItem{sv, mem}, now, sv)
		book.ReplaceContextKeepingMergedMembers(sv, "refreshed main text")
	})
	if got := d.BotMentions(nil); len(got) != 0 {
		t.Fatalf("survivor remained eligible for automatic hand-off: %+v", got)
	}
}
