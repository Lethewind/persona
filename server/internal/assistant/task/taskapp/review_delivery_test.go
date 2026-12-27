package taskapp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestReviewPRRequiresPositiveHostEvidence(t *testing.T) {
	for _, test := range []struct {
		response     string
		draft, ready bool
	}{
		{`{"state":"open","draft":true}`, true, false},
		{`{"state":"open","draft":false}`, true, true},
		{`{"state":"open"}`, true, false},
		{`{"state":"open","draft":null}`, true, false},
		{`{"state":"closed","draft":false}`, false, false},
		{`{"state":"closed","merged":true}`, true, true},
		{`{"draft":false}`, false, false},
	} {
		status, err := deliveryverify.ReadGitHubReviewStatus(t.Context(), func(_ context.Context, _ string, out any) error {
			return json.Unmarshal([]byte(test.response), out)
		}, "example/project", 7)
		if err != nil {
			t.Fatal(err)
		}
		for mode, allowed := range map[assistantwire.CompletionMode]bool{"draft": test.draft, "ready": test.ready} {
			if err := CheckReviewPR("task", "PR", DeliveryGateOff, mode, status); (err == nil) != allowed {
				t.Errorf("%s for %s: %v", mode, test.response, err)
			}
		}
	}
}

func TestReviewPRUnverifiedDeploymentRequiresMergeAndInheritedLive(t *testing.T) {
	const mr = "https://gitlab.com/example/project/-/merge_requests/7"
	for _, mode := range []assistantwire.CompletionMode{"", "inherit", "draft", "ready", "landed", "verified"} {
		for _, state := range []string{"", repository.ReviewOpen, repository.ReviewClosed, repository.ReviewMerged} {
			err := CheckReviewPR("task", mr, DeliveryGateLive, mode, repository.ReviewStatus{State: state})
			want := state == repository.ReviewMerged && mode != assistantwire.CompletionModeVerified
			if (err == nil) != want {
				t.Errorf("mode=%q state=%q: allowed=%v, got %v", mode, state, want, err)
			}
		}
	}
}

func TestDeliverySnapshotKeys(t *testing.T) {
	links := []string{" PR2 ", "PR1", "pr2", "", "  "}
	if keys := DeliverySnapshotKeys(links, strings.ToLower); !slices.Equal(keys, []string{"pr1", "pr2"}) {
		t.Fatalf("non-canonical snapshot: %v", keys)
	}
	if keys := DeliverySnapshotKeys([]string{" "}, strings.ToLower); keys != nil {
		t.Fatalf("empty snapshot must stay nil: %#v", keys)
	}
	if keys := DeliverySnapshotKeys(links[:1], func(string) string { return "" }); !slices.Equal(keys, []string{"PR2"}) {
		t.Fatalf("unrecognized reference was lost: %v", keys)
	}
}

func TestDeliveryPRsCombineBoundAndLegacyWithoutResurrectingRemovals(t *testing.T) {
	key := func(url string) string { return strings.ToLower(strings.TrimRight(url, "/")) }
	links, issues, excluded := repository.LinkedDeliveryRefs([]repository.TaskRepository{{Links: []repository.TaskLink{
		{Kind: "pull_request", CanonicalURL: "PR1", Provenance: repository.LinkProvenanceExplicit},
		{Kind: "pull_request", CanonicalURL: "pr2", Role: repository.LinkRoleReference},
		{Kind: "issue", CanonicalURL: "issue1"}, {Kind: "issue", CanonicalURL: "issue2", Role: repository.LinkRoleReference},
	}}}, key)
	excluded["pr3"] = true
	got := DeliveryPRs(links, []string{"pr1/", "PR2", "PR3/", "pr4"}, excluded, key, func(string) bool { return true })
	if !slices.Equal(got, []string{"pr1/", "pr4"}) || !slices.Equal(issues, []string{"issue1"}) {
		t.Fatalf("deliveries = %v, %v", got, issues)
	}
}

func TestPrepareReviewChecksPreservesDeployEvidence(t *testing.T) {
	deploy := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "local-build"}}
	returned := []db.TodoCriterion{{Criterion: "Keep deployment", State: "met", Evidence: "old proof", Artifacts: deploy}}
	clean := func(artifacts []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
		return CleanCriterionArtifacts(artifacts, "", nil, nil)
	}
	checks := []assistantwire.ReviewCheck{{Criterion: "Keep deployment"}, {Criterion: " ", Artifacts: deploy}}
	checks = append(checks, assistantwire.ReviewCheck{Criterion: "Verify deployment", Artifacts: deploy})
	got, err := PrepareReviewChecks(checks, returned, clean)
	if err != nil || len(got) != 2 || !got[0].Met || got[0].Evidence != "old proof" || len(got[0].Artifacts) != 1 || len(got[1].Artifacts) != 1 {
		t.Fatalf("retained and fresh evidence: %+v, err=%v", got, err)
	}
}

func TestCodeDeliveryAskedReadsCodeWordsOnly(t *testing.T) {
	for _, text := range []string{"Open a PR for the fix", "PR 合并到 master", "Merged into main", "Push the branch",
		"source code", "source codes", "code change", "code changes",
		"Commit the change", "Update the repository", "修改代码", "合入上游", "コードを修正する", "Review the merge request"} {
		if !CodeDeliveryAsked("Retire the standby instance", text) {
			t.Errorf("%q was not read as a code delivery", text)
		}
	}
	for _, text := range []string{"Remove the standby service", "Check the data disk and the cold backup", "核查数据盘和冷备",
		"barcode changes", "resource codes", "passcode change",
		"Mr. Example approves the numbers", "Merge the two spreadsheets", "下线备用实例", "Report the status code"} {
		if CodeDeliveryAsked(text) {
			t.Errorf("%q was read as a code delivery", text)
		}
	}
}
