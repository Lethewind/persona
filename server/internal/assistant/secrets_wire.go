package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The secret cards' side of the root package (internal/assistant/secrets: the password card and the 1Password
// store): the component and its Host, the type of the Service's storeApprovals, the password card's wait the root's
// tests shorten, and the root's names for what tools.go, fleet_tools.go, fleet_ix.go and fleet_routes.go call.

// storeApprovals keeps its name and its type as the Service's field (service.go): the 1Password writes the user
// approved and the Agent has yet to commit.
type storeApprovals = secrets.Approvals

// secretRunCardWait is how long the password card waits to be filled in once seen (a variable so tests shorten it;
// owner_card_expiry.go reads it too).
var secretRunCardWait = 10 * time.Minute

// errSecretRunEnv refuses an approval of an env delivery password card whose client did not prove it rendered the env
// warning (fleet_ix.go returns it, fleet_routes.go answers it with 403); the cards themselves never read it.
var errSecretRunEnv = i18n.Err("assistant-secret_run.env_elsewhere")

// secretCards is the Service's secret cards (internal/assistant/secrets). Their one state is the Service's
// storeApprovals, which New is handed, so each use makes them on the Service, a Service a test builds as a literal too.
func (s *Service) secretCards() *secrets.Component {
	return secrets.New(secretsHost{s, s}, &s.storeApprovals)
}

// toolSecretRun is the secret_run tool (tools.go).
func (s *Service) toolSecretRun(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return s.secretCards().Run(ctx, machine, self, args)
}

// toolSecretStoreFor is the secret_store tool (fleet_tools.go).
func (s *Service) toolSecretStoreFor(ctx context.Context, machine, session string, raw json.RawMessage, asAssistant bool) proto.ToolResult {
	return s.secretCards().Store(ctx, machine, session, raw, asAssistant)
}

// secretsHost is the secret cards' Host: the Service it forwards to, held in a field (platform_host.go says why).
type secretsHost struct {
	platform.Base
	s *Service
}

var _ secrets.Host = secretsHost{}

// AskSecretForm asks on the manager's own secret or form card (card_layers.go's cardSecretForm).
func (h secretsHost) AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.s.ask(withCard(ctx, cardSecretForm), ix)
}

// HandoffApprover is the device of the vouched claim takeHandoffClaim takes (secret_handoff.go).
func (h secretsHost) HandoffApprover(id string) (string, bool) {
	claim, ok := h.s.takeHandoffClaim(id)
	return claim.approver.DeviceID, ok
}

func (h secretsHost) OwnerCardMaxWait() time.Duration { return ownerCardMaxWait }

func (h secretsHost) HandoffCardWait() time.Duration { return handoffCardWait }

func (h secretsHost) RunCardWait() time.Duration { return secretRunCardWait }

func (h secretsHost) KnowsMachine(machine string) bool {
	return h.s.devs != nil && h.s.devs.Has(machine)
}

func (h secretsHost) MachineByName(ctx context.Context, id string) (Device, bool) {
	return h.s.machineByName(ctx, id)
}

func (h secretsHost) MachineIDs(ctx context.Context) string { return h.s.machineIDs(ctx) }

func (h secretsHost) MachineName(id string) string { return h.s.machineName(id) }

// VerifySession reads the deletion ledger itself, since decorateInventory keeps a non-assistant row while that ledger
// is unreadable, and refuses a deleted or archived row: an unreadable index or ledger is an error, never a pass. A
// live hit with no row is not a pass either: sessions.exists also answers for an alias, which would hide the
// conversation's tombstone, archive record and guest record, so the live probe decides only absence.
func (h secretsHost) VerifySession(ctx context.Context, machine, sid string, assumePresent bool) (proto.Session, bool, bool, error) {
	mark := h.s.archiveMark()
	row, ok, err := h.s.readNodeSession(machine, sid)
	if err != nil {
		return proto.Session{}, false, false, err
	}
	if !ok && !assumePresent {
		return proto.Session{}, false, h.s.probeUnlistedSession(ctx, machine, sid, false).absent, nil
	}
	if !ok {
		row = proto.Session{MachineID: machine, SessionID: sid}
	}
	for _, id := range slices.Compact([]string{sid, row.SessionID}) {
		if _, deleted, err := h.s.deletedConversation(ctx, machine, id); err != nil || deleted {
			return proto.Session{}, false, deleted, err
		}
	}
	row, ok, err = h.s.listedRowLedger(ctx, machine, row, mark)
	if err != nil || !ok || row.Archived || row.IsDeleted() {
		return proto.Session{}, false, err == nil, err
	}
	return row, true, false, nil
}
func (h secretsHost) AssistantCaller(ctx context.Context, machine, session string) bool {
	return h.s.assistantCaller(ctx, machine, session)
}
func (h secretsHost) IsGuestSession(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return guest, err
}

func (h secretsHost) Refs() models.LauncherSecrets { return h.s.refs }
