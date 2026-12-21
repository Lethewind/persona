package outboundstyle

// This file adapts the migrated engine to the public extension SDK. The
// engine depends only on the standard library and its own Completer interface;
// this adapter is the single place that talks to the hub's model.complete RPC.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/outbound-style/engine"
)

// modelCallLabel tags the hub's model usage line for this extension.
const modelCallLabel = "outbound.style"

// modelCallTimeout bounds one model completion on the extension side. The
// composer itself performs zero retries; the hub enforces its own deadline.
const modelCallTimeout = 9 * time.Second

// hubCompleter executes engine completions through the injected hub. The hub
// is supplied once in Program.Init; before that (direct unit construction) it
// is nil and every call fails open as unconfigured without touching the RPC.
type hubCompleter struct {
	drain ext.DrainGate
	hub   atomic.Pointer[ext.Hub]
}

func (c *hubCompleter) setHub(h *ext.Hub) { c.hub.Store(h) }

func (c *hubCompleter) Complete(ctx context.Context, req engine.CompletionRequest) (engine.CompletionResponse, error) {
	if c == nil {
		return engine.CompletionResponse{}, engine.ErrModelUnconfigured
	}
	hub := c.hub.Load()
	if hub == nil {
		return engine.CompletionResponse{}, engine.ErrModelUnconfigured
	}
	finish, ok := c.drain.Begin()
	if !ok {
		return engine.CompletionResponse{}, engine.ErrModelUnconfigured
	}
	defer finish()
	temp := req.Temperature()
	params := wire.ModelCompleteParams{
		System: req.System(),
		Messages: []wire.ModelMessage{
			{Role: wire.ModelRoleUser, Content: req.User()},
		},
		MaxTokens:      req.MaxTokens(),
		Temperature:    &temp,
		TimeoutSeconds: int(modelCallTimeout / time.Second),
		Label:          modelCallLabel,
	}
	res, err := hub.ModelComplete(ctx, params)
	if err != nil {
		return engine.CompletionResponse{}, mapModelError(err)
	}
	return engine.NewCompletionResponse(
		res.Text,
		res.Model,
		res.Usage.InputTokens,
		res.Usage.OutputTokens,
	), nil
}

// mapModelError turns the hub's "no model configured/available" classification
// into the engine's sentinel so the composer skips the circuit breaker rather
// than counting an unconfigured purpose as a provider failure.
func mapModelError(err error) error {
	var coded *ext.Error
	if errors.As(err, &coded) {
		switch coded.Code {
		case wire.ModelErrorCodeModelUnavailable, "permission_denied":
			return engine.ErrModelUnconfigured
		}
	}
	return err
}

// newEngineComposer builds the migrated composer with a bounded breaker and
// the hub-backed completer. Telemetry is sink-less in the extension: the
// handler keeps its own bounded anonymous ledger and never emits body text.
func newEngineComposer(completer engine.Completer) *engine.Composer {
	return engine.NewComposer(completer, engine.WithClock(time.Now))
}

// engineMessage maps the neutral wire params into the engine request. The hub
// has already slotized the draft; Slots carry structural metadata only.
func engineMessage(p wire.OutboundPrepareParams) engine.Message {
	scope, _ := engine.ParsePrivacyScope(p.PrivacyScope)
	register, _ := engine.ParseAudienceRegister(p.Audience)
	purpose, _ := engine.ParseIntentPurpose(p.Purpose)

	slots := make([]engine.Slot, 0, len(p.Slots))
	for _, s := range p.Slots {
		slots = append(slots, engine.NewSlot(s.ID, engine.ParseSlotKind(s.Kind), s.Label))
	}

	return engine.NewMessage(p.Text,
		engine.WithMessageAsk(p.Ask),
		engine.WithMessagePurpose(purpose),
		engine.WithMessageChannel(engine.ParseChannel(p.Channel)),
		engine.WithMessageOrigin(engine.ParseOrigin(p.Origin)),
		engine.WithMessageScope(scope),
		engine.WithMessageRegister(register),
		engine.WithMessageRecipientCount(p.RecipientCount),
		engine.WithMessageIsGroup(p.IsGroup),
		engine.WithMessageSlots(slots),
	)
}

// engineContextPack builds the minimal pack from wire fields. The wire contract
// carries no decoding snippets or thread corpus in PR-4a, so rawSnippets and
// humanCorpus are nil: nil corpus means history is unavailable (not a known
// empty thread), and BuildContextPack therefore skips cold-start detection.
// Recipient/group fields still drive Group Review.
func engineContextPack(m engine.Message) engine.ContextPack {
	opts := []engine.ContextPackOption{
		engine.WithRecipientCount(m.RecipientCount()),
	}
	if m.IsGroup() {
		opts = append(opts, engine.WithIsGroup(true))
	}
	if m.Register().Valid() {
		opts = append(opts, engine.WithContextAudienceRegister(m.Register()))
	}
	return engine.BuildContextPack(m.Text(), m.Scope(), m.AccountScope(), nil, nil, nil, opts...)
}

// engineGuardCodes projects the composer outcome's anonymous guard codes into
// the wire guard-code list with the extension's stable namespace.
func engineGuardCodes(outcome engine.ComposeOutcome) []string {
	codes := outcome.GuardCodes()
	if len(codes) == 0 {
		return nil
	}
	out := make([]string, 0, len(codes))
	for _, code := range codes {
		if code == "" {
			continue
		}
		if strings.HasPrefix(code, "style.") {
			out = append(out, code)
		} else {
			out = append(out, "style."+code)
		}
	}
	return out
}
