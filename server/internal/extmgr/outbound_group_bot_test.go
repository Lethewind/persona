package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

const testBotGroup = "oc_example_group"

type outboundBotConnection struct{ botport.Conn }

func (outboundBotConnection) State() botcard.ConnState { return botcard.ConnState{Connected: true} }

func groupBotManager(t *testing.T) (*Manager, *fakeOpenAPI, assistantwire.InboxOutboundPrepareParams) {
	t.Helper()
	needsLarkModule(t)
	h, platform := newTestManager(t), newFakeOpenAPI(t)
	h.connectors = connector.NewRegistry(nil)
	h.bots.loaded, h.bots.base = true, t.Context()
	h.bots.api = botport.New("test_app", "test_secret", platform.srv.URL)
	h.bots.conn = outboundBotConnection{}
	h.bots.set = FeishuBotSettings{
		Enabled: true, Owner: &BotOwner{OpenID: "ou_owner", ChatID: "oc_private", At: time.Now()},
		TopicChats: []BotChat{{ChatID: testBotGroup}},
	}
	platform.chatMode(testBotGroup, "group")
	platform.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != "GET" || r.URL.Path != "/open-apis/im/v1/chats/"+testBotGroup+"/members/is_in_chat" {
			return false
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"is_in_chat":true}}`))
		return true
	}
	return h, platform, assistantwire.InboxOutboundPrepareParams{
		Connector: "larkcli", Channel: "larkcli", Target: testBotGroup, Text: "Group update", IncludeGroupBot: true,
		DefaultIdentity: connectorwire.OutboundIdentityBot,
	}
}

func prepareGroupSend(t *testing.T, h *Manager, p assistantwire.InboxOutboundPrepareParams) assistantwire.InboxOutboundSendParams {
	t.Helper()
	res, err := h.outboundPrepare(t.Context(), p)
	opt := outboundvoice.StandingBotOption(res.Options, p.Target, p.Target)
	if err != nil || !res.HasCapOutboundSend || opt == nil || !outboundvoice.IsGroupBotKey(opt.Key) {
		t.Fatalf("missing verified group bot: %+v, %v", res, err)
	}
	return outboundvoice.PreparedSendParams(*opt, "outbound:test-1", p.Channel, p.Target, p.Text, p.Mentions, p.ReplyTo, p.ReplyInThread, "default")
}

func TestOutboundGroupBotPreparedDelivery(t *testing.T) {
	for _, mode := range []string{"group", "topic"} {
		t.Run(mode, func(t *testing.T) {
			h, platform, p := groupBotManager(t)
			h.connectors = nil // even a manager with no connector registry can have a paired bot
			platform.chatMode(p.Target, mode)
			h.cfg.Inbox.Visibility = &assistantwire.InboxVisibilityConfig{DirectChats: true}
			if mode == "topic" {
				p.ReplyTo, p.ReplyInThread = "om_parent", true
				platform.inChat(p.ReplyTo, p.Target)
			}
			send := prepareGroupSend(t, h, p)
			res, err := h.outboundSend(t.Context(), send)
			if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent || !strings.HasPrefix(res.MessageRef, "om_bot") || platform.posts() != 1 {
				t.Fatalf("delivery: %+v, %v, posts=%d", res, err, platform.posts())
			}
			switch mode {
			case "group":
				platform.find(t, "POST /open-apis/im/v1/messages ", `"receive_id":"oc_example_group"`, `"uuid":"outbound:test-1"`, `"msg_type":"text"`, p.Text)
			case "topic":
				platform.find(t, "POST /open-apis/im/v1/messages/om_parent/reply", `"reply_in_thread":true`, `"uuid":"outbound:test-1"`, p.Text)
			}
			platform.mu.Lock()
			defer platform.mu.Unlock()
			if calls := strings.Join(platform.calls, "\n"); strings.Count(calls, "/members/is_in_chat") != 2 || strings.Contains(calls, "oc_private") {
				t.Fatal("expected fresh membership at prepare and dispatch, and no DM")
			}
		})
	}
}

func TestOutboundGroupBotRefusesChangedAccess(t *testing.T) {
	for _, tc := range []string{"disabled", "unpaired", "new pairing", "disconnected", "removed", "blocked", "hidden", "hidden alias", "owner DM", "other DM", "unknown scope", "metadata failure", "no membership", "missing membership", "membership error", "late block", "timeout", "wrong parent", "gone parent"} {
		t.Run(tc, func(t *testing.T) {
			h, platform, p := groupBotManager(t)
			p.ReplyTo = "om_parent"
			platform.inChat(p.ReplyTo, p.Target)
			send := prepareGroupSend(t, h, p)
			block := func() {
				h.bots.mu.Lock()
				defer h.bots.mu.Unlock()
				h.bots.set.GroupAccess = &botGroupAccess{BlockedChats: []botGroupMember{{ID: p.Target}}}
			}
			ctx := t.Context()
			switch tc {
			case "disabled":
				h.bots.set.Enabled = false
			case "unpaired":
				h.bots.set.Owner = nil
			case "new pairing":
				h.bots.set.Owner.At = h.bots.set.Owner.At.Add(time.Hour)
			case "disconnected":
				h.bots.conn = nil
			case "removed":
				h.bots.set.TopicChats = nil
			case "blocked":
				block()
			case "hidden", "hidden alias":
				source := "larkcli"
				if tc == "hidden alias" {
					source = "lark"
				}
				h.cfg.Inbox.Visibility = &assistantwire.InboxVisibilityConfig{Sources: []string{source}, Chats: []string{p.Target}}
			case "owner DM":
				h.bots.set.Owner.ChatID = p.Target
			case "other DM":
				platform.chatMode(p.Target, "p2p")
			case "unknown scope":
				platform.chatMode(p.Target, "")
			case "metadata failure":
				platform.mu.Lock()
				platform.chatModes = nil
				platform.mu.Unlock()
			case "wrong parent":
				platform.inChat(p.ReplyTo, "oc_other_group")
			case "gone parent":
				platform.inChat(p.ReplyTo, "")
			default:
				if tc == "timeout" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
					defer cancel()
				}
				platform.mu.Lock()
				platform.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
					if !strings.HasSuffix(r.URL.Path, "/members/is_in_chat") {
						return false
					}
					switch tc {
					case "timeout":
						<-r.Context().Done()
					case "late block":
						block()
						_, _ = w.Write([]byte(`{"code":0,"data":{"is_in_chat":true}}`))
					case "no membership":
						_, _ = w.Write([]byte(`{"code":0,"data":{"is_in_chat":false}}`))
					case "missing membership":
						_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
					default:
						_, _ = w.Write([]byte(`{"code":42,"data":{"is_in_chat":true}}`))
					}
					return true
				}
				platform.mu.Unlock()
			}
			got, err := h.outboundSend(ctx, send)
			if err != nil || got.Outcome != connectorwire.OutboundOutcomeUnavailable || platform.posts() != 0 {
				t.Fatalf("unsafe dispatch: %+v %v", got, err)
			}
			prep, err := h.outboundPrepare(ctx, p)
			if tc == "new pairing" {
				if err != nil || len(prep.Options) != 1 || prep.Options[0].OptionKey == send.OptionKey {
					t.Fatalf("new pairing should have its own choice: %+v, %v", prep, err)
				}
				return
			}
			if err != nil || !prep.HasCapOutboundSend || len(prep.Options) > 0 {
				t.Fatalf("unsafe choice or legacy fallback: %+v %v", prep, err)
			}
		})
	}
}

func TestOutboundGroupBotIsolation(t *testing.T) {
	h, platform, p := groupBotManager(t)
	user := &testOutboundConnector{id: "lark", name: "Other", caps: []connector.Capability{connector.CapOutboundSend}}
	var calls atomic.Int32
	user.prepareFn = func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
		calls.Add(1)
		return connector.OutboundPrepareResult{Supported: true, Options: []connector.OutboundOption{{OptionKey: "user", Label: "Me", Identity: connector.OutboundIdentityUser, ChatScope: connector.OutboundChatScopeGroup}}}, nil
	}
	if err := h.connectors.Add(user); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*assistantwire.InboxOutboundPrepareParams){
		func(p *assistantwire.InboxOutboundPrepareParams) { p.IncludeGroupBot = false },
		func(p *assistantwire.InboxOutboundPrepareParams) { p.Channel = "other" },
		func(p *assistantwire.InboxOutboundPrepareParams) { p.Target = "ou_example" },
		func(p *assistantwire.InboxOutboundPrepareParams) { p.Target = "oc_group:thread" },
		func(p *assistantwire.InboxOutboundPrepareParams) { p.SourceAccount = "work" },
		func(p *assistantwire.InboxOutboundPrepareParams) { p.ReplyTo = "123" },
	} {
		other := p
		change(&other)
		if got, _ := h.outboundPrepare(t.Context(), other); len(got.Options) != 0 || platform.total() != 0 {
			t.Fatalf("unexpected probe for %+v: %+v", other, got)
		}
	}
	send := prepareGroupSend(t, h, p)
	if calls.Load() != 0 {
		t.Fatal("standing probe reached external sender")
	}
	p.Connector = ""
	all, err := h.outboundPrepare(t.Context(), p)
	if err != nil || len(all.Options) != 2 || all.Options[0].OptionKey != send.OptionKey || all.Options[1].Identity != connector.OutboundIdentityUser {
		t.Fatalf("approval options: %+v, %v", all, err)
	}
	cli := &testOutboundConnector{id: "larkcli", name: "CLI", caps: []connector.Capability{connector.CapOutboundSend}}
	if err := h.connectors.Add(cli); err != nil {
		t.Fatal(err)
	}
	p.Connector = "larkcli"
	before := platform.total()
	if got, err := h.outboundPrepare(t.Context(), p); err != nil || len(got.Options) > 0 || platform.total() != before {
		t.Fatalf("enabled CLI refusal bypassed: %+v %v", got, err)
	}
	if got, err := h.outboundSend(t.Context(), send); err != nil || got.Outcome != connectorwire.OutboundOutcomeUnavailable || platform.total() != before {
		t.Fatalf("old choice survived enabling the CLI: %+v %v", got, err)
	}
	if err := h.connectors.SetEnabled("larkcli", false); err != nil {
		t.Fatal(err)
	}
	send = prepareGroupSend(t, h, p)
	for _, change := range []func(*assistantwire.InboxOutboundSendParams){
		func(s *assistantwire.InboxOutboundSendParams) { s.OptionKey += "x" },
		func(s *assistantwire.InboxOutboundSendParams) { s.Target = "oc_other" },
		func(s *assistantwire.InboxOutboundSendParams) { s.ResolvedTarget = "oc_other" },
		func(s *assistantwire.InboxOutboundSendParams) { s.ChatScope = connectorwire.OutboundChatScopeOwnerDM },
		func(s *assistantwire.InboxOutboundSendParams) { s.AccountScope = "work" },
		func(s *assistantwire.InboxOutboundSendParams) { s.RequestKey = strings.Repeat("x", 51) },
	} {
		other := send
		change(&other)
		if got, _ := h.outboundSend(t.Context(), other); got.Outcome == connector.OutboundOutcomeSent {
			t.Fatalf("accepted changed route: %+v", other)
		}
	}
	if platform.posts() != 0 || user.sendCalls.Load() != 0 || cli.sendCalls.Load() != 0 {
		t.Fatal("unexpected write or sender switch")
	}
}

func TestOutboundGroupBotAmbiguousReceiptNeverDetours(t *testing.T) {
	h, platform, p := groupBotManager(t)
	p.ReplyTo = "om_parent"
	platform.inChat(p.ReplyTo, p.Target)
	send := prepareGroupSend(t, h, p)
	platform.mu.Lock()
	platform.extra = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if strings.HasSuffix(r.URL.Path, "/members/is_in_chat") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"is_in_chat":true}}`))
			return true
		}
		if r.Method == "POST" {
			_ = json.NewEncoder(w).Encode(map[string]int{"code": 0})
			return true
		}
		return false
	}
	platform.mu.Unlock()
	res, err := h.outboundSend(t.Context(), send)
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeUnknown || platform.posts() != 1 {
		t.Fatalf("ambiguous send: %+v %v", res, err)
	}
}
