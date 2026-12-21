package gitops

// Rapid property tests for the moved Git orchestration's pure invariants. They exercise the review header/hunk
// parsing, the PR-ownership URL identity gate and the bounded place cache's read deduplication. There is no
// time.Sleep: cache tests wait on the entries' completion channels.

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

// HunkStart names the line a side begins on: a zero-count side ("-a,0") starts one line after the header's start,
// every other side starts on the named line. The arithmetic must hold for every generated start/count.
func TestRapidHunkStartSideArithmetic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := rapid.IntRange(0, 1<<20).Draw(t, "start")
		if rapid.Bool().Draw(t, "zeroCount") {
			if got := HunkStart(strconv.Itoa(start), "0"); got != start+1 {
				t.Fatalf("zero-count side start = %d, want %d", got, start+1)
			}
			return
		}
		count := rapid.IntRange(1, 1<<20).Draw(t, "count")
		if got := HunkStart(strconv.Itoa(start), strconv.Itoa(count)); got != start {
			t.Fatalf("side start = %d, want header start %d", got, start)
		}
	})
}

// HeaderNames recognizes both the raw new-side suffix and the quoted suffix Git writes for odd paths. GitQuote must
// make the quoted form match for every generated path, including quotes, backslashes and control bytes.
func TestRapidHeaderNamesAndQuoteRoundTrip(t *testing.T) {
	pattern := `[A-Za-z0-9 ._:/"\-\\\t\n\x01é]{1,40}`
	rapid.Check(t, func(t *rapid.T) {
		path := rapid.StringMatching(pattern).Draw(t, "path")
		rawLine := "diff --git a/" + path + " b/" + path
		if !HeaderNames(rawLine, path) {
			t.Fatalf("raw suffix not recognized for %q", path)
		}
		quotedLine := `diff --git a/x "b/` + GitQuote(path) + `"`
		if !HeaderNames(quotedLine, path) {
			t.Fatalf("quoted suffix not recognized for %q (quoted %q)", path, GitQuote(path))
		}
	})
}

// parseGitPROwnershipURL is the identity gate for an explicitly named review: only a github pull_request link is
// accepted and it carries the provider/kind the ownership flow relies on; bare tokens are rejected.
func TestRapidOwnershipURLIdentity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		owner := rapid.StringMatching(`[a-z][a-z0-9-]{0,12}`).Draw(t, "owner")
		repo := rapid.StringMatching(`[a-z][a-z0-9-]{0,12}`).Draw(t, "repo")
		number := rapid.IntRange(1, 99999).Draw(t, "number")
		raw := fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, number)
		id, link, err := parseGitPROwnershipURL(raw)
		if err != nil {
			t.Fatalf("well-formed PR URL rejected: %v", err)
		}
		if id.Provider != "github" || link.Kind != "pull_request" {
			t.Fatalf("identity = %+v link = %+v", id, link)
		}
		if !strings.HasSuffix(link.CanonicalURL, fmt.Sprintf("/pull/%d", number)) {
			t.Fatalf("canonical URL %q does not name pull %d", link.CanonicalURL, number)
		}

		bare := rapid.StringMatching(`[a-z0-9]{1,24}`).Draw(t, "bare")
		if _, _, err := parseGitPROwnershipURL(bare); err == nil {
			t.Fatalf("bare token %q accepted as a PR URL", bare)
		}
	})
}

// The cache reads each distinct key once while its fresh entry lives, and never keeps more entries than distinct
// keys in a small repeated-key sequence. Waiting on the completion channel (not sleeping) makes the goroutine result
// deterministic.
func TestRapidPlaceCacheDeduplicatesReads(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seqLen := rapid.IntRange(1, 40).Draw(t, "seqLen")
		var calls atomic.Int32
		c := newGitPlaceCache(func(cwd string) gitPlace {
			calls.Add(1)
			return gitPlace{root: cwd, worktree: cwd, branch: "main"}
		})
		distinct := map[string]bool{}
		for i := range seqLen {
			key := fmt.Sprintf("/repo/%d", i%5) // only five distinct keys, heavily repeated
			distinct[key] = true
			c.lookup(key)
			c.mu.Lock()
			pending := c.entries[key].pending
			c.mu.Unlock()
			if pending != nil {
				<-pending
			}
		}
		if got := len(c.entries); got != len(distinct) {
			t.Fatalf("entries = %d, want %d distinct", got, len(distinct))
		}
		if got := calls.Load(); got != int32(len(distinct)) {
			t.Fatalf("reader calls = %d, want %d (fresh entries must not re-read)", got, len(distinct))
		}
	})
}
