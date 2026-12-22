package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ciIssueURL = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]*)\b`)

func (s *Service) deliveryGateForMode(ctx context.Context, mode assistantwire.CompletionMode) string {
	return taskapp.EffectiveDeliveryGate(s.deliveryGate(ctx), mode)
}

// reviewDelivery identifies the delivery inputs used outside the closure transaction.
type reviewDelivery struct {
	Gate             string                              `json:"gate,omitempty"`
	ExternalDeploy   bool                                `json:"external_deploy,omitempty"`
	RepoRevision     *int64                              `json:"repo_revision,omitempty"`
	Stage            *db.TodoReviewStage                 `json:"stage,omitempty"`
	CompletionMode   assistantwire.CompletionMode        `json:"completion_mode,omitempty"`
	DeliverySnapshot bool                                `json:"delivery_snapshot,omitempty"`
	DeliveryPRs      []string                            `json:"delivery_prs,omitempty"`
	DeliveryIssues   []string                            `json:"delivery_issues,omitempty"`
	PRHeads          map[string]string                   `json:"pr_heads,omitempty"`
	OwnerAttestation *assistantwire.TodoOwnerAttestation `json:"owner_attestation,omitempty"`
	uncheckedPRs     []string                            // observations, stored in TaskReview.DeliveryVerification
}

func (p *reviewDelivery) guard(g db.TodoReviewGuard) db.TodoReviewGuard {
	if p != nil {
		g.RepoRevision, g.Stage, g.CheckCompletion = p.RepoRevision, p.Stage, p.checkCompletion
	}
	return g
}

func (p *reviewDelivery) checkCompletion(row db.TaskBriefRow, raw json.RawMessage) error {
	var settings Settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return err
	}
	var brief taskBrief
	if len(row.Brief) > 0 {
		if err := json.Unmarshal(row.Brief, &brief.rec); err != nil {
			return err
		}
		if err := json.Unmarshal(row.State, &brief.st); err != nil {
			return err
		}
	}
	mode := brief.contract().CompletionMode
	if mode != p.CompletionMode || !taskapp.DeliveryGateCovers(p.Gate, taskapp.EffectiveDeliveryGate(deliveryGateOf(settings), mode)) {
		return db.ErrTodoDeliveryChanged
	}
	if p.Gate == deliveryGateLive && p.ExternalDeploy != deployverify.Enabled(settings.ExternalDeployVerifiers) {
		return db.ErrTodoDeliveryChanged
	}
	return nil
}

func (s *Service) deliveryProof(ctx context.Context, t Todo, mode assistantwire.CompletionMode, revision *int64, prs, issues []string) (*reviewDelivery, error) {
	profile, ok := s.prefs.profile.Reload(ctx, s.store, withProfileDigest, s.logf)
	if !ok {
		return nil, errors.New("delivery settings could not be read; retry the review")
	}
	return &reviewDelivery{
		Gate:             taskapp.EffectiveDeliveryGate(deliveryGateOf(profile.Value()), mode),
		ExternalDeploy:   deployverify.Enabled(profile.Value().ExternalDeployVerifiers),
		CompletionMode:   mode,
		RepoRevision:     revision,
		Stage:            &db.TodoReviewStage{PR: t.PRURL, PRs: slices.Clone(t.PRs)},
		DeliverySnapshot: true,
		DeliveryPRs:      taskapp.DeliverySnapshotKeys(prs, normalizePRKey),
		DeliveryIssues:   taskapp.DeliverySnapshotKeys(issues, strings.ToLower),
		PRHeads:          taskapp.ObservedDeliveryPRHeads(prs, normalizePRKey, func(pr string) string { f, _ := todoObservedPRState(t, pr); return f.HeadOID }),
	}, nil
}

func (s *Service) qualifyDelivery(ctx context.Context, t Todo) (*reviewDelivery, error) {
	brief, _ := s.committedBriefOfTodo(t.ID)
	mode := brief.CompletionModeNow
	links, issues, excluded, revision, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL)
	if err != nil {
		return nil, err
	}
	prs := deliveryPRURLs(t, links, excluded)
	waiverID, waiver := taskapp.OwnerDeliveryWaiver(ctx, s.todoDB(), t.ID, t.CreatedAt, t.ReopenedAt)
	proof, err := s.deliveryProof(ctx, t, mode, revision, prs, issues)
	if err != nil {
		return nil, err
	}
	proof.OwnerAttestation = taskapp.DecisionWaiverAttestation(waiverID)
	gate := proof.Gate
	if gate == deliveryGateOff && !taskapp.RequiresDeliveryPR(mode) {
		return proof, nil
	}
	readonly, err := s.readonlyStage(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	// Read-only tasks without declared work/completion modes keep legacy PR-reference cleanup:
	// #33204 requires report_to_supervisor(kind=done, findings=[]) before acceptance, which stamps
	// Phase and makes hasTaskRuntime() true even on legacy research tasks.
	legacy := (!t.hasStructuredDelivery(brief) || (readonly && !brief.workModeDeclared() && !brief.CompletionModeNow.Valid() && t.WaitState == nil)) &&
		len(issues) == 0 && !slices.ContainsFunc(links, func(link repository.TaskLink) bool {
		return !stageMirrorsLink(t.PRURL, t.PRs, link)
	})
	if legacy {
		replacement, noPR, err := s.reportedTaskPR(ctx, t, t.PRURL)
		if err != nil {
			s.logf("task %s: delivery artifact recovery skipped: %v", t.ID, err)
		} else if (noPR && t.PRURL != "" && !excluded[normalizePRKey(t.PRURL)]) ||
			(replacement != "" && replacement != t.PRURL && !excluded[normalizePRKey(replacement)]) {
			if err := s.forgetTaskPR(ctx, t.ID, t.PRURL, replacement); err != nil {
				return nil, err
			}
			current, ok := s.todoNow(t.ID)
			if !ok || current.PRURL != replacement {
				return nil, db.ErrTodoDeliveryChanged
			}
			return s.qualifyDelivery(ctx, current)
		}
	}
	if taskapp.RequiresDeliveryPR(mode) && len(prs) == 0 && !taskapp.DeliveryWaiverAllowsMissingPR(mode, waiver) {
		if s.codeDelivery(ctx, t) {
			return nil, fmt.Errorf("task %s requires a delivery PR for %s; bind the actual delivery and retry task_review", t.ID, mode)
		}
		s.logf("task %s: %s contract without a delivery PR: no sign of code delivery, so it needs none (#36757)", t.ID, mode)
	}
	for _, pr := range prs {
		if err := s.verifyDeliveryPR(ctx, t.ID, pr, gate, mode, proof.ExternalDeploy); err != nil {
			if err == errReviewUnsupported {
				proof.uncheckedPRs = append(proof.uncheckedPRs, pr)
				recordFollowupWatchHint(ctx, pr, repository.PRFollowupWatchHostNotConnected, repository.PRFollowupReasonUnsupportedHost)
				continue
			}
			if state := taskapp.NotLiveState(err); state == deployUnverified {
				if att := s.liftingAttestation(t, proof); att != nil && taskapp.LiftableUnverified(mode, state, true, true) {
					proof.OwnerAttestation = att
					continue
				}
				if taskapp.DeliveryWaiverLiftsUnverified(mode, state, true, waiver) {
					proof.OwnerAttestation = taskapp.DecisionWaiverAttestation(waiverID)
					continue
				}
			}
			if legacy && pr == t.PRURL {
				if current, cleanupErr := s.tryForgetNonPR(ctx, t, err); cleanupErr != nil {
					return nil, cleanupErr
				} else if current != nil {
					return s.qualifyDelivery(ctx, *current)
				}
			}
			return nil, s.closedFollowupHint(ctx, t.ID, pr, err)
		}
	}
	if gate != deliveryGateOff {
		for _, issue := range issues {
			state, err := s.deliveryIssueState(ctx, issue)
			if err != nil || state == "" {
				return nil, s.deliveryUnavailable(ctx, t.ID, issue, cmp.Or(err, errors.New("unknown issue state")))
			}
			if !strings.EqualFold(state, "closed") {
				return nil, taskapp.IssueOpenError(t.ID, issue, state)
			}
		}
	}
	if err := s.checkLocalDelivery(ctx, t.ID, proof); err != nil {
		return nil, err
	}
	return proof, nil
}

// codeDelivery reports whether task t shows any sign of delivering code (#36757), which keeps an explicit completion
// contract's PR requirement: a PR its Agents named, a change a reply showed, a code delivery its title, goal or
// done_when asks for, a repository bound to it, or a change in a worker Agent's directory. Only observed facts count,
// never a claim that the task has no code; a fact that cannot be read counts as code.
func (s *Service) codeDelivery(ctx context.Context, t Todo) bool {
	brief, _ := s.committedBriefOfTodo(t.ID)
	asked := []string{t.Title, brief.Goal}
	if t.Supervision != nil {
		asked = append(asked, t.Supervision.DoneWhen...)
	}
	if t.PRURL != "" || len(t.PRs) > 0 || s.todoStages(ctx)[t.ID].Change || taskapp.CodeDeliveryAsked(asked...) {
		return true
	}
	if store, ok := s.store().(todoRepositoryStore); ok {
		if set, err := store.TodoRepositories(ctx, t.ID); err != nil || len(set.Repositories) > 0 {
			return true
		}
	}
	return s.agentDirsHoldCode(ctx, t)
}

// agentDirsHoldCode asks each worker Agent's node, as the automatic code review does, whether its directory holds a
// change: one outside Git with no repository below it, or a repository without changes, holds none. A session, list
// or node that cannot be read counts as a change, and so does a task without a worker Agent.
func (s *Service) agentDirsHoldCode(ctx context.Context, t Todo) bool {
	workers := 0
	for _, a := range t.Agents {
		if a.Source == sourceReview {
			continue
		}
		workers++
		list, err := s.sessions(ctx, a.MachineID)
		c, found := findListedSession(list, a.SessionID)
		dir := cmp.Or(c.WorkspaceCwd, c.Cwd)
		if err != nil || !found || dir == "" {
			return true
		}
		rev, _, err := s.reviewChange(ctx, a.MachineID, dir)
		if err == nil && (len(rev.Files) > 0 || rev.Truncated) || err != nil && !codereview.IsNotGitRepoErr(err) {
			return true
		}
		if err != nil {
			if repo, err := s.resolveAutoReviewRepo(ctx, t, AutoReview{MachineID: a.MachineID, Cwd: dir}, c, list); err != nil || !repo.noRepo && !repo.noChange {
				return true
			}
		}
	}
	return workers == 0
}

type deliveryLookupError struct {
	error
	cause error
	owner error
}

func (err *deliveryLookupError) Unwrap() error { return err.cause }

func (s *Service) deliveryUnavailable(ctx context.Context, id, url string, cause error) error {
	var reason string
	if errors.Is(cause, errGitHubUnconfigured) || errors.Is(cause, errGitLabTokenUnreadable) || repository.IsHostNotConnectedError(cause) {
		reason = repository.PRFollowupReasonHostNotConnected
	} else if errors.Is(cause, errReviewUnsupported) {
		reason = repository.PRFollowupReasonUnsupportedHost
	}
	lang := s.lang(ctx)
	args := i18n.Args{"task": id, "pr": url, "reason": cause.Error()}
	if reason != "" {
		recordFollowupWatchHint(ctx, url, repository.PRFollowupWatchHostNotConnected, reason)
		args["guidance"] = i18n.Localize(errAcceptDeliveryHost, lang)
		return &deliveryLookupError{errors.New(i18n.T(lang, "assistant-reports.delivery_host_unavailable", args)), cause, errAcceptDeliveryHost}
	}
	return &deliveryLookupError{errors.New(i18n.T(lang, "assistant-reports.delivery_verification_unavailable", args)), cause, errAcceptDeliveryQuery}
}

func (s *Service) verifyDeliveryPR(ctx context.Context, id, pr, gate string, mode assistantwire.CompletionMode, external bool) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var verifier deployverify.Verifier
	if gate == deliveryGateLive && external {
		verifier, _ = s.ext.(deployverify.Verifier)
	}
	if match := ciPRURL.FindStringSubmatch(pr); match != nil && gate != deliveryGateOff {
		target := deployverify.ForReview(ctx, verifier, pr, repository.Identity{})
		if gate == deliveryGateLive && target == nil {
			result := s.checkPRDeployment(ctx, pr, true)
			if result.State == deployIn && result.Merge == "" && !result.NotMerged && result.Err == nil {
				result.Err = errors.New("the deployment receipt has no confirmed upstream merge")
			}
			if result.Err != nil {
				return s.deliveryUnavailable(ctx, id, pr, result.Err)
			}
			if checked, err := taskapp.CheckLocalDeployment(id, pr, gate, mode, result.State, result.Merge, result.NotMerged); checked {
				return err
			}
		}
		number, _ := strconv.Atoi(match[2])
		merged, sha, err := s.forge().PRMerge(ctx, match[1], number)
		if err != nil {
			return s.deliveryUnavailable(ctx, id, pr, err)
		}
		if merged && target != nil {
			return taskapp.CheckExternalDeployment(id, pr, gate, mode, s.deploy.external.Review(ctx, target, sha))
		}
		return taskapp.CheckPRWithoutDeploymentTarget(id, pr, gate, mode, merged)
	}
	ctx = s.withTaskRepoMachine(ctx, id)
	if !ciPRURL.MatchString(pr) {
		wait, stop := providerCall(withProviderBudget(ctx))
		s.awaitProviders(wait)
		waitErr := wait.Err()
		stop()
		if waitErr != nil && !s.providersListed() {
			return s.deliveryUnavailable(ctx, id, pr, waitErr)
		}
	}
	host, _ := s.codeHostFor(ctx, pr)
	var status repository.ReviewStatus
	err := cmp.Or(ctx.Err(), errReviewUnsupported)
	if host != nil {
		status, err = host.ReviewStatus(ctx, pr)
	}
	if errors.Is(err, errReviewUnsupported) && !ciPRURL.MatchString(pr) &&
		deployverify.ForReview(ctx, verifier, cmp.Or(status.CanonicalURL, pr), status.Repository) == nil {
		return errReviewUnsupported
	}
	if err != nil {
		return s.deliveryUnavailable(ctx, id, pr, err)
	}
	if status.Merged() {
		if target := deployverify.ForReview(ctx, verifier, cmp.Or(status.CanonicalURL, pr), status.Repository); target != nil {
			return taskapp.CheckExternalDeployment(id, pr, gate, mode, s.deploy.external.Review(ctx, target, status.MergeCommit))
		}
	}
	return taskapp.CheckReviewPR(id, pr, gate, mode, status)
}

// withUncheckedPRs records the acceptance-time observation even when the optional
// closeout report is absent or describes a different result.
func (p *reviewDelivery) withUncheckedPRs(report *assistantwire.DeliveryVerification, now time.Time) *assistantwire.DeliveryVerification {
	if p == nil {
		return report
	}
	return deliveryverify.WithUncheckedPRs(report, p.uncheckedPRs, normalizePRKey, now)
}

func acceptedDeliveryNotice(lang i18n.Lang, t Todo) string {
	if review := triageLatestReview(t.Supervision); review != nil && review.Verdict == reviewAccepted {
		return deliveryverify.UncheckedNotice(lang, review.DeliveryVerification)
	}
	return ""
}

// tryForgetNonPR checks whether a failing PR lookup on pr was actually a non-PR (e.g. an issue number saved as a PR);
// when confirmed, it drops the false PR record and returns the refreshed task for a new delivery check.
func (s *Service) tryForgetNonPR(ctx context.Context, t Todo, cause error) (*Todo, error) {
	pr := t.PRURL
	match := ciPRURL.FindStringSubmatch(pr)
	var unavailable *deliveryLookupError
	if match == nil || !errors.As(cause, &unavailable) || unavailable.owner == errAcceptDeliveryHost {
		return nil, nil
	}
	number, _ := strconv.Atoi(match[2])
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	isPR, err := s.forge().IsPR(cctx, match[1], number)
	cancel()
	if err != nil || isPR {
		return nil, nil
	}
	for _, previous := range t.PRs {
		if previous != pr {
			return nil, taskapp.EarlierPRReferenceError(t.ID)
		}
	}
	if err := s.forgetTaskPR(ctx, t.ID, pr, ""); err != nil {
		return nil, err
	}
	current, ok := s.todoNow(t.ID)
	if !ok {
		return nil, fmt.Errorf("task %s no longer exists", t.ID)
	}
	if current.PRURL == pr {
		return nil, fmt.Errorf("task %s: its non-PR record changed during verification; retry the review", t.ID)
	}
	// A concurrent, genuine delivery still has to pass the gate; reference history is not ownership proof.
	return &current, nil
}

func (s *Service) deliveryIssueState(ctx context.Context, url string) (string, error) {
	if match := ciIssueURL.FindStringSubmatch(url); match != nil {
		forge, ok := s.forge().(issueStateForge)
		if !ok {
			return "", errors.New("issue verification is unavailable")
		}
		number, _ := strconv.Atoi(match[2])
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return forge.IssueState(ctx, match[1], number)
	}
	host, ok := repository.RemoteHost(url)
	if !ok || s.repoExt == nil || slices.Contains(repository.BuiltinHosts, host) {
		return "", errReviewUnsupported
	}
	ctx, cancel := providerCall(withProviderBudget(ctx))
	defer cancel()
	s.awaitProviders(ctx)
	info, ok := s.repoExt.RepositoryProviderForHost(host)
	if !ok || info.State != repository.ProviderAvailable {
		return "", &repository.ProviderError{Code: "no_provider", Provider: host}
	}
	description, err := s.repoExt.RepositoryDescribe(ctx, info.ID, url)
	return description.State, err
}

// todoLinkedDeliveryRefs reads saved delivery PRs with their provenance and delivery issue URLs (#14050).
// referencePRs carries normalized keys so legacy stage tracking cannot re-add a reference PR to the gate.
func (s *Service) todoLinkedDeliveryRefs(ctx context.Context, id, pr string) (prs []repository.TaskLink, issues []string, referencePRs map[string]bool, revision *int64, err error) {
	store, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil, nil, nil, nil
	}
	set, err := store.TodoRepositories(ctx, id)
	if err == nil {
		referencePRs, err = s.prExclusions(ctx, id, set.Repositories)
	}
	if err != nil {
		s.logf("task %s: linked repository delivery status temporarily unverifiable: %v", id, err)
		return nil, nil, nil, nil, fmt.Errorf("%s", i18n.T(s.lang(ctx), "assistant-reports.delivery_verification_unavailable",
			i18n.Args{"task": id, "pr": cmp.Or(pr, id), "reason": fmt.Sprint(err)}))
	}
	prs, issues, _ = repository.LinkedDeliveryRefs(set.Repositories, normalizePRKey)
	return prs, issues, referencePRs, &set.Revision, nil
}

// supervisedLinkEditContext marks a supervised task's edit owner-checked and
// attaches narrow release keys when live reads confirm a closed redundant link
// beside a merged delivery sibling. Any read gap fails closed.
func (s *Service) supervisedLinkEditContext(ctx context.Context, id string) context.Context {
	ctx = repositorystore.WithSupervisedLinkEdit(ctx)
	if keys := s.releaseKeys(ctx, id); len(keys) > 0 {
		ctx = repositorystore.WithDeliveryReleaseKeys(ctx, keys)
	}
	return ctx
}

// deliveryReleaseKeyStore builds live-host release keys for a supervised edit.
type deliveryReleaseKeyStore interface {
	DeliveryReleaseKeys(context.Context, string, func(context.Context, string) (repository.ReviewStatus, error)) (map[string]bool, error)
}

func (s *Service) releaseKeys(ctx context.Context, id string) map[string]bool {
	st, ok := s.store().(deliveryReleaseKeyStore)
	if !ok {
		return nil
	}
	keys, _ := st.DeliveryReleaseKeys(ctx, id, s.deliveryReleaseStatus)
	return keys
}

// closedFollowupHint appends the self-service demotion hint only for a live-confirmed redundant PR.
func (s *Service) closedFollowupHint(ctx context.Context, id, pr string, cause error) error {
	if !s.releaseKeys(ctx, id)[repository.CanonicalPR(pr)] {
		return cause
	}
	return fmt.Errorf("%v\n%s", cause, taskapp.SupersededClosedPRGuidance(id, pr))
}

// deliveryReleaseStatus reads one delivery link's state for the release rule.
func (s *Service) deliveryReleaseStatus(ctx context.Context, url string) (repository.ReviewStatus, error) {
	return deliveryverify.ReleaseStatus(ctx, url, s.deliveryIssueState, s.codeHostFor)
}
