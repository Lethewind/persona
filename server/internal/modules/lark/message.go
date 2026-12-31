package lark

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FeishuMessage handles feishu.message in arrival order (feishuTurn) so replies and commands stay ordered.
func (s core) FeishuMessage(ctx context.Context, p FeishuMessage) error {
	var ev botcard.MessageEvent
	if err := json.Unmarshal(p.Event, &ev); err != nil {
		return badRequest(err)
	}
	// It takes its place as it comes, before the bot's status is read (a call to the hub). One that is not handled
	// (refused, redelivered) still passes the turn on.
	turn := s.takeFeishuTurn()
	queued := false
	defer func() {
		if !queued {
			turn.pass()
		}
	}()
	// What it is taken with first: a message taken is always answered, never dropped for want of it.
	st, err := s.feishuStatus(ctx)
	if err != nil {
		return &rpc.Error{Code: CodeTryAgain, Message: "the bot's status: " + err.Error()}
	}
	// This is the internal, paired Feishu bot handover. Other extensions enter through channelReceive.
	// The bound chat check was made at the bot, before it called this method.
	// The core decides whether a project review takes it (Host.ProjectReviewOwnerInput).
	if (p.From == "" || p.From == FeishuFromGroupMention) && st.Enabled && st.Owner != "" && ev.Message.MessageID != "" &&
		ev.Sender.SenderType == "user" && ev.Sender.SenderID.OpenID == st.Owner && slices.Contains(st.Chats, ev.Message.ChatID) {
		target := s.botTargetFor(ev.Message.RootID, ev.Message.ParentID)
		if err := s.h.ProjectReviewOwnerInput(ctx, "feishu:"+ev.Message.MessageID, target.MachineID, target.SessionID); err != nil {
			return &rpc.Error{Code: CodeTryAgain, Message: "could not commit project review input"}
		}
	}
	private := p.From == "" && ev.Message.ChatType == "p2p"
	var forward *botcard.MessageEvent
	if private && ev.Message.MessageType == "merge_forward" {
		forward = &ev // it waits for its note: kept with the claim, for a restart meanwhile
	}
	first, err := s.claimBotMessage(ev.Message.MessageID, forward)
	if err != nil {
		return &rpc.Error{Code: CodeTryAgain, Message: err.Error()}
	}
	if !first {
		return nil // redelivered, or handed over again after a call that was cut off
	}
	if private {
		s.trackForwardNote(ev, turn.since)
	}
	queued = true
	busPrev, busRelease := s.t.busGate.Reserve()
	s.handleInTurn(turn, func() {
		defer busRelease()
		if botcard.WaitInboundBus(s.h.RunCtx(), &s.t.busGate, s.h.Host, busPrev, busRelease, s.timing("bus_ready_wait"), s.fbot().clock, ev.Message.ChatID, ev.Message.ThreadID, ev.Message.MessageID, s.logf) {
			return
		}
		if p.From == FeishuFromElsewhere {
			s.feishuElsewhere(ev, st) // the owner's "@bot /ai …" from a group that is not opted in (elsewhere.go)
			return
		}
		if p.From == assistantwire.FeishuFromMentionWake {
			s.feishuReadWake(ev, st, p.Wake)
			return
		}
		if p.From == FeishuFromRead {
			s.feishuRead(ev, st) // the owner's "@bot /read …" from a group (read.go)
			return
		}
		s.feishuMessageOpt(ev, st, p.Action, p.From == FeishuFromGroupMention, p.From == assistantwire.FeishuFromTopicAnswer)
	})
	return nil
}

// takeFeishuTurn is the next place in the chat's line, taken as a message or a menu press comes (FeishuMenu): each
// waits for the one before it, so they are answered in the order they came.
func (s core) takeFeishuTurn() *feishuTurn {
	b := s.fbot()
	turn := &feishuTurn{done: make(chan struct{}), wait: s.timing("turn_wait"), now: b.clock}
	b.mu.Lock()
	defer b.mu.Unlock()
	turn.since = turn.now()
	turn.prev, b.line = b.line, turn.done
	return turn
}

// handleInTurn runs handle in the background once turn comes, then passes the turn on.
func (s core) handleInTurn(turn *feishuTurn, handle func()) {
	s.t.workers.Add(1) // the layer's background work (Layer.Wait)
	go func() {
		defer s.t.workers.Done()
		defer turn.pass()
		turn.waitTurn()
		handle()
	}()
}

func (s core) feishuMessage(ev botcard.MessageEvent, st FeishuStatus, action string) {
	s.feishuMessageOpt(ev, st, action, false, false)
}

func (s core) feishuMessageOpt(ev botcard.MessageEvent, st FeishuStatus, action string, allowTopLevel, answerOnly bool) {
	ctx, cancel := s.inboundCtx(ev.Message.MessageID)
	defer cancel()
	ctx = botcard.WithMessageOwner(ctx, ev, st.Owner)
	msg := ev.Message
	if s.botRecalled(msg.MessageID) {
		s.finishForward(msg.MessageID)
		s.logf("bots: a message recalled before its turn: not sent")
		return
	}
	content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
	if content.Sticker {
		// A sticker carries no request: do not react, do not start an Agent turn.
		s.logf("bots: a sticker was accepted silently: no turn")
		return
	}
	if msg.ChatType != "p2p" {
		// Group messages route by topic, independently of private chat commands, cards and the current target.
		s.threadMessage(ctx, ev, st, content, action, allowTopLevel, answerOnly)
		return
	}
	if answerOnly {
		return // FeishuFromTopicAnswer is strictly for group topic replies
	}
	if content.Forward && !s.forwardAlone(msg.MessageID) {
		return
	}
	if !content.Forward && len(content.Media) == 0 && s.h.NoReplyCommand(content.Text) && s.h.ChatNoReply(ctx, ev) {
		return // "don't report back" for a to-do taken in this chat with no topic to say it in (the core's todo_source.go)
	}
	cmd, original, isCommand := parseBotCommand(content.Text)
	if !content.Forward && isCommand {
		// Only a direct command takes precedence over the chat model alias.
		if cmd == "/agy" && len(content.Media) == 0 {
			if st.Enabled && botcard.IsOwnerMessage(ctx, msg.MessageID) {
				s.startAgy(ctx, st.Features, msg.MessageID, original, s.botTargetFor(msg.RootID, msg.ParentID))
			}
			return
		}
		if s.handleModel(ctx, ev, content, s.botTargetFor(msg.RootID, msg.ParentID), nil, st.Features) {
			return
		}
	}
	var target botTarget
	if isCommand && !content.Forward && len(content.Media) == 0 {
		handled, rest := s.botCommand(ctx, st.Features, msg.MessageID, content.Text, msg.RootID, msg.ParentID)
		if handled {
			return
		}
		content.Text = rest
		if cmd == "/new" || cmd == "/新对话" { // i18n-ignore: command alias typed by the user
			// The first message explicitly starts a conversation, even when replying to an old card.
			// Keep the reply metadata for quoted context, but do not answer or route by that card.
			_, task := newTaskWords(original)
			target = botTarget{Kind: targetPersona, Task: task}
			if task {
				target.TaskText = content.Text
				// An independent task does not inherit an implicit quote from an older card.
				ev.Message.RootID, ev.Message.ParentID = "", ""
			}
		}
	}
	if target.Kind == "" {
		if !content.Forward && s.h.ConclusionQuestion(ctx, &ev, &content, st.Features) {
			return
		}
		if !content.Forward && s.h.AcceptReply(ctx, msg.MessageID, content.Text, len(content.Media) > 0, msg.ParentID, msg.RootID) {
			return // about a "Please verify" card (the core's acceptance_reply.go)
		}
		if !content.Forward && len(content.Media) == 0 && s.h.ApproveOwnerAction(ctx, ev, content.Text, action) {
			return // an exact direct reply to an owner-action proposal (the core's owner_action_reply.go)
		}
		if !content.Forward && len(content.Media) == 0 && s.botAnswerQuestion(ctx, msg.MessageID, content.Text, action, msg.RootID, msg.ParentID) {
			return // the answer to the card waiting in this topic (text_answer.go)
		}
		target = s.botTargetFor(msg.RootID, msg.ParentID)
	}
	if err := s.botAllowed(s.botLang(ctx), st.Features, target); err != nil {
		s.botNote(ctx, msg.MessageID, err.Error())
		return
	}
	if err := s.botSend(ctx, &ev, content, target); err != nil {
		s.logf("bots: send: %v", err)
		s.notifyInboundFailure(ctx, feishuTarget{}, msg.ChatID, msg.ThreadID, msg.MessageID, target.Space, false, err)
	}
}

const botImagesMax = 4

func (s core) botSend(ctx context.Context, ev *botcard.MessageEvent, content botcard.Content, t botTarget) error {
	return s.botSendIn(ctx, ev, content, t, nil)
}

func (s core) botSendIn(ctx context.Context, ev *botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic) error {
	rt, err := s.resolveBotTarget(ctx, t)
	if err != nil {
		return err
	}
	return s.sendResolvedAs(ctx, "", ev, content, t, topic, rt, nil)
}

func (s core) sendResolved(ctx context.Context, ev *botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic, rt resolvedTarget, start *proto.ExecutionSpec) error {
	return s.sendResolvedAs(ctx, "", ev, content, t, topic, rt, start)
}

// sendResolvedAs is sendResolved under another ID ("": the message's own): a message sent again (botcard/refusal.go) needs
// a new one to be delivered, while its media, its reaction and its answer stay with the owner's message.
func (s core) sendResolvedAs(ctx context.Context, as string, ev *botcard.MessageEvent, content botcard.Content, t botTarget, topic *feishuTopic, rt resolvedTarget, start *proto.ExecutionSpec) error {
	msg := ev.Message
	reaction, err := s.botReact(ctx, msg.MessageID, "OnIt")
	if err != nil {
		s.logf("bots: react: %v", err)
	}
	started := false
	defer func() {
		if !started && reaction != "" {
			s.botUnreact(context.WithoutCancel(ctx), msg.MessageID, reaction)
		}
	}()
	hello := s.hello(ctx)
	lang := i18n.Lang(hello.Locale)
	in := prompts.BotMessage{
		Persona:     !t.Agent(),
		Topic:       topic != nil,
		ImagesOut:   !t.Agent(),
		LocalImages: !t.Agent() && topic == nil && t.Space == "" && s.h.canSendLocalImage(ctx, rt.Machine, rt.Session.Cwd, rt.IsNew),
		Owner:       strings.TrimSpace(hello.Owner),
		Assistant:   hello.AssistantName,
		Language:    s.h.AnswerLanguage(hello.Locale),
		Text:        content.Text,
	}
	if topic != nil {
		in.UnboundTopic = topic.UnboundMode != ""
		if topic.UnboundMode == assistantwire.TopicMainDecides {
			in.TopicMessageID = msg.MessageID
		}
	}
	if t.TodoID != "" && topic == nil {
		in.Todo = s.h.ReminderTodo(ctx, t.TodoID)
	}
	to := topic.target()
	type botMedia struct {
		of, fallbackOf string // message it is in, plus child ID fallback for merge_forward resources
		quoted         bool   // not to be had is no reason to hold the message back
		botcard.Media
	}
	var media []botMedia
	for _, md := range content.Media {
		media = append(media, botMedia{of: msg.MessageID, Media: md})
	}
	addAtts := func(atts []formats.ForwardAttachment, fallbackOf string) {
		for _, att := range atts {
			of, fb := att.PrimaryMessageID(), att.FallbackMessageID()
			if of == "" {
				of, fb = fallbackOf, ""
			}
			media = append(media, botMedia{of: of, fallbackOf: fb, quoted: true,
				Media: botcard.Media{Kind: att.Kind(), Key: att.Key(), Name: att.Name()}})
		}
	}
	carries := "" // the forward whose history this message goes in with
	if msg.ParentID != "" && topic == nil {
		items, err := s.botForwardItems(ctx, msg.ParentID, false)
		if err != nil && s.forwardCarried(msg.ParentID) {
			in.Forward = forwardError(lang, err) // as for a forward on its own: the note does not go in as if it were all
		} else if err == nil && len(items) > 0 && !items[0].Deleted() {
			if msg.ChatType == "p2p" && items[0].MsgType() == "merge_forward" {
				carries = msg.ParentID
				var atts []formats.ForwardAttachment
				in.Forward, atts = s.botForward(ctx, msg.ParentID, lang, items)
				addAtts(atts, msg.ParentID)
				if msg.MessageType == "text" {
					in.Text = forwardNoteText(in.Text)
				}
			} else {
				var quoted []formats.ForwardAttachment
				in.Quote, quoted = s.botQuote(ctx, msg.ParentID, lang, items[0])
				addAtts(quoted, msg.ParentID)
			}
		}
	}
	if content.Forward && topic == nil {
		var atts []formats.ForwardAttachment
		in.Forward, atts = s.botForward(ctx, msg.MessageID, lang, nil)
		addAtts(atts, msg.MessageID)
	}
	var images []proto.Image
	var tooLarge []string   // files too large to pass on
	var restricted []string // attachments blocked by Feishu file/group restrictions
	callMedia := func(method string, params map[string]any, fallbackID string, out any) error {
		err := s.appCall(ctx, method, params, out)
		if err != nil && fallbackID != "" && fallbackID != params["message_id"] &&
			formats.IsMissingForwardResourceCode(botcard.ErrorCode(err)) {
			params["message_id"] = fallbackID
			err = s.appCall(ctx, method, params, out)
		}
		return err
	}
	for _, bm := range media {
		md := bm.Media
		if md.Kind == "image" {
			var res struct {
				Data     []byte `json:"data"`
				MIME     string `json:"mime"`
				Path     string `json:"path"`
				Name     string `json:"name"`
				TooLarge bool   `json:"too_large"`
			}
			if err := callMedia(FeishuResource, map[string]any{"message_id": bm.of, "key": md.Key, "kind": md.Kind,
				"machine_id": rt.Machine, "as_file": len(images) >= botImagesMax}, bm.fallbackOf, &res); err != nil {
				if bm.quoted {
					s.logf("bots: the quoted message's image: %v", err)
					continue
				}
				if isTooLarge, isRestricted := classifyAttachmentRefusal(err); isTooLarge {
					tooLarge = append(tooLarge, attachmentLabel(md))
					continue
				} else if isRestricted {
					restricted = append(restricted, attachmentLabel(md))
					continue
				}
				var coded *rpc.Error
				if errors.As(err, &coded) && coded.Code == assistantwire.CodeFeishuSave {
					return fmt.Errorf("%s%w", i18n.T(s.botLang(ctx), "assistant-feishu.save_file", i18n.Args{"machine": rt.MachineName}), err)
				}
				return fmt.Errorf("%s%w", i18n.T(s.botLang(ctx), "assistant-feishu.download_image"), err)
			}
			if res.TooLarge || (res.Name != "" && res.Path == "") {
				name := res.Name
				if name == "" {
					name = attachmentLabel(md)
				}
				tooLarge = append(tooLarge, name)
				continue
			}
			if res.Path != "" {
				in.Files = append(in.Files, res.Path)
				continue
			}
			mime := res.MIME
			if !strings.HasPrefix(mime, "image/") {
				mime = "image/png"
			}
			images = append(images, proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(res.Data)})
			continue
		}
		var saved struct {
			Path     string `json:"path"`
			TooLarge bool   `json:"too_large"`
		}
		if err := callMedia(FeishuSave, map[string]any{"message_id": bm.of, "key": md.Key, "kind": md.Kind, "name": md.Name,
			"machine_id": rt.Machine}, bm.fallbackOf, &saved); err != nil {
			if bm.quoted {
				s.logf("bots: the quoted message's file: %v", err)
				continue
			}
			if isTooLarge, isRestricted := classifyAttachmentRefusal(err); isTooLarge {
				tooLarge = append(tooLarge, attachmentLabel(md))
				continue
			} else if isRestricted {
				restricted = append(restricted, attachmentLabel(md))
				continue
			}
			return fmt.Errorf("%s%w", i18n.T(s.botLang(ctx), "assistant-feishu.save_file", i18n.Args{"machine": rt.MachineName}), err)
		}
		if saved.TooLarge || saved.Path == "" {
			tooLarge = append(tooLarge, attachmentLabel(md)) // left out: the rest of the message goes, and a line says so
			continue
		}
		in.Files = append(in.Files, saved.Path)
	}
	if s.botRecalled(msg.MessageID) { // recalled while its pictures and files came down
		s.logf("bots: a message recalled before it went in: not sent")
		return nil
	}
	text := prompts.RenderBotMessage(in)
	if strings.TrimSpace(in.Text) == "" && in.Quote == nil && in.Forward == "" && len(images) == 0 && len(in.Files) == 0 {
		if len(tooLarge) > 0 || len(restricted) > 0 {
			l := s.botLang(ctx)
			sep := listSep(l)
			switch {
			case len(tooLarge) > 0 && len(restricted) > 0:
				return botcard.WrapUserError("file_too_large",
					i18n.T(l, "assistant-feishu.file_too_large_only", i18n.Args{"files": strings.Join(tooLarge, sep)})+"\n"+
						i18n.T(l, "assistant-feishu.file_restricted_only", i18n.Args{"files": strings.Join(restricted, sep)}))
			case len(tooLarge) > 0:
				return botcard.WrapUserError("file_too_large", i18n.T(l, "assistant-feishu.file_too_large_only", i18n.Args{"files": strings.Join(tooLarge, sep)}))
			default:
				return botcard.WrapUserError("attachment_restricted", i18n.T(l, "assistant-feishu.file_restricted_only", i18n.Args{"files": strings.Join(restricted, sep)}))
			}
		}
		return botcard.WrapUserError("cannot_read", i18n.T(s.botLang(ctx), "assistant-feishu.cannot_read"))
	}
	if len(tooLarge) > 0 || len(restricted) > 0 {
		defer func() {
			if started {
				l := s.botLang(ctx)
				sep := listSep(l)
				var notes []string
				if len(tooLarge) > 0 {
					notes = append(notes, i18n.T(l, "assistant-feishu.file_too_large", i18n.Args{"files": strings.Join(tooLarge, sep)}))
				}
				if len(restricted) > 0 {
					notes = append(notes, i18n.T(l, "assistant-feishu.file_restricted", i18n.Args{"files": strings.Join(restricted, sep)}))
				}
				s.botNoteTo(context.WithoutCancel(ctx), to, msg.MessageID, strings.Join(notes, "\n"))
			}
		}()
	}

	ext, runID := map[string]string{}, msg.MessageID
	if as != "" {
		runID, ext[botcard.PVactReplyToExt] = as, msg.MessageID
	}
	if topic != nil {
		ext["chat"], ext["thread"] = topic.Chat, topic.Thread
		if in.TopicMessageID != "" {
			ext[assistantwire.FeishuTopicMayOpenTodo] = topic.Pairing
		}
	}
	if err := s.retryInbound(ctx, "start_run", botcard.IsInboundNotDelivered, func() error {
		if t.Task {
			t.TaskText = in.Text
		}
		return s.h.StartRun(ctx, rt, t, runID, text, images, botProbe(in.Text, in), reaction, ext, start)
	}); err != nil {
		return err
	}
	started = true
	if carries != "" {
		s.markCarried(carries) // should the forward's own event come only now
	}
	return nil
}

// botProbe picks what of a message to look for in the transcript: its first line, else something only it has.
func botProbe(text string, in prompts.BotMessage) string { return botcard.MessageProbe(text, in) }

// classifyAttachmentRefusal identifies Feishu resource-download refusals that should skip only the
// affected attachment while preserving the rest of the message:
//   - tooLarge:   ErrTooLarge, Feishu code 234037 (server size limit), or HTTP 413
//   - restricted: Feishu code 234009 (external group permission) or 234038 (restricted file)
func classifyAttachmentRefusal(err error) (tooLarge, restricted bool) {
	if err == nil {
		return false, false
	}
	if errors.Is(err, botcard.ErrTooLarge) {
		return true, false
	}
	switch botcard.ErrorCode(err) {
	case 234037, http.StatusRequestEntityTooLarge:
		return true, false
	case 234009, 234038:
		return false, true
	}
	return false, false
}

func attachmentLabel(md botcard.Media) string {
	if md.Name != "" {
		return md.Name
	}
	return md.Key
}

func (s core) botForwardItems(ctx context.Context, id string, card bool) ([]formats.ForwardItem, error) {
	var raw json.RawMessage
	if err := s.appCall(ctx, FeishuMessages, formats.FeishuMessagesParams(id, card), &raw); err != nil {
		return nil, err
	}
	return formats.ParseForwardItemsResponse(raw)
}

// botQuote is the message a message replies to, and the pictures and files in it.
func (s core) botQuote(ctx context.Context, id string, lang i18n.Lang, it formats.ForwardItem) (*prompts.BotQuote, []formats.ForwardAttachment) {
	text := formats.ResolveQuotedItemText(it, func() ([]formats.ForwardItem, error) { return s.botForwardItems(ctx, id, true) })
	who := "Persona"
	if it.SenderType() == "user" {
		who = s.botName(ctx, it.SenderID(), lang)
	}
	return &prompts.BotQuote{ID: id, Who: who, Text: clip(text, 4000)}, formats.ExtractForwardMedia(it.MsgType(), it.Content())
}

// botForward reads a merged forward (preferring user_card_content for interactive cards) and collects child attachments.
func (s core) botForward(ctx context.Context, id string, lang i18n.Lang, existing []formats.ForwardItem) (string, []formats.ForwardAttachment) {
	loc := s.h.Location(ctx)
	res, err := formats.ExpandMergeForward(id, existing,
		func(card bool) ([]formats.ForwardItem, error) { return s.botForwardItems(ctx, id, card) },
		func(fi formats.ForwardItem, _ int, nested bool) string {
			who := i18n.T(lang, "assistant-feishu.unknown_sender")
			if fi.SenderType() == "user" {
				who = s.botName(ctx, fi.SenderID(), lang)
			} else if fi.SenderType() == "app" {
				who = i18n.T(lang, "assistant-feishu.bot_sender")
			}
			return i18n.T(lang, "assistant-feishu.forward_line", i18n.Args{
				"time": fi.At().In(loc).Format("01-02 15:04"), "sender": i18n.Verbatim(who),
				"text": i18n.Verbatim(formats.FormatForwardBody(fi, nested, i18n.T(lang, "assistant-feishu.forward_image"))),
			})
		},
		i18n.T(lang, "assistant-feishu.forward_clipped"), i18n.T(lang, "assistant-feishu.forward_empty"))
	if err != nil {
		return forwardError(lang, err), nil
	}
	return res.Text(), res.Attachments()
}

func forwardError(lang i18n.Lang, err error) string {
	return i18n.T(lang, "assistant-feishu.forward_error", i18n.Args{"error": i18n.Verbatim(err.Error())})
}
