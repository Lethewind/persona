package githubdiag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// connectorNotFound: the connector's error for a 404 or 422 ("GitHub GET <path>: 404 …").
var connectorNotFound = lazyre.New(`: (404|422)\b`)

// compareEmptyPage is a page number well past page 1; GitHub caps a compare at 10,000 commits.
const compareEmptyPage = 1000

// Get reads through the connector or an authenticated GitHub transport.
func Get(ctx context.Context, base string, client *http.Client, via func(context.Context, string, any) (bool, error), path string, out any) error {
	return GetWithConfig(ctx, base, client, via, "", path, out)
}

// GetWithConfig reads through the connector, then a verified official GitHub CLI (honoring PERSONA_GITHUB_CLI or
// manager.json github.cli_path and scanning past same-named non-GitHub executables on PATH). The CLI result is final.
// Only when no official CLI is available does it use environment tokens or an optional manager.json github.token_file.
// Production never falls back to anonymous HTTP.
func GetWithConfig(ctx context.Context, base string, client *http.Client, via func(context.Context, string, any) (bool, error), configPath, path string, out any) error {
	if via != nil {
		if ok, err := via(ctx, path, out); ok {
			if err != nil {
				if m := connectorNotFound.FindStringSubmatch(err.Error()); m != nil {
					if m[1] == "422" {
						return ErrUnprocessable
					}
					return ErrNotFound
				}
			}
			return err
		}
	}
	token := ""
	if base == "https://api.github.com" {
		cliPath, cliReason, err := resolveCLI(ctx, configPath)
		if err != nil {
			return fmt.Errorf("GitHub CLI identification interrupted: %w", err)
		}
		if cliPath != "" {
			return cliGetAt(ctx, cliPath, path, out)
		}
		token = envToken()
		if token == "" {
			tok, tokenConfigured, tokErr := readTokenFile(configPath)
			if tokenConfigured && tokErr == nil && tok != "" {
				token = tok
			} else {
				if tokenConfigured && tokErr != nil {
					return fmt.Errorf("%w: %s (no anonymous fallback)", ErrUnconfigured, tokErr.Error())
				}
				return unconfiguredError(cliReason)
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "persona-hub")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		// Explicit token authorization is only for this host, never a redirected request.
		authenticated := *client
		authenticated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &authenticated
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub network error: %s", DiagnosticWithSecret(err.Error(), token))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		// Preserve diagnostics while keeping the compare endpoint's missing-commit semantics.
		return fmt.Errorf("%w: %w", ErrNotFound, responseErrorWithSecret(resp, token))
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %w", ErrUnprocessable, responseErrorWithSecret(resp, token))
	case resp.StatusCode != http.StatusOK:
		return responseErrorWithSecret(resp, token)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

func unconfiguredError(cliReason string) error {
	switch cliReason {
	case ReasonCLIShadowed:
		return fmt.Errorf("%w: gh on PATH is not the official GitHub CLI and no environment authorization (no anonymous fallback)", ErrUnconfigured)
	case ReasonCLIOverrideMissing:
		return fmt.Errorf("%w: configured GitHub CLI path was not found and no environment authorization (no anonymous fallback)", ErrUnconfigured)
	case ReasonCLIOverrideNotGitHub:
		return fmt.Errorf("%w: configured GitHub CLI path is not the official GitHub CLI and no environment authorization (no anonymous fallback)", ErrUnconfigured)
	default:
		return fmt.Errorf("%w: authenticated GitHub CLI unavailable and no environment authorization (no anonymous fallback)", ErrUnconfigured)
	}
}

// IsPR distinguishes a pull request from an issue or a confirmed missing item using get.
func IsPR(ctx context.Context, get func(context.Context, string, any) error, repo string, number int) (bool, error) {
	var issue struct {
		PR *struct{} `json:"pull_request"`
	}
	err := get(ctx, fmt.Sprintf("/repos/%s/issues/%d", repo, number), &issue)
	if errors.Is(err, ErrNotFound) {
		// Issue access and PR access can differ. A readable repository alone does not establish PR permissions.
		var pr struct {
			Number int `json:"number"`
		}
		err := get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pr)
		if err == nil {
			if pr.Number != number {
				return false, fmt.Errorf("PR identity could not be confirmed for %s#%d", repo, number)
			}
			return true, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return false, err
		}
		var prs []struct{}
		if err := get(ctx, "/repos/"+repo+"/pulls?state=all&per_page=1", &prs); err != nil {
			return false, err
		}
		if prs == nil {
			return false, fmt.Errorf("PR access could not be confirmed for %s", repo)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return issue.PR != nil, nil
}

// PRMerge reports whether PR number of repo is merged and its merge commit SHA.
func PRMerge(ctx context.Context, get func(context.Context, string, any) error, repo string, number int) (bool, string, error) {
	var pr struct {
		Merged bool   `json:"merged"`
		SHA    string `json:"merge_commit_sha"`
	}
	if err := get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pr); err != nil {
		return false, "", err
	}
	return pr.Merged, pr.SHA, nil
}

// IssueState returns the normalized state ("open" or "closed") of a GitHub issue.
func IssueState(ctx context.Context, get func(context.Context, string, any) error, repo string, number int) (string, error) {
	var issue struct {
		State string `json:"state"`
	}
	if err := get(ctx, fmt.Sprintf("/repos/%s/issues/%d", repo, number), &issue); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(issue.State)), nil
}

// Contains reports whether head contains base in repo using a single-item tail page compare.
func Contains(ctx context.Context, get func(context.Context, string, any) error, repo, base, head string) (bool, bool, error) {
	var c struct {
		Status string `json:"status"`
	}
	err := get(ctx, fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=1&page=%d", repo, base, head, compareEmptyPage), &c)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnprocessable) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	switch c.Status {
	case "ahead", "identical":
		return true, true, nil
	case "behind", "diverged":
		return false, true, nil
	}
	return false, false, fmt.Errorf("compare status %q", c.Status)
}
