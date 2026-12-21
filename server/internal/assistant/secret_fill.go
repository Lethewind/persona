package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secretfill"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/proto"
)

// secretFill is filling secrets into a page or an app (internal/assistant/secretfill). It holds no state of its own,
// so each use makes it on the Service, a Service a test builds as a literal too. Here are its Host adapter and the
// root's names for it: the two methods the manager wires into extmgr's Options (managerhost's NewExtensions) and
// secretNodeMissing, which secret_handoff.go calls.
func (s *Service) secretFill() *secretfill.Component {
	return secretfill.New(&secretFillHost{s, s})
}

// SecretFillReady is why machine cannot take a browser fill now, nil when it can (secretfill's Ready).
func (s *Service) SecretFillReady(ctx context.Context, machine string) error {
	return s.secretFill().Ready(ctx, machine)
}

// ApproveSecretFill has filling items into site on machine approved, by Always rules or a card (secretfill's Approve).
func (s *Service) ApproveSecretFill(ctx context.Context, convMachine, session, machine, site string, items []string,
	card proto.SecretHandoffInput) (approvedBy, answer string, err error) {
	return s.secretFill().Approve(ctx, convMachine, session, machine, site, items, card)
}

// secretNodeMissing is why machine's node cannot take a secret, and what fixes it (secretfill's NodeMissing).
func (s *Service) secretNodeMissing(ctx context.Context, machine string, nodes nodeAnnouncer, done string) error {
	return s.secretFill().NodeMissing(ctx, machine, nodes, done)
}

// secretFillHost is the fill's Host: the Service it forwards to, held in a field (platform_host.go says why).
type secretFillHost struct {
	platform.Base
	s *Service
}

var _ secretfill.Host = (*secretFillHost)(nil)

// PhysicalNodes asks the physical devices (logical_devices.go: the logical ones do not pass the capability on).
func (h *secretFillHost) PhysicalNodes() secretfill.Nodes {
	nodes, _ := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return nodes
}

func (h *secretFillHost) KnowsMachine(machine string) bool {
	return h.s.devs != nil && h.s.devs.Has(machine)
}

// FillSecrets is the provider extensions (secret_handoff.go's handoffSecrets); nil when there are none.
func (h *secretFillHost) FillSecrets() secretfill.Secrets { return h.s.handoffSecrets() }

func (h *secretFillHost) HandoffUserTurn(ctx context.Context, machine, self string) bool {
	return h.s.handoffUserTurn(ctx, machine, self)
}

// AskSecretForm asks on the manager's own secret or form card (card_layers.go's cardSecretForm).
func (h *secretFillHost) AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.s.ask(withCard(ctx, cardSecretForm), ix)
}

func (h *secretFillHost) TakeHandoffClaim(id string) (deviceID string, always, ok bool) {
	claim, ok := h.s.takeHandoffClaim(id)
	return claim.approver.DeviceID, claim.r.Always, ok
}

func (h *secretFillHost) TakeHandoffPush(id string) func(waited time.Duration) string {
	push, pushed := h.s.takeHandoffPush(id)
	return func(waited time.Duration) string {
		return sharedelegation.HandoffExpiredMessage(waited, push.err, push.res.Held, push.res.Reason, push.res.Devices, pushed)
	}
}

func (h *secretFillHost) OwnerCardMaxWait() time.Duration { return ownerCardMaxWait }

func (h *secretFillHost) HandoffCardWait() time.Duration { return handoffCardWait }
