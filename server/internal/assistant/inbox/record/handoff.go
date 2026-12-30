package record

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PendingConversation is the conversation that still works on the item's present message, by its suggestion, its own
// processing or a hand-off.
func (it *InboxItem) PendingConversation() (assistantwire.SessionRef, bool) {
	var source, machine, session string
	var in *assistantwire.SessionRef
	g := CurrentSuggestion(it)
	if g != nil {
		source, in = g.SourceOf, g.Conversation
	}
	if it.Agent != nil {
		machine, session = it.Agent.MachineID, it.Agent.SessionID
	}
	return inboxreconcile.ReusePendingTarget(g != nil, source, SuggestionReplyTarget(it), in, it.Agent != nil, machine, session, it.CurrentHandoffs())
}

// Promised reports whether it holds a promise the user made.
func (it *InboxItem) Promised() bool { return it.Connector != nil && it.Connector.OwnerPromise != nil }

// LinksToTask reports whether a hand-off may link the item to a to-do: it may be read, no outside route owns it, and
// its source and kind take part.
func (it *InboxItem) LinksToTask() bool {
	return !it.VisibilityExcluded && !it.ExternallyRouted() && it.TaskLinkEligible()
}

// TaskLinkEligible reports whether its source and kind may be linked to a to-do on their own. A bot's chat only is one
// when a person writes in it, which only the trusted source can show: the thread and the sender id prove nothing alone.
func (it *InboxItem) TaskLinkEligible() bool {
	c := it.Connector
	if it.FromTrustedSource() && (it.Kind == "bot_handoff" || it.Promised()) {
		return false
	}
	if it.Kind != "bot" {
		return true
	}
	if c == nil || !it.FromTrustedSource() || !strings.HasPrefix(c.Thread, "larkcli:chat:") {
		return false
	}
	for _, tag := range c.Tags {
		if tag.Key == "sender" && strings.HasPrefix(tag.Value, "ou_") {
			return true
		}
	}
	return false
}

// FollowedTask is the to-do it waits for; "" for none.
func (it *InboxItem) FollowedTask() string {
	if it != nil && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask {
		return string(it.Follow.TaskID)
	}
	return ""
}

// FollowTask links it to the to-do whose conversation it was handed to, and has it wait for that to-do; done says there
// is nothing to wait for. Who and what it waits for stay when it waited for the same to-do before.
func (it *InboxItem) FollowTask(todo, title string, now time.Time, done bool) {
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	a := it.Agent
	a.TodoID, a.TaskMatchOf, a.TaskMatchHigh = todo, "", false
	if !it.Open() || done {
		return
	}
	who, next := title, ""
	if it.FollowedTask() == todo {
		if who == "" {
			who = it.Follow.Who
		}
		next = it.Follow.Next
	}
	if r, err := inboxfollowadapt.TaskFollowPlan(assistantwire.TaskID(todo), who, next, instant.At(now)); err == nil {
		at := r.CheckAt
		it.Follow = &assistantwire.InboxFollow{Who: r.Who, Next: r.Next, CheckAt: &at, TargetKind: r.TargetKind, TaskID: r.TaskID}
	}
	if CurrentSuggestion(it) != nil {
		return
	}
	h := it.Handling
	if h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) || a.Wake || h == nil && (a.State == AgentRunning || a.State == AgentQueued) {
		a.Back = HandlingWaiting
		return
	}
	if a.SessionID == "" {
		a.Of = it.Last
	}
	it.SetHandling(HandlingWaiting, "", now)
}

// OwnerPromise is a promise the user made in a conversation.
type OwnerPromise = connectorwire.OwnerPromise

// TaskLink is what a to-do would be linked to the item by.
type TaskLink struct {
	source, title, url string
	provider           assistantwire.ExternalProvider
	todo, session      string
	allowed            bool
}

func (it *InboxItem) TaskLink() TaskLink {
	l := TaskLink{source: it.Source, title: textfmt.ClipRunes(strings.TrimSpace(it.Title), 200), allowed: it.LinksToTask()}
	if c := it.Connector; c != nil {
		l.url = cmp.Or(c.URL, c.OpenURL)
	}
	if len(it.ExternalPath) > 0 {
		l.provider = it.ExternalPath[0].Provider
	}
	if it.Agent != nil {
		l.todo, l.session = it.Agent.TodoID, it.Agent.SessionID
	}
	return l
}

func (l TaskLink) Source() string                           { return l.source }
func (l TaskLink) Title() string                            { return l.title }
func (l TaskLink) URL() string                              { return l.url }
func (l TaskLink) Provider() assistantwire.ExternalProvider { return l.provider }

// Todo is the to-do the item is linked to already, and Session the conversation that processes it.
func (l TaskLink) Todo() string    { return l.todo }
func (l TaskLink) Session() string { return l.session }

// Allowed reports whether the item may be linked.
func (l TaskLink) Allowed() bool { return l.allowed }
