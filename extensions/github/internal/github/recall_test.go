package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

func recallTestConnector(t *testing.T, handler http.HandlerFunc) (*Connector, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c := New(Config{}, "", nil)
	c.api = srv.URL
	c.token = oldToken
	return c, &requests
}

func TestRecallDeletesOnlyTheExactCommentAndConfirms204(t *testing.T) {
	c, requests := recallTestConnector(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/repos/example-org/example-repo/issues/comments/9001" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	target := []byte(`{"ref":"example-org/example-repo#12"}`)
	if err := c.Recall(context.Background(), "github_comment", "9001", target); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(*requests); got != "[DELETE /repos/example-org/example-repo/issues/comments/9001]" {
		t.Fatalf("requests %s", got)
	}
	for _, tc := range []struct {
		action, ref, target string
	}{
		{"github_review", "9001", `{"ref":"example-org/example-repo#12"}`},
		{"github_comment", "09001", `{"ref":"example-org/example-repo#12"}`},
		{"github_comment", "0", `{"ref":"example-org/example-repo#12"}`},
		{"github_comment", "9001", `{"ref":"example-org/example-repo#012"}`},
		{"github_comment", "9001", `{"ref":"../example#12"}`},
		{"github_comment", "9001", `null`},
	} {
		before := len(*requests)
		if err := c.Recall(context.Background(), tc.action, tc.ref, []byte(tc.target)); !errors.Is(err, connector.ErrRecallCannot) {
			t.Errorf("%s %s %s: %v", tc.action, tc.ref, tc.target, err)
		}
		if len(*requests) != before {
			t.Errorf("invalid recall sent a request: %v", (*requests)[before:])
		}
	}
}

func TestRecallClassifiesFailureAndProbes404(t *testing.T) {
	target := []byte(`{"ref":"example-org/example-repo#12"}`)
	for _, tc := range []struct {
		name       string
		status     int
		comment    int
		issue      int
		want       error
		wantDelete bool
	}{
		{name: "server failure is unknown", status: 500, want: connector.ErrRecallUnknown, wantDelete: true},
		{name: "unauthorized is unavailable", status: 401, want: connector.ErrRecallUnavailable, wantDelete: true},
		{name: "comment still exists is refused", status: 404, comment: 200, wantDelete: true},
		{name: "missing comment and readable issue is done", status: 404, comment: 404, issue: 200, wantDelete: true},
		{name: "deleted issue confirms gone", status: 404, comment: 404, issue: 410, wantDelete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, requests := recallTestConnector(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete:
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"message":"test"}`))
				case r.URL.Path == "/repos/example-org/example-repo/issues/comments/9001":
					w.WriteHeader(tc.comment)
					_, _ = w.Write([]byte(`{}`))
				case r.URL.Path == "/repos/example-org/example-repo/issues/12":
					w.WriteHeader(tc.issue)
					_, _ = w.Write([]byte(`{}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})
			err := c.Recall(context.Background(), "github_comment", "9001", target)
			switch {
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("got %v, want %v", err, tc.want)
			case tc.want == nil && tc.name == "comment still exists is refused" && err == nil:
				t.Fatal("a visible comment that could not be deleted was reported gone")
			case tc.want == nil && tc.name != "comment still exists is refused" && err != nil:
				t.Fatal(err)
			}
			if len(*requests) == 0 || (*requests)[0] != "DELETE /repos/example-org/example-repo/issues/comments/9001" {
				t.Fatalf("requests %v", *requests)
			}
		})
	}
}
