package kbhistory

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestSupervisedJobsHistoryBlocks(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		block, state, want string
		stop               bool
	}{
		{"not_approved", "resting", "waiting_confirmation", false}, {"widened", "idle", "waiting_confirmation", false},
		{"no_plan", "idle", "unknown", false}, {"needs_search_index", "error", "unknown", false},
		{"plan_unreadable", "", "failed", false}, {"selection_unavailable", "", "failed", false},
		{"done", "running", "running", false}, {"done", "quiet", "resting", false},
		{"done", "retry_wait", "resting", false}, {"done", "resting", "resting", false},
		{"done", "paused", "resting", false}, {"done", "stopped", "paused", false},
		{"done", "done", "paused", true}, {"done", "idle", "completed", false}, {"deferred", "", "resting", false}, {"error", "running", "failed", false},
		{"", "quiet", "resting", false}, {"", "retry_wait", "resting", false}, {"", "resting", "resting", false},
		{"", "paused", "resting", false}, {"", "stopped", "paused", false}, {"", "running", "paused", true},
		{"", "running", "running", false}, {"", "idle", "unknown", false}, {"", "error", "failed", false},
	} {
		j := jobSnapshot(c.block, sourceStatus{State: c.state, Until: now.Add(time.Hour)}, c.stop, now, now)
		if string(j.State) != c.want || c.want == "resting" && j.ResumeAt == nil {
			t.Errorf("%+v: %+v", c, j)
		}
	}
}

func TestSupervisedJobsPlanChangedBeforeRun(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{chats: []history.HistoryChat{{ID: "g", Kind: "group"}}})
	ht.plan(true, nil)
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.State = "resting"; st.Until = time.Now().Add(time.Hour) })
	ht.selection(func(s *testSelection) { r := s.Messages.Rules["group"]; r.On = true; s.Messages.Rules["group"] = r })
	check := func(reason string) {
		jobs := ht.driver.JobSnapshots(t.Context())
		if len(jobs) != 1 || jobs[0].State != "waiting_confirmation" || jobs[0].ReasonCode != reason {
			t.Fatalf("%s: %+v", reason, jobs)
		}
	}
	check("widened")
	ht.run()
	check("not_approved")
	// Older drivers leave the previous rest window in place on revocation.
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.State = "resting"; st.Until = time.Now().Add(time.Hour) })
	check("not_approved")
}

func TestSupervisedJobsListedChatsFinishBeforeAnchors(t *testing.T) {
	ht := newHistoryTest(t, directChat(2))
	ht.plan(true, nil)
	ht.run()
	if st := ht.state("a"); !st.Finished() {
		t.Fatal("listed chat not finished", st)
	}
	check := func(want string) string {
		t.Helper()
		jobs := ht.driver.JobSnapshots(t.Context())
		if len(jobs) != 1 || string(jobs[0].State) != want {
			t.Fatalf("want %s, got %+v", want, jobs)
		}
		return jobs[0].Cursor
	}
	check("completed")
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.State = "running"; st.Calls = 31 })
	first := check("running")
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.Calls++ })
	if next := check("running"); next == first || !strings.HasPrefix(next, "calls=32,read=") {
		t.Fatalf("anchor progress %s -> %s", first, next)
	}
	changeStatus(ht.data, testSource, func(st *sourceStatus) { st.State = "idle" })
	save := func(done bool, chat string) {
		t.Helper()
		c := &historyAnchorsCache{Source: testSource, Done: done, Anchors: []history.HistoryAnchor{{Chat: chat, Position: "42"}}}
		if err := saveHistoryAnchors(ht.data, testSource, c, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	save(false, "a")
	check("unknown")
	save(true, "unlisted")
	check("unknown")
	save(true, "a")
	check("completed")
}

func TestSupervisedJobsStaleAnchorsDoNotBlockWholeOnlySelection(t *testing.T) {
	src := directChat(2)
	src.info.HistoryAnchors = true
	ht := newHistoryTest(t, src)
	ht.selection(func(s *testSelection) {
		s.Messages.Rules["mine"] = testMessageRule{On: false}
		s.Messages.Rules["mentions"] = testMessageRule{On: false}
	})
	ht.plan(true, nil)
	ht.run()
	if st := ht.state("a"); !st.Finished() {
		t.Fatal("listed chat not finished", st)
	}
	for _, tc := range []struct {
		name string
		done bool
		chat string
	}{
		{"incomplete stale anchors", false, "a"},
		{"stale unlisted anchor", true, "unlisted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &historyAnchorsCache{Source: testSource, Done: tc.done, Anchors: []history.HistoryAnchor{{Chat: tc.chat, Position: "42"}}}
			if err := saveHistoryAnchors(ht.data, testSource, c, time.Now()); err != nil {
				t.Fatal(err)
			}
			// Re-running the driver confirms completion() itself considers the source done.
			ht.run()
			jobs := ht.driver.JobSnapshots(t.Context())
			if len(jobs) != 1 || string(jobs[0].State) != "completed" {
				t.Fatalf("want completed for whole-only selection with %s, got %+v", tc.name, jobs)
			}
		})
	}
}
