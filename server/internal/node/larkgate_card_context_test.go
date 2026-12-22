//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCardContextGateSafetyBoundaries(t *testing.T) {
	t.Run("does not follow redirects or leak credentials", func(t *testing.T) {
		var leakedAuth atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leakedAuth.Store(true)
			}
			_, _ = w.Write([]byte(`{"item":{"name":"Redirected"}}`))
		}))
		defer target.Close()

		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer front.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(front.URL)}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("redirect unexpectedly succeeded: %+v", got)
		}
		if leakedAuth.Load() {
			t.Fatal("redirect leaked Authorization header to another host")
		}
	})

	t.Run("respects explicit deny rule on metadata GET", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"Secret"}}`))
		}))
		defer srv.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(srv.URL, proto.LarkRule{
			Method: "GET", Path: "/conversations/*", Action: "deny",
		})}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK || hit.Load() != 0 {
			t.Fatalf("denied GET was still executed: got=%+v hits=%d", got, hit.Load())
		}
	})

	t.Run("respects confirm rule and unallowed GET rules", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"NeedsConfirm"}}`))
		}))
		defer srv.Close()

		confirmGate := proxiedGate(srv.URL, proto.LarkRule{Method: "GET", Path: "/conversations/*", Action: "confirm"})
		noRulesGate := proxiedGate(srv.URL)
		noRulesGate.Rules = nil
		for _, g := range []proto.CommandGate{confirmGate, noRulesGate} {
			got := (&Node{}).larkCardContexts(context.Background(), proto.AssistantLark{Gates: []proto.CommandGate{g}}, []larkCall{{
				Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
			}})[0]
			if got.OK || hit.Load() != 0 {
				t.Fatalf("unallowed/confirm GET was executed: got=%+v hits=%d", got, hit.Load())
			}
		}
	})

	t.Run("fails open quickly on hanging gate server", func(t *testing.T) {
		origTimeout := larkCardContextTimeout
		larkCardContextTimeout = 80 * time.Millisecond
		t.Cleanup(func() { larkCardContextTimeout = origTimeout })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		gate := proxiedGate(srv.URL)
		gate.Title = "飞书"
		cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
		calls := []larkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"still readable"}`}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, calls)
		if got[0].OK {
			t.Fatalf("timed out server returned OK: %+v", got[0])
		}
		s := larkSummaryWithContext(cfg.Gates, calls, got, i18n.En)
		if !strings.Contains(s, "Send a message to “7123456789” on Lark as you") || !strings.Contains(s, "still readable") || strings.Contains(s, "POST /conversations/") {
			t.Fatalf("timeout fallback was not clean: %q", s)
		}
	})

	t.Run("numeric gateway ID does not spawn lark-cli", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "invoked")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ntouch " + shellQuote(marker) + "\nexit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: -1, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unexpected context: %+v", got)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("lark-cli was invoked for numeric gateway ID")
		}
	})

	t.Run("rejects unsafe chat_id returned by lark-cli before second lookup", func(t *testing.T) {
		origTimeout := larkCardContextTimeout
		larkCardContextTimeout = 10 * time.Second
		t.Cleanup(func() { larkCardContextTimeout = origTimeout })

		dir := t.TempDir()
		secondHit := filepath.Join(dir, "second_hit")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ncase \"$*\" in\n" +
			`  *"/messages/om_1"*) printf '%s\n' '{"items":[{"message_id":"om_1","chat_id":"../secret/chat","body":{"content":"{\"text\":\"hi\"}"}}]}' ;;` + "\n" +
			"  *\"/chats/\"*) touch " + shellQuote(secondHit) + "; exit 1 ;;\n" +
			"  *) exit 1 ;;\n" +
			"esac\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{{
			Gate: -1, Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"ok"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unsafe CLI chat_id unexpectedly succeeded: %+v", got)
		}
		if _, err := os.Stat(secondHit); err == nil {
			t.Fatal("lark-cli performed chat lookup with unsafe traversal chat_id")
		}
	})
}

func TestLarkCardContextFromReadOnlyCLI(t *testing.T) {
	// Running fresh shell scripts in t.TempDir() under -race can exceed the default 1.5s production budget.
	origTimeout := larkCardContextTimeout
	larkCardContextTimeout = 10 * time.Second
	t.Cleanup(func() { larkCardContextTimeout = origTimeout })

	const (
		chatData    = `{"chat_id":"oc_1","name":"Release Room","chat_mode":"group"}`
		replyItem   = `{"message_id":"om_1","chat_id":"oc_1","thread_id":"omt_1","deleted":false,"msg_type":"text","sender":{"id":"ou_1","id_type":"open_id","sender_type":"user","tenant_key":"example"},"body":{"content":"{\"text\":\"Can we ship on Friday?\"}"}}`
		otherItem   = `{"message_id":"om_2","chat_id":"oc_1","body":{"content":"{\"text\":\"Another message\"}"}}`
		deletedItem = `{"message_id":"om_1","chat_id":"oc_1","deleted":true,"body":{"content":"{\"text\":\"Deleted message\"}"}}`
		replyData   = `{"items":[` + otherItem + `,` + replyItem + `]}`
	)
	envelope := func(data string) string {
		return `{"ok":true,"identity":"user","_notice":{},"data":` + data + `}`
	}
	reply := larkCall{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"yes"}`}
	send := larkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hello"}`}
	wantReply := larkCardContext{OK: true, Chat: "Release Room", ReplyText: "Can we ship on Friday?", InTopic: true}
	for _, tt := range []struct {
		name     string
		call     larkCall
		messages string
		chat     string
		want     larkCardContext
	}{
		{"reply", reply, envelope(replyData), envelope(chatData), wantReply},
		{"send", send, "", envelope(chatData), larkCardContext{OK: true, Chat: "Release Room"}},
		{"different message", reply, envelope(`{"items":[` + otherItem + `]}`), envelope(chatData), larkCardContext{}},
		{"deleted message", reply, envelope(`{"items":[` + deletedItem + `]}`), envelope(chatData), larkCardContext{}},
		{"bare output", reply, replyData, chatData, wantReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "lark-cli")
			script := `#!/bin/sh
case " $* " in *" --as user "*) ;; *) exit 1 ;; esac
case "$*" in
  *"/chats/oc_1"*) printf '%s\n' ` + shellQuote(tt.chat) + ` ;;
  *"/messages/om_1"*) printf '%s\n' ` + shellQuote(tt.messages) + ` ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
			got := (&Node{}).larkCardContexts(context.Background(), cfg, []larkCall{tt.call})[0]
			if got != tt.want {
				t.Fatalf("context = %+v, want %+v", got, tt.want)
			}
			if tt.want.ReplyText != "" {
				summary, ok := larkgate.LarkMessageSummary(nil, tt.call, got, i18n.En)
				if !ok || !strings.Contains(summary, "Reply in “Release Room”") || !strings.Contains(summary, wantReply.ReplyText) {
					t.Fatalf("summary: %q", summary)
				}
			}
		})
	}
}

func TestLarkCheckProducesCleanGatewayCardSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/v1/conversations/7123456789":
			_, _ = w.Write([]byte(`{"item":{"id":"7123456789","name":"架构讨论群"}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	gate := proxiedGate(srv.URL + "/agent/v1")
	gate.Command = "ol"
	gate.Title = "飞书"
	gate.PathPrefix = "/agent/v1"

	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
	fh.mu.Unlock()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now().Add(time.Hour))
	t.Cleanup(func() { n.gates().close() })

	// 1) Resolved chat via gate HTTP
	cmdResolved := `ol POST /conversations/7123456789/messages '{"text":"CI 已通过","mentions":[{"userId":"42","name":"王五"}],"clientId":"11111111-1111-4111-8111-111111111111","expectedSenderId":"100001"}'`
	_, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), cmdResolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	// 2) Unresolved chat (500 from gate) still produces clean summary
	cmdUnresolved := `ol POST /conversations/9988776655/messages '{"text":"稍后同步","clientId":"22222222-2222-4222-8222-222222222222"}'`
	_, _, err = n.larkCheck(context.Background(), "s1", t.TempDir(), cmdUnresolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	cards := fh.interactions()
	if len(cards) != 2 {
		t.Fatalf("got %d cards, want 2", len(cards))
	}
	for _, want := range []string{"以你的身份在飞书上给「架构讨论群」发消息", "@提及：@王五", "CI 已通过"} {
		if !strings.Contains(cards[0].Summary, want) {
			t.Errorf("resolved card lacks %q:\n%s", want, cards[0].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId", "expectedSenderId", "userId"} {
		if strings.Contains(cards[0].Summary, unwanted) {
			t.Errorf("resolved card exposes %q:\n%s", unwanted, cards[0].Summary)
		}
	}
	for _, want := range []string{"以你的身份在飞书上给「9988776655」发消息", "稍后同步"} {
		if !strings.Contains(cards[1].Summary, want) {
			t.Errorf("unresolved card lacks %q:\n%s", want, cards[1].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId"} {
		if strings.Contains(cards[1].Summary, unwanted) {
			t.Errorf("unresolved card exposes %q:\n%s", unwanted, cards[1].Summary)
		}
	}
}
