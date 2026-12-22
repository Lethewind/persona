package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// ciItemTitle names the repository as well as the branch: the items of several repositories' main differ.
func ciItemTitle(repo, branch string) string {
	return path.Base(repo) + " · " + branch + " 的 CI 失败"
}

// ciContext is a CI item's context, with its newest failure.
func ciContext(repo, branch string, pr int, failure string) string {
	where := branch + " 分支"
	if pr > 0 {
		where += fmt.Sprintf("（PR #%d）", pr)
	}
	return fmt.Sprintf("仓库 %s 的 CI（GitHub Actions）在 %s 上失败了：%s", repo, where, failure)
}

// ciMeta is what the follow-up check of a CI item needs.
type ciMeta struct {
	repo, branch string
	pr           int       // my open PR of the branch, 0 when none
	checked      time.Time // last follow-up check
}

const (
	DefaultCIRecheck = 10 * time.Minute // how often an open CI item is checked for a later failure or success, a deleted branch, a closed PR
	ciChecks         = 10               // follow-up checks per poll
	repoMetaFor      = 24 * time.Hour   // how long a repository's default branch is remembered
	// ciFoldAfter is how long a failed run waits before the follow-up adds it to the item: GitHub notifies the
	// account that started a run about 20 seconds after it ends, and that notification is the same failure.
	ciFoldAfter = 3 * time.Minute
)

type repoMeta struct {
	defaultBranch string
	at            time.Time
}

// defaultBranch is the repository's default branch (main, master…), remembered for a day.
func (c *Poller) defaultBranch(ctx context.Context, repo string) (string, error) {
	st := c.inbox
	st.mu.Lock()
	m, ok := st.repos[repo]
	st.mu.Unlock()
	if ok && time.Since(m.at) < repoMetaFor {
		return m.defaultBranch, nil
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	_, epoch := st.Bind(ctx)
	if _, err := c.request.get(ctx, "/repos/"+repo, &r); err != nil {
		return "", err
	}
	if !st.enter(epoch) {
		return "", ErrAccountChanged
	}
	if st.repos == nil {
		st.repos = map[string]repoMeta{}
	}
	st.repos[repo] = repoMeta{defaultBranch: r.DefaultBranch, at: time.Now()}
	st.mu.Unlock()
	return r.DefaultBranch, nil
}

// myOpenPR is my open PR from branch in repo, 0 when there is none.
func (c *Poller) myOpenPR(ctx context.Context, repo, branch, me string) (int, error) {
	var prs []struct {
		Number int  `json:"number"`
		User   User `json:"user"`
	}
	if _, err := c.request.get(ctx, OpenPullsPath(repo, branch), &prs); err != nil {
		return 0, err
	}
	for _, p := range prs {
		if SameAccount(p.User.Login, me) {
			return p.Number, nil
		}
	}
	return 0, nil
}

// describeCI makes a failed CI run into its branch's item and follow-up metadata. A nil meta means the branch
// is excluded by the inbox options.
func (c *Poller) describeCI(ctx context.Context, n Notification, run CIRun, me string) (wire.InboxThing, *ciMeta, error) {
	repo, branch := n.Repository.FullName, run.Branch()
	t := wire.InboxThing{Kind: wire.InboxCIFailed, Label: "CI 失败", Sender: "GitHub Actions", Preview: n.Subject.Title, At: n.UpdatedAt,
		Title: ciItemTitle(repo, branch), URL: ActionsURL(n.Repository.HTMLURL, branch),
		Avatar: c.ownerAvatar(ctx, n)}
	def, err := c.defaultBranch(ctx, repo)
	if err != nil {
		return t, nil, err
	}
	pr := 0
	switch {
	case branch == def:
		t.Tier, t.Why = "action", "规则：默认分支的 CI 失败"
	case c.rules.CI() == CIDefaultBranch:
		return t, nil, nil
	case c.rules.CI() == CIAll:
		t.Tier, t.Why = "action", "规则：CI 失败（设置为全部提醒）"
	default: // mine
		if pr, err = c.myOpenPR(ctx, repo, branch, me); err != nil {
			return t, nil, err
		}
		if pr > 0 {
			t.Tier, t.Why = "action", "规则：你开着的 PR 的 CI 失败"
		} else {
			t.Tier, t.Why = "fyi", "规则：功能分支的 CI 失败"
		}
	}
	t.Context = ciContext(repo, branch, pr, n.Subject.Title)
	if pr > 0 {
		t.Tags = append(t.Tags, wire.Tag{Key: "external_object",
			Value: fmt.Sprintf("%s/pull/%d", n.Repository.HTMLURL, pr)})
	}
	return t, &ciMeta{repo: repo, branch: branch, pr: pr, checked: time.Now()}, nil
}

// FollowUpCI checks open CI items (at most ciChecks, each every ciRecheck). The branch green again (no workflow's
// newest run failed), the branch deleted, the PR merged or closed ends the item; a newer failed run joins it, since
// GitHub notifies only the account that started a run.
func (c *Poller) FollowUpCI(ctx context.Context) bool {
	st := c.inbox
	ctx, epoch := st.Bind(ctx)
	if !st.enter(epoch) {
		return false
	}
	var due []string
	for thread, m := range st.ci {
		if t := st.things[thread]; t != nil && t.Done == "" && time.Since(m.checked) >= c.io.CIRecheck {
			due = append(due, thread)
		}
	}
	st.mu.Unlock()
	slices.Sort(due)
	moved := false
	for i, thread := range due {
		if i >= ciChecks || c.io.RatesLow() {
			break
		}
		if !st.enter(epoch) {
			return moved
		}
		meta := st.ci[thread]
		thing := st.things[thread]
		if meta == nil || thing == nil || thing.Done != "" {
			st.mu.Unlock()
			continue
		}
		m := *meta
		meta.checked = time.Now()
		st.mu.Unlock()
		check, err := c.ciCheck(ctx, m, time.Now())
		if err != nil {
			continue
		}
		if !st.enter(epoch) {
			return moved
		}
		if t := st.things[thread]; t != nil && t.Done == "" {
			switch {
			case check.over != "":
				t.Done, t.Why, moved = "read", check.over, true
			case check.failed.at.After(t.At):
				// News the user has not seen, even if they read the item's notification: GitHub sent none of this run.
				t.At, t.Last, t.Read = check.failed.at, MarkLast(check.failed.at.UTC().Format(time.RFC3339), epoch), false
				t.Preview = check.failed.workflow + " workflow run failed for " + m.branch + " branch" // as GitHub titles its notification
				t.Context = ciContext(m.repo, m.branch, m.pr, t.Preview)
				moved = true
			}
		}
		st.mu.Unlock()
	}
	return moved
}

// ciState is what a follow-up check found: why the item is over ("" while it is not), else the branch's newest
// failed run settled long enough to add (zero when none).
type ciState struct {
	over   string
	failed struct {
		workflow string
		at       time.Time
	}
}

// ciCheck reads where a CI item's branch stands now (now: the check's time).
func (c *Poller) ciCheck(ctx context.Context, m ciMeta, now time.Time) (ciState, error) {
	var s ciState
	if m.pr > 0 {
		var pr struct {
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		}
		if _, err := c.request.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", m.repo, m.pr), &pr); err != nil {
			return s, err
		}
		if pr.Merged {
			s.over = "GitHub：PR 已合并"
			return s, nil
		}
		if pr.State == "closed" {
			s.over = "GitHub：PR 已关闭"
			return s, nil
		}
	}
	var runs struct {
		Runs []WorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.request.get(ctx, RunsPath(m.repo, m.branch), &runs); err != nil {
		return s, err
	}
	var green bool
	s.failed.workflow, s.failed.at, green = LatestFailure(runs.Runs, now, ciFoldAfter)
	if green {
		s.over = "GitHub：后来成功了"
		return s, nil
	}
	code, _, err := c.request(ctx, http.MethodGet, "/repos/"+m.repo+"/branches/"+url.PathEscape(m.branch), nil, nil)
	if code == http.StatusNotFound {
		s.over = "GitHub：分支已删除"
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, nil
}
