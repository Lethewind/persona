package devices

import (
	"errors"
	"testing"
)

func TestDispatchOutcomesManagerGate(t *testing.T) {
	st := newMemStore()
	d := &Devices{opts: Options{Store: st}}
	ctx := t.Context()
	if d.usageTaskOutcomesEnabled(ctx) {
		t.Fatal("missing profile enabled outcomes")
	}
	for _, in := range []any{true, false, nil, "true", true} {
		if err := st.PutSetting(ctx, "assistant", map[string]any{"usage_task_outcomes": in}); err != nil {
			t.Fatal(err)
		}
		if d.usageTaskOutcomesEnabled(ctx) != (in == true) {
			t.Fatalf("flag %v", in)
		}
	}
	st.fail = errors.New("unavailable")
	if d.usageTaskOutcomesEnabled(ctx) {
		t.Fatal("unavailable profile enabled outcomes")
	}
}
