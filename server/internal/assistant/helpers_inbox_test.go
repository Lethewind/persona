package assistant

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// look is the book's ledger without its lock, for a test that runs alone or holds it.
func (b *inboxBook) look() ledger.Look { return ledgertest.Look(b.Book) }

// Hold keeps the items still until Release, for a test that looks at them beside the flows.
func (b *inboxBook) Hold()    { b.look().Hold() }
func (b *inboxBook) Release() { b.look().Release() }

// inboxRef names a live fixture item for the new cross-lock ledger operations. It uses the retained Look step door
// and takes no lock: tests that already hold the book lock keep mutating the map directly.
func (b *inboxBook) inboxRef(it *record.InboxItem) ledger.Ref {
	if it == nil {
		return ledger.Ref{}
	}
	return b.look().Step().Ref(it)
}

func (b *inboxBook) inboxRefs(items []*record.InboxItem) []ledger.Ref {
	out := make([]ledger.Ref, len(items))
	for i, it := range items {
		out[i] = b.inboxRef(it)
	}
	return out
}

func inboxRefMap(m map[*record.InboxItem]bool, b *inboxBook) map[ledger.Ref]bool {
	out := make(map[ledger.Ref]bool, len(m))
	for it, ok := range m {
		out[b.inboxRef(it)] = ok
	}
	return out
}

// bare is a step of the sources' without the lock, for a test that runs alone or holds it.
func (b *inboxBook) bare() *source.Pass { return b.sources.At(b.look().Step()) }

// forgetSources gives the inbox a source desk that knows nothing, and what works at that desk.
func (b *inboxBook) forgetSources(s *Service) {
	sh := sourceHost{Base: &platformtest.FakeBase{}, s: s, b: b}
	b.sources = source.NewDesk(b.Book, sh, nil).WithFacts(sh.inboxConfig, sh.entityReconContext)
	b.sorter = assist.NewSorter(b.Book, b.sources, &b.pace)
}

// newRuled is New with the Inbox rules lark-cli's connector supplies, which these tests have no extension manager to ask.
func newRuled(o Options) *Service {
	s := New(o)
	s.inbox.sources.SetRulesFunc(ledgertest.SourceRules)
	return s
}

func waitNeedsYouIdle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the inbox count teller to finish", func() bool { return !s.inbox.look().Telling() })
}

func renderNote(n record.InboxNote, owner string) string { return renderNoteIn(n, owner, "") }

func renderNoteIn(n record.InboxNote, owner, language string) string {
	return assist.RenderHandlingNote(n, owner, language)
}

// chainLine is a chain entry as the conversation reads it, its time in loc (the user's zone).
func chainLine(e record.InboxChainEntry, loc *time.Location) string {
	return inboxreconcile.FormatChainLine(e.At, e.Text, e.Detail, loc)
}

// speak has b write for people in lang, whatever the user's language is.
func speak(b *inboxBook, lang i18n.Lang) { b.look().Speak(lang) }

func inboxSignalOf(it *record.InboxItem, linked bool) (superviseSignal, bool) {
	n, ok := inboxlink.NewsOf(it, linked)
	return inboxSignal(n), ok
}

// newHeldInbox is a book held for good, for a test that calls what runs under the hold and nothing that takes it.
func newHeldInbox() *inboxBook {
	b := newInbox()
	b.Hold()
	return b
}

// startInboxAgent starts the item's conversation with prompt, as the queue does once the item is being started.
func (s *Service) startInboxAgent(ctx context.Context, cfg InboxAgentConfig, it *record.InboxItem, prompt string) (machineID, sessionID string, err error) {
	settings := s.settings(ctx)
	target := s.models().InboxMachine(ctx, cfg.Machine, settings.MachineID, settings.Fallbacks.Machines(), s.machineLink)
	return s.startInboxAgentAuthorized(ctx, cfg, s.inbox.look().Reservation(it), prompt, target)
}

// itemOfAgent is the item the conversation processes, nil for none. Under b.mu.
func itemOfAgent(h *inboxHub, session string) *record.InboxItem {
	return record.OfAgentSession(h.Service.inbox.look().Items(), session)
}

// noteHandoff keeps a hand-off to the main conversation on it, as a confirmed one does. Under b.mu.
func (b *inboxBook) noteHandoff(it *record.InboxItem, to SessionRef, op string, now time.Time) {
	b.NoteHandoffLocked(it, to, op, taskapp.HandoffTargetChainText(b.UserLang(), true, ""), it.ExternalReviewGen, now)
}

// readErrsOf and mailErrsOf are the sources and the mail accounts the last rounds could not read.
func readErrsOf(b *inboxBook) map[string]string {
	sources, _ := b.sources.ReadErrors()
	return sources
}

func mailErrsOf(b *inboxBook) map[string]assistantwire.InboxMailFailed {
	_, mail := b.sources.ReadErrors()
	return mail
}

func mailBodyOf(b *inboxBook, it *record.InboxItem) source.BodyAsk {
	ask, _ := source.BodyOf(b.inboxRef(it), *it)
	return ask
}

// judgeAllAgain has the next pass over what was handled elsewhere look at every item, as after the recheck interval.
func judgeAllAgain(b *inboxBook) {
	for id := range b.look().Items() {
		b.bare().JudgeAgain(id)
	}
}

// inboxRef is the Service-level form of the inboxBook test credential helper.
func (s *Service) inboxRef(it *record.InboxItem) ledger.Ref { return s.inbox.inboxRef(it) }

// Test-only seeds that used to call the ledger's lock-held helpers. They run on the existing Look/Step door;
// callers that hold b.Hold keep the same single-goroutine semantics.
func (b *inboxBook) NoteHandoffLocked(it *record.InboxItem, to SessionRef, op, text string, generation uint64, now time.Time) {
	it.Handoffs = inboxreconcile.AppendHandoff(it.Handoffs, assistantwire.InboxHandoff{
		MachineID: to.MachineID, SessionID: to.SessionID, At: now.UTC(), Op: op, ReviewGeneration: generation,
	}, ledger.HandoffsMax)
	if slices.ContainsFunc(it.Chain, func(o record.InboxChainEntry) bool {
		return o.Kind == record.ChainHandling && o.Link != nil && o.Link.SessionID == to.SessionID
	}) {
		return
	}
	e := record.InboxChainEntry{Kind: record.ChainHandling, Text: text, At: now.UTC(),
		Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: to.MachineID, SessionID: to.SessionID}}
	b.look().Step().ChainAdd(it, e)
}

func (b *inboxBook) NoteSentLocked(it *record.InboxItem, at time.Time) {
	b.look().Step().ChainAdd(it, it.SentEntry(b.UserLang(), at))
	it.HandedDrafts, it.HandedCards = nil, nil
}

func (b *inboxBook) NoteHandlingLocked(it *record.InboxItem, machine, session string, reused ...bool) {
	if slices.ContainsFunc(it.Chain, func(e record.InboxChainEntry) bool {
		return e.Kind == record.ChainHandling && e.LinksTo(machine, session)
	}) {
		return
	}
	b.look().Step().ChainAdd(it, record.InboxChainEntry{
		Kind: record.ChainHandling, Detail: machine,
		Text: i18n.T(b.UserLang(), inboxcontext.HandlingChainKey(reused)),
		Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session},
	})
}

func (b *inboxBook) FailHandlingLocked(it *record.InboxItem, reason string, now time.Time) {
	it.Suggestion = nil
	if it.Agent != nil {
		it.Agent.Wake, it.Agent.TurnRetries = false, 0
		it.Agent.InterruptedByDisable = false
	}
	it.DropWakes()
	it.SetHandling(record.HandlingFailed, reason, now)
	b.look().Step().ChainAdd(it, record.InboxChainEntry{
		Kind: record.ChainFailed, At: now.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: reason,
	})
}

func (b *inboxBook) FileMutedLocked(it *record.InboxItem, at time.Time, name string) {
	b.look().Step().FileMuted(it, at, &ledger.InboxMute{Name: name})
}

func (b *inboxBook) PolicyOfLocked(it *record.InboxItem) *ledger.InboxPolicy {
	return b.look().Step().Policy(it)
}

func (b *inboxBook) PolicyTwinLocked(it *record.InboxItem) string {
	return b.look().Step().PolicyTwin(it)
}

func (b *inboxBook) VisibilityWithMembersExcludedLocked(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) bool {
	return b.look().Step().Excluded(it, cfg)
}

func (b *inboxBook) NoteTierLocked(it *record.InboxItem) {
	b.look().Step().NoteTier(it)
}

func (b *inboxBook) ApplyPolicyTierLocked(it *record.InboxItem) bool {
	return b.look().Step().ApplyPolicy(it)
}

// liveItem resolves a Ref to the fixture's current live pointer for white-box assertions; tests that mutate do so
// under Hold, as before.
func (b *inboxBook) liveItem(r ledger.Ref) *record.InboxItem {
	return b.look().Step().Of(r)
}

func (b *inboxBook) WaitForOtherSideLocked(it *record.InboxItem, follow *assistantwire.InboxFollow, via string, now time.Time, loc *time.Location, clearTurn bool) {
	if it.Follow != nil {
		follow.Checks = it.Follow.Checks
	}
	follow.Due, it.Follow = false, follow
	if clearTurn && it.Agent != nil {
		it.Agent.Wake, it.Agent.Back = false, ""
	}
	it.SetHandling(record.HandlingWaiting, "", now)
	key, args := "waiting_reply", i18n.Args{"at": follow.CheckAt.In(loc).Format("01-02 15:04")}
	if follow.Who != "" {
		key, args["who"] = "waiting_who", follow.Who
	}
	b.look().Step().ChainAdd(it, record.InboxChainEntry{Kind: record.ChainWaiting, At: now.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain."+key, args), Detail: follow.Next, Via: via})
}

func (b *inboxBook) liveItems(rs []ledger.Ref) []*record.InboxItem {
	out := make([]*record.InboxItem, len(rs))
	for i, r := range rs {
		out[i] = b.liveItem(r)
	}
	return out
}
