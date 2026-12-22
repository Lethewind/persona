package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConnectorOutboundPrivacyClampsAnAllowRule(t *testing.T) {
	for _, tc := range []struct {
		name      string
		clear     bool
		err       error
		wantAllow bool
	}{
		{name: "ordinary work", clear: true, wantAllow: true},
		{name: "personal information", wantAllow: false},
		{name: "classifier unreachable", err: errors.New("offline"), wantAllow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, github := chatRuleManager(t, []connector.Rule{
				{Connector: "github", Action: "github_comment", Decision: connector.Allow},
			}, &memRuleStore{})
			checked := 0
			h.opts.Assistant = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method != assistantwire.MethodOutboundPrivacy {
					t.Fatalf("unexpected manager request %q", method)
				}
				var in assistantwire.OutboundPrivacyParams
				if json.Unmarshal(raw, &in) != nil || in.Text != "Example outbound content" {
					t.Fatalf("wrong external payload: %s", raw)
				}
				checked++
				out, _ := json.Marshal(assistantwire.OutboundPrivacyResult{Clear: tc.clear})
				return out, tc.err
			}
			deny := false
			hubOf(h).answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &deny} }
			res := h.callConnector(t.Context(), asker{machine: "box", session: "conv1"}, "github_comment",
				json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"Example outbound content"}`))
			cards := hubOf(h).asked()
			if checked != 1 || res.IsError == tc.wantAllow {
				t.Fatalf("screen did not control connector send: checked=%d result=%+v", checked, res)
			}
			if tc.wantAllow {
				if len(cards) != 0 || github.done() != 1 {
					t.Fatalf("clear or unreachable check should use existing grant: cards=%d sends=%d", len(cards), github.done())
				}
			} else if len(cards) != 1 || !cards[0].OutwardWrite || cards[0].DecisionClass != proto.DecisionOutward || github.done() != 0 {
				t.Fatalf("connector sent without owner consent: cards=%+v sends=%d", cards, github.done())
			}
		})
	}
}

func TestConnectorPrivacyChecksMailSubjectPlainBodyAndHTML(t *testing.T) {
	got := connectorPrivacyText(json.RawMessage(`{"subject":"Example subject","text":"Plain text","html":"<i>Formatted text</i>","account_id":"account"}`))
	if got != strings.Join([]string{"Example subject", "Plain text", "<i>Formatted text</i>"}, "\n") {
		t.Fatalf("screened the wrong mail fields: %q", got)
	}
}

// The card a connector's write asks on draws its text as the connector says (#24196): Markdown for a GitHub comment,
// literal where the connector says nothing, as every connector and extension did before.
func TestConnectorCardTakesTheConnectorsFormat(t *testing.T) {
	for _, format := range []string{"markdown", ""} {
		h, github := chatRuleManager(t, nil, &memRuleStore{})
		github.format = format
		deny := false
		hubOf(h).answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &deny} }
		h.callConnector(t.Context(), asker{machine: "box", session: "conv1"}, "github_comment",
			json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"**Example** outbound content"}`))
		cards := hubOf(h).asked()
		if len(cards) != 1 || cards[0].Format != format || github.done() != 0 {
			t.Fatalf("format %q: cards=%+v sends=%d", format, cards, github.done())
		}
	}
}

func TestConnectorOutboundPrivacyTimeoutDoesNotSetPrivate(t *testing.T) {
	h, github := chatRuleManager(t, []connector.Rule{
		{Connector: "github", Action: "github_comment", Decision: connector.Allow},
	}, &memRuleStore{})
	h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != assistantwire.MethodOutboundPrivacy {
			t.Fatalf("unexpected manager request %q", method)
		}
		return nil, context.DeadlineExceeded
	}
	deny := false
	hubOf(h).answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &deny} }
	res := h.callConnector(t.Context(), asker{machine: "box", session: "conv1"}, "github_comment",
		json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"Example outbound content"}`))
	if res.IsError || len(hubOf(h).asked()) != 0 || github.done() != 1 {
		t.Fatalf("timeout in outbound privacy RPC must not fail-closed with Private card: res=%+v cards=%d sends=%d",
			res, len(hubOf(h).asked()), github.done())
	}
}
