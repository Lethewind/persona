package record

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// The operations of a session that starts, forks or resumes: each makes the whole record of one, over which put and
// storeLocked keep what an existing one says.

// admit tightens v by what an accepted start proves and fills in the launcher and directory v lacks. The accept
// operations below run while the runtime registry is locked: no connection has the session before its record is limited.
func (v *row) admit(st recordwire.AcceptedStart) bool {
	changed := cmp.Or(v.access.admit(st), v.launch.fill(st.Launcher, st.Cwd))
	if st.HasTaskInstructions {
		changed = v.lineage.instruct(st.TaskInstructions, st.TaskInstructionChannel) || changed
	}
	return changed
}

// AcceptStart records a runtime's new session: the first transcript it names stays, and engine is for a record made here.
func (s *Store) AcceptStart(id string, st recordwire.AcceptedStart, transcript, engine string) {
	if s.update(id, func(v *row) bool {
		first := v.launch.launchTranscript == ""
		if first {
			s.indexStartAlias(id, transcript)
		}
		clearModel := st.Model == "" && (st.KeepDefaultModel || st.InsteadModel != "")
		return cmp.Or(v.admit(st), v.model.accept(st.Model, st.Effort, clearModel), v.launch.name(transcript))
	}) {
		return
	}
	v := row{launch: acceptedLaunch(engine, transcript, time.Now().UTC()), model: modelOf(st.Model, st.Effort)}
	v.admit(st)
	s.put(id, v)
}

// AcceptAgyStart records a new Antigravity session. A managed launcher replaces the record's unless a runtime is bound.
func (s *Store) AcceptAgyStart(id string, st recordwire.AcceptedStart, mode string, asked, degraded bool, src modelhttp.Source, managed bool) {
	if s.update(id, func(v *row) bool {
		admitted := v.admit(st)
		return cmp.Or(admitted, v.model.acceptPicked(st.Model, st.Effort), v.mode.accept(mode, asked, degraded),
			v.launch.setLauncher(st.Launcher, managed && v.access.enforceReadonlyRuntime == ""), v.model.setSource(src, src.Role != ""))
	}) {
		return
	}
	v := row{launch: launchedAt("", "", time.Now().UTC()), model: sourcedModel(st.Model, st.Effort, src), mode: degradedMode(mode, degraded)}
	v.admit(st)
	s.put(id, v)
}

// AcceptAgyResume records what a resumed Antigravity session proved; one that proved nothing gets no record.
func (s *Store) AcceptAgyResume(id string, st recordwire.AcceptedStart, src modelhttp.Source) {
	now := time.Now().UTC()
	initial := row{launch: launchedAt(st.Launcher, st.Cwd, now), model: sourcedModel("", "", src)}
	initial.admit(st)
	s.updateOrCreate(id, initial, func(v *row) bool {
		return cmp.Or(v.admit(st), v.model.setSource(src, src.Role != ""), v.launch.stampStart(now))
	})
}

// AcceptReadonlyAssistant records a read-only assistant's start. An origin the record knows stays.
func (s *Store) AcceptReadonlyAssistant(id string, st recordwire.AcceptedStart, main bool, origin string, originKnown bool) {
	now := time.Now().UTC()
	s.updateOrCreate(id, row{send: cameFrom(origin, false)}, func(v *row) bool {
		return cmp.Or(v.admit(st), v.send.markRuntimeAssistant(true), v.send.setMain(main), v.send.learnOrigin(origin, originKnown),
			v.launch.stampStart(now))
	})
}

// ReserveStart records an async start when it is answered: the model it asked for and the policy it will run with. Nothing
// runs yet, so it names no pane.
func (s *Store) ReserveStart(id string, r recordwire.Reservation, at time.Time, policy recordwire.MCPPolicy) {
	s.put(id, row{launch: reservedLaunch(r, at, policy), model: modelOf(r.Model, ""), access: visiting(r.Visitor), lineage: reservedTask(r)})
}

// StartPlace is where a terminal start put its Agent and what it goes on from, as proved before the record is written.
type StartPlace struct {
	at      recordwire.StartHost
	cleared *Cleared
	retry   *RetryStart
}

// NewStartPlace is where at says the start is. cleared is the conversation Clear Context replaces, nil for none; retry
// the credential of a same-id clear or restart, nil for an ordinary start.
func NewStartPlace(at recordwire.StartHost, cleared *Cleared, retry *RetryStart) StartPlace {
	return StartPlace{at: at, cleared: cleared, retry: retry}
}

// startTerminal records v, a start that has its pane, under the id its session has now (current), which it returns. The
// record before, of which at keeps what stays, and the write are of that one id, with no move between them.
// pick is non-nil for a resumed Claude start: the fields that belong to a later writer are inherited from the row as
// read under P, and only the pre-tab pick still current is marked failed. The second return reports that the failed pick
// was committed and may be settled out of the switch book.
func (s *Store) startTerminal(id string, current func(string) string, place StartPlace, v row, pick *ResumePick) (string, bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	id = current(id)
	prev, had := s.readRow(id)
	var failed *recordwire.QueuedModel
	if pick != nil {
		// Inherit the current row's values at write time, not the snapshot read before the tab opened.
		v.launch.resumeFrom(prev.launch)
		v.model.resumeFrom(prev.model)
		v.lineage.resumeFrom(prev.lineage)
		v.run.resumeFrom(prev.run)
		failed = v.model.failPick(pick, prev.model, id)
	}
	at := place.at
	v.pane.start(at)
	if at.Task != nil {
		v.lineage.place(*at.Task, at.TaskHost, prev.lineage, had)
	}
	if at.SwitchedFrom { // a switch from another engine starts it (switchflow/move.go)
		v.model.switchedFrom(at.Legs)
	}
	v.pane.ownTab(at, prev.pane)
	v.inheritCleared(place.cleared)
	if had && place.retry.names(id) {
		// A same-id clear start must not overwrite tasks, placement, the model pick or ultracode edits written
		// between planning the clear and this write.
		v.keepDuringRetry(prev, place.retry.before.was)
	}
	s.putPersistLocked(id, v)
	if failed == nil {
		return id, false
	}
	place.retry.failWith(failed)
	cur, ok := s.readRow(id)
	return id, ok && cur.model.pendingModel == failed
}

// StartClaude records a Claude start and reports whether its captured pick was committed as failed and may be settled
// in the switch book. pick is the pre-tab pick a resume goes on; nil for an ordinary new start.
func (s *Store) StartClaude(id string, current func(string) string, at StartPlace, launcher, cwd string, e recordwire.TerminalExecution, src modelhttp.Source, c recordwire.ClaudeStart, pick *ResumePick) bool {
	external := pick != nil && !s.OwnsLaunch(id)
	_, clear := s.startTerminal(id, current, at, row{
		launch: claudeLaunch(launcher, cwd, e, c, external, time.Now().UTC()), model: claudeModel(e, c.Effort, src), mode: claudeMode(c),
		access: startAccess(c.Readonly, c.Visitor), lineage: instructed(e.TaskInstructions, c.InstructionFile, c.InstructionChannel),
	}, pick)
	return clear
}

// codexStarted is what a Codex start and its waiting row say alike.
func codexStarted(launcher, cwd string, e recordwire.TerminalExecution, c recordwire.CodexStart) row {
	return row{launch: codexLaunch(launcher, cwd, e.ServiceTier, c.Began), model: modelOf(e.Model, e.Effort),
		access: startAccess(e.Readonly, false), mode: startedMode(c.Mode, c.PlanThen)}
}

// StartCodex records a Codex start whose thread is known.
func (s *Store) StartCodex(id string, current func(string) string, at StartPlace, launcher, cwd string, e recordwire.TerminalExecution, src modelhttp.Source, c recordwire.CodexStart) {
	v := codexStarted(launcher, cwd, e, c)
	channel := ""
	if c.Dedicated {
		channel = "codex"
	}
	v.access.markVisitor(e.Visitor)
	v.model.setSource(src, true)
	v.lineage.instruct(e.TaskInstructions, channel)
	s.startTerminal(id, current, at, v, nil)
}

// StartCodexWait records the waiting row of a Codex opened with no message, for its thread to take.
func (s *Store) StartCodexWait(id string, place StartPlace, launcher, cwd string, e recordwire.TerminalExecution, c recordwire.CodexStart) {
	v := codexStarted(launcher, cwd, e, c)
	v.pane.wait(place.at)
	v.inheritCleared(place.cleared)
	if place.retry.names(id) {
		if cur, had := s.readRow(id); had {
			v.keepDuringRetry(cur, place.retry.before.was)
		}
	}
	s.put(id, v)
}

// StartWorkAgent records a pi, Cursor or Antigravity start; mode is the one its flags started it in.
func (s *Store) StartWorkAgent(id string, current func(string) string, at StartPlace, launcher, cwd, model, effort, mode, title string, src modelhttp.Source) string {
	id, _ = s.startTerminal(id, current, at, row{launch: titledLaunch(launcher, cwd, title, time.Now().UTC()),
		model: sourcedModel(model, effort, src), mode: startedMode(mode, "")}, nil)
	return id
}

// StartOtherAgent records a start the host found by itself. A resume stays in the space it was recorded in.
func (s *Store) StartOtherAgent(id string, current func(string) string, at StartPlace, launcher, cwd, model, effort string, resumed bool) string {
	external := resumed && !s.OwnsLaunch(id)
	if resumed {
		prev, _ := s.readRow(id)
		cwd = KeepSpaceCwd(prev.launch.cwd, cwd)
	}
	id, _ = s.startTerminal(id, current, at, row{launch: resumedLaunch(launcher, cwd, external, time.Now().UTC()), model: modelOf(model, effort)}, nil)
	return id
}

// ResumeCodex records what a Codex thread was resumed with, also when the start was not confirmed: it may be up by now.
func (s *Store) ResumeCodex(id, launcher, cwd, mode, pane string) {
	s.updateOrCreate(id, row{launch: resumedLaunch("", "", !s.OwnsLaunch(id), time.Time{})}, func(v *row) bool {
		v.launch.runOn(launcher, cwd)
		v.mode.resumeIn(mode)
		v.pane.resumeIn(pane)
		return true
	})
}

// TakeOverCodex records a thread another program ran, once its new terminal has it.
func (s *Store) TakeOverCodex(id, launcher, cwd, pane string) {
	s.put(id, row{launch: launchedAt(launcher, cwd, time.Time{}), pane: openedIn(pane)})
}

// StartAgyCompanion records the companion row of an Antigravity pane.
func (s *Store) StartAgyCompanion(id, launcher, cwd, model, effort, mode string, started time.Time) {
	s.put(id, row{launch: launchedAt(launcher, cwd, started), model: modelOf(model, effort), mode: startedMode(mode, "")})
}

// StartLocalGuest records a guest before its process starts, which reads its tools from here.
func (s *Store) StartLocalGuest(id, launcher, cwd, model, fingerprint, effort, kind string, tools []string, web *bool) {
	s.put(id, row{launch: launchedAt(launcher, cwd, time.Time{}), model: printedModel(model, fingerprint, effort), access: guestAccess(kind, tools, web)})
}

// ForkSource samples the immutable fork evidence of a record.
func (v View) ForkSource() recordwire.ForkSource {
	r := v.row
	return recordwire.ForkSource{
		Launcher: r.launch.launcher, Cwd: r.launch.cwd, Model: r.model.model, Fingerprint: r.model.modelFingerprint,
		Effort: r.model.modelEffort, Config: r.launch.configDir, Origin: r.send.origin,
		AppMode: r.mode.appMode, AppEffort: r.mode.appEffort, Supervision: r.send.supervisionInstructions,
		Style: r.send.styleInstructions, Role: r.send.supervisionRole,
		Known: r.send.originKnown, Follows: r.send.followsSetting, Explicit: r.mode.appModeExplicit,
		Dispatch: r.access.dispatchReadonly,
	}
}

func forkModel(from recordwire.ForkSource) modelFields {
	return printedModel(from.Model, from.Fingerprint, from.Effort)
}

// ForkAside creates an assistant side-chat branch row with the source execution settings but no conversation roles.
func (s *Store) ForkAside(id, parent string, from recordwire.ForkSource, mode, effort string, limits recordwire.ForkLimits, at time.Time) {
	s.put(id, row{launch: forkedLaunch(from.Launcher, from.Cwd, from.Config, limits.Policy, at), model: forkModel(from),
		access: forkAccess(from.Dispatch, limits, nil), send: cameFrom(originAside, true), lineage: sideOf(parent), mode: explicitMode(mode, mode != "", effort)})
}

// ForkLocal creates a local (Claude transcript) branch row. assistant rows carry the source supervision identity;
// at is set only for an ordinary branch without a recorded source row.
func (s *Store) ForkLocal(id string, from recordwire.ForkSource, assistant bool, guest []string, limits recordwire.ForkLimits, at time.Time) {
	var send sendFields
	if assistant {
		send = forkedAssistant(from)
	}
	s.put(id, row{launch: forkedLaunch(from.Launcher, from.Cwd, from.Config, limits.Policy, at), model: forkModel(from),
		access: forkAccess(from.Dispatch, limits, guest), send: send})
}

// ForkProfile creates a terminal-profile branch row whose launcher and profile the caller resolved from the source.
func (s *Store) ForkProfile(id string, from recordwire.ForkSource, p recordwire.ForkProfile, guest []string, limits recordwire.ForkLimits) {
	from.Model = p.Model
	s.put(id, row{launch: forkedLaunch(p.Launcher, p.Cwd, p.Config, limits.Policy, time.Time{}), model: forkModel(from),
		access: forkAccess(from.Dispatch, limits, guest), mode: explicitMode(p.Mode, p.Mode != "", p.Effort)})
}

// ForkTranscript creates the offline transcript-copy row for a runtime session that cannot fork itself.
func (s *Store) ForkTranscript(id, launcher, cwd, model string, dispatch bool, limits recordwire.ForkLimits) {
	s.put(id, row{launch: forkedLaunch(launcher, cwd, "", limits.Policy, time.Time{}), model: modelOf(model, ""), access: forkAccess(dispatch, limits, nil)})
}

// ForkRuntimeAssistant records a runtime-native fork whose conversation is an assistant session.
func (s *Store) ForkRuntimeAssistant(id string, from recordwire.ForkSource, fork recordwire.RuntimeFork, limits recordwire.ForkLimits, at time.Time) {
	from.Model = fork.Model
	v := row{launch: forkedLaunch(fork.Launcher, fork.Cwd, "", limits.Policy, at), model: forkModel(from), access: runtimeForkAccess(from, fork, limits),
		mode: explicitMode(from.AppMode, from.Explicit, from.AppEffort), send: cameFrom(from.Origin, true)}
	v.send.markRuntimeAssistant(true)
	s.put(id, v)
}

// ForkRound records a background supervision round's branch of base, which keeps the assistant's identity.
func (s *Store) ForkRound(id, base string, from recordwire.ForkSource, opening *OpeningRecord, at time.Time) {
	v := row{launch: forkedLaunch(from.Launcher, from.Cwd, from.Config, nil, at), model: forkModel(from), send: forkedAssistant(from),
		mode: explicitMode(from.AppMode, from.Explicit, from.AppEffort), lineage: roundOf(base)}
	v.send.reopen(opening.Clone())
	s.put(id, v)
}
