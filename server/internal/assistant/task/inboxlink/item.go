package inboxlink

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Ref is what a task's link says of the item it is to.
type Ref struct {
	source, title, url string
	provider           assistantwire.ExternalProvider
}

func RefOf(it *record.InboxItem) Ref {
	r := Ref{source: it.Source, title: textfmt.ClipRunes(strings.TrimSpace(it.Title), 200)}
	if it.Connector != nil {
		r.url = textfmt.FirstNonEmpty(it.Connector.URL, it.Connector.OpenURL)
	}
	if len(it.ExternalPath) > 0 {
		r.provider = it.ExternalPath[0].Provider
	}
	return r
}

func (r Ref) Parts() (source, title, url string, provider assistantwire.ExternalProvider) {
	return r.source, r.title, r.url, r.provider
}

// URL is the address of a connector's item, "" for any other.
func URL(it *record.InboxItem) string {
	if it.Connector == nil {
		return ""
	}
	return it.Connector.URL
}

// Number is the pull request's or issue's number of a connector's item, 0 for none.
func Number(it *record.InboxItem) uint64 {
	if it.Connector == nil {
		return 0
	}
	return taskapp.InboxItemNumber(it.Source, it.Connector.Thread)
}

// Links is a connector item's object links: its address, open link, then object, MR and PR tags (none for another).
func Links(it *record.InboxItem) []string {
	c := it.Connector
	if c == nil {
		return nil
	}
	return []string{c.URL, c.OpenURL, source.Tag(c.Tags, connector.TagExternalObject), source.Tag(c.Tags, "mr_url"), source.Tag(c.Tags, "pr_url")}
}

// Texts is the text an item's links are read from, for its task and its PRs.
func Texts(it *record.InboxItem) []string {
	return []string{it.Title, it.Preview, it.Body, it.Context}
}

// PRs is which PRs the item is about (taskapp.InboxItemPRs): a mail's by its text (Texts), any other's by its links.
func PRs(it *record.InboxItem) (prs []string, own bool) {
	return subjectOf(it).PRs()
}

// inputs is what links the item to a task; an item about PRs (PRs) links by those PRs alone.
func inputs(it *record.InboxItem) taskapp.InboxTaskLinkInputs {
	c := cmp.Or(it.Connector, &assistantwire.InboxConnector{})
	prs, _ := PRs(it)
	return taskapp.NewInboxTaskLinkInputs(it.Source, it.Title, it.Preview, it.Context, c.URL, c.Thread, c.Tags).About(prs)
}

// Scope is where an item is from: a GitHub repository (owner/repo, lower case), or else a chat thread's ids.
func Scope(it *record.InboxItem) (repo string, keys []string) {
	c := it.Connector
	if c == nil {
		return "", nil
	}
	return taskapp.ResolveInboxScope(it.Source, c.Thread, func(fn func(key, value string)) {
		for _, tag := range c.Tags {
			fn(tag.Key, tag.Value)
		}
	})
}

var (
	// threadURL: a pull request's or an issue's page on github.com (a comment's anchor allowed), the discussions
	// whose new comments and reviews go to the task's agent; not a CI run (/actions…) or any other page.
	threadURL = lazyre.New(`(?i)^https://(?:www\.)?github\.com/[\w.-]+/[\w.-]+/(?:pull|issues)/[1-9][0-9]*(?:[/#?].*)?$`)
	pullURL   = lazyre.New(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*$`)
)

// Discussion says whether url is a PR's or an issue's discussion on GitHub, the only kind whose new messages go to the
// task's agent as well (#7346).
func Discussion(url string) bool { return threadURL.MatchString(url) }

// OpenPR is an open pull request observed by the GitHub connector, "" for any other item.
func OpenPR(it *record.InboxItem) string {
	if it.Source != "github" || it.Connector == nil || it.Connector.ThreadState != "open" {
		return ""
	}
	if u := taskapp.NormalizePRURL(it.Connector.URL); pullURL.MatchString(u) {
		return u
	}
	return ""
}

// News is what came into an item linked to a task, for the task's supervisor.
type News struct {
	todo, key, openPR string
	in                *prompts.SuperviseInbox
}

func (n News) Todo() string                   { return n.todo }
func (n News) Key() string                    { return n.key }
func (n News) OpenPR() string                 { return n.openPR }
func (n News) Inbox() *prompts.SuperviseInbox { return n.in }

// NewsOf is the news of an item whose new content the twin's pass just took; false when it is linked to no task or its
// newest message is not someone else's. It counts the messages received since the item count at the last news it gave
// (ReceivedSince), and remembers that count. linked: the judge linked it in this pass, so all it holds is new.
func NewsOf(it *record.InboxItem, linked bool) (News, bool) {
	a := it.Agent
	if a == nil {
		return News{}, false
	}
	counted, last := a.Signaled()
	if a.TodoID == "" || it.VisibilityExcluded || !it.Open() || it.ExternallyRouted() || it.Kind == kindBot || !it.TaskLinkEligible() ||
		a.SentOf != "" && a.SentOf == it.Last ||
		last != "" && last == it.Last {
		return News{}, false
	}
	n, seq := it.ReceivedSince(counted, linked)
	a.SignalUpTo(seq, it.Last)
	prs, _ := PRs(it)
	thread := ""
	if it.Source == "github" && Discussion(URL(it)) {
		thread = URL(it)
	}
	return News{todo: a.TodoID, key: it.ID + "@" + it.Last, openPR: OpenPR(it), in: &prompts.SuperviseInbox{
		Item: it.ID, Title: line(it.Title, 80), Sender: line(it.Sender, 40), Preview: line(it.Preview, 140),
		Count: n, URL: thread, PRs: prs}}, true
}

func line(text string, most int) string { return textfmt.Clip(textfmt.OneLine(text), most) }
