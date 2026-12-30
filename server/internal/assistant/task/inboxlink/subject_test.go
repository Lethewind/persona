package inboxlink

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A judgement names the task only while it is a sure one about the newest message.
func TestSubjectNamesOnlyASureJudgement(t *testing.T) {
	for name, tc := range map[string]struct {
		agent record.InboxAgent
		want  string
	}{
		"sure":                {record.InboxAgent{TodoID: "t", TaskMatchOf: "m2", TaskMatchHigh: true}, "t"},
		"not sure":            {record.InboxAgent{TodoID: "t", TaskMatchOf: "m2"}, ""},
		"of an older message": {record.InboxAgent{TodoID: "t", TaskMatchOf: "m1", TaskMatchHigh: true}, ""},
		"of no message named": {record.InboxAgent{TodoID: "t", TaskMatchHigh: true}, ""},
	} {
		if got := subjectOf(&record.InboxItem{Last: "m2", Agent: &tc.agent}).Judged(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Where the item went before is told as it was when it was asked about: the subject is a value of its own.
func TestSubjectKeepsWhereTheItemWent(t *testing.T) {
	it := &record.InboxItem{ID: "a", Last: "m1"}
	if _, was := subjectOf(it).Forwarded(); was {
		t.Fatal("an item that went nowhere was forwarded")
	}
	it.TodoForward = &record.InboxTodoForward{TodoID: "t", Status: "forwarded", Last: "m1"}
	s := linkedOf(it, "t")
	it.TodoForward.TodoID, it.Last = "other", "m2"
	if to, was := s.Forwarded(); !was || to.TodoID != "t" || to.Last != "m1" || s.Last() != "m1" || s.Todo() != "t" {
		t.Fatalf("forwarded %v to %+v, last %q, linked to %q", was, to, s.Last(), s.Todo())
	}
}

func TestExtractInboxGitHubURLsFromMailAndThread(t *testing.T) {
	// Mail Message-ID extraction.
	mailItem := &record.InboxItem{
		ID:     "mail:gh1",
		Source: "mail",
		Kind:   record.KindMail,
		Title:  "Re: [example/repo] Fix bug (#99)",
		Mail:   &record.InboxMail{MessageID: strings.Join([]string{"<example/repo/pull/99/c12345", "github.com>"}, "@")},
	}
	prs, issues, _ := subjectOf(mailItem).TaskURLs(true)
	if len(prs) != 1 || prs[0] != "https://github.com/example/repo/pull/99" || len(issues) != 0 {
		t.Fatalf("mail Message-ID extract = prs:%v issues:%v", prs, issues)
	}

	// Fallback thread extraction must reject #0 (and #00) and normalize positive numbers.
	for _, invalidThread := range []string{"example/repo#0", "example/repo#00", "example/repo#999999999999999999999999"} {
		it := &record.InboxItem{
			ID:        "github:zero",
			Source:    "github",
			Connector: &assistantwire.InboxConnector{Thread: invalidThread},
		}
		gotPRs, gotIssues, gotFallback := subjectOf(it).TaskURLs(true)
		if len(gotPRs) != 0 || len(gotIssues) != 0 || len(gotFallback) != 0 {
			t.Fatalf("extractInboxGitHubURLs(thread=%q) = (%v, %v, %v), want all empty", invalidThread, gotPRs, gotIssues, gotFallback)
		}
	}
	validThreadItem := &record.InboxItem{
		ID:        "github:thread42",
		Source:    "github",
		Connector: &assistantwire.InboxConnector{Thread: " Example/Repo#042 "},
	}
	_, _, gotFallback := subjectOf(validThreadItem).TaskURLs(true)
	if len(gotFallback) != 1 || gotFallback[0] != "example/repo#42" {
		t.Fatalf("extractInboxGitHubURLs(thread=Example/Repo#042) fallback = %v, want [example/repo#42]", gotFallback)
	}
}
