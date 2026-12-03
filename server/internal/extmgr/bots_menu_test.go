package extmgr

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// botMenuEvent is a press on the bot's menu (application.bot.menu_v6) by from.
func botMenuEvent(from, key string) []byte { return botMenuEventID(from, key, "ev_menu_"+from+"_"+key) }

// botMenuEventID is botMenuEvent with the event's id (a press Feishu delivers again keeps it). Its shape is the one
// Lark documents for the event (https://open.feishu.cn/document/client-docs/bot-v3/events/menu).
func botMenuEventID(from, key, id string) []byte {
	b, _ := json.Marshal(map[string]any{"schema": "2.0",
		"header": map[string]any{"event_id": id, "event_type": "application.bot.menu_v6", "create_time": "1795138200000",
			"token": "", "app_id": "cli_test", "tenant_key": "tk_test"},
		"event": map[string]any{
			"operator": map[string]any{"operator_name": "Owner",
				"operator_id": map[string]any{"union_id": "on_" + from, "user_id": "u_" + from, "open_id": from}},
			"event_key": key, "timestamp": 1795138200}})
	return b
}

// A press the assistant did not take is told to the owner, as a message is, in the private chat (the event names no
// chat), and let go of: Feishu delivering it again hands it over then.
func TestBotMenuNotHandedIsToldAndLetGo(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	var mu sync.Mutex
	refuse := true
	w.a.on(assistantwire.MethodFeishuMenu, func(json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if refuse {
			return nil, &rpc.Error{Code: "fixture_refused", Message: "the assistant broke"}
		}
		return map[string]any{}, nil
	})
	w.send(t, botMenuEventID("ou_me", "today", "ev_lost"))
	w.api.find(t, "POST /open-apis/im/v1/messages", `"receive_id":"ou_me"`, "the assistant broke")
	mu.Lock()
	refuse = false
	mu.Unlock()
	w.send(t, botMenuEventID("ou_me", "today", "ev_lost"))
	eventually(t, 5*time.Second, "the press handed over again", func() bool { return len(w.a.got(assistantwire.MethodFeishuMenu)) >= 2 })
}

// The bot's menu: the owner's press goes to the assistant as its key (feishu.menu), anyone else's nowhere, and an
// empty key is nothing.
func TestBotMenuIsTheOwnersAlone(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	w.a.on(assistantwire.MethodFeishuMenu, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	got := func() []string {
		var keys []string
		for _, raw := range w.a.got(assistantwire.MethodFeishuMenu) {
			var m assistantwire.FeishuMenu
			_ = json.Unmarshal(raw, &m)
			keys = append(keys, m.Key)
		}
		return keys
	}
	w.send(t, botMenuEvent("ou_stranger", "home"))
	w.send(t, botMenuEvent("ou_me", ""))
	w.send(t, botMenuEvent("ou_me", "tasks"))
	w.send(t, botMenuEvent("ou_stranger", "today"))
	w.send(t, botMenuEvent("ou_me", "help"))
	eventually(t, 5*time.Second, "the owner's presses handed", func() bool { return len(got()) >= 2 })
	if keys := got(); strings.Join(keys, ",") != "tasks,help" {
		t.Fatalf("handed %q, want only the owner's tasks and help", keys)
	}
}

// A press Feishu delivers again (its acknowledgement lost) is the same event: it goes to the assistant once, with its id,
// which the assistant claims too (a handover cut off and made again).
func TestBotMenuRedeliveryRunsOnce(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	w.a.on(assistantwire.MethodFeishuMenu, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	w.send(t, botMenuEventID("ou_me", "today", "ev_1"))
	w.send(t, botMenuEventID("ou_me", "today", "ev_1"))
	w.send(t, botMenuEventID("ou_me", "today", "ev_2"))
	w.send(t, botMenuEventID("ou_me", "today", "ev_1"))
	w.send(t, botMenuEventID("ou_me", "help", "ev_3"))
	eventually(t, 5*time.Second, "the presses handed", func() bool { return len(w.a.got(assistantwire.MethodFeishuMenu)) >= 3 })
	var ids []string
	for _, raw := range w.a.got(assistantwire.MethodFeishuMenu) {
		var m assistantwire.FeishuMenu
		_ = json.Unmarshal(raw, &m)
		ids = append(ids, string(m.EventID))
	}
	if strings.Join(ids, ",") != "ev_1,ev_2,ev_3" {
		t.Fatalf("handed %q, want each press once with its id", ids)
	}
}

// A press takes its place in the chat's line as it comes, as a message does: the owner's message right after it is
// handed over after it, so a /new pressed and a message sent at once never reach the assistant the other way round.
func TestBotMenuIsHandedInLineWithMessages(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	menuEntered := make(chan struct{})
	releaseMenu := make(chan struct{})
	w.a.on(assistantwire.MethodFeishuMenu, func(json.RawMessage) (any, error) {
		close(menuEntered)
		<-releaseMenu // hold the menu handover until the follow-up message is queued behind it
		note("menu")
		return map[string]any{}, nil
	})
	w.a.on(assistantwire.MethodFeishuMessage, func(json.RawMessage) (any, error) {
		note("message")
		return map[string]any{}, nil
	})
	w.send(t, botMenuEventID("ou_me", "new", "ev_new"))
	select {
	case <-menuEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for menu handover to start")
	}
	w.send(t, botMessageEvent("om_after_menu", "ou_me", "text", textContent("check the logs"), nil))
	mu.Lock()
	early := len(order)
	mu.Unlock()
	close(releaseMenu)
	eventually(t, 5*time.Second, "both handed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 2
	})
	if early != 0 || strings.Join(order, ",") != "menu,message" {
		t.Fatalf("early=%d handed=%v, want the press first", early, order)
	}
}

// If the bot is turned off while a menu press is waiting behind an earlier message in the line, botMenu drops it once
// it wakes up (api == nil) instead of handing the command to the assistant after shutdown.
func TestBotMenuDroppedWhenBotDisabledWhileQueued(t *testing.T) {
	w := newBotWorld(t)
	w.pair(t)
	msgEntered := make(chan struct{})
	releaseMsg := make(chan struct{})
	w.a.on(assistantwire.MethodFeishuMessage, func(json.RawMessage) (any, error) {
		close(msgEntered)
		<-releaseMsg
		return map[string]any{}, nil
	})
	w.a.on(assistantwire.MethodFeishuMenu, func(json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})

	w.send(t, botMessageEvent("om_hold", "ou_me", "text", textContent("hold the line"), nil))
	select {
	case <-msgEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first message handover to start")
	}

	w.send(t, botMenuEventID("ou_me", "new", "ev_after_disable"))
	w.h.bots.mu.Lock()
	menuDone := w.h.bots.line
	w.h.bots.mu.Unlock()

	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", `{"enabled":false}`); code != 200 {
		t.Fatalf("disable bot: %d %v", code, out)
	}
	if api, set := w.h.botAPI(); api != nil || set.Owner == nil {
		t.Fatalf("expected bot disabled with owner still paired, got api=%v owner=%v", api, set.Owner)
	}

	close(releaseMsg)
	select {
	case <-menuDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for queued menu press to exit")
	}

	if got := w.a.got(assistantwire.MethodFeishuMenu); len(got) != 0 {
		t.Fatalf("expected disabled bot to drop queued menu press, handed %d", len(got))
	}
}
