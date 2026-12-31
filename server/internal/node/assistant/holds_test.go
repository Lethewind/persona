package assistant

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// What a message runs on follows the last switch that answered, through choices, compactions, failures of the fallback
// and changes of the connection, while others read. Run with -race.
func TestAConversationStaysOnTheModelThatAnswered(t *testing.T) {
	primary, fallback := modelswitch.Execution{Model: "primary"}, modelswitch.Execution{Model: "fallback"}
	rapid.Check(t, func(t *rapid.T) {
		o, ids := &Owner{}, rapid.SampledFrom([]string{"a", "b"})
		records := NewModelRecords(recordtest.New(map[string]recordtest.Row{"a": {Launcher: "claude"}, "b": {Launcher: "claude"}}), func() {})
		at := map[string]time.Time{} // when each held conversation's fallback answered
		over := map[string]bool{}    // another model was chosen since
		var back bool                // primary was served again since it last was not
		done := make(chan struct{})
		var readers sync.WaitGroup
		for range 2 {
			readers.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
						o.Held("a", "claude", primary)
						o.Unavailable("claude", "primary", "")
						o.PassOver("claude", map[string]bool{})
					}
				}
			})
		}
		defer readers.Wait()
		defer close(done)
		drop := func(id string) { delete(at, id); delete(over, id) }
		for range rapid.IntRange(1, 20).Draw(t, "steps") {
			id := ids.Draw(t, "conversation")
			switch rapid.IntRange(0, 6).Draw(t, "step") {
			case 0:
				when := time.Now().Add(-rapid.SampledFrom([]time.Duration{0, HoldDuration + time.Minute}).Draw(t, "age"))
				o.Hold(id, "claude", primary, fallback, nil, when)
				at[id], over[id] = when, false
			case 1:
				o.CommitModelChoice(records, id, modelswitch.Execution{NewModelChoice: true})
				if _, held := at[id]; held {
					over[id] = true
				}
			case 2:
				o.ContextReplaced(records, id)
				drop(id)
			case 3:
				o.RouteUnavailable(id, "claude", "fallback", "", time.Now())
				drop(id)
			case 4:
				o.ModelUnavailable("claude", time.Now(), "primary")
				back = false
			case 5:
				o.PutMark(records, id, &proto.ModelRecovery{From: "primary", To: "fallback"})
				o.ReleaseMark(records, id, "primary")
				o.RecordMark(records, id)
				drop(id)
				back = true
			case 6:
				next := &Owner{}
				next.TakeHolds(o.LeaveHolds())
				if o.Holding("a") || o.Holding("b") {
					t.Fatal("the connection that ended kept a hold")
				}
				o.TakeHolds(next.LeaveHolds())
			}
			if back && o.Unavailable("claude", "primary", "") {
				t.Fatal("a model that is back still counts as unavailable")
			}
			for _, id := range []string{"a", "b"} {
				when, held := at[id]
				want := "primary"
				if held && !over[id] && time.Since(when) < HoldDuration {
					want = "fallback"
				}
				if got, _, _ := o.Held(id, "claude", primary).Execution(); got.Model != want {
					t.Fatalf("%s runs on %q, want %q", id, got.Model, want)
				}
				if _, sticky := o.Refused(id, "claude", primary); sticky != held || o.Holding(id) != held {
					t.Fatalf("%s: a refusal now is a repeated one: %v, want %v", id, sticky, held)
				}
			}
		}
	})
}

// After a restart only the marker says what the conversation was moved from: the live one first, else the saved one, unless it
// was ended here and the record does not say so yet.
// Another model, or another launcher than the session ran on, is a new choice that the old switch must not override.
func TestAfterARestartTheMarkerTellsANewChoice(t *testing.T) {
	saved, live := &proto.ModelRecovery{From: "primary", To: "fallback"}, &proto.ModelRecovery{From: "other", To: "fallback"}
	session := assistantrecovery.NewColdState("claude", "", "", "", true)
	for _, c := range []struct {
		name, model, launcher string
		live, saved           *proto.ModelRecovery
		choice, ended         bool
	}{
		{"what the saved marker was moved from", "primary", "claude", nil, saved, false, false},
		{"another model than the saved marker's", "other", "claude", nil, saved, true, false},
		{"the saved marker was ended", "other", "claude", nil, saved, false, true},
		{"the live marker wins", "other", "claude", live, saved, false, false},
		{"another model than the live marker's", "primary", "claude", live, saved, true, false},
		{"another launcher", "primary", "codex", nil, saved, true, false},
		{"no marker", "other", "codex", nil, nil, false, false},
	} {
		var o Owner
		if c.live != nil || c.ended {
			o.setMark("conv", c.live)
		}
		if got := AfterRestart(modelswitch.Execution{Model: c.model}, c.launcher, o.MarkOf(&sessionRecord{mark: c.saved}, "conv"), session); got.NewModelChoice != c.choice || got.Model != c.model {
			t.Errorf("%s: runs on %q, a new choice: %v, want %v", c.name, got.Model, got.NewModelChoice, c.choice)
		}
	}
}
