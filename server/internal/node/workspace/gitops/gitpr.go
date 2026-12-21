package gitops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Git panel (#6121) reads the branch's pull request, checks and open review threads on this machine.

const (
	GitCodeNotPushed = "git_not_pushed" // a pull request for a branch whose commits are not all on its upstream yet
	GitCodeNoPR      = "git_no_pr"      // no pull request for the branch
	GitCodeNotGitHub = "git_not_github" // no GitHub remote to make one on
)

// ghRun runs gh in dir without prompting; its output, or an rpc.Error saying what kept it from answering.
func (n *Service) GhRun(ctx context.Context, dir string, timeout time.Duration, args ...string) ([]byte, error) {
	gh, err := n.d.LookGH()
	if err != nil {
		return nil, &rpc.Error{Code: proto.CodeNoGh, Message: n.d.GHMissing(err)}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1", "GH_SPINNER_DISABLED=1",
		"GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, &rpc.Error{Code: GitCodeFailed, Message: fmt.Sprintf("gh %s timed out after %s", args[0], timeout)}
		}
		words := ClipGitOutput(strings.TrimSpace(errb.String()))
		low := strings.ToLower(words)
		switch {
		case strings.Contains(low, "gh auth login") || strings.Contains(low, "not logged in") || strings.Contains(low, "authentication"):
			return nil, &rpc.Error{Code: proto.CodeNotSignedIn, Message: "gh is not signed in on this machine: " + firstLine(words)}
		case strings.Contains(low, "no pull requests found"):
			return nil, &rpc.Error{Code: GitCodeNoPR, Message: firstLine(words)}
		case strings.Contains(low, "none of the git remotes") || strings.Contains(low, "not a github") ||
			strings.Contains(low, "no git remotes"):
			return nil, &rpc.Error{Code: GitCodeNotGitHub, Message: firstLine(words)}
		}
		if words == "" {
			words = err.Error()
		}
		return nil, &rpc.Error{Code: GitCodeFailed, Message: "gh " + args[0] + ": " + words}
	}
	return out.Bytes(), nil
}

// GitPR is the branch's pull request as the panel shows it.
type GitPR struct {
	Number          int           `json:"number"`
	URL             string        `json:"url"`
	Title           string        `json:"title"`
	State           string        `json:"state"` // OPEN, CLOSED, MERGED
	Draft           bool          `json:"draft,omitempty"`
	Base            string        `json:"base"`
	Head            string        `json:"head"`
	HeadOID         string        `json:"head_oid,omitempty"`
	Mergeable       string        `json:"mergeable,omitempty"`   // MERGEABLE, CONFLICTING, UNKNOWN
	MergeState      string        `json:"merge_state,omitempty"` // gh's mergeStateStatus: CLEAN, BLOCKED, BEHIND, DIRTY…
	Review          string        `json:"review,omitempty"`      // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED
	ReviewsComplete bool          `json:"reviews_complete,omitempty"`
	LastReviewAt    *time.Time    `json:"last_review_at,omitempty"`
	AutoMerge       bool          `json:"auto_merge,omitempty"`      // set to merge when ready
	Checks          []GitCheck    `json:"checks"`                    // the head commit's checks
	ChecksState     string        `json:"checks_state,omitempty"`    // passing, failing, pending ("" when there are none)
	ChecksComplete  bool          `json:"checks_complete,omitempty"` // every rollup context was returned and its status was checked
	Threads         []GitPRThread `json:"threads"`                   // the open (unresolved) review threads
	ThreadsComplete bool          `json:"threads_complete,omitempty"`
}

type GitCheck struct {
	Name  string `json:"name"`
	State string `json:"state"` // pass, fail, pending, skipped
	URL   string `json:"url,omitempty"`
}

// GitPRThread is an unresolved review thread: where, and what was said.
type GitPRThread struct {
	Path     string         `json:"path"`
	Line     int            `json:"line,omitempty"`
	Outdated bool           `json:"outdated,omitempty"`
	Comments []GitPRComment `json:"comments"`
}

type GitPRComment struct {
	Author string    `json:"author"`
	Body   string    `json:"body"`
	URL    string    `json:"url,omitempty"`
	At     time.Time `json:"at"`
}

// gitPRBranch classifies checkout failures before any provider lookup.
func gitPRBranch(ctx context.Context, dir string) (string, error) {
	args := []string{"symbolic-ref", "-q", "--short", "HEAD"}
	branch, stderr, err := gitExec(ctx, dir, gitTimeout, args...)
	if err == nil {
		return strings.TrimSpace(branch), nil
	}
	words := strings.TrimSpace(stderr)
	var exit *exec.ExitError
	switch {
	case strings.HasPrefix(words, "fatal: not a git repository"),
		strings.HasPrefix(words, "fatal: cannot change to ") &&
			(strings.HasSuffix(words, ": No such file or directory") || strings.HasSuffix(words, ": Not a directory")):
		return "", &rpc.Error{Code: GitCodeNotRepo, Message: "pull request checkout is not a Git repository"}
	case words == "" && errors.As(err, &exit) && exit.ExitCode() == 1:
		return "", &rpc.Error{Code: GitCodeDetached, Message: "HEAD is detached: no branch"}
	default:
		return "", gitFailed(ctx, args, stderr, err)
	}
}

// gitPR reads the current branch's pull request, or nil when there is none.
func (n *Service) GitPR(ctx context.Context, cwd string) (*GitPR, string, error) {
	dir, err := n.GitDir(cwd)
	if err != nil {
		return nil, "", err
	}
	branch, err := gitPRBranch(ctx, dir)
	if err != nil {
		return nil, "", err
	}
	var pr GitPR
	if adapter, remote, ok := n.GitPRAdapter(ctx, dir, branch); ok {
		pr, err = n.ReadAdapterGitPR(ctx, adapter, remote, branch)
	} else {
		pr, err = n.ReadGhGitPR(ctx, dir, branch)
	}
	if e, ok := err.(*rpc.Error); ok && e.Code == GitCodeNoPR {
		return nil, branch, nil
	}
	if err != nil {
		return nil, "", err
	}
	return &pr, branch, nil
}

func (n *Service) ReadGhGitPR(ctx context.Context, dir, branch string) (GitPR, error) {
	out, err := n.GhBranchPR(ctx, dir, branch,
		"number,url,title,state,isDraft,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,reviewDecision,reviews,autoMergeRequest,statusCheckRollup")
	if err != nil {
		return GitPR{}, err
	}
	var v struct {
		Number           int    `json:"number"`
		URL              string `json:"url"`
		Title            string `json:"title"`
		State            string `json:"state"`
		IsDraft          bool   `json:"isDraft"`
		BaseRefName      string `json:"baseRefName"`
		HeadRefName      string `json:"headRefName"`
		HeadRefOID       string `json:"headRefOid"`
		Mergeable        string `json:"mergeable"`
		MergeStateStatus string `json:"mergeStateStatus"`
		ReviewDecision   string `json:"reviewDecision"`
		Reviews          []struct {
			SubmittedAt time.Time `json:"submittedAt"`
		} `json:"reviews"`
		AutoMergeRequest json.RawMessage `json:"autoMergeRequest"`
		Checks           []struct {
			Name       string `json:"name"`
			Context    string `json:"context"` // a commit status's name
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			State      string `json:"state"` // a commit status's state
			DetailsURL string `json:"detailsUrl"`
			TargetURL  string `json:"targetUrl"`
		} `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return GitPR{}, &rpc.Error{Code: GitCodeFailed, Message: "gh pr view: " + err.Error()}
	}
	pr := GitPR{Number: v.Number, URL: v.URL, Title: v.Title, State: v.State, Draft: v.IsDraft, Base: v.BaseRefName,
		Head: v.HeadRefName, HeadOID: v.HeadRefOID, Mergeable: v.Mergeable, MergeState: v.MergeStateStatus, Review: v.ReviewDecision,
		AutoMerge: len(v.AutoMergeRequest) > 0 && string(v.AutoMergeRequest) != "null", Checks: []GitCheck{}, Threads: []GitPRThread{}}
	for _, c := range v.Checks {
		check := GitCheck{Name: cmpOr(c.Name, c.Context), URL: cmpOr(c.DetailsURL, c.TargetURL)}
		switch {
		case c.Status != "" && !strings.EqualFold(c.Status, "COMPLETED"):
			check.State = "pending"
		default:
			switch strings.ToUpper(cmpOr(c.Conclusion, c.State)) {
			case "SUCCESS":
				check.State = "pass"
			case "FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE":
				check.State = "fail"
			case "SKIPPED", "NEUTRAL":
				check.State = "skipped"
			default:
				check.State = "pending"
			}
		}
		pr.Checks = append(pr.Checks, check)
	}
	// gh's rollup has a 100-context page; at that boundary it cannot prove
	// that there are no more checks. Older nodes omit this capability marker.
	pr.ChecksComplete = v.HeadRefOID != "" && len(v.Checks) < 100
	for _, check := range v.Checks {
		if check.Name != "" && check.Status == "" || check.Context != "" && check.State == "" || check.Name == "" && check.Context == "" {
			pr.ChecksComplete = false
		}
	}
	pr.ChecksState = checksState(pr.Checks)
	pr.ReviewsComplete = v.Reviews != nil && len(v.Reviews) < 100
	for _, review := range v.Reviews {
		if review.SubmittedAt.IsZero() {
			pr.ReviewsComplete = false
		} else if pr.LastReviewAt == nil || review.SubmittedAt.After(*pr.LastReviewAt) {
			at := review.SubmittedAt
			pr.LastReviewAt = &at
		}
	}
	if threads, complete, err := n.PrThreads(ctx, dir, pr.URL); err == nil {
		pr.Threads, pr.ThreadsComplete = threads, complete
	}
	return pr, nil
}

// gitPRAdapter checks the branch's tracked remote, then origin, for a local adapter that can read PR status.
func (n *Service) GitPRAdapter(ctx context.Context, dir, branch string) (repositorywire.AdapterInfo, string, bool) {
	reg := n.d.Adapters()
	if !reg.Available() {
		return repositorywire.AdapterInfo{}, "", false
	}
	remotes := []string{"origin"}
	if branch != "" {
		tracked, _ := git(ctx, dir, "config", "--get", "branch."+branch+".remote")
		if name := strings.TrimSpace(tracked); name != "" && name != "." && name != "origin" {
			remotes = []string{name, "origin"}
		}
	}
	for _, name := range remotes {
		raw, err := git(ctx, dir, "remote", "get-url", "--", name)
		if err != nil {
			continue
		}
		remote := strings.TrimSpace(raw)
		ref, err := repositorywire.ParseReference(remote)
		if err != nil {
			continue
		}
		instance, _ := url.Parse(ref.InstanceURL)
		for _, adapter := range reg.Infos() {
			if adapter.Allows(repositorywire.AdapterOpPRGet) && slices.Contains(adapter.Hosts, instance.Hostname()) {
				return adapter, remote, true
			}
		}
	}
	return repositorywire.AdapterInfo{}, "", false
}

func (n *Service) ReadAdapterGitPR(ctx context.Context, adapter repositorywire.AdapterInfo, remote, branch string) (GitPR, error) {
	var found repositorywire.AdapterRepoGetResult
	if err := callGitPRAdapter(ctx, n.d.Adapters(), adapter.ID, repositorywire.AdapterOpRepoGet,
		repositorywire.AdapterRepoGetParams{URL: remote, Check: false}, &found); err != nil {
		return GitPR{}, err
	}
	repo := repositorywire.Identity{Provider: repositorywire.NodeAdapterProvider(string(adapter.ID)),
		InstanceURL: found.InstanceURL, Path: found.Path, CanonicalURL: found.CanonicalURL}
	var detail repositorywire.AdapterPRGetResult
	if err := callGitPRAdapter(ctx, n.d.Adapters(), adapter.ID, repositorywire.AdapterOpPRGet,
		repositorywire.AdapterPRGetParams{Repo: repo, HeadRef: branch}, &detail); err != nil {
		return GitPR{}, err
	}
	number, err := strconv.Atoi(detail.Number)
	if err != nil {
		return GitPR{}, &rpc.Error{Code: GitCodeFailed, Message: "Repository adapter returned an invalid pull request number."}
	}
	pr := GitPR{Number: number, URL: detail.CanonicalURL, Title: detail.Title, State: strings.ToUpper(string(detail.State)),
		Draft: detail.Draft, Base: detail.BaseRef, Head: detail.HeadRef, HeadOID: detail.HeadSHA, Mergeable: strings.ToUpper(detail.Mergeable),
		Checks: make([]GitCheck, 0, len(detail.CIChecks)), Threads: []GitPRThread{}}
	switch detail.ReviewState {
	case repositorywire.AdapterReviewApproved:
		pr.Review = "APPROVED"
	case repositorywire.AdapterReviewChangesRequested:
		pr.Review = "CHANGES_REQUESTED"
	case repositorywire.AdapterReviewRequired:
		pr.Review = "REVIEW_REQUIRED"
	}
	for _, c := range detail.CIChecks {
		check := GitCheck{Name: c.Name, URL: c.URL, State: "pending"}
		switch c.Status {
		case repositorywire.AdapterCICheckSuccess:
			check.State = "pass"
		case repositorywire.AdapterCICheckFailure:
			check.State = "fail"
		case repositorywire.AdapterCICheckSkipped:
			check.State = "skipped"
		}
		pr.Checks = append(pr.Checks, check)
	}
	switch detail.CIState {
	case repositorywire.AdapterCISuccess:
		pr.ChecksState = "passing"
	case repositorywire.AdapterCIFailure:
		pr.ChecksState = "failing"
	case repositorywire.AdapterCIPending:
		pr.ChecksState = "pending"
	case "":
		pr.ChecksState = checksState(pr.Checks)
	}
	if adapter.Allows(repositorywire.AdapterOpPRComments) {
		var comments repositorywire.AdapterPRCommentsResult
		if err := callGitPRAdapter(ctx, n.d.Adapters(), adapter.ID, repositorywire.AdapterOpPRComments,
			repositorywire.AdapterPRCommentsParams{Repo: repo, Number: detail.Number, UnresolvedOnly: true, Limit: 30}, &comments); err == nil {
			for _, item := range comments.Items {
				if item.Resolved == repositorywire.AdapterCommentResolved {
					continue
				}
				at, _ := time.Parse(time.RFC3339, item.CreatedAt)
				pr.Threads = append(pr.Threads, GitPRThread{Path: item.Path, Line: item.Line,
					Comments: []GitPRComment{{Author: item.Author, Body: item.Body, URL: item.URL, At: at}}})
			}
			pr.ThreadsComplete = comments.NextCursor == ""
		}
	}
	return pr, nil
}

func callGitPRAdapter[Params, Result any](ctx context.Context, registry PRAdapterPort, id repositorywire.AdapterID,
	op repositorywire.AdapterOp, params Params, result *Result) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	reply := registry.Call(ctx, repositorywire.AdapterCallRequest{AdapterID: id, Op: op, Params: raw})
	if reply.OK {
		return json.Unmarshal(reply.Data, result)
	}
	code := GitCodeFailed
	switch {
	case reply.Error.Code == repositorywire.AdapterErrorNotSignedIn:
		code = proto.CodeNotSignedIn
	case reply.Error.Code == repositorywire.AdapterErrorNotFound && op == repositorywire.AdapterOpPRGet:
		code = GitCodeNoPR
	}
	return &rpc.Error{Code: code, Message: reply.Error.Message}
}

// checkGitPRWriteHost keeps a read-only adapter's PR number from reaching gh in a checkout with mixed remotes.
func (n *Service) CheckGitPRWriteHost(ctx context.Context, dir, branch string) error {
	if !n.d.Adapters().Available() {
		return nil
	}
	if branch == "" {
		name, _ := git(ctx, dir, "symbolic-ref", "-q", "--short", "HEAD")
		branch = strings.TrimSpace(name)
	}
	if _, _, ok := n.GitPRAdapter(ctx, dir, branch); ok {
		return &rpc.Error{Code: GitCodeNotGitHub, Message: "The repository adapter can only read pull requests."}
	}
	return nil
}

// checksState is the checks in one word: failing over pending over passing.
func checksState(checks []GitCheck) string {
	state := ""
	for _, c := range checks {
		switch {
		case c.State == "fail":
			return "failing"
		case c.State == "pending":
			state = "pending"
		case c.State == "pass" && state == "":
			state = "passing"
		}
	}
	return state
}

const threadsQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { reviewThreads(first: 50) { nodes {
    isResolved isOutdated path line originalLine
    comments(first: 20) { nodes { author { login } body url createdAt } }
  } } } }
}`

// prThreads are the pull request's unresolved review threads (prURL: https://<host>/<owner>/<repo>/pull/<n>).
func (n *Service) PrThreads(ctx context.Context, dir, prURL string) ([]GitPRThread, bool, error) {
	u, err := url.Parse(prURL)
	if err != nil {
		return nil, false, err
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return nil, false, fmt.Errorf("not a pull request URL: %s", prURL)
	}
	args := []string{"api", "graphql", "-f", "query=" + threadsQuery, "-F", "owner=" + parts[0], "-F", "name=" + parts[1],
		"-F", "number=" + parts[3]}
	if u.Host != "github.com" {
		args = append(args, "--hostname", u.Host)
	}
	out, err := n.GhRun(ctx, dir, 30*time.Second, args...)
	if err != nil {
		return nil, false, err
	}
	var v struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					ReviewThreads struct {
						Nodes []struct {
							IsResolved   bool   `json:"isResolved"`
							IsOutdated   bool   `json:"isOutdated"`
							Path         string `json:"path"`
							Line         int    `json:"line"`
							OriginalLine int    `json:"originalLine"`
							Comments     struct {
								Nodes []struct {
									Author    struct{ Login string } `json:"author"`
									Body      string                 `json:"body"`
									URL       string                 `json:"url"`
									CreatedAt time.Time              `json:"createdAt"`
								} `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, false, err
	}
	threads := []GitPRThread{}
	for _, t := range v.Data.Repository.PullRequest.ReviewThreads.Nodes {
		if t.IsResolved {
			continue
		}
		th := GitPRThread{Path: t.Path, Line: t.Line, Outdated: t.IsOutdated, Comments: []GitPRComment{}}
		if th.Line == 0 {
			th.Line = t.OriginalLine
		}
		for _, c := range t.Comments.Nodes {
			th.Comments = append(th.Comments, GitPRComment{Author: c.Author.Login, Body: c.Body, URL: c.URL, At: c.CreatedAt})
		}
		threads = append(threads, th)
	}
	nodes := v.Data.Repository.PullRequest.ReviewThreads.Nodes
	return threads, nodes != nil && len(nodes) < 50, nil
}

// gitPRCreate opens a pull request for the current branch, which must be pushed with nothing left to push.
func (n *Service) GitPRCreate(ctx context.Context, cwd, title, body, base string, draft bool) (*GitPR, string, error) {
	if strings.TrimSpace(title) == "" {
		return nil, "", &rpc.Error{Code: GitCodeFailed, Message: "empty title"}
	}
	if base != "" && (!branchName.MatchString(base) || strings.HasPrefix(base, "-")) {
		return nil, "", &rpc.Error{Code: GitCodeNoBranch, Message: "not a valid base branch: " + base}
	}
	root, done, err := n.WriteRepo(ctx, cwd)
	if err != nil {
		return nil, "", err
	}
	defer done()
	st, err := n.GitStatus(ctx, root)
	if err != nil {
		return nil, "", err
	}
	switch {
	case st.Branch == "":
		return nil, "", &rpc.Error{Code: GitCodeDetached, Message: "HEAD is detached: no branch"}
	case st.Upstream == "" || st.Ahead > 0:
		return nil, "", &rpc.Error{Code: GitCodeNotPushed, Message: st.Branch + " has commits that are not pushed"}
	}
	if err := n.CheckGitPRWriteHost(ctx, root, st.Branch); err != nil {
		return nil, "", err
	}
	args := []string{"pr", "create", "--head", st.Branch, "--title", title, "--body", body}
	if base != "" {
		args = append(args, "--base", base)
	}
	if draft {
		args = append(args, "--draft")
	}
	if _, err := n.GhRun(ctx, root, time.Minute, args...); err != nil {
		return nil, "", err
	}
	return n.GitPR(ctx, root)
}

// gitPRMerge merges the branch's pull request now (method squash / merge / rebase), sets it to merge when its checks
// and reviews allow (auto), or takes that back (autoOff). The branch is not deleted: gh would also switch this
// checkout to the base, under the agent's feet.
func (n *Service) GitPRMerge(ctx context.Context, cwd string, number int, method string, auto, autoOff bool) (*GitPR, string, error) {
	if number <= 0 {
		return nil, "", &rpc.Error{Code: GitCodeNoPR, Message: "no pull request number"}
	}
	root, done, err := n.WriteRepo(ctx, cwd)
	if err != nil {
		return nil, "", err
	}
	defer done()
	if err := n.CheckGitPRWriteHost(ctx, root, ""); err != nil {
		return nil, "", err
	}
	args := []string{"pr", "merge", strconv.Itoa(number)}
	switch {
	case autoOff:
		args = append(args, "--disable-auto")
	default:
		switch method {
		case "squash", "merge", "rebase":
			args = append(args, "--"+method)
		default:
			return nil, "", &rpc.Error{Code: GitCodeFailed, Message: "unknown merge method " + method}
		}
		if auto {
			args = append(args, "--auto")
		}
	}
	if _, err := n.GhRun(ctx, root, 2*time.Minute, args...); err != nil {
		return nil, "", err
	}
	return n.GitPR(ctx, root)
}

// ghBranchPR includes each configured GitHub remote's owner when resolving a
// branch. A fork head is owner:branch even when gh chooses the upstream base.
func (n *Service) GhBranchPR(ctx context.Context, dir, branch, fields string) ([]byte, error) {
	names, err := git(ctx, dir, "remote")
	if err != nil {
		return nil, err
	}
	tracked, _ := git(ctx, dir, "config", "--get", "branch."+branch+".remote")
	remotes := append([]string{strings.TrimSpace(tracked)}, strings.Fields(names)...)
	seen := map[string]bool{}
	selectors := []string{}
	for _, name := range remotes {
		if name == "" || name == "." {
			continue
		}
		raw, e := git(ctx, dir, "remote", "get-url", name)
		if e != nil {
			continue
		}
		id, e := repositorywire.Parse(strings.TrimSpace(raw), "github")
		if e != nil {
			continue
		}
		selector := strings.Split(id.Path, "/")[0] + ":" + branch
		if !seen[selector] {
			seen[selector] = true
			selectors = append(selectors, selector)
		}
	}
	selectors = append(selectors, branch)
	for _, selector := range selectors {
		raw, e := n.GhRun(ctx, dir, 15*time.Second, "pr", "view", selector, "--json", fields)
		if e == nil {
			return raw, nil
		}
		err = e
		if failure, ok := e.(*rpc.Error); !ok || failure.Code != GitCodeNoPR {
			return nil, e
		}
	}
	return nil, err
}
