package views

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Observe the final request at the model boundary, including the real JSON prev.
type prevRecorder struct {
	*timelineCacheHost
	requests []string
}

func (h *prevRecorder) TimelineImportancePurposeModel() *ai.Client {
	return ai.NewRun(ai.Config{}, func(ctx context.Context, r ai.Request) (ai.Reply, error) {
		h.requests = append(h.requests, r.Messages[0].Content)
		return h.Chat(ctx, r)
	})
}

func TestTimelineSameHistoryPG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	prefix := randomHex(8) + "-"
	adopt := func(t *testing.T, h *prevRecorder, job timelineImportanceJob) {
		t.Helper()
		h.history = "logical:source"
		if err := d.AdoptConversation(ctx, string(job.machine), string(job.session), "seg-"+string(job.session), "codex", h.history); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"single", "limited"} {
		for _, change := range []string{"mark", "reason", "stale_prompt", "stale_model", "edited_source", "unchanged"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				host := newTimelineCacheHost(2)
				h := &prevRecorder{timelineCacheHost: host}
				h.Host = newComponent(t, newFakeHub().withMachine(), d).host
				job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + mode + "-" + change)}
				adopt(t, h, job)
				read := func(id proto.UserInputItemID) db.TimelineTurnJudgment {
					rows, e := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
					if e != nil {
						t.Fatal(e)
					}
					row, ok := rows[id]
					if !ok {
						t.Fatal("missing", id)
					}
					return row
				}
				put := func(row db.TimelineTurnJudgment) {
					if e := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{row}); e != nil {
						t.Fatal(e)
					}
				}
				run := func(stage, want string) {
					t.Helper()
					h.requests = nil
					New(h).executeTimelineImportanceJob(ctx, job)
					t.Logf("%s calls=%d requests=%v", stage, len(h.requests), h.requests)
					if want == "" {
						if len(h.requests) != 0 {
							t.Errorf("%s wanted hit", stage)
						}
						return
					}
					if len(h.requests) != 1 {
						t.Errorf("%s wanted one call with prev=%q", stage, want)
						return
					}
					var input struct {
						Prev  []string
						Turns []timelineBatchTurnInput
					}
					if e := json.Unmarshal([]byte(h.requests[0]), &input); e != nil {
						t.Fatal(e)
					}
					if job.backfill {
						if len(input.Turns) != 1 || input.Turns[0].Turn != "u1#0" {
							t.Fatal("escaped missing set")
						}
						input.Prev = input.Turns[0].Prev
					}
					if !slices.Equal(input.Prev, []string{"U: question | A: " + want}) {
						t.Errorf("%s got prev=%q want %q", stage, input.Prev, want)
					}
				}
				all := h.items
				h.items = all[:2]
				New(h).executeTimelineImportanceJob(ctx, job)
				prior := read("u0#0")
				original := prior
				h.items = all
				if mode == "limited" {
					job.backfill = true
					job.missingIDs = []proto.UserInputItemID{"u1#0"}
				}
				run("before", "[decision] chosen")
				run("repeat", "")
				target := read("u1#0")
				want := "answer"
				switch change {
				case "mark":
					prior.Marks = []string{"conclusion"}
					want = "[conclusion] chosen"
				case "reason":
					prior.Reason = "replacement"
					want = "[decision] replacement"
				case "stale_prompt":
					prior.PromptVersion--
				case "stale_model":
					prior.ModelFP = "previous"
				case "edited_source":
					h.items[1].Text = "edited"
					want = "edited"
				case "unchanged":
					want = ""
				}
				put(prior)
				run("after", want)
				run("stable", "")
				if want != "" {
					// Independently force the same target to miss, without changing its source or prior.
					target.PromptVersion--
					put(target)
					run("forced-control", want)
					run("stable-control", "")
					if change == "stale_prompt" || change == "stale_model" {
						put(original)
						run("restored", "[decision] chosen")
						run("restored-repeat", "")
					}
				}
			})
		}
	}
	for _, mode := range []string{"cold", "mixed", "mixed-evens", "repair"} {
		t.Run(mode, func(t *testing.T) {
			host := newTimelineCacheHost(17)
			h := &prevRecorder{timelineCacheHost: host}
			h.Host = newComponent(t, newFakeHub().withMachine(), d).host
			job := timelineImportanceJob{machine: "m", session: wireids.SessionID(prefix + "batch-" + mode), backfill: true}
			adopt(t, h, job)
			run := func(stage string, ids []proto.UserInputItemID, want []proto.UserInputItemID) {
				t.Helper()
				job.missingIDs = ids
				h.requests = nil
				New(h).executeTimelineImportanceJob(ctx, job)
				var got []proto.UserInputItemID
				for _, raw := range h.requests {
					var in TimelineBatchInput
					if e := json.Unmarshal([]byte(raw), &in); e != nil {
						t.Fatal(e)
					}
					for _, v := range in.Turns {
						got = append(got, v.Turn)
					}
				}
				t.Logf("%s calls=%d ids=%v", stage, len(h.requests), got)
				if !slices.Equal(got, want) || len(h.requests) != (len(want)+7)/8 {
					t.Errorf("%s want ids=%v", stage, want)
				}
			}
			var all, hits, miss []proto.UserInputItemID
			for i := 0; i < 17; i++ {
				id := proto.UserInputItemID(fmt.Sprintf("u%d#0", i))
				all = append(all, id)
				if mode == "mixed" && i%2 == 1 || mode == "mixed-evens" && i%2 == 0 {
					hits = append(hits, id)
				} else {
					miss = append(miss, id)
				}
			}
			if len(hits) > 0 {
				run("seed", hits, hits)
			}
			run("fill", nil, miss)
			if mode == "cold" {
				// A bounded single read must agree with the previous full backfill.
				job.backfill = false
				h.requests = nil
				New(h).executeTimelineImportanceJob(ctx, job)
				if len(h.requests) != 0 {
					t.Errorf("single rejudged a stable backfill: %v", h.requests)
				}
				job.backfill = true
			}
			if mode != "cold" {
				// Change a summary that was present when both successors were judged.
				source := 7
				if mode == "mixed-evens" {
					source = 6
				}
				rows, e := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
				if e != nil {
					t.Fatal(e)
				}
				r := rows[all[source]]
				r.Reason = "updated"
				if e := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{r}); e != nil {
					t.Fatal(e)
				}
				run("changed", nil, all[source+1:source+3])
				if len(h.requests) == 1 {
					var in TimelineBatchInput
					if err := json.Unmarshal([]byte(h.requests[0]), &in); err != nil {
						t.Fatal(err)
					}
					for i, turn := range in.Turns {
						if len(turn.Prev) != 2 || i > 1 || turn.Prev[1-i] != "U: question | A: [decision] updated" {
							t.Errorf("stale summary for %s: %v", turn.Turn, turn.Prev)
						}
					}
				}
			}
			for i := 0; i < 3; i++ {
				run("stable", nil, nil)
			}
		})
	}
}
