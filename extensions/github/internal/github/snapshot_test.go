package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

type snapshotTransport func(http.ResponseWriter, *http.Request)

func (serve snapshotTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	serve(w, r)
	return w.Result(), nil
}

func TestSnapshotAcrossCheckPages(t *testing.T) {
	const pull = "/repos/example/repo/pulls/12"
	const commit = "/repos/example/repo/commits/" + manySHA
	const runs = commit + "/check-runs"
	const statuses = commit + "/status"
	const head = `{"head":{"sha":"` + manySHA + `"}}`

	// Only the second pages reveal that the checks have not all passed.
	var runPage, statusPage []string
	for i := 1; i <= 100; i++ {
		runPage = append(runPage, fmt.Sprintf(`{"id":%d,"name":"job-%d","status":"completed","conclusion":"success"}`, i, i))
		statusPage = append(statusPage, fmt.Sprintf(`{"context":"build-%d","state":"success"}`, i))
	}
	steps := []struct{ path, page, body string }{
		{pull, "", head},
		{runs, "1", `{"total_count":101,"check_runs":[` + strings.Join(runPage, ",") + `]}`},
		{runs, "2", `{"total_count":101,"check_runs":[{"id":101,"name":"lint","status":"completed","conclusion":"failure"}]}`},
		{statuses, "1", `{"total_count":102,"statuses":[` + strings.Join(statusPage, ",") + `]}`},
		{statuses, "2", `{"total_count":102,"statuses":[{"context":"deploy","state":"failure"},{"context":"preview","state":"pending"}]}`},
		{pull, "", head},
	}
	for _, tc := range []struct {
		name, failPath string
		code           int
	}{
		{"complete", "", 0},
		{"runs forbidden", runs, http.StatusForbidden},
		{"runs unavailable", runs, http.StatusServiceUnavailable},
		{"statuses forbidden", statuses, http.StatusForbidden},
		{"statuses unavailable", statuses, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(Config{}, "", nil)
			c.token = oldToken
			next := 0
			failed := false
			c.client.Transport = snapshotTransport(func(w http.ResponseWriter, r *http.Request) {
				if failed || next == len(steps) {
					t.Fatalf("unexpected request %s", r.URL)
				}
				step := steps[next]
				next++
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != step.path || q.Get("page") != step.page ||
					(step.page != "" && q.Get("per_page") != "100") {
					t.Fatalf("got %s %s, want GET %s page %q", r.Method, r.URL, step.path, step.page)
				}
				if step.path == tc.failPath && step.page == "2" {
					failed = true
					w.WriteHeader(tc.code)
					return
				}
				_, _ = w.Write([]byte(step.body))
			})

			raw, err := c.Snapshot(t.Context(), json.RawMessage(snapshotArgs))
			if tc.code != 0 {
				if !failed || raw != nil || err == nil || !strings.Contains(err.Error(), strconv.Itoa(tc.code)) {
					t.Fatalf("got %d snapshot bytes and %v, want no snapshot and HTTP %d", len(raw), err, tc.code)
				}
				return
			}
			if err != nil || next != len(steps) {
				t.Fatalf("snapshot after %d of %d requests: %v", next, len(steps), err)
			}
			var got ghwire.SnapshotV1
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Version != 1 || got.Host != "github.com" || got.Repo != "example/repo" || got.Number != 12 ||
				!got.Complete || got.Head != manySHA || got.HeadAfter != manySHA {
				t.Fatalf("v%d %s/%s#%d complete=%t heads=%q, %q", got.Version, got.Host, got.Repo, got.Number, got.Complete, got.Head, got.HeadAfter)
			}
			if len(got.CheckRuns) != 101 || len(got.Statuses) != 102 {
				t.Fatalf("got %d runs and %d statuses, want 101 and 102", len(got.CheckRuns), len(got.Statuses))
			}
			wantRun := ghwire.SnapshotRun{ID: 101, Name: "lint", Status: ghwire.CheckCompleted, Conclusion: "failure"}
			if got.CheckRuns[100] != wantRun {
				t.Errorf("last run = %+v, want %+v", got.CheckRuns[100], wantRun)
			}
			wantStatuses := []ghwire.SnapshotStatus{
				{Context: "deploy", State: ghwire.CommitFailure},
				{Context: "preview", State: ghwire.CommitPending},
			}
			if !slices.Equal(got.Statuses[100:], wantStatuses) {
				t.Errorf("last statuses = %+v, want %+v", got.Statuses[100:], wantStatuses)
			}
		})
	}
}

func TestSnapshotRejectsAHeadThatMovedDuringTheRead(t *testing.T) {
	var prReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example-org/example-repo/pulls/12":
			head := "abc123"
			if prReads.Add(1) > 1 {
				head = "def456"
			}
			_, _ = w.Write([]byte(`{"head":{"sha":"` + head + `"}}`))
		case "/repos/example-org/example-repo/commits/abc123/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case "/repos/example-org/example-repo/commits/abc123/status":
			_, _ = w.Write([]byte(`{"total_count":0,"statuses":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{}, "", nil)
	c.api = srv.URL
	c.token = oldToken
	_, err := c.Snapshot(context.Background(), json.RawMessage(`{"repo":"example-org/example-repo","number":12}`))
	if err == nil || !strings.Contains(err.Error(), "head changed") {
		t.Fatalf("moved PR head produced %v", err)
	}
}

func TestSnapshotPagesRejectMissingAndDuplicateChecks(t *testing.T) {
	total := 0
	missing := func(_ string, out any) error {
		p := out.(*snapshotPage)
		p.Total = &total
		return nil
	}
	_, err := snapshotPages(missing, "checks", func(p snapshotPage) []ghwire.SnapshotRun { return p.Runs },
		func(run ghwire.SnapshotRun) int64 { return run.ID })
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("a missing check_runs array was accepted: %v", err)
	}

	duplicateTotal := 2
	page := 0
	duplicate := func(_ string, out any) error {
		page++
		p := out.(*snapshotPage)
		p.Total = &duplicateTotal
		p.Runs = []ghwire.SnapshotRun{{ID: 7}}
		return nil
	}
	_, err = snapshotPages(duplicate, "checks", func(p snapshotPage) []ghwire.SnapshotRun { return p.Runs },
		func(run ghwire.SnapshotRun) int64 { return run.ID })
	if err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("a duplicate check id was accepted: %v", err)
	}
}
