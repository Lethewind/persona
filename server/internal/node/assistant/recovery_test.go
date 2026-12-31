package assistant

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const failedWords = "API Error: 503 no eligible upstream account is currently available"

func failedVerdict() assistantrecovery.Verdict {
	return assistantrecovery.ClassifyFailure(true, true, false, false, true, false, "claude", failedWords, "", time.Time{}, time.Now(), 0, nil)
}

func runningOn(o *Owner, id, model string) *Process {
	p := NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{Model: model}, nil)
	p.WatchedOn(nil, nil, false)
	o.Register(id, "", p)
	return p
}

// A default that failed before naming its model is never selected again under another alias (#3495).
func TestAFallbackMarksTheResolvedDefaultUsed(t *testing.T) {
	list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "sonnet-x"}, {ID: "opus"}, {ID: "sonnet", Resolved: "sonnet-x"}}}
	var o Owner
	rs := NewRecoveries()
	p := runningOn(&o, "conv", "")
	for i, want := range []string{"", "opus", ""} { // once more on the default, on the only other model, and on none
		a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if moved, ok := (Switch{}), false; a.Switches() {
			if moved, ok = a.Switch(&o, list, assistantrecovery.Fit{}); ok != (want != "") || moved.To() != want {
				t.Fatalf("attempt %d moved to %q, want %q", i, moved.To(), want)
			}
		} else if i != 0 {
			t.Fatalf("attempt %d stays on the model that failed", i)
		}
		a.Sent()
		a.Ended()
	}
}

// A failed turn is tried once more on its model and then on each other one its launcher has, and on none twice.
func TestAChainTriesEachModelOnce(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	p := runningOn(&o, "conv", "a")
	var ran []string
	for range 20 {
		a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if a.Switches() {
			moved, ok := a.Switch(&o, list, assistantrecovery.Fit{})
			if !ok {
				break
			}
			p = runningOn(&o, "conv", moved.To())
			rs.Follows(a.Recovery(), p)
		}
		ran = append(ran, a.Execution().Model)
		a.Sent()
		a.Ended()
	}
	if got, want := len(ran), 5; got != want || ran[0] != "a" || ran[1] != "b" || ran[2] != "b" || ran[3] != "c" || ran[4] != "c" {
		t.Fatalf("after the first failure on a: %q", ran)
	}
	end, ok := rs.End("conv", rs.Of("conv"), p)
	if tried, _, exhausted := end.Exhausted(); !ok || !exhausted || end.Words() != failedWords || len(tried) == 0 || rs.Of("conv") != nil {
		t.Fatalf("the spent chain says %+v, %v", end, ok)
	}
}

// A compaction that began before the failure was looked at has the process: no chain begins or goes on, whatever connection it is on.
func TestACompactionHasNoChain(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	p := runningOn(&o, "conv", "a")
	refuses := func(when string, before *Recovery) {
		a, held := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if parked := rs.Park(&o, p, nil, NewFailure(failedWords, nil), true); a != nil || held || parked || rs.Of("conv") != before {
			t.Fatalf("%s: attempt %v, held %v, parked %v, chain %p, before %p", when, a, held, parked, rs.Of("conv"), before)
		}
	}
	p.compacting = true
	refuses("without a chain", nil)
	p.compacting = false
	a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	a.Sent()
	a.Ended()
	p.manual = true
	refuses("with a chain", a.Recovery())
}

// Failures, results, new messages, exits and a change of the connection come in any order: a refused one changes no
// chain, one chain has at most one attempt being sent, and a failure taken in between is told to the next connection
// once. Run with -race.
func TestAConversationHasOneChain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var first, second Owner
		rs := NewRecoveries()
		o, p := &first, runningOn(&first, "conv", "a")
		var sending *Attempt
		var parked, failed bool // a failure is kept for the next connection; one came with the attempt and is still looked at
		done := make(chan struct{})
		var readers sync.WaitGroup
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					rs.Standing()
					rs.Sending("conv")
					rs.Switched("conv", nil)
					rs.AskedFor("conv")
				}
			}
		})
		defer readers.Wait()
		defer close(done)
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			before := rs.Of("conv")
			switch rapid.IntRange(0, 6).Draw(t, "step") {
			case 0: // p fails; the connection that ended does not get here, it keeps the failure
				if parked {
					continue
				}
				a, held := rs.Next(o, p, nil, NewFailure(failedWords, nil), failedVerdict())
				if _, on := rs.Sending("conv"); a != nil && before != nil && sending != nil || held && !on {
					t.Fatal("a second attempt is sent beside the first")
				}
				if a != nil {
					sending, failed = a, false
				}
			case 1: // a process that is not the conversation's any more fails
				old := NewProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{Model: "a"}, nil)
				if a, held := rs.Next(o, old, nil, NewFailure("late", nil), failedVerdict()); a != nil || held || rs.Of("conv") != before {
					t.Fatal("a late failure went on, or changed the conversation's chain")
				}
				if before != nil && rs.Park(o, old, nil, NewFailure("late", nil), true) || rs.Of("conv") != before && before != nil {
					t.Fatal("a late failure was kept for the next connection")
				}
				if before == nil {
					rs.Drop("conv")
				}
			case 2: // the attempt went out
				if sending != nil {
					failed = sending.Sent() != nil
					sending.Ended()
					sending = nil
				}
			case 3: // a newer message
				if r, held := rs.Drop("conv"); r != before || rs.Of("conv") != nil || held && sending == nil && !parked && !failed || !held && (parked || failed) {
					t.Fatal("the newer message left a chain, let go of a turn nobody held, or did not let go of one that was")
				}
				parked, failed = false, false
			case 4: // a result that needs no chain
				rs.Over("conv", "claude")
				parked, failed = false, false
			case 5: // p fails between two connections
				if sending == nil && rs.Park(o, p, nil, NewFailure(failedWords, nil), true) {
					parked = true
				}
			case 6: // the next connection takes over, once nothing is being sent
				if sending != nil {
					continue
				}
				o = map[*Owner]*Owner{&first: &second, &second: &first}[o]
				o.Register("conv", "", p)
				r, f := rs.TakeOver("conv", p)
				if (f != nil) != parked || f != nil && r != before {
					t.Fatalf("taken over with a failure: %v, want %v", f != nil, parked)
				}
				if f != nil {
					rs.Resumes("conv", r)
					failed = false
				}
				parked = false
			}
			if sending != nil {
				if _, on := rs.Sending("conv"); rs.Of("conv") == sending.Recovery() && !on {
					t.Fatal("an attempt that is being sent is not known to be")
				}
			}
		}
		if sending != nil {
			sending.Ended()
		}
	})
}

// Many results at once: those of one conversation send one attempt and leave the rest to it, and conversations that begin
// and end their chains meanwhile keep each their own. Run with -race.
func TestResultsAtOnceSendOneAttemptPerConversation(t *testing.T) {
	const others, rounds = 8, 200
	var o Owner
	rs := NewRecoveries()
	shared := runningOn(&o, "shared", "a")
	var sent, kept atomic.Int32
	var left [others]*Recovery
	var all sync.WaitGroup
	fails := func(p *Process) (*Attempt, bool) {
		return rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	}
	for range 16 {
		all.Go(func() {
			if a, held := fails(shared); a != nil {
				sent.Add(1)
			} else if held {
				kept.Add(1)
			}
		})
	}
	for i := range others {
		p := runningOn(&o, fmt.Sprint("conv-", i), "a")
		all.Go(func() {
			for range rounds {
				a, _ := fails(p)
				if a == nil || rs.Of(p.ID()) != a.Recovery() {
					t.Errorf("%s: its failure began no chain of its own", p.ID())
					return
				}
				a.Sent()
				a.Ended()
				if r, _ := rs.Drop(p.ID()); r != a.Recovery() {
					t.Errorf("%s: another conversation's step took its chain", p.ID())
				}
			}
			a, _ := fails(p)
			left[i] = a.Recovery()
		})
	}
	all.Wait()
	if sent.Load() != 1 || kept.Load() != 15 {
		t.Fatalf("16 results of one turn sent %d attempts and left %d to it", sent.Load(), kept.Load())
	}
	for i, r := range left {
		if rs.Of(fmt.Sprint("conv-", i)) != r {
			t.Fatalf("conv-%d lost its chain", i)
		}
	}
}

// Between two connections a failure is kept for a process that one of them has. One that is gone leaves no chain behind:
// none could go on with it, and a rewind would be refused for good.
func TestALateFailureOfAGoneProcessLeavesNoChain(t *testing.T) {
	for _, gone := range []bool{true, false} {
		var o Owner
		rs := NewRecoveries()
		p := runningOn(&o, "conv", "a")
		a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		p.AnswerFor(a.Recovery()) // delivered: the chain is the running turn's
		a.Sent()
		a.Ended()
		rs.Drop("conv")
		if gone {
			o.ForgetProc("conv", p)
		}
		if parked := rs.Park(&o, p, nil, NewFailure(failedWords, nil), false); parked == gone || (rs.Of("conv") == nil) != gone {
			t.Fatalf("gone %v: parked %v, chain %v", gone, parked, rs.Of("conv"))
		}
	}
}

// Nothing followed the attempt that hung: what it says at last still ends the chain, or the turn is held for good. A failure
// the take-over brought goes on by itself, so the attempt has no say in that.
func TestATakeOverAloneLeavesTheChainToItsAttempt(t *testing.T) {
	for _, brought := range []bool{false, true} {
		var o Owner
		rs := NewRecoveries()
		p := runningOn(&o, "conv", "a")
		hung, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if brought {
			rs.Next(&o, p, nil, NewFailure("came while it was being sent", nil), failedVerdict())
		}
		if _, failure := rs.TakeOver("conv", p); (failure != nil) != brought {
			t.Fatalf("the take-over brought %+v", failure)
		}
		if _, ended := hung.End(p); ended == brought || (rs.Of("conv") != nil) != brought {
			t.Fatalf("brought %v: the attempt that hung ended the chain: %v", brought, ended)
		}
	}
}

// A turn the node sends again by itself waits for its process to go. Whatever ends a chain meanwhile ends that too.
func TestWhatEndsAChainEndsARetryToCome(t *testing.T) {
	rs := NewRecoveries()
	first := rs.SendsAgain("conv")
	if !rs.Due(first) {
		t.Fatal("nothing came first, but the retry is not due")
	}
	if rs.Drop("another"); !rs.Due(first) {
		t.Fatal("another conversation's Stop ended the retry")
	}
	if rs.Drop("conv"); rs.Due(first) {
		t.Fatal("the retry is still due after a Stop")
	}
	if next := rs.SendsAgain("conv"); rs.Due(first) || !rs.Due(next) {
		t.Fatal("a later refusal revived the retry before it")
	}
}

// A take-over does not wait for an attempt that hangs. What that one says at last is not said of the attempt that followed.
func TestAnAttemptThatHungLeavesTheNextOneAlone(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	p := runningOn(&o, "conv", "a")
	hung, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	rs.TakeOver("conv", p)
	next, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	if next == nil || next.Recovery() != hung.Recovery() {
		t.Fatal("the chain did not go on")
	}
	rs.Next(&o, p, nil, NewFailure("came while the next one was being sent", nil), failedVerdict())
	if f := hung.Sent(); f != nil {
		t.Fatalf("the attempt that hung took %+v", f)
	}
	if _, ended := hung.End(p); ended || rs.Of("conv") != next.Recovery() {
		t.Fatal("the attempt that hung ended the chain of the next one")
	}
	hung.Ended()
	if _, sending := rs.Sending("conv"); !sending {
		t.Fatal("the next attempt no longer counts as being sent")
	}
	if next.Sent() == nil {
		t.Fatal("the next attempt lost the failure that came meanwhile")
	}
	if _, ended := next.End(p); !ended || rs.Of("conv") != nil {
		t.Fatal("the next attempt did not end the chain with that failure")
	}
}

// A chain holds the turn until its attempt said what became of it, on whichever connection, and also while a failure that
// came meanwhile is looked at. Then a Stop or a newer message has to let the turn go; an attempt that was delivered answers.
func TestAChainHoldsTheTurnUntilItsAttemptIsDelivered(t *testing.T) {
	for _, taken := range []bool{false, true} {
		for step, holds := range map[string]bool{"being sent": true, "delivered": false, "failed as it went out": true} {
			var o Owner
			rs := NewRecoveries()
			p := runningOn(&o, "conv", "a")
			a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
			if taken {
				rs.TakeOver("conv", p)
			}
			if step == "failed as it went out" {
				rs.Park(&o, p, nil, NewFailure("came while it was being sent", nil), true)
			}
			if step != "being sent" {
				a.Sent()
			}
			if r, held := rs.Drop("conv"); r != a.Recovery() || held != holds {
				t.Errorf("%s, taken over %v: held %v", step, taken, held)
			}
			if _, ended := a.End(p); ended {
				t.Errorf("%s, taken over %v: the attempt ended a chain that was dropped", step, taken)
			}
		}
	}
}

// A Stop and a newer message may cancel one chain at the same time. The message starts its turn as soon as it finds no
// chain, so the turn that the chain held is over by then, and the Stop lets go of no other. Run with -race.
func TestACancelledChainIsGoneOnceItsTurnIsOver(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	p := runningOn(&o, "conv", "a")
	rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	p.mu.Lock()
	go rs.Cancel("conv", p)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for rs.Of("conv") != nil {
			runtime.Gosched()
		}
	}()
	select {
	case <-gone:
		t.Error("the chain is gone while it still holds the turn")
	case <-time.After(100 * time.Millisecond): // long enough to have found it gone
	}
	p.mu.Unlock()
	<-gone
	if asked, _, _ := p.TurnAsked(); asked.Busy {
		t.Error("the cancelled chain left the turn held")
	}
}

// The next connection has a lock of its own. An attempt of the one before that ends as p fails there again leaves p's turn to
// whichever chain is left, before or after it. Run with -race.
func TestAChainThatEndsLeavesTheTurnToTheNextOne(t *testing.T) {
	for range 300 {
		var first, second Owner
		rs := NewRecoveries()
		p := runningOn(&first, "conv", "a")
		hung, _ := rs.Next(&first, p, nil, NewFailure(failedWords, nil), failedVerdict())
		second.Register("conv", "", p)
		rs.TakeOver("conv", p)
		var both sync.WaitGroup
		both.Go(func() { hung.End(p) })
		both.Go(func() { rs.Next(&second, p, nil, NewFailure(failedWords, nil), failedVerdict()) })
		both.Wait()
		if rs.Of("conv") == nil || !p.Turning() {
			t.Fatalf("the next attempt lost its chain (%v) or its turn (held %v)", rs.Of("conv") == nil, p.Turning())
		}
	}
}

// keptMarks is a record that only notes the marks it is given to keep, one save at a time.
type keptMarks struct {
	MarkRecords
	saved []string
}

func (k *keptMarks) KeepMark(_ string, r *proto.ModelRecovery) { k.saved = append(k.saved, r.To) }

// An older save must not finish after a newer one and leave the record saying the old model: a save waits for the one before
// and reads the mark only once it is its turn. Run with -race.
func TestAMarkIsRecordedAsItIsWhenItsTurnComes(t *testing.T) {
	var o Owner
	kept, done := &keptMarks{}, make(chan struct{}, 2)
	put := func(model string) {
		go func() {
			o.PutMark(kept, "conv", &proto.ModelRecovery{From: "primary-model", To: model})
			done <- struct{}{}
		}()
		for r, _ := o.mark("conv"); r == nil || r.To != model; r, _ = o.mark("conv") {
			runtime.Gosched()
		}
	}
	o.recording.Lock()
	put("first-model")
	select {
	case <-done:
		t.Error("the first save did not wait for its turn")
		done <- struct{}{}
	case <-time.After(100 * time.Millisecond): // long enough to have read the mark, were it read before
	}
	put("second-model")
	o.recording.Unlock()
	<-done
	<-done
	if want := []string{"second-model", "second-model"}; !slices.Equal(kept.saved, want) {
		t.Fatalf("saved %v, want %v", kept.saved, want)
	}
}

// sessionRecord is the record of one protected conversation on a fallback, as a node that restarted finds it.
type sessionRecord struct {
	mu      sync.Mutex
	mark    *proto.ModelRecovery
	reads   func() // once, after the next look at the record and before its answer
	answers func() // while the configured model is asked
}

func (r *sessionRecord) session() W122ModelSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return W122NewModelSession(true, true, false, "claude", false, r.mark)
}

func (r *sessionRecord) ModelSession(string) W122ModelSession {
	st := r.session()
	r.mu.Lock()
	reads := r.reads
	r.reads = nil
	r.mu.Unlock()
	if reads != nil {
		reads()
	}
	return st
}

func (r *sessionRecord) ModelSessions() map[string]W122ModelSession {
	return map[string]W122ModelSession{"conv": r.session()}
}

func (r *sessionRecord) KeepMark(_ string, mark *proto.ModelRecovery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mark = mark
}

func (r *sessionRecord) ModelAnswers(context.Context, string, string) bool {
	r.answers()
	return true
}

func (*sessionRecord) MarksChanged() {}

// A connection may be handed over between a change of the mark and its save: the save finds no mark here any more, and must
// not take that for one that ended. Run with -race.
func TestASaveAfterAHandOverKeepsTheRecordedMark(t *testing.T) {
	var o Owner
	r := &sessionRecord{mark: &proto.ModelRecovery{From: "primary-model", To: "fallback-model"}}
	o.recording.Lock()
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		o.PutMark(r, "conv", &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Returning: true})
	}()
	for _, known := o.mark("conv"); !known; _, known = o.mark("conv") {
		runtime.Gosched()
	}
	o.LeaveHolds()
	o.recording.Unlock()
	<-saved
	if kept := r.session().Recovery(); kept == nil || kept.To != "fallback-model" {
		t.Fatalf("the record lost its mark: %+v", kept)
	}
}

// After a restart only the record has the mark. The configured model answers while the mark is cleared: it does not come
// back, here or in the record, whichever of the two looks first. Run with -race.
func TestAProbeDoesNotBringAClearedMarkBack(t *testing.T) {
	for name, meanwhile := range map[string]func(o *Owner, r *sessionRecord) (after func()){
		"nothing": func(*Owner, *sessionRecord) func() { return func() {} },
		"cleared once the probe read the record": func(o *Owner, r *sessionRecord) func() {
			r.reads = func() { o.ClearMark(r, "conv") }
			return func() {}
		},
		"released and not recorded yet": func(o *Owner, r *sessionRecord) func() {
			if !o.ReleaseMark(r, "conv", "primary-model") {
				t.Error("there was no mark to release")
			}
			if o.MarkOf(r, "conv") != nil {
				t.Error("the released mark is still shown")
			}
			return func() { o.RecordMark(r, "conv") }
		},
		"cleared at the same time": func(o *Owner, r *sessionRecord) func() {
			var clears sync.WaitGroup
			clears.Go(func() { o.ClearMark(r, "conv") })
			return clears.Wait
		},
	} {
		t.Run(name, func(t *testing.T) {
			for range 100 {
				var o Owner
				r, after := &sessionRecord{mark: &proto.ModelRecovery{From: "primary-model", To: "fallback-model"}}, func() {}
				r.answers = func() { after = meanwhile(&o, r) }
				o.ProbeMarks(t.Context(), r, r.ModelAnswers)
				after()
				shown, kept := o.MarkOf(r, "conv"), r.session().Recovery()
				if name == "nothing" {
					if shown == nil || !shown.Returning || kept == nil || !kept.Returning {
						t.Fatalf("the model is back, but the mark says %+v, the record %+v", shown, kept)
					}
				} else if shown != nil || kept != nil {
					t.Fatalf("the mark is back: %+v, in the record %+v", shown, kept)
				}
			}
		})
	}
}
