package inboxlink

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func assistantConnector(url string) *assistantwire.InboxConnector {
	return &assistantwire.InboxConnector{URL: url}
}

const (
	larkCurrent    = inboxread.LarkCurrentMessages
	larkBackground = inboxread.LarkBackground
)

// The explicit-wait precedence and current-content cases moved here with ForwardIndex from the root
// tests TestInboxAssociationRegisteredLinkPrecedesWaitingLink,
// TestInboxNotificationMatchesExactParkedObject and TestInboxNotificationOnlyCurrentSourceContentWakes.

func TestForwardIndexRegisteredLinkPrecedesWaitingLink(t *testing.T) {
	const source = "https://forge.example.org/team/app/reviews/17"
	if _, _, ok := taskapp.NormalizeTaskLinkURL(source); ok {
		t.Fatalf("built-in provider normalized %q. Use a URL layout no built-in provider recognizes", source)
	}
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "registered"}, []repository.TaskRepository{
		{Links: []repository.TaskLink{{CanonicalURL: source, Kind: "merge_request"}}},
	}, nil)
	now := time.Now()
	idx.Add(ForwardTask{id: "waiting", waitRef: source, waitAt: now.Add(-time.Minute)}, nil, nil)
	it := record.InboxItem{Connector: assistantConnector(source + "#note-1"), UpdatedAt: now}
	if m, ok := idx.Match(subjectOf(&it), func(string) time.Time { return now.Add(-time.Minute) }); !ok || m.TaskID() != "registered" {
		t.Fatalf("registered object should win over the same waiting object: %+v, %v", m, ok)
	}
	it.Connector, it.Preview = nil, source
	// Quoted text never routes to a link registered only by an extension. Since #19421 it may wake the explicit
	// wait on that exact object: the waiting task, marked as a wait match.
	if m, ok := idx.Match(subjectOf(&it), func(string) time.Time { return now.Add(-time.Minute) }); ok && m.TaskID() == "registered" {
		t.Fatalf("a link registered only by an extension gained routing authority from quoted text: %+v", m)
	} else if !ok || m.TaskID() != "waiting" || !m.Wait() {
		t.Fatalf("quoted text did not wake the explicit wait on the same object: %+v, %v", m, ok)
	}
}

func TestForwardIndexNotificationMatchesExactParkedObject(t *testing.T) {
	at := time.Now().Add(-time.Minute)
	wait := func(string) time.Time { return at }
	for _, tc := range []struct {
		name, text           string
		old, ambiguous, want bool
	}{
		{name: "exact notification URL", text: "Release finished: https://release.example.org/tickets/42", want: true},
		{name: "different object", text: "https://release.example.org/tickets/420"},
		{name: "same number on another provider", text: "https://other.example.org/tickets/42"},
		{name: "bare number is not identity", text: "Ticket 42 finished"},
		{name: "older notification", text: "https://release.example.org/tickets/42", old: true},
		{name: "ambiguous tasks", text: "https://release.example.org/tickets/42", ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := NewForwardIndex()
			task := ForwardTask{id: "task-event", waitRef: "https://release.example.org/tickets/42", waitAt: at}
			idx.Add(task, nil, nil)
			if tc.ambiguous {
				other := task
				other.id = "other-task"
				idx.Add(other, nil, nil)
			}
			it := &record.InboxItem{Source: "connector", Kind: "bot", Preview: tc.text, UpdatedAt: at.Add(time.Second)}
			if tc.old {
				it.UpdatedAt = at.Add(-time.Second)
			}
			if m, ok := idx.Match(subjectOf(it), wait); ok != tc.want || ok && (!m.Wait() || m.TaskID() != task.id) {
				t.Fatalf("match=%+v ok=%v", m, ok)
			}
		})
	}
}

func TestForwardRecipientsRequireIndependentLinks(t *testing.T) {
	const a = "https://github.com/example/repo/issues/291"
	const b = "https://github.com/example/repo/issues/292"
	idx := NewForwardIndex()
	idx.Add(NewForwardTask("a").WithDelivery(a, nil), nil, nil)
	idx.Add(NewForwardTask("b").WithDelivery(b, nil), nil, nil)
	item := &record.InboxItem{ID: "item", Last: "one", Connector: &assistantwire.InboxConnector{URL: a, OpenURL: b}}
	matches := idx.Recipients(subjectOf(item), nil)
	if len(matches) != 2 || matches[0].TaskID() != "a" || matches[1].TaskID() != "b" {
		t.Fatalf("independent links: %+v", matches)
	}
	item.TodoForward = &record.InboxTodoForward{TodoID: "a", Last: "one", Status: "forwarded"}
	if !matches[0].Delivered(subjectOf(item)) || matches[1].Delivered(subjectOf(item)) {
		t.Fatal("the row mark belongs only to a")
	}
	idx.Add(NewForwardTask("other").WithDelivery(a, nil), nil, nil)
	if got := idx.Recipients(subjectOf(item), nil); len(got) != 0 {
		t.Fatalf("shared link broadcast: %+v", got)
	}
}

func TestForwardIndexSharedNumberKindsAndCanonicalURLs(t *testing.T) {
	prURL := "https://github.com/example/repo/pull/321"
	issueURL := "https://github.com/example/repo/issues/322"
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "pr-task", prURL: prURL}, nil, nil)
	idx.Add(ForwardTask{id: "issue-task"}, []repository.TaskRepository{{Links: []repository.TaskLink{
		{Kind: "issue", Number: "322", CanonicalURL: issueURL},
	}}}, nil)

	for _, tc := range []struct {
		name, id, thread, url, wantTask, wantURL, wantKind string
	}{
		{
			name: "issue URL on a PR number keeps the issue kind and URL", id: "issue-on-pr",
			thread: "example/repo#321", url: "https://github.com/Example/Repo/issues/321#issuecomment-12",
			wantTask: "pr-task", wantURL: "https://github.com/example/repo/issues/321", wantKind: MatchIssue,
		},
		{
			name: "PR URL on an issue number keeps the PR kind and URL", id: "pr-on-issue",
			thread: "example/repo#322", url: "https://github.com/example/repo/pull/322#discussion_r5",
			wantTask: "issue-task", wantURL: "https://github.com/example/repo/pull/322", wantKind: MatchPullRequest,
		},
		{
			name: "thread-only event synthesizes the PR URL", id: "thread-only",
			thread: "example/repo#321", wantTask: "pr-task",
			wantURL: prURL, wantKind: MatchPullRequest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &record.InboxItem{ID: tc.id, Source: "github", Kind: "mention", Last: "c",
				Connector: &assistantwire.InboxConnector{Thread: tc.thread, URL: tc.url}}
			m, ok := idx.Match(subjectOf(it), nil)
			if !ok || m.TaskID() != tc.wantTask || m.CanonicalURL() != tc.wantURL || m.Kind() != tc.wantKind {
				t.Fatalf("match=%+v ok=%v, want task=%s url=%s kind=%s", m, ok, tc.wantTask, tc.wantURL, tc.wantKind)
			}
		})
	}

	// An invalid #0 thread synthesizes no candidate and matches nothing.
	zero := &record.InboxItem{ID: "zero", Source: "github", Kind: "mention",
		Connector: &assistantwire.InboxConnector{Thread: "example/repo#0"}}
	if m, ok := idx.Match(subjectOf(zero), nil); ok {
		t.Fatalf("invalid #0 thread matched %+v", m)
	}
}

func TestForwardIndexExactIssueURLFromRepositories(t *testing.T) {
	issueURL := "https://github.com/example/repo/issues/200"
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "issue-task"}, []repository.TaskRepository{{Links: []repository.TaskLink{
		{Kind: "issue", Number: "200", CanonicalURL: issueURL},
	}}}, nil)
	it := &record.InboxItem{ID: "issue200", Source: "github", Kind: "mention",
		Connector: &assistantwire.InboxConnector{Thread: "example/repo#200", URL: issueURL + "#issuecomment-5"}}
	m, ok := idx.Match(subjectOf(it), nil)
	if !ok || m.TaskID() != "issue-task" || m.Kind() != MatchIssue || m.CanonicalURL() != issueURL {
		t.Fatalf("match=%+v ok=%v, want issue-task %s", m, ok, issueURL)
	}
}

func TestForwardIndexNotificationOnlyCurrentSourceContentWakes(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	object := "https://release.example.org/tickets/42"
	task := ForwardTask{id: "task-current", waitRef: object, waitAt: at.Add(-time.Minute)}
	currentHeader := "[" + at.Format(time.RFC3339) + "] Release bot: "
	oldHeader := "[" + at.Add(-2*time.Minute).Format(time.RFC3339) + "] Release bot: "
	for _, tc := range []struct {
		name, source, context, bodyOf string
		mail, want                    bool
	}{
		{name: "current bot notification", source: "larkcli", context: "Source context" + larkCurrent + currentHeader + object, want: true},
		{name: "background URL only", source: "larkcli", context: "Source context" + larkCurrent + currentHeader + "Unrelated update" + larkBackground + oldHeader + object},
		{name: "earlier current message only", source: "larkcli", context: "Source context" + larkCurrent + oldHeader + object + "\n" + currentHeader + "Unrelated update"},
		{name: "unframed bot context", source: "larkcli", context: object},
		{name: "verified newest mail body", source: "mail", context: object, bodyOf: "event-current", mail: true, want: true},
		{name: "old mail body", source: "mail", context: object, bodyOf: "previous-event", mail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := NewForwardIndex()
			idx.Add(task, nil, nil)
			item := &record.InboxItem{Source: tc.source, Kind: "bot", Context: tc.context, UpdatedAt: at, Last: "event-current", BodyOf: tc.bodyOf}
			if tc.mail {
				item.Mail = &record.InboxMail{}
			}
			if _, ok := idx.Match(ruledLinker(nil).Subject(item), func(string) time.Time { return task.waitAt }); ok != tc.want {
				t.Fatalf("current source match=%v want=%v", ok, tc.want)
			}
		})
	}
}

func TestForwardIndexMentionUsesCurrentLinks(t *testing.T) {
	const pr = "https://github.com/example/repo/pull/321"
	at := time.Unix(1800000000, 0).UTC()
	header := larkCurrent + "[" + at.Format(time.RFC3339) + "] Sender: "
	idx := NewForwardIndex()
	idx.Add(ForwardTask{id: "task", prURL: pr}, nil, nil)
	for _, tc := range []struct {
		name, source, context string
		want                  bool
	}{
		{"background", "larkcli", header + "Update" + larkBackground + pr, false},
		{"current", "larkcli", header + pr, true},
		{"both", "larkcli", header + pr + larkBackground + pr, true},
		{"other connector", "connector", pr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &record.InboxItem{Source: tc.source, Kind: record.KindMention, UpdatedAt: at, Context: tc.context, Connector: assistantConnector("")}
			if m, ok := idx.Match(ruledLinker(nil).Subject(it), nil); ok != tc.want || ok && m.TaskID() != "task" {
				t.Fatalf("match = %+v, ok = %t", m, ok)
			}
		})
	}
}

// ruledLinker is a linker with the Inbox rules lark-cli's connector supplies.
func ruledLinker(book *ledger.Book) *Linker { return NewLinker(book, ledgertest.SourceRules) }
