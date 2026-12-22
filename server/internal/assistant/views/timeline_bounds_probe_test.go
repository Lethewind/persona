package views

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type timelineProbeStore struct {
	platformtest.MemStore
	prune, write        func(context.Context) error
	readErr             error
	reads, writes, rows int
}

func (s *timelineProbeStore) PruneTimelineTurnJudgments(ctx context.Context, _ time.Time) (int64, error) {
	if s.prune != nil {
		return 0, s.prune(ctx)
	}
	return 0, nil
}

func (s *timelineProbeStore) TimelineTurnJudgments(context.Context, wireids.MachineID, wireids.SessionID, string) (map[proto.UserInputItemID]db.TimelineTurnJudgment, error) {
	s.reads++
	return map[proto.UserInputItemID]db.TimelineTurnJudgment{}, s.readErr
}

func (s *timelineProbeStore) UpsertTimelineTurnJudgments(ctx context.Context, rows []db.TimelineTurnJudgment) error {
	s.writes++
	if s.write != nil {
		if err := s.write(ctx); err != nil {
			return err
		}
	}
	s.rows += len(rows)
	return nil
}

type timelineProbeHost struct {
	Host
	life        context.Context
	history, fp string
	items       []proto.Item
	calls       int
	hook        func(context.Context) error
	events      atomic.Int32
}

func (h *timelineProbeHost) RunCtx() context.Context { return h.life }

func (h *timelineProbeHost) TimelineHighlightsEnabled(context.Context) bool { return true }

func (h *timelineProbeHost) ModelPaused(error) (bool, bool) { return false, false }

func (h *timelineProbeHost) InfoTagFailure(error) string { return "synthetic" }

func (h *timelineProbeHost) ConversationEvent(context.Context, string, any) { h.events.Add(1) }

func (h *timelineProbeHost) TimelineImportanceFingerprint(context.Context) (string, error) {
	return h.fp, nil
}

func (h *timelineProbeHost) ReadTimelineImportanceItems(context.Context, string, string, string, int, bool) (string, []proto.Item, bool) {
	return h.history, h.items, true
}

func (h *timelineProbeHost) Chat(ctx context.Context, r ai.Request) (ai.Reply, error) {
	h.calls++
	if h.hook != nil {
		if err := h.hook(ctx); err != nil {
			return ai.Reply{}, err
		}
	}
	var in TimelineBatchInput
	if err := json.Unmarshal([]byte(r.Messages[0].Content), &in); err != nil {
		return ai.Reply{}, err
	}
	if len(in.Turns) == 0 {
		return ai.Reply{Text: `{"marks":["decision"],"reason":"chosen"}`}, nil
	}
	var out TimelineBatchOutput
	for _, v := range in.Turns {
		out.Results = append(out.Results, TimelineBatchItemOutput{Turn: v.Turn, Marks: []string{"decision"}, Reason: "chosen"})
	}
	b, _ := json.Marshal(out)
	return ai.Reply{Text: string(b)}, nil
}

func (h *timelineProbeHost) TimelineImportancePurposeModel() *ai.Client {
	return ai.NewRun(ai.Config{}, h.Chat)
}

func timelineProbe(t *testing.T, n int) (*Component, *timelineProbeHost, *timelineProbeStore) {
	s := &timelineProbeStore{}
	h := &timelineProbeHost{Host: newComponent(t, newFakeHub().withMachine(), s).host, life: context.Background(), history: "h", fp: "fp"}
	for i := 0; i < n; i++ {
		h.items = append(h.items,
			proto.Item{ID: fmt.Sprintf("u%d#0", i), Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: "question", TS: time.Now()},
			proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: 2*i + 2, Role: "assistant", Kind: proto.KindText, Text: "answer", TS: time.Now()},
		)
	}
	c := New(h)
	c.timelineImportanceChat = h
	return c, h, s
}

func TestTimelineProbeBounds(t *testing.T) {
	for _, tc := range []struct {
		name                string
		batch               bool
		calls, writes, rows int
	}{
		{"normal", false, 1, 1, 1},
		{"normal_batch", true, 2, 2, 9},
		{"cancel_before", true, 0, 0, 0},
		{"cancel_in_judge", true, 1, 0, 0},
		{"late_reply", false, 1, 0, 0},
		{"short_parent", true, 1, 0, 0},
		{"read_error", true, 0, 0, 0},
		{"write_error", true, 1, 1, 0},
		{"blocked_single", false, 1, 1, 0},
		{"blocked_batch", true, 1, 1, 0},
		{"cancel_in_write", true, 1, 1, 0},
		{"blocked_prune", true, 0, 0, 0},
		{"service_stop", true, 0, 0, 0},
		{"cancel_after_commit", true, 1, 1, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h, s := timelineProbe(t, 9)
				start := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				block := func(inner context.Context) error {
					select {
					case <-inner.Done():
						return inner.Err()
					case <-time.After(3 * time.Second):
						return errors.New("watchdog")
					}
				}
				switch tc.name {
				case "cancel_before":
					cancel()
				case "cancel_in_judge":
					h.hook = func(inner context.Context) error { cancel(); return inner.Err() }
				case "late_reply":
					h.hook = func(context.Context) error { cancel(); return nil }
				case "short_parent":
					h.hook = block
				case "read_error":
					s.readErr = errors.New("read")
				case "write_error":
					s.write = func(context.Context) error { return errors.New("write") }
				case "blocked_single", "blocked_batch":
					s.write = block
				case "blocked_prune":
					s.prune = block
				case "cancel_in_write":
					s.write = func(inner context.Context) error { cancel(); return block(inner) }
				case "cancel_after_commit":
					s.write = func(context.Context) error { cancel(); return nil }
				case "service_stop":
					h.life = ctx
					cancel()
				}
				job := timelineImportanceJob{machine: "m", session: "s", backfill: tc.batch}
				if tc.name == "service_stop" {
					c.enqueueTimelineImportanceJob(job)
					c.WaitTimelineImportance()
				} else {
					c.executeTimelineImportanceJob(ctx, job)
				}
				elapsed := time.Since(start)
				// Observe two coalescing windows on the synctest clock, including duplicate events.
				<-time.After(2 * time.Second)
				synctest.Wait()
				if (tc.name == "blocked_prune" || tc.name == "cancel_before" || tc.name == "service_stop") && s.reads != 0 {
					t.Errorf("cache reads after cancellation = %d, want 0", s.reads)
				}
				t.Logf("elapsed=%v calls=%d writes=%d rows=%d events=%d", elapsed, h.calls, s.writes, s.rows, h.events.Load())
				if elapsed > time.Second || h.calls != tc.calls || s.writes != tc.writes || s.rows != tc.rows || (h.events.Load() == 1) != (tc.rows > 0) || h.events.Load() > 1 {
					t.Errorf("want <=1s calls=%d writes=%d rows=%d and event iff committed", tc.calls, tc.writes, tc.rows)
				}
			})
		})
	}
}

func TestTimelineProbeCallTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h, _ := timelineProbe(t, 1)
		h.hook = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		start := time.Now()
		_, _, err := c.judgeTimelineTurnSingle(context.Background(), timelineTurnMaterial{ask: "ask"}, nil)
		t.Logf("elapsed=%v calls=%d err=%v", time.Since(start), h.calls, err)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != timelineImportanceCallTimeout*time.Duration(h.calls) || h.calls != 1+timelineImportanceMaxRetries {
			t.Fatal("timeout or retry budget")
		}
	})
}
