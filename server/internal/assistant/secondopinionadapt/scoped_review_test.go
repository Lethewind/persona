package secondopinionadapt_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func reviewFixture(t *testing.T, handler http.HandlerFunc) (*fakeHost, *secondopinionadapt.Client) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	host := newFakeHost(server.URL)
	host.plans["plan"] = assistantwire.SecondOpinionPlanInput{PlanID: "plan", DirectionID: "project", Tasks: []assistantwire.SecondOpinionPlanTaskInput{{Prompt: "Project plan"}}}
	host.decisions["decision"] = assistantwire.SecondOpinionDecisionInput{TodoID: "decision", DirectionID: "project", AskedAt: host.now, Question: "Proceed with release?"}
	host.worktrees["local:agent"] = assistantwire.SecondOpinionSessionWorktree{MachineID: "local", Cwd: "/checkout"}
	host.identities["/checkout"] = proto.RepositoryIdentity{IsRepo: true, Origin: "example.com/team/project", Root: "/checkout"}
	host.trackedRes = proto.WorktreeReadTrackedResult{Origin: "example.com/team/project", Root: "/checkout", Files: []proto.WorktreeTrackedFile{reviewFile("file.txt", "tracked evidence")}}
	return host, secondopinionadapt.NewClient(host)
}

func reviewFile(path, text string) proto.WorktreeTrackedFile {
	sum := sha256.Sum256([]byte(text))
	return proto.WorktreeTrackedFile{Path: path, Content: text, BytesRead: len(text), SHA256: hex.EncodeToString(sum[:])}
}

func reviewRequest() wire.ReviewRunParams {
	return wire.ReviewRunParams{Ticket: "0123456789abcdef0123456789abcdef", Instructions: "Check rollback", MaxOutputTokens: 1024}
}

func activeReview() bool { return true }

func requireReviewError(t *testing.T, err error, code string) {
	t.Helper()
	var failure *rpc.Error
	if !errors.As(err, &failure) || failure.Code != code || len(failure.Data) != 0 || strings.Contains(err.Error(), "/checkout") {
		t.Fatalf("expected %s without internal details, got %v", code, err)
	}
}

func TestScopedReviewSnapshotAndSharedQuota(t *testing.T) {
	var calls atomic.Int32
	host, port := reviewFixture(t, func(response http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(request.Body)
		var body struct {
			MaxTokens int               `json:"max_tokens"`
			Messages  []json.RawMessage `json:"messages"`
			Tools     []json.RawMessage `json:"tools"`
		}
		if json.Unmarshal(raw, &body) != nil || body.MaxTokens != 1024 || len(body.Messages) != 1 || len(body.Tools) != 0 {
			t.Errorf("not one bounded tool-free turn: %s", raw)
		}
		for _, required := range []string{"Check rollback", "Proceed with release?", "tracked evidence"} {
			if !strings.Contains(string(raw), required) {
				t.Errorf("missing %q", required)
			}
		}
		fmt.Fprint(response, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"Review result"}]}`)
	})
	host.loc = time.FixedZone("owner", 9*3600)
	_, err := port.SavePolicy(t.Context(), assistantwire.SecondOpinionPolicy{DailyLimit: 1, ProviderRepoAllowlist: map[string][]string{host.binding.Provider: {host.trackedRes.Origin}}})
	if err != nil {
		t.Fatal(err)
	}
	source := wire.ReviewSource{TodoID: "decision", ContextFiles: []string{"file.txt"}}
	result, err := port.RunScopedReview(t.Context(), "local", "agent", false, source, reviewRequest(), activeReview)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if wire.ValidateResult("review.run", raw) != nil || result.Text != "Review result" || result.Used != 1 || result.Limit != 1 || result.ResetsAt.Hour() != 0 || result.ResetsAt.Location() != host.loc ||
		result.Snapshot.ContentHash != secondopinionadapt.DecisionContentHash(host.decisions["decision"]) || len(result.Snapshot.Files) != 1 || result.Snapshot.Files[0].Sha256 != host.trackedRes.Files[0].SHA256 {
		t.Fatalf("invalid receipt %s", raw)
	}
	events, _ := json.Marshal(host.events)
	if len(host.events) != 1 || strings.Contains(string(events), "Review result") || strings.Contains(string(events)+string(raw), "tracked evidence") {
		t.Fatalf("unexpected writeback: %s, %s", events, raw)
	}
	restarted := secondopinionadapt.NewClient(host)
	_, err = restarted.RunScopedReview(t.Context(), "local", "agent", false, source, reviewRequest(), activeReview)
	requireReviewError(t, err, "review_quota_exceeded")
	if host.readCalls != 1 {
		t.Fatal("read another file after exhausting the daily allowance")
	}
	_, err = restarted.RunScopedReview(t.Context(), "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, reviewRequest(), activeReview)
	requireReviewError(t, err, "review_quota_exceeded")
	host.now = result.ResetsAt
	if _, err = restarted.RunScopedReview(t.Context(), "local", "agent", false, source, reviewRequest(), activeReview); err != nil || calls.Load() != 2 {
		t.Fatalf("reset: calls=%d error=%v", calls.Load(), err)
	}
}

func TestScopedReviewRejectsUntrustedInputs(t *testing.T) {
	host, port := reviewFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected model call") })
	ctx := t.Context()
	plan := wire.ReviewSource{PlanID: "plan"}
	decision := wire.ReviewSource{TodoID: "decision", ContextFiles: []string{"file.txt"}}
	for _, test := range []struct {
		session string
		owner   bool
		source  wire.ReviewSource
	}{
		{"other", true, plan}, {"agent", false, plan}, {"other", false, decision}, {"", true, plan},
		{"conversation", true, wire.ReviewSource{}}, {"conversation", true, wire.ReviewSource{PlanID: "plan", TodoID: "decision"}},
	} {
		_, err := port.RunScopedReview(ctx, "local", wireids.SessionID(test.session), test.owner, test.source, reviewRequest(), activeReview)
		requireReviewError(t, err, "permission_denied")
	}
	for _, grants := range []map[string][]string{nil, {"other": {host.trackedRes.Origin}}, {host.binding.Provider: {"example.com/team/other"}}} {
		if _, err := port.SavePolicy(ctx, assistantwire.SecondOpinionPolicy{DailyLimit: 1, ProviderRepoAllowlist: grants}); err != nil {
			t.Fatal(err)
		}
		_, err := port.RunScopedReview(ctx, "local", "agent", false, decision, reviewRequest(), activeReview)
		requireReviewError(t, err, "permission_denied")
	}
	if host.readCalls != 0 {
		t.Fatal("read files without provider-specific consent")
	}
	_, err := port.SavePolicy(ctx, assistantwire.SecondOpinionPolicy{DailyLimit: 1, ProviderRepoAllowlist: map[string][]string{host.binding.Provider: {host.trackedRes.Origin, "example.com/team/other"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{"../file"}, {"/file"}, {"file", "file"}, {"a", "b", "c", "d", "e", "f", "g", "h", "i"}} {
		_, err := port.RunScopedReview(ctx, "local", "agent", false, wire.ReviewSource{TodoID: "decision", ContextFiles: paths}, reviewRequest(), activeReview)
		if err == nil || host.readCalls != 0 {
			t.Fatalf("accepted %q", paths)
		}
	}
	for _, request := range []wire.ReviewRunParams{{Instructions: strings.Repeat("\u754c", 3000), MaxOutputTokens: 512}, {Instructions: "Review", MaxOutputTokens: 0}, {Instructions: "Review", MaxOutputTokens: 16385}} {
		_, err := port.RunScopedReview(ctx, "local", "conversation", true, plan, request, activeReview)
		requireReviewError(t, err, "review_budget_exceeded")
	}
	host.trackedRes.Origin = "example.com/team/other"
	_, err = port.RunScopedReview(ctx, "local", "agent", false, decision, reviewRequest(), activeReview)
	requireReviewError(t, err, "permission_denied")
	host.trackedRes.Origin = host.identities["/checkout"].Origin
	host.trackedRes.Files[0].Path = "substituted"
	_, err = port.RunScopedReview(ctx, "local", "agent", false, decision, reviewRequest(), activeReview)
	requireReviewError(t, err, "permission_denied")
	host.trackedRes.Files[0] = reviewFile("file.txt", strings.Repeat("x", 65537))
	_, err = port.RunScopedReview(ctx, "local", "agent", false, decision, reviewRequest(), activeReview)
	requireReviewError(t, err, "review_budget_exceeded")
	host.trackedRes.Files = nil
	decision.ContextFiles = []string{"one", "two", "three", "four"}
	for _, path := range decision.ContextFiles {
		host.trackedRes.Files = append(host.trackedRes.Files, reviewFile(path, strings.Repeat("x", 65536)))
	}
	_, err = port.RunScopedReview(ctx, "local", "agent", false, decision, reviewRequest(), activeReview)
	requireReviewError(t, err, "review_budget_exceeded")
	host.plans["plan"].Tasks[0].Prompt = strings.Repeat("x", 256<<10)
	_, err = port.RunScopedReview(ctx, "local", "conversation", true, plan, reviewRequest(), activeReview)
	requireReviewError(t, err, "review_budget_exceeded")
}

type failedReviewStore struct{ *fakeHost }

func (host failedReviewStore) ReviewSettings() secondopinionadapt.Settings { return host }

func (failedReviewStore) PutSetting(context.Context, string, any) error {
	return errors.New("private storage error")
}

func TestScopedReviewWithholdsUnusableResults(t *testing.T) {
	for _, reason := range []string{"revoked", "oversize", "upstream", "thinking only", "empty"} {
		t.Run(reason, func(t *testing.T) {
			var revoked atomic.Bool
			host, port := reviewFixture(t, func(response http.ResponseWriter, request *http.Request) {
				text := "private reply"
				switch reason {
				case "revoked":
					revoked.Store(true)
				case "oversize":
					text = strings.Repeat("x", 1+128<<10)
				case "upstream":
					http.Error(response, text, http.StatusBadRequest)
					return
				case "thinking only":
					// The whole output budget went on thinking: no text, stopped at max_tokens (#34734).
					fmt.Fprint(response, `{"model":"review-model","stop_reason":"max_tokens","content":[{"type":"thinking","thinking":"private reply"}]}`)
					return
				case "empty":
					text = " "
				}
				fmt.Fprintf(response, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, text)
			})
			if _, err := port.SavePolicy(t.Context(), assistantwire.SecondOpinionPolicy{DailyLimit: 1}); err != nil {
				t.Fatal(err)
			}
			source := wire.ReviewSource{PlanID: "plan"}
			result, err := port.RunScopedReview(t.Context(), "local", "conversation", true, source, reviewRequest(), func() bool { return !revoked.Load() })
			requireReviewError(t, err, map[string]string{"revoked": "permission_denied", "oversize": "review_budget_exceeded", "upstream": "review_unavailable", "thinking only": "review_truncated", "empty": "review_unavailable"}[reason])
			if result.Text != "" || strings.Contains(err.Error(), "private reply") || len(host.events) != 0 {
				t.Fatal("released or recorded a rejected result")
			}
			_, err = port.RunScopedReview(t.Context(), "local", "conversation", true, source, reviewRequest(), activeReview)
			requireReviewError(t, err, "review_quota_exceeded")
		})
	}
}

func TestScopedReviewQuotaFailsClosed(t *testing.T) {
	var calls atomic.Int32
	host, port := reviewFixture(t, func(response http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		fmt.Fprint(response, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"result"}]}`)
	})
	run := func(port *secondopinionadapt.Client) error {
		_, err := port.RunScopedReview(t.Context(), "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, reviewRequest(), activeReview)
		return err
	}
	requireReviewError(t, run(secondopinionadapt.NewClient(failedReviewStore{host})), "review_unavailable")
	host.settings[secondopinionadapt.PolicySettingKey] = []byte(`{"daily_limit":0}`)
	requireReviewError(t, run(port), "review_unavailable")
	if _, err := port.SavePolicy(t.Context(), assistantwire.SecondOpinionPolicy{DailyLimit: 1}); err != nil {
		t.Fatal(err)
	}
	host.settings["second_opinion.quota.v1"] = []byte(`null`)
	requireReviewError(t, run(port), "review_unavailable")
	delete(host.settings, "second_opinion.quota.v1")
	host.cfg.RunLauncher = "launcher"
	requireReviewError(t, run(port), "review_unavailable")
	host.cfg.RunLauncher = ""
	var admitted atomic.Int32
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() {
			if err := run(port); err == nil {
				admitted.Add(1)
			} else if failure, ok := err.(*rpc.Error); !ok || failure.Code != "review_quota_exceeded" {
				t.Errorf("unexpected error %v", err)
			}
		})
	}
	group.Wait()
	if admitted.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("admitted %d, dispatched %d", admitted.Load(), calls.Load())
	}
}

// An unknown model output limit (a relay's model list without max_output_tokens) keeps the extension's requested
// budget; only a limit the provider reports lowers it (#34734).
func TestScopedReviewOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		modelMax  int
		requested int
		want      int
	}{
		{"unknown limit keeps the request", 0, 16384, 16384},
		{"reported smaller limit lowers it", 8192, 16384, 8192},
		{"reported larger limit keeps the request", 32000, 16384, 16384},
		{"smaller request stays", 0, 1024, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan int, 1)
			host, port := reviewFixture(t, func(response http.ResponseWriter, request *http.Request) {
				var body struct {
					MaxTokens int `json:"max_tokens"`
				}
				raw, _ := io.ReadAll(request.Body)
				_ = json.Unmarshal(raw, &body)
				sent <- body.MaxTokens
				fmt.Fprint(response, `{"model":"review-model","stop_reason":"end_turn","content":[{"type":"text","text":"Review result"}]}`)
			})
			host.cfg.ModelMaxOutputTokens = tc.modelMax
			request := reviewRequest()
			request.MaxOutputTokens = tc.requested
			if _, err := port.RunScopedReview(t.Context(), "local", "conversation", true, wire.ReviewSource{PlanID: "plan"}, request, activeReview); err != nil {
				t.Fatal(err)
			}
			if got := <-sent; got != tc.want {
				t.Fatalf("max_tokens = %d, want %d", got, tc.want)
			}
		})
	}
}
