package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) promiseCheckEnabled(ctx context.Context) bool {
	v := s.settings(ctx).PromiseCheck
	return v == nil || *v
}

func (s *Service) setPromiseCheck(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolSetting(ctx, raw, s.promiseCheckEnabled, "assistant.promise_check is unchanged", func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool.change_promise_check", i18n.Args{"before": before, "after": after})
	}, func(v *Settings) **bool { return &v.PromiseCheck }, "assistant.promise_check is %t")
}

// promiseCheckEligible applies the switch and the conversation scope. Only the main chat and a non-outside direction
// lead on this manager's computer are checked; ordinary Agent and side conversations are not.
func (s *Service) promiseCheckEligible(ctx context.Context, machine, sid string) bool {
	cfg := s.settings(ctx)

	return s.promiseCheckEnabled(ctx) && (isMainSession(cfg, machine, sid) ||
		s.runtimeLeadEligible(ctx, sid) &&
			s.sameMachine(machine, s.directionMachine(ctx, cfg, sid)))
}

func (s *Service) promiseCheckQueue(ctx context.Context, machine, sid, text string) error {
	_, err := s.QueueWake(ctx, sid, "promise_check", "Persona", "promise_check", "", text, time.Now().UTC())
	return err
}

var _ promisecheck.Host = promiseCheckHost{}

// promiseCheckHost adapts the root methods to the component's Host interface. It holds the Service in a field and as
// its platform.Base instead of embedding *Service (#23973).
type promiseCheckHost struct {
	platform.Base
	s *Service
}

func (h promiseCheckHost) Eligible(ctx context.Context, machine, session string) bool {
	return h.s.promiseCheckEligible(ctx, machine, session)
}
func (h promiseCheckHost) LastTurn(ctx context.Context, machine, session string) (string, []proto.Item, error) {
	_, reply, items, err := turnread.Last(ctx, h.Base, machine, session)
	return reply, items, err
}
func (h promiseCheckHost) SameTurn(now, last proto.Session) bool { return turnread.SameRow(now, last) }
func (h promiseCheckHost) QueueReminder(ctx context.Context, machine, session, text string) error {
	return h.s.promiseCheckQueue(ctx, machine, session, text)
}
