package botlink_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

type attendanceMeeting struct{ botport.MeetingService }

func liveCard(mode string) *botcard.Card {
	return botcard.BuildMeetingCard(i18n.En, larkmeetingwire.MeetingCard{
		State: larkmeetingwire.MeetingCardRecording, RecordingID: "rec", CanSpeak: true,
		Attendance: larkmeetingwire.MeetingCardAttendance(mode),
	})
}

func (attendanceMeeting) SetAttendance(_ context.Context, _ string, mode string) (*botcard.CardResponse, error) {
	return &botcard.CardResponse{Card: liveCard(mode).Raw()}, nil
}

// Echo the actual button value, including whatever the sender put on it.
func button(t *testing.T, body, key, want string) map[string]any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(body))
	for {
		token, err := d.Token()
		if err != nil {
			t.Fatalf("missing %s=%s in %s", key, want, body)
		}
		if token == "value" {
			var v map[string]any
			if d.Decode(&v) == nil && v[key] == want {
				return v
			}
		}
	}
}

func TestNativeButtonsAfterHandback(t *testing.T) {
	ctx := botcard.WithOfficialConnection(t.Context())
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, func(opts *extmgr.Options) {
		opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method == assistantwire.MethodFeishuAction {
				return json.Marshal(botcard.CardResponse{Card: liveCard("listener").Raw()})
			}
			return nil, nil
		}
	})
	w.connected(1)
	feishu.mu.Lock()
	host := feishu.host
	feishu.mu.Unlock()
	send := func() map[string]any {
		client, owner, _, _, _ := host.BotClient()
		body := host.DecorateOwnerCard(ctx, liveCard("listener").JSON())
		if _, _, err := client.SendUser(ctx, owner, botcard.TypeInteractive, body, "meeting"); err != nil {
			t.Fatal(err)
		}
		return button(t, client.(*platformClient).card.Load().(string), "to", "participant")
	}
	old := send()
	for _, to := range []capabilitywire.Owner{capabilitywire.OwnerExtension, capabilitywire.OwnerBuiltin} {
		if err := w.manager.SwitchBot(ctx, to); err != nil {
			t.Fatal(err)
		}
	}
	w.connected(1)
	feishu.mu.Lock()
	handler := feishu.conns[len(feishu.conns)-1].handler
	feishu.mu.Unlock()
	press := func(v map[string]any) string {
		var action botcard.CardAction
		action.Operator.OpenID, action.Context.ChatID, action.Context.MessageID = "ou_owner", "oc_owner", "om_sent"
		action.Action.Value = v
		payload, _ := json.Marshal(map[string]any{"schema": "2.0", "header": map[string]string{"event_type": botcard.EventCardAction, "app_id": "cli_old"}, "event": action})
		out, err := handler(ctx, payload)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(out)
		return string(body)
	}
	if got := press(old); !strings.Contains(got, `"type":"error"`) {
		t.Fatalf("old meeting action was accepted: %s", got)
	}
	client, _, _, _, _ := host.BotClient()
	sent := client.(*platformClient)
	const path = "/api/v1/bots/feishu/todo-confirmations"
	code, rec := w.http("POST", path, assistantwire.SourceTodoRequest{Source: "example", SourceKey: "msg", Title: "Follow up"})
	if code != 200 {
		t.Fatal(code, rec)
	}
	press(button(t, sent.card.Load().(string), "choice", "reject"))
	if _, got := w.http("GET", path+"/"+rec["id"].(string), nil); got["state"] != "rejected" {
		t.Errorf("to-do button left the request %v", got)
	}
	replacement := press(send())
	if !strings.Contains(replacement, `"to":"listener"`) {
		t.Errorf("live meeting action failed: %s", replacement)
	} else if out := press(button(t, replacement, "to", "listener")); !strings.Contains(out, `"to":"participant"`) {
		t.Errorf("replaced meeting action failed: %s", out)
	}
	card := botcard.NewCard("Tasks", "blue", "Tasks").Buttons(botcard.Btn("Refresh", botcard.Default, map[string]any{"a": "refresh"}))
	if err := w.call(assistantwire.FeishuPost, map[string]any{"card": card.JSON()}); err != nil {
		t.Fatal(err)
	}
	replacement = press(button(t, sent.card.Load().(string), "a", "refresh"))
	if got := press(button(t, replacement, "to", "participant")); !strings.Contains(got, `"to":"listener"`) {
		t.Fatalf("assistant replacement action failed: %s", got)
	}
}
