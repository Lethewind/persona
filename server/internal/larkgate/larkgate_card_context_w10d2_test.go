package larkgate

import (
	"context"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestLarkCardContextFromGateHTTP(t *testing.T) {
	var seenMu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		seenMu.Lock()
		seen = append(seen, r.URL.EscapedPath())
		seenMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/v1/conversations/7123456789":
			_, _ = w.Write([]byte(`{"item":{"id":"7123456789","name":"研发发布群"}}`))
		case "/agent/v1/conversations/chat[1]":
			_, _ = w.Write([]byte(`{"item":{"id":"chat[1]","name":"Bracket Chat"}}`))
		case "/agent/v1/messages/7999888777":
			// Real gateway GET /messages/:id schema: flat senderName + textPreview + threadMessageType.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888777","feedId":"7123456789","threadMessageType":"reply","senderName":"李四","textPreview":"发版前再确认一下单测"}}`))
		case "/agent/v1/messages/7999888778":
			// Real gateway GET /messages/:id schema with parts only.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888778","feedId":"7123456789","sender":{"name":"王五"},"parts":[{"kind":"mention","text":"@李四"},{"kind":"text","text":"帮忙看下 PR"}]}}`))
		case "/agent/v1/messages/7999888779":
			// Recalled message: preview must be skipped, chat name still resolved.
			_, _ = w.Write([]byte(`{"item":{"id":"7999888779","feedId":"7123456789","isRecalled":true,"sender":{"name":"赵六"},"textPreview":"已撤回的敏感内容"}}`))
		case "/agent/v1/messages/7888000111":
			// Partial gateway message payload carrying only feedId (e.g. image/card message).
			_, _ = w.Write([]byte(`{"item":{"id":"7888000111","feedId":"7123456789","isMine":false,"localState":"synced"}}`))
		case "/agent/v1/messages/7777000111":
			// Cross-chat message: belongs to a different feedId than route chatID.
			_, _ = w.Write([]byte(`{"item":{"id":"7777000111","feedId":"9999999999","chatName":"Spoofed Group","sender":{"name":"Victim"},"textPreview":"spoofed original"}}`))
		case "/agent/v1/messages/7777000222":
			// Message omits feedId but supplies an unverified chatName.
			_, _ = w.Write([]byte(`{"item":{"id":"7777000222","chatName":"Unverified Name","sender":{"name":"李四"},"textPreview":"hello"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gate := proxiedGate(srv.URL + "/agent/v1")
	gate.Command = "ol"
	gate.Title = "飞书"
	gate.PathPrefix = "agent/v1" // intentionally missing leading slash to verify normalization
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}

	calls := []LarkCall{
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"单测全绿","mentions":[{"userId":"2","name":"李四"}],"clientId":"c1"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888777/replies", Body: `{"text":"已经全绿了"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888778/replies", Body: `{"text":"看完了"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7999888779/replies", Body: `{"text":"收到"}`},
		{Gate: 0, Method: "POST", Path: "/messages/7888000111/replies", Body: `{"text":"收到"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/chat[1]/messages", Body: `{"text":"no double encode"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages/7777000111/replies", Body: `{"text":"cross chat"}`},
		{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages/7777000222/replies", Body: `{"text":"no unverified chatName"}`},
	}
	got := LarkCardContexts(context.Background(), nil, cfg, calls)
	seenMu.Lock()
	gotPaths := append([]string(nil), seen...)
	seenMu.Unlock()
	wantPaths := []string{
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888777",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888778",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7999888779",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/messages/7888000111",
		"/agent/v1/conversations/7123456789",
		"/agent/v1/conversations/chat%5B1%5D",
		"/agent/v1/messages/7777000111",
		"/agent/v1/messages/7777000222",
		"/agent/v1/conversations/7123456789",
	}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Fatalf("gate lookup escaped paths = %v, want %v", gotPaths, wantPaths)
	}
	if !got[0].OK || got[0].Chat != "研发发布群" {
		t.Fatalf("send context = %+v, want Chat=研发发布群", got[0])
	}
	if !got[1].OK || got[1].Chat != "研发发布群" || got[1].ReplySender != "李四" || got[1].ReplyText != "发版前再确认一下单测" || !got[1].InTopic {
		t.Fatalf("textPreview reply context = %+v", got[1])
	}
	if !got[2].OK || got[2].Chat != "研发发布群" || got[2].ReplySender != "王五" || got[2].ReplyText != "@李四 帮忙看下 PR" {
		t.Fatalf("parts reply context = %+v", got[2])
	}
	if !got[3].OK || got[3].Chat != "研发发布群" || got[3].ReplyText != "" {
		t.Fatalf("recalled reply context leaked preview: %+v", got[3])
	}
	if !got[4].OK || got[4].Chat != "研发发布群" {
		t.Fatalf("partial reply context = %+v, want Chat=研发发布群", got[4])
	}
	if !got[5].OK || got[5].Chat != "Bracket Chat" {
		t.Fatalf("bracket ID context = %+v, want Chat=Bracket Chat", got[5])
	}
	if got[6].OK || got[6].Chat != "" || got[6].ReplySender != "" || got[6].ReplyText != "" {
		t.Fatalf("cross-chat reply unexpectedly adopted mismatched message: %+v", got[6])
	}
	if !got[7].OK || got[7].Chat != "研发发布群" {
		t.Fatalf("unverified chatName overwrote route chatID: %+v", got[7])
	}

	s := LarkSummaryWithContext(cfg.Gates, calls[:2], got[:2], i18n.ZhHans)
	for _, want := range []string{
		"以你的身份在飞书上给「研发发布群」发消息",
		"@提及：@李四",
		"单测全绿",
		"以你的身份在飞书上回复「研发发布群」里 李四 的消息（话题回复）",
		"原消息：发版前再确认一下单测",
		"已经全绿了",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "POST /messages/", "clientId"} {
		if strings.Contains(s, unwanted) {
			t.Errorf("summary exposes %q:\n%s", unwanted, s)
		}
	}
}

type w10d2RelayPeer struct {
	mu      sync.Mutex
	relayed []proto.GateRelayParams
}

func (p *w10d2RelayPeer) Call(ctx context.Context, method string, in, out any) error {
	if method != proto.MethodGateRelay {
		return nil
	}
	var req proto.GateRelayParams
	switch v := in.(type) {
	case proto.GateRelayParams:
		req = v
	case *proto.GateRelayParams:
		req = *v
	default:
		return nil
	}
	p.mu.Lock()
	p.relayed = append(p.relayed, req)
	p.mu.Unlock()
	ans := out.(*proto.GateRelayAnswer)
	if req.Method == http.MethodGet && req.Path == "/agent/v1/conversations/7123456789" {
		ans.Status = http.StatusOK
		ans.Body = []byte(`{"item":{"id":"7123456789","name":"Relayed Group"}}`)
		return nil
	}
	ans.Status = http.StatusNotFound
	return nil
}

func TestLarkCardContextFromGateRelay(t *testing.T) {
	peer := &w10d2RelayPeer{}
	gate := proto.CommandGate{
		Command:    "ol",
		Title:      "飞书",
		PathPrefix: "/agent/v1",
		Relay:      true,
		Rules:      exampleRules,
	}
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
	calls := []LarkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hello"}`}}
	got := LarkCardContexts(context.Background(), peer, cfg, calls)[0]
	peer.mu.Lock()
	gotRelayed := append([]proto.GateRelayParams(nil), peer.relayed...)
	peer.mu.Unlock()
	if !got.OK || got.Chat != "Relayed Group" {
		t.Fatalf("relayed context = %+v, relayed=%+v", got, gotRelayed)
	}
	if len(gotRelayed) != 1 || gotRelayed[0].Command != "ol" || gotRelayed[0].Method != http.MethodGet || gotRelayed[0].Path != "/agent/v1/conversations/7123456789" {
		t.Fatalf("unexpected relay params: %+v", gotRelayed)
	}
}

func TestLarkCardContextFailureFallsBack(t *testing.T) {
	cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "missing-lark-cli")}}
	calls := []LarkCall{{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hello"}`}}
	got := LarkCardContexts(context.Background(), nil, cfg, calls)[0]
	if got.OK {
		t.Fatalf("missing CLI unexpectedly produced metadata: %+v", got)
	}
}
