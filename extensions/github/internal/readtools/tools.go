package readtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	LogTail    = 6000
	FailedLogs = 3
)

// ReadNames lists the tools available to models and subscription catalogs.
func ReadNames() []string {
	return []string{"github_search", "github_read", "github_diff", "github_checks"}
}

func (c Request) Call(ctx context.Context, name string, args json.RawMessage, validRepo func(string) bool) (string, error) {
	a, err := c.answer(ctx, name, args, validRepo)
	if err != nil {
		return "", err
	}
	return a.text(), nil
}

// CallJSON projects the same read as Call for subscriptions. Actions are never reads.
func (c Request) CallJSON(ctx context.Context, name string, args json.RawMessage, validRepo func(string) bool) (json.RawMessage, bool, error) {
	if !slices.Contains(ReadNames(), name) {
		return nil, false, nil
	}
	a, err := c.answer(ctx, name, args, validRepo)
	if err != nil {
		return nil, true, err
	}
	out, err := json.Marshal(a.data())
	return out, true, err
}

// answer is what a read tool found: text for the models, data for subscriptions.
type answer interface {
	text() string
	data() any
}

func (c Request) answer(ctx context.Context, name string, args json.RawMessage, validRepo func(string) bool) (answer, error) {
	a, err := ParseReadArgs(name, args, validRepo)
	if err != nil {
		return nil, err
	}
	switch name {
	case "github_search":
		return c.search(ctx, a.SearchPath, a.Code)
	case "github_read":
		return c.read(ctx, a.Repo, a.Number, a.Comments)
	case "github_diff":
		return c.diff(ctx, a.Repo, a.Number, a.Path)
	case "github_checks":
		return c.checks(ctx, a.Repo, a.Number, a.Ref)
	}
	return nil, fmt.Errorf("unknown tool %s", name)
}

// searchAnswer is github_search's: issues and pull requests, or code.
type searchAnswer struct {
	code   bool
	total  int
	issues []Issue
	hits   []CodeHit
}

func (c Request) search(ctx context.Context, path string, code bool) (searchAnswer, error) {
	if code {
		var res struct {
			Total int       `json:"total_count"`
			Items []CodeHit `json:"items"`
		}
		if _, err := c.get(ctx, path, &res); err != nil {
			return searchAnswer{}, err
		}
		return searchAnswer{code: true, total: res.Total, hits: res.Items}, nil
	}
	var res struct {
		Total int     `json:"total_count"`
		Items []Issue `json:"items"`
	}
	if _, err := c.get(ctx, path, &res); err != nil {
		return searchAnswer{}, err
	}
	return searchAnswer{total: res.Total, issues: res.Items}, nil
}

func (a searchAnswer) data() any { return SearchData(a.code, a.total, a.issues, a.hits) }

func (a searchAnswer) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d results", a.total)
	if a.code {
		for _, it := range a.hits {
			fmt.Fprintf(&b, "\n%s %s %s", it.Repository.FullName, it.Path, it.HTMLURL)
		}
		return b.String()
	}
	if a.total > len(a.issues) {
		fmt.Fprintf(&b, " (the %d most recently updated)", len(a.issues))
	}
	for _, it := range a.issues {
		what := "issue"
		if it.PullRequest != nil {
			what = "PR"
		}
		fmt.Fprintf(&b, "\n%s#%d [%s %s] %s — %s, updated %s, %d comments %s", it.Repo(), it.Number, what, it.DisplayState(),
			it.Title, it.User, day(it.UpdatedAt), it.Comments, it.HTMLURL)
	}
	return b.String()
}

// reviewVerbs are the review states github_read lists, as its text says them.
var reviewVerbs = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "requested changes", "COMMENTED": "reviewed",
	"DISMISSED": "review dismissed"}

// readAnswer is github_read's: the issue or pull request, and with comments > 0 its newest comments and reviews.
type readAnswer struct {
	repo     string
	number   int
	it       Issue
	pr       *PullInfo
	comments int      // how many were asked for (0: none were read)
	notes    []Remark // newest first, at most comments
	total    int      // the comments on GitHub and the reviews listed
}

func (c Request) read(ctx context.Context, repo string, number, comments int) (readAnswer, error) {
	if number <= 0 {
		return readAnswer{}, fmt.Errorf("number must be positive")
	}
	a := readAnswer{repo: repo, number: number, comments: comments}
	base := fmt.Sprintf("/repos/%s/issues/%d", repo, number)
	if _, err := c.get(ctx, base, &a.it); err != nil {
		return readAnswer{}, err
	}
	var reviews []Remark
	if a.it.PullRequest != nil {
		a.pr = &PullInfo{}
		if _, err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), a.pr); err != nil {
			return readAnswer{}, err
		}
		if comments > 0 {
			h, err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo, number), &reviews)
			if err != nil {
				return readAnswer{}, err
			}
			last, err := ListLastPage(strings.Join(h.Values("Link"), ", "))
			if err != nil {
				return readAnswer{}, err
			}
			for page := max(2, last-28); page <= last; page++ {
				var batch []Remark
				if _, err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100&page=%d", repo, number, page), &batch); err != nil {
					return readAnswer{}, err
				}
				reviews = append(reviews, batch...)
				if len(batch) == 0 {
					break
				}
			}
		}
	}
	if comments == 0 {
		a.total = a.it.Comments
		return a, nil
	}

	// The newest comments: ask for the last page's worth, follow Link when a newer page exists,
	// recover via page 1 if an overestimated page is empty, and fetch the prior page when short.
	var cs []Remark
	page := max(1, (a.it.Comments+99)/100)
	h, err := c.get(ctx, fmt.Sprintf("%s/comments?per_page=100&page=%d", base, page), &cs)
	if err != nil {
		return readAnswer{}, err
	}
	last, err := ListLastPage(strings.Join(h.Values("Link"), ", "))
	if err != nil {
		return readAnswer{}, err
	}
	var cachedPage int
	var cached []Remark
	if last > page {
		cachedPage, cached = page, cs
		cs = nil
		if _, err := c.get(ctx, fmt.Sprintf("%s/comments?per_page=100&page=%d", base, last), &cs); err != nil {
			return readAnswer{}, err
		}
		page = last
	} else if len(cs) == 0 && page > 1 {
		var first []Remark
		h1, err := c.get(ctx, fmt.Sprintf("%s/comments?per_page=100&page=1", base), &first)
		if err != nil {
			return readAnswer{}, err
		}
		last1, err := ListLastPage(strings.Join(h1.Values("Link"), ", "))
		if err != nil {
			return readAnswer{}, err
		}
		if last1 == 1 {
			cs, page = first, 1
		} else {
			cachedPage, cached = 1, first
			if _, err := c.get(ctx, fmt.Sprintf("%s/comments?per_page=100&page=%d", base, last1), &cs); err != nil {
				return readAnswer{}, err
			}
			page = last1
		}
	}
	commentTotal := (page-1)*100 + len(cs)
	if page > 1 && len(cs) < comments {
		var prev []Remark
		if cachedPage == page-1 {
			prev = cached
		} else if _, err := c.get(ctx, fmt.Sprintf("%s/comments?per_page=100&page=%d", base, page-1), &prev); err != nil {
			return readAnswer{}, err
		}
		cs = append(prev, cs...)
	}
	all := make([]Remark, len(cs))
	copy(all, cs)
	keptReviews := 0
	for _, r := range reviews {
		if reviewVerbs[r.State] == "" || (r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "") {
			continue
		}
		r.Review = true
		all = append(all, r)
		keptReviews++
	}
	slices.SortStableFunc(all, func(a, b Remark) int { return b.At().Compare(a.At()) })
	a.total = max(a.it.Comments, commentTotal, len(cs)) + keptReviews
	if len(all) > comments {
		all = all[:comments]
	}
	a.notes = all
	return a, nil
}

func (a readAnswer) data() any { return ReadData(a.repo, a.it, a.pr, a.comments, a.notes, a.total) }

func (a readAnswer) text() string {
	it := a.it
	var b strings.Builder
	what := "Issue"
	if it.PullRequest != nil {
		what = "Pull request"
	}
	fmt.Fprintf(&b, "%s %s#%d: %s\nState: %s · by %s · opened %s · updated %s\n%s\n", what, a.repo, a.number, it.Title, it.DisplayState(),
		it.User, day(it.CreatedAt), day(it.UpdatedAt), it.HTMLURL)
	if len(it.Labels) > 0 {
		names := make([]string, len(it.Labels))
		for i, l := range it.Labels {
			names[i] = l.Name
		}
		fmt.Fprintf(&b, "Labels: %s\n", strings.Join(names, ", "))
	}
	if len(it.Assignees) > 0 {
		fmt.Fprintf(&b, "Assignees: %s\n", logins(it.Assignees))
	}
	if pr := a.pr; pr != nil {
		fmt.Fprintf(&b, "Branch: %s → %s (head %s) · %d files, +%d −%d", pr.Head.Ref, pr.Base.Ref, short(pr.Head.SHA),
			pr.ChangedFiles, pr.Additions, pr.Deletions)
		if pr.MergeableState != "" {
			fmt.Fprintf(&b, " · mergeable: %s", pr.MergeableState)
		}
		b.WriteString("\n")
		requested := logins(pr.Reviewers)
		for _, t := range pr.Teams {
			requested = strings.TrimPrefix(requested+", team "+t.Slug, ", ")
		}
		if requested != "" {
			fmt.Fprintf(&b, "Review requested from: %s\n", requested)
		}
	}
	fmt.Fprintf(&b, "\n%s\n", cut(strings.TrimSpace(it.Body), BodyCap, "(no description)"))
	if a.comments == 0 {
		return b.String()
	}
	fmt.Fprintf(&b, "\n--- %d comments and reviews, newest first", a.total)
	if a.total > len(a.notes) {
		fmt.Fprintf(&b, " (the newest %d)", len(a.notes))
	}
	for _, n := range a.notes {
		var text string
		if n.Review {
			text = fmt.Sprintf("%s %s %s", day(n.SubmittedAt), n.User.DisplayName(), reviewVerbs[n.State])
			if body := strings.TrimSpace(n.Body); body != "" {
				text += ":\n" + cut(body, CommentCap, "")
			}
		} else {
			text = fmt.Sprintf("%s %s:\n%s", day(n.CreatedAt), n.User.DisplayName(), cut(strings.TrimSpace(n.Body), CommentCap, ""))
		}
		fmt.Fprintf(&b, "\n\n%s", text)
	}
	return b.String()
}

// diffAnswer is github_diff's: the files a pull request changes, or the one file asked for with its patch.
type diffAnswer struct {
	repo   string
	number int
	files  []DiffFile
	one    *DiffFile
}

func (c Request) diff(ctx context.Context, repo string, number int, path string) (diffAnswer, error) {
	if number <= 0 {
		return diffAnswer{}, fmt.Errorf("number must be positive")
	}
	var files []DiffFile
	for page := 1; page <= 30; page++ { // GitHub lists at most 3000 files
		var batch []DiffFile
		if _, err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100&page=%d", repo, number, page), &batch); err != nil {
			return diffAnswer{}, err
		}
		files = append(files, batch...)
		if len(batch) < 100 || path != "" && slices.ContainsFunc(batch, func(f DiffFile) bool { return f.Filename == path }) {
			break
		}
	}
	a := diffAnswer{repo: repo, number: number, files: files}
	if path != "" {
		for i, f := range files {
			if f.Filename == path {
				a.one = &files[i]
				return a, nil
			}
		}
		return diffAnswer{}, fmt.Errorf("%s is not among the files %s#%d changes", path, repo, number)
	}
	return a, nil
}

func (a diffAnswer) data() any { return DiffData(a.repo, a.number, a.files, a.one) }

func (a diffAnswer) text() string {
	if f := a.one; f != nil {
		head := fmt.Sprintf("%s (%s, +%d −%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
		if f.Patch == "" {
			return head + "(no patch: binary, or too big for GitHub to show)"
		}
		return head + cut(f.Patch, PatchCap, "")
	}
	var b strings.Builder
	adds, dels := 0, 0
	for _, f := range a.files {
		adds, dels = adds+f.Additions, dels+f.Deletions
	}
	fmt.Fprintf(&b, "%d files changed, +%d −%d", len(a.files), adds, dels)
	for _, f := range a.files {
		name := f.Filename
		if f.Previous != "" {
			name = f.Previous + " → " + f.Filename
		}
		fmt.Fprintf(&b, "\n%s %s +%d −%d", f.Status, name, f.Additions, f.Deletions)
	}
	return b.String()
}

// checksAnswer is github_checks': the checks of one commit, with the end of the log of the first failed Actions jobs.
type checksAnswer struct {
	repo  string
	ref   string
	total int
	runs  []CheckRun
	logs  map[int]JobLog // by index in runs
}

func (c Request) checks(ctx context.Context, repo string, number int, ref string) (checksAnswer, error) {
	if number < 0 {
		return checksAnswer{}, fmt.Errorf("number must be positive")
	}
	if ref == "" {
		if number == 0 {
			return checksAnswer{}, fmt.Errorf("number or ref is required")
		}
		var err error
		ref, err = readHead(func(path string, out any) error {
			_, err := c.get(ctx, path, out)
			return err
		}, repo, number)
		if err != nil {
			return checksAnswer{}, err
		}
	}
	var runs []CheckRun
	total := 0
	for page := 1; page <= 10; page++ { // GitHub caps check-runs at 1000
		var res struct {
			Total int        `json:"total_count"`
			Runs  []CheckRun `json:"check_runs"`
		}
		path := fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", repo, url.PathEscape(ref))
		if page > 1 {
			path += fmt.Sprintf("&page=%d", page)
		}
		if _, err := c.get(ctx, path, &res); err != nil {
			return checksAnswer{}, err
		}
		if page == 1 {
			total = res.Total
		}
		runs = append(runs, res.Runs...)
		if len(res.Runs) == 0 || (res.Total > 0 && len(runs) >= res.Total) || (res.Total == 0 && len(res.Runs) < 100) {
			break
		}
	}
	if len(runs) > total {
		total = len(runs)
	}
	a := checksAnswer{repo: repo, ref: ref, total: total, runs: runs, logs: map[int]JobLog{}}
	for i, r := range runs {
		if !r.Failed() || len(a.logs) >= FailedLogs || r.App.Slug != "github-actions" {
			continue
		}
		// An Actions check run's id is its job's id; the log comes as a redirect to a short-lived URL (no token
		// goes there: Go drops Authorization on a redirect to another host).
		var log []byte
		_, err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, r.ID), &log)
		if err != nil {
			a.logs[i] = JobLog{Err: err}
			continue
		}
		a.logs[i] = JobLog{Tail: Tail(string(log), LogTail)}
	}
	return a, nil
}

func (a checksAnswer) data() any { return ChecksData(a.repo, a.ref, a.total, a.runs, a.logs) }

func (a checksAnswer) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d checks on %s", a.total, short(a.ref))
	for i, r := range a.runs {
		fmt.Fprintf(&b, "\n%s: %s %s", r.Name, r.DisplayState(), r.HTMLURL)
		if !r.Failed() {
			continue
		}
		if t := strings.TrimSpace(r.Output.Title); t != "" {
			fmt.Fprintf(&b, "\n  %s", t)
		}
		l, read := a.logs[i]
		switch {
		case !read:
		case l.Err != nil:
			fmt.Fprintf(&b, "\n  (log not readable: %v)", l.Err)
		default:
			fmt.Fprintf(&b, "\n  --- the end of the log:\n%s", l.Tail)
		}
	}
	return b.String()
}

func logins(us []User) string {
	names := make([]string, len(us))
	for i, u := range us {
		names[i] = u.String()
	}
	return strings.Join(names, ", ")
}

func day(t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	return t.UTC().Format("2006-01-02 15:04Z")
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// cut keeps the first n bytes of s (at a rune boundary), saying how much is left out; empty s is none.
func cut(s string, n int, none string) string {
	if s == "" {
		return none
	}
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + fmt.Sprintf("\n[… %d more characters cut]", utf8.RuneCountInString(s[i:]))
}

// Tail keeps the last n bytes of s, from a line start.
func Tail(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	} else {
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
	}
	return "[…]\n" + s
}
