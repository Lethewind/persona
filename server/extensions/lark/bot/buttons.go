package bot

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const cardActionTrigger = "card.action.trigger"

// cardActionEvent is the subset of the Feishu card callback envelope the bot needs.
type cardActionEvent struct {
	Header struct {
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Operator struct {
			OpenID string `json:"open_id"`
		} `json:"operator"`
		Action struct {
			Tag   string         `json:"tag"`
			Value map[string]any `json:"value"`
		} `json:"action"`
		Context struct {
			OpenMessageID string `json:"open_message_id"`
			OpenChatID    string `json:"open_chat_id"`
		} `json:"context"`
	} `json:"event"`
}

// renderCard builds Card JSON 2.0 with the host's actions in the same order. The card only carries the
// token and action id; the plugin decides nothing about the approval.
func renderCard(text string, ask *wire.ChannelAsk) (string, error) {
	elements := []any{
		map[string]any{"tag": "markdown", "content": text},
	}
	if ask != nil && len(ask.Actions) > 0 {
		columns := make([]any, 0, len(ask.Actions))
		for i, a := range ask.Actions {
			style := "default"
			if a.Destructive {
				style = "danger"
			} else if i == 0 {
				style = "primary"
			}
			button := map[string]any{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": a.Title},
				"type": style,
				"behaviors": []any{map[string]any{
					"type": "callback",
					"value": map[string]any{
						"token":  ask.Token,
						"action": a.ID,
					},
				}},
			}
			columns = append(columns, map[string]any{
				"tag": "column", "width": "weighted", "weight": 1, "elements": []any{button},
			})
		}
		elements = append(elements, map[string]any{
			"tag": "column_set", "flex_mode": "none", "horizontal_spacing": "8px", "columns": columns,
		})
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true},
		"body":   map[string]any{"elements": elements},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *Service) handleCardAction(ctx context.Context, payload []byte) ([]byte, error) {
	var ev cardActionEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return toast("error", s.message("invalid_callback")), nil
	}
	if ev.Header.AppID != s.cfg.appID {
		return nil, nil
	}
	operator := ev.Event.Operator.OpenID
	who, err := s.cfg.identity(ctx, ev.Event.Context.OpenMessageID)
	if err != nil {
		return nil, err
	}
	ownerID := who.Owner
	chatID := ev.Event.Context.OpenChatID
	if operator == "" || ownerID == "" || operator != ownerID || chatID == "" {
		// The clicker is not the paired owner, or the card chat is missing: do not report a press.
		return toast("warning", s.message("owner_only")), nil
	}
	if chatID != who.Chat {
		return toast("warning", s.message("chat_not_allowed")), nil
	}

	token := stringValue(ev.Event.Action.Value["token"])
	action := stringValue(ev.Event.Action.Value["action"])
	messageID := ev.Event.Context.OpenMessageID
	if token == "" || action == "" || messageID == "" {
		// Forged or malformed callback: nothing to match against the host's question.
		return toast("error", s.message("invalid_callback")), nil
	}

	key := messageID + "\x00" + token + "\x00" + action
	confirmed := s.confirmArmed(key)

	res, err := s.press(ctx, wire.ChannelPressParams{
		Contribution: s.cfg.contribution,
		MessageID:    wire.ChannelMessageID(messageID),
		Token:        token,
		Action:       action,
		Owner:        true,
		Confirmed:    confirmed,
	})
	if err != nil {
		// A failed or timed-out press may already have counted. Ack normally so the platform does not
		// redeliver the same click; tell the owner to check the App.
		return toast("warning", s.message("press_check_app")), nil
	}

	text := strings.TrimSpace(res.Text)
	if text == "" {
		text = s.message("press_failed")
	}
	switch res.Status {
	case wire.ChannelPressStatusConfirm:
		s.armConfirm(key)
		return toast("info", text), nil
	case wire.ChannelPressStatusAnswered, wire.ChannelPressStatusProcessing:
		s.clearConfirm(key)
		return toast("success", text), nil
	case wire.ChannelPressStatusOver:
		s.clearConfirm(key)
		if strings.TrimSpace(res.Text) == "" {
			text = s.message("card_ended")
		}
		return s.overResponse(ctx, messageID, text), nil
	case wire.ChannelPressStatusRefused:
		// Keep the armed confirmation and the buttons; the host says this press did not count.
		return toast("warning", text), nil
	default:
		return toast("info", text), nil
	}
}

// press bounds the host call like receive, so a stuck host cannot hold the event loop or block later messages.
func (s *Service) press(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	withTimeout, cancel := context.WithTimeout(ctx, s.cfg.pressTimeout)
	defer cancel()
	done := make(chan wire.ChannelPressResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := s.cfg.host.ChannelPress(withTimeout, p)
		if err != nil {
			errCh <- err
			return
		}
		done <- res
	}()
	select {
	case res := <-done:
		return res, nil
	case err := <-errCh:
		return wire.ChannelPressResult{}, err
	case <-withTimeout.Done():
		return wire.ChannelPressResult{}, withTimeout.Err()
	}
}

func (s *Service) armConfirm(key string) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	s.confirm[key] = struct{}{}
}

func (s *Service) confirmArmed(key string) bool {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	_, ok := s.confirm[key]
	return ok
}

func (s *Service) clearConfirm(key string) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	delete(s.confirm, key)
}

func stringValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func toast(kind, content string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"toast": map[string]string{"type": kind, "content": content},
	})
	return raw
}

// overResponse answers an "over" press: the button-free card keeps the stored
// question under the ending, in the same "ending\n\nbody" shape the hub sends
// with channel.edit. Without a stored body (old receipt, read failure/timeout)
// it answers with the toast only and never replaces the card. The receipt is
// only read here: a press can arrive while send is still persisting the
// attachments that follow the card, and Feishu may deliver a press again.
func (s *Service) overResponse(ctx context.Context, messageID, ending string) []byte {
	body := s.cardTextForMessage(ctx, messageID)
	if body == "" {
		return toast("info", ending)
	}
	card, err := renderCard(ending+"\n\n"+body, nil)
	if err != nil {
		return toast("info", ending)
	}
	return toastWithCard("info", ending, card)
}

// toastWithCard answers a card callback with both a toast and the replacement
// card (CardPayload "raw"), mirroring the built-in botcard.CardResponse encoding.
func toastWithCard(kind, content, cardJSON string) []byte {
	resp := map[string]any{"toast": map[string]string{"type": kind, "content": content}}
	if cardJSON != "" {
		resp["card"] = map[string]any{"type": "raw", "data": json.RawMessage(cardJSON)}
	}
	raw, _ := json.Marshal(resp)
	return raw
}
