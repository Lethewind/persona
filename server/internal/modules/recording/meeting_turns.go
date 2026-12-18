package recording

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Meeting turns (docs/assistant/meeting-minutes.md "Feeding the attending session"): the turn a meeting batch starts
// in the attending session is a side exchange until it ends or the user sends a message of their own. Nothing that
// looks at turns takes it for one of the user's: no finished push and no change to whether the other turns are pushed
// (fleet_sessions.go keeps it out of the turn tracker), no Agents triage or work state, never the progress, report or
// completion of the session's task, no project-timeline line, nothing mirrored to the Lark bot or the channels. While
// it runs the hub serves the session only reading tools (meetingRefuses).
//
// The authoritative mark book lives in the resident meetingsessionapp.Service the assistant owns
// (assistant/recording.go); this module reaches that single in-process instance through Host's SessionPort, so there is
// no second state source. The mark per session says so, kept in the assistant's store (assistant.meeting_turns) so it
// survives a restart: set when the batch is sent, started when the session is next seen working, ended when it stops
// again, and dropped when the user speaks during the turn or the next turn starts. The post-turn hooks run after the
// end, some of them a minute later, and still find the ended mark. A mark whose turn was never seen starting is the
// batch's for the start-within window; a turn that starts on a mark the hub could not follow (it restarted meanwhile)
// is taken for the meeting turn, as the contract asks of a turn the hub cannot tell. A turn that ended where the hub
// could not see the end (during a restart, on an interrupt, after a card) is ended once a list shows the session
// stopped, and none runs longer than the run max.

// meetingTurnTools are the hub's tools a meeting turn may call: they only read.
var meetingTurnTools = []string{"kb_search", "kb_list", "kb_get", "task_list", "task_get", "todo_list", "todo_get", "todo_repositories_get", "agents_list", "agent_read",
	"conversations_list", "conversation_read", "machines_list", "list_followups"}

// meetingRefuses refuses a hub tool other than the reading ones during a meeting turn of the calling session (and any
// call while the hub cannot tell, as guestRefuses does): other people's words started the turn, and only the user's
// own message may have Persona act. An Agent's MCP server has no session of its own (the node names it only for the
// tools that need their caller), so a call that names none and is not an assistant conversation's (assistant) is
// refused while a meeting turn of any Agent on that machine runs: it may be that Agent's.
func (s *Recordings) meetingRefuses(ctx context.Context, machine, session, name string, assistant bool) (proto.ToolResult, bool) {
	var running bool
	var err error
	if session == "" && !assistant {
		running, err = s.h.SessionTurnAgentRunning(ctx, machine)
	} else {
		running, err = s.h.SessionTurnRunning(ctx, machine, session)
	}
	switch {
	case err != nil:
		s.logf("mcp call %s: %v", name, err)
		return proto.TextResult("tool unavailable for the moment: "+name, true), true
	case !running || slices.Contains(meetingTurnTools, compat.Tool(name)):
		return proto.ToolResult{}, false
	}
	return proto.TextResult(i18n.T(s.lang(ctx), "assistant-meeting_feed.tool_needs_user", i18n.Args{"tool": name}), true), true
}

// meetingSource: a send's params carry a meeting's batch (message source meeting).
func meetingSource(p map[string]any) bool {
	src, _ := p["message_source"].(*proto.MessageSource)
	return src != nil && src.Kind == proto.SourceMeeting
}
