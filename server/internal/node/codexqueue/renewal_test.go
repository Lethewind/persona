package codexqueue_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

func TestQuietQueueRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.RememberRevision("s", []string{"old"}, "r1", time.Now())
		release := make(chan struct{})
		calls := 0
		list := func() ([]string, []string, string, error) {
			calls++
			<-release
			return []string{"new"}, nil, "r2", nil
		}
		check := func() {
			t.Helper()
			got, rev, _ := q.Project("s", cacheTTL, false, list, nil)
			if !slices.Equal(got, []string{"old"}) || rev != "r1" {
				t.Fatalf("lost displayed queue: %v %q", got, rev)
			}
			got[0] = "mutated copy"
		}
		check()
		if q.ActiveRefreshDone("s") != nil {
			t.Fatal("fresh read scheduled an RPC")
		}
		time.Sleep(cacheTTL - codexqueue.ListTimeout) // sleep-ok: advance synctest to the renewal threshold
		check()
		if q.ActiveRefreshDone("s") == nil {
			t.Fatal("missing prefetch")
		}
		time.Sleep(codexqueue.ListTimeout + time.Second) // sleep-ok: advance synctest into the display grace period
		for range 50 {
			check()
		}
		if _, fresh := q.Cached("s", time.Now(), cacheTTL); fresh {
			t.Fatal("display extended write freshness")
		}
		close(release)
		synctest.Wait()
		got, rev, fresh := q.CachedRevision("s", time.Now(), cacheTTL)
		if calls != 1 || !fresh || !slices.Equal(got, []string{"new"}) || rev != "r2" {
			t.Fatalf("calls=%d fresh=%t queue=%v revision=%q", calls, fresh, got, rev)
		}
	})
}

func TestQuietQueueStopsRenewing(t *testing.T) {
	for _, outcome := range []string{"empty", "failed", "too late", "forgotten", "appended", "edited"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var q codexqueue.WireCache[string]
				q.Remember("s", []string{"old"}, time.Now().Add(-cacheTTL-time.Second))
				release := make(chan struct{})
				list := func() ([]string, []string, string, error) {
					<-release
					switch outcome {
					case "empty":
						return nil, nil, "", nil
					case "failed":
						return nil, nil, "", context.DeadlineExceeded
					}
					return []string{"obsolete"}, nil, "obsolete", nil
				}
				var published, authoritative bool
				q.Project("s", cacheTTL, false, list, func(_ []string, ok bool) { published, authoritative = true, ok })
				if outcome == "edited" || outcome == "forgotten" {
					q.RefreshRevision("s", "old owner", func(string, string) ([]string, []string, string, error) {
						t.Error("repoll survived a newer write")
						return list()
					}, nil)
				}
				wantFresh, wantPublish := false, false
				var want []string
				switch outcome {
				case "empty":
					wantFresh, wantPublish = true, true
				case "failed":
					wantPublish = true
				case "too late":
					wantPublish = true
					time.Sleep(codexqueue.ListTimeout) // sleep-ok: advance synctest beyond the display deadline
					if got, _, _ := q.Project("s", cacheTTL, false, list, nil); len(got) != 0 {
						t.Fatalf("past hard expiry: %v", got)
					}
				case "forgotten":
					q.Forget("s")
				case "appended":
					want, wantFresh = []string{"added"}, true
					q.Append("s", "added", time.Now(), cacheTTL)
				case "edited":
					want, wantFresh = []string{"edited"}, true
					q.Remember("s", want, time.Now())
				}
				close(release)
				synctest.Wait()
				got, rev, fresh := q.Displayed("s", cacheTTL)
				if fresh != wantFresh || !slices.Equal(got, want) || rev != "" || published != wantPublish || authoritative != (outcome == "empty") {
					t.Fatalf("fresh=%t texts=%v revision=%q published=%t authoritative=%t", fresh, got, rev, published, authoritative)
				}
			})
		})
	}
}

func TestQuietQueueRejectsStaleEntries(t *testing.T) {
	var q codexqueue.WireCache[string]
	q.Remember("empty", nil, time.Now().Add(-cacheTTL))
	q.Remember("old", []string{"old"}, time.Now().Add(-cacheTTL-codexqueue.ListTimeout-time.Second))
	q.Remember("future", []string{"future"}, time.Now().Add(time.Hour))
	for _, id := range []string{"missing", "empty", "old", "future"} {
		got, rev, _ := q.Project(id, cacheTTL, false, func() ([]string, []string, string, error) {
			t.Errorf("unexpected refresh of %s", id)
			return nil, nil, "", nil
		}, nil)
		if len(got) > 0 || rev != "" || q.ActiveRefreshDone(id) != nil {
			t.Fatalf("revived %q", id)
		}
	}
}

func TestQueueNotificationSupersedesRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.Remember("s", []string{"old"}, time.Now().Add(-cacheTTL))
		release := make(chan struct{})
		q.Project("s", cacheTTL, false, func() ([]string, []string, string, error) {
			<-release
			return []string{"stale"}, nil, "", nil
		}, func([]string, bool) { t.Error("published stale renewal") })
		var reads, commits []string
		for _, owner := range []string{"superseded", "active"} {
			q.RefreshRevision("s", owner, func(string, string) ([]string, []string, string, error) {
				reads = append(reads, owner)
				return []string{owner}, nil, "latest", nil
			}, func(string, []string, bool) { commits = append(commits, owner) })
		}
		close(release)
		synctest.Wait()
		want := []string{"active"}
		got, rev, _ := q.CachedRevision("s", time.Now(), cacheTTL)
		if !slices.Equal(reads, want) || !slices.Equal(commits, want) || !slices.Equal(got, want) || rev != "latest" {
			t.Fatalf("reads=%v commits=%v queue=%v revision=%q", reads, commits, got, rev)
		}
	})
}

func TestQueueUnverifiedRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.RememberRevision("s", []string{"a"}, "r1", time.Now())
		reads := 0
		read := func() ([]string, []string, string, error) {
			reads++
			switch reads {
			case 1:
				return nil, nil, "", context.DeadlineExceeded
			case 2:
				return []string{"a"}, nil, "r1", nil
			default:
				return nil, nil, "", nil
			}
		}
		check := func(unknown bool, want string) {
			t.Helper()
			texts, rev, unverified := q.Project("s", cacheTTL, false, read, nil)
			if unverified != unknown || rev != want || (len(texts) > 0) != (want != "") {
				t.Fatalf("queue=%v rev=%q unverified=%v", texts, rev, unverified)
			}
		}
		time.Sleep(cacheTTL) // sleep-ok: synctest reaches the renewal window
		check(false, "r1")
		synctest.Wait()
		check(true, "")
		time.Sleep(35 * time.Second) // sleep-ok: cross the minute without another list pass
		check(true, "")
		synctest.Wait()
		check(false, "r1")
		time.Sleep(cacheTTL) // sleep-ok: verify an authoritative drain
		check(false, "r1")
		synctest.Wait()
		check(false, "")
		if reads != 3 {
			t.Fatal(reads)
		}
	})
}

func TestQueueBoundedRetryAndRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.Remember("s", []string{"a"}, time.Now().Add(-cacheTTL))
		reads := 0
		for range 100 {
			q.Project("s", cacheTTL, false, func() ([]string, []string, string, error) {
				reads++
				return nil, nil, "", context.DeadlineExceeded
			}, nil)
			synctest.Wait()
			time.Sleep(time.Second) // sleep-ok: synctest advances through the retry budget
		}
		if reads != 4 {
			t.Fatal(reads)
		}
		q.Retire()
		if _, _, unknown := q.Project("s", cacheTTL, false, nil, nil); unknown {
			t.Fatal("retired retry")
		}
	})
}

func TestQueueNotificationSurvivesPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.Remember("s", []string{"old"}, time.Now().Add(-cacheTTL))
		release := make(chan struct{})
		q.Project("s", cacheTTL, false, func() ([]string, []string, string, error) {
			<-release
			panic("reader")
		}, func([]string, bool) { t.Error("obsolete publication") })
		synctest.Wait()
		published := 0
		q.Refresh("s", "owner", func(string, string) ([]string, []string, error) {
			return []string{"new"}, nil, nil
		}, func(string, []string) { published++ })
		close(release)
		synctest.Wait()
		got, ok := q.Cached("s", time.Now(), cacheTTL)
		if !ok || !slices.Equal(got, []string{"new"}) || published != 1 {
			t.Fatal(got, published)
		}
	})
}

func TestQueueRetiredBetweenReadAndCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var old, next codexqueue.WireCache[string]
		old.Remember("s", []string{"a"}, time.Now().Add(-cacheTTL))
		release := make(chan struct{})
		read := func() ([]string, []string, string, error) {
			<-release
			return []string{"a"}, nil, "a", nil
		}
		old.Project("s", cacheTTL, false, read, func([]string, bool) { t.Error("old owner published") })
		synctest.Wait()
		old.Retire()
		next.Remember("s", []string{"b"}, time.Now())
		close(release)
		synctest.Wait()
		old.Refresh("s", "old", func(string, string) ([]string, []string, error) { t.Error("late list"); return nil, nil, nil }, nil)
		old.Append("s", "late", time.Now(), cacheTTL)
		if got, ok := old.Cached("s", time.Now(), cacheTTL); ok {
			t.Fatal(got)
		}
		if got, ok := next.Cached("s", time.Now(), cacheTTL); !ok || !slices.Equal(got, []string{"b"}) {
			t.Fatal(got)
		}
	})
}

func TestQuietQueueTwentyMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		q.RememberRevision("s", []string{"waiting"}, "id", time.Now())
		reads := 0
		list := func() ([]string, []string, string, error) {
			reads++
			time.Sleep(100 * time.Millisecond) // sleep-ok: synctest simulates wire latency
			return []string{"waiting"}, nil, "id", nil
		}
		for second := 0; second <= 20*60; second++ {
			got, rev, unknown := q.Project("s", cacheTTL, false, list, nil)
			if unknown || rev != "id" || !slices.Equal(got, []string{"waiting"}) {
				t.Fatalf("second %d: %v %q unknown=%t", second, got, rev, unknown)
			}
			time.Sleep(time.Second) // sleep-ok: periodic listing in virtual time
		}
		if reads != 52 {
			t.Fatalf("unexpected list count %d", reads)
		}
	})
}

func TestQueueNativeHintRequiresWireIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q codexqueue.WireCache[string]
		calls := 0
		list := func() ([]string, []string, string, error) {
			calls++
			return nil, nil, "", nil
		}
		if got, rev, unknown := q.Project("s", cacheTTL, true, list, nil); !unknown || got != nil || rev != "" {
			t.Fatal("native hint authorized a send")
		}
		synctest.Wait()
		if got, _, unknown := q.Project("s", cacheTTL, true, list, nil); unknown || got == nil || len(got) != 0 || calls != 1 {
			t.Fatal("verified drain lost to a stale native row")
		}
	})
}

func TestQueueAppendPreservesCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name         string
		known, stale bool
	}{
		{"cold", false, false},
		{"expired", true, true},
		{"fresh", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var q codexqueue.WireCache[string]
			now := time.Now()
			if tc.known {
				at := now
				if tc.stale {
					at = now.Add(-cacheTTL - time.Second)
				}
				q.RememberRevision("s", []string{"A"}, "old", at)
			}
			q.Append("s", "B", now, cacheTTL)
			q.Append("s", "C", now, cacheTTL)
			want := []string{"B", "C"}
			partial := !tc.known || tc.stale
			if !partial {
				want = []string{"A", "B", "C"}
			}
			texts, revision, unknown := q.Project("s", cacheTTL, false, nil, nil)
			if !slices.Equal(texts, want) || revision != "" || unknown != partial {
				t.Fatalf("texts=%q revision=%q unknown=%v", texts, revision, unknown)
			}
			q.RememberRevision("s", []string{"A", "B", "C"}, "all", time.Now())
			texts, revision, unknown = q.Project("s", cacheTTL, false, nil, nil)
			if !slices.Equal(texts, []string{"A", "B", "C"}) || revision != "all" || unknown {
				t.Fatalf("after verification: %q %q %v", texts, revision, unknown)
			}
		})
	}
}
