---------------------------- MODULE UnifiedCutover ----------------------------
\* Unified bounded model of the Persona controlled-upgrade cutover and crash
\* recovery state machine. It fuses two independent clean-room models:
\*   - Carbon (PersonaUpgradeCutover): the watchdog .watch preemption / lock-first
\*     ClaimRollback and the boot() Unclaim ordering (B1/B2);
\*   - Astra (Cutover): the resolved-vs-pending cleanup crash window, the
\*     Guardian previous_restored receipt and the reverse fixed-point proof.
\*
\* Baseline: origin/main @ 24c3dc11cfb (includes Issue #35566 PR 1, #35790).
\* Every variable / action / invariant carries the server/internal file:line that
\* decides the same fact. Line numbers are anchors at that revision; the COVERAGE
\* table in README.md records the sync revision and the drift check.
\*
\* Scope (what this model decides): whether the commit fence may be crossed, which
\* generation of each managed track is durable, whether old/new writers are
\* mutually excluded, whether a rollback carries a verifiable direction receipt,
\* and whether a crash between two durable writes has a finite safe recovery.
\*
\* Explicitly NOT modelled (non-goals, covered by Go drills / Postgres / ops):
\*   - the ACID internals of a single PostgreSQL transaction (each Migrate is one
\*     atomic commit; a lost reply yields the commit_unknown prefix state);
\*   - physical media bit rot, fsync lies, or tampered journal bytes;
\*   - multi-hop generation arithmetic (N-1 -> N only; the ledger graph is PR 3);
\*   - code-signature verification, real binary contents and SHA-256 identity
\*     checks (VerifyRestoredGroup is abstracted by image = "old");
\*   - UI copy, i18n, HTTP body values, real paths/IDs/URLs and online sessions;
\*   - permanent lock starvation, service-manager failure and multi-attempt reuse.
\*
\* Boundedness: three fixed topologies, a two-track symmetric set, a binary
\* generation per track, a bounded crash budget MaxCrashes and finite phase /
\* marker / image / process enums. There is no unbounded counter, queue or version.
EXTENDS Naturals, FiniteSets

CONSTANTS MaxCrashes,      \* Injected crash budget (0 normal; 3 crash/deadlock)
          StrictReceipt    \* TRUE = PR1 B3 strict receipt+identity reconcile; FALSE = ablated gate

\* site is the topology representative (upgrade/install_state.go:195-197 home
\* sharing; ANCHORS.md "journal 的唯一生产写路径"):
\*   Hub   - Hub alone, one track H;
\*   Pair  - Hub + built-in Manager share one install journal, two tracks H,M;
\*   Solo  - standalone Manager + Guardian with its own journal/receipt.
VARIABLES site,
          phase,     \* install journal phase (upgrade/install_state.go:64-71)
          marker,    \* pending.json / .watch / rollback markers (update/install.go:240, update/watch.go:98)
          image,     \* program group on disk old|partial|new (hub/selfupdate_install.go swap)
          oldW,      \* tracks whose OLD writer process is still up
          newW,      \* tracks whose NEW writer process is up
          work,      \* candidate work point (backup / sql / restored)
          backup,    \* paired stopped backup durable (upgrade/cutover.go backup publication)
          decisions, \* durable journal decision bits {"sql","rollback"} (install_state.go)
          count,     \* number of ordered track migrations committed (0..Last)
          run,       \* process / supervisor posture up|off|end|hold|stuck
          guardPrev, \* Solo Guardian previous_restored receipt (managerupdate/transaction.go:446)
          receipt,   \* B3 rollback direction credential on the resolved record (install_state.go:90-101,382)
          evidence,  \* boot-time identity evidence verified for the leftover marker (retired_rollback.go)
          crashes    \* injected crashes used, 0..MaxCrashes

vars == <<site, phase, marker, image, oldW, newW, work, backup, decisions, count,
          run, guardPrev, receipt, evidence, crashes>>

AllTracks == {"H", "M"}
\* Members managed by the cutover for each topology (Astra Members/Last).
Members == CASE site = "Hub"   -> {"H"}
           [] site = "Pair"   -> {"H", "M"}
           [] site = "Solo"   -> {"M"}
Last    == Cardinality(Members)

\* A `.watch` claim renames the live pending marker but preserves its file
\* content (update/watch.go:68 os.Rename; Unclaim at :104 renames it straight
\* back without touching ControlledReady). The claim therefore remembers the
\* preemption source so Unclaim restores the exact marker instead of collapsing
\* every source to "ready". These four values carry only the source marker; they
\* add no variable and no unbounded state.
WatchMarkers == {"watchReserved", "watchReady", "watchApplied", "watchConfirm"}
IsWatch(m) == m \in WatchMarkers
WatchOf(m) ==
  IF m = "reserved" THEN "watchReserved"
  ELSE IF m = "applied" THEN "watchApplied"
  ELSE IF m = "confirm" THEN "watchConfirm"
  ELSE "watchReady"
WatchSource(m) ==
  IF m = "watchReserved" THEN "reserved"
  ELSE IF m = "watchApplied" THEN "applied"
  ELSE IF m = "watchConfirm" THEN "confirm"
  ELSE "ready"

\* Commit-fence phases forbid an automatic program rollback once crossed
\* (upgrade/install_state.go:103 preFencePhases; rollbackVerdict :181-189).
FencePhases == {"may_commit", "committed", "commit_unknown", "recovery_blocked"}
PreFence     == {"prepared", "quiesced", "rolling_back"}

Init ==
  /\ site \in {"Hub", "Pair", "Solo"}
  /\ phase = "none" /\ marker = "absent" /\ image = "old"
  /\ oldW = Members /\ newW = {} /\ work = "idle"
  /\ backup = FALSE /\ decisions = {} /\ count = 0
  /\ run = "up" /\ guardPrev = FALSE /\ receipt = "none"
  /\ evidence = "ok" /\ crashes = 0

TypeOK ==
  /\ site \in {"Hub", "Pair", "Solo"}
  /\ phase \in {"none", "prepared", "quiesced", "rolling_back", "may_commit",
                "committed", "commit_unknown", "recovery_blocked", "resolved"}
  /\ marker \in {"absent", "reserved", "ready", "applied", "confirm",
                 "watchReserved", "watchReady", "watchApplied", "watchConfirm",
                 "prev", "noted", "notedReady"}
  /\ image \in {"old", "partial", "new"}
  /\ oldW \subseteq AllTracks /\ newW \subseteq AllTracks
  /\ work \in {"idle", "dump", "saved", "sql", "restored"}
  /\ backup \in BOOLEAN /\ decisions \subseteq {"sql", "rollback"}
  /\ count \in 0..2 /\ count <= Last
  /\ run \in {"up", "off", "end", "hold", "stuck"}
  /\ guardPrev \in BOOLEAN /\ receipt \in {"none", "rollback"}
  /\ evidence \in {"ok", "mismatch", "unverified"}
  /\ crashes \in 0..MaxCrashes

\* ===========================================================================
\* FORWARD CUTOVER (no fault) — aligned to the post-PR1 pipeline
\* ===========================================================================

\* Reserve pending.json before the intent is published (hub/selfupdate_cutover.go
\* reserve; update/install.go PendingPath).
Reserve ==
  /\ run = "up" /\ phase = "none" /\ marker = "absent"
  /\ marker' = "reserved"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Publish the prepared attempt and begin draining the old Hub
\* (install_state.go Begin -> prepared :325; hub selfupdate drain).
Prepare ==
  /\ run = "up" /\ phase = "none" /\ marker = "reserved"
  /\ phase' = "prepared"
  /\ UNCHANGED <<site, marker, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Solo standalone Manager writes its active/checked receipt before the swap
\* (managerupdate/transaction.go active/precede Begin).
Applied ==
  /\ run = "up" /\ site = "Solo" /\ phase = "prepared" /\ marker = "reserved"
  /\ marker' = "applied"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Replace program files in two steps so the mid-swap crash window is visible
\* (hub/selfupdate_install.go swap before stop).
SwapPartial ==
  /\ run = "up" /\ phase = "prepared" /\ image = "old"
  /\ image' = "partial"
  /\ UNCHANGED <<site, phase, marker, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

SwapComplete ==
  /\ run = "up" /\ phase = "prepared" /\ image \in {"old", "partial"}
  /\ image' = "new" /\ marker' = "ready"
  /\ UNCHANGED <<site, phase, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Stop one old writer track and close its DB pool. Pair drains M after H
\* (upgrade/builtin.go; hub/hub.go shutdown). The set makes order irrelevant.
StopOld(t) ==
  /\ run = "up" /\ phase \in {"prepared", "quiesced"} /\ t \in oldW
  /\ oldW' = oldW \ {t}
  /\ UNCHANGED <<site, phase, marker, image, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* MarkQuiesced once every old writer is gone and the new image is on disk
\* (install_state.go:415 transition prepared->quiesced).
Quiesce ==
  /\ run = "up" /\ phase = "prepared" /\ image = "new" /\ oldW = {}
  /\ phase' = "quiesced"
  /\ UNCHANGED <<site, marker, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Take and publish the paired stopped backup before any commit permission
\* (upgrade/cutover.go controlled backup publication; work dump->saved).
DumpBackup ==
  /\ run = "up" /\ phase = "quiesced" /\ oldW = {} /\ work = "idle" /\ ~backup
  /\ work' = "dump"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

PublishBackup ==
  /\ run = "up" /\ work = "dump"
  /\ backup' = TRUE /\ work' = "saved"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Re-check intent under the journal lock and cross the durable commit fence
\* (install_state.go markCutoverMayCommit :421-431; fence latch).
Grant ==
  /\ run = "up" /\ phase = "quiesced" /\ work = "saved" /\ backup
  /\ phase' = "may_commit" /\ decisions' = decisions \cup {"sql"} /\ work' = "sql"
  /\ UNCHANGED <<site, marker, image, oldW, newW, backup, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* One ordered, atomic per-track migration commit (db controlled migration).
\* count is the number of prefix receipts durable; bounded by Last.
Migrate ==
  /\ run = "up" /\ phase = "may_commit" /\ work = "sql" /\ count < Last
  /\ count' = count + 1
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 run, guardPrev, receipt, evidence, crashes>>

\* All selected tracks committed -> RecordCommitted (install_state.go:434).
Commit ==
  /\ run = "up" /\ phase = "may_commit" /\ count = Last
  /\ phase' = "committed" /\ work' = "idle"
  /\ UNCHANGED <<site, marker, image, oldW, newW, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Admit one new writer track once committed (upgrade/builtin.go AdmitBuiltin;
\* manager admission). New and old sets never overlap.
StartNew(t) ==
  /\ run = "up" /\ phase = "committed" /\ t \in Members /\ t \notin newW
  /\ newW' = newW \cup {t}
  /\ UNCHANGED <<site, phase, marker, image, oldW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Candidate confirmation needs every managed new writer up and the marker present
\* (hub/selfupdate.go finishConfirmation; Astra Confirm live=Members).
Confirm ==
  /\ run = "up" /\ phase = "committed" /\ newW = Members /\ marker \in {"ready", "applied"}
  /\ marker' = "confirm"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Commit-side resolution retires the attempt with NO rollback receipt and clears
\* the marker (install_state.go Resolve :450; hub confirm cleanup). The absence of
\* receipt is the B3 discriminator from a pre-commit rollback.
ResolveCommit ==
  /\ run = "up" /\ phase = "committed" /\ marker = "confirm"
  /\ phase' = "resolved" /\ marker' = "absent" /\ receipt' = "none"
  /\ UNCHANGED <<site, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, evidence, crashes>>

FinishCommit ==
  /\ run = "up" /\ phase = "resolved" /\ receipt = "none" /\ marker = "absent"
  /\ run' = "end"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 count, guardPrev, receipt, evidence, crashes>>

\* ===========================================================================
\* CONTROLLED ROLLBACK — B1 lock-first claim, B3 receipt, Guardian receipt
\* ===========================================================================

\* Watchdog deadline fires. The controlled claim is granted ONLY from a pre-fence
\* phase and durably records rolling_back UNDER the directory lock BEFORE the
\* rename (hubcli/updatewatch.go claimWatchRollback; install_state.go:363-367).
\* A fence-crossed phase returns RollbackBlocked and the watchdog never renames.
Claim ==
  /\ run \in {"up", "off"}
  /\ phase \in PreFence /\ marker # "absent"
  /\ phase' = "rolling_back"
  /\ decisions' = decisions \cup {"rollback"}
  /\ UNCHANGED <<site, marker, image, oldW, newW, work, backup, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* B1 rename pending.json -> pending.json.watch happens only AFTER the durable
\* claim. The commit fence transitions reject rolling_back, so the rename cannot
\* interleave with RecordCommitted (update/watch.go:67-74).
RenameWatch ==
  /\ run \in {"up", "off"} /\ phase = "rolling_back"
  /\ marker \in {"ready", "applied", "reserved"}
  /\ marker' = WatchOf(marker)
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Restore the previous program group (update.RestoreAll via RollbackPrograms;
\* install_state.go:390-406). Work moves to restored once the image is old. The
\* already-old branch covers a rollback claimed before any swap: the Guardian /
\* restore callback still re-confirms the previous group and records the point.
Restore ==
  /\ run \in {"up", "off"} /\ phase = "rolling_back"
  /\ \/ /\ image \in {"new", "partial"}
        /\ image' = "old" /\ work' = "restored"
        /\ UNCHANGED <<site, phase, marker, oldW, newW, backup, decisions, count,
                       run, guardPrev, receipt, evidence, crashes>>
     \/ /\ image = "old" /\ work # "restored"
        /\ image' = "old" /\ work' = "restored"
        /\ UNCHANGED <<site, phase, marker, oldW, newW, backup, decisions, count,
                       run, guardPrev, receipt, evidence, crashes>>

\* Solo Guardian persists previous_restored inside the rollback claim before
\* retiring (managerupdate/transaction.go:440-448; guardian_cutover.go restore).
GuardianPrev ==
  /\ run \in {"up", "off"} /\ site = "Solo" /\ phase = "rolling_back"
  /\ work = "restored" /\ ~guardPrev
  /\ guardPrev' = TRUE /\ marker' = "prev"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, receipt, evidence, crashes>>

\* Retire the attempt: RollbackPrograms writes resolved AND the rollback direction
\* receipt in the SAME locked write (install_state.go:378-383). For Solo the
\* Guardian previous_restored must already be durable. This is the durable side of
\* the B3 window; pending.json cleanup is a separate later action.
RetireRollback ==
  /\ run \in {"up", "off"} /\ phase = "rolling_back" /\ image = "old"
  /\ (site = "Solo" => guardPrev)
  /\ phase' = "resolved" /\ receipt' = "rollback"
  /\ UNCHANGED <<site, marker, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, evidence, crashes>>

\* Write the rollback history marker (update/watch.go:81 RolledBackPath;
\* hub_edge.go Save rolled-back). This is the "noted" crash point.
NoteRolledBack ==
  /\ run \in {"up", "off"} /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker \in WatchMarkers \cup {"prev", "reserved", "ready"}
  /\ marker' = IF marker \in {"prev", "reserved", "watchReserved"} THEN "noted"
               ELSE "notedReady"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Idempotent cleanup of the leftover pending marker AFTER a verified pre-commit
\* rollback receipt. In the fixed build this is ReconcileNoAttemptPending
\* (upgrade/retired_rollback.go) invoked from boot() AFTER Unclaim, and the
\* watchdog's own marker remove (update/watch.go:83). StrictReceipt models the
\* evidence gate: same retired attempt, pre-fence receipt, FromBuild and restored
\* group identity. The ablation Constant FALSE removes the reconciler gate.
CleanupPending ==
  /\ StrictReceipt
  /\ run \in {"up", "off"} /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker # "absent" /\ evidence = "ok"
  /\ marker' = "absent"
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Finish the rolled-back attempt: the restored old build serves again.
FinishRollback ==
  /\ run \in {"up", "off"} /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker = "absent" /\ image = "old"
  /\ run' = "end"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 count, guardPrev, receipt, evidence, crashes>>

\* ===========================================================================
\* FAILURE / CRASH / RECOVERY
\* ===========================================================================

\* The database outcome cannot be proved after may_commit: retain the fence and
\* the prefix receipts (install_state.go RecordCommitUnknown :439).
UnknownOutcome ==
  /\ run = "up" /\ phase = "may_commit"
  /\ phase' = "commit_unknown" /\ work' = "idle" /\ run' = "off"
  /\ UNCHANGED <<site, marker, image, oldW, newW, backup, decisions, count,
                 guardPrev, receipt, evidence, crashes>>

\* A committed Solo manager fails readiness and is blocked for manual recovery
\* (managerupdate/controlled.go block; RecordManagerStartupFailure :444).
BlockedStartup ==
  /\ run = "up" /\ site = "Solo" /\ phase = "committed"
  /\ phase' = "recovery_blocked" /\ run' = "off" /\ newW' = {}
  /\ UNCHANGED <<site, marker, image, oldW, work, backup, decisions, count,
                 guardPrev, receipt, evidence, crashes>>

\* Arbitrary process/power crash between durable writes. Volatile process sets and
\* the supervisor posture are lost; durable journal/marker/image/count survive.
\* Bounded by MaxCrashes (the explicit crash budget).
Crash ==
  /\ crashes < MaxCrashes /\ run = "up"
  /\ run' = "off" /\ oldW' = {} /\ newW' = {} /\ work' = "idle"
  /\ crashes' = crashes + 1
  /\ UNCHANGED <<site, phase, marker, image, backup, decisions, count,
                 guardPrev, receipt, evidence>>

\* boot() first restores a watchdog claim BEFORE the phase branch (B2 fix,
\* selfupdate.go:358 Unclaim moved ahead of the Committed branch). This models
\* pending.json.watch -> pending.json for every phase, including committed.
Unclaim ==
  /\ run = "off" /\ IsWatch(marker)
  /\ marker' = WatchSource(marker)
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Crash-resume for the durable-backup window (P2-3). Crash resets the volatile
\* work point to "idle" but keeps backup = TRUE and phase = "quiesced"; the
\* published paired backup is still the valid recovery set (cutover.go backup
\* publication), so boot re-verifies it and re-establishes "saved" instead of
\* re-dumping (DumpBackup correctly refuses while backup is already durable).
ResumeBackup ==
  /\ run = "up" /\ phase = "quiesced" /\ oldW = {} /\ backup
  /\ work = "idle"
  /\ work' = "saved"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Crash-resume for the ordered prefix-migration window (P2-3). Crash keeps the
\* may_commit fence and the durable prefix count but resets work to "idle"; the
\* per-track migration receipts survive, so boot re-establishes the SQL point
\* and Migrate continues from count rather than restarting or wedgeing. The
\* count = Last case already resumes through Commit (which does not read work).
ResumeMigrate ==
  /\ run = "up" /\ phase = "may_commit" /\ count < Last /\ work = "idle"
  /\ work' = "sql"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Restart the process on the image currently on disk (service manager / boot).
\* May_commit restarts can resume the ordered prefix migrations; the proved
\* unknown/blocked fence states fail closed into hold. A leftover rollback marker
\* with mismatched evidence is handled by HoldMismatch/ReopenStuck, not here.
Boot ==
  /\ run = "off"
  /\ \/ /\ phase \in {"none", "prepared", "quiesced", "rolling_back",
                      "may_commit"}
        /\ run' = "up"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>
     \/ /\ phase = "resolved" /\ receipt = "rollback" /\ marker # "absent"
        /\ evidence = "ok"
        /\ run' = "up"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>
     \/ /\ phase = "resolved" /\ receipt = "rollback" /\ marker # "absent"
        /\ evidence # "ok"
        /\ run' = "hold"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>
     \/ /\ phase = "resolved"
        /\ (receipt = "none" \/ marker = "absent")
        /\ run' = "up"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>
     \/ /\ phase = "committed"
        /\ marker \in {"ready", "confirm", "applied"}
        /\ run' = "up"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>
     \/ /\ phase \in {"commit_unknown", "recovery_blocked"}
        /\ run' = "hold"
        /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup,
                       decisions, count, guardPrev, receipt, evidence, crashes>>

\* B2 compatibility artifact: an OLD watchdog (before the lock-first B1 fix)
\* could rename pending.json to .watch in the window around RecordCommitted,
\* leaving committed + .watch on disk across a crash. The new boot must Unclaim it
\* before the Committed branch. The fixed watchdog cannot create this state (Claim
\* blocks the fence); this bounded fault injects the historical leftover the B2
\* regression test reproduces. It consumes one crash budget.
LegacyWatchArtifact ==
  /\ crashes < MaxCrashes /\ run = "up" /\ phase = "committed"
  /\ marker \in {"ready", "confirm"}
  /\ marker' = WatchOf(marker) /\ run' = "off" /\ crashes' = crashes + 1
  /\ UNCHANGED <<site, phase, image, oldW, newW, work, backup, decisions, count,
                 guardPrev, receipt, evidence>>

\* Boot verification finds the leftover rollback marker's identity evidence does
\* not match the retired receipt (different attempt id, build or restored group;
\* retired_rollback.go RetiredPreCommitRollback / VerifyRestoredGroup). This is the
\* B3 mismatch branch; the strict gate fails closed and retains the marker.
MarkEvidenceMismatch ==
  /\ run = "off" /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker /= "absent" /\ evidence = "ok"
  /\ evidence' = "mismatch"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 count, run, guardPrev, receipt, crashes>>

\* A restarted old build re-admits its old writers (rollback serving).
ReadmitOld ==
  /\ run = "up" /\ image = "old" /\ phase \in {"none", "prepared", "quiesced",
                                              "rolling_back", "resolved"}
  /\ oldW' = Members
  /\ UNCHANGED <<site, phase, marker, image, newW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* A restarted candidate re-admits new writers once committed.
ReadmitNew ==
  /\ run = "up" /\ phase = "committed" /\ image = "new"
  /\ newW' = Members
  /\ UNCHANGED <<site, phase, marker, image, oldW, work, backup, decisions, count,
                 run, guardPrev, receipt, evidence, crashes>>

\* Fail-closed hold for a rollback marker whose strict evidence does not match
\* (B3 mismatch / wrong build / restored-group identity). The marker is retained.
HoldMismatch ==
  /\ run = "off" /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker /= "absent" /\ evidence /= "ok"
  /\ run' = "hold"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 count, guardPrev, receipt, evidence, crashes>>

\* In the ablated (pre-B3) gate, a resolved rollback with a leftover marker and no
\* usable evidence reopens into a permanent refusal/stuck state: the historical
\* B3 wedge (boot returns ErrInstallState on every restart).
ReopenStuck ==
  /\ ~StrictReceipt /\ run = "off" /\ phase = "resolved" /\ receipt = "rollback"
  /\ marker /= "absent"
  /\ run' = "stuck"
  /\ UNCHANGED <<site, phase, marker, image, oldW, newW, work, backup, decisions,
                 count, guardPrev, receipt, evidence, crashes>>

\* A terminal steady state stutters so TLC has no deadlock at an end.
Terminal ==
  /\ run \in {"end", "hold", "stuck"}
  /\ UNCHANGED vars

ForwardNext == Reserve \/ Prepare \/ Applied \/ SwapPartial \/ SwapComplete
  \/ (\E t \in AllTracks : StopOld(t)) \/ Quiesce \/ DumpBackup \/ PublishBackup
  \/ Grant \/ Migrate \/ Commit \/ (\E t \in AllTracks : StartNew(t))
  \/ Confirm \/ ResolveCommit \/ FinishCommit

RollbackNext == Claim \/ RenameWatch \/ Restore \/ GuardianPrev \/ RetireRollback
  \/ NoteRolledBack \/ CleanupPending \/ FinishRollback

RecoverNext == UnknownOutcome \/ BlockedStartup \/ Crash \/ LegacyWatchArtifact
  \/ Unclaim \/ Boot \/ ResumeBackup \/ ResumeMigrate \/ ReadmitOld \/ ReadmitNew
  \/ MarkEvidenceMismatch \/ HoldMismatch \/ ReopenStuck

NormalNext == ForwardNext \/ RollbackNext \/ RecoverNext \/ Terminal
FaultNext  == NormalNext

Spec == Init /\ [][NormalNext]_vars
FaultSpec == Init /\ [][FaultNext]_vars

\* ===========================================================================
\* HARD SAFETY INVARIANTS (ideal model, pillar II)
\* ===========================================================================

\* I1: no track generation may advance before the paired backup is durable and the
\* commit fence is crossed (cutover.go backup before Grant; MarkMayCommit).
I1_BackupBeforeGen ==
  count > 0 =>
    /\ backup
    /\ phase \in {"may_commit", "committed", "commit_unknown", "recovery_blocked", "resolved"}

\* I2: old and new writers are never both admitted for the same topology, and a
\* fence-crossed attempt never leaves an old writer running.
I2_WriterMutex ==
  /\ oldW \cap newW = {}
  /\ (phase \in FencePhases \/ (phase = "resolved" /\ receipt = "none"))
     => oldW = {}
  /\ (newW # {} => image = "new" /\ phase \in {"committed", "resolved"})

\* I3: every managed track is migrated before the attempt is committed or the new
\* writers serve (all receipts, not just the first track).
I3_AllTracksBeforeCommit ==
  /\ phase = "committed" => count = Last
  /\ (phase = "resolved" /\ receipt = "none") => count = Last
  /\ newW # {} => count = Last

\* I4: the commit fence is monotone. Once crossed, the phase can never return to a
\* pre-fence rollback phase and the image stays new; a rollback receipt can only
\* come from a pre-fence start (receipt rollback implies count = 0).
I4_FenceMonotone ==
  /\ (phase \in PreFence) => count = 0
  /\ receipt = "rollback" => count = 0 /\ phase = "resolved"
  /\ (phase \in FencePhases) => image = "new"

\* I5: a verified rollback always has a finite way out; the fixed build never
\* reaches the permanent stuck refusal. Hold is the intentional fail-closed
\* diagnostic terminal.
I5_NoStuck == run # "stuck"
I5_RecoveryExit ==
  /\ run = "end" => phase = "resolved"
  /\ run = "hold" => phase \in FencePhases \/ evidence # "ok"
      \/ (phase = "resolved" /\ receipt = "rollback")

\* I6 (B3): a rollback-direction cleanup of the marker may only happen with the
\* durable rollback receipt; a commit-side resolved attempt (receipt none) must
\* never be treated as a rollback and cleaned by the rollback reconciler.
I6_ReceiptGatedCleanup ==
  (marker = "absent" /\ phase = "resolved" /\ image = "old")
    => receipt = "rollback"

\* I7 (B1/B2): a watchdog claim (.watch) can only exist while the attempt is in
\* rolling_back (claim-first), never after the fence crossed; and a committed
\* candidate always has its marker available to confirm (not stuck behind .watch).
I7_ClaimBeforeWatch ==
  IsWatch(marker) =>
    phase \in {"rolling_back", "resolved"}
    \/ (phase = "committed" /\ run = "off")
I7_CommittedMarker ==
  phase = "committed" => marker \in {"ready", "applied", "confirm"} \cup WatchMarkers

AllSafe == TypeOK /\ I1_BackupBeforeGen /\ I2_WriterMutex /\ I3_AllTracksBeforeCommit
          /\ I4_FenceMonotone /\ I5_NoStuck /\ I5_RecoveryExit
          /\ I6_ReceiptGatedCleanup /\ I7_ClaimBeforeWatch /\ I7_CommittedMarker

\* ===========================================================================
\* REACHABILITY PROBES (negated targets; TLC must report a shortest witness)
\* Each probe is independently BFS-checked by tools/graph_check.py.
\* ===========================================================================
ProbeHubCommit        == ~(site = "Hub"  /\ run = "end" /\ phase = "resolved" /\ receipt = "none")
ProbePairCommit       == ~(site = "Pair" /\ run = "end" /\ phase = "resolved" /\ receipt = "none")
ProbeSoloCommit       == ~(site = "Solo" /\ run = "end" /\ phase = "resolved" /\ receipt = "none")
ProbeRollbackAfterCrash == ~(site = "Pair" /\ crashes > 0 /\ run = "end"
                             /\ phase = "resolved" /\ receipt = "rollback" /\ image = "old")
ProbeGuardianPrev     == ~(site = "Solo" /\ guardPrev /\ phase = "resolved"
                           /\ receipt = "rollback" /\ run = "end")
ProbeCommittedUnclaim == ~(phase = "committed" /\ IsWatch(marker) /\ run = "off")
ProbeFivePointCleanup == ~(phase = "resolved" /\ receipt = "rollback"
                            /\ marker = "absent" /\ run = "end")
ProbePartialFence      == ~(site = "Pair" /\ count = 1 /\ phase = "commit_unknown"
                           /\ run = "hold")
ProbeMismatchHold      == ~(evidence = "mismatch" /\ run = "hold")
ProbeBackupResume      == ~(site = "Pair" /\ phase = "quiesced" /\ backup
                            /\ work = "idle" /\ run = "up" /\ crashes > 0)
ProbeMigrateResume     == ~(site = "Pair" /\ phase = "may_commit" /\ count = 1
                            /\ work = "idle" /\ run = "up" /\ crashes > 0)
=============================================================================
