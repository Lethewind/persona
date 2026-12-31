# Lessons: testing and validation

- In a `synctest` bubble, a goroutine waiting for a mutex keeps virtual time from advancing (#50413).
  If the lock holder needs a timer, even its context deadline cannot fire. For offline fleet reads, load
  preferences as `fleetStart` does so background retries do not compete for `sentMu` during a timed store read.

- Parallel Go tests can print their failures in different orders (#50408). Two runs with the same seven
  `archguard` failures wrote separate cache entries because the order became part of `-run`. Sort names when
  building the comparison command and keep the original order for reporting. For a possible regression under
  load, wait for the other reruns to finish before confirming it.

- One package-level map keyed by the assistant's Service kept every service the root package's tests made, and a full run
  grew to 30.9 GB (#44525). A constructor that needs one component per service stores it on the service. The rest were
  timers hours away and channel run watchers, which `endLoops` (`fake_test.go`) ends with each test.
  `TestServicesGoWithTheirTests` fails when services stay again. To find what holds an object, write a heap dump
  (`debug.WriteHeapDump`) after the tests and walk back from it to a root: a heap profile names only who allocated it, and a
  goroutine count says nothing about a global or a timer.

- A local check's time limit must cover a cold start on a busy machine, or its timeouts say nothing about the change
  (#42752). With three changed files, check-fast timed out in the privacy scan, `go vet ./...` and the hub's tests, so
  Agents stopped using it. The scan read 66,000 files one at a time from a disk: a new worktree is never in the page
  cache. Reading them first from several threads fixed most of that. Time a check in a new worktree, not only in a warm one.

- A test that runs a deploy, switch or service-install script builds that script's environment from an allow list
  (#42438): `environment()` in `scripts/test/test_persona_script_identity.py`, or `hub_environment()` in
  `test_hub_switch_deploy.py` for `hub-systemd.sh`. Starting from `os.environ` and removing names misses some:
  `PERSONA_HOME`, its former spelling, `_PERSONA_HUB_UNIT` and `XDG_CONFIG_HOME` each choose the program or the unit
  directory the script uses, and the CI runner clears most of them, so only a developer's shell shows the leak.
  Test the isolation with a decoy root whose program records that it was called.

- When an upgrade drill goes back to an older release, compare the owner's settings, not the whole assistant profile
  (#42316). Each Manager rewrites `feature_seen_stage` and `feature_kept_previous` for its own version when it starts,
  so a whole-row comparison fails between releases even though nothing was lost. A recovery route can also answer 409
  for a business reason. Check for the `app_too_old` code before calling it an admission refusal.

- When a fixture writer moves packages, check the regeneration command as well as the file link (#42222).
  A Go test filter can match no tests in the old package and still exit successfully. Check the test name
  against the fixture's recorded source and the package that declares it.

- In a `rapid` state machine (`t.Repeat`), make every action total: one that cannot be done does nothing (#41280). With
  `t.Skip` in the actions a seed failed every time, but the shrunk case passed when it was replayed, and its output ended
  before the failure. Give the model's types a `GoString`, or a case prints addresses. A property that states what the
  code cannot know (here which workspace really is which) found six faults that fixed cases had missed, one of them only
  after 15,000 rounds: search once with `-rapid.checks=100000`, then keep what it finds as named cases.
- `t.Repeat` draws the actions whose names sort first more often: there "close" came three times as often as "rename",
  so a default run of 100 rounds saw about ten renames and could miss that the pins do not follow. With the renames
  first it sees 35, and the sixth fault turned up. Count once how often a default run gets to what the property is about,
  and give those actions the first names (#41280).

- In AGY functional tests, allow for the fake ACP process to start before asserting the contents of a native
  error page (#34392). Keep short waits explicit in latency tests and check that a late result reaches watchers.
  A Swarm progress log can precede delivery of the first session snapshot. Wait for the working row before
  advancing the test clock, then check it again after the probe.

- Keep both sides of an archive check inside the live catalog's age window (#34085). A fixed input date is
  safe only when the reader uses the same clock. For a failed prompt write, let the worker's post-turn
  usage query finish first. Close the fake input before replying to that query and wait for its result
  before sending the prompt. Otherwise the query can consume the failure and trigger an early reconnect.
  In process-group tests observe the expected timeout immediately, alongside the child startup signal.
  Waiting for the signal first can leave an early rejection unhandled on a loaded host.

- A dropped commit reply calls for two tests (#29283). Drop the reply after PostgreSQL commits, then separately hold
  COMMIT in a deferred trigger and return the transport error while PostgreSQL still holds the rows. Reuse the same
  warmed service for both reads, before and after releasing COMMIT. A plain SELECT in between can cache the old version
  indefinitely even though the final database rows are correct. Verify from a separate connection that recovery does not write.
  After a definite conflict, check the losing manager's next filtered GET as well as the winning rows: a stale list
  supplied by the client and a revision race inside the transaction can both leave an old publication visible.

- An ordinary assistant profile save can succeed without selecting a Manager, while an atomic change to the digest
  window requires one (#30273). Name the same Manager on both requests and check its stored JSON after each save.
  A successful HTTP reply alone cannot establish that unknown fields survived the upgrade and rollback.

- When a JSONL diagnostic reports a physical line number (#21886), test invalid bytes as well as invalid JSON.
  A text reader can decode several lines at once and raise before handing the bad line to the parser. Decode UTF-8
  inside the numbered row loop so both failures identify the damaged line without an incomplete report.
  For a report that skips malformed journal rows (#29767), decode each row inside that same skip boundary
  so valid traffic buckets still reach the report.
  For elapsed-time replay (#30566), check each physical timestamp before filtering events. A backwards clock
  invalidates the pacing calculation, while several pushes in the same millisecond are valid.

- Validate explicit transcript selections against physical lines before publishing a redacted fixture (#23367).
  A range may extend past the end if it starts inside the source. A selection entirely past the end is an input error,
  even when an earlier source produced rows. Existing lines still count when their records are skipped.

- A manager route's response contract is also asserted by hub relay tests (#13234). When making a closed plan's
  dismiss response idempotent, update both the manager's route test and the hub's end-to-end plan lifecycle test;
  verify the returned state and persisted state, rather than only replacing the expected HTTP status.

- Execute release collection steps against the actual build-directory layout (#11684). The installer is rendered at
  `build-publish/install.sh`, while archives and indexes live in `build-publish/bin/`. A receipt that only hashes files
  that happened to be copied cannot detect an omitted installer. Stop on failed copies, require bootstrap files before
  binding the CLI/Web receipt, and test missing outputs as well as a complete build.

- When a restore drill report must be new and complete (#30564), finish the write beside its destination and publish
  it without replacing that destination. Exercise a partial write and a competing publisher so both retry behavior
  and the existing report are protected.

- New relayed routes need both extension-scope inventories checked (#7100): `TestRouteScopes` records the exact
  scope, and `TestEveryExtensionRouteIsBounded` records how ownership is enforced. Updating `extwire.RouteScopes`
  alone leaves those checks failing. Exercise allowed and refused tokens, another manager's Todo and explicit manager
  selectors, and body-named machines before recording the classification; keep every existing scope unchanged.
  Regenerate the route inventory after merging additions so shared-prefix routes remain sorted.

- A viewer's Close button existing, or being non-hittable, does not prove that its picture and tap recognizers are ready, or that a tap hid the chrome (#8562). The full-screen presentation may still be settling, the decoded page may still be a spinner, or a SpringBoard alert may cover the app. Dismiss the known icon-change alert, wait for the decoded `viewer-page-N` and a hittable Close before the first tap, and only then assert the hide/show sequence. A delayed-decode launch turns the old race into a deterministic failure; a longer poll after a mistimed tap only hides the synchronization gap.

- Fixture teardown is part of a test's elapsed time (#5730). A scripted terminal whose shell is ready immediately
  does not need a fixed startup pause. When a test has finished its assertions, cancel background prompt checks
  owned by that fixture and join them before restoring package settings or closing sockets. Delivery/recovery tests
  must still await the check before their assertions; cancellation at teardown must not substitute for those checks.
  Keep normal detached delivery and production wait limits unchanged, and measure serial and partitioned commands
  separately when evaluating the gain.

- A UI test that lands on the wrong page in the wrong language did not get its launch (#10109). xcodebuild installs the
  app at the start of each run; a Live Activity the previous run left is stopped by that install, and liveactivitiesd
  wakes the app in the background a few milliseconds before XCTest's launch, which then attaches to that argument-less
  process. Longer waits never help: read SpringBoard's `OpenApplication … ForRequester(…)` lines around the launch, and
  end what a test leaves (Debug builds end their Live Activities on SIGTERM). A test that waits for one of two
  renderings (a folded box shows the caption, not the line) waits on the hub's own count first, then either rendering.

- A fake peer recording a user line is not the send's completion (#9673). The desktop launcher's first message
  continues in the background and still reads the shared confirmation timeout. After observing inbox receipt, wait
  for that session's existing input lock before restoring the test's package globals; keep the drain on assertion
  failure paths too. A fixed pause gives the race another schedule, not a happens-before relationship.

- A transport fixture that already reads every reply should wake its request waiter from that reader (#5730).
  Register by request ID before sending, retain JSON-RPC errors, remove waiters on cancellation/EOF/write failure,
  and keep duplicate or late replies from blocking the reader. Polling an already available approval response
  added about 23 seconds to the complete shell-name security matrix. Keep every classification assertion and
  verify the transport with real pipes and held approvals; virtual time can expose an unnecessary polling tick.

- A counter of a shared resource (lists, calls, reads) must not include what a fixture's own background passes do
  (#6121). `TestIdlePassesReadWhatRuns` counted `closeDoneTaskAgents`'s machine lists, but `liveLoop`'s signal-driven
  pass (a 100 ms coalescing window) listed the same machine from the fixture's earlier calls, so the count was 0 or 1
  depending on the race (32 failures in 200 runs). Settle the counter before the measurement: wait until no list has
  happened for a quiet window longer than the background pass's coalescing delay, then count only what the call under
  test adds. Never fix this class with a plain `time.Sleep` before the call — that only moves the race.

- A test that calls an entry point which sets the process environment must `t.Setenv` that variable first, so the
  test puts it back (#4581). `nodeclient.RunHook` with `--persona-home <dir>` sets `PERSONA_HOME`; one test left it
  pointing at its removed `t.TempDir()`, and every later `internal/node` test put `node.sock` there. On macOS that path
  passed the 104-byte Unix socket limit, so `TestStandbyOnTheSocket` failed with `bind: invalid argument` only in
  full-package runs, and a test that refuses to dial anything outside its own home skipped silently. Linux's shorter
  `/tmp` paths still bind: reproduce such leaks on macOS by running the two tests together, in order.

- Async node-start fixtures must cancel and join `n.starts` before closing fake terminal sockets, restoring globals
  or removing their temporary files (#3345). Waiting only for `pane.send_input` leaves a background start polling a
  dead host for three minutes, with its diagnostics appearing under a later test. Expected start failures use the
  node's logger, so tests can capture diagnostics without changing production logging.

- An async status fixture must carry the operation job that the real status endpoint reports (#5363). `iphoneMac`
  returned a job from `iphone.pair` but never from `iphone.status`, so a later refresh could erase the just-started
  job; `go test -count=1000 -run '^TestIPhoneJobs$' ./internal/extmgr` reproduced it in about a second. Keep the
  fixture's status/job state consistent with `node/iphoneStatus`, and assert the post-pair status directly rather than
  adding a wait or changing production synchronization.

- Bulk Postgres fixtures need physical isolation, not just row deletion (#3743). Deleting 500 feed rows left a larger
  unsent B-tree than the sent index; a controlled statistics refresh then changed a later index-choice assertion even
  though no fixture rows remained. Use the existing migrated-database clone for bulk fixtures so table, index and
  catalog state stay private. Preserve the original planner assertion; an isolated passing test alone does not prove
  that the complete package is unaffected. The controlled reproducer shows the mechanism, not which background
  statistics event happened in a particular failed run.

- An index-choice assertion needs a table of its own, shaped like production (#4191). On the few rows earlier tests
  leave behind, with `enable_seqscan = off`, two indexes cost about the same, and the leftovers decide which one wins:
  `TestMarkFeedSentUsesUnsentIndex` passed alone and failed from the third `-count=10` iteration on, before and after
  #3787. Check the plan in a migrated clone, on a few thousand synthetic rows, after `ANALYZE` and at default costs.
  Check the generic plan too (`PREPARE` + `EXPLAIN EXECUTE` under `plan_cache_mode`), since cached statements can
  switch to it. Then prove the test by mutation: drop the index, or the query's matching predicate, and it must fail.

- Bound cold simulator compilation separately from test execution (#2671). A combined `xcodebuild test` can spend
  most of its deadline compiling before the first test starts. Build for testing, then test without building against
  the same derived data and suite selection; preserve failure propagation, integration exclusions and result-bundle
  inspection rather than increasing the execution timeout or dropping suites.

- App-hosted simulator launch failures are not necessarily boot or product-test failures (#1738). A completed boot,
  testmanagerd control connection and app installation can all precede a Mach -308 launch timeout without a test-bundle
  proxy connection. Capture the host process and launchd/runtime-mount evidence before Xcode timeout cleanup, and keep
  the app host distinct from the test bundle. Requiring both UDID and bundle ID misses launchd errors; filtering a large
  raw log only after buffering it also discards the evidence. Neither an absent log nor a process presence proves a cause.
  When an iPhone readiness probe passes but the later iPad launch fails, the iPad needs its own live scope and observer:
  the iPhone's successful result, host samples and scoped log do not explain the other device's launch. An outer test
  deadline can kill a background observer before its `finally` block writes status: preseed bounded unavailable records,
  replace them atomically on completion, and use a separate process group plus a bounded drain/reaper. Test both probe
  and result-inspection deadlines for deterministic status/evidence and no surviving watcher; success and strict-result
  failure must still complete normally.

- Sync replay must wait for its initial session, built transcript and pending-card snapshot before issuing user actions
  (#1112). Fixed startup sleeps can turn a tap on an unloaded card into a silent no-op; accepting a reply with no held
  request then falsely labels the later card snapshot as a resurrection. Require an actual request before delivering
  its reply and test a delayed initial snapshot. Streaming projection must pass the active turn and whether live text
  is drawn, as the real page does. A wake opens an exchange of its own (#9140): the answer before it stays in place
  while the woken work runs, streams and ends, and the woken work has its own summary.
  An idle or other-turn presentation still shows the last answer. Cover the ordered shape, manual inspection,
  serialized reload and other turn IDs separately. When a merge retains the maintained renderer, reconcile tests
  imported from a competing wake model instead of letting their old expectations reintroduce it (#3169).

- UI screenshot evidence must be unobscured, not merely present in the accessibility tree (#2705). A localized
  notification prompt left the chat's elements discoverable while covering the screenshot. Handle the current
  language's permission button, assert that the summary and reply are hittable, check for system alerts before
  capturing, and actually inspect every image before publication.

- A second failed start inside the automatic launcher-health throttle does not schedule another probe (#2600). A retry fixture that models recovery must invoke the supported explicit health check and observe its passing record; polling the record alone cannot create recovery. Keep the production throttle, terminal-only failure rules, and retry assertions unchanged.

- On Linux, replacing a running executable requires a new file and rename; direct writes fail with `ETXTBSY`. Use a ready handshake and reap the fixture process to test the real overlap.

- Run standalone release-worker tests on the oldest supported Python, including receipt verification and verified-artifact retries (#1077). Python 3.9 has no `hashlib.file_digest`; bounded reads into `hashlib.sha256` keep hashing portable without loading an APK into memory. Cover empty files and binary inputs spanning multiple chunks.

- Fixed `time.Sleep` calls in `_test.go` files under `server/` and `sdk/go/` are ratcheted by `scripts/ci/sleep_ratchet.py` (baseline `scripts/ci/sleep_baseline.json`): a file's count may stay or fall, never rise, a new file starts at zero (a file git sees as moved keeps its entry under the new path), and `// sleep-ok: <reason>` on the call's line is the only escape. Prefer `testing/synctest`, a polling helper or a channel. Taking a sleep out does not need the baseline lowered in the same change: only a rise fails, and with a base a changed file may not rise above its count at the merge base either (`docs/operations/testing.md`, "Count ratchets"). When the strict direction failed a fall too, a forgotten lowering broke `main` again and again (#2761, #5635), and baseline edits were the commonest conflict between parallel PRs.

- To keep a fake hub answer out (a press past `cardAnswerWait`), block it on a channel the test closes, not a fixed sleep (2026-11-11, #4274). The assistant's `fakeHub` runs app answers under its lock, so a held answer blocks every other fake call: close the channel before the test touches the hub again, and register the close with `t.Cleanup` so a failed assertion cannot leave it blocked (`heldAnswer` in `server/internal/assistant/feishu_answer_ended_test.go`). Then wait for the last effect of the late path (its note), not for a fixed time.

- `synctest.Wait` is not a general goroutine barrier (#1836): mutex contention and real socket I/O, including an `httptest` server's accept loop, do not count as durably blocked. A test waiting for quiescence can hang even though its target operation is waiting as intended. For these integration tests, use explicit entered/release/completed channels and bounded waits; reserve `synctest` for fixtures whose blocking operations it can track.

- When a test reads a log before a timer fires, use a buffer that locks both writes and reads (`TestBusStatsFlushesPerMinute`, #23689). `synctest.Wait` orders completed work before the test resumes. Elapsed fake time does not order the test's read before a later timer write. [Go issue 74352](https://github.com/golang/go/issues/74352)

- A channel created in a `synctest` bubble belongs to that bubble: closing it, sending on it or waiting on it from
  another bubble is a runtime fatal that stops the whole test binary (#18498, #18525). Process-wide state a test reaches
  from a bubble must not keep such a channel after the bubble ends. The ai rate-limit gates (`server/internal/ai/limit.go`,
  one per HTTP connection or CLI machine, launcher and model) used to remake their wake channel on every change, so any
  test that ran a request through a shared gate crashed the next bubble on that gate, as `go test -count=2` did. A gate
  now holds a wake channel only while a request waits for it. Make a channel in shared state exist only while someone
  waits on it, or clear the state between tests; running the same body in two `synctest.Test` calls in one test
  (`TestASharedGateServesOneBubbleAfterAnother`) catches a leak without `-count`.

- A count that must not grow after a call waits for the pushes the call set off, not for a fixed while (2026-11-14, #7419). The manager hands each push to the hub on a goroutine (`deliver`), and a card's push first waits up to `linkRangWait` for Persona Link on another (`notifyInteraction`), so a count read when the call returns misses them, and a 50 ms sleep is both a guess at the scheduler and shorter than that wait, and waiting for the count to reach the expected number stops at the first push and passes over a later one (a mutant that pushed the card again on detach passed 33 times in 40 that way). The ask rig hangs in a `synctest` bubble (its fake model is an `httptest` server, as in #1836 above), so `pushesUnderWay` in `server/internal/assistant/ask_release_test.go`, taken just before the call, reads the goroutine list for the goroutines those two functions started and the ones the calling goroutine started since: without the latter, a mutant that pushed from a goroutine of its own passed 28 times in 100. A "created by" line names the function with the go statement, which the compiler never inlines, and the two are named through method expressions, so a rename fails to compile instead of counting nothing. A push armed on a timer is not a goroutine yet and is not seen.

- Test authoring realm comparisons as a matrix, not just default-export shape (#1200). `structuredClone`, Response JSON, iterators, streams and WebCrypto can return host objects during initialization; compare Object/Array, containers, regexps, dates and binary families in both native ESM and the probe. Preserve cycles, transfers, real subclass negatives and native null-prototype records. State the supported `instanceof` contract separately from exact cross-realm prototype identity. EventTarget listener methods must be synchronous and return undefined: observe nonconforming ordinary promise/thenable rejections before returning OPTIONS, and keep secondary cleanup errors alongside the primary failure. If caller constructor/species machinery prevents handler installation, report the observation error and attempt owned-worker cleanup, but do not claim that the original rejection was handled or alter caller promises/global rejection policy. Ready must precede `module.evaluate()`, which can block synchronously forever; recorded SIGINT/SIGTERM exit priority survives a late or failed cleanup without inventing reaping evidence.

- Keep the source authoring suite inside its portable budget with bounded parallelism, not a larger timeout or retries (#1200). Run only cases that neither stall the parent event loop on purpose nor count process-wide resources together, give each owned worker or child one slot sized from `availableParallelism()`, and spawn children asynchronously: a `spawnSync` in one case stalls the parent loop and can push another case's library result past its absolute deadline.
- A source authoring verdict must match SDK property lookup, not just own descriptors (#1200). Inspect inherited data members without invoking accessors and allow legitimate class/prototype Programs. Reread the live default export and its members after the observation window. Shared host Web APIs need matching binary-data and WebCrypto constructors for ordinary Node initialization semantics. Recheck an absolute monotonic deadline when admitting every result, including after worker cleanup; an event-loop stall can deliver an over-budget success before the timer callback. Convert worker setup/permission denial into structured library failure without granting the denied authority. Signal tests wait for a real handler-ready IPC handshake, including under startup stalls, never a fixed delay or extra stdout lines.

- Source authoring must distinguish host intrinsic prototypes from user prototypes (#1200). Snapshot both intrinsic Object.prototype descriptor baselines before evaluation; inspect added/changed contributions while excluding unchanged native members and preserving nearer data shadowing. Web APIs return host-realm plain objects, so inspect that realm too and still follow explicit SDK member lookup. Exempt only a prototype's own `constructor` back-reference to its class or function: a hidden inherited `constructor` is a member the SDK dispatches (`h is not a function`). Reject directly recognizable class constructors in handler slots without invoking them or claiming to predict opaque bound/proxy behavior. Use a curated, version-gated Web API list with constructors matching native instances, including Performance and CustomEvent. Direct literal global-loader destructuring is the same policy as a literal property read, not arbitrary alias analysis. Canonicalize the tool entry for npm/symlink invocation without permitting input links. Accept canonical disabled capabilities (`http: false`), not enabled or malformed ones. Validate structural AbortSignals and option getters before creating a worker; listener registration/removal failures must produce a structured failure and never bypass termination. Test real library calls under strict unhandled-rejection handling and compare owned-worker/MessagePort counts to the baseline.

- Offline source authoring is not production admission (#1200). Keep parsing separate from an explicit trusted-code probe; VM/worker heap guards are not OS security or hard RSS bounds. A successful module with unclosed MessageChannel ports or intervals must not hang the caller: emit the verdict only after terminating and waiting for its owned worker. Keep the control port referenced while top-level await is pending so Node cannot abandon evaluation before the external deadline. Observe initialization rejections before success, test real SIGINT/SIGTERM and pipe EOF with a neighboring sentinel, and do not claim verification of arbitrary future handler errors or real confined-Deno acceptance.

- Transport fixtures must not repair the protocol they test (#1227). A registry fixture that silently rewrites a malformed manifest route can validate an incorrect OCI client. Preserve the exact request path and the real registry response. Separate the client's direct-source requests from a mirror's own upstream fetches: only the former prove fallback. Record observed response bytes and hashes, not copies of the expected metadata, and require uncached download evidence. A negative case must reach its intended injected fault and leave no installed extension or contributions; an unrelated preview error is not a pass. A positive case requires explicit enabled, installed-source and running states in both detail and list responses, plus the expected contributions. Fixture self-checks, HTTP 200 and a `starting` state are preparation, not installation acceptance.
- Mock mutation responses must use the same session decoration and manager ownership as HTTP lists and WebSocket deltas (#1124). An incoming reply returned the undecorated ownership envelope while its delta included `manager`; reuse `stamp_row(decorated_session(...))` rather than weakening full-session equality assertions.

- Run release privacy preflight with the actual selected build config (#1245): a scan without `PERSONA_CONFIG` can miss account-specific inputs. Generic provisioning profile labels already published in the default mapping or deployment fixture are not private merely because an account selects them. Classify only those exact literal labels under `app_store.provisioning_profiles`, reading the already published `origin/main` definitions rather than allowing a working-tree or unpublished commit to approve its own new label; keep custom/near-match labels, values under another key and explicit `private-words.txt` entries protected. Parse historical fixture data without executing it, and never work around the failure by dropping signing overrides, renaming registered resources or disabling the source/bundle privacy gates. Compound release commands use `set -euo pipefail` and stop on a rejected preflight before commit, push, archive or upload.

- Signing a raw release binary does not update an archive made before signing (#10128). Recompress every signed binary before calculating `SHA256SUMS` and the manifest. Regression tests must decompress the artifact selected for upload and compare it with the signed raw bytes; command ordering and matching manifest hashes alone can still publish the pre-signing executable.
- Separate code-signature verification from simulator entitlement context (#6192). An unsigned run had Keychain and saved-pairing failures; the final ad-hoc signed run passed those unchanged assertions. However, its embedded signature and ordinary `.xcent` were empty while `*-Simulated.xcent` contained three configured Keychain access groups. Check both and verify the actual signature; do not infer effective simulator entitlements solely from `codesign -d --entitlements`, or treat a signing difference as a proven root cause. Keep failed evidence, preserve persistence assertions, and do not extend simulator results to production Keychain access-group continuity or change registered profiles.
- GUI send acceptance needs run-unique messages and appearance-scoped synthetic histories (#6192). Reusing the same old-hub conversation both scrolled the original seed outside the visible tail and left same-name replies that could falsely satisfy a later send assertion. Use fresh synthetic regular/main conversations for each appearance, give sends a unique suffix and retain the exact suffix across the cold relaunch. Keep the no-pairing-reinjection assertion, all history/main checks and previous failure evidence; do not delete old messages or weaken the expected reply.
- Mirrored transport bytes must be compared from the same envelope (#6192). Calling a computed recording receipt dictionary twice performs two JSON encodings whose object-key ordering may differ. Capture one dictionary, then compare its canonical and compatibility values; separately test decoding and invalid-canonical precedence. Do not change production serialization or relax the same-envelope byte equality assertion.
- Compare compatibility fixtures with the actual old wire value, not an engine-specific assumption (#6192). The Echo runtime's session origin flag is false even when opened through the hub; treating every created session as a herdr-origin true caused an otherwise successful old-hub integration run to fail. Assert field presence and exact old/new value equivalence; test true, false and conflicting aliases separately with synthetic unit fixtures.
- An embedded SDK runtime may not keep a standalone fixture process alive before its node is ready (#6192). Its retry timers are unref'd: launching the Echo example before the runtime socket exists can end the process before reconnection. Wait for the socket and keep a referenced lifetime handle in the lab wrapper; retain bounded startup checks and stop only the lab's process/container.
- Independent SwiftPM modules can reuse the single Apple compatibility source via a relative source symlink (#6192). Define `NATIVE_MIGRATION_STORAGE_ONLY` on the Link target to exclude main-app Intent/Activity types. Test the actual package build, and compare both paths after `resolve()` when enforcing the single physical source: on macOS `/tmp` itself resolves to `/private/tmp`.

- An environment-only live probe is not a Gradle test-task input (#6223). `cleanTest` removes the local report but does not stop the build cache restoring a successful report from another disposable endpoint. Disable build/configuration caches and explicitly rerun the selected test task; retain its output privately. Independently assert the fixture's real send counter increases exactly once for two same-ID writes. A cached exit 0 then fails acceptance instead of falsely proving transport compatibility.

- Go `-overlay` paths must match the source paths used by the build (#4889). When a checkout is reached through a symlink, mapping only its resolved path can leave the original file in use. Map both the logical and resolved paths, then confirm the mutation actually makes the regression test fail before treating it as evidence.

- GitHub's GFM Markdown API inserts breaks between separate badge source lines (#6182). Put a badge group on one source line to keep it horizontal. When a private repository is unavailable to the browser, label API-rendered screenshots as previews, use GitHub styles, and resolve `<picture>` sources and badges from the verified branch assets.

- Regenerate README assets before checking them (#6182). A committed Android 11 badge looked correct while the generator had no API 30 mapping and regenerated it as API 30. Compare every emitted badge and icon with its committed SVG, not only localized banners, and check HTML image/link paths as well as Markdown links.

- A restart is a separate bounded test phase (#6168). Do not reuse the initial activation context after RPC checks and a graceful stop: stop can consume its remaining deadline before restart begins. Give restart a fresh context with the same eight-second budget, retain all isolation/cleanup assertions, and verify both ordinary and race runs; increasing the timeout would hide the coupling.

- A web test that times out only in the full suite is usually loading or reading something inside its body (2026-11-06, #4955). Vitest reports the timeout as `STACK_TRACE_ERROR` at about 5000 ms (or the test's own budget). On unchanged master with `--maxWorkers=96`, 10 of 10 runs were red. `catalog.test` re-read every language's catalog files and loaded the admin catalogs in each test, `busy-motion.test` walked the whole source tree in each test, and `highlight-lazy.test` did its first `import("rehype-highlight")` inside the test, while the checks themselves take milliseconds. Load or read once at the top of the file instead (collection is not covered by the test timeout), and don't raise the timeout; #5326 (inlined catalogs under Vitest) and #5729 (Persona's warm-up) fixed other cases of the same kind. Two of the failures were not load. `initI18n` applied whichever overlapping call finished last, so a test that timed out mid-switch changed the next test's language (`a、b、c`); now only the latest call applies. `formatList` follows the system region, which under Node is the machine's locale, so on an en-SG machine `a, b and c` failed every run; tests that format set `navigator.languages` themselves.

- A web test that waits a fixed number of `act` turns can still lose to a lazy chunk (2026-11-10, #2874). `RelayAccounts.test` pushed an account's page whose first item is a header, drawn by the `CodeViews` chunk under `lazyPage`; its first draw waits for a dynamic import, and under Vitest even importing a module that is already loaded takes event-loop turns, not just microtasks (2 to 8 `setImmediate` turns in three quiet runs). In one of three loaded full-suite runs that outlasted `settle`'s eight `act` turns and the header was missing; delaying the chunk by 300 ms failed the test every time. Load the chunks first with `beforeAll(() => loadPages(), 60_000)` (as `CodeViews.test` and `ime-enter.test` do), or wait for what the test looks for, rather than adding turns. When a mocked lazy module is the boundary, delaying its real factory makes the gap deterministic; await that import inside `act` and then assert the mounted element with a bounded wait, so module resolution does not escape `act` (#7156).

- When most of a web test file fails with an empty host and React logs `overlapping act() calls`, fix the first case that timed out, not the blank ones (2026-12-15, #32679). Vitest moves on after a timeout but leaves the case's body running. Its pending `await act(…)` overlaps the next case's, and React 19 keeps the act scope in module-level state (`actScopeDepth`, `actQueue`): after the overlap the depth never returns to 0, so no later render in the file is flushed. On Windows, `Machines.test` failed 33 of 36 cases with `expected '' to contain …` behind one case that opened the computer page and six lazy tool panels cold (7–39 s alone with the limit lifted). Load such chunks in a `beforeAll` with its own budget. Import the modules the cases open rather than calling `loadPages()` when the file's graph registers far more pages than they need (155 there).

- When a web test fakes first-screen deadlines, leave Node's `setImmediate` on the real clock because React's async `act` caches it on first use and can keep waiting on the old fake clock after timer restoration.

- Keep startup test fixtures scoped to the import they hold (#24776). A held diagnostics import can start the real reporter during teardown. Tests that observe requests while the language catalog loads can use a no-op diagnostics module. Diagnostics handoff tests keep their own held import.

- A concurrency test that passes with `-race` can still fail without it (2026-11-06, #5908). `-race` slows the instrumented code, so the goroutines meet in a different order. `TestInstallClaimsOperation` passed 20 of 20 runs with `-race` and failed 13 to 29 of 40 without it. Without `-race` its second install usually ran only after the first had committed and used up the preview, and got a 403 from the market check that the PR's own `-race` runs never reached. Run a new concurrency test with `-count`, both with and without `-race`. For the interleaving that matters, set up the state directly instead of hoping two goroutines meet there (here: claim the operation, drop the preview, then install again).

- Goroutines that outlive a test must not call `t.Logf` or read global switches changed after the test ends (2026-11-06, #4822). `computer.nolock` / `computer.cursor` send in their own goroutines; late logging panics (`Log in goroutine after ... has completed`). A fake Mac node reading global `fakeNodesBuiltin` per request sees changes from the preceding test's cleanup, letting late requests fail an already-finished test. Guard logging with a lock and `over` flag set by `t.Cleanup`; fake nodes capture the switch once at creation.

- Assistant tests swap a service's hub with `setHub`, never `s.hub = h` (2026-11-11, #4006). The inbox's "Needs you" teller (`tellInboxNeedsYou`) reads `s.hub` on a goroutine of its own, and a test's service starts one at its first inbox read, so a plain assignment raced with it under `-race`. The teller reads the hub only under `needsYouMu`, and `setHub` swaps it under that lock. The teller is not the only reader: a timer armed while the service is set up (`directionsSoon`, which reads `s.hub` through `hello`) can fire during the test, on a `synctest` bubble's clock too, and nothing orders it after a swap. Where a test only needs a fake behavior, the fake hub does it under `f.mu` (`hangChannel`) and the hub is never swapped. A test with two racing readers can report one in a combined run and the other when run alone, so check each test in separate processes of its own. In the same run, two leader retry tests ended before their retry ran because `sendsTo` also counts sends the fake refused; the retry goroutine then read a package timing their cleanup restored. Such timings belong on the `Service` (`leaderResume`, like `taskRetry`), and a wait must see the effect it names (`deliveredTo`, the sends the fake took).

- Prepared approval result counts need a resumable fake conversation and settled delivery lanes (#10455). Listing `s1` is not enough: the fake also needs `known["s1"]` for `resume_only`, or it records a refused direct try and its asynchronous queued retry as two sends. Mark the conversation known and wait for approval delivery plus relay draining before asserting exactly one terminal result; waiting for the first visible result hides the duplicate.

- A snapshot observer must not own a prepared approval's lifecycle (#13303). `askOnPhone` replays connection snapshots and withdraws observers when they disappear. If it reattaches an unanswered prepared card through `awaitPrepared`, cancelling that observer takes the shared caller-cancellation path and removes the original card while its tool call is still waiting. Keep every active prepared card out of snapshot waiters, before clarification as well as after it; its original caller and prepared timer own cancellation, expiry and final delivery. A regression that only observes the flaky `pending = 0` outcome is not enough: assert that no observer is created, then clarify and resolve the original card exactly once.

- Shortening a shared input window for one event must not expire another event's admission (#10480). `TestAvailabilityReplyWaitWithoutQueue` set `availInputFor` (now `availability.AvailInputFor`) to 1 ms before starting its supervision round; an `inOrder` delay then expired the supervision input, recorded the round as `other`, and timed out the fixture. Scope the shortened window to the owner message and restore it immediately. Do not lengthen the assertion deadline or change production round attribution for a race the fixture created.

- Waiting for an asynchronous event needs a threshold, not an exact global count (#10456). `TestReadinessAuthStatusRetry` waited for exactly two auth-status requests, but prefetch and the second readiness read could legitimately start a third first, so the check missed `==2` forever and timed out. Require the second request (`>=2`) and keep the old-node one-request control exact. Do not increase the deadline for a valid extra request.

- A fake's one-shot hook keyed only by machine runs for whoever lists that machine next, a background goroutine included (2026-11-18, #10331). `TestACardMessageReopensOnlyItsOwnTask` armed `fakeHub.afterList["box"]` for the card message's own look at the task's agents. The acceptance before it had started the todo-token sync (`syncTodoTokens`), which lists the same machine; on a busy machine that list was still out when the hook was armed, took it and ran it in the background, so the card message never did (6 of 1000 runs at `-cpu 4`). Tie such a hook to the call under test (a context value the test sets, `listHooked`), not to whichever call comes next. To find who took one, print `debug.Stack()` where the hook fires and run until it fails.

- The assistant bus writes `m.sessions` and `h.clients`; tests modifying them need the same lock (2026-11-06, #4822). `takeFleetSessions` writes `fleet.sessions` under `m.mu`. Direct test assignment to `n.m.sessions` produces DATA RACE with `-race -count=30` and can be overwritten by an old list still in transit. Use `editSessions` (first `settleAssistant`, then edit under `m.mu`) and `appClient(h)`, not direct assignment.
- Once an assistant test's service may be at work, the fake hub's hello changes only through `setHello` / `setLocale` (2026-12-04, #22414). A fixture that starts a task (`newOutageSupervisedService`) returns while goroutines it started still read the hello: the plan task's async start and the agent's tab naming (`nameAgentTabLater` resolves the `agent.title` model, which reads the locale). Five outage tests then wrote `f.hello.Locale = "en"` without `f.mu`. In a whole-package run the tab naming read half of that write, a string with a nil pointer and length 2, and `i18n.Valid` crashed with SIGSEGV inside a map lookup: a torn string, not an empty map. A single `-race` pass over those tests reported nothing, because in most schedules the test took `f.mu` between the read and the write; `-race -count=20 -cpu 1,4` reported it once in 200 runs.

- When multiple goroutines independently generate and send the same state, generation and sending need one lock (2026-11-06, #4822). On assistant connection, `FleetUp` sends each machine's list, while `Resync` snapshots also resend lists. Previously each called `decorated()` before leaving its lock, then `Tell` afterward; a stale list lacking the snapshot's "Persona" title sometimes reached hub last and stayed, failing `TestTheMainConversationIsAlwaysPersona` about 3% of the time. `publishList` now generates, deduplicates, and sends under `sentMu`. Waiting in tests for "the new list arrived" is insufficient: it may be that stale list.

- Waiting for one effect does not wait for another made on a different goroutine (2026-11-09, #2152). A source page's tree changes first and its frame is sent later by the delivery goroutine (`ui_page_delivery.go`), so `TestPageNativeFiniteLoadStillStartsWithLoading`, which waited for the tree to say `loaded` and then counted delivered frames, failed only on busy CI. Wait for each effect you assert on (`pageAwait` for the frames too). To reproduce such a gap, slow the receiving side in a scratch copy (a fake `Notify` that sleeps 20 ms failed 10 of 10 runs), or run `go test -cpu 1 -count=60` with every core busy (4 of 60 failed); an idle machine passed 40 of 40.
- A cancel on a fixed deadline counted from the start races the fake's own startup (2026-11-10, #2674). `TestToolCheckTimeoutStopsItsHelpers` gave the call 300 ms, but its fake had to start a shell and write its helper's pid first; on a busy machine the cancel came before there was a helper, and the test failed (1 of 30 runs with every core busy) without checking what it was about. Cancel once the fake shows it started (the pid file), and time the return from the cancel. Do not lengthen the deadline instead: it only makes the race rarer.
- A short deadline meant to run out in one step races every step before it (2026-11-18, #10332). `TestRuntimeWorktreeCreateHasOneDeadline` and `TestRuntimeWorktreeDeleteHasOneDeadline` cut the node's one deadline to 600 / 500 ms and expected it to run out in `workspace.create` / `workspace.archive`. The git checks before those steps take longer the busier the machine is, so the deadline ran out in a check or in prepare instead (34 of 200 runs at `-cpu 1,4` with another test binary running). Run the deadline out on cue: pass the call a context whose `Done` the test closes (its `Err` `context.DeadlineExceeded`) when the fake receives the step under test, and time the return from that moment. Check that the node's own deadline ends a call nothing else ends as a separate step, with an upper bound only.
- A listener's `Accept` returning does not mean the client's `DialContext` has (2026-11-14, #7574). `TestDialSocketCancel` cancelled as soon as its fake node accepted, to check that `nodeclient.Dial` keeps waiting for the answer; but Go checks the ctx once the connect completes, so a cancel in that gap failed the dial itself with `operation was canceled` (30 of 100 runs on Linux with 4 CPUs). To cancel "after connecting", wait for something the client sends only after connecting: the fake reads the request line first.
- A child's `/proc/<pid>/environ` can read empty right after `exec.Cmd.Start` returns (2026-11-14, #7028). `Start` returns once the new program's close-on-exec has run, but the kernel lays out that program's environment later, in the ELF loader; reading it at once came back empty 1835 times in 2000 on the hub machine. `TestCodexTakeoverUsesOnlyTheSelectedWritersTerminalBridge` started `sleep 60` as its stand-in Codex writer and the takeover read the writer's environment a few calls later, so it refused with `codex_takeover_unavailable` about 3% of the time per subtest. A fixture whose code under test reads a child's `/proc` environment (or anything else set up after exec) waits until the child runs its own code: `/bin/sh -c 'echo ready; read -r line'` with stdin held open, then read that line. Keep the blocking step a builtin, since dash execs a last simple command such as `sleep` in place, which opens the same window again. A real process found by a scan has long been running.
- A recovering assistant conversation's `busy` alone does not mark the end of its turn (2026-11-10, #3815). When recovery moves to the next model, `admitAssistant` registers the replacement process (`spawnAssistant`) before it marks it busy and sends the retry, with the context snapshot and the mode sync in between. `sdkFixture.idle` waited for the registered process's `!busy`, so `TestAssistantRecoveryStopsAfterBothModelsAndTheirRetries` counted 2 of its 4 requests (9 of 400 runs on a busy Mac). The node publishes that gap as working (`busy || recovering` in `assistantSessions`); a wait for the end of a turn must use the same rule. To find such a gap, log the internal state at the moment the wait returns in a scratch test: slowing the fake CLI's `initialize`, the first guess, did not widen it.

- Fixtures must use real response shapes (2026-11-06, #2938 / #2017). Assistant-feed `view_actions` is an object indexed by card key, empty as `{}` too. When both web and acceptance drivers mistook it for an array, array fixtures kept unit tests green while the real model lost answered state after reload. Use protocol objects covering empty objects, answered snapshots, and pagination; in a real browser also reload and check latest version, answered state, and no repeat sends.

- For autonomous rendering acceptance, specify the user scenario without secretly prescribing tools (2026-11-06, #2017). "Update progress in the same location" lets the model show a selection card in the body, then a progress card after selection; a driver requiring the first card to be live will not select it. State a same-interface-throughout requirement in natural language, without schemas, tool names, or prefab cards. Preserve the original failure; an available tool list does not prove the model called a tool.

- Launch an actual browser once before spending real model calls (2026-11-06, #2017). `python -I` omits user sites, so an installed Playwright may not import. Retain import isolation and explicitly add only trusted installed dependency paths, not working/download directories or `sitecustomize`. Resume after dependency failure only with private failure records, a same-version test hub without a main chat, and a session with no submitted actions; never click already-submitted actions again.

- Progress changes do not prove end-to-end completion (2026-11-06, #2017). After checking the same DOM and View ID, wait for completion, preserve answered state, restore after reload, and read-only verify the unique outbox entry and chat reply in the test database. The model may remove selection buttons during updates; removed or disabled controls must not resubmit, but answered state must still restore.

- Check pinned-source test evidence separately from production downgrade prevention (2026-11-06, #2017). Further undeployed mainline commits neither erase passed evidence for pinned source nor let old evidence cover new source. Controlled forward updates must confirm the candidate belongs to official history and contains the actually installed version as an ancestor, then verify production web provenance, input tree, build output, configuration, and hash; never overwrite web assets of unknown provenance. Preserve backups and CAS rollback. If release windows conflict, continue isolated validation only, without defaulting to production updates again.

- A guard-rejected launch is not successful restricted execution (2026-11-06, #2017). Once verified that rejection returns before native CLI execution, classify it separately as blocked and preserve logs. Still require an actual restricted launch, tool allowlist, and real chat tool-call evidence. No successful launch or any unknown launch means failure; never delete rejection logs to manufacture a pass.


- `-race` reports reads/writes without a happens-before relationship; a test's own lock can hide a race (2026-11-05, #2955). `startAsync` reads the launch record's session after `go func()`; a fast background failure changes it in `finish` under a lock. Existing tests read, then wait through the `startLog` lock; `finish` acquires that lock next, so the detector sees the read before the write. It reports only if the caller is preempted just after `go` (one occasional full-suite `-race` failure). Regression `TestStartAsyncAnswersBeforeAFastFailure` waits only on the record's `done` channel and reports every time before the fix. Race-test result waiting must not share a lock with the code under test.

- Taking a sleep out of a race test can leave the detector with nothing to see: a channel orders two goroutines as a lock does (2026-11-14, #1273). `TestSearchesWhileTheIndexIsUpdatedAndRemoved` (`server/internal/kb`) is there for a data race between a search that reads the index again and an update under way. Its first version without sleeps stopped the update at a hook, removed the directory, waited for a search to run and only then let the update go on: every wait was a channel between the two sides, so the update's read came after the search's write for the detector too. With the race put back in a scratch copy, that moment reported nothing in 30 runs of 4 removals each; the test with the sleeps reported it in 20 of 20. Keep the two sides unordered at the moment under test: let the stopped side go on before the other starts, and make whatever comes next wait instead (here the following update), which reported 40 of 40 runs with one removal each. A test whose assertion is the `-race` run is checked by putting the race back and counting runs, per moment, not by passing.

- A fixture goroutine that reads a shared field when it runs races a test that swaps the field, and a socket orders nothing for the race detector (2026-11-11, #3918). `withFakeHub` started `go func() { _ = n.peer.Serve(…) }()`, which reads `n.peer` whenever the goroutine gets to it; `TestCodexRemoteTurnBegunBeforeJoining` then put its own hub in front with `n.peer = …`. `TestOutsideClaudeSendNotTaken` set the fake inbox's `mode` without its lock after the accept loop had started; the node connecting over the Unix socket afterwards gave the connection's goroutine no happens-before edge to that write. Both failed only under `-race`, which the CI node shard does not use. Have a goroutine serve the value the fixture created (a local variable), and change state a running fake reads through a setter under the fake's own lock (`fakeInbox.setMode`).

- When testing fixed interactive-shell scripts, isolate `HOME`, `USERPROFILE`, and `ZDOTDIR` first (2026-11-05, #3120). Replacing only the update command still reads the user's shell startup files, mixing toolchain notices into `CombinedOutput` and failing exact-output assertions. Point all three directories at a test temp directory; retain success, failure, and unknown-action rejection assertions without changing production shell behavior or user configuration.

- Model stubs record only the calls under test (2026-11-05, #2682). Agent naming inherits the same test model through `kb` and can be miscounted as completion judging; GET probes with no body can also overwrite `js.input`, making successful real judgments appear to have empty input. Use a separate synthetic naming stub; judge endpoint accepts POST only. Regressions verify naming and GET before/after judgment do not change counts or input. On interrupt, assert zero judge calls directly, not mixed counts after sleep.

- Model rate-limit fixtures count only model POSTs (2026-11-05, #2763). Counting every HTTP method in sent/inflight/most lets GET probes alter peak concurrency and consume the next fake response, measuring something other than the model concurrency limit. Non-POST returns 404 before counting; regress counts before/after GET and one real model POST. Preserve limit learning, recovery probes, max-two concurrency, and no-failure assertions. Do not alter the production limiter, loosen limits, or add sleep.

- Publish startup evidence only after dependent resources are ready (2026-11-05, #2504). nodeupdate fixtures wrote version/PID/environment evidence before listening on the Unix socket; re-exec tests connected immediately after seeing the new version and sometimes found no socket. Ten passing targeted repeats do not eliminate a confirmed race. Move evidence creation after successful net.Listen; retain connection timeout and actual re-exec assertions rather than hiding ordering errors with retries or longer deadlines.

- Full-script fixture timeouts are hang protection; leave load-dependent headroom (2026-11-05, #2264). Hub deployment fixtures run real `deploy.sh`, spawning about 48 Python processes plus bash for every fake ssh hop. CPU time is about 7 seconds; wall time grows with load (18-core Mac: load 35 ≈10 seconds, 45–50 ≈24–27 seconds, 80 >30 seconds). Timestamped `bash -x` shows time spread across steps, even fake `hostname -s` taking 1.7 seconds, with no single hang. Thus `timeout=30` occasionally raises `TimeoutExpired` on busy machines (40 failures in 50 runs with six concurrent tests). Use a named 120-second constant with rationale, preserving assertions. Diagnose by child-process rusage CPU far below wall time, `uptime` load far above core count, and no single long trace interval.

- First execution of newly written scripts/programs on macOS can wait nearly 10 seconds (2026-11-05, #2307). System/security checks precede execution; the first tens of seconds of `go test ./...` link and launch dozens of new test programs, queueing those checks.
  Executing a newly written two-line sh script every 0.5 seconds measured median 0.26 seconds, max 9.5 seconds, while existing `/bin/sh` and `zsh` stayed below 0.1 seconds. If a test passes alone but fails in `go test ./...`, check whether it waits on a new executable first.
  These are hang-protection deadlines; allow 30 seconds. This is not load-related: a separate `go test` at the same load stayed fast.

- A deadline that starts at a child's exec also times the child's start-up (2026-11-08, #1110). The path-access preflight tests start the node test binary as the check's child and cut it after a 400 ms stall. Under the whole server suite's load the binary took longer than one 400 ms stall to print its first line, which the old timers counted as a read, so the check read nothing and warned, while each read takes microseconds. Start-up now has its own budget (`preflightStart`: one stall in the product, so a run is still five stalls; 30 s in `TestMain`), and read stalls count from the child's first line. The hung-read test is timed from the moment the child runs (`NODE_TEST_PREFLIGHT_STARTED`) and keeps the short stall, so it still proves the hung read is cut. A child made to start late (`NODE_TEST_PREFLIGHT_SLOW`) fails on the old timers: test that way rather than by raising the stall.

- Hub message discovery scans literal `"type"` keys and `Type` fields throughout the package, including JSON Schema construction (#2597). A schema's `boolean` type can be mistaken for a WebSocket message. Give schema fields an explicit Go name such as `JSONType` with the same `json:"type"` tag, and run `TestBroadcastTypes` alongside the tool-schema golden. Do not add schema types to the broadcast allowlist.

- `.Local()` in timezone scanning is not always `time.Time.Local()` (#2239): Orca terminals have a same-named boolean method for local execution. Inspect AST and return types; exclude only calls explicitly returning bool, conservatively inspect unknown types, and add no whole-file exemptions. A test with boolean and time calls on the same line ensures the exclusion does not hide real timezone calls.

- WebKit readiness probes wait for native loading state before JS (2026-11-06, #2025). `loaded` invoked JS with a 5-second watchdog before checking `isLoading`; first WebContent startup exceeding 5 seconds let the helper remove the page before its 8-second loading window expired. If navigation has not begun (nil URL) or loading continues, wait on native state only; inspect DOM afterward, preserving timeout and assertions. Give initial load, page clear, and final snapshot independent stage labels. Watchdog-caused clear/exit logs do not prove early app destruction; slow-start logs are clues, not confirmed root cause.

- `@MainActor` does not serialize Swift Testing (2026-11-06, #2025). Async `@Test`s interleave at await; the old real-WebView suite lacked `.serialized`, and mixed execution with the security suite timed out loading the network-positive-control page. Declare resource suites `@Suite(.serialized)` and validate the two WebKit suites in separate batches. Preserve original page-wait bounds, network positive controls, and zero-connection assertions; no extra time or skipped controls to pass.

- Network-isolation regression listeners can also be probed by Agent port discovery (2026-11-06, #2025). `server/internal/node/machineops/ports_rpc.go` finds listeners in Agent process trees and sends `GET /`, `User-Agent: persona-ports` to actual bind addresses; another loopback address does not guarantee isolation. Attribute the noise only after an independent listener without WebView receives the same requests. Isolate only this task's test processes, retaining reachable-network controls and zero-new-connection assertions. Do not filter by UA or stop/change real node; preserve original failures.
- JVM loopback mocks have the same port-discovery exposure (#6181): an independent listener received a resident probe while unrelated MockWebServer tests timed out or counted an extra request. Run offline JVM-only suites in a private user/network namespace with its own loopback; keep test servers and clients together, without filtering requests or changing the resident node. Set `GRADLE_USER_HOME` and Java's `user.home` explicitly to the existing development directories: mapping the namespace UID to root otherwise makes the JVM choose an inaccessible root home even when the shell's `HOME` is unchanged. Database-backed native UI fixtures still need their real routed connectivity and are verified separately.

- Queued HTTP mocks need a private network when resident port discovery is active (2026-11-07, #5837). A probe can consume a MockWebServer response before the test's request, causing different tests to wait until their original read timeout. On Linux, run the same tests under `unshare -rn`, bring loopback up, and retain their assertions and deadlines; separate JVMs or lower worker counts do not isolate sockets. A mapped-root namespace also changes Java's default home, so set `-Duser.home` and `ANDROID_USER_HOME` to private temporary directories. Give it a private `GRADLE_USER_HOME` seeded with dependency caches but without lock files or daemon configuration: shared cache-lock coordination sockets are outside its network namespace. Inspect the current Gradle failure stage before reading test XML, which may be left over from a previous run. For offline Robolectric tests, provide cached public runtime jars through `robolectric.offline` and `robolectric.dependency.dir`; Gradle's `--offline` does not configure Robolectric's own resolver. Do not change production timeouts, filter away probe requests, or stop someone else's resident node.
- Security acceptance covers only the source actually tested (2026-11-06, #2025). The normal Mac matrix verified #2778's exact sandbox. A candidate adding only `loaded != nil` duplicate protection in the content-process-exit callback still cannot inherit that matrix as tested evidence for its branch. Record source hash and diff; untested platforms retain fallback. A normal matrix is not infinite-loop or real OS-termination acceptance.

- Detaching test processes from an Agent process tree does not isolate WebKit resources (2026-11-06, #2025). Double-fork prevents local port discovery from probing listeners, but WebKit helpers still use XPC in the shared login session. Public APIs cannot target this WebView's content process for retrieval/termination or set CPU quotas. Do not run literal loops in shared user sessions or kill by global process name. Infinite-loop acceptance needs a disposable Mac VM / test login session destroyable externally. Record normal matrices, public-delegate fault injection, and real OS termination separately; keep fallback until complete.
- External watchdogs must cover the actual test process group (2026-11-06, #2025). If both outer driver and inner test use `start_new_session`, stopping only the driver's PGID misses the real test group. Record owned PID/PGID, TERM then bounded KILL and wait; print terminal state on success, failure, and timeout. Every listener/JS callback needs a deadline too. Fail immediately on load failure, rather than continuing and treating empty results as passes.

- Chat empty state must reflect rendered content, not only transcript rows (2026-11-06, #2024). Live cards come from a separate feed, so a page can have cards when `store.rows` is empty. Using that alone draws "No messages yet" above cards and possibly a loading skeleton. Check composed chat rows, transcript, pending/incoming messages, and streaming body together. Retain a truly empty-chat control test; do not simply remove empty states.

- HTML screenshots wait for page content, not just the native container (2026-11-05, #2024). The shared example's `assistant-view-card` can appear before WebView finishes loading, yielding a white screenshot. Wait for actual shared-HTML buttons, then scroll into the unobstructed area between chat header and input. A button behind the header cannot be clicked and produces blank captures. Sending scrolls to the new message and releases offscreen WebViews; duplicate-selection regressions must first scroll back to the same card before clicking, retaining one-reply and zero-extra-POST assertions.
- Resetting the same mock session does not reset client chat caches (2026-11-06, #2024). A body-decision example cached in `ChatCache` remains when switching to a form example, leaving two cards and ambiguous `assistant-view-card` queries. Launch synthetic fixtures with existing `-openChatsFresh YES`, narrowing card queries by specific form fields. Form restart recovery then depends more strictly on server feed; still verify native confirmation, one reply, and restored submitted values.

- Runtime CLI element filtering uses `id`, not `identifier` (2026-11-06, #2024). The latter is an XCUITest property; passing it to the runtime omits ID filtering and is not card-readiness evidence. Validate real card IDs plus visibility/on-screen bounds; still use XCUITest for nested WebView body buttons. Never fall back to fixed-sleep screenshots when a button cannot be found.

- Do not nest `#require` in Swift Testing macros (2026-11-05, #2024). `#require(JSONSerialization.jsonObject(with: try #require(body)) …)` fails real compilation with recursive expansion. Unwrap body in a separate `#require`, then parse/assert. `#expect(array.allSatisfy(keyPath))` can also be mistaken for a throwing closure during macro expansion; use an explicit nonthrowing closure. Preserve assertions rather than skip tests.

- Never `return Issue.record(...)` in a void `@Test` (2026-11-14, #7677). `Issue.record` is `@discardableResult` and returns an `Issue`, so returning it from a void test fails compilation with "unexpected non-void return value in void function"; the error only surfaces when the test target compiles, so an app-target-only build stays green. Write two statements — `Issue.record("..."); return` — inside a guard's `else`, matching the repo's existing plain-statement usage.

- The iOS simulator does not implement data protection (2026-11-14, #7677). `FileManager.attributesOfItem` always returns nil for `.protectionKey` there, so a test asserting `FileProtectionType` on a written file fails on every simulator run and can only pass on a physical device. Gate the protection-level assertions with `#if !targetEnvironment(simulator)` and keep the write/read round-trip assertion unconditional; do not "fix" the production `completeFileProtection…` write option to make the simulator assertion pass.
- Another session can claim a build slot between inspection and launch (2026-11-05, #2024). `pgrep` observes, not locks. All `xcodebuild` must use `~/.local/bin/xcode-slot xcodebuild …` for the machine-wide slot, max two concurrent, queue when full. Never bypass the lock or increase `XCODE_SLOTS`. Outer waits have an overall timeout; distinguish not started, build failure, and success. A queue-exit code is neither test failure nor pass; serialize your own builds.

- After resolving rebase conflicts, `git diff --check` covers only uncommitted edits; a clean worktree does not prove commits lack conflict markers (#2195). Before push/merge also run `git diff origin/main...HEAD --check` over the full PR diff.

- When moving a settings entry between levels, update DEBUG deep links too (#2195). After channels leave extensions, `-openChannels` / `-openChannel` must no longer push the extensions page first. iPad / Mac columns retain both settings list and detail; assertions that a detail "has no such row" must scope to the detail list, not the whole app. Scope scrolling to the intended list too, rather than swiping the neighboring detail.

- Plain-text replacement of assistant cards must track every code fence (2026-11-05, #2024). Looking only for `persona-view` starts mistakes examples inside ordinary fences for cards. Splitting by `\n` and stripping only horizontal whitespace leaves `\r` in CRLF language names, leaking JSON to Watch and Siri. Split by actual newline characters while preserving endings; track ordinary-fence opens/closes and replace only cards outside them with fallback. Regress examples in ordinary fences, unclosed ordinary fences, CRLF / CR / LF, and language-name case.

- macOS Unix-socket regressions need short canonical temp directories (2026-11-03, #277). Long system `TMPDIR` exceeds socket address length; `/tmp` can still resolve to `/private/tmp`, making a Codex fixture's original HOME differ from canonical HOME returned after initialization and appearing as handshake timeout. Use independent `/private/tmp/<short-directory>` as test `TMPDIR`, without changing lexical compatibility rules for runtime roots. Preserve failures first, retest pinned source separately; real `lsof` port-scanning defects belong to #541 / #728, not temp-directory issues.
- Go 1.27's `testing.T.TempDir()` prefers `GOTMPDIR` over `TMPDIR` (confirmed in the toolchain's `src/testing/testing.go`, #6223). Changing only `TMPDIR` leaves test fixtures under the old root. For Unix-socket and configuration-ancestor tests, set both variables to the same new, real, short system temporary directory and isolate `HOME` separately. A long root can exceed Unix-socket path limits; a symlink into a personal home can expose real Codex configuration to ancestor scans. Verify available disk space and effective roots, preserve build caches separately, and never weaken the security assertions to compensate for a misconfigured runner.
- A temporary directory can have a Git repository above it (#3017). Node polling tests that require the next push to reflect their own change use a fixture-owned repository and wait for `awaitGitPlace` before polling. Since #2758, cold Git labels arrive asynchronously: their `sessions.changed` can precede a transcript-only revision or a workflow cache refresh. Longer timeouts do not fix consuming that unrelated push. `readGitPlace` walks the filesystem directly, so `GIT_CEILING_DIRECTORIES` does not isolate its tests; an empty `.git` file bounds discovery for a non-repository fixture.
- A shared offline-session cache can satisfy a reconnected node's list without populating that node's transcript metadata (#3017). Carry tests must exercise the new node's first metadata use and check scan identity, rather than infer a missing carried scan from an empty per-node metadata map. Disable ambient agent-process discovery in the fixture and join `Attach` on failure before restoring global scan settings.
- The server test wrapper hides macOS `/var` path-spelling mismatches (2026-11-08, #1105). `scripts/test/server_test_env.py`, and so hosted CI, sets `TMPDIR` and `GOTMPDIR` to a resolved directory. A test that compares a path the product resolves with `filepath.EvalSymlinks` (such as `hubBinary`) against one built from `t.TempDir()` passes there and on Linux, but fails under a plain `go test` on a Mac, where `t.TempDir()` is under `/var -> /private/var`. Resolve the expected value at the assertion. Resolving the shared temp home instead would also hide a product that stopped resolving. To check a whole package under `/var` with the wrapper, reset the variables inside its command: `server_test_env.py --database-file <file> -- env -u GOTMPDIR TMPDIR=<macOS temp dir> go test ./internal/hub/`.
- The same `/var -> /private/var` mismatch hid a release bug in the Python scripts (2026-11-09, #1960). `prune_nodes` compared the resolved `bin/nodes` target with unresolved version directories, so under a root with a linked ancestor it deleted the version in use; `NodeRetentionTests` failed only on a Mac, and resolving the test's temporary directory would have made it pass. Fix such tests at the assertion (or in the product), and build the fixture root through an explicit link so Linux CI catches it too. Separately, `scripts/ci/python-tests.py` runs every `scripts/**/test_*.py` under `unittest`: an argument-driven script with that name runs no tests, which exits 0 on CI's Python 3.11 but 5 ("NO TESTS RAN") on 3.12+, so the runner skips files that are not `unittest` suites.
- On a Mac the first exec of a newly written executable is slow (2026-11-10, #2706): about 290 ms here, against 13 ms for the second, while the system assesses the new file; Linux CI never sees it. A test that writes a fake binary and gives its first run a deadline shorter than that (`versionWait = 100ms` in `TestBuiltinNewBinaryHangs`) kills the fake before it runs a line, so a count the fake keeps stays empty. Observe the call from the caller's side (wrap the package variable that runs it) and wait for the effect, not for a fixed time after the write. The same latency made the 300 ms deadline in #2674 fail 1 run in 5.
- A fake server that waits in `Accept` hangs the package when the code under test fails before it connects (2026-11-10, #2706): `TestAuthorityWireReadsPersistedIdentityWithoutMigrationOrWrites` ran into go test's 10 minute timeout on a Mac. Close the listener once the call returns, then read the fake's verdict, and report the call's own error with it.

- `xcodegen` and `xcodebuild` must not concurrently read/write the same worktree's project (2026-11-04, #1045). During iOS revalidation, project regeneration left Mac build temporarily without `project.pbxproj`, exiting 74 before compilation. Generate completely once, then build serially; parallel validation requires separate projects/worktrees, not just separate DerivedData. Preserve original exit code; record serial retest after generation separately.

- Dynamic Island pixel-layout tests should not wait for `ImageRenderer.cgImage` before copying it (2026-11-04, #1127). On a dedicated new simulator, providers repeatedly timed out in phase 6, with the first 9 samples empty; the same log showed about 19 seconds of pipeline compilation, but the specific delay was not confirmed.
  For pure SwiftUI symbol/text/geometry layouts, use public `ImageRenderer.render(rasterizationScale:renderer:)` to draw directly into the test's CGContext, explicitly preserving point-to-pixel scale. Retain nonempty, radius, bounds, and four-digit overflow assertions; calibrate with rectangles of known sizes/offsets. No production UI changes or loosened thresholds.
  Parameterized-case xcresult summaries count methods, not expanded arguments. Verify completeness from test-tree Arguments nodes, ensuring every digit range executed. If postprocessing counts are wrong, fix reading only; retain original script exit code separately from actual XCTest results.

- `xcrun simctl privacy <udid> grant` can take about a minute on a just-booted stock simulator (2026-11-08, #1402). On the hosted
  iOS lane it needed 54.5 s on a passing run and passed 60 s on a failing one, after `simctl bootstatus -b` had already returned.
  Give the step room in `scripts/ci/apple.sh` (300 s) rather than retrying it, and read a grant timeout as slowness, not a refused permission.

- Validate display names separately from persisted identity during compatible renaming (2026-11-04, #1189). After `persona-link` / `Persona Link` shipped, compressed-install regressions still asserted old display names, causing full release exit 1. Update only display contracts, while verifying real `persona-link` files, legacy download names, old/new executable commands, and actual installer calls; never blindly rename compatibility identities. Script tests must discover `scripts/test`, `release`, `deploy`, `mock`, and `app` separately; rename-only subsets miss old assertions elsewhere. Preserve original failed freeze/exit code; after merge, rerun with a new build number.

- Do not use computer-use to click simulators for screenshots (Mac lock screen hides windows; unlocked it steals the user's mouse). Use DEBUG launch arguments (`docs/apple/ios.md`) to open pages directly, then capture.
- `xcodebuild test` launches the app without `-pairURL` and requests notification permission; subsequent screenshots are covered by that dialog. Restart the simulator after tests before screenshots.
  Live-card tests also handle dialogs first (#2024). HTTP-loaded cards do not prove the app is foreground or WebSocket-connected. Before pushing updates, wait for the mock's actual upgrade connection, not optional `client_hello`, which compatible clients may omit.
- A fresh install (or reinstall with changed signing) launched first with `-pairURL` shows notification permission. While the dialog is open, the app remains inactive and Inbox does not refresh:
  the new shell avatar's Inbox badge is absent, `ShellAvatarTests` reports "no inbox mark", and screenshots are gray (2026-11-04). `simctl privacy grant` cannot grant notification permission
  (Operation not permitted). UI tests tap Allow in springboard after launch (`ShellAvatarTests.launch`); run such a test once before manual screenshots.
- System permission dialogs left by a previous launch survive app uninstall/reinstall; restart with `simctl shutdown` (manual `simctl launch` without `-pairURL` triggers notification permission).
- `xcrun simctl launch` only foregrounds an already-running app; new launch arguments do not apply. Use `--terminate-running-process` before screenshots.
- `-openAssistantSharing YES` opens the share sheet one second after the conversation key is known, which on a warm
  launch is before the assistant's manager is: the sheet then says the conversation "has to be readable now"
  (`authority_unavailable`) instead of showing the form (2026-12-09, #27435). Launch through the runtime CLI, wait for
  `personactl.py online`, then open **Share conversation** from the title menu (`persona-avatar`, then
  `assistant-share`): Persona conversation top bars have no standalone Share button (#29040, #31232). The app also
  switches its icon when
  `-ui.scheme` changes between launches, and the system's "You have changed the icon" alert covers the first screenshot
  in the new appearance: launch once in that appearance and dismiss the alert before the shots.
- `MOCK_EXTENSIONS=1` keeps plugin settings, secrets, and switches in process memory (2026-11-04, #1711). After light-mode `ExtensionSettingsTests`, "Example Notes" is configured;
  an immediate dark run fails at the start of `testSetUpAnExtension` because "Needs setup" is absent, looking like broken code. Restart the mock by port between modes/reruns (like `MOCK_WECHAT`).
- Resetting a mock does not reset the app's outbox or drafts (2026-11-12, #4475). `/mock/reset` is a **GET**; a POST can return a generic success without restoring the fixture.
  Use the GET and `-openDraftsFresh YES`, and make messages whose pending copy is matched run-unique: a previous test's same-text outbox otherwise supplies its photo count or sending bubble again.
  A pristine screenshot after such mutations needs a fresh app container, not just another mock reset. An empty XCUI composer can also return its placeholder as `value`; when checking that automatic stand-in words were not restored, assert their absence (or the model's empty draft), not `value == ""`.
- All UI tests launch with `app.launchPinned()` (`UITestStyle`). The app remembers prior test styles; BeautifulUI looks different, so unspecified tests inherit someone else's appearance
  (LongSessionTests failed after BeautifulStyleTests). Default is Liquid Glass; `TEST_RUNNER_PERSONA_UI_STYLE=beautiful` runs the whole suite in BeautifulUI.
  Style-specific tests pass `-ui.style` themselves. `launchPersona()` only performs a clean Demo Mode start and never overrides navigation or pins a style.
  `scripts/test/test_apple_design_rules.py` enforces this without a Mac: an unpinned `launch()` / `launchPersona()` in a file that does not pass `-ui.style` fails, and `.launchPersona(` calls are a per-file count that may only fall (PersonaTests' `UITestStyleTests` runs the same unpinned-launch scan on a Mac).
- On compact screens, SwiftUI can inherit `assistant-sidebar` onto the drawer footer buttons, replacing their individual identifiers in XCUITest even though they remain visible. Query the actual exported tree: the shared test helpers first try the individual identifier, then the drawer-container identifier plus the exact localized label. Do not weaken the visibility or tap assertions, or use an app-wide Settings label that can match a hidden page.
- Drawer-close swipes start on the visible pushed-aside page, not a fixed screen fraction: conversation rows deliberately own left swipes for Archive, and sidebar sizing can move a row under that fraction. Intersect the close surface with the window before choosing the start point; its full frame can extend offscreen. Keep the real swipe and the closed-drawer assertion.
- A shell place root's ☰ is not Back (#8221): a generic `back()` there opens the drawer, while Assistant remains the drawn strip page underneath. Do not use `assistantDrawn()` alone to decide the next action: with the drawer open, choose `sidebar-main` to return to the main conversation, or the requested place directly instead of opening the drawer again (#9603).
- Runtime CLI `defaults --set` uses the registration domain, not persisted preferences. Upgrade tests must seed a disposable app's real preferences while its simulator is shut down, verify the baseline reads them, then install in place and inspect persistence after startup cleanup. Resolve the app container before shutdown; `simctl get_app_container` cannot look it up in the Shutdown state. CFPreferences writes asynchronously: terminating the app does not make an immediate disk read authoritative. Resolve its preferences path, shut down the owned simulator to let writes finish, then inspect that file; do not add synchronous writes to production startup just to satisfy the test.
- Tests using `ShellFinger` must launch with `-probes YES`; its page/selection assertions deliberately require the real shell probe. Migrating a test from platform tabs requires adding that probe argument, not weakening the helper to infer state from controls that remain mounted offscreen. An empty Shell composer exposes dictation instead of Send until text is entered; check the initial dictation/interrupt control and still require an enabled Send after typing.
- Model switching coverage must follow the chosen UI's actual transport: the Shell sends `/model <alias>` to the conversation, while platform mode chips can use the modes endpoint. Assert the destination and command receipt in the mock log rather than applying a retired control's disabled-state or endpoint assumptions to the default UI. UI-test runners can have a separate protected pasteboard; verify copy payloads by pasting back into the owning app, not by reading the runner's clipboard.
- Do not run PersonaTests on a simulator paired to a real hub (the one paired by `persona-sim` / `sim.sh`). iOS test hosts do not skip keychain (only Mac does, `Shared/Keychain.swift`),
  so launch uses pairing to connect to hub, registers phone tools as that simulator, and shows notification permission. On 2026-11-02 three consecutive runs reported "test runner hung before establishing connection"
  (not locked, same after simulator restart); a simulator that had never installed the app passed first try. Exact hang cause was not pursued. Pick a simulator never used for Persona from `simctl list devices`.
- UI tests can leave simulator screens locked (Home does not unlock simulators; swipe up), causing the next `xcodebuild test` to report "test runner hung before establishing connection".
  English-language simulators label system-permission buttons "Allow"; UI tests must recognize both languages.
- XCUITest typeText switches simulators to "hardware keyboard" mode, after which the software keyboard no longer appears (keyboard button says shown, but no keyboard is visible), failing all height-dependent tests.
  This machine has no Simulator.app, and `defaults write com.apple.iphonesimulator …ConnectHardwareKeyboard` cannot restore it. Create a new simulator with `scripts/app/sim-boot.sh "<new-name>"`.
- So a test that taps a field and types at once never runs keyboard-dependent layout (`KeyboardState.isUp`, the pending cards' keyboard cap) (2026-11-09, #1580):
  `SecretRunUITests` passed while tapping the password card's field froze the app as soon as the on-screen keyboard came up. Focus tests assert `app.keyboards.count > 0`
  after the tap and that the cards' area then holds one frame (a busy app stays in the foreground), and run on a fresh stock simulator before any test that types
  (`PasswordFieldFocusTests`). A tap followed by "App event loop idle notification not received" means the main thread is busy: `sample <pid>` the simulator's
  app process to see where.
- On the iOS 27.0 simulator `app.screenshot()` and `XCUIScreen.main.screenshot()` leave the keyboard's place blank (2026-11-09, #1580). Take keyboard screenshots with
  `xcrun simctl io <udid> screenshot` while it is up.
- XCUITest misses the key bar during keyboard animation (the bar is moving with it); wait for the keyboard, pause, then tap.
- `typeText` can return before a burst of Delete keys and the resulting SwiftUI resize have settled. Wait for the expected value and geometry with a bounded predicate before asserting either; an immediate frame read races the intended animation. After a sheet collapses, wait for `hasKeyboardFocus` before typing too: a visible keyboard does not prove that the field has accepted focus (#9807).
- XCUITest `typeText` inserts text directly, bypassing the input method, so it cannot test pinyin marked text. Tap onscreen keys (`app.keys["y"].tap()`, space selects the first candidate).
  Third-party keyboards (2026-11-03, #909): outside the repository, build a tiny app with only a keyboard extension whose buttons use `textDocumentProxy` `setMarkedText` / `unmarkText` / `insertText` to enter fixed text.
  After `simctl install`, UI tests add it in **Settings › General › Keyboard › Keyboards › Add New Keyboard**, return to the app, and hold **Next keyboard** to select it (a tap toggles only the last two).
  Third-party keyboards are not in `app.keyboards`. Uninstall afterward, or later keyboard-wait tests all report "no keyboard".
- Time-sorted lists need deterministic ties (then sort by ID): two spaces with equal update times can swap on every render, causing UI tests to tap another row.
- XCUITest launch arguments (`-key value`) override UserDefaults / `@AppStorage` reads, hiding app-written values. Use them only for values tests never change
  (last machine for new chats); reset UI-edited values (Agents grouping/filtering) through the UI at test start. `-dev.openChat ""` prevents restoring the last chat.
  Conversely, pair `-dev.openChat <session>` with `-app.tab chats`: cold launch restores chats only if the stored tab is Agents, and `-tab dev` switches too late.
  If the preceding test ended on another tab, the chat does not open (2026-10-31, `LiveUpdateTests` image case on another lane "couldn't find the process card at step one"). Use `-openSession` to open a particular chat only.
- If `-pairURL` points at a different hub from the simulator's prior pairing, the app starts over on the assistant page; `-app.tab`, `-dev.openChat`, and `-tab dev` have no effect (2026-11-01).
  Old tests always used the same mock address and missed it; changing port/hub reveals it. For reliability, launch once with only `-pairURL`, quit, then launch with page arguments (`ScrollUnderPushTests`).
- `-tab` recognizes only values listed in `PersonaApp`; unknown values do nothing, leaving stored `app.tab` from the previous run (2026-11-04, #1664). `-tab feishu` was never recognized,
  so four Lark suites (encrypted messages, multiple accounts, pinned bar, pinned chats) depended on prior state. Earlier helpers forced tab navigation: `-tab settings` tests (`SecretFieldTests`) saved `settings` without the shell resetting it.
  The next shell test opens a settings sheet that covers Messages, looking like "Messages cannot find chats". After one failure, the shell writes `app.tab` back to `assistant` and the rerun passes.
  Add a `-tab` value with every new page. To reproduce "passes alone, fails after other tests", inspect `Library/Preferences/<bundle-id>.plist` in the app container first
  (`simctl spawn … defaults write` does not write into the app container).
- "Push does not interrupt" must push while the finger is still down or momentum is active. Pushing after scrolling stops misses whole-screen jumps: `LiveUpdateTests` "middle row stays still" was always green,
  while real-hub Agents lists jumped over 900 pt during scroll. Measure frame by frame with `PerfScroll` (`docs/operations/testing.md`, "Pushes while scrolling").
- Mock hubs must answer like real hubs, especially unready states: with Telegram disabled, real hub cannot list its capabilities (the program has never run; capabilities are self-reported),
  but mock always advertised `login`, leaving tests/screenshots green while the real page lacked a switch, said "Configure in hub.json", and could not enable it (2026-11-03, #622).
  Before writing a mock, inspect the real path's response in every state; start tests from what users first see (disabled).
- To measure real data without modifying user state, put a read-only proxy in front of hub: forward GET; return `{}` for other methods without forwarding; forward only subscribe, unsubscribe, pong over WebSocket
  (not `register_phone`, so the simulator receives no `phone_*` calls). Run the same data with pushes enabled and held back (A/B); only the difference is caused by pushes.
  Keep proxy, recorded pushes, and screenshots under `/tmp`, never in the repository (real sessions).
- To find "why did this body run again?", temporarily add `let _ = Self._logChanges()` in body, then
  `xcrun simctl spawn <udid> log show --info --debug --predicate 'eventMessage CONTAINS "AgentsList:"'`.
  It shows which property changed (`\AppModel.allSessions changed`, `_xxx changed` is `@AppStorage`).
  On 2026-11-01 it located missed UserDefaults writes and model reads in `onChange`. Remove afterward.
- Attributing frame-by-frame scroll anomalies to pushes in the prior 0.6 seconds is only temporal coincidence: mock pushes arrive in batches, so nearly every anomaly matches one.
  To identify the cause, disable push categories one by one with temporary mock switches and rerun, then inspect the app timeline (`PerfScroll.mark`).
- Missing screenshots (Read opens PNG with no image, model says "tool had no output") are not a directory issue (2026-10-31: `$TMPDIR`, `/tmp`, and repository images all behaved alike).
  The model gateway drops images from tool results, retaining only text. Send a known image directly to the gateway in both a user message and tool_result, then compare recognition.
  UI changes must be delivered only after actually seeing screenshots; fix this path first if images are invisible. Gateway details/fix live in `CLAUDE.local.md`.
- Manually passed XCUITest environment variables use command-line `TEST_RUNNER_<variable>`, with the test process reading the unprefixed name (2026-11-03, #697). `PERSONA_MOCK_HUB=... xcodebuild test` did not reach the runner, so cases skipped for lack of mock address while still printing `TEST SUCCEEDED`. Verify actual case execution, skip counts, and assertions, not just exit code; after correcting the environment, four legacy-interface configuration regressions genuinely failed.
- Before manual `xcodebuild test` / `build-for-testing`, run `eval "$(python3 scripts/persona_config.py env)"`: only this converts configured `xcode` to `DEVELOPER_DIR`.
  Direct invocation uses system-default Xcode; an older SDK reports "no exact matches in call to initializer" for `toolbarVerticalEdge`, etc. (2026-10-31, mistaken for someone else's broken code, costing an afternoon).
- Measuring UI jumps / flicker needs VNC: record with `simctl io recordVideo`, split frames with ffmpeg, and track a pixel frame by frame. One-frame jumps are visible only this way.
  App position logs can disagree with actual pixels (2026-10-31: logs said the header stayed put while the page shifted 10pt). Trust the image.
- XCUITest `element.tap()` on iOS 27.0 simulators taps about 4pt inside the frame's top-left (27.1 taps within the circle). Circular `contentShape(.circle)` buttons
  (Persona header glass circles "Chat history", "New chat") get taps outside the circle and do nothing, appearing broken (2026-10-31 iPhone 17 Pro `testButtonsAndPickingAConversation`
  also failed on master). Fingers and VoiceOver target centers; real devices are unaffected. Use `tapCenter()` (`PersonaUITests/TapCenter.swift`).
  After tapping, assert the page actually changed, not just content shared by both pages (new-chat and chat both have "Ask Persona…", so missed taps pass and failure gets blamed on the next step).
- Do not measure scroll frame rate with XCUITest drags: each gesture first captures accessibility on the app main thread, itself causing 40–100 ms frames (every 3 seconds, looking like stutter).
  Use in-app constant-speed scrolling (`AutoScroller`, `-showFileAutoScroll`) and frame counting (`FrameMeter`), opened from an idle session (running sessions redraw each second behind it).
- Alerts with input: typing raises the keyboard and moves the alert upward; immediately tapping Save misses (alert remains, nothing happens, looking like failed save; 2026-11-01 `AssistantTitlesTests` nearly prompted an app change).
  Pause after typing, tap, then confirm the alert disappeared. Input caret placement is unpredictable; before clearing, tap the field's right edge to place it at the end.
- A form button can report `isHittable` while the software keyboard still consumes its tap (#2741): `ExtensionSettingsTests` tapped Save without any config PUT, then kept swiping for a refusal that had never been produced. Dismiss the keyboard with Return before Save, preserve the draft, and verify the mock received both the refused and the corrected PUTs rather than adding more swipes or weakening the field-error assertion.
- Run privacy scans after actual build/deployment configuration is complete: missing configuration means incomplete checks, and `clean` is not a full pass. Rescan after adding configuration.
  Fixture machine identifiers can accidentally match configured values; use neutral placeholders, not exemptions.
- `xcrun simctl push` does not run notification service extensions (2026-11-01, Xcode 27.1 / iOS 27.0). CoreSimulatorBridge adds pushes directly to Notification Center as local notifications,
  never starting the extension; `mutable-content` payloads display unchanged (relay pushes show "New message"). Put extension logic in shared code and test in the app process
  (`PushCrypto.service`, `NotificationServiceTests`); the extension itself needs a real device. Notifications from one app group together;
  expand the group before UI text queries (label contains "Grouped").
- Duo outer screens render four tabs as sidebar buttons with no `TabBar` parent in accessibility. After pairing, assert pairing page disappearance and four root navigation buttons, then inspect the engine saved by hub.
  Missing `app.tabBars` does not prove pairing failed to exit. Outer screen is only about 678pt tall; Form's final row may not be lazily loaded yet. Scroll to **Confirm and continue** before tapping.
- With Agents search collapsed by default, identify the list by a fixed navigation menu or list content, not search-field presence to decide whether still in chat. Quick filters are the first row and cannot identify the page after scrolling away.
  Pull down when input is needed; do not pull down again if already expanded and trigger refresh. Gap regressions check first-row distance from navigation bar and actual selected-pill pixels.

- If the simulator keychain retains a paired hub (such as mock `127.0.0.1:18831`), `-demo.on YES` has no effect: `Keychain.serverConfig` takes priority,
  rendering snapshots and sending requests to the dead address. Taps appear ineffective, with toast "Can't reach the hub; that action did not take effect". Before demo-mode tests,
  run `xcrun simctl keychain <udid> reset`. Same for Mac acceptance copies (keychain keyed by bundle ID): use `-openWelcome YES -demo.on YES` and clear this copy's pairing first.

## Privacy checks and dependency download sources

- 2026-11-04, #1775: even unmodified Mermaid assets can coincidentally match short private terms inside public event names. Download the pinned package from npm first, verify registry SHA-512 integrity, then byte-compare repository assets with the archive. Never log private terms or matched text.
  `check_bundle_privacy.py` checks private terms of up to 4 ASCII letters as whole words only when both filename and pinned SHA-256 match original Mermaid 12.3.0 assets. Complete short words, nonletter values, longer private values, and generic email/private-address checks remain. Hashing and scanning use the same byte snapshot, not a mutable local allowlist.
  Modified, appended, truncated, renamed, or normalization-created fragments cannot receive this classification. Other app files retain strict substring checking; existing public Go mode is unchanged. Dependency upgrades require rechecking public provenance, negative cases, and pinned digests, not merely copying new hashes. Preserve the original failed archive read-only; release fully after merge with a new freeze/build number.

- On 2026-11-02, after configuring `app.push_relay`, the publisher's public relay URL had to enter Info.plist but also matched configured personal-value scans.
  App bundles recognize only the complete configured HTTPS `/relay` URL with no credentials/query. The same domain elsewhere, appended paths/parameters, emails, or credentials still reject;
  public Go binaries get no exception. Do not remove the whole domain from the private-term list; regress adjacent and extended URLs.

- On 2026-11-02, after fixing privacy scanning, public personad still failed to deploy: networking dependencies made raw binaries about 35–37 MiB, exceeding Workers' 25 MiB per-static-asset limit, not expired cf authentication.
  Publish `.gz` downloads (about 12–14 MiB), scan uncompressed binaries first, and verify compressed archives before installer decompression; check every asset size before upload. `NO_DEPLOY=1` must also check sizes; build/scan alone is not deployment validation.
  Do not suggest signing in again for every failure. Report successful TestFlight upload separately from failed server publication, and finish internal/external distribution of uploaded builds.
- On 2026-11-02, public personad privacy false positives included SSH global-request names mistaken for emails, official contact links in Tailscale embedded pages, complete RFC1918 ranges, and cloud-metadata constants mistaken for personal data.
  Go concatenates read-only strings, even one CIDR immediately after another, so printable-string boundaries are unreliable. Trace matches to dependency source using actual compiler inputs first; never log raw matches.
  `check_bundle_privacy.py --whole-short` classifies only exact protocol/HTML/network contexts in dependencies built with the `public` tag, without replace, and with checksums matching `server/go.sum`;
  `publish.sh` first runs `go mod verify`. Configuration/private-term matching still takes precedence on raw text. Missing dependencies, checksum mismatches, or changed context reject; no whole email-domain or private-range exemptions.
  Regressions: `python3 -B -m unittest discover -s scripts/release -p 'test*privacy*.py' && python3 -B -m unittest discover -s scripts/test -p 'test_privacy*.py'`, plus `NO_DEPLOY=1 ./scripts/release/publish.sh` for four platforms.
- 2026-11-03, #963: SSH algorithm and certificate key-type names in Swift archives also contain `@`, causing generic-email false positives. Check complete printable fields against public dependency source first; never log matches.
  `check_bundle_privacy.py` classifies only 7 verified fixed names in `swift-nio-ssh`, requiring complete original-field matches. Names formed after removing bundle/team IDs do not count.
  This is not an email-domain exemption and does not change generic-email TLD scope. Private terms still match normally; surrounding context, URLs, variants, and ordinary same-domain emails do not receive protocol classification.
  Validate field-level and actual-scanner regressions, then inspect failed archives read-only. Preserve original freeze, exit code, deployed/not-uploaded state; later releases use new freezes/build numbers, never reuse failed builds.
- 2026-11-04, #1026: full SSH name-list compatibility must not become removing names from arbitrary word-boundary contexts; that wrongly permits `mailto:` URLs, XML, and names formed only after normalization (#975 regression).
  Classify only fixed names in complete original fields, or comma lists whose every item is in the fixed set with no empty items/whitespace. Unknown items, URLs, context, and fragments formed after bundle/team-ID removal still scan.
  First fail synthetic counterexamples on the old implementation, then verify field-level, actual-scanner, and private-term precedence. Retain positive full-name-list cases; a boundary fix must not break prior compatibility.
- Watch Release binaries can be arm64 + arm64_32 universal Mach-O. Certificate email/personal names in signatures are not business data; privacy scans exclude only embedded signature blobs verified structurally and by bounds in every slice.
  `LC_CODE_SIGNATURE` offsets are slice-relative; never truncate the entire file at the first slice's signature, or remove private terms because certificate false positives occurred in a universal file.
  Scan both architectures before/after signatures, unused signature-placeholder bytes, and file tails normally; malformed signatures and out-of-bounds/overlapping slices are not excluded. Regress thin/universal 32-/64-bit and both endiannesses, plus a real Watch archive.
- 2026-12-01, #19350: once #17566 also read an LZFSE file's raw compressed bytes, every beta failed on the App Intents NLU data. A small file is LZVN, which stores literal runs as plain bytes: the bundle id's prefix became a match and its tail a literal equal to a private word, so the whole id, removed before matching, was no longer there to remove.
  Inside a stream that decodes, a value its decoded text contains is judged on that text; values it lacks, IP addresses and emails are still looked for in the compressed bytes (`compression_tool` silently skips extra bytes at the start of a bvx2 payload), bytes outside the streams are scanned raw, and a stream that doesn't decode fails the file.
  Reproduce with a made-up id whose prefix appears earlier in the text; never log the piece. Rerun an archive that shipped before the scanner change to tell a new false positive from a new leak.
- `privacy_check: clean` does not prove a complete private-value dictionary. Without local config/private terms, registered matches may include only local paths. npm lockfile download hosts need independent public-source rules, not only private terms; public package names do not prove public `resolved` URLs.
- Staged-content checks must read the Git index, not only the worktree. If fixed in the worktree but still old in the index, commit hooks must reject; conversely, a safe index must not be rejected because subsequent worktree edits are unsafe.
- Check lockfiles as complete JSON before ordinary text scans. NUL/binary detection must not skip them, and duplicate keys/JSON escapes must not bypass checks. Errors report only location/type, never blocked addresses.
- Existing hook files do not mean enabled hooks: `core.hooksPath` is clone-local configuration. After enabling, verify real `git commit` in an isolated temporary repo, never rejection-test the main worktree. Web builds check too, preventing hook-disabled clones from direct publication.
- Recursive-failure tests must explicitly control or simulate recursion limits, not assume a fixed depth fails on every Python version. Run Python regressions separately; `npm test` does not cover them automatically.
- If `npm ci` returns 404 because a mirror lacks a pinned version, inspect the command registry first. Even public lockfile sources can be redirected by local registry configuration. Retry with explicit public registry and locally configured proxy; do not change lockfiles, versions, or test baselines to hide environment failures.
- Async refreshes triggered by config hot switches need a generation, checked under the state lock before committing cache. Comparing only captured booleans cannot prevent out-of-order returns or old requests overwriting after "on → off → on". New-connection handshake refreshes use the same commit check.
- Static-card previews distinguish reply from push/pop/open. Action IDs are opaque, not message bodies when reply is absent. Regress with shared-example detail buttons; navigation only demonstrates locally or accurately explains its target, never calls a real chat.
- Background builds/tests require pinned source snapshots; do not merge branches or edit their worktree while running. On 2026-11-05, targeted Go regression enumerated old files before a merge introduced a new caller, producing undefined-method compilation errors. Mixed snapshots cannot judge commits or count as passes. Freeze a commit in a separate detached worktree and rerun.
- A Go test wrapper embedding a narrow `Store` interface does not gain methods by assigning real Postgres to it. Once card handlers checked optional persistence interfaces first, admin-page tests returned 503; old handlers rejected bad JSON first and hid the fixture gap. Real bus regressions explicitly pass the full DB to the assistant, while hub admin login keeps its wrapper. Retain status assertions, not longer waits or 503 as a pass.

## A test that loads a native library must declare the library as an input (2026-11-13, #6871)

`:core:rustcore`'s tests load a host build of the shared Rust core. They find it through a system property that holds its
path, and Gradle treats that path as the only input. A change to the Rust code rebuilt the library at the same path, and
Gradle then called the tests up to date and skipped them. A deliberately broken rule still "passed". The fix:

- The task that builds the library declares it as its output (`HostCoreLibrary` copies cargo's result into the build
  directory, with the core's sources, manifests, lockfile and toolchain file as its inputs; #10712).
- The test task takes that output as an input by its contents (`FileContentProperty`, `PathSensitivity.NONE`), which
  also passes its path to the test JVM.

**To check the setup**, break one rule on purpose and confirm the binding tests fail before trusting them.

## Linux shows a child still in exec with an empty environment (2026-12-08, #25627)

`exec.Cmd.Start` returns once the child has started its `exec`, not once it has finished: on Linux, for some
microseconds after that, `/proc/<pid>/environ` reads as empty (no error), because the new program's environment is
not set up yet. Measured on a Linux test machine: 39–43 of 50 reads taken right after `Start` were empty, each full
within about 20 µs. macOS does not show the window. `TestReadAgyProcEnv` (#25605) read its second child at once,
passed on the Mac and failed every canary round on Linux. A test that reads a child's environment, arguments or
`/proc` entries waits until they are there (`waitFor`), as one that reads its output waits for a line; code that
reads other processes treats an empty read as "cannot tell", never as "nothing there".

## Go's test cache can repeat a pass the change broke (2026-11-22, #12724)

Every Go test command the repository's scripts run passes `-count=1`
(`docs/operations/testing.md`, "Why tests stay uncached"), and dropping it to save time keeps coming up (#10613).
The reason: Go reuses a test result while the test binary and what the test process itself recorded opening are
unchanged, and it rechecks a recorded file only inside the module root (`computeTestInputsID` in `cmd/go`: "Do not
recheck files outside the module, GOPATH, or GOROOT root"), so for `server/` the rest of the repository is
invisible. Those inputs are exactly what check-fast sends to the packages that read them (the `spec/fixtures/*` rule in
`scripts/ci/check_fast_map.py`, and `server_readers` in `scripts/test/check-fast.sh`), and what a child process reads,
like the `go list` that `internal/archguard` runs, is never recorded at all.

Reproduced on 2026-11-22 with Go 1.27.3 at `origin/main` a133f8cce9, from `server/` (`-run` keeps other tests out of
it; a package with any failing test is never cached):

```sh
go test -run '^TestScriptOrStreamGoesByTheBytes$' ./internal/proto/           # ok 0.101s
cp ../spec/fixtures/file-types/typescript.ts ../spec/fixtures/file-types/segment.ts
go test -run '^TestScriptOrStreamGoesByTheBytes$' ./internal/proto/           # ok (cached)
go test -count=1 -run '^TestScriptOrStreamGoesByTheBytes$' ./internal/proto/  # FAIL: segment fixture is 1018 bytes, not whole packets
git checkout -- ../spec/fixtures/file-types/segment.ts
```

Inside the module the guards go stale the same way: after `go test -run '^TestContractsArePure$' ./internal/archguard/`
passed, a new one-line package under `server/internal/` whose name ends in `wire` (which makes it a contract package
the guard's list must name) still got `ok (cached)`, while `-count=1` failed with "… looks like a contract package but
testdata/contracts.txt does not list it".

What a hit would save, measured the same day with the build already cached (110 s to warm it on a loaded machine): the
guard packages check-fast runs on every server change took 12 s uncached and 1 s cached, and its guard tests 10 to
14 s uncached. Only packages the change did not reach can hit at all: the edited package and every package that imports
it get a new test binary and run again. Caching also changes the run itself: `go test` passes `-test.testlogfile` only
when the result may be cached, and the Office generator tests (now in `server/extensions/office`) failed only in that mode, because a test that lowered the file size
limit also cut off that log (#8962, fixed by #8968).

- Keep `-count=1` in every command whose result is reported as verification, and in any new entry point. A plain
  `go test` while editing is fine, but its `ok (cached)` says nothing about the change.
- A test cannot tell Go's cache about a file outside `server/` or about what a child process read, so a reader of
  `spec/`, `schema/`, `sdk/go/`, `docs/` or client sources stays correct only while it runs uncached.

## A package `FAIL` with no `--- FAIL` line: a hung test hid the rest (2026-12-08, #25875, #26215)

- To show that #25875 added no failure, the lane ran `go test -count=1 -v ./internal/assistant` at `main` and with the
  patch and compared the `--- FAIL` lines. Both sides read `FAIL` for the package with no failing test named, so "only
  with the patch" was empty. The cause was one hung test. `testkit.LimitEachTest` panicked after its five minutes and
  ended the binary on both sides, and every test after it in file order never ran and left no line. All of `task_*`
  and `todo_*` were among them, the very tests the PR changed. The hung test passed alone in 0.01 s: it hung only after
  the tests before it, through a mutex its own fixture held.
- Raising the binary's `-timeout` is not the fix either. The whole `internal/assistant` package took longer than 20
  minutes on the test machine, so `-timeout 20m` ended in a panic too, and the side that ran fewer tests looked cleaner.
- Run the comparison through `scripts/test/go_test_partitioned.py`. It splits the package and, after a timeout panic,
  reruns in a fresh process the tests that left no result (#26124). Before reading "only with the patch", check that
  both sides finished the same tests: compare the names of every `--- PASS/FAIL/SKIP` on each side, look for any
  `panic:`, and count a test the PR renamed by its old and new names. A test that fails only with the patch and is
  already known to be flaky counts as unrelated only when its failure rate, run alone many times on each side, matches.

## A package-level name in a test file hides a removed one from `go vet` and `go test` (2026-12-10, #28466, #28537)

#28466 turned the hub's `const devicesOwner` into the method `(*Hub).devicesOwner()` and kept the old name for its tests
as a package-level `const devicesOwner` in `devices_link_test.go`. Eight references in non-test files still used the
constant. `go vet` and `go test` compile a package together with its test files, so they resolved it and passed;
`go build ./...`, which compiles the non-test files alone, failed with `undefined: devicesOwner`, and `main` did not
build until #28537. When a rename keeps the old name in a test file, run `go build ./...` too, or give the test's name
a spelling the non-test code cannot use by accident (`testDevicesOwner`).

## A capability test over a shared fake breaks when the fake gains the method (2026-12-09, #27100)

Code that offers a feature only on a store with an optional method (`b.h.Store().(revisionedSettings)`) is tested
with a store that lacks it. `TestSavedAgentSearchStoreFailuresKeepData` used the root `memStore` as that store; #27013
gave `platformtest.MemStore`, which `memStore` embeds, a `CompareSetting` for its own tests, and the saved-search book
then (correctly) served the "store without revision support". Hide a method from a type assertion by wrapping the
value in a struct that embeds only the interface (`struct{ Store }{&memStore{}}`), not by relying on what a shared
fake happens to lack.

## A test type that embeds the database or the Service costs every compile of its package (2026-12-06, #24085)

A struct that embeds a type gets a compiler-written wrapper for each method it promotes, for the struct and for its
pointer, and its package compiles every one, used or not. A store fake `struct{ *db.DB }` that replaces one method adds
about 1,900 functions; a fixture that embeds the assistant's `*Service` adds about 13,000. In the assistant root
package's test archive they were 176,516 of its 282,274 functions. Measured there with no build cache for the package,
each such store fake costs about 0.16 s and 50 MB of its test compile, and the two inbox fixtures that embedded
`*Service` cost 2.8 s and 1.3 GiB.

- A fake holds what it replaces methods of in a named field (`DB *db.DB`) and declares only those methods.
  `platformtest.OverrideDB(base, fake)` (`OverrideRepos` for a `*repositorystore.Store`) makes it a store: one type,
  compiled in `platformtest`, embeds the database and forwards each method it declares to the fake when the fake has
  it. It panics on a fake method it would not forward; add the forwarding method in
  `server/internal/assistant/platform/platformtest/override.go`.
- A fixture or adapter holds the Service in a field (`Service *Service`, or `s` as the components' Host adapters do,
  #23973) instead of embedding it.
- `go tool nm` on the package's test archive counts the wrappers by type: a type with thousands of text symbols is one.

## Extracting trusted guards from a blobless checkout

`git archive <base> scripts/ci` can prefetch the entire repository before applying the path filter. Archive the subtree
object instead (`git archive --prefix=scripts/ci/ <base>:scripts/ci`). On a depth-two PR checkout this kept the pack at
2.2 MiB instead of 186 MiB. Check `git count-objects -vH` on a fresh clone: a warm rerun hides the fetch.

The fetch filter and the checkout patterns have different jobs. `blob:none` defers downloading file contents, but
cone mode also checks out files in each parent directory, including the repository root. Core UI Governance uses
the non-cone pattern `/scripts/ci/` so an unrelated root file stays unfetched even after the guard runs.

## Running the hosted CI lanes on a Mac (2026-11-09)

The `scripts/ci/` lanes are written for the hosted runners; on a Mac developer machine:

- `scripts/ci/server.sh` (all / `node`) first runs "Browser runner resources" (`google-chrome --version`, `free -m`, `df -h /dev/shm`), a Linux runner diagnostic that exits 127 on macOS before any node test. Run `server.sh build`, `managers` and `other`, and the node shard's own step (`scripts/ci/server-shards.py node --database-file …` against the same Postgres 18 fixture); every Go test still runs.
- `server/internal/extension/denohost` needs `bun` on PATH at the version `.github/workflows/server-test.yml` pins (1.4.2); without it `TestTrustedAdapterMatchesOfficialSDK` fails with "Bun is required", and with another version the committed `adapter.mjs` looks stale. A pinned copy outside the global environment works: `npm install --prefix <dir> bun@1.4.2`.
- `scripts/ci/scripts.sh` expects Python 3.11 or later with `scripts/ci/requirements.txt` (PyYAML, Pillow, jsonschema, tzdata) and `actionlint` (CI: `go install github.com/rhysd/actionlint/cmd/actionlint@v1.7.12`). Xcode's `/usr/bin/python3` (3.9, no PyYAML) fails about twenty suites for reasons unrelated to the change; use a venv first on PATH.
- `scripts/ci/apple.sh` refuses anything but Xcode 26.0.x (`DEVELOPER_DIR` defaults to `/Applications/Xcode_26.0.1.app`) and creates its own stock 26.0 simulator. On a Mac with only a newer Xcode, run a copy kept outside the repository that changes only those two things (drops the version check, picks the simulator runtime matching the selected Xcode's SDK) and sources the worktree's `common.sh`; every other step runs as written. Say in the PR which Xcode ran it.
- The wire-types ratchet (`scripts/ci/wire_types_ratchet.py`) used to spawn `go test -count=1 -run ^TestEmit$ ./internal/archguard/wirecount/` from inside the Python comparison. Every local `merge-pr.sh` run (`merge_wire_types.py` counts the merge result and the base), every direct ratchet or `--update` run and every Python suite run on a Mac with Go on `PATH` therefore compiled the counter and rewrote the shared `go-build` cache (a cold rebuild is about 100 MiB for this package; after a cache cleanup the regeneration was visible several times a day). The Go counter already emitted its JSON document to `WIRE_COUNTS_OUT`; #23480 added the matching Python backend: `--counts-file` or `WIRE_COUNTS_FILE` reads that document and runs the identical comparison with no Go process. The Go backend stays the default for `guards.sh`, the scripts lane and the merge gate, so CI strictness is unchanged; a machine that must not compile Go produces the artifact on a Go-capable gate runner and points the ratchet at it. The Go-backed `CounterTests`/`MergeGateTests` still enable themselves when `go` is on `PATH`; on a Mac, check the no-Go path with `scripts/test/test_wire_ratchet_backend.py` and the `RatchetTests` under a `PATH` that has no Go.

## "The module never becomes ready" in a switch test: read the extension host's log first (2026-12-28, #45504)

A module view with an empty `loaded` and `restart_required: true` looks like one product bug. Here it was three fixture
faults, and the host's log named two of them at once, but the fixtures passed no `Logf`.

- `restart_required` compares the saved choices with those the service started with. Give the service (`ModulesOff`) and
  the extension host (`Modules`) the same startup choices, as `assistant/main.go` does.
- A test market signs with a throwaway key, so its packages are not trusted and get a sandbox. Without bubblewrap they
  never start. Save `on: {<id>: false}` in `extension_sandbox`, but not `seeded`: that reads as an older installation
  and keeps upgrade-only modules on.
- Do not stand a market binary in for a compiled built-in with `BuiltinExecutable`. The version check refuses it when
  the two versions differ, and every other built-in gets the wrong program too. Install the package instead.
- An opt-in module is turned on by naming it in `enabled`. Leaving it out of `disabled` keeps it off.

## Test database setup (2026-11-10, #2786)

- To prove a batch settings write rolls back after its first update (#29754), advance a sequence from the first
  row's trigger and raise an error from the second row's trigger. A sequence advance survives the rollback, so the
  test can confirm execution reached the first update while both rows and their revisions stayed intact. A competing
  update can advance the database row revision while leaving the JSON revision untouched. Exercise both counters.
- `TRUNCATE` gives every table it names new files, whether it had a row or not, so clearing two dozen mostly empty tables before each test cost more than many of the tests. Check the tables the cascade reaches in one statement and truncate only those with a row (`db.truncateNonEmpty`). Don't replace it with `DELETE`: it does not cascade, and `devices` has a `BEFORE DELETE` trigger (`devices_guarded_delete`, hub 0435) that refuses an unguarded delete with "push retirement requires a guarded writer".
- A database copied with `CREATE DATABASE ... TEMPLATE` keeps none of its template's `ALTER DATABASE ... SET` settings: set `synchronous_commit` on every copy (`dbtest.create`). Nothing may be connected to the template; Postgres waits up to 5 s on its own for backends that are closing, so no sleep after `Close` is needed. Use `STRATEGY wal_log`: `file_copy` checkpoints the whole server twice.
- Since Postgres 15, every `DROP DATABASE` forces a checkpoint of the whole server, which writes whatever other tests left dirty. On a loaded machine, one drop took 0.07-3.8 s. Count that before giving more tests a database of their own.
- pgx cancels a statement whose context ends: it sends Postgres a cancel request over a new connection, then closes the old one. A cleanup that must return by a deadline should stop waiting there, not cancel. A cancelled `DROP DATABASE` that was waiting on a checkpoint is lost, while Postgres finishes a statement whose client has gone (`client_connection_check_interval` 0). Until #20956, 9 of 11 run databases a hub deploy left behind were drops cancelled at the 30 s deadline (`dbtest.dropAll`).
- In a run under `dbtest.Main`, `dbtest.Return` closes the test's sessions and renames the database before it returns, and checks and empties it after, while the next tests run (#26136). `Copy` waits for a check under way of the same template rather than hand out a database not yet checked, and `Main` waits for the checks before the run's `done` drops the databases. A test followed by tests with no database of their own no longer waits the check (about 0.1 s) in its cleanup; tests of one template back to back gain nothing, because the next `Copy` waits for it. A database refused then is reported only in `Main`'s `-v` summary, after the test ended: a fixture passes `dbtest.ForTest(ctx, t.Name())` to `Return` so that the summary names the test.

## An edit a watcher must see once is written whole (2026-11-13, #2174)

- `TestFsWatchGitStatusChanges` failed its final quiet check under the deploy's test load: one more Git `fs.changed`.
  The watcher was right. `os.WriteFile` truncates and then writes, and a look in between sees an empty file, a real
  change of its own; the finished write is a second one. A trace of every Git look (the status text, each listed
  file's size and time) showed `a.txt` at size 0 in every failing run. The window is well under a millisecond, so
  about 400 runs at the test's own intervals never hit it, with CPU burners or fsync writers alongside too. With the
  watcher looking continuously, plain writes failed 8 of 200 runs and whole writes none.
- Write such an edit beside the watched place and rename it in (`writeWhole` in
  `server/internal/node/fswatch_test.go`), staged outside a watched Git repository: a staged file inside it is an
  untracked change. Keep the quiet check; don't lengthen waits or debounce the watcher to hide a state that is real.
- To catch a narrow window, shorten the watcher's interval in a scratch copy and print the trace only on failure,
  rather than loading the machine and waiting.

## "TempDir RemoveAll cleanup: directory not empty" after an assistant test (2026-11-12, #5510)

- A test passed and then failed its own cleanup: something wrote into its `t.TempDir()` after the test returned. In
  `internal/assistant` the writer was the service's debounced timers (`directionsSoon`, `directionTreeSoon`,
  `meetingLiveChanged`, an attending look): they fire up to a second later, call `kbGet`, and that opened the
  knowledge base again after the test's cleanup had closed it, putting back `.lock`, `chats/`, `people/` and the rest.
  The same happened to a stopping manager (a late timer took the data directory's lock back), so it was a code bug:
  `kbEnd` closes for good, and test fixtures register `t.Cleanup(s.kbEnd)`, not `kbClose` (which stays reopenable,
  for the disconnected case and restart tests). A timer that already holds the engine still writes: the meeting
  fixture runs the attending feed on real timers, so its cleanup waits for the looks already running and lets none
  start after (`trackAttendFeed` in `server/internal/assistant/recording_fixture_test.go`).
- It shows only under load (one in four shuffled package runs on a busy Mac; six processes of `-run '^TestMeeting'
  -count=20 -cpu=1` reproduce it every time). To find such a writer, give the fixture a directory whose cleanup, when
  `os.RemoveAll` fails, lists what is left (with modification times against the cleanup's start) and dumps every
  goroutine with `runtime.Stack(buf, true)`: the stack that calls `MkdirAll` or opens the lock names the timer.

## Green here, red on the hub: judge server tests on the hub machine (2026-11-12, #5182, #5188)

- A test that needs Postgres skips without `PERSONA_TEST_DATABASE_URL`, and a plain `go test` prints `ok` for its package. #5031 changed what `task_plan` answers and checked `internal/hub` without a database, so `TestSupervisedTaskOverTheBus`, which drives that answer end to end, never ran and went red on `main` (#5182). Before a change that touches what a database test covers, run its package with `scripts/test/test-server.sh <package>`, or `go test -v` and check for `SKIP` lines.
- Allocation budgets are set from numbers measured on the hub machine (linux/amd64). The same tests read about 2 KB lower on an arm64 Mac, so #5150 passed `TestReindexOneRevAllocation` and `TestIndexWholeListAllocation` there and failed them on the hub (#5188). Judge a budget only from a `test-server.sh` run. To find where a regression comes from, compare `allocated(...)` in a probe at both commits; the Mac shows the same difference, so a `pprof -sample_index=alloc_space` profile of the measured call can be taken there.
- A test that re-executes its own binary as a fake child and parks that child in `select {}` behaves differently by OS. On Linux, once nothing else in the child is live (no timer, no network waiter), the runtime ends it with `fatal error: all goroutines are asleep - deadlock!`, about 70 ms after it starts; on macOS it stays parked until killed. `TestModelRunAgyWarmWriteBlockedNoDeadlock` meant its fake agy to stall a write, passed on the Mac and failed every run on the hub, where the node rightly reported a dead worker instead (#17725). Park such a child on something the runtime never calls a deadlock, such as `signal.Notify` for the signal its parent's teardown sends (#17740). To check a Linux-only red quickly, cross-compile the test binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c`) and run it on the hub machine with `-test.count`.

## Settle task outcomes and query review history by ref in Postgres tests (#13231)

- Accepting a task review starts `goRecordTaskOutcome`, which asynchronously writes a `DecisionOutcome` receipt. Call `s.tasks.outcomeRuns.Wait()` before inspecting the task's decisions, then keep rejecting every non-outcome row; neither deleting the assertion nor treating that receipt as an owner click tests supersession. Cancelling a review does not start this writer.
- `DB.Feed` returns a bounded, oldest-first conversation page. In a shared Postgres shard, older rows can fill all 500 entries and push the review written by the current test out of that page. For a to-do's review audit, query `FeedByRef` with `feedReview` and retain the conversation and `superseded_reason` assertions; increasing the page size only moves the intermittent failure.

## Retirement tests must pass the first-sight floor (2026-11-18, #6819, #10311)

When merging the finished-task pass's resume history with owner-activity protection, keep one `doneSeen` across passes.
Tests that age a task to exercise the stop RPC must also seed that completion's earlier running observation; otherwise
the first-sight floor skips the RPC and can hide a broken activity or post-stop guard. Keep the first-sight and resume
regressions too, rather than shortening the production inactivity window to make the older tests reach their barrier.

When an upstream result accessor is renamed, keep refused-review assertions on the same stored result
(`resultOfTodo(id)`). Dropping the no-result assertion would hide review effects published before a refused commit.

## "Not listed" holds for a transcript the list never shows (2026-11-12, #5054)

The node's list leaves out offline Claude transcripts under 2 KB (a hook probe's, `scanOffline`), and the fixtures of
the launcher switch tests (`finishedTurn`) are about 400 bytes. A test that a session is left out of the list once it is
no longer running passes with such a transcript whatever the code does: the engine switch's "the old session is not
listed" did, and its title check (the row takes the old session's title, read off that session's row) failed until the
transcript was long enough to be listed (`longTurn`). Before asserting a row is absent, assert it is there in the same
setup.

## A throwaway hub started from an Agent's terminal uses the real state directory (#10096)

An Agent that Persona started inherits `PERSONA_HOME`, and `identity.DataDir` takes it before `HOME`: a throwaway
`personad hub run` with only `HOME=<tmp>` reads and writes the machine's real `~/.persona/hub.json` (a first run writes a
default one), and `personad hub setup` then creates the shared `persona-postgres` container and writes its address into
that file. Set `PERSONA_HOME=<tmp>/.persona` (and `HOME`), give the throwaway `hub.json` its own `database_url` and
`listen` instead of running `hub setup`, and list the real state directory and `docker ps -a` afterwards. If it happened,
remove only what the run created (check creation times first), never a file that was there before.

## A simulator that ran against the mock hub uploads its recordings to the next hub it pairs with (2026-11-17, #9417)

Recordings a UI test makes against the mock hub stay in the simulator's library, and the app syncs whatever the hub it
is paired with doesn't have. Pairing the same simulator with a real hub afterwards (an end-to-end check) uploaded two
test meetings there, which then sat in the owner's meeting list. Before pairing a simulator with a real hub, erase it,
use another one, or move the earlier recordings out of the app's `Library/Application Support/Recordings/` while the
app isn't running.

## A made-up recording under a fixed id must never reach the hub, its delete included (2026-11-19, #10589)

The replayed meeting (#9417) used one fixed id and was kept from uploading, but its Delete still queued
`DELETE /api/v1/recordings/<that id>`. The hub answered `{"deleted": false}` and kept a tombstone for the id anyway; from
then on every replay's entry was deleted by reconciliation while it played. Guarding the obvious calls (upload, the
live read) is not enough for such an id: keep it out at the client (`ReplayedMeeting`: `APIClient` refuses any path or
query naming it), make its delete local, and have reconciliation ignore the hub's word on it, since an older app may
already have left the tombstone.

## The mock hub does not enforce device roles (2026-11-12, #4869)

`scripts/mock/mock_hub.py` answers every request whatever the credential, so a watch feature checked only in a simulator against it can be refused on a real hub. The watch's Milk Frog shipped that way: its art requests got 403 from `allowed()` (the watch's `answer` token reads only `answerReads`), and the frog never appeared on a real watch. A new request from the watch (or any `answer`, `link` or extension credential) needs its path in the hub's allowlist, a case in `TestAnswerRoleOnlyWhatTheWatchDoes`, and one end-to-end call with a real token through `h.routes()` (`TestDeviceTokens`).

## One machine can't show what a phone's network change does (2026-11-16, #8709)

The live screen's route acceptance (#6398) ran the simulator on the same Mac as the node, so the hub relay and the direct route never shared a network the test could take away. On a real iPhone they do: both leave over Wi-Fi. Turning Wi-Fi off took the relays down with the direct route, their sockets said nothing, and the session sat on dead relays until the user opened the screen again.

- Before calling a fallback done, ask what else leaves on the interface that fails. A path you fall back to can fail in the same event.
- A transport that is a fallback needs its own silence rule. "The socket will throw" is not enough on a vanished interface.
- With no screenshots, the timeline comes from the node's `screenlink:` lines in the hub journal, the hub's per-minute `traffic` lines (start, `elapsed_ms`) and the Mac's `log show` for `screensharingd` (each new sign-in is a new session, not a rejoin).

## A client's wire fixture comes from the hub's real answer (2026-11-15, #8310)

The iPhone's Add to To-Dos decoded `todos[].item` as `{"id": …}` while the hub sent the bare row id, so every tap made the to-do, filed the row and then showed "The data couldn't be read because it isn't in the correct format" (`DecodingError.typeMismatch`). The app's unit test and `scripts/mock/mock_hub.py` were both written from the client's guess, so everything passed until a real hub answered. When a client starts reading a new answer, take its fixture from the hub's own handler output (a Go test's response body) or the protocol table, and pin the shape on the hub side with a test that decodes it the way the shipped client does (`TestInboxTodoReplyItemIsAnObject`). A decoding error on a 200 means the shapes disagree: fix the hub first so installed apps work again, then make the client accept both.

A new `schema/wire` definition's name must be new in every language the schema generates or guards, Go included: `scripts/test/test_wire_schema.py`'s hand-copy guard reads every tracked file, so a hand-written type of the same name anywhere (`assistant.InboxHandoff`, `prompts.InboxHandoffTarget`) fails it, one hit at a time (2026-12-01, #19151). List every hit with its `hand_copies` before choosing the names.

Run `scripts/ci/wire_types_ratchet.py` alongside the generator and fixture checks for new Go wire fields (#29753).
The model reset fixture passed with `true`, `false` and `null` while the merge gate rejected the generated `*bool`.
Reference a named `x-tristate` boolean from the nullable field to keep the closed Go type and the same JSON values.

## Live-only Go tests need their own compile pass (2026-11-11, #4654)

Ordinary `go test` and CI do not include `//go:build herdrlive`, so a node helper signature change can leave live-only callers uncompilable while every default test stays green. After changing such a signature, compile the whole node test package with `go test -c -tags herdrlive -o /tmp/node-live.test ./internal/node`; `-run` selects which test executes but does not reduce which source files must compile. Run the live tests themselves only on demand in an isolated herdr session, never against the working one.

## Dead-code reports depend on the selected build (2026-11-07, #5856)

- `deadcode -test ./...` only analyzes the selected platform and build tags. A default Linux run reports `sysmon.ptr`, the Windows tray notification helpers and `DevelopmentLimits.valid` as unreachable, but macOS, Windows and the `persona_dev_resources` build respectively call them.
- Before deleting a reported function, use repository-wide `git grep` to check callers, tests, scripts, docs and string-based references, including files excluded from the current build. Keep candidates whose reachability is uncertain; a clean build on one platform cannot establish that they are unused everywhere.

## Keep service proxy routing out of server fixtures (2026-11-08, #1175)

- Server test children must not inherit service proxy routing (#1175). An ambient HTTPS proxy redirected a local Git clone and synthetic voice DNS fixtures, and remained visible outside an extension sandbox. A local rejecting proxy reproduced all four failures; isolating only the test child's upper/lowercase HTTP, HTTPS, ALL and NO proxy variables made the unchanged fixtures pass. `server_test_env.clean_environment` removes that routing at launch; explicit fixture proxy setup still works. Preserve the parent's route for toolchain resolution, dependency preparation and publishing, rather than changing production proxy settings or increasing test deadlines.

## Keep the Manager's cutover declaration in the package manifest (#21005)

The Hub's local package index records the verified program identities and hashes. It omits the release's
`hub_preflight` declaration. A standalone Manager that reads that index can stage the new executable without
learning its predecessor generation, then fail its database compatibility check. The
[isolated cutover drill](../operations/testing.md#controlled-upgrade-cutover-drill) uses the immutable package
directory supported by the private release publisher. It makes the complete release manifest and the matching
program visible through that directory after the Hub confirms.

## A shell proxy sends the mock suites' loopback calls away (2026-11-18, #10465)

- With `http_proxy` (or `HTTPS_PROXY`, `ALL_PROXY`) set in the shell, about 30 suites under `scripts/mock/` run by hand failed with socket timeouts: their `urlopen` calls to the mock on `127.0.0.1` went to the proxy. CI never sees it, since `scripts/ci/python-tests.py` starts every suite with the environment `server_test_env.clean_environment` cleans. By hand, unset the proxy variables or go through `python3 scripts/ci/python-tests.py`; a new suite opens loopback URLs with `build_opener(ProxyHandler({}))` (as `scripts/mock/test_todo_view_mock.py` does) and needs neither.

## A test's premise must hold before the event it races with (#14007)

- `TestSayWaitsForTheUserToStop` (voice) ended the bound turn before the call began and then started talking. The hub
link's first event can read that finished turn before the call has heard the first frame of the user's voice, and the
answer is then rightly said at once: nobody was talking yet. It failed intermittently under load, and on
the gate. Make the premise true first and wait on something observable (here: the service got the user's audio, which
the call weighs before it sends it on), then trigger what it races with. A longer sleep only makes the race rarer.
- The same holds for stubs: install them before any setup that may already run the code under test. The agy root tests
seeded their agent (which lists the sessions, and listing scans for the pane's data directory) and only then stubbed
the clock and the scan, so the real scan recorded the real time and the earlier stubbed time never passed the rescan
limit; both failed on every run (#17724, fixed by #17739).

## `ctx, cancel := …` can write to the variable a goroutine reads (2026-12-30, #50659)

At the top level of a function `ctx, cancel := context.WithTimeout(ctx, …)` declares only `cancel` and sets the parameter
`ctx`. A goroutine started above it that uses `ctx` reads that same variable, so it may go by the shorter context. The
tests passed, since both contexts carry the same values, and no lane runs these packages under `-race`. Give the second
context a name of its own, run `go test -race` for a new goroutine, and keep a test that fails without the detector: a
context's `fmt.Sprint` names what it is derived from, and `runtime.GOMAXPROCS(1)` lets the function get to the write first
(`TestStartBotChatGoesByTheContextOfItsRequest`).

## Take a baseline after the background work already scheduled (2026-12-01, #19497, #19483, #19484)

- `TestTerminalResumeTextAnswerKeepsDecisionOpen` counts every device call after raising a decision, to prove a refused
text answer reaches no device. Raising the decision also schedules a direction tree rebuild a second later (`askChanged`
→ `directionTreeSoon`), and the rebuild lists the task machine's sessions. Alone the test ends within that second; on
the loaded deploy gate its loop took longer, the rebuild's `sessions.list` was counted, and the deploy stopped. Wait for
the work already scheduled before taking the baseline (`s.dtree.runs.Wait()`) and keep counting every call: leaving
`sessions.list` out of the count would let a real stray call through too. To name such a call, run the one test binary
pinned to a CPU shared with a few busy loops (`taskset -c 0`, `-test.cpu 1`: 11 failures in 30 runs, none in 10 alone)
with a fake that records `debug.Stack()` for each call it gets.
- A wait's condition is the same kind of baseline. A Codex join marks the thread joined before its `thread/resume` goes
out, on purpose, so a test that waited for the joined route and then read the app-server's calls sometimes found none
(#19483): wait for the effect the test reads. A deadline that holds a wall-clock delay leaves only the rest for the
work: the Lark CLI recovery's 5 s cooldown ran on the real clock inside an 8 s wait (#19484), and now reads the clock
the test world already advances.

## A moved file or block needs a test that fails when the old copy comes back (2026-11-20, #11476, #11543)

When a file is split or a block moves to another file, branches written before the move still edit the old copy. Their
merge stops on a modify/delete conflict (the old file is gone) or a content conflict (the block is gone), and the quick
resolution keeps their side, so the old copy returns beside the new one and nothing fails at once. After #11288 split the
MCP tool goldens into one file per tool, three PRs from before the split recreated the whole-list `mcp_tools.*.golden`
files, and the per-tool files went stale until the prompt size ratchets failed on main (#11476). A domain block put back
into `scripts/mock/mock_hub.py` after it moved into a module of its own would exist twice: the module's routes answer
first, and the old copy's state goes its own way.

- Ship the guard in the same PR as the move: a test that fails as soon as the old copy is back, by its file name or by
  the names the block defined, and that names the file to edit instead. `TestNoWholeListMCPToolGoldens` in
  `server/internal/hub` does it for the goldens; `MovedBlocksTests` in `scripts/mock/test_mock_domains.py` does it for
  the mock hub's domains (a new move lists its names in that file's `MOVED`).
- Leave a one-line pointer where the block was. It is what the person resolving the conflict sees on the other side of
  the markers.

## When Go on the hub is older than the repository (2026-11-03, #984)

- `test-server.sh` only says "server test environment preparation failed; tests were not started". `server_test_env.py` first runs `go env`;
  if hub Go is older than `server/go.mod` requires, it downloads a toolchain, but `go env -w` previously set `GOSUMDB=off` on that machine, preventing verification of the downloaded toolchain and failing `go env`.
  Not a database-config issue. Download the toolchain first in the repo with `GOPROXY=<go-proxy> GOSUMDB=sum.golang.google.cn go version`,
  then put `~/go/pkg/mod/golang.org/toolchain@v0.0.1-go<version>.linux-amd64/bin` in PATH and run the same command with `GOTOOLCHAIN=local`, `GOPROXY=<go-proxy>`.
- Only hub-cached dependencies build: if `proxy.golang.org` is unreachable, other packages report `[setup failed]`, making it look as though half the tests are broken.
- If hub Postgres is system-installed (no `persona-postgres` container), `db.sh` cannot create `persona_test` (its output is discarded), and role `persona` lacks CREATEDB:
  `internal/db`, `internal/db/dbtest`, `internal/hub` report `database "persona_test" does not exist`, while others pass.
  Run these three packages against temporary local `postgres:18-alpine` (`-p 127.0.0.1:<port>:5432`) with `PERSONA_TEST_DATABASE_URL`, then remove the container.

## Running iOS locally on a Mac with only macOS 15 (2026-11-04, #984)

- **Xcode 26.3 is the newest installable**: 26.4 requires macOS 26.2. `xcodes` downloads return 403 if the Apple ID has not accepted the developer agreement at developer.apple.com;
  xcodes saves Apple's "page not found" HTML as `.xip`, then extraction hits trace trap. Check with `file` first. Download `.xip` in a browser, then `xcodes install --path` is easiest.
- **Compiling iOS also requires the iOS platform** (simulator runtime, 8.4 GB), not only running simulators. `xcodebuild -downloadPlatform iOS` uses system services and only system proxies:
  when proxy software routes Apple CDN slowly, speed is about 20 KB/s; adding `*.apple.com`, `*.cdn-apple.com` to system proxy bypass (`networksetup -setproxybypassdomains`) reached 4 MB/s.
- **Persona scheme embeds the Watch app**: testing it requires watchOS platform first; even after installation, without a paired Watch simulator the runner still "timed out while preparing".
  For iOS unit tests only, temporarily generate a differently named project without `PersonaWatch` dependency (`xcodegen --spec <modified-copy> --project apple`), necessarily under `apple/` (Info.plist/xcconfig paths are project-relative), then delete afterward.
- **Unsigned apps lack the shared keychain group**: `CODE_SIGNING_ALLOWED=NO` builds fail `NotificationServiceTests`; temporary simulator signing with `CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=` passes.
- **Two existing Xcode 26.3 issues (also on master)**:
  - `FileViewerTests.pathsAreLinkedOnlyWhenThereAndAskedInOneBatch` triggers a Swift concurrency isolation assertion in `FakeHub` callbacks, crashing/restarting the test host and failing xcodebuild;
    totals stop at the crash (576, actually 766). The test struct is `@MainActor`, making the closure main-thread-only, but `FakeHub` invokes it on a background thread. `{ @Sendable req in` fixes it.
  - The shell assistant drawer (`AssistantDrawerLayout`) continuously recomputed views on the main thread, starving queued work: avatar lists never refreshed and runtime CLI answered ping once only. Reproduce and fix the default tree; changing navigation for screenshots hides the user's failure.
- **Uninstalling does not clear keychain**: simulator pairing survives reinstall, so the app launches paired directly into the new shell and the runner reports "timed out while preparing". First `xcrun simctl keychain <udid> reset`.
- **Mac app deployment target is macOS 26**: macOS 15 can build only, not run the app or `PersonaMacTests`.
- **PersonaKit's `swift test` builds on macOS 15 but its test bundle does not load** (2026-11-10, #2915): `Symbol not found: _$ss18EnumeratedSequenceVyxGSlsSlRzrlMc`,
  `EnumeratedSequence`'s `Collection` conformance, which only the macOS 26 runtime has (`DocumentText`, `Notebook` use it). To run one suite there, copy its source and test files
  into a scratch package outside the repository with `platforms: [.macOS(.v15)]`; the package itself still needs a macOS 26 run (or CI) before merging.

## Web grouping and collapse

- When aligning with iOS status groups, do not bucket raw `state` directly: idle/unknown with loops, background work, or running sub-Agents is Waiting. Read mutes from `/mutes`; match project mutes by machine/project name. Agent-specific allows override project mutes, not the Agent's own mute.
- CSS `grid-template-rows: 0fr` and opacity only hide collapsed content, not remove links from keyboard focus/accessibility. Add `inert` to sidebar collapse containers. Status dots in group headings already have equivalent text; use `aria-hidden` to avoid reading "Working" twice.
- Web screenshots wait for menu items to render, not capture on the opening frame (which may show only the shell). Store theme preference in localStorage for light/dark checks; changing only the root class reverts after reload.

## WebSocket handshake tests

- Hub tests must register and remove clients through `addTestClient` / `removeTestClient`, or hold `h.mu` when already updating related state (#2855). A hello starts `fleetClientsChanged` in a goroutine, which iterates `h.clients` under the mutex; an unlocked test write can race with it even after the hello handler returns. Reads and iterations also need the mutex when clients can connect or disconnect concurrently.
- `Connection` is a comma-separated token list, so `Contains(..., "upgrade")` is not a valid upgrade check: it also matches `notupgrade`. Iterate `Header.Values`, split/trim, and `EqualFold` whole tokens. Test case, multiple fields, and substring rejection (#692).
- Go printable rodata can concatenate independent constants, making artifact scans see short terms across boundaries (2026-11-03, #692: protocol-header token adjacent to a VirtualBox NIC prefix). Locate sanitized context and check source first; do not mistake this for actual personal-value insertion, remove sensitive terms, or add exemptions. Store brand prefixes in display case and normalize comparisons; regress unchanged NIC detection, then build/scan actual artifacts for four platforms. Header validation alone does not remove this adjacency.

- Node 22's built-in `WebSocket` may emit only `error`, not `close`, when HTTP 401 / 400 rejects a handshake, leaving `readyState: CONNECTING`.
  Rejection tests must not wait for `close` or treat arbitrary network errors as correct authentication. Make HTTP upgrade requests and assert rejection status directly (wrong/missing token 401,
  wrong/missing subprotocol 400, wrong path 404); unexpected 101 or connection errors fail. Set an overall timeout and reclaim sockets. Still verify successful handshakes with a real WebSocket.

## Script-directory migration

- 2026-11-05, #1596: Robolectric screenshot output directories are generated by test execution, absent in clean checkouts. After adding hub-version and translation screenshots, doc-path checks again treated these outputs as stale source references.
  `test_doc_paths.py` registers only exact screenshot outputs, tied to real Kotlin screenshot-test files and their default `build/…` output declarations. Missing generators or renamed defaults reject even if stale output remains locally. Do not skip entire Android docs, allow arbitrary `build/` paths, or create empty directories to pass. Ordinary repository references still require existence; screenshot generation and visual acceptance are separate.

- Moving scripts into subdirectories requires more than text replacement: check root derivation via `__file__` / `$0`, sibling Python imports, cross-directory subprocesses, Go path construction, and script transfer over SSH.
  Shared config and privacy scanning stay top-level; privacy scanning locates the root from its own repository, not the caller's cwd, which might select another checkout.
- `unittest discover -s scripts` does not discover subdirectories without package markers automatically. Discover `test/`, `release/`, `deploy/`, and `mock/` separately and check counts.
  Compatibility shell entry points only `exec` forward. Test paths with spaces, empty arguments, stdin, environment, and nonzero exits; do not actually publish or restart services to verify forwarding.
- After adding old/new environment-variable aliases, subprocess fixtures clear both before injecting config. Overriding only `PERSONA_CONFIG` inherits higher-priority `PERSONA_CONFIG`,
  accidentally reading release configuration. Cross-directory import regressions cover new variables, legacy fallback, and new-variable precedence on conflict; all paths target synthetic fixtures, never change production precedence for tests.
- Server-test launchers restore the service root only to prepare databases. Before Go, clear all `PERSONA_*` / `PERSONA_*` runtime variables and explicitly inject only both variable sets for the same dedicated test DB,
  with independent temporary `HOME` / `TMPDIR` and cleared Agent / XDG external-config roots. Preserve build caches/toolchains separately, preventing tests without fixtures from reading real defaults.
  `server_test_env.py` parses URLs to confirm `persona` → `persona_test`; custom DB names, identical targets, or parse failures fail closed, never assume isolation from string replacement.
  URL paths are not necessarily the driver's final database: pgx query `dbname` / `database` (including encoded keys) overrides them. The test launcher permits only explicit TLS/connection parameters, rejects unknown/duplicate keys, service/credential-file options, and invalid queries; clears all `PG*` environment; explicitly disables implicit password/TLS files in OS user directories. Anonymous `pgconn.ParseConfig` regressions check actual `Database` exactly, without connecting; do not infer past real configurations were affected.
  Validate the launcher itself with fake resolver / SSH / Go, not just cleanup functions. Production-root inheritance on 2026-11-03 opened the real DB and started sources/knowledge cleanup before the test hub failed to listen,
  deleting at least 14 old single-post JSON files. Healthy status, occupied ports, or eventual test failure do not prove no data changes. Preserve protected original logs, investigate read-only, never automatically restore/delete production data.

## Inferring UI state from pixels

- The new shell's visible page was inferred from the screenshot color of the "All" filter (`ShellPixels`). Moving filters into the list, collapsing search by default, and changing filter rendering in BeautifulUI
  changed those pixels; tests failed, appearing to indicate app bugs, but some detection was wrong (2026-11-01). Read state if possible: add a 1pt DEBUG accessibility element
  (formerly `shell-pager-probe`, now `probe.shell`: visible page + selected tab), and read its value. Both must agree, also catching TestFlight 70's
  "selection says Agents, content shows assistant".
- Before analyzing failed UI tests, identify the failing step and actual app state at that moment (screenshots/tree via `xcresulttool export attachments`, or temporary probes + NSLog,
  timing via `simctl spawn … log show`). Only then decide stale test versus app regression: of six failures here, one was stale (intentional default-collapsed search),
  the other five reflected two real app bugs.

- Do not use `element.tap()` on controls duplicated on both pages, such as segmented switches. Accessibility can return the hidden copy, so the tap does not target where a finger would,
  letting tests pass while user taps do nothing (2026-11-02). Use coordinates (`ShellFinger`: read position once on launch, then tap coordinates), and assert probes afterward.
  Include recent events (`ShellTrace`, `trace` in `probe.shell`, each timestamped) so failures directly show whether tap arrived, routing ran, and time was spent; much faster than screenshots.
- Do not poll probes with queries that count every match: `app.probe(area, …)` first does `matching(identifier:).count`, then reads values, asking the app for a full accessibility tree each time.
  `ShellStatusRowTests` polled `probe.shell` every 0.1 seconds for status-row opening. At the placeholder moment, navigation collapsed the Agents search field (#413 behavior),
  failing two or three of the three status cases. Changing only to `["probe.shell"].firstMatch.value` made all pass (#499, 2026-11-03). Moving the probe or removing `@State` did not help.
  Read unique probes (`probe.shell`) with `firstMatch`; use `probe(_:as:page:)` only for page-duplicated probes requiring `page` selection, and avoid high-frequency polling during animations.
- `.screenProbe(area, value)` evaluates `value` in body even without `-probes`; every state read becomes a redraw dependency (RootView `connection`
  redrew the whole root on every connection change, DEBUG only). For values reading other state, use `ScreenProbe.enabled ? Value(…) : Value()`.
  Reading XCUI element `label` / `frame` can also coincide with disappearance (expired toast, collapsed search) and fail immediately. Use `try? e.snapshot()` for transient elements (2026-11-02).

- A mock-hub pairing (`-pairURL`) left in simulator keychain overrides `-demo.on YES`: `Keychain.serverConfig` takes priority over demo mode, so the app keeps connecting to a stopped
  mock, shows "Connecting…", a gray offline avatar, and a cached list (2026-11-02, appearing like broken demo mode). Before UI tests/screenshots,
  run `xcrun simctl keychain <udid> reset`.
  Within one xcodebuild, an earlier mock-paired test makes later `-demo.on YES` tests use mock data too. If mock is down (2026-11-03, old launch paths broke after moving into `scripts/mock/`),
  they all show "Connecting…", a 32pt status row, and untappable back. More pending cards after #622 fill an Agents screen, hiding Agent rows and pushing chat headers away;
  master shell tests failed too. `launchPersona()` now automatically adds `-openWelcome YES` for `-demo.on YES` without `-pairURL` (clearing pairing and cached list), so demo mode is truly demo mode.
  Test scripts also verify listening ports with `lsof` after starting mock and fail immediately if absent.

## New UI tests

- An intentional UI removal also changes dependent integration assertions. After the meeting header became hidden,
  the photo test still expected a `joined` row and stopped before checking image credentials and deletion. Compare an
  untouched upstream snapshot, keep the intended rendering and all photo checks, and correct the stale expected rows;
  do not restore removed UI or loosen timeouts to make the integration test pass.

- File-preview mock has two entry points (2026-11-03, #796): `MOCK_TREE` for the tree, `FILES` for full text/pagination. Update both for new Markdown fixtures, or names/sizes show new content but opening still loads the old long text and tests cannot find new links.
- `socket.create_connection(timeout=3)` leaves the timeout on the returned socket too. Forwarding mocks must call `settimeout(None)` after connection, letting WebSocket disconnection end the stream. If the simulator pauses over 3 seconds before WebView creation / HTTP requests, the old mock closes TCP while waiting for responses, leaving a correctly opened drawer white. Do not loosen page-load assertions because of it.

- DEBUG launch actions (send a message, open a page) must not run on every `onAppear` (2026-11-02). With `-openSession`, the chat page appeared, disappeared, and appeared again three times in 0.2 seconds,
  so `-openSendMessage` wrote three messages with new IDs. `ConnectionTests` saw three hub receipts, resembling reconnect-resend bugs. Side-effecting launch triggers run once per launch (`ChatView.debugSent`).
  Detect real duplication via `client_msg_id` in mock `/mock/sent`: retries share an ID and both server/mock deduplicate it.
- New test files require `xcodegen` first; otherwise `-only-testing:` selects nothing but xcodebuild still prints `** TEST SUCCEEDED **` (`Executed 0 tests`).
  Grep `Executed N tests` and require nonzero N (2026-11-01, first "passing" port-forwarding UI run executed none).
- Pending-bubble UI tests need an idle session: since #6220, a message written while the Agent works is drawn in the queue strip
  in sending, waiting and failed states; only an idle send stays a chat bubble (`PendingBubbleMenuTests`, `QueuePlacement`).
- Mock resets between sorting cases also restore `updated_at` and `last_text`, or prior live pushes change later ordering.
  Capture original activity snapshots after all scenario fixtures are customized, preventing reset from overwriting intentional data. Read-and-return cases need fixtures with actual replies, not just list metadata with empty history.
- **Build UI-test apps with simulator signing, without `CODE_SIGNING_ALLOWED=NO`** (2026-11-05, #1929). Unsigned executables lack `__TEXT,__entitlements`
  (`keychain-access-groups`, `application-identifier`), so keychain reads always fail and `HubStore.read()` returns `.unreadable`. `AppModel.init` treats pairing as unknown,
  `isPaired` is false, neither `restoreSnapshot()` nor `restoreOutbox()` runs, and `retryRegistry()` after `protectedDataDidBecomeAvailable` still fails.
  `ConnectionTests.testWaitingMessageAfterRelaunch` then fails consistently (no "Send automatically when connected" after reopen, zero hub receipts), while the `waiting` message remains in `Library/Caches/state/outbox.json`,
  looking like an outbox-restoration bug and costing multiple people half a day. Default simulator signing (`sim.sh`, or `xcodebuild build-for-testing` without signing overrides)
  passed on both iOS 27.2 and 26.0. If pairing, outbox, and chat lists all fail to restore, check build mode first: no output from `otool -l <App>/<executable> | grep __entitlements` means unsigned.
- In zsh, `for v in "dark shell" …; do set -- $v` does not split on spaces (no default word splitting); `$1` is the whole string and `$2` empty, breaking appearance/layout arguments
  while tests stay green. Run such loops in `bash -c '…'`.
- When new clients move model selection to a separate API, legacy-feature save requests omit model fields to avoid stale drafts overwriting selections. But old-hub PUT may interpret omission as clearing, so first verify unified-config capability and retain original fields for old hubs. FakeHub tests cover both protocols, not only the new endpoint.
- Matching SDK/simulator entries do not prove Xcode can build: platform installation or runtime-version mismatch makes schemes unavailable and actool report no compatible runtime. Independent temporary projects and separately built dependencies can type-check Swift, but bypassing resource compilation is not a normal app build or screenshot acceptance. Never alter official projects to hide environment failures.
- **Check Xcode, SDK, and simulator runtime separately**. Xcode can use compatible older runtimes; runtime device restrictions are not Xcode or real-device restrictions.
  `supportedDeviceTypes` in `xcrun simctl list runtimes -j` gives actual supported devices. Runtime `Contents/Resources/profile.plist`
  `restrictedToDeviceTypes` may restrict devices; check against configured `productClass`, not guessed OS versions. Check support before choosing another combination after creation failure.
- **Same-version runtime installed, but Xcode says OS missing**. If `simctl list runtimes` is available and devices can be created, inspect
  SDK → runtime-build mapping with `xcrun simctl runtime match list`. The SDK's default expected build may not be in installed images.
  Set a same-OS-version runtime with `xcrun simctl runtime match set <SDK canonical name> <installed-runtime-build>`,
  then verify the dedicated device is selectable with `xcodebuild -showdestinations`. Restore automatic selection with the same command's `--default`; do not edit system plists to fake installation.
- **Runtime available, but creation says `runtime path not found`**. Check `simctl runtime list -j` and actual runtime paths before deleting images or editing system plists.
  Export a cached image with `xcodebuild -downloadPlatform iOS -buildVersion <OS-version> -architectureVariant arm64 -exportPath <new-empty-directory>`,
  then register again with `xcodebuild -importPlatform <exported-.exportedBundle>`. One investigation saw cached/export-complete messages but exit 70;
  this is not success. Inspect exports and require import exit 0. Reimport allowed the previously unavailable device to create, boot, and run the app.
  Complete acceptance: create independent device → boot / bootstatus → install app → launch → screenshot. For tests, also confirm Xcode launches the test host.
  Swift Testing can print XCTest `Executed 0 tests` before actually running Swift tests; use final `Test run with N tests ... passed`, not the earlier line as proof of zero execution.
- **`LabeledContent` inside `List` is one accessibility element** (2026-11-02). Label and value combine into one label ("Login, gh login from MacBook"),
  so `app.staticTexts["来自 MacBook 的 gh 登录"]` ("gh login from MacBook") cannot find it, failing despite visible screenshot text. To find by value, use
  `descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", value))`. Standalone `Text` (account/status) on the same page remains staticText.
- **On smaller iPhones, list rows can sit under the floating tab bar** (2026-11-02, #488). `row.swipeLeft()` starts at the row center,
  which can land on Liquid Glass's tab bar and drag its selection to leftmost Persona. Tests only see "can't reveal Close", though the row is still
  `exists` / `hittable`. One test passed on iPhone 18 Pro Max and failed 100% on iPhone 18 Pro, initially blamed on #382 (pre-#382 commits also fail on Pro).
  Before row swipes/taps, use `app.bringAboveTabBar(row)` (`PersonaUITests/AgentsSearch.swift`). Compare simulator models first for lane-only UI failures.
- **With the keyboard up, `app.collectionViews.firstMatch` is not the list** (2026-11-05, #2189). The 44pt candidate/input accessory strip is itself a collection view,
  ordered before the list, outside `app.keyboards` frame (SE keyboard starts at 451, strip is 407–451). `swipeUp` there leaves the list still,
  looking like pinned filters and once described as "keyboard blocks element swipes". Find the list by its elements (`collectionViews.containing(.button, identifier:)`).
- **A swipe on a system menu that does not scroll chooses the item under the finger** (2026-11-23, #13396). `AgentMenuParityUITests`
  read the Agent menu with `menu.swipeDown()` between reads, which only scrolled while the menu ran past the screen. Once its top level
  fit, the swipe became a drag-to-select and chose the last item, Close Agent…, whose confirmation then covered the menu ("no More in
  the Agent menu"). Read what a menu shows without a swipe; where a submenu runs past the screen, compare what both menus show, the
  shorter list as a prefix of the longer.
  Element swipes start at whole-frame center and can fail next to the keyboard on small screens; coordinate-drag within the visible row segment (`AgentsListTests.dragListUp`).
- Simulators and Mac share loopback: an app listening on simulator `127.0.0.1:<port>` conflicts with Mac processes on that port (port forwarding falls back to a random port, testing that path).
- **Scripts executed by tests really run on the development machine** (2026-11-01). `TestDeployScriptInstallsTheBinary` runs hub deployment, whose final
  `pkill -f '[p]ersonad node --attach'` killed the actual persistent node on the test machine. Every hub-test run on a Mac with persistent node disconnected it
  (launchd restart ≈10 seconds, hub reconnect through a tunnel takes tens of seconds, DSH plugin reconnect afterward: ≈1.5 minutes total, with transcript not found meanwhile).
  Previously nobody ran these tests on machines with persistent nodes. Replace every process/service-affecting script command (`pkill`, `launchctl`, `systemctl`, etc.) in tests
  with PATH-prepended fakes that record and assert arguments (`fakePkill` in `devices/deploy_test.go`). Record real process pid before validation and verify unchanged afterward.
- In the new shell, "swipe right from left edge" is not necessarily Back: on Agents without a chat it switches to assistant; on assistant it opens the drawer. Random-action tests assumed Back,
  ended in the drawer, hid the Agents list and intentionally withheld updates, looking like failed convergence (2026-11-02, `ScreenTruthTests` seed 42). Return via actual controls:
  chat Back, drawer Close, left swipe on assistant (`ScreenTruthTests.backToList`). Do not identify the list only by filters, which scroll away; look for tappable rows.
  Chat once had two Back buttons: visible layer and invisible full-expanded layer tucked into the status-bar strip after collapse (also `isHittable`, but no navigation). First-hittable selection always chose wrong.
  Since 2026-11-02 the invisible layer is absent from the tree, leaving only the onscreen Back (`ChatHeaderTests`). The collapsed strip stays below the status bar in both styles;
  "title bar is in the status bar" was actually the invisible Back frame.
  In BeautifulUI's new shell, use `probe.chat` (page `agents`) to detect open chats, not Back.
- A list row scrolled up under the navigation bar's blur still reports `isHittable`, and a tap on it lands on the bar (2026-11-11, #4062):
  `MeetingRecordingUITests` scrolled "until Regenerate is hittable", did no swipe because it already was, and its tap never reached the hub
  (the mock's log had no `POST …/minutes`). Check that the element's frame is below `app.navigationBars.firstMatch.frame.maxY` and above the
  window's bottom before tapping (`onScreen` in that test), and assert it, so a missed tap fails where it happens, not ten seconds later.
- Chat-content UI tests always use `-openChatsFresh YES` (clear disk chat caches). Every mock reset starts chats at the same seq; prior churn-generated steps
  stay cached at this round's `/mock/say` seq, hiding new replies as "already present", leaving previous "Tool 21 · Reply 5" onscreen.
  On 2026-11-02 `ChatFollowTests.testPersonaChatFollows` failed after `ScrollUnderPushTests` / `ScreenTruthTests`, resembling missing Persona replies in the new shell but actually environmental. Real hub seq positions in transcripts increase without reuse.
- Tests selecting rows by "where one swipe stops" change results after row-height/font changes (#245 changed new-shell text sizes) (2026-11-02, #339).
  `testScrolledListHoldsStillThroughUpdates` previously happened to stop on a space whose rank did not change, missing replacement of the reader's screen. Bisect landed on a font-only commit, but the real issue was failure to preserve the reader's row.
  A bisected commit shows where the issue became visible, not necessarily its cause; check whether its edits explain the symptom. Find rows by title, not whole accessibility labels containing "3 minutes ago", which change across minutes.
- **A row on the first screen today can be below it tomorrow** (2026-11-13, #6782). A SwiftUI `List` makes a row only as it comes near the
  screen, so `waitForExistence` on a row below the first screen never succeeds. `TodoPlanTests` waited for the NAS to-do, and a new section above
  it in the mock pushed it down: the test failed at its first check. Wait for the list's first row, then drag the list up slowly until the row is
  wholly inside the list's frame (`TodoPlanTests.scrollIntoView`), rather than counting on where the mock's rows land.
- **What shows for a few seconds is gone by the next query** (2026-11-16, #9225). `waitForExistence` checks about once a second, so it takes
  a second even when the element is already there, and each scroll and query adds more. `MeetingAttendanceUITests` waited for the answer, then
  for its Speaking label, then read Stop Speaking with a bare `.exists`. The mock's 3-second answer kept that row up for 4.3 s, and the
  read came 0.1 s after it went. The button looked missing while the screen recording showed it with the label the whole time. Make what
  you check on last long (the mock's `speak_seconds`, restored in `addTeardownBlock`) and end it yourself (tap Stop Speaking).
  To tell a race from a missing element, line up the result bundle's screen recording with its activity times.
  The app's terminate and relaunch are good anchors.
- Body-count tests (`RenderBudgetTests`) wait for the page to settle before measurement (2026-11-03, #475). Launch still loads/layouts history, and the first measured `rev` push
  gets blamed for those bubbles, looking like "unchanged-screen push redraws 6 bubbles"; order changes or a second measurement remove it. Now wait for unchanged counts for 1 second (`settled()`).
- **A UI test nobody can run keeps checking what used to be true** (2026-12-05, #22907). Three `MultiHubTests` cases waited for
  `navigationBars["hub"]` for weeks after Settings › Hub Connection was renamed (and translated in zh-Hans), so they stopped at their
  first line. Behind it were three more stale premises: the documented mocks' hub names had been translated (Home, Work) while the tests
  still looked for the old Chinese ones, the second group's Disconnect row had moved below the screen, and the agent the relaunch looked
  for had moved to another assistant in the mock. Every check that something was absent passed whatever the app did. Find a page by an
  identifier on its list (`hubs.page`, like `connectors-list`), not by its title, and prove each changed check with a run that must fail:
  a deliberately broken build, a mock that cannot merge the hubs, a step left out. Those runs also showed that a relaunch with
  `-pairURL` pairs afresh, so it cannot show what a disconnect left (a cold launch without it does), and that `HubNoticeUITests`' check
  that OK does not open the hub page did work: it failed on a broken build, since that page's title still is `hub`.

## Disconnection does not mean refusal logging finished (2026-11-05, #2243)

`TestProxyProtocolEndToEnd` checked refusal logs immediately after the client saw TLS disconnection, occasionally reporting `refusal not logged`. `proxyproto.Conn` closes before calling `Report`; when the client sees disconnect, the server callback may not have logged yet. The buffer mutex makes reads/writes safe, not callback completion guaranteed.

Tests check target text and subscribe to write notifications under the same lock, waiting for actual logs with an overall deadline. Unrelated logs cannot reset the deadline; missing logs still fail. Pure waiting regressions use `testing/synctest` to control timing, covering existing text, delayed/segmented writes, multiple waiters, unrelated writes, and timeout. Real end-to-end validation still checks rejection of headerless connections, then refusal logs. Do not change production close ordering, remove logging assertions, or hide races with fixed sleeps.

## Register new platforms in static compatibility checks (#1997)

After `PersonaVision` was added to `apple/project.yml`, `test_apple_rename.py` still had the original fixed target set, misclassifying legitimate visionOS targets as rename regressions. Register both target and module identity when adding a platform, and verify canonical source directories and schemes. Adding only an allowlist without module checks misses identity regressions.

Retain strict checks for the complete target set, existing modules, artifact paths, and legacy schemes, not subset containment or skipping new platforms. visionOS target is `PersonaVision`, source `apple/Vision/`, shared module still `Persona`.

## Go tests requiring macOS built-in commands (2026-11-02)

- The Messages reader needs SQLite with JSON output. For a portable run, install `sqlite3` on PATH and use the
  synthetic home under `server/extensions/imessage/reader/testdata/home`. From `server/`, run
  `go test -count=1 ./internal/connector/conformance/imessagetest`. The opt-in parity writer requires SQLite.
- `sqlite3 -json` prints nothing for no rows, not `[]`; check empty before parsing.

## Go tests dependent on time of day (2026-11-03, #656, #664)

- Tests deriving "an hour ago" / "now" from `time.Now()` and asserting by day/hour inevitably fail for a few minutes daily: messages cross local midnight into the next daily file,
  or hardcoded daily 09:00 tasks really become due just after 09:00 and run again. Both failed full hub tests at 01:00 UTC (09:00 Shanghai), blocking deployment.
  Fix test times within a day ("yesterday at noon") or far from trigger times (12 hours ahead).
- Reproduce without waiting: write a TZif file with one offset making its "now" the desired time. `TZ=/path/to/file` controls `time.Local`,
  `ZONEINFO=<directory>` containing `Asia/Shanghai` controls `time.LoadLocation`. Round offsets to minutes; second-level offsets mismatch times written back at minute precision,
  failing unrelated tests such as `TestBackfill` and appearing like regressions.

## Hub end-to-end waits must exceed managers' fixed delays (2026-11-05, #2960)

- Managers have fixed delays: `reconnectGrace` keeps disconnected nodes online for 5 seconds (`devices/warm.go`); repeated route failures back off 2, 4, 8 seconds, etc. in `pathEnded` (`devices/paths_choose.go`).
  `eventually` windows only a second or two longer time out under load (`TestCenterServiceConnector` waits 10 seconds for an 8-second backoff). Leave ample margin based on the delay, with comments explaining the wait.
- Running 8–16 copies of the same test binary on two cores via `taskset -c 0,1` exposes these more readily than serial `-count=50`.
  It also exposed a real `TestCenterServiceConnector` race (late probe reply overwrote 4002's "Pair again"), so timeouts are not always tight windows; inspect whether logged state is stuck first.

## Mac acceptance in real windows (2026-11-02, #403)

- On unsigned simulator builds (`CODE_SIGNING_ALLOWED=NO`), PersonaTests `NotificationServiceTests.opensWithTheKeyInTheSharedGroup` always fails: no signature means no keychain group,
  so `PushCrypto.ensureKey()` returns nil. Same on master; do not blame your changes.
- To verify **View › Refresh** (⌘R), foreground the app with the main window as key window. Without one, only section-level hub data refreshes (`MacViewCommands.refreshTarget`).
  Background cua `invoke_menu` makes Inbox/Knowledge look unrefreshed (fake-hub logs show only sessions/machines), but the method is wrong.
- cua cannot accessibility-click toolbar menu buttons or sheet windows in this app while backgrounded (AXPress -25202, sheet tree unreadable). Use `bring_to_front`, then desktop coordinates.
  `delivery_mode: "foreground"` returns to the original foreground app after clicking, closing newly opened menus/overlays. Close sheets with foreground Esc; message action bars require real right-click (`rightMouseDown`), not AXShowMenu.
  cua cannot simulate trackpad horizontal swipeActions; it sends wheel events without gesture phases.
- cua scales coordinates according to the most recent full-screen screenshot. If a session captured a reduced image (`max_image_dimension` 1280 for a 1920-wide display),
  subsequent original coordinates scale by 1.5 and hit wallpaper. Clicking wallpaper triggers macOS Show Desktop, pushing all windows to edges; click it again to restore.
  Always capture full screens at native resolution (`max_image_dimension: 0`). Before coordinate clicks, confirm the point lies in your window or menu.
- For "broken only with mock", compare demo mode, then inspect the real hub path (#511). Two fake hubs can both differ from real hub, one better and one worse.
  New Persona chats: mock initially neither wrote the first message nor pushed session lists ("No messages yet", new chat unselected); DemoHub wrote immediately (normal).
  Real hub first pushes the list; node returns empty items before transcript exists, then pushes once claude writes the first line (watch every 0.5 seconds). Real hub also flashes "No messages yet";
  this is the app bug to fix (retain the first message onscreen as sent). The original "demo reproduces too" report actually used a copy retaining mock pairing, overriding `-demo.on YES` (see the keychain lesson above).
- cua `element_token` is valid only in one session. `cua-driver call` without `session` creates a session each time, so a token read on one call becomes `stale_element_token` on the next.
  Pass the same `session` every time (such as `"session": "qa"`) for reuse; it expires after 5 idle minutes (0.38.0, tested 2026-11-04, #1182). For work fitting one call, use `run_steps` / `run_script`.
- cua `tree_format: "elements"` omits static text with a value but no label (optimistic new-chat bubbles, "Persona is preparing…"), so it falsely indicates absence.
  Check text with `get_window_state` and `query` (tree shows `AXStaticText = "…"`), or screenshots.
- cua `type_text` defaults to background accessibility insertion (`AXSelectedText`). Main-toolbar search filters, but sheet `.searchable` fields (**New chat › Launcher**)
  display text without filtering, appearing buggy. Same text through `delivery_mode: "foreground"` (real keys) filters (2026-11-03). Always foreground-deliver sheet typing,
  and state this in acceptance instructions, or the executor reports failure.
- cua cannot read a sheet's own window_id tree (`ax_window_unresolved`) or target it directly. Read the main window_id (sheet appears as `AXSheet`),
  get the input token, then foreground `type_text`. cua restores the previous foreground app afterward; do not send later keys to `scope: desktop`, which targets that other app.

## Pixel-by-pixel comparison ("unchanged with only one group", docs/operations/testing.md, "Multiple hubs")

- Two captures of the same build are not identical. Liquid Glass button/input/card edge highlights randomize each launch (stable within one launch), and the system spinner before "Working" keeps spinning;
  Reduce Motion cannot stop them. Capture the pre-change build three or four times to establish noise, exclude pixels in that noise, then magnify and inspect each remaining difference (2026-11-02, #256; procedure in testing.md, "Multiple hubs").
- For stable comparison: pin status-bar time, freeze mock clock, uninstall/reinstall the app and restart mock each time (matching relative times), wait for visual settling before capture (not fixed sleeps; 7 seconds can still yield white under high load).

- `scripts/test/test-server.sh` synced only `server/`, but #630's `spec/fixtures` tests (`TestWireSamples`, resumption, resolution) read `../../../spec` and Swift source in `apple/`,
  failing full hub tests with `open ../../../spec/fixtures/wire: no such file` and looking like your regression. The script now syncs `spec/` and `apple/**/*.swift` too (#642).
  Add any future test dependency outside `server/` to the script likewise (2026-11-03).
- Local Go-module `replace` is part of remote test snapshots too (#2028). After `server/go.mod` added `../sdk/go`, copying only `server/` failed setup with `replacement directory ../sdk/go does not exist`.
  Sync complete `sdk/go/` (including embedded schema) to `sdk/go/` in the same checkout's independent cache, retaining relative paths and `--delete` for stale SDK files. Do not share source directories with other test/deployment lanes.
  Extension conformance tests also read source-root `schema/extension/examples` (valid samples and `invalid/` cases); SDK embedded schema is not a substitute. Sync `schema/extension/` with the same relative-path/stale-file rules.
- Docs count too: `connector/conformance` previously compared an integration guide with fixtures (#2725); omitted `docs/` broke full predeployment tests. `docs/**/*.md` now syncs too (#2769).
  Synthetic rsync must do more than create empty directories: fake Go reads current SDK source, embedded files, and valid/invalid examples. Test cold start, updated source, and stale-file removal, preventing false passes with missing sync inputs.

## Sandbox tests use independent synthetic protected directories (#2052)

Isolated test launchers place HOME and TMPDIR under temp directories, which can also contain packages/data/runtime directories. bubblewrap's private `/tmp` creates parents for these mount points; ReadDir or writes against launcher HOME may touch newly created empty sandbox directories, not host-home content. Use an independent unbound synthetic directory with preset synthetic files. Inside the sandbox, verify files unreadable and directory unwritable; on the host, verify no write marker and original files unchanged. Never use a real personal home or treat directory existence as host-content leakage.

Retain allow/deny assertions for data directories, private tmp, and proxy. Negative controls deliberately bind only this synthetic directory: read-only binding must expose reads, writable binding reads and writes, causing the original tests to fail. Do not change production sandbox policy, remove read-only root mounts, or skip real tests.

## Attachment-draft restart regressions (2026-11-03)

- `typeText` returning does not mean the field processed all text. Before terminating the app, predicate-assert the complete `value`, retain pre/post-restart screenshots, then check real disk restoration. One dark-mode regression restored only the first two characters after immediate termination; without the pretermination value, input versus save failure was unclear. This precondition identifies the failing stage. Do not hide issues with fixed sleep or reinjecting drafts on restart.

- Three-page-shell right-swipe regressions must end at the same height as the message row, not drag from a top row to window center. Header changes can make that path exceed 45°, testing vertical scrolling instead. Use a horizontal in-row path, then verify the target page; such failures do not prove missing paging capability.

- A new or removed feature flag no longer changes the shared hello and health wire samples: they carry a fixed list (`wireFeatures` in `server/internal/hub/wire_samples_test.go`, #11022), and `TestHelloAndHealthCarryTheHubsFeatures` checks the real one. Other new hello or health fields still need `go test ./internal/hub -run '^TestWireSamples$' -update`; check the diff contains only the intended fields.

- SwiftUI Form Toggle accessibility frames can span the row. Taps at row fractions 0.88 or 0.95 can still miss on different devices (no POST). Select internal `toggle.switches.firstMatch`, wait for enabled/hittable, tap center, and assert values after service response. After adding system-message fixtures, locate quoted messages by ID, not the last array item, so mock 500s are not blamed on live sync.
- Collapsed shell status rows retain the previous toast for transition; XCUITest nodes can still `exists` while video shows nothing. To wait until later long presses are unobstructed, assert not `hittable`, not destroyed.

## Starting sshd for tests (2026-11-03, #891)

- macOS `/usr/sbin/sshd` can run without root: `sshd -D -e -f <config>`, with `UsePAM no`, `StrictModes no`, and owned `HostKey` / `PidFile` / `AuthorizedKeysFile`; only the current user can log in. OpenSSH 10 needs `PerSourcePenalties no`, or repeated connections from one source incur delays.
- Other processes connect as soon as ports open (local port probes send `GET / HTTP/1.1`); many `invalid format [preauth]` logs are normal. Filter them before inspection.
- Privilege-separated sessions have two processes (`sshd-session: user [priv]` and its child), with sockets in the child. Kill listener descendants too when simulating disconnection; killing only `[priv]` leaves connections alive. Stopping sshd without descendants leaves orphan sessions parented to 1 indefinitely.
- `swift test` output arrives only after completion. Find hung cases with file traces or `sample <pid>`; Swift Testing `.timeLimit` cannot stop uncancellable waits.
- System `.alert` buttons cannot be clicked through accessibility activation; `personactl.py tap` falls back to idb (not installed locally). Use XCUITest for alert-click flows (`app.alerts[...].buttons[...]`).

## Home Screen widgets on a simulator (2026-11-14, #6946)

- **A widget can be placed without touching the Home Screen**: with the simulator shut down, add an entry to
  SpringBoard's `data/Library/SpringBoard/IconState.plist` (a page in `iconLists`: `elementType` `widget`,
  `widgetIdentifier` the kind, `containerBundleIdentifier` the app, `bundleIdentifier` the widget extension, `gridSize`
  `small` / `medium` / `large`, `iconType` `custom`, two fresh UUIDs), delete `DesiredIconState.plist`, then boot. A
  widget with a static configuration draws from the App Group as on a phone (`-showHomeWidgetSample YES` fills it).
- **Widgets with Edit Widget options (`AppIntentConfiguration`) never draw on the iOS 27 simulators here**, placed that
  way or opened in Edit Widget, slim or stock: the extension logs "Unable to get LNAction from intent" after
  `com.apple.siri.VoiceShortcuts.xpc` answers "No such process", WidgetKit gets no views (`CHSErrorDomain` 1101) and
  keeps the placeholder entry, and the widget's buttons do nothing. The Agents widget shows the same, so it is not the
  widget's code. Draw those widgets with the app's gallery (`-showHomeWidgets`, docs/apple/home-widgets.md
  "Screenshots") and check their buttons on a device.
- The gallery's rows (light and dark side by side) need a screen wider than an iPhone's: an iPad simulator made for
  the shots and deleted after them.

## Verify nonempty udid before deleting simulators (2026-11-03)

Reading udid from a file, then `xcrun simctl delete $SIM`: if the file is missing, `$SIM` is empty. This time it only printed usage, but `delete "$SIM" all` could delete everybody's simulators.
After reading udid, use `[ -n "$SIM" ] || exit 1` before deletion/uninstall actions.

## Do not run unit tests on screenshot simulators (2026-11-03, #930)

After `xcodebuild test` on screenshot simulators (test-host app without `-pairURL` requests notifications), every reinstall prompts for notification permission,
which uninstall cannot clear. The dialog makes the app inactive, prevents WebSocket connection, leaves screenshot tasks "Starting" and machine names as IDs. `simctl privacy` does not support notifications.
Use separate simulators for unit tests and screenshots; delete/recreate contaminated ones.

## Selecting library videos in UI tests (2026-11-03, #981)

- Generate synthetic test video (no ffmpeg locally: AVAssetWriter produces gradient/vertical-bar H.264 MOV), add with `xcrun simctl addmedia <udid> <file>`.
  Built-in landscape photos also exist; find cells by `label CONTAINS "Video"` ("视频" in Chinese, meaning "Video") to select your added clip.
- PHPicker runs in another process, but elements appear in `app`'s tree. The simulator picker is English: confirm using top-right ✓, **identifier `Add`, label `Done`**.
  Searching the localized Add label first matches the app's own "+" behind the picker (also labeled Add), selects nothing, and only reports "attachment missing".
  The "Private Access to Photos" banner has another `Close`; do not confuse it with player Close.
- System AVPlayerViewController's top-left Close has label `Close`; its appearance proves the player opened.
- Classic-layout + Liquid Glass chat input uses `layoutIsland`, which once omitted "+" / Send from accessibility, forcing coordinate taps (#995, fixed; see `lessons/ios.md`).
  Find by label now; do not add island identifiers for coordinate taps again.

## UI launch helpers must exercise default navigation (#1653)

Pin the visual style, not an alternate navigation tree. A shared launch helper that forces tab navigation can keep hundreds of tests green while compact iPhone users run an untested shell. Keep only the clean Demo Mode reset in `launchPersona()`; `launchPinned()`, runtime CLI cases, performance runners and README captures must use the app's default navigation. Test compact shell and regular-width sidebar by choosing the appropriate device / width, not by setting a navigation preference. Preserve page-specific waits and interaction assertions when moving tests to the default tree; do not route around a shell failure just to capture screenshots.

## Lazy timelines: unscrolled rows do not exist, and identical text may occur elsewhere (2026-11-04, #1055)

- GitHub thread timelines use `LazyVStack`; the bottom comment is absent from accessibility until scrolled into view, so `waitForExistence` alone waits in vain.
  Settings forms are the same: an extension's field below the fold (cua's no-auto-lock list, #2446) exists only once scrolled to, so scroll first, then assert.
- Retained navigation pages may keep Inbox in the tree, whose comment preview has the same text. Text waits accidentally passed in Liquid Glass but failed in BeautifulUI's different previews.
- Wait for page-specific elements (header), then search row identifiers (`github.entry.<id>`) while swiping up. Before screenshots, move the target into the upper half;
  otherwise "one row barely visible" counts as found and several screenshots capture the same screen.
- Do not reuse keys other tests look for when recording `/mock/sent` (this quoted reply used `"item": "github:review12"`, picked up by Inbox tests).

## Narrow-screen headless Chrome screenshots (2026-11-04, #1208)

- `Google Chrome --headless=new --window-size=390,844 --screenshot=…` does not lay out at 390px: minimum window width is about 500px, so a 500px page gets cropped to 390,
  looking like horizontal overflow (admin devices/plugins pages) but not a page bug. Use `--window-size=500,…` for narrow captures; true 390px needs DevTools device emulation.
- Admin screenshots need no hub: `cd web && npx vite --port <free-port>`, then `/admin/<page>?mock=app&theme=dark` (`?dialog=…` opens dialogs directly; `web/src/admin/mock.ts`).
  Point `--user-data-dir` at your own directory under `/tmp`, never the user's Chrome profile.

## Cannot click buttons in list rows during UI tests (2026-11-04, #1328)

- **Container `accessibilityIdentifier` overrides its children's identifiers**: identifying a row `VStack` made its `Menu` `market-menu-…` unfindable. Identify only clickable controls,
  or first apply `.accessibilityElement(children: .contain)` to the container.
  Again in an extension's machine list (#2446): the field row's `plugin-field-…` replaced each Mac's `extension-machine-setup-<id>`; the row now leaves the identifier to the list's title and switches.
- **A `lineLimit`-cut `Text` still reads in full to XCUITest**: its label is the whole string, so "the last line is not there" never proves folding (#1666, `NewChatLayoutTests`). Assert the fold's control (Expand) and look at the screenshot.
- **A floating action bar can cover a control XCUITest still reports as hittable** (#2732): after typing in New Agent, the photo's remove button can sit inside the Start Chat bar's frame. Move it clear with the test's slow drag, assert the frames do not intersect before tapping, then wait for Start to become enabled. A tap that happened to work once is not proof of visibility; inspect the before / after screenshots.
- **"Swipe until hittable" can stop with the element on the screen's bottom edge** (#3079): a row counts as hittable by its top while its controls (a stepper's +) are below the screen, and the page coasts on after the last swipe. `ExtensionPickerTests` tapped below the screen and the value never changed, the same on every run once the form grew. After the swipes, nudge with slow drags (`press(forDuration:thenDragTo:withVelocity: .slow…)`, which do not coast) until the element's whole frame is above the bottom, dragging at the leading edge, clear of switches.
- **First taps just after sheet dismissal can be swallowed** (keyboard focus is still settling). Immediately tapping a list button after form Add does nothing, with no confirmation dialog.
  Wait for sheet-field `waitForNonExistence`, tap a harmless button (Refresh) first, then the target button.
- Icon-sized `Menu` (20 pt) often does not expand under XCUITest. Put row actions in a row of `.borderless` text buttons, clearer on both phone and Mac.
- **Fake extensions installed through `dir:` in e2e are sandboxed by default** (bwrap, writes only to own data/runtime directories). A fake channel plugin writing received messages to a test directory throws and exits;
  hub restarts it, replayed input is deduplicated, and it looks like lost messages. Store files in `extension.data_dir` from `initialize` (tests read `~/.persona/extensions/data/<id>/`), retaining sandboxing.

## A switch row's tap lands on its label (2026-11-12, #4741)

- `SettingsSwitchRow` (and any `Toggle` with a label) puts its identifier on the whole row, so `app.switches["allday-switch"]`
  spans the mark, the title, the line under it and the switch. `tap()` taps the element's center, which is the label, and a list
  row's label doesn't flip the switch: the value stays, and a test that expects a sheet or a command after it fails, or passes for
  the wrong reason. Tap the switch itself: `(row.switches.firstMatch.exists ? row.switches.firstMatch : row).tap()`, as
  `ExtensionControlsUITests` and `AgentWorktreeUITests` do, and assert the value it reports (`"1"` / `"0"`) afterwards.

## A hidden view that stays built is still in XCUITest's tree (2026-11-14, #7684)

- Since #7586 the composer's dictation bar is built with the composer and only hidden while off, so a tap only animates
  it. XCUITest (iOS 27.2) still listed its ✕ ■ ↑ at the mic's spot under their labels, so `app.buttons["发送"]` found the
  off ↑: a tap fell through to the composer's send where the two lined up, a lookup with two matches failed to tap
  (`PersonaQueueUITests`), and `ExtensionAssistantCardTests`' "no send" check failed in the main conversation.
- Not enough, measured: `accessibilityHidden`, opacity 0, the whole bar as `.accessibilityElement(children: .ignore)` +
  hidden, the identifier switched off (`accessibilityIdentifier(_:isEnabled: false)`: the button then shows its SF
  Symbol's name, `arrow.up`, as identifier), an empty identifier (the label stays).
- Out of the tree means not built. A view that must stay built drops its accessibility label and identifier while
  hidden (`DictationBar`'s `named`): still listed, but no lookup by label or identifier finds it. `DictationBarTests`
  checks that none of the bar's names is in the tree while it is off.

## The bar's last button is not ⋯ in the Sidebar layout (2026-12-09, #27116)

Built with the iOS 27 SDK, the To-dos page's ⋯ sits in the navigation bar's system overflow, `OverflowBarButtonItem`, and
the page's own identifier (`todos.view`) is not in the tree. `TodosV1ListTests` then tapped "the bar's last hittable
button". In the Sidebar layout XCUITest lists the bar's buttons as the title, the overflow and then the drawer's button,
so the test opened the drawer and counted its 12 rows as the view menu's four sorts. Look the overflow up by
`OverflowBarButtonItem`, and if it is missing take the trailing button by its frame (`maxX`), never by its index.

## XCUITest cannot tap while a list glides (2026-11-10, #3027)

- **Every XCUITest gesture waits for the app to be idle, before and after**, and a scroll view gliding after a flick
  is not idle. `press(forDuration:thenDragTo:…)` returns only once the glide has stopped, and a tap after it, even
  through SpringBoard's coordinates, came 2 s later on a stopped list: a "tap ↓ during the glide" test passed without
  testing anything.
- **One synthesized record of the flick and the tap** (`XCSynthesizedEventRecord` with two `XCPointerEventPath`s, the
  classes XCUITest's gestures are made of) did not keep its timing: the moves came in a burst, the finger sat still,
  the list never glided.
- **What works** (`apple/PersonaUITests/TouchScript.swift`): the flick stays XCUITest's own, and the tap is a
  one-path record played through `XCUIDevice.shared`'s `eventSynthesizer` from a background queue while the main thread
  waits the glide out. These are not public API: the helper throws `XCTSkip` if this Xcode lacks them.
- **Time the tap from the app**: when the flick starts depends on XCUITest's wait for the app to be idle, which a running
  turn (a step a second) stretches. A fixed delay after the drag call came before the flick (↓ not up yet) or into it
  (the synthesizer refuses: "only one gesture can be performed at a time"). Polling the synthesizer with empty records
  does not work either: its answers do not come while XCUITest's gesture call waits. The chat posts a Darwin
  notification as a user's flick starts to glide (`ChatView.glideNote`, `notify_post`, DEBUG with `-probes YES`); the
  helper waits for it with `notify_register_dispatch` on its own queue and taps 0.1 s later.
- **Retry while the daemon still holds the flick**: XCTest's daemon counts the flick as its gesture for about 0.2 s after
  the finger lifts, and refuses any tap until then (`XCTDaemonErrorDomain` 21). Played once, the tap never reached the
  app. The helper plays it again every 20 ms while the answer is 21 (for up to 3 s), and logs each try. On iOS 27.0 it
  was taken 0.19–0.22 s into a glide of about 3 s.
- **Prove the timing in the app, not the test**: a test cannot read the list during the glide without waiting for it.
  The app counts ↓ taps made while its scroll view `isDecelerating` (probe `glideTaps`), and the test asserts the count
  went up; `-scrollTrace YES` shows the frames.

## On an iPad, XCTest can wait a minute before every step once a keyboard animation loses a stop (2026-11-14, #6100)

- **What it looks like**: from one step on, every tap, `typeText` and orientation change logs "App animations complete
  notification not received, will attempt to continue" after 60 s, until the app is relaunched. If the app is still
  running when the next test turns the device, that test waits once too. `TodoCalendarTests/testCalendarShowsOpensAndAdds`
  hit it in about 1 run in 4 on iPad Pro 11-inch and 13-inch simulators in landscape (iOS 27.0, Xcode 27.1): while
  XCTest typed into the New To-Do sheet, or as the sheet closed with the keyboard up. The same path walked through the
  runtime CLI never did.
- **Why**: XCTest's idle check counts UIKit's view-animation callbacks (`UIViewAnimationState`'s `animationDidStart:` and
  `animationDidStop:finished:`). In every stuck run one of the keyboard's animations (`_animationFactory` is a
  `_UIInputViewAnimationFactory`, 0.3833 s, about 200 layer animations: the keyboard and what moves with it) was released
  with 1 to 3 of its layer animations never reporting a stop, though UIKit marked it finished. The app is idle: a live
  dump showed no `UIViewAnimationState` left and nothing presented. XCTest's iPad typing makes the software keyboard
  step aside and come back, one more keyboard animation.
- **Finding it**: `heap -q --addresses=UIViewAnimationState <app pid>` while it waits (no animation state alive means
  the count, not the app, is stuck). lldb breakpoints on `-[UIViewAnimationState animationDidStart:]`,
  `animationDidStop:finished:` and `.cxx_destruct` that only read registers catch the state released with more starts
  than stops; a breakpoint on every `-[CALayer addAnimation:forKey:]` slowed the app enough that it stopped happening.
- **In a test**: there is no public switch for the wait. Put the keyboard steps last, wait for what they should do (the
  sheet gone, the mock's record, the row on screen), and `app.terminate()` before turning the device back. After
  `typeText` on an iPad (Pinyin keyboard), also wait for the field's `value` and the button's `isEnabled` before the
  tap: the keyboard can hold the words a moment, and a tap on the still-disabled Add did nothing.

## Local port discovery probes fake model servers in tests (2026-11-04)

`TestInboxTriageWaitsOutAnExhaustedQuota` occasionally reports "20 items used 21 requests". The extra request is `GET /`, `User-Agent: persona-ports`,
from the local development node finding Agent listeners (`docs/operations/ports.md`) and probing the `httptest` port. Count only your own API
(`POST /v1/messages`); return 404 without counting other paths (`assistant/inbox_limit_test.go`). Use this pattern for similar fakes or they become flaky on node-running machines.
`TestOpenMacLeavesAgentAlertsToTheApp` also occasionally got an extra "push" with token `/` for the same reason; fake APNs counts only `POST /3/device/…` (`hub/liveactivity_test.go`).
`TestGateProxyReportCutsTheText` counted the same probe as a third request (2026-11-06, #6057). Its fake API (`fakeAPI`, `node/gateproxy_test.go`) has to accept any path the gate forwards, so it can't answer 404 to other paths. Instead it leaves out exactly the probe's shape: `GET /` with a User-Agent from `portProbeAgents`. That list holds today's `portProbeAgent` and the original installed-node User-Agent, which older nodes keep sending until they are replaced. When #6079 renamed the User-Agent, nodes already on the machines kept the old one, and the flake came back (#6225). Use such a filter only for a fake that must accept any path. Counting your own paths and answering 404 to the rest stays the default. Neither replaces real isolation in network-isolation or zero-connection tests: see the #2025 bullet on network-isolation listeners near the top of this file.
`TestAIElsewhereAsksNothingForOrdinaryMessages` counted it as a call to Lark (`calls: GET /`, #6274). The bot tests' fake open platform (`fakeOpenAPI`, `extmgr/bots_test.go`) now records only `/open-apis/` and `/callback/` and answers 404 to anything else: the default, which also holds for a node of any version.
A sweep then fixed every other plain-HTTP fake in `server/` that recorded, counted or failed the test on any request, so the next one doesn't have to flake first (#6282). Each now answers 404 to the probe's request before anything else: `GET /`, or for a proxy fake any request that isn't a proxy request (`r.URL.Host == ""`). The APNs fakes keep to `POST /3/device/…`. A new fake that records requests starts with the same guard. TLS fakes never see the probe, which speaks plain HTTP. `TestProbePanesKeepsEveryPanesProbes` (`node/ports_test.go`) counts the probe itself, so it can't filter it out and is left as it is.

## Fake model servers also receive the hub's own model calls (2026-11-04)

On its first run, `TestModelCallStopsWhenTheManagerStopsWaiting` never reached its fake server: after assistant connection, hub features (Agent-stage judging, etc.)
sent calls with the same model configuration, which the fake server blocked. Same-address/key requests share one gate (`ai/limit.go`), so the test request timed out waiting before being sent;
the stuck request also blocked `srv.Close()`, exhausting the package's 10-minute timeout. Identify the test's own request by a unique phrase in its body,
return a valid answer immediately for all others, and bound blocked requests too (10 seconds here) so cleanup cannot hang (formerly hub inbox_test.go; removed after #2856 moved model configuration to managers).

## UI cases see state left by other cases when run together (2026-11-05, #1961)

- App state persists across simulator cases (Lark outbox, drafts, chat caches). A prior case leaves failed/unknown-result bubbles in the same chat; later cases using the same identifiers
  tap those instead, or find multiple elements. Each passes alone but fails in the suite.
- Start cases with corresponding `-open…Fresh YES` / `-show…Fresh YES` to clear leftovers (Lark uses `-showLarkSendFresh` in both `LarkSendTests` and `LarkAttachmentFlowTests`).
  **Remove the flag** on the relaunch that tests persistence, or it clears the very data under test.
- A `-open…Fresh` flag at a case's start protects only that case: a draft the case types is saved (1 s debounce) and appears in the
  next suite that opens the chat without the flag (2026-11-15, #8543). Clean up in `addTeardownBlock`, which runs after a failure too,
  unlike `defer`: relaunch with `-openDraftsFresh YES`, keep the app up about 2 s for the save, then terminate
  (`AssistantModelPickerUITests`). Typed deletes are not reliable for this: after a relaunch the caret can sit before a restored draft.
- After adding UI test classes, run the whole suite sequentially, not only the new case.
- `./scripts/test/test-server.sh … -run 'A|B'` became `bash: B: command not found` on hub, running nothing (2026-11-05, #1830): remote shell reparses ssh arguments and treats `|` as a pipe.
  Add another quote layer: `-run "'A|B'"`. Exit codes alone can look like test failure; inspect the final log lines first.


## Tests must provide data available only under particular MOCK_* flags (2026-11-05, #2334)

`PhotoSaveTests` needed a chat with a screenshot that existed only when mock launched with `MOCK_PHOTO=1`, documented only in a test comment. Full-suite and other-case mocks omitted it,
so the app opened a nonexistent empty chat ("No messages yet") and both cases always failed after "no button within 20 seconds", looking like broken Photos/save. Tests now add it themselves in setUp with `GET /mock/photo?on=1`
and restore the prior state in tearDown (`MOCK_PHOTO=1` still works). New UI tests prepare data through `/mock/…`, not mock-launch environment dependencies. If an environment variable is unavoidable, check in setUp and `XCTSkip` with an explanation when absent.

## For intermittent unique violations, find the two transactions touching the same row first (2026-11-05, #2704)

`TestTodoBotmuxChatMajority/store` failed about one in three runs with unique constraint `todo_agents_active` (23505). Initially blamed on shared test DBs, but 30 isolated repetitions reproduced 11 failures:
node-reported sessions automatically linked b2 to big in the background, immediately followed by the user manually assigning it to small. Transactions locked different to-do rows, never waited on each other, and neither saw the other's uncommitted link.
The later insert waited for the first commit, then collided with the unique index. Link/remove operations now first take an Agent-keyed advisory lock, then lock related to-do rows by ID (#2742 `lockTodoAgentMembership`), without affecting other Agents.
Assistant automatic links use `AutoLinkUnlinkedTodoAgent`: if already linked elsewhere at DB write time, do nothing instead of overriding manual choices (direct `AutoLinkTodoAgent` still moves it). Also remove unpersisted automatic links from memory, preserving user-removed ones; rollback recognizes only its own link (same LinkedAt), clearing "current to-do" only when that link is removed, never dropping a user's coincidental manual relink to the same to-do.

For intermittent constraint violations, reproduce with `-count=30`, enumerate transactions writing the same row, then check whether they lock the same thing. Do not pass through reruns, longer timeouts, or skipped store checks.

## Node tests time out in terminals: interactive zsh stopped in a background process group (2026-11-05, #3265)

In real terminals (hc / herdr panes, Terminal), `go test ./internal/node` leaves `TestLauncherRepair` stuck until the 10-minute timeout. CI, `test-server.sh` (ssh without `-t`), and Claude Code's Bash tool lack terminals and do not hang.
node launcher commands use interactive login shells (`zsh -ic`), previously placed in their own group with `Setpgid`. With a controlling terminal, interactive zsh tries to claim it but its group is not foreground,
so SIGTTOU / SIGTTIN stops it forever (goroutine stack at `launcherRepair` → `Cmd.Wait`). Foreground `personad node` in production terminals likewise hangs launcher probes, health checks, and repair until timeout.
`killGroupOnCancel` now uses `osproc.SessionGroupAttr()` (`Setsid`): child in a new session, no controlling terminal, with whole-group killing unchanged.

On test hangs, send `kill -QUIT` to the test process first, identify the test and blocked syscall, then judge environment issues. Interactive-shell children need either a new session or no separate process group.
## Testing extensions with a test hub on a Linux development machine (#3136, 2026-11-06)

- Without `machines` in hub.json, hub treats startup as first run and auto-connects local node (probing local herdr/claude). Test hubs set `"machines": []` and launch with `PERSONA_LOCAL_NODE=0`.
- Extensions are sandboxed by default, outbound hosts limited to the manifest through hub's proxy, so they cannot reach a local `127.0.0.1:<port>` proxy. If GitHub extension Proxy points at a local proxy, run `personad extension sandbox github off` on the test hub.
- Extension package.sh outputs packages to `dist/`; a private extension repository's `packages/` contains published packages, so do not install those by mistake (same-version packages do not reinstall either).
- Empty SDK `ext.Page.Action` results mean "redraw entire page". UI version 5 `lines` / `items` already count as a response; when nothing needs drawing (marked Seen), return non-nil empty `Items`.

## Built-in executable extensions run the test binary itself in tests (2026-11-06, #3500)

When a built-in extension's `runtime.command` is `personad`, the manager launches `os.Executable()` with manifest `args`; inside `go test`, that is the test binary (`extmgr.test voice`).
The test binary does not recognize `voice`, reruns the whole package recursively, and times out. `extmgr` `TestMain` therefore checks `os.Args[1]`: if `voice`, run as `personad voice`
(`voice.Run`). Future built-in executable extensions (not declarations only) need the same `TestMain` dispatch, so tests actually run them through hub forwarding.

## Stop test programs before their temporary directories go (2026-11-11, #4104)

`t.TempDir` removes all of a test's temporary directories in one cleanup, added at its first call, and cleanups run last added, first called. A test that first calls it after starting extension programs (`extensionTestHub` adds the cleanup that stops them) has its directories removed while the programs still run. A program the test's last change restarted (a provider switched back on restarts the extensions holding its references) then writes into a directory being removed, and the run fails with only `TempDir RemoveAll cleanup: … directory not empty`, about one run in three. `startTestExtensions` therefore calls `t.TempDir` before adding its cleanup. Anything else that starts processes writing into a test's directories must also add its stop cleanup after the first `t.TempDir` call.

## A stub PATH and HOME do not hide fixed paths a script checks (2026-11-12, #5434)

`install.sh` and `ensure-herdr.sh` look for herdr in `PATH`, `$HOME/.local/bin`, `$HOME/bin` and the fixed `/opt/homebrew/bin` and `/usr/local/bin`. Their tests set a stub `PATH` and a temporary `HOME`, so they passed on hosted runners but failed on any Mac with herdr from Homebrew: the scripts found the real one and never ran the fake installer. A test of a shell script that looks at absolute paths runs a copy pointing those paths into its temporary root, asserting the rewritten text is found exactly once so a moved path fails loudly instead of quietly testing the real machine again (`InstallHerdrTests` in `scripts/deploy/test_compressed_publish.py`). Keep anything the script finds relative to itself (`$(dirname "$0")/../persona_identity.py`) at the same relative place in the copy.

## Web screenshots on Linux unsupported by Playwright (2026-11-06, #3140)

- Symptom: `npx playwright install chromium` on Debian 11 says "does not support chromium on debian11-x64"; ubuntu20.04 packages also fail. Playwright MCP looks for `/opt/google/chrome/chrome` and cannot launch either.
- Download Chrome for Testing `chrome-headless-shell-linux64.zip` (version from `last-known-good-versions.json`), inspect missing libraries with `ldd`. Without sudo, `apt-get download` their debs, `dpkg-deb -x` into your own directory, and set `LD_LIBRARY_PATH` when launching.
  Extract Chinese fonts (such as Noto Sans CJK) likewise, add the font directory in `fonts.conf`, and set `FONTCONFIG_FILE`, or Chinese renders as boxes. Use installed `playwright-core`: `chromium.launch({ executablePath, env })`. Put each download in a new directory, outside the repository.
- Waiting: pages hold WebSockets open, so wait for `load` and then page text, never `networkidle` (`scripts/ci/web_e2e_wait_ratchet.py`). After fake-hub login with `/?token=mock`, wait for the sidebar before navigating to the screenshot target, or capture the login page instead.

## Local iOS unit tests: xcodebuild waits ten more minutes after failures (2026-11-06, #3507)

- On case failures, `xcodebuild test` collects simulator diagnostics after tests finish, waiting 600 seconds before exit (`Failure collecting diagnostics from simulator: Timed out after 600.0 seconds`), despite subsecond cases. Add `-collect-test-diagnostics never` for repeated local runs.
- New test files need `xcodegen generate` before running. If absent from the project, `-only-testing:PersonaTests/<suite>` reports no error and runs none ("Test run with 6 tests" contains only other suites), easy to misread as success.
- If every model callback captures `[weak self]`, test `let (_, socket) = …` drops/deallocates the model immediately, swallowing all later frames and mysteriously failing assertions. Tests must retain the model (the app retains it through `VoiceCalls.current`).

## Making fake Claude call Persona tools in isolated-hub e2e tests (2026-11-06, #5073)

- Inbox handling chats submit results only through the MCP tool (`inbox_suggest`); a fake Claude returning plain text cannot test this. Read `mcpServers.persona` command / args / env from fake Claude's own `--mcp-config`
  (the JSON node passes to headless assistant chats), launch `personad mcp`, and send `initialize`,
  `notifications/initialized`, and `tools/call`. The tool identifies the chat by `PERSONA_SESSION_ID`, following the real node → hub → manager path. A test-written plan file decides which tool to call by matching a phrase in the message.
- `prompts.TestEveryTemplateIsUsed` searches Go and templates for quoted full template names (`"inbox/handling/sent"`); names built by concatenation (`"inbox/handling/" + name`) look unused. Write full names in constants.
- The old Inbox e2e cases in `run.py` for "hub keeps reading sources after the manager stops" no longer apply after sources moved into managers on 2026-11-05. The same six cases failed on master at the time too; when comparing, run them on `main` first.

## Checking Android and Swift pure logic on a Linux-only machine (2026-11-05, #2840)

On a Linux development machine without the Android SDK or Xcode, pure-logic client changes can still be checked first:

- **Android**: `:core:contracts` and `:core:domain` are pure Kotlin modules; `JAVA_HOME=<JDK 21> ./gradlew --offline :core:contracts:test :core:domain:test` runs without the SDK.
  It needs JDK 21 (the daemon is pinned to 21, see `docs/android/android.md`); JDK 11 does not start. Pages and screenshots still need a machine with the SDK.
- **Swift**: Foundation-only files (such as `AgentRepoTree.swift`) build with the swift.org Linux toolchain (the Debian 12 package also works on related distributions) inside a temporary SwiftPM package running Swift Testing.
  Copy the needed types verbatim from `Models.swift` and write minimal stand-ins for the rest; match the App's settings: Swift 6, `defaultIsolation(MainActor.self)`, plus the `NonisolatedNonsendingByDefault` and `InferIsolatedConformances` upcoming features (`SWIFT_APPROACHABLE_CONCURRENCY`).
  This catches syntax, type and isolation errors and really runs the tests, but it is not an Xcode build: say "not compiled with Xcode" in the PR; Xcode 26.0 is not verified either.
  A list's logic that sits in a SwiftUI file builds too when only its `nonisolated` top-level declarations are taken, each from its first line to the
  next line that is only `}` (`SpaceGroup` and `AgentFilter` from `ChatsView.swift`, `AppGroups` from `AgentAppGroups.swift`): the real `AgentListProjection.swift`
  and its tests ran so with about 90 lines of stand-ins (#4767). Tests that reach `AppModel`, `AgentListRows` or the projection's cache still need Xcode.
- **iOS screenshots**: a throwaway branch (never a PR) whose `apple-test.yml` runs a UI test against `scripts/mock/mock_hub.py` on the hosted runner and uploads
  the PNGs as an artifact, started with `gh workflow run` (#4767). Create the simulator as `scripts/ci/apple.sh` does (`sim-boot.sh --create-only`) and let
  `xcodebuild test-without-building` boot it: a `sim-boot.sh` boot on the runner waited out its 15-minute `bootstatus` deadline, while the iOS lane's
  Xcode-owned boot was ready in under 5 minutes. `simctl ui` needs a booted device, so set the look with launch arguments (`-ui.scheme dark`,
  `-UIPreferredContentSizeCategoryName`, `-AppleLanguages (en)`), one test per screen and look. Scroll by dragging from the window and read only the
  row you wait for: reading the frame of a row that scrolled out of the hierarchy fails and ends the test.

## When background measurement stalls, separate unfinished measurements from leftover pipes (2026-11-06, the previous tracker's #5766)

A performance batch stopping at one round does not mean the App is still measuring. Here the App's `frames-page-idle.json` and `frames-page-glide.json` had already been written, but the foreground measurement shell had exited; a leftover shell from the background mock still held the output pipe, so the parent batch's `grep` never received EOF and kept waiting.

- First check the process command, PPID, working directory, log timestamps and the JSON files in the App's Documents directory. If complete readings already exist, save them separately and record their source; do not rerun or overwrite them.
- Start the mock directly in the background of the current shell, save `$!`, and redirect stdin/stdout/stderr; handle this confirmed child process with an exit trap. Do not start a long-running service in a background subshell and then lose its PID.
- Before resuming, confirm the follow-up scripts have timeouts, failure conclusions and checkpoint skips. When leftover processes must be cleaned up, re-verify the PIDs; prefer TERM on this task's own mock so the parent process unblocks naturally. Do not kill by broad process names or ports.
- Hold `/tmp/playbox-sim.lock` for the whole simulator operation; set timeouts for both lock waits and individual measurements, with a definite result for success, failure and interruption. Near-zero or inconsistent before/after differences must not be written up as a significant performance gain.

## A UIKit focus probe is not user intent to start searching (2026-11-07, the previous tracker's #5766)

The grouping persistence tests passed, but the keyboard in the screenshots covered the page. After adding an assertion that opening the menu does not raise the keyboard, we found the keyboard appears when the menu opens, not after the choice is applied; changing button styles or isolating List cells does not fix it.

The cause was that the static search field's `textFieldShouldBeginEditing` also started a search before returning false. UIKit also probed input focus when opening a menu, and that side effect turned the probe into a real search. On iPhone the static input now starts searching only from an explicit tap or `accessibilityActivate`; the focus probe only returns whether editing is allowed. The invisible collapsed input does not participate in taps.

The regression tests cover: the menu does not raise the keyboard, an explicit tap can search and find results, closing and reopening the menu does not bring the keyboard back, and accessibility activation still starts a search. Status assertions alone are not enough; screenshots still have to be actually inspected before delivery.

## macOS bash 3.2 can report an executable failure as exit 1 under `set -e` (#4467)

The Mac-only `test_hub_restart_mac.py` fixture used an empty, non-executable `personad` file. After blue-green switching was added, `hub-systemd.sh` executed it before restarting launchd. With `set -e`, macOS bash 3.2 returned 1 for `"$f" … || rc=$?`, which the script interpreted as a failed switch, rather than 126 for an executable failure. Bash 5 returned 126.

Use an executable fixture that logs calls and returns the documented result: 0 for a successful switch, 3 for no edge to switch. Assert that success avoids launchd and that the no-edge case restarts only the hub agent, skipping node agents. Run this Mac-only suite on macOS; Linux CI skips it: `cd scripts/test && python3 -B -m unittest -v test_hub_restart_mac`.

## macOS awk and sed stop on bytes that are not UTF-8 (2026-11-10, #2722; #11250)

In a UTF-8 locale, `/usr/bin/awk` on macOS (version 20200816) stops at the first invalid byte sequence with `towc: multibyte conversion failure`, prints the record's raw bytes and exits 2; gawk and mawk on Linux read on, so CI never sees it. `install.sh` read every launchd file with awk, and vendors often ship binary property lists: each printed its bytes, and the Python tests reading the script's output with `text=True` crashed with `UnicodeDecodeError`. An awk that reads files it did not write runs with `LC_ALL=C`; plain substring matches mean the same in bytes. The Mac in hand may have no binary plist at all: the regression test writes one with `plistlib` (`FMT_BINARY`) into its own home.

macOS sed (`sed 's/^/  /'`) stops the same way, with `sed: RE error: illegal byte sequence` and nothing after the bad line: check-fast's summary showed no log tail for a failed check whose output held such a byte (#11250). GNU sed reads on, and macOS `grep -q` still finds a match on another line. A sed over a command's output runs with `LC_ALL=C` too.

## mawk holds a pipe's lines until 4 KiB or EOF (2026-11-19, #11017)

mawk, the awk of Debian and Ubuntu (and so most likely of the hosted Linux runners, which install no gawk), reads a
pipe in 4 KiB blocks and handles no line until a block fills or the input ends; `fflush()` only flushes its output.
macOS awk, busybox awk and gawk handle each line as it arrives, so a filter meant to show a line live works on a Mac
and stays silent on Linux until the producer exits: check-fast's "waiting for a go slot" line came out after the whole
wait. `mawk -W interactive` fixes mawk but other awks reject it. A filter that must react to a line at once reads it in
bash (`IFS= read -r`, which takes a pipe a byte at a time) and hands the rest to `cat`; check the live behaviour in a
Debian container, not only on the Mac.

## Import guards read source files, not `go list` (2026-11-06, #5814)

`go list -deps` resolves imports for the host's GOOS / GOARCH and no build tags, so a `server/internal` import in a `_darwin.go` file, a `//go:build public` file (release builds use the tags of `server/build-tags.txt`, `public` among them) or a `//go:build ignore` generator passed the plugin guard on Linux. A guard that must hold for every build parses each `.go` file's imports with `go/parser` (`parser.ImportsOnly`), whatever its constraints, and keeps `go list` as a second view of indirect dependencies, run for every GOOS / GOARCH pair the server ships and every set of build tags it is built with (with `CGO_ENABLED=0`, as the builds are made): an `_arm64.go` file is as invisible to an amd64 host as a `_darwin.go` file is to Linux, and a `// +build !public` line still counts.

Walking files has pitfalls of its own. Reviews of the former server/plugins/guard_test.go (now migrated to `server/internal/archguard/sdk_extension_guard_test.go`) found each of these: the first six let plugin or internal code into a binary unseen, the last two failed on code that is fine.

- The go tool leaves `testdata`, `_x` and `.x` directories out of `./...` patterns, but a package there can still be imported by its explicit path: scan them too.
- `filepath.WalkDir` does not follow a linked directory: a link to a plugin from `internal/` builds the plugin into the hub unseen. Check where every link to code leads, including into a nested module the walk skips (the go tool builds it as the server's through the link).
- A module prefix written with a trailing slash (`…/server/`) never matches the module's root package.
- A package in the directory that held the plugins (the former server/plugins directory itself) was a way around "only programs import a plugin".
- Go's `internal` rule limits only who imports the internal package itself: a package next to it can re-export it to anyone. Hold a program's whole tree to itself instead: no package outside `cmd/<x>` imports one of `cmd/<x>`'s, and no link from outside leads into it.
- A package the guard lets through by its path (the SDK) must be read the same way: a link or a tagged file in it reaches past the guard. Likewise a local `replace` or a `go.work` module is this repository's code under another path: judge `go list` results by `.Dir` as well as by import path, for local code only (the main module and directory replacements: a module cache may sit inside a checkout). A `replace` by a published version of this repository's own module has no local directory to judge: refuse it in go.mod and go.work. And since a published module could import a plugin by its path, the programs that run no plugin are held to `go list -deps` too.
- Decide what a directory is (a plugin's program or not) from its non-test files: a test importing a plugin is not linked into a program.
- Skip files whose names start with `.` or `_` (the go tool never builds them; editors leave lock files so named), but not directories so named.

## The i18n key scanner reads a function's constant in every function of its package (2026-12-01, #19368)

`TestEveryKeyIsUsed` (`server/internal/i18n`) collects the string constants of each package by name, function-local ones included, and does not see scope. #18804 added `const id = "execution-pools"` inside one function of `server/internal/assistant`; in another function, `i18n.T(l, "assistant-setup_suggest."+id, args)` builds its key from a parameter named `id`. The scanner resolved the parameter to the constant, read the call as the single key `assistant-setup_suggest.execution-pools` instead of the prefix `assistant-setup_suggest.`, and reported every key the prefix covered as unused: main went red, and the message said to delete keys the briefing still shows.

- When the test names keys whose caller is plainly still there, look for a new string constant in the caller's package whose name matches the variable the key is built from (`git log -S'const <name>' -- <package>`), before deleting a key or restoring code.
- Don't give a local string constant the name of a common parameter or variable (`id`, `key`, `name`, `kind`) in a package that builds catalog keys with `"prefix."+variable`; use the package's own named constant when one already exists, as the fix did (`executionPoolsModule`).

## Apple rename acceptance must distinguish test semantics, registered identity and upgrade versions (2026-11-07, the previous tracker's #6152)

- A bulk rename can turn a negative URL fixture into a valid link. First confirm the parser contract against the protocol, then keep the rejection assertion with a neutral other scheme and add a positive case for the canonical link; do not restrict legitimate opaque item IDs just to satisfy the old assertion.
- Reinstalling over the same Bundle ID is only the first step. The old and new test builds use increasing `CFBundleVersion` values to distinguish "files preserved", "ordinary preferences preserved" and "renamed keys or type conversions"; do not use parameters that clear pairing or re-inject pairing to prove first launch after an upgrade.
- Create the Shortcut with the old App first in the system UI, then inspect the persisted action's `AppIntentDescriptor.AppIntentIdentifier`. Do not search the whole record for the old namespace to identify the old type: the `BundleIdentifier` that must be preserved can match too. A test title only helps find the record; it cannot replace checking the action's identity.
- A mock with a one-time pairing code must not be reused across separate suites or light/dark rounds. Each pairing UI test group starts its own fresh mock; keep the original failure, then record the rerun result after fixing the isolation.
- The Debug main executable may be only a shell that loads `.debug.dylib`; when checking Swift types, look at the actual dynamic library too. Simulator entitlement information can live in the Mach-O `__entitlements` section, so empty `codesign` output does not mean entitlements are missing; release signing and production APNs still need separate checks.

## Scenarios through AppModel: make the model first, then hook up the test hub (2026-11-08, #1112)

`AppModel()`'s init calls `DemoHub.install()`, which points `APIClient.local` and `LiveConnection.makeLocal` at Demo Mode's hub. A test that hooks up its own fake hub first and then makes the model sends every request to DemoHub (`DemoHub miss: …` in the log), and some assertions still pass, which hides it. Make the model, then hook up the test's hub, and again for the new model a `relaunch` makes (`SyncDevice.connect`).

Two more from the same harness:

- The scenarios' times are fixed (`2026-01-02T…`), and the app ties a sent bubble to its transcript line partly by time. Lines the hub writes during a case get the time they were written (`SyncHub.writtenNow`).
- A failed message is placed before later ones by the whole second it was written (`ChatLines.placeFailed`). Two sends in a row in a test land in the same second, so the harness spaces sends more than a second apart, as typing does.

## Simulator screenshots for an agent's live reply (2026-11-09, #1309)

- `mock_hub.py` is one long module: `REVIEW` is the PR #42 review agent's session id near the top, and the `MOCK_REVIEW` block much later rebound it to a bool, so `/mock/agent_live` (MOCK_AGENT_LIVE) and the later fixtures that use the session id looked up `False` (the step answered with a 500 and a `StopIteration` in the mock's log). The flag is `GIT_REVIEW` now; give a mock flag a name of its own, and when a mock step fails, read the mock's log before the app's.
- `xcrun simctl status_bar … --time` on Xcode 27.1 takes only an ISO date with fractional seconds: `"$(date +%H:%M)"` and `…T10:24:00+08:00` fail with "Invalid, non-ISO date/time string"; `"$(date -u +%Y-%m-%dT%H:%M:%S.000Z)"` works and shows the local time.
- A notification permission dialog left by a launch without `-pairURL` stays over every later launch, also after the app is uninstalled. Restarting SpringBoard clears it without shutting the simulator down: `xcrun simctl spawn <udid> launchctl stop com.apple.SpringBoard`, wait a few seconds, then launch with `-pairURL` (or `personactl.py launch --hub`).

## A model made in a unit test starts with what the simulator last saved (2026-11-09, #1638, #1637)

`AppModel()` restores the last Dev snapshot (machines, agents, cards; `Library/Caches/state/dev.json`) and the outbox when the simulator's keychain holds a pairing, which any mock-hub UI test run leaves behind. A unit test that reads everything the model holds (the watch summary, all agents) then counts those too: it passes on a brand-new simulator and on hosted CI and fails on a used one. In the sync scenarios, a snapshot of 145 sessions pushed the case's chat out of the 40 newest that `AgentSync` plans, so its stall check never ran. The model also writes its own snapshot and outbox back over the app's.

- A test that only needs the model empty calls `forgetRestoredForTests()` after making it.
- A test that saves and reads back (a relaunch, the outbox) makes its models with `AppModel(stateFolder:)` on a folder of its own, and again on the same folder for the relaunch (`SyncDevice`, `OutboxRestoreTests`). That folder must also own the chat cache: deleting a shared cache at test startup cannot stop a previous model's queued save or prefetch from filling it again. Capture the immutable folder before asynchronous work, and use it for reads, writes and removal. The default app keeps its existing cache path and format.

To check that a failure is this, move `dev.json` aside in the app's data container and run the test again.

## Playwright's "visible" counts a drawer parked off the screen (2026-11-09, #1643)

- At phone width the web sidebar is a drawer moved off the screen with a transform, not hidden: `getByRole(…).filter({ visible: true })` and `isVisible()` still count its buttons, and a click on one waits out its timeout. Reach a control at that width from the page that shows it (the Agents page's New agent, `web/e2e/launcher-health.mjs`), or scope the locator to `main`.
- `?token=mock` pairs asynchronously: wait for something only a paired page has (`main textarea`) before setting `localStorage` and reloading, or the reload lands on the sign-in page.

- Real WebSocket nudge tests need observable ordering (#2297): wait until all input audio frames arrive and the answer reaches the app before sending a late caption. Answer text/result frames on receipt rather than after an arbitrary delay. A negative nudge assertion still needs its full observation window; watch incoming frames and fail immediately on an unexpected count, then check the count at the deadline. Do not replace a sleep with an unconditional timer wait or use `synctest.Wait` around real sockets.

- Tests that isolate the runtime home must clear both supported environment names through `compat.EnvNames`; child environments use `compat.ReservedEnv` to filter the reserved prefixes. Reuse the compatibility boundary rather than copying legacy literals into new test carriers (#2347).

- Manager hello also runs on Hub instances without an updater, including the mesh harness. Withhold node deployment until the policy reader is available; do not make hello initialize an updater or assume a startup opt-in overrides an unread persisted choice (#2616).

- In the mock hub's request handler, a local binding can shadow a module helper even in a route that never runs: delayed closures capture the local cell and fail before publishing. Name inbox records explicitly so the transcript item factory remains callable, and retain subprocess stderr when diagnosing missing asynchronous pushes (#2523).

## Inbox hand-off UI tests need the sample item and an unambiguous target (2026-11-10, #1846)

- `MOCK_INBOX_EVENTS=1` replaces the whole `INBOX` fixture list, including the sample mail `mail:acc1:t1:501` used by `NewConversationEntryTests`. Do not combine it with `MOCK_SOURCES=1` for those tests: the cached page may still open, but every `GET /api/v1/inbox/{id}` then returns 404. Check that direct GET before debugging the sheet.
- On iOS 27 a SwiftUI sheet need not appear as an accessibility `Sheet`; `app.sheets.firstMatch` can be empty while its Send button exists. An app-wide label `firstMatch` can instead hit the same Agent title in the inbox behind the sheet. Pick a unique visible fixture title, terminate the app after each case, and inspect the actual hierarchy rather than assuming the sheet type.
- The mock must implement the same single-item `POST /api/v1/inbox/{id}/done` route as the hub when a test asserts filing. A 404 makes `InboxStore` roll back its optimistic Done; polling cannot turn that into a pass. Reset the item before each case and poll the server after the successful send because filing is asynchronous.

- Presence tests wait for the existing state notification or report-request counter before checking the result (#2820). A negative observation keeps its entire window and fails immediately on an early result; it does not prove an unobservable internal wait has started. A wall-clock-seeded connection number needs a bounded check of that actual clock boundary, not a fixed startup delay.

- A hosted test can install its app and establish the test-manager session yet never receive a PID from the app-launch request (#2671). Keep that distinct from a test assertion or a later shutdown error. Compare launch options with a passing run before changing them: `wait_for_debugger=1` also occurs in successful XCTest launches. Capture only the owned synthetic app and simulator's launch metadata within the original readiness window, with bounded time and output. An empty or unavailable diagnostic does not establish a cause, and adding diagnostics does not prove the launch fault is repaired.

## Warm allocation measurements need one processor (2026-11-10, #3390)

- Disabling GC preserves `sync.Pool` contents but does not keep a goroutine on the processor whose private pool was warmed. A switch during a byte-allocation measurement can charge a cold JSON encoder's buffer growth to the operation. Measure an explicitly warmed steady state with `GOMAXPROCS(1)` during the window and restore it afterward, as `testing.AllocsPerRun` does. Check warm-up errors and retain the original byte limit; a historical extra-copy implementation measured by the same helper must still fail that limit. This isolates the measurement from processor migration, not from unrelated allocating goroutines: do not run these process-wide measurements in parallel.

## Measuring latency on the shared Mac (2026-11-10, #3067)

- The Mac other lanes build on runs at a load average of 100–260 on 20 cores. The same path's small-message round
  trip moved between 6 and 47 ms (p50) within minutes, and a hub redeploy by another lane can land mid-run (check the
  hub processes' `etime`). Compare by interleaving the variants, several rounds, medians, with the load average logged.
- A result from a loaded machine can reverse once it is quiet: at a load of ~400, asking for VNC updates early looked
  239 ms faster for typing (3 of 6 pairs); at 25–80 it was slower in all 5 pairs (median +81 ms). Decide on runs made at
  a low load, interleaved (ABBA), and say the load next to the numbers.
- Driving the real desktop (`server/internal/modules/screen-share/vncbench run`): other lanes' windows and dialogs open on top of yours at any
  time. Send a click, a wheel notch or a drag only where your own page is seen on the screen (vncbench's target
  checker), type only while your page says it has the keyboard, and bring your browser forward with `open -a`, never
  by clicking. A window's rounded corner clips a marker drawn in it: keep markers inset.
- An agent's shell is not the login session: the login keychain is locked there and `security … -w` exits 36 (no user
  interaction allowed). A secret the user stored in the keychain can't be read; use a 0600 file outside the repository.

## A test binary that is a container's PID 1 never reaps orphans (2026-11-11, #4363)

- `docker run --entrypoint <test binary>` without `--init` makes the test binary PID 1, and every orphan is reparented to it. Go waits only for the children its `exec.Cmd`s started, so a background child killed after its shell exited stays a zombie, `kill(-pgid, 0)` still finds its group, and process-group tests fail. On `main`, `TestSecretRunTimeoutKillsTheGroup` and `TestSecretRunTimeoutEndsWhatIgnoresSIGTERM` failed in a `postgres:18-alpine` container this way and passed with `--init`.
- Run such tests with `docker run --init` (Docker's own init, no image to pull), and compare with `main` in the same container before blaming a change.

## A throw-away HOME also hides the Go settings (2026-11-12, #5191)

- `testhome.Main` gives a test binary an empty `HOME`. The Go defaults hang off the home directory: the env file
  `go env -w` writes (`GOENV`, where settings such as `GOPROXY` live), `GOPATH` and so the module cache, and the build
  cache. A `go list` the hub's architecture guard started lost all of them, went to the default proxy with an empty
  cache and failed after a minute with only `exit status 1`, on `main` too, so it looked like someone else's breakage.
- `testhome` now resolves `GOENV`, `GOPATH`, `GOMODCACHE` and `GOCACHE` with the real home before swapping it and pins
  them. Anything else that reads the home directory for its own config (git, ssh, a CLI's login) has the same problem
  under testhome: pin what the child needs, or give the test its own config.

## A throw-away HOME also hides Docker's CLI plugins (2026-11-13, #6131)

- The Compose config checks run `docker compose` under a temporary `HOME`, so Docker reads an empty config directory and
  finds no `docker-compose` plugin where Docker Desktop and Colima register it (`cliPluginsExtraDirs` in the user's
  `~/.docker/config.json`). The checks skipped only on the text `is not a docker command`; Docker 29 prints
  `unknown shorthand flag: 'f' in -f` for the same missing plugin, so they failed instead, on `main` too.
- Don't detect a missing tool by one wording of its error: ask it directly in the test's own environment
  (`scripts/test/compose_cli.py` runs `docker compose version`) and skip with how to enable the check
  (`PERSONA_TEST_DOCKER_CONFIG`, `docs/operations/hub-update.md`).

## Swift 6.2 `swift test` copies `.xcstrings` without compiling `.lproj` (2026-11-13, #6258)

- Under Xcode 26.0 (Swift 6.2), `xcrun swift test` copies `Localizable.xcstrings` into `Bundle.module` as-is
  (`Copying Localizable.xcstrings`) without generating `.lproj` directories, whereas newer toolchains and `xcodebuild`
  (`scripts/app/mac-link.sh`) compile it at build time.
- SwiftPM tests that point a bundle override at `<language>.lproj` may need to compile `Localizable.xcstrings` on
  demand with `/usr/bin/xcrun xcstringstool compile`. The retired menu bar's `LinkTextTests.swift` demonstrated this
  fallback and its synthetic uncompiled-bundle case; its source is preserved in the history of the removed target.

## A throw-away HOME also hides the login keychain from codesign (2026-11-13, #6368)

- `codesign -s <certificate>` looks for the identity in the keychains of `$HOME`: under the temporary `HOME` the
  nodeupdate tests set in `TestMain`, a certificate that signs fine from the same shell says `no identity found`. The
  real-certificate test (`TestRealCertificateSigning`) sets `HOME` back to the user's home (`os/user`) for itself.
- And the keychain must be open to the process: run from a `Background` session (an ssh login, a terminal an Agent
  drives) codesign fails with `errSecInternalComponent`. Run such a test where the resident node runs, in the login
  session: a one-shot job in `gui/$(id -u)` (`launchctl bootstrap`, then `bootout`); `launchctl managername` says `Aqua`
  there.

- Every node-side package whose tests can bind Unix sockets (`server/internal/node`, `server/internal/nodecmd`,
  `server/internal/noderunner`, `server/internal/nodeclient`) must isolate `HOME` and clear `PERSONA_HOME` (plus its
  legacy alias) in `TestMain` (#28491, #28626). An unisolated `HOME` or inherited `PERSONA_HOME` lets `go test` bind
  and overwrite the live node's sockets in `~/.persona`; `node.New` takes only a version string and does not relocate
  the shared socket paths, and mutating a `Node`'s home field after construction does not move them either. Guard the
  test binary's environment and resolved socket paths directly (for example `TestNodeTestsRunUnderThrowawayHome` in
  `server/internal/node/test_home_isolation_test.go` and `testhome.Main` guards in `nodecmd` and `noderunner`).
- A temporary HOME does not keep a real node to its own transcripts (#8129). Besides its own config directory, a node takes the `CLAUDE_CONFIG_DIR` of every running claude process of the user (`server/internal/node/machineops/claude_dirs.go`), so an end-to-end check that runs `personad node --stdio` beside the developer's own claudes lists their transcripts too, read-only, and can match sessions it never made. Pick out the run's own sessions (by ID, folder or engine, as `integrations/paseo/e2e/run.mjs` does), or run the node with the session scope (`PERSONA_NODE_SESSION_DIR`, as `integrations/paseo/e2e/codex.mjs` does) when every session it should see is under one folder. Keeping the node from that scan is no fix either: tried for the Paseo e2e (an environment switch, since dropped), it changed the node's timing enough that races elsewhere (the node tying a message's echo before the runtime's list named its transcript, a check reading the list before the node pushed it after the bridge left) failed four runs in five on Paseo 0.15.4, where the same bridge with the scan on passed five of five.

## Fleet Live Activity tests need a live request and prompt waits (2026-11-18, #9693)

- `-showFleetSample needsYou` is only an initial DEBUG sample. A paired hub's next Fleet event or foreground fetch replaces it; the default mock's empty Fleet turns it into All Caught Up before the Lock Screen appears. For an action test, enable the mock's permission Fleet and take the interaction id from that response, so the resolve assertion names the request whose Deny is visible.
- The first Live Activities authorization prompt can appear after the Lock Screen wake, not before a single immediate `exists` check. Wait for either the activity's Deny or the system's Allow, answer the system prompt, and then wait for Deny. Clear any launch alert before Home, and keep the unlock teardown registered immediately after locking.

## Workspace naming review reproductions (#7100)

- Exercise a task save with Assistant defaults changed by another editor. Check the placeholder against the actual preview after the save, and keep the explicit draft separate from the refreshed saved baseline/revision. A failed follow-up read must not replay an acknowledged write or reset the preview computer/layout; include an empty computer choice as well as a different valid one.
- A lazily imported editor can still add first-screen bytes through shared modules and preload metadata. Keep the general repository API free of React and reuse the existing editor-owned request-context guard when that avoids an extra shared chunk. Compare a normal build with one fixed clean main; retain the startup budget and the guard's credential/manager lifetime checks.
- Tailwind's global stylesheet can also include utilities used only by a lazy editor. Keep that editor's unique rules in its own imported stylesheet, applying the existing utilities through a reference to the shared design tokens. This preserves its exact layout without charging those rules to every first screen.
- Seed legacy PRs in persisted task progress without first reading the repository API: that read imports them. Pause the synthetic Node after source capture and inspect the real PostgreSQL association set and import receipt. Naming already imports before capture; a link-only edit changes the association revision but not the selected preparation digest. Changing a selected ref must still conflict, and a saved operation must survive restart without resolving again.
- A Windows-looking `NodeContext` does not make a Linux process use Windows `filepath` semantics. Run the Windows-specific naming tests on Windows, or explicitly label any extracted lexical-path fixture and its substitutions. Cross-compilation checks compilation only. Keep settings syntax, target-native resolution, Node authorization and actual filesystem behavior as separate claims; never widen path permissions to make a host-mismatched reproduction pass.
- Windows namespace prefixes can make `filepath.Rel` reject an equivalent ordinary path as a different volume. Test both workspace and private-state spellings, including drive and UNC forms; a failed containment comparison is not proof that a path is outside private state. Naming rejects these namespaces rather than stripping their special semantics.
- A lazy settings subtree needs its own `PageBoundary` inside the surrounding settings page. Reproduce a chunk failure by blocking the browser's actual module request, then verify that sibling settings remain editable and their drafts can still save. Restore the resource and use the existing Reload action to verify recovery of the module and persisted rules; a mocked component or a JSX-shape assertion cannot establish that behavior.

- An export-only change in a deferred editor need not reduce the first screen. Measure it, revert an ineffective trial, and inspect the shared code that startup actually ships. Remove duplicated work there while retaining validation and request-lifetime guards; keep the original budget and verify the normal app/public build.

## Raw TCP test listeners get the port probe too (2026-11-19, #10659)

`TestProxyRouteCarriesTheLinkAndItsStreams` saw one more "direct attempt" than the link made. The extra connection was the
local node's port probe (`GET /`, `User-Agent: persona-ports`), which finds any new listener, plain TCP included, not only
HTTP fakes. A raw listener that counts connections (`gatedDirectListener`, `link/ssh_test.go`) now counts only those
that open with a TLS record (first byte `0x16`) and replays that byte before forwarding. Two traps on the way:

- The first guess, a Happy Eyeballs second dial for a name with both address families, was wrong. Read the stray
  connection's first bytes before explaining it.
- Wrap the replayed connection by embedding the `net.Conn` interface, not `*net.TCPConn`. Embedding the concrete type
  promotes `WriteTo`, which `io.Copy` uses instead of the overriding `Read`, so the replayed byte is silently dropped
  and every forwarded TLS handshake fails.

## A test repository's first branch follows the machine's `init.defaultBranch` (2026-11-19, #11017)

A fresh test repository's first branch is whatever the machine's `init.defaultBranch` says: `main` on one machine,
`master` on another. A test that then runs `git branch main` or `git checkout -b master` fails only where the setting
matches. Name the first branch (`git init --initial-branch=<name>`, or `git branch -M` after the first commit), and run
the suite with `GIT_CONFIG_GLOBAL` pointing at a file that sets `init.defaultBranch` to `main`, then to `master`.

## Signal tests: a command that outlives the wait, a runner that ignores the signal (2026-11-19, #11017, #11026)

- A test that waits for a signal to end a command must give the command far longer to live than the wait (#11017).
  `test_heavy_slot.py`'s command slept 20 s under a 20 s wait. A lost signal could not pass (the command then exits
  with its own status and catches nothing, which the test checks), but a timeout said nothing: the command never got
  the signal and was still sleeping, or it got it and its parent had not exited yet on a slow machine. Let it sleep ten
  times the wait, keep the wait generous, and on a timeout say which side stalled.

- A signal test passes alone and hangs when its runner started it with that signal ignored (#11026). A non-interactive
  bash starts its background jobs with SIGINT and SIGQUIT ignored, and `nohup` or a detached shell ignores SIGHUP; a
  signal ignored when a shell starts can never be trapped there, so the script under test never sees it. GNU `timeout`
  (coreutils 9.12 measured) passes an ignored SIGINT and SIGHUP on to its command and resets only SIGTERM, so a check
  run under it keeps them ignored. `test_check_fast.py`'s SIGINT and SIGHUP tests timed out when check-fast ran that
  suite (each check is a background job under `timeout`; 4 of 6) and passed on their own. They now start check-fast
  with SIGINT, SIGHUP and SIGTERM at their defaults (`preexec_fn`, as a terminal would), and one test runs them with the
  runner ignoring the signals (#11250). Do the same in a new signal test before blaming the change.

- A readiness marker's path exists before its write completes. `test_heavy_slot.py`'s synthetic command created
  `<ready>` with `open(..., "w").write("ready")`; when the test signaled as soon as the path appeared, the Python
  handler could run inside that write, and CPython discarded the handler's `SystemExit` and caught-file write, leaving
  the command asleep while the helper was correctly waiting (#14464). Publish such a marker with the tested signal
  blocked, restore the mask after the write, and keep a held variant in the regression to prove the signal stays
  pending. A delay after the marker hides the race; it does not fix it.

## A script started with its stderr closed (2026-11-20, #11250)

A caller can close a script's stderr (`2>&-`, some service managers). Every later redirection that copies it (`4>&2`)
then fails, and whatever the script runs that way does not run: check-fast's jobs all ended "no status". Worse, the
next file or pipe the script opens takes the free fd 2, and stderr writes land in it: macOS bash 3.2 leaves a process
substitution's pipe there (`lsof` shows fd 2 as a PIPE after `done < <(…)`), which hid the failure in a run whose plan
had used one. A script that copies stderr checks it at the start (`: 9>&2 || exec 2>/dev/null`) and goes on without
what it would have shown there.

## A delayed response test has to order the refreshes, not only their reads (2026-11-21, #10289)

`PushInterceptsTests.lateResponseCannotOverwriteNewerRead()` held the first `intercepts` *call* and let the second one
answer immediately, while the model keeps the answer of the refresh that *started* last (`revision` / `ticket`). Two
refreshes started with `async let` and a direct `await` on the main actor are not ordered against each other: the
second-started refresh can be the one that calls `intercepts` first, take the held answer, and then correctly win, so
the test failed as "Old" on the hosted runner and passed 30/30 elsewhere. Gate the refreshes themselves: start the
second one only after the first is holding its answer (yield from inside the fake, wait on an `AsyncStream`), then
release it. No sleep is needed, and the refresh meant to be stale always is.

- `xcodebuild -test-iterations N` repeats XCTest cases, not Swift Testing tests: with `-test-iterations 20`, Xcode 27.2
  ran this Swift Testing suite once ("Test run with 9 tests in 1 suite"). Repeat a Swift Testing suite by looping
  `xcodebuild … test-without-building` (about 20 s a run once built), and accept its `TEST EXECUTE SUCCEEDED`, not
  `TEST SUCCEEDED`.

## Hot-update reconnects must keep the watchdog armed

A reconnect handler can run before the deployment worker resumes. Never send an eager update
confirmation before reading the persisted hot-update intent: a replacement that omits its capability
must not fall through to legacy confirmation. Let the active worker own confirmation; after a hub
restart, resume the saved transaction and check its instance and complete Runner counts first.

## A page opened by a launch argument comes back over Persona's page (2026-12-01, #19500)

`-openShellPage <page>` and `-openAssistantPage <page>` are read by a debug `.task` on the Persona page's root, which
runs again each time that root appears: a page sent back to the root (a first message from Health or a space starts
there) is pushed back over it a moment later, over whatever the test waits for on the root. A test that has to see the
root after leaving the page opens the page from the sidebar, as a person does (`FirstMessageFailedTests`); a launch
argument is fine for a page the test never leaves. In the phone's sidebar drawer, New Chat and Settings float over the
list's last rows and the list cannot scroll them clear: pick a row higher up, and scroll by one of the list's rows, since
those foot buttons carry the sidebar's `assistant-sidebar` identifier too.

## A `.combine` element's text is listed twice (2026-12-01, #19633)

XCUITest (iOS 27.2) lists BeautifulUI's start error line over Persona's composer (`ShellErrorNote`: an icon and a `Text`
in an `HStack` with `.accessibilityElement(children: .combine)`) as one static text labeled with the line's words. Its
parts are still listed under it: the icon's image, and the `Text` as a static text with the same label. A query for
that label finds two elements for one line, so a count of the matches said the words twice where the page draws them
once (`FirstMessageFailedTests`, which checks that Persona's page says why once). To count the places a text is drawn,
count the matches that have no match inside them (`places(saying:)`); to find one, any match does.

## Making the web suite faster without changing what it runs (2026-12-05, #23131)

Every Vitest file runs in a fresh worker process, so anything a worker does once is done ~2,300 times. Three traps came
up while cutting that. Setting `NODE_COMPILE_CACHE` for the workers alone does nothing: Node writes the cache at a normal
exit and Vitest stops each fork with `SIGTERM`, so the cache never received jsdom's files; `web/src/test-compile-cache.ts`
writes it from an `afterAll`. `pool: "threads"` looked 6% faster in one run but failed 35 tests in 10 files: a test that
sets `process.env.TZ` does not change the time zone inside a worker thread, so forks stay. And a module that holds a big
string literal is not cheap because `JSON.parse` is fast: the 0.8 MB `client-rest` catalog cost about 70 ms per file to
fetch from the Vitest process and compile before parsing, so the tests' catalogs are read from a file (#23152). To find
such costs, time each step of the setup inside a worker and compare base, change, change, base on the same machine; the
summary's `setup` / `environment` / `import` sums show where the time went.

## A fake on PATH can skip the test that builds its fixture (2026-12-06, #24544)

`fakeSSH` in `server/internal/devices` puts a directory holding only a fake `ssh` on `PATH`. A test that called it
before `hubNodeBinary`, which builds a node with the go tool, skipped with "no go tool" on every machine, so its
expectation went stale unnoticed (its node had since become a resident one, updated over the update protocol, not
ssh). Build fixtures before replacing `PATH`, and read `-v` output for `SKIP` before counting a new test as run.

## Ten iOS UI tests red on `main`, none of them a regression (2026-12-09, #26638–#26642, #26693)

Every one had followed an intended change or never passed: the PRs that broke or added them said the native UI tests
were not run (#4333, #14667, #18144). Before calling such a red a regression, undo only the suspected change on the
same base and rerun the unchanged test. The traps that kept them red:

- **Flags come from the file's comments.** A run that starts the mocks itself reads a class's `MOCK_*` flags from its
  file's comments, the first value of each flag. A case that needs other flags than its class (the work line at the
  oldest end wants `MOCK_LONG_HISTORY=oldest`) gets a file of its own (`UnfoldOldestTests`).
- **The mock's MacBook agents belong to its second assistant** (`m-3fa21c`). With several assistants the Agents list
  shows the current one's only (#5587), so a test that looks for the review or widget agent there runs against
  `MOCK_MANAGERS=1` (`WorkflowUITests`, as `AgentsListTests`).
- **A finished turn's tool calls fold into its work summary** (#2753), the Workflow call's card with them: open the
  summary first. `-holdChromeOpen` only stops the chat's header folding by itself; a drag toward the newest still folds
  it, so measure from whichever top is on screen.
- **On a phone in the Separate layout** (what `launchPinned()` runs) the conversation menu is on the switch's Assistant
  segment (`shell-assistant`), not `persona-avatar`, and that menu's items reach the accessibility tree by name only.

## Cutting lines from a package's tests without changing a test (2026-12-09, #26573, #26784)

The `internal/assistant` root package's test lines may only go down (`TestAssistantRootOnlyShrinks`). Two ways took
lines out with nothing about the tests changed, each checked by a machine rather than by reading:

- **Layout only.** Runs of one-field-per-line keyed literals share lines, then `gofmt`. Compare the file's Go token
  stream before and after (`go/scanner`, newline semicolons counted as semicolons, comments left out): identical
  streams prove no test content moved. About 350 lines came out of nine files this way.
- **Shared setup.** When a new test's subtests repeat their scaffolding, helpers take it, and the assertions stay
  word for word. Fully reverting the fix the test guards may not compile (another test in the file calls a function the
  fix added), so break the fix in a few specific ways instead and check that the original tests and the compacted ones
  fail exactly the same subtests under each break.

## Mock hub time zones on Windows (2026-12-15, #32456)

The meeting, recording-minutes and to-do board mock suites passed on Linux and failed on Windows, with clock times 8
hours off or the mock hub dying at startup. Three causes, each worth knowing on its own:

- **No IANA zones without `tzdata`.** `zoneinfo` reads zones from the OS on macOS and Linux; Windows has none, only the
  `tzdata` package, and without it every zone is unknown, `UTC` included. A fallback for an unknown zone (the meeting
  clock's UTC) then stands in for every zone, silently. `tzdata` is in `scripts/ci/requirements.txt`, and the mock's
  zone lookups go through `zone_info`, which raises `TimeZoneDatabaseMissing` when no zone at all can be read.
- **`pip install --user` does not reach the mock hub.** The suites start it as `python3 -I mock_hub.py`, and `-I` skips
  the user site, so `tzdata` installed with `--user` helps the test process but not the hub it starts. Install the
  requirements into the Python that runs the mock: a venv first on `PATH`, with a `python3` in it, works.
- **`time.tzset` is POSIX-only, and a `TZ` set before it leaks.** The minutes fixture tests set `TZ=Asia/Shanghai` and
  then called `time.tzset()`, which raised on Windows before the `try` that puts `TZ` back. Every mock hub the rest of
  the run started inherited that `TZ`, which the Windows C runtime reads as UTC, so tests in other classes were off by
  the machine's offset. The tests now set the mock's `MINUTES_ZONE` (the hub's archive zone) instead; in-process code
  that needs a zone should take one, not change the process's.

## Comparing Go test and vet runs across two worktrees (2026-12-16, #33426)

`scripts/ci/merge_verify.py` reruns tests on the merged tree and on base to tell new failures from old ones. What made
that comparison lie:

- **A rerun with `-skip` is a different run.** Skipping a test that is already red on base also skips whatever state it
  leaves behind, so a new test that fails only after it (an order-dependent failure) passes the rerun. Recheck the
  full package exactly as the first run ran it.
- **In plain `go test` output, "passed" and "never ran" look the same.** Only failures are printed, so a panic in an
  earlier test (or in a goroutine, or an `os.Exit`) that aborts the binary makes every later test look fine. Use
  `go test -json` and require the test's own `pass` event; a test with a `run` event and no `pass`/`fail`/`skip` never
  finished.
- **Reruns that share `TMPDIR` or `HOME` pass tests that fail in every fresh CI job**: the first run leaves the file
  the second one needs. Give each run its own empty directories, and point `GOTMPDIR` at the new `TMPDIR` too:
  `t.TempDir()` creates its directories under `GOTMPDIR` when it is set, so a fresh `TMPDIR` alone still shares them.
- **`go vet` replays cached results by content**, with paths relative to the tree that produced them: base's vet of a
  file identical to the merged tree's can report `../../tree/server/x.go`. Compare diagnostics by path relative to
  each tree's module root.
- **A test already red on base can hide a new failure in its own body.** Compare its failure lines too, ignoring
  numbers (line numbers move, counts and timestamps change) but counting repeats, and only trust a line the merged
  tree prints twice and a base run of the same package never prints.
- **Test names are not unique across packages, and text output cannot be split reliably.** Two packages'
  `TestGuard` outputs add up unless failures are keyed by package, but splitting text at summary lines breaks as soon
  as a test prints one (a nested `go test`'s `ok  \t<pkg>\t0.001s`, a table row `ok \trow1`), and a panic after
  `--- FAIL:` is not indented, so it falls outside the test's block. Use `go test -json`: every event names its
  `Package` and `Test`, test2json only takes framing the testing package marked as framing, and a panic inside a test
  is that test's output.
- **With `go test -json`, a test that never finished is the crash signal.** The binary runs verbose, so a subtest's
  `fail` arrives before a later `os.Exit` or goroutine panic kills the binary: the parent and the crashing test keep a
  `run` without `pass`/`fail`/`skip`, and a goroutine leaked by an earlier test panics inside the next test. Check
  unfinished tests (and a `panic:` printed outside any test, as by `TestMain`) as well as failed ones; a `-skip` of
  the base-red test that started it hides all of these.
- **A test that really execs a program that exits 0 ends its package as `ok`, with no unfinished test.** The program's
  exit status becomes the test binary's, and test2json gives the final `pass` to the test that was running. The only
  sign is that the package has no result of its own. One such test in `internal/hub` stopped the package at 319 of
  3,121 tests and hid an earlier failure. `h.slot, h.upd = slot, newUpdater(h)` caused it: `newUpdater` runs before `h.slot` is set,
  so it kept the real exec. `scripts/ci/server-shards.py` now fails such a run. Go itself panics on `os.Exit(0)` inside
  a test, but has no guard for an exec.
- **A `go` command can leave a process behind that recreates its `HOME`.** With telemetry in its default local mode,
  every `go` command starts a detached telemetry child (output to `/dev/null`, so it does not hold the caller's pipe)
  that nothing waits for; if it runs after the caller removed a temporary `HOME`, its `os.MkdirAll` creates
  `.config/go/telemetry/...` again. A fast-failing `go build` plus quick cleanup leaked the directory most often. Write
  `off` to `os.UserConfigDir()/go/telemetry/mode` in a throwaway `HOME` before running `go`; the `GOTELEMETRY`
  environment variable is ignored.

## Display-only conversation marks (#33332)

Adding a click handler in a test only proves that action discovery works. A mark can expose a feature
without a handler, and a row can switch its existing icon based on membership without adding a view.
Exercise both changes on the shipped row builders. Keep a style-only edit in the same test so that a
broader detector cannot pass by flagging every icon change.

## A subpackage test that imports the root compiles the root once more (#34675)

Go builds the assistant root once for its own tests and once more for every subpackage whose external tests import
it, because those tests are linked with the subpackage's test variant. At about a million lines each extra variant
is a full compile in every test build of `server/internal`. Keep those tests in `<subpackage>/integration`, a
test-only package next to the subpackage; the compiler then resolves the root once for all of them. `briefingadapt`
still needs its in-package test scaffolding (`NewInstalledTestRunner` and the fakes behind it) extracted before its
tests can move.

## A guard that reads the whole server: measure before sharing its syntax trees (2026-12-27, #44270)

`internal/archguard` took four and a half minutes, and type checking was not the main reason. More than half was one test
running the nested extensions' own tests one after another, and most of that was one extension waiting for its files to reach
the disk: the same test binary took 58 s on disk and 12 s in memory. A CPU profile shows none of this, since a
process that waits uses no CPU; compare each test's elapsed time with the CPU time the run used first.

- The server is 6.5 million lines, so keeping every file's syntax tree for all guards costs gigabytes. `sourceScan`
  (`source_scan_test.go`) instead reads and parses a few files at a time and hands them over in the walk's order, so
  findings keep their order.
- Give `sourceScan` a text filter (`mentions`) only when the guard looks for identifiers, which Go writes one way only. A
  string can be joined from several literals, so the to-do table's guard parses every file.
- A regular expression over the whole tree can cost more than parsing it. Look for its fixed text first.
- Ask `go list` once (`serverImportGraph`) and follow the imports in the process; one run per package adds up.
- `TestDomainLayers` stays serial: it and `TestDomainTyped` hold the most memory, and side by side they took the package
  from 2.9 GB to 5.3 GB.
- A panic ends the run early and makes it look fast. Compare the list of tests that ran, not only the time.

## An exit report is not the end of the runner (#44195)

A runner reports its CLI's exit first, then writes its exit evidence and removes its files. Since #43165 the node passes
that report on at once, and a stop that returned on it left the runner writing under `run/runners` while the test
removed its home: `shortTempDir cleanup: … directory not empty`. How often depends on the disk, since the evidence is
synced: none in 150 runs with `/tmp` in memory, one in ten on ext4. A stop that promises the process is gone therefore
waits for two signals, `exited` and then `cleaned` (`ReportExit`, `StopAndWait`), and a process stays among
the live ones (`EachLive`) until the second. To hold a real runner between the two in a test, connect to its control socket and
say nothing: it waits for that controller before it cleans up (`end_runner_test.go` in
`server/internal/node/integration/sessionops`). A longer run on a fast disk proves nothing.

## A cache saved only after a pass can never start (2026-12-28)

The hosted server jobs saved their Go build cache under `if: success()`. From nothing, `go vet` alone outlasted its 600 s
and the test shards their limits, so no job passed, none saved, and the next run started from nothing again: all 28 server
jobs of four daily runs restored no cache. Raising limits (#28111, #28119) did not end it, since the tree kept growing.

- Go's build cache is addressed by content, so a failed or stopped run's entries are safe to keep: save under `always()`.
  A `go vet` stopped after 60 s left 657 of about 1,140 compiled packages, and the next run compiled only the other 484.
- A cache nobody hits is silent. Look for `Cache not found` in the restore step before tuning anything after it.
- Go caches compiled packages, never a linked test binary. A `go test -list '^$'` to warm up links every binary and the test
  run links it again; `go list -export -test` compiles the same and links nothing.
- Checks and tests in one job hide each other: `node` and `other` ran no shard at all in those four runs, because a check
  before it failed or timed out each time. In the same way one unformatted file ended the build lane before it compiled
  anything, so the lane checks formatting last.

## Desktop Link receipts: the sanitizer reads any `/…` as a path, and load starves the group observer (2026-12-31, #8724)

`sanitize()` in `desktop/scripts/link-real-common.mjs` treats every `/` that starts a run of path characters as a local
path, wherever it sits. A digest key `setup/setup.html` became `setup<path>`, two such keys collided and
`sanitizeJSON` refused to write the receipt; `persona-setup://app/setup.html` became `persona-setu<path>`. Record such
facts as booleans (`fromSetupPage`) or path segments (`["bin", "persona-link"]`), never as slash-joined text. Sanitize
each record once: a second pass reads an earlier `<run>/home/…` as the new path `/home/…`.

`runCaptured`'s owned-group check is a fresh Node process that scans `/proc`, bounded by `closeGrace` (default 1 s).
At a load average of about 500 on 96 cores, it was stopped before its first scan, so `git rev-parse` reported "owned
process group was not observed empty" with no remaining PIDs. Give captured commands a generous `closeGrace`. An empty
group answers at once, so normal runs are not slowed. A failure with no `remaining` list is the observer, not a leak.

## The real-Link check's expectations come from the host (2026-12-31, #51565)

`persona-link status` asks `systemctl` only where `/run/systemd/system` exists, so a host without systemd sends the
double no call. Derive expected calls from that fact; never fix a count. To test the branch here,
`xvfb-run -a bwrap --dev-bind / / --tmpfs /run/systemd -- node desktop/scripts/link-real-smoke.mjs` hides systemd.
On a loaded computer `git status` of the whole tree outlasted 60 s and was stopped, so give captured commands room.
A relative `WAYLAND_DISPLAY` names a socket in `XDG_RUNTIME_DIR`: an isolated environment that keeps one must keep both.
