package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
)

type fakeFallbackCall struct {
	method  string
	path    string
	msgType string
	content string
	uuid    string
}

type fakeFallbackAPI struct {
	srv     *httptest.Server
	mu      sync.Mutex
	calls   []fakeFallbackCall
	handler func(c fakeFallbackCall) (code int, msg string)
}

func newFakeFallbackAPI(t *testing.T, handler func(c fakeFallbackCall) (int, string)) *fakeFallbackAPI {
	t.Helper()
	f := &fakeFallbackAPI{handler: handler}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal") {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			return
		}
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		call := fakeFallbackCall{
			method: r.Method,
			path:   r.URL.Path,
		}
		if v, ok := in["msg_type"].(string); ok {
			call.msgType = v
		}
		if v, ok := in["content"].(string); ok {
			call.content = v
		}
		if v, ok := in["uuid"].(string); ok {
			call.uuid = v
		}
		f.mu.Lock()
		f.calls = append(f.calls, call)
		f.mu.Unlock()

		code, msg := f.handler(call)
		if code != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_ok"}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFallbackAPI) snapshot() []fakeFallbackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeFallbackCall{}, f.calls...)
}

func cardWithOpenURL() string {
	return botcard.NewCard("Verify", botcard.Blue, "Verify").
		Markdown("Open https://auth.example.com/v3/signin/continue?plt=abc&continue=https://app.example.com/cb&authuser").
		Link("Open Verify", "https://auth.example.com/v3/signin/continue?plt=abc&continue=https://app.example.com/cb&authuser").
		JSON()
}

// When a card with open_url buttons is rejected with 230001/99992402, botPostJSONKeyedOpt strips the open_url buttons
// and retries as a card first before falling back to rich text.
func TestBotPostStripsLinkButtonsBeforeFallingBackToPost(t *testing.T) {
	needsLarkModule(t)
	for _, code := range []int{230001, 99992402} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := newFakeFallbackAPI(t, func(c fakeFallbackCall) (int, string) {
				if c.msgType == botcard.TypeInteractive && strings.Contains(c.content, `"open_url"`) {
					return code, "Your request contains an invalid request parameter."
				}
				return 0, ""
			})
			h := newTestManager(t)
			api := botport.New("cli", "sec", f.srv.URL)
			id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", cardWithOpenURL(), "fallback body", "", false, false)
			if err != nil || id != "om_ok" {
				t.Fatalf("code %d: id=%q err=%v", code, id, err)
			}
			calls := f.snapshot()
			if len(calls) != 2 {
				t.Fatalf("code %d: calls = %d, want 2 (card with link, then stripped card): %+v", code, len(calls), calls)
			}
			if calls[0].msgType != botcard.TypeInteractive || calls[1].msgType != botcard.TypeInteractive {
				t.Fatalf("code %d: msgTypes = [%s, %s], want interactive then interactive", code, calls[0].msgType, calls[1].msgType)
			}
			if strings.Contains(calls[1].content, `"open_url"`) || !strings.Contains(calls[1].content, "auth.example.com") {
				t.Fatalf("code %d: stripped card invalid: %s", code, calls[1].content)
			}
			if calls[0].uuid == calls[1].uuid {
				t.Fatalf("code %d: stripped retry reused original uuid %q", code, calls[0].uuid)
			}
		})
	}
}

// When both the original card and the link-stripped card are rejected (e.g. 99992402), botPostJSONKeyedOpt degrades to
// PostMarkdown rich text; if PostMarkdown is also rejected with 230001/99992402, it degrades to plain text.
func TestBotPostDegradesToRichTextAndThenPlainText(t *testing.T) {
	needsLarkModule(t)

	t.Run("card -> stripped card -> rich text succeeds", func(t *testing.T) {
		f := newFakeFallbackAPI(t, func(c fakeFallbackCall) (int, string) {
			if c.msgType == botcard.TypeInteractive {
				return 99992402, "field validation failed"
			}
			return 0, ""
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", cardWithOpenURL(), "fallback markdown body", "ans-key", false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (card, stripped card, post): %+v", len(calls), calls)
		}
		if calls[2].msgType != botcard.TypePost || !strings.Contains(calls[2].content, "fallback markdown body") {
			t.Fatalf("third call not PostMarkdown: %+v", calls[2])
		}
		if calls[0].uuid != "k:ans-key:c" || calls[1].uuid != "k:ans-key:s" || calls[2].uuid != "k:ans-key:f" {
			t.Fatalf("uuids = [%s, %s, %s]", calls[0].uuid, calls[1].uuid, calls[2].uuid)
		}
	})

	t.Run("card -> stripped card -> rich text rejected -> plain text succeeds", func(t *testing.T) {
		f := newFakeFallbackAPI(t, func(c fakeFallbackCall) (int, string) {
			switch c.msgType {
			case botcard.TypeInteractive:
				return 230001, "Your request contains an invalid request parameter."
			case botcard.TypePost:
				return 99992402, "field validation failed"
			default:
				return 0, ""
			}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", cardWithOpenURL(), "plain text body", "ans-key2", false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 4 {
			t.Fatalf("calls = %d, want 4 (card, stripped card, post, text): %+v", len(calls), calls)
		}
		if calls[3].msgType != botcard.TypeText || !strings.Contains(calls[3].content, "plain text body") {
			t.Fatalf("fourth call not plain text: %+v", calls[3])
		}
		if calls[3].uuid != "k:ans-key2:t" {
			t.Fatalf("plain text uuid = %q, want k:ans-key2:t", calls[3].uuid)
		}
	})
}

// Non-content errors (not in chat 230002, rate limit 230020/230429/99991400, recalled 230011 with noDetour) must NOT
// trigger link stripping or rich-text fallback.
func TestBotPostDoesNotFallbackOnNonContentErrors(t *testing.T) {
	needsLarkModule(t)
	for _, tc := range []struct {
		name string
		code int
		msg  string
	}{
		{"not in chat", 230002, "Bot/User can NOT be out of the chat"},
		{"recalled", 230011, "message recalled"},
		{"deleted", 230110, "message deleted"},
		{"chat rate limit", 230020, "frequency limit"},
		{"op rate limit", 230429, "operation frequency limit"},
		{"app rate limit", 99991400, "app rate limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Skip client-level retries for rate limits by using a canceled-after-first-call server or noDetour.
			if tc.code == 230020 || tc.code == 99991400 {
				// Those codes are retried inside feishubot.Client on POST; verify directly at CardRejected level and
				// check 230429/230002/230011/230110 end-to-end without waiting on client backoff.
				if botcard.CardRejected(&botcard.APIError{Op: "reply", Code: tc.code, Msg: tc.msg}) {
					t.Fatalf("CardRejected(%d) = true, want false", tc.code)
				}
				return
			}
			f := newFakeFallbackAPI(t, func(fakeFallbackCall) (int, string) {
				return tc.code, tc.msg
			})
			h := newTestManager(t)
			api := botport.New("cli", "sec", f.srv.URL)
			if _, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", cardWithOpenURL(), "fallback", "", false, true); err == nil {
				t.Fatalf("expected error for code %d", tc.code)
			}
			calls := f.snapshot()
			if len(calls) != 1 {
				t.Fatalf("code %d triggered %d calls, want 1 (no fallback): %+v", tc.code, len(calls), calls)
			}
		})
	}
}

// FeishuUpdateCard strips open_url link buttons and retries once when Feishu rejects the card with 230001/99992402,
// while leaving non-content errors untouched.
func TestFeishuUpdateCardStripsLinkButtonsOnRejection(t *testing.T) {
	needsLarkModule(t)

	t.Run("retries stripped card on 230001 and succeeds", func(t *testing.T) {
		f := newFakeFallbackAPI(t, func(c fakeFallbackCall) (int, string) {
			if strings.Contains(c.content, `"open_url"`) {
				return 230001, "Your request contains an invalid request parameter."
			}
			return 0, ""
		})
		h := newTestManager(t)
		h.bots.mu.Lock()
		h.bots.loaded = true
		h.bots.api = botport.New("cli", "sec", f.srv.URL)
		h.bots.set.Enabled = true
		h.bots.set.Owner = &BotOwner{OpenID: "ou_1", ChatID: "oc_dm"}
		h.bots.mu.Unlock()

		params, _ := json.Marshal(map[string]any{"message_id": "om_prog", "card": cardWithOpenURL()})
		if _, err := h.feishuCall(context.Background(), assistantwire.FeishuUpdateCard, params); err != nil {
			t.Fatalf("FeishuUpdateCard err = %v, want nil after stripping link buttons", err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("PATCH calls = %d, want 2: %+v", len(calls), calls)
		}
		if strings.Contains(calls[1].content, `"open_url"`) || !strings.Contains(calls[1].content, "auth.example.com") {
			t.Fatalf("second PATCH did not strip open_url properly: %s", calls[1].content)
		}
	})

	t.Run("does not retry non-interactive target error", func(t *testing.T) {
		f := newFakeFallbackAPI(t, func(fakeFallbackCall) (int, string) {
			return 230001, "Only interactive messages can be updated"
		})
		h := newTestManager(t)
		h.bots.mu.Lock()
		h.bots.loaded = true
		h.bots.api = botport.New("cli", "sec", f.srv.URL)
		h.bots.set.Enabled = true
		h.bots.set.Owner = &BotOwner{OpenID: "ou_1", ChatID: "oc_dm"}
		h.bots.mu.Unlock()

		params, _ := json.Marshal(map[string]any{"message_id": "om_text", "card": cardWithOpenURL()})
		if _, err := h.feishuCall(context.Background(), assistantwire.FeishuUpdateCard, params); err == nil {
			t.Fatal("expected error for non-interactive target")
		}
		if calls := f.snapshot(); len(calls) != 1 {
			t.Fatalf("PATCH calls = %d, want 1 (no retry on non-interactive message)", len(calls))
		}
	})
}
