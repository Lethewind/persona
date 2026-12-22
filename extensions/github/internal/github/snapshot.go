package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// SnapshotTool is the hidden structured CI snapshot the page / assistant runtime calls by exact name.
const SnapshotTool = "github_ci_snapshot_v1"

func snapshotDefinition() (name, description string, schema json.RawMessage) {
	return SnapshotTool, "Read a pull request check snapshot.", json.RawMessage(`{"type":"object"}`)
}

// Snapshot returns only structured checks for one verified head. The model's github_checks answer includes log
// excerpts and cannot stand in for it.
func (c *Connector) Snapshot(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	}
	if json.Unmarshal(args, &a) != nil || !validRepo(a.Repo) || a.Number <= 0 {
		return nil, fmt.Errorf("invalid pull request")
	}
	get := func(path string, out any) error {
		if c.ratesLow() {
			return fmt.Errorf("GitHub rate limit low")
		}
		_, err := c.Get(ctx, path, out)
		return err
	}
	head, err := readSnapshotHead(get, a.Repo, a.Number)
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("/repos/%s/commits/%s/", a.Repo, url.PathEscape(head))
	runs, err := snapshotPages(get, base+"check-runs", func(p snapshotPage) []ghwire.SnapshotRun { return p.Runs },
		func(run ghwire.SnapshotRun) int64 { return run.ID })
	if err != nil {
		return nil, err
	}
	statuses, err := snapshotPages(get, base+"status", func(p snapshotPage) []ghwire.SnapshotStatus { return p.Statuses },
		func(status ghwire.SnapshotStatus) string { return status.Context })
	if err != nil {
		return nil, err
	}
	if len(runs)+len(statuses) > 1000 {
		return nil, fmt.Errorf("too many checks for snapshot v1")
	}
	after, err := readSnapshotHead(get, a.Repo, a.Number)
	if err != nil {
		return nil, err
	}
	if head != after {
		return nil, fmt.Errorf("PR head changed")
	}
	return json.Marshal(ghwire.SnapshotV1{Version: 1, Host: c.cfg.host(), Repo: a.Repo, Number: a.Number,
		Head: head, HeadAfter: after, Complete: true, CheckRuns: runs, Statuses: statuses})
}

func readSnapshotHead(get func(string, any) error, repo string, number int) (string, error) {
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := get(fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pr); err != nil {
		return "", err
	}
	if pr.Head.SHA == "" {
		return "", fmt.Errorf("missing PR head")
	}
	return pr.Head.SHA, nil
}

type snapshotPage struct {
	Total    *int                    `json:"total_count"`
	Runs     []ghwire.SnapshotRun    `json:"check_runs"`
	Statuses []ghwire.SnapshotStatus `json:"statuses"`
}

// snapshotPages validates totals, duplicate identities and GitHub's 1,000-result pagination ceiling. A missing list
// is not an empty list: both endpoints must say what they returned.
func snapshotPages[T any, K cmp.Ordered](get func(string, any) error, path string, items func(snapshotPage) []T, key func(T) K) ([]T, error) {
	all := []T{}
	seen := map[K]bool{}
	var zero K
	total := -1
	for page := 1; page <= 10; page++ {
		var p snapshotPage
		if err := get(fmt.Sprintf("%s?per_page=100&page=%d", path, page), &p); err != nil {
			return nil, err
		}
		batch := items(p)
		if p.Total == nil || *p.Total > 1000 || *p.Total < len(all)+len(batch) || total >= 0 && total != *p.Total || batch == nil {
			return nil, fmt.Errorf("incomplete checks at %s", path)
		}
		total = *p.Total
		for _, item := range batch {
			id := key(item)
			if id <= zero || seen[id] {
				return nil, fmt.Errorf("inconsistent checks at %s", path)
			}
			seen[id] = true
		}
		all = append(all, batch...)
		if len(all) == total {
			return all, nil
		}
		if len(batch) == 0 {
			break
		}
	}
	return nil, fmt.Errorf("incomplete checks at %s", path)
}
