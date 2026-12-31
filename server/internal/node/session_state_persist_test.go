//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func awaitState(t *testing.T, done <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal(failure)
	}
}

// The persistence callback runs after the node and record locks are released: a second operation waiting for the node
// lock enters and already sees the new row. That no other write gets in is TestPlacementWritesKeepTheirOrder's, in record.
func TestBindingAndScanCommitBeforeUnlock(t *testing.T) {
	check := func(n *Node, id, pane string) func() {
		done := make(chan struct{})
		return func() {
			defer close(done)
			if !n.mu.TryLock() {
				t.Error("node lock still held while persisting")
				return
			}
			n.mu.Unlock()
			read := make(chan struct{})
			go func() {
				n.mu.Lock()
				defer n.mu.Unlock()
				st, ok := recordtest.Get(n.state, id)
				if !ok || st.Pane != pane {
					t.Errorf("node-lock reader saw %+v ok=%v, want pane %q", st, ok, pane)
				}
				close(read)
			}()
			awaitState(t, read, "a second node-lock operation did not enter during persistence")
		}
	}
	t.Run("binding", func(t *testing.T) {
		n, _ := testNode(t)
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Pane: "old:pane", StartedAt: time.Now().Add(-time.Hour)})
		var once sync.Once
		checked := make(chan struct{})
		recordtest.OnSave(n.state, func(id string, _ recordtest.Row) {
			if id != sidA {
				return
			}
			once.Do(func() {
				check(n, sidA, "w1:p1")()
				close(checked)
			})
		})
		n.bindPaneSeen("w1:p1", sidA, time.Now)
		awaitState(t, checked, "binding did not persist")
	})
	t.Run("scan commit", func(t *testing.T) {
		now := time.Now()
		n, _, found, a := cursorStartScanNode(t, cursorTaskStart(now))
		var once sync.Once
		checked := make(chan struct{})
		recordtest.OnSave(n.state, func(id string, _ recordtest.Row) {
			if id != found {
				return
			}
			once.Do(func() {
				check(n, found, cursorPane)()
				close(checked)
			})
		})
		after := cursorJudgeCommit(t, n, map[string]host.Agent{found: a})
		for _, fn := range after {
			fn()
		}
		awaitState(t, checked, "scan handover did not persist")
	})
}

type stateRPCBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *stateRPCBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// statePuts decodes the records of the state.put notifications written so far.
func (b *stateRPCBuffer) statePuts(t *testing.T) (puts []recordtest.Row) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for line := range bytes.Lines(b.b.Bytes()) {
		var event struct {
			Event  string
			Params struct{ State recordtest.Row }
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("decode RPC line: %v", err)
		}
		if event.Event == "state.put" {
			puts = append(puts, event.Params.State)
		}
	}
	return puts
}

// This uses the production Node.persistState and rpc.Peer.Notify path. The old record is still being JSON-encoded
// when the smaller switch record reaches the writer semaphore; the semaphore alone does not restore mutation order.
func TestStatePersistenceOrdersActualRPCNotifications(t *testing.T) {
	wire := new(stateRPCBuffer)
	n := &Node{state: newRecords()}
	n.peer = rpc.New("n", wire)
	n.state.Connect(n.persistState, nil)
	const id = "00000000-0000-4000-8000-000000000001"
	recordtest.Set(n.state, id, recordtest.Row{Launcher: "initial", Cwd: "/tmp", StartedAt: time.Now()})
	oldDone := make(chan struct{})
	go func() {
		n.state.HoldHandoff(id, recordwire.Handoff{Text: strings.Repeat("handoff", 4<<20)})
		close(oldDone)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, held := n.state.PendingHandoff(id); held {
			break // the older write committed its snapshot and released the record lock
		}
		if time.Now().After(deadline) {
			t.Fatal("the older write did not commit its in-memory snapshot")
		}
		runtime.Gosched()
	}
	n.state.AdoptSwitch(recordtest.Saved(id, recordtest.Row{Launcher: "codex", Model: "gpt-5.3-codex", Cwd: "/private/tmp",
		StartedAt: time.Now().Add(time.Minute)}))
	<-oldDone
	current, _ := recordtest.Get(n.state, id)
	if current.Launcher != "codex" {
		t.Fatalf("in-memory launcher = %q, want codex", current.Launcher)
	}
	puts := wire.statePuts(t)
	if len(puts) != 2 {
		t.Fatalf("state.put count = %d, want 2", len(puts))
	}
	if puts[1].Launcher != current.Launcher {
		t.Fatalf("wire leaves durable launcher %q; memory has %q", puts[1].Launcher, current.Launcher)
	}
}

// TestClaudeResumeKeepsInterveningChanges covers the three interleavings of a resumed Claude start with a pick or an
// ultracode dismissal written meanwhile, in one table with a shared fixture. One row goes through the real Claude start
// entry and blocks inside host tab creation; the others drive the record lock and the blocked persistence commit. The
// field/identity rules themselves are tested in sessionexec/record.
func TestClaudeResumeKeepsInterveningChanges(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000031"
	at := record.NewStartPlace(recordwire.StartHost{Pane: "w1:p1"}, nil, nil)
	base := time.Unix(100, 0).UTC()
	pick := func(add time.Duration, model string) *recordwire.QueuedModel {
		return &recordwire.QueuedModel{QueuedModel: proto.QueuedModel{Model: model, At: base.Add(add)}}
	}
	seedRow := func(n *Node, model *recordwire.QueuedModel) {
		recordtest.Set(n.state, id, recordtest.Row{Launcher: "claude", Cwd: "/w", StartedAt: base, DispatchReadonly: true, PendingModel: model})
	}
	// persistRow checks the start write equals the in-memory row at commit time and captures it.
	persistRow := func(s *record.Store, captured *recordtest.Row) {
		recordtest.OnSave(s, func(wantID string, v recordtest.Row) {
			if wantID != id {
				return
			}
			if cur, ok := recordtest.Get(s, wantID); !ok || !reflect.DeepEqual(v, cur) {
				t.Errorf("the start write %+v differs from the in-memory row %+v", v, cur)
			}
			*captured = v
		})
	}
	startClaude := func(n *Node, p *record.ResumePick) bool {
		return n.state.StartClaude(id, func(string) string { return id }, at,
			"claude", "/w", recordwire.TerminalExecution{Model: "claude"}, modelhttp.Source{}, recordwire.ClaudeStart{Readonly: true}, p)
	}
	bookWith := func(n *Node, model *recordwire.QueuedModel) *modelpool.TerminalPicks {
		sh := n.books().Picks()
		if model != nil {
			sh.Queue(id, model)
		}
		return sh
	}

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"duringNewTab/realEntry", func(t *testing.T) {
			// The real Claude start entry blocks inside the host's tab creation while the selection is changed and the
			// ultracode prompt dismissed; the pre-tab capture must win on release.
			n, f, home := herdrNode(t)
			if err := n.writeClaudeConfig(); err != nil {
				t.Fatal(err)
			}
			withLoginShellConfigDir(t, "", true)
			withShellLaunchers(t)
			cwd := mkdir(t, filepath.Join(home, "proj"))
			writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour),
				`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"hi"},"uuid":"u1"}`)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{}}})
			s := n.state
			recordtest.Set(s, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, StartedAt: base,
				PendingModel: pick(time.Second, "opus"), DispatchReadonly: true})
			f.reply("workspace.list", map[string]any{"workspaces": []any{}})
			entered := make(chan struct{})
			release := make(chan struct{})
			var enterOnce sync.Once
			f.handle("workspace.create", func(map[string]any) any {
				enterOnce.Do(func() { close(entered) })
				<-release
				return map[string]any{
					"workspace": map[string]any{"workspace_id": "w7"},
					"tab":       map[string]any{"tab_id": "w7:t1"},
					"root_pane": map[string]any{"pane_id": "w7:p1"},
				}
			})
			var mu sync.Mutex
			released := false
			written := make(chan recordtest.Row, 1)
			var firstOnce sync.Once
			recordtest.OnSave(s, func(wantID string, v recordtest.Row) {
				if wantID != sidA {
					return
				}
				mu.Lock()
				open := released
				mu.Unlock()
				if !open {
					return
				}
				firstOnce.Do(func() {
					if cur, ok := recordtest.Get(s, wantID); !ok || !reflect.DeepEqual(v, cur) {
						t.Errorf("the start write %+v differs from the in-memory row %+v", v, cur)
					}
					written <- v
				})
			})
			startCtx, cancelStart := context.WithCancel(t.Context())
			defer cancelStart()
			reqDone := make(chan error, 1)
			go func() {
				launch, err := n.launcherFor(n.startKind(startCtx))
				if err != nil {
					reqDone <- err
					return
				}
				_, err = n.claudeOwner("claude").Start(&claudeStartRequest{
					Ctx: startCtx, Cwd: cwd, Launcher: "claude", Resume: sidA,
					ResumeWithTranscript: true, Launch: launch,
					Execution: modelExecution{Model: "claude"},
				})
				reqDone <- err
			}()
			select {
			case <-entered:
			case err := <-reqDone:
				t.Fatalf("the start returned before tab creation: %v", err)
			case <-time.After(5 * time.Second):
				select {
				case err := <-reqDone:
					t.Fatalf("the start did not reach tab creation: %v", err)
				default:
					t.Fatal("the start did not reach tab creation")
				}
			}
			b := pick(2*time.Second, "opus")
			if !s.QueueModel(sidA, b) {
				t.Fatal("queue replacement failed")
			}
			if !s.SetUltracode(sidA, recordwire.Ultracode{Since: base, Value: new(recordwire.UltracodeSwitch(true)), LostDismissed: true}) {
				t.Fatal("ultracode dismiss failed")
			}
			mu.Lock()
			released = true
			mu.Unlock()
			close(release)
			var row recordtest.Row
			select {
			case row = <-written:
			case <-time.After(10 * time.Second):
				t.Fatal("the start did not write its record after tab creation")
			}
			cancelStart()
			select {
			case err := <-reqDone:
				if err != nil {
					t.Logf("the start ended after the record write: %v", err)
				}
			case <-time.After(5 * time.Second):
				// The start may still be in shell readiness against the fake host; the record write under test is done.
			}
			if !samePick(row.PendingModel, b) {
				t.Fatalf("the newer instance was failed or replaced: %+v", row.PendingModel)
			}
			if row.Ultracode == nil || !row.Ultracode.LostDismissed || row.Ultracode.LostAt != nil {
				t.Fatalf("the dismissed prompt was revived: %+v", row.Ultracode)
			}
			if !row.DispatchReadonly {
				t.Fatal("the read-only permission was weakened")
			}
		}},
		{"waitingForRecordWrite/replaced", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			sh := bookWith(n, a)
			p := n.resumeSelection(id, record.PickClaim{})
			b := pick(2*time.Second, "opus")
			sh.Queue(id, b) // book changes before the record lock is taken
			var sent recordtest.Row
			persistRow(n.state, &sent)
			clear := startClaude(n, p)
			got, ok := recordtest.Get(n.state, id)
			if !ok {
				t.Fatal("the memory pick start created no row")
			}
			if got.PendingModel != nil {
				t.Fatalf("the stored pick was written: %+v", got.PendingModel)
			}
			mem := sh.Queued(id)
			if mem != b || mem.Error != "" {
				t.Fatalf("the shared book kept %p, want the newer pointer %p", mem, b)
			}
			if clear {
				n.books().Picks().SettleResume(id, p)
			}
		}},
		{"waitingForRecordWrite/cancelled", func(t *testing.T) {
			n, _ := testNode(t)
			sh := bookWith(n, pick(time.Second, "opus"))
			p := n.resumeSelection(id, record.PickClaim{})
			sh.Queue(id, nil) // book changes before the record lock is taken
			var sent recordtest.Row
			persistRow(n.state, &sent)
			startClaude(n, p)
			got, ok := recordtest.Get(n.state, id)
			if !ok || got.PendingModel != nil {
				t.Fatalf("cancellation not inherited: ok=%v model=%+v", ok, got.PendingModel)
			}
			mem := sh.Queued(id)
			if mem != nil {
				t.Fatalf("the cancelled memory pick stayed: %+v", mem)
			}
		}},
		{"waitingForRecordWrite/unchanged", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			sh := bookWith(n, a)
			p := n.resumeSelection(id, record.PickClaim{})
			var sent recordtest.Row
			persistRow(n.state, &sent)
			clear := startClaude(n, p)
			got, ok := recordtest.Get(n.state, id)
			if !ok || got.PendingModel == nil || got.PendingModel.Error == "" {
				t.Fatalf("the captured memory pick was not failed: ok=%v %+v", ok, got.PendingModel)
			}
			if !clear {
				t.Fatal("the committed failed pick should report as clearable")
			}
			n.books().Picks().SettleResume(id, p)
			left := sh.Queued(id)
			if left != nil {
				t.Fatal("the settled memory pick was not removed")
			}
		}},
		{"afterRecordCommit", func(t *testing.T) {
			n, _ := testNode(t)
			a := pick(time.Second, "opus")
			seedRow(n, a)
			_, claim, _ := n.state.ResumeRead(id)
			p := n.resumeSelection(id, claim)
			committed := make(chan struct{})
			release := make(chan struct{})
			var sent recordtest.Row
			recordtest.OnSave(n.state, func(_ string, v recordtest.Row) {
				sent = v
				close(committed)
				<-release
			})
			done := make(chan bool, 1)
			go func() { done <- startClaude(n, p) }()
			<-committed
			other, _ := testNode(t)
			other.carriedBooks = n.books()
			sh := n.books().Picks()
			b := pick(2*time.Second, "opus")
			other.switching().QueueModel(id, b) // the other connection writes through the shared switch book
			sh.ObserveQueued(id, b.At, proto.StatusWorking)
			close(release)
			clear := <-done
			if sent.PendingModel == nil || sent.PendingModel.Error == "" || sent.PendingModel.Model != "opus" {
				t.Fatalf("the commit write did not carry only the captured failed pick: %+v", sent.PendingModel)
			}
			if cur, ok := recordtest.Get(n.state, id); !ok || !reflect.DeepEqual(sent, cur) {
				t.Fatalf("the commit write %+v differs from the in-memory row %+v", sent, cur)
			}
			if !clear {
				t.Fatal("the committed failed pick should report as clearable")
			}
			n.books().Picks().SettleResume(id, p) // late cleanup must leave the newer instance and its retry
			if sh.Queued(id) != b {
				t.Fatalf("the newer memory pick was removed: %+v", sh.Queued(id))
			}
			if rested, _ := sh.ObserveQueued(id, b.At, proto.StatusIdle); !rested {
				t.Fatal("the newer retry was removed: its last status is forgotten")
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

// samePick says whether got is a pick as made, and not one a start failed.
func samePick(got, made *recordwire.QueuedModel) bool {
	return got != nil && got.Model == made.Model && got.At.Equal(made.At) && got.Error == ""
}

// loosened names the restrictions of old that v no longer holds.
func loosened(old, v recordtest.Row) (fields []string) {
	for field, loose := range map[string]bool{
		"DispatchReadonly":         old.DispatchReadonly && !v.DispatchReadonly,
		"EnforceReadonlyRuntime":   old.EnforceReadonlyRuntime != "" && v.EnforceReadonlyRuntime != old.EnforceReadonlyRuntime,
		"EnforceReadonlyOSSandbox": old.EnforceReadonlyRuntime != "" && !old.EnforceReadonlyOSSandbox && v.EnforceReadonlyOSSandbox,
		"BoundaryConstraints":      !proto.MergeBoundaryConstraints(old.BoundaryConstraints, v.BoundaryConstraints).Equal(v.BoundaryConstraints),
		"RemoteAgent":              old.RemoteAgent && !v.RemoteAgent,
		"Visitor":                  old.Visitor && !v.Visitor,
		"Guest":                    old.Guest != nil && (v.Guest == nil || len(old.Guest) == 0 && len(v.Guest) > 0),
		"GuestKind":                old.GuestKind != "" && v.GuestKind == "" || record.SpecificGuestKind(old.GuestKind) != "" && record.SpecificGuestKind(v.GuestKind) == "",
	} {
		if loose {
			fields = append(fields, field)
		}
	}
	return fields
}

// What a session's record says of the pane it left stays when another one takes it over: the list, a resume and a block
// go by it. The list's interrupted, the resume's host and its mode are in their own tests.
func TestARecordKeepsThePaneItsSessionLeft(t *testing.T) {
	n, _, home := herdrNode(t)
	pane := herdr.QualifyID("work", "w1:p1")
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: home, RuntimeAssistant: true})
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "claude", Cwd: home})
	n.bindPaneSeen(pane, sidA, time.Now) // the user took the assistant's conversation into a terminal
	recordtest.Edit(n.state, sidA, func(v *recordtest.Row) bool { v.PersonaTab = true; return true })
	n.bindPaneSeen(pane, sidB, time.Now)
	n.updatePersonaTabOnSessionMove(t.Context(), n.hosts.Get(host.Herdr).(*herdrHost), pane, sidA, sidB)
	if st, _ := recordtest.Get(n.state, sidB); !st.PersonaTab {
		t.Error("the tab's mark did not go on to the session that has it now")
	}
	n.herdrBlocked.SetNames([]string{"work"})
	if !n.herdrSessionIDBlocked(sidA) || n.isAssistantSession(sidA) {
		t.Errorf("blocked %v, an assistant's %v", n.herdrSessionIDBlocked(sidA), n.isAssistantSession(sidA))
	}
}

// However binds cross, a bound session's record names its pane, the hub was sent that record last and a restart from what
// it was sent restores the same bindings. A bind that changes nothing writes nothing.
// A scan writes later, by then out of date maybe; a start record it hands over keeps all that it restricts.
func TestRestartRestoresTheBindings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n, now, sent := &Node{state: newRecords()}, time.Unix(1e9, 0), map[string]recordtest.Row{}
		clock := func() time.Time { now = now.Add(time.Second); return now } // read while the binding is made or looked at
		type write struct {
			pane, id string
			do       func()
		}
		var late []write
		handed, sessions := map[string][]recordtest.Row{}, []string{sidA, sidB, sidC, "cursor-cli-" + sidA} // the last has no record
		for i, id := range []string{sidA, sidB, sidC} {
			recordtest.Set(n.state, id, recordtest.Row{Launcher: "claude", StartedAt: now.Add(-time.Duration(i) * time.Minute)})
		}
		for step := range rapid.IntRange(1, 15).Draw(t, "steps") {
			recordtest.OnSave(n.state, func(id string, v recordtest.Row) { sent[id] = v })
			var both sync.WaitGroup
			for range 2 {
				pane, id := rapid.SampledFrom([]string{"w1:p1", "w1:p2"}).Draw(t, "pane"), rapid.SampledFrom(sessions).Draw(t, "session")
				switch op := rapid.SampledFrom([]string{"bind", "scan", "scan a start", "write"}).Draw(t, "op"); {
				case op == "bind":
					both.Go(func() { n.bindPaneSeen(pane, id, clock) })
				case op == "write" && len(late) > 0:
					i := rapid.IntRange(0, len(late)-1).Draw(t, "which")
					both.Go(late[i].do)
					late = slices.Delete(late, i, i+1)
				case op != "write":
					both.Wait() // what it finds is of now
					n.panes.ReleaseIf(n.paneGrants(), n.panes.View().PaneOf(id, ""), id)
					start := ""
					matchedAtScan := false
					if op == "scan a start" {
						old, st := fmt.Sprintf("pi-%d", step), recordtest.Row{Launcher: "pi", Pane: pane, StartedAt: clock(), DispatchReadonly: rapid.Bool().Draw(t, "readonly"),
							BoundaryConstraints: rapid.SampledFrom([]*proto.BoundaryConstraints{nil, {NoOutwardSend: true}, {NoGitPushMerge: true}}).Draw(t, "boundary")}
						recordtest.Put(n.state, old, st)
						relabelPane(n, pane, old)
						start = old
						matchedAtScan = st.Pane == pane
						handed[id] = append(handed[id], st)
					}
					left := relabelPane(n, pane, id)
					late = append(late, write{pane, id, func() {
						if start == "" || !n.state.TransferPaneStart(id, pane, start, matchedAtScan, clock, n.observePlacement, left) {
							n.state.RecordPaneMove(id, pane, clock, n.observePlacement, left)
						}
					}})
				}
			}
			both.Wait()
			hub := newRecords()
			recordtest.Load(hub, sent)
			recordtest.OnSave(n.state, func(id string, _ recordtest.Row) { t.Fatalf("wrote %s for a binding that did not change", id) })
			waits := func(pane, id string) bool {
				return slices.ContainsFunc(late, func(w write) bool { return w.pane == pane || w.id == id })
			}
			for id, starts := range handed {
				for _, st := range starts {
					if lost := loosened(st, sent[id]); len(lost) > 0 && !waits("", id) {
						t.Fatalf("%s lost %v of the starts it took over", id, lost)
					}
				}
			}
			for pane, id := range maps.Collect(n.panes.View().All()) {
				if v, recorded := recordtest.Get(n.state, id); !recorded || waits(pane, id) {
					continue // nothing to restore it from, or a scan has not written yet
				} else if v.Pane != pane || !reflect.DeepEqual(sent[id], v) || hub.Panes()[pane] != id {
					t.Fatalf("%s runs %s: recorded in %q, sent %q, restored %s", pane, id, v.Pane, sent[id].Pane, hub.Panes()[pane])
				}
				n.bindPaneSeen(pane, id, time.Now)
			}
		}
	})
}

// Wherever the scan that names a start's session falls among what the start writes, also at the same moment, the session has
// all that the start and its own record before restrict, in memory and as the hub was sent it last.
func TestStartWritesFollowTheScan(t *testing.T) {
	limits := []*proto.BoundaryConstraints{nil, {NoOutwardSend: true}, {NoGitPushMerge: true}, {NoFileWrites: true, NoOutwardSend: true}}
	taints := []*proto.ContentTaint{nil, {SourceClass: proto.TaintSourceWeb}}
	rapid.Check(t, func(t *rapid.T) {
		const pane, fallback, real = "w1:p2", "omp-w1-p2", sidA
		sent := map[string]recordtest.Row{}
		n := &Node{state: newRecords()}
		recordtest.OnSave(n.state, func(id string, v recordtest.Row) { sent[id] = v })
		row := func(name string) recordtest.Row {
			return recordtest.Row{Launcher: name, Pane: pane, StartedAt: time.Unix(1e9, 0), DispatchReadonly: rapid.Bool().Draw(t, name+" readonly"),
				Visitor: rapid.Bool().Draw(t, name+" visitor"), BoundaryConstraints: rapid.SampledFrom(limits).Draw(t, name+" limits")}
		}
		var want []recordtest.Row
		if rapid.Bool().Draw(t, "known") {
			known := row("known")
			recordtest.Put(n.state, real, known)
			want = append(want, known)
		}
		start, visitor, limit, taint := row("omp"), rapid.Bool().Draw(t, "marked"), rapid.SampledFrom(limits).Draw(t, "limits"), rapid.SampledFrom(taints).Draw(t, "taint")
		start.BoundaryConstraints = nil // a start has none of its own: they are set on its record next
		want = append(want, start, recordtest.Row{Visitor: visitor, BoundaryConstraints: limit})
		var late func()
		scan := func() {
			n.mu.Lock()
			defer n.mu.Unlock()
			left := n.panes.View().Session(pane)
			plan := seedPlan(n, map[string]host.Agent{real: {PaneID: pane}}, map[string]bool{}).WithRelabel(pane, real).WithAlias(fallback, panes.NewAlias(real, pane))
			n.panes.CommitScan(seedGrants{n.paneGrants()}, plan)
			late = func() { n.state.TransferPaneStart(real, pane, fallback, false, time.Now, n.observePlacement, left) }
		}
		asked := &proto.Session{SessionID: fallback}
		writes := []func(){
			func() {
				n.state.StartClaude(fallback, n.resolveAlias, record.NewStartPlace(recordwire.StartHost{Pane: pane}, nil, nil), start.Launcher, "/w",
					recordwire.TerminalExecution{}, modelhttp.Source{}, recordwire.ClaudeStart{Readonly: start.DispatchReadonly, Visitor: start.Visitor}, nil)
			},
			func() {
				_ = n.noteUnisolatedVisitorStart(map[string]bool{}, visitor, &proto.Session{SessionID: fallback}, nil, "omp")
			},
			func() { n.applySessionContentTaint(fallback, taint, false) },
			func() { n.applySessionBoundaryConstraints(fallback, limit) },
			func() { n.state.IdentifyStart(asked, n.resolveAlias, "op") },
			func() { n.state.ConfirmCreation(asked, n.resolveAlias, "creation", "incarnation", "todo_1") },
			func() { n.state.AttachParent(asked, n.resolveAlias, sidB, "", "dispatch") },
		}
		at, written := rapid.IntRange(0, len(writes)-1).Draw(t, "scan at"), rapid.IntRange(0, len(writes)).Draw(t, "written after")
		for i, write := range writes {
			var both sync.WaitGroup
			if i == at {
				both.Go(scan)
			}
			both.Go(write)
			both.Wait()
			if late != nil && written <= i {
				late()
				late = nil
			}
		}
		if late != nil {
			late()
		}
		got, _ := recordtest.Get(n.state, real)
		for _, w := range want {
			if lost := loosened(w, got); len(lost) > 0 {
				t.Fatalf("lost %v of %+v", lost, w)
			}
		}
		if got.StartOpID != "op" || got.CreationID != "creation" || got.TodoCreationID != "todo_1" || got.ParentSessionID != sidB {
			t.Fatalf("lost who asked for the start: %+v", got)
		}
		if got.Launcher != "omp" || taint.Active() && !got.ContentTaint.Active() || !reflect.DeepEqual(got, sent[real]) {
			t.Fatalf("recorded %+v, sent %+v", got, sent[real])
		}
	})
}

// Two records can name one pane. After a restart it is the session's that was bound there last, whichever started later. A
// session not up yet, or one of the node's own processes, was not seen to run in the pane.
func TestRestartRestoresTheLastBinding(t *testing.T) {
	n, now := &Node{state: newRecords()}, time.Now()
	recordtest.Set(n.state, sidA, recordtest.Row{Pane: "w1:p1", StartedAt: now.Add(-2 * time.Hour), RanAt: now.Add(-time.Minute).Unix()})
	recordtest.Set(n.state, sidB, recordtest.Row{Pane: "w1:p1", StartedAt: now.Add(-3 * time.Hour), RanAt: now.Add(-time.Hour).Unix()})
	recordtest.Set(n.state, sidC, recordtest.Row{})
	n.bindPaneSeen("w1:p1", sidC, func() time.Time { return time.Time{} })
	n.processes.Register(sidC, "", testProc(agentexec.ProcessStart{ID: sidC}))
	n.state.RecordPaneMove(sidC, "w1:p1", time.Now, n.observePlacement)
	if n.bindPaneSeen("w1:p2", sidC, time.Now); recordtest.Of(n.state, sidC).RanAt != 0 {
		t.Fatalf("recorded as run at %d", recordtest.Of(n.state, sidC).RanAt)
	}
	for _, id := range []string{sidB, sidA} {
		n.bindPaneSeen("w1:p1", id, time.Now)
		for range 20 { // a map's order
			if got := n.state.Panes()["w1:p1"]; got != id {
				t.Fatalf("restored %s, want %s, bound last", got, id)
			}
		}
	}
}

// The second pane is bound while the first bind is not through yet: the record names the second, as the node does.
func TestBindsOfOneSessionAreRecordedInTheirOrder(t *testing.T) {
	f := newOrcaCloseFixture(t)
	n := f.n
	recordtest.Put(n.state, sidB, recordtest.Row{Launcher: "claude", Cwd: f.cwd})
	f.h.mu.Lock() // the bind stops here, at the old session's Orca mark
	first := make(chan struct{})
	go func() { n.bindPaneSeen(f.owner.Pane, sidB, time.Now); close(first) }()
	waitFor(t, "the first binding", func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.panes.View().Session(f.owner.Pane) == sidB })
	n.bindPaneSeen("w1:p9", sidB, time.Now)
	f.h.mu.Unlock()
	<-first
	if st, _ := recordtest.Get(n.state, sidB); st.Pane != "w1:p9" || n.panes.View().Session("w1:p9") != sidB {
		t.Fatalf("recorded in %q, bound in w1:p9", st.Pane)
	}
}

// A tab that opens under the id of a pane an older session is being bound to is nobody's: the record written for that
// binding goes with it, and a restart does not bring the older session back.
func TestANewTabForgetsABindingUnderWay(t *testing.T) {
	const pane = "w1:p1"
	n := &Node{state: newRecords()}
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude"})
	var forgotten chan struct{}
	n.bindPaneSeen(pane, sidA, func() time.Time { // bound, its record not written yet
		forgotten = crossing(func() { n.forgetPane(pane) })
		return time.Now()
	})
	<-forgotten
	if saved := n.state.Panes()[pane]; saved != "" || n.panes.View().Session(pane) != "" {
		t.Fatalf("the new tab is %q's, and after a restart %q's", n.panes.View().Session(pane), saved)
	}
}

func TestLoadReconcilesKeepsUnconfirmedWrite(t *testing.T) {
	sd := resident.NewStateDirty()
	s := newRecords()
	local := recordtest.Row{Launcher: "claude", Cwd: "/a", Model: "new",
		DispatchReadonly: true, EnforceReadonlyRuntime: "agy"}
	version := resident.RecordState(sd, "s", local)
	var sent recordtest.Row
	var sentVersion uint64
	sd.NextConnEpoch()
	var remote record.StateBatch
	if err := json.Unmarshal([]byte(`{"s":{"launcher":"claude","cwd":"/a","model":"old","started_at":"0001-01-01T00:00:00Z"}}`), &remote); err != nil {
		t.Fatal(err)
	}
	s.Reconcile(remote,
		sd, resident.StateMatchesRemote, func(id string, v record.Saved, ver, epoch uint64) {
			if id == "s" {
				sent, sentVersion = recordtest.Decode(v), ver
				if epoch != 1 {
					t.Fatalf("conn epoch = %d, want 1", epoch)
				}
			}
		})
	if sent.Model != "new" || !sent.DispatchReadonly || sent.EnforceReadonlyRuntime != "agy" || sentVersion != version {
		t.Fatalf("unconfirmed write was overwritten or not resent: %+v version=%d", sent, sentVersion)
	}
	cur, ok := recordtest.Get(s, "s")
	if !ok || cur.Model != "new" || !cur.DispatchReadonly || cur.EnforceReadonlyRuntime != "agy" {
		t.Fatalf("merged record loosened the pending write: %+v ok=%v", cur, ok)
	}
}
