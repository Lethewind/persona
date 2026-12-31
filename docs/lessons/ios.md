# Lessons: iOS

Pitfalls, odd behavior and the decisions made at the time (formerly "Lessons" in `CLAUDE.md`; index in `docs/lessons/README.md`). Add new lessons to the relevant section, or create one if none fits.

## What the Persona page read and landed while parked (#51159)

A Core Task's to-do view is derived on the device (`CoreTaskViewBuilder`) and carries `next_change_at` over from an
earlier view. The views' timer read the whole list at each such moment: three reads for each one already past, which
no read could move, and the moments started over after every launch. With more than 1,000 to-dos each read is five or
more pages. The timer now counts only views the hub filed itself (`TodoStore.timedMoments`).

A landing of such a list rebuilt the index, the quiet set and the followers in `todos.didSet`, and the superseded starts
on the next ask, all on the main actor. It is now prepared off it against the list held when it began, and only swapped
in (`TodoStore.landPrepared`); a list or views changed meanwhile are prepared again on the main actor, as before.

`.contextMenu` content runs in the body holding it, so a sidebar row's Delete… worked out every conversation
protection for each row it drew. The menu and its preview are built by a view of their own (`SidebarDeferredContent`), and the rows drawn in one turn of the main actor
share one `AssistantConversationRemoval`, which works the protections out once per assistant and only for a row whose
own facts allow deletion; the confirmation asks `canDeleteAssistantConversation` again.

## SSH routes belong to pairings (#49981)

Two hubs behind separate SSH tunnels can advertise the same loopback URL. Use the stable local pairing ID
and the original address together to resolve a request. Rebuild that scope from the saved pairing on read.
A pairing probe needs its own route until adoption. When closing a tunnel, capture its local URL before
stopping it and remove only the matching route. Test both connection orders and stale closes after reconnect.

## Run History and Main Chat selection (#49815)

The Assistant tab stays selected for every run conversation. Its selection alone cannot drive the drawer’s
Main Chat highlight. Compare the full session key and test the displayed conversation with the chat probe.
Reselecting the same key leaves the transcript mounted, so returning to the newest message needs a one-shot
scroll request. Keep a search result’s explicit message target when it uses the same sidebar callback.

## A chat page can show another chat than the one it was opened with (#50237)

`ChatView.switchTo` changes the chat in place and leaves the navigation path alone; `AppModel.chatSwitched` remembers it by
the chat the page was opened with, so a rebuilt tree shows the same one. Anything that then asks for that first chat finds
the path already right, or builds a new page that starts on the other chat: a notification or an Inbox question landed on
the wrong conversation. Opening a chat by name goes through `AppModel.askedFor`, and a page that lists chats clears
`chatSwitched` when it comes back, as the Agents list does. A new way to open a chat needs the same call.

## A later page is as old as the first one (#51496)

The hub freezes a paged list with its first page, so what a cursor brings is from then, however late it is asked for. The first page
of a `since` read is current, and the pages after it are from that moment. Code that lets the newer word win must take the age of
the first page, not that of its own request: an old page of the Bots list ended a block that had come in between. The same list has
a second way in, all rows at once (`SessionListQuery.legacy`). What is done with the rows of a page belongs in both.

## A raw string inside another can keep a source check from ending (#50237)

`scripts/test/test_apple_state_initial_values.py` pairs quotes by a regular expression. A fixture such as
`#"…\#(x.map { #","k":"\#($0)""# } ?? "")…"#` puts it out of step for the rest of the file, and then a string with
many backslashes makes it backtrack without end. CI only lists the suite as failed, after its time limit. Build the inner part in a `let` or a small function first,
and run the check on the branch: Fast Guards does not.

## What a switch between the shell's pages redraws, and what a UI test adds to it (#5438)

Both pages stay built, so a switch should only move them. Measured with `-perfCounts YES`, one switch ran the composer
bar's body about 30 times, the Agents list's 3–4 times and the chat page's 2–3 times. Four causes, each a general trap:

- **A window frame in `@State`.** `frame(in: .global)` changes on every frame a page slides. Kept in `@State` (the
  composer's "+", for the panel it opens), it redraws its view on each of them, menus and text field included. Keep a
  frame only an action reads in an unobserved object, or go by sizes that a slide leaves alone (the row's width, the
  page's). A named coordinate space set on a `List` is not seen from its rows: they fall back to the window's.
- **`@Environment(\.dismiss)` on a page.** SwiftUI makes a new `DismissAction` when the presentation around the view
  changes, and a page going behind or coming back counts. Declare it in a small view that stores it (`DismissReader`).
- **Observed values read for a side effect.** The Agents list read the app's tab, the strip's `moving` and the chat on
  screen in its body to decide whether it is out of sight. A clear view in its background reads them now.
- **An `@State` initial value that reads observed state.** It is evaluated in the parent's body, so the parent follows
  it: `ShellView`'s read of the app's tab made `RootView` run on every switch.

`let _ = Self._printChanges()` in a local build, with the app's console from `xcrun simctl launch --console-pty`, names
what changed for each run of a body. It is only sometimes exact about which observed key path it was; the counts are.

A list row has a view graph of its own, which works its size out again on each frame the row moves on screen. A
`ViewThatFits` in a row measures every candidate each time: wrap the candidates in `MeasuredOnce`.

**XCTest costs the app main-thread time.** `element.tap()` and every `waitForExistence` take an accessibility snapshot
of the app on its main thread: 55–70 ms each with the `assistant` perf suite's data. In
`PerfAssistantTests/testTabSwitchAssistantAgents` they were about three quarters of the main thread's busy time
(`sample` during the test), and several of the test's hitches came while nothing moved. Measure an animation with the
app switching on a cue (`FrameProbe.switchPages`, `testTabSwitchAssistantAgentsByCue`) and the test only sleeping; keep
the tapping test for the tap's own path.

## An inactive scene opens no hub socket, so no hello arrives (2026-11-24, #13849)

A simulator app driven by `personactl` with a system prompt up (Photos, notifications) or no visible Simulator window
stays `inactive` (`personactl state` shows `appState`). It reads the hub over HTTP, so pages fill in and the runtime CLI
says `online`, but it never opens its WebSocket, so no hello arrives and nothing gated on hello features changes:
the mock's log has no `GET /api/v1/ws` from the app. Answer the prompts (or grant them with `simctl privacy` before the
launch) and check `appState` is `active` before taking a screenshot of hello-gated UI, such as a module the hub turns
off (`MOCK_HUB_MODULES`).

## CI's temporary distribution keychain must be in Xcode's search domain (#14263)

`security find-identity <temporary-keychain>` proves only that the protected identity imported into that file. It does
not make it visible to `xcodebuild -exportArchive`, which searches the default keychain domain. A candidate reached
`** ARCHIVE SUCCEEDED **` and then failed export with `No signing certificate "iOS Distribution" found` even though the
export options correctly selected `Apple Distribution`. Add the temporary keychain with `security list-keychains -s`
while retaining every existing path; pass each printed path as one argument, not a whitespace-split list, so paths with
spaces cannot select another identity. Never fall back to an ad-hoc, Debug or alternate certificate. Verify the formal
archive **and** export, then entitlements, and keep TestFlight processing as a separate result.

## A hosted release config must carry every value the local one did (2026-12-08, #25892)

The first TestFlight build archived by the hosted iOS release workflow shipped an empty `PersonaPushRelay`:
`ci_release_config.py apple` builds the config from protected values and had no `app.push_relay`, which the local
config of every earlier release carried. Nothing failed. The archive, export, upload and TestFlight processing all
passed, and the phones that installed it told their hubs they had no relay, so the hubs dropped it and background
pushes stopped. An empty build setting is a valid build setting. When a release moves to another source of
configuration, check every value the App reads from Info.plist against the old build (`plutil -p` on both
archives), and give each value the App cannot work without a release check that fails on empty
(`scripts/release/check_push_relay.py`), not only a key in the generated config.

## What a development build redid with nothing changed (2026-11-19, #10713)

`scripts/app/sim.sh` rebuilt more than the change it was run for (`docs/operations/testing.md`, "Development builds"):

- **A script that runs on every build and edits a built file makes every task that reads that file run again.** "Stamp
  the commit" (no dependency analysis, so it always runs) edited the built Info.plist in place on every build, so on
  every unchanged build App Intents' training step read it again (Xcode 26.3), and a signed build signs the app again.
  Declaring the plist as the script's input only orders the script after the task that writes it; no declaration makes
  an in-place edit free. Without the edit, the built plist kept its time through every unchanged and one-file build.
  The stamp now runs in Release only (an archive builds from clean anyway) or when a build asks for it
  (`PERSONA_STAMP_COMMIT=YES`). The opt-in overlays that edit the plist the same way (`apple/siri-calls.yml`,
  `apple/meta-wearables.yml`) still cost a signature per build while they are on.
- **An XcodeGen include can add to `project.yml` but never take anything out of it.** Dictionaries merge, arrays append,
  and `project.yml`'s own values are merged last, over every include's. A later include's `key:REPLACE` replaces only
  what the includes before it merged. So what a switch must be able to remove lives in an include that is always on
  (`apple/watch-and-share.yml`), and the switch's include, right after it, replaces those dependencies with nothing
  (`apple/lean-dev-build.yml`); an include after the switch (Siri calls, Meta glasses) keeps its own.
- **`enable: ${VAR}` is false while `VAR` is unset.** XcodeGen leaves an unknown `${VAR}` as it is, which is no boolean.
  A switch can only be on when set, so the whole project has to be what an unset switch gives: CI, release and every
  script that has never heard of the switch get it.
- **Xcode leaves in place a watch app it no longer embeds.** After the watch dependency goes, `Persona.app/Watch/` from
  the last whole build stays in the app and is installed with it (Xcode 26.3; the share extension's `.appex` did go).
  `sim.sh` removes both before a lean build.
- **A hash of files that names their absolute paths is one checkout's.** `shasum -a 256 <file>` prints the path after
  the hash, so `native/app-core/scripts/build-apple.sh`'s input hash held each worktree's root and no worktree could use
  another's build. Hash `< <file>`, name each file by its path in the checkout, and add what the environment changes
  about the output (SDKs, `RUSTFLAGS`, deployment targets) before sharing the result.
- **Sharing a compiler cache does not make absolute paths interchangeable.** Xcode can show the checkout under
  `/tmp` while a local Swift package reaches the scanner under `/private/tmp`. Map the real worktree path for both
  Swift and Clang, and map external build and package directories too. Check hits from a second clean worktree, not
  from reusing DerivedData (`docs/operations/testing.md`, "Shared Xcode compilation cache", #48777).
- **A slice-only framework in the worktree breaks the next build for another platform.** After `sim.sh` asked for the
  Rust core's simulator slice only, Xcode building for a phone or "My Mac (Designed for iPad)" stopped with "no library
  for this platform was found in PersonaCoreC.xcframework", which reads like a broken build. Every way the builder leaves
  a simulator-only framework now says to run it with no flag first, and the docs that send people to Xcode say the same.

## One recorded seen does not mean every paged list has read it (#12770)

The open chat's exact read can prove a seen mark before the Agents window reads again. Dropping the mark there lets the window's older row flash Unread. Keep the recorded mark for 15 seconds, hold only rows with the pre-open `seen_at`, and end it at once on new activity. Retry filters are not enough: the ordinary chat-visibility path also sends, so it must skip a recorded mark while preserving the direct send of an already-seen chat with no settling mark.

Page-carried counts need the same boundary. Publish `SessionListPage.counts` with the IDs of the rows in that answer, adjust Unread / Just finished only for held rows in that set, and leave standalone counts alone. Ask `with_counts` only on first / initial `since` reads; a cursor continuation keeps the first answer's counts. A filtered root cannot adopt the page's state-filtered counts without shrinking the other quick filters, so it keeps the separate all-state count read; filtered sections use their coupled counts. Invalid optional counts must fall back to that separate read without discarding valid rows.

## A machine's heartbeat used to tell every reader of `machines` (2026-11-18, #10231)

A busy hub pushes the machines with a new `lastSeen` all the time. `AppModel.machines` was replaced on each push, so
every body that read `machines` for anything ran again: a chat's subtitle (#1337), the Agents list (#1495), and after
#9623 every Agents row, whose long-press menu read the machines (for Screen) in the row's body. `.contextMenu { … }`
and `Menu(content:)` run their content when the view holding them runs its body, not when the menu opens. The first
two were fixed where they read; the third came in through a new reader, about twice the main-thread time of the list
under pushes. Nothing looked wrong in a single frame, and the typing and scrolling perf tests did not show it.

Now the rule is in the model: a list that differs only in `lastSeen` is stored without telling who read `machines`,
and what shows `lastSeen` reads `lastSeen(_:)` (`NamedMachineTests/aHeartbeatDoesNotTellWhoReadTheMachines`). The Agent
menu's facts are built only by `AgentActionMenuReader` (their initializer from the model is `fileprivate`), so a row or
header cannot observe what its menu reads. `RenderBudgetTests` has a `heartbeat` push with a budget of 0, run by hand
with its mock hub (hosted CI runs no UI tests).

To find such a cost, `sample` the app's main thread on an optimized build while the mock hub pushes
(`/mock/churn`), with no UI test attached, and look for row bodies (`KeyedRow.body`) under the push. The typing perf
tests are mostly XCTest's own work (`UIKeyboardTaskQueue`, accessibility snapshots), so a regression in them is not
the app's until a sample says so.

## Scroll perf tests: which page did the test actually measure (#8824)

`PerfAgentsTests/testAgentChatScrollLongHistory` opens its chat, after a fresh install, in one of two states: with the
session list in, the real page of a working agent (title, tabs, status, live work line, Stop), or without it, a generic
page ("对话", no tabs, nothing live). The first reads about 50 ms/s of hitches, the second about 25, whatever the build.
Once loaded its chat fits on one screen: the swipes scroll little, but each one folds and unfolds the header
(`-holdChromeOpen` only stops the fold after 3 idle seconds), so the number is mostly what the header's fold costs on a
working chat, not a long scroll. A fix to the header fold (#8793) was merged on an A/B whose "after" runs all happened to
open the generic page; it was reverted. Since #8828 the test waits for the session's own title in the header and
relaunches (up to three times) until the real page is there; about one run in five still never gets it and fails.

Before trusting a before/after: take a screenshot during each run (`xcrun simctl io <udid> screenshot`) and check both
builds measured the same page; sort runs by state before comparing. Also: Time Profiler leaves about nine samples in ten
of a lazy list's scroll without an app frame, and the SwiftUI instrument does not record on the simulator; a local build
with a switch per suspect part, measured alternately, attributes the cost instead. Builds or CI on the same Mac during a
run move the numbers more than most fixes; log the load average with each run.

## A lazy chat list needs geometry-driven XCUITest scrolling (#17853)

At accessibility text sizes, `exists` can be true while the plan is still outside the lazy list's rendered viewport, and
`isHittable` can become true during a scroll animation whose captured frame is already different. Full swipes in one
direction can also skip the card completely. Bring the title into view, then use bounded short drags in the direction
given by the control's actual `frame` until it sits in a safe part of the viewport; wait for the scroll to settle and
check the title, every required control and the action again before capture. An XCUITest exit of zero is not a substitute
for looking at the resulting light/dark and default/largest-text images.

## A reversed range traps on the audio tap's thread (#7740)

A TestFlight iPhone crashed with `EXC_BREAKPOINT` (`brk 1`) on the recorder's input-tap queue, an `NSLock` and a
collection's uniqueness check in its registers. Hub transcription's ring (`MeetingAudioRing.append`, under the uplink's
lock) recorded what fell out of its 60 seconds as `lose(max(start, acked)..<newStart)`; once the hub acknowledged audio
inside the 60 seconds held, which it does every 5 seconds while streaming, the lower bound passed the upper and `..<`
trapped: every streaming hub-mode meeting about a minute in. `..<` and `...` check their bounds in Release too. Where
positions come from two clocks (the tap's and the other side's acknowledgements), compare them before making a range,
and test the ring full with an acknowledgement inside it, not only behind it.

## A recording keeps the app under iOS's background CPU limit (#9108)

A TestFlight iPhone's hub-mode meetings stopped one and two minutes in, in the background, with no crash log and the
Dynamic Island still counting. iOS had killed the app ("cpu usage … Process killed", 80 % over 60 s, not frontmost):
a chat the app had open was prewarming its rows (`ChatView.prewarmRows`, a detached utility task) and one user message,
a relative path ending in a hash, sent `PathRefs`'s pattern of then (#8911) into exponential backtracking. In the
foreground that is a busy thread nobody notices; a recording keeps the app running in the background, where the same
thread gets it killed, and the recording ends at its last finished segment (`RecordingLibrary.recover` at the next
launch writes the end). Find what spun from the system's CPU report: symbolicate against an archive of the same commit,
and when the UUID differs (other build paths), check that every return address follows a `bl` to the next frame's
function before trusting it.

- Start row prewarming with `tabActiveTask` so hiding a retained tab or leaving the active scene cancels the work.
  A recording can keep the process alive after both events.
- `NSRegularExpression` has no time limit and a cancelled task doesn't stop a running match; text from messages goes
  through `BoundedRegex`, whose `.reportProgress` enumeration stops at a deadline.
- A killed app can't end its Live Activity, so a running recording's activity has to be told it is still running.
- The system's CPU and memory kills leave no `Persona-…` crash log: ask for the `cpu_resource` or `JetsamEvent` entry
  under Analytics Data instead.

## A freeze only the device has: sample it on the device (2026-11-22, #12318)

An iPhone Duo froze, then was killed (`0x8BADF00D`, scene-update), when Persona was dragged from split screen to full
screen while an Agent's reply streamed. The report's one main-thread stack was SwiftUI layout under the live resize
(`_computeMetricsAndCrossFadeInLiveResize` → the transition's alongside block → `layoutBelowIfNeeded`), with no app frame.

- **Hours on simulators did not reproduce it.** Duo fold / unfold / turn and an iPad's windowed live resize all
  finished; no simulator has both the phone idiom and an in-place live resize.
- **Measure main-thread CPU, not wall time, on a loaded Mac.** At load ~130 the watchdog's "blocks" of several seconds
  were the thread waiting for a core. `ps -M -p <pid>`: the first row is the main thread; its STIME and UTIME are the
  7th and 8th columns (reading the 6th and 7th dropped the user time and made every change look free).
- **The report's CPU line says loop or wait.** "Elapsed application CPU time" close to the 10 s window means the main
  thread spun; it did here.
- **What found it:** a Debug build whose main-thread watchdog keeps sampling while blocked and appends the stacks to
  Documents (they survive the kill), pulled with `devicectl device copy from --domain-type appDataContainer`. A
  second build logged each `UICollectionView` layout pass and each cell's self-sizing while blocked (swizzled, never
  committed). The block lasted 88 s, then a CPU-limit kill. The log showed the sidebar's Agents `List` given a
  different frame on every pass (331.67 / 72.3 pt left safe area, then 322.67 / 81.7, a three-pass cycle), cell heights
  unchanged, `AssistantSidebar` re-rendering each time: a value written from layout moving the layout (P7).
- **The fix, checked the same way.** The line the rows stand on (`rowsLeading`) is measured inside the list and pads the
  head and the main row above it; under the Duo's side safe area it briefly read 89.67 pt. The head and main row now
  take the column's width and no more, and the write is guarded against echoes (`LayoutEchoGuard`). On the device the
  drag no longer blocked, and the guard never had to refuse a write: the cap is what broke the loop.
- Symbolicate system frames from Xcode's DeviceSupport copy (`…/iOS DeviceSupport/<device> <os>/…/Symbols`) with
  `atos -l <__TEXT vmaddr>` and `vmaddr + offset`; Objective-C UIKit methods resolve, Swift internals of SwiftUI do not.

## A device's freeze report names its build: check it before reproducing (#9173)

An iPhone Duo froze scrolling up an Agent chat, at the same answer each time, until the watchdog killed it
(`0x8BADF00D`). Hours of simulator runs with the conversation's own items (layouts, text sizes, devices, live replies,
an optimized build) never froze, because they ran today's code: the two `.ips` files showed the main thread in ICU
under `PathRefs.textRefs(in:)` ← `AssistantRowText.init` ← `AssistantText.body`, the pattern #8911 had fixed that
morning, and the device ran a Debug build from before it. The answer in view wasn't the culprit either: the lazy list
lays out the next row past the screen, and the message above it had model names in code spans
(`org/long-ascii-name-v1`, no extension), each tried 2^n ways.

- Ask for the report (Analytics Data, `Persona-…ips`) and the build (Settings › About › Diagnostics › Build) first.
  The frames date the code too: `textRefs(in:)` has had a deadline argument since #9128.
  `git merge-base --is-ancestor <fix> <build>` says whether a fix is in it.
- In a pattern run over message text, alternatives inside a repetition must not take the same character, and a
  `[^x]*` scan started from every opener on a line is quadratic: past a few thousand characters, scan by hand with
  the next closer's position worked out once (`PathMarkdown.protectedRanges`).

## A Debug build on an iPhone has a 1 MB main-thread stack (#6735)

A Debug build installed on an iPhone crashed every time it opened on Agents: `EXC_BAD_ACCESS` in the main thread's stack
guard, with Swift runtime metadata frames on top (`swift_getTypeByMangledName`, `_swift_getKeyPath`) under
`View.listSectionSpacing` in `AgentsList.styledAgentList`. Those were only the last ~26 frames; the stack had gone to the
page's own frames. Unoptimized, a function reserves a stack slot on entry for every opaque (`some View`) intermediate of a
modifier chain, and each intermediate holds everything before it, so the slots add up like a triangle: `observedAgentList`
reserved 422 KB on entry for its ~45 modifiers. The device's main thread has 1008 KB (the crash report's
`vmRegionInfo`); the simulator's has 8 MB, and Release specializes and reuses the storage, so neither the simulator, CI
nor TestFlight showed it. Measured with `StackPeak` in the simulator: the page's first render reached 941 KB before
the fix and 448 KB after; the Assistant page went from 906 to 573 KB and a conversation from 665 to 467 KB (#7309).

- Erase a long chain in a few places (`AnyView(...)` at the stage boundaries): each segment then starts small. An erased
  type is the same on every update, so identity and state stay. The same tool as the Mac's cold-start split
  (`docs/lessons/macos.md`). Erasing only the big view at the bottom of the chain helped little (941 → 747 KB): the
  modifiers' own storage (bindings, closures, ids) made most of the triangle.
- A crash in the stack guard with runtime frames on top: count the frames before reading it as recursion. Few frames
  mean big frames; look for the app's functions underneath, and measure where the stack goes (record the stack address
  at a few points) rather than guessing.
- `StackPeak.measure` (`apple/PersonaTests/StackPeak.swift`) paints the unused stack, runs the render, and finds the
  lowest word overwritten. Keep a page under half the device's stack (512 KB). Measure a page cold (alone in its test
  process): the first render also builds the Swift runtime's type metadata, ~100 KB more than a warm one.
- Where the stack goes, exactly: put a guard page at a set depth below the render (`mprotect`) and a SIGSEGV handler on
  its own stack (`sigaltstack`) that walks the frame pointers and prints each frame's size with `dladdr`'s name. The
  deepest path is often not the one a crash report shows (#7309: the conversation's footer, not its page getters).
- Two checks keep it there. `MainPagesStackTests` renders every main page in the simulator (Debug) and fails one over
  512 KB, naming the page and the depth; pages over it today have a ceiling there that may only go down.
  `scripts/ci/apple_stack_frames.py`, in the apple lane after the Debug device build, fails a view function whose fixed
  frame is over 64 KB (baseline `scripts/ci/apple_stack_frames_baseline.json`, only down). The second cannot see slots
  sized at run time, which caused this crash; the first can.
- A check failed: measure where the stack goes (above), then cut the chain that holds it with `stackSegment()` or
  `AnyView` at its stage boundaries, and lift heavy members (a big struct, a binding to a big value) out of the chain
  into a view or modifier of their own. Lower the ceiling or the baseline in the same change when a page or function
  improves; never raise one.
- A change to a main page's rows runs `MainPagesStackTests` too. #28789 added one section and one row to the sidebar's
  list (a heading, rows, and a button with 15 modifiers, drawn in two places) and took the sidebar from 668 to 751 KB
  and the shell, which draws it in its drawer, from 619 to 716 KB; its run had no `MainPagesStackTests`. The row as a
  view of its own (it holds only its two values in the list's chain) and the section ending its segment brought them to
  669 and 622 KB (#28975).
- Growth spread over many changes has no culprit commit to bisect (#36129: the session page crept from 511 to 574 KB
  and the sidebar from 670 to 688 KB). Measure the frames instead: re-arm the guard page one step deeper on every hit
  and keep the last walk, which is the deepest path. The sidebar's list held every section unerased (its `body`,
  `whole` and their builders 55–157 KB each); `ChatView.mainFooter`'s column read `session` about twenty times, and
  unoptimized each read of a property returning a big struct (`Session` has some 150 fields) keeps its own copy.
  Reading it once, with two closure-making items moved out, took that frame from 224 to 153 KB. Ending each list
  section's segment, reading the session once and moving the footer's closure-making branches into functions of their
  own brought the sidebar to 252, the shell to 498 and the session to 496 KB. The
  deepest path moves as one is cut (here to the composer's notes, then to `ChatLines.flatLines`): probe after each round.

## The async `URLSession.download(for:delegate:)` never reports progress (2026-12-21, #37542)

- **What happened**: every download of a file to the iPhone read its progress from the task delegate it gave the async `download(for:delegate:)` (`urlSession(_:downloadTask:didWriteData:…)`). The bar of a 300 MB video stood at its start until the whole file was there. A standalone 40 MB download with a Content-Length got 0 calls on the iOS 27.0 simulator and on macOS; the same delegate on a session's own `downloadTask(with:)` got 179.
- **Rule**: the delegate passed to the async `download(for:delegate:)` is documented for life-cycle and authentication callbacks, and the download callbacks never reach it (measured; the other async methods were not). For progress, make the task yourself (`session.dataTask(with:)`, `task.delegate = …`, `resume()`: a task delegate set that way gets every `didReceive data`, and challenges still reach the session's delegate), or watch `countOfBytesReceived` of the task `urlSession(_:didCreateTask:)` hands you.
- **Testing it**: a URLProtocol stub that calls `didFailWithError` right after `didLoad` loses those bytes before the delegate sees them; let it pause first, as a network would.

## A closure as a lock's whole state grows on every read (2026-11-22, #12624)

A TestFlight iPhone with Developing Persona on crashed in the stack guard of a URLSession delegate-queue thread: ICU and
Foundation frames on top, under `DevRecorder`, under two reabstraction thunks for
`(NSURLSessionTask, NSURLSessionTaskMetrics) -> ()` that alternated down to `@objc HubRedirects.urlSession(_:task:didFinishCollecting:)`.
`HubRedirects.finished` kept its closure as the bare state of `OSAllocatedUnfairLock<(@Sendable (…) -> Void)?>`.
`withLock` passes the state `inout`, and a function type in a generic's storage sits at the most general abstraction.
So Swift copies it into a concrete temporary and writes it back on return, wrapped in two more thunks, on a read
(`withLock { $0 }`) too. Each finished request read it once, so each request made the next call two frames deeper.
A few thousand requests in one launch made a call deeper than the thread's 512 KB, and the crash landed wherever the
stack ran out.

- Never make a function type (or an optional, or a tuple holding one) the whole state of `OSAllocatedUnfairLock`,
  `Mutex` or any other generic `inout` container that is read often: put it in a struct
  (`struct Observer { var finished: … }`) and read the field. Measured with Xcode 27.2: bare state, 1,000 reads add
  ~80 KB to one call, at `-Onone` and `-O` alike; in a struct, nothing. `HubRedirectsObserverTests` checks it.
- MetricKit's call stacks drop the repeating middle of a deep stack. Two frames alternating with nothing between them,
  under an `@objc` delegate thunk, can be a chain of closures rather than recursion in the code.
- No dSYM for the build (the archive was not kept): a Release rebuild of the same commit gets another UUID, and its
  addresses drift by tens of KB, so `atos` gives plausible wrong names. Use it to find the neighborhood, then match the
  structure: which module's code is there, functions that sit next to each other, the calls each return address
  follows. Then prove the mechanism by disassembling the rebuild and with a standalone repro.

## Keep a control's accessibility identifier off its surrounding container (#7033)

A SwiftUI container's `accessibilityIdentifier` can replace the identifiers on a nested `Menu` and `ScrollView`, while the buttons inside the scroll view keep theirs. The Agents capsule looked correct and its filters remained queryable, but its grouping icon was exposed under the capsule's identifier instead of `agents.grouping`. Put identifiers on the actionable controls, not on their surrounding capsule, and test both the menu's identity and its fixed frame after a horizontal drag.

## Headings that must line up across a list's sections (2026-11-19, #10551)

The Sidebar layout's Agents heading sat 12 pt further below Persona Chats than Persona Chats below Pages: the list's
default section spacing came between the Persona rows' section and the Agents' one, and the Agents heading's own row was
a 44 pt frame around its top padding with its words centred over its buttons. Hidden headers and separators do not remove
that gap; `.listSectionSpacing(.custom(0))` on the section before it does. Give headings that should look alike one
box (`SidebarHeadingBox`) and keep a heading's buttons out of its height, then measure the rows (`XCUIElement.cells`),
not the headings' own elements: a SwiftUI button that is a row's only element reported the whole 52 pt cell, its
neighbour with a tally its 44 pt label.

## A bar button's color goes on its label, not on the button (2026-11-17, #9653)

In an iOS 26 toolbar, `.foregroundStyle(Color.primary)` on a `ToolbarItem`'s `Button` is ignored: the bar draws the button's label in the app's tint. Settings' ✕ carried that modifier from 11-01 and still showed in the orange accent. Style the label inside the button (`Text(…).sheetBarLabel()`, `ThemedIcon(…).sheetBarLabel()`, as `SheetClose` does). The system's own close button (`Button(role: .close)` with no label) is no way out of this: it draws its ✕ in the tint too (blue on the extension Update sheet, 11-17). Check a bar's colors in a screenshot, dark included, not in the code.

## A UIKit field keeps the text size it was made at (#10165)

The Agents search field is a `UISearchBar`'s own field in a representable. It takes the size of its words as it is made,
and UIKit's `adjustsFontForContentSizeCategory` then follows only a change of the field's own text size. The field in the
list's row is made at launch, before `RootView` caps the window at xxxLarge (`WindowTextSize`): at the system's AX5 it
drew 53 pt words in its 44 pt capsule while its size, and everything around it, was already xxxLarge, so nothing ever
told it to change. The field that floats up while searching is made later and was right, which hid it. A UIKit text
view in a representable sizes its font itself on entering a window and on every text-size change, from its own trait
collection and under a named cap (`AgentsSearchField.Holder.fitText`); check it at the largest size with the app
launched there, not only after a page is opened again.

## A UI test cannot see a label that is cut (#9121)

The Agents capsule drew a filter that was neither chosen nor in the strip's middle as its first two characters and an ellipsis (「工作…」), while VoiceOver and `XCUIElement.label` read the whole name: the button carries its own accessibility label, so the drawn text is not in the accessibility tree and a UI test that asserts labels passes whatever is painted. A width check does not catch it either, since three Chinese or Japanese characters and two characters with an ellipsis take the same room. Guard what is drawn by its pixels: `FilterCapsuleTests` renders a chip and the bare name with `ImageRenderer`, crops both to the ink and compares them, after checking that the comparison tells 「工作中」 from 「工作…」. Screenshots in every shipped language are the other evidence.

## A UI test's burst of typed Chinese can be lost; a person's typing and a paste are not (2026-12-08, #26013)

An eight-character Chinese comment typed with one `typeText` in the Feishu doc comments sheet reached the field as its
first two characters and nothing more, and the recording showed the keyboard going down: it looked like the box losing
a user's typing. A build logging the field's every text change, its focus and its appearing showed a single change,
from empty to those two characters, with no focus change, no field rebuilt and nothing reverted; the same words typed
one character every 0.5 s, English at 0.3 s a character and a whole sentence pasted from the edit menu all arrived
whole (the chat's box, the same `LarkComposer`, kept the burst too). XCUITest sends a whole string as one synthesized
event, which a heavier page can lose past its first characters. Type Chinese in a UI test one character at a time and
wait for the field to hold what has been typed (`XCTNSPredicateExpectation` on `value == …`,
`FeishuDocCommentsTests.typeSteadily`): a condition, not a longer sleep. Test a user's "many characters at once" with a
paste (`UIPasteboard.general.string` set in the test runner, then the field's Paste menu item), asserting every
character arrives. Before calling lost typing a product bug, log the field's text changes and compare a burst with
steady typing.

## Words cut off by a clip still take touches, over the rows below them (2026-11-13, #6645)

- `.clipped()`, `.clipShape` and `.mask` hide what is drawn, not what takes touches. A long message folded with
  `.frame(height:)` + `.clipped()` still lays all of its words out, and the ones past the fold kept taking touches.
  The chat's list is drawn upside down (newest first, flipped back), so an older row is drawn over the newer rows under
  it: the message from another session folded to three lines (`LineFold`) took the taps meant for the work line right
  under it, which never opened, and its long-press recognizer took the long presses on the answer under that, so the
  card lifted instead. A message of about 2 KB can hide a screen of words.
- Anything that cuts its content off by a clip takes `.contentShape(.rect)` right after the clip (`BubbleFold`,
  `CardFold`, `LineFold`, `ReplyQuote`). Leave the words' accessibility alone while doing it: wrapping them in
  `.accessibilityElement(children: .contain)` made the lifted copy of an open card (`MessageLift` combines a short
  message's elements) read only its sender and Collapse, without its words.
- Prove it with a touch at the row's own spot, not by its element: `WorkLineUnderFoldUITests` taps and long-presses
  each row under a folded message (mock `MOCK_PEER_FOLD=1`). An element-based tap can't tell what lies on top.
- Reproduce with the reported shape. Hidden words take touches only where their text lies: a fixture whose folded
  message hid a bulleted list let the taps through between its items, and the work line opened on the unfixed build;
  one English paragraph, as reported, took every tap. Get the shape from the real session (kinds, order, sizes; never
  its words) before deciding a report does not reproduce.

## An edit menu needs the selection's rect, not just a point (#6005)

- If `UIEditMenuInteraction.presentEditMenu(with:)` gets only a `sourcePoint` and its delegate has no
  `editMenuInteraction(_:targetRectFor:)`, the system doesn't know how tall the selection is or where its handles are.
  In the lifted message it put the menu just under the selection's top edge, covering the selected word and its end
  handle, so the handle couldn't be dragged. Return the selection's rect, clipped to what shows and padded for each
  handle's knob (the start handle's above the first line, the end handle's below the last). The system then places
  the menu above that rect, or below it when there is no room.
- To check this in a UI test, a DEBUG value reports the selected lines and the handle views
  (`UITextSelectionHandleView`) in window coordinates. Compare them with the frame of the edit menu's items.

## Selecting the words of a long lifted answer (#5291)

- A `LazyVStack` opened at item N in a scroll view still lays out items 0 and 1 first, then walks the items between
  them and N, all in the first frame. To lift item N without that cost, give the items above it fixed-height
  placeholders on the first frame and swap in the real ones on a later frame (`AnswerPartsLift`), keeping the pressed
  item where it is on screen while they arrive.
- `.task` and `onAppear` run inside the frame that shows the view, not after it. To defer work to a later frame, use a
  display link and skip one tick (`LiftFrames`).
- A text view that doesn't scroll sets its text container's height to its own frame height whenever its frame is set,
  so its last line is dropped when that line's spacing hangs below the frame. Keep the container unbounded in
  `layoutSubviews` (`LiftUITextView.keepsAllLaidOut`). A UI test comparing its lines to the chat's catches the missing line.
- Making a UIKit view inside SwiftUI the first responder costs tens of milliseconds whatever the view holds: SwiftUI's
  focus bridge walks the hosting view's whole responder tree. The first text selection after launch also loads
  TextInputUI (the cursor glow), and the first edit menu loads the Translate service. Measured in the simulator, the
  two loads were about 30 ms each. Start the selection in a later frame than heavy text layout, and show the edit
  menu one frame after that, so the costs don't add up in one frame.
- To see what fills a long main-thread block, read the watchdog's backtraces in the frame report the UI test
  attaches. They show which step of the frame the block was in before you add any tracing.
- TextKit 1 can keep a stale end for a line it laid out once and then breaks elsewhere (here: wrapped on its own,
  then where the chat's lines break, through `shouldBreakLineByWordBeforeCharacterAt`). The glyphs are drawn in the
  right places, but `boundingRect(forGlyphRange:)` of the line's new last glyph is a zero-wide box at the line's right
  edge. Set the breaks before anything lays the words out, and remember that setting a `UITextView`'s
  `attributedText` can lay it out then and there: work the breaks out from the new string and set them before
  assigning it (`LiftUITextView.render`). When the breaks still change after a layout, invalidate all of the glyphs
  (`resnap`); it costs no more than the relayout. On macOS the stale box appears only after something measured the
  old layout, and only invalidating every glyph clears it. A command-line repro built with `swiftc` for the iOS
  simulator and run with `simctl spawn` did not show it there, so check the fix in the app.
- A selection handle's knob hangs past the selected lines: over the first, under the last. When a text view is
  exactly as large as its words inside a SwiftUI view, a touch on the knob lands outside it and the handle can't be
  dragged. Make the text view reach past the words (`Theme.Lift.handleReach`), with a matching
  `textContainerInset` that keeps the words where they are.
- A UIKit copy of MarkdownUI's text must use MarkdownUI's sizes, not the text style's. MarkdownUI scales its size like
  `@ScaledMetric` relative to body and rounds it to a whole point: 22 pt at xxxLarge, where
  `UIFont.preferredFont(forTextStyle: .body)` is 23, and 48 at AX5, where body is 53. Its list markers take at least
  1.5 em, plus the `Label`'s 8 pt gap. At the default size both match, so only a large text size shows the copy
  wrapping onto more lines than the chat (#6552, `ReplyText.Look.replySize`, `ReplyMetrics.markerRoom`). Compare the
  line counts in `-showLiftLines` at xxxLarge and AX5.
- The place between characters nearest a press can be after the pressed character. Looking the word up forward from
  there takes the next word, and Chinese has no space to stop it. Look it up on the side the press is on
  (`LiftUITextView.place(nearest:)`, #6552).

## A lazy grid never makes what it does not show (#4073)

- `LazyVGrid` and `LazyVStack` make an item only once it comes near the visible part of their scroll view. A preference,
  `GeometryReader` or `onGeometryChange` on an item that never comes into view never reports, so "not measured yet"
  lasts for good.
- The new conversation's welcome reports where its first suggestion cards end (`WelcomeFold`), and the shell caps
  Needs You over the composer below that (`NeedsRoom`). At the largest accessibility text sizes the greeting and the
  paragraph filled the page and the cards stayed below it. The grid never made them, and Needs You showed every row it
  had (three and "N more") over the welcome.
- A few items that must be measured wherever they are go in a non-lazy layout (`Grid`, `VStack`). The shell's four
  cards are a `Grid` now. The main chat's welcome measures nothing and keeps its `LazyVGrid`.
- Reproduce with `-UIPreferredContentSizeCategoryName UICTContentSizeCategoryAccessibilityXXXL` on an ordinary iPhone
  simulator; no iPhone Duo is needed.
- An XCUITest query builds the app's accessibility tree, and that makes a lazy grid make its items off the page too. A
  test that first waited for Needs You saw one row without the fix: the query had made the cards, and their fold capped
  it. `testNeedsYouAtTheLargestTextSize` lets the page settle without asking for anything, and counts the rows at its
  first look.

## A grid's cards are only as tall as what they hold (#38461)

- `LazyVGrid` sizes a row to its tallest cell but leaves every cell at its own height, at the row's top (`GridItem`'s
  alignment). More's cards ended up 5 pt apart in a row at the default size and 6 pt at xxxLarge.
- SF Symbols at one font are not one height: Meetings' people were 5 pt taller than Overview's grid at `Font.title`. A
  count's capsule (`CountBadge`) hangs below a title's line in a first-baseline `HStack`: with the symbols in one
  frame, the cards with a count were still 1 pt taller.
- Equal rows: a layout that offers each cell its row's height (`ExtensionColumnsLayout`, `EqualColumns`), and a cell
  that fills it (`.frame(maxHeight: .infinity)`, a `Spacer` between head and foot). Equal cards across rows: a symbol in
  a fixed `scaledFrame`, a capsule that hangs over its line (negative vertical padding as big as its own).

## A split's posture belongs to SwiftUI (#4206)

- **Don't set what `NavigationSplitView` sets.** SwiftUI writes the `UISplitViewController`'s `preferredSplitBehavior`,
  `minimumSecondaryColumnWidth` and `presentsWithGesture` back on every update. A representable that reached the split and set
  them started a tug: each set laid the split out, the layout updated SwiftUI, SwiftUI set its own back, 5–11 times a second
  on a turn. A Debug build on the open iPhone Duo ran past the scene-update watchdog (0x8BADF00D, 10 s). Say it to SwiftUI
  instead: the detail column's least width is `navigationSplitViewColumnWidth(min:ideal:)` on the detail content, and SwiftUI
  sets `minimumSecondaryColumnWidth` from it (`SplitPageMin`).
- **A column and page at the edge of fitting never settle.** With a 320 pt column on the Duo upright (349 pt left for the
  page) and the system's own least page width, UIKit put the column away and back on every pass, 728 times in 290 s on the
  simulator, and the chat was laid out again each time. Give the page an explicit least width
  (`Theme.Size.splitPageMin`), so the decision is never borderline.
- **A turn's sizes do not arrive together.** As a turn lays the split out, SwiftUI's geometry and the split's own bounds
  change at different moments, and the split's change of columns can come before either. Before keeping a person's choice,
  check both (`SplitColumnState.fitsBeside`). In the Separate layout the tab not shown is turned too, and its size is not
  read until it shows: keep nothing for a split that is not in a window.
- **The app switcher's snapshots lay a backgrounded app out in the other orientations.** The watchdog's stack shows
  `-[UIApplication _performSnapshotsWithAction:…]` → `_createSnapshotContextForScene`. Don't write UserDefaults or change
  layout state there (`scenePhase != .active`). `StoredValue` writes only a changed value: a write wakes every `@AppStorage`
  view, whatever its key, and waits on the preferences daemon. A key a launch argument sets is written still: the value
  read is the argument's, and skipping the write left an earlier test's stale value for the next launch without it.
- **Watching a column's geometry costs a frame each time it goes or comes.** #4853's margin read each column's top safe
  area with `onGeometryChange` on the column itself. On the iPad that laid the column out once more, its list's rows too,
  as it went and as it came: about 40 ms of main-thread time in an extra frame at each fold's end and show's start. A
  transform that returned a constant still cost the same, so the cost is the observation itself, not the state writes.
  Watch only where the value is used, from a clear view behind the column whose `if` comes and goes (`readsSafeTop`): an
  `if` around the modifier on the column would rebuild the column's content as the Duo turns, losing its scroll position and view state.
- **Finding which change costs a frame.** Line up `deltas_ms` / `busies_ms` with the cue to find the frame that grew.
  Then put temporary DEBUG launch-argument switches in one optimized build, one switch per suspect piece. Each test run
  turns one piece off, and the piece whose removal brings the frame back to main's is the cause. Split a switch that
  covers several pieces into finer ones before fixing. A `sample` diff of the two builds only says that SwiftUI layout
  grew, not whose.
- **Finding such a loop.** A temporary per-second count of view bodies and of the split's column changes, with
  `Thread.callStackSymbols` on the first few changes, printed to stdout (`devicectl device process launch --console`) and to
  the app's `tmp/` (`simctl get_app_container … data`). It names the loop in one run; the watchdog's crash report only shows
  where the main thread happened to be.
- **The open Duo simulator in Device Hub.** Folding switches only in Device Hub (`simctl io … screenConfig` cannot).
  `XCUIDevice.shared.orientation` does nothing there, and Simulator.app's rotate items are disabled. Device Hub turns it
  with ⌘← / ⌘→ (osascript to System Events, to Device Hub's window for that simulator), each a quarter turn from where it
  is. XCUITest's synthetic drags do not reach it either; a mouse drag in its window does (`CGEvent` left-button events at
  the screen's place in the window, found from `screencapture -l <window id>` and the device's bezel).
- **With Xcode 27.3 a UI test folds and turns the Duo itself** (#7682): `XCUIDevice.shared.hinge?.angle` (radians: `.pi` open,
  0 closed), then `orientation`, on the simulator. `.portrait` is the open Duo on its side (951 × 669 pt), `.landscapeLeft` upright.
  A sidebar column folded by one run stays folded in the next: uninstall the app between runs that look for the column.
- **A view SwiftUI hosts has no safe area, and `UIView.LayoutRegion` read on it is wrong** (#7682): in a `UIViewRepresentable`
  behind a page, `safeAreaInsets.top` was 0 where the page's was 82, and the top bar's region ran on under the clock. Ask the
  enclosing view controller's view for the layout guide and the insets (`StatusBarRow`).

## Tab selection and targeted opens are different navigation intents (#5641)

- An Agent pushed on Assistant's stack still uses the dev chat view, which writes the shared last-opened Agent marker.
  Returning to Assistant does not clear that marker. A lazily built Agents page can therefore restore the card's Agent
  on its first appearance; a previously built Agents page can retain its own detail path instead. Check both paths.
- A regular-width split sidebar's `NavigationLink(value:)` can own a selection independently of the bound detail path.
  Clearing that path closes a code-opened Agent but not necessarily an Agent opened by a sidebar row. On iOS, route
  those Agent links through the bound path as well; decide from the parent page's layout (`ownsTop`), because the
  sidebar itself can read compact. Test native-tab reselection and switching back after a row tap, not just after a
  launch link. Do not rebuild the whole list to erase this selection and discard its local state.
- Reset the Agents path and restore marker only at an explicit tab-selection boundary, not in the general tab router:
  notifications and links use that router too and must still open their exact Agent. Reselection needs a generation,
  because the selected tab's value does not change. Deferred restoration/reset callbacks must check that generation and
  leave newer targeted requests to the existing stable-stack opener.
- A test proving that the strip says Agents is not a list-root test. Also assert its navigation root and that no Agent
  title is in front. Keep the mock task and its Agent under the same assistant: the generic multi-manager mock puts
  some computers under a different assistant, so the dispatch fixture explicitly defaults to one manager.

## Settings requests must capture their scope (#5236)

- Renaming a section does not scope a merged list. Filter connector/extension rows by the captured assistant, and name
  that assistant on reads, previews, consent and mutations. A default (`nil`) is a captured choice too: it must not
  inherit a later picker value. Keep explicit manager-bound deep links bound to their owner.
- A remembered pick must apply before the roster returns, or opening settings during launch can read another assistant's
  data. Distinguish a confirmed legacy-roster 404 from a transient failure; compatibility may suppress the request header
  without erasing the user's saved pick.
- A reusable Settings row that already wraps itself in Section needs an unwrapped variant when moved into an existing
  scope group. Nesting Sections produces a different grouping instead of retaining one group.
- Check existing icon identifiers, not just symbol literals, before adding a vocabulary token. Pairing was already a
  registered meaning; QR scanning is a different one. Run the icon vocabulary and token ratchets after moving code.

## Draft growth and caret following are different jobs (#5650)

- A keyboard-visible viewport percentage is not a reliable six-line draft cap. The former 22% policy commonly selected three lines on phones; iOS now uses its own six-line token, separate from Mac's unchanged eight-line cap.
- Geometry updates are not typing. Calling `scrollRangeToVisible` from every height change overrides a person's manual reading position. Layout settling only clamps an out-of-range offset; caret following belongs to text/selection changes, and deferred work must stay tied to the same text view and yield to a later manual scroll.
- A full-page editor needs a dedicated controls row before its text. Navigation toolbar placement alone does not guarantee the text view starts below the controls. Check both appearances with the keyboard up and down.

## Colors inside the user's bubble come from the bubble as drawn (#5204)

- Persona's main conversation draws the user's message in the new layout's pale box (`Theme.ChatBox.user`, primary words) whatever the style, while `StyleSpec.userBubbleText` and `deepensBubble` describe the style's own bubble. Quote and comment blocks picked their colors from `deepensBubble` alone, so every colored-bubble color (Coral, Lavender, Teal, Clay, Island) drew white blocks on the pale box (about 1.35:1), and Island in dark drew near-black ones on the dark box. Anything placed in the bubble reads `Theme.UserBubbleInk.of(spec, boxed: layout.on)`, the same value the bubble's fill comes from.
- A veil of the words' color as a block's fill lowers contrast on a colored bubble: white words on white 12% over Coral were 4.3:1, and the 82% summary 3.4:1. A colored bubble's block takes a black shade (as `Theme.deepening`), and its words stay at full strength (82% fell to 4.45:1 on an avatar's honey bubble).
- Text on a tinted fill needs a composite test (DESIGN_SYSTEM.md 6.3, item 7): lay the fill over the bubble's top and its deepened bottom before measuring (`StyleSpecTests.whatSitsInTheUsersBubble`).

## What a VNC client can count on from macOS Screen Sharing (#3075)

- ClientCutText reaches the Mac's pasteboard only as the legacy `com.apple.traditional-mac-plain-text` type, without `public.utf8-plain-text`: AppleScript's `the clipboard` reads it, `pbpaste` and Terminal do not, so a ⌘V after it pasted nothing. Write the clipboard through the node, which answers once the text is there.
- `pbcopy` / `pbpaste` take the text encoding from the locale. A launchd-started node has none and uses MacRoman, so 中文 became ‰∏≠Êñá; set `LANG`, `LC_ALL` and `LC_CTYPE` for them.
- Key events in a session's first 2 to 3 seconds are dropped; pointer events are not, and no message marks the end. An early pointer move or Shift press does not wake the keyboard. Hold keys after every sign-in (`RFBInputQueue`), reconnects included.
- `UIPasteboard.general.string` on the main thread blocks it while iOS asks Allow Paste (a device, and from iOS 27 the simulator too): the live picture stops and a UI test cannot query the app. Read it in `Task.detached` (`UIPasteboard` is Sendable) and answer the question in SpringBoard.
- To measure, sign in with ARD to 127.0.0.1:5900 from a script, read a Terminal window with `stty -echo; dd of=FILE bs=1 count=N` and compare bytes; read the Mac's own pointer through CoreGraphics (`CGEventGetLocation`). A real-Mac paste test steals focus: tell the lanes sharing the screen first, and close only windows you opened (match their titles through System Events; AppleScript to Terminal blocks on the Automation prompt).

## An environment font design replaces every run's font (#2984)

`.fontDesign(_:)` in the environment, even `.default`, replaces the font of every run in a `Text`'s attributed string
with the system font of that design: `.monospaced()`, `Font.system(design:)` and `Font.custom("Menlo", …)` alike
(measured with `ImageRenderer`). RootView sets the style's design, so MarkdownUI's monospaced variant and a named face
both came out in the body font. Only `.fontDesign(nil)` leaves runs their own fonts: clear it where a view draws
runs that need their own face, and give the other runs the design as their family (`RunFonts` in
`Views/Chat/MessageViews.swift`). SwiftUI has no public environment value for the design (`@Environment(\.fontDesign)`
does not compile): read it where it is set from (`StyleSpec.current.fontDesign`).

## A meeting-recording sheet: three traps from #4240 (2026-11-11)

- A type nested in a `nonisolated` type or extension is not `nonisolated` itself; used from a test or a background queue it crashes with `dispatch_assert_queue`. Write `nonisolated` on each nested enum and struct.
- UI tests of this feature share one mock hub for the whole run, and the hub keeps each recording's live log and asks. A test that reads `asks.first` passes alone and fails after another test asked about the same sample recording. Restart the mock hub (stop it by its port) before each run, or run the test alone.
- `Text(timerInterval:)` has no text a UI test can read: its accessibility label is the caller's ("Recording time") and the time is the spoken value, so assert on the value. A `Label` carrying an accessibility identifier gives the identifier to its icon too; combine its children first, or the test finds the SF Symbol name as the label.

## A hold attached to a Button never begins (#2045, 2026-11-12)

`.gesture(_:)` attaches a gesture "with a lower precedence than gestures defined by the view", and a `Button`'s press
is one. A `UIGestureRecognizerRepresentable` hold put on the calendar's to-do buttons waited for the press, which only
ends when the finger lifts. So the hold never began, a finger that moved a few points failed it and the axis
scrolled, and on the lift the press fired: a drag across the week opened the to-do. Only the UI test recordings showed
it; the compiler and the unit tests had nothing to say.

- A representable has no `simultaneousGesture` or `highPriorityGesture`. Make the recognizer the button's own
  interaction instead: a `PrimitiveButtonStyle` whose label carries it and calls `configuration.trigger()` on a tap
  (`CalendarCarryStyle`). The recognizer recognizes the tap itself, so no gesture under it takes the touch as well.
- Never wrap `Button(configuration)` inside the style (`Styling.swift`).
- Such a button no longer wins the hit test the way a plain `Button` does. On an iPad, a finger on the axis's
  blocks went to the empty column beside them, whose tap gesture added a to-do; a pointer and a phone's finger still
  reached the block. Put a tap meant for the empty space on the view that contains the buttons, as the month's day
  is around its chips, as a `simultaneousGesture` that ignores taps on them. Placing the blocks by layout instead of
  `.offset` (FB17939266) and taking a hover effect off the label changed nothing.
- When a gesture misbehaves only in UI tests, note its steps in a DEBUG trace shown as an accessibility value
  (`CalendarDragTrace`) and print it in the failure message. An empty trace says the recognizer never saw the touch. To
  find where a touch went, a passive recognizer on the window (`cancelsTouchesInView` false, failing in
  `touchesBegan`) can note `touch.view` and `touch.gestureRecognizers`; take it out once it has answered.

## A file only tests read still counts as a blocking read (#4695)

`AssistantPickStore` (#3413) reads its picks from UserDefaults in the app and from a file only in a test's own state
folder, but it read that file with its own `Data(contentsOf:)`, which `scripts/test/test_apple_perf_patterns.py` counts
(P1) wherever it runs. A model's state-folder files go through `StateCache.load` (one counted read); a write that a test
reads back at once stays synchronous, since `StateCache.save` writes later. The same issue's other half: `ManagersModel`, a
`@State` initial value in the switcher's header, read its clock in `init`; the time it last read is now optional and
`now` reads the clock while nothing has set it, so the `init` only assigns (P3).

## The first Photos query in a process loads the Photos database (#4250)

`PHAsset.fetchAssets` looks cheap, but the first query in a process opens the Photos client database
(`-[PHPhotoLibrary mainQueuePhotoLibrary]` → `-[PLPhotoLibrary loadDatabaseWithOptions:error:]`, Core Data plus a wait on the
photos daemon). Run from a MainActor model, that blocked the attach panel's first opening for 50 ms to 1.3 s on a simulator,
while later openings took 4-50 ms. Time Profiler hides most of it (the main thread is waiting, not running): measure the wall
time and the frame gaps. Fetch in a detached task, and warm the library once in the background where the user is about to
need it, only when access is already given. `@State var model = Model()` runs `Model()` on every init of the view (17-20
times per launch for the chat's `AttachPanel`), so one-time work goes in `.task` behind a flag, not in an initializer.

## The general pasteboard belongs to the app on screen (#4192)

`UIPasteboard.general.string = …` neither throws nor returns anything, and in the background (an app woken by a silent
push, or a connection outliving the app on screen) iOS drops the write; a read there comes back empty with `hasStrings`
false, which looks like an empty clipboard rather than the paste prompt. A tool that answered ok after the assignment
told the model a secret was copied when nothing was. Check `applicationState == .active` before touching the pasteboard,
and after a write check that `changeCount` moved and `hasStrings` is true before saying it worked. Neither property
shows the paste prompt. Waking the phone by push for such a call is pointless: the hub answers at once instead
(`phoneOnScreenTools`, `docs/apple/phone-tools.md` "Foreground restrictions").

## A dispatch link must retain its target and its hand-off (#3711)

A passing task-sheet test is not evidence that a dispatch link pushes an Agent on iPhone. Test the actual feed link,
its exact Agent target, and Back to the same Assistant conversation; `AppModel.open` switches to Agents instead of
pushing on that stack. Mac also needs an attached presenter for `detailTask`, not just an assignment. When replacing
full task cards with compact dispatch links, stop filtering hand-offs as though the removed card still drew its
instruction list, or Persona's messages silently disappear. Keep those messages as folded feed lines.

## A fallback response can arrive after the authoritative one (#8236)

Two endpoints that describe the same object need an arrival-order rule, not last-response-wins for the merged object. The
flat `/assistant/leaders` answer supplies outside-direction names and targets but no counts; a slower flat answer landing
after `/assistant/directions/tree` replaced the tree entry and intermittently removed the row's counts and running mark.
Merge newly announced fallback rows with the held tree rows, and let the tree win per direction. Test the inverted order
with a gated FakeHub response: a fixed sleep makes this race look random and misses the actual state transition.

## A message's words do not say whether it arrived (2026-12-25, #41383)

The outbox took a line with the same words for a message's own copy. That lost messages: one written offline, one whose
request failed after an older line had taken its bubble, one sent in the first seconds of an outage. Only the hub's receipt
says what became of an id, and "no answer" is not "no such id". Retry read a failed check (`try?` gave nil) as "never seen",
took a new id, and the message arrived twice. Keep the id until the hub has answered.

Three reviews each found another such case. What found the rest was a table: what became of the request, by where the message
was then or what the person did next, one test case per cell, against a fake hub that counts what it typed
(`EchoedSendFailureTests.everyEndOfASend`). Write that table before the fix.

## State keyed by the hub's address must wait for the request's route (#25125)

`HubLinks.api` starts from the paired address (`fallback`) until the socket is up, and sets `requestRoute`, which waits
for the address the socket actually uses; `APIClient` applies that route only inside each request. `InboxStore` keyed its
delta cursor and ETag by `api.config.url` read before the route was known: a cursor saved for the socket's address did not
match, so the first read after opening asked for the whole Inbox (`since=0`), and its new cursor was filed under the
starting address, so the next read was whole too. On a phone that was two ~665 KB answers in the first minute, then small
deltas. Resolve the route first (`try await api.requestRoute?()`, applied to a copy with `requestRoute` cleared) and take
every address-keyed identity from that config. A `FakeHub` client whose `requestRoute` returns another URL reproduces it.

## Extension slot catalogs follow the active Hub and assistant (#26176)

Resolve the current Hub when a shared catalog starts a read. Associate the answer with its Hub group, address and
assistant, and hide it as soon as that scope changes. Child pages keep the scope that discovered them for actions,
streams and invalidation. Test a switch to an empty catalog and finish an old request after the new catalog lands.

## URLSession can normalize the response URL (#25448)

Integrations rejected a successful roster read when the response used lowercase hostname characters or omitted an
explicit default port. Compare scheme and host case-insensitively, resolve default ports, and keep the encoded path
and query exact. A Settings client bound to one route waits for address selection and rejects requests prepared for
an outdated address or tunnel before sending them. Choose the TLS session through `ServerConfig` and block redirects
with the request's task delegate, including on pinned sessions.

## Example-domain labels must be generic too (#3593)

An `example.com` suffix does not make its hostname label anonymous: `scripts/privacy_check.py` still blocks a label that matches a private machine value. Use neutral fixture labels; never exempt it.

## Binary-plist reference bytes are not text (#3166)

A compiled localization dictionary's reference table can accidentally spell an address even when every decoded key
and value is clean. For generic IP/email checks, exclude only container references after validating all indexed
objects, bounds and references; malformed layouts keep raw scanning. Keep configured private-value matching on the
original bytes, decode unreachable string objects too, and still scan data, padding and trailing bytes. Do not fix
this by changing a locale, allowing an address or rearranging the generated plist.

## Rust dependency panic paths in a Release archive (#7394)

- Rust dependencies carry their source paths in panic metadata, so an Apple XCFramework can include the build Mac's home and Cargo registry address even when the app has no such string in its source. `check_bundle_privacy.py` correctly rejects that main executable.
- Set `--remap-path-prefix=$HOME=/build/home --remap-path-prefix=$ROOT=/build/persona` in `native/app-core/scripts/build-apple.sh` for every Apple target. This changes only debug/panic paths, not the runtime code or the privacy scanner's exemptions; verify the actual exported archive with `check_bundle_privacy.py`.
- A successful archive does not prove the package can ship: the bundle privacy scan runs after it, before export and upload. Keep that gate.

## The Rust core's XCFramework on Linux (2026-11-27, #16944)

- `cargo build -p persona-core-ffi` for an Apple target also links the crate's `cdylib`, which needs an Apple linker
  that Linux does not have. Leave out only the cdylib (`cargo rustc --lib --crate-type staticlib,rlib`): a staticlib
  alone gets the release profile's fat LTO, one merged object and a library unlike the Mac's, while with an rlib among
  the crate types cargo runs no LTO, as on a Mac. The Rust dependencies compile no C, so neither needs an SDK or clang.
- A home reached through a symbolic link (a devbox's home on another disk) leaks past
  `--remap-path-prefix=$HOME=…`: rustup and cargo hand rustc the real path of the registry and the checkout. Remap the
  real paths too.
- A Linux host is not a Mac with another `uname -m`: a Linux Apple toolchain builds the arm64 simulator on an x86_64
  machine too, and the framework has no macOS slice. Its cache key names the system, or a cache both could reach would
  hand a Mac a full entry with no macOS slice.
- `xcrun --show-sdk-build-version` reports the SDK's `System/Library/CoreServices/SystemVersion.plist`
  `ProductBuildVersion`; a copy of the Xcode SDKs on Linux holds the same file, so both key the same SDK the same way.

## Static XCFramework headers in Xcode 27.2 (#28869)

When PersonaCore and PersonaTerminalVT both unpack `Headers/module.modulemap` to the same simulator build products folder,
Xcode fails with `Multiple commands produce …/include/module.modulemap` before compiling Swift. For local verification,
placing the TerminalVT module map and C header together in `Headers/PersonaTerminalVTC` inside the generated framework
lets both modules build. The XCFramework plist still points to `Headers`, and this does not change either static library.

## Resuming an interrupted TestFlight archive (#8890)

A retained release worktree is not clean just because its source is unchanged: `release.sh` generates
`apple/Persona.xcodeproj`, and an unignored generated project makes `testflight_action.py` reject its own next run.
Ignore that generated directory for future worktrees. An older immutable tag may still contain the old negated ignore
rule, so the recovery tool must independently recognize only its five known generated files, reject any other file or
symlink, then discard and regenerate them from the exact tag. Never trust the old generated content as source (#8933).
The action must
also recognize `PERSONA_OPERATION_LOCKS` as well as `PERSONA_OPERATION_RELEASE_LOCKED`; otherwise it nests the lock
wrapper before doing any work. An `upload_started` checkpoint with no remote build means the upload did not complete
or is not visible yet: retry that same commit and build number. An already visible build is only processed and checked,
never uploaded a second time. A locked login screen can leave extension `codesign` waiting indefinitely for keychain
authorization; that is not archive success or a TestFlight upload.

## App Review wants HealthKit named Apple Health where it is used (2026-11-22, #13118)

Guideline 2.5.1 rejected 1.0.0: "The app uses the HealthKit or CareKit APIs but does not clearly identify the HealthKit
and CareKit functionality in the app's user interface." The app called the source only "Health" in Settings › Connectors
› This iPhone and said "Apple Health" in Health's Data Sources, below the chats and memory; the reviewer, on an iPad in
Demo Mode, found neither. Name it **Apple Health** with the Health app's icon (`Theme.Brand.iosHealth`) wherever the
data is read or saved, near the top of the page that uses it, and tell App Review in the review notes where to look (the
Health page's Works with Apple Health row, then the switch it opens). The rejection itself is readable only in App Store
Connect's Resolution Center (the web, or `asc web review show` with a web session), not through the API key.

## Device names in Siri intent descriptions (#3113)

App Store Connect can commit an upload but reject it before the build appears in TestFlight. Validation code 90626 rejected a meeting-recording App Intent description containing `iPhone`, even though archive, export, purpose strings and entitlements passed. Keep the intent description device-neutral in Swift and in every catalog translation; changing a permission purpose string does not fix Siri metadata. If a committed upload never appears, inspect the upload's state and errors instead of re-uploading the same package or treating the wait timeout as success.

## Completing a task-review decision without another Agent turn (#3040)

- A `task_review needs_user` conclusion is a to-do acceptance `ask`, not a runtime `Interaction`. Use the existing
  `PATCH /api/v1/todos/{id}` with `done: true` to end it without delivering another message. `/accept` takes the
  recommendation and resumes the Agent; interaction resolution answers a different object and must not be used.
- Apple must decode the optional `ask` before the pending tray can show a stopped Agent's decision. Keep malformed or
  absent asks compatible, retain the exact `asked_at` for recommendation acceptance, and ignore cached asks on completed
  tasks. The conversation's shared task cards, the iPhone pending tray and the iPad task board use the same action.
  Completion and recommendation share one in-flight guard for each hub/task/round; a failed completion leaves
  the card available and shows an error. Apply the successful todo response to the shared index before refreshing it.
- A SwiftUI accessibility identifier on a wrapper can overwrite identifiers on all of its child buttons. The first
  decision-tray UI run found the buttons by label but not by their action ids. Keep identifiers on the actions rather
  than the padding wrapper, and verify the actual accessibility tree before changing waits or weakening assertions.

## Motion rules (#2943)

The table and red lines are in `docs/apple/ios.md` ("Design language", Motion); this is why they read that way.

- **One meaning, one motion.** Pages that each chose their own curve for the same thing (a card opening at 0.5 s here, 0.25 s there)
  read as several apps. Picking a row by what happens, not by what looks nice on that page, keeps the app consistent and the reviews
  short: a curve that is not in the table is a question, not a taste.
- **Leaving is quicker than arriving.** Something arriving is news the eye wants to follow; something leaving is done with, and a slow exit
  makes the next tap wait. Exits fade and move but do not shrink: a shrinking card looks like it is being sucked into something that is not
  there. The two exceptions are measured ones: a glyph swapped inside the same round button (Telegram's send) and the quote bar fading in
  quicker than out (Telegram's input panel), kept as measured.
- **No easing under the finger.** An animation on a drag makes the content trail the finger, which reads as lag. Track the gesture with
  `transaction.animation = nil` / plain state writes and hand the finger's speed to the release animation (`drawer(velocity:)`),
  so the motion carries on instead of starting over.
- **Continuous motion is registered.** Each loop costs battery and attention, and a loop nobody asked about is how a pulsing avatar or a
  spinning gear ships. `ContinuousMotionTests` scans the app targets for `repeatForever`, `TimelineView(.animation…)`, `phaseAnimator`,
  `repeatCount = .infinity` and `startAnimating()`; a new one fails until it is registered with its reason and the file that reads Reduce
  Motion for it (a caller counts: `PersonaFace`'s blink is held by `AssistantAvatar`, the breathing rings by `StatusDot` in
  `Components.swift`). A loop that is gone must leave the registry too, so the list stays the truth. `.periodic` timelines are clocks
  (relative times, countdowns), not motion, and are not scanned; neither are SF Symbol effects or system spinners, which follow Reduce
  Motion themselves. BeautifulUI's shimmer lives in its package and follows its own rules.
- **What a loop may touch.** Transform, opacity and color are composited; a loop that changes a frame, padding or font relays out its
  container every frame. On the Mac even an opacity-only `TimelineView(.animation)` relaid the whole window, which moved the
  breathing ring to Core Animation (`docs/lessons/macos.md`). Prefer Core Animation
  or a paused `TimelineView` that stops off screen (`VisibleWork`) and with the wrist down (`isLuminanceReduced`).
- **Reduce Motion means still, not slower.** A loop shows one representative frame (the watch's frog its clip's `still` frame, the working
  dot its static ring); a change lands at once or cross-fades. The watch's frog page was the one loop that ignored it and kept playing
  (fixed with this registry).

## Fog under a floating top bar (#2909)

The Persona tab's top bar floats over the chat, and a fog under it (`TopFog`: material plus page color under a gradient mask) keeps text
from colliding with its buttons.

- **A hard edge slices text.** A fog solid down to a line and then a short linear fade cut lines of text in half as they scrolled under it.
  The fade now runs 44 pt with an eased mask (eight smoothstep stops), so there is no visible edge.
- **Blur over crisp text in the fade smears.** Text half under a full-strength blur looks out of focus rather than covered. The blur fades
  out over the first half of the fade and the page color over all of it, so text first dims, then blurs as it goes under the bar.
- **A second fog starts where the first stops being solid.** The manager switcher under the bar draws its own fog. Lifting it to the top of
  the screen drew it over the bar and hid the bar's buttons; it starts at `AssistantTopBar.fogSolid`, the bar fog's solid end, and goes
  down from there. The bar, the shell's moving bar and the switcher share `fogSolid` and `fade` so they cannot drift apart.

## A floating bar is over the page's overlays too (#3188)

- **A layer the chat draws over itself is still under the page's floating bar.** The lifted message of a long press (`MessageLiftLayer`)
  was the chat's own overlay, so in Persona's conversation the top bar, the switcher and their fog were drawn over it, and took the taps
  there. A message taller than the room below the bar but shorter than the safe area fit, so it did not scroll, and its first lines stayed
  under the bar; a longer one scrolled, but its start still ended up under the bar. The page that floats the bar draws the layer above it
  (`MessageLiftHost`), as an Agents chat already had it with its header under the dimming.
- **A view drawn again elsewhere wraps differently unless it gets the same offer and the same environment.** The lifted copy was offered
  the width the message took, rounded to pixels: a bubble that hugs its widest line then lacked a hair of that line, its last character
  went to the next line and every line after it moved, the bubble narrowed and the extra line was cut by the old height. Drawn outside the
  chat it also lost what the chat sets around its rows (the file scope that path links need, the conversation layout, MarkdownUI's soft
  breaks, which `AssistantText` sets outside the pressable part). `RecordsOffer` keeps the proposal the chat made; `Offers` makes it again;
  `EnvironmentCapture` reads the whole environment (`\.self`) at the press, for one frame only, since a view that holds `\.self` updates
  on every change to any value in it. `UIGestureRecognizerRepresentableContext` has no `environment`, and `EnvironmentValues.fontDesign` is
  not public (read `StyleSpec.current.fontDesign`).
- **Selecting in place, keep the words on screen.** A text view drawing the words again (TextKit) wrapped them close to the chat but not
  the same: fonts, list markers, block spacing and wrapping all moved. The chat's words stay, and the text view lies over them with its
  text, links and pictures clear, for the highlight and handles only, wrapping at the width the words were offered. Its layout still has to
  match for the highlight to land on the right words; `-showLiftLines` writes each line's position in the three states for the UI tests.
- **A view drawn again starts with fresh `@State`.** The lifted copy is a new instance: a quote the user opened in the chat came back
  folded, and on its first frame (no height measured yet) unfolded, then folded. What must look the same in both lives outside the view,
  keyed by the message (`RowMemo.key`, ids repeat across chats) and the block (`QuoteFold`, `replyKey`); a measured value there is
  `@ObservationIgnored` (every row writes it) while the view keeps its own `@State` copy to redraw itself. MarkdownUI tells a block nothing
  of where it is in its message, so two blocks with the same words share their state.
- **Laid out is not shown.** A folded quote clips its words, but `Text.LayoutKey` still reports every line, so its hidden lines sat among
  the chat's rows next to the paragraph after it. The folded card reports its bounds (`FoldedQuotes`); `readingShownWords` resolves them
  and the text layouts into one value (`ShownWords`) in backgrounds and reads it in an overlay, since one `overlayPreferenceValue` reads one
  key. Likewise a code block's title bar is no line of the message (`oneBlockInLift`), and its code's first line takes the chat's next row
  wherever the bar put it.
- **SwiftUI and TextKit wrap the same words at the same width differently.** A sentence of Chinese with a path in it: the chat broke it
  after 12 characters, TextKit (1 or 2, with any `lineBreakStrategy`, the same font and width) filled the line to 15, and every line after
  moved. A bare `Text` with the same string (with its path as a link or not) wrapped as TextKit did; what in the chat's MarkdownUI text
  changes it was not found. Don't try
  to reproduce the chat's line breaker: `Text.Layout.Run.characterIndices` (UTF-16 offsets) says where each of the chat's lines starts, and
  `shouldBreakLineByWordBeforeCharacterAt` holds TextKit to those places (`WordBreaks`, `LiftLayout.follow`).
- **MarkdownUI draws every font at a whole point.** It sizes a run as `round(size × scale)`, so inline code at 0.88 em of 17 is 15, not
  14.96, and the first heading at 1.3 em is 22. A text view laid out to match it at the unrounded size ended a line of code most of a
  point short. Size em values with `ReplyMetrics.points`. Nested ems multiply first and round once: code at 0.94 em in a cell at
  0.88 em is `round(size × 0.88 × 0.94)`, not 0.94 of the rounded cell size (1 pt apart at the smallest text size).
- **A table that fits gets exact column widths, measured as drawn** (#39801). `FittedTable` planned "fits" when the
  columns' narrowest added up to the width and gave each column a range, its narrowest to its widest, for the Grid to share.
  It does not share it: with a column of one long code word, the Grid drew a short label column near its widest (111 pt
  where its share was 28 pt), and the table ran past the reply's right edge, clipped, with no fade and nothing to scroll
  (400 pt drawn in a 330 pt reply). Narrowest widths shared out by the plan alone did not help while a range was left. Now a
  table that fits has each column's width fixed at its share of the width (`TablePlan.shared`), and short of room no column of
  words goes under about four characters (`readableLine`; a label column two characters a line read worse than scrolling):
  the table scrolls instead. Inline code was also measured
  in the body font while drawn monospaced at 0.94 em; cells are measured run by run in their drawn faces (`CellFonts`).
  MarkdownUI spaces and pads the Grid by the border width it reads above the table, not the one the theme's table sets on
  its label: 1 pt (its default) where the plan counted the 0.5 pt rule, so every fitting table ran 2 pt past (`gridGap`).
  Never add a margin instead. `TableWidthTests` checks a table's drawn bounds (a lifted copy reports them, `LiftTables`)
  against the reply's width in a plain reply, a quote, a list and Persona's box.
- **A `Markdown` inside another's block loses the em around it and in its theme's `text`.** Its root reads the size its text style
  arrives at, scales that with the text size, and sets it in points (scale back to 1), after its theme's `text`. A reply's
  translation under each block (#20951) set `FontSize(.em(0.94))` in `text` and drew at the reply's full size, a table cell's
  0.88 em around it too, and past the default text size the reply's already scaled size was scaled again. Give the inner theme's
  `text` the unscaled base in points, as `persona` does, and put the em on its blocks (`markdownTextStyle` around the paragraph's
  label and its line spacing). Found when Select Text's overlay, laid out at 0.94 em, missed the chat's lines (#21598).
- **Laid out in Chinese, TextKit 1 handles a CJK closing bracket at a line's end differently from SwiftUI.** In a zh-Hans app both compress
  CJK punctuation, and TextKit 2 matches SwiftUI glyph for glyph. TextKit 1 draws a line-ending 」 or ） about 3 pt narrower and starts the next
  line half an em in (a little in, before an opening bracket). Lines ending in ，。、”： match. `LiftUITextView.wrappedStart` measures how
  far a wrapped line starts past its indent and `LineSnap` moves it back; the narrower bracket stays (the highlight of a whole line
  reaches the words' edge anyway). A line that starts with an opening bracket (「) gets that bracket narrower too (6.1 pt of its 8.6 at
  17 pt, iOS 27.2): it starts where the chat's does, and the rest of the line is 2.5 pt to the left, its end handle short of the last
  word. `narrowedBracket` moves such a line right by what the bracket lost, so only the bracket starts in (#5982). A kern after the
  bracket did the same but made the line too long for TextKit 1, which measures a line-ending 。 at full width: it wrapped the 。.
- **Over lines a layout manager's delegate moved, find the line yourself.** `LineSnap` puts each line on the chat's
  (`shouldSetLineFragmentRect`); the highlight (`selectionRects`) and the paragraphs' accessibility frames follow. The text view's own
  lookups did not (#6099). In the mock's long answer, `closestPosition(to:)` found the table for a point on the line under it and the
  heading for one on the first paragraph, and `caretRect(for:)` put the end 57 pt under the last line. A line moved up can also start
  inside the one before it (a table picture's line is taller than the chat's table), and there the layout manager's own
  `characterIndex(for:in:fractionOfDistanceBetweenInsertionPoints:)` took the earlier line too. A second long press picked a word above
  the one pressed; a handle dragged onto the line under a table ended before the table. `LiftUITextView.closestPosition(to:)` takes the
  last line starting at or above the point, then the nearest place in it; `caretRect(for:)` is still the system's.
- A `UIScrollView` subclass cannot have a property named `dragging`: its Objective-C getter is `isDragging`'s, and the override fails.
  `Layout` methods are not on the main actor: what they write must be `nonisolated`.
- **UIKit only scrolls a text view's own content while a selection handle is held at its edge.** With `isScrollEnabled = false` inside a
  SwiftUI `ScrollView`, the handle reaches the edge and the outer scroll view stays put. `LiftUITextView` follows the finger with a
  recognizer that never recognizes and cannot be prevented (`canBePrevented(by:)` false), treats a touch that changes the selection as a
  handle's drag, and scrolls the first enclosing `UIScrollView` from a display link, moving the dragged end of the selection with the words
  under the finger, since a finger held still sends no touches. Since iOS 27 a dragged handle changes the selection only when the finger
  lifts, so nothing changed while it was held at the edge and the lift never scrolled (#5982): the handle is told by where the finger went
  down (`LiftLayout.handle`), and it scrolls once it has moved (`LiftLayout.moved`), not as soon as it is touched at an edge.
- **XCUITest sees no child of a `.combine` element.** A lifted message combined into one element has no static texts to find; the long
  one is `.contain` (VoiceOver can then go through its parts, which scrolls it), and `isHittable` on its first line is what tells whether
  something else is drawn over it. Not every `.combine` element hides them: BeautifulUI's start error line (an icon and a `Text`) is
  listed with its parts under it, its `Text` with the same label (testing.md, #19633).

## Fog under the chat's footer (#3696)

The chat list and its footer (Persona's capsules, cards, the composer) are stacked, not overlaid, so the keyboard shortens the
page and the newest message stays over the composer. A fade drawn by the footer over the list's last 48 pt still left three faults:

- **The list's own edge is a line.** The gradient ended at the list's bottom, where the scroll view clips: a card crossing it lost
  its rounded bottom to a straight cut, and below it was only page. A fade must end where nothing is drawn any more: the fog is
  solid at the list's bottom edge (`FooterFog`), so whatever the clip cuts is already invisible.
- **A band under the capsules reads as a plate.** To fade behind the capsules, the list runs on under the footer by a fixed band
  (`ChatView.underDock`, negative bottom padding on the list) and its newest end gets the same extra content margin. Positions,
  `newestGap` (offset + inset) and the follow logic are unchanged; what reads the list's frame (`scratch.listFrame`, the scroll
  geometry's height, the navigator, the arrow) takes the part over the footer. The band is a constant per chat type, never the
  footer's measured height: margins that track the footer would move the list on every card, tray and line of text.
- **Whatever is drawn after the fade covers what is drawn before it.** The footer's gradient also dimmed Jump to Latest, which is
  an overlay of the list. The fog is now the list's first overlay; the navigator and the arrow come after it.

## One piece too wide widens the whole stack (2026-11-29, #18438)

- **A stack lays every flexible child out at its widest child's width.** `VStack` sizes itself to its widest child, then places
  each child with that width, so the children that fill what they are offered take it too (the trick behind equal-width
  buttons). The chat's pane is the transcript over the footer in one `VStack` (`ChatView.chatPane`): one footer piece wider than
  the page made the transcript, the composer and, over the page, the top bar all that wide, and the page centred it.
- **Where the page sits beside a column it then runs under the column.** On the open iPhone Duo on its side the In Progress
  tray's waiting row, its whole wait line in its fixed-size status words, laid the conversation out about 700 pt wide in the
  about 546 pt between the 320 pt sidebar column and the side bars: about 77 pt of it lay under the opaque column and as much
  under the side bars, and nothing was dimmed, so it read as the column covering the page. On an iPhone the same fault ran the
  page off both edges (#5702, the action bar's chips at the accessibility sizes; #13656, that status line).
- **Fix the piece, then bound the container.** Shorten or truncate the piece (#13680 caps the status words). A container whose
  width must never follow its content takes both bounds, `frame(minWidth: .zero, maxWidth: .infinity)`: it is then exactly as
  wide as it is offered, and a piece too wide overflows only itself. `frame(maxWidth: .infinity)` alone still grows with a
  wider child.
- **Read the geometry off the screenshot.** An over-wide page is centred on its room: both edges overflow by the same amount and
  the page is not dimmed. A column laid over the page instead leaves the page in place and dims it (`Theme.Split.overDim`).

## A blurred footer over a list beside the iPad's sidebar (2026-11-16, #9008)

- `safeAreaBar(edge: .bottom)` gives a bar the system's scroll-edge blur, but beside the iPad's floating sidebar it took
  12 pt off the list's leading margin, whatever the bar held: the to-do page's cards sat 8 pt from the sidebar and 20 pt
  from the other side (iPhone unaffected). A ZStack around the list, `listSectionMargins`, `contentMargins`,
  `listStyle(.insetGrouped)` and a narrower bar left it as it was. Its automatic edge was also the hard one there, a
  lighter band with a line along its top; `.scrollEdgeEffectStyle(.soft)` removes the line, not the margin.
- `floatingFooter` keeps `safeAreaInset` (margins as before) and draws its own blur under the bar: a material masked along
  `EasedFade`, one fixed layer, so scrolling never redraws it. The material alone lit a black page gray in dark; washing
  it halfway back to the page's color (`Theme.groupedPage` behind a grouped list) keeps dark black.
- Check a bottom bar on an iPad in landscape beside the sidebar, both edges of the cards measured against the build
  before, and in dark as well as light.

## Personal Agent entry availability (#2935)

- Gate entry points on source setup, configured accounts and an unfiltered session list, not the personal page's search/unread preferences. Unknown availability starts hidden; a source/account response alone cannot reveal the chip. Keep an event listener alive while the Agents tab is visible so the first session can reveal a previously hidden entry, and fence cancelled reads and changed hub credentials.
- A mock returning sessions with `sources: []` is not a configured fixture. Entry and remove UI tests use `MOCK_PERSONAL_AGENTS=1` and `TEST_RUNNER_PERSONA_PERSONAL_HUB`; `/mock/personal-agents?state=configured|empty|missing|disabled|no_accounts` changes availability and broadcasts an `agents` event. Native preference captures need a configured source too: `MOCK_PERSONAL_UPGRADE=1` supplies the named conversation and leaves preferences at 404. A capture with a synthetic pairing does not by itself prove an old-to-new upgrade; preserve old-build state for that separate acceptance.

## Pages that move sideways under iPhone Duo's side bars (#2752, #3755)

- Under iPhone Duo's vertical bars (the outer display, the inner one on its side), a view that hosts a `UINavigationController` and moves sideways makes the controller run its deferred transition on every layout pass and lay its top view controller out twice (`transitionConductor:didStartDeferredTransition:context:` → `_layoutTopViewControllerLookForNested:`, then `_computeAndApplyScrollContentInsetDeltaForViewController:` → `_updateTopViewFramesToMatchScrollOffsetInViewController:…`). The shell's slide between Assistant and Agents spent 28 ms a frame (p95), 140 ms of hitches a second. An `offset`, a render-only `transformEffect` and a page under a mask all cost the same; only not moving helps (`ShellPageSlide` cross-fades there). An ordinary iPhone runs the same passes cheaply, so measure on the Duo simulator.
- Any motion that carries the shell's pages sideways is the same bug: the drawer slid the whole page aside to uncover the sidebar (#3755). Sampled through three opens and closes on the Duo simulator, the navigation controllers' relayout (`-[UINavigationController __viewWillLayoutSubviews]` → `-[_UIViewControllerTransitionConductor startDeferredTransitionIfNeeded]` → `_layoutTopViewControllerLookForNested:`) was over half of the main thread's busy samples, against 21 samples on an iPhone: 35 ms a frame (p95), 1.1 ms once the page stayed and the sidebar slid in over it (`AssistantDrawer.inPlace`). A new sideways motion of a page needs the same check on the Duo simulator. A breakpoint on `-[UINavigationController _startDeferredTransitionIfNeeded]` never fires in iOS 27.2 (the conductor runs it); count `transitionConductor:didStartDeferredTransition:context:` instead.
- A sidebar that slides over the page must be opaque all the way in: `AssistantDrawer.settle` sets the sidebar's alpha inside its `UIView.animate`, so it faded in while sliding and the page showed through it; under side bars the alpha is set with `UIView.performWithoutAnimation`.
- Measuring with the runtime CLI (`scripts/app/personactl.py launch`), install the build first (`xcrun simctl install`): the launcher runs whatever is installed, and a round of experiments once measured an older build.

## A sideways scroll view draws into the safe area beside it (2026-11-15, #8212)

- A reply's code block scrolls its long lines sideways in a `ScrollView(.horizontal)`. On the iPhone Duo's displays, whose
  status bar runs down the trailing edge (the outer display, the inner one on its side), those lines ran past the block's
  background and on under that bar: a scroll view clips to its frame plus the safe area beside it, and the chat's own
  scroll view hands that room down to its rows. iPhone and iPad never show it; the Duo has no landscape orientation to
  fake it with on an iPhone, which is portrait only.
- Give a sideways scroll view inside a column `.clipped()` (before its background) when nothing in it should reach past
  its frame. `CodeBlockOverflowUITests` checks the strip beside a code block for drawn text; run it on the Duo simulator,
  folded or open on its side (Device Hub folds it; `simctl io … screenshot --display=1` captures the outer display).

## The system's Show Sidebar takes a row of the page's bar under side bars (2026-11-17)

- On the open iPhone Duo on its side a page's navigation bar puts its items in the side column, but a split's Show
  Sidebar (shown while the column is folded) stays at the top left, in a row of its own: the bar grew from 24 to 82 pt
  and the page's top safe area with it. A place has its title in that row and saw nothing; an Agent's chat draws its own
  header under the bar (its system title removed), so the header and the chat dropped 58 pt as the column folded.
- A page that draws its own top under side bars must not take it from the bar's height: the chat sets its own
  (`ChatView.pinsSideTop`, the empty bar's 24 pt), and the system's button lies on the title's line. Check a page under
  side bars with the column out *and* folded: `SidebarRootsUITests.testFoldingTheSidebarKeepsTheChatsTop`.

## A split's detail stack shares its modifiers only with its root page (#3680)

- In a `NavigationSplitView`, the detail column's `NavigationStack` becomes the column's own navigation controller: a page opened on it covers the whole column. A `.safeAreaInset` on that stack, or a row in a `VStack` above it, shows only over the stack's root page and goes as soon as a page is opened (the Assistant | Agents switch over Agents' empty page vanished over every opened agent, with no way back to Assistant). Put what every page of the column needs on the pages themselves: the root page, each destination (`SplitDetailPage`), and pages pushed with `navigationDestination(item:)` / `(isPresented:)` (`detailPresentation`, a space's New Session).
- Check it with a page opened from the list *and* one opened in code (`-openSession`, an Inbox item, a notification): only the empty page showed the row.

## A relay push keeps the fallback's sound unless the service extension sets it (#1862)

- The relay writes the outer `aps` itself, `"sound":"default"` included, so the "New message" fallback rings. The notification service extension starts from `request.content.mutableCopy()`, which keeps that sound: replacing the texts, category and interruption level from the sealed payload is not enough. `PushCrypto.apply` sets the sound from the sealed `aps` and clears it when there is none; a silent notification that rings through the relay but not with direct APNs points here.
- `apple/Shared` compiles for watchOS 10 too, and some UserNotifications APIs don't exist there: `UNNotificationSound(named:)` builds for iOS and the Mac and fails only in the watch build (hosted "iOS and Watch" job). A Mac unit test of shared code does not catch it.

## Nested settings navigation (#2522)

- A nested settings page must keep its parent in programmatic paths too. Apple Connectors was an inline section, not a page: moving the sent ledger required a real Connectors destination and `[.connectors, .sent]` for legacy launches. A generic `connectors/<id>` parser needs a distinct ledger sentinel: use `connectors/-sent` as the web does, retain a connector whose ID is `sent`, keep unrelated URL/security rules unchanged, and test Back in compact and Mac split layouts.

- When refreshing a disposable Apple build snapshot, mirror removed Swift inputs as well as additions (#2522). A file-list `rsync` leaves a deleted settings page behind; XcodeGen still compiles that stale file against the new immutable preference type. Remove only the stale files in the owned snapshot, retain the failure evidence, and rerun against the actual checkout before blaming a merged product change.

## Retiring a conversation preference (#2477)

- Removing an Appearance row also requires removing its destination case, DEBUG deep link and localized strings. Ignore the retired `openAppearance chat` value rather than falling through to the Avatar page. The Appearance section is on the settings root, not a separate overview page.
- Fixed defaults must not read legacy UserDefaults values, including the argument domain used by UI launches. Test stored disabled/folded/expanded modes and old line counts; keep other platforms' presentation branches when they still serve Mac, Vision Pro or Agent conversations. Per-message Expand / Collapse remains independent of the retired preference.
- A text truncated by `lineLimit` retains its full accessibility label. Combine a three-line policy unit assertion with real folded screenshots and Expand controls; an accessibility assertion about the hidden last line alone is not evidence of folding.

## Idle-energy profiling and caller attribution (#1634)

- Use an isolated mock hub and keep the build, simulator profile, data and visible-page history identical. Frame-count probes and frozen animations change the workload. A runtime-CLI root rebuild can pin `scenePhase`; use a cold launch and real tab actions instead. Home is asynchronous: verify the background transition before starting its window.
- Simulator instrument support is not implied by the template list. Preserve unsupported/error logs and label absent counters as unavailable, not zero. Host Instruments can attribute Activity Monitor counters to the simulator app PID, but this is not phone battery or radio measurement. Long all-process recordings on Xcode 27.2 may hang while saving with overlapping-image diagnostics; a timeout is a failed trace, even when independent process counters cover the whole window. Concurrent recordings can contend for the global `kperf` lock.
- macOS `proc_pid_rusage` CPU times are Mach ticks. Convert with `mach_timebase_info` before calculating seconds or percent; do not relabel raw ticks as nanoseconds. Process idle/interrupt wakeups and package-idle wakeups are different counters, not total hardware CPU wakeups.
- A shared credential does not identify one device or process. Separate App, widget, intent and capability-probe callers; a short hello-only WebSocket is not the main App reconnecting. Pre-gzip body counters, decoded `Data.count`, encoded HTTP bodies and TLS/radio bytes are different quantities. Verify actual negotiation with a local gzip fixture and retain attribution caveats.
- Tab visibility and scene activity are different scopes. Polling and animation should stop when the scene is inactive, but blindly adding scene-driven `disappear` to every tab callback can clear voice-call continuation state. Audit consumers before changing a shared lifecycle helper.
- Hosted SwiftUI lifecycle fixtures need a window attached to a real `UIWindowScene`. A frame-only `UIWindow` can execute a timeline closure without mounting its `UIViewRepresentable`, so a missing native view is not proof of animation teardown. Serialize scene-owning fixtures, retain geometry assertions for partial visibility, and test actual native animation removal rather than weakening a missing-view assertion.
- Profiling and offline tests on the same mock-only simulator share paired snapshots. Constructing `AppModel()` restores that inventory before a fixture installs its registry; replacing links alone is not isolation. Explicitly replace the fixture's in-memory inventory, assert it starts empty, and retain persistence needed by relaunch scenarios. Unexpected summary counts or a chat displaced from a bounded prefetch window must not be hidden by wider limits, longer waits or skipped assertions.
- UI setup must establish an active scene, not merely find a retained element. `openAgentsFresh` resets list preferences, not paired snapshots; a clean mock launch keeps `pairURL` to suppress automation-time push registration and handles any pending system alert. A long native menu can expose children whose frames are empty: inspect its actual layout and drag inside the visible menu bounds before asserting offscreen choices or their stability. Churn fixtures use fresh interaction IDs after resolution, since the app correctly refuses to revive a resolved identity.
- A fixed window may end after a GET starts but before its body is recorded. Keep CPU/transport endpoints fixed, audit completion separately, and label drained response totals accordingly. A pending receipt's initial zero lengths or default encoding are not a bandwidth saving or evidence that gzip negotiation failed.
- Replaying only transcript items is not a matching workload. Clock-generated task feeds can move later than the last user message and change the visible cards; pin the source fixture clock before initialization, restore the side feeds, and keep assistant rows out of the regular-session inventory. Confirm both the warmed page history and actual screenshots, retaining rejected trial readings rather than silently treating them as comparable.

## Hosted minimum-Xcode initialization and the stock simulator boot (#1218)

Pin both `DEVELOPER_DIR` and the disposable hosted runner's system Xcode selection, then run that Xcode's first-launch initialization before downloading platforms or creating a simulator: an environment variable selects foreground tools but not the system selection background platform services use. Keep system-wide selection/initialization in the hosted workflow, not the locally runnable Apple script. This did not fix the stock iOS 26.0 boot either: with it, hosted runs booted in 103 s, timed out at the 900-second `simctl bootstatus` deadline (device `Booted`, 71 GiB free), then booted in 76 s; main without it timed out twice. The hang is intermittent and its cause is still unknown. It is not the dyld shared cache: the hosted image ships only newer iOS runtimes (26.2, 26.4.1, 26.5) and downloads 26.0.1 on every run, but an explicit `xcrun simctl runtime dyld_shared_cache update com.apple.CoreSimulator.SimRuntime.iOS-26-0` right after the download returned in 0.8 s with `dyld shared cache is usable` (the identifier form is accepted), so the cache already existed before the boot. Keep the 900-second boot deadline, the stock profile, the pinned 26.0.x runtime and no automatic retries unless the maintainer decides otherwise; treat a single green boot as no proof either way and record the boot time of each hosted run.

## System extension credentials and compiler-free acceptance (#1147)

A widget's App Group snapshot must not reuse Fleet's appearance store: it contains credentials, needs first-unlock protection and must clear removed groups. Serialize cross-process atomic writes and fence late render replies by pairing generation plus invalidation revision. Namespace caches and entity/deep-link identities by hub group; identical contribution ids on different hubs are not interchangeable. Export watch-only configs into a separate wrist App Group, never fall back to phone credentials, and preserve empty WidgetCenter reports as full replacement.

`IntentParameterDependency` exposes an `IntentProjection`: its dynamic-member subscript returns `Value.UnwrappedType`. For an optional entity parameter, use `intent?.action.id`, not `intent?.action?.id`. The SDK interface can establish this type signature without building; it does not establish that the full target compiles. Runtime manifests cannot generate new App Intent parameters. Keep optional static fields and a validated JSON escape hatch, with the Swift 6.4 snippet boundary intact. New complication identities and watch App Group signing need explicit account setup and paired-device acceptance. While builds are paused, report source/static checks separately from unexecuted Swift tests, metadata, screenshots and device/APNs acceptance.

## Hosted simulator boot diagnostics (#1124)

A successful minimum-Xcode app/Watch build does not prove the test simulator became ready. A stock iOS 26.0 boot failed its existing 900-second deadline before tests started; the shared helper had discarded `simctl bootstatus` output, and the workflow retained no diagnostic artifact. Keep boot command/phase errors on stderr (stdout remains the sole UDID), capture them separately, and collect `simctl list` before shutting down the owned simulator. Upload only those logs, runtime metadata and existing xcresult bundles after failure; never the source snapshot, configuration, keys or links outside result bundles. Keep the original boot/step timeouts and do not add automatic retries. A maintainer-approved manual rerun is distinct from a retry policy, but uses the original run's commit: diagnostic changes need a new-head run first.

## Newest geometry after programmatic scrolling (#1211)

A frozen transcript can reveal its withheld rows during Jump to Latest and move UIKit to the end without another SwiftUI scroll-geometry report. The real failure trace had offset -10 pt and adjusted top inset 10 pt (gap 0), while the follow state kept gap 1480 and `near=false`. A visible reply and following mode do not prove that the position state is current. Reconcile from the actual scroll container when the animation ends, keep the existing tolerance and reading intent, and skip a completion without this view's live subscription owner or without a measured container. Query the owner at completion: a captured visibility environment value can be stale, and another visible owner's subscription must not keep a hidden view eligible. Never fix the regression by forcing `near=true` or relaxing the UI assertion. For repeated UI failures, stop at the first failure and resolve the app container after testing: reinstall can change its data container, and a later successful launch overwrites the trace.

## Shell regression fixtures and simulated entitlements (#1117)

- A machine's token summary and its navigation card can repeat the same text. Scope the tap to the actual card button, not an application-wide text query. Choose a known multi-agent demo fixture before testing sibling selection, and expand a folded chat title before looking for its tabs. The home needs-you list intentionally shows at most three rows: verify the overflow route when Inbox actions are not among them, rather than assuming every kind is visible. Tests expecting the Agents list must clear `dev.openChat` at launch: opening a new assistant conversation does not discard the Agent chat a previous test correctly restored.
- Simulator entitlement emulation lives in the Mach-O `__TEXT,__entitlements` section generated from `*-Simulated.xcent`. `codesign`'s host-signature output alone can report no groups even when the simulator's effective groups are present. An unsigned test build can omit the simulated section and make the pairing registry unreadable; build the test app with ad-hoc signing and check the generated section instead of blaming the tab lifecycle. Device exports still need the normal signature entitlement check.

## Duplicate transcript cache entries (#4305)

`ChatStore.ids` being a Set does not prove `items` is unique after loading a replayed disk cache. A later backlog containing one of those IDs then builds `Dictionary(uniqueKeysWithValues:)` over the duplicates and traps on the main thread. Collect monotone promotion evidence before normalizing existing and incoming items, then keep the last copy of each ID before fold/index processing to match the merge's new-copy-wins contract; merely changing the dictionary to `uniquingKeysWith` would hide the crash while retaining duplicate transcript rows. Cover the real `ChatCache.save → ChatStore.init → apply(backlog)` crash, same-batch duplicate metadata and reconnect tool/image replays in Debug and Release tests.

## Retained chat visibility (#739)

A shell can keep a chat mounted after switching tabs: `onDisappear` alone does not release its transcript subscription or visible/read owner. Use paired `onTabVisibility` edges on iPhone as well as Mac, keep the store and scroll state, and resume with `since_seq` on return. This pauses client display traffic, not the Agent's work on the hub. Test hidden initial mounts, duplicate visibility notifications, shared subscription owners and returning after missed items. Linux source checks cannot establish SwiftUI frame times; compile, profile both directions and inspect light/dark simulator screenshots on a Mac before publishing the Apple build.

Releasing the socket subscription is not enough if a background prefetch then applies HTTP items into the same hidden store (#1159). Keep disk prefetch for unseen recent chats, but defer retained stores to their next visible subscription. Recheck queued work and fence responses that outlive their last visible owner or store identity. Validate the actual HTTP journal and covered-sequence replay as well as zero delta deliveries: an empty replay after a hidden HTTP update does not prove that visibility owns transcript synchronization.

A reading checkpoint needs the order of the rows the user saw. Index eligible IDs when the transcript commits and
select the first of the visible IDs as the viewport changes. Hiding earlier history drops its items before the new
blocks are ready. Check the published window's history and first sequence before saving a line across a clear (#32105).
Keep the measured viewport even if it arrives before scene activation. SwiftUI can keep the same frame on activation,
so dropping that measurement leaves visible replies outside the recorded viewport in `StreamingScrollTests`.
Read tab visibility in the lifecycle callback. Observing the selected tab in the transcript doubled its body evaluations
per regular-width tab round in `RenderBudgetTests`.

## Cached Agent-list projections (#1231)

Caching the Agents list's derived data needs a small key, not a fingerprint of thousands of sessions: the feed's structural revision plus the settings that change the result. Work moved off the main actor must take value snapshots only (no `AppModel`, bindings or model closures), and its completion must recheck the live state rather than captured flags: an immediate change or replaced hub link or token that superseded it, a newer published revision, a changed setting, or a list that became held while it ran. Do not cancel the running derivation for every newer revision: pushes faster than one derivation would then never publish. Run one at a time, keep only the newest waiting request, and let an older completed result land if nothing newer did. Publish through `ReaderAnchor.willChange` like any other change, and let a hold landing resume a result that finished while held. Pure helpers that the projection calls must be `nonisolated` explicitly (`Session.isQuiet`, `slotLabel`, `displayTitle`): the app target's default MainActor isolation applies to `apple/Shared` extensions too.

## Retired drawings and downloadable avatars (#1)

- Retiring local renderers must not turn the hub package catalog into an ID allowlist. Apply manifest validation and catalog/manifest ID equality to both cached and live lists, reserve retired drawing IDs, and keep an unavailable package's selected ID while rendering Mochi. The next valid listing restores the package without another selection. Live Activity normalization must keep custom package faces too; Milk Frog's watch pet remains specific to its own package.

## Release-mode demo coverage (#6227)

- A mock can support a feature while the bundled demo still hides it: omitted collections become empty defaults, and DEBUG screenshot helpers never run in TestFlight. Include the same synthetic todo samples in the bundle, verify every linked Agent has bundled content, and exercise knowledge search through the normal demo route. Keep the response compatible with both grouped results and flat hits; leave real network and phone-data actions refused.

- Helper extensions referenced by shared views must compile into every target too: after replacing `Color.mix` with `blended` for watchOS 10 compatibility, leaving the helper in `Theme.swift` causes Release archives to fail for Dynamic Island widgets that only include `PersonaFace`. Compile the helper with `PersonaFace.swift` into every target; do not drag the entire app theme into extensions or declare it twice.

## Stable system identity and reversible upgrades (the previous tracker's #6152)

System identity is not the display brand. Public assistant actions keep a stable `persistentIdentifier`; Swift types and titles use the new names. The hidden adapter accepts identities from intermediate versions so actions created by the new build stay recognizable after an old build is reinstalled. Historical literals and the real compatibility type declarations live only in `apple/Shared/NativeStateMigration.swift`.

Xcode 27.1's metadata extractor ignores indirect constant references: the app compiles, but the new Swift type name is read as the system identity. Literal static properties on extensions of concrete types inside the compatibility file are extracted correctly. You must read back `Metadata.appintents/extract.actionsdata`, then install over the old build in place with the same Bundle ID and run the actions the old version actually saved. Rewriting the action blob just to pass the test is not allowed.

The 2026-11-07 compatibility convention replaces the one-shot migration that deleted old data: reads prefer valid new data and fall back to old data; launch only fills in missing new values, and an explicit save is mirrored to the old keys. Compatibility logic never deletes old keys and does not recursively rewrite directories, images, drafts, outbox or recordings. Push keys are backfilled in both directions, preserving bytes and protection attributes; conflicting identities are not overwritten and sources are not deleted. A lock or copy failure is not grounds for generating a replacement identity.

ActivityKit must keep the real nominal attributes type; a Swift alias cannot stand in for a system migration. The old stable type and the new types from intermediate versions share one drawing recipe. An in-place upgrade must check the actual IDs of old activities; compilation, metadata and runtime acceptance are three different kinds of evidence.

In this iOS 27.0 simulator comparison, reinstalling the exact same old build also discarded the original activity IDs; the system log shows the activities treated as uninstalled during installation. Keeping the real type therefore does not prove a lossless simulator over-install, and newly created IDs cannot take the place of old IDs to pass assertions. This does not prove behavior on a real App Store upgrade; that still needs separate acceptance.

After an in-place install the app may already have been launched by the system, and a plain `simctl launch` does not guarantee the passed arguments are read again; the probe launch uses `--terminate-running-process` and injects no new pairing. Icon changes and notification-permission prompts keep the app inactive, so activity screenshot samples are not created; handle these system dialogs with an XCUITest that has a timeout and do not mistake them for a migration deadlock.

After the notification extension decrypts successfully it removes the sealed marker. At that point `userInfo` must be rebuilt from the authenticated payload; the outer routing fields must not be kept, otherwise the app treats the extension result as an ordinary plaintext push and the outer wake or recall fields bypass ciphertext verification. The default group is likewise derived from the successful key and explicitly overwrites both the old and new group fields.

The full unit-test run must also not read or switch the real system icon. Two independent runs both hung on the path where `LarkFeaturesTests` constructs `AppModel`: `AppIconModel.live` reads `UIApplication.alternateIconName` and synchronously waits on the LaunchServices queue already occupied by an icon switch; no blocking frame from compatibility migration or Keychain appeared in the samples. A unit-test host that is DEBUG and has `XCTestConfigurationFilePath` injected uses an icon model with no system backend; business assertions keep injecting `FakeSystem`, while the UI-test target app has no XCTest host injected and still exercises real system behavior. Release does not contain this branch. A test hang must never be reported as a pass.

## Product renames are not signing-resource renames (the previous tracker's #6150)

On 2026-11-07 the default provisioning-profile names in source were updated with the product name, but the existing valid profiles in the Apple account were not renamed, which stopped the release before archiving. Do not treat a string replacement as an account migration, and do not rebuild every profile just to remove the name difference.

The existing names are configured through `app_store.provisioning_profiles`, and the signing preflight and ExportOptions share the same mapping. Verify read-only first, then rerun the release with a new freeze; keep the first failed freeze and its logs. Do not restore the old brand aliases, and do not modify certificates, capabilities or registered identities.

## Outer alignment of the event capsule (the previous tracker's #5962)

SwiftUI's `.frame(maxWidth: .infinity)` centers its content by default; the parent `VStack(alignment: .leading)` only aligns that full-width frame and cannot left-align the short capsule inside it. The event label should add `.frame(maxWidth: .infinity, alignment: .leading)` after `.background(..., in: .capsule)`, so the outer layer takes the row width while the background still follows the content. Do not put the full-width frame before the background, or the short label will stretch as well. The regression test checks both the short label's left edge and the empty space to the right of the background, then light and dark screenshots of the real completion dialog confirm alignment with the body text.

## Compiler-free English catalog keys (#5090)

On hosted images, successful SDK lookup does not prove Xcode can resolve a generic device destination (#1124). Prepare the matching iOS platform/runtime before the first device build, not only before simulator tests; retain the minimum compiler and explicit runtime pin. The failed device build reported that iOS 26.0 was not installed even though the SDK checks passed. The pinned Xcode downloads a compatible patch runtime (26.0.1); forcing `-buildVersion 26.0` returned "not available for download". Let that Xcode select its platform, then require an available stable 26.0.x runtime and pass its exact identifier to the simulator helper. Reject newer minor versions and beta runtimes. An embedded watch app also needs the compiler-compatible watchOS runtime before a generic iOS device build; preparing iOS alone then fails with "watchOS 26.0 must be installed". Prepare and validate both platforms without removing the watch target.

A SwiftUI body can compile on a newer toolchain but exceed the minimum compiler's type-checking budget (#1124). Split List construction, style modifiers and observation/lifecycle modifiers into opaque helper functions. Preserve row content and modifier order exactly; do not add type erasure or container views just to shorten the expression. Verify the minimum compiler on hosted CI, not only a newer local build.

The minimum compiler can reject Boolean autoclosures that capture a main-actor probe dictionary containing `Any` (#1124). Read Bool/Double fields on that actor first, then combine the Sendable scalar values. Preserve the settling criteria and assertions; do not disable concurrency checks or skip the test target.

A Sendable fake transport does not make its stored callbacks actor-safe (#1124). MainActor model-test handlers must retain that function-type contract and be invoked with an explicit actor hop. A detached request against the old FakeHub produced an xcresult host crash and SIGTRAP stack through `swift_task_checkIsolated` and the route callback. Keep the route-table lock outside callback execution so handlers can register responses and inspect requests without deadlocking; verify the minimum-toolchain full run separately from a newer local subset.

Swift Testing method selectors include `()` (#1124). An incomplete pre-existing exclusion leaves an opt-in integration selected, so it appears as `Skipped` in xcresult even when xcodebuild exits zero. Match the declared selection precisely and keep the strict result guard; do not add a skip allowlist. The Reminders round-trip can run on a disposable stock simulator by granting its app Reminders access and setting `TEST_RUNNER_PERSONA_EVENTKIT_ROUNDTRIP=1`; keep its real store assertions and cleanup intact.

Changing the catalog's development language also changes the identity the Swift compiler extracts. Preserve each colliding English translation in its own contextual key and keep explicit English values; do not merge different Chinese or Japanese meanings. Reorder interpolation expressions together with translated argument numbers, and audit reordered expressions for side effects. Named App Intent parameters follow their names, not their old position.

Keep `LocalizedStringResource` and `LocalizedStringKey` arguments as localization values: wrapping a literal in `String(localized:)` is correct for a `String`, but breaks a helper requiring either localization type. Read each helper's signature rather than guessing from its name. Migrate nested literals from the inside out. Without a Swift compiler, reject unresolved raw literals and ambiguous argument types instead of silently guessing.

Source percent signs are literal text, while catalog `%%` is an escaped percent. Parsing `% left` as a printf specifier (`% le`) falsely rejects a valid key. Source-key checks must not run printf normalization twice. Compiler-free checks complement, but do not replace, Apple builds, Swift tests and three-language screenshots.

A catalog can be valid JSON and still fail every Apple consumer (#1123): inserting a complete string entry inside another entry's `localizations` makes the new key look like a locale with no `stringUnit`. The required en / zh-Hans / ja entries may remain valid, so checking only those languages misses it. Reject nested string entries in every locale object, keep new entries as siblings under `strings`, and verify that moving them preserves all translations.


## A generic `StringProtocol` overload takes every literal from its `LocalizedStringKey` twin (2026-12-09, #27113)

When a helper has two overloads, one taking `LocalizedStringKey` and one generic over `S: StringProtocol`, Swift sends every
string literal to the generic one: a literal's default type is `String`, which fits `S` as it is, and Swift ranks that above
converting it to `LocalizedStringKey`. The title becomes `Text(String)`, drawn verbatim and never looked up. From #10571
until #27811, `accessibleConfirmationDialog` did this to 62 confirmation titles written as literals: in Chinese and
Japanese they showed their English key ("Regenerate Persona's Files") over a translated message and buttons. The catalog
held every key with its translations, so no catalog check failed; a UI test waiting for the Chinese title caught it.

Mark the generic overload `@_disfavoredOverload`, as SwiftUI marks its own `Text(_: some StringProtocol)`: a literal then
takes the `LocalizedStringKey` overload, and a `String` (`String(localized:)`, a name) still takes the generic one.
`ConfirmationDialogRuleTests.aLiteralTitleIsLookedUp` keeps the shared rule's overloads disfavored. Before relying on a
helper that takes text both ways, compile a few lines that call it with a literal and a `String` and print which overload
ran.

## Asynchronous HTML sandbox loading and teardown (#2025)

Rule-list compilation is asynchronous; calling only `stopLoading()` in `dismantleUIView` cannot stop an unfinished compilation from reloading the page later. Cancel the previous task and advance the generation on every load; after compilation, check both cancellation and generation. At teardown, remove scripts, message handlers and delegates, then clear the page. A pausable rule-list loader tests both late completion of an older compilation and completion after teardown, without depending on accidental compilation speed.

In shells that retain pages, `onDisappear` does not mean a card has scrolled offscreen. Execution checks scroll visibility, `tabIsActive` and `scenePhase` together; remove the WebView if any condition fails. Replace the bridge instance marker on each load so queued messages from an old page cannot act after an update; this is not a hard CPU / memory quota for scripts.

## Use `EmptyView` for content-free platform stand-ins (#2001)

visionOS lacks iOS drawer gestures; `DrawerPan.NoRowSwipe` (a row mark, gone since #1244 took the swipes off Agents' rows) only needed a content-free background. `Color.clear.frame(width: 0, height: 0)` adds unnecessary fixed dimensions; iOS token checks scan shared source and do not ignore visionOS branches. Return `EmptyView()` directly: no drawing, no layout space. Do not add zero-size tokens for the stand-in, raise the baseline or add exemptions.

## Preserve platform defaults when simplifying navigation (#1653)

Compact iPhone width uses only the shell. Regular-width iPad keeps its sidebar and Inbox / Settings routes; making compact navigation unconditional across platforms would remove that split-screen behavior. Shared root tab components still serve Mac and Vision: removing a phone-only branch is not permission to delete those components or their badges, foreground scopes and destinations. Follow every platform caller before deleting a shared view, and protect the compact shell, regular sidebar and desktop / Vision tabs with compiler-free source checks.

## Keyboard-dismiss button and model display in the composer (#2200)

- 2026-11-05: removing the keyboard-dismiss icon also requires removing any conditional row created solely for the button; no transparent placeholder. Main and Agent chats share `ShellComposerBar`. `composerTyping` still controls header collapse in the sidebar layout; `Keyboard.dismiss` and `Theme.Icon.dismissKeyboard` remain used by gestures and terminal key bars and must not be deleted globally.
- GPT `name` formatting is display-only; preserve versions and suffixes. Model picker entries expose friendly names through computed properties; keep `AgentModel.id`, `name`, configuration values and request encoding unchanged. A distinct custom `name` takes precedence. Do not change generic `Fmt.model` or opportunistically shorten non-GPT labels that previously only lost the provider prefix. First confirm UI regression tests fail on the old implementation, then verify both layouts, main chat / Agents, keyboard shown / gesture-dismissed, and button sizes with long labels.

## One control in both of the composer's shapes (#7278)

- A control written in two branches (`if !expanded { plus }` beside the field, `if expanded { row(plus …) }` under it)
  is two views: each open and close removed one and inserted the other. In a 60 fps recording of the iPhone 17 Pro
  simulator, closing with Hide Keyboard showed no + for 12 frames (about 145 ms) while the box travelled, then the
  line's + faded in at its final place and stood still while the box's bottom edge went on another 28 pt. Keep such a
  control one view in one place in the tree and let a layout move it (`ComposerBoxLayout` places the field and the box's
  two corners for either shape); only what one shape alone has fades. Afterwards the + kept its distance to the box's
  bottom edge in every frame (within 0.5 pt).
- Check it from the recording's own frames (`simctl io recordVideo`, `ffmpeg -fps_mode passthrough`): in that
  simulator the box changes shape within one frame as the keyboard starts to move, and what follows is the keyboard's
  motion. A `-UIAnimationDragCoefficient` launch argument did not slow SwiftUI or the keyboard there.

## A refresh task must not change its own key before the request completes (#1860)

After extension-page `invalidate`, using `stale` as `.task(id:)` and clearing it at refresh start makes SwiftUI cancel the network request that task is awaiting. The mock receives the redraw request but the app keeps the old page; all four appearances fail, while unit tests calling `refresh()` directly miss it.

Use an invalidation revision as the task key and handle the flag after completion. Cancelled requests do not consume invalidations; new events received during a request must not be cleared by an older request. Defer while an operation is busy and retry afterwards. Test cancellation and concurrent events with controlled async responses, then verify the whole WebSocket → redraw path in a real-app UI test. Multi-hub invalidations must also carry the group; matching only extension id is insufficient.

## Extension management confirmations and drafts (#1861)

- A `TimelineView` directly in a `List` may generate a blank row even when its content is temporarily empty. Preview expiry does not need per-second redraws: a page task waits for the earliest expiry among the main package and members, then updates confirmation state. No updates after cancellation; still check actual time before submission. Use a UI test that really waits for expiry and verifies the button is disabled.
- If an initially empty view in a `List` only returns `EmptyView`, its attached `.task` may never start. A template menu that only appears after a request should be loaded by the nonempty page and receive templates as input. Real UI tests expose "API readable, unit tests pass, entry never appears".
- `confirmationDialog` may set `isPresented` back to `false` before running the button action. Buttons must not reread a cleared optional selection to decide whether to execute: template actions capture the selected template; `cascade`-disable actions receive `cascade` explicitly from the confirmation button. Cancellation produces no second request.
- Appearance changes rebuild views through `RootView.id(look)`; keeping settings navigation in `AppModel` preserves the page, not its `@State` form. Store unsaved drafts in memory scoped by hub / extension, retain them when rereading, clear after successful save. Unparsed numeric input is also a draft; comparing configuration JSON alone is insufficient.
- UIKit providers for dynamic `Color(light:dark:)` have different identities each time; equal numeric colors do not imply SwiftUI `Color ==`. When changing static role colors into computed properties, keep default colors statically cached and create extension role colors only once per `StyleSpec` composition. Do not hide repeated color-object creation by changing existing tests to RGB comparisons.
- A collection's main preview being unexpired does not guarantee valid members: check every member's expiry, unresolved dependencies and permission digest. When uninstall returns `removed_members`, report only members actually removed successfully, not all members inferred from main-package success.

## The dictation bar's wave and measuring it (#5843)

- **A frame-by-frame `Canvas` costs app CPU off the main thread**: `Canvas(rendersAsynchronously: true)` in `TimelineView(.animation)` kept the main thread
  below the composer it replaced, but RenderBox drew a new texture every frame on its own threads (through the simulator's
  emulated Metal) and the app's total CPU went up. Redrawing only per sample and sliding with a SwiftUI `.offset` animation
  was worse still: SwiftUI steps that animation on the main thread every frame. What fit: the canvas drawn once per sample
  (`TimelineView(.periodic)`), in a view whose layer Core Animation slides (`WaveStripView`), each tick restarting the slide
  from the layer's presentation value. Listening: app CPU 8.3 % against 11.0 % before (iPhone 17 Pro simulator).
- **Switching a view between `if timeline { … } else { … }` builds it again**: the strip's hosting controller was rebuilt on
  every open and close, a long frame each time. Keep one `TimelineView` and slow its schedule while idle.
- **Measure a container the content cannot size**: a strip one pitch wider than the wave, measured through
  `onGeometryChange` on a container that fit it, widened on every pass, a layout loop that left the window blank.
- **Two blocking calls hide in "simple" taps**: `AVAudioSession.setActive(false)` blocks the main thread for about 50 ms
  (`Dictation.stop(settling:)` lets it go later, off the main thread); a cold `UIImpactFeedbackGenerator`'s first impact
  blocked 100–600 ms on a simulator (keep one generator and `prepare()` it ahead).
- **Measuring taps with XCUITest measures XCUITest**: every `tap()`, coordinate taps too, takes an accessibility
  snapshot of the app on its main thread (about 80 ms over a long conversation), inside the measured window. Drive the
  touches from the host with `idb ui tap`, start and stop `FrameStats` with `simctl spawn … notifyutil -p
  com.persona.perf.frames.start|stop`, and wait for the app's report to reach the mock before switching its label.
- **Simulator CPU numbers have modes**: for several minutes after installing a freshly built binary, the app's listening
  CPU sat near 18 % instead of 8–11 %, with no view bodies or pushes, then dropped. Alternate old and new builds, let the
  machine settle after a build, count the first round after an install as warm-up, and compare like runs.

## Video export

- 2026-11-04, #1045: generated gray video triggered `EXC_BREAKPOINT / SIGTRAP` in a real compression test, with the stack in Swift AVFoundation's `AVAssetExportSession.ProgressStates.Iterator.StateInternal.init`.
  Do not mistake a `progress`-observer crash for encoding validation failure or skip H.264 / duration assertions. Read the session's scalar `progress` cancellably instead; on success or failure, cancel and await the observer before reporting completion or throwing. Already-cancelled operations never start export.
  Verify real MP 4 / H.264, duration, final `progress` on success, no file on cancellation, and no callbacks after failure. `progress` is deprecated in newer SDKs but still available; retain Xcode 26.0 compatibility. The actual crash environment was Xcode 27.1.
  Polling must preserve session actor ownership: pass only Sendable file URLs to an internal `ExportJob` actor, which creates and exclusively owns the asset / session. The observer accesses `self.session` in the same isolation as async export. Do not force the entire non-Sendable SDK object into `unchecked Sendable`.

## Chat lists and scrolling

- **A view pinned inside a scrolling row takes the list's top from a named space on the list, not from `.scrollView`** (#25186): `geometry.bounds(of: .scrollView(axis: .vertical))` is the scroll view's visible content area, which leaves out its content margins. The chat keeps the open Agents header's whole height as a content margin (`contentMargins(.bottom, headerRoom…)` on the flipped list), so a code block's title bar pinned from that space sat about 100 pt under a folded header. A `.coordinateSpace(.named(…))` on the list itself (after its flip) gives its frame; the header's height as folded now goes on top of that. A `visualEffect` reading both converts through the list's and the rows' flips by itself, so no special case for the upside-down list was needed, and nothing is written to state while scrolling (`PinnedCodeBar`, `CodeBarPin`).

- New-shell sidebar menus, chat names and body text use the same Dynamic Type level; do not apply `.shellScaled()` to the entire sidebar, since it enlarges another step (17 pt → 19 pt at standard settings),
  making two `Theme.Font.body` labels different. The Persona title keeps `display`, still following system and small / standard / large settings.

- After `List` reorder, insertion above or row-height changes, it preserves scroll offset, not the reader's row (2026-11-02, #339): a push reordered spaces above the middle of Agents, replacing the space onscreen entirely and removing the tested row. Preserve it yourself: rows report window positions with `onGeometryChange`; before changing data, remember the middle row,
  then adjust `contentOffset` by the difference after sorting (`ReaderAnchor`); skip at the top, during touch or scrolling. Two pitfalls: `List` later relays out upper rows using real heights, so correct on every position report for a short interval;
  if the row moves offscreen, recycling stops `onGeometryChange` and only `onDisappear` arrives; first bring it back with `ScrollViewReader.scrollTo`, then correct.
- `ScrollView` + `defaultScrollAnchor(.bottom)` + `LazyVStack`: jumping to distant ids drifts because real heights of upper lazy views differ from estimates; use `-fromSeq` to verify historical rendering.
- Do not attach an inverted chat list directly to the safe area: add a 1 pt empty view above and put the composer in the lower `VStack`. `ignoresSafeArea` plus inset padding can blank the screen and misalign the top when the keyboard appears.
- Invert the chat list (`scaleEffect(x:1,y:-1)` on both `ScrollView` and rows): newest messages are at offset 0, so jumping to latest is always exact. Handle safe areas yourself
  (`ignoresSafeArea(.container, edges: .vertical)` + `contentMargins` using actual insets), and disable iOS 26 `scrollEdgeEffect` (otherwise the whole page becomes hazy).
  Jump only to offset 0 (latest); programmatic distant jumps or `defaultScrollAnchor(..., for: .sizeChanges)` still blank when lazy estimates are wrong.
- `.scrollDismissesKeyboard(.interactively)` does not work on inverted chat lists (2026-11-05, #1823): dragging the chat with the keyboard open never dismisses it.
  Call `Keyboard.dismiss()` on `.interacting` in `onScrollPhaseChange` (actual dragging), not `.tracking` (could still be a tap, dismissing "`Other` answer…" inputs),
  or `.animating` from streaming content. Upright lists (assistant home, new-shell home, GitHub chats) are unaffected and need no change.
- Intermittent blank chat lists (`LazyVStack` + bottom anchoring): jumping by estimated height lands in an unrendered region. Jump to a sentinel id after layout and retry until it is truly visible;
  do not default `atBottom` to true (a blank screen then has no arrow to tap). Verify with scripted repeated cold launches and chat-region pixel standard deviation.
- Restoring saved reading position after cold launch (2026-11-03, #597): initially only the latest two turns are available (`ChatCache.tail`, hub `turns=2`, subscription backlog),
  excluding the previously read row; the old code gave up at bottom (returning during the same run worked because pages remained in memory). Now if absent with older history available, page backwards to find it (10 turns per page, node's maximum; at most 10 pages, giving up beyond ~100 turns at latest).
  Leaving during lookup does not delete the saved position (the screen still shows cached bottom); stop if a page fails or adds no items.
  Wait for rows before deciding absence: `ChatStore.loadedOnce` becomes true on merge, but background row rebuilding finishes at `backlogBuilt`; after paging, wait for `isRebuilding` false.
  Default mock returns all history and misses this: `/mock/paging?on=1` emulates hub paging (enabled in `ChatFollowTests` cold-launch cases, with `/mock/delay` to show cache first).
- After `scrollTo(id)` far from latest, the bottom sentinel may never report invisible through `onScrollVisibilityChange` (lazy loading removes it entirely), leaving `atBottom` true:
  restoration resumes following and the next reply drags the reader to latest (#597). On landing more than one screen from latest, set `atBottom` false (within one screen the sentinel remains alive and callbacks are reliable).
- Do not wrap potentially many rows into one child view (a `VStack` inside `LazyVStack`): hundreds lay out at once, blocking the main thread and blanking the page; make independent lazy rows.
- One very long finished answer is the same mistake inside a single row (2026-11-12, #4970): a 33,000-character report (9 tables, 12 code blocks) was
  one `Markdown` row. MarkdownUI's `BlockSequence` keeps the space between blocks in `@State` filled from `onPreferenceChange`, keyed by each block's deep
  `hashValue`: the whole document is laid out, then evaluated and laid out again, hashing every block (a 1.2–3 s frame on opening the chat). Every
  table's border and row backgrounds are a `GeometryReader` over anchor preferences, re-run on each scrolled frame for every table of the row. Agent
  chats draw such answers as parts (`AnswerParts`): cut only between blocks whose margins the theme fixes, since MarkdownUI spaces blocks by
  `max(bottom of one, top of the next)` and a list or quote takes the largest margins inside it. Check spacing by pixels against the whole answer in a
  window (`AnswerPartsLookTests`), not `ImageRenderer`: one pass of it draws the blocks before their margins arrive.
  - Parts trade the opening freeze for drawing as they come into view: the lazy stack drops a part's layers once it scrolls far away, and drawing
    many distinct CJK glyphs is most of the main thread's work in programmatic jumps; jumps to the newest end now run
    on the list itself ("Animated jumps redraw every text they pass", #5076). Finger scrolling stays in budget.
  - Whatever acted on the row acts on the message, not the part (#5221): with each part's long press lifting its own words, the lifted card showed a
    fragment of the answer and Select Text selected only it, while Copy (the bar's text) still took all of it. The part's press lifts a copy of every
    part (`AnswerPartsLift`), lazily: a copy laying out every part at once would bring back the cost the parts took out of the chat. Its words
    are selected only after all of its parts are laid out, since the text view over them follows every line. When splitting any message into
    rows, list what reads the row's view (long press, selection, accessibility, share as image) and check each against the whole message.
- Check that a scroll measurement moved the list before trusting it (#4970). `-showPagePerf`'s glide and `-showListOffset` move the `UIScrollView`
  themselves; a chat not told a finger is on it keeps following its newest end and puts its stored `ScrollPosition` back as rows size themselves, so
  the list barely moves and the numbers look excellent. Chats register a per-list hook (`PagePerf.touchers`): a single static one was taken by Persona's
  own conversation, mounted in the shell at the same time. `-scrollTrace YES` writes the list's offset per frame; screenshots at two moments show it too.
- Lists whose rows expand themselves (topic-card **Expand**) must not use `LazyVStack` + `scrollPosition` (2026-11-04, #1087): after expanding the app never idles
  (no UI snapshot for 60 seconds on iPhone simulator; iPad or shorter cards happen to settle), only after the chat was previously opened (cached, all topics shown immediately).
  Eliminating animation, bottom anchoring, following, `.alignment` and position writes changed nothing; removing the `scrollPosition` binding or using `VStack` fixed it.
  Likely repeated estimated positioning and real-height measurement of offscreen lazy rows (SwiftUI internals were not inspected). Topic groups use `VStack` (`LarkChatStack`),
  with `onScrollVisibilityChange` for on-screen-only work. Upstream row-based position holding (`scrollTargetLayout`, `LarkHistoryHold`) later made this test pass alone,
  but still hang after others in the suite (11/04 evening), so it is not sufficient. This does not contradict the preceding warning: topic pages start at 40 and add 40; hundreds are needed to hit it.
- SwiftUI `onScrollPhaseChange` enters `.animating` for incoming content and programmatic offsets too; to respond only to users, check `.tracking` / `.interacting`.
- Finger-following collapse / expansion (Safari-style bars) is not "toggle state + animation": put 0…1 `progress` in a separate `@Observable` read only by that small view,
  write it per scroll `frame`, and overlay the moving piece rather than changing content frames (which relayout the entire page and jump messages). Snap on release.
- Chat-row bodies reevaluate during scrolling and streaming: cache text-derived Markdown, paths / links and tag-stripped text by message id (`RowMemo`, `TextMemo`),
  warming in the background after loading. Do not run regex / NSDataDetector in body (measured largest main-thread hotspot).
  - Inbox filters, tiers and source chips are prepared in one pass in the same complete snapshot; sorting handled items is done only on expand (2026-11-07, the previous tracker's #5730). Reuse by the Store's full change sequence number and filter/search/localization keys; optimistic updates, rollbacks and new payloads with the same id/version must all invalidate synchronously.
  - Keeping the Store's original array cached long term makes a single-item change trigger copy-on-write of the whole array; paths with a complete change sequence number keep only derived arrays, do not hold the source array, and do not compare item by item on unrelated redraws. Independent callers without a sequence number still compare full values; a hit with equal values but different storage must update the source reference to avoid a linear comparison every time.
- Do not write page `@State` in row `onAppear` / `onDisappear`, even invisible bookkeeping (2026-11-03, #674):
  Lark chat rows updated "seen" and report timers on entry, receipt bookkeeping on exit, repeatedly reevaluating the entire page during scrolling and doubling dropped frames.
  Keep invisible bookkeeping in a class held by `@State` (`LarkChatBook`), whose writes do not invalidate views; visible counts / receipts remain state, written only when actually changed.
- Do not construct WKWebView on the main thread while scrolling: preload links only for recent replies (within 15 minutes); preloading every old reply caused 1–2 second freezes.
- A pooled WKWebView keyed by its link's URL carries the page the user browsed to, and its back/forward history, into the next opening of that link
  (2026-11-11, #4074: a PR link reopened on an issue page). Hand a view out for one opening only: `dismantleUIView` gives it back and the pool drops it
  (`WebViewPool.release`). A WKWebView's history cannot be cleared, so a fresh opening needs a new view. In a unit test neither
  `loadHTMLString` nor a script's `history.pushState` adds back/forward entries (iOS 26.5 simulator), and a UI test's synthesized edge swipe
  does not start WebKit's back gesture: a followed link in a UI test (`LinkSheetReopenTests`) is what builds real history.
- Scroll bookkeeping (visible rows, touch state) belongs in unobserved objects (`ChatScratch`); writing `@State` reevaluates the page. Cache derived rows by
  `ChatStore.version` and similar keys. Decode WebSocket messages on callback threads, not after returning to main.
- `ScrollPosition.scrollTo(y:)` also zeros horizontal offset: with `contentMargins(.horizontal)`, the page sticks to screen edges.
  Vertical jumps use `scrollTo(point:)` with current x (`ChatView.scrollList`). `scrollTo(id:anchor:)` lands by estimates for unrendered rows;
  for precision, jump then correct once or twice using measurements. XCUITest frames for inverted rows are wrong (offscreen); use in-app DEBUG probes.
- Upright chats with composers in `safeAreaInset(edge: .bottom)` (Lark chats, topic overlays, 2026-11-03, #672): the composer inset is accounted for; these hide the last message:
  - Opening at a message uses `defaultScrollAnchor(.top)`, leaving offset unchanged when keyboard or quote bar consumes bottom space, putting the last screen under the composer.
  - Post-send `scrollTo(id: new row, anchor: .bottom)` aligns a ~7 pt box at the row top, not the full row: 56 pt and 78 pt rows stop at the same offset.
  - `ScrollPosition.scrollTo(y:)` starts at content top, while `ScrollGeometry.contentOffset` starts at inset top (top is −top inset), differing by that inset.
  - Animated `scrollTo` during keyboard inset changes is swallowed: phase becomes `.animating`, offset stays fixed.
  - `LazyVStack` content height alternates between estimates (measured 39 pt apart), making computed offsets wrong.
  - Solution (`LarkFollow.swift`): while following, use `defaultScrollAnchor(.bottom, for: .sizeChanges)`; the scroll view knows real row heights. When not at bottom, add nonanimated `scrollTo(edge: .bottom)`. Split original anchors by role (`.initialOffset`, `.alignment` unchanged).
- Prepending a page to upright chat (`LazyVStack` + `scrollTargetLayout` + `ScrollPosition`, 2026-11-04, #1033, measured in simulator):
  id-based position holding preserves the first target, the top History header, not a message; the read message moves down exactly one page (pixel-verified page height), immediately hitting the top again and requesting another page.
  `defaultScrollAnchor(.bottom, for: .sizeChanges)` fails too (anchors switched during insertion only affect later changes; switching earlier also fails); moving the header outside `LazyVStack` into a wrapping `VStack` blanks the screen.
  Solution (`LarkHistoryHold`): on page arrival, choose the middle visible row from `onScrollTargetVisibilityChange`; attach `onGeometryChange` only there, reporting its content-coordinate position,
  and directly adjust `UIScrollView.contentOffset` by each delta (like `ChatPin`). Content coordinates do not change with scrolling; touch and inertia work normally; messages below do not affect it. Do not compensate by total content-height change: movement of that row's own date separator adds a 58 pt error.
- `onScrollGeometryChange` only calls back on changes, not its initial value: a short chat starts "near top", and a Bool-only value never triggers automatic loading (#1033). Include content height so initial layout reports.
  Conversely, during first landing, account confirmation or foreground return, the list has not reached its opening position: reopening with pending messages briefly stops at top (offset equals top inset), immediately requesting history (measured logs). Wait for settling at these times, then inspect actual geometry (`requestHistoryWhenSettled`).
- Bottom **Load updates** spinner paging via `onAppear` (2026-11-05, #1034): after one page it remains visible, so `onAppear` never repeats and loading stalls;
  `.task(id: cursor)` goes too far: lazy lists construct nearby offscreen spinners and run their tasks, loading from first unread all the way to latest.
  Solution: track true screen visibility through `onScrollVisibilityChange` in unobserved `LarkChatBook`; request only when visible, then wait for page layout and request again only if still visible.
- After replacing the whole window (returning to latest local tail), `scrollTo(edge: .bottom)` ending recomputes `larkFollowsEnd` from geometry before the new window is laid out, falsely marking not-bottom.
  To detect the user leaving bottom, track touch (`onScrollPhaseChange` entering `.tracking` or `.interacting`; some drags skip `.tracking`), not that moment's geometry.
- Freezing inverted history must not cut by row id: ids change as turns `progress` (answers absorbed into work rows, multi-message turns merged into `wt-`),
  so lost ids invalidate the freeze and push visible content (319 pt measured before fix). Rebuild rows from the item snapshot taken on leaving latest (`ChatView.Frozen`); verify with `-showFreezeProbe`.
- Before putting BeautifulUI components in chat lists, inspect appearance work. Lazy rows are repeatedly rebuilt; components starting `.task` and entrance animation (`buiEntrance`) on every appearance
  drop frames in long work cards: unmodified ThinkingState in a 650-step card increased Debug simulator hitch duration from ~11 to ~21 ms/s; removing both gave ~13.7.
  Fix these in the BeautifulUI repo, then copy the whole package into `apple/Packages/BeautifulUI` (`VENDORED.md`); do not modify library code in Persona.
- Expanding / collapsing inverted chat content must pin the header (`ChatPin`, 2026-10-31): new content pushes the header and everything above upward (thinking 40 pt, work card ~440 pt, second tap hits another step).
  Report screen position + content coordinates from the same layout; offset = offset at tap + header movement in content. Do not calculate from reported offset (one-`frame` lag overshoots and oscillates).
  `ScrollPosition.scrollTo(point:)` initially lands correctly, later differs by a content margin (10 pt), then returns; stored `ScrollPosition` (`edge: .top`) reapplies on content changes,
  jumping to latest for a `frame` when hub steps arrive. While pinned, set `UIScrollView.contentOffset` directly (`ChatPin.Finder`), clearing stored position at start.
  `scrollTo(id:anchor:)` anchors the entire row, so an expanded card is one row and cannot pin its header. Only chats taller than the screen can be fully pinned (`MOCK_LONG_HISTORY=1`).
- The hub continuously pushes lists, machines and steps; every push reevaluates consumers. Do not attach active controls to them (`docs/archive/apple/live-updates.md`):
  toolbars in data-driven views are resubmitted to UIKit each push, resetting open overflow-menu scroll position even with unchanged content. `ChatsView` handles navigation / toolbar, `AgentsList` handles the list
  (after splitting, `ChatsView.body` must read `searching`, otherwise chats opened from search retain the system navigation bar, `SearchOpenTests`);
  closure environment values in body (`.environment(\.openFile) { … }`) are new each time, reevaluating every reading row (all visible work steps per push); use once-created `ChatActions`.
  A closure read from the environment is reported changed each time SwiftUI looks, even the same one handed down once (`_printChanges`): a list moving windows, a tab switch or anything above
  that makes SwiftUI look at a row's inputs again runs every row that reads one. Hand an object down instead, one for the life of the view that makes it (`FileOpener`, `SpaceOpener`,
  `SplitShowList`, #10303); a `Binding(get:set:)` and a binding through `Bindable` are reported changed the same way, a `@State` binding is not;
  observe `model.session(key)` per session (`SessionCell`), not all-machine lists. Keep fullscreen viewers and row expansion state on the page, not lazy rows.
  Measure with `LiveUpdateTests` (`/mock/churn` continuous pushes, `-perfCounts YES` reporting body counts and main-thread time per round).
- Badges (pending count, Inbox Needs you) change almost every push; their consumers must not contain pages or menus (2026-11-01, TestFlight 70 "it's back", `docs/archive/apple/live-updates.md`):
  changing `Tab.badge` rebuilds its page even without parameters, resetting open overflow menus and reevaluating entire chats.
  Wrap every `Tab` page in `TabPage { … }.equatable()`. Changing `Menu.label` relays out and resets open menus; put counts / red dots in small self-observing views beside it
  (`WaitingBadge`), with menu hosts not reading per-push data. Mock must push `inbox` and `interaction`
  (`/mock/churn?inbox=1&waiting=1`); run default compact shell and regular-width sidebar navigation in both styles.
- Row parameters containing closures or structures with strings / arrays (`Item`) make SwiftUI treat them as changed every time: each push reevaluates the page and all visible plus lazy-buffer rows
  (~45 in a long Persona main chat, 2026-11-01). Chat bubbles, replies, work rows and composer all use `Equatable` + `.equatable()`, comparing only messages;
  permanently mounted but hidden content (closed sidebar) must not read changing `allSessions`; use its previous value while hidden.
  Streaming full text arrives every 80 ms: split and cache completed blocks (`StreamChunks`), redraw only the last. Measurement: `docs/operations/testing.md` ("Persona page (long main chat)").
- Do not sort lists by last update or let pushes touch them while scrolling (2026-11-01, TestFlight 77, `docs/archive/apple/live-updates.md` ("Forced refreshes while scrolling")).
  Real hub pushes a machine's sessions every 2 seconds with new `updated_at`; state + last-update sorting reordered spaces on 36% of pushes and jumped the screen.
  - Sort by a time independent of each output: working sessions by work start (`Session.sortDate`, `SpaceGroup.sortDate`).
  - Hold pushes during touch, inertia, covered pages or another tab; land together 0.5 seconds after stopping, at most 5 seconds even with continuous scrolling;
    never hold needs-you, questions, offline or errors (`docs/apple/ios-state.md` ("Timely (bounded)")). The list reads only an intermediary (`AgentsFeed`,
    `withObservationTracking` following the model), with an unobserved hold switch. A list `@State` snapshot would redraw at scroll start.
  - Holding must actually block pushes. These leaks still reevaluate each push:
    - Reading the model in `onChange` / `onScrollPhaseChange` counts as body observation.
    - UserDefaults writes invalidate every `@AppStorage` view. `AgentSync` wrote on every chat fetch, every few seconds on a busy hub:
      changing state belongs in `StateCache`, not UserDefaults.
    - Each `List` row remembers its own dependencies: after body switches to snapshots, unredrawn rows still observe old `model.machine` / `model.session`
      and redraw on pushes. Rows must not read the model directly: populate an unobserved lookup table (`AgentsList.Lookup`) in body and read it from rows;
      pass child values from the list (`InteractionPreviewCard(machine:agentLabel:)`, `model.isMuted(session)` rather than `isMuted(key)` via `model.session(key)`).
  - Even identical data updated in `List` triggers estimated remeasurement (70 pt difference per row), changing offscreen heights and jumping hundreds of points.
    It also occurs when landing between drags, only jumping on the next touch. This intended landing is `landed` in `PerfScroll`, not interruption;
    do not delay landing to hide it, leaving onscreen data stale too long.
  - `onScrollPhaseChange` works on `List` (iOS 27 simulator measured). Callback-only scroll state belongs in an unobserved object; `@State` reevaluates on every phase.
- A resizing TextField in the same tree as a long list causes root-to-page relayout and visible lazy-row remeasurement (~10 ms per typed character).
  Put it in its own hosting controller (`LayoutIsland`), measuring internally and reporting height; the page relays out only when height changes.
  Do not use `sizingOptions = .intrinsicContentSize`: tested, the composer failed to grow while typing (2026-11-01, `ComposerGrowTests`).
  `ShellComposerBar` expands from a line to a card and does not use isolation: long-text snapshots repeatedly time out even on a new simulator; retain its tree. Isolation belongs only on compatible desktop composers, not the iOS shell or regular-width card.
  Content drawing beyond its bounds cannot use an island: the hosting view only accepts in-bounds taps, so visible overflow taps hit the underlying page.
  BeautifulUI `PromptBar` places `/`, `@`, + and model menus above the composer, making all untappable inside it (2026-11-02, `BeautifulStyleTests.testCommandMenuTakesTaps`); this style also skips islands.
  Do not transfer environment by replacing `.environment(\.self, context.environment)` wholesale (2026-11-04, #995, #1006): it includes the outer hosting controller's own values
  (`RenderingRootViewKey`, hosting controller, toolbar context), overwriting the island's. Under a chat navigation hosting controller,
  the island disappears from accessibility: composer, + and send become one childless `Other`, unreachable to VoiceOver / UI tests on every launch (`ComposerAccessibilityTests`).
  Transfer values explicitly (`IslandEnvironment`: AppModel, shell, shellChat, buiTheme, text size, colors, language, direction, tint); add further page values when needed.
  `DrawerSidebarHost` also copies the whole environment but is at root and has a normal tree. Diagnose by writing `String(describing: env)` on both sides and comparing keys / values (only host-related ones differ);
  failed attempts: container controller, removing `EquatableView`, height-measuring `fixedSize` / `frame`, root `.accessibilityElement(children: .contain)`.
- Composer "only shows the last line": first measure card height in screenshots (2026-11-03, #909). On device the card already had two-line height, one line of text and an empty line;
  SwiftUI `VerticalTextView` (`UITextView`) remained scrolled down one line, rather than failing to grow.
  System simulator keyboard, Pinyin marked text and a custom keyboard extension could not reproduce it. After height changes, `ShellComposerBar` pulls focused text-view offsets
  back from beyond the content end (`TextViewScroll`), doing nothing to in-range offsets. Do not determine height with hidden `Text` line measurement:
  `Text` does not compress fullwidth punctuation while the composer does, differing by one or two characters at wraps.
- Before sending, commit ongoing input-method composition rather than reading only the TextField binding (2026-11-05, #2203): with WeChat Input in main chat, send transmitted only the first half,
  unlike other keyboards. Third-party keyboards often retain unconfirmed marked text (already Chinese, underlined, appearing complete); SwiftUI bindings need not follow every extension step,
  and clearing can cause the keyboard to reinsert unconfirmed text. All three composers (`ShellComposerBar`, `ComposerRow`, `PromptComposer`) now use
  `TypedText.commitFocused`: if focused, call `unmarkText()` (as tapping elsewhere does), update the binding from the text view, then send.
  The simulator cannot reproduce WeChat Input itself: a keyboard-extension-only app following `testing.md` exposed `setMarkedText` / `unmarkText` / `insertText` buttons;
  stepwise bindings kept up (including marked text), while dozens of `setMarkedText` calls in one button corrupted both SwiftUI and plain `UITextView`,
  implicating the keyboard-extension channel, not a valid reproduction. `TypedTextTests` directly test `UITextView` marked text and lagging bindings.
  Set keyboard lists without Settings through `simctl spawn <udid> defaults write -g AppleKeyboards -array <extension bundle id> …` and `com.apple.Preferences KeyboardsCurrentAndNext`; it is active at launch.
  System Pinyin is `zh_Hans-Pinyin@sw=Pinyin-Simplified;hw=Automatic`; during candidate selection the space key says `选定` ("Select").
- Do not wrap `List` rows in custom views merely for `Equatable` then put `.swipeActions` / `.contextMenu` inside body: tested 2026-11-01, both pushes and scrolling slowed
  (UIKit reconfigures cell swipe actions every time). Reduce Agents push cost by batching (`AppModel.applyPendingSessions`).

## Dynamic thresholds for the long-message composer (the previous tracker's #5685)

- Take the available height from the composer's bottom edge position in the window minus the top safe area, not from the composer's own height. Its own height changes with the input, so using it for the line-count cap creates a feedback loop; window coordinates also avoid letting a separate hosting controller's local "global" coordinates skew the result.
- Once the expand button appears, the text's right margin grows. The measurement that decides whether to show the button always keeps the unindented width; otherwise the new margin makes the text wrap again and deleting characters to the boundary flickers. The actual height stays controlled by the native `TextField.lineLimit`; do not force the height with a hidden `Text`. The hidden measurement only judges the threshold, and native punctuation compression can make it differ by a few characters.
- Do not force the height with `TextField(axis: .vertical).fixedSize(horizontal: false, vertical: true)`: measured on a real multiline native text view, the actual/accessibility range reaches into the toolbar, so a test point at the end of the text is taken by the toolbar and the keyboard does not appear. Keep the native constraints and `lineLimit`, and allocate space through the text area's `layoutPriority` and a minimum height that includes the button offset.
- The button's visible icon is small, but its hit area grows with Dynamic Type. When the quote bar compresses the text area, the original minimum height alone is not enough: the button's top offset lets the hit area reach into the bottom toolbar; the minimum height must include that offset, and the reserved right width must use the actually measured hit-area width. `assertCorner` checks both that the icon belongs to the text area and that its hit area does not enter the toolbar.
- The bottom send area of a full-screen page is laid out as a sibling of the editor. When switched to `safeAreaInset`, the measured `TextEditor` accessibility range still extends to the keyboard and overlaps the send button, and the quote button cannot be tapped reliably either. After changing to an explicit vertical layout and giving the in-page quote area its own identifier, both main chat and Agent quote regression tests pass. The tests also check the edit area and send area do not overlap, and do not treat "element exists" as "is tappable".
- At the threshold the button indent changes the wrapping, and the native text view sometimes keeps the old visible range, so the just-typed last line is clipped by a few pixels. On iOS, after the height-change layout completes, first correct the out-of-bounds offset, then `scrollRangeToVisible(selectedRange)` to keep the cursor visible; do not modify the text or selection, and do not trigger this when the user only scrolls manually. Screenshot review confirms all three lines show completely, and the cursor transfer test keeps passing.
- UI tests no longer assume "it expands after more than two lines": the cap differs on small screens, large screens and after the keyboard collapses. Type line by line to find the current threshold first, then test that it stops growing, its top-right position, expand/collapse and deletion. After the keyboard collapses the cap rises, and drafts that do not reach the new cap may no longer show the button.

## Navigation

- Markdown in a file-preview `.sheet` inherits the chat page's `openURL` (2026-11-03, #796): tapping only changes the underlying chat's link state; the file drawer hides the link drawer until closed. The current presentation layer must own link state and presenter and override `openURL` / `openLink`; do not close the file first or retry the underlying presenter after a delay. Pass the original chat key; closing the link retains the file and reading `position`. Tap-test both file entry points, normal web pages and port forwarding.

- "Main page over the sidebar" and "two adjacent pages sliding together" describe different spatial relationships (2026-11-02, #341): the underlying sidebar stays horizontally fixed with only a subtle upward lift; centered scaling moves text sideways, while strong fading makes it seem newly created. Neither substitutes for the lift. Check intermediate drag frames; fully open screenshots look identical. Unit tests require x displacement 0, scale 1, opacity 1. Keep the sidebar's separate hosting controller; progress changes only transform, not per-frame list layout.
  Check extracted frame collages too: `ffmpeg` `-t` plus `tile` can exit 0 without a PNG. Use `-ss`, limit collages with `-frames:v 1`, confirm the file `exists` and actually view it; command success is not screenshot acceptance.

- NavigationStack root `.task` / `onAppear` reruns after pushing and returning: do not unconditionally restore saved defaults, overwriting choices just made on a child page (new-chat launcher reverting to the previous selection).
- Put environment values for pushed pages (e.g. `feishuOpen`) on NavigationStack itself; pushed pages do not inherit values attached only to root content.
- Hiding the navigation bar (`.toolbarVisibility(.hidden, for: .navigationBar)`) also disables edge-swipe Back; enable `interactivePopGestureRecognizer` yourself.
- iOS 26's swipe back from anywhere on a page (`interactiveContentPopGestureRecognizer`) cannot be switched back on the same way (#9971).
  UIKit gives it no touch at all on a page that hides the system's Back, with its bar or by `navigationBarBackButtonHidden`: the recognizer
  stays enabled with your delegate, but it is not in `UITouch.gestureRecognizers` and no delegate method is called (logged on the
  iPad simulator, iOS 27.1; the swipe did nothing on the iPhone and open Duo simulators too). The page below showing its bar, the system's bar
  shown with its Back hidden, and a page without the chat's own gestures made no difference; showing the system's Back did. Only a page with the system's Back gets it:
  under iPhone Duo's side bars the Agents chat and a task's page use it (`ChatView.systemBack`); with their own header they have the edge swipe.
  Two more things kept it from a page that did show the system's Back: a scroll view that cannot scroll sideways still began its pan on a
  sideways drag (`ContentPopPriority` makes it wait), and a SwiftUI `DragGesture` over the whole page (a sheet's edge-swipe close, left on
  when the page was pushed) took the drag. A Back shown only after the page came (the chat back from files / Git) did not bring the swipe back.
- If root hides the navigation bar and a pushed page has active search, swiping Back while searching leaves UIKit's bar on root (root title, ~106 pt high),
  while SwiftUI thinks it remains hidden (2026-11-01 new shell: Knowledge search → assistant edge swipe pushed the shell bar down ~106 pt; old switcher `position` hit an empty bar).
  Closing search on the pushed page when `isPresented` becomes false is too late. On root return, call UIKit `setNavigationBarHidden(true)` again (`AssistantView.RootBarHidden`).
  Tests must inspect bar frames, not just `exists` (`ShellSwitchTests`).
- Horizontal paging (`ShellPager`) lets one page cover part of the other's in-page header because they are ZStack siblings; counter-offsetting the header does not help
  (2026-11-01 screenshot: at 70% drag Agents' menu icon disappeared). During drag, hide both page headers and draw a display-only header above them (`ShellMovingBar`); restore native headers at rest.
  Check a paused intermediate drag: `-showShellPagerAt 0.3`.
- For content replaced after animation, use `withAnimation(…, completionCriteria: .removed)` to await true spring settling, not default `.logicallyComplete` (2026-11-02 new-shell top-tab switch jitter):
  the default fires when the spring looks nearly done, with ~5 pt remaining in `ShellPager`'s 0.32-second spring. Setting `moving` false restores page headers on the still-`moving` offset,
  jumping 3–5 pt before easing back in both styles. XCUITest misses it: frames are layout values without offsets, and one screenshot is slower than the 170 ms event;
  record and measure frame by frame (`simctl io recordVideo`, `ffmpeg` header extraction). Unit tests use a window attached to the host `app`'s scene and `drawHierarchy` pixels (`ShellPagerSettleTests`; windows without a scene draw nothing).
- `.removed` (and `.logicallyComplete`) waits for **all** participating views; an animated view outside the window (root covered by a pushed page, including before spring completion)
  does not animate or finish, so callbacks wait until it returns (2026-11-03: opening an Agent from Inbox Needs you left "assistant turned into Inbox, can't swipe or tap", with a switcher stuck above chat).
  The bar remains `moving`, both pages reject taps, and `ShellMovingBar` covers chat until Back brings root into the window (3.7-second callback delay in trace).
  Page headers participate by appearing / disappearing with `pager.page` derived from `position`; the switcher pill reads `position`. Fix: disable animations around header presence (`ShellBarAtRest` wraps
  `.transaction { $0.animation = nil }` around the `if`, not inside it). Only the temporary `moving` header's pill follows `position`; native headers stay on `shell.page` (transparent during drag).
  Disabling only when covered or only wrapping the pill is insufficient: children directly observing `position` bypass ancestor transaction changes. `ShellPager.settle` also has a 1.2-second fallback (trace `settle lost`).
  The switcher itself read `pager.page` (selected segment as Menu or button), participating too: high simulator load (another running in parallel) still hit `settle lost`; fallback changing `moving` redrew it, and callback followed 20 ms later.
  Now the switcher reads only `moving` (set outside animation), never `position`-derived values. Rule: native-header content reads only `moving` / `lingering` / `shell.page`, not `position` / `pager.page`.
  Failed attempt: a zero-size `Animatable` view reporting per-frame `position` (offscreen drawing does not evaluate body per frame). Diagnose long `slide` → `settled` delays or `settle lost` (forbidden by `ShellInboxAgentTests`).
- A pager drag whose recognizer never delivers `.ended`, `.cancelled` or `.failed` leaves `moving` set with no goal: the page can be wholly visible while its composer rejects every tap (#9961). The window's last-touch watcher cancels that abandoned drag on the next run loop, after an ordinary `letGo` has had its chance to choose a target. Recovery restores the drag's starting page's input before the next tap and settles selection and position together; it never exposes the destination page while cancelling past halfway, and a late cancel does nothing when a newer slide already owns the pager. Record a new finger before cancelling, so a no-displacement `rest` leaves the moving switch in place until that finger lets go. `ShellPagerTests.testComposerFirstTapAfterHeldStrip` proves first-tap keyboard input, `testRecoveryExposesOnlyTheDragStartingPage` covers the past-halfway case, the urgent-call interruption test covers a real full-screen cancellation, and `ShellStateTests` keeps ordinary releases, the moving switch and newer routes intact.
- Topmost nonblocking content (toast) uses its own scene `UIWindow`: `windowLevel = .normal + 1`, `hitTest` returns nil, letting taps reach the underlying window;
  shell sheets, drawers and pushed pages are below it (2026-11-04, #1053, `ToastWindow`). SwiftUI overlays are covered by sheets, and `allowsHitTesting(false)` does not stop UIKit interception.
  Supply dark / light appearance (copy shell window `overrideUserInterfaceStyle`; later `ColorSchemeChoice` updates all scene windows), `app` text size
  (`textSize.applied(to:)`; a new window otherwise follows only system), `AppModel` and BeautifulUI theme. VoiceOver will not move to a non-touch window; announce through `AccessibilityNotification.Announcement`.
  XCUITest still finds it in the `app` tree. Place it below the shell header, not at the status bar where it covers segments (`ShellNavigationClearance.needed(at:)`).
- The regular-width iOS tabs kept the toast in `RootView`'s overlay after the shell moved to `ToastWindow`, so every toast raised from a
  `fullScreenCover` or sheet was drawn under it: Saved to Photos from the image viewer and the share card never showed (#1492). `PhotoSaveTests`
  passed all along, because XCUITest finds a covered toast's words. A test that a toast is seen compares the pixels where it is with and without it
  (`PhotoSaveTests.expectDrawn`). Now the tabs get a toast window too (`ToastWindowHook`); the overlay is left only where no such window exists.
- Both new-shell pages remain mounted, the hidden one only opacity-hidden; UIKit glass buttons and lists stay in accessibility, with identical switcher ids.
  `exists` / `isHittable` / `firstMatch` cannot identify the drawn page; inspect pixels (`ShellSwitchTests.agentsDrawn`) and select the tappable switcher.
- Pushing from active `.searchable` forces the navigation bar visible (double chat titles); closing search after pushing does not help.
  Close search first (`searchable(isPresented:)` false), then push next run loop (`ChatsView.pushing`), retaining `query` / results. Closing clears system field text while `query` stays unchanged;
  remember the term before pushing and reassign on return (`searchedBeforePush`). `SearchOpenTests` includes field text.
  Do not wait a fixed delay: closing only begins dismissal; pushing during it loses the page while path already contains chat, leaving list pixels and navigation state inconsistent.
  `isSearching` becomes false within milliseconds, not proof of completed dismissal. When redraw takes ~440 ms (measured 2026-10-31), #128's 350 ms was insufficient and search-result chats failed to open.
  Inspect `UISearchController`: inactive, not dismissing, no transition, then push (`SearchCloseWatcher`, at most 2 seconds). Expand folded matching spaces / groups (`isFolded`) so searchable Agents are actually tappable.
- iOS 27 simulator edge-swipe XCUITest needs finger-like speed (hold 0.1 seconds, `.slow`, pause 0.1 at end); a 0.05-second flick is not recognized,
  falsely suggesting broken Back while manual use works (`SearchOpenTests.back`). On smaller phones list rows / headers may be offscreen and unbuilt:
  scroll first (`AgentsListTests.reach`), and test 6.3-inch iPhone 17 Pro as well as Pro Max.
- Within one NavigationStack, pushing view-based `NavigationLink { destination }` then value-based `NavigationLink(value:)` inserts the new page **underneath**:
  taps look ineffective until Back (Settings › Machines › card, machine detail › session; Knowledge search entries also reveal a yellow warning on return, 2026-10-31). Use an entirely value-based chain (`MachineListRoute`,
  `MachineDetailRoute` + `navigationDestination(for:)`) or entirely view-based. `navigationDestination(isPresented:)` is view-based too.
- A page pushed by view is outside the stack's path, so anything that moves the page by setting the path leaves it in front (2026-11-23, #13156).
  In the Sidebar layout a pick in the sidebar replaces the root and the path (`SidebarPageRoots`). A task's page pushed from the conversation by
  `detailPresentation` stayed over the Agent picked next, with the selected row already moved. `probe.sidebar-page` read `path 0, depth 2`:
  the depth counted the page, the path did not. On a stack whose roots the sidebar swaps, push values only (`TaskDetailRoute`, `TasksStore.takeDetail`).
- Several `NavigationLink(value:)` in one `List` row all fire on one tap, each pushing its page (an extension's machine list, a Set Up per Mac in one field row, #2446:
  Back from Mac Studio's page landed on MacBook's). `.buttonStyle(.borderless)` keeps a `Button`'s tap its own but does not stop this; push one value from a `Button`
  (`splitPush`), or give each link its own row.
- A `.sheet` or `.task` that belongs to a whole `List` page goes on the `List`, never on its rows (2026-11-10, #2988). Modifiers on a `Group` of
  sections go to every section: an extension page's Update sheet was presented five times over, and once it rose the whole Settings sheet (the
  shell's) closed under it. Moving it to the first section (#2547) still failed on a long page: that row is lazily built and taken down once it
  scrolls off, so Review tapped at the bottom closed Settings the same way, and its `.task(id:)` ran again every time the row came back. A page
  made of a child view's rows puts its page-wide modifiers in a `ViewModifier` the page applies to its `List` (`ExtensionSettingsPageWork`).
  Test it with the largest text, which pushes the first rows off screen.
- If `x` in `NavigationPath([x])` is `AnyHashable`, the recorded type is `AnyHashable` and a concrete `navigationDestination(for:)` cannot match,
  producing a yellow warning. Append concrete types (`SettingsView.openDebugPage`).
- `NavigationSplitView` detail pages use destinations registered in the sidebar and are built in its environment. Put detail environment values
  on the whole split view, not the detail NavigationStack (`SplitNavigation`).
- Selecting another sidebar item replaces parameters of the same detail type without rebuilding it (2026-11-03, #885): `@State`, `.task` and subscriptions remain from the old item,
  while directly parameter-driven titles / placeholders change. Switching Lark chats changed title but kept old messages and draft.
  Apply item `.id` to sidebar-opened pages (`InboxDetailView(…).id(item.id)`, `ChatView(key:).id(key)`; Mac Inbox already did);
  `.task(id:)` alone do not reset drafts, quotes or read positions. Covered by `InboxSplitTests` on iPad and open iPhone Duo.
- iPhone Duo (`docs/apple/ios.md` ("iPhone Duo")): choose layout by width / size class, not model. Simulator folding only switches in Device Hub;
  screenshots require `--display=1/3`, otherwise the inactive screen may be entirely black.
- Do not hide tab bars on pushed pages through `.toolbar(.hidden, for: .tabBar)` or `.toolbarVisibility`: it removes the bar in the first push frame,
  simultaneously removing the underlying list navigation / search bar and flashing on chat entry (2026-10-31). Use UIKit `setTabBarHidden(_:animated:)` with appearance / disappearance
  (`hidesTabBarWhenShown`); SwiftUI sets `hidesBottomBarWhenPushed` too late. XCUITest misses the flash:
  record `xcrun simctl io <udid> recordVideo`, `tile` the first 0.3 seconds after tapping with `ffmpeg`.
- Entering Lark chat from a hidden-bar Messages list, iOS 27 automatic scroll-edge blur only appears after animation, allowing cached images to show clearly behind the title (#952).
  `.toolbarBackground(.visible, for: .navigationBar)` alone is insufficient; also specify `.toolbarBackground(.bar, for: .navigationBar)` to retain system frost.
  Record intermediate frames with cached colorful images under the bar; blank-loading screenshots miss it. Keep `hidesTabBarWhenShown` and regress both cancelled and completed edge-swipe returns to the original entry.

## `Layout` and components

- `.clipped()` limits only what is drawn, not where taps land (#3702, #3689): a `resizable().scaledToFill()` thumbnail in a
  square frame still takes taps over its whole picture, and in a grid the cell to the right or below is drawn over its neighbour, so a wide or
  tall picture next door took taps meant for the cell under the finger (the + panel picked the photo beside the one tapped). Give the cell
  `.contentShape(.rect)` on its square (`AttachPhotoCell`). Squares alone never show it: test with wide screenshots, panoramas and tall
  phone screenshots, all over each cell, not only its middle (`AttachGridTests`, `AttachGridTapTests`). The simulator has no camera, so
  its grid starts without the camera cell; on a phone the two-by-two beside it is built from the same stacks and overlaps the same way.
- `.contentShape(.rect)` bounds the taps only: the button's accessibility frame (VoiceOver's cursor, an XCUITest element's `frame`)
  stays the whole filled picture, 140 × 672 pt for a 1000 × 4800 photo in a 140 pt square. Write
  `.contentShape([.interaction, .accessibility], .rect)` and both match the square. A chat thumbnail (`ChatThumbnail`) is laid out
  the same way, and the photos you sent took taps over the messages next to them: the tall one's over the message under it, the
  wide one's over the empty side of its row, and one sitting under another's reach opened nothing (#18234, `SentPhotoHitAreaTests`).
- Under iPhone Duo's vertical bars the system draws the navigation bar's title as a row over the content, not in the side column with the buttons: a page that draws its own title shows the name twice. Remove the system's with `.toolbar(removing: .title)` while yours is on screen (`ChatView`, 2026-11-08).
- A `GeometryReader` that ignores the safe area on an edge reports no inset of its own there (`safeAreaInsets.trailing` was 0 on iPhone Duo's outer display, where the system's bars take the right-hand column): a rail meant for that column came out 59 pt wide against the screen edge, half off it. Measure the column as a reader inside the safe area less one that ignores it (`ShellSideRail`, 2026-11-07).
- Every page on the shell's strip draws its own bar, so each one has to switch to `ShellSideRail` on `\.shellRailEdge`; the moving bar only stands in while the strip slides. The optional Messages page was missed and put its bar back across the top whenever it was in front (#2318); `ShellSideRailTests` checks the pages' rails on an iPhone Duo.
- When capping chips in horizontal scrolling, do not put `frame(maxWidth:)` / `scaledFrame(maxWidth:)` outside the background (2026-11-05, #3010): `ScrollView(.horizontal)` proposes no width,
  and flexible frames pass that unlimited proposal through. The chip and background measure the entire title while only the frame's occupied space is capped;
  background and space diverge: shorter chips leave larger gaps, large text does not truncate and capsules overlap neighbors.
  Use `scaledWidthCap(_:)` outside the background (`WidthCap` proposes the cap to its child and reports the child's size).
  `DockPillLayoutTests` render with `ImageRenderer` into transparent side slots and check background pixels stay out, across text sizes.

- A `List`'s rows come and go with the transaction that changed them (2026-11-07, #37): `.animation(_:value:)` on a `ForEach` or section inside the
  list animates what the rows draw, but the list still inserts and deletes rows at once (a recording showed a keyed row replaced in one frame).
  Commit the change with `withAnimation` where the data changes (`ExtensionMotion.redraw`), or put the modifier on the `List` / `Form` itself; a `VStack` honors the inner one.
- Unequal brand marks (2026-11-03, #1003): identical `Image(…).resizable().scaledToFit()` square frames still look different.
  Assets cause it: Lark's 88×88 SVG bird occupies only 70% × 56% and is right-shifted, while Telegram / Microsoft fill the canvas. `scaledToFit` aligns canvases, not drawings.
  Crop whitespace through viewBox, render through `BrandMark`, then optically shrink full-square marks. Measure opaque bounds after `rsvg-convert`, and screenshot @3x frame / centers, not by eye.
- Do not test `items is EmptyView` to decide whether an overflow menu has entries (2026-11-03, #778): false ViewBuilder `if { Button }` produces nil `Optional<…>`,
  not `EmptyView`, causing empty overflow menus (Persona sidebar Pinned with only main chat pinned).
  `HeadingMenu.isEmpty` recognizes only `EmptyView` and a single false `if` (nil `Optional`); multiple ifs, `if`/`else`, `ForEach` or `Group` count as entries even `if` nothing draws,
  so pass explicit availability for those. Hidden-menu rows retain menu height (`HeadingMenu.minHeight`, both styles) to avoid content jumps.
- `converter.localLocation` is relative to the gesture view; placing content in a parent container (action bar on row, gesture on bubble) misses the bubble's row offset,
  moving own-message actions to the left (Mac and iOS, #501, 2026-11-03). Name the container coordinate space and use `converter.location(in: .named(…))`.
- When rewriting a page for a new shell / style, inventory every old section and explicitly decide what carries over, not just the new mockup (2026-11-02):
  new-shell main chat had composer and Needs you but omitted welcome greeting, accessible data and suggested questions, leaving an empty page without to-dos until the user noticed a day later.
  Extract shared content (`AssistantWelcome`) and UI-test onscreen, unobscured elements, not just compilation.
  A `safeAreaInset` without background lets long content show behind Needs you; give it the page background.
- Bottom fixed content (Needs you + composer in `safeAreaInset`) sized by normal iPhone row counts consumes half a short screen (Duo outer ~678 pt, SE),
  cutting scrolling content in half (2026-11-02, #283). Measure the bottom of the row that must remain uncovered (`WelcomeFold`, in content coordinates,
  unaffected by scroll) and page height excluding keyboard; allocate remaining height to bottom content. Use resting composer height to avoid focus / typing row-count changes. On iPhone the keyboard shrinks the entire page frame,
  not safe area; background `ignoresSafeArea(.keyboard)` cannot recover original height. Keep the largest measured height at the same width (rotation / Duo folding changes width).
  Test typing invariance on a model initially showing multiple rows (17 Pro); Duo already shows one and cannot drop further, falsely passing. Fade the background's top edge rather than hard-cutting it.
- `ViewThatFits` needs a height budget, not an outer `.frame(maxHeight:)` that it fills. Use a `Layout` proposing at most that height while reporting child size
  (`AtMostHeight`), without taking the minimum with parent's proposal: keyboard shrinks `safeAreaInset`'s VStack proposal and focus drops rows. If none fit, `ViewThatFits` takes its last child at the smaller proposed height, flattening BeautifulUI rows;
  give each child `.fixedSize(horizontal: false, vertical: true)`.
- Duo outer screen (and landscape inner) has a sideways status bar and horizontal safe insets. A background sized only by `g.size.width` (header fog) stops beside it,
  creating a hard dark-mode edge. Add `safeAreaInsets.leading + trailing` to width and shift left by leading (`BarFog`).

- Container `accessibilityIdentifier` can overwrite child buttons in XCUITest (`assistant-sidebar` hides the bottom New Chat pill's `sidebar-new`):
  find by label, then use identifiers to exclude same-name buttons elsewhere.

- Request state (asking a page to push or open an overlay) needs a sequence and remembered handled id (2026-11-01, `ShellState.request` / `AssistantView.handledRequest`):
  `onChange(…, initial: true)` sometimes handled it again after returning, pushing Inbox back (1 in 3; caught by `-test-iterations 3`).

- Do not use `.toolbar` to align system-bar content with custom floating headers (2026-11-01 Assistant | Agents): asymmetric side buttons push `.principal` off-center,
  and shared navigation glass wraps the pill again, changing selected color. `.sharedBackgroundVisibility(.hidden)` removes glass but not displacement.
  Agents keeps the bar only for `.searchable` (a transparent `.principal` dot hides title) and overlays `AgentsTopBar` using the assistant's components.
  Active search must clear that overlay, as below.
- Custom headers above system navigation (`AgentsTopBar`, system bar retained for `navigationBarDrawer` search) conflict when active search moves into the header row,
  overlapping both layers' controls (TestFlight 70). Do not draw the custom header while `searching`; system search and Cancel occupy the row.
  Compare intersecting frames in `ShellSearchTests`; `exists` alone misses overlap.
- Inactive pull-down search still has only standard-button clearance, so enlarged shell buttons and avatar Inbox badges overlap (2026-11-02: avatar bottom 125 pt, search top 117 pt).
  `safeAreaPadding` does not move UIKit search. Set a space in Agents root `navigationItem.prompt` (`ShellNavigationClearance`),
  adding one 34 pt row independent of text size, moving search and list down; remove during active search; this clearance belongs only to compact shell headers. Cap header controls at `Theme.Shell.topBarLargestTypeSize`
  (xxxLarge, 1.35×, `shellTopBarScaled()`), preventing accessibility-size avatar overlap. `subtitleView` and two-line prompt attempts did not grow further.
  `ShellSearchTests` cover small / standard / large expansion, input, cancel, return from results, with light / dark screenshots.
- **Do not toggle per-page clearance on navigation containers** (#340, 2026-11-02): old outer padding by `path.isEmpty` disappeared on chat push and returned on Back.
  UINavigationController does not reposition its bar during transitions: return starts at chat coordinates (container 88 + old safe area 62 = y 150, expected 98),
  list inset is wrong, drawer search expands as `if` at top (+54), then 0.1–0.6 seconds after transition relayout jumps 52 pt and leaves a different final position with search open.
  Switching without animation at root `viewWillAppear` and forcing `setNeedsLayout` / `layoutIfNeeded` also fails: safe area is already correct but bar frame does not move.
  Keep navigation-container frame / safe area invariant during push and Back (shell status row changes root `additionalSafeAreaInsets`, moving everything together);
  page-specific space belongs to its navigation item for native transitions. `AgentsReturnTests` measure `probe.agents-scroll` per frame (both return gestures × search open / closed × both layouts).
- To inspect one-frame shifts: DEBUG `-showPopFrames YES` logs `POPF` whenever window positions / insets of navigation bar, search bar or large (>300 pt) collection / scroll views change,
  combined with `simctl io recordVideo` and `log stream --predicate 'eventMessage CONTAINS "POPF"'`. UIKit transitions change presentation layers; logs show model end values,
  while SwiftUI frame animations update model values each frame.

- `Button(configuration).buttonStyle(.glass)` in a PrimitiveButtonStyle recursed to a stack overflow when a chat opened (banned by `scripts/test/test_apple_compiler_traps.py`).
- Two-axis monospaced scrolling: SwiftUI `ScrollView(.horizontal)` + LazyVStack cannot determine width and only scrolls vertically; self-scrolling UITextView
  wraps in TextKit 2 regardless of container width. Use UIScrollView around a non-scrolling UITextView measured by longest line (`MonoTextView`).
- `ScrollViewReader.scrollTo` also scrolls outer containers: initial scrollTo in a top horizontal strip pushed the whole region into the navigation bar.
- `List` `.simultaneousGesture(TapGesture())` (blank-area dismiss) treats long-press release as a tap unless held >~2 seconds:
  newly opened message actions close on release. Suppress closing during that press and 0.3 seconds after release (`MessageMenu.pressChanged`).
- `List` `Section` headers are not cells; `.contextMenu` rarely responds there. Give header actions visible buttons / `Menu`.
- A `.contextMenu` on a view inside a `List` / `Form` row is the whole row's (2026-11-10, #2405): with several in one row (Settings › Avatar's grid of cards is one row), a long press anywhere lifts the whole row and runs one of them, whichever SwiftUI kept, intermittently. The uploaded avatar's Delete deleted another avatar, and a long press on Mochi offered New from Photo's Photos / Files. Give each card a control of its own: a visible button (the avatars' corner Delete), on iOS a `Menu` with a `primaryAction` (`.menuStyle(.button).buttonStyle(.plain).menuIndicator(.hidden)`), on the Mac `macBoundedContextMenu`. A UI test that long-presses the card it means passes whenever SwiftUI happens to keep that card's menu: long-press a neighbor too and assert no menu opens.
- A `.contextMenu(menuItems:preview:)` preview is drawn in the context menu's own host, which the app's environment objects do not reach (2026-11-08, #1490): a preview showing a view with `@Environment(AppModel.self)` crashed the app on the long press, in SwiftUI's environment assertion with no app frame on the stack. Hand the preview what it reads (`.environment(model)`, the scopes it uses).
- Put MarkdownUI `.markdownTextStyle` inside `.markdownTheme`, called first, or theme text styles overwrite it.
- A MarkdownUI theme built from `Theme()` styles only the blocks it names: `.persona` set heading1–3, so `####` was drawn as bare body text with
  no margins and read as the next paragraph's first line (#3863). Name every heading level; anything `ReplyText` mirrors goes through `ReplyMetrics`.
- cmark (MarkdownUI, and `AttributedString(markdown:)` in `ReplyText`) applies CommonMark's flanking rules as written: `**注意：**后文` and
  `这是**「强调」**的` keep their asterisks, because a `**` after full-width punctuation closes only before a space or punctuation (#3863; the web uses
  remark-cjk-friendly). `CJKEmphasis` moves the punctuation outside such a pair before parsing, in the reply memo pipeline and in `ReplyText`, never
  inside code (fences under list items and in quotes included) or a formula, and a bracket only with its partner: moving the `）` of
  `**方案（推荐）：**` alone bolded half a bracket. Check a parsing claim against cmark-gfm itself (the swift-cmark checkout builds
  `cmark-gfm-bin`), not against the spec from memory.
- MarkdownUI 2.4.1 with `markdownSoftBreakMode(.lineBreak)` drops the spaces the next *text* starts with after a line break, not those of the next line: a
  line that starts with bold, code or a link lost the space behind it ("**Check** landscape" read "Checklandscape"). After a hard break it drops none. Parse such a page's Markdown with
  `MarkdownContent(lines:)`, never `MarkdownContent(_:)`, and never on a page that draws a line break as a space.
- Link endings have one rule (`Links`): stop at whitespace or any non-ASCII (Chinese / fullwidth punctuation), strip trailing `.,;:!?` and unmatched `)` / `]`.
  MarkdownUI cmark-gfm autolinks stop only at whitespace, swallowing Chinese paragraphs after URLs (2026-10-30). Run all MarkdownUI text through
  `Links.markdown` (bare links become `<url>`): replies, plans, files, Lark messages, knowledge. `FilePaths` also stops at non-ASCII.
- Reply tables must not grow by content (MarkdownUI Grid uses widest cells, sending long Chinese columns offscreen): `FittedTable` keeps each column
  between a narrowest and its one-line width and lets the Grid share the width it is offered, so short columns keep theirs and long ones wrap. Where
  there is room the narrowest keeps figures (`6,120 / 14,800`) and short lines whole and gives sentences five ems, so the sentences wrap and the
  numbers do not (#21184: split at their spaces they read worse than the words); without it only the longest word stays whole, and only when even
  that does not fit does it scroll horizontally, each column then fixed; right-edge fade hints at scrolling (`TablePlan`).
  - Never make a sideways `ScrollView`'s content depend on the scroll view's own width (#21184). The scroll view measures its content once per
    change of the content's inputs and keeps that size: content sized from state an `onGeometryChange` wrote, or by `containerRelativeFrame`, is
    measured at the previous width and settles only if another layout comes (a swiftc probe: the width went from 800 to 80 pt and the content kept
    its 33 pt height). The table's columns used to wait for its width that way: on a phone a table ran off the right edge with no fade and was cut
    under a row, the heading after it drawn on its lower edge. MarkdownUI also makes a block anew whenever its words change (`BlockSequence` keys
    blocks by index and value), so a streamed table started from its first layout every few characters. Now a table that fits is in no scroll view
    (its Grid shares the width in the same layout), and a table that scrolls has fixed columns that depend only on its words. A view drawn as a
    fitting table before it is known not to fit must report the width it was offered, not its own: a Grid wider than that, reported through
    `frame(maxWidth: .infinity)`, made MarkdownUI's stack and the whole reply as wide, and the table then fitted the reply it had widened and never
    scrolled (`RichReplyTests` caught it; `OfferedWidth`). Check a sizing
    question with a swiftc probe (`NSHostingView`, a custom `Layout` that prints) before a build ticket; `ReplyBlockHeightTests` compares a
    table's height after one layout with its settled height.
  - A fitted cell is framed to its column's whole width, so the `gridColumnAlignment` MarkdownUI sets from the delimiter row no longer moves
    anything and `| --: |` drew leading (#3863). The cell aligns itself (`MarkdownTableText.alignments`, passed through the environment like the
    columns; the frame's alignment and `multilineTextAlignment`). Measure in the font the cells draw: tabular digits (`monospacedDigitSystemFont`
    with `FontDigitVariant(.monospaced)`), or a number measured in proportional digits can wrap at its last digit; MarkdownUI draws `<br>` as a
    line break, so a cell is measured by its widest line.
  - A sideways `ScrollView` takes less height when it is offered less, a stack's paragraphs do not: the theme fixes them to their height
    (`.paragraph`'s `fixedSize(horizontal: false, vertical: true)`), so a reply offered less than it needs gave the whole shortfall to the
    table, cut under a row with the next paragraph drawn whole right under the cut (#10012). Fix every sideways scroll view in a reply
    to its content's height the same way (table, code block); `ReplyBlockHeightTests` offers a reply less and compares heights. A
    widened, narrowed or growing table already resized itself in that test; it did not reproduce on the simulator in the chat itself.
  - A shared cache for table sizes does not mean layout preparation is free (2026-11-06, the previous tracker's #5730): calling `renderMarkdown()` before checking the size cache still serializes the whole table every time. Keep the current table's source text and sizes keyed by the complete `MarkdownContent`; a font-size change only remeasures, while a content change replaces synchronously, and the decision cannot be based on width or line count alone.
- Clearing the whole code-highlight cache when it exceeds its cap is wrong (2026-11-06, the previous tracker's #5730): keep still-used blocks in a bounded LRU whose key includes the code, language and font-size ratio. The 300-entry and 2 MiB UTF-8 source-text budgets are not the memory cap of the whole `Text`; do not put plain-text blocks of 60,000 bytes or more, which skip lexing anyway, into the cache, or they crowd out expensive highlighting hotspots. Verify font-size, content, language invalidation and cold-entry eviction; do not use a frame-rate median in place of sustained compliance.
- Custom `Layout` `proposal.width` can be `.infinity`; check `isFinite` before `Int(...)` conversion or crash (Lark card columns).
- `List` `Section` headers further dim hierarchical `.primary` / `.secondary`, graying card names and nearly hiding descriptions.
  Use explicit `Color.primary` / `Color.secondary` for normal colors (`MachineCard`).
- Empty Sections (collapsed to title) retain header padding and section spacing, fitting only five or six per screen. Make collapsed spaces ordinary rows
  with `listRowBackground(.clear)` and `listSectionSpacing(.custom(0))` (`ChatsView.spaceSection`).
- Do not place self-drawn card / pill rows in `insetGrouped`: group inset, row insets and header margins create four left edges for search, chips, headings and pills;
  the first untitled section adds ~35 pt blank space, and `DisclosureGroup` titles sit on group cards with children as separate inset pills (device feedback 2026-10-31).
  BeautifulUI Agents uses plain `List`, every row aligned to `Theme.Space.page`, headers as rows, idle spaces combined into a card through `TaskRow`'s `.list`.
- `BUIListRow` in native `List` doubles whitespace: its 8 pt vertical padding / minimum height plus `List` insets measured 77.7 pt,
  versus 52.3 pt connector and Liquid Glass rows (device feedback 2026-11-01). BeautifulUI `List` rows use
  `bareListRow()` (`SettingsView.swift`), `listRowInsets(.vertical, 0)`. Apply to row `Group`, not `Section` (which removes header spacing),
  or `NavigationLink` label (does not reach `List`). All groups use the same `SettingsRow`, not one remaining system group.
- Do not combine `.safeAreaBar(edge: .top)` quick filters with scroll-collapsing `.searchable` (`.automatic` drawer):
  on device TestFlight 35, collapsed search left filters at expanded coordinates, exposing ~120 pt hazy list ("huge space at top").
  Initially search used `.navigationBarDrawer(displayMode: .always)`; requested 2026-11-01 less crowding restored automatic, with phone filters as first scrolling `List` row
  (`ChatsView.filterBar`), unchanged above lists in wide split layouts.
  Collapse initially like Mail, as requested: no SwiftUI switch, so first appearance scrolls by search height (`SearchCloseWatcher.foldOnce`,
  directly setting UIKit contentOffset preserving x). Once only, not on Back; short lists need bottom contentInset sufficient to scroll that height.
  After programmatic collapse UIKit shortens top inset and may add the same delta to offset (iOS 27:168→116, requested−116 becomes−64),
  hiding the first row behind navigation controls. Wait for complete inset change, align to new top only when offset equals requested + inset delta; stop for user scrolling / search activation.
  No compensating padding; `AgentsListTests` inspect frames and pixels for gaps / overlap.
  Another active-search gap is `insetGrouped`'s first content y changing 0→35 with offset still−topInset, native first-section spacing.
  Phone filters explicitly use `Theme.Space.xs` top content margin; regular-width split stays system default, without relaxing test gap limits.
  The 42 pt search field sits at the top of its 52 pt bar, only a few points from custom header. `searchFieldBackgroundPositionAdjustment` and transforms on bar / field failed
  (device measured values set but system repositions on expansion, 2026-11-01). Only custom search can change it.
  Retest on device with repeated scroll / pull-down for blank top space. Another source is `ScrollView(.horizontal)` below.
- Top `ScrollView(.horizontal)` filters (safeAreaBar or VStack) may be mistaken for the page's main scroll view, shifting content down by
  status + navigation + search (~170 pt) and exposing hazy list. Always occurs in `NavigationSplitView` sidebar (Duo open / half-folded), and on ordinary iPhone
  when cold-restoring a chat with first list layout underneath it; Back shows TestFlight 35/38's huge top gap. **XCUITest frames remain unshifted**:
  UIKit moves content without SwiftUI layout / accessibility knowing. Earlier "cannot reproduce" checked only frames.
  Measure pixels (`AgentsListTests.drawn`, whether selected All actually draws at its frame). **No `ScrollView(.horizontal)` at page top under navigation**; narrow then wrap filters
  (`QuickFilterBar`, `ViewThatFits`). Covered by `testFilterBarHugsTheTop` / `testFilterBarHugsTheTopBehindARestoredChat`.
- `contentMargins` affects all descendant scroll views, including `safeAreaInset`: Persona header clearance applied after composer inset
  added ~66 pt to horizontal permission / thinking controls, blocking suggestion cards in all styles (2026-10-31, #114). Apply margins to the intended `ScrollView` before inset.
- UI-test Back must not fall back to `navigationBars.buttons.firstMatch`: once back at list, its first button is New Session, opening a sheet
  and making later searches fail as "missing row", seemingly stale demo data (2026-10-31 `DemoModeTests`). Wait for target page tappability, exclude page-owned toolbar buttons.
- `TextField(text:selection:)` reports selection while unfocused; restored drafts may select their middle. Its
  `String.Index` may belong to another string and out-of-range `utf16Offset(in:)` crashes. Insert text / file paths using selection only when focused, clamp to `endIndex` before conversion (`PathInsert`).
  UI-test drafts persist across runs; clear before checking composer text.
- Swift Charts lines need separate `series:` values per gap ("metric#segment"), since same-series points always connect.
  `AxisValueLabel` dates inherit app tint unless explicitly `.foregroundStyle(Color(.secondaryLabel))`.
  Points outside `chartXScale(domain:)` domain still draw past axes / cards; use `.chartPlotStyle { $0.clipped() }`.
- Avoid Swift Charts for a dozen mini-charts (2026-11-04, #390): per-chart scale / plot layout is expensive, adding ~130 ms for 12 machine sparklines on Mac;
  vectorized `LinePlot` / `AreaPlot` save nothing (cost per chart, not per point). Draw axis-free, noninteractive mini-charts in `Canvas` (`Sparkline`).
  - 2026-11-06, the previous tracker's #5730: do not compute a monotonic interpolation path once each for a single series' fill and stroke; reuse the open path and close a copy for the fill, while keeping all fills before all strokes. Do not merge different gaps, and do not build extra cache arrays when a multi-series chart has no fills.
  - Same optimized simulator build, 28 machines, five formal glide rounds: before and after path reuse, median custom hitch 8.3 → 4.2 ms/s and cadence 59.5 → 59.7. This is not a GPU presentation frame rate or a full-page 60 FPS acceptance; host load and outlier long frames still have to be noted.
- Do not regenerate point IDs, gap segments and maxima for the machine-detail history chart on every `body` recomputation (2026-11-06, the previous tracker's #5730): move response decoding and full chart preparation to `Task.detached` and publish once on the MainActor. The chart's time domain advances with metric refreshes, not with unrelated session pushes or selection changes; keep the full history, stable point IDs and gaps, and do not hide long frames by deleting points.
  - An `Equatable` chart must compare immutable selection snapshots, not just the current values of two `Binding`s pointing at the same state. Range switches and concurrent refreshes are checked jointly with a request sequence number and the range, preventing an old response from overwriting a newer range.
  - A precomputed peak of `nil` can mean the whole series has no valid points; it is not a cache miss, so do not rescan the original array with `??`.
  - After moving decoding and chart preparation off the main actor, one of the five formal measurement rounds still had a 459 ms long frame (2026-11-07, the previous tracker's #5730); a median of 60 cannot be used to claim the problem is solved. The detail view still creates `LineMark` / `AreaMark` per sample; when dense history switches to batched plotting, keep all samples, the original `series` gap labels, monotonic interpolation, fills and selection, while older iOS versions keep the per-sample marks. This targets per-point cost and does not overturn the per-chart layout-cost conclusion for the mini-charts above; the gain still has to be measured.
  - When an SDK 27 plot participates in both the View and ChartContent overloads, `ForEach` may pick ViewBuilder and then report that the conditional content's ChartContent conformance is available only on iOS 27. Constrain the two-level loops with an explicit `@ChartContentBuilder` helper that returns `some ChartContent`; do not raise the minimum supported system version just to work around the overload issue.
  - Batched-plot retest under the same conditions: across five rounds the worst long frame went 459.0 → 390.1 ms and the worst custom hitch 81.8 → 69.6 ms/s, with the same page height and displacement; one round still had a clear stall and another had a 33.3 ms frame. Newer work merged on main and host load were not fully isolated from the comparison, so this cannot be written up as stable 60 FPS.
- `Menu` label overlays / glass surfaces become part of the menu button: glass covers avatar + name, and overlay text is absent from XCUITest (button reports initial label only).
  Put temporary button hints in a sibling ZStack (`AssistantTopBar.face`).
- Floating-header fog must cover status bar: use GeometryReader `safeAreaInsets.top` and shift background upward; direct `ignoresSafeArea` computes insufficient height.
  Whole-page sidebar drag uses UIKit pan + `gestureRecognizerShouldBegin` to check direction and yield to horizontal children; SwiftUI DragGesture cannot yield this way.
- `Chip` `fixedSize` does not shrink: long labels in narrow two-column space cards widen cards beyond columns and push `LazyVGrid` offscreen / misalign rows (2026-10-31).
  Use `ViewThatFits` to remove secondary chips progressively, finally truncating the main label (`SlotCard.header`); verify `MOCK_LONG_SLOTS=1`.
- Do not put tens of thousands of lines into one UITextView (`MonoTextView` lays out all text, linear cost): `CodeLinesView` reuses labels only for visible rows,
  with fixed left line numbers;20k Go lines open ~0.3 s, scroll 60 fps. Split long MarkdownUI documents into lazy `MarkdownChunks`,
  without `.textSelection(.enabled)`: measured ~40% slower opening, entering-chunk frames ~40→60 ms (`docs/apple/ios.md` ("File viewer")).
  - Drawing only the visible code lines does not mean full-text preparation happens in the background (2026-11-07, the previous tracker's #5730): the extension code preview once built a `CodeDocument` both from the fallback source in `body` and on the first `onChange`, copying the whole text and indexing its lines both times. Prepare in the background from the text and the actual parsed language; line-number/highlight/Load More attributes only replace the presentation wrapper and reuse the file and highlighter.
  - Cancelling the presentation task does not stop the synchronous construction inside the detached task; keep at most the two most recent inputs' preparation tasks/results. Cancellation only prevents old results from being published, and a quick return to the same input does not redo the work. This is bounded recent-use reuse, not a guarantee that every historical input is computed once; response publication still checks cancellation, generation and the latest input, and tests must verify preparation reuse after cancellation, not only that old content is not shown.
- Video detection is not complete transfer (2026-11-03): old binary API capped 2 MiB, while MP 4 index may be at end, so a prefix remains unplayable. Bounded full download first restored playback, later authenticated Range + `AVAssetResourceLoader` reads tail index / target keyframes and caches sparse chunks. Sparse logical file length is not downloaded bytes. Pin versions across requests with `If-Match`, not `If-Range` (which falls back to full 200 after changes). Test long video for first playback before full download, actual `seek` ranges, continued playback and close cleanup; `seek` completion / instant clock jump do not prove frames decoded—check ranges after playback resumes.
- Message paths become tappable files only `if` actually present on that machine (`FilePresence` batches `GET …/stat`, uncertainty means no link). Previously other-machine paths (hub
  `~/.persona/…`) were tappable and only produced "Cannot open this file".

- Direction-selecting `UIPanGestureRecognizer`: when `gestureRecognizerShouldBegin` runs, `translation` is still 0 and `velocity` estimates only the last two samples
  (a 30° diagonal read as(1, 68), almost straight down), incorrectly yielding diagonals to the list. Record touch-down in a recognizer subclass and judge actual displacement
  (`DrawerPan.Recognizer`, 2026-10-31 "swiping does nothing"). Outer pan races the `ScrollView`: at 40° its vertical component crosses the scroll threshold first,
  so the outer recognizer is never asked (no logs, intermittent tests); horizontal code blocks also steal edge drags for bounce. Require scroll pans to await the outer decision
  (`gestureRecognizer(_:shouldBeRequiredToFailBy:)`); the outer decides within the same few points, without delaying scrolling.
- Toggling `.toolbarVisibility(_, for: .tabBar)` (banned by `scripts/test/test_apple_compiler_traps.py`) during a finger-following drag relaid out the whole page on its first frame
  (Persona sidebar 20–40 ms). Fade instead: SwiftUI refresh makes UIKit reset `tabBar.alpha` to 1,
  so fade the wrapper containing only the tab bar (`AssistantDrawer.applyToUIKit`).
- SwiftUI `.accessibilityHidden(true)` and `opacity(0)` do not hide UIKit TextFields, ScrollViews or rows from XCUITest / VoiceOver.
  Keep large retained hidden UI (Persona sidebar) in a separate `UIHostingController` and hide through UIKit `isHidden`.
  SwiftUI resets the representable view's frame / transform / alpha / `isHidden` every update; modify an inner layer instead
  (`DrawerSidebarHost.Container`), transferring environment via `.environment(\.self, context.environment)`.
  But do not trust that copy for appearance (2026-11-06, #4496): it is only as fresh as the last `updateUIViewController`, and SwiftUI propagates the same stale value
  as controller traits. iOS switches window appearance in background for app-switcher snapshots (env dark→light→dark logs);
  the final update can be missed, leaving the sidebar white `Color.primary` text on light background while glass / red badges remain normal.
  Use the containing window's `traitCollection.userInterfaceStyle` (set by `ColorSchemeChoice`), observe window trait changes and rerender,
  overriding copied `colorScheme` and host `overrideUserInterfaceStyle` consistently. `DrawerSidebarLookTests` guard it; `-showLookBlink <seconds>` simulates snapshot switching.
  `ChromeHeader` had the same trap (2026-11-02): expanded / collapsed layers in ZStack used opacity / `allowsHitTesting`,
  leaving both Back buttons in accessibility. Expanded content moved into clipping after collapse; its Back was over the status bar, deemed hittable but tapping did not return.
  `accessibilityHidden` on layers or plain buttons still failed. Remove invisible layers from the tree (do not build collapsed strip before halfway;
  expanded layer gives way to a clear placeholder of its measured height after fading; a `.hidden()` copy kept measuring but
  built the whole header again at every fold and unfold, #9103). Identity changes dismiss sheets / menus, so avoid automatic collapse while anything is presented
  (`ChatView.somethingPresented`, `ChatHeaderPresentationTests`).
- Do not measure per-frame drag / animation main-thread cost under XCUITest: accessibility adds substantial SwiftUI work each frame. Script display-frame-driven execution of the same path in-app,
  launched with `simctl launch` (`DrawerAutoDrag`, `docs/operations/testing.md` ("Sidebar dragging")).
- System `.swipeActions` require `List`, not `ScrollView` + `LazyVStack` (2026-11-01 sidebar Archive). Preserve appearance when switching:
  `listStyle(.plain)`, `listRowInsets`, hidden separators, `listRowBackground(.clear)`, `scrollContentBackground(.hidden)`,
  defaultMinListRowHeight 0. **A standalone `Divider()` row draws vertically**; wrap in `VStack`.
- Left-drag closes an open drawer, but row swipes must win. `DrawerPan` makes `UICollectionView` pan wait through `shouldBeRequiredToFailBy`,
  then `gestureRecognizerShouldBegin` yields if the touched cell has `SwipeRowMark` (empty UIView marker).
  Every scroll view's pan waits on that answer, so each branch of it must ask `sidewaysScroller`: the open drawer's did not, and the Agents filters in it never scrolled (#50349).
- A group of icon / text / count `HStack` children with only outer `.accessibilityLabel` gives every child that label, repeating it
  (idle row read "Expand N idle agents" three times on iOS / Mac, #405, 2026-11-02). First combine with `.accessibilityElement(children: .ignore)`,
  then label; wrapping in `Button` remains tappable.

- Hidden `ShellPageSlide` pages cannot leave accessibility through `accessibilityHidden` alone: Menu switchers, glass buttons
  and `UICollectionView` lists are UIKit. After assistant push / edge Back, the whole hidden Agents page reenters the tree above assistant,
  invisible but "hittable"; VoiceOver selects it and UI tests find its first `shell-agents`, whose center hits no segment (2026-11-01,
  four `ShellSwitchTests`). Hidden native header now leaves the tree (`ShellBarAtRest(page:)`: omitted while the bar rests on another page, returned transparent at slide start);
  lists still leak. Identify shown page using `probe.shell`, not control exists / isHittable.
- Moving filters into `List`'s first row (56b 2ead, to collapse search) turns them into UICollectionViewCell. Gesture rules yielding to row drags
  (`DrawerPan.onRow`, right-swipes pin / interrupt / mark seen) then swallow filter-bar swipes back to assistant; the fix was to mark rows lacking their own
  right-swipe (`DrawerPan.NoRowSwipe`). Since #1244 Agents' rows have no swipe at all (a ⋯ holds their actions), and both are gone: a drag along any row pages.

- Do not retain two sources and synchronize with `.onChange`. New shell initially duplicated current page in `AppModel.selectedTab` and bar position,
  sliding from `onChange(of: selectedTab)`. SwiftUI sometimes never reevaluated body (trace showed tab change with no body / onChange),
  leaving position unchanged and sources diverged, breaking later taps (2026-11-02, `docs/apple/shell.md`). React at the write site
  (`didSet` calls `tabRouter`), or retain one shared source.
- A selected segment that turns into a Menu on a second tap becomes a different control if state disagrees with pixels (empty menu), appearing unresponsive.
  Its deciding state must be exactly what is displayed (new shell: only the page where the bar rests is a menu).

- Do not insert recurring strips through `if … { view.transition(.opacity) }` while UIKit animates root `additionalSafeAreaInsets`:
  from the second insertion, the view can remain transparent despite body evaluation and reserved layout, invisible to VoiceOver too (2026-11-02 shell status row).
  Keep it mounted, change only opacity, using previous content while collapsed.
- Removing conditionally inserted tappable views (`if moving { replacement header }`) during a held touch loses that touch:
  no `Button` action, and the identical underlying button never receives it because touch began on the removed view. Shell settling mid-tap does this,
  losing nearly every other rapid tap in slower BeautifulUI animations (2026-11-02,`testQuickTapsEndOnTheLast`). Wait for finger release before removing (`ShellPager.lingering`).
- A spring's animation completion is not the destination top bar's first complete layout. On a cold Assistant the strip had already reported `settled`,
  yet its bar was still about 30 pt out of place; removing the stand-in then lost the next switch tap or delivered it to New Chat (#10227).
  Leave the stationary stand-in in charge for two main-queue turns so the transparent destination bar can commit its resting layout, and invalidate that handoff when a new slide starts.
- Both shell pages remain built; hidden-page `onAppear` still runs. Launching on Agents "appeared" assistant chat, subscribing, marking seen,
  and running DEBUG switches despite no user view (2026-11-02, a test lane logged repeated `appeared()` and duplicate sends). Side-effectful appearance is not visibility:
  do not build unselected pages (`ShellState.assistantBuilt`) or use `.onTabVisibility`. Do not run one-shot DEBUG actions on `onAppear` either.

- SwiftUI owns `UINavigationController` beneath `NavigationStack` and `UICollectionView` beneath `List`: UIKit changes to
  `additionalSafeAreaInsets`, `view.transform`, `contentInsetAdjustmentBehavior` / `contentInset` are reset on next layout, or stored positions restore offsets
  (150–180 pt jumps). `ignoresSafeArea` / negative `safeAreaPadding` instead change container frames, oscillating between 0 and 90+ during transitions (2026-11-02, #413,
  search flicker while status row collapses; six approaches' per-frame data in issue). Measure which layer moves with probes such as `probe.agents-scroll` before choosing a fix.
- A row of chips moves whenever one changes width (#7507, the Knowledge kind chips): a count only the picked chip shows, a count that appears once its
  list loads, or the picked chip's heavier weight (semibold against medium) each widened one chip, shifted every chip after it and could re-wrap a
  flowing row. Show the count where it does not share a row (the section header), and draw the label over a `.hidden()` copy in the
  heavier weight so every chip keeps that width (`KBKindBar`). Check with frames read before and after each pick and each load (`KnowledgeKindPillsUITests`),
  not by eye: 14 pt in a wrapped second row is easy to miss.

## Swift and compilation

- In shared SwiftUI sources, put iOS-only APIs inside `#if os(iOS)` before checking the iOS version with `#available`.
  The `*` also admits other platforms at runtime. The visionOS 27.2 build caught this when
  `ShellTabBar` used `TabBarMinimizeBehavior.onScrollDown`, which SwiftUI marks unavailable on visionOS.
  Match the destination's compilation condition at every entry point. The More tab's Reorder action and sheet
  use the same iOS and package checks as `SidebarPagesSettingsView`.
- Closure properties must not share the name of the method invoking them: `func close(_ s: Session) { close(s) }` resolves to recursive method invocation and stack-overflows on **Close Agent**; `rename` has the same trap.
  Use `closeHandler` / `renameHandler` fields, retain public methods, and inspect `function call causes an infinite recursion` warnings.
- Cancelled requests / tasks (page exit, switching) throw URLError.cancelled or CancellationError; filter before showing errors (`Error.shown`).
- With class-valued dictionaries (`CGMutablePath`), `dict[k, default: X].method()` only reads and never inserts the default; modifications are lost (entire terminal border lines disappeared).
- Trailing closures match the first closure parameter positionally. With two optional closures (`SpaceMenuItems.rename`, `open`),
  inserting a new one first silently reroutes existing `SpaceMenuItems(group:) { rename }` calls. Add optional closures last and label call sites.
  For a public component with older single and multiple trailing-closure callers, keep its original initializer and add a separate,
  explicitly labeled overload; `ApprovalCardTests.legacyTrailingClosuresStayOnSubmit` checks both forms.
- In Chinese locale, SwiftUI `.dateTime.hour(.twoDigits(amPM: .omitted))` uses 12-hour time, showing 17:00 as 05:00; for 24-hour times use fixed `HH:mm` (`AssistantScheduleText.hm`).
- Types in `apple/Shared` default to MainActor isolation; new pure-data enums used by `nonisolated` structs need `nonisolated`, otherwise isolated-conformance errors result.
  PersonaTests has no default isolation: mark test structs using app static methods, properties or key paths `@MainActor` (like `ChatStoreTests`),
  rather than removing app isolation for tests. Run all PersonaTests before submitting; one noncompiling file blocks the target (2026-10-31 `KnowledgeTests`).
- The app defaults to MainActor isolation. System-owned callbacks on system queues (`PHPhotoLibrary.performChanges`, `SFSpeechRecognizer.requestAuthorization`,
  `fetchReminders`, `PHImageManager`, `WCSession.sendMessage` reply / error…) without SDK `Sendable` annotation compile without warnings but inherit main isolation,
  crashing when runtime isolation checks fail (`dispatch_assert_queue_fail`, every image save on 2026-10-31; turning on urgent calls, #9256). Always write
  `{ @Sendable … in`; `scripts/test/test_apple_background_callbacks.py` checks the source. It was the PersonaTests class `BackgroundCallbackTests`, which
  only `xcodebuild test` runs: #9092 merged without running it and shipped the crash it lists (#9258). A check that only reads source belongs in
  `scripts/test/`, where every Apple PR's guard pass runs it without a build.
  SDK `NS_SWIFT_SENDABLE` callbacks (HealthKit, URLSession) and main-thread delegates need no change. Actual system-feature UI tests (`PhotoSaveTests`) expose it.
- Where the check is (#9256): the trap is compiled into a main-actor closure handed to a block parameter that is not `Sendable`, as above. A main-actor
  method that satisfies a plain Swift protocol's requirement (LiveCommunicationKit's `ConversationManagerDelegate`, an isolated conformance) has no
  check, so the framework calling it on its own queue does not stop the app; it is still main-actor code running off the main thread, so such a delegate's
  methods are `nonisolated` and hop. To see which closures carry the check, disassemble a Debug object file (`xcrun llvm-objdump -d -r X.o`) and list the
  functions that call `swift_task_reportUnexpectedExecutor`. Most are SwiftUI and collection closures run in place; the ones that matter are those handed to a system API.
- `{ @Sendable … in` is not enough for a new thread's body. In some batch builds (Xcode 26.3, `MainThreadWatchdog.swift` batched with
  `LinkSheet.swift`) `Thread(block:)` is imported as taking a `@MainActor @Sendable` block, and a closure literal passed to it takes that isolation,
  so the watchdog loop trapped on its own thread about a second after every DEBUG launch (`dispatch_assert_queue_fail`, #4703). The same file
  compiled alone was fine, so single-file experiments hid it. Bind the body to a typed `let body: @Sendable () -> Void = { … }` and pass
  `Thread(block: body)`; `scripts/test/test_apple_background_callbacks.py` rejects closure literals handed to `Thread` / `detachNewThread`.
- For custom concurrency helpers delivering results to main, mark the function `@MainActor` and use `withTaskGroup(…, isolation: MainActor.shared)`.
  An `isolation: isolated (any Actor)? = #isolation` parameter alone did not reliably keep task groups on caller actor: `HubFanOut.run`
  callbacks ran in background, and reading `AppModel` triggered isolation checks, crashing every launch (`dispatch_assert_queue_fail`,
  2026-11-06, introduced #4725, fixed #4777). Unit callbacks only modified locals and all passed. Test such helpers from
  `Task.detached`, asserting `Thread.isMainThread` or `MainActor.assertIsolated()` in callback (`HubFanOutTests`), then really launch on simulator.
- Never return a tuple from both arms of a `do`/`catch` in a task-group child, as in `group.addTask { do { return (id, try await load(id)) }
  catch { return (id, nil) } }`. Swift 6.4 (Xcode 27.1) at `-O` / `-Osize` drops the child's last stores when the `do` throws and suspends
  (swiftlang/swift#94708, fixed only in 6.5). Debug builds are correct. Release lost tuple elements, or corrupted the group so the app crashed in
  `swift::TaskGroup::offer` after Test Availability (#44905). Move the `do`/`catch` into a function that returns the value, a `Result` or a
  load enum, and build the tuple outside it: `group.addTask { (id, await checked(id)) }`. Check such code in a release build:
  PersonaIntegrations' `swift test -c release` failed on the old shape.
- In `[String: Any]` literals, `arr.last ?? 0` on Swift 6.2 / Xcode 26.0 can resolve `arr.last` as `last(where:)`, storing a closure;
  `JSONSerialization` throws `Invalid type in JSON write (__SwiftValue)` and crashes. `FrameStats.stop` crashed every 26.0 build,
  preventing any `-showPagePerf` round (2026-11-03, #674), unlike #343's 27.x measurements. First assign `Any`-bound values to typed constants
  (`let busyMax: Double = busy.last ?? 0`); `FrameStatsTests` validates output JSON.
- With `SWIFT_APPROACHABLE_CONCURRENCY`, `APIClient` is `nonisolated` but async methods run on caller actor,
  so view `await api.get(…)` decodes JSON on main. Lark pushes refetch 40 card-bearing messages; main decoding occupied 43 samples
  (2026-11-03, #674 P-19). Use `getDecodedOffMain` for large responses, or fetch `Data` then decode in `Task.detached` as `items` does; results must be `Sendable`.
  - The machine-detail page requests metrics directly; do not assume it is also in the background just because the overview's fan-out is (2026-11-06, the previous tracker's #5730); check the actual callers separately. Xcode 27.1's `Thread.isMainThread` carries `noasync`; when testing background preparation, read it in a synchronous `nonisolated` probe and then call from the detached task, rather than reading it directly inside an async closure.
### Minimum compatible compiler

- **Minimum compiler remains Xcode 26.0 (Swift 6.2)** (2026-11-02): this and many development machines still use 26.0; `main` must compile there for iOS, Mac, watch and extensions. Release machine uses Xcode 27.1 / Swift 6.4.0, which proves nothing about 26.0.
  Three failures: #216 `isDynamicIslandLimitedInWidth` (iOS 27 SDK, fixed #217), `toolbarVerticalEdge` (iOS 27.1 SDK), #164 `ShowsSnippetView` / `view:` (fixed #430).
- **Xcode 27.1 crashes on a nonisolated async Objective-C method that takes a bridged Foundation struct** (2026-11-08, #1378): under the project's `NonisolatedNonsendingByDefault` (`SWIFT_APPROACHABLE_CONCURRENCY`), Swift 6.4's SILGen crashes emitting the Objective-C thunk when a parameter is `URLRequest`, `URL`, `Date`, `UUID`, `IndexPath`… (an async `urlSession(_:task:willPerformHTTPRedirection:newRequest:)` or `willBeginDelayedRequest`). `String` / `Data` parameters, `@MainActor` and `@concurrent` methods compile, and 26.0 compiles all of it: CI stayed green while 27.1 could not build main, twice (`PushRelay`, then `LocalProxies`). Use the completion-handler form; `scripts/test/test_apple_compiler_traps.py` fails on the crashing ones.
- **Members of an extension of a nonisolated type in a main-actor-default file** (#1378): Swift 6.2 makes them nonisolated, 6.4 the main actor's, so a call from nonisolated code (a test's `#expect`) compiles in CI and fails on 27.1. Mark them `nonisolated`.
- New-SDK symbols take `#if compiler(>=6.4)` with the old behavior under `#else` (26.4–26.6 ship Swift 6.3 with the iOS 26 SDK, #453; lower guards: `scripts/test/test_apple_compiler_traps.py`). `#available` / `@available` checks only govern runtime and cannot resolve missing compile-time symbols.
- `#if compiler(>=6.4)` identifies only the iOS 27 SDK. **It cannot guard symbols introduced in 26.x minor SDK releases such as 26.1–26.4**: doing so disables the feature in every Xcode 26 build (CarPlay voice UI `CPVoiceControlState.actionButtons` comes from the 26.4 SDK; this guard once left Xcode 26 builds without buttons in the car).
  Access Objective-C properties / methods at runtime instead: check `responds(to: NSSelectorFromString("setXxx:"))`, then use `setValue(_:forKey:)`; add a source-scanning regression test (`CarPlayVoiceButtonsTests`).
- For new APIs, build with 26.0 before merge when available (`eval "$(python3 scripts/persona_config.py env)"` for `DEVELOPER_DIR`). **Without that environment, no mandatory build or merge / release blockage** (explicitly requested 2026-11-03): build / test with available tools, `state` actual version and "26.0 not verified" in PR without repeated exemptions; retain compatibility targets and compile guards.
- Raising minimum is a product decision: ask the user and update `CLAUDE.md`'s rule and this section.

- **SourceKit's diagnostics on a file opened alone are noise** (2026-11-12, #4741): an editor or an Agent's language server that
  checks one file of `apple/` without the XcodeGen project's build settings reports types from other files, `Theme` and the targets'
  modules as missing, and calls across them as errors. They say nothing about the build: judge a change by `xcodebuild`'s own `error:`
  lines (after `eval "$(python3 scripts/persona_config.py env)"`), never by those squiggles, and don't "fix" code to quiet them.
- Release machine Swift 6.3.3 differs from other machines and may report "unable to type-check this expression in reasonable time":
  multi-statement closures in long modifier chains (`.task { … }`) are inferred with the entire chain, with shifting error lines. Extract closure methods and computed ids (`ChatView.prewarmRows`).
- Xcode 26.3 / Swift 6.2.4 also times out on long array-concatenated fixtures (`RFBClientTests.sessionFollowsDesktopSize`).
  Build `[UInt8]` arrays by protocol header, rectangle fields and encoding segments, preserving bytes / assertions; do not exclude tests to bypass original scheme builds.
- **A page's modifier chain outgrows the type checker again, even in a property of its own** (2026-11-17, #9379, #7292, after #7302):
  `ChatsView.listColumn` (15 modifiers, most with a closure of their own) is one expression, and Xcode 26.0 and 26.3 stop at "unable
  to type-check this expression in reasonable time" on its first line, though no line in it is wrong. Raising the solver's limits
  (`-solver-memory-threshold`, `-solver-scope-threshold`, `-solver-expression-time-threshold`) does not make it compile. Cut the
  chain into stages, each a function of the one before it that returns `some View` (`listColumnProbes(_:)` and the three after it),
  so Swift types each apart; move the body of a closure that has more than one statement into a method (`stackPathChanged(to:)`), and
  give a value that feeds `onChange(of:)` a `let` with its type. Keep the modifiers' order and evaluate it all in the same getter: the type, the
  identity and what the view reads stay what they were, and no `AnyView` is added at the cuts. On Xcode 26.3 the four stages type-check
  in 1–11 ms each and the slowest method in 72 ms. A piece getting slow shows before it fails: the build's `expression took N ms to
  type-check (limit: 150ms)` warnings (`OTHER_SWIFT_FLAGS` in `apple/project.yml`), and `-Xfrontend -debug-time-function-bodies` there
  lists every function's time.
- Swift evaluates arguments left-to-right: in `emit(s, i, word(…, &i, …))`, `emit` receives i before `word` changes it (file-viewer `println!` lost its !).
  Store results first when one argument changes a variable used by another.
- Build-product Info.plist script stages (Settings › About › Build commit, `project.yml` `Stamp the commit`) must declare `$(TARGET_BUILD_DIR)/$(INFOPLIST_PATH)`
  as input, or Xcode may run the script then rewrite the plist, losing values (bundle-id changes trigger this, 2026-10-31). Reading `.git` requires disabling `ENABLE_USER_SCRIPT_SANDBOXING` for this target.
  Run on every build, such a stage also makes everything that reads the plist (App Intents, the signature) run again on
  every build, so the stamp runs in Release only ("What a development build redid with nothing changed", #10713).

### iOS 18.6 floor

- **The iPhone and iPad app runs from iOS 18.6** (2026-11-17, #6730; the watch from watchOS 10, visionOS from 26). The
  build at that target is the check: an unguarded iOS 26 symbol fails with "is only available in iOS 26.0 or newer". Wrap
  it in `if #available(iOS 26.0, *)` with the older behavior under `else`, or go through
  `apple/Persona/DesignSystem/SystemCompat.swift`. Running it needs the iOS 18.6 simulator runtime (8.86 GB,
  `xcodebuild -downloadPlatform iOS -buildVersion 18.6`; an interrupted download resumes).
- **A same-named stand-in calls itself on iOS.** visionOS's `apple/Vision/Compat/SwiftUICompat.swift` can reuse the system
  names because visionOS marks those modifiers unavailable. On iOS the system modifier exists, only newer than the target:
  the module's own overload wins, and its `if #available { navigationSubtitle(…) }` calls itself. iOS helpers get their
  own names (`…WhenSupported`).
- **`ToolbarContentBuilder` has no `buildLimitedAvailability`.** `if #available(iOS 26.0, *) { ToolbarSpacer(…) }` or
  `.sharedBackgroundVisibility(.hidden)` inside a toolbar does not compile, and neither does a `ToolbarContent` wrapper
  that branches. Choose on the view: an `@available(iOS 26.0, *)` set of items and one without, with `if #available`
  around `.toolbar { … }` (`ChatsView.barItems` / `barItemsBeforeGlass`, `DrawerButtonItem`). `ViewBuilder` erases the
  `if #available` branch to `AnyView`, which draws the same.
- **App Intents' `supportedModes` (`IntentModes`) is iOS 26.** Mark it `@available(iOS 26.0, *)`. An intent that opens
  the app also says `openAppWhenRun { true }` for iOS 18; the two agree, so whichever one a system reads, it opens the app.
  `continueInForeground` has nothing to stand in for it in a file the widget extension also compiles
  (`ForegroundContinuableIntent` is unavailable in extensions): on iOS 18 the meeting intent says what to do instead.
- **iPadOS 18 puts an automatic search field in the bar beside the title.** A wide field squeezed Inbox's title to "In…",
  where iPadOS 26 folds search into a button. `pageSearchable` without a placement uses `.navigationBarDrawer` (under
  the title) before iOS 26 at regular width only; compact widths keep `.automatic`, which on an iOS 18 iPhone is that
  drawer already (iOS 26 puts the field at the bottom instead).
- **A `@backDeployed` API runs the SDK's copy inside the app on iOS 18, and it can fail where iOS 26's own does not.**
  `AVAssetExportSession.export(to:as:)` is back-deployed before iOS 26: its copy awaits the imported `export()`, and on
  an iOS 18.6 simulator it crashed the app as every export ended, done or failed (`EXC_BAD_ACCESS` resuming the
  continuation; `VideoAttachTests`). `VideoPrep` waits on `exportAsynchronously` itself there. A test host that only
  restarts ("Restarting after unexpected exit") hides such a crash from the totals: compare restarts with an iOS 26 run.
- **`AppIntentsSSUTraining` failing with "Unable to parse Info.plist" means an empty bundle id** (`--bundle-id` with nothing
  after it), not a bad plist: the machine's config has no `app.bundle_id`. Build with a placeholder config as
  `scripts/ci/apple.sh` does (`{"app": {"bundle_id": "org.example.persona.ci"}}` through `PERSONA_CONFIG`).

## Recording and WatchConnectivity

- Receiving `WCSessionFile` must move audio synchronously before delegate return; system deletes the temporary file afterwards. Transport success does not mean index persistence: phone sends application acknowledgement after atomic index write, and watch deletes original only after acknowledgement.
- Segment-queue callbacks reaching main are delayed. At stop, do not count only main-registered segments: stop `engine`, synchronously collect all finalized segments, then write final total; stopping exactly at a boundary still needs a separate end message.
- watchOS Picker in compact VStack can flatten to a thin line, missed by compile / accessibility-existence checks. Use single-line toggle buttons for a few recording languages and inspect watch screenshots.
- Recording and composer dictation share microphone ownership; failed / late stop callbacks must not close another user's audio session. Recording deletion retains tombstones against late watch transfers resurrecting items.
- The watch app keeps running in the background while it records (`UIBackgroundModes: audio`, 2026-11-02), and the phone's summaries still arrive over WatchConnectivity then, so a page keyed on `model.lastUpdate` or a session's `rev` reloads in the background too. watchOS kills a background app over its CPU budget (`CAROUSEL 0xc51bad01`, #6256): gate page reloads on `scenePhase == .active`, and keep only what the page draws (`WatchMessage`, the newest few) instead of the hub's whole `Item` page, whose synthesized `Hashable` hashes nested tool input on every assignment.

### All-day recording on the watch (#4741)

- **AVAudioFile's m4a files carry about 23 KB of padding**: the writer leaves a `free` box between `moov` and `mdat` (room for the
  header to grow, never used once the file is closed), so 10 s of 32 kbps AAC came to about 65 KB instead of 42 KB, over the 48 000
  bytes all-day recording's live envelope allows (`sendMessageData`, `docs/assistant/day-recap.md` "Chunks"). Every chunk would have
  gone the slow `transferFile` way. `RecordingM4A.compact` drops the top-level `free` / `skip` boxes from each finished all-day chunk
  and moves the chunk offsets (`stco`, `co64`) back; a layout it doesn't know stays as written. Measure the real file size before
  sizing anything on bitrate × seconds.
- **A watch haptic does nothing in the background**: `WKInterfaceDevice.play` plays only while the app is in front, and the call
  fails silently otherwise. A recording paused by a call with the wrist down reached nobody: rolling recording still only taps
  (`docs/apple/recording-rolling.md` "Interruptions and the microphone"). Anything that must reach a wrist that is down is a local
  notification the watch posts itself (`AllDayAlertPolicy` decides the haptic only when `appActive`).
- **`WCSession.sendMessage` can't launch the watch app**: from the watch it may wake the iPhone app, but the phone's message reaches
  the watch app only while it runs and is reachable. The phone's all-day commands, acknowledgements, erases and deletes therefore fall
  back to `transferUserInfo`, and a suspended or closed watch app gets them only when the system wakes it, which it does only for an
  app with a `.backgroundTask(.watchConnectivity)` handler; without one they waited for the next time the user opened the app. The
  handler returns once `hasContentPending` is false and what it led to is done (`WatchAllDay.receiveConnectivity`). It can't open
  the microphone either: a start the phone asked for becomes a notification whose button brings the app to the front.

## System capabilities and page conventions

- `VNDetectBarcodesRequest`'s default revision can fail with Vision error 9, "Could not create inference context", on a simulator while the same code is otherwise valid. Pin `VNDetectBarcodesRequestRevision1` for still-image QR detection and prove valid, blank and two-code generated images; keep image decode and Vision work off the main actor (#11057).
- Tasks on views that may draw nothing never run (2026-11-04, #1517): Group with empty ForEach or conditional empty content leaves no child
  for modifiers, so loading never starts and list remains empty. Attach loading to an always-present page view (or page-owned model triggered by page task);
  capability-dependent tasks include `features` in `task(id:)`, since direct launch routes can appear before hello.

- HealthKit entitlement requires `NSHealthUpdateUsageDescription` even for read-only access, or upload fails 90683.
- WatchConnectivity updateApplicationContext before activation completion is discarded; push pairing after activationDidComplete.
- Async `UNUserNotificationCenterDelegate` didReceive / willPresent returned on a background executor and UIKit crashed on a notification tap; use the completion-handler forms with `DispatchQueue.main.async` (banned by `scripts/test/test_apple_compiler_traps.py`).
- App startup setNotificationCategories(static set) must not overwrite dynamic categories. Register before NSE delivery and foreground presentation, merging static / registered extension categories by identifier.
  Copy notification content into read-only snapshots before async registration; obtain SDK center inside the registration actor, create static categories with a Sendable factory there, never transfer non-Sendable center / category sets from caller.
  NSE normal completion and expiry claim the same completion through a lock, preventing duplicate delivery (#1862).
- Notification actions execute before rendering: render may return new `state` and overwrite original notification `state`. AppModel system entry stores a claim flag, executes once with original `state`, then renders result or loads read-only. Dedup distinguishes hub, notification id and nullable button id; default tap is not a button named `open`.
  Root temporarily shows the full extension page, avoiding settings-sheet presentation competition. `simctl push` does not run NSE; local tests do not prove first real-device APNs delivery (#1862).
- Local-notification fixtures register dynamic categories in foreground and install background listeners before signaling readiness to a dedicated mock; tests wait for ready before Home. Do not guess asynchronous completion or depend on long initialization after backgrounding.
  SpringBoard accessibility labels may combine title / body; match titles with `CONTAINS`, not whole-label equality.
  New system reply editors are `TextView`, as is notification body; wait for Send then choose the lowest editor, not a fixed `TextField` query (#1862).
- Root swapping to a full extension page dismantles `ShellWindowHooks` and closes its toast window; enable `ToastOverlay` in RootView during system extension pages. Writing `AppModel.toast` alone does not prove visibility; foreground-action regression asserts the toast actually appears (#1862).
- DEBUG argument names must not match Swift identifiers (stored properties, enum cases, `@objc` names): Release reflection
  `strings` makes `release.sh` refuse the build (`openAgent`, `openMonitor`, `openMachines` stopped TestFlight; #2179, #8306).
  `scripts/test/test_apple_release_switch_names.py` now fails the collision before merge; name closure properties `select…` / `on…`.
- Launch-argument defaults are `strings` (`-dev.compact YES` is "YES"). Read booleans / numbers with `bool(forKey:)` / `integer(forKey:)` / `double(forKey:)` like AppStorage,
  not `object(forKey:) as? Bool`, which silently falls back (#1473 `StoredValue` broke `-dev.compact YES`; `CompactListShots` showed cards instead of compact rows, #2147).
- Live Activities (`docs/apple/live-activity.md`): ActivityKit uses default JSONDecoder for `content-state`; `Date` values start 2001; pass Unix-second numbers.
  Lock / expanded height ~160 pt; overflow silently clipped. `simctl io screenshot` captures omit Dynamic Island / lock activities (use `LiveActivityShots`);
  `simctl push` does not support activity pushes, but simulator receives real APNs sandbox pushes (`TestManualLiveActivityPush`).
  Repeating symbol rotate / pulse animations do not move (pixel verified); do not design rotating gears.
  Island numbers (TPM, tokens, load) consume push budget: hub sends only displayed fields, two significant figures, at most once per minute per device.
  Sharing with another app on 18 Pro gives two width-limited 28 pt compact activities (second clipped);17 Pro and others use minimal.
  Only iOS 27 `isDynamicIslandLimitedInWidth` reports width limitation; app cannot know presentation or other apps. Compact / minimal provide no width, making `ViewThatFits` useless.
  Screenshot both models (`scripts/app/island_peer.sh` + `LiveActivityShots`, `docs/apple/live-activity.md` ("Sharing the Dynamic Island with other apps")).
- Missing shared keychain groups (push-relay `.push` private key; avatar `.look` also used builds 92–103) silently fall back, while simulator always works:
  build 92 extension signatures had no groups (unsigned archive + ad-hoc signing without entitlements, empty `$(AppIdentifierPrefix)`), always default avatar / system blue.
  Use `$(DEVELOPMENT_TEAM).` prefix in plist; after entitlement / signing changes run `scripts/release/entitlements.py check` on exported ipa (`docs/operations/release.md` ("entitlements")).
- Simulator Live Activity rendering is insufficient (2026-11-02, build 98 signing fixed but device still default, even built-in avatar; `docs/apple/live-activity.md` ("Why build 98 was still wrong")):
  - Put rendered data in ContentState and oversized images in App Group files. **Live Activity extensions cannot read / write keychain on device**:
    build 103 app shared-group write / read succeeded, extension never wrote one diagnostic (simulator both work; Apple only documents its separate sandbox).
    Unchanged-content updates may not redraw; content must really change.
  - Register App Group on developer website and add to App ID; API keys cannot do it (no endpoint, `-allowProvisioningUpdates` export does not create groups).
    Adding unregistered entitlements fails export (`docs/operations/release.md` ("App Group")).
  - Simulator ignores activity image limits. Images cannot exceed presentation size: `UIImage(data:)` decodes 1×, 78 px becomes 78 pt. Supply display scale (`FleetFaces`). Some third-party libraries enforce 4 KB per image (not documented by Apple); keychain storage followed it and blurred images. App Group files now store each presentation at 3×, high-quality resizing from original (#349).
  - Fixtures need real complexity: solid placeholders are hundreds of bytes and hit no limits. Test real avatar packages locally, not in repo.
  - Only extension reports reveal device reads: `category:island` logs and diagnostics opened by long-pressing Settings › Notifications › Dynamic Island preview (`docs/apple/live-activity.md` ("Diagnostics")).
- Machine counts / lists exclude assistant headless sessions from Chat tab (`MachineDetailView.agents`, consistent with Agents): they run on hub machine,
  and old Server card Running counted them too.
- Demo mode (`docs/apple/ios.md` ("Demo mode")) lives beneath `APIClient` / `LiveConnection` (`DemoHub`), never page `if demo` branches. Missing new APIs return 404 "No such data in demo mode";
  add `DemoHub` responses with APIs and run `DemoModeTests` for `DemoHub miss` logs.
  Regenerate `scripts/mock/make_demo_data.py` after `scripts/mock/mock_hub.py` changes. Computer / Lark / email operations never execute for real (`DemoText.notSent`).
- Engine options come from hub `engines`, preserving names / `note`. Clients must not filter Orca / future `engines` by fixed enums or discard detection for unknown current `engine`.
  Known `engines` allow offline configuration; unknown ones require hub `available: true`. Regenerated demo data must retain only task-specific changes, not unrelated Inbox / scheduled tasks.
- Slow / offline networking shows no banner; title becomes spinner + Waiting for network / Connecting… / Updating… (`docs/apple/ios.md` ("Connection status")). `.toolbar(removing: .title)`
  also removes `.principal`. Untitled pages needing `state` use an ordinarily empty `.principal` instead; large-title pages also leave it empty normally to avoid duplicate titles.
  Slow-link detection counts only timely pongs (late pongs are slow), or title flashes each ping.
- Avatars (`docs/apple/persona.md`) may be third-party characters: art / generated files stay in hub `~/.persona/personas`, outside repo / app bundle.
  Avatar, theme-color and style changes rebuild the entire tree by `AppModel.look`. `@State` navigation paths disappear; settings paths belong to `AppModel.settingsPath`,
  keeping Settings › Appearance › Avatar / Theme color / Interface style / Layout `open` after selection (2026-11-01, `PersonaPickerTests` / `LookPickerTests`).
  New-shell settings sheet uses `AppModel.shellSettings`; RootView.id(look) does not rebuild already-presented sheets, leaving input-free samples stale, so content also uses `.id(model.look)` (`LookPickerTests.testShellSheetStaysOnAppearance` compares bubble pixels). Apply elsewhere for look-changing sheets / pages. DEBUG once-`open` flags (`-openAppearance` etc.) also cannot be `@State`, whose reset reroutes users back to startup page; `SettingsView.debugOpened` is static, once per launch.
- Three appearance choices are independent (requested 2026-10-31): avatar does not change colors, theme color does not change components, style does not change primary color. Previously avatar colors overlaid styles (`StyleSpec.tinted`),
  replacing Clay purple on avatar selection. Classify additions first: drawing belongs to style, color to theme (`docs/apple/ios.md` ("Design language")).

- Successful manual pairing replaces RootView's root hosting the pairing sheet; the old sheet must not dismiss, or the new engine page can be visible but untappable (XCUITest hit point−1).
  Explicit dismissal is needed only if previously paired, no engine step entered, and appearance root identity unchanged, so the original host remains.
- **Global caches keyed only by item id cross sessions** (2026-11-02, #372): `RowMemo` (user / assistant parsing) and `ToolTextMemo.input` are shared across chats,
  previously relying on unchanged text per `item.id`. Claude UUID line ids are globally unique, but DSH / pi `<seq>#<block>`
  and Codex fallback `line<seq>#n` are session-local. Two DSH branches split at the same seq / id: after iPad opened one,
  the other showed its message (web has no such cache, server pushes / pages were correct). Keys now include machine/session + id (`MemoScope`),
  passed by `rowMemoScope` environment at outer body (including sheets), with identical prewarm keys. Apply this to every new id cache.
- Alternate icons cannot be validated on Xcode 26.0 + iOS 26.0 simulator (measured 2026-11-03, master and changed branch): `supportsAlternateIcons` false,
  no App icon row in Appearance, direct `-openAppearance icon` taps do nothing, `AppIconTests` fails line 44,
  despite `CFBundleAlternateIcons` in plist and icon sets in Assets.car. #313 used another environment.26.0 can test grid / previews only; switching needs newer runtime or device.
  Xcode 26.3 + iOS 26.3.1 simulator also fails (2026-11-06, #3203): all four alternate icons exist in plist but `supportsAlternateIcons` false;
  `AppIconTests` skips when Appearance › Avatar subtitle is `unavailable`. Home-screen switching requires device; simulator can verify in-app marks,
  `AppIconChoiceTests` avatar-to-icon mapping and migrations with fake `AppIconSetting`.


- Optional home tabs must not own their settings sheet (#392): disabling the tab inside that sheet removes both. Reuse shell-owned settings, set destination path then present; disabling changes only home selection and leaves settings open. Regress entering settings from that tab, disabling itself and persistence across restart.
- Expanding home from two to three pages: release velocity only completes / cancels the current-direction drag. Halfway left from middle then flicking right must return to middle, not jump past origin to left. Page count, selected pill, edge resistance and drawer gestures share one count.
- After adding pages, recheck assumptions about absent neighbors (#2822): Agents Close left-swipe worked only because it was last and no left-drag page existed; enabling Messages stole every swipe for paging. Now left-drag yields only for rows with `SwipeRowMark`, not accidental end-page position.

## `APIClient.get` paths cannot contain `?` (2026-11-03, connector migration M 6)

`get("/api/v1/connectors?all=1")` sends `/api/v1/connectors%3Fall=1`: whole-path encoding escapes ?, hub returns 404, `try?` swallows it, leaving an empty list (Settings › Connectors missing GitHub / Messages, unseen by compile / unit tests).
Queries always use `get(_:query:)`. Found only by mock logs (`MISSING GET …%3F…`) during screenshot comparison.

## Multiple hubs (docs/protocol/multi-hub.md)

- `Session` requests always use `api(key.group)`, not selected-`group` `api` (#950): `sendPending` outbox send / retry once sent another `group`'s message to the selected hub. `api` is only for hub-level Persona / Inbox / settings pages.
- Client fields added to wire `Session` / `Machine` / `Interaction` / `SessionKey`: synthesized `Decodable` requires JSON keys even for nonoptional properties with defaults,
  breaking old data / hub JSON. Store optional `hubGroup: String?` with nonoptional computed `group`; `Encodable` omits nil,
  keeping default-`group` snapshots, drafts and pending-message JSON byte-identical.
- `Shared` data extensions default to MainActor too; nonisolated `APIClient` / decoding gets main-actor errors. Use `nonisolated extension`.
- All `apple/Shared` compiles into `PersonaWatch`; do not use app-only types there (`IntentFailure` in `Persona/Intents`).
  Build watch with `Shared` changes (`Persona` scheme includes it). Mac includes most `Persona` files; UIKit-only `UIScrollView.isTracking` needs `Mac/Compat`.
  #243 broke Mac until discovered #256; build `PersonaMac` after shared changes.
- Group names must not follow current socket route, which can choose another member each time and alternate "Company" / "Company 2". Prefer user name → first member `hub_name` → connected member.
- "One `group` stays pixel-identical": conditionally create entire `ToolbarItem` inside `.toolbar` (`if model.isMultiHub { ToolbarItem … }`),
  not an empty-content item that may reserve space / glass. `Machine.groupLabel` is nil for one `group` (`title == name`), avoiding per-page checks.
- Fake hubs compute relative times from their own startup, changing identical-interaction order. Filter Agents by hub before locating another `group`'s cards, not list positions (`MultiHubTests`).
- Keychain unreadable is not absent: `SecItemCopyMatching` returns `errSecInteractionNotAllowed` before first unlock (background wake / NSE),
  formerly treated like `errSecItemNotFound` by `Keychain.load`. Pairing data must distinguish absence from read failure; never write back or delete on failure.
  Migrate by writing new, reading back, then deleting old (`HubStore`, fake-keychain `HubStoreTests` for write / read failures).

## Temporary-code pairing gets stuck "Connecting" shortly afterwards (2026-11-05, #2766)

- Device-token replacement after pairing previously required entire socket `currentConfig` equality with pairing config and finding the link in the group captured before exchange.
  Candidate addresses, another mesh member, SSH tunnels, or hello regrouping during exchange left the socket using the temporary token; hub disconnects it after 2 minutes,
  then every reconnect 401 loops Connecting. Now replace by **token**: `adoptDeviceToken` records temporary→device token; all sockets still using the old token
  `renewCredential` at their existing address. `LiveConnection.credential` substitutes before every handshake, preventing old routed configs restoring the temporary token.
- Processing one pairing link twice (scan + system-camera link, repeated scan callbacks) caused second `pair()` to write the exchanged temporary token back and fail exchange 401.
  Already-exchanged links retain device token (`DeviceCredentialTrade.keepsDevice`).
- Handshake 401 (`URLSessionWebSocketTask.response` status) is not unreachable: `LiveConnection.rejected` shows Pairing expired and Pair again, slowing retries to 60 seconds (public auth failures trigger address blocking).
- Reproduce with `MOCK_PAIR_TOKEN=jp_…` fake hub, `-openWelcome YES -openPairLink <link> -openPairLinkTimes 2`; alternate-address case in `docs/operations/testing.md` ("Mock-data screenshots").

## Session cells are for display, not sending (2026-11-03, #624)

`model.session(key)` cells deliberately ignore `rev`, `updated_at` and last text to reduce redraws (`docs/apple/ios-state.md` ("Step 3")):
display is fine because those pages do not show them, but **sending** transmits stale values. Actions needing current sessions (handoff to Persona with last text, transcript fetch by `rev`)
use `model.latest(key)` or `allSessions`, never the cell.

## Task cards stuck on text from minutes earlier (2026-11-04, #1108)

`TasksStore.sessions` previously read `model.session(key)`, which ignores last text, so card text only changed with status. When Agents only run tools,
`last_text` itself stays fixed, looking stuck. **Views showing current speech / work use `model.sessionWithLine(key)`** (ignoring only `rev` / `updated_at`),
including `activity` here (`TaskNow`, `docs/assistant/unified-entry.md` ("Task cards")). `session(_:)` and `sameForItsPage` still ignore `activity` so chat pages do not redraw every step.

## Lark drafts and outbox (2026-11-03, #688)

- Swift 6.2 times out on long modifier chains; split chat content and navigation / lifecycle into independent `@ViewBuilder` properties. New-compiler success does not replace 26.0 validation.
  Recurred 2026-11-05: `ChatView.chatScroll()` timed out on 26.3 / Swift 6.2.4, also master (fixed incidentally #2420). Extract `chatRows` and split `let list = ScrollView {…}…` from `return list.…`; busyness worsens it, but it reproduced consistently when idle too.
- Do not name drafts by URL / token: group routing or device-token changes lose access. Use group and actual Lark user id, reread account before sending; migrate old account-less records after user ownership confirmation.
- Do not wrap "restore input" in inaccessible, endlessly accumulating backups. Let users explicitly clear local drafts; disconnecting a group invalidates memory queues before deleting files, and late request completions must not recreate directories.
- Unlock the composer immediately after local commit, not in defer awaiting networking; another send may already have started, and old defer incorrectly unlocks that transaction.
- DEBUG attachment injection follows async draft restore or restored snapshots overwrite injected attachments. Chat reading can run parallel to account confirmation, avoiding first-screen account waits.

## Chat list blanks after collapsing work, fixed only by killing the app (2026-11-03, #686, #754)

A new Persona chat fits one screen collapsed. While a turn runs, expand work, inspect tool output, then collapse by its header: content blanks, cannot drag, and switching away / back does not recover, only killing does.
Many mock / real-hub attempts failed until replaying that turn's real items (local `/tmp` only, outside repo), then reliably reproducing with `MOCK_ASSISTANT_RUN=alone`:

- **An inverted lazy list may draw nothing when content suddenly shrinks below one screen**: collapse removes 2000+ points; ScrollView internally retracts a high offset to latest,
  but `LazyVStack` still lays out at the old position (`probe.chat-rows`:3 rows, latest offset, 203 pt content, 0 visible rows). Short content cannot drag;
  frozen historical reading holds new rows, so no relayout arrives and blank persists. At latest, the next push fixes it, hiding the issue normally.
  Rebuild the list once (`listBuild`) when collapse leaves at most one screen: everything is visible, no position lost. `scrollTo` row / edge fails because it believes it is already there.
- **`ChatPin` limits by `contentSize`, updated one round late by SwiftUI**: newly expanded work still reports old height, clamps offset unchanged, then header stops moving
  and no correction arrives. The frame shows fading steps (apparently blank), then header moves offscreen. Retry placement during subsequent hold rounds if not yet reached.
- **Expand / collapse means the user takes control**, like dragging, so stop following latest. End-marker visibility / `onScrollGeometryChange` lag direct pin offsets one frame;
  do not reenable following during pin holds (previously next push after hold dragged to latest, losing header; recordings showed untouched oscillation).
- **Expansion at latest must not fade steps from transparent** (#754): new inverted rows first appear at latest, with pin restoring header next frame; that first frame contains only zero-opacity steps.
  Changing pin limit to header's far content edge (`contentSize` lags) left 1 failure in 12; directly showing steps at latest gave 12/12.
- **Expansion at latest must allow the header to rise** (2026-11-04): in taller-than-screen chats, pinning bottom work header in place grows all steps behind composer, appearing ineffective;
  expanding freezes incoming content, which lands together after collapse / latest return and jumps the page.
  `ChatPin.hold(rise:)` at latest lets header rise to below top bar, exposing steps; scrolling absorbs only excess. Middle / upper expansion stays fixed.
  XCUITest labels covered steps `isHittable`, so measure header rise (`RunningChatTests.testOpeningAtTheNewestShowsTheSteps`:0 pt before, 436 pt after).
- Diagnosis: inverted-row XCUITest coordinates are wrong and tap elsewhere (sidebar); tap top headers or use `-showFullOutput card` / `-openAllWork YES`.
  When alternating simulators, `simctl uninstall` on a shutdown simulator silently fails; `boot` first.

## SSH tunnels (2026-11-03, #891, docs/operations/network.md "Connecting to hub through SSH")

- **JSON launch values are swallowed**: `-key '{"a":1}'` begins with {, so UserDefaults argument domain parses it as plist and `string(forKey:)` returns nil. Base 64 structured values (`-seedSSHTunnel`).
- **SecureField on pairing triggers Save Password?** when leaving for SSH connection, blocking later taps (UI test "Neither element nor any descendant has keyboard focus"). Tokens are one-time credentials; `.textContentType(.oneTimeCode)` prevents it.
- **URLSessionWebSocketTask.sendPing needs an outstanding `receive()`**; ping without receive never yields pong (tests hung for minutes, falsely blaming tunnels). `LiveConnection` always receives and is unaffected.
- **Adding a Swift package triggers resolution failure**: `Revision … for swift-markdown-ui … does not match previously recorded value`. Upstream moved 2.4.1 tag while shared `~/Library/org.swift.swiftpm/security/fingerprints` retained old data; adding any package re-resolves all. Do not modify shared fingerprints: copy existing `Package.resolved` from another generated worktree into `Persona.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/`, merge the new pin, use `xcodebuild -disableAutomaticPackageResolution`. Restore after `xcodegen generate` regenerates the project.
- **A Swift package's binary targets are all downloaded, used or not** (#35649): Swift Package Manager fetches every `binaryTarget` a dependency's manifest declares for each new DerivedData. sentry-cocoa 9.37.1 declares seven (about 914 MB of zips, plus a 149 MB clone); the first build spent its whole build slot resolving. The app takes only the static `Sentry.xcframework` through `apple/Packages/SentrySDK`, a manifest with that one target (Sentry's URL and checksum). Check a binary SDK's manifest before adding it.
- **An SDK's start can hold the first frame back** (#35649): `SentrySDK.start` takes the main thread for about 150 ms (simulator, `-O`) and has to run there; called in `didFinishLaunching` it put about 250 ms before the first frame. Turning its features off one by one saved at most a quarter of it. Measure a new SDK's start before placing it at launch: the app starts the Sentry SDK right after the first frame and covers the moments before with its own reports.
- **The Sentry SDK deletes an envelope on any HTTP status** (#35649): it keeps one on disk only when there was no answer, so `SDKTelemetry.answer` turns the server's 502, other 5xx and 401/403/404 into no answer. A `URLProtocol` gets a POST's body as `httpBodyStream`, not `httpBody` (`EnvelopeProtocol.body`).
- **swift-nio-ssh is ready only after `UserAuthSuccessEvent`**: TCP / handshake completion is insufficient for channels. Login result arrives as user event; failures through `errorCaught`. NIOSSH obscures host-key / public-key rejection; record verdict in your own delegate before classifying.
- **Both Glue sides share one event loop**: local child connection and SSH child channel write to each other; use single-thread `NIOTSEventLoopGroup`. listener `childChannelInitializer` prevents reads until its future completes, so it may await SSH dial / channel without losing initial request bytes.

## Chat embedded in a sheet centers an overheight column, pushing out its header (2026-11-03, #930)

`TaskDetailSheet` combines its header and `ChatView(style: .dev)`. With two tall pending cards, chat footer
(cards + composer) exceeds sheet height; `VStack` centers the entire column, clipping header / close above and composer below. frame(maxHeight:infinity,
alignment:top) does not prevent parent layout by content height. Use GeometryReader for sheet height, pin the entire column with frame(height:), top alignment and clipped(),
clipping only chat bottom when oversized. Apply this to all sheet-embedded pages; alignment alone is insufficient.

## Pending chat cards push the header offscreen (2026-11-03, #926)

- Three pending cards (BeautifulUI expanded,~320 pt each) made chat ~1300 pt on 956 pt screen: chat region 110 pt, header / Back y≈−144, untappable. `mainFooter` stacked uncapped cards above composer.
- **`VStack` reports content height when taller than proposal**, so parent centers it and both ends overflow (tree container `{{0, -157}, {440, 1299}}`).
  To lay out by available height, measure after `.frame(minHeight: .zero, maxHeight: .infinity)` (both ends force proposed height regardless of content; max alone still reports content), not `VStack` itself, avoiding circularity.
- Store height in narrowly observed `FooterRoom`, not `ChatView` `@State`; keyboard dragging changes it every frame.
- **`containerRelativeFrame` chooses nearest scroll view**: cards capping forms at 55% of page instead use half the new card `ScrollView` and clip buttons.
  Measure original container outside scrolling (`Color.clear.containerRelativeFrame(.vertical)` in outer `background`), pass `cardRoom` environment.
- Card `@State` holds partial answers: use one `ScrollView` in both fitting / overflowing cases, not separate branches that lose text when another card crosses the threshold.
- Pixel-identical fitting scroll region: use `.scrollDisabled` / `.scrollClipDisabled` while fitting to preserve shadows, add `contentMargins` only on overflow for cut-edge shadows. Compare before / after screenshots pixelwise (`PendingCardsTests.testOneCardAsBefore`, only clock / timer differ), asserting elements lie within card-region bounds.
- **A size derived from a measurement that contains the sized view needs both measurements exact** (2026-11-09, #1580). With the keyboard up, `PendingCards.cap`
  is the page less what the footer holds besides the cards (`room.footer - shown`). The footer was written only when it moved by 1 pt or more, `shown` on every change,
  so the difference ran up to a point stale: the cap cycled 301.1 → 302.0 → 302.9 → 302.0 pt, every frame, and the app froze once a tall card's field took the keyboard.
  Never put a dead band on a measurement that feeds back into its own size: write both sides of such a difference on every change, derive the size from
  the difference (it does not move with the size), and put the dead band against float noise on that difference only (`PendingCards.footerRest`).

## Images sent to Persona disappear in chat (2026-11-03, #987)

Data is present throughout (claude -p image block, transcript, hub items); app grouping loses it because claude -p writes **image before text**
(`[image, text]`), unlike Agents pastes. App divides turns by user text, assigning preceding images to previous work and hiding them;
image-bearing pending bubble is replaced on transcript arrival and image disappears. Reorder same-line user images after text (`ChatStore.picturesAfterTheirText`).
Do this **before** `rebuild` splits by last message; only `buildRows` is too late, with images already in built previous segments.
`MOCK_ECHO_SENT=1` echoes claude -p order. Fresh-install notification permission dialogs arrive unpredictably and hide underlying accessibility; handle with `addUIInterruptionMonitor`.

## Video compression progress: obtain states before Task (2026-11-03, #981)

`AVAssetExportSession` is not Sendable: `Task { for await s in session.states(updateInterval:) … }` fails Swift 6 with
"passing closure as a 'sending' parameter risks causing data races". Obtain `let states = session.states(updateInterval: 0.25)` outside Task,
then iterate only that sequence. Use picker `preferredItemEncoding: .current`, otherwise the system first transcodes HEVC (long 4K wait);
app chooses transcoding by size (`VideoPrep`, docs/protocol/protocol.md "Sending videos").
## Telegram-style reply bubbles for quotes (2026-11-03, #986)

- **Bubble width follows its widest piece**: a quote with `frame(maxWidth: .infinity)` inside normal `VStack` expands the bubble to full row width.
  `WidestColumn` (`DesignSystem/QuoteViews.swift`) first finds maximum unconstrained ideal width capped by proposal, then lays out every piece at that width.
  Unquoted bubbles retain original `Text.padding.background`: using `WidestColumn` for unquoted long text widens bubbles by a few points, violating pixel-identical defaults.
- **Accessibility combine changes test-visible elements**:
  - Applying `.accessibilityElement(children: .combine)` to the entire quote bar removes × as a separate button and title as static text,
    breaking `LarkSendTests` `staticTexts["回复 我"]` ("Reply to me").
  - Label only the tappable quote inside a bubble (already one button); composer quote title, summary and × remain separate elements.
- **Lark drafts / outbox persist between simulator UI tests**:
  - Uncancelled previous replies become drafts and reopen the quote bar. Its summary matches original message text, so `label BEGINSWITH` finds it first and long-press fails.
  - Previous #fail messages remain below newly sent ones, shifting the "just above composer" expectation by 141 pt.
  - Tests clean up by cancelling replies; before investigating failures, `simctl uninstall` for clean data then compare with `main`.
- Background `gh pr checks` waiting scripts prematurely report completion with empty output on this machine: put the waiter in a separate file, write its own log and use perl `select` rather than `sleep`.

## Register Persona MCP tools in `ToolPresentation` (2026-11-03, #677)

Chat tool rows derive labels, parameters (`ToolPresentation.verb` / `subject`) and expanded detail (`ToolDetail`) by name; unknown tools use the raw name
and first input string. `ask_user` only has a `questions` array, so the parameter is empty but BeautifulUI `ToolChipRow` still draws a box,
producing "`ask_user` + empty gray box". After answering / collapsing the card, the question and chosen answer disappear from chat, looking unrendered.
Production interactions showed creation, push and answer 21 seconds later; app rendering was wrong. When adding assistant-only tools (`assistant/tools.go`),
also give them Chinese display names / meaningful parameters in `ToolPresentation`; model-facing English results need user-readable details (`AskUserDetail` reads selected answers from results).

Claude Code keeps adding tools (`TaskCreate` replaced `TodoWrite`, `SendMessage`, `Monitor`, `LSP`…), and a table that lags shows raw names (2026-11-10, #2986).
Since then an unknown tool falls back to `ToolNaming` instead: another server's MCP tool reads "<Server> · <Tool>" in words, any other name is humanized,
the subject is the most telling input field, and the detail is a key/value list with the JSON under Raw Input. Bookkeeping tools (`ToolNaming.quiet`)
stay out of a run's chips. Check the [tools reference](https://code.claude.com/docs/en/tools-reference) when Claude Code ships a new tool.

## Trace "two pages share a component" from actual call sites (2026-11-04, #1079→#1091)

#1079 requested Agent dictation / stop buttons matching assistant; only buttons were extracted, assuming both composers used `ShellComposerBar`.
Actually `ChatView`.Composer uses it only with `shellChat` true, set only by `AssistantView` for its `ChatView`. Agents pushes the same
`ChatView` with false default and uses `ComposerRow` / `PromptComposer`. Buttons matched but placement did not (microphone outside pill), obvious in TestFlight.
Before claiming reuse, follow both callers through environment, style and platform-width branches; screenshot both pages side by side in identical state.

### "Any online Agent?" requires more than session state (#1110)

When a computer disconnects, hub marks sessions unknown, not offline; `AgentState.isLive` remains true. To-do details checking only state missed "No Agent currently", while web also required machine online.
`model.allSessions` spans all hub groups; machine id / project-name matching alone includes identical ids / names elsewhere. For any "Agent on this computer / project now" check, filter by `isOnTodosHub` or equivalent group first, then `model.machine(...)?.online`, then session state.

## Swipe-left quote: coexistence with scrolling and Back (2026-11-04, #1058)

- **SwiftUI `DragGesture` on list rows steals scrolling**; `simultaneousGesture` makes both move.
  - Use UIKit `UIPanGestureRecognizer` subclass `LeftDragRecognizer` via `UIGestureRecognizerRepresentable`.
  - In `touchesMoved`, after 10 pt without a leftward horizontal drag, set `state`.failed.
  - Override `shouldBeRequiredToFail(by:)`, returning true for `UIScrollView` pan so scrolling waits for failure.
  - Vertical movement fails within 10 pt, delaying scroll only that much. Only subclass methods change, not `delegate` (owned by SwiftUI).
- **Left-edge right-swipe Back** is rightward and fails the first direction test, unaffected.
- **UI-test edge Back** starts x 0 with `.fast`; master also rejects slow drags from 1%.
  - Search is collapsed on return (#1052), so detect Agents filter chips (`agents.filter.`), not `searchFields`.
- **Dragging a message while the list still scrolls** (initial follow-to-latest): first touch only stops scrolling, normal iOS behavior. Wait for settling before test drags.
- **Header collapses after idle seconds** (`chromeIdleSeconds`): new buttons must also appear in the narrow strip or users / tests cannot find them there.
- **Row gestures await child gestures**: `UIGestureRecognizerRepresentable` attaches through `.gesture`, not `.simultaneousGesture` (requires SwiftUI `Gesture` and does not compile).
  - SwiftUI waits for child gesture, message long-press `LongPressAt`, to fail. Drag sometimes loses and never starts (historical BeautifulUI tab-navigation run failed 2/4).
  - In subclass, do not call `require(toFail:)` for `UILongPressGestureRecognizer`; return false from `shouldRequireFailure(of:)` and `canBePrevented(by:)`. Left-drag exceeds allowed long-press movement, so both cannot succeed. Afterwards 4/4 passed.
  - Do not use `.slow` drags in tests: failing to move 10 pt within 0.35 s activates long-press first (people drag faster).
- **View-read switches must not be `@ObservationIgnored`**: `MessageMenu.swipeQuotes` enables only in chat `onAppear` / `bindMenu`.
  - Initially ignored, pre-appearance rows never redrew or attached gestures, failing 2–3/10.
  - Recognizer logs showed no touches in failures; observing the switch gave 10/10.

## An edge gesture the list waits for needs a hold (2026-11-09, #2615)

- **What happened**: the chat list's scroll pan waits for the right-edge navigator to fail (`shouldBeRequiredToFailBy`). The navigator began after 8 pt of vertical movement in the 16 pt band at the list's right edge, which is where a right thumb often lands for an ordinary scroll.
  - The list stopped following the finger, and letting go jumped to the user message under the finger's last position.
  - In the flipped list, a push up from low on the screen ends over an older message, so it looked like a jump back toward the top.
- **Direction is not enough**: a recognizer that the list's scrolling waits for must begin on something a scroll never does. If it begins on vertical movement, it takes ordinary scrolls in the same direction.
  - Begin only after a hold without movement (`Theme.Motion.edgeScrubHold`), and fail at once on any movement past the slop during the hold. The list then scrolls as anywhere else, and the pager and drawer still get sideways swipes.
  - Cancel the hold's timer in `reset()`, and check that the recognizer is still `.possible` when the timer fires.
- **A release commits only a choice**: opening on the tick under the finger is not a pick. `EdgeScrubState.moved` is set only when the finger goes past the slop to another tick than the one it opened on, and a release without it only closes the navigator.
  - A tick change alone is not enough: a finger held still trembles by a point or two, and with many messages the ticks are `Theme.Size.edgeTickGapMin` (5 pt) apart, so a tremble over the line between two ticks would count as a pick.
- **Tests**: UI tests that drive the navigator hold first (`press(forDuration: 0.5, thenDragTo:…)`). `testEdgeSwipeScrollsTheList` swipes quickly in the band and checks that nothing jumps and the list follows the finger.
  - `thenHoldForDuration` after a fast synthesized drag does not stop the list from coasting once the finger lifts: the list was where the finger left it, then moved on by more than the drag itself. Measure a lower bound in the finger's direction, and tap to stop the coasting before reading frames.

## Jump to Latest during a glide: take the touch in UIKit, on touch-down (2026-11-10, #3027)

- **What happened**: on a phone (TestFlight 221), flick up through a chat, Agent or Persona, and tap ↓ while the list
  still glides: nothing. The arrow stayed and the list glided on; a second tap once it had stopped worked. So neither ↓'s
  SwiftUI `Button` (it would have jumped) nor the list's scroll view (a touch on a gliding `UIScrollView` stops it) had
  the touch. ↓ is an overlay on the scroll view, not part of its content.
- **The simulator never showed it**: on an iOS 27.0 simulator, about 15 taps on the old `Button` at every stage of
  a glide (from a ↓-placed newest end or from further up, 0.3 to 2 s into it, a slow or a 3000 pt/s flick, Agent and
  Persona chats) all jumped: the glide stopped and SwiftUI's animated `scrollTo(edge:)` got there in about 0.23 s. A
  theory that `ScrollPosition` still held `.edge(.top)` from the last jump and setting it again changed nothing was
  ruled out the same way. What on the device keeps the touch from SwiftUI's button stayed unknown.
- **Fix**: the touch is not SwiftUI's to arbitrate. `JumpArrowTouch` is a plain `UIView` (a `UIViewRepresentable`)
  laid over the button: UIKit hands it the touch directly, and it acts in `touchesBegan`, the moment the finger lands,
  as a keyboard key does, so nothing that recognizes later can cancel it. It swallows the rest of the touch. The
  `Button` under it stays for its look and for VoiceOver, Full Keyboard Access and Switch Control (the pad is not an
  accessibility element); `point(inside:with:)` lets the pointer's hover through so iPad keeps the button's highlight.
- **The jump itself no longer asks SwiftUI either**: `ChatJumpRun` stops the glide with
  `setContentOffset(contentOffset, animated: false)`, puts a far list one screen short of the newest end and animates the
  rest on a display link (`ChatJump`, docs/apple/ios-state.md "How ↓ gets there"). It starts on the tap's frame whatever
  SwiftUI thinks of the position, and says when it is there.
- **Verify on a device**: a UI test proves the touch reaches ↓ during a glide and the list gets there
  (`ScrollToBottomTests` 11 and 12), but the old code passed it too. The device check is the report's own steps on a
  TestFlight build: flick hard, tap ↓ at once, in an Agent chat and in Persona's.

## Animated jumps redraw every text they pass (2026-11-12, #5076)

- **What happened**: after #4970 a finger glide through a long finished Agent answer stayed within budget, but
  `-showAutoScroll`'s sweep (eight animated 3000 pt jumps) over a ~33,000-character, mostly Chinese report still spent
  about 430 ms of every second hitching, longest frames near 400 ms. A synthetic report of the same shape with few
  distinct characters cost a seventh of that, so the cost followed glyph variety.
- **CoreGraphics' glyph cache is 1 MB**: every glyph CoreGraphics renders goes into one process-wide cache of
  1,000,000 bytes, least recently used first out. A 17 pt Chinese glyph at @3x is about 2.6 KB, so it holds roughly 380.
  The report used 784 distinct characters at several sizes and weights (body, semibold, headings, inline code, tables):
  one dense screen already overflows it, and from then on every draw renders each glyph again from its outline
  (`CGGlyphBitmapCreateWithPathAndDilation` under `CABackingStoreUpdate_`, about 35–80 µs a glyph in the simulator). The
  limit is not adjustable by an app: `CGFontCacheMaxSize` is a debugging default CoreGraphics reads only where debugging
  defaults are allowed, and the setter is private. Warming glyphs off the main thread before a part appears cannot help:
  what was warmed is evicted before it is drawn.
- **SwiftUI's animated scroll draws everything again, every frame**: `withAnimation { position.scrollTo(…) }` moves the
  content to a new fractional pixel offset each frame, and SwiftUI draws each of its drawing layers on screen again for
  it. Counted with a lab library in a simulator build (`drawInContext:` of SwiftUI's drawing layers): 1,000–2,300 draws
  a second on 40–100 layers during the sweep, every draw on a new sub-pixel position, against a handful a second when a
  finger or ↓ moves the `UIScrollView` itself (those layers are composited where they are). Together with the cache, an
  animated jump over Chinese text rendered every glyph on screen anew on every frame.
- **Fix**: the chat's animated jumps to its newest end (sending, following, a held row let go) run like ↓ (#3027) on
  the list itself, `ChatJumpRun` on a display link, on whole pixels: far away the list is put a screen short first and
  the last screen glides, so the rows between are never drawn. `-showSwiftUIJumps YES` keeps the old way to measure
  against in one build; `-showJumpPerf YES` measures ↓, send, quote, call and near jumps; `MOCK_LONG_REPORT=cjk` is a
  public fixture with a real report's glyph variety.
- **Jumps to a line keep SwiftUI's animated scroll**: tried on the list too (SwiftUI places the line on the frame of
  the tap, below), a far one put SwiftUI's layout of the far line, three evaluations of the page and the leap's drawing
  on one frame: 206–252 ms against SwiftUI's own worst frame of 112–169 ms there (a quote of the report's start, the
  oldest tool call). Landing far away has to lay that place out either way; spread over SwiftUI's animation it costs
  more in total but less on any one frame. A line partly on screen (the oldest one, as the navigator picks it) is not
  a fair race: SwiftUI's animated `scrollTo(id:anchor: .center)` left the list where it was, while placing it first
  moved the list about 1,000 pt to center it (longest frame 117 ms median against SwiftUI's 17 in the real report).
  All jumps to a line keep SwiftUI's, so they behave exactly as before.
- **Where a line is, before the frame is drawn** (tried, not used): a lazy list knows a far row's offset only once it lays it out. A
  non-animated `position.scrollTo(id:anchor:)` followed by `window.layoutIfNeeded()` makes SwiftUI place it at once, and
  the list's `contentOffset` is then the target. Putting the offset back does not hold: SwiftUI keeps the list on the
  requested row and moves it there again on the next frame, even after the position is forgotten. Replacing the request
  with `scrollTo(point:)` where the jump starts (another layout pass) does hold; then the position can be forgotten as ↓
  does. A simulator lab app (a flipped `LazyVStack` of 1,500 rows) landed the glide exactly where SwiftUI's own
  non-animated jump puts the row, five targets near and far, twice; the chat still asks SwiftUI for the row once there.
- **What did not help**: `drawsAsynchronously` on SwiftUI's layers (worse: 545–588 ms/s against 416–470); smaller answer
  parts (`-showAnswerPartLines` 12 or 8: a finger's first glide 80–110 ms/s against 84–96 at 24 lines).
- **How it was found without a build**: a lab-only dynamic library injected into an existing simulator build
  (`SIMCTL_CHILD_DYLD_INSERT_LIBRARIES` on `simctl launch`) read and raised the cache limit and counted the layers'
  draws, and command-line programs run with `simctl spawn` timed CoreGraphics alone. None of it is in the app.
- **Remaining**: a finger's first pass over parts never drawn still renders their glyphs once (about 85–95 ms/s at
  2000 pt/s in a Debug build); a far jump draws the screen it lands on; jumps to a line still animate SwiftUI's
  scroll position.

## A jump to a row an older page just brought in lands off it (2026-12-08, #25685)

- **What happened**: the edge navigator's pick from beyond the loaded history (`ChatView.jumpToInput`) loads the older
  pages it needs, prepends them, then went to the line with SwiftUI's animated `scrollTo(id:anchor: .center)`.
  `NewChatLayoutTests/testLongHistoryNavigatorLoadsTheReleasedInput` failed 2 runs in 10: the preview said input 32
  as the finger let go, the list glided past the rows in between and came to rest on input 30, or in another run on 34.
- **Why**: none of the rows the page brought in had been laid out. The animated scroll aims once, by the lazy stack's
  estimated heights, and the real heights of the rows it passes do not move its end: off by a message or two, above
  or below, depending on how the estimates fall.
- **Fix**: a line that only an older page brought in is put there without animation, looked for again 0.3 s later
  (the rows around it are laid out by then, so the second request lands on it), then lit up; the way `landEntry` lands
  a chat on its saved place. A line already loaded keeps the animated scroll. There is no long glide to it any more:
  it was a glide over rows the user never saw.
- **Rule**: a jump to rows that have never been laid out goes there at once and corrects after layout; an animation
  is only for a target whose way there is already measured.

## Context compaction as a divider (2026-11-04, #1064)

Claude Code writes three things: `system/compact_boundary` (`compactMetadata.trigger` `manual` / `auto`; idle compaction also `auto`), a following `isCompactSummary` user line,
and for idle compaction an `informational` "Compacted while idle…". Hub emits two notices plus original information; app drew them separately and folded post-answer notices into work.
`ChatStore.compactions` now merges to `Item.compact`; `ChatLines` places post-answer compaction below answers and no longer wraps compaction-only segments as work; `CompactDivider` draws a fine line.
Trap: everything except the answer enters work, so later notices hide in collapsed work. Unit fixtures without tools missed it; include tools.
Another trap: `ChatPin` pins the header, so expanding a last-row divider grows under composer (half visible on short screens). After opening, `ChatPin.show` scrolls the bottom within list bounds while retaining header. Apply to any final row expanding downward.

## Theme changes leave Settings row icons system blue: UIKit window `tintColor` (2026-11-04, #1188)

Outside BeautifulUI, `SettingsRow` uses system `Label`, ignoring passed colors and following tint. RootView.tint(Theme.accent) only changes SwiftUI environment;
UIKit `List` icons sometimes use window.tintColor, whose unset default is asset AccentColor (system blue `#007AFF`).
Changing theme while settings sheet stays open through `look` rebuild, or entering / leaving child pages afterwards, makes icons blue while text buttons / × retain new color.
RootView now also updates every window `tintColor` on `look` changes (`WindowTint`); default Liquid Glass already uses system blue, preserving pixels.
Reproduce with Settings home visible and `scripts/app/personactl.py set-style --color coral`, checking icon pixels for `#007AFF`. Selecting through Theme color page then Back does not always reproduce on simulator.

## iOS 27 glass-effect views reject taps outside their shape (2026-11-03, #1005)

- BeautifulUI composer (`PromptComposer` → `PromptBar`) rendered +, /, @ and model menus but menu items did not respond;
  #519 `BeautifulStyleTests/testCommandMenuTakesTaps` failed iOS 27 simulator after passing 26.
- `PromptComposer` wrapped `all` `PromptBar` in surface, which becomes `glassEffect` in glass style; menus overflow a zero-height slot above the composer.
  iOS 27 `glassEffect` (`interactive` or not) prevents child taps beyond its shape. Tried footer `zIndex` and `interactive: false` without success; removing glass worked.
- Render glass behind through `.background { Color.clear.surface(…) }`, not around overflow. Pixel comparison showed only antialiasing-level composer differences.
- General rule: overflowing menus / bubbles stay outside `glassEffect` / surface wrappers; glass is background.

## Writing `@Observable` storage in body also makes body observe it (2026-11-04, #1204)

DEBUG launches often held main at 100%: RootView body recreated `ShellView()`; `@State` initializer `ShellState(...)` runs every init
(only first retained), calling pager.slide and DEBUG `ShellTrace.shared.note(...)`. `events.append` uses generated `_modify`,
which calls `access(keyPath:)` before mutation, registering a body dependency; mutation invalidates RootView, recreating `ShellView` indefinitely
(runtime CLI ping fails, XCUITest query timeout). `sample <pid>` shows the chain.
For write-only records (trace / counts), mark storage `@ObservationIgnored`, manually `access` in computed reads and `withMutation` around writes,
so calling bodies do not observe. `@State` initializer expressions must have no side effects; they run more than once.

## A page drawn while `@Observable` tells its observers reads the old value (2026-11-09, #2189)

New Chat in a long main conversation sometimes left the conversation on screen (TestFlight 213, about one tap in five in the
simulator); #1749's "the current conversation changed but the page did not redraw" was the same. Observation tells observers in
`willSet`, before the new value is stored. SwiftUI's `ObservationCenter.invalidate` can flush at that moment
(`GraphHost.asyncTransaction` → `flushTransactions()`, seen when a button action's `withAnimation` change meets a pending update),
so the page's body ran inside the setter, read the old conversation and watched it again; the store that followed told nobody.
A page that chooses what to show from a model property set in actions: store the value first, then call `withMutation(keyPath:) {}`
(`AppModel.assistantCurrent`), so a body drawn while observers are told reads the new value. Keep `@Observable`'s own rules: an
equal value notifies no one, and what the property's `didSet` did runs whether or not it notified. Finding it: a DEBUG note in the
body that comes between the action's note and the setter's, with the old value, and `Thread.callStackSymbols` from that body.

## Gray outside sidebar card corners: overlay after mask is not masked (2026-11-04, #1247)

The pushed rounded page's dimming / tap-to-close `Color.black.opacity(0.06)` was an `.overlay` after `.mask { card }`.
Modifiers wrap in order; mask clips only preceding content, while later rectangular `.overlay` dims sidebar beyond `all` four corners.
Anything painted on a card (dim / outline) uses its own shape, `card.fill(…)` / `card.strokeBorder(…)`; touch shape may separately be `.contentShape(.rect)`.
Inspect magnified corner crops and compare outside-corner pixels with the same sidebar row (`-openAssistantSidebar YES|0.5`, light / dark), not just whole images.

## QuickLook Office files (2026-11-04, #1300)

- xlsx displays stored formula values only, never calculates. Missing cached values leave totals blank. Write calculated values when generating workbooks (`personad office`, `docs/assistant/office.md` ("Formula values")).
- QuickLook ignores docx borders only in table styles, `startOverride` numbering, and page breaks (squares). See `docs/assistant/office.md` ("How it was verified").

## Ask Persona shortcut unexpectedly quits: Release stripped reflection names (2026-11-04, #990)

- TestFlight Ask Persona with a fixed question reported unexpected app exit; Debug / simulator worked.
  Stack: AppIntents → `AskPersonaIntent.perform()` → `ask()` → `question.getter` → AppIntents `_assertionFailure`.
- Release anti-tampering set `SWIFT_REFLECTION_METADATA_LEVEL: without-names`. App Intents uses reflected property names (`_question`)
  to populate `@Parameter` from Siri / Shortcuts; absent names leave missing values, asserting on nonoptional reads. Every parameterized intent is affected
  (Ask Claude, Agent tasks, Dynamic Island allow / deny / approve). `Mirror(reflecting: self).children` labels are nil.
- Reproduce simulator with **Release** (Debug always retains names), install and run fixed-parameter shortcut through `xcrun simctl openurl … "shortcuts://run-shortcut?name=…"`;
  reports in `~/Library/Logs/DiagnosticReports/Persona-*.ips`, dSYM beside Release products, `atos -i` resolves lines.
- Keep Release reflection names (`all`). Stored property names enter binary and collide with DEBUG strings:
  renamed `-fromSeq`→`-showFromSeq`, `-openFile`→`-openFilePath`, `-openTerminal`→`-openTerminalPane`, `-openWork`→`-openAllWork`, sidebar `openMachines`→`onMachines`.
- Wrong turns: assuming missing argument (optional + `needsValueError` became "Internal error"), then blaming iOS 27 result cards
  (`ShowsSnippetView`); both reproduced under Release but neither caused it, changes reverted. First reproduce unexplained crashes in simulator Release, then symbolicate with dSYM.

## Hidden WKWebView snapshots: transparency, offsets, missing text (2026-11-04, #1295)

Formulas / diagrams (`MarkdownRenderer`, `docs/apple/ios.md` ("Math and diagrams")) render in invisible WKWebView then `takeSnapshot`. Several traps all looked like empty images:
- **View alpha enters snapshots**: `alpha = 0.01` made nearly transparent snapshots, invisible as template images. Use alpha 1, bottom window layer and offscreen frame. Web views outside any window cannot snapshot content.
- **Window attachment adds safe-area content inset**: page shifted ~80 pt, leaving only formula top within `getBoundingClientRect` crop. Set `scrollView.contentInsetAdjustmentBehavior = .never`.
- **`file://` cannot load bundled fonts**: CORS with opaque file origin blocked KaTeX woff 2; text invisible during font block (Mermaid system fonts worked). Inline fonts as data URLs in CSS (`font-src data:`). KaTeX relatively positions numerator / scripts outside their own boxes; crop the union of all descendant rectangles and avoid drawing against page top-left.
- **Offscreen Mac windows have no `requestAnimationFrame`**: waiting two frames before measuring never finishes, leaving spinners. Race frame waits against short `setTimeout`; snapshots use `afterScreenUpdates = false`.
- Version snapshot cache keys (`MarkdownRenderer.version`): bad images already in simulator caches persist unless key changes.
- **A picture in a line of `Text` stands on the baseline by its bottom** (2026-12-20, #36057): the descendant-union crop above is the page's line box, so every inline formula rode about half an em high and stretched its line; the export's fixed "0.2 of its height" offset was a guess that still left it high. Measure instead: an empty inline-block's bottom is the baseline, the `.strut` rects are the TeX box. Then the one that cost three rounds: SwiftUI ignores `UIImage.withBaselineOffset(fromBottom:)` and `withAlignmentRectInsets` in `Text(Image)`, and an `Image(size:renderer:)` drawing below its own size is cut off. What works through MarkdownUI's bare `Text(image)` is a `TextRenderer` that draws the formula's run lower (`InlineFormulaBaselines`), found by its size, with `displayPadding` for what lands under the line; only on messages that hold a formula, since any custom `TextRenderer` made a long paragraph about 2.5 times as slow to draw. A pixel test through `ImageRenderer` (an upright `H` in front of the formula against the words' `H`) caught the ignored baseline before any screenshot did.

## A place for a drawn icon inside a line of `Text` (2026-12-24, #40074)

- An icon drawn by a `TextRenderer` needs a place in the words. **EM QUAD (U+2001) lets the line break after it**, so an icon ended a line with its name on the next; FIGURE SPACE (U+2007) does not break on either side, and two are about as wide as the text is high in SF Pro and SF Rounded. New York has neither and falls back to another face, without changing the line's height (measured with CoreText on a Mac). `CTTypesetterSuggestLineBreak` answers this in a second, without a build.
- **`Text.Layout.CharacterIndex` counts what MarkdownUI drew**, which is neither the block's `renderMarkdown()` nor its `renderPlainText()`: headings lose their `#`s, `  \n` and `<br>` become one line break and eat the space after them, an inline picture is one character only once it is loaded. Counting in the Markdown drew icons in paragraphs and lists and left blanks in headings and table cells; sample every kind of block, not only the paragraph (`iconsAreDrawnInEveryKindOfBlock`).
- **The offsets start from 0 again after every line break**, though the `Text` is one; an empty line is a layout line without runs, and a line that only wraps goes on counting. An icon after a break was missing, or drawn in another word's place when the numbers happened to meet. A few lines of `swiftc` with a `TextRenderer` that prints each run's offsets, drawn by `ImageRenderer` on the Mac, show it in seconds (`DrawnPlaces`).
- Text laid out elsewhere to lie over the chat's (Select Text) needs the same places, or its lines drift from the ones on screen.
- **Characters that only make room leave with the words.** Copy was covered; a selected table (copied from the linked Markdown), the sentence sent with a looked-up word, the system's Share and Translate, a drag, and one `textSelection` were not. When words get a character nobody wrote, list every reader of what is drawn (`textSelection`, `renderPlainText()`, `UITextView.text`, `text(in:)`), not only the app's own Copy. A one-file app in the simulator that calls `_share:`, `_translate:` and `_define:` on a `UITextView` shows in a minute that all three read the selection through `text(in:)`, Look Up the words before and after it as well, and that dragging is on on the iPhone too.

## Live-view invalid token: `URLComponents.fragment` double-encodes percent (2026-11-04, #1498)

- App live view said invalid token, hub logged 401; same page after web sign-in worked.
- Token was first `addingPercentEncoding(.alphanumerics)`, then assigned to `URLComponents.fragment`.
  - Non-`percentEncoded` setters encode again: `jd_`→`jd%5F`→`jd%255F`.
  - Page decodes once, receiving `jd%5F…`.
- Mock token `mock` contained no escapable characters, missing the issue.
- Going forward:
  - Preencoded values use `percentEncodedFragment` / `percentEncodedQuery`; raw values use `fragment` / `queryItems`, never both.
  - Leave only RFC 3986 unreserved `A–Z a–z 0–9 - . _ ~`; encode + (URLSearchParams reads raw + as space).
  - Test real-shaped `jd_…` tokens, decoding exactly as the page does and comparing.

## Extension system-surface identities and test boundaries (2026-11-08, #1147)

- Use a canonical encoding for AppEntity identities shared by the app, WidgetKit and Shortcuts. JSON is reversible, but its default encoder does not promise key order; set `sortedKeys` so another process/restart reconstructs exactly the same identifier.
- Public hub health can omit `features` even with Authorization. Absence is unknown, not an old hub: read authenticated `hello` before querying a system catalog. An explicit unsupported capability must not issue that catalog request.
- A DEBUG snapshot or unit host must not read/write the developer's real system-surface App Group credentials. Mac snapshots use their private temporary directory; unit hosts disable the default store and inject an explicit test store instead.
- A new embedded watch widget changes both the provisioning target set and its expected App Group. Update the separate signing-profile tests in the same change, including `--only` selection; narrow configuration tests do not cover those call counts or arguments. Run `scripts/release/test_asc_signing_profiles.py` and `scripts/test/test_script_layout.py` before pushing signing changes, including Python 3.9 annotation guards.
- WidgetKit does not guarantee a callback when the last widget is removed. Reconcile the complete configuration list on foreground entry, timeline generation and widget background wakes; retain the previous report on enumeration failure, and clear it with an explicit empty replacement when enumeration succeeds.

## All background Intent parameters are optional (2026-11-04, #1144)

- Nonoptional parameters such as `@Parameter var interactionID: String` in background intents (Live Activity buttons, Shortcuts, Control Center) can be missing when the system launches `perform()` after upgrades, extension / app metadata mismatch or failed restoration. Reading `wrappedValue` asserts in AppIntents (`EXC_BREAKPOINT (SIGTRAP) SIGNAL 5`), crashing the app.
- Declare optional parameters (`@Parameter var interactionID: String?`), supply parameterless `init()`, check missing values in `perform()` and return safely; never request parameters or throw uncaught errors from lock-screen / background buttons.

## `@Observable` `init`: do not read observable properties before all storage is initialized (2026-11-04, #1509)

- Calculating a stored property from another just-assigned observable property, or a method reading them, can cause compile errors or runtime access to uninitialized observation state.
- Calculate values in locals, then assign storage separately. Until every stored property is initialized, never read self's observable properties or invoke dependent methods.

## Task-card sub-Agent progress: supplementary rows include running only (2026-11-04, #1609)

- Show running subtasks below main progress in secondary text.
- Titles prefer `description`, then `type`, then Subtask; only `running == true`, at most 3 joined by separators, excess "and N more".
- Main `TaskNow` computation stays independent; sub-Agents supplement, never replace main speech / steps. `Session.sameApartFromTicks` compares `subagents` for live refresh.

## Question-card outcomes: friendly 200 `already` / 410 `status` mapping (2026-11-04, #1688)

- For finished questions, `POST /api/v1/interactions/{id}/resolve` returns idempotent 200 `already: true` with original `resolution` when answered; `expired`, withdrawn or handed-back questions return 410 `code: gone` with `status`.
- Parse `already` responses and show the original answer, not incomplete. Map 410 `status` `expired` / `cancelled` / `dismissed` to Chinese explanations, never raw English errors.
- Record finished interaction ids locally; `replaceInteractions` snapshots must not restore them, preventing race-driven resurrection.



## Isolated HTML preview: rules and loadHTMLString addresses (2026-11-04, #1297)

- **Content-rule `url-filter` does not support |**: `^(about|data):` fails whole-list compilation, silently through `try?`, falling back to Cannot isolate networking. Use one `ignore-previous-rules` per protocol.
- **`loadHTMLString(_, baseURL: nil)` uses `applewebdata://…`, not about:**: about-only rules / navigation checks block the page itself. Supply `about:blank` `baseURL` and allow both protocols.
- **A page loaded at about:blank cannot run a script that builds it (2026-12-22, #38241)**: with scripts on, `fetch("data.json")`, `img.src = "shots/a.png"` and a module's relative `import` resolve against `about:blank` and never reach the computer, and `localStorage` throws (an opaque origin), so a page that builds its tables from a JSON file beside it stays empty while the top line says scripts and network are on. Inlining what the markup names (`HTMLResources`) cannot cover what a script asks for at run time. The file preview now loads the page from its own `WKURLSchemeHandler` address (`persona-page://file/<path>`), which gives it an origin and answers relative reads from the page's folder; a `data:` module script would break its own relative imports, so module scripts are not inlined. Answer a `WKURLSchemeTask` only while it is still open: after `stop` it must not be answered.
- **Switches kept on a page's model reset with it**: Refresh and reopening build a new `FileViewerModel`, so the scripts / network choice went back to off; a choice the user makes for a file belongs in a store keyed by the file (`HTMLPreviewChoices`), read when the file loads.

## Token / key fields trigger Save Password? despite oneTimeCode (2026-11-04, #1512)

- Market tokens, extension secret fields and keys triggered Save Password? on Back / sheet close. Reliable iOS 27 simulator reproduction requires
  **an adjacent populated normal field** (market address, page note), interpreted as username with hidden field as password. A sheet with only a hidden key does not prompt.
- `.textContentType(.oneTimeCode)` is insufficient in SwiftUI `SecureField` and direct UIKit `UITextField` (same UI test).
  Earlier SSH pairing worked because navigation pushed another page while the field remained; here it leaves the hierarchy.
- What works: **the field is empty when it leaves**. Design-system `SecretField` (`DesignSystem/SecretEntry.swift`) is `UITextField` on iOS and clears itself before
  `resignFirstResponder` or leaving its window, retaining the bound value and showing Entered… . SwiftUI `.onChange(of: focus)` clearing is too late when Back is tapped with keyboard open.
- All tokens, API keys and other-service secrets (not app login passwords) use `SecretField` (`SecureField` count: `scripts/test/test_apple_design_rules.py`).
  `ExtensionMarketTests.testASecretFieldIsNotAPassword` / `testManageMarkets` use `PasswordPrompt.assertNone` for system Save Password? (title `保存密码？`, "Save Password?"; button `以后`, "Later").
- #1598 replaced remaining pairing tokens, provider API keys (manual / extension), Lark bot App Secret, connector hidden login fields (Telegram api_hash / two-factor password, channel tokens),
  permission hidden fields, terminal sudo passwords and email passwords / authorization codes. Email passwords belong to servers, entered once and encrypted by hub;
  storing in Passwords creates a Persona orphan, and Chinese providers often use client-specific codes, so system saving is also disabled.
  Intentionally retained: Lark encrypted-message unlock (gateway login / vault password) is entered every unlock, not stored by hub; `.textContentType(.password)` intentionally permits Passwords autofill.
  Its single-field sheet clears on Unlock and does not resemble login (`LarkNativeEncryptionFlowTests` also assert no prompt). Mac retains `SecureField` throughout.
  `SecretFieldTests` cover two provider keys, bot, email and terminal, plus final assertNone in `PermissionInputUITests`, `ChannelSettingsTests.testBindWithAToken`, `TelegramConnectorTests`, `EngineChoiceTests.testManualPairingShowsEngineStep`.
- UIKit `SecretField` does not inherit SwiftUI `.font` / `.multilineTextAlignment` automatically: `updateUIView` sets environment alignment (right-aligned form values), fixed `Theme.Font.uiBody`;
  `identifier` parameter supplies `accessibilityIdentifier`, queried as `app.secureTextFields[<id>]`.
- Device heuristics should match, but depend on iCloud Keychain / Passwords autofill setting; disabled devices never prompt. Not reproduced on real device.
- Actively edited secure fields appear completely blank in iOS screenshots, including placeholders, before and after; not a bug.

## Mark all read returns to unread: unacknowledged WS messages (2026-11-04, #1588)

- Mark all read initially cleared the list, then every item returned unread; no `session_views` rows existed, while individual HTTP / WS marking worked.
- `sendSeen` checked only `state == .connected`, not `stalled`, and discarded both `URLSessionWebSocketTask.send` failures and HTTP `try?` errors.
  Half-open connections after hub restart / foreground return lost writes; reconnection snapshots overwrote optimistic local state.
- Sent is not delivered. Hub-mutating WS messages without receipts must use HTTP while `stalled`, or remain queued until pushed hub state proves receipt
  (here hub `seen_at`, not phone-vs-hub clocks), retry otherwise; preserve optimistic display while waiting rather than overwriting from snapshots.
  Ordinary `sendPending` already checks `connected` and `stalled`; copy that pattern for new messages.

## VNC from a sheet does nothing: root fullScreenCover swallowed (2026-11-04, #1604)

- View screen failed from machine pages inside sheets / new-shell routes, but worked from home elsewhere.
- `RootView` `fullScreenCover(item:)` cannot present while root already presents a sheet, with no error. `MacRootView` had none at all. UI tests entered from Settings tab without sheets and missed it.
- Going forward:
  - Globally available fullscreen surfaces use independent windows (iOS `UIWindow` above shell / below toast; separate Mac window), driven by one model value, not a view's presentation chain.
  - Test entry from sheet or new-shell page too.


## Changing window safe area relays out SwiftUI navigation (2026-11-04, #413)

- Shell status clearance used `rootViewController.additionalSafeAreaInsets.top`; collapsing relaid out Agents, yielding zero inset / offset for 100–200 ms and ~210 pt jumps,
  sometimes collapsing pulled-open search as scrolling. UIKit changes to SwiftUI-owned navigation, negative padding and `hidesSearchBarWhenScrolling` toggles are reset or introduce other jumps.
- Recurring transient hints must not reserve space; use non-touch `ToastWindow`. Reserve only for infrequently changing content. Inspect recordings and per-frame probes, not final positions.

## Simulator has no PiP; do not create Task per RFB message (2026-11-04, #1343)

- **PiP**: `AVPictureInPictureController.isPictureInPictureSupported()` is false on iOS 27.0 /27.1 iPhone and Duo simulators; `AVSampleBufferDisplayLayer` PiP cannot start. Fall back to full page (`AppModel.openVNC`), and `VNCTests` skip PiP when fullscreen appears. PiP recordings / acceptance require real devices.
  On unsupported devices `AVPictureInPictureController(contentSource:)` initializer actually returns nil despite Swift treating it nonoptional; first `observe` crashes `swift_dynamicCast`. Check `isPictureInPictureSupported()` before construction; DEBUG `-showPiPSource` shows only source on simulator (#1839).
- **Ordering**: initial RFB client started a `Task { try await transport.send(…) }` per pointer / key / clipboard message. Scheduling is unordered, scrambling press / release and movement / clicks, especially rapid typing. Use one `AsyncStream` outbox, drained sequentially after handshake; pre-handshake messages queue afterwards. Same for terminal keys / WS and all ordered channels.
- **Clipboard tests**: runner `UIPasteboard.general` writes while backgrounded produced empty clipboard at mock without paste prompt. Test roundtrip inside app: Copy to iPhone, then Send only to Mac clipboard, comparing mock receipt.
- **Runner reads app-copied text** (#3189): simulator asks runner to paste from Persona, blocking main-thread `UIPasteboard.general.string` and hanging until timeout. Read on background queue while main polls and taps SpringBoard Allow Paste / `允许粘贴` ("Allow Paste") (`SelectTextTests.pasted()`).

## Direct UIScrollView offset writes in geometry callbacks can suppress other geometry callbacks (2026-11-04, #1046)

`ChatPin` sets `contentOffset` in header `onGeometryChange`, correctly pinning pixels and reporting its own updated position,
but outer-row `debugLineY` geometry stays at the pre-move value until new content:
with latest work pinned, a formal streamed reply makes `probe.chat-rows` report 56 pt movement and the next entry reports reversal.
`RunningChatTests` failed, yet 120 externally captured screenshots over 60 seconds were pixel-identical in both layouts.

- Work-header probes use its own `scratch.workHeadY`, also used by pinning.
- UIKit offset compensation fails because lag direction differs by layout; `setNeedsLayout()` after offset changes does not force the missed callback.
- When reported jumps disagree, first compare `simctl io screenshot` pixels / neighboring row luminance curves, then inspect code.

## Streaming instability needs per-frame recordings and real hub event order (2026-11-04, #1046)

Screenshots miss user-reported instability and probes can report false jumps; frame decoding (`scripts/diag/stream-scroll/`) revealed real events lasting one or two frames or hundreds of milliseconds:

- **One-frame disappearance** on formalizing a reply: streaming clears immediately while background-built rows arrive next update.
  When replacing one thing with another, retain old until the update delivering new.
- **Mock order is tidier than real hub**: mock sent formal messages before clearing; real hub clears at turn end and transcript may arrive later. `&late=` reproduced it;
  read server event order before fixing.
- **Changing newest end of an inverted list moves content under the finger**: removing hundreds of streaming points while frozen, or letting streaming grow during touch, jumps rows.
  Hold during touch and preserve already-drawn content unchanged while held.
- **Lazy branch switches may retain rows**: frozen StreamingText.id("`live`") versus `ChatLiveText` with the same `live` id
  left the original store-observing `ChatLiveText` growing, never drawing frozen text (`ScrollTrace` fixed 309-character held text but rising height; `NSLog` body confirmed).
  Use one view with different values, `ChatLiveText(held:)`, not separate branch views sharing id.
- **Mac scroll phase tracks fingers only**: SwiftUI reports idle on trackpad release while inertia continues. Inspect event phase / momentumPhase yourself (`MacWheelWatch`).

## Split navigation paths cannot restore pages after tree replacement (2026-11-04)

- Sidebar `NavigationLink(value:)` does not populate bound `path` on iOS 26: when `NavigationSplitView` pushes into detail, `NavigationColumnState.ejectAll` clears `path`,
  leaving the opened page absent. `RootView` width-switching between shell and tabs cannot restore from `path`;
  reopen from separately recorded `dev.openChat`. Shared model paths also fail because the incoming split tree clears them too.
- The page such a link opens cannot push either (#12035): on the iPad's Settings sheet Appearance & Display opened, `settingsPath` stayed empty, and none of its
  rows opened anything (the iPhone's one stack was fine). A list in a split opens its pages through `path` (`splitOpen`) with buttons, as the Agents list does
  (`SettingsListLink`). Two ways of keeping the system's highlight on the open row failed: plain rows with a `tag` in a `List(selection:)` were not
  selectable in the sheet's list column (VoiceOver read them as text); links of `AnyHashable(page)` in a `List(selection: AnyHashable?)` selected natively,
  but then the split cleared every path a link or a launch switch set, so those pages opened and went at once (`testLegacySettingsPathsStillOpen` on an
  iPad). Pushed onto the path, a first page inherits the root's title mode: Settings' root asks for large titles.

## PiP sources must survive their window, be normally sized, and start on user taps (2026-11-05, #1839)

- VNC PiP failed on real-device TestFlight 161, invisible in simulator because PiP is unsupported there.
- Causes:
  - Source `AVSampleBufferDisplayLayer` was 2×2 pt; opening via fullscreen overflow attached it to key `ScreenWindow`, then closed / released that window and source.
  - Machine-page VNC waited for connection / first frame then started PiP in `Task`, outside user-tap event; failures only in system logs, appearing ineffective or fullscreen fallback.
- Going forward:
  - Normal source size (192 pt wide here), behind content in permanent main window; not `isHidden` or zero-size.
  - Prepare ahead (on fullscreen connection) and `startPictureInPicture` in the same tap event; automatic background start uses `canStartPictureInPictureAutomaticallyFromInline`.
  - Layers with `controlTimebase` must not receive DisplayImmediately samples (header explicitly discourages it); create separate timestamped samples.
  - Show failure reasons to users through a hint and copyable diagnostic page, so device issues identify the blocking stage.
  - Do not start without a frame: `isPictureInPicturePossible` becomes true at window attachment, but empty sources silently ignore start without `failedToStart` (TestFlight 161 machine entry always did this; fullscreen with frames worked). Wait for first frame, retry a few times if silent.
  - To avoid waiting for connection (#1839 follow-up, user found delayed PiP sluggish), render a SwiftUI connection card (machine name, Connecting spinner)
    via `ImageRenderer` into `CVPixelBuffer`, timestamp with host clock, feed source, then start in tap. Later Mac frames replace it. When card stops, reenqueue newest real frame,
    preventing a final card sample following real video: VNC sends only changes, so a static Mac otherwise stays on the card.

## Page replacements hand content over at the same position (2026-11-05, #1911)

First message from New Chat appeared at top, then inverted chat put it bottom, visibly jumping. Frame recordings also showed keyboard down / up (simulator),
no initial Working row so the message shifted by one row, and pending local removal one update before transcript arrival, blanking a frame.

- Pages handing over the same content use destination layout in the source: identical `UserBubbleBody` / `DayLine`, margins (`ChatView.newestGap`),
  and placement (`FirstMessagePending`). Destination reserves the row before real content (Preparing…, `ChatView.startingTurn`).
- Old removal / new insertion happen in the same update: background-built rows publish next round, so retain local until then (`ChatStore.arriving`, same streaming trap #1046).
- `onScrollGeometryChange` has no initial callback before change; for bottom alignment use `containerRelativeFrame(.vertical, alignment: .bottom)`, not unavailable initial height.
- Measure message-to-composer distance for jumps: keyboard moves both together, not instability (simulator hardware typing, soft keyboard only after send).


## Keyboard clips question cards; `scrollDisabled` propagates to inner ScrollViews (2026-11-05, #1912)

- **Symptoms**:
  - Focusing composer under Claude is asking leaves only question and half the first two options.
  - SE-size iPhone hides 30 pt of composer behind keyboard; later options cannot be reached.
- **Causes**:
  - Cards capped at half page (#926); keyboard leaves 300–400 pt, half fits only two options.
  - Chat-list minimum height includes header-overlapped region / margins. Taller cards make footer exceed page, pushing composer below keyboard.
  - Forms scroll internally capped `room * 0.55`. If card exceeds outer region, inner form takes drags and outer stays fixed, hiding last options.
  - Outer region `.scrollDisabled(true)` when fitting propagates to every inner ScrollView, disabling forms too.
- **Fix**:
  - With `KeyboardState` open, cards may use space ceded by chat list. Use current header height (Agents collapses), allowing list height 0.
  - A single form is sized so its whole card fits the region; outer region no longer scrolls, only the form.
  - Keyboard-open region always uses scrolling layout (numbers, margins, clipping unchanged), preventing oscillation after shrinking.
  - Fitting regions use `.scrollBounceBehavior(.basedOnSize)`, not `scrollDisabled`.
- **Going forward**:
  - Disable outer movement while retaining inner scroll through basedOnSize bounce, never `scrollDisabled`.
  - Taller inner ScrollViews take all drags: fit inner to outer or disable inner scrolling.
  - Inspect keyboard UI at SE size; iOS 27.1 simulator has no SE, use 27.0.
  - Do not `swipeUp` for options in small regions: fast flings overshoot and header-start swipes do not scroll. Hold, slow-drag, pause at end (`press(forDuration:thenDragTo:withVelocity:thenHoldForDuration:)`), starting inside the scrolling area.

## Question actions live outside option scrolling (2026-11-12, #4839)

- Putting the whole question form in the panel's ScrollView also puts Previous / Next / Submit below the visible options. A footer brought closer to the visible area can still be clipped by the spacing between the scrolling body and footer; subtract both the footer and that spacing from the body's cap.
- Size a single question from the actual pending-card area after its header and margins, not only from the page's 55% or the keyboard-only cap. The choices (or a multi-question review) scroll inside; the outer pending-cards view scrolls only between several cards.
- `ApprovalCard.maxHeight` is opt-in and includes its fixed footer, so the BeautifulUI panel gets the same behavior without changing the library's other approval and plan callers. `rejectsDraggedPicks` is separately opt-in, so terminal, plan and permission cards keep their original gesture handling. `ScreenReviewFooter` separates the multi-question review's actions from its scrolling rows in the same way. The regression drives the real main-chat `ask_user` card in both styles, color schemes and the largest accessibility text on a standard phone, plus default-text small-phone coverage, after a deliberate pick has enabled Submit, then checks the actual resolution.
- A multi-select drag guard cannot cover the single-select auto-send path: a 12 pt flick can still activate a Button. `DeliberateTap` marks a drag from 10 pt until 250 ms after it ends, and the option action checks that state; a short-drag regression must assert both no selection and no resolution while deliberate taps keep working.
- Negative footer padding is visual overflow even when the accessibility frame still fits. A capped `ApprovalCard` keeps the host's horizontal and top alignment but has no bottom bleed, so its measured cap contains the whole button. Its footer pills also opt into `growsWithText`: a fixed 27 pt background does not grow when the label does at accessibility XXXL. The UI regression keeps actions above the outer area's 8 pt bottom fade, and screenshot pixel checks must confirm the visible capsule, not only `isHittable` and a successful resolution.

## A lone question card past half the page (2026-11-13, #6277)

- A cap that may grow past half the page uses only values the card does not move: the page's height, the header as it
  stands open (`fixedHeader`) and what the footer holds besides the cards (`footerRest`). A DEBUG log of `PendingCards`'
  body on iPhone 17 Pro showed a burst while launching, then no evaluation for about 9 s on the still page.
- **What the footer holds besides the cards must not depend on the cards either.** The first version still froze the
  app at 100% CPU when the composer was tapped. The field taking the focus grew the composer by its second row before
  the keyboard came up. `footerRest` rose and the cap fell below the card. Measured one layout late, the card was over
  the new cap, so the area switched to scrolling and showed "1 pending". That count is in `footerRest`, so the cap fell
  again. The card then fitted itself, the count went and the cap rose: a 5 ms cycle between two states
  (cap 477.98 / 454.31, `footerRest` 129.02 / 152.69, the difference being the count and its spacing). On `main` the
  ring is open: outside the keyboard the cap is the fixed half page, and with the keyboard up the area is always laid
  out as scrolling and the count is left off a lone card. Fix: a lone question that may grow is always laid out as
  fitting (its form fits itself to `cardArea`), so `over` never comes from its late measure. Find such a ring by logging
  the cap's inputs in `body` and looking for two lines that alternate.
- Measured against the open header, the conversation keeps `cardThreadRoom` only while that header is open; once an
  Agents header settles to its slim bar (40 pt, the open one is 90 pt with one row) the conversation keeps 50 pt more.
- With a taller card the conversation overflows and the Agents header folds to its slim bar. XCUITest reports that bar's
  back button as the 8 x 13 pt chevron and not hittable: a known limit of these tests, so
  `PendingCardsTests.testLoneQuestionShowsEveryOption` checks it on screen and taps it by its coordinate. It is not a
  way around the button itself. The slim bar's back was a plain button without `.contentShape(.rect)` (`ChatView`'s
  `compactChrome`), so its touch area was little more than the chevron; fixed in #9699 (a 44 x 44 pt square like the ⋯).
- `-ui.scheme light|dark` makes the app icon follow the appearance, and SpringBoard's "You have changed the icon"
  alert covers the screenshot and takes taps: dismiss it through `com.apple.springboard` after launch.
  Or keep the icon as it is with `-showSameIcon YES` (DEBUG, #9506): no switch, no alert. Without either, the first
  launch after a Light & Dark change also left the app's main thread busy for 30 s in a UI test ("Unable to perform
  work on main run loop"), and the next test class, launched in the other look, timed out on its queries the same way.

## One scroll in a pending card, its answers outside it (2026-11-13, #6605)

- A permission, plan or terminal-dialog card put its whole form in a `ScrollView` capped at 55% of the container, under
  the cards' area capped at half the page: a long command made the card taller than the area, so the command scrolled in
  the card and the card in the area, with the answers last. #4839 had fixed the same for question cards only. Every form
  now takes the area's cap (`formCap` includes `areaCap`), and the ones with answers keep them under their one scroll area
  (`CardForm`). Check a new card kind against both caps, not only the page's 55%.
- Fit a card by giving up lines of its long part, not by scrolling: `CardBodyStack` is a `Layout` (not a VStack, which a
  scroll view offers no height to share) that offers the part marked `givesCardRoom()` what the others leave of the cap,
  and `CardFold` shows the whole lines of that (never under two). The cut comes from layout, not from measured state, so
  nothing goes back and forth; the fold only measures whether it cut anything, to show Show All.
- In the app target (default MainActor isolation) a `LayoutValueKey` must be `nonisolated`: a `Layout` reads it off its
  subviews in a nonisolated context, and the main-actor conformance fails to compile ("main actor-isolated conformance
  … cannot be used in nonisolated context"). Plain `Layout` structs compile as they are.
- Screenshots straight from `simctl` (no UI test): a relaunch of a fresh install brings back the notification question,
  and `simctl openurl persona://open?…` first asks "Open in Persona?". Take each shot from the first launch on a freshly
  erased simulator, or from a UI test that dismisses SpringBoard's alert (never by the label 允许 alone: the cards have one).

## A view that places itself over the whole screen gets no keyboard avoidance (2026-11-10, #3004)

Superseded for the + panel by #4312: it is a system sheet now, its bar a `safeAreaInset` that the system's keyboard
avoidance moves; the points on `Keyboard.dismiss()` and XCUITest's `typeText` below still hold.

- The + panel (`AttachSheet`) measures the screen in a `GeometryReader` (size plus safe-area insets, which with the keyboard
  up include it) and places the sheet with `.position` under `ignoresSafeArea(.container)`. The keyboard only shrank the
  space it was placed in, the sheet kept its full height, and the caption bar at its bottom sat under the keyboard.
- Such a view ignores the keyboard's safe area (`.ignoresSafeArea(.keyboard)`) and follows the keyboard itself:
  `keyboardWillChangeFrameNotification`'s end frame against the screen (`AttachSheetPhysics.keyboardReach`), as padding on
  what must stay above it, animated with `Theme.Motion.keyboard`. Check it on an SE-size iPhone with the keyboard up.
- Padding does not hold a `ScrollView` above the keyboard there: on iOS 27 the grid padded by the keyboard's height still
  reached the screen's bottom (its frame in XCUITest too) and drew under the glass keyboard. The panel lets it, and a
  drag of the grid puts the keyboard away; a test asserts on what must stay visible, not on the scroll view's frame.
- `.scrollDismissesKeyboard(.immediately)` on the grid scrolled it and left the caption's keyboard up (the field is
  outside the scroll view): call `Keyboard.dismiss()` on `.interacting` in `onScrollPhaseChange`, as the chat list does
  (#1823). XCUITest's keyboard element is the keys alone: the suggestion bar sits above its `minY`.
- XCUITest's `typeText` can hide the keyboard while it switches layouts (zh-Hans to English and back) and bring it back
  a moment later. A swipe right after typing then lands with the keyboard down: in the panel the pull at the grid's top
  was the sheet's, it dropped to rest and the still-focused caption brought the keyboard back. Wait until what rides
  on the keyboard is back on it before dragging, and assert the keyboard stays down and the sheet stays put.
- `swipeDown()` on an element starts at its middle. With the keyboard up on an SE at the largest text sizes, the grid's
  middle was under the caption, so the swipe moved the text cursor and the keyboard stayed. Drag from a point in the
  part that shows, between the header and the caption.

## Row `confirmationDialog` lacks Cancel (2026-11-05, #1830)

- Enabling an extension for a computer used `confirmationDialog`; iPhone showed only Enable, no `role: .cancel` button, with a field-name title lacking computer identity.
- iOS 27.1 simulator presents a row-attached popover, which omits cancel (outside tap cancels), not obvious to users.
- Binary confirmations use `alert` with Cancel / Enable and object name ("Enable this computer?"). Save name separately in `@State` and do not clear on dismissal or disappearing title becomes empty.
- Reserve `confirmationDialog` for choosing among several options; explicit-cancel confirmations use `alert`. Assert and tap Cancel in UI tests.

## Two questions at once, and a scene change is not leaving the page (2026-11-14, #6113)

- A remote copy and a serial upload can both meet a taken name at once. With one stored `conflict` holding its continuation, the second question replaced the first, whose continuation never resumed: the copy hung, and a stranded upload also blocked the serial queue. Keep a queue with one continuation per question, keyed by the question's id and removed before it is resumed (answered once); a row's Cancel answers only its own transfer's question, leaving the page answers all of them.
- UIKit presents one modal at a time. When a question was answered without its alert's buttons, SwiftUI began closing the alert about 0.3 s later and took another 0.5 s (iOS 27 simulator); an alert for the next question asked for in that window was dropped and SwiftUI wrote `false` to its `isPresented` binding (a setter that turned that into Cancel silently cancelled the second transfer), or it was shown late and then never closed when its binding turned false. An alert's own button runs after UIKit has closed it, and the alert is modal, so: the setter answers nothing, answers come from the buttons (or Cancel on leaving the page), a following question waits `Theme.Motion.alertHandoff`, and when SwiftUI writes `false` while the question is still waiting (its alert was dropped behind another alert, sheet or picker) the alert asks again. Keep the title's name in its own state so it does not go blank on the way out.
- `scenePhase` leaving `.active` (Control Center, a call, the app switcher) is not a page departure: pause polling only (`onTabVisibility(sceneAware: true)`), and keep the full stop on the tab-only `onTabVisibility`. A full stop there cancelled downloads and removed the file an open Save to Files (`.fileMover`) was about to move. `FilesPaneLifecycleTests` drives `scenePhase` through the environment on a hosted window and checks the presented `UIDocumentPickerViewController` / `UIAlertController`.

## Time-sensitive pushes treated as ordinary: missing entitlement (2026-11-04, #1572)

- Needs-you pushes always carried `interruption-level: time-sensitive` and NSE set `interruptionLevel`, yet Focus suppressed banners (also synced to watch).
- Missing `com.apple.developer.usernotifications.time-sensitive` silently downgraded to `active` without log / API errors; `requestAuthorization`'s `.timeSensitive` is deprecated and ineffective.
- Add entitlement, enable `USERNOTIFICATIONS_TIMESENSITIVE` on App ID and regenerate profiles (`scripts/release/asc_signing.py`); `scripts/release/entitlements.py check` guards it. Simulator cannot distinguish; verify real-device Focus.

## Performance tests create hitches; compensation animation can finish across one stalled frame (2026-11-05, #1123)

- Initial expand / collapse measurements showed 15–20 late frames per tap, even without redraw: UI tests polled `probe.unfold` every 0.1 s, each accessibility query occupying app main.
  Tap, wait quietly, then read once; disable 10Hz `probe.chat-rows` too. First measure idle baseline (0/96 late frames) to establish trust.
- Time-based `exp(-dt/τ)` animation across 80–100 ms layout stalls traverses most distance in one frame, still jumping; cap dt to 1/60 s.
- State borrowed by the prior action: latest work rises toward header, then expanding nested thinking consumes remaining rise and moves tapped row 46 pt;
  BeautifulUI tool pills replaced indefinite work pin with 1.5 s hold, then follow-to-latest moved pills 119–381 pt.
  A nested tap fixes outer position / state from then on (`ChatPin.hold` repins current position; `changeWork` leaves run follow state unchanged).

## Move pure logic to SPM so tests can run without the app (2026-11-05, #2095)

- Pure notebook / path tests still built the whole app and launched simulator:~140 s first worktree build,~45 s after one file, plus parallel-agent queues.
- Move Foundation-only types / tests to `apple/Packages/PersonaKit`: `swift test`~10 s cold,~2 s after edits. During migration:
  - App-used types / members must be `public`, `public private(set)`, with `public init` for structs. Package `@testable import` tests can all pass while app fails; build all three apps per batch.
  - Split files mixing pure and app assertions (views, `FilePaths`); pure tests move, app tests stay `PersonaTests` with `import PersonaKit`.
  - Package defaults `nonisolated`, app MainActor; existing `nonisolated` value types move unchanged.
  - Before moving `apple/Shared` files (batch 2 `Links`), check watch / widgets / notification extensions (`grep -rn '\bLinks\b' Shared PersonaWatch PersonaWidgets LiveActivity`); they do not depend on the package and would fail.
  - Name grep for imports also finds comment-only mentions; import only actual code users (8 unnecessary batch 2 imports were removed).
  - Check for shared helpers before moving a test file (#49263). Twelve other files called `waitForRefreshTest` from
    `CoalescedRefreshTests`. Keep a helper in `PersonaTests` rather than exposing test code in the library.
  - A shared leaf can have two kinds of membership (#48778): a directory glob in apps and share extensions, but an explicit file list in each widget. Replace both with product dependencies. Mirror the offline host graph and the lean build warning, and leave device-only adapters out of the headless package.
  - When moving a date parser, check malformed inputs too (#49264). Even a non-lenient `Date.ParseStrategy` can accept the time prefix of `7:30pm`. The field editor keeps `DateFormatter` semantics and locks the zone change and conversion together so concurrent callers cannot mix zones.
  - Moving every pure test out of the host can leave no reason to link the package directly to `PersonaTests` (#49348). Check actual imports. A package that only the iOS and Vision apps use still builds in lean mode, so it does not belong in the watch/share warning.
  - Extract pure functions from views (`StreamChunks`, `ZoomMath`) with preceding `///` documentation and exclusive private helpers (`ConversationTitle`'s `Character.isASCIIDigit`). Keep moved helpers internal, not `public`; app never exposed them.
  - For one or two pure methods in a type (`AgentSync` `heldUntil` / `workingGap`), extract a pure `enum` (`AgentSyncPacing`), delegate original methods, leaving app callers unchanged. Move view `static` helpers to their value type (`ConnectorSignInSteps.cannotDrawNote`→`ConnectorPrompt.cannotDrawNote`).
  - Inspect app `JSON.decoder` first: it only adds date strategy, so dateless package types decode identically with `JSONDecoder()`.
  - `swift test` writes package .build; root `.gitignore` must cover `/apple/Packages/*/.build/`. Initial `git add -A` staged 1500+ artifacts with local paths; discovered after pushing, branch deleted. Check `git diff --stat` file count before committing.

## Captured callback keys become invalid after object rename (2026-11-05, #2379)

- Hub paired through SSH tunnel later lost connection without Last failure detail.
- `onPhase` captured dial-time id `pairing`; `adopt` moved the tunnel under hub id, so `tunnels[id]` no longer matched and discarded all state.
- Find current key by object identity (`SSHTunnels.key(of:in:)`), not captured key. When removing a hub group, collect members **before** registry mutation; afterwards ids are gone (`AppModel.tunnelIDs(removing:from:)`).

## HTML subframes can borrow the parent bridge; main-frame checks are insufficient (2026-11-05, #2025)

- Real WKWebView rejected direct subframe messages via `isMainFrame`, but same-origin `srcdoc` borrowed parent bridge and appeared main-frame; instance nonce cannot distinguish. CSP `frame-src 'none'` did not prevent execution in this case.
- Cards need no subframes; navigation delegates reject all `about:` / `data:` subframes. Keep real borrowed-parent-bridge regression requests, not only forged handler arguments. Nine normal WebKit security tests passed; infinite loops / host recovery require separate validation.
- On content-process exit, revoke bridge, load ticket and scripts, show native fallback; retrying identical HTML creates a new instance, not blocked by `loaded == html`. Calling public delegate verifies recovery logic, not actual OS termination.

## Navigation-`path` changes during Back leave a blank page (2026-11-05, #1941)

TestFlight shell Agents occasionally showed only system navigation and blank / black content. `AgentsPushPopRaceTests` reproduced
by runtime CLI `navigate … keep` opening chat through `model.openChat` during Back (like notifications),~2/300 attempts
(BeautifulUI, full edge swipe, near finger release). SwiftUI `path` was empty (shell header root-only),
but UIKit still had a page with only Agents Back and empty content.

- Changing `NavigationPath` while `transitionCoordinator` remains active (push / pop animation or gesture) is accepted by SwiftUI but not reflected in UIKit, permanently diverging.
- External opening (notification, Siri, launch) waits for `StackStillWatcher.whenStill` (`ChatsView.takeOpenChat`).
  Already-idle stacks push immediately; ordinary startup / list notification timing stays unchanged.
- Manual taps cannot reliably hit it: UI tests connect directly to app runtime CLI and send at specified milliseconds, sweep tens-of-milliseconds bins
  with repeated rounds. Detect blanks by system `BackButton`, not absent list elements (once they remained in accessibility).

## `List` structure changes reconstruct every row's modifier chain (2026-11-05, #343)

- Idle Agents pushes caused 16–30 ms main frames (simulator, 140 Agents). Rows already `Equatable` and observing `AgentsFeed.Row`,
  but space reorder (~half real pushes) reevaluated list and rebuilt `NavigationLink`, `swipeActions`, `contextMenu`
  and captured full `Session` per row, costing one-fifth of each push.
- Wrap rows in key-only `Equatable` `KeyedRow` / `SlotRowKey`, including row parameters and list state (search, compact, style, groups, machine name),
  excluding pushed last-text / time read by row-owned observations. Missing nonobserved `@State` / `Binding` / `Lookup` values leaves stale rows.
- Do not additionally apply `.equatable()`: `EquatableView` blocks row traits (`listRowSeparator`, `listRowBackground`, compact `listRowInsets`)
  from reaching `List`, adding pill separators / shrinking compact rows (screenshots caught it despite passing tests). Custom `==` already gives SwiftUI comparison.
- Do not evaluate computed properties twice in one body: filter `counts(base)` recalculated `base`; `TopBar` `@ViewBuilder` arguments are constructed even when hidden.
- Generic `@Observable` `StoredValueBox<Value>` property reads instantiate runtime key paths (`swift_getKeyPath`); expensive inside every element closure. Read into locals first.
- Use Time Profiler to locate costs (`docs/operations/testing.md` ("Agents structural pushes")); body counts alone suggested expensive body, actually only one-fifth.


## Internationalization (#2457)

### `String(localized:)` cannot switch language at runtime
- Changing `AppleLanguages` and replacing `Bundle.main` with a `localizedString(forKey:…)`-overriding subclass changed SwiftUI `Text` but not `String(localized:)`, leaving mixed Chinese / English.
- Foundation fixes language at process startup; Swift `String(localized:)` bypasses `Bundle.localizedString(forKey:)` (measured macOS 27). `String(localized:locale:)` `locale` controls formatting, not language lookup; only `LocalizedStringResource.locale` chooses language.
- Save `AppleLanguages` for next launch and explain in Settings (Mac offers Reopen now). Long-lived widget extensions use `interfaceText(_:)` (`LocalizedStringResource` + App Group language) and `.environment(\.locale, …)`. See `docs/apple/ios.md` ("Interface language").

### English development region makes missing zh-Hans plurals fall back to English
- After `CFBundleDevelopmentRegion`=`en` for unsupported-language fallback, Chinese `7 分钟` ("7 minutes") became 7 min only for plurals.
- Missing zh-Hans keys fall back to `en` stringsdict and English plural forms.
- Every translated catalog key includes its zh-Hans source value; `scripts/i18n/apple_l10n.py check` verifies.

### Interpolated localized integers include grouping separators
- `String(localized: "一条最多 \(n) 字")` ("At most n characters per entry") shows 3,500 instead of old concatenated 3500; ports / ids become 8,080 too.
- Localized integers use `locale` formatting, as `Text("\(n)")` always has.
- Counts retain it; ports, ids and years use `\(String(port))`.

### `Localizable.xcstrings` rebase conflicts require key-based merging
- Both sides adding entries can line-merge into invalid JSON (`The data couldn't be read because it isn't in the correct format`), breaking all targets.
- Extract `git show ORIG_HEAD:<catalog> > ours`, `git show origin/main:<catalog> > theirs`; run `python3 scripts/i18n/apple_l10n.py merge ours theirs apple/Shared/Localization/Localizable.xcstrings` (merge keys, prefer complete `en` / ja on duplicates), then `check`.
- **`merge` brings back keys deleted on `main`, and rewrites the whole file** (2026-11-06, #5451): it keeps every key of both sides, so an entry removed
  on `main` (6 of them in one merge, for example "No Claude running") comes back as if the branch had added it. Its output also changes the
  format and order (+78k / −77k lines against `main` for 40 new keys). Use its merged entries, but write the file back in `main`'s key order and format
  (`json.dumps(d, ensure_ascii=False, indent=2) + "\n"`), add only the keys the branch added, and drop keys that were in the merge base but `main`
  no longer has. `git diff origin/main --stat` should then show only `+` lines for your keys. Git's own text merge of two branches that added the
  same key leaves a duplicate JSON key, which `check` rejects: keep one copy.

### `Localizable.xcstrings` no longer round-trips: insert entries as text (2026-11-12, #4741)
- `main`'s catalog mixes two formats: most entries as `json.dumps(indent=2)` writes them (`"key": {`), some as Xcode writes them
  (`"key" : {`). Loading it and writing it back with `json.dumps(d, ensure_ascii=False, indent=2) + "\n"`, with no key added, makes
  a diff of about 3,200 lines in other people's entries. The merge and sync entries in this section still say to write the file that
  way: don't.
- Never rewrite the file whole. Insert each new entry as text, in the format of the entries around it, before the first key that sorts
  after it; then `apple_l10n.py check`, and `git diff origin/main --stat` must show only `+` lines. Check the round trip first
  (`json.dumps(json.load(f), …) == f.read()`) before trusting any script that writes the catalog.

### Two PRs that add the same catalog key both pass, then break master (#5811)
- #5743 and #5757 each added `"Run"` to `Localizable.xcstrings`. Each passed `apple_l10n.py check` against its own base, and git merged them
  without a conflict, because the two entries sat at different places in the file. Master then had a duplicate JSON key: `check` failed,
  and Xcode rejects such a catalog.
- `apple_l10n.py check` rejects the duplicate key (CI "Apple catalogs and localization source"): run it after every merge of `main`.

### An interpolated String looks up a `%@` key the catalog doesn't have (#5544)
- `String(localized: "Exit code \(code)")` with `code` a `String` (or a regex match's `Substring`) asks for `"Exit code %@"`. The catalog had
  `"Exit code %lld"`, so the lookup missed and every language, Chinese too, showed the English key. The specifier comes from each
  interpolated value's type (String → `%@`, Int → `%lld`, Double → `%lf`), and only the compiler knows the types: `check` matches keys by shape and
  cannot see this. Convert to the type the catalog expects, or add the key with that specifier.
- `apple_l10n.py strict <DerivedData>` (after a `SWIFT_EMIT_LOC_STRINGS=YES` build) lists every extracted key that differs from a catalog key only
  in its specifiers, for the app targets, BeautifulUI and PersonaKit. An incremental build keeps the unchanged files' `.stringsdata` in
  `Intermediates.noindex`, so the sweep still sees them. What can mislead is stale files left from deleted or renamed sources: build clean, or
  delete DerivedData, for an exact sweep.

### BeautifulUI's keys in the app catalog (#5574)
- The library's text is looked up in the app's `Localizable.xcstrings`, so its keys are plain English shared with the app. `"Keep"` (zh 保留,
  ja 残す) is the Managers page's button (#5451), and SelectionActions uses the same key. If SelectionActions is adopted where Keep means something
  else in Chinese or Japanese, it needs its own contextual key in the library.
- `"%lld %@ applied"` / `"Apply %lld %@"` (DiffTable) interpolate the English `"edit"` / `"edits"` as a `String`. The translations can't drop that
  `%@`: `check` requires the same placeholders in every language, so zh-Hans reads 已应用 3 edits. If DiffTable is adopted, the noun has to become
  part of a pluralized key in the library.

### Passing isolated methods as function values crashes Xcode 26.6 IRGen (#4157)
- `Binding(get:set:)` with `set: pick` (MainActor instance method) reliably crashes PersonaMac `LanguageSettingsView.swift` IRGen `report_at_maximum_capacity`; demangled SIL is `reabstraction thunk helper from ... (AppLanguage, Actor?) -> () to ... (AppLanguage) -> ()`. Clean DerivedData rebuild still fails; same code builds iOS.
- Swift 6.3 / Xcode 26.6 overflows generating a reabstraction thunk for isolated method values with implicit actor parameters, a compiler bug rather than source error. No normal `error:` line; inspect `While emitting IR SIL function` and stack dump.
- Wrap in ordinary closure `set: { pick($0) }`. Other `flatMap(Type.init(rawValue:))` calls are unaffected; changing flatMap did not help. Leave an English comment naming compiler / issue so nobody "simplifies" it back.

### `apple_l10n.py sync` from the command line also changes other people's strings (#3508)

- **Symptom**: after a `SWIFT_EMIT_LOC_STRINGS=YES` build, `apple_l10n.py sync` added this change's 82 keys, but also keys from other code that never
  made it into the catalog (a `"/"`), and rewrote 58 existing entries (merged comments, states): the diff was mostly other people's.
- **Approach**: use sync only to see which keys are new. For the commit, put the catalog back and insert only your own entries with a script
  (English key, explicit en / zh-Hans / ja), each before the first key that sorts after it, without re-sorting the file (`main`'s is
  nearly but not strictly sorted: `dict(sorted(...))` moves other people's entries), and write it back with
  `json.dumps(d, ensure_ascii=False, indent=2) + "\n"` (the format `apple_english_keys.py` wrote; check that `main`'s file round-trips
  unchanged first, and that `git diff` shows only `+` lines). Then `apple_l10n.py check`. A conflict in the catalog resolves the same way:
  take `main`'s file, insert your entries.
- **Rebased across the English-key migration (#5430)**: a branch written with Chinese keys does not need its keys hand-translated. Run
  `scripts/i18n/apple_english_keys.py <scratch worktree>` as it is on `main` against a scratch worktree of the branch's old tip (it still has the Chinese-source catalog),
  import it to get `migrate()`'s mapping, then take the migrated new files, the mapped entries, and the same key changes in the files you only
  touched. Keys it suffixes (`Mute [Voice Bar 7db2e1]`) collide with an existing English key that means something else in Chinese: keep the suffix.
  `apple_comments.py check` also fails on Chinese UI words in comments: write the English label (`Never Mind`), keep 「…」 for doc headings or text matched word for word.

## Context-block bodies always use `ContextText.inBlock` (2026-11-06, #3831)

- `ContextRef.xml` previously removed literal `</persona-context>` / `</persona-context>` tags once. Nested `</persona-</persona-context>context>` leaves a closing tag after deletion, ending the block early; third-party Inbox text handed to AI becomes apparent user speech. Case variants and whitespace `</persona-context >` are also accepted by hub / web readers and bypass single literal removal.
- `ContextRef.xml` and `TodosLogic.formatTodoContext` now use `Shared/ContextText.swift`: remove once, then replace remaining < with `&lt;`, two linear passes matching hub `prompts.ContextBody`, web `contextBody` and Android `contextBody`. All new block writers follow this. Regress by counting `ContextText.closingTag` across the whole message: only the block's own closing tag remains.

## The Agents page's top on a phone is our own component, `AgentsHeader`, not the system search drawer (#2478, 2026-11-06)

- Before, five things each moved part of the top on their own timing: the system `navigationBarDrawer`, the contentOffset fix-up that started it folded (`SearchCloseWatcher`), the blank prompt line that made room for the shell's bar (`ShellNavigationClearance`), the bar's own fade, and the animated results ↔ list swap. On closing, four changed in the same update: the list overshot ~140 pt, sprang back 138 pt in one frame, and the field stopped half folded (#314, #413, #740, #1051, #2189 were all this layer). Now the navigation bar never changes height, and what moves is computed from "searching or not" and "how far the list scrolled past its top". `AgentsTopMotionTests` checks it frame by frame (the app's `-showSearchTrace`): no turn-backs, no single-frame jumps, the bar and the field never drawn over each other. The wide split and the Mac keep the system search.
- To look like the drawer, take `UISearchBar().searchTextField` out and place it alone (its magnifier and placeholder colors are the bar's). A whole `UISearchBar` placed alone puts the field back on every layout (8 pt from the edge, centered in 64 pt) and draws glass with a border; a plain `UISearchTextField` has a thinner magnifier and a lighter placeholder. At rest the drawer's field is a flat tertiary-fill capsule (no border, radius 22), glass while searching; the ✕ is the system `.close` item in a `UINavigationBar` of our own (a hand-drawn glass button's cross is thinner).
- A List does not animate a row's height: removing a view in the row, or `frame(height:)` down to 0, relays out the list at once (at 0 not even that), and the rows below jump. Slide the list as a picture (`offset`, no relayout) and switch layouts at the moment both look the same (the animation's end or start), adding the offset in the same frame (`ListShift`, `setCompact`).
- The first keyboard of a launch stalls the main thread ~0.4 s: an animation started before it skips over that stretch. Start moving on `keyboardWillShow`.
- A list's own `.safeAreaBar(edge: .top)` whose content is fully clear (`Color.clear`) gets no scroll-edge blur; the page color at 1% opacity does, with no pixel changed. It must be on the `List` itself (a few modifiers in between, such as a background, and it is gone). The drawer's bar used the hard edge (`.scrollEdgeEffectStyle(.hard, for: .top)`): set it explicitly, and show it only while rows are really under the bar (not while the folded field's 54 pt scroll up, `scrollEdgeEffectHidden`).
- `insetGrouped` cells have a 26 pt `cornerConfiguration` and clip: whatever the first row draws to the cell's edge (the field's rounded corners) is cut. For a row without a background turn the cell's `clipsToBounds` off (the list turns it on again when it configures the cell: watch it with KVO, restore on leaving). `.unclippedListRow()` does this for any SwiftUI row: the Knowledge kind bar's first pills each lost a corner to it, the top-left of the first row's and the bottom-left of the last row's (#7735; `KnowledgeKindBarCornersUITests` compares each row's first pill's left end with its right end).
- Faded out, the shell's top bar was still in the accessibility tree over the risen field (☰ found and tappable): it leaves the tree once the list takes its searching layout. And the list at rest with the field folded sits a band down from its top: `ReaderAnchor` must count that as the top, or a change at launch keeps a row and throws the list ~350 pt down.
- Measuring: resting states pixel by pixel against master (screenshots of each state, diffed); motion from the app writing each block's place every frame (`SearchTrace`, a CADisplayLink reading presentation layers). The simulator's home indicator strip differs from one screenshot to the next (~6400 px): leave it out.
- The shell's chrome grows with the text (`shellScaled`, the top bar up to XXXL: 50 → 60 pt tall), the navigation bar, the shell's room and the field's band do not. A timing worked out at the standard size (the bar gone by 0.35 of the field's way) let the field into the bar's rows at XXXL while the bar was still ~8 % there (#4928): derive such timings from where things are drawn, and run motion tests at a larger size too. A 60 Hz trace can step over a crossing that lasts one frame; check the geometry, not only the frames.
- A `withAnimation { } completion:` can run before anything has moved. Opening the search from `keyboardWillShow` during the first keyboard of a launch, the change reached the list's `ListShift` (and the field) only in an update after the ~0.4 s stall. The transaction had nothing animating when it committed, so the completion ran at once (80 ms after the start, the slide still 270 ms away) and switched the list's layout early: a 54 pt jump in one frame, in about half the historical tab-navigation runs (#5999; the shell did not fail in any run). Do what has to wait for a move when the animated value itself arrives (`ListShift.arrived`), and guard against a stale arrival (`AgentsHeader.rising`).
- On a busy main thread, sibling `Animatable` modifiers can miss the same Boolean's animation: the list came down while the floating field stayed in the bar's row, or the reinserted shell bar stayed transparent forever (#10166). The field and list keep their native animations; `Rise` publishes its actual progress, and the bar uses the later of its own and that published progress, so neither a missed animation nor a queued update can fade it back while the field is still in its row. `resting` makes the bar fully visible when the close leaves the floating state. A tab return while a close is in flight leaves a pending refold that runs when `floating` clears, rather than consuming the one-shot fold. The UI test keeps the raw trace on failure and verifies the page round trip; a folded field's marker can still exist in the trace because the marker does not know the list clips it.

## On an iPad the chat's sideways scroll views are inset by the sidebar (2026-11-06, #5737)

- A wide table in the iPad's chat column: bounds 788 pt, content 751 pt, `adjustedContentInset.left` 372 pt (the sidebar's width; the scroll view runs on under it). "Wider than its bounds" said it did not scroll, so a drag to the left on it quoted the reply; on an iPhone (no inset) the same check was right. Compare against what shows: `bounds.width − insets`.
- SwiftUI's `ScrollGeometry` there: `containerSize` 416 (insets left out), `contentOffset.x` from −372 to −37. `contentOffset.x + containerSize.width` never reaches the content's width, so the table's "more to the right" fade never went away at the end. `visibleRect.maxX` does (−37…751).
- XCUITest frames of a flipped chat list differ between an iPhone and an iPad, and between rows: mirror a frame against a text drawn just above it in the same block, not against the first and last messages.

## Terminal state and verification for image paging (the previous tracker's #5678)

The old page-style `TabView` once settled 3.6667 pt off a whole page after fast swiping, with neighboring-image strips visible in screenshots; this only proves the offset existed, and does not justify concluding that every phone run was triggered by the same decoding or cancellation event. `ImagePager.swift` lets UIKit keep the paging container and each page's identity, while SwiftUI only delivers images to existing pages; it aligns whole pages at the terminal state, deceleration and animation end, rather than patching the offset with a timer.

Cancellation tests must let the real `UIScrollView.panGestureRecognizer` pass through `.began` and `.changed` first, then have UIKit's `isEnabled = false` trigger `.cancelled`; do not hand-write state or call terminal-state methods directly. The callback entry saves the original state first and then runs the DEBUG hook; otherwise, when the hook changes state inside the changed callback, the cancellation teardown runs early and produces a false positive. The test requires the real cancellation callback, teardown request and whole-page result to happen strictly in that order.

The decoding test releases the decoder on real changed/panning events, records that decoding finished and the UIKit page updated while the gesture was still `changed / isDragging=true`, and only then observes the whole-page terminal state. A fixed delay by itself cannot prove timing.

DEBUG code may live in `Persona.debug.dylib`; the 40 KiB `Persona` is only the launch shell. The positive control for a binary check must look at the actually loaded Debug image; Release checks not only the main executable but every Mach-O packaged. A new `showViewer…` launch argument must be registered with the release string check.

The gate for drag-down dismissal must not use `isTracking` to mean "drag has started": tracking begins on finger-down, when the direction is not yet determined. Judge with `isDragging` and `isDecelerating`; the outer paging pan rejects primarily downward starts so it does not steal drag-down dismissal.


## Opening and closing tool rows in the running turn (2026-11-10, #3005)

- **Read the recording by what was pressed**: a tapped row's title dims for a frame or two. In the user's 21 s recording every row that "closed by itself"
  had a dimmed title just before: the user closed it. What made it look like a reset was the list moving: the rows were pushed off the screen.
- **A fold that keeps its space while it fades leaves a blank and a ghost**: `toggleInPlace` changed the height at once (the flipped lazy list cannot
  animate a height without sliding everything above it), so opening revealed the content with a mask growing down over space already taken (a blank
  band), and closing faded the content out for 0.2 s with its space held, then dropped it (a fading copy, then the rows under it jumping up). Close at
  once; open with a plain fade over the whole space. The height is the layout's, so whatever animates must cover all of it from the first frame.
- **A short pin hold is not a follow decision**: the pin's hold for a tapped row ends as soon as the row is back in place. Following was still on, so the
  next push (`contentArrived`) scrolled to the newest end. Any toggle in the chat goes through `ChatFollow.toggledRow` (anchored, kept pin hold), runs of
  chips and work lines opened while anchored included.
- **A tap in a scroll view has a scroll phase**: SwiftUI reports a tap on a row as `tracking` → `idle`. Read as "the user's scrolling ended",
  it ran `released()`, which ends any anchor and decides by "within 100 pt of the newest": every tap on a row near the bottom switched the chat
  back to following. Only `interacting` / `decelerating` → `idle` is a scroll; `tracking` → `idle` is `tapped()`, which decides nothing. And the
  row's action runs while the finger is still down (`touching`), so a rule that waits for no finger never applies to a tapped row.
- **The list's bottom edge is part of "holding still"**: the pin corrects by the content alone, but the upside-down list is drawn from its bottom edge,
  so when the footer under it changes (the queue strip leaving as its message is taken, the plan pill coming back as a work line folds) everything
  moves by that much. Watch where that edge is on screen (`onGeometryChange` of the list's global frame, its `maxY`) and put the held row back
  (`ChatPin.resized`), except for the keyboard. Not the scroll geometry's container height: its top edge moving (the chrome) moves nothing on the
  list, and corrected by the height the pin moved a work line's header 40 pt by itself.
- **UIKit's animated scroll and SwiftUI share the offset**: `setContentOffset(_:animated:)` started from where SwiftUI had moved the offset in the
  same pass (about the height just folded) and ran its whole way from there: a header folded at the newest end went 209 → 619 → 1013 → 591 pt.
  The pin's glide sets the offset itself every display frame (`CADisplayLink`) and puts back any other move at once (KVO on `contentOffset`).
- **What moves the list's edge mid-glide moves the glide too**: a fold is reported a pass before the footer settles, so the glide started from where
  the header was over the old edge; the plan pill came in, the edge went 40 pt up, and the header showed 40 pt up for a frame before it glided down.
  `resized` shifts the glide's way by as much as it shifts the hold.
- **SwiftUI's global frame can stay stale after the pin moves the list**: the pin sets the offset inside the header's geometry callback. Opening
  a work line just above the newest end, the screen showed the header still (UIKit's layers, the simulator's screenshot) while its
  `frame(in: .global)` said 40 pt up, for as long as it stayed open: a later part of that move never reached SwiftUI's geometry. Measure what
  the screen shows from the layers: `DrawnProbe` in the header's background, read from the presentation layers on the display link
  (`UnfoldTrace.Result.drawn`). Read from the views during the pass, it caught the new offset with the old layout, a state never drawn.
- **A moved offset can be set back without a geometry report**: as a step came in under a held row, the pin moved the list by the step's height, and
  now and then the list was back at the old offset before the next frame, the row 56 pt up, while the row's `onGeometryChange` still said it was
  in place, so nothing asked the pin again. A kept hold now watches the offset itself (KVO on `contentOffset`, as the glide does) and puts it back
  in the same pass. Only kept holds: those always end when the user or the app moves the list (↓, sending, a jump), a moment's hold does not.
- **A delayed "back to following" is a jump too**: folding a work line anchored a moment before went back to following 1.5 s later and scrolled
  to the newest end, 61 pt short of it, after the fold itself had held still. A fold stays anchored unless it took the list to the newest end.
- **XCUITest scrolls an element into view before tapping it**: the "middle" tap of `UnfoldTests` dragged the header just off the screen, so the tap
  scrolled it back first and ran 61 pt from the newest end, following. To test a row in the middle, tap a coordinate on one already there.
- **Test it with a mock that pushes one step at a time** (`MOCK_TOOL_TURN=1`, `/mock/tool_turn?step=…`, `ToolFoldTests`): a step, the answer and the
  next turn each as its own push, and `UnfoldTrace`'s per-frame `heights` to tell "gone in this frame" from "gone after a fade".

## A live card inside an `Equatable` work step (2026-11-07, #3436)

- **`WorkStepView` compares only its item and `first`**: a value handed down from the chat (a workflow run's progress) never reaches a step that is already drawn, because the hub's pushes do not change the item. A card that changes on its own reads its data itself, by a key in the item: `WorkflowCallCard` reads `AppModel.workflow(_:call:)`, one observable cell per (session, Workflow call) set only when that run changes, so a push about another run or the rest of the session draws nothing.
- **A decision `ChatLines` makes from outside the items belongs in `LinesKey`**: `foldsIntoRun` / `showsFolded` now depend on which runs the hub lists; the lines are memoized by the store's version, so without `workflowCalls` in the key a run that appeared (or went) left the call folded into the chips (or out of the fold) until something else changed.
- **`fold_work` hides the step a card hangs on** (as on the web, `docs/lessons/web.md`): a chat opened while a run goes on has the launching turn as one fold item. Fetch the fold whose `[ts, until]` holds the run's `started_at` (`WorkflowRun.foldsHoldingCalls`). A fetch can fail (the hub redeployed, the phone offline, not connected yet: `AppModel.unfold` then returns without throwing), so judge by whether the fold left the items, and ask again after a wait that doubles from 5 s to a minute (`WorkflowCallCard.fetchFolds`). Marking it "asked" before the fetch and swallowing the error left the card buried for the whole visit.
- **A second-by-second clock per row is not free on the Mac**: `Text(timerInterval:)` needs no body, but 60 of them (a run's listed agents, all running) kept the idle Mac chat at 7.8% CPU (Debug build, `ps` over 20 s) against 0.5% without. One clock for the run, the rows to the minute (`TimelineView(.periodic(by: 60))`, all rows on one shared anchor so they turn in one update, not 60 wake-ups a minute). Measured again over 90 s (30–120 s after launch, so at least one minute tick; process CPU time from `ps -o cputime`; Debug, Mac locked): a plain chat 0.25–0.30%, the run's card with 16 running rows 0.84%, with 61 running rows 0.82%. So many agents add nothing; what remains over a plain chat (about 6 ms a second, `sample`: SwiftUI layout in `NSHostingView.layout`) is the run's one second clock. FrameStats could not run: display links do not fire while the Mac is locked (`docs/archive/apple/mac.md`). Measure an idle card with many live rows, against the same card with few, before giving each row its own clock.
- **A UI test that drags the chat to bring a card into view**: a plain `press(forDuration:thenDragTo:)` flings the flipped list well past it. Drag slowly and hold at the end (`withVelocity: .slow, thenHoldForDuration:`), check the target's frame between drags, and assert it is hittable before tapping it; "a row is gone" alone is no proof that a block folded (the lazy list may simply have dropped the line).
- **Every expander inside a chat row needs the pin, nested ones too**: the phase blocks inside the run's card first toggled with a plain `withAnimation`; in the upside-down list a phase opening 12 rows (or "n more" opening 43) pushed its head and everything above it up, under the top bar. Route each one through `toggleInPlace(pin, key, …)` with `.chatPinned(key)` on what was tapped (or the head above it, for "n more" / Show Fewer), as the card's own head does; outside the list (`chatPin` nil: the chat's header) it animates as before, so check Reduce Motion there yourself (`toggleInPlace` falls back to `withAnimation` unconditionally).
- **Don't middle-truncate a line that ends in numbers**: the Agents row's 「后台 workflow「parity-audit」 · Verify 2/2 · 169/185+」 cut in the middle read 「…9/185+」, a wrong count. Cut only the name (`WorkflowLine`: name and details as two texts, the details laid out first).
- **The mock's times are fixed when it starts**: `mock_hub.py`'s `ago()` counts from its start, so an ended run (`ended_at` 40 minutes "ago") leaves the chat's header once the mock has run for 20 minutes, and `testCrowdedWorkflowsLeaveRoomForTheChat` failed on "the stopped one's error is missing". Start the mock afresh for each run of the workflow UI tests; `-collect-test-diagnostics never` also saved about ten minutes per `xcodebuild test` after the tests had passed.

## An icon-only themed button takes its glyph's size (2026-11-07, #58)

- On iOS, `.themedButton()` (glass, bordered and soft alike) sizes a button by its label. With a bare `Image`, each button is as big as its glyph: `ellipsis` is only a few points tall, so at the default text size the VNC page's More came out as a 37 × 19 pt sliver beside a 48 × 38 pt Close, and Help (`questionmark.circle`) was smaller too.
- Give every icon-only button in a row the same square label: `Theme.Size.icon` through `scaledFrame` (`VNCPage.barIcon`). Comparing the buttons' frames in a UI test catches it (`VNCTests.testTopBarButtonsKeepTheirShape`); a glance at one button does not.

## An open chat cannot trust its subscription alone (2026-11-07, #72)

- **What went wrong**: `AgentSync` left every subscribed session to its subscription. When the hub stopped pushing a session's `items` (a node whose transcript watch had ended), the open chat never showed the new message or reply, and the session's working status lit up the previous turn's work line, so the new turn's work read as more tools of the message before it. Reopening the chat showed everything in the right turns.
- **Now**: `AgentSync.checkStall` asks for what came after the chat's `covered` when the session's `updated_at` is newer than the chat's newest line and no batch came for 4 s (`AgentSyncPacing.catchUpAt`, the web's rule and numbers). `ChatStore.arrivedAt` counts every batch, empty ones too, and streamed words: the hub sends a span for lines without items, and a headless session's `updated_at` is the node's clock at its last event, so neither a growing transcript nor a long reply being written looks quiet. Nothing is asked before the first batch (the backlog is on its way). While a message sent from here is still on its way, the session went to work after it was written and the transcript has nothing newer than it, the work line yields to the message's getting-ready line (`ChatAwaitingTurn.workIsForPending`). UI test: `ChatCatchUpTests` (`/mock/say?drop=1`).
- **Signals that look usable but are not**: a session's `rev` is the transcript's byte count, not a line seq, so it cannot be compared with `covered` (but it can say the transcript grew since the last items came: see #1179 below); compare `updated_at` (the newest activity or the file's mtime) with the newest item's `ts`. A `revs` event moves only `rev`; `updated_at` comes with the full list. A turn's `answer` is just its latest assistant text, set while the turn still runs, so it does not say the turn ended; the session's `stateSince` against the message's `createdAt` does, but only while no line is newer than the message: the hub resets `stateSince` on every change of state (blocked and back, its own restart), and a bubble whose copy is never matched would otherwise keep a whole turn's work line dark. `AppModel.session(_:)` keeps an older `updated_at` on purpose (`sameApartFromTicks`): read `latest(_:)` to compare times.

## Time cannot tell the last line of a burst was lost (2026-11-08, #1179)

- **What went wrong**: the open chat's catch-up ignored an `updated_at` within `staleSlack` (1 s) of its newest line's `ts`, as "the same write" (the file's mtime and the line's own clock compare loosely). An agent writes in bursts: a tool call, its result and the words after it within a second. When the last line's push was lost, `updated_at` stayed within the slack of the line before, which the chat held, and the chat never asked, until the agent wrote again. Found by the web's end-to-end sync run against the mock (two replies 0.3 s apart, the second push dropped: nothing in 20 s).
- **Now**: `AgentSync` notes when each session's `rev` changes (the full list or the `revs` event; the first one heard is no change), and `AgentSyncPacing.catchUpAt` also asks when the rev moved after the chat's last items came, once it has been quiet for `staleQuiet` since both. The node reports revs on its next tick, mostly after the items they belong to, so a rev that moved for lines that did come costs one empty `after_seq` read once the chat goes quiet; that read is an arrival and ends the question. The time rule stays for sessions whose rev does not move. UI test: `ChatCatchUpTests.testALostLastLineOfABurstCatchesUp` (the mock with `MOCK_SYNC_REVS=1`, whose lines are written now; without it their times are old and `updated_at` alone tells). It writes both lines before looking at the screen: waiting for the first one on screen spaced them more than a second apart, and the old rule passed it too.
- **A push cannot settle a rev either (2026-11-10, #3191)**: asking when the rev moved after the chat's last items came missed two orders. The list comes from the node's poll and the push from its transcript watch, so a list with the rev for a whole burst can come before the push for an earlier line; that push was the newest arrival, the last line's push was lost, and nothing asked. And a catch-up read that comes back after a move counted as an arrival though the node may have read the file before the move's line was written. Now `AgentSyncPacing.RevReads` counts the moves and what each read covers: a subscription (also after a reconnect) covers the moves heard when it is sent, a catch-up read the moves heard when it was sent, once it comes back, a push nothing. The web's `RevWatch` does the same (#3195). Shared cases: `burst_list_before_push_pulls`, `rev_moves_during_catch_up_pulls_again`.

## A switch with words under it inside a menu (2026-11-07, #1307)

- **An iOS menu draws a subtitle only from a second `Text` directly in the item's label** (`Toggle { Text("ultracode"); Text(line) }`, `Button { Text; Text }`).
  Inside a `Label { Text; Text } icon:` the second `Text` is dropped, which is why the effort levels' details in `SessionModes` never show.
  A third `Image` in the same label still becomes the item's icon. The subtitle is cut after three lines (a Chinese sentence and a quota line
  did not fit), and UI tests read it as part of the item's label.
- **Words that are not an action go in the section's header, not a disabled item**: a `Button {}.disabled(true)` for the quota was drawn in the
  disabled gray (about 2.3:1 on the menu's glass) and looked like an option not available now. `Section { … } header: { Text(…) }` is drawn in
  the system's secondary style, line by line on iOS with no three-line cut (a `\n` starts a new line), and stays on top of its section in a menu
  that lists its items the other way round. Nothing in a menu takes a color: a warning can only be as clear as the words around it.
- **A menu that opens upward lists its items the other way round** (the shell composer's model menu and shared effort chips: the items declared
  first sit next to the button): a quota row declared after its switch landed above it, and a section declared after the effort went above the
  effort, out of view until a scroll. Declare them in the reverse order on iOS (`UltracodeMenuSection.leadsEffort`; the Mac keeps the declared
  order); `.menuOrder(.fixed)` would turn the whole existing menu over.
- **The same menu on the Mac** (checked by opening it in a small AppKit program and dumping the `NSMenu`, `docs/lessons/macos.md`): the second
  `Text` becomes `NSMenuItem.subtitle`, which wraps instead of being cut; a section's header is an `isSectionHeader` item drawn on one line (a `\n`
  turns into a space and a long header widens the menu); a `Label`'s second `Text` is dropped there too.
- **A mark after a title that can wrap is part of the text**: `HStack(alignment: .firstTextBaseline) { Text(title).lineLimit(2); Image }` put the
  mark after the first line of a two-line title, between its halves (the watch's list showed it). `Text(title) + Text("\u{00A0}") + Text(Image(…))`
  puts it after the last word (`UltracodeMark.after`). VoiceOver does not read an `accessibilityLabel` given to the image's own `Text`
  inside the sum (the row read 「给天气 App 加主屏幕小组件 」): label the whole `Text`.
- **A menu over the keyboard has room for only part of it**, and a UI test can't scroll it: a swipe on an item closed the menu. Type a short draft
  and put the keyboard away before opening the composer's menu, then take the draft out again (`UltracodeUITests.modesButton` / `clearDraft`).
- **A `try` in the message of `XCTAssertTrue` does not compile** (the message's autoclosure doesn't throw): evaluate first, or use `try?` there.

## The background detail read of a chat must not report a session the list lacks (#1526)

- **What went wrong**: opening a chat also reads that session's complete row from the paged session list (`AppModel.refreshSessionDetail`). The read looked the row up by paging the hub's list (up to 160 pages) and, finding nothing, threw "No matching sessions" into the chat's `error`, which the chat draws as a red line. A session the list does not have is not an error of the chat: the list can hide a session whose transcript still reads, and the read runs on its own at every open and at every "list changed" hint, so the line came back each time.
- **Now**: with `sessions_lookup` in the hub's hello (`APIClient.sessionLookup`, set in `HubLink.api`), `sessionListDetail` asks once for the exact `machine_id` + `session_id` (`summary=0`, no `since` or `cursor`; the old paging is kept for hubs without the feature, never send `session_id` to those, since they ignore it and answer with an unrelated page). It returns nil when nothing matches, and the background read then does nothing. Other failures of the request go by the same `isQuiet` rule as before: a cancellation, a timeout and no network are not shown, the rest is.
- **What this does not hide**: a session whose transcript cannot be read (for instance a main chat id that no computer has a transcript for) still shows an error. The hub's catch-up push on subscribe fails (its detail says the transcript was not found) and `AppModel` writes the hub's generic "request could not be completed" message into `chat.error`; showing an error there is right, and belongs to reading the transcript, not to this detail read. Read from the code, not seen on a device: before this change the two errors went into the same `chat.error` and the one written last showed.
- **Rule**: a read the user did not ask for, run for every open, answers "not found" with nil and keeps the error line for failures of the request. Tests: `SessionListTests` (`aHubWithLookupIsAskedOnceForTheExactSession`, `aChatOnAnUnlistedSessionShowsNoError`, `theHubLinkOffersLookupOnlyWhenTheHelloDoes`).

## An agent's live text in its chat: when to apply it and against which items (2026-11-09, #1309)

- **Apply it with the rows, not before**: `ChatStore` builds its rows off the main actor and publishes them a pass later. An agent's live text worked out at once against items whose rows are not in yet came out empty while the chat still ended at the message before: the reply was gone for a pass, then back as its row (with that step taken out, `AgentLiveReplyTests` reads `item:none`). A change asked for while a rebuild is on its way waits for it (`agentLiveDue`) and is published in the same pass as the rows. The assistant's live text solved the same problem with `endLive`; anything else drawn under the newest rows and replaced by one needs the same.
- **Check it against the newest items only**: the store's `items` also hold older pages and the steps of opened folds. A page from the end that starts in the middle of a long turn gets an older page in front of it whose last words can sit right before the newest ones, and `LiveText`'s walk back over the agent's words then reached them; opening a fold turns words followed by a folded run (the agent's latest message, as the page said) into words followed by a tool's result (an earlier message's), so a late whole copy of them came back as a duplicate. The web never has this because it keeps the newest page apart (`useTranscript`'s `latest`). Here `liveTail` starts at the latest page from the end (`newestFrom`) and folds opened work again; only pushes, the latest page and pulls (`apply`, `replace`) ask for it to be checked, never `prepend` or `unfold`.
- **It is only as fresh as the subscription**: `AppModel` keeps a chat's store after you leave it, but the hub sends `delta` to subscribers alone. The `""` that ended the live text while you were away never came, and on subscribing again the hub resends the live text only if a message is still being written (an empty one is not sent). The kept words were then matched against a turn that had moved on: neither the latest message nor a late copy of the one before, so they were drawn again under the newest one. Anything a push keeps current must be dropped when the pushes stop (`forgetAgentLive`, on the last unsubscribe and again on the first subscribe for a delta that crossed it); the web gets this for free because its chat state starts over when the chat mounts.

## Selectable text under a tappable header eats the header's taps (2026-11-08, #1542)

- **What went wrong**: Persona's folded message line (`AgentSentLine`) opened to its text with `.textSelection(.enabled)` right
  under the header. Once open, taps on the header's words did nothing: the selectable text took touches a little above its
  own frame, so only the chevron (to the right of the text's column) folded it. The UI test caught it (`SentToAgentTests`
  folding at 0.6 / 0.8 of the header failed, at 0.95 passed); without the modifier every spot folds.
- **Now**: the open text is plain, with a Copy button under it. Don't put `.textSelection(.enabled)` directly under a header
  that toggles on tap; if a selectable body is needed, give it its own gap or make the toggle a separate control. Test the
  fold by tapping the header's words, not just its chevron.

## Workspace containers need an action without live Agents (#1399)

Project ownership and workspace parentage are separate edges. Several independent workspace roots can belong to one Orca project; making every root its own repository loses the project layer. Carry the host project ID and name through discovery, group roots by the scoped project ID, and only then render their workspace trees. A child attached across projects follows its explicit parent. Acceptance must compare multiple sibling roots with the host sidebar, not only a single deep chain.

A tree can look correct while its empty rows do nothing: a fold-only button has no content to reveal when there are no running Agents. Give real containers a stable source identity, keep folding as a separate control, and test selecting an empty worktree, starting there, and creating a child under an explicitly chosen parent. Do not add a container details page just to make its title actionable: worktree titles open the first direct Agent in displayed order, while Agent-free containers retain selection and contextual creation commands. A screenshot of an expanded tree alone does not verify these flows. Directory fallback for old provider history must refuse ambiguous same-directory workspace identities. New parent selection also needs a node capability gate: older nodes can silently ignore an additive request field. On macOS a List may expose a full-width selectable accessibility row while a borderless button only takes clicks on its label: an automated click at the row's center can hit blank space. Verify the actual button hit region before diagnosing an unresponsive action. On a narrow screen, show a chosen destination's name separately from its breadcrumb; truncating a long ancestor path can otherwise hide the selected workspace entirely.

App-only workspace glyphs that use `scaledFrame` belong in `Persona/DesignSystem`, not `Shared/Design`: the watch also compiles Shared, but does not compile the app's text-size view modifiers. Verify the iOS build including its watch dependency after adding a shared-looking component.

Custom worktree Agent rows must keep the shared list's accessibility behavior when the shared row changes. At accessibility text sizes, move model and age below the title and let the row grow; fixed-width metadata beside the title can leave only a few visible characters. Check the actual narrow-screen row at an accessibility size as well as the default size, in light and dark appearances.

A recursive workspace card occupies one List cell. Agent controls inside it must not reuse a whole session row: its List insets and swipe actions propagate to the parent cell. Use a bounded button for each Agent, keep explicit context-menu actions on that control, and expose the card's accessibility children independently. Match the source status lane and List content margins as well as the card's own padding when comparing sidebar indentation.

Creation from a sidebar menu must carry the clicked container's source ID even when it has no Agents. Reusing a nearby session or enclosing project selects the wrong parent. A title's `.contextMenu` inside a recursive List cell can use the entire cell as its hit and preview region. Use an independent control for each workspace; do not attach menu traits to the cell. On iOS it is a `Menu` whose primary action opens the worktree's first direct Agent. Exercise root, nested and empty-folder entry points through the real create form, including changing only the code source for a folder. Scroll the entire title into view before a gesture: a runtime accessibility tree can report a partly clipped row as visible, while its center is behind a bottom bar. Verify the form's actual source and parent and the manager's resulting lineage, rather than counting a menu gesture as success.

The Agent menu inside that cell must follow the same rule. On Mac, its `.contextMenu` can replace the workspace menu even when right-clicking a different child's title. Workspace and Agent controls use plain buttons; a transparent AppKit secondary-click layer supplies each control's `NSHostingMenu` within its own bounds, preserving the SwiftUI environment and existing menu actions. Primary/option clicks and scrolling pass through. Verify root, Agent and child targets in an actual hosted List, then check the live workspace menu; a phone long-press alone cannot verify Mac right-click routing.

Keep a workspace's title and branch inside one control, with Agent rows and descendants outside its hit region. In the Mac repository view, legacy `NavigationLink(value:)` Agent rows can retain the split view's implicit selection while workspace buttons change the explicit detail path. Use the same path-replacing buttons for both, disable system cell selection, and draw the selected state from the opened destination. A hosted split test must open an Agent, alternate parent and child worktrees through both title and branch, then return to a specific Agent; checking only the changed path misses a detail column that stayed on the old page. Use different source and display orders in the fixture to verify which Agent opens. Selecting an empty worktree must clear navigation without inventing a details destination. Inspect the empty pane in live acceptance as well: a retained navigation root may not call `onAppear` again when its pushed page closes, so an appearance flag alone cannot prove which page is visible. Present New Session for a newly created child only after the creation sheet dismisses.

Hit routing alone does not verify a context menu. Let the worktree card supply one menu factory to its title/branch and every direct Agent control, passing the owning worktree explicitly. Keep worktree commands common and retain session commands for the clicked Agent; a multi-Agent worktree's title offers named Agent submenus rather than silently choosing one. Tests must inspect the actual hosted menu items and invoke New Child Worktree from each region, asserting the exact parent identity. A placeholder menu that only records which view was hit misses missing commands and incorrect creation targets. Keep menu equality tied to command-relevant identities, availability and Agent capabilities; transcript timestamps and sidebar status alone must not replace a menu while it is open. User-facing Orca containers are called worktrees; API and accessibility identifiers remain stable for compatibility.

Repository badges describe a boundary with the direct parent, not a difference from the outer project heading. In a mixed-repository tree, show the badge when the repository changes, then omit it on descendants in that same repository. Compare host-scoped project IDs first; older catalogs can fall back to repository paths and the nearest known repository name. Comparing every descendant to the outer heading repeats the same badge down an entire branch, while comparing names alone hides boundaries between distinct repositories with equal names.

`NSHostingMenu` can extract a custom label's underlying image at its original asset size, ignoring the SwiftUI frame around a resizable `AgentMark`. Multi-Agent submenu labels then become hundreds of points tall. Supply a native image drawn into a menu-sized box instead, and test the actual hosted `NSMenuItem.image.size` with a branded Agent fixture. A fixture without a known Agent brand only checks the fallback letter tile and misses this regression.

An optional name in the UI needs a host-owned creation mode. Generating a branch on the client and sending it as an explicit override makes Orca treat it as user-chosen, which can disable its content-based naming. Advertise automatic naming separately from parent selection for every host that can create worktrees. Hosts without a native generator choose a unique name on the node and reuse checked creation. Send a boolean intent through the hub allowlist, and omit the branch override in Orca's request. Keep manual branch/path checks and return the host's actual result. A hand-edited path without a branch is still a manual request. Test old capability responses, boolean/string flags, source HEAD, cross-project parents, and branded native menu images.

A Mac `Form` can allocate a nested `TextField` to its label while the actual editor has no useful width. Separate the visible field label from the editor, hide the TextField’s own label, apply the native rounded input style and let it fill the row. Test the real AppKit editor’s bounds and edit its value through the field editor in light and dark appearances. Keep accessibility identifiers on the Advanced toggle itself: putting one on a DisclosureGroup propagates it over the nested input identifiers.

A worktree's display name and its Agents' conversation names are different commands. Do not reuse the first Agent's rename dialog for a container: keep an explicit container ID and a separate single-field action, with Agent actions in named submenus. The legacy herdr/Claude dialog's tab and conversation fields do not describe every runtime. Send only the applicable fields, and publish a local name change only after the server accepts it. A successful request must also be checked against the resulting host name; a menu opening or an optimistic list update proves neither persistence nor the target.

## A picker's menu drops an option's second line; a DisclosureGroup's chevron ignores the tint (2026-11-09, #1643)

- **Picker in a menu**: Run Agent Here wanted to say why a launcher is unavailable before it is picked. An option drawn as
  `VStack { Text(name); Text(reason) }`, or a `Label` whose title is two `Text`s, shows only the first line in the
  `Picker`'s menu (iOS 27 simulator; a `Menu` button's second `Text` does become a subtitle, a `Picker` option's does
  not). What a picker menu does show is a `Section`'s title: the blocked launchers go under a section per reason
  (`LauncherChoices.blockedByReason`), after the usable ones. The runtime CLI's `activate` cannot choose a menu item (it
  needs a real touch through `idb`), so a DEBUG switch picks the launcher for the screenshot instead (`-showRunHereLauncher`).
- **DisclosureGroup**: `.tint(.secondary)` on it leaves its chevron in the primary color, so a gray "Details" label sat
  next to a black / white chevron that read as a navigation link. Use a borderless button with the expand / collapse icon
  in `.secondary`, as `ReadinessCard`'s Details does. Since #23900 a section's own fold is `DisclosureSection`
  (`apple/Persona/DesignSystem/Disclosure.swift`), which draws its chevron in the accent; the app has no
  `DisclosureGroup` left.

## A `Menu` draws no section header over an inline picker (2026-11-11, #3719)

- The Agents header's mode menu wanted "Permission Mode: …" over its modes, as the web and Android have. Inside a `Menu`,
  neither `Section(title) { Picker … .pickerStyle(.inline) }` nor `Picker { Section { … } header: { Text } }` drew it (iOS 27
  simulator; the UI test found no element with the words, and the shot showed the bare list). The section titles above
  were in a picker's own menu (a `Picker` in a `Form`), not an inline picker inside a `Menu`.
- The modes became `Toggle`s, the current one on, in a `Section { … } header: { Text }`: a menu draws that header, as the
  composer's ultracode section does, and a check mark beside the switch that is on, as a picker does. The Agents menu's
  Display note (#3182) was the second shape above (#3753 has since removed it).
- The composer's model menus had both shapes (2026-11-12, #4322): `Section("Model") { Button("Other Model…"); Picker … }`
  drew "Model" over Other Model… only, below the whole model list, and `Section("Thinking Effort") { Picker … }` drew no
  title. A check that only looks for the words passes on the first: a UI test checks that each title stands above its own
  rows (`MenuSectionTitleTests`). These menus open upward, list their items the other way round and scroll, and only the
  rows on screen are in the element tree, so the test drags the menu down until each title has shown. Titled choices in
  a menu are `MenuChoice` switches (`apple/Persona/Views/Chat/SessionModes.swift`).

## A menu inside a menu keeps the items it was first built with (2026-11-09, #1644)

- **What went wrong**: the Persona chat's avatar menu nests "Launcher" › each launcher › its models. The models are read a moment after the bar comes up. An `.id` on the innermost menu (built from the list) was not enough: the "Launcher" menu around it had none, kept the launchers' submenus it was built with before the lists came in, and the claude submenu showed only Default and "Other Model…" for as long as the app ran, although the state had all ten models. Whether a run saw it depended on when the outer menu happened to be built first, so a passing UI test proved little.
- **Now**: every level of a nested `Menu` whose items come from state that loads or changes gets an `.id` built from that state (`AssistantTopBar.launcherMenuID` on "Launcher", the list and pick on each launcher). When a menu's items look stale, log the state first: if it is right, the menu was not built again.

## Assistant and Agent launcher names are not execution identities (2026-11-16, #4663)

The new-conversation composer read New Agent's launcher cache. On a Paseo computer that list described Paseo providers,
but the assistant started the shell command of the selected name; the model label could describe another executable and
account. Fetch `purpose=assistant` for the launcher list and every model-list request, including a nested typed-model
sheet. Keep purpose in a reused model loader's request key so a late response cannot replace another scope's list.
For old hubs that ignore purpose, honor an explicit assistant capability before falling back to the shell source and
agent kind; an agent kind alone does not prove a runtime provider is a runnable shell launcher.
The same applies to thinking effort: the starter's global Claude list offered levels another model did not support.
Read the effective default model's advertised efforts and reset on a launcher switch. Check cached capabilities again
at the start route, because suggestions and Resend bypass the composer's submit action. Never put fresh catalog requests
in front of sending, or turn a failed read into proof that the saved effort is unsupported. Freeze the manager explicitly
for assistant catalog requests outside `/assistant`, and include it and the settings revision in cache keys; a late answer
must not restore an earlier manager's choices. Health uses the default manager even while another one is shown.
Validate the same capability on the execution path: the native Codex catalog offered Ultra, but the assistant's first
message rejected it because the backend classified a custom command name as Claude. Resolve the launcher's actual
agent for Codex-only levels, and test both an explicit effort and a configured effort reaching native `turn/start`.

## App Intents that say yes to an agent need `.requiresAuthentication` (2026-11-09, #1878)

- An App Intent without `authenticationPolicy` gets `.alwaysAllowed`. Siri runs it on a locked phone, and the hub
  credentials (`kSecAttrAccessibleAfterFirstUnlock`) are readable then, so Approve First Pending allowed permissions and
  approved plans while nobody had unlocked the phone; the notification and Live Activity buttons for the same card asked first.
- An intent that allows a permission or approves a plan declares `.requiresAuthentication`, as notification actions use
  `.authenticationRequired`, and a test pins it (`IntentsTests.approvingFromSiriNeedsUnlock`,
  `FleetIntentsTests.sayingYesNeedsUnlock`). The policy covers the whole intent, so its other replies wait for the unlock too.
  Ask Claude and Give an Agent a Task still send messages from a locked phone; changing that is a separate decision.
- An entry that never shows the plan in full approves plans in `acceptEdits`, never `bypassPermissions`.

## A caret written into streamed Markdown lands in whatever block is open (2026-11-10, #2916)

- `StreamingText` appended ` ▍` to the block being written. Inside an open fence it was a line of code, in a table a cell's text; on a
  line that closes a fence or a `$$` block (`` ``` ▍``, `$$ ▍`) it kept the line from closing it, and `$$x$$ ▍` was no longer a formula.
  Ask where the text ends (`StreamRepair.end`) before writing anything after it.
- What is added to close a block goes in that block's container: a closing fence or a table's delimiter row written at
  column 0 under a list item's indented fence or header ended the item, and cmark-gfm drew an empty code block under the
  list (or the rows as a paragraph). Indent it as the line that opened the block, and check the result with cmark-gfm.
- A render queue chained from unstructured `Task`s is not cancelled with the view's `.task`: each half-written ```mermaid source of a
  streaming reply was drawn in turn. Jobs with their own waiters and a cancellation handler let one nobody waits for be dropped
  (`MarkdownRenderer`). Keep MarkdownUI's inline image loads uncancelled: `InlineText` stores whatever a cancelled load returns, and
  `MathInlineImages` returns the TeX source as a picture on an error.
- Keys that change at every delta in a shared memo that empties itself when full (`TextMemo`) wipe everyone else's entries every few
  seconds; give them their own small memo (`StreamTail`).

## `difference(from:)` can need memory in the square of the changes (2026-11-10, #2915)

- The standard library's Myers diff keeps every step's frontier in the older runtimes: on macOS 15.6, two sides of
  2,000 lines that share none took the process to 67 MB, of 4,000 lines to 290 MB (of 500 lines: 6 MB). iOS devices before 26.4
  are expected to behave the same.
- Never hand it a whole file or an unbounded input from a view or a memo. `LineDiff` (PersonaKit) sets the lines both
  sides start and end with aside first (a typical edit leaves a few lines to compare), maps lines to integers, and above
  1,000 lines in between draws them as removed then added instead. `TextCompare` (document versions) caps each side at
  20,000 lines only, far more than a phone has memory for when two big versions share little; not changed yet.

## A read the user asked for must say when it fails (2026-11-10, #1889)

- The Git tab's load paths kept a failure quiet once a status was shown (`if status == nil && !live`), and Load Earlier
  Commits used `try?`: a pull to refresh or ⌘R over a stale status, or a failed page of history, looked exactly like
  "nothing new" or "no earlier commits". Keep the quiet path only for the automatic live refresh; a read the user started
  says it failed over what stays shown (a notice with Retry, or the button itself turning into Try Again). Decide it in a
  small pure type (`GitReadFailure`) so a test pins which case is quiet.

- Connector sign-in is also user-initiated: the first device-code request has no poll to retry it if it fails.
  `AppModel.show` suppresses timeout-shaped errors, including HTTP 502 diagnostics containing `deadline exceeded`.
  Keep sign-in errors in the login model and show them beside the retry action; suppress cancellation only. Use the
  connector's scrubbed API message so generic 5xx formatting does not hide the configuration advice.

## Configuration refusals are not retryable connection failures (#1915)

HTTP failures live in `Shared/APIClient.swift`, not PersonaKit's model-response `APIErrorInfo`. Classify business codes before status or timeout wording. A background sync must pause on disabled/read-only configuration without discarding uploads or deletion intent; another local save cannot repair that configuration. Reopen/foreground can explicitly recheck. Do not continue writes after failed reconciliation, and do not acknowledge a remote deletion from an unsupported 404. Keep the list's pending-delete explanation durable across relaunch.

## A header holding a Menu can stretch the scroll edge blur over a whole List (2026-11-11, #4218)

- On an iPhone (TestFlight), the inbox's rows all turned blurred and washed out as soon as a section title stuck under the navigation bar,
  and came back only at the list's top. Section titles stayed sharp, but the edge's hairline sat at the bottom of Done's title, the header
  of an empty section (`Section { EmptyView() } header:`) holding a `Menu` (Jump To), and that title was blurred with the rows.
- The iOS 27.0 and 27.1 simulators never blurred the rows (same style, grouping, sections, an end bounce, the offset set directly with
  `personactl.py scroll`, real drags in a UI test), but they did draw that one title washed out like a stuck title's, wherever it was:
  its secondary text at about half the luminance spread of Collapsed's title, an empty-section header with the same styling and no
  `Menu` (0.23 to 0.28 against 0.46 to 0.56, light and dark). Other empty-section headers rendered normally. Measure titles' contrast
  on screenshots: a header the edge treats as stuck shows there even when the blur itself is device-only.
- How the edge is built (iOS 27, read from a running app with `xcrun lldb -p <pid>`, `recursiveDescription` and `_ivarDescription`): a
  List's top `UIKit.ScrollEdgeEffectView` is sized to a `PocketElementModel`'s region: the bar, the status bar, and the content of every
  stuck header, which SwiftUI registers as "floating" elements (`ScrollPocketElementInteraction` views in each header cell). With a
  floating element the automatic style draws `thinFilm(floating)`, a film down to the region's bottom with a hairline there; forcing
  `.soft` draws `soft` over the same region. A header counted as floating while it is not stuck therefore takes the film down to it.
- So a title with a `Menu` and nothing under it is a row, not a section header (Done's title in `InboxView`; it never stuck anyway).
  `InboxScrollEdgeTests` measures both the rows and that title. Look for the region in the lldb dump first when a list blurs as a whole.
- The film can outlive what it covered (2026-12-20). Reported from an iPhone (TestFlight): after scrolling Collapsed (by source) and
  Clear All from a stuck group title, the film and its hairline, about three quarters down the screen, stayed over the empty page
  (section bar, chips, empty state). The iOS 27.0 simulator never drew it (Separate and Tab Bar layouts, light and dark, the group
  title's menu and the section's button): read with lldb, its top edge was back to the bar's 156 pt at alpha 0 after the clear. The
  edge is the list's own (`UIKit.ScrollEdgeEffectView` under `UpdateCoalescingCollectionView`): the same view lives on through a clear
  and pull to refresh, and only a rebuilt list (History and back, a relaunch) has a new one, so `InboxView` gives the list a new
  identity whenever it empties. A group title drew as light with a plain `Button` in place of its `Menu` (0.231 both ways), so a title's
  contrast is no proxy for the edge there. The probe: a run-lock ticket attaches `xcrun lldb -p` to the app while the UI test waits on
  a file and dumps `[[[UIApplication sharedApplication] keyWindow] recursiveDescription]`.
- Rows left do not save it either (2026-12-21, #36577). From an iPhone on a build with that rebuild: two group titles' Mark All Seen,
  rows still listed, and the film covered the page from under the search field to a hairline above the toast; the two group
  titles left (each with its `Menu`) were drawn sharp over it, FYI's own title (a plain button) under it. Read the edge's model,
  not only its frame: the edge view's `_ivarDescription` names its `elementModel` (`PocketElementModel`), and
  `expr -l objc -O -- (id)<model>` prints `elementCount`, `elementsByStyle` and `cachedRegion`, its `_ivarDescription` each
  element's view and screen rect. With a group title stuck the iOS 27.0 simulator registered three floating elements: the
  title's content and two from inside its `Menu`'s UIKit button (`HostingUIButton`: the words and the chevron). After each batch
  it dropped them (the window's inset left, the edge back to 156 pt at alpha 0) while the cleared titles stayed in the
  collection view as hidden header cells still holding those views; the iPhone kept the film, so the device keeps something
  the simulator drops (inferred: the simulator never draws it). So a list title holds no `Menu` (its choices are the page's dialog: the stuck title then
  registers its content and its button, both in the header cell), and every batch from the list rebuilds it, as History and
  back did on the iPhone. Rebuilt, the probe reads a new edge view and model each time. Addresses get reused after a rebuild
  (the new collection view can take the old one's), so compare the edge view and its model, not the collection view alone.

## Rolling recording

### Segment wall-clock start comes from the audio host time

When the segment writer opens a new file, record the tap callback's host time and carry it out with the segment (`docs/apple/recording-rolling.md`). Do not back-compute from when the callback reaches the main thread: queueing and batched `stop()` saves would be wrong.

### Watch holds unconfirmed rolling segments; bookmarked ones longer

The watch only prunes by age. Segments the phone has not confirmed stay up to `undeliveredHours`; bookmarked ones stay `keptDays` so the phone can still mark them kept.

## A queue drained through a continuation must end on cancellation (2026-11-10, #3067)

- `RFBClient` runs its reader and its sender in one `withThrowingTaskGroup`. When the reader throws (the Mac hangs up),
  leaving the group still waits for the sender. An `AsyncStream` iterator returns nil on cancellation, so the old
  sender ended; a hand-written queue whose `next()` parks a `CheckedContinuation` does not, and the client never
  reported the end (found by replaying a recording that ran out). `RFBOutbox.next()` wraps the wait in
  `withTaskCancellationHandler` and resumes the parked continuation with nil, with a flag for a cancel that comes
  before the continuation is stored (`RFBFrameTests.outboxHandsOverInOrderAndEndsOnFinishOrCancel`).
## A menu's button must stay the same view while its menu opens (2026-11-12, #5289)

- On an iPhone on its side with the keyboard up, tapping ⋯ on the VNC page stopped the app:
  `AnimationKit/LiquidMorphAnimation.swift:310: Fatal error: Starting a pivot morph to a view that isn't in the view hierarchy`, under
  `-[_UIContextMenuPresentation present]`. Opening a menu hides the keyboard (UIKit deactivates it for the menu:
  `setDeactivatedKeyboard … reason: setDisableBecomeFirstResponder`). The page got taller, the rail's `ViewThatFits` picked a roomier
  child, and since each child is its own subtree, the `Menu`'s button was replaced while the menu morphed out of it.
- Anything that picks views by the space the keyboard leaves (`ViewThatFits` by height, `if` on a measured height, a size class) must not
  hold a `Menu`, or must keep it the same view. The VNC rails (`fittingRail` in `apple/Modules/ScreenShare/VNCPage.swift`) measure hidden copies
  of their ways in a `ViewThatFits`. The copy shown says which one it is (`onAppear`), and the visible rail is one set of views that only
  changes its spacing, which buttons it shows and whether it scrolls (a `ScrollView` always there, `scrollDisabled` when it fits).
- The crash needs the menu's morph (iOS 26 and later) and a layout that changes when the keyboard goes. Upright, the VNC top row's
  `ViewThatFits` picks by width, which the keyboard doesn't change, so it never met this.

## A destructive swipe takes its row's dialog with it (2026-11-13, #3962)

- An Always rule's confirm (`SecretProviderSections` in `apple/Persona/Views/Settings/ExtensionsViews.swift`) moved from the page
  onto its row, so iOS 26's popover points at the row. Its swipe's Remove kept `role: .destructive`, and tapping it closed the whole
  Settings cover back to the Assistant page, with no dialog. A destructive swipe button folds its row away at once, expecting the row
  to go; the `confirmationDialog` anchored to it went too, and its dismissal reached the cover that presented the page.
- A swipe that only asks first is a plain button tinted `Theme.danger` (`ModelLaunchersView`'s Delete does the same); the context
  menu's item keeps the role, since the menu is gone before the dialog shows. A UI test that swipes, taps and waits for the dialog
  catches it; a test that only checks the dialog's text after setting the state directly does not.

## Simulator arguments and screenshot settling (#1872)

- On Xcode 27.2, a direct `simctl launch` can drop leading DEBUG arguments before they reach `UserDefaults`; put `--` before them. Verify the App actually adopted the mock pairings—an old real-hub cache on screen is a launch-environment failure, not the target RED. UI launch helpers can carry the same separator without changing the assertions.
- SpringBoard's icon-change alert can remain visible in a screenshot while it fades after a tap. Dismiss it and wait for nonexistence before capturing, then read the image; an accessibility assertion passing does not prove the screenshot was unobstructed. Offscreen SwiftUI rows likewise need bounded scrolling before their presence or absence is meaningful.

## Presenting from a popover's row, and identifiers that cover (2026-11-10, assistant switcher)

- A popover row that opens an alert, a sheet or another page has to wait for the popover to be gone: UIKit refuses a
  presentation while the popover is still leaving. Keep what was asked for in state, close the popover, and present it from
  the popover content's `onDisappear` (`AssistantSwitcherHeader.listGone`), not after a guessed delay. A tap outside leaves
  the state empty and presents nothing.
- An `accessibilityIdentifier` on a container covers the identifiers of the buttons laid out directly in it (the drawer's
  `assistant-sidebar` over its header, a popover's list over its actions); a scroll view or list in between keeps its rows'.
  Put a container's identifier on the part that holds rows, and let UI tests also accept the covering one.

## A cover presented from a live card goes when the card does (2026-12-22, #38698)

- A `fullScreenCover` or sheet lives as long as the view that presents it: when that view's identity changes or it leaves,
  the presentation is dismissed without a word. Pending cards are keyed by the hub's id (`PendingCards`' `ForEach`, the
  pager's `.id(card.id)`), and the hub withdraws a terminal's question and makes it again (another dialog revision is
  another id) while the phone's terminal is up, so the terminal View Terminal brought up closed seconds later.
- Present from the page that hosts the cards, and keep what is shown in the page's state (`CardTerminalPresenter`, keyed
  by the session); the card only asks for it. A view drawn from live data does not own a presentation meant to outlast it.
- Test it by changing the data under the open presentation (`/mock/card-churn`): opening and closing it alone passes
  either way.

## The link card's pooled web views share one script handler table (2026-11-10, #150)

`WebViewPool`'s web views are made from one `WKWebViewConfiguration`, so they share its `WKUserContentController`: a script
message handler added for one page answers for every page in the pool, and adding a second one under the same name throws.
The preview's element picking (`ElementPicker`, `docs/web/preview.md` "iPhone") removes any handler of its name, adds its own
(held weakly) when picking starts, checks that a message came from its own view's main frame, and removes the handler when
picking ends or the card goes away. The pick script runs in the page's own world, not an isolated one: what React, Vue and
Svelte dev builds leave on an element (the component, its source) is only visible there.

A preview page also changes documents under the picker: a reload or a link drops the injected listeners, so picking ends when
the page starts loading rather than leaving a banner that no longer does anything.

Handing the composer something while the card is up has its own trap: the composer focused its field when a picture arrived
in `composerInbox`, and focusing a field under a sheet closes the sheet. A preview screenshot closed the card it was taken
from. The chat now tells its composer the card covers it (`composerCovered`), and the picture lands without the keyboard.

## A start that waits for permission takes its turn when it is asked for (2026-11-13, #3407)

The composer's mic started dictation in a `Task` whose `Dictation.start` waited for permission, and stopping checked
`if dictation.isListening { dictation.stop() }`. Inside that wait (a few milliseconds once granted, the system's prompts
the first time) nothing was listening yet: a send, leaving the page or saving a to-do stopped nothing, and the start
listened afterwards into the emptied box. A hold after a tap made a second start that found the microphone in use,
toasted and ended the hold, while the tap's dictation went on. The TLA+ model in `apple/verify/composer-hold/` found both.

- An action that starts asynchronous work takes its turn in its own synchronous step (`Dictation.start` sets the turn,
  then makes the task), not when the task first runs: tasks may run in another order than they were made.
- After every suspension, check that the turn is still yours before taking a shared resource; a start whose turn has
  passed ends without a word. Make `stop()` pass the turn, and call it unconditionally rather than behind `isListening`.
- A newer start of the same owner takes over from an older one already holding the resource instead of failing as "in
  use". Test the orderings with the wait held open (`Dictation.permission`, `DictationTurnTests`) and rerun the model.

## MapKit speaks WGS-84 in mainland China too (2026-11-13, #6386)

Apple draws its mainland China map in GCJ-02, but MapKit's public API never shows it: `MKLocalSearch` and `CLGeocoder`
return WGS-84, `MKMapSnapshotter`'s `point(for:)` and `MKDirections` take WGS-84 and give their route lines back in it,
the same frame as Core Location. Converting to GCJ-02, as older posts advise, moves every mark about 500 m. Checked from
a Mac (macOS 14, region China): Tiananmen Gate searched by name came back at (39.90919, 116.39746) and sat on the gate in
a snapshot, the same point shifted to GCJ-02 (39.91059, 116.40371) landed in an alley 550 m east, and a walking route
drawn from MapKit's own points followed the streets. Check on a phone in the mainland before adding any conversion.

## MapKit walking steps describe the maneuver at the end of each step's line (2026-11-14, #6936)

`MKRoute.Step.instructions` is what to do where that step's `polyline` ends, not where it starts. A walking route Apple
Maps gave for two points in central Shanghai (979 m, 12 steps, asked from a Mac with the language set to Chinese) read:
a first step "路线导航开始" ("start the route") with no length and a one-point line, then "右转" over 24 m whose line, at its
end, turns right into the next step's line, "左转" over 268 m that turns left at its end, and so on, to a last step
"到达目的地" ("arrive at the destination") whose line ends at the destination. All five turns agreed with the angle
between one step's last segment and the next step's first. Taking the instruction for the step's start shows every
arrow and says every "in 40 m, turn left" one step early, the arrow pointing the opposite way of the words at the
corners. So: the next maneuver is the instruction of the step being walked, its distance is to that step's end, its
arrow is the turn from that step's last segment into the next step's first, and the last step is arriving. Steps carry
no maneuver type; read the turn off the lines. The instructions are terse in the mainland ("右转" without a street name
is common). Check a route from another region before relying on the same reading there (#6672 has the code that used it).

## A sidebar place has more than one way in (2026-11-13, #6599)

The drawer's places (Inbox, Machines, Knowledge…) keep their stacks through `AssistantView.show` (`ShellPlaces`,
`docs/design/sidebar-navigation.md`). The iPhone shell's rows all reach `show`, but the iPad's sidebar column wires its own
closures in `AssistantView.sidebar(column:)`, and Knowledge, Scheduled Tasks, Profile and Health there still set the old
`show…` flags: Machines was never left, so choosing it again counted as choosing the place in front and popped it. A new
way into a place goes through `show`, and a UI test walks it on the iPad too (`testAPlaceKeepsItsStackBesideTheIPadColumn`).
Against a mock hub XCUITest calls the shell's switch not hittable under the status window, which takes no touches: tap it
with `ShellFinger` and check the probe, never `isHittable` (`DrawerSwipeTests` failed on `main` for this).

## A modal sheet presented on RootView's window relays out the chat under it (2026-11-13, #6235)

Presenting a `UISheetPresentationController` (`detents = [.medium(), .large()]`) on the shell window's `rootViewController`
(`UIHostingController<RootView>`) dims `tintAdjustmentMode` and updates the modal card backing traits on `RootView`'s
hosting view. Inside `-[UISheetPresentationController _sheetLayoutInfoLayout:]` → `-[UIView layoutBelowIfNeeded]`, UIKit
synchronously flushes `RootView`'s dirtied SwiftUI graph (`ChatView`, `ChatTranscript`, `ChatFooter`, `ShellSwitch`,
`ShellComposerBar`) and re-rasterizes its text layers on both open and close, even when the sheet itself is empty.

- Present reusable modal panels in a dedicated scene `UIWindow` (`AttachSheetWindow` in
  `apple/Persona/Views/Chat/AttachSheet.swift`, `windowLevel = .normal + 0.25`, below `ScreenWindow` and `ToastWindow`)
  whose `rootViewController` is a bare `UIViewController`, so the sheet dims an empty `UIView` and `ChatView` evaluates
  zero bodies.
- Copy `overrideUserInterfaceStyle` and `tintColor` from the shell window, call `Keyboard.dismiss()` before `makeKey()` so
  closing the sheet does not restore the composer's keyboard, and hide the sheet window plus restore `makeKey()` to the
  previous key window (only if the sheet window is still key) before running any follow-up presentation on the shell window.
- Keep one stable `UIHostingController` `rootView` fed by an `@Observable` state object instead of reassigning `vc.rootView`,
  defer a cold `LazyVGrid` mount to a later frame via `LiftFrames` (`apple/Persona/Views/Chat/MessageLift.swift`, skipping one
  display-link tick), cap warm retention to a single controller across the process, reset the `ScrollView` identity after a
  scrolled dismissal so off-screen cell state is freed, and evict warm resources on memory warnings.
- `UIViewRepresentable.updateUIView` runs inside an active `@Observable` tracking scope (`PlatformViewChild.updateValue()`).
  Reading and mutating the same `@Observable` property there (such as `&+= 1` via `_modify`) subscribes the representable to
  its own write and causes an endless `updateUIView` loop; compare against `@ObservationIgnored` shadow fields and write via
  pure setter assignment.

## A split view's columns keep out of a sheet's keyboard too (2026-11-14, #7629)

- Every SwiftUI view in the window keeps out of the keyboard's safe area, whoever owns the keyboard. On an iPad the
  sidebar column of `AssistantView`'s `NavigationSplitView` shrank under a form sheet's keyboard (New To-Do over the
  to-dos calendar): its list kept a row or two, then laid itself out again as the keyboard went, behind the sheet's dim.
- A column with a field of its own takes the keyboard only while that field is focused:
  `.ignoresSafeArea(.keyboard, edges: drawer == nil && !searching ? Edge.Set.bottom : [])` on the sidebar (`AssistantSidebar`),
  so its search still lists the chats found above the keyboard. The drawer on an iPhone keeps its own handling
  (`DrawerSidebarHost`, `safeAreaRegions = .keyboard`).
- The detail column (the calendar under the sheet) keeps out of the keyboard the same way, but behind the sheet and the
  keyboard it is out of sight; it was left as it is.

## What `nonisolated` covers where MainActor is the default, and what it does not (2026-11-13, #4262)

Twenty blocking calls carried `// perf-ok:` because their author believed they ran off the main thread. The isolation
lint (`docs/apple/performance.md`, "Isolation lint") confirmed ten. The rest rested on one of these, each checked against
the compiler by running the shape and reading `Thread.isMainThread`:

- `nonisolated` on a type covers its members and nested types, not a plain `extension` of it: in an app target that
  extension's members are MainActor again. Write `nonisolated extension`.
- A `nonisolated async` function awaited from the main actor runs on the main actor (`NonisolatedNonsendingByDefault`,
  on in the app targets). `@concurrent` is what leaves it.
- A member that meets a requirement of a protocol declared in an app target is on the main actor even inside a
  `nonisolated` struct, because the protocol is MainActor by default. Mark the member `nonisolated`.
- `queue.sync { … }` runs the block on a background queue while the caller waits: from the main actor it blocks the
  main thread for the whole read. "It runs on the store's queue" was true and beside the point.
- `Task { }` in code that is not isolated starts on the global executor; `Task { @Sendable in }` in main-actor code still
  starts on the main actor. Only an explicit `@Sendable` on a closure that is kept and called elsewhere moves it.

Building the lint taught two things about SwiftPM. `swift build -c release` and `swift test -c release` compile with
different flags (testable imports), so each rebuilds swift-syntax from scratch after the other, two minutes a time;
`--disable-testable-imports` lets them share one build. And a package whose folder moved is rebuilt from scratch
(Xcode 27.2), which is why `scripts/ci/apple.sh` builds the lint from a fixed copy beside its build output. An editor
that opens the package (`scripts/test/isolation-lint`) leaves a `.build` folder inside it; git ignores that folder, but
`scripts/test/test_script_layout.py` walks ignored files too and fails on the git hook samples in it, so delete it.

## Picture in Picture zooms from its source's frame; iPad simulators have it (2026-11-13, #6333)

- The system's transition into the small window starts at the content source layer's frame, wherever that is, and
  Restore's ends there. A source parked out of sight (VNC's sat behind the content in the bottom-left corner) shows as a
  small copy of the picture popping up there first. Keep the source exactly over the picture people are looking at
  while it is up (`VNCPiPPlacement`), close the page at `willStart` (not `didStart`) so the picture never shows twice,
  and call Restore's completion only once the page has drawn its picture again (`VNCPiPRestore`, with a time limit
  on a timer off the main thread: a page opening under load held the main thread 10 s, so the system waited 10 s,
  and in that run the next start never reached `didStart`). Hide the page's picture with a short fade, not at once: the system's copy appears a few
  frames after `willStart`. With the source that large, the system sometimes draws the small window's first frames
  (about 0.1 s) at the size the window last had, in the top-left of the transition, before the picture fills it: a
  fresh `contentSource`, or a new controller and layer for each start, did not change it (iPad simulator; the old
  small source hid it). Look at a couple of round trips frame by frame before blaming the source.
- `isPictureInPictureSupported()` is false on iPhone simulators, slim or stock, but true on a stock iPad simulator
  (`sim-boot.sh --profile stock`): record the system's transition there; how it feels on a phone still needs a device.
- On an iPad simulator the hardware keyboard takes over once XCUITest types, hiding the on-screen keyboard: a form
  that rose above it slides down, and a tap aimed at its button lands on whatever moved there. Submit with `"\n"` (the
  field's `onSubmit`), or wait for the layout to settle before tapping.

## A disabled alert button is not drawn disabled (2026-11-14, #6996)

- Rename Terminal (`RenameTerminalAlert` in `apple/Persona/Views/Chats/TerminalsView.swift`) first had
  `Button("Save") { … }.disabled(!TabRename.canSave(name, …))`. On the iOS 27 simulator the accessibility tree called
  Save disabled for the starting name, but the alert drew it in the same blue as Cancel: a button that looks ready and
  does nothing. Check in the action instead (an empty or unchanged name saves nothing, as Rename Space and Rename Agent
  do), and limit the length with `.onChange` on the field's text.
- UI tests: a tap on an alert's button 0.75 s after `typeText` into its field was lost on every save on an iPhone
  simulator (iOS 27) and on some on an iPad one; a second tap a few seconds later always went through. Turning
  autocorrection off did not change it. `FilesActionsTests`, which takes a screenshot between typing and tapping, saw it
  once. Tap again while the alert stays up, then check what reached the mock; a single tap reads as an app bug.

## A row opened at the oldest end jumped 100 pt: the pin let go too early (2026-11-14, #7237)

- At the oldest end of the chat the list rests about 100 pt past the end its own arithmetic gives (`within`), and UIKit sets
  it back to that end once the content size follows a pass after the row grew. A held row was clamped to `within`, so it went
  up by the difference, and the hold ended on SwiftUI's first report of the row, which still said it had not moved (SwiftUI
  reports the position its own layout gives, ahead of the scroll view). Your own long message and a work line both did it.
- `ChatPin` now remembers how far past the end the list was when the hold began (`Held.slack`) and allows it, and a hold
  does not end until the row has said its content grew and the list is where the hold wants it. Evidence: per-frame row top
  (`UnfoldTrace`) constant on opening and folding at the oldest end; `UnfoldTests.testWorkLineAtTheOldestEnd` with
  `MOCK_LONG_HISTORY=oldest` and `-showOldest`. A stale report is not proof the list is there: also read the offset
  (`-scrollTrace`, the `why` column of the pin says how the last hold ended).

## A full reconnect must not rely on the subscription's backlog alone (2026-11-14, #4315)

A message sent from the web (another device) while the phone's socket was down never showed on the phone: after a
hello that did not resume, `AppModel.didConnect` only sent `subscribe` with `since_seq` and waited for the hub's
backlog. Nothing else read the gap: `AgentSync` leaves chats on screen to their subscription, and its stall check only
fires when the session's `updated_at` is newer than the chat's newest line. When the backlog did not come (in the real
hub `sendBacklog` answers with an `error` frame if the node is not back yet after a hub restart), the chat stayed
short until the next push. The web reads `/items?after_seq=` itself after such a hello, which is why the shared case
`sent_with_picture_on_other_device_reopened` passed there and failed on iOS. Now a full reconnect also runs `fill`
for every open chat that has a `covered`; the backlog and the read merge by id and seq.

## New files inherit the target's MainActor isolation; `nonisolated actor` is illegal (2026-11-14, #7677)

The app target defaults to MainActor isolation, so every type in a new file is implicitly `@MainActor` unless it says
otherwise. A file written to be used off the main actor (a background tool call answering a silent push) hit four
compile errors at once: a `nonisolated(unsafe) static var` closure could not reference `UIApplication.shared`, a
`Codable` model's synthesized (main-actor) conformances could not be used from an actor, and actor instance methods
could not read the actor's own `static let`s. The fix is per declaration, and one tempting spelling is a hard error:

- Mark the off-main types explicitly: `nonisolated struct` / `nonisolated enum` / `nonisolated protocol` (all legal,
  already used in the repo), and mark the statics an actor method needs as `nonisolated static let`.
- **`nonisolated actor` does not compile** ("'nonisolated' modifier cannot be applied to this declaration"): an actor
  already defines its own isolation domain; leave the keyword off the actor and just make its protocol and statics
  nonisolated. A plain actor can still conform to a `nonisolated ... : Sendable` protocol.
- A `@Sendable` closure that must touch a main-actor API (`UIApplication.shared.isProtectedDataAvailable`) wraps the
  read in `MainActor.assumeIsolated { ... }`; give tests an injectable closure so they never hit the real API.

## A UI test's scroll drags whatever is under the finger (2026-11-13, #6783)

`TodoStageBarUITests` scrolled the to-do's page by dragging from the middle of the window. Before the interface stopped
growing at xxxLarge (#6813), `FormDatePicker` was a wheel across its row at AX5 (#6108), and the page could stop with
the Due date's wheel under the middle: every later drag turned the wheel (moving the mock's due date by weeks) instead of
scrolling, and the stage bar never came into view. Where the page stops depends on the language and the iOS version: on
iOS 27.0 only Japanese failed, on 27.2 zh-Hans already did.

- Scroll a form or list in a UI test by dragging its margin at the screen's leading edge
  (`coordinate(withNormalizedOffset: CGVector(dx: 0.02, dy: …))`), where no row draws a control. The middle of the
  screen holds a different row in each language and text size.
- Not the trailing edge: the chat list's edge navigator lives there (#2615). A quick vertical drag from the leading edge
  starts neither the back swipe nor the drawer.
- A test that must not change what it reads (the mock's to-dos are shared by the whole run) checks that itself:
  `TodoStageBarUITests` reads the to-do's `due_at` (`GET /api/v1/todos/todo_weather`) in `setUpWithError` and compares
  it in `tearDownWithError`, which runs after a failure too.
- A launch at `UICTContentSizeCategoryAccessibilityXXXL` no longer reaches the accessibility layouts of interface views
  (`dynamicTypeSize.isAccessibilitySize` is false under the cap); a UI test that expects one fails on `main`. A view that
  still needs another form at the largest size picks it by measured width (`ViewThatFits`, as `TodoStageBar` since
  #7268), so its test accepts either form there.
- A fixed band (the window less 15% at each end) is not the part of a page nothing covers: the to-do page's bottom
  buttons stack at the largest size (#6151) and covered the stage bar in Japanese while the test, checking only the
  window, passed with a screenshot that didn't show it. Take the bottom from the frames of each page's own bottom
  controls (on the chat, the action bar's entries, which also reach above the band at the largest size).

## A fixed-size overlay grows past the screen when a line gets longer (2026-11-16, #8859)

- The live screen's Connection Stats panel is `.fixedSize()`: it is as wide as its longest line. At xxxLarge the
  codec line ("3.4 Mbps · 60 fps · HEVC · 2268×1472") already fills an iPhone 17 Pro's width; appending "· x264" made
  the panel wider than the screen, and the whole page laid out wider with it (the toolbar buttons were cut off at both
  edges). At the default size it looked fine.
- Give new information a line of its own instead of lengthening a line that is already the widest, and look at the
  screenshot at xxxLarge (`-UIPreferredContentSizeCategoryName UICTContentSizeCategoryXXXL`) before calling it done.

## A Mac framework can lack an iPhone symbol dyld needs (#9948)

- An iPhone app on an Apple silicon Mac loads the Mac's frameworks. If a symbol the app imports strongly is exported by
  the iPhone SDK but not the Mac's framework, dyld ends the launch before app code runs; an `@available` check cannot
  help. LiveCommunicationKit's Mac framework lacked two `ConversationManagerDelegate` audio-callback descriptors.
- Link such a framework with `weak: true` in `apple/project.yml` and put an `isiOSAppOnMac` cut before every path that
  could construct or touch its types. Weak binding alone is not a feature fallback: urgent calls also omit their
  Settings entry and VoIP registration on a Mac, while iPhone and iPad keep the same factory and registration.
- `scripts/release/check_mac_imports.py <path to Persona.app>/Persona` compares the executable's strong imports with
  MacOSX.sdk TBD exports, preferring `System/iOSSupport`. `release.sh` runs it before export and upload. Inspect the
  Mach-O (`xcrun dyld_info -imports`, `otool -l`) after linking: source inspection proves neither weak imports nor the
  `LC_LOAD_WEAK_DYLIB` load command.

## One `import CallKit` gets the build rejected for China (2026-11-16, #9290)

- App Review rejects a build offered in China when any binary in it links `CallKit.framework`. That includes a weak
  link and an SDK whose only CallKit use is `CXCallObserver`. The app uses LiveCommunicationKit, whose system binary
  links CallKit itself; that does not count.
- Checked with Xcode 27.1: a bare `import CallKit`, with nothing from it used, already adds `libswiftCallKit.dylib
  (weak)` to the binary; using `CXCallObserver` adds `CallKit.framework` as well. `import LiveCommunicationKit` and
  `import PushKit` add neither. The likely slip is an import for one constant (`CXErrorDomainRequestTransaction`).
  LiveCommunicationKit's errors carry CallKit's domain strings (`com.apple.CallKit.error.requesttransaction`): compare
  them as strings.
- A remote package or a prebuilt framework can link CallKit with no import in our code, and only the built binaries
  show it. The source and binary guards are in `docs/operations/release.md` ("No CallKit").

## A page put back beneath a kept item learns of the item from the item's own appearance (2026-11-16, #9053)

A place's kept stack (`ShellPlaces`) comes back as a `NavigationPath`, which can't be read element by element, so the
Inbox list rebuilt beneath a kept item can't see which item is on top of it. SwiftUI makes that list (its `@State` fresh)
but runs its `onAppear` only when Back reveals it, and on that pop the revealed page's `onAppear` runs before the popped
page's `onDisappear`. So the item page records itself on appear and clears itself on disappear (`InboxBarLanding`), and
the list reads the record on its first appearance only, landing on the item's section; later appearances (an item it
pushed itself, a chain link) leave its choice alone. `InboxSectionBarUITests.testAnItemBroughtBackLandsTheListOnItsChoice`
walks it on an iPad, the layout whose sidebar can leave the place with an item open; with the read turned off it fails.
In the Sidebar layout (#8359, also the iPad's Separate layout since #8367) the Inbox is the page's root, not pushed: brought
back, the new list appears at once, before the kept item's page, so the record was empty when it looked. The record keeps
the item last in front after its page goes, and bringing a place back with a kept path puts it in front again first
(`InboxBarLanding.broughtBack`, from `AssistantView.show` and the Sidebar layout's pick).

## A scroll to an id lands on the item that owns it, not on a frame widened around it (2026-11-17, #9053)

The Inbox's section bar must scroll a chosen chip clear of the strip's edge fade (`.edgeFade()`, 24 pt). Giving each chip
a clear background widened by the fade and an id of its own, then `ScrollViewProxy.scrollTo` that id, moved the strip
exactly as far as scrolling to the chip itself: the chip stopped under the fade. Neither order helped (the id on the
padding, whose own frame stays the chip's, or on the widened `Color.clear` inside it). `scrollTo` has no margin, and an
anchor only lines up the same unit point of the chip and the strip. What works: measure the chips in the content's
coordinate space (`onGeometryChange` into a store that redraws nothing), read the offset in view
(`onScrollGeometryChange`), work out the least offset that clears the fade (`CapsuleReveal.offset`, pure and tested),
and set it through `ScrollPosition.scrollTo(x:)`. `InboxSectionBarUITests.testAChosenChoiceComesWhollyIntoViewAtTheLargestText`
checks the chip's frame against the strip's.

## Confirmation-dialog labels ignore the window's text-size traits (2026-11-18, #8127)

- On iOS 27 at AX5, the window's xxxLarge trait override reaches an action sheet's title, message and button capsules, but its button labels still use the application's uncapped size. Plain string titles and custom labels draw alike; `lineLimit`, `dynamicTypeSize` on a label, and environment or scene trait overrides do not change that label. An alert's labels and capsules stay consistent.
- Pages use `.accessibleConfirmationDialog`: the original confirmation dialog through xxxLarge, an alert above it on iOS. The alert needs exactly one Cancel. Since a generic `ViewBuilder` cannot reveal whether its actions already contain one, each call says `hasCancel: true` only for an existing cancel action; otherwise the shared modifier adds Cancel. `ConfirmationDialogRuleTests` keeps pages on that rule.
- XCTest sees two nested button elements with the capsule's frame and no static-text element for the action label, at both ordinary and AX5 sizes. For a frame assertion, the DEBUG `-probes YES` element `probe.confirmation-dialog-labels` reads the presented `UIAlertController`'s real `UILabel` frames. Compare those with the XCTest button frame; do not assert containment between the two nested buttons, which stays equal even while the glyphs overflow.

## A place chosen again while in front keeps its page and its state (2026-11-16, #9053)

`AssistantView.show` returns the place in front to its root by `backToRoot()` then appending the place's route again, in
one update: the path goes `[inbox]` → `[]` → `[inbox]`, SwiftUI sees the same root, and keeps the same page with its
`@State` (scroll offset, the section bar's choice). Its `onAppear` doesn't run again either. A page that must start over
on every entry (the Inbox opens on Needs you) can't rely on being built anew: `show(.inbox)` bumps
`AppModel.inboxEntries` when it goes to the root, and visionOS's tab, which the `TabView` keeps up, bumps it when the tab
is picked or routed to; the page resets on `.onChange(of:)`. A kept path (`ShellPlaces`) puts a different root first,
so that page is new and lands by itself. The Sidebar layout's pick goes through `SidebarPageRoots` instead, and a pick of
the root in front (no move, or a pop to it) bumps the counter there. Reviewers caught it at runtime with the Inbox on FYI and a route to the Inbox
(`personactl navigate inbox --keep`, the widget's and the quick action's way in); `InboxSectionBarUITests` now walks it.

## The newest end out of reach after a far landing (2026-11-16, #7382, #1942)

- **What happened**: in Persona's main conversation a long newest answer's last lines sat under the capsule row and the
  composer, and a drag there sprang back; ↓ was gone because the offset said the list was at its end. Reproduced on the
  mock hub (`NewestEndReachTests`, `MOCK_LONG_ASSISTANT=1 MOCK_TASKS=1`, history paging on): opened again at a saved place
  far up (`landEntry`), then flicked back to the newest end by finger.
- **Why**: after a landing far from the newest end, the flipped `LazyVStack` places the rows between there and the newest
  end by estimated heights and never corrects them once a finger brings them in. Rows taller than estimated put the newest
  line over the end sentinel, before the scroll view's end (measured −590 pt: the newest line's top should be 16, the
  rows' spacing past the sentinel); shorter ones left thousands of points of blank room before it (3,600–35,000 pt), with
  older rows drawn past the newest. Which of the two depends on the run; ↓ (`ChatJumpRun`) always got it right.
- **Fix**: the sentinel and the newest line report where the stack placed them, in the stack's own coordinate space
  (`ChatPin.space`, which scrolling does not change, so the reports come only with layout). When they disagree and the
  newest line is on screen with nothing moving the list, the list is built again at its newest end
  (`ChatView.mendMisplacedStart`, logged under `chat-landing`). `probe.chat-rows` has `newestY` and `startMends`.
- **Also**: building the list again (`listBuild`) left `ChatPin.list` nil: the old list's `Finder` probe, leaving the
  window after the new one came in, handed the pin the outgoing scroll view. The probe now takes the list only on its way in.
- XCUITest's frame of a text in a misplaced list can be thousands of points off the screen while the probe says the line
  is drawn: check the probe's numbers, not only frames.

## What a screenshot leaves out, and what a simulator check sees (2026-11-17, #9508)

The screenshot banner hides the chats' bars from captures with a secure text field's drawing view (docs/apple/ios.md "Screenshot banner"). Checking it, and living with it:

- `simctl io … screenshot`, `recordVideo` and Simulator's Save Screen read the display's frame buffer: they always show what is on screen, the bar, so they prove nothing about captures. `XCUIScreen.main.screenshot()` is the system's own capture, taken outside the app: there the bar is gone and the banner shows. Xcode 27.1 here ships no Simulator.app, so its Device › Trigger Screenshot was not available; SimulatorKit's HID button events and an accessibility-server screenshot request did nothing.
- In-app pictures differ: `drawHierarchy` and `snapshotView` leave the layer out like a screenshot, `layer.render(in:)` draws it. Anything that photographs the window to animate (the iPad's sidebar drag, `SplitColumnControl`) or to report (DEBUG `RuntimeCLI`) must turn the layer off first (`ScreenshotBanner.beginReveal()`), or it shows the banner on screen; and take that picture with `afterScreenUpdates: true`: a picture of the frame already drawn still left the bar out right after turning it off (`ScreenshotBannerTests`).
- The view comes out of a `UITextField` with `isSecureTextEntry` (its first subview; iOS 17 renamed its class, so never match the name). Keep the field: setting `isSecureTextEntry` back and forth turns the view's exclusion off and on, measured in place.
- A view in a second hosting controller inside it takes every touch in its frame: overriding `hitTest` to pass the hosting view's own hits through also dropped the bar's SwiftUI buttons (they hit-test as the hosting view). `accessibilityHidden` on the banner's SwiftUI view left its text in the tree; `accessibilityElementsHidden` on its hosting view removes it.
- The bar's and the banner's hosting controllers are the same trap as the drawer's sidebar (#4496, above): a copied `colorScheme` is only as new as SwiftUI's last update, and SwiftUI puts the same stale look into the controller's traits. On a phone, the first Agent chat opened drew its header and banner light above the dark chat (2026-11-17, #9829). In a system screenshot that shows as a white banner, and the status bar's text turns dark over it although the app is dark: forcing both hosts light in the simulator gave the same picture. No simulator flow reproduced the stale update (pushes from the list, links, `-showLookBlink`, Home and back, light or dark against the system), so `ScreenshotBannerTests.theBarAndTheBannerFollowTheirWindow` holds a stale page look against the window's. Any view hosted on its own takes its look from its window.
- Only the bar goes into the layer, never a container that also holds content (2026-12-03, #21246). The Agent header's swap wrapped the whole open header, so a screenshot lost its workflow section (and goal, closeout card, ports, subagents' line) behind a blank block as tall as the header, with the banner in its middle; on screen all was well, so nobody saw it until a user shared one. Everything in the layer is gone from a capture: wrap the fixed rows of the bar (`ChromeBar`), leave rows that grow with content outside, and read the content back from an `XCUIScreen` screenshot with Vision (`ScreenshotBannerUITests.testAgentChatKeepsItsWorkflowSection`).
- Never fade the capture host itself. SwiftUI's `.opacity` on the representable (a fold, an insertion or removal transition) does not composite it as a group: its opaque backdrop fades with the bar and the banner under it shows through on screen. With the whole header in one host the fold faded the views inside it and the backdrop stayed opaque; once the bar had a host of its own inside the folding header, a screen recording showed a ghost of the face and `nwverse/persona` in the bar on every fold (2026-12-03, #21246). The banner is drawn only at rest (`ChatChrome.moving`). `simctl io recordVideo` frames at 25 fps around the fold show it; screenshots at rest do not.

## An animation timed by the wall clock jumps over the frame its own tap held up (2026-11-18, #10270)

iPhone Duo's tab bar lens (#9837) stuttered on a real Duo. It was a `TimelineView(.animation)` drawn at `date - start`, its start
stamped in the update that also swapped in the chosen page, and that update held the next frame up: 85–165 ms on the open Duo on
its side (the system `TabView` swapping in the other tab's whole split), 54–77 ms and then 25–45 ms on the outer display (the
shell's moving rail, then the pager's spring a run loop later), 460–620 ms on a tab's first visit (simulator, optimized build).
The lens then jumped on by 33–50 ms of its 0.65 s glide in one frame, by up to a third of it on a first visit.

- A SwiftUI animation is worked out on the main thread, frame by frame: nothing keeps it moving through a frame the main thread
  held up, and one timed by the wall clock makes up for it at once. An animation that starts with a page change is timed by the
  frames it is drawn in, each moving it on by about a frame at most (`TabBarGlide.frame(at:)`, as #1123's capped `dt`).
- Measure the animation as drawn, not only the frames: `LensCadence` records how far the glide went between two frames drawn
  (`lens_steps_ms` in `frames.json`). A step much longer than a frame is a jump, whatever the hitch count says.
- No UI test is needed to switch tabs under `FrameStats`: `FrameProbe` takes `com.persona.perf.tab.<assistant|chats|feishu>`
  as the tab bar's tap (`selectHomeTab`); post it with `xcrun simctl spawn <udid> notifyutil -p <name>` between `frames.start`
  and `frames.stop`, and read `Documents/frames-probe.json` from the app's data container.
- Put the other work an animation's tap starts where nothing moves. The shell's strip comes to rest about 0.55 s into the
  lens's 0.65 s, and putting the pages' own rails back then (glass and menus) held up a frame of the lens's fade by 33–42 ms;
  under the Duo's side bars the moving rail now stands in until the lens is gone (`ShellPager.standsIn`).
- A first drawing is slow too: on the open Duo, after the swap frame the main thread was idle (1 ms a frame) while the lens's
  first two or three frames still came 25–50 ms apart. The lens waits where it starts through them (`longestWait`).
- A mutating method on an observed struct property tells every reader even when it changes nothing (the Observation macro only
  skips an equal value on a plain assignment): `UnifiedSidebar.forget` reset roots that were already at the conversation on every
  choice of the Agents tab and redrew everything reading them, in the frame the switch is drawn in. Check first.

## Machines metrics need a manager scope as well as a hub scope (2026-11-18, #4031)

- `GET /api/v1/metrics` answers for the default manager unless the request names one by the established header or query. Fan out once per installed, online manager, keep the default's request bare, and merge machine IDs in roster order. A failed manager keeps its last-good snapshot; only a success, including an empty one, replaces it. A routed `no_manager` 404 is not evidence that monitoring is unsupported.
- Keep the request's hub and manager scopes distinct: a settings page keeps its one captured manager rather than widening to the whole roster, and a roster restored from a snapshot cannot name managers until this launch confirms it. Fence late answers by both pairing and read generation.
- The mock must enforce the same manager scoping or the UI fixture hides the bug. Each assistant's Machines page lists only its own computers, so a UI regression selects the non-default assistant before requiring that computer's numbers. `MachineMetricsLoadingTests`, `MachineMetricsStoreTests` and `MachinesPageTests/testNonDefaultManagerMetricsInLightAndDark` cover the request, cache, cancellation and visible-sample contracts.

## A menu in a list that live updates redraw is replaced while it is open (2026-11-19, #10738)

- In the Sidebar layout the Agents heading's menu (grouping, sort, display, machines: long enough to scroll) jumped back to its
  top while agents worked. Its content was not rebuilt (`ListMenu.content` stayed put), its environment did not change (a probe
  logging `EnvironmentValues` beside it saw changes only at launch), and a row frozen whole (an `EquatableView` always equal) still
  jumped. Giving the heading its own `Section` did not help either.
- lldb on the simulator showed what did it: during 12 rounds of pushes SwiftUI's `UpdateContextMenuInteraction.updateValue()`
  called `-[UIContextMenuInteraction updateVisibleMenuWithBlock:]` 42 times, from the view graph's render passes
  (`ViewGraphRootValueUpdater.render`, run-loop observers), not from the list's batch updates. Each time UIKit ran
  `replaceVisibleMenu:withMenu:` → `-[_UIContextMenuListView setDisplayedMenu:]` → `scrollToFirstSignificantAction`. The same
  `AgentsListMenu` in the Agents page's toolbar, outside the list's graph, got none. `-[UIButton setMenu:]` was called only at
  launch: a breakpoint there alone is a false lead.
- A `Menu` inside a list that live updates redraw goes in a `MenuIsland` (`apple/Persona/DesignSystem/LayoutIsland.swift`): a
  hosting controller of its own that gets a new root only when its Equatable content or the look changes, the rest followed through
  Observation. After: no `updateVisibleMenuWithBlock:` during the pushes. The filter capsule's grouping menu had the same
  replacements (8 in 12 rounds) and sits in one too; the rows' long-press menus (`.contextMenu`) had none.
- Tracing with lldb: a UI test launches the app with arguments, so match `pgrep -f "Devices/<udid>/.*Persona.app/Persona -"`;
  give breakpoint actions as a Python function (`breakpoint command add -s python -F module.fn <bp>`) that writes to a file and
  returns False (a `-o "bt 30" -o "continue"` pair kept only the continue, and lldb's own output is lost when it is killed);
  `script lldb.debugger.SetAsync(True)` before `process continue` so it can be interrupted and detached. A regex matching
  thousands of methods (1,883 locations for every `_UIContextMenu*` method) slows the app until the test's own steps time out.
- In a UI test, a held drag that starts on a menu item is the menu's slide-to-choose on a phone: letting go chose the item under
  the finger and closed the menu. Swipe the menu's own list (`app.collectionViews.containing(.button, identifier: <an item>)`).


## A menu island the page's traits still reach: the composer's model menu (2026-12-11, #29052)

- The chat composer's model menu (models, thinking effort, ultracode, permission mode; long enough to scroll on a phone with the
  keyboard up) jumped back to its first item, next to the button, while a working agent's pushes came in: scrolled up from the
  models toward the effort, it snapped back to the models. `LiveUpdateTests/testComposerModelMenuHoldsStillThroughUpdates`
  scrolls it and pushes `/mock/churn`.
- In the page's graph the menu was handed to UIKit again on every push, as #10738's was. In a `MenuIsland` it still was: with
  lldb on `-[UIContextMenuInteraction updateVisibleMenuWithBlock:]`, `replaceVisibleMenu` and `scrollToFirstSignificantAction`,
  each push replaced the open menu while the island's root was never set again (`updateUIViewController` returned early), no
  body inside it ran, an `@Environment(\.self)` probe inside it saw no change, its bounds and window frame stayed put, and
  remembering its measured sizes changed nothing. What reached it: a `traitCollectionDidChange` on the island's hosting
  controller on every push, from SwiftUI's own `setOverrideTraitCollection:forChildViewController:` on the representable,
  set again whenever the environment where the representable sits changes (a chat's composer: every push). The trait
  collection's description showed no difference, only a new order. The Sidebar heading's island was not reached: its
  environment does not change with the pushes.
- `MenuIslandController` now holds the traits it hands to the island's hosting controller as a whole collection
  (`setOverrideTraitCollection(_:forChild:)`, deprecated, but `traitOverrides` can only set traits it names) and takes them
  again only when a trait that changes the drawing does.
- The held traits carry the page's environment as it was when the island last took them (SwiftUI hands its environment
  to a nested hosting controller with the traits): when it appeared (Clay's rounded `.fontDesign` came that way) and on a
  drawing trait's change, which leaving the app for the home screen makes too. Changes in between do not reach it. What
  can change while the island is on screen comes in its root (`IslandLook`, `IslandEnvironment`), set both ways. Without it
  the model button stayed enabled when the composer was disabled; with `.disabled(!isEnabled)` in the root it stayed
  disabled once the chat could send again, when the island had taken the environment while it could not (opened then, or
  the app left meanwhile, or a launch with a saved draft, the composer disabled until the hub answers): `.disabled` only
  takes away. The root sets `.environment(\.isEnabled, …)` (`ComposerModelButtonTests`, `ComposerModesMenuTests`), and the
  style's `.fontDesign` (RootView's; `EnvironmentValues` has no way to read it), so a change of style reaches it too.
  Anything else the page sets around an island goes there too.
- The iOS app declares `managers` in its WebSocket URL. The hub and mock accept this opt-in from the URL or
  `client_hello`, so the app gets the `managers` event and reads `GET /api/v1/managers` while the chat stays open.
  `ComposerModelButtonTests` checks that the model button and field become enabled and the offline note disappears
  after a manager comes back online (#29387).
- The menu in the island reads nothing that a push changes: the composer reads what it shows and hands it in
  (`SessionModesMenu.Shown`), and its session is compared without the fields every push changes (`SessionModesMenu.drawn`), so
  a missed field costs a replacement, never a stale menu. Equality through a `Binding` is always true (both sides read the
  storage as it is now): `StarterModesMenu` compares the picks as they were when it was made.
- Probing a test-launched app: `Logger` lines read with `xcrun simctl spawn <udid> log stream --predicate 'subsystem == "…"'`
  (an app launched by XCUITest has no console for `_printChanges`); a breakpoint on a method the app calls hundreds of times a
  second (`sizeThatFits` during the keyboard's animation) slows it until the test's own waits time out.

## Foreground SSH recovery owns its route and pending work (#11671)

- Closing an authenticated SSH session is not enough: a pre-authentication TCP channel has not yet become the saved
  session. Retain and close that channel too, fail the handshake wait immediately, and leave the final phase idle.
- An unfinished app-level start must be retired by attempt identity. Removing only the tunnel lets the next foreground
  caller join the old start; clearing an old task unconditionally can erase its replacement. In-app relay cleanup needs
  the same ownership: one lease per attempt, retained through pairing adoption.
- A local HTTP refresh can start before foreground route selection installs the tunnel. Resolve the route before
  building the request URL and authorization; include conditional reads, which drive Inbox and To-dos, and preserve
  each request's manager, account and operation id. Wait per hub group, not for every group or for a WebSocket hello.
- Race the last working SSH route only while restoring a closed tunnel. Racing an already-routed tunnel on every
  attempt lets a fast SSH path always beat a recovered direct address and defeats the periodic return to direct.
  Cancel the loser by its owner, so a late completion cannot install a route or close the next recovery's tunnel.
- Test a server that accepts TCP but never sends its SSH greeting, and use controlled route continuations. Killing
  an established test sshd session alone does not exercise pending-dial cancellation or foreground request ordering.

## The To-dos foot toolbar and its list (2026-11-22, #10465)

- **A list row's traits belong on its outermost view.** The To-dos rows set `listRowInsets` inside their cell view,
  under `.swipeActions` and `.contextMenu`, with `.onAppear`, `.onGeometryChange` and `.id` added outside it by the list.
  The list never read them: every row kept the system's margins on every side, 20 to 30 pt taller than drawn on paper
  and, on iOS 18 and 27, 20 pt inside the card instead of 16 (iOS 26.3's own 16 hid it sideways). Set last, after the
  `.id`, the rows came out at the spec's height (a two-line row 101 → 71 pt). The fold line, a `Button` with the
  modifier on it directly, had honored it all along, which is how the difference showed: measure a row against a
  line whose insets are known. `TodosV1ListTests.testTheRowsAreCompact` checks the cell's height against its words.
- **A bottom-bar item whose label changes kind can draw empty.** One `ToolbarItem(placement: .bottomBar)` whose label
  switched from a `Label` (the Filter at rest) to an `HStack` of the glyph and a `Text` (a choice on) was drawn empty on
  iOS 26.3. Two items, one per form, chosen on the view, draw both.
- **A list row does not say it went under a bar.** `onScrollVisibilityChange` never reported the guard line as gone
  while the navigation bar covered it. Compare the row's `frame(in: .scrollView)` with the list's top inset from
  `onScrollGeometryChange` instead; a reused cell reports nothing more once off screen, so the last value stands.
- **Menus on iOS 26 and later carry no accessibility identifiers on their items.** A UI test finds an item of a menu
  with a fixed order (`.menuOrder(.fixed)`) by its place in the menu's collection view, its identifier first where the
  OS keeps it.
- **iOS 18 sets a row's insets only all four at once** (`listRowInsets(.horizontal, …)` is iOS 26):
  `SystemCompat.listRowHorizontalInsets` leaves iOS 18's headers at the system's.
- **Back from a page without the foot toolbar, a list at its very end sat lower** (iOS 27.2, 52 pt in the UI test):
  while the pushed page is in front the list's foot inset loses the toolbar, the list is held to that shorter end, and
  the toolbar's inset comes back without moving it up again. `TodoListView.backToTheEnd` scrolls a list that rested at
  its end to its last row's top for a second after the pop, which the list cannot reach, so it stops at its end;
  `testTheListStaysWhereItRested` swipes to the end and fails without it. Where the list rested is read when a scroll
  phase ends; a move the page makes itself (`scrollTo`, a search narrowing the list) ends none, so it clears the value
  (`TodoListSight.moved`), or Back would pull a list the page had moved to its end.
- **A section header's id scrolls its rows to the top, not the header.** `ScrollViewProxy.scrollTo(<header id>,
  anchor: .top)` in an inset grouped `List` left the header under the navigation bar. To put a list at its top, scroll
  its first row to the foot of what is in sight (`anchor: .bottom`): the list cannot go that far up and stops at its top.
- **Under an inline title, iOS 18's search drawer starts hidden** until a pull (the placement `pageSearchable` picks),
  so a calm list showed no way to search. `.navigationBarDrawer(displayMode: .always)` keeps it shown.

## Deleting a never-compiled branch moves the source-reading tests (2026-11-23, #13399)

- The tests and scripts that read Swift source as text count lines inside every `#if` branch, compiled or not:
  `TokenRatchetTests` (literal design values), `ContinuousMotionTests` (its loop registry) and the perf and isolation
  baselines. So deleting dead `os(macOS)` branches lowered a file's `rawSymbol` count and left a registry entry whose
  only loop was the Mac's: both tests fail until the baseline or registry is lowered in the same PR. `SheetCloseTests`
  is the one that already skipped Mac-only branches (`iPhoneSource`).
- A mechanical deletion can still leave a compiler warning behind: a `var` that only the removed branch mutated
  (`ExtensionPageView.updateVisibility`). Read the build's warnings for the changed files, not only its errors.
- `scripts/test/test_apple_no_macos_branches.py` keeps new `os(macOS)` and `canImport(AppKit)` branches and
  `import AppKit` out of the app targets, `Shared/` and the tests. Packages whose `Package.swift` declares a macOS
  platform are left out: the Persona Link helper builds `PersonaScreenCore` for macOS, so a branch there is live.
- A condition is decided by the platforms its folder builds for, not by the platforms Apple has: `apple/Persona/` builds
  for iOS and visionOS only (the Vision app compiles it too), `Shared/` for those and watchOS, the tests for iOS. So
  `#if os(iOS) || os(visionOS)` in `apple/Persona/` is always true and its `#else` never compiles, and
  `canImport(UIKit)` is true everywhere; write no such branch. Check a folder's platforms in `apple/project.yml`
  (every target's `sources`) before assuming: `LiveActivity/`, `PersonaShare/` and `PersonaNotify/` build for visionOS
  too.
- Members a deletion leaves constant (a `Bool { false }`, a modifier that returns `self`, a parameter only ever passed
  its default) go with it, or the next reader keeps working around a Mac that is not there (#13399's last PR removed
  `MacHover`, `MacSelectingList`, `DeferredDefaults`, `StyleSpec.MacChrome` and `kbOpenEntry`, which nothing set).

## An App Shortcut inside `#if` is never registered (#17789, 2026-11-28)

The App Intents metadata extractor reads `AppShortcutsProvider.appShortcuts` from the compiler's constant values and
drops every `AppShortcut` wrapped in `#if` inside the builder, whichever branch is active, with no warning. The Swift
list still had ten entries (`appShortcuts.count == 10` passed), but `Persona.app/Metadata.appintents/extract.actionsdata`
held seven: Call Persona and Start Meeting had never reached the iPhone's Spotlight, Siri or Settings › Action Button.
Put the `#if` around the whole provider (one list per platform) and check the built metadata, not the Swift list:
`MessagePersonaIntentTests.theBuiltMetadataListsEveryAppShortcut` reads the hosting app's own `extract.actionsdata`.

## A page's `.statusBarHidden` goes nowhere under an always-shown window (#18225, 2026-11-29)

The image viewer hid its bars and said `.statusBarHidden(true)`, its cover's controller answered
`prefersStatusBarHidden == true`, and the status bar stayed. The status bar belongs to the topmost shown window's
controller: the toasts' window (`ToastWindow`, level normal + 1) is always shown, and its plain hosting controller said
no. A cover presented over full screen also leaves the status bar to the page under it unless it captures it
(`modalPresentationCapturesStatusBarAppearance`). The toasts' controller now decides as UIKit would in the shell's
window alone (`ToastWindowHost`: the root, presented controllers that are full screen or capture it, their
`childForStatusBar…`), and the page asks every window of its scene again once its cover's answer has changed: SwiftUI
gives the cover its new answer a moment late, and windows asked before that kept the old one
(`PagerScrollView.followStatusBar`). To see who decides, list the scene's windows with
their level, `isHidden` and root controller's answer (the runtime CLI's `viewerStatusBar`): a hand-made UIKit cover with the
zoom transition hid the status bar fine, which pointed away from SwiftUI.

## A frame read after `ignoresSafeArea` is the safe part (#18225, 2026-11-29)

`onGeometryChange` put after `.ignoresSafeArea()` on the image viewer's pager reported the frame inside the safe area
(778 pt of an 874 pt screen), not the full screen it draws on, with the safe area in its proxy's `safeAreaInsets`;
the bars' cover computed from it came out short by the status bar. Add the insets back (`ImageViewer.obscured`), and
read the measured numbers through a debug probe before guessing (a named coordinate space changed nothing).

## Extension refreshes must not undo navigation

A background extension-page read can finish after a user selects a different space. Fence page reads, action answers,
and their fallback reads with the foreground generation before replacing the view or presenting a link. An older
completion must neither clear a newer action's busy state nor roll back its tab highlight. Restore authoritative tab
selection after failure, cancellation or an answer that did not switch tabs, so the same choice remains retryable.
Native space navigation follows track data; an optional extension navigation contribution is not a data capability.

Tab highlighting needs its own monotonically increasing selection identity, captured synchronously on tap. Equality of
values does not establish ownership when a user chooses B, A, then B again. Use the same model-owned preparation path
for HTTP and displayed stream tabs so obsolete completions cannot restore a newer highlight or present their effects.

## `JSONSerialization` overflows a 512 KB worker stack on deep MetricKit call stacks (#18817, 2026-11-30)

`DevMetrics.scrubbed(_:)` previously parsed MetricKit diagnostic JSON with `JSONSerialization.jsonObject(with:)`, walked
it recursively in Swift, and re-serialized it with `JSONSerialization.data(withJSONObject:options: [.sortedKeys,
.prettyPrinted, .withoutEscapingSlashes])` on MetricKit's 512 KB background delivery queue. Each frame in a MetricKit
`callStackTree` adds two JSON containers (the frame object and its `subFrames` array):

- With `.sortedKeys`, Foundation's `_writeJSONObject` / `_writeJSONArray` sorts keys at every level through
  `CFSortIndexes` → `CFStringCompareWithOptionsAndLocale` → `ucol_strcoll`, using ~4.3 KB of stack per call-stack frame
  and hitting the stack guard (`SIGBUS`) around **118 call-stack frames** — routine for SwiftUI stacks.
- Even without `.sortedKeys`, recursive `JSONSerialization.data` still overflows a 512 KB stack around 250–600 frames,
  and `JSONSerialization.jsonObject` throws at Foundation's 512-container limit (~253 frames), silently discarding valid
  deep crash stacks to `{}`.
- Never round-trip arbitrary nested system trees (like `MXDiagnosticPayload`) through recursive `JSONSerialization` on a
  512 KB worker thread. Scrub them with an iterative heap-backed JSON scanner (`DevMetrics.scrubbed(_:)`), skip payloads
  already on disk before scrubbing, and run `jsonRepresentation()` on a larger-stack worker thread (`DevModeTests` tests
  a 600-frame `callStackTree` on a 512 KB `pthread`).

## A bar under a list loses height to it when the keyboard is up (2026-12-01, #19500)

In a `VStack` holding a `List` and a bar under it (a space's composer, its failed first message and privacy line), the
stack offers the less flexible bar only part of the height first; with the keyboard up the page is short, and the bar's
text was cut to one line with an ellipsis (the Liquid Glass start error, then the privacy line). Give the bar
`.layoutPriority(1)`, so the list, which scrolls, gives up the height, and keep a reason that must be read whole with
`.fixedSize(horizontal: false, vertical: true)`, as the BeautifulUI note already did.

## A filtered list landing keeps a held chat, and must keep what that chat shows (2026-12-03, #21412)

On a hub with several assistants the Agents list is the current assistant's (`RuntimeSessionLists.managed`), and its
complete landing (`landCompleteSessionList`) clears every row it does not list. `retainHeldSessionRows` (#8766) kept an
open chat of another manager, but only its own row: a launch onto such a chat, a notification or `-openSession`, lost
its space's other tabs as soon as the current assistant's list landed, and the strip showed one tab. It went unnoticed
because the order hid it. While the Agents list was built at launch its own load came before the hub's roster, so it
was unfiltered. #8581 left the list unbuilt until seen, and the filtered landing came after the socket's lists.
A filtered landing now keeps the held chat's space-mates of its manager too (`keepSpaceMates`). When something is kept
across a filtered landing for a view, keep everything that view reads around it, and test the landing itself
(`SessionListTests.aFilteredCompleteLandingKeepsTheOpenChatsSpaceMates`), not only the order it happened to come in.

## A held list row drags only with the menu's own preview (2026-12-06, #23285)

A SwiftUI `List` row with `.onMove` drags on a long press outside edit mode (iOS 18), and its `.contextMenu` can share
that press: the menu opens, and a finger that moves on drags the row instead. That handoff holds only when the menu
lifts the row itself. With a custom `preview:` (the sidebar's last-message card), a move after the menu opened stayed in
the menu, the release left it open and the row never moved; a probe of four setups at two hold times showed it
(`SidebarRowMenu` drops the preview on rows the user can arrange). Two traps in the UI tests that check it: XCUITest's
`press(forDuration:thenDragTo:)` at `.slow` moves once and then holds still, and when that move falls inside the menu's
opening animation it is swallowed (4 of 4 failed at one hold time, the same tries passed in another run); a steady
80 pt/s drag, which keeps moving as a finger does, moved the row 9 of 9 times at every hold. And a drag towards an open
menu (a row high on the screen opens its menu below it) slides over the menu's items, as any iOS menu does: drag away
from the menu. To see what a drag did, record it (`simctl io recordVideo` from a marker file the test writes, frames
with ffmpeg) or export the failing test's screen recording from its `.xcresult`.

## A `TimelineView(.explicit)` starts at its first date, not at now (#18249)

The expired prompt cache line over an Agent's composer was drawn in `TimelineView(.explicit([expiry])) { context in
if context.date >= expiry { … } }`, and showed right after a reply although the cache had an hour left. The first
`context.date` an explicit schedule hands its content is the schedule's first date, even one an hour ahead, so the
comparison was true from the first frame. Comparing the real clock instead (`Date() >= expiry`), or putting
`Date.distantPast` first in the schedule, drew nothing at first, but in a hosted probe on the iOS 26.0 simulator neither
was drawn again at the expiry, so the line never came. A `.task(id: expiry)` that sleeps until the expiry and then sets
state (as the web's timer does) shows it on time, and a later expiry restarts the task (verified in a hosted window
test). A view that must change at a moment in time: sleep to it in a task
keyed by that moment, and test the hosted view, since a check of the expiry logic alone passed throughout.

## Room for a bar drawn on the window: the page's own frame, not padding around it (2026-12-07, #24480)

The Tab Bar layout draws the bar on the shell (`ShellView`, an overlay on `AssistantDrawerLayout`) and the pages give it
room. Two ways to give that room both failed, and the test that was meant to catch it looked for the wrong element:

- `safeAreaInset(edge: .bottom)` on the page added the room inside a box that already reaches past the screen's foot, so
  the room landed off screen and the composer went with it.
- `.padding(.bottom, …)` around the page did the same from outside: the strip hands each page a frame of exactly its own
  size (`.frame(width: g.size.width, height: g.size.height)`), and padding around a fixed frame makes the whole thing
  taller than the room it is laid out in instead of making the page shorter — the page was pushed down past the screen
  (measured: bar 754…840, composer at 860, screen 874). Take the room out of that frame's own height.
- A bar drawn on the shell must not ask for the home indicator again: the shell's foot already stands clear of it, so a
  `window.safeAreaInsets.bottom` padding inside the bar left its symbols a whole indicator's height too high, with a
  dead strip under them. That padding belongs only to a bar whose own box reaches past the screen.
- The UI test held `app.textViews.firstMatch` for the composer, which matched nothing, so its "the bar clears the
  composer" check never ran while the bar stood over it. Hold a control by its own id (`shell-composer-field`), and
  assert the geometry (`XCTAssertGreaterThanOrEqual(bar.frame.minY, input.frame.maxY - 1)`), not just that both exist.

## The Swift token ratchet is not covered by the Apple guards (2026-12-07, #25087)

`PersonaTests/TokenRatchetTests.literalDesignValuesOnlyGoDown` counts literal design values per file
(padding, `HStack(spacing:)`, corner radii, hex colors, raw animations, font-level weights, fixed frames,
`Image(systemName:)`) against `apple/PersonaTests/TokenBaseline.json`, and lets a count only fall. It is a
**Swift** test, so none of the `scripts/test/test_apple*.py` guards run before a merge cover it: #25003
added two literal `HStack` spacings to a file whose baseline had none, every python guard passed, and main
stayed red until another lane noticed.

- Run it before merging any Swift change. The whole `PersonaTests` bundle costs a heavy-lock ticket, so for
  a pre-merge check replicate the test instead: its regexes are `TokenRatchetTests.metrics` and its counts
  are `TokenBaseline.json` beside it — run each regex over the files the branch changed under
  `apple/{Persona,Modules,PersonaWatch,Shared}` and compare with the baseline.
- Land **exactly** on the baseline. A count above it fails with "use Theme tokens"; a count *below* it fails
  too and asks for `TokenBaseline.json` to be deleted, regenerated and committed in the same PR, so a
  cleanup that happens to remove one more literal than planned turns into extra work.
- A token usually already holds the value: `Theme.Space.xxs` is 2 and `Theme.Space.flush` is 0, so the fix
  is the same layout written in the file's own vocabulary, not a redesign.

## Resting-frame screenshots miss every fault that lives in a transition (2026-12-07, #24480)

The iPhone's Tab Bar layout (#24480) was reviewed and approved from screenshots of screens at rest, light
and dark, on every page. Three reports came back from the first beta on a real phone, and all three were
invisible in such a shot:

- The old Assistant | Agents switch was drawn over the new bottom bar — but only while the strip slid
  (`ShellMovingBar` draws on `pager.moving || pager.lingering`), so a tester saw two navigations at once
  for the length of every switch and a resting shot never had both.
- A chat pushed over a place came up over a white band at the foot: the page's frame was `screen -
  tabBarHeight` at a place's root and full height on a pushed page, and for the length of the push the
  strip's own foot was uncovered. At rest, before and after, the page was exactly right.
- The strip kept the switch's order (Assistant, Agents) while the bar read Agents, Assistant, Messages, so
  tapping the leftmost place brought it in from the right. Both resting screens were correct; only the
  direction between them was wrong.

- **Shoot the frames between two resting screens.** `app.screenshot()` in a tight loop right after the tap
  is enough (ten frames cover a 0.3 s spring); keep them with `TEST_RUNNER_PERSONA_SHOTS` and look at them.
  A screenshot taken after `waitForExistence` is a resting frame by construction.
- **Assert the direction as a number, not as a picture.** `probe.shell`'s `position` is the slot the strip
  rests in, so "the leftmost place rests to the left of the one beside it" is one `XCTAssertLessThan` and it
  fails on the mapping itself rather than on a pixel.
- **A layout's order belongs in one place.** The strip is measured in slots and `ShellState.slot(for:)` is
  the only thing that knows the bar's order differs from the switch's; everything that slides, drags, draws
  or measures reads it, and `page` / `AppTab` / the routes never changed.
- **A frame that gives a bar its room may not change while something moves.** Animated from `height -
  tabBarHeight` to the full height as a chat was pushed, the page's content laid out for the height it was
  heading to while the frame was still short, so the composer hung below the screen's foot behind a bare
  band. Take the room and give it back in a `Transaction` with `disablesAnimations` (`ShellView.room`).
  A bottom safe-area inset on the strip is the obvious alternative and does not work here: each page hangs
  its own composer in a safe-area inset inside its own stack, which an inset applied outside that stack does
  not reach — measured, the bar sat at 788…840 over a composer at 813…834.

## An inset reserves room nothing in the shell reads (2026-12-07, #25371)

The Demo Mode strip was added over the whole app with `.safeAreaInset(edge: .top)` — the tool the room is for — and
still landed on the persona's face and the Assistant | Agents switch. A page draws its top bar as an
`.overlay(alignment: .top)` on the conversation (`AssistantView.conversationPage`), and an overlay aligns to its
container's edge, not to the safe area inside it, so the bar never moved.

This is the top-edge twin of the bar's room at the foot above: **an inset moves what reads the safe area and nothing
else.** Chrome over a shell whose bars are overlays takes its own room instead — `VStack(spacing: 0) { strip; content }`
at the root (`RootView.DemoStripAbove`) — which shortens the container every page is laid out in. Keep the stack in
place whether or not the strip shows, so turning the mode on does not rebuild the app under it, and draw the strip over
its neighbour (`zIndex`), because the page below is free to spread its background into the safe area.

## A UI test's row below the screen does not exist yet (2026-12-08, #26184)

The drawer is a `List`, and a `List` makes only the rows on screen. When the Separate layout's drawer gained more places,
the All Chats row slid below the screen, and three UI tests that waited for `sidebar-all-chats` to exist failed with
"no All Chats row". Nothing in the app had broken: a person scrolls to the row. The tests had passed only while the row
happened to fit. Wait for something that is always on screen (the Recent heading), then
`for _ in 0..<8 where !(row.exists && row.isHittable) { app.swipeUp(velocity: .slow) }`, and swipe back down before
looking for anything above. Look a heading up with `app.descendants(matching: .any)[id]`, not `app.buttons[id]`: the
fold's identifier is on its cell, so it is not a button.

The same day, #26012 reordered the tab bar and left `TabBarDrawerTests` asserting the old order of the drawer's places,
which read the bar's list (#26229). **When you change an order the app reads from one list, grep the UI tests for the
identifiers it orders** (`sidebar-place-…` as well as `shell-tab-…`), not only for the words.

## An answer's delivery states exist only while To-dos V1 is on (2026-12-08, #24893)

The answer states #25906 added (on its way: the asks route said `delivered: "pending"`; not reached: a 423 with
`recorded: true`) come from the held answer: `DecisionAnswers.answer` holds it in `TodoOutbox` and sends it through the
asks route only while `Hold.live` has a value, which needs `TodosV1.shared.isOn`. With V1 off, and it is off in every
build while `TodosV1.released` is `false`, the answer goes straight to `POST …/todos/{id}/accept` and the card says
"Answered" whatever the hub did with it. The Tasks page's ask card (#25381) and the To-dos page behave alike, so there
was no defect; the screenshots just could not exist yet. Three rounds of shots were spent before the mock's own log
showed `accept` every time.

- Before shooting an answer's outcome, check which route the mock received (its request log), not the pixels.
- A to-do answer reaches the asks route only with both: the hub's hello listing `todo_view` and `todo_asks`, and V1 on
  (`-showTodosV1 YES` in a DEBUG build, as `TodosV1AnswersTests` launches). With V1 forced on, the To-dos place opens
  the V1 list, so a launch argument aimed at another page there may not land.
- The release issue (#18023) carries the shots still owed, so they are taken when V1 ships.

## A `Task { … }` as a closure's only expression can be ambiguous (2026-12-08, #25687)

`EmptyStateView`'s `action: (title: String, run: () -> Void)` written as `run: { Task { await store.send(.loadNextPage) } }`
failed to build with "ambiguous use of `init(name:priority:operation:)`", and `Task { @MainActor in … }` did not help:
the closure's single expression is the `Task` itself, and Swift tries to match the `Task` value against the closure's
`Void` result. Give the action a method (`private func loadMore() { Task { await store.send(.loadNextPage) } }`) and pass
`loadMore`; a statement before the `Task`, or `_ = Task { … }`, also works.

## An identifier on a `DisclosureSection` replaces its rows' own (2026-12-08, #26282)

- `DisclosureSection` (`apple/Persona/DesignSystem/Disclosure.swift`) lays its header and its body out as rows of the
  section, so a modifier on it reaches every row. `.accessibilityIdentifier("model-config-advanced")` on Models' Advanced
  section was written onto the category list and Providers and Keys as well, and replaced their own
  `model-config-scope` and `settings-model-providers`: the UI hierarchy listed every row of the open section as
  `model-config-advanced`, and the tests looking for those rows failed with the section open. The outer identifier wins.
- Name a fold on its label (`label: { Text("Advanced").accessibilityIdentifier(…) }`), as the purpose editor does; the
  header's button takes it from there. A UI test that finds a row inside an identified section only by its words (as
  `ProviderKeyReferencesUITests` does under the provider wizard's Advanced) is a sign of the same override.

## An empty view in front of the pages hides them from VoiceOver (2026-12-09, #26471)

Pinning pages to the tab bar added two views to the shell's page chain in `ShellView`: an overlay holding a
`ForEach` of the pins' pages, and a `.background { Color.clear.onChange(…).accessibilityHidden(true) }` that told the
shell which pins to show. With nothing pinned both drew nothing, and both still stood in front of the pages for
accessibility: XCUI reported every Agents row and every More card `isHittable == false`, while a tap at the same
coordinates still landed. That is VoiceOver's view too — a person using it could no longer reach the rows — so it is a
broken page, not a fussy test.

- **Follow state with a modifier, not a view.** `.onChange(of: …, initial: true)` on the chain adds no element; a view
  that exists only to run `onChange` does.
- **An overlay that has nothing to draw must produce nothing.** Compute what is on screen first and emit the
  `ForEach` only `if !drawn.isEmpty` — the rule More's overlay already kept (`ShellView.moreOverlay`), which is why it
  never caused this.
- **Never "fix" it in the test** by tapping coordinates: `isHittable` is the assertion that caught it.
- Find it by bisecting, not by reading the tree: run the same tests on a clean `origin/main` build (they passed), then
  one build with only the new views taken out (they passed again).

## A before/after swap script restores from HEAD: commit first (2026-12-08, #25697)

The "before" half of a before/after pair swaps the touched files back to the merge base
(`git checkout <base> -- <files>`) and restores them on exit with `git checkout HEAD -- <files>`. Run with the change
still uncommitted, the restore wrote HEAD — the branch without the change — over the working tree and the work was
gone. Commit before starting such a script, and give the script a guard of its own: refuse to start while
`git status --porcelain -- <files>` is not empty. Swap every file that names the change's new API, tests included: a
test left behind fails the merge base's build (`has no member 'moreSlot'`).

## A probe field added for a feature must decode from a build without it (2026-12-08, #25697)

The UI tests' mirror of `probe.shell` (`ShellShown`) gained `var more = false`. A non-optional field with a default is
still required by the synthesized `Decodable`, so against the merge base's app — which sends no `more` — the whole read
failed, `app.shellShown` was nil, and the before half of a before/after pair stopped at its first assertion with no
frames. Make such a field optional behind a computed accessor (`private var more: Bool?`, `var isMore: Bool`), and take
a burst's first picture before its first assertion, so one test file takes the frames for both halves.

## One flag for two queue controls hid Send Now from agy (2026-12-10, #27885)

`Session.steersQueue` gated both Send Now and Move Up / Down, and hard-coded "a Claude Code in a terminal pane", so
an Antigravity CLI or Codex pane never got Send Now on iOS although its node said `capabilities.queue_send_now: true`
and the web offered it. Reading the capability alone would have given agy Move Up / Down as well, which its node refuses
(`queue_edit: false`). When the node advertises a control, read that capability first and keep the agent guess only for
an older node that omits it; when one client flag stands for two controls the node grants separately, split it
(`steersQueue` for Send Now, `reordersQueue` for the moves) before widening either.

## A system call outlives the call that asked for it, and the app's process (2026-12-10, #28350)

A call hung up before it connected left LiveCommunicationKit's call UI up (the in-call screen, the Dynamic Island) with
an End button that did nothing, past a force-quit, until the phone restarted. The app's own call was over; the system's
conversation was not, and nothing was left to end it. Three things lined up: an ended report waits until the system
lists the conversation, and was dropped with the call 2 s after it ended; a Hang Up before the Start asked the system to
End a conversation it did not have; and after a relaunch the app made no `ConversationManager` (only the next call made
one, #9264), so the system UI's End reached nobody and nothing ended the leftover. Keep a ledger, on disk, of the
conversations the system may still hold (in before the Start or the ring, out on `left`); after a call ends, and on
every launch and return to the front, end what no live call of ours has (answer its pending actions, report it ended,
ask for End) and, if the system still holds it a moment later with no call on, `invalidate()` the manager (cut its
handler first) and make a new one for the next call. A launch with an empty ledger still makes no manager. Persona has no
Live Activity for calls: the Dynamic Island there is the system's call, not an activity to end.

## A filling picture widened its page, and a banner kept its slot under the status bar (2026-12-13, #30533)

- **A picture that fills a box is larger than the box.** The call avatar's video and poster, drawn in a `ZStack` under
  `frame(maxWidth: .infinity, maxHeight: .infinity)`, widened the whole Full Screen page past both edges of the screen (the
  frame alone grows with a wider child, as above). Draw such a picture in an `overlay` of a view that is sized by its offer
  (the box's backdrop) and clip it; and put a full-bleed picture behind a page as the page's `background`, so the page keeps
  its own size.
- **`ignoresSafeArea(edges: .top)` on a stack's first child draws it higher but keeps its slot.** The Side by Side banner
  reached up under the status bar, yet the words under it started a status bar's height lower, leaving a gap. Give the stack
  a clear slot of the banner's height and draw the banner as that slot's `background`, ignoring the top safe area.
- Both showed only in a screenshot; the layout tests passed. Look at each mode before calling a layout done.
- **`accessibilityHidden(true)` did not hide a SwiftUI `Button` drawn at opacity 0 inside an overlaid `ZStack`.** The round
  head hidden under the video stayed a second "Interrupt Voice" button beside the box's own (the real-path UI test's tap
  found two). What held: one element decided with the pictures over the whole box, the box's contents hidden as a whole,
  and the inner button losing its button trait (`accessibilityRemoveTraits(.isButton)`) and taking its own identifier.

## An extension page cannot attest to a tap (#31301)

An isolated WebKit content world can see the DOM event that page scripts see, while keeping its native message
handler private. Check the trusted click in that world during dispatch and spend it once. A Boolean in the guest
message or a recent timestamp would let a scripted action claim the same tap. Exercise both sides with a real
XCTest tap on the page and a scripted `button.click()` that must never reach the action endpoint.

## iOS Settings has no Notifications switch until the app asks (2026-12-15)

iOS Settings › Persona shows no Notifications row until the app has called `requestAuthorization` once. A page that
treated `.notDetermined` like `.denied` said notifications were off and deep-linked to iOS Settings, where there was
nothing to turn on; once the main screen's ask was closed, nothing could show the system's prompt any more. Treat never
asked apart from denied everywhere: the page offers Turn On (`NotificationSettingsView.permissionCard`), Background Push
says Not Turned On, and the main screen shows no outage notice (`PushHealth.status`). Read the push route only once the
device has registered (`PushRegistrar.refreshRoute` waits for an APNs token and no registration on its way): a
never-asked device has none, and the read records a missing route that shows as an outage the moment the user allows.
The first Allow also forgets a missing route read before, which an older version's Settings page wrote.

## A page without its doctype first is as tall as its window (#41217)

WebKit lays a document out in quirks mode when anything stands before its doctype, such as the policy's `<meta>` that the HTML
cards' sandbox puts first. Its body then fills the window: a page of 310 px in a web view of 640 measures 640, and the card had an
empty half. A table's text also falls back to 16 px. `SandboxedHTMLView(standards: true)` puts a doctype before the policy; the
height is then the root element's, which has the body's margins in it. A web view's process can also take seconds to start (18 on
a hosted simulator): count what a page should do in time from `onStart`, not from when the view is made.

## A layout owner that leaves takes its capabilities with it (#28869)

When the assistant that keeps the public layout goes away, `features_changed` (or a hello) still names it as the owner but
lists none of its `ui_placements_*` features. `UIPlacementReader` must not take that as a different view: it keeps the last
layout on screen, read-only, and compares the view again when the owner is back. Test it with every placement feature, not
only `ui_placements_v1`: with that one alone nothing about the view changes, and the reset does not show.

## Medications are read per object (#70)

`HKUserAnnotatedMedicationType` and `HKMedicationDoseEventType` never go into `requestAuthorization(toShare:read:)`, however
convenient `HealthTool.readTypes` looks. HealthKit raises an Objective-C exception ("Authorization to read the following types is
disallowed") that Swift cannot catch, and the app exits. `PhoneToolsTests.medicationTypesNeverGoInTheBatchAuthorization` pins this.

- The async form of `requestPerObjectReadAuthorization` throws when the user closes the list without choosing, because the completion
  reports `success: false` with no error. Use the handler form and throw only when an error comes back.
- Its header and Apple's page say the user is always prompted again. In the iOS 27.2 simulator they are not once they have
  answered the list, Allow or Don't Allow alike: the handler gets `success: true`, no error, 3 to 5 ms after the call, and no list
  appears. An iPhone with iOS 27.2.1 also showed no list, and success came within a second. A button that only calls it looks dead from
  then on. Tell the two apart by the time taken, and name the way in iOS Settings. An empty simulator hides this, because with no
  medications in Health the (empty) list does come up every time: add one in the simulator's Health app first.
- An app cannot create `HKUserAnnotatedMedication` or `HKMedicationDoseEvent` objects. The tool reads them through a small store protocol
  and its tests use a fake, so check the real queries on a device.
- `HKHealthConceptIdentifier` has no text form. A dose finds its medication by the identifier object, and the tool's `id` is a hash
  of its secure-coded archive.
- `HKMedicationConcept.h` omits `API_AVAILABLE(ios(26.0), ...)` on `HKMedicationGeneralForm` and all 18 `HK_EXTERN`
  `HKMedicationGeneralForm*` constants. Referencing `.capsule`, `.tablet`, `.unknown`, etc. in any iOS 18.6-deployment target
  (app or unit tests) emits non-weak undefined `_HKMedicationGeneralForm*` references against `HealthKit.framework` and aborts
  launch on iOS 18 in `dyld4::prepare` (`DYLD 4 Symbol missing`, #50041). Resolve the real `NSString` constants from
  `HealthKit.framework` at runtime with `dlsym` (`HealthKitMedicationStore.formSymbols` / `healthKitStringConstant`), and
  keep direct references out (`scripts/test/test_apple_compiler_traps.py`).

## Work the chat repeated on the main thread while scrolling, switching and typing (2026-12-31, #51157)

- Sentry writes each finished transaction, and its profile, to disk on the thread that finishes it. `SDKOperations.Live` finished
  `chat.scroll` and `chat.switch` on the main thread, so every scroll that came to rest did file I/O there (`SentryFileIOTracker`
  frames in the scroll's own profile). Finish transactions on a utility queue, as `app.data` already was.
- An environment value is compared on every update of every view that reads it. A dictionary of structs with arrays compares
  all of them; give such a value a revision and compare that (`ReplyUsageMap`).
- Each Persona conversation is a new `ChatView` (`.id(visit)`), so per-page caches in `@State` start empty on every switch.
  Projected lines that should survive a switch live outside the page (`ChatLinesSwitchCache`), keyed by everything the page's
  own cache compares plus the store's identity.
