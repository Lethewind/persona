package record_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A reader in another language sees the prefix in their own language and the statement untouched, both in the entry's
// text and in the detail the apps draw on their own.
func TestInboxReportedPrefixLocalizedAtTheBoundary(t *testing.T) {
	it := record.InboxItem{ID: "reported-lang", Source: "mail", Kind: record.KindMail, Tier: record.TierAction,
		Chain: []record.InboxChainEntry{{ID: "c1", Kind: record.ChainReported, At: time.Now().UTC(),
			Text:   i18n.T(i18n.En, "assistant-inbox_chain.reported", i18n.Args{"text": "Sent the corrected quote"}),
			Detail: "Sent the corrected quote", Via: record.ViaAgent}}}
	raw, err := json.Marshal(it.Listed())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.ZhHans, "助手说：Sent the corrected quote"},
		{i18n.Ja, "アシスタントによると：Sent the corrected quote"},
	} {
		var got struct {
			Chain []record.InboxChainEntry `json:"chain"`
		}
		if err := json.Unmarshal(i18n.InboxJSON(tc.lang, raw), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Chain) != 1 {
			t.Fatalf("%s: chain %+v", tc.lang, got.Chain)
		}
		if got.Chain[0].Text != tc.want {
			t.Errorf("%s: text %q, want %q", tc.lang, got.Chain[0].Text, tc.want)
		}
		if got.Chain[0].Detail != "Sent the corrected quote" || got.Chain[0].Via != record.ViaAgent {
			t.Errorf("%s: detail %q, via %q", tc.lang, got.Chain[0].Detail, got.Chain[0].Via)
		}
	}
}
