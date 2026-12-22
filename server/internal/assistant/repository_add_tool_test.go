//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func answerRepositoryCard(t *testing.T, s *Service, answer proto.Resolution, inspect func(proto.Interaction)) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		card, ok := awaitCard(s)
		if !ok {
			t.Error("no repository confirmation card")
			return
		}
		inspect(card)
		raw, _ := json.Marshal(answer)
		if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}()
	return done
}

func TestRepositoryAddToolConfirmationAndSharedStore(t *testing.T) {
	s, checks := repositoryService(t, ruleStore{&memStore{}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	allow := true
	done := answerRepositoryCard(t, s, proto.Resolution{Allow: &allow}, func(card proto.Interaction) {
		if card.ToolName != "repository_add" || card.Kind != proto.IxPermission || card.SessionID != "c1" || !strings.Contains(card.Summary, "gitlab.example.com/example/subgroup/project") {
			t.Errorf("unexpected card: %+v", card)
		}
		doc, _ := s.repositoryDocument(ctx)
		if len(doc.Repositories) != 0 || *checks != 0 {
			t.Error("repository saved or checked before approval")
		}
	})
	out := repositoryAddCall(ctx, s, "repository_add", repoExample)
	<-done
	var binding RepositoryBinding
	if out.IsError || json.Unmarshal([]byte(out.Content[0].Text), &binding) != nil || binding.ID == "" || binding.VerifiedAt.IsZero() || *checks != 1 {
		t.Fatalf("add: %+v, checks %d", out, *checks)
	}
	if w := placeDo(s, "", "GET", repoBase+"/"+binding.ID, ""); w.Code != 200 || !strings.Contains(w.Body.String(), binding.ID) {
		t.Fatalf("MCP save not visible to Settings: %d %s", w.Code, w.Body)
	}
	if out := repositoryAddCall(ctx, s, "repository_add", repoExample); !out.IsError || !strings.Contains(out.Content[0].Text, "repository_duplicate") || len(s.pendingQuestions()) != 0 || *checks != 1 {
		t.Fatalf("duplicate was not refused before confirmation: %+v", out)
	}
}

const repositoryReferenceArgs = `{"url":"ssh://git@code.example.test:2222/Team/Project.git","save_mode":"reference","agent_check_url":"https://checks.example.test/runs/7?view=summary#result"}`

func TestRepositoryAddReferenceShowsAndSavesEvidence(t *testing.T) {
	s, checks := repositoryService(t, ruleStore{&memStore{}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const url = "https://code.example.test/Team/Project"
	const evidence = "https://checks.example.test/runs/7?view=summary#result"
	allow := true
	done := answerRepositoryCard(t, s, proto.Resolution{Allow: &allow}, func(card proto.Interaction) {
		var shown repositorySaveRequest
		if err := json.Unmarshal(card.ToolInput, &shown); err != nil || card.Kind != proto.IxPermission ||
			shown.URL != url || shown.Name != "Project" || shown.AgentCheckURL != evidence || shown.SaveMode != "reference" ||
			!strings.Contains(card.Summary, evidence) {
			t.Errorf("confirmation card: %+v, input %+v, error %v", card, shown, err)
		}
		doc, err := s.repositoryDocument(ctx)
		if err != nil || doc.Revision != 0 || len(doc.Repositories) != 0 || *checks != 0 {
			t.Errorf("before approval: %+v, checks %d, error %v", doc, *checks, err)
		}
	})
	out := repositoryAddCall(ctx, s, "repository_add", repositoryReferenceArgs)
	<-done
	var saved struct {
		RepositoryBinding
		RepoID             string `json:"repo_id"`
		VerificationStatus string `json:"verification_status"`
	}
	if out.IsError || json.Unmarshal([]byte(out.Content[0].Text), &saved) != nil ||
		saved.RepoID == "" || saved.ID != saved.RepoID || saved.CanonicalURL != url || saved.Name != "Project" ||
		saved.CloneURL != "ssh://git@code.example.test:2222/Team/Project.git" || saved.VerificationStatus != "unverified" ||
		!saved.VerifiedAt.IsZero() || saved.AgentCheckURL != evidence || *checks != 0 {
		t.Fatalf("reference save: %+v, decoded %+v, checks %d", out, saved, *checks)
	}
	for tool, args := range map[string]string{"repositories_list": "{}", "repository_get": `{"id":"` + saved.ID + `"}`} {
		text, err := s.toolRepositories(ctx, tool, json.RawMessage(args))
		if err != nil || !strings.Contains(text, evidence) || !strings.Contains(text, `"verification_status":"unverified"`) ||
			strings.Contains(text, "verified_at") {
			t.Fatalf("%s: %s, %v", tool, text, err)
		}
	}
	duplicate := repositoryAddCall(ctx, s, "repository_add", `{"url":"`+url+`","save_mode":"reference"}`)
	if !duplicate.IsError || !strings.Contains(duplicate.Content[0].Text, "repository_duplicate") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("duplicate reached confirmation: %+v", duplicate)
	}
}

func TestRepositoryAddReferenceWithoutApprovalOrAfterDuplicate(t *testing.T) {
	const duplicate = `{"url":"https://code.example.test/Team/Project","save_mode":"reference"}`
	for _, scenario := range []string{"decline", "timeout", "duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			s, checks := repositoryService(t, ruleStore{&memStore{}})
			limit := 5 * time.Second
			if scenario == "timeout" {
				limit = 250 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			done := make(chan proto.ToolResult, 1)
			go func() { done <- repositoryAddCall(ctx, s, "repository_add", repositoryReferenceArgs) }()
			card, ok := awaitCard(s)
			if !ok {
				t.Fatal("reference confirmation did not open")
			}
			var wantRevision int64
			if scenario == "duplicate" {
				if w := placeDo(s, "", "POST", repoBase, duplicate); w.Code != 200 {
					t.Fatalf("concurrent save: %d %s", w.Code, w.Body)
				}
				wantRevision = 1
			}
			if scenario != "timeout" {
				allow := scenario == "duplicate"
				if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); !answerEnded(err, map[bool]string{true: "approval_stale"}[allow]) {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("repository tool did not return")
			}
			doc, err := s.repositoryDocument(t.Context())
			if err != nil || doc.Revision != wantRevision || int64(len(doc.Repositories)) != wantRevision || *checks != 0 {
				t.Fatalf("catalog after %s: %+v, checks %d, error %v", scenario, doc, *checks, err)
			}
		})
	}
}

func TestRepositoryAddToolRefusesInvalidAndUnapprovedChanges(t *testing.T) {
	s, checks := repositoryService(t, ruleStore{&memStore{}})
	for _, args := range []string{`null`, `{"url":"https://token@code.example.com/example/project"}`, `{"url":"https://github.com/example/project","manager_id":"other"}`, `{"url":null}`, repoExample + `{}`,
		`{"url":"https://code.example.test/Team/Project","save_mode":"reference","agent_check_url":"https://checks.example.test/?token=secret"}`} {
		if out := repositoryAddCall(context.Background(), s, "repository_add", args); !out.IsError || len(s.pendingQuestions()) != 0 {
			t.Fatalf("accepted invalid input: %s: %+v", args, out)
		}
	}
	allow := true
	for _, answer := range []proto.Resolution{{Allow: &allow, AnsweredBy: "assistant"}, {Dismiss: true}, {Allow: new(bool)}} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		done := answerRepositoryCard(t, s, answer, func(proto.Interaction) {})
		out := repositoryAddCall(ctx, s, "repository_add", repoExample)
		<-done
		cancel()
		if out.IsError || *checks != 0 {
			t.Fatalf("unapproved mutation: %+v, checks %d", out, *checks)
		}
	}
	doc, _ := s.repositoryDocument(context.Background())
	if len(doc.Repositories) != 0 {
		t.Fatal("unapproved repository was saved")
	}
}
