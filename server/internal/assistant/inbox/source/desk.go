package source

import (
	"cmp"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// Window is how old unread chats and mail may be: older ones are history, not inbox.
	Window = 7 * 24 * time.Hour
	// PostSource is the source of what a conversation posts into the Inbox.
	PostSource = "assistant"

	messageText = 600 // characters of one message kept for the models
	chainMost   = 10  // messages a received entry of an item's history carries
	chainText   = 200 // characters of one
)

// Host is what the sources need of the flows around them. Its methods are called under the ledger's hold.
type Host interface {
	// OwnerActive notes that the owner wrote in a chat themselves.
	OwnerActive(chat string, at, now time.Time)
	// Claim is the stable id of an event a source tells more than once.
	Claim(event string) string
}

// What a desk and a pass can do includes the directory's and the step's, whose fields stay their own.
type (
	directory = Directory
	step      = ledger.Step
)

// Desk takes what the sources hand over into the Inbox's items. What it keeps itself has its own lock, taken after the
// ledger's.
type Desk struct {
	*directory
	book  *ledger.Book
	host  Host
	rules SourceRulesFunc

	mu       sync.Mutex
	states   EntityStates // the running round's
	captures bool         // whether arrivals go to the routing outbox
	// readErrs: the sources the last round could not read, by id, as a short code (assistantwire.ReadFailed…): the apps
	// say which one is behind. mailErrs: the same of the mail accounts, by account id, after the transient-failure grace
	// rounds. Memory only.
	readErrs  map[string]string
	mailErrs  map[string]assistantwire.InboxMailFailed
	mailFails map[string]int // consecutive failed mail rounds, capped at MailNoticeFailures
	// asked: when the mail of an open mail item off its account's page was last looked up, by item id: the lookups take
	// the longest unasked first. Memory only.
	asked map[string]time.Time
	// baselines: by mail folder key, the baseline, UIDVALIDITY and generation (mailBaseline), stored when dirty.
	baselines map[string]uint32
	dirty     bool

	settling settling
}

func NewDesk(book *ledger.Book, host Host, rules SourceRulesFunc) *Desk {
	return &Desk{directory: NewDirectory(), book: book, host: host, rules: rules, asked: map[string]time.Time{}, baselines: map[string]uint32{},
		settling: settling{asked: map[string]time.Time{}, seen: map[string]string{}}}
}

// Pass is one step of a collection at the desk.
type Pass struct {
	*step
	d       *Desk
	dir     *Directory
	states  EntityStates
	capture bool
}

// At is the desk's pass over a step under way.
func (d *Desk) At(s *ledger.Step) *Pass {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &Pass{step: s, d: d, dir: d.directory, states: d.states, capture: d.captures}
}

// collect is one of the running collection's own, and aside one that only looks or that belongs to another flow.
func (d *Desk) collect(run func(*Pass)) {
	d.aside(func(b *Pass) {
		defer b.SettleRound()
		run(b)
	})
}

func (d *Desk) aside(run func(*Pass)) { d.book.Step(func(s *ledger.Step) { run(d.At(s)) }) }

// Capture says whether arrivals go to the routing outbox, and how the ends of things outside settle other items until
// EndRound.
func (d *Desk) Capture(on bool, states EntityStates) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.captures, d.states = on, states
}

func (d *Desk) EndRound() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states = EntityStates{}
}

func (b *Pass) name(source string) string { return b.dir.Name(b.UserLang(), source) }

// enter adds a new item; from is the connector it came through, whose new items wait for the model when it is a plugin's.
func (b *Pass) enter(from string, it *record.InboxItem) {
	if !b.dir.Extension(from) {
		from = ""
	}
	b.Add(it, from)
}

// ByRules is an item's reason when its rules, not the model, filed it.
func ByRules(lang i18n.Lang) string { return i18n.T(lang, "assistant-inbox.by_rules") }

// RuleTier is the tier an item's source gives it without the model.
func (d *Directory) RuleTier(it *record.InboxItem) string {
	connRule := cmp.Or(it.Connector, &assistantwire.InboxConnector{}).RuleTier
	docNotice, momentNotice := cmp.Or(it.Doc, &assistantwire.InboxDoc{}).Notice, cmp.Or(it.Moment, &assistantwire.InboxMoment{}).Notice
	return inboxcontext.RuleTier(it.Connector != nil, connRule, d.Extension(it.Source), d.Builtin(it.Source),
		it.Kind, it.Lark != nil && it.Lark.AtMe, docNotice, momentNotice, it.Mail != nil && it.Mail.Direct)
}

// Things takes a connector's things: moved are a migrated connector's that keep the items' own blocks, the others become
// generic items.
func (d *Desk) Things(source, name string, things, moved []connector.InboxThing, now time.Time, trusted bool) (changed []ledger.Ref) {
	d.collect(func(b *Pass) {
		items := append(b.ApplyConnector(source, name, things, now, trusted), b.ApplyMigrated(source, moved, now)...)
		changed = refsOf(b, items)
	})
	return changed
}

// OpenThreads are the threads of a connector's open items, and Over files those its rules leave out now, each with why.
func (d *Desk) OpenThreads(source string) (threads []string) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if it.Source == source && it.Connector != nil && it.Open() {
				threads = append(threads, it.Connector.Thread)
			}
		})
	})
	return threads
}

func (d *Desk) Over(source string, why map[string]string, now time.Time) (changed []ledger.Ref) {
	d.collect(func(b *Pass) {
		var items []*record.InboxItem
		b.Kept(func(it *record.InboxItem) {
			if it.Source != source || it.Connector == nil || !it.Open() {
				return
			}
			if reason, ok := why[it.Connector.Thread]; ok && !it.KeepExternalDecision() {
				b.RoundWrite(it)
				b.File(it, now, "read")
				it.Reason = reason
				items = append(items, it)
			}
		})
		changed = refsOf(b, items)
	})
	return changed
}

// RecordReads keeps which of a round's sources could not be read: a source read now (or off) is cleared, one that failed
// is marked, one the hub no longer has goes, the others keep theirs. The mail accounts are a mail round's (those it names
// as failed; a round without mail keeps them, and they go with mail itself). It says whether that changed.
func (d *Desk) RecordReads(r assistantwire.InboxRound) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	next, changed := inboxview.ReadErrorsAfterRound(d.readErrs, r)
	d.readErrs = next
	mailChanged := d.recordMailReads(r)
	return changed || mailChanged
}

// ReadErrors are the sources and the mail accounts that could not be read.
func (d *Desk) ReadErrors() (sources map[string]string, mail map[string]assistantwire.InboxMailFailed) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.readErrs), maps.Clone(d.mailErrs)
}

// refsOf and itemsOf convert between the ledger's identity credentials and the live items only inside a step.
func refsOf(b *Pass, items []*record.InboxItem) []ledger.Ref {
	out := make([]ledger.Ref, len(items))
	for i, it := range items {
		out[i] = b.Ref(it)
	}
	return out
}

func itemsOf(b *Pass, refs []ledger.Ref) []*record.InboxItem {
	out := make([]*record.InboxItem, 0, len(refs))
	for _, r := range refs {
		if it := b.Of(r); it != nil {
			out = append(out, it)
		}
	}
	return out
}
