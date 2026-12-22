package githubdiag

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubMergeAndDeploymentAncestry(t *testing.T) {
	merge, before, after := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/pulls/9":
			_, _ = w.Write([]byte(`{"merged":true,"merge_commit_sha":"` + merge + `"}`))
		case "/repos/o/r/compare/" + merge + "..." + after:
			_, _ = w.Write([]byte(`{"status":"ahead"}`))
		case "/repos/o/r/compare/" + merge + "..." + before:
			_, _ = w.Write([]byte(`{"status":"behind"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	get := func(ctx context.Context, path string, out any) error {
		return Get(ctx, srv.URL, srv.Client(), nil, path, out)
	}
	ctx := t.Context()
	if merged, sha, err := PRMerge(ctx, get, "o/r", 9); !merged || sha != merge || err != nil {
		t.Fatalf("PR: %v %q %v", merged, sha, err)
	}
	for head, want := range map[string][2]bool{after: {true, true}, before: {false, true}, "ddddddd": {false, false}} {
		in, found, err := Contains(ctx, get, "o/r", merge, head)
		if err != nil || in != want[0] || found != want[1] {
			t.Errorf("%s: %v %v %v, want %v", head, in, found, err, want)
		}
	}
	if _, _, err := PRMerge(ctx, get, "o/r", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing PR: %v", err)
	}
	via := func(_ context.Context, path string, _ any) (bool, error) {
		return true, errors.New("GitHub GET " + path + ": 404 Not Found")
	}
	get = func(ctx context.Context, path string, out any) error {
		return Get(ctx, srv.URL, srv.Client(), via, path, out)
	}
	if _, found, err := Contains(ctx, get, "o/r", merge, "ddddddd"); found || err != nil {
		t.Fatalf("connector 404: %v %v", found, err)
	}
}

func TestRetryAfterIsRetained(t *testing.T) {
	resp := &http.Response{
		StatusCode: 429,
		Header:     http.Header{"Retry-After": []string{"120"}, "X-Github-Request-Id": []string{"request-456"}},
		Body:       io.NopCloser(strings.NewReader(`{"message":"secondary rate limit"}`)),
	}
	err := ResponseError(resp)
	if !strings.Contains(err.Error(), "Retry-After=120") || !strings.Contains(err.Error(), "X-GitHub-Request-Id=request-456") {
		t.Fatalf("missing retry metadata: %v", err)
	}
}

func TestOnlyAPermissionRefusalIsOne(t *testing.T) {
	for status, want := range map[int]bool{401: true, 403: true, 404: false, 503: false} {
		resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}
		if got := IsPermission(fmt.Errorf("wrapped: %w", ResponseError(resp))); got != want {
			t.Errorf("status %d: IsPermission = %v", status, got)
		}
	}
	if IsPermission(NewReadError(403, "rate_limit", "")) || !IsPermission(NewReadError(403, "permission", "")) {
		t.Error("NewReadError's kind is not the one read")
	}
}
