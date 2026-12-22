// Package memorydream is the assistant's memory dreaming (docs/assistant/assistant.md "Memory dreaming"): a background
// loop that every five minutes settles the runs a restart or a lost reply left open and runs two passes, the
// preferences pass, which turns the owner's new words in the idle main conversation into a memory change applied on
// their computer, and the style pass, which turns the owner's edits of approved sends into style proposals and
// regression cases; the runs' journal, the proposals' and the style's stores; and the review routes (the runs' status
// and undo, the proposals' list, approval and rejection), with the visibility of every source they show. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host, and the root reaches it only through its exported names.
//
//persona:layer application
package memorydream

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// dreamLeaderTarget is one active direction-leader conversation that may feed the leader dream pass. It stays
// unexported with unexported fields: the whole leader-selection flow is internal to this component and the root only
// supplies the shared supervision directory, so no exported application record is introduced.
type dreamLeaderTarget struct {
	machine string
	session string
	online  bool
}

// Host is what the memory dreaming takes from the rest of the assistant: the platform's base and its routes, and what
// it asks of the other parts in its own words (docs/server/architecture.md "The assistant root package"). The root's
// memorydream_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// Binding is the owner's settings as a pass reads them, once (Binding's doc).
	Binding(ctx context.Context) Binding
	// ConversationAvailable is nil when conversation id on machine may be shown: an error for one deleted there, or
	// one whose deletion record cannot be read.
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// ConversationIDAvailable is nil when conversation id may be shown on any computer: an error for one deleted, or
	// one whose deletion cannot be told.
	ConversationIDAvailable(ctx context.Context, id string) error
	// ConversationRowSpace is row's own space and whether it is known; an offline logical conversation's placeholder
	// is known only when its space is.
	ConversationRowSpace(ctx context.Context, row proto.Session) (string, bool)
	// HasBotInboxItem says whether an Inbox item of the target conversation or contact (targetIDs, chats) is a bot's;
	// true when the Inbox cannot be read.
	HasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool
	// HistorySession is session sid on machine as its history reads it: the physical row the fleet lists, else the
	// session as its machine lists it.
	HistorySession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// HoldDeletes holds conversation deletions off until the func it returns runs, so a deletion cannot commit
	// between the last check of a source and the answer that shows it.
	HoldDeletes() func()
	// InboxConfigFresh is the hub's Inbox settings read now, for a decision that must not rest on an unknown policy;
	// an error when the hub cannot say.
	InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error)
	// IsAssistantRow says whether c runs in one of the manager's assistant directories, or a meeting room.
	IsAssistantRow(c proto.Session) bool
	// JustMeNow says whether the owner asked for "just me" in session on machine now.
	JustMeNow(machine string, session string) bool
	// KBWriteAllowed says whether text, from session ("" none), may go into the knowledge base: the write check the
	// request carries, the session's pending info tag and space, and the text's own info tag, failing closed.
	KBWriteAllowed(ctx context.Context, text string, session string) bool
	// Knowledge is the assistant's knowledge base.
	Knowledge() *knowledge.Component
	// LogicalIndex is the logical conversations by machine and session, as last read.
	LogicalIndex() (map[[2]string]*db.LogicalConversation, error)
	// ManagerID is this manager's id, as its conversation links name it.
	ManagerID() string
	// Models is the assistant's models, for the preferences pass's model.
	Models() *models.Component
	// OriginBlocked is the origin isolation of a sent row or a source (session on machine), failing closed: the
	// session must be on the owner's own computer and positively personal (not a guest's, an extension's or a Lark
	// agent's, in no space, not Just me, with no info tag pending, no excluded Inbox item as its origin, no to-do tied
	// to it in a space or isolated, and no sensitive category). vis is the Inbox's visibility settings and devices the
	// computers the session may be listed on. It reads the settings when it runs.
	OriginBlocked(ctx context.Context, machine string, session string, vis *assistantwire.InboxVisibilityConfig, devices []assistantwire.Device) bool
	// OwnerStyle is the owner's style samples and visibility rules.
	OwnerStyle() *ownerstyle.Component
	// PhysicalLogicalIndex is the logical conversation index holds for session on machine or one of its aliases; nil
	// for none, and an error when two aliases name different ones.
	PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine string, session string) (*db.LogicalConversation, error)
	// QueryInboxConfig is the hub's Inbox settings read now, without the cache; an error when the hub cannot say.
	QueryInboxConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	// ReadNotedSpaces is the space noted for each of the conversations ids, by id, with the store's error.
	ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error)
	// SameMachine says whether a and b name the same computer.
	SameMachine(a string, b string) bool
	// SessionBusy says whether a turn is running in session on machine.
	SessionBusy(ctx context.Context, machine string, session string) bool
	// ShadowedAssistant says whether conversation id on machine is an assistant conversation another row shadows, by
	// the settings when it runs.
	ShadowedAssistant(ctx context.Context, machine string, id string) bool
	// SpaceCwd is the directory of space ("" the assistant's own) on d; "" for a space that has none there.
	SpaceCwd(ctx context.Context, d assistantwire.Device, space string) string
	// UserText is the text the owner typed in item it, as a conversation's extension reads it; false for anything
	// else (tools, notices, injected context, relayed and automated messages).
	UserText(it proto.Item) (string, bool)
}

// Component is the memory dreaming. Persistent state lives in the store, while activeRuns and activeUndos track
// in-process operations so periodic recovery does not abort a live approval or double-execute an in-flight undo.
type Component struct {
	host        Host
	inFlightMu  sync.Mutex
	activeRuns  map[assistantwire.MemoryDreamOperationID]int
	activeUndos map[assistantwire.MemoryDreamOperationID]int
}

// New is the memory dreaming on h.
func New(h Host) *Component { return &Component{host: h} }

func (c *Component) trackInFlightRun(id assistantwire.MemoryDreamOperationID) func() {
	if id == "" {
		return func() {}
	}
	c.inFlightMu.Lock()
	if c.activeRuns == nil {
		c.activeRuns = map[assistantwire.MemoryDreamOperationID]int{}
	}
	c.activeRuns[id]++
	c.inFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.inFlightMu.Lock()
			if n := c.activeRuns[id]; n <= 1 {
				delete(c.activeRuns, id)
			} else {
				c.activeRuns[id] = n - 1
			}
			c.inFlightMu.Unlock()
		})
	}
}

func (c *Component) isInFlightRun(id assistantwire.MemoryDreamOperationID) bool {
	if id == "" {
		return false
	}
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return c.activeRuns[id] > 0
}

func (c *Component) trackInFlightUndo(id assistantwire.MemoryDreamOperationID) func() {
	if id == "" {
		return func() {}
	}
	c.inFlightMu.Lock()
	if c.activeUndos == nil {
		c.activeUndos = map[assistantwire.MemoryDreamOperationID]int{}
	}
	c.activeUndos[id]++
	c.inFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.inFlightMu.Lock()
			if n := c.activeUndos[id]; n <= 1 {
				delete(c.activeUndos, id)
			} else {
				c.activeUndos[id] = n - 1
			}
			c.inFlightMu.Unlock()
		})
	}
}

func (c *Component) isInFlightUndo(id assistantwire.MemoryDreamOperationID) bool {
	if id == "" {
		return false
	}
	c.inFlightMu.Lock()
	defer c.inFlightMu.Unlock()
	return c.activeUndos[id] > 0
}
