package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

type channelSink interface {
	answer(ctx context.Context, r *channel.Run, answer, note string, took time.Duration, final, quiet bool, end channel.End) error
}
type channelProgress interface {
	// draws: the channel shows r's progress; one that cannot only has "typing".
	draws(ctx context.Context, r *channel.Run) bool
	progress(ctx context.Context, r *channel.Run, took time.Duration, steps []string, live string)
	// folded reports o went into a later run; state is what this sink kept of it, nil for nothing.
	folded(ctx context.Context, o *channel.Run, state any)
}
type channelRecall interface {
	recalled(ctx context.Context, m channel.Folded)
}
type channelTyping interface {
	typing(ctx context.Context, on bool)
}

func (s *Service) nativeBot(ctx context.Context) bool {
	v, _ := s.messageChannel(ctx, channel.Feishu)
	return v.Source == channel.SourceBuiltin
}

func (s *Service) sinkFor(ctx context.Context, id string) (channelSink, error) {
	v, err := s.messageChannel(ctx, id)
	switch v.Source {
	case channel.SourceBuiltin:
		return feishuSink{s}, nil
	case channel.SourcePlugin:
		return extensionSink{s: s, id: id}, nil
	}
	return nil, err
}

func (s *Service) finishUnrelatedChannelRun(id string) {
	if t, ok := s.channels().Turn(id); ok {
		s.finishChannelRun(t, &channel.Result{Quiet: true, End: channel.EndUnrelated})
	}
}
func (s *Service) endHeldChannelRuns(machine, session string) {
	for _, id := range channelpace.HeldRunIDs(s.channels().Runs(""), machine, session) {
		s.finishUnrelatedChannelRun(id)
	}
}

// followChannelRun tells the sink of the runs t's answer covers too; only one whose progress this ended is told.
func (s *Service) followChannelRun(t *channelbook.Turn, folded []channelbook.Folded) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sink, _ := s.sinkFor(ctx, t.Channel())
	fs, shows := sink.(channelProgress)
	for _, f := range folded {
		if f.Stop() && shows {
			o := f.Run()
			fs.folded(ctx, &o, f.Sink())
		}
	}
	s.channels().NoteConversation(t.Channel(), t.Machine(), t.Session())
	s.channelsChanged()
	if ts, ok := sink.(channelTyping); ok {
		ts.typing(ctx, true)
	}
}
func (s *Service) sweepChannelRuns() {
	lost := s.channels().Lost()
	if len(lost) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), channelpace.SlotCallTimeout)
	defer cancel()
	for _, t := range lost {
		if s.sinkReady(ctx, t.Channel()) {
			go s.watchChannelRun(t)
		}
	}
}
func (s *Service) sinkReady(ctx context.Context, id string) bool {
	sink, _ := s.sinkFor(ctx, id)
	if _, native := sink.(feishuSink); native {
		st, err := s.larkModule().StatusKept(ctx)
		return err == nil && st.Ready
	}
	return sink != nil
}

// FindInterruptibleRun returns the /stop callback for the live run matching match, or nil when none is interruptible.
func (h larkHost) FindInterruptibleRun(match func(*channel.Run) bool) func(proto.Session, func(string) string) {
	return h.s.channels().Interruptible(match)
}

// stopOutcome is what interrupting the current turn came to; the caller renders /stop or the card toast.
type stopOutcome struct {
	kind    string // success | info | error
	message string
}

func (s *Service) turnPending(machine, session string) bool {
	return session != "" && channelpace.PendingTurn(s.channels().Runs(channel.Feishu), machine, session)
}
func (s *Service) interruptBotConversation(ctx context.Context, rt resolvedTarget) stopOutcome {
	l := s.botLang(ctx)
	err := s.call(ctx, rt.machine, "session.interrupt", map[string]any{"session_id": rt.session.SessionID}, nil)
	kind, message := channelpace.StopNotice(l, rt.label, err)
	return stopOutcome{kind: kind, message: message}
}
