package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
)

type deploymentVerifierExt struct {
	waiverGitHubExt
	installed bool
	unmerged  bool
	state     wire.DeployState
	calls     []extwire.DeployCheckRequest
}

func (e *deploymentVerifierExt) GitHubGet(ctx context.Context, path string, out any) (bool, error) {
	if e.unmerged && path == "/repos/o/r/pulls/9" {
		return true, json.Unmarshal([]byte(`{"merged":false}`), out)
	}
	if path == "/repos/nwverse/persona/pulls/9" {
		path = "/repos/o/r/pulls/9"
	}
	return e.waiverGitHubExt.GitHubGet(ctx, path, out)
}

func (e *deploymentVerifierExt) DeploymentVerifiers() []extwire.DeploymentVerifierInfo {
	if !e.installed {
		return nil
	}
	item, _ := e.DeploymentVerifierFor("production", "github.com/o/r")
	return []extwire.DeploymentVerifierInfo{item}
}

func (e *deploymentVerifierExt) DeploymentVerifierFor(environment, repo string) (extwire.DeploymentVerifierInfo, bool) {
	return extwire.DeploymentVerifierInfo{ID: "ext:deploy/check", Environments: []string{"production"}, Hosts: []string{"github.com"},
		On: true, Available: true}, e.installed && environment == "production" && strings.HasPrefix(repo, "github.com/")
}

func (e *deploymentVerifierExt) CheckDeployment(_ context.Context, in extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
	e.calls = append(e.calls, in)
	return extwire.DeployCheckOutcome{Verifier: "ext:deploy/check", State: e.state, RunningVersion: "build-42"}
}

func TestExternalDeploymentVerifierReviewGate(t *testing.T) {
	for _, tc := range []struct {
		name, pr              string
		state                 wire.DeployState
		on, installed, waiver bool
		unmerged              bool
		wantClosed, wantRPC   bool
	}{
		{name: "disabled keeps the old waiver", state: wire.DeployStateOut, installed: true, waiver: true, wantClosed: true},
		{name: "in passes without a waiver", state: wire.DeployStateIn, on: true, installed: true, wantClosed: true, wantRPC: true},
		{name: "out blocks even with a waiver", state: wire.DeployStateOut, on: true, installed: true, waiver: true, wantRPC: true},
		{name: "unknown blocks even with a waiver", state: wire.DeployStateUnknown, on: true, installed: true, waiver: true, wantRPC: true},
		{name: "unverified without a waiver", state: wire.DeployStateUnverified, on: true, installed: true, wantRPC: true},
		{name: "unverified with a waiver", state: wire.DeployStateUnverified, on: true, installed: true, waiver: true, wantClosed: true, wantRPC: true},
		{name: "no match keeps the old waiver", on: true, waiver: true, wantClosed: true},
		{name: "unmerged blocks before deployment dispatch", on: true, installed: true, state: wire.DeployStateIn, unmerged: true, waiver: true},
		{name: "Persona always uses the local verifier", pr: "https://github.com/nwverse/persona/pull/9", on: true, installed: true, state: wire.DeployStateIn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := tc.pr
			if pr == "" {
				pr = "https://github.com/o/r/pull/9"
			}
			database, store := openTerminalTestDB(t)
			now := time.Now().UTC().Truncate(time.Second)
			const task = "todo_external_deploy"
			seedNonPRDeliveryTask(t, database, store, task, "verified", now)
			if err := store.PutSetting(t.Context(), "assistant", map[string]any{
				"main": "owner", "tasks_kernel": true, "external_deploy_verifiers": tc.on,
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.ImportTodoRepositoryLinkDetails(t.Context(), task, []repository.LinkInput{{URL: pr, Role: repository.LinkRoleDelivery}}, "explicit"); err != nil {
				t.Fatal(err)
			}
			var decision string
			if tc.waiver {
				decision = "dec_deployed"
				if _, err := database.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
					ID: decision, TodoID: task, Question: "Confirm the release?", Choice: "Confirmed live, close",
					Source: db.DecisionCard, SourceMachine: "box", SourceSession: "owner", CreatedAt: now.Add(time.Hour),
				}); err != nil {
					t.Fatal(err)
				}
			}
			service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
			ext := &deploymentVerifierExt{installed: tc.installed, state: tc.state, unmerged: tc.unmerged}
			service.SetExtensions(ext)
			result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: waiverReviewArgs(task, decision)})
			row, err := database.GetTodo(t.Context(), task)
			if err != nil || (row.DoneAt != nil) != tc.wantClosed || result.IsError == tc.wantClosed {
				t.Fatalf("closed=%t, want %t (read=%v, review=%+v)", row.DoneAt != nil, tc.wantClosed, err, result)
			}
			want := extwire.DeployCheckRequest{Environment: "production", Repository: "github.com/o/r", Commit: strings.Repeat("a", 40), PRURL: pr}
			if tc.wantRPC {
				if len(ext.calls) != 1 || ext.calls[0] != want {
					t.Fatalf("deploy.check calls=%+v, want one call for the upstream merge %+v", ext.calls, want)
				}
			} else if len(ext.calls) != 0 {
				t.Fatalf("unexpected deploy.check calls: %+v", ext.calls)
			}
		})
	}
}

type deploymentCodeHost struct {
	deploymentVerifierExt
	repository.Extensions
}

const (
	externalReviewURL = "https://forge.example/team/app/reviews/9"
	externalRepoID    = "ext:forge/review"
)

func (h *deploymentCodeHost) DeploymentVerifiers() []extwire.DeploymentVerifierInfo {
	item, _ := h.DeploymentVerifierFor("production", "forge.example/team/app")
	return []extwire.DeploymentVerifierInfo{item}
}

func (*deploymentCodeHost) DeploymentVerifierFor(env, repo string) (extwire.DeploymentVerifierInfo, bool) {
	return extwire.DeploymentVerifierInfo{ID: "ext:deploy/check", Environments: []string{"production"},
		Repositories: []string{"forge.example/team/app"}, On: true, Available: true}, env == "production" && repo == "forge.example/team/app"
}

func (*deploymentCodeHost) RepositoryProviderForHost(host string) (repository.ProviderInfo, bool) {
	return repository.ProviderInfo{ID: externalRepoID, Hosts: []string{"forge.example"}, State: repository.ProviderAvailable,
		Capabilities: []string{"pr_status"}}, host == "forge.example"
}

func (h *deploymentCodeHost) RepositoryProviders() []repository.ProviderInfo {
	info, _ := h.RepositoryProviderForHost("forge.example")
	return []repository.ProviderInfo{info}
}

func (*deploymentCodeHost) RepositoryParse(context.Context, string, string) (repository.Parsed, error) {
	return repository.Parsed{Identity: repository.Identity{Provider: externalRepoID, InstanceURL: "https://forge.example",
		Path: "team/app", CanonicalURL: "https://forge.example/team/app"}}, nil
}

func (*deploymentCodeHost) RepositoryLink(context.Context, repository.Identity, repository.LinkInput) (repository.TaskLink, error) {
	return repository.TaskLink{Kind: "pull_request", Number: "9", CanonicalURL: externalReviewURL}, nil
}

func (*deploymentCodeHost) RepositoryPRStatus(context.Context, string, string) (repository.ReviewStatus, error) {
	return repository.ReviewStatus{State: repository.ReviewMerged, MergeCommit: strings.Repeat("b", 40), HeadSHA: strings.Repeat("a", 40)}, nil
}

func TestExternalDeploymentUsesCodeHostResolvedRepositoryAndMerge(t *testing.T) {
	database, store := openTerminalTestDB(t)
	const task = "todo_external_code_host"
	seedNonPRDeliveryTask(t, database, store, task, "verified", time.Now().UTC().Truncate(time.Second))
	if err := store.PutSetting(t.Context(), "assistant", json.RawMessage(`{"main":"owner","tasks_kernel":true,"external_deploy_verifiers":true}`)); err != nil {
		t.Fatal(err)
	}
	host := &deploymentCodeHost{deploymentVerifierExt: deploymentVerifierExt{state: wire.DeployStateIn}}
	parsed, _ := host.RepositoryParse(t.Context(), externalRepoID, externalReviewURL)
	link, _ := host.RepositoryLink(t.Context(), parsed.Identity, repository.LinkInput{URL: externalReviewURL})
	if _, _, err := store.ImportTodoRepositoryLinkDetails(t.Context(), task, []repository.LinkInput{{
		URL: externalReviewURL, Role: repository.LinkRoleDelivery, Resolved: &repository.ResolvedLink{
			Source: repository.SourceSnapshot{Identity: parsed.Identity}, Link: link,
		},
	}}, "explicit"); err != nil {
		t.Fatal(err)
	}
	service := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	service.SetExtensions(host)
	result := service.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "test-machine", SessionID: "owner", Arguments: waiverReviewArgs(task, "")})
	row, err := database.GetTodo(t.Context(), task)
	if err != nil || row.DoneAt == nil || result.IsError {
		t.Fatalf("external review failed (read = %v): %+v", err, result)
	}
	want := extwire.DeployCheckRequest{Environment: "production", Repository: "forge.example/team/app", Commit: strings.Repeat("b", 40), PRURL: externalReviewURL}
	if len(host.calls) != 1 || host.calls[0] != want {
		t.Fatalf("deploy.check calls = %+v, want %+v", host.calls, want)
	}
}
