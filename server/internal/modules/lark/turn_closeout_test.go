package lark

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// When piece 1 fails both updating the progress card and posting as a new card, the progress card must be closed out
// into a clean end card (no Stop button, folded tool steps preserved, end status + see-in-app note), while still
// sending the missing_pieces note and marking the run done.
func TestFeishuAnswerClosesProgressCardWhenPieceOneFails(t *testing.T) {
	for _, tc := range []struct {
		name       string
		lang       string
		end        channel.End
		wantHeader string
	}{
		{"zh_done", string(i18n.ZhHans), channel.EndDone, ""},
		{"en_done", string(i18n.En), channel.EndDone, ""},
		{"ja_done", string(i18n.Ja), channel.EndDone, ""},
		{"zh_error", string(i18n.ZhHans), channel.EndError, i18n.T(i18n.ZhHans, "assistant-feishu.end_error")},
		{"en_stopped", string(i18n.En), channel.EndStopped, i18n.T(i18n.En, "assistant-feishu.end_stopped")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := feishuHub("ou_a", time.Unix(100, 0))
			s := newTestService(t, f)
			s.lang = tc.lang

			var updatedCards []string
			f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
				var p struct {
					MessageID string `json:"message_id"`
					Card      string `json:"card"`
				}
				_ = json.Unmarshal(raw, &p)
				// Reject only the answer card carrying the synthetic answer text; accept the clean closeout card.
				if strings.Contains(p.Card, "Synthetic answer with rejected link") {
					return nil, errors.New("feishu update card: 230001 invalid request parameter")
				}
				updatedCards = append(updatedCards, p.Card)
				return map[string]any{}, nil
			})
			f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
				return nil, errors.New("feishu reply: 99992402 field validation failed")
			})

			r := &channel.Run{
				ID:        "run_closeout",
				Channel:   channel.Feishu,
				Label:     "Persona",
				MachineID: "m1",
				SessionID: "s1",
				ReplyTo:   "om_user_1",
				Ext:       map[string]string{"card": "om_prog_1", "card_id": "card_ent_1"},
			}
			live := newLive()
			live.steps = []string{"Read `main.go`", "Run `go test`"}
			s.chans.mu.Lock()
			s.chans.live[r.ID] = live
			s.chans.mu.Unlock()

			var delivery assistantwire.FeishuAnswerDelivery
			err := s.sink().answer(context.Background(), r, "Synthetic answer with rejected link", "", 12*time.Second, true, false, tc.end, false, &delivery)
			if err != nil {
				t.Fatalf("answer returned error: %v", err)
			}
			if delivery.Complete {
				t.Fatalf("delivery.Complete = true, want false when piece 1 failed")
			}

			// CardKit streaming must be turned off first.
			if settings := f.appParams(AppFeishu, FeishuCardSettings); len(settings) != 1 || settings[0]["streaming"] != false {
				t.Fatalf("expected CardKit streaming=false call, got %+v", settings)
			}

			// The progress card must have been closed out cleanly.
			if len(updatedCards) != 1 {
				t.Fatalf("closeout FeishuUpdateCard calls = %d, want 1", len(updatedCards))
			}
			closed := updatedCards[0]
			if strings.Contains(closed, `"a":"stop"`) {
				t.Fatalf("closeout card still contains Stop button: %s", closed)
			}
			if !strings.Contains(closed, `"tag":"collapsible_panel"`) || !strings.Contains(closed, "Read `main.go`") {
				t.Fatalf("closeout card lost folded tool steps: %s", closed)
			}
			l := i18n.Lang(tc.lang)
			wantNote := i18n.T(l, "assistant-feishu.answer_not_delivered")
			if !strings.Contains(closed, wantNote) {
				t.Fatalf("closeout card missing answer_not_delivered %q: %s", wantNote, closed)
			}
			wantFoot := endFoot(l, "Persona", 12*time.Second, 2, true, tc.end)
			if !strings.Contains(closed, wantFoot) {
				t.Fatalf("closeout card missing end footer %q: %s", wantFoot, closed)
			}
			if tc.wantHeader != "" && !strings.Contains(closed, tc.wantHeader) {
				t.Fatalf("closeout card missing end header %q: %s", tc.wantHeader, closed)
			}

			// missing_pieces note must still be posted.
			texts := f.appParams(AppFeishu, FeishuText)
			if len(texts) != 1 || !strings.Contains(texts[0]["text"].(string), missingPiecesNote(l, []int{1})) {
				t.Fatalf("missing_pieces note = %+v", texts)
			}
			// User message must be marked DONE.
			reacts := f.appParams(AppFeishu, FeishuReact)
			if len(reacts) != 1 || reacts[0]["emoji"] != "DONE" {
				t.Fatalf("DONE reaction = %+v", reacts)
			}
		})
	}
}

// With answer_new_card enabled, if posting the new card, updating the progress card, and retrying post all fail, the
// progress card is still closed out cleanly.
func TestFeishuAnswerNewCardClosesProgressCardWhenAllDeliveriesFail(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready: true, Enabled: true, Owner: "ou_a", PairedAt: time.Unix(100, 0),
			Features: FeishuFeatures{Main: true, Cards: true, AnswerNewCard: true},
		}, nil
	})
	s := newTestService(t, f)

	var updatedCards []string
	f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
		var p struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(raw, &p)
		if strings.Contains(p.Card, "Rejected answer body") {
			return nil, errors.New("feishu update card: 230099 invalid card")
		}
		updatedCards = append(updatedCards, p.Card)
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return nil, errors.New("feishu reply: 230099 invalid card")
	})

	r := &channel.Run{
		ID:      "run_newcard_fail",
		Channel: channel.Feishu,
		Label:   "Persona",
		ReplyTo: "om_user_2",
		Ext:     map[string]string{"card": "om_prog_2"},
	}
	live := newLive()
	live.steps = []string{"Search `botcard`"}
	s.chans.mu.Lock()
	s.chans.live[r.ID] = live
	s.chans.mu.Unlock()

	var delivery assistantwire.FeishuAnswerDelivery
	if err := s.sink().answer(context.Background(), r, "Rejected answer body", "", 5*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
		t.Fatalf("answer error: %v", err)
	}
	if len(updatedCards) != 1 {
		t.Fatalf("closeout updates = %d, want 1", len(updatedCards))
	}
	if strings.Contains(updatedCards[0], `"a":"stop"`) || !strings.Contains(updatedCards[0], i18n.T(i18n.ZhHans, "assistant-feishu.answer_not_delivered")) {
		t.Fatalf("unexpected closeout card: %s", updatedCards[0])
	}
}

// When piece 1 succeeds in replacing the progress card and only piece 2 fails, the progress card already holds piece 1
// and must NOT be overwritten with a closeout card.
func TestFeishuAnswerDoesNotOverwriteDeliveredPieceOneWhenPieceTwoFails(t *testing.T) {
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	s := newTestService(t, f)

	var updatedCards []string
	f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
		var p struct {
			Card string `json:"card"`
		}
		_ = json.Unmarshal(raw, &p)
		updatedCards = append(updatedCards, p.Card)
		return map[string]any{}, nil
	})
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return nil, errors.New("feishu reply: 99992402 field validation failed")
	})

	long := "# Title\n" + strings.Repeat("## Section\n"+strings.Repeat("a", 3500)+"\n", 3)
	r := &channel.Run{
		ID:      "run_piece2_fail",
		Channel: channel.Feishu,
		Label:   "Persona",
		ReplyTo: "om_user_3",
		Ext:     map[string]string{"card": "om_prog_3"},
	}
	var delivery assistantwire.FeishuAnswerDelivery
	if err := s.sink().answer(context.Background(), r, long, "", 8*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
		t.Fatalf("answer error: %v", err)
	}
	if len(updatedCards) != 1 {
		t.Fatalf("FeishuUpdateCard calls = %d, want 1 (only piece 1); got %+v", len(updatedCards), updatedCards)
	}
	if strings.Contains(updatedCards[0], i18n.T(i18n.ZhHans, "assistant-feishu.answer_not_delivered")) {
		t.Fatalf("piece 1 card was overwritten with closeout card: %s", updatedCards[0])
	}
}

// If the progress card was already recalled or deleted (230011/230110), do not waste an extra UpdateCard trying to
// close it out; if piece 1 fails due to hub unreachability, return the error for retry without closing the card early.
func TestFeishuAnswerSkipsCloseoutWhenGoneOrUnreachable(t *testing.T) {
	t.Run("progress card withdrawn", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		s := newTestService(t, f)
		updateCalls := 0
		f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) {
			updateCalls++
			return nil, errors.New("feishu update card: 230011 message recalled")
		})
		f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
			return nil, errors.New("feishu reply: 230099 invalid card")
		})
		r := &channel.Run{
			ID:      "run_gone",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_user_4",
			Ext:     map[string]string{"card": "om_prog_gone"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(context.Background(), r, "Answer", "", 3*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
			t.Fatalf("answer error: %v", err)
		}
		if updateCalls != 1 {
			t.Fatalf("FeishuUpdateCard calls = %d, want 1 when progress card is already gone", updateCalls)
		}
	})

	t.Run("unreachable returns for retry without closing progress card", func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		s := newTestService(t, f)
		updateCalls := 0
		f.answerApp(AppFeishu, FeishuUpdateCard, func(json.RawMessage) (any, error) {
			updateCalls++
			return nil, errors.New("feishu update card: 230099 invalid card")
		})
		f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
			return nil, rpc.ErrClosed
		})
		r := &channel.Run{
			ID:      "run_unreach",
			Channel: channel.Feishu,
			Label:   "Persona",
			ReplyTo: "om_user_5",
			Ext:     map[string]string{"card": "om_prog_unreach"},
		}
		var delivery assistantwire.FeishuAnswerDelivery
		if err := s.sink().answer(context.Background(), r, "Answer", "", 3*time.Second, true, false, channel.EndDone, false, &delivery); !errors.Is(err, rpc.ErrClosed) {
			t.Fatalf("answer err = %v, want rpc.ErrClosed", err)
		}
		if updateCalls != 1 {
			t.Fatalf("FeishuUpdateCard calls = %d, want 1 (no premature closeout on unreachable)", updateCalls)
		}
	})
}
