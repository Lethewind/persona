package outboundvoice

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestIsBotIdentitySendIncludesBotP2PTargetKind(t *testing.T) {
	row := connectorwire.SentAsUser{
		Connector: "extchat",
		Target:    json.RawMessage(`{"chat":"c1","target_kind":"bot_p2p"}`),
	}
	if !IsBotIdentitySend(row) {
		t.Fatal("target_kind=bot_p2p must be treated as bot identity send")
	}
}

func TestExtractOptionAccount(t *testing.T) {
	for _, tc := range []struct {
		key, want string
	}{
		{"acct:1:user", "1"},
		{"acct:work", "work"},
		{"work", "work"},
		{"2", "2"},
		{"user", ""},
		{"bot", ""},
		{"bot_invite", ""},
		{"unavailable", ""},
		{"default", ""},
		{"auth:secret:user", ""},
	} {
		if got := ExtractOptionAccount(tc.key); got != tc.want {
			t.Errorf("ExtractOptionAccount(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
}
