package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Feishu chat's access to the core's runs and to-dos. Target resolution shared with plugin channels lives in
// target_resolve.go.

// startBotRun sends text (with its pictures) for the owner's message messageID into the target's conversation, or
// starts one, and starts the run that answers it. ext are the run's channel values besides the reaction. replyTo is
// the Feishu message the answer threads under; it defaults to messageID. Card button replies carry a stable synthetic
// messageID (idempotent client identity) while threading the answer under the real card message via replyTo.
func (s *Service) startBotRun(ctx context.Context, rt resolvedTarget, t botTarget, messageID, replyTo, text string, images []proto.Image, probe, reaction string, ext map[string]string, start *proto.ExecutionSpec) error {
	owner := botcard.IsOwnerMessage(ctx, messageID)
	run := &channel.Run{ID: "fb_" + messageID, Channel: channel.Feishu, ReplyTo: firstNonEmpty(replyTo, messageID), Started: time.Now().UTC(), Label: rt.label,
		Probe: probe, Ext: ext}
	if run.Ext == nil {
		run.Ext = map[string]string{}
	}
	if reaction != "" {
		run.Ext["reaction"] = reaction
	}
	if run.Ext[assistantwire.FeishuTopicMayOpenTodo] != "" {
		defer s.channels().TopicStarting(messageID)()
	}
	if rt.isNew {
		p := StartParams{Task: t.Task, TaskText: t.TaskText, Text: text, Images: images, Main: rt.main, Space: t.Space, Origin: conversationhistory.OriginChannel, OriginRef: channel.Feishu}
		p, err := s.spaceRoute(s.settings(ctx)).Bind(ctx, t, rt.machine, p, start, s.spaceConversationDispatch(ctx, t.Space), s.models())
		if err != nil {
			return err
		}
		sess, err := s.Start(ctx, p)
		if t.Task && sess.SessionID != "" {
			if task, exists := s.todoNow(taskapp.ConversationID(sess)); exists {
				s.larkModule().SetTarget(botTarget{Kind: targetMain})
				s.larkModule().RememberThread(messageID, botTarget{Kind: targetPersona, MachineID: sess.MachineID, SessionID: sess.SessionID}, task.Title)
				if err != nil {
					return botcard.WrapUserError("task_conversation_retained", i18n.T(s.lang(ctx), "assistant-task_conversation.resume_location", i18n.Args{"task": task.ID, "session": sess.SessionID}))
				}
			}
		}
		if err != nil {
			return err
		}
		if owner {
			sharedelegation.RecordAssistantOwnerText(ctx, s.store(), sess.MachineID, sess.SessionID, "", text)
		}
		run.MachineID, run.SessionID, run.Probe, _ = s.turnResumeComponent().AdoptChannelStart(sess.MachineID, sess.SessionID, run.Channel, messageID, text, owner)
		run.TargetKind = targetPersona
		if t.Task {
			run.MsgIDs, run.Probe = []string{taskapp.ConversationMessageID(sess)}, ""
		}
		if t.Kind == targetPersona && !t.Task {
			bound := botTarget{Kind: targetPersona, MachineID: sess.MachineID, SessionID: sess.SessionID}
			if run.Ext["chat"] != "" && run.Ext["thread"] != "" {
				s.larkModule().RememberTopicSession(ctx, run.Ext["chat"], run.Ext["thread"], bound, "")
			} else { // /new in private DM: the chat goes on in it
				s.larkModule().SetTarget(bound)
			}
		}
	} else {
		sid := rt.session.SessionID
		run.MachineID, run.SessionID, run.TargetKind = rt.machine, sid, t.Kind
		if run.TargetKind == targetMain {
			run.TargetKind = targetPersona
		}
		id := channel.ClientMsgID(channel.Feishu, messageID)
		run.MsgIDs = []string{id}
		applySessionBase(run, s.lastBase(ctx, rt.machine, sid))
		if !t.Agent() {
			err := channelpace.SendAssistantOrKeep(rt.machine, sid, text, id, images, owner,
				func() { s.UserSpoke(ctx, SessionRef{MachineID: rt.machine, SessionID: sid}) },
				func(raw map[string]any) bool {
					return s.keptMessages().KeepsBehind(ctx, SendParams{MachineID: rt.machine, SessionID: sid, Params: raw})
				},
				func(code string, reason assistantwire.BusyReason) error {
					return s.keptMessages().KeepForChannel(ctx, rt.machine, sid, text, id, images, owner, string(s.botLang(ctx)), code, reason)
				},
				func(mp map[string]any) (map[string]any, error) {
					return s.messageParams(ctx, SendParams{MachineID: rt.machine, SessionID: sid, Params: mp, ChannelOwner: owner}, owner)
				},
				func(sp map[string]any) error { return s.sendOnce(ctx, rt.machine, sp) },
				func() {
					s.reactions().Settle(ctx, ConversationSent{MachineID: rt.machine, SessionID: sid, ClientMsgID: id, Outcome: assistantwire.ConversationFailed})
				},
				s.logf)
			if err != nil {
				return err
			}
		} else {
			p := map[string]any{"session_id": sid, "text": text, "client_msg_id": id}
			if len(images) > 0 {
				p["images"] = images
			}
			if err := s.sendOnce(ctx, rt.machine, p); err != nil {
				return err
			}
			if owner {
				sharedelegation.RecordAssistantOwnerText(ctx, s.store(), rt.machine, sid, id, text)
			}
		}
	}
	s.channels().Start(run, nil)
	return nil
}

// decidingTopicRun looks up a message accepted for main-decides routing in this conversation.
// Folded messages keep their own eligibility and original reply anchor.
func (s *Service) decidingTopicRun(ctx context.Context, machine, session, message string) (channel.Run, bool) {
	if !s.channels().TopicStarted(ctx, message) || !s.isMain(ctx, session) {
		return channel.Run{}, false
	}
	return s.channels().DecidingTopic(ctx, machine, session, message)
}

// ThreadRouteCandidates reads the best available agent and opening conversation of an open to-do.
func (h larkHost) ThreadRouteCandidates(ctx context.Context, todoID string) []botTarget {
	s := h.s
	t, ok := s.todoNow(todoID)
	if !ok {
		t = Todo{ID: todoID}
	}
	if binding, isolated := taskConversationBinding(t); isolated {
		if binding.SessionID == "" {
			return nil
		}
		return []botTarget{{Kind: targetPersona, MachineID: binding.MachineID, SessionID: binding.SessionID}}
	}
	var candidates []botTarget
	var running []proto.Session
	for _, a := range s.taskAgents(ctx, t) {
		if a.Status != proto.StatusOffline && a.Status != proto.StatusInterrupted {
			running = append(running, a)
		}
	}
	if len(running) > 0 {
		c := pickTaskAgent(running)
		candidates = append(candidates, botTarget{Kind: targetAgent, MachineID: c.MachineID, SessionID: c.SessionID})
	}
	if t.Origin != "" {
		candidates = append(candidates, botTarget{Kind: targetPersona, SessionID: t.Origin})
	} else if a, ok := s.askTodoOf(ctx, t.ID); ok {
		candidates = append(candidates, botTarget{Kind: targetPersona, SessionID: string(a.SessionID)})
	}
	return candidates
}
