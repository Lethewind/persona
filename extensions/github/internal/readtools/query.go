package readtools

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

type ReadArgs = ghwire.ReadArgs

func ParseReadArgs(name string, args json.RawMessage, validRepo func(string) bool) (ReadArgs, error) {
	// Keep the anonymous argument shape so invalid tool input gets the same JSON errors.
	var a struct {
		Query    string `json:"query"`
		Kind     string `json:"kind"`
		Limit    int    `json:"limit"`
		Repo     string `json:"repo"`
		Number   int    `json:"number"`
		Comments *int   `json:"comments"`
		Path     string `json:"path"`
		Ref      string `json:"ref"`
	}

	if err := json.Unmarshal(args, &a); err != nil {
		return ReadArgs{}, fmt.Errorf("invalid arguments: %v", err)
	}
	if name == "github_search" {
		code := a.Kind == "code"
		path, err := searchPath(a.Query, code, a.Limit)
		return ReadArgs{SearchPath: path, Code: code}, err
	}
	if !validRepo(a.Repo) {
		return ReadArgs{}, fmt.Errorf("repo must be owner/name, not %q", a.Repo)
	}
	comments := 15
	if a.Comments != nil {
		comments = min(max(*a.Comments, 0), 50)
	}
	return ReadArgs{Repo: a.Repo, Number: a.Number, Comments: comments, Path: a.Path, Ref: a.Ref}, nil
}

// searchPath keeps the original query, including spaces. Only an exact code search omits sort=updated.
func searchPath(query string, code bool, limit int) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", fmt.Errorf("query is required")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	q := url.Values{"q": {query}, "per_page": {fmt.Sprint(limit)}}
	if code {
		return "/search/code?" + q.Encode(), nil
	}
	return "/search/issues?" + q.Encode() + "&sort=updated", nil
}
