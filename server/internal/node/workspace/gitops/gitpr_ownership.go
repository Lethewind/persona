package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// OwnershipPR is the four identity fields the ownership responses nest under "pr".
type ownershipPR struct {
	URL    string
	Author string
	Head   string
	OID    string
}

// PROwnership is the verified checkout/PR ownership result. It is an unexported DTO with exported fields so the
// package adds no app-exported-record; the node boundary maps it to the wire map.
type proOwnership struct {
	Branch  string
	HeadOID string
	Viewer  string
	PR      ownershipPR
}

// URLIdentity is the verified identity of an explicitly named PR URL.
type urlIdentity struct {
	URLVerified bool
	Viewer      string
	PR          ownershipPR
}

// Ownership reads the actual checkout and the node's signed-in GitHub identity,
// not an agent's report or the PR URL it happened to mention.
func (n *Service) GitPROwnership(ctx context.Context, cwd string, requested string) (proOwnership, error) {
	explicit := requested != ""
	selector := ""
	if explicit {
		_, link, err := parseGitPROwnershipURL(requested)
		if err != nil {
			return proOwnership{}, err
		}
		selector = link.CanonicalURL
	}
	dir, err := n.GitDir(cwd)
	if err != nil {
		return proOwnership{}, err
	}
	branch, err := gitPRBranch(ctx, dir)
	if err != nil {
		return proOwnership{}, err
	}
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return proOwnership{}, err
	}
	if !explicit {
		selector = branch
	}
	var raw []byte
	if explicit {
		raw, err = n.GhRun(ctx, dir, 15*time.Second, "pr", "view", selector, "--json", "url,author,headRefName,headRefOid,headRepository,headRepositoryOwner")
	} else {
		raw, err = n.GhBranchPR(ctx, dir, selector, "url,author,headRefName,headRefOid,headRepository,headRepositoryOwner")
	}
	if err != nil {
		return proOwnership{}, err
	}

	var pr struct {
		URL    string `json:"url"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Head           string `json:"headRefName"`
		OID            string `json:"headRefOid"`
		HeadRepository struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return proOwnership{}, err
	}
	address, err := url.Parse(pr.URL)
	if err != nil || address.Hostname() == "" {
		return proOwnership{}, fmt.Errorf("GitHub did not return a valid PR URL")
	}
	if explicit && !strings.EqualFold(pr.URL, selector) {
		return proOwnership{}, fmt.Errorf("GitHub returned a different pull request")
	}
	if explicit || pr.HeadRepository.Name != "" {
		names, e := git(ctx, dir, "remote")
		if e != nil {
			return proOwnership{}, e
		}
		matches := false
		for _, name := range strings.Fields(names) {
			remote, e := git(ctx, dir, "remote", "get-url", name)
			if e != nil {
				continue
			}
			id, e := repositorywire.Parse(strings.TrimSpace(remote), "github")
			if e == nil && strings.EqualFold(id.InstanceURL, "https://"+address.Host) && strings.EqualFold(id.Path, pr.HeadRepositoryOwner.Login+"/"+pr.HeadRepository.Name) {
				matches = true
			}
		}
		if !matches {
			return proOwnership{}, fmt.Errorf("pull request head repository does not match a checkout remote")
		}
	}
	viewer, err := n.GhRun(ctx, dir, 15*time.Second, "api", "user", "--hostname", address.Hostname(), "--jq", ".login")
	if err != nil {
		return proOwnership{}, err
	}
	return proOwnership{
		Branch: branch, HeadOID: strings.TrimSpace(head), Viewer: strings.TrimSpace(string(viewer)),
		PR: ownershipPR{URL: pr.URL, Author: pr.Author.Login, Head: pr.Head, OID: pr.OID},
	}, nil
}

func parseGitPROwnershipURL(raw string) (repositorywire.Identity, repositorywire.TaskLink, error) {
	id, link, err := repositorywire.ParseTaskLink(raw)
	if err != nil || id.Provider != "github" || link.Kind != "pull_request" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, &rpc.Error{Code: "git_invalid_pr_url", Message: "invalid GitHub pull request URL"}
	}
	return id, link, nil
}

// Explicit delivery names a review, not the Agent's current checkout. Only the
// authenticated author's review is proven here; automatic discovery still uses
// gitPROwnership and its checkout/push guards.
func (n *Service) GitPRURLIdentity(ctx context.Context, requested string) (urlIdentity, error) {
	id, link, err := parseGitPROwnershipURL(requested)
	if err != nil {
		return urlIdentity{}, err
	}
	instance, err := url.Parse(id.InstanceURL)
	if err != nil || instance.Hostname() == "" {
		return urlIdentity{}, fmt.Errorf("invalid GitHub instance URL")
	}
	raw, err := n.GhRun(ctx, n.d.Home(), 15*time.Second, "pr", "view", link.CanonicalURL, "--json", "url,author,headRefName,headRefOid,headRepository,headRepositoryOwner")
	if err != nil {
		return urlIdentity{}, err
	}
	var pr struct {
		URL    string `json:"url"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Head       string `json:"headRefName"`
		OID        string `json:"headRefOid"`
		Repository struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		Owner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return urlIdentity{}, err
	}
	if !strings.EqualFold(pr.URL, link.CanonicalURL) || pr.Head == "" || pr.OID == "" || pr.Repository.Name == "" || pr.Owner.Login == "" {
		return urlIdentity{}, fmt.Errorf("GitHub did not return the requested pull request's complete identity")
	}
	viewer, err := n.GhRun(ctx, n.d.Home(), 15*time.Second, "api", "user", "--hostname", instance.Hostname(), "--jq", ".login")
	if err != nil {
		return urlIdentity{}, err
	}
	login := strings.TrimSpace(string(viewer))
	if login == "" || !strings.EqualFold(pr.Author.Login, login) {
		return urlIdentity{}, fmt.Errorf("pull request was not authored by the signed-in user")
	}
	return urlIdentity{URLVerified: true, Viewer: login,
		PR: ownershipPR{URL: pr.URL, Author: pr.Author.Login, Head: pr.Head, OID: pr.OID}}, nil
}
