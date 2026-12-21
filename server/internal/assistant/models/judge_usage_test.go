package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type judgeTestStore struct {
	*usageStoreL3
	outcomes []db.JudgeSample
}

func (s *judgeTestStore) AddJudgeOutcome(_ context.Context, _ time.Time, v db.JudgeSample) error {
	s.outcomes = append(s.outcomes, v)
	return nil
}

func newJudgeTest(t *testing.T) (*Component, *judgeTestStore) {
	c, h := newVisionTestComponent(t)
	st := &judgeTestStore{usageStoreL3: &usageStoreL3{memStoreL3: &memStoreL3{MemStore: h.MemStore()}}}
	h.SetStore(st)
	return c, st
}

func TestJudgeRetryAndFinalAreDisjoint(t *testing.T) {
	c, st := newJudgeTest(t)
	var calls []db.JudgeSample
	for i, round := range []string{"first", "immediate", "deferred_1", "deferred_2", "deferred_3", "deferred_4"} {
		if i >= 2 && DoneRound(i-1, false) != round {
			t.Fatal(round)
		}
		ctx, j := c.BeginJudge(t.Context(), "done_auto", round)
		mock := ai.NewDelegate(ai.Config{}, func(_ context.Context, r ai.Request) (ai.Reply, error) {
			r.OnEffort("high")
			r.OnEffort("low")
			return ai.Reply{}, fmt.Errorf("private-fixture: %w", errors.New("model.run: error_max_turns"))
		})
		client := judgeClient(mock, "done_auto", func(_ ai.Reply, _ error, _ bool, v db.JudgeSample) { calls = append(calls, v) })
		err := j.observe(client).JSON(ctx, "", "private-fixture", &struct{}{})
		if err == nil {
			t.Fatal("lost call error")
		}
		if i < 5 {
			j.Finish(err, "retrying", false)
		} else {
			MarkJudgeSaved(ctx)
			j.CloseAuto(err, false, false)
		}
		j.Finish(err, "discarded", false)
	}
	if len(st.outcomes) != 6 || len(calls) != 6 || DoneRound(4, true) != "recovery" {
		t.Fatal(st.outcomes, calls)
	}
	for i, v := range st.outcomes {
		if (i < 5 && v.State != "retrying") || (i == 5 && v.State != "unjudged") || v.Stage != "call" || calls[i].Result != "error_max_turns" || calls[i].Effort != "low" || calls[i].State != "counted" {
			t.Fatal(i, v, calls[i])
		}
	}
}

func TestJudgeBusinessFailuresAreNotCallFailures(t *testing.T) {
	c, st := newJudgeTest(t)
	for _, tc := range []struct {
		text, stage, state string
		reject             bool
	}{
		{"private-fixture", "decode", "unjudged", false},
		{`{"candidate":"private-fixture"}`, "decode", "unjudged", false},
		{`{"candidate":2}`, "evidence", "judged", true},
		{`{"candidate":0}`, "decision", "judged", false},
	} {
		ctx, j := c.BeginJudge(t.Context(), "dispatch_reuse", "first")
		mock := ai.NewDelegate(ai.Config{}, func(_ context.Context, r ai.Request) (ai.Reply, error) {
			r.OnEffort("private-fixture")
			return ai.Reply{Text: tc.text}, nil
		})
		client := judgeClient(mock, "dispatch_reuse", func(_ ai.Reply, err error, _ bool, v db.JudgeSample) {
			if err != nil || v.Result != "ok" || v.Effort != "unknown" {
				t.Fatal(v, err)
			}
		})
		var out struct{ Candidate int }
		err := j.observe(client).JSON(ctx, "", "", &out)
		state := "judged"
		if err != nil {
			state = "unjudged"
		}
		j.Finish(err, state, tc.reject)
		got := st.outcomes[len(st.outcomes)-1]
		if got.Stage != tc.stage || got.State != tc.state || got.Result != "ok" {
			t.Fatal(got)
		}
	}
	raw, err := json.Marshal(st.outcomes)
	if err != nil || strings.Contains(string(raw), "private-fixture") {
		t.Fatalf("outcome leaked payload: %s", raw)
	}
}

func TestJudgeErrorAndDurationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "ok"}, {fmt.Errorf("wrapped: %w", context.DeadlineExceeded), "deadline"}, {context.Canceled, "canceled"},
		{errors.New("model.run: error_max_turns_extra"), "other"}, {errors.New("model.run: empty answer"), "empty"},
		{errors.New("model.run: bad answer: private-fixture"), "response_decode"},
		{errors.New("ai: HTTP 429: private-fixture"), "rate_limit"}, {errors.New("ai: HTTP 503: private-fixture"), "http_5xx"},
		{ai.ModelUnavailableError(), "unavailable"}, {&ai.RefusalError{}, "refused"},
	} {
		if got := judgeError(tc.err); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
	for d, want := range map[int]string{0: "lt_1s", 1: "lt_10s", 10: "lt_30s", 30: "lt_90s", 90: "ge_90s"} {
		if judgeLatency(time.Duration(d)*time.Second) != want {
			t.Fatal(d)
		}
	}
}

// Exercise the actual counted CLI and its truncation retry with a scripted device.
type syncJudgeHost struct{ *serviceHost }

func (*syncJudgeHost) StartEventWrite(fn func()) { fn() }
func TestJudgeCountsConcreteLauncher(t *testing.T) {
	c, h, _ := modelServiceL3(t)
	st := &judgeTestStore{usageStoreL3: &usageStoreL3{memStoreL3: newMemStoreL3()}}
	h.SetStore(st)
	c.host = &syncJudgeHost{h}
	cfg := ai.Config{ViaMachine: "server", RunLauncher: "claude", Model: "test-judge-launcher", ReasoningEffort: "low"}
	client := c.CountedClient("inbox.judge", "done_auto", "launcher.claude", cfg)
	h.devs = &scriptedRunDevs{answers: []proto.ModelRunAnswer{{Text: "{", Truncated: true}, {Text: "{}"}}}
	ctx, j := c.BeginJudge(t.Context(), "done_auto", "first")
	err := j.observe(client).JSON(ctx, "", "fixture", &struct{}{})
	MarkJudgeSaved(ctx)
	j.CloseAuto(err, false, false)
	if err != nil || len(st.calls) != 2 || st.calls[0].Judge.Effort != "low" || st.calls[1].Judge.Round != "json_retry" || len(st.outcomes) != 2 || st.outcomes[0].State != "retrying" || st.outcomes[1].State != "judged" {
		t.Fatalf("truncation: %v %+v %+v", err, st.calls, st.outcomes)
	}
	h.devs = &runDevsL3{viaDevs: viaDevs{err: &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "timeout"}}}
	short, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ctx, j = c.BeginJudge(short, "done_auto", "first")
	err = j.observe(client).JSON(ctx, "", "fixture", &struct{}{})
	j.CloseAuto(err, false, false)
	if !errors.Is(err, context.DeadlineExceeded) || len(st.calls) != 2 || len(st.outcomes) != 4 || st.outcomes[2].State != "excluded" || st.outcomes[2].Result != "timeout_fallback" || st.outcomes[3].State != "discarded" {
		t.Fatalf("short deadline: %v %+v %+v", err, st.calls, st.outcomes)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	_, _ = client.Complete(stopped, "", "fixture", 16)
	if len(st.calls) != 2 {
		t.Fatal("cancellation added to day")
	}
}
