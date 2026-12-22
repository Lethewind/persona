package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// ReviewStatus is what a code host says about one review request (a GitHub pull request, a GitLab merge request, a
// provider's pull_request link). State is open, closed or merged. GitHub's merge-only read can report an empty
// state. MergeCommit is set only when merged. Detail is populated when supplied, with ViewerIsAuthor nil when unknown.
type ReviewStatus struct {
	Repository     Identity // when the code host resolved the repository through a provider
	CanonicalURL   string   // when the code host resolved a provider-specific review link
	State          string
	Title          string
	Draft          bool
	DraftKnown     bool
	MergeCommit    string
	TerminalAt     time.Time // when it merged or closed, if the host supplies a timestamp
	UpdatedAt      time.Time
	HeadSHA        string
	HeadRef        string
	BaseRef        string
	Author         string
	ViewerIsAuthor *bool
	Mergeable      string
	ReviewState    repositorywire.AdapterReviewState
	CIState        repositorywire.AdapterCIState
	MergeProof     *taskworkspace.MergeProof
}

var (
	ErrReviewUnsupported = errors.New("it cannot read review requests")
	ErrNotReviewRequest  = errors.New("not a review request")
)

// Review states.
const (
	ReviewOpen   = "open"
	ReviewClosed = "closed"
	ReviewMerged = "merged"
)

// Merged: the request is merged.
func (r ReviewStatus) Merged() bool { return r.State == ReviewMerged }

// SamePR reports whether a and b name the same review request. A canonical task link answers for a URL when the
// host's link parser recognizes it; otherwise the raw strings are compared.
func SamePR(a, b string) bool {
	return a == b || CanonicalPR(a) == CanonicalPR(b)
}

// githubPullLinkRe is the root package's ciPRURL pattern, kept identical so the
// moved helper preserves its exact pre-move behavior.
var githubPullLinkRe = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)\b`)

// otherReviewLinkRe matches a merge-request address the way the report parser
// does (GitLab-style /merge_requests/ paths on any host).
var otherReviewLinkRe = lazyre.New(`https?://[^/\s<>"()]+/(?:[^/\s<>"()]+/)+merge_requests/\d+\b`)

// OtherReviewLink preserves the root package's former otherReviewLink exactly:
// a canonical github.com /pull URL is owned by the GitHub gate and answers
// false; a bare merge-request address, or any link the task parser reads as a
// pull request, answers true.
func OtherReviewLink(link string) bool {
	if link == "" || githubPullLinkRe.MatchString(link) {
		return false
	}
	if otherReviewLinkRe.FindString(link) == link {
		return true
	}
	_, parsed, err := ParseTaskLink(link)
	return err == nil && parsed.Kind == "pull_request"
}

// CanonicalPR returns the canonical pull-request URL when raw parses as one, else raw unchanged.
func CanonicalPR(raw string) string {
	if _, link, err := repositorywire.ParseTaskLink(raw); err == nil && link.Kind == "pull_request" {
		return link.CanonicalURL
	}
	return raw
}

func PreserveDelivery(before, after []TaskRepository) error {
	obligations := func(rows []TaskRepository) map[string]string {
		links := make(map[string]string)
		for _, row := range rows {
			for _, link := range row.Links {
				role, _ := NormalizeLinkRole(link.Role)
				if role == LinkRoleDelivery && (link.Kind == "pull_request" || link.Kind == "issue") {
					links[link.CanonicalURL] = link.Kind
				}
			}
		}
		return links
	}
	retained := obligations(after)
	for url, kind := range obligations(before) {
		if retained[url] != kind {
			return fmt.Errorf("only the owner can remove or reclassify an existing delivery: %s; keep the link or ask the owner to change it", url)
		}
	}
	return nil
}

// LinkedDeliveryRefs splits saved task repository links into delivery PRs, delivery issues and excluded reference PR keys.
func LinkedDeliveryRefs(repos []TaskRepository, prKey func(string) string) (prs []TaskLink, issues []string, referencePRs map[string]bool) {
	referencePRs = map[string]bool{}
	seenIssue := map[string]bool{}
	for _, row := range repos {
		for _, l := range row.Links {
			u := strings.TrimSpace(l.CanonicalURL)
			if u == "" {
				continue
			}
			switch l.Kind {
			case "pull_request":
				role, _ := NormalizeLinkRole(l.Role)
				if role != LinkRoleDelivery {
					referencePRs[prKey(u)] = true
				} else {
					prs = append(prs, l)
				}
			case "issue":
				if role, _ := NormalizeLinkRole(l.Role); role == LinkRoleReference {
					continue
				}
				key := strings.ToLower(u)
				if !seenIssue[key] {
					seenIssue[key] = true
					issues = append(issues, u)
				}
			}
		}
	}
	return prs, issues, referencePRs
}

// ExcludedPRKeys are the keys of the PRs a task does not deliver: those it saves as references, and those its link
// receipts (seen) say it saved once and has since removed. A removed PR must not come back through an older record.
func ExcludedPRKeys(repos []TaskRepository, seen []string, prKey func(string) string) map[string]bool {
	_, _, excluded := LinkedDeliveryRefs(repos, prKey)
	saved := map[string]bool{}
	for _, row := range repos {
		for _, link := range row.Links {
			saved[prKey(link.CanonicalURL)] = true
		}
	}
	for _, raw := range seen {
		if key := prKey(raw); key != "" && !saved[key] {
			excluded[key] = true
		}
	}
	return excluded
}

// ReviewReader is the extensions' repo.pr_status (extmgr.Manager), for providers whose contribution declares the
// pr_status capability. Errors are *ProviderError.
type ReviewReader interface {
	RepositoryPRStatus(ctx context.Context, provider, canonicalURL string) (ReviewStatus, error)
}

// PRStatusAnswer is repo.pr_status's answer as the program sent it.
type PRStatusAnswer struct {
	State, MergeCommit, HeadSHA, HeadRef, BaseRef, Author string
	ViewerIsAuthor                                        *bool
}

// ProviderReviewStatus resolves url against info and reads its review status via the provider's reader or describe API.
func (r Registry) ProviderReviewStatus(ctx context.Context, info ProviderInfo, url string) (ReviewStatus, error) {
	parsed, err := r.ParseProvider(ctx, info, url, false)
	if err != nil {
		return ReviewStatus{}, err
	}
	if repositorywire.IsNodeAdapterProvider(info.ID) {
		return r.NodeReviewStatus(ctx, parsed.Identity, url)
	}
	link, err := r.Link(ctx, parsed.Identity, LinkInput{URL: url})
	if err != nil {
		return ReviewStatus{}, err
	}
	if link.Kind != "pull_request" {
		return ReviewStatus{}, ErrNotReviewRequest
	}
	if reader, ok := r.Extensions.(ReviewReader); ok && slices.Contains(info.Capabilities, string(repositorywire.AdapterCapabilityPRStatus)) {
		status, err := reader.RepositoryPRStatus(ctx, info.ID, link.CanonicalURL)
		status.Repository, status.CanonicalURL = parsed.Identity, link.CanonicalURL
		return status, err
	}
	d, err := r.Describe(ctx, parsed.Identity, link.CanonicalURL)
	if err != nil {
		return ReviewStatus{}, err
	}
	if d.State == "" {
		return ReviewStatus{Repository: parsed.Identity, CanonicalURL: link.CanonicalURL}, ErrReviewUnsupported
	}
	return ReviewStatus{State: d.State, Repository: parsed.Identity, CanonicalURL: link.CanonicalURL}, nil
}

// IsHostNotConnectedError reports whether err indicates a provider or authentication setup gap.
func IsHostNotConnectedError(err error) bool {
	var pe *ProviderError
	var ce *CheckError
	return (errors.As(err, &ce) && ce.Code == "authentication") ||
		(errors.As(err, &pe) && (pe.Code == "no_provider" || pe.Code == "provider_off" || pe.Code == "not_signed_in"))
}

// CheckPRStatusAnswer re-checks repo.pr_status's answer: state must be open, closed or merged (else the answer is
// refused); a commit that is not 7 to 64 lowercase hex digits, a merge commit on a request not merged and a name that
// is not one plain line of at most 255 bytes are dropped.
func CheckPRStatusAnswer(a PRStatusAnswer) (ReviewStatus, error) {
	if a.State != ReviewOpen && a.State != ReviewClosed && a.State != ReviewMerged {
		return ReviewStatus{}, &AnswerError{Why: "state is not open, closed or merged"}
	}
	out := ReviewStatus{State: a.State, HeadSHA: commitID(a.HeadSHA), HeadRef: plainName(a.HeadRef), BaseRef: plainName(a.BaseRef),
		Author: plainName(a.Author)}
	if a.State == ReviewMerged {
		out.MergeCommit = commitID(a.MergeCommit)
	}
	if a.ViewerIsAuthor != nil {
		v := *a.ViewerIsAuthor
		out.ViewerIsAuthor = &v
	}
	return out, nil
}

// commitID is s when it is 7 to 64 lowercase hex digits, else "".
func commitID(s string) string {
	if len(s) < 7 || len(s) > 64 || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s
}

// plainName is s when it is one line of at most 255 bytes with no control characters or spaces around it, else "".
func plainName(s string) string {
	if len(s) > 255 || s != strings.TrimSpace(s) || oneLine(s, 255) != s {
		return ""
	}
	return s
}
