package taskapp

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PrepareReviewChecks cleans artifacts and updates raw in place for the review ledger.
// When returnedCriteria is present, checks outside the returned scope keep their prior evidence.
func PrepareReviewChecks(raw []assistantwire.ReviewCheck, returnedCriteria []db.TodoCriterion, cleanArtifacts func([]assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error)) ([]assistantwire.ReviewCheck, error) {
	checks := make([]assistantwire.ReviewCheck, 0, len(raw))
	for i, c := range raw {
		for _, prior := range returnedCriteria {
			if SameCriterion(prior.Criterion, c.Criterion) && !prior.ReturnPending {
				c.Met = prior.State == "met" && !slices.ContainsFunc(prior.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
				c.Evidence = prior.Evidence
				c.Artifacts = prior.Artifacts
				break
			}
		}
		var err error
		c.Artifacts, err = cleanArtifacts(c.Artifacts)
		if err != nil {
			return nil, err
		}
		raw[i] = c
		c.Criterion, c.Evidence = textfmt.Clip(textfmt.OneLine(c.Criterion), 200), textfmt.Clip(strings.TrimSpace(c.Evidence), 600)
		if c.Criterion != "" {
			checks = append(checks, c)
		}
	}
	return checks, nil
}

// CleanCheckArtifacts replaces each check's artifacts with what clean makes of them, and names the check it refuses.
func CleanCheckArtifacts(checks []assistantwire.ReviewCheck, clean func([]assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error)) error {
	for i := range checks {
		artifacts, err := clean(checks[i].Artifacts)
		if err != nil {
			return fmt.Errorf("checks[%d].%w", i+1, err)
		}
		checks[i].Artifacts = artifacts
	}
	return nil
}

func DeliveryPRs(links []repository.TaskLink, stage []string, excluded map[string]bool, key func(string) string, isReview func(string) bool) []string {
	candidates := make([]string, 0, len(links)+len(stage))
	for _, raw := range stage {
		if url := strings.TrimSpace(raw); isReview(url) && !excluded[key(url)] {
			candidates = append(candidates, url)
		}
	}
	for _, link := range links {
		if !excluded[key(link.CanonicalURL)] {
			candidates = append(candidates, link.CanonicalURL)
		}
	}
	return CollectDeliveryPRs(candidates, key)
}

func DeliverySnapshotKeys(urls []string, normalize func(string) string) []string {
	var keys []string
	for _, raw := range urls {
		if url := strings.TrimSpace(raw); url != "" {
			keys = append(keys, cmp.Or(normalize(url), url))
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func RequiresDeliveryPR(mode assistantwire.CompletionMode) bool {
	return mode != "" && mode != assistantwire.CompletionModeInherit
}

// codeDeliveryWords match a code delivery asked for in a task's title, goal or done_when: a pull or merge request, a
// merge into a main line, a commit, a branch, Git, a repository or source code, in the owner's or the planner's words.
var codeDeliveryWords = lazyre.New(`(?i)(?:(?-i:\bPRs?\b|\bMRs?\b)|pull[ -]?requests?|merge[ -]?requests?|\bmerged?[ \t]+(?:in)?to[ \t]+(?:the[ \t]+)?(?:main|master|upstream|trunk)\b|\bcommit(?:s|ted)?\b|\bbranch(?:es)?\b|\bgit\b|\brepo(?:s|sitory|sitories)?\b|\bsource[ \t]+code|\bcode[ \t]+change|codebase|合入|合并(?:到|至|进|入)|代码|仓库|分支|コード|リポジトリ|ブランチ|コミット|マージ|プルリク)`) // i18n-ignore: task text supplied by the owner

// CodeDeliveryAsked reports whether any of texts (a task's title, goal and done_when) asks for a code delivery. It is
// one of the facts that keep an explicit completion contract's PR requirement (#36757): it can only add that
// requirement, never waive it, so a word it misses is still caught by the task's repositories, PRs and working tree.
func CodeDeliveryAsked(texts ...string) bool {
	for _, text := range texts {
		if codeDeliveryWords.MatchString(text) {
			return true
		}
	}
	return false
}

func CheckPRWithoutDeploymentTarget(taskID, pr, gate string, mode assistantwire.CompletionMode, merged bool) error {
	if !merged {
		if gate == DeliveryGateLive {
			return NotLiveError(taskID, pr, "unmerged", nil)
		}
		return NotMergedError(taskID, pr)
	}
	if mode == assistantwire.CompletionModeVerified {
		return NotLiveError(taskID, pr, "unverified", nil)
	}
	return nil
}

// CheckExternalDeployment evaluates the deployment leg after the code host confirmed the merge.
func CheckExternalDeployment(taskID, pr, gate string, mode assistantwire.CompletionMode, result extwire.DeployCheckOutcome) error {
	switch result.State {
	case wire.DeployStateIn:
		return nil
	case wire.DeployStateUnverified:
		return CheckPRWithoutDeploymentTarget(taskID, pr, gate, mode, true)
	case wire.DeployStateOut:
		return &notLiveRejection{taskID: taskID, pr: pr, state: "out", why: "the target environment does not yet contain the merged commit" + deployDetail(result)}
	default:
		return &notLiveRejection{taskID: taskID, pr: pr, state: "unknown", why: "the target environment could not be verified" + deployDetail(result)}
	}
}

func deployDetail(result extwire.DeployCheckOutcome) string {
	if detail := textfmt.Clip(textfmt.OneLine(result.Detail), 200); detail != "" {
		return " (" + detail + ")"
	}
	return ""
}

// CheckLocalDeployment resolves a built-in result, or leaves the merge lookup to the caller.
func CheckLocalDeployment(taskID, pr, gate string, mode assistantwire.CompletionMode, state, merge string, notMerged bool) (bool, error) {
	switch {
	case notMerged:
		return true, NotLiveError(taskID, pr, "unmerged", nil)
	case state == "in" && merge != "":
		return true, nil
	case state != "unverified":
		return true, NotLiveError(taskID, pr, state, nil)
	case merge != "":
		return true, CheckPRWithoutDeploymentTarget(taskID, pr, gate, mode, true)
	default:
		return false, nil
	}
}

func CheckReviewPR(taskID, pr, gate string, mode assistantwire.CompletionMode, status repository.ReviewStatus) error {
	if gate != DeliveryGateOff {
		return CheckPRWithoutDeploymentTarget(taskID, pr, gate, mode, status.Merged())
	}
	if status.Merged() || status.State == repository.ReviewOpen && (mode == assistantwire.CompletionModeDraft || mode == assistantwire.CompletionModeReady && status.DraftKnown && !status.Draft) {
		return nil
	}
	return fmt.Errorf("task %s is not accepted: %s does not prove %s delivery. Verify an open PR (explicitly non-draft for ready) or a merged PR and retry task_review", taskID, pr, mode)
}
