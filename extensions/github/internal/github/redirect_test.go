package github

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckGitHubRedirectNeverReplaysAWrite(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			first := httptest.NewRequest(method, "https://api.github.com/repos/o/r/issues/1/comments", nil)
			next := httptest.NewRequest(method, first.URL.String(), nil)
			err := checkGitHubRedirect(next, []*http.Request{first})
			if !errors.Is(err, http.ErrUseLastResponse) {
				t.Fatalf("%s redirect was not stopped: %v", method, err)
			}
		})
	}

	// A 301/302 POST becomes GET by Go; that must not turn a comment or review POST into a read.
	first := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/o/r/issues/1/comments", nil)
	next := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/issues/1/comments", nil)
	if err := checkGitHubRedirect(next, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("POST-to-GET redirect was allowed: %v", err)
	}
}

func TestCheckGitHubRedirectStripsAuthorizationAcrossOrigins(t *testing.T) {
	first := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	next := httptest.NewRequest(http.MethodGet, "https://pipelines.actions.githubusercontent.com/logs", nil)
	next.Header.Set("Authorization", "Bearer secret")
	if err := checkGitHubRedirect(next, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if got := next.Header.Get("Authorization"); got != "" {
		t.Fatal("the GitHub authorization header followed a cross-origin log redirect")
	}

	same := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/actions/jobs/1/logs", nil)
	same.Header.Set("Authorization", "Bearer secret")
	if err := checkGitHubRedirect(same, []*http.Request{first}); err != nil {
		t.Fatal(err)
	}
	if got := same.Header.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("same-origin redirect lost authorization: %q", got)
	}
}
