# Manager hot handover

Status: design (P0), revised after an independent feasibility review. Nothing in this document is implemented yet unless
it says "today". It is the basis for the implementation PRs in [the PR plan](#pr-plan). Read [managers.md](managers.md)
for what a manager is and [../operations/upgrade.md](../operations/upgrade.md) for how a manager's service finds a new
binary.

## 1. Goal: an upgrade nobody notices, and where that stops

A manager (`server/internal/assistant`, with `server/internal/devices` and `server/internal/extmgr` in the same process)
moves to a new binary **without waiting for it to be idle**, and on the normal path **without anyone noticing**.

On the normal path, a switch that is confirmed on its first try:

1. **No visible error.** No app, Agent tool call, channel or extension sees `assistant_offline` or a dropped request.
   Calls made during the switch wait a little at the hub, then succeed.
2. **Nothing lost.** Every timer, pending wake and queued event that existed before exists after.
3. **Nothing done twice.** No push, channel message, mail, session start or paid model call is repeated because two
   processes both thought they owned it.
4. **No idle gate.** The switch starts once the new binary checks out. It does not wait for conversations, scheduled
   sends or live views to end.
5. **Exact TakeBack before Confirm.** If the new binary fails before it is confirmed, the old one takes back the same
   state, with nothing lost and nothing repeated.

The target is a switch window (Freeze to Confirm) under 5 s at p99. The hub holds the manager's traffic for at most
15 s in total.

**Not everything is unnoticed.** Several paths are noticed by design, and they are listed in
[§9](#9-known-perceptible-degradations). The main ones:

- an open voice or audio stream defers the switch, and is cut when the deferral runs out;
- a TakeBack can outlast the hold;
- a crash in the middle of a switch restarts the extensions;
- startup work that runs after Confirm has no TakeBack.

This document does not claim more than that.

The bounded wait of [§10](#10-stopgap-bounded-wait-before-hot-handover-ships) is a stopgap until hot handover ships. It
is not a milestone on the way there.

### Why the upgrade waits today

This was checked against `main` at `e2d04c1791`.

- **The service paths wait for idle with no limit.** `runBoundManager` (`personad manager run` under a service) and
  `runBuiltinBound` (the built-in manager's own service) both set `watch.waitUntilIdle = true`
  (`server/internal/manager/run.go`, lines 144 and 301). `binaryWatch.waitIdle`
  (`server/internal/manager/builtin_service.go`) stops at `idleMost` (30 min) only when `waitUntilIdle` is false (the
  check at line 946). No production path sets it false. While it waits, the manager reports `pending_restart: true`
  through `manager.status`.
- **The development path waits with no limit too.** `prepareDevelopmentManager`
  (`server/internal/assistant/devupdate/follow.go`) polls every 10 s until `canStop()` holds. It discards the busy
  reason (`ok, _ := idle(check)`).
- **What counts as busy.** `managerIdle` (`server/internal/assistant/idle.go`) returns the *first* reason it finds:
  - requests being answered for the hub or for computers, and hub events not handled yet;
  - `extmgr.Manager.Serving()`, which counts every relayed extension request plus every open WebSocket. Voice calls and
    live views are counted together. The `assistantwire.SocketRoutes` (meeting audio, dictation, A2A) are left out;
  - `taskStarting`, a scheduled send, a channel answer, a work triage;
  - any of the manager's own (`Assistant`) conversations on its configured machine that is working or compacting;
  - "its conversations' machine does not answer".

  The 10 s sampling period is `idleCheck` in the binary watcher, not part of `idle.go`.
- **Child mode does not use this wait.** The hub's child manager restarts with the hub's slot switch, so it is held
  only by the hub's own update wait.
- **The incident that started this work was the hub's wait, not the manager's.** `GET /api/v1/hub/update` returned
  `state: "waiting_idle"` with a `busy[]` list. Both come from the hub's `updateBusy()`
  (`server/internal/hub/selfupdate_install.go`).
  - `updateBusy()` skips runner-hosted sessions only when all four of these hold: the hub runs under an edge slot, the
    node advertises `node_update`, it advertises `node_runner_v1` or `session_host_v1`, and the machine is not `local`.
  - An automatic update waits with no limit. A manual one gives up after `updateManualIdle` (2 h).
  - So a node without `node_update` that runs long-lived conversations blocks the hub's update indefinitely.

  A seamless upgrade needs both the hub layer ([§7.2](#72-hub-updatebusy)) and the manager layer fixed.

## 2. Invariants

### 2.1 Single writer: how it holds today

These were checked against the current code.

- **One lease row.** The lease lives in the dedicated `manager_writer_leases` table (`lease_key = ManagerWriterLeaseKey`,
  `server/internal/db/writer_lease.go`): `{epoch, holder, token, acquired_at, expires_at, released}`, with acquire,
  takeover, and release mirroring a fail-closed sentinel to `settings` for N-1 rolling-upgrade/rollback compatibility
  while steady-state renewals and write fences never touch `settings`.
  - Each acquire increments `epoch`.
  - Acquire succeeds only when the row is released, expired, or already held by the same holder.
  - The TTL is 15 s, renewed every TTL/3 (`server/internal/assistant/writer_lease.go`).
  - `TakeoverManagerWriterLease` is used only in tests.
- **Start order.** `assistant/main.go` acquires the lease *before* it starts any loop or writer.
  - A new instance waits until the old one **released** the lease (a clean stop releases it, so there is no TTL wait)
    or until the lease expired (after a crash, up to 15 s).
  - Nothing preempts.
- **Stop order.** `drainInflight` runs first: it marks the service stopping, disarms the relay and supervise timers, and
  waits up to 5 s for tracked work, approval result deliveries among it. Then devices stop (they hand machines over
  through `hub.warm_machines`), then extensions (the manager's child processes). The renewal stops and the lease is
  released last. Renewal goes on after the run's context ends, for at most `WriterLeaseStopHold` (30 s,
  `server/internal/assistant/dbpools/writer_lease.go`), but nothing bounds the stop as a whole: it waits for its
  background jobs without a deadline, a standalone manager's systemd unit leaves `TimeoutStopSec` at its 90 s default,
  and the hub edge's slot switch does not kill an old hub's manager that outlives that hub. So the lease can still
  lapse, or be lost, while the old process drains and holds machine connections; the send fence below is what keeps it
  from sending what its successor sends too (#35996).
- **Send fence.** `dbpools.WriterLeaseFence` says whether the manager is still sure it alone holds the lease. Only a
  renewal it timed itself makes it sure: `RenewWriterLease` renews once before it returns, so the acquisition's answer,
  which may come late, counts for nothing. A renewal that succeeds makes it sure for two thirds of the TTL from when that
  renewal began, by the monotonic and the wall clock both, checked on every `Context` call; it lapses when no renewal
  succeeds in that time, and ends for good when the renewal ends (stop, the hold ran out, the lease was lost). Its last
  third is the margin: a send under way sees its context end before a successor can acquire the expired lease. It
  assumes the database's clock keeps pace with the manager's.
  - `writerlease.Watch.Bind` ties a send's context to the fence, so a send under way ends with it. `sendRelay` runs the
    node call within it and refuses once it ended; the relay drain runs within it and, when the fence ended before a
    message went out, leaves the queue as it was. `deliverApprovalResult` runs within it, and a direct send the fence
    refused is not queued instead. `approvaldurable.JournalFlow.DeliverResults` checks it before every result. What is
    left stays in the journal and the relay queue for the next pass or the next manager.
  - A result whose save the store refused because the lease was lost (`JournalBook.Finished`) is rolled back from memory
    and never delivered, so the old process cannot report an outcome that contradicts the one its successor recovers.
    After any other failed save (a busy pool, a dropped connection) the result stays in memory and is delivered within
    the fence like any other, and the next save of the journal persists it.
  - `drainInflight` stops the journal's background deliveries (`JournalFlow.Sends.Stop`): a result that finishes later
    stays in the journal for the next manager.
  - A forced takeover (`TakeoverManagerWriterLease`, tests only) is seen at the next renewal, up to a third of the TTL
    later; the fence covers successors that acquire an expired or released lease.
- **Lost lease.** A renewal or a fenced write that finds the lease lost stops the manager (`onLost`); the renewal ends
  the send fence first. A manager already stopping has nothing left for `onLost` to stop: there the fence is what holds.
- **What the DB fence covers.** `checkWriterLeaseTx` locks the lease row `FOR KEY SHARE` inside the write transaction
  (compatible with same-holder `FOR NO KEY UPDATE` expiry renewals while still serializing with `FOR UPDATE` epoch/release
  transitions). It is called from:
  - every settings write in `server/internal/db/settings.go` (`PutSetting`, `UpdateSetting`, `PutSettings`,
    `CompareSetting`, `CompareSettingRevision`, `CompareSettingsRevisions`);
  - `server/internal/db/assistant_relay_later.go`;
  - `server/internal/db/todo_answer.go`.

  **It does not cover** the manager's other tables (`manager_outbox`, `held_operations`, urgent calls, which use their
  own CAS), or any external side effect: hub bus calls, node calls, extension RPC, model HTTP, SMTP. Of those, only
  approval results and relays run within the send fence.

So the single writer holds today **by process order**, and only approval results and relays are fenced.

### 2.2 Invariants hot handover keeps

- **I1 (one epoch acts).** At most one process emits external side effects: the holder of the current epoch, once it is
  confirmed.
- **I2 (frozen means silent).** From Freeze to Confirm no external side effect leaves either process. The hub replays
  held traffic only after Confirm ([§4.8](#48-confirm)).
- **I3 (nothing in flight crosses the exec).** Before exec, every side effect already started has finished, or the
  switch aborts and the old process thaws. Work not yet started is either derived again from the database or carried in
  the snapshot. That includes bytes an extension already sent that the manager had not yet handled.
- **I4 (probation is read-only).** Until Confirm the new process runs only startup stage A, which makes no settings
  write except into an in-memory overlay ([§4.7](#47-startup-in-two-stages-new-process)). Startup DDL migrations are the
  exception. Their N-1 safety rests on F4 ([§8](#8-n-1-compatibility-and-takeback)).
- **I5 (epochs only move forward).** Every lease transition is a compare-and-set that moves the epoch up: handover
  `e→e+1`, TakeBack `e+1→e+2`, self-reclaim `e→e+1` by the same process.
- **I6 (the hub talks to one epoch).** The hub refuses a manager bus hello whose epoch is below the highest it has
  persisted for that manager ([§5.4](#54-hub-bus-fence)). This does not depend on the client understanding anything new.

## 3. Work classes

| Class | What | Examples | Handover treatment |
|---|---|---|---|
| A | Intent already durable in Postgres, derived again at start | schedule delayed waits, `relay_later`, `manager_outbox`, `todo_answer`, supervision dedup, stuck watch, task turns, interactive turns, machine handoffs, held operations, warm machines | none |
| B | Short request/response in flight | hub and app calls, Agent tool calls, `conversation_inflight` writes, `taskStarting`, scheduled sends, channel answers, relay deliveries, A2A requests | bounded drain after Freeze; new ones are held at the hub, the node or the gate; abort and thaw if the budget runs out |
| C | In-memory timers, waits and ledgers | [§6.3](#63-class-c-in-memory-state) | derived again from the database where the audit says so, otherwise written to the snapshot |
| D1 | Extension child processes | connectors, the voice extension's process | inherited across exec ([§6.4](#64-class-d-streams-and-child-processes)) |
| D2 | Live views | extension live-view WebSockets | the client's socket to the hub stays up; the hub re-dials upstream after Confirm |
| D3 | Voice and audio streams | voice calls, meeting audio (`GET /api/v1/recordings/{id}/audio`), dictation | defer the switch, up to a cap; cut when the cap runs out (**perceptible**, [§9](#9-known-perceptible-degradations)) |
| E | Conversation turns | the manager's own conversations, Agents' turns | hosted by the node (`session_host_v1`); events come back through `state.load` and `session.watch` `since_seq`; never block |

## 4. The protocol

The manager's protocol follows the node's (`server/internal/sessionhost/handover/coordinator.go`): Freeze, Snapshot,
Spawn, Reattach & Verify, then Commit or Rollback (`server/internal/sessionhost/snapshot.go`).

There are two spawn modes:

- **Service and standalone mode** ([§4.6](#46-service-and-standalone-mode-exec-in-place)) execs in place. The PID stays
  the same, so systemd and launchd see nothing.
- **Hub child mode** ([§4.10](#410-hub-child-mode)) rides the hub's slot switch.

Blue-green with two manager processes was rejected for service mode. The 1 to 3 s it would save is absorbed by the
hold, and it would need a resident launcher.

```
Preflight → Freeze → Drain → Snapshot → Commit lease → Spawn → Stage A (probation) → Verify → Confirm → Stage B
                 └── failure before Spawn: Thaw ──┘   └── execve fails: self-reclaim, Thaw
                                                      failure after Spawn, before Confirm: TakeBack
```

### 4.1 Preflight (old process, nothing frozen)

- The binary checks out: the existing `checkBinary` test, the restart-loop guard, and `confirmedReplacement`.
- **On macOS the new binary must have arrived by `rename`**, with a new inode, not by writing over the old file in
  place. The kernel caches code signatures per vnode, so an exec of a file overwritten in place can be killed with
  `SIGKILL`. `binaryWatch` already compares file identity. Preflight also refuses a file whose inode equals the running
  one but whose content changed, and falls back to a restart.
- **Handover capabilities.** The new binary answers `handover-caps {snapshot_formats:[…], handover_proto:N}`. Without
  that answer, the switch falls back to a restart, or to the stopgap.
- **Schema gate.**
  - The database generation must lie inside the new binary's `CurrentCompatibility` Read and Write windows
    (`server/internal/db/migration_ledger.go`).
  - The update must not declare a controlled Manager cutover (`ManagerCutoverGeneration` = 0 in
    `server/internal/managerupdate/controlled.go`). A controlled cutover takes a stopped database backup
    (`server/internal/upgrade/cutover.go`). It is announced maintenance and never hot.
- **Voice gate (first check).** If a class D3 stream is open, defer and check again every 10 s, up to 2 h. When the cap
  runs out, the switch proceeds and cuts the stream ([§9](#9-known-perceptible-degradations)). This check alone is not
  enough: Freeze checks again ([§4.2](#42-freeze)).
- **Keep the old binary for TakeBack.** On Linux, `/proc/self/exe` is linked or copied to `<manager dir>/handover/prev`.
  On macOS the running file is copied when `binaryWatch` first sees the new one.

### 4.2 Freeze

1. **Close `sideEffectGate`** ([§5](#5-sideeffectgate-the-producer-registry-and-the-hub-fence)). Every registered
   producer now blocks at the gate.
2. **Refuse new class D3 streams.** Admission for D3 sockets is closed in the same critical section that closes the
   gate.
3. **Check the voice gate again.** If a D3 stream is open (one opened between the first check and step 2), **thaw** at
   once and go back to Preflight's deferral. This closes the race between the first check and Freeze.
4. **Tell the hub** (`manager.handover {phase:"freeze", epoch, deadline}`). The hub starts holding manager-bound
   traffic ([§7.1](#71-hub-hold)) and acknowledges once it holds everything new.
5. **Tell each connected node** (`manager.handover {phase:"freeze"}`). Nodes hold their outbound events and
   manager-bound tool calls ([§7.3](#73-nodes)).
6. **Stop each extension reader at a frame boundary.** Extensions push events of their own, not only answers. So
   waiting for calls to end is not enough.
   - Each extension RPC reader gets `SetReadDeadline(now)` on its pipe, which interrupts a blocked read.
   - The reader finishes the frame it is decoding if the frame is complete in its buffer, then stops.
   - Bytes already read into its `bufio` buffer that do not yet form a whole frame are **kept as residual bytes** for
     the snapshot.
   - Nothing that left the extension is lost.
7. **Pause the loops** started in `Service.Run` and by the kernel. Each takes a `freeze` token at the top of its tick,
   so a paused loop holds no lock and has nothing in flight.

### 4.3 Bounded drain

Wait for class-B work already started: `BusHub.answering`, `nodeAnswering`, `conversation_inflight`, `taskStarting`,
schedule `Sending`/`Inflight`, `relays.inflight`, `sentinelWg`, `notifs.deliveryWG`, the Inbox task-event queue, the
devices' per-machine event queues, and in-flight extension RPC.

- **Budget: 5 s** (`defaultShutdownDrainTimeout`).
- **Requests waiting on a person are not drained.** That covers `interaction.create` and `computer.elicit`
  (`waitsOnPerson`). The node asks again after reconnecting, as today.
- **The drain converges.** Nothing new can join, because the hub, the nodes, the gate and D3 admission all hold.
- **When the budget runs out the switch aborts:** the gate reopens, the hub and the nodes are released, extension
  readers resume with their residual bytes, and the switch is retried after 30 s, 2 min, then 5 min.

  Aborting is what keeps I3. The status shows `handover_drain` with refs.

### 4.4 Snapshot

The old process writes one fenced record, `assistant.handover`, to the manager database:

```
{format: 1, generation: G+1, from_epoch: e, from_build, to_build, created_at,
 successor_token, takeback_token,            // secrets: they live only in this row
 digest,                                      // sha256 of participants and extensions
 participants: {"<name>": {version, data}, …},
 extensions: [{id, pid, start_time, fds: {stdin, stdout, log}, residual_b64}, …],
 state: "pending" | "adopted" | "confirmed" | "rolled_back" | "expired"}
```

- **Participants.** Each participant ([§6.3](#63-class-c-in-memory-state)) writes a versioned part through
  `HandoverParticipant`: `Snapshot(ctx) (version, json, error)` and `Restore(ctx, version, json) error`.
  **A participant must keep reading its previous version**, so a newer binary restores an older snapshot and the old
  binary restores its own snapshot on TakeBack.
- **Extensions.** Each extension records its pid, the **process start time** (so a reused PID is never mistaken for it),
  the descriptor numbers, and the residual bytes from [§4.2](#42-freeze).
- **Tokens.** The tokens are read from this row by whoever adopts. They never travel through environment variables, the
  hub's memory or the edge.
- **Retention.** Until Confirm, the previous generation is kept too. Confirm drops the older ones, as the node's Commit
  stage does.

### 4.5 Commit lease

`HandoverManagerWriterLease(lease, successor_token, takeback_token)` is a CAS in `server/internal/db/writer_lease.go`. In
one transaction it:

- checks that `(holder, token, epoch e)` is current;
- sets `handover_to = successor_token`, `takeback = takeback_token` and `handover_until = now + 30 s`;
- refuses the old token from then on: `checkWriterLeaseTx` fails it, which is I2 at the database;
- makes a plain acquire refuse the row while `handover_until` is in the future, so no third process steps in.

After `handover_until` a plain acquire works again. That is the expiry path in [§4.10](#410-hub-child-mode) and
[§4.9](#49-takeback-and-crashes).

### 4.6 Service and standalone mode: exec in place

1. **Clear `FD_CLOEXEC`** on the descriptors to inherit:
   - each extension's RPC stdin and stdout and its log pipe (`server/internal/extension/host/host.go` creates them with
     `os.Pipe`, close-on-exec);
   - the run lock.

   Two rules apply:
   - **Use `(*os.File).SyscallConn()` and `Control`.** `File.Fd()` puts the descriptor back into blocking mode.
   - **Hold `syscall.ForkLock` for writing** from the first flag change until `execve`. Otherwise a concurrent
     `exec.Command` in another goroutine would leak these descriptors into an unrelated child.
2. **`execve`** the new binary with `PERSONA_MANAGER_HANDOVER=<G+1>`. Extension children keep running, and their parent
   PID does not change.
3. **If `execve` returns** (an error: the file vanished, `ENOEXEC`, a signature refusal), the old process is still
   there, but Commit lease already invalidated its token. It **reclaims itself**:
   - it calls `AdoptManagerWriterLease(successor_token)`, the same CAS a successor would use, which moves the epoch to
     `e+1` under its own name;
   - it sets the descriptors back to close-on-exec;
   - it marks the record `rolled_back`;
   - it thaws.

   Nothing was emitted, so nothing is lost. The binary is marked as tried by the restart-loop guard.

### 4.7 Startup in two stages (new process)

Startup is split by **code**, not by queueing individual writes. More than 200 non-test call sites under `assistant`,
`devices` and `extmgr` write settings. Queueing them one by one would break the many that read back what they wrote,
branch on a CAS result, or have in-memory effects (key rotation). It would also lose the queue if the process crashed
between Confirm and the flush.

**Stage A (probation, read-only).** Stage A does only the following, and the database rejects anything else:

- **Lease.** `AdoptManagerWriterLease(successor_token)` moves the epoch to `e+1` with `probation = true`. While
  `probation` holds, `checkWriterLeaseTx` rejects every settings write with `ErrWriterLeaseProbation`, and stage A
  treats such a rejection as a **Verify failure**.
- **Snapshot.** Read `assistant.handover` for G+1, check the digest, restore every participant.
- **Extensions.** Adopt them:
  - for each recorded extension, call `wait4(pid, WNOHANG)` first;
  - `ECHILD` means it was already reaped by the old process, and the PID may now belong to someone else. It counts as
    exited and is started fresh. **Never** send a signal to a recorded PID before `wait4` confirms it is still this
    process's child with the recorded start time;
  - a live child gets its residual bytes fed to its new reader, then `extension.reattach` on its RPC channel. One that
    does not answer within 5 s is restarted.
- **Hub.** Connect with `manager.hello {…, epoch: e+1, handover: G+1, probation: true}`. The hub accepts it but **does
  not replay held traffic yet**.
- **Nodes.** Nodes reconnect within their 5 s `reconnectGrace`. Warm machines hide the gap from clients.
- **Settings overlay.** A few stage-A steps must read back what they write, for example a key rotation's new key or the
  warm machines record. Those writes go to an **in-memory overlay** at the `db.Setting` layer, and reads consult the
  overlay first. On probation there is no other writer, so the overlay's eventual CAS cannot conflict.

**Verify** checks that:

- every participant restored;
- the hub connection is up;
- every extension that ran is running or was restarted;
- no stage-A settings write reached the database;
- the startup health checks pass;
- every node that was connected at Freeze is back, within 10 s.

Whether stage A really is clean is proven by the freeze drill and the runtime assertion
([§5.3](#53-proving-the-registry-is-complete)), not by a hand-made list.

**Stage B (after Confirm)** runs all other startup logic, in its current order: every loop, every startup write,
recovery sweeps.

### 4.8 Confirm

1. **Confirm the lease and flush the overlay in one transaction.** `ConfirmManagerWriterLease` clears `probation`, and
   the same transaction writes the stage-A overlay. The lease row and the settings live in the same table, so this is
   one transaction. There is no window where the lease is confirmed and the overlay is lost.
2. **Mark the record `confirmed`** and drop older generations.
3. **Open the gate.**
4. **Tell the hub `manager.handover {phase:"confirmed", epoch: e+1}`.** Only now does the hub replay held traffic. Before
   this point a TakeBack could still discard what had been handed to the new process.
5. **Run stage B.**
6. **Record the switch** in `.binary-restart.json`, as today.

**The boundary.** A failure in stage B happens **after** Confirm, so it has no TakeBack. It is handled the way any
manager fault is handled today: the manager restarts on the new binary, and the restart-loop guard stops a loop.
Verify's promise covers stage A only.

### 4.9 TakeBack and crashes

**TakeBack before Confirm, with the new process alive** (Verify failed, or stage A hit a probation write):

1. It closes its gate. The gate was never opened.
2. It marks the record `rolled_back` with the reason.
3. It sets the descriptors to inherit again, under `ForkLock`.
4. It execs `<manager dir>/handover/prev` with `PERSONA_MANAGER_HANDOVER=<G+1>:takeback`.

The old binary then:

- moves the epoch to `e+2` with `TakeBackManagerWriterLease(takeback_token)`, reading the token from the record;
- restores the same snapshot (its own format), adopts the extensions as in stage A, and confirms;
- leaves the failed binary marked as tried.

Nothing was emitted since Freeze (I2), nothing held was replayed (it waits for `confirmed`), and nothing shared was
written in a new shape (I4). The state is therefore exact. **The hold may still run out:** Freeze, then the failure,
then the TakeBack, then Confirm can exceed 15 s. Calls held that long get `assistant_offline`, as today
([§9](#9-known-perceptible-degradations)).

**A crash between Exec and Confirm** is noticed. systemd or launchd starts the new binary with a **new PID**:

- The inherited pipes are gone.
- systemd's default `KillMode=control-group` has already killed the extensions with the old process. The manager units
  in `server/internal/manager/service.go` and `server/internal/manager/builtin_service.go` set no `KillMode`.
- The new process finds an unconfirmed record whose `handover_until` has passed. It acquires the lease normally and
  restores the snapshot, so no state is lost. **The extensions restart and their in-flight work is lost**
  ([§9](#9-known-perceptible-degradations)).

The same holds for a crash after Confirm, which is an ordinary manager restart.

### 4.10 Hub child mode

In child mode the manager's lifetime is the hub slot's, and the hub edge (`server/internal/hubedge`) switches slots. The
order is fixed:

1. **Edge hold.** The edge holds client traffic, as it does for every slot switch. Until activation **the edge owns the hold**:
   a hold in the old hub's memory would not survive the slot switch. After activation the new slot's hub holds
   manager-bound calls (step 5). The 15 s budget is shared by both, not 15 s each.
2. **The old child** runs Freeze, Drain, Snapshot and Commit lease, then exits. There is no exec, and extensions do not
   survive in this mode: they are children of the old child and restart ([§9](#9-known-perceptible-degradations)).
3. **The new slot's hub** starts its child with `PERSONA_MANAGER_HANDOVER=<G+1>`. That is the generation, not a secret.
   The child reads `successor_token` from the `assistant.handover` record, runs `AdoptManagerWriterLease`, and runs
   stage A without the extension step.
   - If `handover_until` has already passed (the new slot was slow, or its hub restarted), the child acquires normally
     and **still restores generation G+1 from the snapshot**.
   - There is no failure mode where a lost token loses the snapshot.
4. **The edge activates the new slot.** Node and client traffic reaches the new child only from here. That is why
   Verify comes after activation.
5. **Verify**, as in [§4.7](#47-startup-in-two-stages-new-process).
   - From activation until the manager confirms, the **new slot's hub** holds manager-bound calls.
   - That hold lives in the slot that will either be committed or discarded, so it does not have to survive another
     switch.
6. **The manager confirms**, as in [§4.8](#48-confirm).
7. **The new slot confirms to the edge** (`MsgConfirmed`), and the edge commits. The hub's update confirmation
   (`finishConfirmation` in `server/internal/hub/selfupdate.go`, which calls the edge's `Confirmed`) additionally waits
   for its child manager's `confirmed`, or for the switch to be marked a degraded restart (`fallback_restart`).

**Rollback after activation already exists.** This was verified in `server/internal/hubedge/edge_loop.go`.

- **The confirm window.** For a `KindUpdate` switch, `switchTo` activates the new slot and starts `confirmBy`, a timer of
  `ConfirmWait` (`defaultConfirmWait`, 3 min), and records `confirmBuild`.
- **Confirming.** A `MsgConfirmed` from the new slot reaches `confirm`, which clears the timer.
- **Not confirming.** When the timer fires, `unconfirmed` takes the previous build through `RestoreUpdate`, records it
  with `setRollback`, and restarts it. This is the hub's own blue-green confirm and timeout path in production today.
- **Rolling back early.** The active slot can also ask for a rollback without waiting for the timer, through the
  existing `MsgSwitch` with `Kind: rollback`.

**TakeBack in child mode is therefore the slot rollback.**

1. When the child manager's stage A or Verify fails, the new slot does not confirm, and asks the edge to roll back
   early.
2. The old build's hub starts a child with `PERSONA_MANAGER_HANDOVER=<G+1>:takeback`. That child moves the lease from
   `e+1` (on probation) to `e+2` with `takeback_token`.
3. Any surviving new child fails its next renewal and exits through `onLost`.

The CAS, not process order, decides who writes.

**Timeouts, aligned from the inside out.** Each layer gives up before the layer outside it does:

| Layer | Deadline | On expiry |
|---|---|---|
| traffic hold (edge before activation, then the new hub) | 15 s in total | calls get `assistant_offline`; the switch goes on |
| child manager: adopt to Confirm (stage A plus Verify, nodes within 10 s) | 20 s | the manager reports failure; the slot asks for an early rollback |
| hub update confirmation (`updateConfirmIn`) | 2 min | the hub's own existing failure handling |
| edge `ConfirmWait` | 3 min | `unconfirmed` rolls the slot back |

The manager's 20 s sits well inside the hub's 2 min and the edge's 3 min. So the edge never rolls back a switch the
manager is about to confirm, and a failed manager never leaves the slot waiting for the full 3 min. The 20 s and 15 s
values are configuration, and the H8 PR adds a test that pins this ordering.

A plain slot switch of kind `restart` has no confirm window. A child-mode handover therefore always runs under an
update switch, or under a restart switch whose Verify drops the node check and has no TakeBack. The status records the
latter as `fallback_restart`.

### 4.11 Modes and platforms

| Mode | Spawn | Extensions survive | Hold owned by |
|---|---|---|---|
| Service, Linux and macOS (`PERSONA_ASSISTANT_DEPLOY=service`) | exec in place | yes | hub |
| Standalone `manager run`, Linux and macOS | exec in place | yes | hub |
| Hub child (`deploy: child`) | the new slot's child | no (restart) | edge, then the new slot's hub |
| Docker | container restart; no hot handover | no | none (stopgap applies) |
| Windows | no manager service today (`runBoundManager` watches only on Linux and macOS) | n/a | out of scope |

## 5. `sideEffectGate`, the producer registry and the hub fence

### 5.1 The gate

`sideEffectGate` is a process-wide value with three states: `open`, `frozen` and `probation`. A producer calls
`gate.Pass(ctx, producerID)` before it emits. The call:

- returns at once when the gate is open;
- **blocks** while frozen or on probation, never failing;
- returns `ctx.Err()` only when the caller's own context ends.

A goroutine blocked at the gate when the process execs or exits disappears. That is safe only for producers whose
intent is class A or carried in the snapshot ([§6](#6-audit)). Any other producer must be reworked before it registers;
until then it counts as unregistered.

### 5.2 Where the gate sits (choke points)

| Choke point | Covers |
|---|---|
| `BusHub.DeviceCall`, `AppCall`, `NotifyRequest`, `Tell`, `Broadcast`, `Snapshot`, and the outbox's `sendPush`, `sendBroadcast` and `handOver` (`server/internal/assistant/bus.go`, `server/internal/assistant/outbox.go`) | everything to the hub, including the in-process `localDeviceCall` and `localAppCall` |
| `devices.Devices.CallNode` and the devices' send paths (`server/internal/devices/devices.go`) | session start and send, `node.configure`, the resource queue, idle-compact settings, codexq, bundle review, model runs through a node |
| The `ai` client (`server/internal/ai/ai.go`) | paid model calls made over HTTP |
| Mail sending (`server/extensions/mail/program/send.go`) | SMTP |
| extmgr's outbound calls and the extension host's RPC write (`server/internal/extension/host/host.go`) | connectors, bots, Feishu/Lark transport, transcription, extension RPC |
| Background leases (`ManagerBackgroundLease`) | inbox routing, triage and progress jobs, which stop renewing while frozen |

### 5.3 Proving the registry is complete

Completeness is enforced by checks, not by reading code once:

1. **Static rule (archguard style).** Inside `server/internal/assistant`, `server/internal/devices`, `server/internal/extmgr`
   and `server/internal/modules`, the following are allowed only inside the gated wrappers:
   - `rpc.Peer.Call` and `Notify`;
   - `buswire.Call`;
   - `http.Client.Do`, `Get` and `Post`;
   - `net/smtp`;
   - writes to an extension's RPC pipe.

   Anything else fails `go test` and names the wrapper to use. Existing exceptions form a baseline that only shrinks.
2. **Runtime assertion.** In tests and DEBUG builds, a transport call while the gate is not open panics with the
   caller's stack. So does a settings write that reaches the database while on probation. In release builds both are
   counted (`handover_gate_bypass`, `handover_probation_write`) and shown in the switch status.
3. **Freeze drill.** In CI, start a manager with every module on fakes, close the gate, and advance a fake clock 24 h
   through every loop. Then:
   - assert no transport saw a call;
   - snapshot, then run stage A of a second `Service` and assert no settings write reached the database;
   - confirm, then assert that the side effects emitted equal those of an unfrozen run over the same 24 h. No more and
     no fewer.

A new producer that bypasses the gate fails check 1 when it is written. One that hides behind reflection or a new
transport fails check 2 in tests and check 3 in CI. Checks 2 and 3 also prove stage A is read-only.

### 5.4 Hub bus fence

**Today** `busAccept` (`server/internal/hub/bus.go`) replaces an existing connection unconditionally (`CloseReplaced`),
and the client reconnects after `CloseReplaced` like after any error (`server/internal/bus/client.go`). So two processes
can push each other out in turn. The fence goes **on the hub**, so that it works without the client's cooperation.

- **Compare first.** `manager.hello` carries `epoch`. `busAccept` compares it with the manager's **watermark**, the
  highest epoch accepted:
  - lower: refused with the existing `CodeStaleConnection`, carrying the watermark. It never displaces the current
    connection;
  - equal: accepted, since it is the same process reconnecting;
  - higher: accepted, and the watermark moves up.
- **The watermark is persisted** per manager in the hub database (`hub_settings`), not only in memory. Otherwise a hub
  restart or slot switch resets it, and an old process that reconnects first would be "current" for a few seconds.
- **A refused process checks the database.**
  - If the lease is no longer its own, it exits through `onLost`, and its supervisor restarts it into a normal acquire.
    No terminal mark is written to disk.
  - If the lease **is** still its own, the hub's watermark is ahead of the database, for example after the database was
    restored from a backup. It raises an alarm (`hub_epoch_ahead`) and the owner resets it explicitly. It does not hang
    silently.
- **Restore and re-pairing.** A controlled restore or re-pairing either resets the manager's watermark on the hub or
  raises the lease epoch above it.
- **Known gap.** A hello without an epoch, from a binary older than this fence (a rollback past it), is accepted as
  today. The fence does not hold for such a binary.

## 6. Audit

The audit read `main` at `e2d04c1791`. Function and field names are the reference; line numbers move.

### 6.1 Producers by subsystem

**Rebuilt** means the intent is derived again from the database (class A). **Drain** means class-B work, drained at
Freeze. **Snapshot** means the in-memory part goes into the record.

| Subsystem | Producer | Side effect | Dedup today | Rebuilt from DB? | Handover |
|---|---|---|---|---|---|
| schedule | scheduled run dispatch (`ClaimDelayedWait`, `server/internal/assistant/schedule/delayed_waits.go`) | message to a session | `assistant.delayed_waits` claimed before dispatch (fenced); a claim without a run id recovers as `delivery_unknown`, never resent | **Yes** | Drain `Sending`/`Inflight`. Snapshot `held`, `deletedBy`, `Clean`, `rounds`, `WaitTold`, `EndedRounds`. |
| relays | queued relay (`server/internal/db/assistant_relay_later.go`) | message to a session | fenced; deterministic `once_id` (`server/internal/assistant/relay_once.go`) kept by the node for 10 min | **Yes** (`assistant.relay`) | Drain `relays.inflight`. Snapshot the backoff maps and `ownerTurns` (`server/internal/assistant/conversations.go`). |
| supervise | digests and signals | message to a session | `assistant.supervision_dedup` reserved before dispatch (fenced); `SupervisePending` in `assistant.relay` | **Yes**, pending signals | Drain `sentinelWg`. Snapshot batch deadlines, `digestUrgency`, `taken`, `endedUncertainHolds` (`server/internal/assistant/supervise_signals.go`). |
| supervise | Agent-send reply waits (`tasks.agentSendWaits`, `server/internal/assistant/tasks.go`) | supervisor wake | none | **No** | **Snapshot.** |
| notifications | `notify.request` pushes | push | the hub's `handed_over` per (manager, id); ids are random | Partly (the outbox is durable) | Gate. Drain `notifs.deliveryWG`. Snapshot pending follow-ups. |
| notifications | owner card reminders (`remindTimer`, `reminded`, `server/internal/assistant/fleet_ix.go`) | reminder push | none | **No** | **Snapshot.** |
| notifications | finished-turn pushes (`turns`, `stopSig`, `pushedSig`) | push | none | **No** | **Snapshot.** |
| outbox | replay of queued pushes and `ws.broadcast` | push, app update | `manager_outbox` plus the hub's `handed_over` | **Yes** | Gate. |
| inbox | external routing, triage, progress jobs | model calls, item writes | one `ManagerBackgroundLease` per job | **Yes** | Leases stop renewing while frozen. |
| inbox | task terminal and progress events (`taskTerm`, `server/internal/assistant/inbox_book.go`) | Inbox note | none | **No** | Drain, snapshot the rest. |
| work | triage and auto-continue (`server/internal/assistant/agents_work.go`) | model call; message to an Agent | `client_msg_id` from `WakeID` via `DeviceSessionSendOnce` | **Yes** (`session_work` plus the startup re-triage) | Drain `work.triaging`. An extra model call is accepted. |
| channels | channel answers (`server/internal/assistant/channels.go`) | chat message | hub send-once guard; Feishu/Lark `uuid` only with a key | Partly (`channelsKey`) | Drain `answering`. Snapshot `answered`, `notified`. Keyless sends **take a key** before they register. |
| extensions | connectors, bots, extension RPC, events pushed by extensions | external writes; inbound events | per tool | No | Drain in-flight RPC. Readers stop at a frame boundary, and residual bytes go into the snapshot. Processes are inherited. |
| voice | urgent calls (`urgentcall`) | phone call | CAS on the row version | **Yes** | Gate. |
| conversations | session start and send, `node.configure` via `CallNode` | Agent action | `client_msg_id` where set | Partly (`recoverTaskStarts`) | Drain `taskStarting`, `conversation_inflight`. Keyless starts **take a key** before they register. |
| model calls | `ai` client, model runs through a node | cost | none | n/a | Drain. Gated. |
| mail | SMTP | email | Message-ID only | n/a | Drain. Gated. |
| todo answers | `server/internal/db/todo_answer.go` | to-do write | fenced plus `ON CONFLICT` | **Yes** | None. |

There is no duplicate risk within one process: a keyless send finishes during the drain, or the switch aborts (I3).
Across two processes, the risk was the bus flapping that the fence closes (I6). The two "take a key" items are for
crash recovery, where a process can die mid-send. They are required before their producers register.

### 6.2 Rebuildable from the database, per subsystem

| Subsystem | Rebuilt from DB | Must snapshot |
|---|---|---|
| schedule | runs, delayed waits, claims | owner holds, clean-round and deletion attribution, wait-told |
| relays | queue, `once_id` | backoff maps, owner turns |
| supervise | pending signals, dedup, holds, stalls, failed batches, stuck watch | batching windows and urgency, `taken`, agent-send reply waits |
| notifications | outbox | delivery follow-ups, card reminders, finished-turn tracking |
| inbox | items, sweep leases | task terminal and progress event queue |
| work | `session_work`, startup re-triage | nothing |
| channels | runs (`channelsKey`) | `answered`, `notified` |
| extensions | registry, configuration | per extension: pid, start time, descriptors, residual bytes |
| conversations | task turns, interactive turns, machine handoffs, held operations | nothing once drained |
| devices | warm machines | nothing: event queues are drained, and node events come back through `state.load` and `since_seq` |
| hub link (`BusHub`) | outbox | nothing: the event queue is drained, and held traffic is replayed after Confirm |

### 6.3 Class C: in-memory state

The audit found 10 groups that are lost on a restart today:

1. agent-send reply waits;
2. Inbox task events;
3. notification follow-ups;
4. owner card reminders;
5. schedule holds and attribution;
6. supervise batching;
7. relay backoff and owner turns;
8. channel and finished-push bookkeeping;
9. the BusHub event queue;
10. the devices' event queues.

Groups 9 and 10 are drained. Groups 1 to 8 are the first `HandoverParticipant`s.

They are snapshotted on **every** clean stop, not only on a handover. Any restart then restores them: an ordinary
restart, a child-mode expiry, a crash after a clean snapshot. That degraded path ships first (H1) and makes ordinary
restarts lossless before exec handover exists.

### 6.4 Class D: streams and child processes

- **D1, extension processes.** These are inherited across exec in service mode ([§4.6](#46-service-and-standalone-mode-exec-in-place)):
  readers stop at a frame boundary, residual bytes go into the snapshot, and stage A adopts the children with `wait4`
  first. They are **not** inherited in child mode, or after a crash.
- **D2, live views.** The client never reconnects. The hub is already the relay, so:
  - the client's WebSocket to the hub **stays up** through the switch, and the hub holds it;
  - after `confirmed`, the hub dials the upstream again to the new manager and asks the extension for a **full first
    frame**, so the view is complete without the client noticing.

  This does not depend on how each client handles disconnects. **It depends on D1:** the extension behind the view must
  survive the exec, so that the re-dialled upstream reaches the same running extension. Where D1 does not hold (child
  mode, a crash), the view's extension restarts and the view is reloaded from scratch
  ([§9](#9-known-perceptible-degradations)).
- **D3, voice and audio streams.** This covers voice calls through the voice extension, meeting audio
  (`GET /api/v1/recordings/{id}/audio`) and dictation (`assistantwire.DictationSocket`). These stream through the
  manager over a connection that may be TLS, and they cannot cross an exec.
  - **They defer the switch** ([§4.1](#41-preflight-old-process-nothing-frozen), with the re-check in
    [§4.2](#42-freeze)).
  - Today meeting audio and dictation do not count toward `Serving()`, so they would simply be cut. Under this design
    they count as D3.
  - The A2A routes in `assistantwire.SocketRoutes` are short requests and are drained as class B.

## 7. Hub and node layers

### 7.1 Hub hold

**Today** the hub answers `503 assistant_offline` at once to every manager-bound call while the manager is not connected
(`assistantOffline` in `server/internal/hub/assistant_link.go`). That code comes from the hub itself, so clients fail
immediately instead of retrying.

**With a handover** the hub holds, from `phase:"freeze"` until `phase:"confirmed"` of the new epoch:

- app calls;
- relayed extension HTTP;
- node-originated manager calls;
- assistant MCP tool calls;
- live-view sockets (D2).

It replays held calls in order **only after `confirmed`**, never on the probation hello. On timeout it answers
`assistant_offline` as today. Requests with `X-Persona-Op-Id` keep their once-only meaning.

In service mode the hub owns the hold. In child mode the edge owns it until activation, then the new slot's hub does
([§4.10](#410-hub-child-mode)). Either way the total
budget is 15 s.

### 7.2 Hub `updateBusy`

- **Exempt a node's hosted sessions whenever it advertises `session_host_v1`.** Today the exemption also needs
  `node_update` and an edge slot.
- **Report each busy item** with its code and machine ([§11](#11-status-layers-schema)).
- **Give the automatic update the same 2 h ceiling as a manual one**, then a notice instead of an endless wait.

A hub restart is already seamless for clients (see [../operations/hub-restart.md](../operations/hub-restart.md)).
Anything in `busy[]` that the restart does not interrupt is a bug, not a reason to wait.

### 7.3 Nodes

During a manager handover a node:

- holds its outbound events;
- holds manager-bound tool calls, so `mcpserver.callNode` retries for up to 15 s;
- treats the manager's disconnect as the planned one it was told about.

This mirrors the node's own `node.restarting` and `restart_barrier`.

## 8. N-1 compatibility and TakeBack

### Schema (DDL)

**Today.**

- Manager migrations are forward-only, embedded, and run at start under an advisory lock. Editing one already on `main`
  is blocked (`scripts/ci/migration_freeze.py`).
- Expand-only is enforced three ways: by `CheckEmbeddedMigrations` (`server/internal/db/migration_contract.go`), by its
  test, and by `scripts/ci/migration_contract_check.py` in CI and the hub's preflight.
- An older build classifies unknown newer migrations as `compatible_ahead` and keeps running.

**Gaps.** These are not checked: added constraints (`UNIQUE`, `FOREIGN KEY`, `CHECK`, `EXCLUDE`), unique indexes,
triggers, function bodies, data backfills (`UPDATE` / `DELETE`) and widened `CHECK` value sets. Five historical files
are also allowlisted.

**Migrations run during probation, and TakeBack does not undo them.** So TakeBack after a migration is safe only if
the migration is safe for the old binary. Nothing in the protocol can guarantee that: **F4 alone does.** F4:

- extends the checker to reject the gaps in new migrations (the allowlist is frozen);
- adds an N-1 job that builds the previous release, migrates a fresh database with HEAD's migrations, and runs the
  previous build's `server/internal/db` tests and a manager start smoke test against it.

**H6 has a hard dependency on F4.** Exec handover does not ship before F4 is enforced in CI. A controlled cutover
(generation bump) is never hot.

### Settings (JSON values)

**Today nothing guarantees N-1.** `db.Setting` unmarshals into the caller's struct, so an older build **drops** fields
it does not know when it writes the value back. A changed field type fails to decode, or decodes wrongly.

- **Before Confirm.** I4 makes TakeBack exact without a settings contract. Stage A writes nothing, and the overlay is
  flushed only at Confirm.
- **After Confirm.** Going back is a forward handover to the older binary, and it needs a contract (part of F4):
  - a registry of manager setting keys with their types and a golden fixture per release;
  - a test that decodes HEAD's fixture with the previous release's type, encodes it again, decodes it with HEAD's type,
    and asserts nothing was lost;
  - setting types that keep unknown fields (a `json.RawMessage` remainder).

  Until that exists, the status marks a confirmed switch as "no hot rollback". The older binary still runs, but newer
  settings fields may be lost. That is in line with `docs/protocol/rolling-upgrade-compatibility.md`.

## 9. Known perceptible degradations

These paths are **noticed by the user** by design. The status names each one with a code
([§11](#11-status-layers-schema)).

| Path | What the user notices | Why it is not hidden | Bound |
|---|---|---|---|
| A voice call, meeting audio or dictation is open | the upgrade waits | a stream through the manager cannot cross an exec | the deferral is capped at 2 h |
| The 2 h voice cap runs out | **the call, recording upload or dictation is cut**: a call must be redialled; a meeting recording resumes from where the hub's audio ends; dictation is lost from that point | no way to carry the stream | once per switch |
| Calls keep starting back to back | **the upgrade can be starved** for the whole 2 h before the cap cuts the call that is open then | Freeze refuses new streams, but each check can find one already open | 2 h, then cut |
| TakeBack | held calls may get `assistant_offline` if Freeze, failure, TakeBack and Confirm take longer than 15 s | the hold budget is fixed | 15 s of hold, then today's behaviour |
| Crash between Exec and Confirm | **extensions restart** (`KillMode=control-group`), their in-flight work is lost, live views reload; state itself is restored from the snapshot | a new PID has no inherited pipes | that switch |
| Child mode | extensions restart on every switch, and live views reload | the child exits; extensions are its children | every child-mode switch |
| Stage B fails after Confirm | an ordinary manager restart on the new binary, with no TakeBack | Confirm already happened | the restart-loop guard |
| `execve` fails | nothing visible: the process reclaims itself and thaws | none needed | none |
| Drain budget runs out | nothing visible: the switch aborts and retries | none needed | retries 30 s, 2 min, 5 min |
| A binary older than the epoch fence connects | the fence does not hold for it (I6 gap) | it sends no epoch | until that binary is gone |
| Docker, Windows | today's restart, or the stopgap | no exec handover there | stopgap limits |

## 10. Stopgap: bounded wait before hot handover ships

Until H6 ships, the existing restart gets a bound, so an upgrade can never hang for hours:

- **Grace period.** After a new binary checks out, keep the idle wait for up to 10 min.
- **Closing in.** Then stop admitting new class-B work and drain with a 60 s budget.
- **Hard limit.** After 30 min in total, restart anyway, as `idleMost` was meant to, and say what was interrupted.
- **What stops counting as busy:**
  - a live view;
  - a conversations' machine that does not answer, for at most 2 min;
  - the manager's own conversations on a machine with `session_host_v1`.

The structured idle report, the `layers` status, and the probe and exemption fixes are shared with hot handover. They
are its foundation, not a separate goal.

## 11. Status layers schema

`GET /api/v1/hub/update` gains `layers`, and `manager.status` gains a `switch` object that the hub copies in. This is a
draft in prose; the JSON schema file is written in the PR that adds the field.

```
layers: {
  epoch:        int      // the hub process's update epoch
  revision:     int      // increases on every change; clients drop stale events
  generated_at: RFC 3339
  target:       {version, build}
  overall:      State
  items: [{
    layer:   "hub" | "manager" | "node"
    id:      string        // "hub", a manager id, a machine id
    name:    string
    state:   State
    from, to: {version, build}
    mode:    "hot_handover" | "restart" | "bounded_wait" | "slot_switch" | "node_handover"
    since:   RFC 3339
    deadline?: RFC 3339
    degraded?: [DegradationCode]   // §9 paths taken by this switch
    blockers: [{code: BlockerCode, count: int, refs: [{kind, id, title?}] (at most 5), since}]
    error?:  {code, message}
  }]
}
State = not_needed | pending | preparing | waiting | draining | switching | confirming
      | switched | rolled_back | failed | blocked
```

**Sources.**

- **hub layer:** the hub's own update state plus `hubedge.Status` (a `Msg` with `Phase`, `Held`, `Slot`,
  `CutoverProto`; `server/internal/hubedge/control.go`).
- **manager layer:** the new `switch` object in `manager.status`. Today `ManagerStatus` carries only
  `pending_restart`.
- **node layer:** `Machine.deploy_phase`, `Machine.legacy_runners` and `NodeInfo.handover`, in
  `server/internal/proto/machine.go`.

**Privacy.**

- The WebSocket `hub_update` event carries a redacted projection: codes and counts only, no `refs`. That is how
  `busy[]` is redacted today in `server/internal/hub/selfupdate_status.go`.
- `refs` with titles come only from the authorized `GET /api/v1/hub/update/layers/{id}`.
- History keeps the last 20 switches per item.

### Blocker codes (closed set)

A client shows an unknown code as "other" and never derives meaning from its text. New codes are added here first.

| Code | Layer | Meaning | Effect on a hot handover |
|---|---|---|---|
| `conversation_turn` | hub, manager | a conversation is working | none (class E); blocks a hub restart only for a node without `session_host_v1` |
| `conversation_needs_you` | hub | a conversation waits for the owner | hub only, same rule |
| `conversation_compaction` | manager | a conversation is compacting | none |
| `machine_redeploying` | hub, node | a machine is being redeployed | blocks until it ends |
| `machine_unreachable` | manager | the conversations' machine does not answer | none (stopgap: at most 2 min) |
| `hub_request` | manager | answering hub or app requests | drained |
| `node_request` | manager | answering Agent tool calls | drained |
| `hub_event_backlog` | manager | hub events not handled yet | drained |
| `extension_request` | manager | a relayed extension HTTP request or in-flight extension RPC | drained |
| `extension_busy` | manager | an extension reports sessions through `host.busy` (`docs/extensions/extensions.md`, "Process extension protocol (extension protocol 1)"; a report expires after 30 min) | none where the extension's process is inherited ([§6.4](#64-class-d-streams-and-child-processes) D1); otherwise **defers**, like `voice_call` |
| `extension_live_view` | manager | a live view is open | none |
| `voice_call` | manager | a voice call, meeting audio or dictation stream is open | **defers**, up to 2 h, then cuts |
| `task_starting` | manager | an Agent is being started | drained |
| `schedule_sending` | manager | a scheduled message is going out | drained |
| `channel_answer` | manager | a channel answer is going out | drained |
| `work_triage` | manager | a finished turn is being looked at | drained |
| `handover_drain` | manager | the drain budget ran out; the switch aborted and will retry | retried |
| `schema_incompatible` | manager | the generation is outside the new binary's window, or the update is a controlled cutover | blocks; the stopped-backup path |
| `snapshot_unsupported` | manager | the new binary cannot read this snapshot format | falls back to restart or the stopgap |
| `hub_epoch_ahead` | manager | the hub's epoch watermark is above the lease (a restored database) | blocks until reset |
| `legacy_runners` | node | old runners still host sessions | node layer only |
| `node_handover` | node | the session host is in a handover | node layer only |
| `other` | any | none of the above (older peers) | as reported |

**Degradation codes** (`degraded[]`, closed set, one per [§9](#9-known-perceptible-degradations) row):

- `voice_deferred`
- `voice_cut`
- `takeback_hold_exceeded`
- `crash_extensions_restarted`
- `child_extensions_restarted`
- `stage_b_failed`
- `epoch_fence_absent`
- `fallback_restart`

The first PR replaces `Idle`'s `(bool, string)` with a report that lists **every** blocker as `{code, count, refs}`.
`prepareDevelopmentManager` stops discarding it.

## 12. Independent review

An independent feasibility review of the first draft's open questions led to the revisions above:

- **Q1, inheriting extension pipes.** Feasible. The review added frame-boundary reader stops with residual bytes,
  `SyscallConn().Control` under `ForkLock`, self-reclaim when `execve` fails, the honest crash path, `wait4` before any
  signal, and the macOS rename rule.
- **Q2, voice and live views.** The direction is feasible. The review added the honest voice tails, meeting audio and
  dictation as D3, the Freeze re-check, and hub-side live-view re-dial.
- **Q3, startup settings writes.** Queueing individual writes was rejected. The review replaced it with stage A and
  stage B, the overlay flushed together with Confirm, the narrowed Verify promise, and the hard F4 dependency.
- **Q4, hub child mode.** Passing a token through the hub was rejected. Instead the generation is passed through the
  environment, the token is read from the database, the record expires, there is a TakeBack CAS, the order is fixed,
  and the edge owns the hold.
- **Q5, the epoch fence.** It needs no separate generation number. It moves to the hub's `busAccept`, gets a persisted
  watermark, and a stale-refusal behaviour, and the epoch-less gap is stated.
- **Replay timing.** The hub replays held traffic only after `confirmed`.

**The last open assumption has been verified:** the hub edge can roll back after activating a slot and before it is
confirmed. This is the existing `confirmBy`, `MsgConfirmed` and `unconfirmed` mechanism in
`server/internal/hubedge/edge_loop.go`, described in [§4.10](#410-hub-child-mode). Child-mode Verify keeps its node
check, and the timeouts are aligned there.

## PR plan

The backbone is hot handover. The foundation PRs are needed by hot handover itself, and they also make the stopgap
possible. The "original" column maps to the first design notes' numbering.

| # | PR | Depends on | Original |
|---|---|---|---|
| P0 | This document; the correction in [../operations/upgrade.md](../operations/upgrade.md) | none | P0 |
| **Foundation** | | | |
| F1 | Structured idle report (`{code, count, refs}`, closed code set); `prepareDevelopmentManager` keeps the reason | P0 | P1 |
| F2 | `manager.status` `switch` object; the hub merges hub, manager and node into `layers` with degradation codes; redacted WebSocket projection; authorized detail; history | F1 | P2, P5 |
| F3 | Hub `updateBusy`: exempt `session_host_v1` sessions; automatic-update ceiling; codes per item | F2 | P3 (hub part) |
| F4 | N-1 gates: the migration checker closes its gaps; the N-1 CI job; the settings shape registry with fixtures and unknown-field preservation | none | new |
| **Hot handover** | | | |
| H1 | `HandoverParticipant` and the 8 participants of [§6.3](#63-class-c-in-memory-state), snapshotted on every clean stop and restored by any restart (the degraded path) | F1 | P9 (part) |
| H2 | `sideEffectGate`, gated wrappers, static rule with baseline, runtime assertions, freeze drill; keys for keyless channel sends and session starts | H1 | P9 |
| H3 | Lease CAS: `HandoverManagerWriterLease`, `AdoptManagerWriterLease`, `TakeBackManagerWriterLease`, probation and `ErrWriterLeaseProbation`, `ConfirmManagerWriterLease` with the overlay flush in the same transaction; `assistant.handover` record with expiry | F4 | P8 |
| H4 | Hub: epoch in `manager.hello`, the `busAccept` fence with a persisted watermark, stale refusal and `hub_epoch_ahead`; `manager.handover` events; the hold with replay after `confirmed` | H3 | P11 (hub part) |
| H5 | Node: hold events and manager-bound calls during a manager handover; `callNode` retry | H4 | P11 (node part) |
| H6 | Exec handover in service and standalone mode: the full protocol of [§4.1](#41-preflight-old-process-nothing-frozen) to [§4.9](#49-takeback-and-crashes), startup stages A and B, self-reclaim, keeping the previous binary. **Hard dependency on F4** | F4, H2, H3, H4, H5, H7 | P10 |
| H7 | Extension pipe inheritance: frame-boundary reader stop, residual bytes, `ForkLock` and `SyscallConn().Control`, `wait4` adoption, `extension.reattach` | H1 | P13 (instead of moving extensions out of the process) |
| H8 | Hub child mode: the order of [§4.10](#410-hub-child-mode) on the existing edge confirm window; the hub's update confirmation waits for the child manager's `confirmed`; early rollback through `MsgSwitch` `Kind: rollback`; a test that pins the timeouts (15 s hold < 20 s manager < `updateConfirmIn` < `ConfirmWait`) | H3, H4, H6 | new |
| H9 | Live-view re-dial at the hub with a full first frame (D2) | H4, H7 | new |
| H10 | Remove the idle gate from the service paths, so hot handover is the default; update [../operations/upgrade.md](../operations/upgrade.md) and [managers.md](managers.md) | H6, H9 | P12 |
| **Clients** | | | |
| C1 | Web settings: expandable layers panel, including degradations | F2 | P6 |
| C2 | Apple and Android: the same | F2 | P7 |
| **Stopgap** | | | |
| S1 | Bounded wait of [§10](#10-stopgap-bounded-wait-before-hot-handover-ships) | F1 | P3 (manager part), P4 |
| **Not planned** | | | |
| X1 | A manager launcher with two slots (blue-green) | none | P14: rejected in [§4](#4-the-protocol) |

S1 can merge as soon as F1 does. It is the safety net for installs without H6, and for Docker. H6 does not wait for it.
