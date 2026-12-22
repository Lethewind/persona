package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/channel"
)

// The channels (docs/extensions/channels.md): the ways of talking to Persona from a chat app — the Feishu bot (feishu*.go) and
// the bots plugins contribute (the channel extension point, channels_plugin.go). A message from a channel goes into the
// conversation the channel talks to, the turn is followed and its answer sent back the same way (channels_runs.go);
// what is asked in a conversation a channel drives goes there too. All of that is the assistant's. The hub keeps the
// transport — the open platform's long connection, pairing, the plugins' programs — hands the assistant what comes in
// (channels.receive, feishu.message, feishu.card_action) and posts what it is given (app.call feishu.*, channels.*).
// While the assistant is not connected the hub answers the owner's messages "the assistant can't be reached right now" itself.

// The channels' state: each plugin channel's settings and the conversations its messages went to lately (channels),
// the runs, the asks waiting in text and the messages taken (channels.state). The same keys the hub kept before; only
// the assistant reads and writes them now.
const (
	channelsKey      = "channels"
	channelsStateKey = "channels.state"
)

type channelPrefs struct {
	Target          *channel.Target    `json:"target,omitempty"`
	ThreadMode      channel.ThreadMode `json:"thread_mode,omitempty"`
	ThreadIdleHours int                `json:"thread_idle_hours,omitempty"`
	Features        map[string]bool    `json:"features,omitempty"`
	// RoutingVersion advances on every accepted settings PUT, including a no-op.
	RoutingVersion uint64 `json:"routing_version,omitempty"`
	// Recent are the conversations its messages went to lately (newest first, a few).
	Recent []channel.Conversation `json:"recent,omitempty"`
	// Threads is the legacy storage format and the projection for older managers.
	Threads map[string]*channelThread `json:"threads,omitempty"`
	// ThreadTopics owns topic identities, alias indexes and their current conversation bindings.
	ThreadTopics *channelThreadTopics `json:"thread_topics,omitempty"`
	legacyTopics bool
}

const channelRecentKeep = 5

type channelsState struct {
	Runs []*channel.Run `json:"runs,omitempty"`
	Asks []*channel.Ask `json:"asks,omitempty"`
	// Seen are, by channel, the ids of the latest messages taken (the chat apps deliver some again).
	Seen          map[string][]string  `json:"seen,omitempty"`
	ChannelAnchor channelroute.Anchors `json:"channel_anchor,omitempty"`
}

// channelsBook is the channels' state in memory.
type channelsBook struct {
	// routingMu serializes channel settings snapshots and writes, including calls to the transport manager.
	// Take it before mu, which transport callbacks and channel bookkeeping can acquire independently.
	routingMu sync.Mutex
	mu        sync.Mutex
	bindings  channelpace.BindingQueue
	// Load pending receipts before admitting new traffic so alias joins and pruning
	// see the same queues after a restart.
	admissionsLoaded bool
	admissions       map[int64]struct{}
	noticeSweep      sync.Mutex
	loaded           bool
	prefs            map[string]*channelPrefs
	// st is what the runs wait on (channels_runs.go), loaded apart from prefs.
	st         channelsState
	stLoaded   bool
	settlement *channelSettlementFence // unresolved receipt transaction; neither whole-row projection is writable
	live       map[string]*chanLive    // run id -> its live progress (not persisted)
	// A topic tool can arrive before the node acknowledges the message that prompted it.
	topicStarting map[string]chan struct{}
	// answered: conversation -> when its last run was answered (no "finished" push, no mirror for it)
	answered map[[2]string]time.Time
	// notified: channel + conversation (machine, session) -> when its notify_user copy arrived
	notified map[[3]string]time.Time
	// answering: the runs whose answer is going out now (finishChannelRun): a later message is not folded into them
	answering map[string]bool
	// follows: how many runs follow each conversation (session.follow)
	follows map[[2]string]int
	// followRetry: the followed conversations whose session.follow failed -> when a run's watcher asks again
	followRetry map[[2]string]time.Time
	// announced: the cards this process heard of (interaction.announced, or pending when it first connected); one
	// that came while it was not connected is taken when it is back (channelsCatchUp). announcedOccurrence
	// distinguishes a same-ID replacement. A missing timestamp is legacy/held ID-only bookkeeping.
	announced           map[string]bool
	announcedOccurrence map[string]time.Time
	connected           bool
	// ended: the cards that ended lately (interaction.ended), by when: one still being sent to a channel then is closed
	// (or not asked) as soon as it is out. endedOccurrence distinguishes a same-ID replacement.
	ended           map[string]time.Time
	endedOccurrence map[string]time.Time
	// lastEnded: channel -> the latest text ask there that ended without being answered there (answered in the app,
	// in a terminal, withdrawn), by when: a late reply to it is told so instead of going into the conversation.
	lastEnded map[string]endedAsk
	// list is the hub's list of the channels, kept a moment (the runs look at it every second).
	list   []channel.View
	listAt time.Time
	now    func() time.Time // tests
}

func (c *channelsBook) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// A delivered transaction writes channels.state and any channel binding together. Until that
// transaction ends, neither the old books nor the dispatch proposal is safe to write back.
// Only runs that might have folded are taken out of circulation; all other live pointers stay put.
type channelSettlementFence struct {
	before int64               // pre-write state revision, or -1 for a legacy store
	owners map[string]struct{} // the new run and any runs it would replace
	dirty  bool                // an unrelated live run or ask needs saving after reconciliation
}

func (s *Service) recoverChannelSettlementLocked(ctx context.Context) bool {
	c := &s.chans
	f := c.settlement
	if f == nil {
		return true
	}
	st, ok := s.store().(channelAdmissionStore)
	if !ok {
		return false
	}
	if f.before >= 0 {
		if err := settings.WaitForWrite(ctx, st, channelsStateKey, f.before); err != nil {
			return false
		}
	}
	read, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Read the committed owners and reply refs. After WaitForWrite, only a
	// rolled-back first insert can leave the zero value as the durable state.
	var stored channelsState
	if found, err := st.Setting(read, channelsStateKey, &stored); err != nil || (!found && f.before != 0) {
		return false
	}
	for _, r := range stored.Runs {
		if _, affected := f.owners[r.ID]; affected {
			c.st.Runs = append(c.st.Runs, r)
			go s.watchChannelRun(r)
		}
	}
	// The next admission persists the whole state. Recover reply destinations from the
	// same committed row as their owners before allowing any of those writes.
	newConversation := len(stored.ChannelAnchor) > len(c.st.ChannelAnchor)
	c.st.ChannelAnchor = stored.ChannelAnchor
	c.settlement, c.stLoaded = nil, true
	if newConversation {
		s.mcpChanges.Notify()
	}
	if f.dirty {
		s.saveChannelStateLocked()
	}
	s.channelsChanged()
	return true
}

func (s *Service) loadChannelsLocked(ctx context.Context) {
	c := &s.chans
	if !s.recoverChannelSettlementLocked(ctx) || c.loaded {
		return
	}
	c.prefs = map[string]*channelPrefs{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, channelsKey, &c.prefs); err != nil {
			s.logf("channels: load: %v", err)
			return // not marked loaded: the next look tries again
		}
	}
	if c.prefs == nil {
		c.prefs = map[string]*channelPrefs{}
	}
	for _, p := range c.prefs {
		if p != nil && p.ThreadTopics == nil && len(p.Threads) > 0 {
			p.ThreadTopics = channelroute.RestoreTopics(p.Threads, newChannelTopicID())
			p.legacyTopics = true
		}
	}
	c.loaded = true
}

var errChannelSettingsWrite = errors.New("channel settings could not be saved")

// saveChannelsLocked stages one channel's replacement while the book is locked and restores its previous entry
// on a failed write. Callers must copy any map or slice they edit before passing the replacement here.
func (s *Service) saveChannelsLocked(id string, next channelPrefs) error {
	c := &s.chans
	if !c.loaded {
		return errChannelsUnread
	}
	previous, existed := c.prefs[id]
	next.Threads = channelroute.LegacyBindings(next.ThreadTopics)
	next.legacyTopics = false
	c.prefs[id] = &next
	st := s.store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, channelsKey, c.prefs); err != nil {
		if existed {
			c.prefs[id] = previous
		} else {
			delete(c.prefs, id)
		}
		s.logf("channels: save: %v", err)
		return fmt.Errorf("%w: %w", errChannelSettingsWrite, err)
	}
	return nil
}

func (c *channelsBook) prefsForUpdate(id string) channelPrefs {
	if p := c.prefs[id]; p != nil {
		return *p
	}
	return channelPrefs{}
}

func (c *channelsBook) prefsWith(id string, next channelPrefs) map[string]*channelPrefs {
	prefs := make(map[string]*channelPrefs, len(c.prefs)+1)
	for k, v := range c.prefs {
		prefs[k] = v
	}
	next.Threads = channelroute.LegacyBindings(next.ThreadTopics)
	next.legacyTopics = false
	prefs[id] = &next
	return prefs
}

// channelPrefLocked is channel id's settings (created on first use; the caller holds s.chans.mu).
func (s *Service) channelPrefLocked(id string) *channelPrefs {
	p := s.chans.prefs[id]
	if p == nil {
		p = &channelPrefs{}
		s.chans.prefs[id] = p
	}
	if p.Features == nil {
		p.Features = map[string]bool{}
		for k, v := range channel.DefaultFeatures {
			p.Features[k] = v
		}
	}
	return p
}

// loadChannelStateLocked reads the runs once (the caller holds s.chans.mu); the runs an older hub kept in the Feishu
// bot's state come over the first time.
//
// The state is decoded into a fresh value, never into c.st: runs and asks started while it could not be read are
// already in c.st, and their watchers read them without the lock. Decoding in place would reuse those pointers and
// write the stored runs' fields over them. They are kept next to what was stored instead.
func (s *Service) loadChannelStateLocked(ctx context.Context) {
	c := &s.chans
	if !s.recoverChannelSettlementLocked(ctx) || c.stLoaded {
		return
	}
	var stored channelsState
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, channelsStateKey, &stored); err != nil {
			s.logf("channels: load state: %v", err)
			return
		}
	}
	if stored.Seen == nil {
		stored.Seen = map[string][]string{}
	}
	var kept, asks int
	stored.Runs, kept = channelroute.RestoreRuns(stored.Runs, c.st.Runs)
	stored.Asks, asks = channelroute.RestoreAsks(stored.Asks, c.st.Asks)
	c.st = stored
	c.stLoaded = true
	if kept+asks > 0 {
		s.saveChannelStateLocked()
		s.logf("channels: %d runs and %d asks started while the state was unreadable kept", kept, asks)
	}
	if old := s.larkModule().LegacyRuns(ctx); len(old) > 0 {
		c.st.Runs = append(c.st.Runs, old...)
		s.saveChannelStateLocked()
		s.logf("channels: %d waiting turns of the Feishu bot moved to the channels' runs", len(old))
	}
}

// saveChannelStateLocked writes the runs, asks and seen messages, once they were read (the same as the settings).
func (s *Service) saveChannelStateLocked() error {
	if pending := s.chans.settlement; pending != nil {
		pending.dirty = true
		return errChannelsUnread
	}
	st := s.store()
	if st == nil || !s.chans.stLoaded {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, channelsStateKey, s.chans.st); err != nil {
		s.logf("channels: save state: %v", err)
		return err
	}
	return nil
}

func (s *Service) setChannelTarget(ctx context.Context, binding threadBindingRef, target channel.Target) error {
	c := &s.chans
	c.routingMu.Lock()
	defer c.routingMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bindingCurrent(binding) {
		return nil
	}
	s.loadChannelsLocked(ctx)
	p := c.prefsForUpdate(binding.channel)
	p.Target = &target
	return s.saveChannelsLocked(binding.channel, p)
}

// noteChannelConversation remembers that channel id's message went to a conversation (the detail's recent list, the
// conversation's source marks).
func (s *Service) noteChannelConversation(id, machine, session string) {
	c := &s.chans
	c.mu.Lock()
	s.loadChannelsLocked(context.Background())
	p := c.prefsForUpdate(id)
	p.Recent = slices.DeleteFunc(slices.Clone(p.Recent), func(x channel.Conversation) bool { return x.MachineID == machine && x.SessionID == session })
	p.Recent = append([]channel.Conversation{{MachineID: machine, SessionID: session, At: time.Now().UTC()}}, p.Recent...)
	if len(p.Recent) > channelRecentKeep {
		p.Recent = p.Recent[:channelRecentKeep]
	}
	_ = s.saveChannelsLocked(id, p) // Recent is bookkeeping for a message that already went through.
	c.mu.Unlock()
}

// channelsReport is what the hub shows of the channels (Snapshot.Channels): the channels each conversation's messages
// came from, the conversations a channel's turn is followed in or was answered in within the hour; nil while the
// state can't be read.
func (s *Service) channelsReport() *ChannelsReport {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := context.Background()
	s.loadChannelsLocked(ctx)
	s.loadChannelStateLocked(ctx)
	if !c.loaded || !c.stLoaded {
		return nil
	}
	out := &ChannelsReport{Marks: []ChannelMark{}, Turns: []ChannelTurn{}}
	type mark struct {
		id string
		at time.Time
	}
	marks := map[[2]string][]mark{}
	for id, p := range c.prefs {
		for _, r := range p.Recent {
			k := [2]string{r.MachineID, r.SessionID}
			marks[k] = append(marks[k], mark{id, r.At})
		}
	}
	for k, ms := range marks {
		slices.SortFunc(ms, func(a, b mark) int {
			if n := b.at.Compare(a.at); n != 0 {
				return n
			}
			return compareStrings(a.id, b.id)
		})
		m := ChannelMark{MachineID: k[0], SessionID: k[1]}
		for _, x := range ms {
			m.Channels = append(m.Channels, x.id)
		}
		out.Marks = append(out.Marks, m)
	}
	busy := map[[2]string]bool{}
	for _, r := range c.st.Runs {
		k := [2]string{r.MachineID, r.SessionID}
		if !r.ReceiptPending && !busy[k] {
			busy[k] = true
			out.Turns = append(out.Turns, ChannelTurn{MachineID: k[0], SessionID: k[1]})
		}
	}
	now := c.clock()
	for k, at := range c.answered {
		if now.Sub(at) > time.Hour {
			delete(c.answered, k)
			continue
		}
		if !busy[k] {
			out.Turns = append(out.Turns, ChannelTurn{MachineID: k[0], SessionID: k[1], Answered: at.UTC()})
		}
	}
	slices.SortFunc(out.Marks, func(a, b ChannelMark) int {
		return compareStrings(a.MachineID+"/"+a.SessionID, b.MachineID+"/"+b.SessionID)
	})
	slices.SortFunc(out.Turns, func(a, b ChannelTurn) int {
		return compareStrings(a.MachineID+"/"+a.SessionID, b.MachineID+"/"+b.SessionID)
	})
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// channelsChanged reports the snapshot again: the hub shows the channels' marks and turns from it.
func (s *Service) channelsChanged() { go s.publish(context.Background()) }

// channelLoop retries queue recovery and restores turns whose watcher was lost.
func (s *Service) channelLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.recoverChannelAdmissions(ctx)
		s.sweepChannelRuns()
	}
}
