package assistant

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The chat search index's side of the root package (internal/assistant/searchindex): the component on first use, its
// Host, which answers from the conversations, the deletion ledger, the settings and the owner's words, and the names
// the rest of the package keeps.

// searchIndexRef is the Service field that holds the component (Service.search), made on first use.
type searchIndexRef = atomic.Pointer[searchindex.Component]

// searchIndex is the Service's chat search index. A Service gets it at its first use, a Service a test builds as a
// literal too, with the empty index the Service's own field had before the move.
func (s *Service) searchIndex() *searchindex.Component {
	if c := s.search.Load(); c != nil {
		return c
	}
	s.search.CompareAndSwap(nil, searchindex.NewWithOwners(searchindexHost{s, s, s}, s.logicalHistory().LogicalIndexCached, s.physicalAliases))
	return s.search.Load()
}

// searchKey is one conversation, by its computer and its id. Durable history's dirty mark (durablehistory_wire.go,
// which supervise_owner_result.go reads) and the root's test fakes key their books by it.
type searchKey struct{ machine, session string }

// searchTitleOf is a conversation's title as the search shows it (investigation_findings.go reads it).
func searchTitleOf(c proto.Session, main string) string { return aisearch.SessionTitle(c, main) }

// searchindexHost is the chat search index's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type searchindexHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ searchindex.Host = searchindexHost{}

func (h searchindexHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h searchindexHost) ConversationDeleted(ctx context.Context, machine string, id string) (bool, error) {
	_, deleted, err := h.s.deletedConversation(ctx, machine, id)
	return deleted, err
}

func (h searchindexHost) Conversations(ctx context.Context) ([]proto.Session, string) {
	return h.s.conversations(ctx, true, "")
}

// DeletionFence is the read side of the conversation write guard.
func (h searchindexHost) DeletionFence() sync.Locker { return h.s.conversationGuard.ReadLocker() }

// DeletionLedger reads the cached ledger (deletedConversationsSnapshot) and each computer's names once.
func (h searchindexHost) DeletionLedger(ctx context.Context) func(machine, session string) bool {
	rows, err := h.s.deletedConversationsSnapshot(ctx)
	if err != nil || len(rows) == 0 {
		return nil
	}
	aliasesByMachine := map[string][]string{}
	return func(machine, session string) bool {
		aliases, ok := aliasesByMachine[machine]
		if !ok {
			aliases = h.s.physicalAliases(machine)
			aliasesByMachine[machine] = aliases
		}
		for _, alias := range aliases {
			if _, found := lookupRuntimeListID(rows, alias, session); found {
				return true
			}
		}
		return false
	}
}

func (h searchindexHost) MachineID(ctx context.Context) string { return h.s.settings(ctx).MachineID }

// OwnerLines names the conversation as the list shows it, and keeps the lines of the work window (workKeep).
func (h searchindexHost) OwnerLines(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item) {
	h.s.ownerWords().ConversationLines(ctx, c, func() string { return conversationName(c, h.s.settings(ctx).Main) }, rows, items, time.Now().Add(-workKeep))
}

// StoreDurable asks the to-dos' question (todoDB).
func (h searchindexHost) StoreDurable() bool { return h.s.todoDB() != nil }
