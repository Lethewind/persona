package views

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTimelineProbePG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("needs isolated Postgres")
	}
	ctx := t.Context()
	check := func(t *testing.T, e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	d, err := db.Open(ctx, url, db.ManagerSet)
	check(t, err)
	defer d.Close()
	prefix := randomHex(8) + "-"
	for _, tc := range []string{"identical", "content", "prev", "prompt", "model", "machine", "session", "history", "logical_rotation", "logical_prev", "logical_model", "logical_same", "logical_unknown", "logical_rewind"} {
		t.Run(tc, func(t *testing.T) {
			h := newTimelineCacheHost(3)
			h.Host = newComponent(t, newFakeHub().withMachine(), d).host
			job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + tc)}
			if tc == "logical_unknown" {
				h.fp = ""
			}
			if tc == "logical_same" {
				job.backfill = true
			}
			logical := strings.HasPrefix(tc, "logical_")
			if logical {
				h.history = "logical:source"
				check(t, d.AdoptConversation(ctx, "m", string(job.session), prefix+"seg-"+tc, "codex", h.history))
			}
			run := func() {
				New(h).executeTimelineImportanceJob(ctx, job)
				rows, e := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
				check(t, e)
				r, ok := rows["u2#0"]
				if !ok || r.ModelFP != h.fp || r.PromptVersion != TimelineImportancePromptVer || r.History != h.history || r.MachineID != job.machine || r.SessionID != job.session {
					t.Errorf("stale or missing row: %+v", r)
				}
			}
			run()
			if h.calls != 1 {
				t.Fatalf("first call count=%d", h.calls)
			}
			h.calls = 0
			want := 1
			switch tc {
			case "identical", "logical_same":
				want = 0
			case "content":
				h.items[5].Text = "changed"
			case "prev", "logical_prev":
				h.items[3].Text = "changed"
			case "prompt":
				rows, e := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
				check(t, e)
				r := rows["u2#0"]
				r.PromptVersion--
				check(t, d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{r}))
			case "model", "logical_model":
				h.fp = "fp-2"
			case "machine":
				job.machine = "m2"
			case "session":
				job.session = wireids.SessionID(prefix + "other")
			case "history":
				h.history = "h2"
			}
			if logical && tc != "logical_same" && tc != "logical_unknown" {
				check(t, d.ObserveConversationSource(ctx, "m", string(job.session), "new-generation"))
				conv, e := d.LogicalConversation(ctx, "m", string(job.session))
				check(t, e)
				if conv == nil || conv.History == h.history {
					t.Fatal("history did not rotate")
				}
				h.history = conv.History
				if tc == "logical_rewind" {
					// A cached summary changes the actual prompt even with unchanged transcript text.
					prior := db.TimelineTurnJudgment{MachineID: job.machine, SessionID: job.session, History: h.history, ItemID: "u1#0", Seq: 3, ContentHash: "other", PromptVersion: TimelineImportancePromptVer, ModelFP: h.fp, Marks: []string{"decision"}, Reason: "different summary"}
					check(t, d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{prior}))
				}
			}
			run()
			t.Logf("second judge calls=%d", h.calls)
			if h.calls != want {
				t.Errorf("want %d", want)
			}
		})
	}
}

func TestTimelineInjectedJudgePG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("needs isolated Postgres")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	h := newTimelineCacheHost(3)
	h.Host = newComponent(t, newFakeHub().withMachine(), d).host
	c := New(h)
	job := timelineImportanceJob{machine: "m", session: wireids.SessionID(randomHex(8))}
	run := func() { c.executeTimelineImportanceJob(t.Context(), job) }
	c.SetTimelineImportanceChat(h)
	run()
	run()
	if h.calls != 1 {
		t.Fatalf("same injected judge: got %d calls, want 1", h.calls)
	}
	other := newTimelineCacheHost(3)
	c.SetTimelineImportanceChat(other)
	run()
	run()
	if other.calls != 1 {
		t.Fatalf("replacement judge: got %d calls, want 1", other.calls)
	}
	c.SetTimelineImportanceChat(nil)
	h.fp = ""
	run()
	run()
	if h.calls != 3 {
		t.Fatalf("unknown purpose model must miss twice, total calls = %d", h.calls)
	}
}
