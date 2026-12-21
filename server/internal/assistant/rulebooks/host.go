// Package rulebooks is the assistant's managed rulebooks (docs/assistant/rulebooks.md): the assistant.rulebooks and
// assistant.factbooks settings, the extensions' managed calls (list, write, withdraw) with their writer checks and the
// factbooks component's dispatch, the rulebook_read tool, the rendering every reader shares, and the read-only copies
// a computer's node keeps of a rulebook, and a leader's rulebooks in its context (leader_rulebooks.go). It moved out of
// the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of
// the assistant only through its Host, and the root reaches it only through its exported methods. The root's
// leader_rulebooks.go keeps the names its callers use for a leader's section, and hands LeaderSection the root's
// memory keys and its owner check.
//
//persona:layer application
package rulebooks

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what the rulebooks take from the rest of the assistant: the platform's base, and what they ask of the other
// parts, each the root Service's member it names, narrowed to the values the rulebooks read
// (docs/server/architecture.md "The assistant root package"). The root's rulebooks_wire.go implements it.
type Host interface {
	platform.Base

	// NodeCall is Service.nodeCall: a call to the node on one of the user's computers, its answer read into out (1
	// uses).
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// Running says whether the assistant runs (Service.Run began), before which no view is pushed (1 uses).
	Running() bool
	// StoreInstalled is Service.storeInstalled: a bare Service has no settings to read (2 uses).
	StoreInstalled() bool
	// SavedRulebooks is the setting assistant.rulebooks as saved, unchecked (Service.settings) (1 uses).
	SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig
	// SavedFactbooks is the setting assistant.factbooks as saved, unchecked (Service.settings) (1 uses).
	SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig
	// SaveRulebooks writes the setting assistant.rulebooks (Service.updateSettings) (1 uses).
	SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error
	// SaveFactbooks writes the setting assistant.factbooks (Service.updateSettings) (1 uses).
	SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error
	// SettingsChanged is Service.settingsChanged: what follows a settings write (2 uses).
	SettingsChanged(ctx context.Context)
	// OwnMachine is the owner's own computer, the assistant's machine (Service.settings) (2 uses).
	OwnMachine(ctx context.Context) string
	// MainConversation is the main conversation's id (Service.settings) (1 uses).
	MainConversation(ctx context.Context) string
	// OwnerReader says whether a tool call from conversation session on machine is the owner's own: not a guest's
	// conversation (Service.guestOf), nor one that writes to other people (isOutwardReader) (1 uses).
	OwnerReader(ctx context.Context, machine string, session string) bool
	// IsLeader says whether conversation id is a direction's leader: Service.supervisionRoleOf(ctx, id).IsLeader(), its
	// supervision role, not the settings' leaders list Service.isLeader reads (2 uses).
	IsLeader(ctx context.Context, id string) bool
	// DirectionProject is the project of the direction conversation id leads (Service.directionSnapshot), and whether
	// that direction is open (it has not ended); "", false when there is none (2 uses).
	DirectionProject(ctx context.Context, id string) (project string, open bool)
	// EntriesReadAccess is the ledger API's ReadAccess: whether the extension's live grant reads the ledger (1 uses).
	EntriesReadAccess(id string) (bool, bool)
	// EntriesChanged tells the extensions that subscribed that a ledger entry changed (the hub's EntriesEvent); nil
	// when the hub takes no such events (2 uses).
	EntriesChanged(ev assistantwire.AssistantEntriesChanged) error
}

// Component is the rulebooks on a Host, with the state the Service held before the move: the views' (rulebookViews).
// A Service gets it at its first use (the root's rulebooks_wire.go).
type Component struct {
	host    Host
	views   rulebookViews
	advisor *advisor
}

// New is the rulebooks on h.
func New(h Host) *Component { return &Component{host: h} }

// Change is a change of the rulebooks' or factbooks' setting as the root's settings tool takes it (its ownChange):
// only a summary when nothing changes, else the card's text and what approving the card applies.
type Change struct {
	summary  string
	cardText func(l i18n.Lang) string
	apply    func(ctx context.Context) (string, error)
}

// Parts are the change's summary, the card's text and what approving it applies; each is empty when it has none.
func (c *Change) Parts() (summary string, cardText func(l i18n.Lang) string, apply func(ctx context.Context) (string, error)) {
	return c.summary, c.cardText, c.apply
}
