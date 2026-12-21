// Package secrets is the assistant's two cards that take a secret from the user for an Agent without the Agent ever
// seeing it (docs/assistant/assistant.md "Password card"): secret_run, the password card whose commands the target
// computer's node runs with the password the user typed, and secret_store, the card that approves one write of
// sealed fields to 1Password, prepared and then committed by the Agent's CLI. It moved out of the root package as one
// component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported names. It also says what agent_start's answer
// tells of a hand-off of secret values to one Agent run once they are read after its card (handoff.go), whose card
// and values stay in the root's secret_handoff.go.
//
//persona:layer application
package secrets

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the two cards take from the rest of the assistant: the platform's base, and what they ask of the other
// parts in their own words (docs/server/architecture.md "The assistant root package"). The root's secrets_wire.go
// implements it.
type Host interface {
	platform.Base

	// AskSecretForm puts ix on the manager's own secret or form card and waits for its answer.
	AskSecretForm(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// HandoffApprover takes the approval that claimed hand-off card id: the device the hub vouched for; false when
	// no vouched approval claimed it.
	HandoffApprover(id string) (string, bool)
	// OwnerCardMaxWait is how long a card only the owner can answer waits while nobody has seen it.
	OwnerCardMaxWait() time.Duration
	// HandoffCardWait is how long a hand-off card waits for its answer once seen.
	HandoffCardWait() time.Duration
	// RunCardWait is how long the password card waits to be filled in once seen.
	RunCardWait() time.Duration

	// KnowsMachine is whether the devices know machine.
	KnowsMachine(machine string) bool
	// MachineByName is the user's computer by its id, name or ssh alias; false when none is.
	MachineByName(ctx context.Context, id string) (assistantwire.Device, bool)
	// MachineIDs names the user's computers, for an error that names none of them.
	MachineIDs(ctx context.Context) string
	// MachineName is the computer's name as the user knows it.
	MachineName(id string) string

	// VerifySession resolves one caller through the exact cache and, when
	// assumePresent is false, the root's three-state live probe. A positive hit
	// passes the deletion/archive ledger. absent is authoritative only when no
	// live presence was found; neither found nor absent means uncertain. An
	// error means the ledger could not be read and the call must fail closed.
	VerifySession(ctx context.Context, machine, sid string, assumePresent bool) (row proto.Session, found, absent bool, err error)
	// AssistantCaller is whether session on machine is a conversation of the assistant's own that the hub verified.
	AssistantCaller(ctx context.Context, machine, session string) bool
	// IsGuestSession is whether session on machine is a guest's.
	IsGuestSession(ctx context.Context, machine, session string) (bool, error)
	// Refs is the provider extensions' values for references; the 1Password store asks it for secretStorage.
	Refs() models.LauncherSecrets
}

// Component is the two cards. Its one state is the approved writes, which the assistant holds across its uses, so the
// root makes one on each use.
type Component struct {
	host Host
	book *Approvals
}

// New is the two cards on h, keeping the approved writes in book.
func New(h Host, book *Approvals) *Component { return &Component{host: h, book: book} }
