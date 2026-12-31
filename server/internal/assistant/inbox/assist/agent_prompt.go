package assist

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/prompts"
)

// AgentFor builds the first prompt of the conversation that handles an item. The source reference names the same
// chat/document/mail thread the item came from, and the chain is included when the Agent resumes or retries.
func (s *Sorter) AgentFor(it *record.InboxItem, owner string, linked *prompts.InboxTask, larkDefault int, loc *time.Location,
	language string) prompts.InboxAgent {
	a := prompts.InboxAgent{Language: language, Owner: owner, EventID: it.ID, Title: it.Title,
		Item: s.PromptItemIn(it, language), Task: it.Agent.Task, Reason: it.Agent.Reason, Linked: linked}
	a.Resumed = len(it.Agent.Lost) > 0
	if a.Resumed || it.Agent.HasRetryNote() {
		a.Recap = it.Recap
		a.Chain = inboxreconcile.CollectMapped(it.Chain, func(e record.InboxChainEntry) (string, bool) {
			return inboxreconcile.FormatChainLine(e.At, e.Text, e.Detail, loc), true
		})
	}
	a.Notes = inboxreconcile.CollectFiltered(it.Agent.Pending,
		func(n record.InboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages },
		func(n record.InboxNote) string { return RenderHandlingNote(n, owner, language) })
	s.AgentSourceRef(it, larkDefault).ApplyToInboxAgent(&a)
	return a
}

// RenderHandlingNote renders one pending note in the owner's language ("" the default).
func RenderHandlingNote(n record.InboxNote, owner, language string) string {
	return prompts.RenderInboxHandlingNote(n.Name, prompts.InboxHandlingNote{Language: language, Owner: owner, Text: n.Text,
		Edited: n.Edited, AutoStarted: n.AutoStarted, Failed: n.Failed, Context: n.Context, Machine: n.Machine,
		Session: n.Session, Continued: n.Continued, Who: n.Who, Next: n.Next, TaskID: string(n.TaskID), Checks: n.Checks})
}

func (s *Sorter) AgentSourceRef(it *record.InboxItem, larkDefault int) inboxcontext.AgentSourceRef {
	switch {
	case it.Lark != nil:
		return inboxcontext.NewLarkAgentSourceRef(it.Lark.FeedID, it.LarkAccount(), larkDefault)
	case it.Doc != nil:
		return inboxcontext.NewDocAgentSourceRef(it.Doc.URL, len(it.Doc.Rows) > 0)
	case it.Moment != nil:
		return inboxcontext.NewMomentAgentSourceRef(it.Moment.PostID)
	case it.Connector != nil:
		var name, via, viaSource string
		if v, ok := s.desk.Subscription(it.Source); ok {
			name, via, viaSource = s.desk.Said(it.Source), v.Connector(), v.Source()
		}
		return inboxcontext.NewConnectorAgentSourceRef(it.Source, it.Connector.URL, it.Connector.ReplyTo, name, via, viaSource)
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return inboxcontext.NewMailAgentSourceRef(it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[len(it.Mail.UIDs)-1])
	}
	return inboxcontext.AgentSourceRef{}
}

// RecentChatMatters are the matters of the item's chat that were filed lately, for its conversation's first message.
func RecentChatMatters(filed []record.InboxItem, it *record.InboxItem, now time.Time, window time.Duration, loc *time.Location) []prompts.InboxRecentChatMatter {
	matters := map[string]record.InboxItem{}
	for _, o := range filed {
		matters[o.ID] = o
	}
	key := it.ChatKey()
	return inboxautoagent.SelectRecentChatMatters(matters, it.ID, key, now, window, inboxautoagent.MaxRecentChatMatters, loc,
		func(o record.InboxItem) (string, string, string, string, string, string, time.Time, bool) {
			return o.ID, key, o.Title, o.Summary, o.Recap, o.DoneBy, *o.DoneAt, true
		})
}
