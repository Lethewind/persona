// Running extension jobs under a fenced lease (#13402, design sections 7.4-7.8 and 18).
//
// The loop reconciles the declared jobs (schedules.go) and then calls runDue once per tick: it lists the stored
// rows, selects the ones that are due (a schedule pointer reached, or a leased occurrence whose lease ran out),
// keeps only keys the latest reconcile bound, and claims each under the store's row lock with a fresh random lease
// token. The claim's planner (schedule_plan.go) decides the occurrence: a fresh run, a durable retry with the same
// run id and the next attempt, a missed cron skip, or a crashed lease recorded interrupted.
//
// Five fences make "two managers never run one occurrence concurrently" and "a change between reconcile and runDue
// discards the stale occurrence" hold, each owned by one party:
//
//   - F1 Binding (registry settings epoch). A claim or call needs the key settled (offGen == settledGen), the exact
//     registry slot at the job's even settings epoch unchanged (SnapshotExactWithSettingsEpoch + SettingsMoved), and
//     the tri-state runnable predicate (scheduleJobsReadiness) to derive the same job identity with a definitive
//     ready answer. The epoch is monotonic and moves on every completed mutation, so an off→on ABA pair that restores
//     the same immutable Manifest pointer is still rejected; an odd epoch means a mutation is in flight. A readiness
//     unknown (a transient secret/store error) fails the pre-call fence without pausing or closing the occurrence.
//   - F2 Persistent off (row). The registry Change hook runs the synchronous settleOff pass as the first statement
//     of extensions.changed: a job that stops being runnable (or changes identity) gets offGen bumped and its row
//     paused (or deleted for uninstall/rename) BEFORE the mutating call returns. Claim and Start refuse a paused row;
//     Finish on a paused row closes the occurrence; re-arming always starts from now through Arm.
//   - F3 Ownership (token CAS). Every runner write after the claim compares lease_token to the 128 random bits minted
//     per claim, so a dispatcher that lost the row writes nothing.
//   - F4 Lease liveness (database clock). Start(T) succeeds only when lease_until > now(), paused_at IS NULL and the
//     token matches, and returns the remaining lease measured on the database clock. The call runs under a deadline
//     sent + remaining - scheduleLeaseMargin, which ends before lease_until in real time; a remaining at or below the
//     margin skips the call.
//   - F5 Off during the run (scheduler generation). The dispatcher records off0 := offGen[key] before the claim. If
//     offGen moved by the call gate or the result, the call is skipped (before) or the outcome becomes interrupted
//     with no retry (after). The post-call generation recheck and the token-fenced Finish are committed as ONE opMu
//     critical section (finishWithOffFence): settleOff's Pause pass and reconcile's Arm/pause phase hold the same
//     opMu, so an off→on toggle plus the re-arm reconcile cannot land between the readiness sample and the Finish row
//     lock. A generation move inside that section forces the record/log to interrupted and drops the retry even when
//     the row has already been paused and re-armed unpaused with a fresh next_due; the stale retry can never
//     overwrite the re-arm pointer and catch up the discarded occurrence (#23098 round-2 blocking finding).
//
// A claimed dispatch runs in its own goroutine (at most scheduleMostRunning across all extensions, at most one per
// job) through the D0-D5 state machine: D0 an already-done context finalizes uncalled; D1 Start confirms F3+F4+F2 or
// the attempt is finalized interrupted; D2 captures the ONE runtime target; D3 re-checks the mesh gate, F1 and F5
// and the call deadline; D4 issues the bounded schedule.run; D5 classifies and commits through the opMu-fenced
// tail on a cancellation-detached two-second context (F3+F5). Every dispatch reaches Finish and the scheduler
// WaitGroup joins it, so Manager.Run cannot return while a lease is still stored.
//
// Mesh members never claim: the same isMember gate the assistant's schedule loop uses.
package extmgr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
)

// scheduleRunMethod is the hub -> program method of the schedules point (schema/extension/schedule.schema.json). It
// is a named constant so the wire ratchet's literal-call rule sees no method string at a .Call site (guard rule 4).
const scheduleRunMethod = "schedule.run"

// scheduleLeaseMargin is the safety gap between the call deadline and the lease end: it covers the Start/claim and
// call setup latency and any host/DB clock skew so the host never issues a call whose lease has already expired. The
// lease itself is scheduleLease (3 minutes); the margin must leave enough for program start-up (host.ReadyWithin).
const scheduleLeaseMargin = 15 * time.Second

// scheduleFinishWriteBudget bounds the fenced finish write. The finish always runs on a context detached from the
// run's cancellation (context.WithoutCancel plus this timeout), so a planned shutdown releases the lease promptly
// even when cancellation lands inside the Finish RPC; if the store is unreachable for the whole budget the crash
// rule applies (the lease ends within scheduleLease).
const scheduleFinishWriteBudget = 2 * time.Second

// scheduleReadinessBudget bounds the semantic runnable/binding registry read (Registry.Missing may read secrets).
// It runs on a context detached from the dispatch's cancellation: a planned shutdown cancels the run context while
// the finalize still has to decide whether a durable occurrence keeps its retry, and a canceled secret/store read
// must not make a healthy job look non-runnable and discard the occurrence (#23098 blocking finding 2). The budget
// keeps the shutdown WaitGroup drain bounded; the background pool-role value is preserved by WithoutCancel.
const scheduleReadinessBudget = 2 * time.Second

// scheduleReadinessContext detaches a registry readiness read from the dispatch context's cancellation and bounds
// it. Callers must cancel the returned context.
func scheduleReadinessContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), scheduleReadinessBudget)
}

// scheduleCallFunc performs one schedule.run for a claimed job against the captured runtime target. It returns the
// call error (nil on success); target replacement and runnability are derived by the dispatcher from the runtime
// pointer and the scheduler/registry fences. Tests inject a fake; production uses scheduler.callProgram.
type scheduleCallFunc func(ctx context.Context, hp *hubExtension, p wire.ScheduleRunParams) error

// sameScheduleJob reports whether the runnable predicate re-derived `current` for one exact slot still contains the
// bound job's load-bearing identity: row key, canonical trigger and normalized installed_at, and contribution id.
// The settings epoch is compared separately by bound (it must equal the bound even epoch).
func sameScheduleJob(current []scheduleJob, want scheduleJob) bool {
	for _, j := range current {
		if j.key == want.key &&
			j.trigger.canonical() == want.trigger.canonical() &&
			j.installedAt.Equal(want.installedAt) &&
			j.item.ID == want.item.ID {
			return true
		}
	}
	return false
}

// jobReadiness reads the exact registry slot for job and evaluates the tri-state runnable predicate on a
// cancellation-detached bounded context (a readiness read may hit the secret store/database). It returns the
// derived jobs and readinessUnknown (true only when the readiness read itself failed transiently). requireEpoch
// enforces F1's exact even bound epoch for pre-call fences; the post-call finalization passes false so an unrelated
// completed edit that moved the epoch but left the job's identity and gates intact does not turn a successful call
// into an interruption. It reads only the registry and never the runtime map.
func (s *scheduler) jobReadiness(ctx context.Context, job scheduleJob, requireEpoch bool) ([]scheduleJob, bool) {
	ps := s.h.extensions
	if ps == nil || ps.reg == nil {
		return nil, false
	}
	p, epoch := ps.reg.SnapshotExactWithSettingsEpoch(job.ext)
	if p == nil || p.Record.ID != job.ext {
		return nil, false
	}
	if requireEpoch && (epoch != job.epoch || epoch&1 != 0) {
		return nil, false
	}
	rctx, cancel := scheduleReadinessContext(ctx)
	defer cancel()
	return s.scheduleJobsReadiness(rctx, ps.reg, p, epoch)
}

// bound is the F1 claim/call fence: the key must be settled (F2 generation written to the row), the exact registry
// slot must still exist with Record.ID == job.ext, its settings epoch must equal the job's even bound epoch
// (rejecting an in-flight odd mutation and every completed mutation including an off→on ABA that restored the same
// manifest pointer), and the runnable predicate must derive the same job identity with a definitive ready answer.
// Readiness unknown (a transient store error) fails the fence so runDue skips the claim and D3 skips the call; the
// occurrence is not paused or closed by the pre-call path.
func (s *scheduler) bound(ctx context.Context, job scheduleJob) bool {
	if !s.settled(job.key) {
		return false
	}
	current, readinessUnknown := s.jobReadiness(ctx, job, true)
	return !readinessUnknown && sameScheduleJob(current, job)
}

// finalReadiness is the semantic post-call/uncalled check. The F5 off-generation move is a definitive off
// transition (the Change hook synchronously bumped the generation and paused the row). Otherwise the predicate runs
// without the epoch-equality requirement (an unrelated completed edit moving the epoch must not turn a successful
// call into an interruption). It returns runnable=true only on a definitive ready answer whose derived job matches
// the bound identity; unknown=true when the readiness read failed transiently. Callers plan a durable retry with
// `runnable || unknown`: an unknown read is not evidence the job went away, so a durable interrupted occurrence
// stays open with its same run id until readiness can be established (#23098 blocking finding 2). A definitive
// not-ready answer returns both false and suppresses the retry. The registry read uses a cancellation-detached
// bounded context so a shutdown-canceled dispatch does not read a canceled secret/store and wrongly conclude the
// job is gone.
func (s *scheduler) finalReadiness(ctx context.Context, job scheduleJob, off0 uint64) (runnable bool, unknown bool) {
	if s.offGenOf(job.key) != off0 {
		return false, false
	}
	current, readinessUnknown := s.jobReadiness(ctx, job, false)
	if readinessUnknown {
		return false, true
	}
	return sameScheduleJob(current, job), false
}

// scheduleClaimDecide wraps the pure planner with the locked row's identity fence: the claim only plans when the
// locked row's stored trigger and installed_at still equal the bound job's identity. A mismatch (a trigger/reinstall
// change that the reconcile arm has not yet written, or a stale map entry) rolls the claim back unchanged.
func scheduleClaimDecide(job scheduleJob, loc *time.Location) func(now time.Time, row db.ExtensionScheduleRow) (db.ExtensionScheduleClaim, bool) {
	plan := planClaim(job.trigger, loc, newScheduleRunID)
	return func(now time.Time, row db.ExtensionScheduleRow) (db.ExtensionScheduleClaim, bool) {
		if row.Trigger != job.trigger.canonical() || !row.InstalledAt.Equal(job.installedAt) {
			return db.ExtensionScheduleClaim{}, false
		}
		return plan(now, row)
	}
}

// callProgram is the production schedule.run transport. It resolves and captures the ONE live runtime target for the
// exact extension id (runtimeAt, never the alias-canonicalizing ps.get) and calls that same target; a missing
// extension or process is host.ErrNotRunning, which the outcome classifier maps to skipped/unavailable (a durable job
// may retry). No registry reads happen here: all fencing is in dispatch before the call.
func (s *scheduler) callProgram(ctx context.Context, hp *hubExtension, params wire.ScheduleRunParams) error {
	if hp == nil || hp.proc == nil {
		return host.ErrNotRunning
	}
	var raw json.RawMessage
	return hp.proc.Call(ctx, scheduleRunMethod, params, &raw)
}

// scheduleCallWaitTimedOut reports whether the schedule.run wait ended on the host's per-call timeout or the
// lease-derived call deadline (a client-side give-up), as opposed to an explicit cancellation, a dropped transport,
// or a program-returned RPC error. In the timeout case the remote handler may still be executing in the program, so
// the durable retry must stay behind the original lease fence.
func scheduleCallWaitTimedOut(err error) bool {
	return host.IsCallTimeout(err) || errors.Is(err, context.DeadlineExceeded)
}

// runDue claims and dispatches every currently due job once. It returns quickly: each dispatch runs in its own
// goroutine and releases its per-key slot when the fenced finish has been written. The loop calls it right after
// reconcile on every tick; tests call it directly with an injected clock and store.
func (s *scheduler) runDue(ctx context.Context) {
	h := s.h
	if h == nil {
		return
	}
	// Design 7.8: a mesh member runs nothing, exactly like the assistant's scheduleLoop. Rows stay reconciled and
	// kept; after the hub leaves the group the missed-run rules apply.
	if h.isMember() || h.drQuarantined() {
		return
	}
	// A planned shutdown has begun: admit no new claims. Dispatches already launched are joined
	// by Manager.Run through waitRuns.
	if s.isStopping() {
		return
	}
	ss := s.storeFor(h)
	if ss == nil {
		return
	}
	now := s.now()
	rows, err := ss.ExtensionSchedules(ctx, "")
	if err != nil {
		h.logf("extension schedules: list rows for due claims: %v", err)
		return
	}
	loc := h.userLocation()
	for _, row := range rows {
		if s.isStopping() {
			return
		}
		key := row.ExtensionScheduleKey
		if !row.PausedAt.IsZero() {
			continue
		}
		// Due on the schedule pointer (a fresh occurrence or a finish-scheduled retry), or on an expired lease
		// (a crashed attempt the claim must record interrupted and possibly retry). The claim transaction repeats
		// the live-lease/paused refusal against the database clock; this filter only avoids pointless claims.
		due := false
		if !row.NextDue.IsZero() && !row.NextDue.After(now) {
			due = true
		}
		if row.LeaseToken != "" && !row.LeaseUntil.IsZero() && !row.LeaseUntil.After(now) {
			due = true
		}
		if !due {
			continue
		}
		s.mu.Lock()
		job, known := s.jobs[key]
		s.mu.Unlock()
		// The job map is the latest reconcile's bound runnable set; a disabled, switched-off, needs-setup or dropped
		// job is paused by the hook/reconcile and absent (or its binding fails F1), so it is never claimed.
		if !known {
			continue
		}
		// F1 binding fence for the reconcile→runDue window: the bound epoch must still be the exact even epoch and
		// the runnable identity must match. A change committing after reconcile moves the epoch and/or pauses the
		// row synchronously; skip the claim without reserving a slot or invoking anything.
		if !s.bound(ctx, job) {
			continue
		}
		if !s.beginRunSlot(key) {
			// The global four-run budget is full or this key already has a run in flight. The next tick (or the
			// test driver) claims the rest as slots release.
			continue
		}
		tokenBytes := make([]byte, 16)
		if _, err := rand.Read(tokenBytes); err != nil {
			s.endRunSlot(key)
			h.logf("extension schedules: mint lease token for %s/%s: %v", key.Extension, key.Contribution, err)
			continue
		}
		token := hex.EncodeToString(tokenBytes)
		// F5 generation baseline: any off-transition after this point is visible to dispatch.
		off0 := s.offGenOf(key)
		row2, dispatch, err := ss.ClaimExtensionSchedule(ctx, key, token, scheduleLease,
			scheduleClaimDecide(job, loc))
		if err != nil {
			s.endRunSlot(key)
			h.logf("extension schedules: claim %s/%s: %v", key.Extension, key.Contribution, err)
			continue
		}
		if !dispatch {
			// The planner left the row unchanged or wrote a closed/skip decision without a lease (for example a
			// not-yet-due retry or a missed cron skip already committed by the claim).
			s.endRunSlot(key)
			continue
		}
		// Count the dispatch before launching so Manager.Run's shutdown Wait joins it. The Add
		// happens while the loop's own runWG item is still outstanding (or the test driver is
		// the caller), so Wait can never observe a zero counter that later gains an Add.
		s.runWG.Add(1)
		go s.dispatch(ctx, job, row2, token, off0)
	}
}

// beginRunSlot reserves one of the at-most scheduleMostRunning global slots and the single per-key slot. It reports
// false when either budget is exhausted. The slot is released by dispatch's defer after the run is finished.
func (s *scheduler) beginRunSlot(key db.ExtensionScheduleKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight == nil {
		s.inflight = make(map[db.ExtensionScheduleKey]struct{})
	}
	if len(s.inflight) >= scheduleMostRunning {
		return false
	}
	if _, busy := s.inflight[key]; busy {
		return false
	}
	s.inflight[key] = struct{}{}
	return true
}

func (s *scheduler) endRunSlot(key db.ExtensionScheduleKey) {
	s.mu.Lock()
	delete(s.inflight, key)
	s.mu.Unlock()
}

// dispatch runs one claimed occurrence through the D0-D5 state machine to its fenced finish. It is the only place a
// schedule.run call is made. off0 is the key's off-generation captured before the claim (F5).
func (s *scheduler) dispatch(ctx context.Context, job scheduleJob, row db.ExtensionScheduleRow, token string, off0 uint64) {
	// runWG.Done runs after endRunSlot (defers are LIFO): the per-key slot is released first,
	// then the lifecycle counter, so a shutdown Wait joins the fully finished dispatch.
	defer s.runWG.Done()
	key := row.ExtensionScheduleKey
	defer s.endRunSlot(key)
	h := s.h
	ss := s.storeFor(h)

	started := s.now()
	// D0: the run context is already done (a canceled test or shutdown before Start). Finalize uncalled on the
	// detached finish path so the lease is released.
	if ctx.Err() != nil {
		s.finishUncalled(ctx, ss, job, row, token, started, off0)
		return
	}

	// D1: F3 token CAS + F4 database-clock lease liveness + F2 unpaused, all in the Start SQL/mirror. The returned
	// remaining is measured on the store clock.
	sent := time.Now()
	remaining, startOK, startErr := ss.StartExtensionScheduleRun(ctx, key, token, started)
	if startErr != nil {
		h.logf("extension schedules: start %s/%s run %s: %v", key.Extension, key.Contribution, row.RunID, startErr)
	}
	if startErr != nil || !startOK || remaining <= scheduleLeaseMargin {
		// The lease fence was not confirmed live: a transient store error, an expired-but-unreclaimed lease, a
		// paused row, or the token lost to a delete/reclaim. Never invoke the program. Finalize interrupted only
		// while our token still fences the row; the fenced Finish is a no-op when the row was deleted or the token
		// replaced, and the competing transition owns the row.
		s.finishUncalled(ctx, ss, job, row, token, started, off0)
		return
	}

	// D2: capture the ONE runtime target for the exact id before the call gate.
	hp := h.extensions.runtimeAt(job.ext)

	// The call deadline ends scheduleLeaseMargin before the lease end measured on the store clock; the margin
	// absorbs setup latency and clock skew, so the call window closes before lease_until in real time (I1/F4).
	deadline := sent.Add(remaining - scheduleLeaseMargin)

	// D3: last gates before reaching the program: a mesh transition, DR quarantine, F1 binding moved, F5 off-generation moved, or
	// the deadline already passed. Any failure skips the call and closes the claimed attempt interrupted.
	if h.isMember() || h.drQuarantined() || !s.bound(ctx, job) || s.offGenOf(key) != off0 || !time.Now().Before(deadline) {
		s.finishUncalled(ctx, ss, job, row, token, started, off0)
		return
	}

	params := wire.ScheduleRunParams{
		Contribution: wire.ScheduleContributionID(job.item.ID.String()),
		Run:          row.RunID,
		Due:          row.RunDue,
		Attempt:      row.Attempt,
		Language:     string(h.userLang()),
		TimeZone:     h.userLocation().String(),
	}
	call := s.call
	if call == nil {
		call = s.callProgram
	}
	// D4: the bounded call. Deadline expiry inside Proc.call returns a raw context.DeadlineExceeded, which
	// scheduleOutcome classifies as interrupted ("anything else").
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	err := call(callCtx, hp, params)
	cancel()
	finished := s.now()

	// D5: derive replacement and runnability after the call. The runtime pointer change means the process was
	// replaced; the off-generation move means the job switched off/changed during the call (F5); finalReadiness is
	// the semantic tri-state registry re-check. An ok that is definitively no longer runnable is accounted
	// interrupted with no retry; an unknown readiness read keeps a durable interrupted retry alive instead of
	// dropping the occurrence (#23098 blocking finding 2). The record and retry are then committed through
	// finishWithOffFence, which repeats the generation check inside the opMu section that serializes the change
	// hook's Pause and reconcile's Arm, closing the finish-window off→on catch-up hole (#23098 round-2 blocking).
	replaced := h.extensions.runtimeAt(job.ext) != hp
	runnable, readinessUnknown := s.finalReadiness(ctx, job, off0)
	status, skip, code := scheduleOutcome(err, replaced)
	if status == extwire.ExtensionScheduleRunStatusOk && !runnable && !readinessUnknown {
		status = extwire.ExtensionScheduleRunStatusInterrupted
	}
	ok, finishErr, recordedStatus := s.finishWithOffFence(ctx, ss, key, token, off0, status,
		func(eff extwire.ExtensionScheduleRunStatus) (json.RawMessage, time.Time) {
			retryAt := planFinish(job.trigger, eff, skip, row.Attempt, runnable || readinessUnknown, finished)
			// Finding 1's overlap tail: when schedule.run returned because the host per-call bound or the
			// lease-derived deadline elapsed while waiting for the reply, the program's handler may still be
			// running inside the extension process — the hub's client-side RPC timeout does not cancel an in-process
			// handler (the Round-1 GPT fixture reproduced two concurrent attempts of one run id when a >60 s handler
			// outlived the 30 s host timeout and the durable retry was due 30 s after that early return). Keep such
			// a retry fenced behind THIS claim's original lease end (row.LeaseUntil on the store/DB clock): the
			// Finish writes next_due there and clears the token, so no second claim/call is due inside the original
			// three-minute lease window. Explicit cancellation (a planned stop, which stops the manager's programs),
			// a dropped transport/exit and a program-reported coded timeout are decided ends with no orphaned
			// handler and keep the ordinary 30 s retry.
			if !retryAt.IsZero() && scheduleCallWaitTimedOut(err) && !row.LeaseUntil.IsZero() && row.LeaseUntil.After(retryAt) {
				retryAt = row.LeaseUntil
			}
			record := scheduleRecord(row.RunID, row.RunDue, started, finished, eff, row.Attempt, code, skip)
			return record, retryAt
		})
	if finishErr != nil {
		h.logf("extension schedules: finish %s/%s run %s: %v", key.Extension, key.Contribution, row.RunID, finishErr)
	}
	logScheduleVerdict(h, job, row, recordedStatus, row.Attempt, started, finished, true, ok)
}

// finishUncalled closes a claimed occurrence whose schedule.run was deliberately never invoked (D0-D3): the run
// context was done, Start did not confirm a live fenced lease (store error, expired lease, paused row, deleted row or
// reclaimed token), the pre-call F1/F5 gate failed, or the call deadline had passed. It writes an interrupted record
// through the same token-fenced Finish on the detached budget; the retry decision uses the F5 generation and the
// semantic runnable check (read on a cancellation-detached context) so an off transition suppresses the retry while a
// shutdown cancellation does not. When the token no longer owns the row the Finish returns false and writes nothing.
//
// Because the program never ran, the record carries no started/finished/start_delay_ms/duration_ms: the dispatch's
// local clock span (which an injected or jumped clock can inflate) is execution-adjacent bookkeeping, not an owner
// facing run metric (#23098 blocking finding 3).
func (s *scheduler) finishUncalled(ctx context.Context, ss scheduleStore, job scheduleJob, row db.ExtensionScheduleRow,
	token string, started time.Time, off0 uint64) {
	key := row.ExtensionScheduleKey
	h := s.h
	finished := s.now()
	status := extwire.ExtensionScheduleRunStatusInterrupted
	// A definitive off/readiness-not-ready suppresses the retry; an unknown readiness read (transient store
	// failure) or a shutdown-canceled detached read keeps a durable occurrence open for its next attempt. The
	// atomic tail repeats the off-generation check under opMu and the token-fenced Finish also forces retryAt zero
	// when the row is paused, so a real off transition (including an off→on→re-arm that cleared paused_at in the
	// finish window) owns the occurrence and never lets a stale retry cross the boundary (#23098 round-2).
	runnable, readinessUnknown := s.finalReadiness(ctx, job, off0)
	ok, finishErr, recordedStatus := s.finishWithOffFence(ctx, ss, key, token, off0, status,
		func(eff extwire.ExtensionScheduleRunStatus) (json.RawMessage, time.Time) {
			retryAt := planFinish(job.trigger, eff, "", row.Attempt, runnable || readinessUnknown, finished)
			// No execution began: pass zero times so scheduleRecord omits every timing field. The claim's run
			// identity and due are retained; the retry planner keeps the same run id at the next attempt when
			// durable and runnable.
			record := scheduleRecord(row.RunID, row.RunDue, time.Time{}, time.Time{}, eff, row.Attempt, "", "")
			return record, retryAt
		})
	if finishErr != nil {
		h.logf("extension schedules: finish %s/%s run %s: %v", key.Extension, key.Contribution, row.RunID, finishErr)
	}
	logScheduleVerdict(h, job, row, recordedStatus, row.Attempt, started, finished, false, ok)
}

// finishWithOffFence is the atomic tail shared by dispatch (D5) and finishUncalled (D0-D3): it holds the
// scheduler's operation lock across the final off-generation recheck and the token-fenced Finish write. The
// registry Change hook's synchronous settleOff pause pass and reconcile's arm/pause phase (and the uninstall/
// rename delete) all take the same opMu, so the generation verdict and the row write cannot be split by a
// disable→enable toggle plus the re-arm reconcile. Without this section the sequence "read offGen in
// finalReadiness → hook pauses → enable leaves it paused → reconcile Arm clears paused_at and re-arms from now →
// delayed Finish sees an unpaused row with the matching token and overwrites next_due with the stale retry" let a
// discarded occurrence be caught up after the job came back, breaking the no-catch-up invariant (design 7.2/12;
// #23098 round-2 blocking finding).
//
// When offGen moved since off0 the key had a definitive off or identity transition during the run: the effective
// status is forced to interrupted and retryAt is dropped even if the caller's semantic read still said runnable
// and the planner computed a durable retry. The record is built from that effective status inside the section so
// the stored history and the verdict log agree. The store's own paused-row rule in Finish is the second line of
// defense for a pause that is still present at the row lock; this generation fence additionally covers the
// off→on→Arm ordering that clears paused_at before the Finish. opMu is already held across bounded store writes
// by reconcile/settleOff/delete; the Finish write stays bounded by scheduleFinishWriteBudget inside finishRun.
// It returns the Finish ok/error and the status actually recorded/logged.
func (s *scheduler) finishWithOffFence(ctx context.Context, ss scheduleStore, key db.ExtensionScheduleKey,
	token string, off0 uint64, plannedStatus extwire.ExtensionScheduleRunStatus,
	build func(status extwire.ExtensionScheduleRunStatus) (json.RawMessage, time.Time)) (bool, error, extwire.ExtensionScheduleRunStatus) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	status := plannedStatus
	moved := s.offGenOf(key) != off0
	if moved {
		status = extwire.ExtensionScheduleRunStatusInterrupted
	}
	record, retryAt := build(status)
	if moved {
		// The off transition owns the occurrence: no durable retry may cross it. The following Arm re-arms a
		// fresh occurrence from the current instant; if that Arm already landed, its next_due is preserved by the
		// zero-retry Finish (which does not write next_due); if it lands after this Finish, the Pause clears the
		// stale retry pointer and the Arm re-arms from now.
		retryAt = time.Time{}
	}
	ok, err := s.finishRun(ctx, ss, key, token, record, retryAt)
	return ok, err, status
}

// finishRun writes the run record fenced by token. The write ALWAYS runs on a context detached from the run's
// cancellation (context.WithoutCancel keeps the db background pool-role value) with the short scheduleFinishWriteBudget:
// a planned stop cancels Run's context while a Finish RPC may already be blocked, and detaching from the outset (rather
// than only when ctx.Err() is already set on entry) guarantees the canceled write is not aborted mid-flight and the
// lease is released before Manager.Run's WaitGroup drain returns (#23098 round-3 finding B3/I6).
func (s *scheduler) finishRun(ctx context.Context, ss scheduleStore, key db.ExtensionScheduleKey, token string,
	record json.RawMessage, retryAt time.Time) (bool, error) {
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleFinishWriteBudget)
	defer cancel()
	return ss.FinishExtensionScheduleRun(finishCtx, key, token, record, retryAt)
}

// logScheduleVerdict writes the one verdict line per run with ids, state and the two latency
// numbers only when the program was actually invoked. For an uncalled attempt it logs "(not called)"
// instead of a start-delay/run span that would measure the finalize path rather than an execution. The
// call error's message is never logged: it may contain private extension text (design 7.5/13).
// finishOK is false when the token no longer owns the row.
func logScheduleVerdict(h *Manager, job scheduleJob, row db.ExtensionScheduleRow,
	status extwire.ExtensionScheduleRunStatus, attempt int, started, finished time.Time, called, finishOK bool) {
	leaseLost := ""
	if !finishOK {
		leaseLost = " (lease lost)"
	}
	if !called {
		h.logf("extension %s: schedule %s run %s %s attempt %d (not called)%s",
			job.ext, job.item.ID, row.RunID, status, attempt, leaseLost)
		return
	}
	startDelayMS := started.Sub(row.RunDue).Milliseconds()
	ranMS := finished.Sub(started).Milliseconds()
	h.logf("extension %s: schedule %s run %s %s attempt %d (start delay %d ms, ran %d ms)%s",
		job.ext, job.item.ID, row.RunID, status, attempt, startDelayMS, ranMS, leaseLost)
}
