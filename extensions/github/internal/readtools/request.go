package readtools

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Request is the connector's authenticated REST transport. It owns credentials, retries and rate accounting.
type Request func(ctx context.Context, method, path string, hdr http.Header, out any) (int, http.Header, error)

func (request Request) get(ctx context.Context, path string, out any) (http.Header, error) {
	_, h, err := request(ctx, http.MethodGet, path, nil, out)
	return h, err
}

// ThreadID is the canonical owner/name#number identity used by catalog projections.
func ThreadID(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }

// ListLastPage reads only page numbers from GitHub's Link header. Link targets may use canonical repository paths;
// requests always keep the caller's original endpoint.
func ListLastPage(link string) (int, error) {
	last, next := 1, false
	for _, part := range strings.Split(link, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		end := strings.IndexByte(part, '>')
		if !strings.HasPrefix(part, "<") || end < 1 {
			return 0, errors.New("GitHub list has malformed pagination")
		}
		_, params, err := mime.ParseMediaType("link" + part[end+1:])
		if err != nil {
			return 0, errors.New("GitHub list has malformed pagination")
		}
		rels := strings.Fields(params["rel"])
		if slices.Contains(rels, "next") {
			next = true
		}
		if !slices.Contains(rels, "last") {
			continue
		}
		u, err := url.Parse(part[1:end])
		if err != nil {
			return 0, errors.New("GitHub list has malformed last page")
		}
		pages := u.Query()["page"]
		if len(pages) != 1 {
			return 0, errors.New("GitHub list has malformed last page")
		}
		n, err := strconv.Atoi(pages[0])
		if err != nil || n < 1 {
			return 0, errors.New("GitHub list has malformed last page")
		}
		last = max(last, n)
	}
	if next && last == 1 {
		return 0, errors.New("GitHub list pagination has no last page")
	}
	return last, nil
}

func readHead(get func(string, any) error, repo string, number int) (string, error) {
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
