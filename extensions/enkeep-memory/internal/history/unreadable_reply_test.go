package history

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHistoryExecutorUnreadableReplyMarksErrorAndSkipsRawArchive(t *testing.T) {
	cases := []struct {
		name    string
		problem string
		text    string
	}{
		{
			name:    "truncated_non_json_fragment",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			text:    `{"summary":[{"text":"Orchard pruning log cut off`,
		},
		{
			name:    "valid_json_wrong_field_type",
			problem: "$.observations: expected array",
			text:    `{"observations":"not-an-array","summary":[]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, _ := setupExecutorStore(t, 1)
			now := time.Date(2026, 6, 8, 2, 0, 0, 0, time.UTC)
			hub := model.Hub{
				Route: &model.Route{
					Short: "synth-lane",
					Long:  "synth-lane",
					Stats: model.OpenStats(t.TempDir(), now),
					Now:   func() time.Time { return now },
				},
				TestCall: func(_ context.Context, _, _ any) error {
					data, _ := json.Marshal(wire.ModelInvalidOutput{
						Problem: tc.problem,
						Text:    tc.text,
					})
					return &ext.Error{
						Code:    wire.ModelErrorCodeInvalidOutput,
						Message: "model.complete: " + tc.problem,
						Data:    data,
					}
				},
			}

			sink := &memorySink{}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = &ModelContractCaller{Model: hub, LaneModel: "synth-lane"}
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 5
			cfg.MemorySample = func() int64 { return 100 }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute returned fatal error: %v", err)
			}
			if len(rep.Outcomes) != 1 || rep.Outcomes[0].Status != "error" {
				t.Fatalf("outcomes = %+v, want 1 unit with status=error", rep.Outcomes)
			}
			if rep.Archived != 0 {
				t.Fatalf("rep.Archived = %d, want 0 (bad reply must not be archived)", rep.Archived)
			}
			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			months, err := arch.Months()
			if err != nil {
				t.Fatal(err)
			}
			if len(months) != 0 {
				t.Fatalf("archive months = %v, want empty (garbled text must not be written to raw archive)", months)
			}
			if n, _ := hs.ExtractDone().Count(); n != 0 {
				t.Fatalf("extract-done count = %d, want 0", n)
			}
		})
	}
}
