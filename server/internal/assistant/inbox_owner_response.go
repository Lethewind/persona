package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The user's own reply or reaction in the source, reported by a connector as evidence (InboxThing.OwnerResponse,
// #21483). A connector used to say only "replied", and the item was filed whatever the reply said: "I'll send the
// draft tomorrow" left nothing open to remind the user. A reaction it did not report at all.
//
// Now, for an open "Needs you" item that no conversation actively handles, not waiting on Persona's own send, and with
// no suggestion other than a replaceable reply draft, the evidence is kept on the item (OwnerResponse) instead of
// filing it, and the settle pass (settleInbox) asks the triage model what it means (prompts/inbox/settled.md):
//
//   - replied: the response settles the request (an answer, the result, or for a reaction, an acknowledgment of a
//     request that asks for nothing more): filed done_by replied with a self_replied entry ("you replied" or "you
//     reacted");
//   - over: the matter is over for another reason: filed done_by manager;
//   - committed: the user took on more work: the item stays open and gets a to-do suggestion (SuggestTodo), which
//     the user confirms or dismisses as usual;
//   - open, or unclear: left alone.
//
// SettledOf keeps the evidence's Position once filed, so a hand reopen never files it again on the same response; a
// verdict that left it open is not asked again for the same Position. A connector that reports no
// evidence, and items in other tiers, keep the old behavior.

// judgeOwnerResponse asks the triage model what the user's response means for one item: the write when it moved
// the item (filed, or a to-do offered) and whether CloseHandling queued a stop notice, else nil.
func (s *Service) judgeOwnerResponse(ctx context.Context, r ledger.Ref) (*ledger.Write, bool) {
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	allowed, visibilityErr := s.inboxRefModelAllowed(ctx, r)
	if visibilityErr != nil {
		s.logf("inbox: judging the owner's response on %s: %v; again on the next pass", r.ID(), visibilityErr)
		s.inbox.sources.JudgeAgain(r.ID())
		return nil, false
	}
	if !allowed {
		return nil, false
	}
	v, due := s.inbox.sources.Response(r)
	if !due {
		return nil, false
	}
	was, resp := v.Item(), v.Item().OwnerResponse

	line := prompts.InboxSettledLine{Mine: true, Text: resp.Text, Reaction: resp.Reaction, ReplyTo: resp.On}
	if resp.Kind == connectorwire.OwnerResponseReaction {
		line.Text = ""
	}
	if !resp.At.IsZero() {
		line.At = resp.At.In(s.location(ctx)).Format("01-02 15:04")
	}
	verdict, ok := s.askSettledVerdict(ctx, was.Title, was.Summary, was.Context, []prompts.InboxSettledLine{line})
	if !ok {
		return nil, false // a failed call is asked again once the recheck interval has passed
	}

	w, tell, moved := v.Responded(verdict.state, verdict.why, verdict.todo, time.Now())
	if moved {
		s.logf("inbox: %s moved while its owner's response was judged; again on the next pass", r.ID())
	}
	return w, tell
}

const ownerPromiseClassifications = "inbox.owner_promise_classifications"

type promiseObservationStore interface {
	HasSentAsUserMessage(context.Context, string, time.Time) (bool, error)
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

type promiseClassification struct {
	At       time.Time `json:"at"`
	Accepted bool      `json:"accepted"`
}

// prepareOwnerPromises only turns observations from the built-in pilot into
// private action items. Source-thread replies remain on the ordinary route.
func (s *Service) prepareOwnerPromises(ctx context.Context, src assistantwire.InboxSource) []connector.InboxThing {
	hasObservation := false
	for _, t := range src.Things {
		hasObservation = hasObservation || t.OwnerPromise != nil || t.Kind == connectorwire.OwnerPromiseKind
	}
	if !hasObservation {
		return src.Things
	}

	out := make([]connector.InboxThing, 0, len(src.Things))
	st, _ := s.store().(promiseObservationStore)
	cfg, cfgErr := s.inboxConfigFresh(ctx)
	now := time.Now()
	todosReady := s.ensureTodosLoaded(ctx) == nil
	var classifications map[string]promiseClassification
	var readClassifications, savedClassifications bool
	modelBudget := 2
	for _, t := range src.Things {
		p := t.OwnerPromise
		if p == nil && t.Kind != connectorwire.OwnerPromiseKind {
			out = append(out, t)
			continue
		}
		if !src.Trusted || p == nil || t.Kind != connectorwire.OwnerPromiseKind ||
			p.ChatID == "" || p.TopicID == "" || !strings.HasPrefix(t.Thread, "owner-promise:") || t.Last == "" {
			continue
		}
		if t.Done != "" {
			out = append(out, t)
			continue
		}
		if cfgErr != nil || st == nil || !todosReady || t.At.IsZero() || now.Before(t.At.Add(15*time.Minute)) ||
			now.Sub(t.At) > 2*time.Hour || source.ThingItem(src.ID, t).VisibilityMatches(cfg.Visibility) {
			continue
		}

		id := source.ItemID(src.ID, t.Thread, t.Last)
		requestItems, known := s.inbox.sources.PromiseRequestItems(src.ID, p)
		if !known {
			continue
		}
		if s.ownerPromiseCovered(requestItems, p, t.Last, id) {
			t.Done = connector.DoneRead
			out = append(out, t)
			continue
		}
		if s.inbox.sources.Recorded(id) {
			continue
		}
		echo, err := st.HasSentAsUserMessage(ctx, t.Last, t.At.Add(-5*time.Minute))
		if err != nil || echo {
			continue
		}
		if p.Model {
			if p.RequestID == "" || strings.TrimSpace(t.Context) == "" {
				continue
			}
			if !readClassifications {
				if _, err := st.Setting(ctx, ownerPromiseClassifications, &classifications); err != nil {
					continue
				}
				readClassifications = true
				if classifications == nil {
					classifications = map[string]promiseClassification{}
				}
				for key, receipt := range classifications {
					if now.Sub(receipt.At) > 2*time.Hour {
						delete(classifications, key)
					}
				}
			}
			receipt, known := classifications[id]
			if !known {
				if modelBudget == 0 {
					continue
				}
				modelBudget--
				accepted, err := s.classifyOwnerPromise(ctx, t)
				if err != nil {
					continue
				}
				receipt = promiseClassification{At: t.At, Accepted: accepted}
				classifications[id] = receipt
				savedClassifications = true
			}
			if !receipt.Accepted {
				continue
			}
		}

		t.CanReply, t.ReplyTo = false, ""
		lang := s.lang(ctx)
		t.Tier = connector.TierAction
		t.Why = i18n.T(lang, "assistant-owner_promise.uncovered")
		t.Label = i18n.T(lang, "assistant-owner_promise.label")
		t.Title = t.Label
		if t.Context == "" {
			t.Context = t.Preview
		} else {
			t.Context = t.Preview + "\n\n" + t.Context
		}
		out = append(out, t)
	}
	if savedClassifications {
		if err := st.PutSetting(ctx, ownerPromiseClassifications, classifications); err != nil {
			s.logf("inbox: save owner follow-up classifications: %v", err)
		}
	}
	return out
}

func (s *Service) classifyOwnerPromise(ctx context.Context, t connector.InboxThing) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	input, _ := json.Marshal(map[string]string{"owner_reply": t.Preview, "request": t.Context})
	var out struct {
		Status string `json:"status"`
	}
	err := s.inboxModelJSON(ctx, assistantwire.PurposeInboxTriagePromise, prompts.RenderOwnerPromise(answerLanguage(string(s.lang(ctx)))), string(input), 64, &out)
	return out.Status == "promise", err
}

// A topic can carry several unrelated requests. Exact source messages and
// existing Inbox bindings prove coverage, while a topic or title alone does not.
func (s *Service) ownerPromiseCovered(requestItems map[string]bool, p *connectorwire.OwnerPromise, message, itemID string) bool {
	if p == nil {
		return false
	}
	requestID := string(p.RequestID)
	return s.todos.promiseCovered(requestID, requestItems, message, itemID, string(p.ChatID))
}

func (b *todoBook) promiseCovered(requestID string, requestItems map[string]bool, message, itemID, chatID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PromiseCovered(b.todos, requestID, requestItems, message, itemID, chatID)
}
