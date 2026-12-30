package inboxlink

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTaskURLsFromMailAndThread(t *testing.T) {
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

	for _, invalidThread := range []string{"example/repo#0", "example/repo#00", "example/repo#999999999999999999999999"} {
		it := &record.InboxItem{
			ID:        "github:zero",
			Source:    "github",
			Connector: &assistantwire.InboxConnector{Thread: invalidThread},
		}
		gotPRs, gotIssues, gotFallback := subjectOf(it).TaskURLs(true)
		if len(gotPRs) != 0 || len(gotIssues) != 0 || len(gotFallback) != 0 {
			t.Fatalf("TaskURLs(thread=%q) = (%v, %v, %v), want all empty", invalidThread, gotPRs, gotIssues, gotFallback)
		}
	}
	validThreadItem := &record.InboxItem{
		ID:        "github:thread42",
		Source:    "github",
		Connector: &assistantwire.InboxConnector{Thread: " Example/Repo#042 "},
	}
	_, _, gotFallback := subjectOf(validThreadItem).TaskURLs(true)
	if len(gotFallback) != 1 || gotFallback[0] != "example/repo#42" {
		t.Fatalf("TaskURLs(thread=Example/Repo#042) fallback = %v, want [example/repo#42]", gotFallback)
	}
}
