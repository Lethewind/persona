package views

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type timelineBatchRecorder struct {
	*timelineCacheHost
	requests []string
	change   bool
}

func (h *timelineBatchRecorder) TimelineImportancePurposeModel() *ai.Client {
	return ai.NewRun(ai.Config{}, func(ctx context.Context, r ai.Request) (ai.Reply, error) {
		h.requests = append(h.requests, r.Messages[0].Content)
		if h.change {
			h.change = false
			return ai.Reply{Text: `{"results":[{"id":"u1#0","marks":["conclusion"],"reason":"revised"},{"id":"u2#0","marks":["decision"],"reason":"second"}]}`}, nil
		}
		return h.Chat(ctx, r)
	})
}

func TestTimelineMixedBatchInputPG(t *testing.T) {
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
	for _, mode := range []string{"cold", "existing"} {
		t.Run(mode, func(t *testing.T) {
			h := &timelineBatchRecorder{timelineCacheHost: newTimelineCacheHost(3)}
			h.Host = newComponent(t, newFakeHub().withMachine(), d).host
			h.history = "logical:source"
			job := timelineImportanceJob{machine: "m", session: wireids.SessionID(randomHex(8)), backfill: true}
			if err := d.AdoptConversation(ctx, "m", string(job.session), "seg-"+string(job.session), "codex", h.history); err != nil {
				t.Fatal(err)
			}
			run := func(ids ...proto.UserInputItemID) []timelineBatchTurnInput {
				t.Helper()
				job.missingIDs = ids
				h.requests = nil
				New(h).executeTimelineImportanceJob(ctx, job)
				if len(h.requests) == 0 {
					return nil
				}
				if len(h.requests) != 1 {
					t.Fatalf("unexpected calls: %v", h.requests)
				}
				t.Logf("request=%s", h.requests[0])
				var in TimelineBatchInput
				if err := json.Unmarshal([]byte(h.requests[0]), &in); err != nil {
					t.Fatal(err)
				}
				return in.Turns
			}
			read := func() map[proto.UserInputItemID]db.TimelineTurnJudgment {
				rows, err := d.TimelineTurnJudgments(ctx, job.machine, job.session, h.history)
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			run("u0#0")
			prior := "U: question | A: [decision] chosen"
			peer := "U: question | A: answer"
			mask := "2"
			if mode == "existing" {
				run("u1#0")
				row := read()["u0#0"]
				row.Reason = "updated"
				if err := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{row}); err != nil {
					t.Fatal(err)
				}
				prior = "U: question | A: [decision] updated"
				peer = "U: question | A: [decision] chosen"
				mask = "3"
			}
			h.change = true
			pair := run("u1#0", "u2#0")
			if len(pair) != 2 || pair[0].Turn != "u1#0" || pair[1].Turn != "u2#0" || !slices.Equal(pair[0].Prev, []string{prior}) || !slices.Equal(pair[1].Prev, []string{prior, peer}) {
				t.Fatalf("unexpected pair: %+v", pair)
			}
			rows := read()
			if len(rows) != 3 || !slices.Equal(rows["u1#0"].Marks, []string{"conclusion"}) || rows["u1#0"].Reason != "revised" || rows["u2#0"].Reason != "second" {
				t.Fatalf("unexpected persisted results: %+v", rows)
			}
			// Decode the input field independently from the worker. Its low bit is
			// the immediate predecessor. Neither input can include the fresh reply.
			for i, turn := range pair {
				raw, err := json.Marshal(turn.Prev)
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(raw)
				want := []string{"1", mask}[i] + hex.EncodeToString(sum[:16])
				key := rows[turn.Turn].ContentHash
				t.Logf("turn=%s prev=%s expected input=%s stored=%s", turn.Turn, raw, want, key)
				parts := strings.Split(key, ":")
				if len(parts) < 2 || parts[1] != want {
					t.Errorf("%s recorded a different input", turn.Turn)
				}
			}
			next := run("u1#0", "u2#0")
			if mode == "existing" {
				if len(next) != 1 || next[0].Turn != "u2#0" || !slices.Equal(next[0].Prev, []string{prior, "U: question | A: [conclusion] revised"}) {
					t.Errorf("expected only the dependent row with the new summary: %+v", next)
				}
			} else if len(next) != 0 {
				t.Errorf("cold batch churned: %+v", next)
			}
			if got := run(); len(got) != 0 {
				t.Errorf("unstable: %+v", got)
			}
		})
	}
}
