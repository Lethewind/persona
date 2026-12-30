package inboxlink

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// The multi-host and cross-object URL rows that used to be asserted end to end in root
// TestInboxTodoForwardMultiHostMRAndSelfAuthorSemantics and
// TestInboxTodoForwardPROverIssuePrecedenceAndTodoRepositories: Subject.PRs/TaskURLs name the object the event is
// about before the root index binds it to a task.
func TestSubjectPRsFromConnectorTagsAndMailBody(t *testing.T) {
	const mrURL = "https://git.example.com/team/app/merge_requests/881"
	const glURL = "https://gitlab.example.com/group/sub/app/-/merge_requests/42"
	ci := &record.InboxItem{
		ID: "ext:mr881-ci", Source: "forge", Kind: "mr_ci", Sender: "Forge CI",
		Connector: &assistantwire.InboxConnector{
			URL: mrURL + "?tab=pipelines#job-9",
			Tags: []connector.Tag{
				{Key: "sender", Value: "Forge CI"},
				{Key: "author", Value: "alice"},
				{Key: "mr_url", Value: mrURL},
			},
		},
	}
	if got, own := PRs(ci); !own || !reflect.DeepEqual(got, []string{mrURL}) {
		t.Fatalf("connector PRs = %v own=%v, want [%s] own=true", got, own, mrURL)
	}

	gl := &record.InboxItem{
		ID: "mail:gl42", Source: "mail", Kind: record.KindMail,
		Body: "Please check " + glURL + "/diffs#note_77",
		Mail: &record.InboxMail{AccountID: "m1"},
	}
	if got, own := PRs(gl); own || !reflect.DeepEqual(got, []string{glURL}) {
		t.Fatalf("mail PRs = %v own=%v, want [%s] (subpath stripped)", got, own, glURL)
	}
}

func TestSubjectTaskURLsSeparatePRLinkFromIssueInText(t *testing.T) {
	it := &record.InboxItem{
		ID: "github:pr100", Source: "github", Kind: "mention",
		Preview: "Fixes https://github.com/example/repo/issues/200 - please add tests",
		Context: "Fixes https://github.com/example/repo/issues/200\nPlease add a test.",
		Connector: &assistantwire.InboxConnector{
			Thread: "example/repo#100",
			URL:    "https://github.com/Example/Repo/pull/100#discussion_r999",
		},
	}
	prs, issues, _ := subjectOf(it).TaskURLs(false)
	if want := []string{"https://github.com/example/repo/pull/100"}; !reflect.DeepEqual(prs, want) {
		t.Fatalf("prs = %v, want %v", prs, want)
	}
	if want := []string{"https://github.com/example/repo/issues/200"}; !reflect.DeepEqual(issues, want) {
		t.Fatalf("issues = %v, want %v", issues, want)
	}
}
