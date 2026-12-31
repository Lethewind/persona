package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The operations of a session that is switched to another launcher or engine, or cleared, and of a switch that failed.

// Snapshot is a session's record as an operation read it before it started over, with the instances the record held: a
// pick, a switch or an observation that is another one afterwards was written meanwhile. Only the store reads it back.
type Snapshot struct {
	of  string
	was row
}

// Snapshot reads session id's record for an operation that may put it back. The zero record stands for none.
func (s *Store) Snapshot(id string) (*Snapshot, bool) {
	if s == nil {
		return &Snapshot{of: id}, false
	}
	v, ok := s.readRow(id)
	return &Snapshot{of: id, was: v}, ok
}

// View is the record as it was read.
func (b *Snapshot) View() View { return View{id: b.of, row: b.was} }

// Cleared is the conversation Clear Context replaces: the new one keeps its identity in Persona.
type Cleared struct {
	title string
	old   row
}

// Clear is what a conversation titled title takes over from b.
func (b *Snapshot) Clear(title string) *Cleared { return &Cleared{title: title, old: b.was} }

// RetryStart is the one-shot credential of a same-id clear start and its rollback. It never enters the record; the
// address is shared with the start path so it can report the failed model instance it wrote.
type RetryStart struct {
	before *Snapshot
	failed *recordwire.QueuedModel
}

// Retry is the credential of a start that takes the place of b under the same id.
func (b *Snapshot) Retry() *RetryStart { return &RetryStart{before: b} }

func (r *RetryStart) names(id string) bool { return r != nil && r.before.of == id }

func (r *RetryStart) failWith(failed *recordwire.QueuedModel) {
	if r != nil {
		r.failed = failed
	}
}

// inheritCleared keeps the Agent's identity in Persona without copying conversational state or history.
func (v *row) inheritCleared(c *Cleared) {
	if c == nil {
		return
	}
	v.launch.inheritCleared(c.title, c.old.launch)
	v.pane.inheritCleared(c.old.pane)
	v.access.inheritCleared(c.old.access)
	v.lineage.inheritCleared(c.old.lineage)
}

// keepDuringRetry keeps the independent fields that were written on cur, the record as it is now, since before was
// read. Unchanged ones keep the startup reset. Callers hold persistMu.
func (v *row) keepDuringRetry(cur, before row) {
	v.segment.keepDuringRetry(cur.segment, before.segment)
	v.lineage.keepDuringRetry(cur.lineage, before.lineage)
	v.model.keepDuringRetry(cur.model, before.model)
	v.run.keepDuringRetry(cur.run, before.run)
}

// ClearContext clears the compaction marks of a same-id Clear Context success in one write. The start row kept the
// tasks, model pick and ultracode groups of the current row; groups still equal to the clear snapshot are the ones a
// new conversation would reset, so they are cleared here. Groups changed during the window (including a cancellation)
// stay. An all-empty row still writes once; a missing row writes nothing.
func (s *Store) ClearContext(before *Snapshot) {
	s.update(before.of, func(v *row) bool {
		v.compact.startOver()
		v.segment.resetUnchanged(before.was.segment)
		v.model.resetUnchanged(before.was.model)
		v.run.resetUnchanged(before.was.run)
		return true
	})
}

// LaunchRestore is the fixed launch credential restored after a failed launcher or permission-mode restart: the
// fields the switch owns, and the read-only/boundary evidence merged onto the current row.
// It carries values, never a field-selection instruction or a mutable record pointer.
type LaunchRestore struct {
	launcher            string
	cwd                 string
	startedAt           time.Time
	model               string
	modelFingerprint    string
	modelEffort         string
	modelSource         modelhttp.Source
	planThen            string
	engineRuntime       string
	mcpPolicy           *recordwire.MCPPolicy
	dispatchReadonly    bool
	boundaryConstraints *proto.BoundaryConstraints
	readonlyRuntime     string
	readonlyOSSandbox   bool
}

// LaunchRestore captures the launch fields restored after a failed launcher or mode-restart switch. The MCP policy
// and boundary constraints are copied, so nothing else reaches the captured credential.
func (v View) LaunchRestore() *LaunchRestore {
	r := v.row
	return &LaunchRestore{
		launcher: r.launch.launcher, cwd: r.launch.cwd, startedAt: r.launch.startedAt, model: r.model.model, modelFingerprint: r.model.modelFingerprint,
		modelEffort: r.model.modelEffort, modelSource: r.model.modelSource, planThen: r.mode.planThen, engineRuntime: r.launch.engineRuntime,
		mcpPolicy: recordwire.CloneMCPPolicy(r.launch.mcpPolicy), dispatchReadonly: r.access.dispatchReadonly,
		boundaryConstraints: r.access.boundaryConstraints.Clone(), readonlyRuntime: r.access.enforceReadonlyRuntime, readonlyOSSandbox: r.access.enforceReadonlyOSSandbox,
	}
}

// What a start that goes back to the captured launch reads of it.

func (r *LaunchRestore) Model() string                 { return r.model }
func (r *LaunchRestore) ModelFingerprint() string      { return r.modelFingerprint }
func (r *LaunchRestore) ModelSource() modelhttp.Source { return r.modelSource }
func (r *LaunchRestore) PlanThen() string              { return r.planThen }
func (r *LaunchRestore) DispatchReadonly() bool        { return r.dispatchReadonly }

// UndoLaunchSwitch rolls back a failed launcher/mode-restart switch: the start overwrote the record and did not come up
// on the requested launcher, so the listed launch fields of restore (the credential captured for this same id) are put
// back onto the row as it is now, restrictions merge, and a failed switch is dropped. With no record
// before the start, only the original launcher and cleared model/fingerprint are restored.
func (s *Store) UndoLaunchSwitch(id string, restore *LaunchRestore, had bool, launcher string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	v, ok := s.rows[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	if had {
		v.launch.restore(restore)
		v.model.restore(restore)
		v.mode.restore(restore)
		v.access.restore(restore)
	} else {
		v.launch.setLauncher(launcher, true)
		v.model.startOver()
	}
	s.storeAndUnlock(id, v)
}

// AdoptSwitch takes what a launcher switch carried out on another connection wrote of a session
// (switchflow/book.go), and writes it through this connection's hub: the fields the switch owns (launcher, model,
// directory and the engine runtime whose start it is, start time, plan mode, pane, pending switch, the conversation's
// earlier stretches and a handoff waiting for the next message) over this connection's record, the rest of it as this
// connection has it (an ultracode observation the new claude's hooks made on this connection); the whole copy when there
// is no record.
func (s *Store) AdoptSwitch(saved Saved) {
	id, v := saved.session, saved.saved
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if _, revoked := s.revokedGuests[id]; revoked || id == "" {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.rows[id]; ok {
		v.keepLaunchMetadata(cur)
		cur.launch.takeSwitch(v.launch)
		cur.model.takeSwitch(v.model)
		cur.mode.takeSwitch(v.mode)
		cur.pane.takeSwitch(v.pane)
		cur.access.takeSwitch(v.access)
		cur.segment.takeSwitch(v.segment)
		v = cur
	}
	s.storeAndUnlock(id, v)
}

// UndoEngineSwitch rolls back an engine-switch or Clear Context failure. With a record before the start (had), the
// original row copy is put back through the startup-replacement path, keeping tasks, placement, model pick and
// ultracode edits written meanwhile; without one, history and pending switch are cleared. The retry credential names
// the same-id Clear Context attempt whose own failed model marker is undone with the launch.
func (s *Store) UndoEngineSwitch(before *Snapshot, had bool, retry *RetryStart) {
	id := before.of
	if !had {
		s.update(id, func(v *row) bool { return v.model.withdrawSwitch() })
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	cur, exists := s.rows[id]
	merged, ok := s.preserveLocked(id, before.was.clone())
	if !ok {
		s.mu.Unlock()
		return
	}
	if exists && retry.names(id) {
		// The failed marker this same start wrote is part of the launch rollback. Normalize the current row only for
		// that exact marker so keepDuringRetry sees the snapshot pair.
		cur.model.withdrawFailure(retry.failed, retry.before.was.model)
		merged.keepDuringRetry(cur, retry.before.was)
	}
	s.indexStartAlias(id, merged.launch.launchTranscript)
	s.storeAndUnlock(id, merged)
}

// SettleEngineSwitchTarget writes the switch outcome onto an existing target row and reports whether it existed.
func (s *Store) SettleEngineSwitchTarget(id string, t recordwire.SwitchTarget) bool {
	return s.update(id, func(v *row) bool {
		v.model.arrive(t)
		v.access.limit(t.DispatchReadonly, t.Boundary)
		return true
	})
}

// RecordSwitchStart stores the switch-start row: directory/time, observed model pair/mode, and a parked resume's instructions/start time.
func (s *Store) RecordSwitchStart(id string, t recordwire.SwitchStart) {
	mode, _ := SwitchStartAppMode(t.Mode)
	s.put(id, row{
		launch: launchedAt(t.Launcher, t.Cwd, SwitchStartStartedAt(t.StartedAt, true, time.Now().UTC())), pane: openedIn(t.Pane),
		model: switchedModel(t.Model, t.Effort, t.Legs), access: limited(t.Readonly, t.Boundary),
		lineage: instructed(t.Instructions, "", t.InstructionChannel), mode: startedMode(mode, ""),
	})
}

// ReleaseEngineSession clears the history, switch and handoff of the session switched away from, and its pane only
// while it still names the switch pane; the caller decides the session is still being yielded.
func (s *Store) ReleaseEngineSession(id, pane string) {
	s.update(id, func(v *row) bool {
		v.model.release()
		v.pane.leave(pane)
		return true
	})
}

// RememberAgySwitchLeg stores the start facts of the durable agy conversation leg a switch came from.
func (s *Store) RememberAgySwitchLeg(id string, l recordwire.SwitchLeg) {
	s.put(id, row{launch: launchedAt(l.Launcher, l.Cwd, l.StartedAt), model: modelOf(l.Model, l.Effort), mode: startedMode(l.Mode, ""),
		access: limited(l.Readonly, l.Boundary.Clone())})
}

// SwitchStartStartedAt keeps the previous start time of the same conversation, else starts now.
func SwitchStartStartedAt(previous time.Time, hadPrevious bool, now time.Time) time.Time {
	if hadPrevious && !previous.IsZero() {
		return previous
	}
	return now
}

// SwitchStartAppMode names the explicit plan/bypass mode a switch start records; other modes leave it unset.
func SwitchStartAppMode(mode string) (string, bool) {
	if mode == proto.ModePlan || mode == proto.ModeBypass {
		return mode, true
	}
	return "", false
}
