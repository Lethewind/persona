package history

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type refusingContractCaller struct {
	calls atomic.Int64
}

func (c *refusingContractCaller) CallContract(context.Context, ContractRequest) (string, error) {
	c.calls.Add(1)
	return "", &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-lane"}}
}

func TestHistoryExecutorRefusalPermanentlySkipsAndAcksQueue(t *testing.T) {
	for _, mode := range []RunMode{ModeShadow, ModePilot} {
		t.Run(string(mode), func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			caller := &refusingContractCaller{}
			sink := &memorySink{}

			cfg := DefaultExecConfig()
			cfg.Mode = mode
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 5
			cfg.MemorySample = func() int64 { return 100 }

			// First execution: CallContract returns ErrRefused -> skipped, durably marked, and queue item Acked.
			rep1, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 1 RunExecute: %v", err)
			}
			if got := caller.calls.Load(); got != 1 {
				t.Fatalf("round 1 model calls = %d, want 1", got)
			}
			if len(rep1.Outcomes) != 1 {
				t.Fatalf("round 1 outcomes = %+v, want 1", rep1.Outcomes)
			}
			oc := rep1.Outcomes[0]
			if oc.Status != "skipped" || oc.Reason != skipReasonModelRefused || !oc.Acked || oc.ModelCalls != 1 {
				t.Fatalf("round 1 outcome = %+v, want status=skipped reason=%q acked=true model_calls=1", oc, skipReasonModelRefused)
			}
			if rep1.SkippedByRefusal != 1 || rep1.Acked != 1 || rep1.ModelCalls != 1 {
				t.Fatalf("round 1 report = %+v, want skipped_by_refusal=1 acked=1 model_calls=1", rep1)
			}
			if rep1.Archived != 0 {
				t.Fatalf("round 1 archived = %d, want 0", rep1.Archived)
			}
			if n, _ := hs.ExtractDone().Count(); n != 0 {
				t.Fatalf("extract-done count = %d, want 0", n)
			}
			pending, err := q.Pending()
			if err != nil {
				t.Fatalf("Pending: %v", err)
			}
			if len(pending) != 0 {
				t.Fatalf("pending queue after refusal = %d, want 0 (must be acked)", len(pending))
			}

			// Next scheduled execution sees an empty queue and makes 0 model calls.
			rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 2 RunExecute: %v", err)
			}
			if got := caller.calls.Load(); got != 1 {
				t.Fatalf("round 2 model calls total = %d, want 1 (must not retry)", got)
			}
			if rep2.Planned != 0 || rep2.ModelCalls != 0 {
				t.Fatalf("round 2 report = %+v, want planned=0 model_calls=0", rep2)
			}

			// Even if the exact same unit is re-enqueued, refusal-skip.jsonl blocks retry and acks it.
			if _, _, err := q.EnqueueSuperseding(items[0]); err != nil {
				t.Fatalf("re-enqueue: %v", err)
			}
			rep3, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("round 3 RunExecute: %v", err)
			}
			if got := caller.calls.Load(); got != 1 {
				t.Fatalf("round 3 model calls total = %d, want 1 (permanent refusal skip must block retry)", got)
			}
			if rep3.SkippedByRefusal != 1 || rep3.Planned != 0 {
				t.Fatalf("round 3 report = %+v, want skipped_by_refusal=1 planned=0", rep3)
			}
			pending3, err := q.Pending()
			if err != nil {
				t.Fatalf("Pending round 3: %v", err)
			}
			if len(pending3) != 0 {
				t.Fatalf("pending queue after round 3 = %d, want 0", len(pending3))
			}
		})
	}
}
