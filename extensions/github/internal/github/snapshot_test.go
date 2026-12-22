package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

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
