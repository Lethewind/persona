package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"time"
)

type channelSink interface {
	answer(ctx context.Context, r *channel.Run, answer, note string, took time.Duration, final, quiet bool, end channel.End) error
}
type channelProgress interface {
	progress(ctx context.Context, r *channel.Run, took time.Duration, steps []string, live string)
	// folded reports o went into a later run; owner is its detached live state.
	folded(ctx context.Context, o *channel.Run, owner *chanLive)
}
type channelRecall interface {
	recalled(ctx context.Context, m channel.Folded)
}
type channelTyping interface {
	typing(ctx context.Context, on bool)
}

// chanLive is a run's in-memory live state (not persisted; frozen watch/delivery/recall files read its fields).
type chanLive struct {
	mu                                           chanMutex // progress write lock
	checking                                     chanMutex // checkChannelRun lock: watch loop and turn end may check at once
	steps                                        []string
	items                                        []proto.Item
	live                                         string
	stoppedCard                                  string // interrupted card; under mu, so redelivered presses act once
	heldBy                                       string // under checking: card last logged holding the run
	done                                         chan struct{}
	sink                                         any // sink-owned state (larkHost.RunState), first use; under c.mu
	from, upTo                                   int // run's own message seq once found (0: not yet); upTo last noted
	notes                                        turnread.Progress
	dirty, finished                              bool
	notFound, queued, notified, inFlightNoted    bool // located/missing-receipt/contradiction flags
	updated, checked, failing, unsettled, looked time.Time
}

// chanMutex is a mutex the watch loop can try without blocking.
type chanMutex chan struct{}

func newChanMutex() chanMutex { return make(chanMutex, 1) }
func (m chanMutex) Lock()     { m <- struct{}{} }
func (m chanMutex) Unlock()   { <-m }
func (m chanMutex) TryLock() bool {
	select {
	case m <- struct{}{}:
		return true
	default:
		return false
	}
}

var errChannelsUnread = channelpace.ErrStateUnread

func (s *Service) sinkFor(ctx context.Context, id string) (channelSink, error) {
	if id == channel.Feishu {
		return feishuSink{s}, nil
	}
	_, ok, err := s.pluginChannelNow(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return extensionSink{s: s, id: id}, nil
}

// channelRuns are channel id's runs now (copies; "" is every channel's).
func (s *Service) channelRuns(id string) []channel.Run {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(context.Background())
	return channelpace.RunSnapshots(c.st.Runs, id)
}
func (s *Service) finishUnrelatedChannelRun(id string) {
	r, _ := s.channelRunByID(id)
	if r == nil {
		return
	}
	s.finishChannelRun(r, &channel.Result{Quiet: true, End: channel.EndUnrelated})
}
func (s *Service) endHeldChannelRuns(machine, session string) {
	for _, id := range channelpace.HeldRunIDs(s.channelRuns(""), machine, session) {
		s.finishUnrelatedChannelRun(id)
	}
}
func (s *Service) startChannelRun(r *channel.Run) { s.startChannelRunForBinding(r, nil) }

// startChannelRunForBinding records the run only when its sending binding is current; sequence is channelpace.StartRun.
func (s *Service) startChannelRunForBinding(r *channel.Run, binding *threadBindingRef) {
	channelpace.StartRun(context.Background(), channelPorts{s}, r, func() bool {
		return binding == nil || s.chans.bindingCurrent(*binding)
	})
}
func (c *channelsBook) foldChannelRun(r *channel.Run) ([]*channel.Run, []*channel.Run) {
	return channelpace.FoldRuns(r, c.st.Runs, c.answering)
}
func (c *channelsBook) detachFoldedChannelRuns(folded []*channel.Run) map[string]*chanLive {
	gone := map[string]*chanLive{}
	for _, o := range folded {
		if p := c.live[o.ID]; p != nil {
			gone[o.ID] = p
			delete(c.live, o.ID)
		}
	}
	return gone
}
func (p *chanLive) stop() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return false
	}
	p.finished = true
	close(p.done)
	return true
}

// followChannelRun keeps the root *chanLive folded dispatch; the keep/stop decision is channelpace.FoldFollow.
func (s *Service) followChannelRun(r *channel.Run, folded []*channel.Run, gone map[string]*chanLive) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sink, _ := s.sinkFor(ctx, r.Channel)
	for _, o := range folded {
		p := gone[o.ID]
		stopped := p != nil && p.stop()
		if fs, ok := sink.(channelProgress); ok && channelpace.FoldFollow(ok, p != nil, stopped) {
			fs.folded(ctx, o, p)
		}
	}
	s.noteChannelConversation(r.Channel, r.MachineID, r.SessionID)
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok {
		ts.typing(ctx, true)
	}
	go s.watchChannelRun(r)
}
func (s *Service) channelRunByID(id string) (*channel.Run, *chanLive) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	return channelpace.FindRun(c.st.Runs, id), c.live[id]
}
func (s *Service) runExts(r *channel.Run, keys ...string) map[string]string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	return channelpace.ExtValues(r, keys...)
}
func (s *Service) setRunExt(r *channel.Run, key, value string) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	channelpace.SetExt(r, key, value)
	s.saveChannelStateLocked()
}
func (s *Service) sweepChannelRuns() {
	c := &s.chans
	c.mu.Lock()
	s.loadChannelStateLocked(context.Background())
	lost := channelpace.LostRuns(c.st.Runs, func(id string) bool { return c.live[id] != nil })
	c.mu.Unlock()
	channelpace.DispatchLost(lost, s.sinkReady, func(r *channel.Run) { go s.watchChannelRun(r) })
}
func (s *Service) sinkReady(ctx context.Context, id string) bool {
	if id == channel.Feishu {
		st, err := s.larkModule().StatusKept(ctx)
		return err == nil && st.Ready
	}
	_, ok := s.pluginChannel(ctx, id)
	return ok
}
func (s *Service) forgetChannelTurns(id string) error {
	return channelpace.ForgetTurns(context.Background(), channelPorts{s}, id)
}
func (s *Service) channelWaiting(id string) channel.Waiting {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	s.loadChannelStateLocked(context.Background())
	return channelpace.WaitingFor(c.st.Runs, c.st.Asks, id)
}

var errCannotSend = pushrefuse.ErrCannotSend
var errNoChannel = pushrefuse.ErrNoChannel

func (s *Service) chansNow() time.Time {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clock()
}

var unreachable = channelpace.Unreachable

const cotItemsMost = 2000

func (s *Service) runExt(r *channel.Run, key string) string { return s.runExts(r, key)[key] }
func (s *Service) runItems(id string) (*chanLive, []proto.Item) {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.live[id]
	if p == nil {
		return nil, nil
	}
	return p, channelpace.CopyItems(p.items)
}
func (s *Service) runSteps(id string) []string {
	c := &s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[id]; p != nil {
		return channelpace.CopyStrings(p.steps)
	}
	return nil
}

// channelPorts run-flow adapter: locks, the store assertion and the map payload stay root.
func (p channelPorts) RunSlotsLocked() []*channel.Run     { return p.s.chans.st.Runs }
func (p channelPorts) AnchorLocked() channelroute.Anchors { return p.s.chans.st.ChannelAnchor }
func (p channelPorts) AnsweringLocked() map[string]bool   { return p.s.chans.answering }
func (p channelPorts) NotifyMCPChanges()                  { p.s.mcpChanges.Notify() }
func (p channelPorts) SaveForget(_ context.Context, id string, runs []*channel.Run, asks []*channel.Ask, anchors channelroute.Anchors) error {
	c := &p.s.chans
	state := c.st
	state.Runs, state.Asks, state.ChannelAnchor = runs, asks, anchors
	if st := p.s.store(); st != nil {
		wctx, cancel := context.WithTimeout(context.Background(), channelpace.ForgetTimeout)
		defer cancel()
		var writeErr error
		if q, ok := st.(channelAdmissionStore); ok && id != channel.Feishu {
			writeErr = q.CancelChannelAdmissions(wctx, id, map[string]any{channelsStateKey: state})
		} else {
			writeErr = st.PutSetting(wctx, channelsStateKey, state)
		}
		if writeErr != nil {
			return writeErr
		}
	}
	c.st = state
	c.bindings.invalidate(id)
	delete(c.lastEnded, id)
	c.list, c.listAt = nil, time.Now()
	return nil
}
func (p channelPorts) CommitStart(next []*channel.Run, folded []*channel.Run) any {
	c := &p.s.chans
	c.st.Runs = next
	gone := c.detachFoldedChannelRuns(folded)
	_ = p.s.saveChannelStateLocked()
	return gone
}
func (p channelPorts) FollowRun(r *channel.Run, folded []*channel.Run, gone any) {
	p.s.followChannelRun(r, folded, gone.(map[string]*chanLive))
}
