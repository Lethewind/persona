package lark

import (
	"context"
	"maps"
	"net/netip"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPermissionFieldCardActions(t *testing.T) {
	plain := proto.Field{Key: "project", Label: "Project", Placeholder: "Name"}
	optional := proto.Field{Key: "note", Label: "Note", Optional: true}
	secret := proto.Field{Key: "value", Label: "Hidden input", Secret: true}
	for _, tc := range []struct {
		name   string
		fields []proto.Field
		inline bool
	}{
		{"plain", []proto.Field{plain, optional}, true},
		{"secret", []proto.Field{secret}, false},
		{"mixed", []proto.Field{plain, secret}, false},
		{"legacy_password", []proto.Field{{Key: "password", Label: "Password"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{ID: "ix_fields", Kind: proto.IxPermission, Fields: tc.fields, SessionID: "session"}
			js, root := parseCardMap(t, interactionCard(i18n.En, ix, assistantwire.AskView{}))
			var deny map[string]any
			for _, btn := range findCardElementsByTag(root, "button") {
				if value := buttonCallbackValue(btn); value["allow"] == "0" && btn["form_action_type"] == nil {
					deny = value
				}
			}
			if deny == nil || strings.Contains(js, `"always":"1"`) || strings.Contains(js, secret.Label) {
				t.Fatalf("expected independent Deny and no persistent grant or secret: %s", js)
			}
			s, c := setupCardActionTest(t, i18n.En, ix)
			press := func(value, form map[string]any) *botcard.CardResponse {
				t.Helper()
				event := makeCardActionEvent(t, value, form)
				resp, err := c.FeishuAction(context.Background(), FeishuAction{Event: event, Action: "press"})
				if err != nil || resp == nil || resp.Toast == nil {
					t.Fatalf("press: %+v, %v", resp, err)
				}
				return resp
			}
			allow := findFormElementByName(root, "permission", "permission_allow")
			if tc.inline {
				field := findFormElementByName(root, "permission", "field0")
				if field["required"] != true || findFormElementByName(root, "permission", "field1")["required"] != false || allow["form_action_type"] != "submit" {
					t.Fatalf("missing permission form: %s", js)
				}
				if press(buttonCallbackValue(allow), map[string]any{"field0": " "}).Toast.Type != "warning" || len(s.ch().resolved) != 0 {
					t.Fatal("blank required field resolved the request")
				}
				press(buttonCallbackValue(allow), map[string]any{"field0": "Example", "extra": "ignored"})
				if len(s.ch().resolved) != 1 {
					t.Fatal("valid form did not resolve")
				}
				got := s.ch().resolved[0].r
				if got.Allow == nil || !*got.Allow || !maps.Equal(got.Values, map[string]string{"project": "Example"}) {
					t.Fatalf("unexpected approval: %+v", got)
				}
				s, c = setupCardActionTest(t, i18n.En, ix)
			} else {
				if allow != nil || strings.Contains(js, `"allow":"1"`) || len(findCardElementsByTag(root, "input")) != 0 {
					t.Fatalf("app-only form exposed: %s", js)
				}
				forged := map[string]any{"a": "ix", "id": ix.ID, "allow": "1"}
				if press(forged, map[string]any{"field0": "ignored"}).Toast.Type != "warning" || len(s.ch().resolved) != 0 {
					t.Fatal("app-only approval accepted")
				}
			}
			press(deny, nil)
			if len(s.ch().resolved) != 1 {
				t.Fatal("Deny did not resolve")
			}
			if got := s.ch().resolved[0].r; got.Allow == nil || *got.Allow || got.Values != nil {
				t.Fatalf("unexpected denial: %+v", got)
			}
		})
	}
}

func TestLocalConversationLinksOnFallbackCards(t *testing.T) {
	ix := proto.Interaction{ID: "ix_local", Kind: proto.IxPermission, Fields: []proto.Field{{Key: "value", Secret: true}}}
	large := ix
	large.OwnerProposal, large.ApprovalBatchID = true, "batch_oversize"
	large.Summary = strings.Repeat("x", maxCardJSONBytes)
	// Use synthetic addresses from the first subnet in each private or shared range.
	localHosts := []string{"[fe80::1]", "[fd00::1]"}
	for _, octets := range [][4]byte{{10, 0, 0, 1}, {172, 16, 0, 1}, {192, 168, 0, 1}, {100, 64, 0, 1}, {169, 254, 1, 1}} {
		addr := netip.AddrFrom4(octets)
		localHosts = append(localHosts, addr.String(), "["+netip.AddrFrom16(addr.As16()).String()+"]")
	}
	for name, card := range map[string]proto.Interaction{
		"permission": ix, "oversize": large,
		"questions":   {Kind: proto.IxQuestion, Questions: make([]proto.Question, maxFormQuestions+1)},
		"elicitation": {Kind: proto.IxElicitation},
	} {
		t.Run(name, func(t *testing.T) {
			v := assistantwire.AskView{OpenLabel: "Open Persona", ExactProposal: true, OpenInline: true}
			for _, host := range []string{"localhost", "LOCALHOST.", "127.0.0.1", "[::1]", "[::ffff:127.0.0.1]"} {
				v.OpenURL = "http://" + host + ":8080/session"
				js, _ := parseCardMap(t, interactionCard(i18n.En, card, v))
				if strings.Contains(js, "open_url") || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.open_app_directly")) {
					t.Errorf("%s: expected direct app instructions without link", host)
				}
				if card.Kind == proto.IxPermission && !strings.Contains(js, `"allow":"0"`) {
					t.Error("missing Deny")
				}
				if name == "oversize" && !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.too_long_in_app")) {
					t.Error("did not exercise short card")
				}
				if strings.Contains(answeredCardOf(i18n.En, card, v, "Done").JSON(), v.OpenURL) {
					t.Error("answered card restored loopback link")
				}
			}
			for _, host := range localHosts {
				v.OpenURL = "https://" + host + "/session"
				js, root := parseCardMap(t, interactionCard(i18n.En, card, v))
				if !strings.Contains(js, v.OpenURL) || !strings.Contains(js, i18n.T(i18n.En, "assistant-feishu_cards.local_link")) {
					t.Errorf("%s: missing local link or network guidance", host)
				}
				for _, btn := range findCardElementsByTag(root, "button") {
					if btn["type"] == botcard.Primary {
						t.Errorf("%s: unexpected primary action: %v", host, btn)
					}
				}
			}
		})
	}
	v := assistantwire.AskView{OpenLabel: "Open Persona", OpenURL: "https://example.com/session"}
	js, _ := parseCardMap(t, interactionCard(i18n.En, ix, v))
	if !strings.Contains(js, v.OpenURL) || !strings.Contains(js, `"type":"primary"`) {
		t.Error("public app link lost its primary action")
	}
}
