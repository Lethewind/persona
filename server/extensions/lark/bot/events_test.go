package bot

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

const testAppID = "cli_test_app"
const testBotOpenID = "ou_bot_1"
const testOwnerOpenID = "ou_owner_1"

type fakeHost struct {
	calls []wire.ChannelReceiveParams
	err   error
}

func (h *fakeHost) ChannelReceive(_ context.Context, contribution string, m wire.ChannelMessage) error {
	h.calls = append(h.calls, wire.ChannelReceiveParams{Contribution: contribution, Message: m})
	return h.err
}

func (h *fakeHost) ChannelPress(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	return wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "ok"}, nil
}

type fakeIdentity struct {
	owner     string
	ownerChat string
	groups    map[string]bool
}

func (f *fakeIdentity) read(context.Context, string) (policy, error) {
	p := policy{Owner: f.owner, Chat: f.ownerChat, Groups: map[string]bool{}, Visitors: f.groups}
	if p.Chat == "" {
		p.Chat = "oc_dm"
	}
	for id, on := range f.groups {
		if on {
			p.Groups[id] = true
		}
	}
	return p, nil
}

func newTestService(h *fakeHost, id *fakeIdentity) *Service {
	return newService(config{
		appID:        testAppID,
		domain:       "https://open.feishu.cn",
		contribution: "feishu",
		platform:     &fakePlatform{bot: testBotOpenID},
		host:         h,
		identity:     id.read, records: newFakeRecords(),
		receiveTimeout: time.Second,
		logf:           func(string, ...any) {},
	})
}

type fakePlatform struct {
	bot string
}

func (f *fakePlatform) Endpoint(context.Context) (larkauth.Endpoint, error) {
	return larkauth.Endpoint{}, nil
}
func (f *fakePlatform) TenantToken(context.Context) (string, int64, error) {
	return "t", 3600, nil
}
func (f *fakePlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: f.bot, AppName: "Test Bot"}, nil
}

func messageEnvelope(body string) []byte {
	return envelope(testAppID, body)
}

func envelope(appID, body string) []byte {
	return []byte(`{"schema":"2.0","header":{"event_id":"e1","event_type":"im.message.receive_v1","app_id":"` + appID +
		`"},"event":` + body + `}`)
}

const ownerDM = `{"sender":{"sender_id":{"open_id":"ou_owner_1"},"sender_type":"user"},"message":{
 "message_id":"om_owner_dm","chat_id":"oc_dm","chat_type":"p2p","message_type":"text",
 "content":"{\"text\":\"hello bot\"}"}}`

const guestGroupMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_guest_1","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 解释一下\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

const guestTopicMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_topic_2","root_id":"om_root_7","parent_id":"om_root_7","thread_id":"ot_topic_3",
 "chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 话题里的问题\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

const groupNoMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_nomen","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"普通聊天\"}"}}`

const wrongApp = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_wrongapp","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 hi\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

const botSender = `{"sender":{"sender_id":{"open_id":"ou_otherbot"},"sender_type":"app"},"message":{
 "message_id":"om_botsender","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 hi\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

const otherDM = `{"sender":{"sender_id":{"open_id":"ou_stranger"},"sender_type":"user"},"message":{
 "message_id":"om_stranger","chat_id":"oc_dm","chat_type":"p2p","message_type":"text",
 "content":"{\"text\":\"hi\"}"}}`

const forwarded = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_forward","chat_id":"oc_group_1","chat_type":"group","message_type":"merge_forward",
 "content":"{\"title\":\"聊天记录\"}"}}`

const postMention = `{"sender":{"sender_id":{"open_id":"ou_guest_9"},"sender_type":"user"},"message":{
 "message_id":"om_post","chat_id":"oc_group_1","chat_type":"group","message_type":"post",
 "content":"{\"zh_cn\":{\"title\":\"标题\",\"content\":[[{\"tag\":\"at\",\"user_id\":\"ou_bot_1\",\"user_name\":\"Bot\"},{\"tag\":\"text\",\"text\":\" 富文本问题\"}]]}}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`

func TestAcceptOwnerDM(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(ownerDM)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(h.calls))
	}
	m := h.calls[0].Message
	if m.Owner == nil || !*m.Owner {
		t.Fatalf("owner must be explicit true, got %v", m.Owner)
	}
	if m.Guest != nil {
		t.Fatal("owner message must not carry guest")
	}
	if m.ChatKind != "direct" || m.ChatID != "oc_dm" || m.ID != "om_owner_dm" {
		t.Fatalf("unexpected message: %+v", m)
	}
	if h.calls[0].Contribution != "feishu" {
		t.Fatalf("contribution %q", h.calls[0].Contribution)
	}
}

func TestGuestGroupCarriesExplicitFalseAndGuest(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(h.calls))
	}
	m := h.calls[0].Message
	if m.Owner == nil {
		t.Fatal("owner pointer must be set")
	}
	if *m.Owner {
		t.Fatal("group colleague message must attest owner=false")
	}
	g := m.Guest
	if g == nil {
		t.Fatal("guest descriptor missing")
	}
	if g.Version != 2 || g.SenderID != "ou_guest_9" || g.ChatID != "oc_group_1" ||
		g.Trigger != "mention" || g.RequestID != "om_guest_1" {
		t.Fatalf("bad guest: %+v", g)
	}
	if m.ChatKind != "group" || m.TopicRoot != "om_guest_1" {
		t.Fatalf("group routing: kind=%q root=%q", m.ChatKind, m.TopicRoot)
	}
	if m.Text == "" || strings.Contains(m.Text, "@_user_1") {
		t.Fatalf("mention placeholder not resolved: %q", m.Text)
	}
}

func TestGuestTopicRouting(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestTopicMention)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.ChatKind != "topic" || m.TopicID != "ot_topic_3" || m.TopicRoot != "om_root_7" {
		t.Fatalf("topic routing: %+v", m)
	}
}

func TestPostRichText(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(postMention)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.Text != "标题\n@Bot 富文本问题" {
		t.Fatalf("text = %q", m.Text)
	}
}

func TestIdentityNegativesAreIgnored(t *testing.T) {
	cases := []struct {
		name string
		app  string
		body string
		id   *fakeIdentity
	}{
		{"no mention in group", testAppID, groupNoMention, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"wrong app", "cli_other", wrongApp, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"bot sender", testAppID, botSender, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"other person DM", testAppID, otherDM, &fakeIdentity{owner: testOwnerOpenID}},
		{"forwarded merge forward", testAppID, forwarded, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}}},
		{"group not enabled", testAppID, guestGroupMention, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"other": true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &fakeHost{}
			s := newTestService(h, tc.id)
			if _, err := s.handlePayload(context.Background(), envelope(tc.app, tc.body)); err != nil {
				t.Fatalf("permanent ignore must ack, got err: %v", err)
			}
			if len(h.calls) != 0 {
				t.Fatalf("host called %d times for %s", len(h.calls), tc.name)
			}
		})
	}
}

func TestOwnerInEnabledGroupIsOwner(t *testing.T) {
	body := `{"sender":{"sender_id":{"open_id":"ou_owner_1"},"sender_type":"user"},"message":{
 "message_id":"om_owner_group","chat_id":"oc_group_1","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 安排\"}",
 "mentions":[{"key":"@_user_1","name":"Bot","id":{"open_id":"ou_bot_1"}}]}}`
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(body)); err != nil {
		t.Fatal(err)
	}
	m := h.calls[0].Message
	if m.Owner == nil || !*m.Owner || m.Guest != nil {
		t.Fatalf("owner group message misclassified: owner=%v guest=%v", m.Owner, m.Guest)
	}
}

func TestHostFailureMeansNoSuccessAck(t *testing.T) {
	h := &fakeHost{err: errors.New("database down")}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	_, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention))
	if err == nil {
		t.Fatal("host failure must surface as handler error so the frame is answered with failure")
	}
}

func TestHostTimeoutBounded(t *testing.T) {
	s := newService(config{
		appID:          testAppID,
		contribution:   "feishu",
		platform:       &fakePlatform{bot: testBotOpenID},
		host:           &blockingHost{},
		identity:       (&fakeIdentity{owner: testOwnerOpenID}).read,
		receiveTimeout: 20 * time.Millisecond,
		logf:           func(string, ...any) {},
	})
	start := time.Now()
	_, err := s.handlePayload(context.Background(), messageEnvelope(ownerDM))
	if err == nil {
		t.Fatal("timeout expected")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("receive budget not bounded: %s", d)
	}
}

type blockingHost struct{}

func (b *blockingHost) ChannelReceive(ctx context.Context, _ string, _ wire.ChannelMessage) error {
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingHost) ChannelPress(context.Context, wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	return wire.ChannelPressResult{}, nil
}

func TestGuestSerializationKeepsOwnerFalse(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	if _, err := s.handlePayload(context.Background(), messageEnvelope(guestGroupMention)); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(h.calls[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"owner":false`) {
		t.Fatalf("owner:false missing from wire JSON: %s", raw)
	}
	if !strings.Contains(string(raw), `"guest":{`) {
		t.Fatalf("guest missing: %s", raw)
	}
}

// oldPeer decodes the message with an old schema that has no guest field at all.
type oldPeer struct {
	Owner *bool `json:"owner"`
}

func pick[T any](t *rapid.T, values ...T) T {
	return values[rapid.IntRange(0, len(values)-1).Draw(t, "pick")]
}

func TestT7OldDecoderStillRejectsGuest(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chat := pick(t, "oc_g1", "oc_g2")
		threaded := rapid.Bool().Draw(t, "threaded")
		sender := pick(t, "ou_a", "ou_b")
		id := rapid.StringMatching(`om_[a-z0-9]+`).Draw(t, "id")
		root := rapid.StringMatching(`om_root_[a-z0-9]+`).Draw(t, "root")

		topicFields := ""
		if threaded {
			topicFields = `"thread_id":"ot_x","root_id":"` + root + `",`
		}
		body := `{"sender":{"sender_id":{"open_id":"` + sender + `"},"sender_type":"user"},"message":{
 "message_id":"` + id + `",` + topicFields + `"chat_id":"` + chat + `","chat_type":"group","message_type":"text",
 "content":"{\"text\":\"@_user_1 q\"}",
 "mentions":[{"key":"@_user_1","id":{"open_id":"ou_bot_1"}}]}}`

		h := &fakeHost{}
		s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{chat: true}})
		if _, err := s.handlePayload(context.Background(), messageEnvelope(body)); err != nil {
			t.Fatal(err)
		}
		if len(h.calls) != 1 {
			t.Fatalf("expected one receive, got %d", len(h.calls))
		}
		raw, _ := json.Marshal(h.calls[0].Message)

		// The old decoder ignores guest but still sees explicit owner:false.
		var old oldPeer
		if err := json.Unmarshal(raw, &old); err != nil {
			t.Fatal(err)
		}
		if old.Owner == nil || *old.Owner {
			t.Fatalf("old decoder must see owner false, got %v (json %s)", old.Owner, raw)
		}
		// The old admission rule refuses anything that is not explicitly owner true.
		if old.Owner != nil && !*old.Owner {
			return // refused: the invariant holds
		}
		t.Fatal("guest message reached owner admission")
	})
}

func TestClassificationProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chatType := pick(t, "p2p", "group")
		sender := pick(t, testOwnerOpenID, "ou_guest", "ou_bot")
		senderType := pick(t, "user", "app")
		mentioned := rapid.Bool().Draw(t, "mentioned")
		enabled := rapid.Bool().Draw(t, "enabled")
		msgType := pick(t, "text", "post", "image", "merge_forward")

		mentions := ""
		if mentioned {
			mentions = `,"mentions":[{"key":"@_u1","name":"Bot","id":{"open_id":"` + testBotOpenID + `"}}]`
		}
		content := `{"text":"hi"}`
		if msgType == "post" {
			content = `{"zh_cn":{"content":[[{"tag":"text","text":"hi"}]]}}`
		}
		body := `{"sender":{"sender_id":{"open_id":"` + sender + `"},"sender_type":"` + senderType + `"},"message":{
 "message_id":"om_p","chat_id":"oc_x","chat_type":"` + chatType + `","message_type":"` + msgType +
			`","content":"` + strings.ReplaceAll(content, `"`, `\"`) + `"` + mentions + `}}`

		h := &fakeHost{}
		id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_x", groups: map[string]bool{"oc_x": enabled}}
		s := newTestService(h, id)
		_, err := s.handlePayload(context.Background(), messageEnvelope(body))
		if err != nil {
			t.Fatal(err)
		}

		human := senderType == "user"
		textual := msgType == "text" || msgType == "post"
		want := human && textual
		if chatType == "p2p" {
			want = want && sender == testOwnerOpenID
		} else {
			want = want && mentioned && enabled
		}
		if (len(h.calls) == 1) != want {
			t.Fatalf("calls=%d want=%v for %s/%s/%s/mention=%v/enabled=%v/type=%s",
				len(h.calls), want, chatType, sender, senderType, mentioned, enabled, msgType)
		}
		if len(h.calls) == 1 {
			m := h.calls[0].Message
			if m.Owner == nil {
				t.Fatal("owner pointer always set")
			}
			if chatType == "group" && sender != testOwnerOpenID {
				if *m.Owner || m.Guest == nil {
					t.Fatal("group guest must be explicit false with guest descriptor")
				}
			}
		}
	})
}

func TestGuestLeadingMentionAndGroupReply(t *testing.T) {
	h := &fakeHost{}
	s := newTestService(h, &fakeIdentity{owner: testOwnerOpenID, groups: map[string]bool{"oc_group_1": true}})
	body := strings.Replace(guestGroupMention, `"message_id":`, `"root_id":"root","message_id":`, 1)
	if _, err := s.handlePayload(t.Context(), messageEnvelope(body)); err != nil {
		t.Fatal(err)
	}
	if len(h.calls) != 1 || h.calls[0].Message.TopicRoot != "root" || strings.HasPrefix(h.calls[0].Message.Text, "@") {
		t.Fatalf("guest routing: %+v", h.calls)
	}
}
