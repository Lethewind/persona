package inboxlink

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Subject is what of an item says which task it is about. It is a value of its own: whoever knows the tasks is asked with
// it while the items are held, and never sees the item.
type Subject struct {
	id, kind, source, last, message string // message is a mail's Message-ID
	at                              time.Time
	open, eligible, pinned          bool // pinned: the context is the newest mail's own text
	hasMail, hasLark, hasConnector  bool
	title, preview, body, context   string
	current                         string   // the context without the background history its source marks
	ruled                           bool     // its source says which messages of the context are the newest
	newest                          []string // those
	links                           []string // Links
	thread                          string   // a connector's
	group, groupThread              string   // the connector a grouped item is of, and its thread
	judged                          string   // the task its newest message was judged to be about, with confidence
	forward                         record.InboxTodoForward
	forwarded                       bool
}

// subjectOf is a Subject before its source's rules (Linker.Subject): its whole context counts as current.
func subjectOf(it *record.InboxItem) Subject {
	s := Subject{id: it.ID, kind: it.Kind, source: it.Source, last: it.Last, at: it.UpdatedAt, open: it.Open(), eligible: it.TaskLinkEligible(),
		pinned: it.BodyOf == it.Last && it.Last != "", hasMail: it.Mail != nil, hasLark: it.Lark != nil, hasConnector: it.Connector != nil,
		title: it.Title, preview: it.Preview, body: it.Body, context: it.Context, current: it.Context, links: Links(it),
		message: cmp.Or(it.Mail, &record.InboxMail{}).MessageID, thread: cmp.Or(it.Connector, &assistantwire.InboxConnector{}).Thread}
	if it.Group != nil {
		s.group, s.groupThread = it.Group.Connector, it.Group.Thread
	}
	// A judgement that is not confirmed lives only in the task's links and never names the task here.
	if a := it.Agent; a != nil && a.TaskMatchOf != "" && a.TaskMatchOf == it.Last && a.TaskMatchHigh {
		s.judged = a.TodoID
	}
	if it.TodoForward != nil {
		s.forward, s.forwarded = *it.TodoForward, true
	}
	return s
}

func (s Subject) ID() string     { return s.id }
func (s Subject) Kind() string   { return s.kind }
func (s Subject) Last() string   { return s.last }
func (s Subject) At() time.Time  { return s.at }
func (s Subject) Open() bool     { return s.open }
func (s Subject) Eligible() bool { return s.eligible }
func (s Subject) Judged() string { return s.judged }

// Group is the connector a grouped item is of, and its thread there.
func (s Subject) Group() (connector, thread string) { return s.group, s.groupThread }

// Forwarded is where the item went before, if it did.
func (s Subject) Forwarded() (record.InboxTodoForward, bool) { return s.forward, s.forwarded }

func (s Subject) texts() []string { return []string{s.title, s.preview, s.body, s.context} }

// PRs are the pull requests the item is about; own when it is one's own thread.
func (s Subject) PRs() (prs []string, own bool) {
	if s.hasConnector || !s.hasMail {
		return taskapp.InboxItemPRs(s.links, "", nil)
	}
	return taskapp.InboxItemPRs(nil, s.message, s.texts())
}

// SourceLinks are the links the source itself gave.
func (s Subject) SourceLinks() []string { return taskapp.ForwardSourceLinks(s.links, s.message) }

// TaskURLs are the pull requests, issues and repository numbers its links and text name.
func (s Subject) TaskURLs(githubOnly bool) (prs, issues, numbers []string) {
	direct, thread := s.links, ""
	if githubOnly && direct != nil {
		direct = direct[:2] // its address and open link
	}
	if s.source == "github" {
		thread = s.thread
	}
	return taskapp.ExtractInboxTaskURLs(direct, s.message, []string{s.title, s.preview, s.body, s.current}, thread, githubOnly)
}

// NewestTexts are the texts that tell what came last, without the older history a context may hold.
func (s Subject) NewestTexts() []string {
	texts := []string{s.title, s.preview, s.body}
	switch {
	case s.ruled:
		texts = append(texts, s.newest...)
	case s.hasMail:
		if s.pinned {
			texts = append(texts, s.context)
		}
	case !s.hasLark && !strings.HasPrefix(s.source, "lark"):
		texts = append(texts, s.context)
	}
	return texts
}

// subject keeps the fields of a Subject its own where another value has one.
type subject = Subject

// Linked is an item with the task it is linked to, and where the item is from.
type Linked struct {
	subject
	todo, url, repo string
	number          uint64
}

func linkedOf(it *record.InboxItem, todo string) Linked {
	repo, _ := Scope(it)
	return Linked{subject: subjectOf(it), todo: todo, url: URL(it), repo: repo, number: Number(it)}
}

func (l Linked) Todo() string   { return l.todo }
func (l Linked) URL() string    { return l.url }
func (l Linked) Repo() string   { return l.repo }
func (l Linked) Number() uint64 { return l.number }
