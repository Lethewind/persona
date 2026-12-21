package assistant

import (
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/channelimages"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"strings"
	"time"
)

// The channels plugins contribute (the channel extension point, docs/extensions/channels.md "Contributing a channel"): the program
// talks to its chat app through the hub — the owner's messages come as channels.receive, what is sent goes as
// channels.send — and everything else is here: commands, where a message goes, the turn (channels_runs.go), what is
// asked answered in text, pushes and the sync mirror.
// channelSend sends text to channel id's owner: in pieces its messages hold, each once by its ref. To a channel that
// sends pictures, an answer's or a push's pictures on lines of their own go with the last piece.
func (s *Service) channelSend(ctx context.Context, id, ref, text, kind, replyTo string) error {
	return s.channelSendFrom(ctx, id, channel.SendParams{Ref: ref, Text: text, Kind: kind, ReplyTo: replyTo}, "", proto.ToneCardRef{}, nil)
}

// channelSendFrom is channelSend for an answer of a conversation on machine, whose pictures may also be files there,
// written with tone card card (the ledger row of a mention channel's answer names it).
func (s *Service) channelSendFrom(ctx context.Context, id string, reply channel.SendParams, machine string, card proto.ToneCardRef, current func() bool) error {
	v, ok, err := s.pluginChannelNow(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w %s", errNoChannel, id)
	}
	collect := func(text string) (string, []channel.Blob) {
		var local channelimages.Root
		if reply.Kind == channel.OutAnswer && v.Kind != channel.KindMention {
			local = s.channelLocalRoot(ctx, machine)
		}
		return channelimages.Collect(ctx, id, text, s.lang(ctx), local, s.remoteImages, s.channelPicture, s.logf)
	}
	return channelroute.SendPieces(v, reply, card, collect, func(params map[string]any) error {
		if current != nil && !current() {
			return errChannelAdmissionChanged
		}
		err := s.appCall(ctx, AppChannels, ChannelsSend, params, nil)
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == CodeCannotSend {
			return cannotSendError{msg: strings.TrimSpace(re.Message)}
		}
		return err
	})
}
func (s *Service) channelLocalRoot(ctx context.Context, machine string) channelimages.Root {
	if d, ok := s.device(ctx, machine); ok && d.Kind == "local" {
		return channelimages.NewRoot(s.assistantCwd(d), d.Home)
	}
	return channelimages.Root{}
}

// channelTell sends a line to channel id's owner, logging a failure (never the text).
func (s *Service) channelTell(ctx context.Context, id, replyTo, text, kind string) error {
	err := s.channelSend(ctx, id, randomHex(8), text, kind, replyTo)
	if err != nil {
		s.logf("channels: %s: send: %v", id, err)
	}
	return err
}

// extensionSink is a plugin's channel as the pipeline's sink: text, and "typing" when it has it.
type extensionSink struct {
	s  *Service
	id string
}

// answer sends the answer in the pieces the channel takes, each by its ref: tried again (an error) unless there is
// nowhere to send it (cannot_send, the channel gone).
func (e extensionSink) answer(ctx context.Context, r *channel.Run, answer, note string, _ time.Duration, _, quiet bool, _ channel.End) error {
	exts := e.s.runExts(r, channelpace.AnswerExtKeys...)
	return channelpace.AnswerSink(ctx, e.id, r, answer, note, quiet, exts,
		func(ctx context.Context, p channel.SendParams, machine string, card proto.ToneCardRef) error {
			return e.s.channelSendFrom(ctx, e.id, p, machine, card, nil)
		}, e.s.logf)
}
func (e extensionSink) typing(ctx context.Context, on bool) {
	if v, ok := e.s.pluginChannel(ctx, e.id); ok && v.Capabilities.Typing {
		_ = e.s.appCall(ctx, AppChannels, ChannelsTyping, map[string]any{"channel": e.id, "on": on}, nil)
	}
}

// --- a message from the owner ---
// receiveChannelMessage takes one of the owner's messages: a command, the answer to what was asked, or a message for the
// conversation the channel talks to.
// action is the owner's action the hub handed over with it: what it answers, it answers with that.
func (s *Service) receiveChannelMessage(ctx context.Context, binding threadBindingRef, m channel.Message, action string, delivery *channelDelivery) (*channel.Run, error) {
	hooks := s.channelReceiveHooks(ctx, &binding, m.ID, delivery)
	run, handled, err := channelpace.Receive(ctx, channelPorts{s}, bindingToChannelpace(binding), m, action, hooks)
	if err != nil {
		if errors.Is(err, channelpace.ErrAdmissionChanged) {
			return nil, errChannelAdmissionChanged
		}
		var retry *channelpace.Retry
		if errors.As(err, &retry) {
			return nil, channelDeliveryRetry{retry.Cause()}
		}
		return nil, err
	}
	if handled {
		return nil, nil
	}
	return run, nil
}

// channelReceiveHooks builds the delivery-bound callbacks the receive and command stages share. Every closure names
// the frozen root delivery type and the hub/route/checkpoint effects; channelpace owns only the ordering.
func (s *Service) channelReceiveHooks(ctx context.Context, binding *threadBindingRef, messageID string, delivery *channelDelivery) channelpace.ReceiveHooks {
	reply := func(t string) {
		if delivery == nil {
			_ = s.channelTell(ctx, binding.channel, messageID, t, channel.OutNote)
		} else if delivery.notice == "" {
			delivery.notice = t
		} else {
			delivery.notice += "\n\n" + t
		}
	}
	commandReply := func(t string) {
		if s.threadBindingCurrent(*binding) {
			if delivery != nil {
				delivery.notice = t
			} else {
				_ = s.channelTell(ctx, binding.channel, messageID, t, channel.OutNote)
			}
		}
	}
	applyRoute := func(target string) (channelpace.Binding, error) {
		var err error
		if delivery != nil {
			err = s.applyChannelRouteCommand(ctx, binding, delivery, target)
		} else if target == channel.TargetNew && binding.isThread() {
			err = s.resetThreadBinding(binding)
		} else {
			err = s.setChannelTarget(ctx, *binding, channel.Target{Kind: target})
		}
		// The route op refreshes the root ref's generation in place; hand the refreshed value back so channelpace's
		// snapshot matches the pointer HEAD's post-command currency check read.
		return bindingToChannelpace(*binding), err
	}
	var singleUseCheckpoint, commandCheckpoint func() error
	if delivery != nil {
		// Read the generation at checkpoint time, not when the hooks are built: a threaded "/new <answer>" runs the
		// route command first and resetThreadPrefs bumps this pointer's generation, and the answer checkpoint must
		// persist that current value (matching the pre-move live read in channelAnswerAsk).
		singleUseCheckpoint = func() error {
			checkpoint := delivery.checkpoint
			checkpoint.SingleUse = true
			return s.writeChannelCheckpointLocked(ctx, delivery, binding.generation, checkpoint, nil)
		}
		commandCheckpoint = func() error {
			checkpoint := delivery.checkpoint
			checkpoint.SingleUse = true
			return s.checkpointChannelDelivery(ctx, *binding, delivery, checkpoint)
		}
	}
	forward := func(m channel.Message, v channel.View) (*channel.Run, error) {
		return s.forwardChannelMessage(ctx, *binding, v, m, delivery)
	}
	return channelpace.NewReceiveHooks(delivery != nil, reply, commandReply, applyRoute, singleUseCheckpoint, commandCheckpoint, forward)
}

// handleChannelCommand runs one of the commands every channel has; false (and the text to send on) for one it does not
// know: it may be the conversation's own (/compact).
func (s *Service) handleChannelCommand(ctx context.Context, binding *threadBindingRef, messageID, text string, plugin func() channel.View, delivery *channelDelivery) (bool, string, error) {
	h := s.channelReceiveHooks(ctx, binding, messageID, delivery)
	applyRoute := func(target string) error {
		_, err := h.ApplyRouteHook()(target)
		return err
	}
	handled, rest, err := channelpace.HandleCommand(ctx, channelPorts{s}, bindingToChannelpace(*binding), messageID, text, plugin,
		delivery != nil, h.CommandReplyHook(), applyRoute, h.CommandCheckpointHook())
	if errors.Is(err, channelpace.ErrAdmissionChanged) {
		return handled, rest, errChannelAdmissionChanged
	}
	return handled, rest, err
}
func (s *Service) channelTarget(ctx context.Context, id string) (resolvedTarget, error) {
	v, _ := s.pluginChannel(ctx, id)
	return s.channelTargetFor(ctx, id, v, channel.Message{})
}
func (s *Service) channelTargetFor(ctx context.Context, id string, v channel.View, m channel.Message) (resolvedTarget, error) {
	t, err := channelpace.TargetFor(ctx, channelPorts{s}, id, v, m)
	if err != nil {
		return resolvedTarget{}, err
	}
	return resolvedTargetFromChannelpace(t), nil
}

// channelRoute is where the accepted message goes: its thread's conversation when the channel keeps one per thread
// (a new one for the thread's first message, or when the thread's is gone), else the channel's target.
func (s *Service) channelRoute(ctx context.Context, binding threadBindingRef, v channel.View, m channel.Message) (resolvedTarget, error) {
	t, err := channelpace.Route(ctx, channelPorts{s}, bindingToChannelpace(binding), v, m)
	if err != nil {
		return resolvedTarget{}, err
	}
	return resolvedTargetFromChannelpace(t), nil
}

// forwardChannelMessage pins the destination and rendered input before any node
// write. Recovery uses the same execution identity and the original target.
func (s *Service) forwardChannelMessage(ctx context.Context, binding threadBindingRef, v channel.View, m channel.Message, delivery *channelDelivery) (*channel.Run, error) {
	turn, err := s.prepareChannelTurn(ctx, binding, v, m)
	if err != nil || turn == nil {
		return nil, err
	}
	if delivery != nil {
		if turn.Start != nil {
			if err := s.prepareChannelFirstTurn(ctx, turn.Run.MachineID, turn.Start); err != nil {
				return nil, err
			}
		}
		checkpoint := delivery.checkpoint
		checkpoint.Turn = turn
		if err := s.checkpointChannelDelivery(ctx, binding, delivery, checkpoint); err != nil {
			return nil, err
		}
	}
	return s.dispatchChannelTurn(ctx, binding, turn, false)
}
func (s *Service) prepareChannelTurn(ctx context.Context, binding threadBindingRef, v channel.View, m channel.Message) (*preparedChannelTurn, error) {
	turn, err := channelpace.BuildChannelTurn(ctx, channelPorts{s}, bindingToChannelpace(binding), v, m)
	if err != nil {
		if errors.Is(err, channelpace.ErrAdmissionChanged) {
			return nil, errChannelAdmissionChanged
		}
		return nil, err
	}
	if turn == nil {
		return nil, nil
	}
	run := turn.Run()
	if st := turn.Start(); st != nil {
		pick, _ := st.Pick().(*models.TierCandidate)
		return &preparedChannelTurn{Run: run, Start: &channelFirstTurn{
			Text: st.Text(), Images: st.Images(), Main: st.Main(), Public: st.Public(),
			DefaultTags: st.DefaultTags(), Pick: pick, Purpose: st.Purpose(),
		}}, nil
	}
	spec := turn.Send()
	p := map[string]any{"session_id": spec.SessionID(), "text": spec.Text(), "client_msg_id": spec.ClientMsgID()}
	if spec.Public() {
		p["public"] = true
	}
	if len(spec.Images()) > 0 {
		p["images"] = spec.Images()
	}
	params, err := s.SendParams(ctx, SendParams{MachineID: run.MachineID, SessionID: run.SessionID, Params: p, ChannelOwner: m.Owner == nil || *m.Owner})
	if err != nil {
		return nil, err
	}
	return &preparedChannelTurn{Run: run, Send: params}, nil
}

// sendOnce sends a message to a conversation under the hub's once-only guard (session.send_once): a message id the
// chat app delivers again is not sent twice.
func (s *Service) sendOnce(ctx context.Context, machine string, params map[string]any) error {
	return s.call(ctx, machine, DeviceSessionSendOnce, params, nil)
}

type sessionBase struct {
	seq       int
	history   string
	committed bool
}

// lastBase is the conversation's tail cursor and history generation now. When the runtime reports a lower
// committed_to_seq than to_seq (an active synthetic projection whose live steps may shrink on export), lastBase
// anchors at committed_to_seq so queued channel turns stay ahead of Base without rescanning from seq 0.
func (s *Service) lastBase(ctx context.Context, machine, sid string) sessionBase {
	var res struct {
		ToSeq          int    `json:"to_seq"`
		CommittedToSeq *int   `json:"committed_to_seq"`
		History        string `json:"history"`
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.call(cctx, machine, DeviceSessionItems, map[string]any{"session_id": sid, "limit": 1, "lazy_images": true}, &res); err != nil {
		return sessionBase{}
	}
	seq, committed := channelpace.LastBaseCursor(res.ToSeq, res.CommittedToSeq)
	return sessionBase{seq: seq, history: res.History, committed: committed}
}
func applySessionBase(r *channel.Run, b sessionBase) {
	channelpace.ApplySessionBase(r, b.seq, b.history, b.committed)
}

// lastSeq is the conversation's last line now (0 when it has none yet).
func (s *Service) lastSeq(ctx context.Context, machine, sid string) int {
	return s.lastBase(ctx, machine, sid).seq
}

// uploadBytes saves a file on a machine (its temp directory, like the app's uploads) and returns the path.
func (s *Service) uploadBytes(ctx context.Context, machine, name string, data []byte) (string, error) {
	return s.uploadBytesInto(ctx, machine, name, data, "")
}

// uploadBytesInto is uploadBytes into the node's dest ("": its temp directory; "terminal": uploads/terminal/<date>/,
// swept after 7 days, node/upload_sweep.go).
func (s *Service) uploadBytesInto(ctx context.Context, machine, name string, data []byte, dest string) (string, error) {
	var begin struct {
		UploadID string `json:"upload_id"`
	}
	params := map[string]any{"name": name, "size": len(data)}
	if dest != "" {
		params["dest"] = dest
	}
	if err := s.call(ctx, machine, "file.upload.begin", params, &begin); err != nil {
		return "", err
	}
	for off := 0; off < len(data); off += proto.UploadChunkBytes {
		end := min(off+proto.UploadChunkBytes, len(data))
		if err := s.call(ctx, machine, "file.upload.chunk", map[string]any{"upload_id": begin.UploadID, "offset": off, "data": data[off:end]}, nil); err != nil {
			_ = s.call(context.WithoutCancel(ctx), machine, "file.upload.abort", map[string]any{"upload_id": begin.UploadID}, nil)
			return "", err
		}
	}
	var out proto.UploadedFile
	if err := s.call(ctx, machine, "file.upload.end", map[string]any{"upload_id": begin.UploadID}, &out); err != nil {
		return "", err
	}
	return out.Path, nil
}

// --- what is asked, in text (asks: text) ---
// textChannels are the connected IM plugin channels with their settings: what asks, pushes and the mirror go to.
// Mention channels stay out of this proactive fan-out; only their own request/answer run uses the unified pipeline.
func (s *Service) textChannels(ctx context.Context) []channel.View {
	if err := s.ensureSettingsReadable(ctx); err != nil {
		return nil
	}
	list, err := s.channelsNow(ctx)
	if err != nil {
		return nil
	}
	var out []channel.View
	for _, v := range list {
		if v.Source == channel.SourcePlugin && v.Kind == channel.KindIM && v.State == channel.StateConnected {
			out = append(out, s.filledChannel(ctx, v))
		}
	}
	return out
}

// featureOn delegates to the shared channelpace rule; the root name stays so
// the revision and fan-out tests keep their spelling.
var featureOn = channelpace.FeatureOn

// channelDrives: channel id drives this conversation — its target, or a run of it is on it.
func (s *Service) channelDrives(ctx context.Context, id, machine, session string) bool {
	for _, r := range s.channelRuns(id) {
		if r.Drives(machine, session) {
			return true
		}
	}
	if session == "" {
		return false
	}
	rt, err := s.channelTarget(ctx, id)
	return err == nil && !rt.isNew && rt.machine == machine && rt.session.SessionID == session
}

// channelInteraction: a new card (interaction.announced): sent as text to the plugin channels that drive its
// conversation (or take every agent's).
func (s *Service) channelInteraction(ix proto.Interaction) {
	channelpace.InteractionFanout(context.Background(), channelPorts{s}, ix)
}

// channelSendTimeout is how long one channel has for what is sent to it, the hub's retries included
// (extmgr/channels_extension.go). The fan-out helper lives in channelpace and uses the same value.
const channelSendTimeout = channelpace.ChannelSendTimeout

func (s *Service) askInChannel(ctx context.Context, id string, ix proto.Interaction) {
	channelpace.AskInChannel(ctx, channelPorts{s}, id, ix)
}

// channelInteractionDone: a card is over (answered anywhere, withdrawn, expired). What was sent as text cannot be
// taken back: it only stops waiting, and a reply is then an ordinary message.
func (s *Service) channelInteractionDone(ix proto.Interaction) { s.channelInteractionEnded(ix, false) }

// channelInteractionEnded is channelInteractionDone; inChat: the card was taken back because the user wrote in the
// conversation, so their next words are no late answer to it.
func (s *Service) channelInteractionEnded(ix proto.Interaction, inChat bool) {
	channelpace.InteractionEnded(context.Background(), channelPorts{s}, ix, inChat)
}

// endedAskFor is how long a reply to a text ask that ended elsewhere is still read as a late answer to it.
const endedAskFor = channelpace.EndedAskFor

type endedAsk struct {
	ask *channel.Ask
	at  time.Time
}

// noteEndedLocked remembers a as its channel's latest ask that ended without being answered there.
func (c *channelsBook) noteEndedLocked(a *channel.Ask) {
	if c.lastEnded == nil {
		c.lastEnded = map[string]endedAsk{}
	}
	if previous, ok := c.lastEnded[a.Channel]; ok && channelpace.EndedAskStale(previous.ask, a) {
		return // a delayed terminal event must not replace a newer occurrence's late-answer marker
	}
	c.lastEnded[a.Channel] = endedAsk{ask: a, at: c.clock()}
}

// resolveInteraction answers a card as the user did in channel ch (interactions.resolve), with the owner's action the
// hub handed over with that message or press there (the hub refuses one without it, or one of another channel):
// false when it is no longer pending.
func (s *Service) resolveInteraction(ctx context.Context, ch, id string, r proto.Resolution, action string) (bool, error) {
	receipt, err := s.resolveInteractionAt(ctx, ch, id, r, action, nil)
	return receipt.OK, err
}
func (s *Service) resolveInteractionAt(ctx context.Context, ch, id string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	var res assistantwire.InteractionResolveReceipt
	params := map[string]any{"interaction_id": id, "resolution": r, "action": action, "channel": ch}
	if expected != nil {
		params["created_at"] = expected.Format(time.RFC3339Nano)
	}
	err := s.appCall(ctx, AppInteractions, InteractionsResolve, params, &res)
	return res, err
}

// clarifyInteraction sends a question through the channel's owner-action
// verification without resolving the card. The explicit reply target is the
// card's own chat/message, never the bot's currently selected conversation.
func (s *Service) clarifyInteraction(ctx context.Context, ch, id, text, clientMsgID, action, chatID, messageID string) (bool, error) {
	return s.clarifyInteractionAt(ctx, ch, id, text, clientMsgID, action, chatID, messageID, nil)
}
func (s *Service) clarifyInteractionAt(ctx context.Context, ch, id, text, clientMsgID, action, chatID, messageID string, expected *time.Time) (bool, error) {
	var res struct {
		OK bool `json:"ok"`
	}
	params := map[string]any{"interaction_id": id, "text": text, "client_msg_id": clientMsgID,
		"action": action, "channel": ch, "chat_id": chatID, "message_id": messageID}
	if expected != nil {
		params["created_at"] = expected.Format(time.RFC3339Nano)
	}
	err := s.appCall(ctx, AppInteractions, assistantwire.InteractionsClarify, params, &res)
	return res.OK, err
}

// rewindLastAnswer delegates to the shared channelpace rule; the root name is
// kept because channels_plugin_test calls it directly.
var rewindLastAnswer = channelpace.RewindLastAnswer

// --- pushes and the sync mirror ---
// channelPush sends what notify_user pushed to the phone to the plugin channels with pushes on too.
func (s *Service) channelPush(machine, session, title, body string) {
	_, _ = s.channelPushTo(context.Background(), machine, session, title, body, "", nil)
}
func (s *Service) channelsCopied(machine, session, title, body string) *pushgrade.CopyReport {
	return s.channelsCopiedFor("", machine, session, title, body)
}
func (s *Service) channelsCopiedFor(notifID, machine, session, title, body string) *pushgrade.CopyReport {
	report := pushgrade.NewCopyReport(2)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.feishuPushToldFor(ctx, notifID, machine, session, title, body, "", report)
	}()
	go func() { _, _ = s.channelPushTold(context.Background(), machine, session, title, body, "", nil, report) }()
	return report
}

// channelPushTo is channelPush, each channel's send with its own channelSendTimeout from parent, for a push that may
// be sent again when ref is set: it goes to every channel with ref and the channel's id (ref:id, which that channel
// takes once: a program of several channels tells their copies apart), and to none that took is true of. It returns
// each channel's result, by id; the error is the list's when it could not be read while the hub is away (nothing was
// sent then).
func (s *Service) channelPushTo(parent context.Context, machine, session, title, body, ref string, took func(id string) bool) (map[string]error, error) {
	return s.channelPushTold(parent, machine, session, title, body, ref, took, nil)
}

// channelPushTold is channelPushTo telling r which channels the push goes to and how each send went (notify_user's
// answer, pushgrade/copies.go).
func (s *Service) channelPushTold(parent context.Context, machine, session, title, body, ref string, took func(id string) bool,
	r *pushgrade.CopyReport) (map[string]error, error) {
	return channelpace.PushTold(parent, channelPorts{s}, machine, session, title, body, ref, took, r)
}

// extensionMirror sends a turn that ended without being asked for in a channel: the main conversation's to those
// with sync on, a scheduled task's own conversation's to those with pushes on.
func (s *Service) extensionMirror(ctx context.Context, machine, session string) {
	s.extensionMirrorChecked(ctx, machine, session, false)
}
func (s *Service) extensionMirrorChecked(ctx context.Context, machine, session string, quietCleared bool) {
	channelpace.MirrorChecked(ctx, channelPorts{s}, machine, session, quietCleared)
}

// channelLastTurn is the conversation's last turn: what was asked and its answer (false when it has no answer).
func (s *Service) channelLastTurn(ctx context.Context, machine, session string) (string, string, bool) {
	asked, answer, _, ok := s.channelLastTurnOf(ctx, machine, session)
	return asked, answer, ok
}

// channelLastTurnOf is channelLastTurn with what tells this turn from another with the same words: its last item's ID
// (else its time), so two runs that asked and answered alike are still two turns.
func (s *Service) channelLastTurnOf(ctx context.Context, machine, session string) (string, string, string, bool) {
	return channelpace.LastTurnOf(ctx, channelPorts{s}, machine, session)
}
func (s *Service) isMainOn(ctx context.Context, machine, session string) bool {
	cfg := s.settings(ctx)
	return cfg.Main != "" && cfg.Main == session && cfg.MachineID == machine
}
func (s *Service) taskOfConversation(ctx context.Context, machine, session string) string {
	for _, t := range s.schedule().TaskViews(ctx) {
		if t.RunSessionID == session && t.RunMachineID == machine {
			return t.Label
		}
	}
	return ""
}

// stripContext delegates to the shared channelpace context-block rule; the
// root name stays because dispatch/lark/task callers and prompt tests use it.
var stripContext = channelpace.ClipContext

// channelPorts is the root's stateless implementation of the channelpace role ports. Every mutable channel state
// stays in Service.chans and every lock stays in the root methods these call; a fresh value is built per orchestration.
type channelPorts struct{ s *Service }

var (
	_ channelpace.NotifyPort  = channelPorts{}
	_ channelpace.RoutePort   = channelPorts{}
	_ channelpace.AskBook     = channelPorts{}
	_ channelpace.CommandPort = channelPorts{}
	_ channelpace.TurnPort    = channelPorts{}
)

func (p channelPorts) ChannelsNow(ctx context.Context) ([]channel.View, error) {
	return p.s.channelsNow(ctx)
}
func (p channelPorts) PluginView(ctx context.Context, id string) (channel.View, bool, error) {
	return p.s.pluginChannelNow(ctx, id)
}
func (p channelPorts) TextChannels(ctx context.Context) []channel.View { return p.s.textChannels(ctx) }
func (p channelPorts) Tell(ctx context.Context, id, replyTo, text, kind string) error {
	return p.s.channelTell(ctx, id, replyTo, text, kind)
}
func (p channelPorts) Send(ctx context.Context, id, ref, text, kind, replyTo string) error {
	return p.s.channelSend(ctx, id, ref, text, kind, replyTo)
}
func (p channelPorts) MarkPushed(ch, machine, session string) { p.s.markPushed(ch, machine, session) }
func (p channelPorts) PushedLately(ch, machine, session string) bool {
	return p.s.pushedLately(ch, machine, session)
}
func (p channelPorts) IsMainOn(ctx context.Context, machine, session string) bool {
	return p.s.isMainOn(ctx, machine, session)
}
func (p channelPorts) TaskOfConversation(ctx context.Context, machine, session string) string {
	return p.s.taskOfConversation(ctx, machine, session)
}
func (p channelPorts) QuietTaskTurn(ctx context.Context, machine, session string) bool {
	return p.s.quietTaskTurn(ctx, machine, session)
}
func (p channelPorts) Session(ctx context.Context, machine, session string) (proto.Session, bool) {
	return p.s.session(ctx, machine, session)
}
func (p channelPorts) MirrorRedact(ctx context.Context, sess proto.Session) bool {
	return p.s.trackPolicy(ctx, spaceOf(sess)).Redact
}
func (p channelPorts) TransientRetryTurn(ctx context.Context, sess proto.Session) bool {
	return p.s.transientRetryTurn(ctx, sess)
}
func (p channelPorts) LastTurn(ctx context.Context, machine, session string) (string, string, string, bool) {
	return p.s.channelLastTurnOf(ctx, machine, session)
}
func (p channelPorts) Items(ctx context.Context, machine, session string) ([]proto.Item, error) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := p.s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 1, "lazy_images": true}, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}
func (p channelPorts) WatchedMirror(ctx context.Context, items []proto.Item, machine, session string) bool {
	return channel.WatchedMirror(ctx, busTranscript{s: p.s, machine: machine, session: session}, items, p.s.channelRuns(""), machine, session)
}
func (p channelPorts) BotLang(ctx context.Context) i18n.Lang { return p.s.botLang(ctx) }
func (p channelPorts) IxSensitive(ctx context.Context, ix proto.Interaction) bool {
	return p.s.ixSensitive(ctx, ix)
}
func (p channelPorts) Drives(ctx context.Context, id, machine, session string) bool {
	return p.s.channelDrives(ctx, id, machine, session)
}
func (p channelPorts) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	p.s.askInChannel(ctx, id, ix)
}
func (p channelPorts) Logf(format string, args ...any) { p.s.logf(format, args...) }
func (p channelPorts) PrefTarget(ctx context.Context, id string) (channel.Target, bool) {
	c := &p.s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	p.s.loadChannelsLocked(ctx)
	if pref := p.s.channelPrefLocked(id); pref != nil && pref.Target != nil {
		return *pref.Target, true
	}
	return channel.Target{}, false
}
func (p channelPorts) NewTarget(ctx context.Context, id string, m channel.Message) (channelpace.Target, error) {
	rt, err := p.s.newChannelTarget(ctx, id, m)
	if err != nil {
		return channelpace.Target{}, err
	}
	return targetToChannelpace(rt), nil
}
func (p channelPorts) MainTarget(ctx context.Context) (channelpace.Target, error) {
	rt, err := p.s.resolveBotTarget(ctx, botTarget{Kind: targetMain})
	if err != nil {
		return channelpace.Target{}, err
	}
	return targetToChannelpace(rt), nil
}
func (p channelPorts) DeviceName(ctx context.Context, machine string) (string, string, bool) {
	d, ok := p.s.device(ctx, machine)
	if !ok {
		return "", "", false
	}
	return d.ID, d.Name, true
}
func (p channelPorts) MainSetting(ctx context.Context) string { return p.s.settings(ctx).Main }
func (p channelPorts) ConversationLabel(sess proto.Session, main string) string {
	return conversationName(sess, main)
}
func (p channelPorts) ThreadSessionGet(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	err := p.s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": session}, &res)
	return res.Session, res.OK, err
}
func (p channelPorts) ThreadBinding(b channelpace.Binding) (string, string, bool) {
	t := p.s.lookupThreadBinding(bindingFromChannelpace(b))
	if t == nil {
		return "", "", false
	}
	return string(t.MachineID), string(t.SessionID), true
}
func (p channelPorts) Waiting(id string) channel.Waiting { return p.s.channelWaiting(id) }

// --- AskBook ---
func (p channelPorts) Lock()                             { p.s.chans.mu.Lock() }
func (p channelPorts) Unlock()                           { p.s.chans.mu.Unlock() }
func (p channelPorts) LoadState(ctx context.Context)     { p.s.loadChannelStateLocked(ctx) }
func (p channelPorts) StateLoaded() bool                 { return p.s.chans.stLoaded }
func (p channelPorts) Runs(id string) []channel.Run      { return p.s.channelRuns(id) }
func (p channelPorts) GenerationLocked(id string) uint64 { return p.s.chans.bindings.generation(id) }
func (p channelPorts) EndedForLocked(ix proto.Interaction) bool {
	return p.s.interactionEndedForLocked(ix)
}
func (p channelPorts) Asks() []*channel.Ask                      { return p.s.chans.st.Asks }
func (p channelPorts) SetAsks(a []*channel.Ask)                  { p.s.chans.st.Asks = a }
func (p channelPorts) NoteEndedLocked(a *channel.Ask)            { p.s.chans.noteEndedLocked(a) }
func (p channelPorts) SaveStateLocked(ctx context.Context) error { return p.s.saveChannelStateLocked() }
func (p channelPorts) BindingCurrent(b channelpace.Binding) bool {
	return p.s.chans.bindingCurrent(bindingFromChannelpace(b))
}
func (p channelPorts) LastEnded(id string) (*channel.Ask, time.Time, bool) {
	e, ok := p.s.chans.lastEnded[id]
	if !ok {
		return nil, time.Time{}, false
	}
	return e.ask, e.at, true
}
func (p channelPorts) DeleteLastEnded(id string) { delete(p.s.chans.lastEnded, id) }
func (p channelPorts) Now() time.Time            { return p.s.chans.clock() }
func (p channelPorts) PendingIDs(ctx context.Context) map[string]time.Time {
	return p.s.pendingIDs(ctx)
}
func (p channelPorts) ResolveAt(ctx context.Context, ch, askID string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	return p.s.resolveInteractionAt(ctx, ch, askID, r, action, expected)
}

// --- CommandPort ---
func (p channelPorts) ThreadBindingCurrent(b channelpace.Binding) bool {
	return p.s.threadBindingCurrent(bindingFromChannelpace(b))
}
func (p channelPorts) InterruptSession(ctx context.Context, machine, session string) error {
	return p.s.call(ctx, machine, "session.interrupt", map[string]any{"session_id": session}, nil)
}
func (p channelPorts) StopMatchingRun(_ context.Context, b channelpace.Binding, id, session string) error {
	c := &p.s.chans
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bindingCurrent(bindingFromChannelpace(b)) {
		return channelpace.ErrAdmissionChanged
	}
	c.st.Runs = channelpace.RemoveMatchingRuns(c.st.Runs, id, session)
	_ = p.s.saveChannelStateLocked()
	return nil
}
func (p channelPorts) ChannelsChanged() { p.s.channelsChanged() }
func (p channelPorts) Typing(ctx context.Context, id string, on bool) {
	extensionSink{s: p.s, id: id}.typing(ctx, on)
}

// --- TurnPort ---
func (p channelPorts) Hello(ctx context.Context) (string, string, string) {
	h := p.s.hello(ctx)
	return h.Locale, h.Owner, h.AssistantName
}
func (p channelPorts) AnswerLanguage(locale string) string { return answerLanguage(locale) }
func (p channelPorts) LocalRoot(ctx context.Context, machine string) channelimages.Root {
	return p.s.channelLocalRoot(ctx, machine)
}
func (p channelPorts) MentionBlock(ctx context.Context, public bool, channelID, chatKind, chatID string, members int) (string, proto.ToneCardRef) {
	return p.s.tonecards().MentionBlock(ctx, public, channelID, chatKind, chatID, members)
}
func (p channelPorts) OwnerToneCard(ctx context.Context, machine, session string) bool {
	_, owner, _ := p.s.toneSessionBlock(ctx, machine, session, nil, false)
	return owner != ""
}
func (p channelPorts) FitImage(ctx context.Context, data []byte, max int) ([]byte, string, error) {
	fit, err := p.s.remoteImages.Fit(ctx, data, max)
	if err != nil {
		return nil, "", err
	}
	return fit.Data, fit.Type, nil
}
func (p channelPorts) UploadFile(ctx context.Context, machine, name string, data []byte) (string, error) {
	return p.s.uploadBytes(ctx, machine, name, data)
}
func (p channelPorts) StartModel(ctx context.Context, id, machine, tier string) any {
	return p.s.channelStartModel(ctx, id, machine, tier)
}
func (p channelPorts) LastBase(ctx context.Context, machine, session string) (int, string, bool) {
	b := p.s.lastBase(ctx, machine, session)
	return b.seq, b.history, b.committed
}
func (p channelPorts) UserSpoke(ctx context.Context, machine, session string) {
	p.s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
}
func targetToChannelpace(t resolvedTarget) channelpace.Target {
	return channelpace.NewTarget(t.machine, t.machineName, t.label, t.session, t.main, t.isNew)
}
func resolvedTargetFromChannelpace(t channelpace.Target) resolvedTarget {
	return resolvedTarget{machine: t.Machine(), machineName: t.MachineName(), session: t.Session(), label: t.Label(), main: t.Main(), isNew: t.IsNew()}
}
func bindingToChannelpace(b threadBindingRef) channelpace.Binding {
	return channelpace.NewBinding(b.channel, string(b.topic), b.channelGeneration, b.generation, b.idleTTL)
}
func bindingFromChannelpace(b channelpace.Binding) threadBindingRef {
	return threadBindingRef{channel: b.Channel(), topic: channelTopicID(b.Topic()), channelGeneration: b.ChannelGeneration(), generation: b.Generation(), idleTTL: b.IdleTTL()}
}
