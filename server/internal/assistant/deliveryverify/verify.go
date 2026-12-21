// Package deliveryverify turns an Agent's delivery claims and bounded observations into the supervisor's
// PR / gate / commit evidence report. It performs no merge, writes no task state and never treats a missing
// observation as success. The manager supplies the code-host and node transports; the node supplies only
// pre-configured verifier commands, never a command from this report.
//
//persona:layer application
package deliveryverify

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PRHost is the existing read-only code-host contract.
type PRHost interface {
	Name() string
	ReviewStatus(context.Context, string) (repository.ReviewStatus, error)
}

// PRHostFunc selects the code host for a review URL. The second result is its host name.
type PRHostFunc func(context.Context, string) (PRHost, string)

// NodeCall is the manager's device RPC transport.
type NodeCall func(ctx context.Context, machine, method string, params, out any) error

const (
	overallBudget  = 45 * time.Second
	nodeCallBudget = 20 * time.Second
	prCallBudget   = 10 * time.Second
	maxPRs         = 3
	maxCommits     = 3
	maxNodes       = 2
	maxOutput      = 1800
	maxError       = 240
)

var (
	commitContext = lazyre.New(`(?i)\b(?:commit|head|sha)\s*[:=]?\s*([0-9a-f]{7,40})\b`)
	shortSHA      = lazyre.New(`(?i)^[0-9a-f]{7,40}$`)
	errNoNode     = errors.New("no task node is available")
)

type claims struct {
	prURLs    []string
	commits   []string
	mergedYes bool
	mergedNo  bool
	claimPR   string
}

type commitObservation struct {
	claim  string
	full   string
	head   string
	exists bool
	err    error
	reason string
	source string
}

type repoIdentity struct {
	host      string
	path      string
	canonical string
}

// ResolveTargetPRs picks the primary and earlier PR URLs for verification. When the task's
// repository-backed delivery list was read (linkedErr == nil), it is authoritative so excluded
// legacy stage PRs are not re-injected as primary.
func ResolveTargetPRs(primary, stagePR string, stagePRs, linkedPRs []string, linkedErr error) (string, []string) {
	if linkedErr == nil {
		return primary, linkedPRs
	}
	if primary == "" {
		primary = stagePR
	}
	return primary, stagePRs
}

// HasTarget reports whether the result names a PR or commit worth checking.
func HasTarget(primary string, earlierPRs []string, claimText string) bool {
	return HasTargetSources(primary, earlierPRs, []string{claimText}, nil)
}

// HasTargetSources reports whether any preferred or earlier turn names a delivery target.
func HasTargetSources(primary string, earlierPRs, current, previous []string) bool {
	c := extractClaims(primary, earlierPRs, current, previous)
	return len(c.prURLs) > 0 || len(c.commits) > 0
}

// Check observes one concatenated claim text. New callers with separate turns should use CheckSources so the
// current turn's closeout wins over an earlier turn's.
func Check(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlierPRs []string, claimText string,
	agents []proto.Session, now time.Time) assistantwire.DeliveryVerification {
	return CheckSources(ctx, call, hostFor, primary, earlierPRs, []string{claimText}, nil, agents, now)
}

// CheckSources observes current and previous turn claims. Current closeouts are authoritative; previous turns are
// used only when the current turn has no closeout. Only task links and explicit PR artifacts identify delivery PRs.
func CheckSources(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlierPRs, current, previous []string,
	agents []proto.Session, now time.Time) assistantwire.DeliveryVerification {
	var none assistantwire.DeliveryVerification
	c := extractClaims(primary, earlierPRs, current, previous)
	if len(c.prURLs) == 0 && len(c.commits) == 0 {
		return none
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ctx, cancel := context.WithTimeout(ctx, overallBudget)
	defer cancel()
	report := assistantwire.DeliveryVerification{SchemaVersion: assistantwire.DeliveryVerificationSchemaVersion, CheckedAt: now}
	repos := repositoriesFor(c.prURLs)
	var prChecks []assistantwire.DeliveryCheck
	var commits []commitObservation
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		prChecks = verifyPRs(ctx, hostFor, c, now)
	}()
	go func() {
		defer wg.Done()
		commits = verifyCommits(ctx, call, c.commits, repos, agents)
	}()
	wg.Wait()
	report.Checks = append(report.Checks, prChecks...)
	report.Checks = append(report.Checks, verifyGate(ctx, call, c, commits, prChecks, repos, agents, now))
	report.Checks = append(report.Checks, commitChecks(c, commits, prChecks, now)...)
	return report
}

// CheckPtr is Check with absence represented by nil, for wire fields that keep a struct comparable.
func CheckPtr(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlierPRs []string, claimText string,
	agents []proto.Session, now time.Time) *assistantwire.DeliveryVerification {
	return CheckSourcesPtr(ctx, call, hostFor, primary, earlierPRs, []string{claimText}, nil, agents, now)
}

// CheckSourcesPtr is CheckSources with nil for no target.
func CheckSourcesPtr(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlierPRs, current, previous []string,
	agents []proto.Session, now time.Time) *assistantwire.DeliveryVerification {
	report := CheckSources(ctx, call, hostFor, primary, earlierPRs, current, previous, agents, now)
	if report.SchemaVersion == 0 {
		return nil
	}
	return &report
}

func extractClaims(primary string, earlierPRs, current, previous []string) claims {
	var c claims
	addPR := func(raw string) {
		raw = strings.TrimSpace(strings.TrimRight(raw, ".,;:!?)"))
		if raw == "" {
			return
		}
		canonical := canonicalPRURL(raw)
		if canonical == "" || containsFold(c.prURLs, canonical) || len(c.prURLs) >= maxPRs {
			return
		}
		c.prURLs = append(c.prURLs, canonical)
	}
	addCommit := func(raw string) {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if !shortSHA.MatchString(raw) || containsFold(c.commits, raw) || len(c.commits) >= maxCommits {
			return
		}
		c.commits = append(c.commits, raw)
	}
	scan := func(texts []string) (found bool, yes, no bool, commitArtifacts int) {
		for _, text := range texts {
			closeout, artifacts, ok := closeout.Parse(text)
			if !ok {
				continue
			}
			found = true
			switch closeout.Merged {
			case "yes":
				yes = true
			case "no":
				no = true
			}
			for _, artifact := range artifacts {
				switch artifact.Kind {
				case proto.WorkArtifactPR:
					addPR(artifact.Ref)
				case proto.WorkArtifactCommit:
					commitArtifacts++
					for _, match := range commitContext.FindAllStringSubmatch(artifact.Ref, -1) {
						addCommit(match[1])
					}
					if shortSHA.MatchString(strings.TrimSpace(artifact.Ref)) {
						addCommit(artifact.Ref)
					}
				}
			}
		}
		return found, yes, no, commitArtifacts
	}
	found, yes, no, artifacts := scan(current)
	if !found {
		_, yes, no, artifacts = scan(previous)
	}
	// Ambiguous claims from several Agents must not create a merged contradiction.
	if yes && !no {
		c.mergedYes = true
	} else if no && !yes {
		c.mergedNo = true
	}
	if artifacts == 0 {
		for _, text := range current {
			for _, match := range commitContext.FindAllStringSubmatch(text, -1) {
				addCommit(match[1])
			}
		}
	}
	addPR(primary)
	for _, u := range earlierPRs {
		addPR(u)
	}
	if len(c.prURLs) > 0 {
		// Explicit artifacts precede the task links, so the first PR owns the merge claim.
		c.claimPR = c.prURLs[0]
	}
	return c
}

func canonicalPRURL(raw string) string {
	if _, link, err := repositorywire.ParseTaskLink(raw); err == nil {
		if link.Kind == "pull_request" {
			return link.CanonicalURL
		}
		return ""
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "[]\"'\\\r\n\t") || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	end := matchPRPathEnd(parts)
	if end == 0 {
		return ""
	}
	u.Path = "/" + strings.Join(parts[:end], "/")
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

func matchPRPathEnd(parts []string) int {
	for i := 2; i < len(parts); i++ {
		if i+2 < len(parts) && parts[i] == "-" && parts[i+1] == "merge_requests" && isPositiveDigits(parts[i+2]) {
			if validRepoPathParts(parts[:i]) {
				return i + 3
			}
			return 0
		}
		if i+1 < len(parts) && isPRSegment(parts[i]) && isPositiveDigits(parts[i+1]) {
			if validRepoPathParts(parts[:i]) {
				return i + 2
			}
			return 0
		}
	}
	return 0
}

func isPRSegment(part string) bool {
	return part == "pull" || part == "pulls" || part == "pull-requests" || part == "merge_requests"
}

func isPositiveDigits(s string) bool {
	if len(s) == 0 || s[0] < '1' || s[0] > '9' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validRepoPathParts(parts []string) bool {
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func verifyPRs(ctx context.Context, hostFor PRHostFunc, c claims, now time.Time) []assistantwire.DeliveryCheck {
	if len(c.prURLs) == 0 {
		return []assistantwire.DeliveryCheck{{
			Kind: assistantwire.DeliveryCheckPR, Status: assistantwire.DeliveryUnverified, Reason: "no_linked_pr",
			Summary: "No pull request was linked to this result.", ObservedAt: now,
		}}
	}
	out := make([]assistantwire.DeliveryCheck, 0, len(c.prURLs))
	for _, prURL := range c.prURLs {
		check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckPR, Subject: prURL, URL: prURL, ObservedAt: now}
		if hostFor == nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_code_host"
			check.Summary = "PR status was not checked: no code-host reader is available."
			out = append(out, check)
			continue
		}
		host, hostName := hostFor(ctx, prURL)
		if host == nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, repository.PRFollowupReasonHostNotConnected
			check.Summary = "PR status was not checked: no code host can read this link."
			if err := ctx.Err(); err != nil {
				check.Reason = "pr_read_failed"
				check.Summary = "PR status was not checked: " + clipError(err.Error())
			}
			out = append(out, check)
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, prCallBudget)
		st, err := host.ReviewStatus(callCtx, prURL)
		cancel()
		if err != nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "pr_read_failed"
			check.Summary = "PR status was not checked: " + clipError(err.Error())
			if errors.Is(err, repository.ErrReviewUnsupported) && repositoryOf(prURL).host != "github.com" {
				check.Reason = repository.PRFollowupReasonHostNotConnected
			}
			check.Source = hostName
			out = append(out, check)
			continue
		}
		state, ok := prState(st)
		if !ok {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "pr_state_unknown"
			check.Summary = "The code host returned no usable PR state."
			check.Source = hostName
			out = append(out, check)
			continue
		}
		check.PRState, check.HeadSHA, check.MergeCommit = state, st.HeadSHA, st.MergeCommit
		repo := repositoryOf(prURL)
		check.Repository, check.Source = repo.path, hostName
		claimedPR := strings.EqualFold(prURL, c.claimPR)
		if claimedPR {
			check.Claim = mergedClaim(c)
		}
		switch {
		case claimedPR && c.mergedYes && state != assistantwire.DeliveryPRMerged:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "pr_not_merged"
			check.Summary = "The closeout says merged=yes, but the PR is " + string(state) + "."
		case claimedPR && c.mergedNo && state == assistantwire.DeliveryPRMerged:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "pr_unexpectedly_merged"
			check.Summary = "The closeout says merged=no, but the PR is merged."
		case state == assistantwire.DeliveryPRClosed:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "pr_closed_unmerged"
			check.Summary = "The PR is closed without being observed as merged."
		default:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "pr_observed"
			check.Summary = "PR observed as " + string(state) + "."
			if state != assistantwire.DeliveryPRMerged {
				check.Summary += " It is not merged."
			}
		}
		out = append(out, check)
	}
	return out
}

func prState(st repository.ReviewStatus) (assistantwire.DeliveryPRState, bool) {
	switch st.State {
	case repository.ReviewMerged:
		return assistantwire.DeliveryPRMerged, true
	case repository.ReviewClosed:
		return assistantwire.DeliveryPRClosed, true
	case repository.ReviewOpen:
		if st.Draft {
			return assistantwire.DeliveryPRDraft, true
		}
		return assistantwire.DeliveryPROpen, true
	default:
		return "", false
	}
}

func verifyCommits(ctx context.Context, call NodeCall, commits []string, repos []repoIdentity, agents []proto.Session) []commitObservation {
	if len(commits) == 0 {
		return nil
	}
	out := make([]commitObservation, 0, len(commits))
	for _, sha := range commits {
		observation := commitObservation{claim: sha}
		candidates := commitCandidates(agents)
		if call == nil || len(candidates) == 0 {
			observation.err = errNoNode
			observation.reason = "no_node"
			out = append(out, observation)
			continue
		}
		var lastErr error
		repoList := repos
		if len(repoList) == 0 {
			repoList = []repoIdentity{{}}
		}
		for _, session := range candidates {
			for _, repo := range repoList {
				params := repositorywire.DeliveryEvidenceParams{Repository: repo.path, RepositoryURL: repo.canonical,
					Commit: repositorywire.CommitOID(sha), Cwd: session.Cwd}
				var result repositorywire.DeliveryCommitExistsResult
				callCtx, cancel := context.WithTimeout(ctx, nodeCallBudget)
				err := call(callCtx, session.MachineID, repositorywire.MethodDeliveryCommitExists, params, &result)
				cancel()
				if err != nil {
					lastErr = err
					if isRepositoryMismatch(err) {
						continue
					}
					break
				}
				observation.exists, observation.head = result.Exists, string(result.HeadSHA)
				observation.full = strings.ToLower(string(result.FullSHA))
				if observation.full == "" && len(sha) == 40 {
					observation.full = sha
				}
				observation.source = "node:" + session.MachineID
				observation.err = nil
				lastErr = nil
				break
			}
			if observation.source != "" {
				break
			}
		}
		if observation.source == "" {
			observation.err = lastErr
			if lastErr == nil {
				observation.err = errNoNode
			}
		}
		out = append(out, observation)
	}
	return out
}

func commitChecks(c claims, observations []commitObservation, prs []assistantwire.DeliveryCheck, now time.Time) []assistantwire.DeliveryCheck {
	if len(c.commits) == 0 {
		return []assistantwire.DeliveryCheck{{
			Kind: assistantwire.DeliveryCheckCommit, Status: assistantwire.DeliveryUnverified, Reason: "no_commit_claim",
			Summary: "No commit SHA was claimed in this result.", ObservedAt: now,
		}}
	}
	pr := relevantPR(c, prs)
	var heads, merges []string
	prKnown := false
	if pr != nil {
		prKnown = pr.Status != assistantwire.DeliveryUnverified
		if pr.HeadSHA != "" {
			heads = append(heads, pr.HeadSHA)
		}
		if pr.MergeCommit != "" {
			merges = append(merges, pr.MergeCommit)
		}
	}
	revisions := append(append([]string{}, heads...), merges...)
	out := make([]assistantwire.DeliveryCheck, 0, len(observations))
	for _, ob := range observations {
		check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckCommit, Subject: ob.claim, Commit: ob.claim,
			FullSHA: ob.full, HeadSHA: ob.head, Source: ob.source, ObservedAt: now}
		if ob.err != nil {
			check.Status = assistantwire.DeliveryUnverified
			check.Reason = ob.reason
			if check.Reason == "" {
				check.Reason = commitFailureReason(ob.err)
			}
			check.Summary = "Claimed commit " + short(ob.claim) + " could not be checked: " + clipError(ob.err.Error())
			out = append(out, check)
			continue
		}
		if !ob.exists {
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "commit_missing"
			check.Summary = "Claimed commit " + short(ob.claim) + " was not found in the task checkout."
			out = append(out, check)
			continue
		}
		matched := matchesRevision(ob.full, ob.claim, revisions)
		switch {
		case matched:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "commit_exists"
			check.Summary = "Commit " + short(ob.full) + " exists and matches the relevant PR head or merge commit."
		case len(heads) > 0:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "commit_not_pr_revision"
			check.Summary = "Commit " + short(ob.full) + " exists, but it is not the relevant PR head or merge commit."
		case len(c.prURLs) > 0 && prKnown:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "commit_pr_head_unavailable"
			check.Summary = "Commit " + short(ob.full) + " exists, but the PR head was not observed, so its revision agreement could not be verified."
		case len(c.prURLs) > 0:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "commit_pr_read_failed"
			if pr != nil && pr.Reason == repository.PRFollowupReasonHostNotConnected {
				check.Reason = repository.PRFollowupReasonHostNotConnected
			}
			check.Summary = "Commit " + short(ob.full) + " exists, but the PR revision could not be read for comparison."
		default:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "commit_exists"
			check.Summary = "Commit " + short(ob.full) + " exists; no associated PR revision was available for comparison."
		}
		out = append(out, check)
	}
	return out
}

func verifyGate(ctx context.Context, call NodeCall, c claims, commits []commitObservation,
	prs []assistantwire.DeliveryCheck, repos []repoIdentity, agents []proto.Session, now time.Time) assistantwire.DeliveryCheck {
	check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckGate, ObservedAt: now}
	pr := relevantPR(c, prs)
	repo := repoForPR(pr, repos)
	check.Repository = repo.path
	commit, problem := gateSubject(c, commits, pr)
	if problem != "" {
		check.Status = assistantwire.DeliveryUnverified
		check.Reason = problem
		check.Summary = "Gate status was not checked: no trustworthy commit subject is available."
		switch problem {
		case "gate_claim_not_pr_revision":
			check.Status = assistantwire.DeliveryMismatch
			check.Summary = "The claimed commit is not the relevant PR head or merge commit; a gate result for another SHA cannot verify this delivery."
		case "gate_pr_head_unavailable":
			check.Summary = "Gate status was not checked: the PR head was not observed, so the claimed commit could not be matched to the PR."
		}
		return check
	}
	check.Commit, check.Subject = commit, commit
	if repo.path == "" {
		check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_repository"
		check.Summary = "Gate status was not checked: the repository could not be identified from the PR link."
		return check
	}
	candidates := gateCandidates(agents)
	if call == nil || len(candidates) == 0 {
		check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_node"
		check.Summary = "Gate status was not checked: no task node is available."
		return check
	}
	var lastErr error
	for _, session := range candidates {
		params := repositorywire.DeliveryEvidenceParams{Repository: repo.path, RepositoryURL: repo.canonical,
			Commit: repositorywire.CommitOID(commit), Cwd: session.Cwd}
		var result repositorywire.DeliveryGateStatusResult
		callCtx, cancel := context.WithTimeout(ctx, nodeCallBudget)
		err := call(callCtx, session.MachineID, repositorywire.MethodDeliveryGateStatus, params, &result)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		check.Source = "node:" + session.MachineID
		if result.Verifier != "" {
			check.Source = "verifier:" + result.Verifier + "@node:" + session.MachineID
		}
		check.URL = safeHTTPURL(result.URL)
		check.Output = clipText(result.Output, maxOutput)
		check.GateState = assistantwire.DeliveryGateState(result.State)
		switch result.State {
		case repositorywire.DeliveryGatePassed:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "gate_passed"
			check.Summary = gateSummary(result.Summary, "Gate passed for "+short(commit)+".")
		case repositorywire.DeliveryGateFailed:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "gate_failed"
			check.Summary = gateSummary(result.Summary, "Gate failed for "+short(commit)+".")
		case repositorywire.DeliveryGatePending:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "gate_pending"
			check.Summary = gateSummary(result.Summary, "Gate has not finished for "+short(commit)+".")
		default:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "gate_unknown"
			check.Summary = gateSummary(result.Summary, "The gate returned no conclusive status for "+short(commit)+".")
		}
		return check
	}
	check.Status = assistantwire.DeliveryUnverified
	check.Reason = nodeFailureReason(lastErr, "gate_unavailable")
	check.Summary = "Gate status was not checked: " + clipError(errorString(lastErr))
	if check.Reason == "verifier_not_configured" {
		check.Reason = repository.PRFollowupReasonHostNotConnected
	}
	return check
}

func gateSubject(c claims, commits []commitObservation, pr *assistantwire.DeliveryCheck) (string, string) {
	var heads, merges []string
	if pr != nil {
		if pr.HeadSHA != "" {
			heads = append(heads, pr.HeadSHA)
		}
		if pr.MergeCommit != "" {
			merges = append(merges, pr.MergeCommit)
		}
	}
	if len(heads) > 0 || len(merges) > 0 {
		revisions := append(append([]string{}, heads...), merges...)
		for _, claim := range c.commits {
			if !matchesRevision("", claim, revisions) {
				if len(heads) > 0 {
					return "", "gate_claim_not_pr_revision"
				}
				return "", "gate_pr_head_unavailable"
			}
		}
		if len(heads) > 0 {
			return strings.ToLower(heads[0]), ""
		}
		return strings.ToLower(merges[0]), ""
	}
	for _, ob := range commits {
		if ob.err == nil && ob.exists && len(ob.full) == 40 {
			return ob.full, ""
		}
	}
	for _, sha := range c.commits {
		if len(sha) == 40 {
			return "", "gate_commit_unverified"
		}
	}
	return "", "no_commit"
}

func relevantPR(c claims, prs []assistantwire.DeliveryCheck) *assistantwire.DeliveryCheck {
	var first *assistantwire.DeliveryCheck
	for i := range prs {
		if prs[i].Kind != assistantwire.DeliveryCheckPR {
			continue
		}
		if first == nil {
			first = &prs[i]
		}
		if strings.EqualFold(prs[i].URL, c.claimPR) {
			return &prs[i]
		}
	}
	return first
}

func gateSummary(summary, fallback string) string {
	if s := clipText(summary, 300); s != "" {
		return s
	}
	return fallback
}

// RenderSummary localizes the supervision prompt without modifying the stored verification report.
func RenderSummary(report *assistantwire.DeliveryVerification, lang string) string {
	if report == nil || report.SchemaVersion == 0 || len(report.Checks) == 0 {
		return ""
	}
	evidence := prompts.DeliveryEvidence{Lang: lang}
	for _, check := range report.Checks {
		verifier := check.Kind == assistantwire.DeliveryCheckGate && check.GateState != ""
		limit := 360
		if verifier {
			limit = 300
		}
		if check.Kind == assistantwire.DeliveryCheckPR && check.URL != "" {
			evidence.HasPR = true
		}
		evidence.Checks = append(evidence.Checks, prompts.DeliveryEvidenceCheck{
			Kind: string(check.Kind), Status: string(check.Status), Reason: check.Reason,
			PRState: string(check.PRState), Commit: clipText(short(firstNonEmpty(check.FullSHA, check.Commit)), 12),
			Verifier: verifier, Summary: clipText(check.Summary, limit),
			Source: clipText(firstNonEmpty(check.URL, check.Source), 240), Output: clipText(check.Output, 500),
		})
	}
	return prompts.RenderDeliveryEvidence(evidence)
}

// Bind returns a copy of report stamped with binding, preserving nil so shared pointers never race.
func Bind(report *assistantwire.DeliveryVerification, binding string) *assistantwire.DeliveryVerification {
	if report == nil {
		return nil
	}
	cp := *report
	cp.Binding = binding
	return &cp
}

// ReadGitHubReviewStatus fetches one GitHub pull request with a single API call and maps it to ReviewStatus.
func ReadGitHubReviewStatus(ctx context.Context, get func(context.Context, string, any) error, repo string, number int) (repository.ReviewStatus, error) {
	var raw struct {
		State          string               `json:"state"`
		Draft          *bool                `json:"draft"`
		Merged         bool                 `json:"merged"`
		MergeCommitSHA string               `json:"merge_commit_sha"`
		Head           struct{ SHA string } `json:"head"`
	}
	if err := get(ctx, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), &raw); err != nil {
		return repository.ReviewStatus{}, err
	}
	out := repository.ReviewStatus{State: raw.State, HeadSHA: raw.Head.SHA}
	if raw.Draft != nil {
		out.Draft, out.DraftKnown = *raw.Draft, true
	}
	if raw.Merged {
		out.State, out.MergeCommit = repository.ReviewMerged, raw.MergeCommitSHA
	}
	return out, nil
}

// DigestBudget caps an on-demand delivery check inside a supervision digest so it cannot exhaust the digest timeout.
func DigestBudget() time.Duration { return 12 * time.Second }

// DoneReportContext extracts current-round done report text and cache binding, or empty strings if stale.
func DoneReportContext(isDone bool, text, detail string, evidence []string, reportAt, since, lastReviewAt time.Time) (extra, binding string) {
	if !isDone || reportAt.IsZero() {
		return "", ""
	}
	if !since.IsZero() && reportAt.Before(since) {
		return "", ""
	}
	if since.IsZero() && !lastReviewAt.IsZero() && reportAt.Before(lastReviewAt) {
		return "", ""
	}
	head := detail
	if head == "" {
		head = text
	}
	extra = strings.TrimSpace(strings.Join(append([]string{head}, evidence...), "\n"))
	return extra, ReportBinding(reportAt, "")
}

// SelectReviewBinding returns a cached report when fresh for reviewKey or reportBind, else the binding to compute.
func SelectReviewBinding(existing *assistantwire.DeliveryVerification, reviewKey, reportBind string, reviewPending bool) (*assistantwire.DeliveryVerification, string) {
	reviewBind := ReviewBinding(reviewKey)
	if Fresh(existing, reviewBind) {
		return existing, reviewBind
	}
	if Fresh(existing, reportBind) {
		return existing, reportBind
	}
	if !reviewPending && reportBind != "" {
		return nil, reportBind
	}
	return nil, reviewBind
}

// BindingCurrent reports whether binding still matches the task's current review or done report round.
func BindingCurrent(binding, currentReviewKey, currentReportBind string) bool {
	switch {
	case binding == "":
		return false
	case strings.HasPrefix(binding, "review:"):
		return ReviewBinding(currentReviewKey) == binding
	case strings.HasPrefix(binding, "report:"):
		return currentReportBind == "" || currentReportBind == binding
	default:
		return false
	}
}

// Fresh reports whether report belongs to binding; an empty binding never satisfies a known current round.
func Fresh(report *assistantwire.DeliveryVerification, binding string) bool {
	return report != nil && binding != "" && report.Binding == binding
}

// ReviewBinding names the review-round cache key for a supervision reviewKey.
func ReviewBinding(key string) string {
	if key == "" {
		return ""
	}
	return "review:" + key
}

// ReportBinding names the report-round cache key for a done report timestamp or signal key.
func ReportBinding(at time.Time, fallbackKey string) string {
	if !at.IsZero() {
		return "report:" + at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	if fallbackKey != "" {
		return "report:" + fallbackKey
	}
	return ""
}

func mergedClaim(c claims) string {
	switch {
	case c.mergedYes:
		return "yes"
	case c.mergedNo:
		return "no"
	default:
		return ""
	}
}

func commitCandidates(agents []proto.Session) []proto.Session {
	out := make([]proto.Session, 0, min(len(agents), maxNodes))
	seen := map[string]bool{}
	for _, a := range agents {
		if a.MachineID == "" {
			continue
		}
		key := a.MachineID + "\x00" + a.Cwd
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
		if len(out) == maxNodes {
			break
		}
	}
	return out
}

func gateCandidates(agents []proto.Session) []proto.Session {
	out := make([]proto.Session, 0, min(len(agents), maxNodes))
	seen := map[string]bool{}
	for _, a := range agents {
		if a.MachineID == "" || seen[a.MachineID] {
			continue
		}
		seen[a.MachineID] = true
		out = append(out, a)
		if len(out) == maxNodes {
			break
		}
	}
	return out
}

func isRepositoryMismatch(err error) bool {
	text := strings.ToLower(errorString(err))
	return strings.Contains(text, "repository_mismatch") || strings.Contains(text, "different repository")
}

func matchesRevision(full, claim string, revisions []string) bool {
	full = strings.ToLower(full)
	for _, revision := range revisions {
		revision = strings.ToLower(revision)
		if full != "" && full == revision || full == "" && strings.HasPrefix(revision, strings.ToLower(claim)) {
			return true
		}
	}
	return false
}

func repositoriesFor(prURLs []string) []repoIdentity {
	var out []repoIdentity
	seen := map[string]bool{}
	for _, u := range prURLs {
		repo := repositoryOf(u)
		if repo.path == "" || seen[repo.host+"\x00"+repo.path] {
			continue
		}
		seen[repo.host+"\x00"+repo.path] = true
		out = append(out, repo)
	}
	return out
}

func repositoryOf(prURL string) repoIdentity {
	if prURL == "" {
		return repoIdentity{}
	}
	if id, _, err := repositorywire.ParseTaskLink(prURL); err == nil {
		u, _ := url.Parse(id.CanonicalURL)
		host := ""
		if u != nil {
			host = strings.ToLower(u.Host)
		}
		return repoIdentity{host: host, path: id.Path, canonical: id.CanonicalURL}
	}
	u, err := url.Parse(prURL)
	if err != nil || u.Host == "" {
		return repoIdentity{}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, part := range parts {
		if isPRSegment(part) || part == "-" {
			if i > 0 {
				parts = parts[:i]
				break
			}
		}
	}
	if len(parts) < 2 {
		return repoIdentity{}
	}
	path := strings.Join(parts, "/")
	u.Path = "/" + path
	u.RawQuery, u.Fragment = "", ""
	return repoIdentity{host: strings.ToLower(u.Host), path: path, canonical: u.String()}
}

func repoForPR(pr *assistantwire.DeliveryCheck, repos []repoIdentity) repoIdentity {
	if pr != nil {
		repo := repositoryOf(pr.URL)
		if repo.path != "" {
			return repo
		}
	}
	if len(repos) > 0 {
		return repos[0]
	}
	return repoIdentity{}
}

// commitFailureReason is why the node could not check a claimed commit. A node that refuses the task checkout says
// which way (delivery.commit_exists); one from before those codes answers each of them invalid_params, which keeps
// the catch-all commit_unavailable.
func commitFailureReason(err error) string {
	if refusal, ok := errors.AsType[*rpc.Error](err); ok {
		switch refusal.Code {
		case repositorywire.DeliveryCheckoutNotAbsolute:
			return "checkout_not_absolute"
		case proto.CodeNoFolder:
			return "checkout_missing"
		case repositorywire.DeliveryCheckoutOffLimits:
			return "checkout_off_limits"
		case proto.CodeNotGit:
			return "checkout_not_git"
		}
	}
	return nodeFailureReason(err, "commit_unavailable")
}

func nodeFailureReason(err error, fallback string) string {
	text := strings.ToLower(errorString(err))
	switch {
	case strings.Contains(text, "unknown method"), strings.Contains(text, "method_not_found"), strings.Contains(text, "unknown json field"):
		return "node_unsupported"
	case strings.Contains(text, "not configured"), strings.Contains(text, "not_configured"), strings.Contains(text, "no delivery gate verifier"):
		return "verifier_not_configured"
	case strings.Contains(text, "repository_mismatch"), strings.Contains(text, "different repository"):
		return "repository_mismatch"
	case strings.Contains(text, "deadline"), strings.Contains(text, "timeout"), strings.Contains(text, "timed out"):
		return "node_timeout"
	case strings.Contains(text, "offline"), strings.Contains(text, "not connected"), strings.Contains(text, "node_closed"):
		return "node_offline"
	default:
		return fallback
	}
}

func errorString(err error) string {
	if err == nil {
		return "no node answered"
	}
	return err.Error()
}

func clipError(s string) string { return clipText(s, maxError) }

func clipText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

func safeHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil {
		return ""
	}
	if strings.ContainsAny(raw, "[]\"'\\\r\n\t") || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	return u.String()
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}
