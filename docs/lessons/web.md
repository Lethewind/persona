# Lessons: web UI and interactions

## Joined Tailwind classes do not override each other (#51485)

`cx(base, className)` joins classes, it does not merge them: with `text-[12.5px]` in a primitive's base and `text-xs` from
the caller, both apply and the one later in the generated stylesheet wins, whatever order the call wrote. A primitive
that takes a `className` drops its own size when the caller names one (`textSize` in `web/src/ui/atoms.tsx`). A class
nothing defines (`text-danger`) fails silently the same way: it draws nothing, so the font ratchet now refuses one.

## Check side panel navigation with real input (#51276)

Chromium can run a microtask between a window capture listener and React's delegated click handler. Clearing the
panel trigger there lost Back for both pointer and Enter activation. A scripted `element.click()` kept the JavaScript
stack busy through both listeners and hid the bug. Check the event's dispatch phase and exercise the actual button
with Playwright. Also check a stopped event followed by an unrelated open before the next microtask.

## Hold sidebar scroll across transit routes and async redirects (#50068)

- Sidebar links to tasks and to-dos navigate through `/todos`, which `TodosSplitGateBody` replaces with `/tasks/...` or
  `/personal-todos/items/...` on split hubs. Leaving `sidebarActiveKey` on `"todos"` during transit flips the active key
  `"tasks" -> "todos" -> "tasks"`, flashing the top-nav highlight and re-triggering `useSidebarGlide` to scroll back to the
  top. Map split transit routes to their destination sidebar key using read-only roster/store state (`useTodosSplitReadOnly`,
  zero fetches).
- A fixed 2 s `holdSidebarScroll` expires when `readPersonalItem` takes longer than 2 s before redirecting to Personal
  To-dos, yet an unbound re-armed hold (or a direct `tasks` open) can also leak onto a later `⌘K` or direct link within
  the 2 s window. Bind the hold to its `nav-stack` entry on initial open and again on the replaced destination inside
  `carrySidebarTodoScrollHold`, clearing the hold as soon as any later navigation leaves that entry.

## Keep loaded Agent groups when the sort order refreshes (#51341)

Archiving a session refreshes pins and mutes. Even identical values can produce a new comparator. Rebuilding
every open section on that change briefly emptied the list, so Chromium clamped the scroll position and the
second page disappeared. Update the order with `setPresentation` and test that a focused neighbor on the second
page survives the removal and refresh. Checking the final first page alone misses the jump.

## A single edit and a replaced layout have different undo lifetimes (#45093)

The second edit advances the protected undo revision. Keep the last displaced Web choices in the owner's row so
reloading or editing from another browser cannot lose them. Test both widths after two edits and two swaps.
An older server can return a protected undo without retaining the displaced layout, so confirm recovery from
the negotiated template read for the saved revision before displaying the message.

## A browser download can be declined silently (#42118)

- In Share as Image the same click on a download link returned normally both when the browser wrote a PNG and when it
  declined the file. Report that the image is ready. Keep the PNG until the preview changes so a second click can
  use the finished image immediately, even when rendering outlasted the first gesture.
- Test with downloads denied as well as allowed. Decode the thumbnail and check its dimensions, then change a mask and
  check that the old URL is gone. A mock that checks only that the renderer ran misses both failures.

## A task's plan says how it started, not what it does now (#40216)

- A row from `GET /tasks` has no `view` and no Agents, but its `phase` says what the task is doing. A task keeps the
  plan that started it, so a reader that finds the plan and no Agent calls finished work "Starting". `startInFlight`
  asks the phase first; use it, and do not test `plan_id` or the plans on their own.
- Test a list against the same tasks written both ways, with their old plans still on the page
  (`narrow-task-rows.test.ts`). Without the plans the wrong rows look right.
- The manager counts In progress and the web draws the rows it does not list at the foot. When the two file a task
  differently, the number and the rows disagree, so add the case to `spec/fixtures/entries/tray/cases.json`, which both
  sides replay.

## Release older messages where nobody sees it (#41697)

- A followed chat was cut to its newest 128 items at every batch. Scheduled checks are no turns, so after one or two of
  them the cut fell inside the exchange before: its card went (it is older than the first item left) while its answer
  stayed. The rest was often under 300 px above the view, so older pages loaded by themselves, and the next batch cut
  them off again. The two rules were right one by one and fought each other on the screen.
- Cut only by whole exchanges, and leave a view's height and those 300 px of them above the newest one (`viewsDown`).
  When that cannot be, keep everything: a turn of 2,000 folded steps costs no more per batch than cutting did.
- Ask the page which message has a row, and take the next older one when it has none. Working that out from the items
  missed one kind after another: a picture before the words, a picture alone, view errors, a message taken back.
- Do not measure from the scroll position or the end. The answer being written shows its latest words only: a long
  progress note made everything above look far away, it was cut, and a short note a moment later left the chat short.
- Release some at a time (64 items). One exchange out for each one in kept a tall chat at the 24 rows where it changes
  between a window of rows and all of them, and every change draws the rows on the screen anew.
- Test it by what the reader sees: the list of rows must not change at all while the answer goes on
  (`e2e/ui/chat-follow-window.spec.ts`).

## Take only what changed when a chat's history gets a new token (#41375)

- The newest page was compared with the loaded rows as a whole, and one differing step in its last turn threw all of them
  away: someone reading far above was put at the end, with everything they had opened gone. Compare line by line, keep what
  comes before the first difference, and join only at a message that is the same in id, line number, time and words.
- Test a join against what the new history says, row by row, over random histories
  (`transcript-reconcile.tail.test.ts`): a line twice or a line lost hides easily in hand-written cases.
- Reading the new history back to the reader belongs inside the read of its newest page, before the page is handed on:
  what the socket brings meanwhile is still collected, and another change of the history drops the whole read.
- Names of opened rows are built from ids and line numbers (`work-turn-seg:<id>:work`, `work-<line>.<block>`). A key made
  of a line number that found no place has to go, or it opens whatever has that number now.
- A scroll that did not move sends no event, so an anchor that is refreshed by scroll events keeps the old names when
  the new history is as long as the old one. Take it anew where the rows are put back.

## A chat's rows become a window without moving the reader (#41633)

- React takes old rows out before it puts new ones in, and Safari's engine lays the page out in between: the scroll is
  cut to 0 and stays there. Read it in a layout effect's cleanup, which runs before the rows go, and write it back in
  the layout effect of what replaces them (`views/chat/virtual/row-swap.ts`).
- A scroll written to keep a row in place is not the reader's. Whoever writes it also moves the baseline of the anchors,
  or the next layout takes it for reading on and gives it back.
  What the reader scrolled just before, with no event yet to tell, has to move the anchors too, or it is given back.
- "Did not have to move" and "could not be placed" are different answers. Only the second may fall back to the
  difference in height.

## Two saved parts of a chat are joined only where they meet (#42166)

- Opening the main chat starts three things: the last turns from `localStorage`, the older ones from IndexedDB, and the
  hub's answer. When the hub was first and the chat had moved on by three turns, its newest page took the place of the last
  turns, and the older ones were then put in front of it. The turns between were gone, and scrolling up asked for nothing.
- Write down for each order in which such parts can come in what is on screen after it. The case that was right had been
  tested; the other order had not.
- The next message is not on the next line of a record. Ask the source where its answer starts (`from_seq`), as the iPhone
  does, instead of working it out from the first message.
- What was saved wrong stays wrong, and no part of it can be singled out as right: "its newest two turns" already reached
  over the hole with background rounds between, which the hub counts and the page does not. Read such a copy, and build
  nothing on it.
- A mark that is only written when true is lost when it is false. Let a copy without the mark be the one not trusted.
- "The first row" has two answers while a replacement is not drawn yet. A page asked for before the old one was put in
  front of the new rows, with a hole between. The hook knows the new first row before React shows it; ask for that.
- A request held back needs someone to make it again, and at the right time. Going to the top before the newest page was in
  asked for nothing. Asking as soon as the first read had failed was wrong too: it failed as well, and its pause then
  covered the moment the hub was back. The newest page is also read again as the connection comes, which fell on the same
  moment one time in two on a busy computer: a link tried three times in a row at once, and gave up.

## With reduced motion, a new height counts only from the next frame (#42002)

- `styles.css` shortens every transition to 1 ms with reduced motion, and it says so for every element. One that has no
  transition of its own gets one on all its properties, so a height set in a commit is still the old one when a layout
  effect measures it or scrolls by it. The scroll that keeps the reader's place was cut at the old end and stayed there.
- What script lays out and measures in one step sets `transition: "none"` itself, on the box and on what is placed in it.
  With the box alone, a message jumped to moved by all that the row above it grew. With the rows alone, the scroll was
  still cut.
- The chat's window cases ran without reduced motion, and the one that ran with it failed only on a busy machine. Run a
  case for anything measured in a commit with reduced motion on (`e2e/ui/chat-virtual-scroll.spec.ts`).

## Saving a chat copies what is new (#39469)

- A chat at work is saved for switching back about once a second. The save sent all of it (up to 2,000 items) through
  JSON and walked the result to measure it, in the page's main thread, and over 4 MiB it did so for about eleven tails to
  find one that fits. In three chats side by side it became the most expensive thing the page did.
- `cleanCacheItems` and the size counts now keep an item's copy and its size with the item (`WeakMap`), in memory and for
  IndexedDB. That is safe because items and their copies are never written to: whoever changes one makes a new object.
- An idle callback is no excuse for work that grows with the page: with a timeout it runs in the middle of typing, and
  once it has begun nothing can interrupt it.

## An overlay over the macOS titlebar drags the window, whatever its z-index (#32694)

Under the unified titlebar the window's top 44 px is a drag region (`-webkit-app-region: drag` on the sidebar's
`::before` and the main headers), and Electron builds that region from `app-region` values without looking at what is
stacked above them. A `fixed z-50` popover tall enough to reach the strip had its title covered by the traffic lights
and its close button moved the window instead of closing it. A placed overlay keeps its top edge below
`currentMacTitlebarInset()` / `--mac-titlebar-inset` (lib/mac-chrome.ts) and scrolls what does not fit; `placeMenu` and
`placeSubmenu` do this for their callers. styles.css also marks dialogs, menus, listboxes and tooltips `no-drag` while
windowed, for any that still end up there. `no-drag` alone fixes the click but not the covered title.

## Test local module loading separately from Electron request filtering (#31301)

Electron 45.3.2 executed the opaque guest's `blob:null` imports without an `onBeforeRequest` event. A working
page alone therefore cannot prove that the session policy accepts those scripts. After building Desktop and Web,
run `node web/e2e/extension-web-bundle.mjs <loopback Web origin> <screenshot directory> electron` against the Web
preview. It checks execution and replays the actual import map URLs and frame through the policy. The page's CSP
stops fetch before Electron sees it, so a separate sandboxed frame without CSP verifies cancellation by the session.

## WebSocket admission precedes the first message (#30851)

The browser cannot set the app's HTTP headers on a WebSocket. Put the Web platform and both protocols on the
upgrade URL; `client_hello` is too late. A rejection also starts with `hello`, but carries only the version, build
and protocol contract. Do not announce a live connection or start reads while waiting for its error or close.

## A link box belongs in a link bar (#29513)

`.share-link-box` (ui/share-tokens.css) sizes itself as a flex item of a row (`flex: 1 1 16rem`). Put straight into a
column (a link row, a stack) that basis becomes a 16rem height, and an invite's one-line link drew as a tall grey
block. Wrap it in `.share-link-bar`, which is the row it was written for. Likewise `.share-buttons > button` takes the
44px touch height: a dialog footer's buttons go in `.share-footer`, which puts them back to the 32px of `Button`.

## Live totals can precede the first snapshot (#26180)

A settings push can arrive while the initial assistant request is pending, before there is an assistant object to
update. Keep the manager-scoped push revision independently and apply it over any response whose read started
earlier; clear it with account state. Testing only a mounted sidebar misses this ordering. Older responses can omit
`manager`, so use the established built-in manager identity rather than a new fallback.

## A suffix Range on an empty file is a malformed 206, not a failure (#28980)

The hub serves files through Go's `http.ServeContent`. For a 0-byte file and `Range: bytes=-N` it answers `206` with
`Content-Range: bytes 0--1/0`, `Content-Length: 0` and no body. Background tasks read a command's output that way and
showed "Couldn't load output" for every command that had printed nothing yet. Accept exactly that answer, with no
body, as empty output; a server that ignores Range and every other malformed range still fail. The mock hub
answered such a file with `416`, so screenshots and UI tests could not show the bug: make a mock answer what the hub
answers, not what a range handler ought to.

## Resolve source references before sending file paths to a node (#28699)

Markdown encodes Windows backslashes as `%5C` before the URL transform runs. Test the rendered link, not only the
path helper. Decode a supported Windows file URI into a drive path, remove a literal `:line[:column]` before URL
decoding, and carry the line separately through the file panel and its nested Markdown links. An encoded colon in
a filename is not a source suffix. Keep `file:` acceptance scoped to a known machine or file viewer, and reject
remote URI authorities; a file on a remote node must never launch an editor on the browser's computer.

For POSIX file links (#30460), check both the rendered destination and the click. A styled label can survive
after the Markdown URL filter drops its target. Convert local file URIs only for links in machine-backed views.
Keep the path encoded until path resolution and leave automatic image loading and shared content unchanged.

For linked video (#30495), the click can precede both the preview and its signed URL. Keep playback intent
outside the remembered panel. Consume it once when the matching video mounts, and discard it on navigation.
An autoplay attribute would also apply to restored panels and to sources refreshed after the user paused.
Match the click against the requested path (#30510). The node can expand a home directory shortcut in the
returned path, which is the right path to stream but may differ from the selection.

## Prove a command read-only on the server, not with a page tokenizer (#27351)

The approval card's read-only title and one-click Allow came from a regular-expression tokenizer in
`lib/approval-action.ts`. Any shape it could not read, such as `2>/dev/null`, `2>&1` or `< file`, fell back to
"unknown" and the second confirmation, even for a pipeline of `find`, `sort` and `head`. Widening the regex would
only move the edge. The manager now proves the command with a real shell parser (`server/internal/shellread`) and
sends `read_only_command`. The page follows the flag for what it cannot read, but keeps its own classification
wherever it recognizes an effect (`rm`, `git push`).

## Keep both assistant owners in conflicting Settings links (#27231)

A Settings action can name its source assistant while its destination names another. Keep both claims in the
URL and show the conflict before mounting the catalog, its scope bar, or extension discovery for Settings
search. Rebuilding the unresolved link from the parsed view loses the conflict on reload and opens the current
assistant's list.

## Wait for the sidebar to finish opening before scrolling to a row (#27217)

An expanding sidebar can clip its full-width layer while the list inside already reports valid row geometry.
Use the shell's transition state to resume row scrolling after the opening commit, including when reduced
motion skips the transition. A list's own transition events cannot report that its outer column has finished.

## Where a sticky heading is now is not where it will stick (#41518)

`getBoundingClientRect` gives a sticky heading's place at this moment: the list's top while it sticks, further down while
its group has not come up yet. That answers "is this row covered", not "where can this row go". `revealSidebarRow` took
the bottom of a heading past the list's lower edge as the start of the free space, found none, and left the first row
under it at that edge, just out of view, on every later try too. For a place to scroll to, add up the heights of the
headings that will stick over the row. Test with the row's heading below the view, at its edge and above it, not only
with one that sticks already.

## A box that scrolls itself needs every ancestor to stop growing (#27121)

Personal To-dos put the shared calendar in a page container with `overflow-y-auto` and a child without `min-h-0`, so
the day's 1,152 px axis stretched the page instead of scrolling inside its own box. Nothing looked broken in a test:
the calendar's `scrollTop = …` (open at the moment or the first to-do) silently hit a box with nothing to scroll, the
day opened at 0:00, and its head and All day row scrolled away with the page. A view that scrolls inside itself (an
axis, a board) needs `min-h-0` on every flex ancestor and no scrolling ancestor; check it in a browser by comparing the
inner box's `scrollHeight` with its `clientHeight` after the page loads.

## A child that reaches out of a scrolling box needs that much padding in it (#31584)

The box over the chat's composer scrolls (`overflow-y: auto`) and pads 4 px for its children's shadows, taking the
padding back with a negative margin. The tray entries' row in it scrolls sideways, so it clips too, and #24591 made it
pad 6 px for the capsules' touch area, also taken back with negative margins. Its border box then reached 6 px past
its row, 2 px past the outer box's padding. That is scrollable overflow, so whenever the row was the box's last child
the box scrolled by 2 px and drew a scrollbar beside it (always shown with classic scrollbars). Nothing in jsdom sees
it. When a child pads and pulls back inside a box that scrolls, the box needs at least that much padding on that
edge. Write the pairing next to both numbers and check in a browser that the box's `scrollHeight` equals its
`clientHeight` (`web/e2e/ui/dock-scroll-box.spec.ts`).

## Apply Markdown rendering limits to blocks (#26219)

An oversized card can make a reply exceed the parser's budget even when its prose is short. Split card fences with the Hub's
scanner before parsing, keep their original ordinals even when a card fails, and exercise prose on both sides of the oversized
block. Bound highlighting separately so a code block keeps its controls when coloring would cost too much.

## Keep a scroll position while scrolling, not on the way out (#25359)

A view that saves where it was scrolled in an effect's cleanup reads a detached element: React runs passive cleanups
after the DOM is gone, so `scrollTop` is 0 and the saved place is the top. Record the position as the user scrolls
(rAF-throttled, `useKeepScroll` in `views/session/files/FileView.tsx`) and only write the last one on the way out. Rendered
Markdown with `content-visibility: auto` changes its block heights as they come into view, so keep its place as a block
and an offset into it, never as a pixel `scrollTop`.

State moved from React into the panel descriptor (`lib/panel.ts`) so it comes back with the panel: an outside open
(the chat opening the same edit again) replaces the descriptor without it. Keep it in React too and mirror it into the
descriptor (the Changes panel's scope), or the outside open silently resets what the user chose.

## Clamp Markdown to whole lines, never to a height in `lh` (#23466)

A relayed message folded its Markdown body with `max-height: 3lh`. A paragraph's margin pushed the third line across
that height, so the folded card showed the top half of a line, with a bare "Expand" word under it. Clamp rendered
Markdown with `-webkit-line-clamp` on the block that holds it (it counts lines across the paragraphs inside), measure the
cut with `useClamped`, and fold with the shared `DisclosureButton kind="full"`. A height cut is only safe for one plain
paragraph at one line height.

## Queue acceptance must not drop pre-echo handoff continuity (#22388)

Deleting local `pending`, outbox, and `message_send` tracking when `QueuePanel.onAccepted` sees a queued send leaves a
5–10s blackout window once the server shifts that entry out of `Session.queued` and before the next turn echoes
`client_msg_id`. Keep the entry tracked as `queueAccepted` in the queue slice, partition render ownership
synchronously (assigning remaining `ownQueued` slots from the newest tail so FIFO dequeue releases the oldest head), and
promote dequeued entries to `handoff` bubbles with `Processing` feedback until `items` echoes. Keep explicit user
`Delete`, `Pull back`, and `Interrupt` separate (`removing`) so cancelled entries never resurrect on queue clear, only
mark `removing` once an authoritative queue edit actually starts (never blocking deferred in-flight POST deletion), keep
`flight.accepted()` so late HTTP failures after `Session.queued` admission never invent failed bubbles, and check
`backgroundEnded` before putting background-round sends into silent queue mode.

## A terminal already opened owns its connection state (#19589)

A pane inventory read can fail while keeping its cached layout, and a session refresh can briefly project a live
Agent as history. Recomputing the active view from either answer unmounted xterm, exposed Chat, then rebuilt the
terminal when the metadata recovered. Keep the opened terminal mounted until the user leaves it; let its feed show
a disconnect. Test the real ChatView across inventory loss, capability loss, recovery and an explicit switch to Chat,
asserting the same terminal element survives. An explicit `view=term` cold visit stays on Terminal unavailable until
capabilities arrive, rather than silently showing Chat. This preserves presentation, never grants input authority.

## Repository evidence has one identity across sources (#21008)

A registered link and a PR snapshot can describe the same repository item even when their kind, computer or path
metadata differs. Deduplicate that identity before rendering products; choose the latest dated observation and preserve
terminal merge facts. Keep report query strings distinct. A failed image thumbnail keeps its file-preview action and
one caption, following the existing document-card fallback, rather than exposing broken-image alternate text.

A manager handler is not reachable through the hub until its pattern is in `assistantwire.Routes`. Register evidence
refresh beside criterion review, keep its route-scope snapshot full-device-only, and test the real hub-to-manager
relay as well as the manager handler. A component refresh test alone cannot catch a missing relay registration.

Evidence IDs and observed states belong to the wire schema: use shared `x-id` definitions and a named closed state
set, then regenerate the Go and TypeScript contracts. Check legacy JSON bytes, omitted fields and unknown future
observation round trips before updating callers; adding a weak-type exception does not repair the contract.

## Worktree creation must not require a secure context (#21315)

LAN HTTP pages have `crypto.getRandomValues` but may not have `crypto.subtle`.
Credential-partitioned worktree receipts must use the same SHA-256 bytes on HTTP and HTTPS;
a weaker hash or a shared fallback partition breaks recovery or credential isolation.
Test creation with SubtleCrypto absent, then reload under HTTPS and recover the same receipt.
Verify the fallback against standard SHA-256 across UTF-8 input and block-padding boundaries.

## Inbox handoff previews need their item identity across a reload (#20746)

A main-chat handoff can reach the queue with a hub-added Inbox write-back context before the submitted payload.
Match the wrapper's item and the full submitted payload, one preview per queue occurrence. Preserve the item ID
when saving the preview, so a page reload while the handoff is queued still shows a single entry.

## Importing the store must not read storage (2026-12-01, #19641)

`lib/store.ts` built its initial state with `isTemporaryViewSession()`, which read the persisted credentials first.
Vitest's Node environment has no `localStorage` (`vite.config.ts` turns Node's own off), and about 250 Node test files
import the store through some module, so 228 of them failed before running a test. A run of the changed files alone
(jsdom ones) did not show it.

- A value the store computes at import reads the cheap, guarded source first (`getTemporaryViewToken`) and touches
  `localStorage` only when it decides the answer.
- A new import-time call into `lib/api` also breaks partial `vi.mock("./api", () => ({ … }))` factories
  (`links.test.ts`, `PathLinks.test.tsx`): add the export to them.
- Before merging a change to what `store.ts` or `api.ts` run at import, run the Node test files that reach the store,
  not only the files the change touches.

## A clamped scroll at the end is not the reader leaving it (2026-12-01, #19453)

The chat ended following when a scroll event moved the offset up while a press on the view itself was held (a scroll
bar drag). That press often gets no `pointerup` (a scroll bar press, `pointercancel`, a release outside the window), so
the flag stayed set, and the browser clamping `scrollTop` when the content got shorter (a work group folding, the live
line ending) read as a drag up: the reader sat at the end and the next message landed below the view.

- Decide "left the end" from where the view is after the event (`gap > REPIN_AT_BOTTOM` in `leavesOnScrollbarDrag`),
  not from the direction alone: a clamp leaves the view at the end, a real drag up does not.
- Do not compare heights between the scroll event and the size observer to spot a clamp: the observer runs in the
  frame the content shrank, before the clamp's scroll event is dispatched, so it has already seen the new height. A
  test has to call the observer first (`ChatView.follow-shrink.test.tsx`).

## Inline marks and click-only modules on the first screen: measure each move (#18057)

The first screen went 4,270 B over `FIRST_SCREEN_BUDGET` in ja from four features. Moving their code behind
`lib/on-demand.ts` gave back very different amounts, measured with the build's own count on one base: the approval rules
of a "Needs you" row −1,360 B (with `lib/command-prompt.ts`, so the chat's cards ask `isCommandPrompt` without the rest of
`lib/command-ask.ts`), an avatar's vendor and engine tables −521 B, a single Agent menu's layout −63 B. NavPageIcon gave
nothing: it already loads its artwork on demand, and what is left is the sidebar passing the icon's address. The shared
helper cost 80 B on its own, so it pays only once several loaders use it. The largest win was not code: six Agent marks and
two connector marks that Vite inlined as data URIs (under `assetsInlineLimit`) were about 3.6 KB of every first screen;
as `?no-inline` files they load beside it. Such a mark keeps its final box from the first frame, so nothing moves when the
file lands, and falls back to its letter or generic icon on a failed load (`ui/mark-file.ts`); a mask cannot report a
failure, so a probe `Image` asks for the file once a page. Tests that open a menu or read an avatar right after rendering
load the module first (`agentMenuLayout.load()`, `avatarParts.load()`, `approvalRules.load()`), and one test per loader
checks what shows before it is in. React 19's `renderToStaticMarkup` puts an image preload `<link>` before an `<img>` of a
file, which a test reading the first tag has to skip.

Moving a module off the first screen can push the idle tier over `IDLE_TIER_BUDGET` instead (#18099): an idle
`lazyPage` (the palette) that imports it now counts its chunk. #18087's `lib/shortcut-catalog.ts` added 640 B there.
Give the idle page a module with only what it reads (`lib/shortcut-labels.ts`): files under 1 KB count raw bytes, not
gzip, so every name it does not need costs. Read the idle line of the build after any first-screen move.

A fix inside a module an idle page bundles fails every build once the tier has no room left (#20587): #20410's Unicode
case folding in `lib/file-find.ts` added about 250 B to the palette's chunk when the tier had under 120 B of room, and
`vite build` failed on `main` from then on. Code an idle page needs only once it is open (the palette's file matcher and
the file list's loader) goes in a module it imports on first use (`views/palette/FilesSection.tsx` imports
`lib/file-find.ts` with `import()`), with only what it draws kept static (`lib/file-hits.ts`).

A re-export does not keep a module off the first screen (#31625). `src/chunk-groups.ts` puts every module in App's static
import closure into `app-first`, so a first-screen file that imports one helper from a module puts everything of that
module any page uses on every first screen, also when the module only re-exports the helper from a smaller file (#16955
relied on Rollup leaving such a module out; the Vite 8 chunk groups do not). Move the helper to its own file and have the
first-screen importers name that file; the old module re-exports it for its lazy callers and tests. `lib/model-change.ts`
reading `isOrchestratorModelId` through `lib/orchestrator-models.ts`'s re-export instead of from
`lib/orchestrator-model-id.ts` measured 632 B more (ja). Before such a split, check what the rest of the module takes
with it: `lib/extension-ui.ts`, on the first screen only for `KNOWN_ITEMS`, would move `lib/extension-ui-v6.ts` into the
idle tier through the idle chart and view pages, over `IDLE_TIER_BUDGET`.

Check both the reader and the renderer (#51138). Moving a card's open action out of its shell still leaves the
target parser on the first screen if the transcript imports its reply tag parser from the same module. Import the
tag parser directly and keep open actions with the controls so a click retains the browser's user activation.

Such a split also moves the idle line when no idle code changes (#31983). The idle pages import first-screen code by
its minified export names, and the build counts their gzip without fixing names, so a change in what `app-first` exports
renames those imports and the locals that follow them. Six splits that left every idle chunk's modules as they were
moved the idle count by −12 to +34 B a step and +49 B in all; in the +34 B step no idle chunk's raw size changed by
more than 3 B. Before chasing such a change, check that the idle chunks hold the same modules (source maps) and compare
their raw sizes.

When the half a module's first-screen importers read cannot move, move the other half (#36006). `changed_ratchets.py
--ui-only` keys a helper it reads as UI (an `out.push(…)` under an `if`, a `.filter` on items, an undo entry) by its
file, so moving one into a new file reports a new item and a lost filter, however unchanged (#32943): moving
`lib/inbox.ts`'s list out failed that way, moving its lazy-only half into `lib/inbox-more.ts` passed. The old module then
exports the state and helpers the new one changes the list through, and re-exports nothing from it; functions the check
reads, names an idle page imports (else the new module joins that idle chunk and the early catalog check fails) and
state the module's test reset clears stay where they are. After the move, read the build's surplus line: a catalog key
only the early chunks still read moves from the startup list to the early list.

## Split a click-only overlay without moving its owner state

A lazy overlay saves useful first-screen code only when its items and rendering move too. Keep the button or chip,
row state, draft and dialog hosts eager; move the portal, positioning and item builders to `lazyOverlay`, with small
shared definitions in an eager module instead of a dynamic-import cycle. Leave entangled menus alone when their dialogs
must survive closing. Install dismissal listeners in the trigger handler: a suspended child may not commit the parent's
effect in time, and a popover must not appear after an outside-click or Escape already cancelled it. Keep the eager
component's Tab, narrow-screen Back, IME and focus rules too (`openOverlay`, `composing`); do not replace them with a
simplified Escape handler. Let the lazy child release the pending Back entry before it registers its own
(`beforeBackClose`), follow width changes with the lazy page's `ready()` state rather than arming only at the trigger,
and check both mount and close depths so a loaded menu never leaves a dead second entry. Test the deferred cases, and
make synchronous unit suites preload the new boundary; the browser check still opens the real chunk.
New files need the named text tokens, not hard-coded pixel sizes with a zero font-ratchet baseline.

## Narrow startup locale entries against the built cold chunks

When the build asks for new startup keys, check which import brought in their reader first. In #51079 the chat
shell needed the link picker's close handler. Publishing a copy of picker visibility into `link-more.ts` made the
shell load document editing too. Moving three strings into startup still left the first screen over budget.

A source import walk is not enough: Rollup can retain a different set of exports. Check the built cold application
chunks (not the generated catalog chunks) with the same key-literal scan as `startupGaps`, and keep every dynamic prefix
they name. Startup entries are prefixes, so `sidepanel.back` also keeps `background`; leaving out `lib-workflows.agent`
also left out `agents_progress` and `agent_failed` (#44953). Pin the exact eager set in a test, then let the production
build prove no cold chunk needs a deferred key.

## Compact path data can read as an IP address to the privacy scan (#31830)

Writing SVG path numbers as short as they go drops the separator before a number that starts with its decimal point, so
10.2, .7 and .4 come out run together, which `scripts/privacy_check.py` reads as a private IPv4 address and refuses at
commit. The icon library's path writer (`web/src/ui/icon-library/path-data.mjs`) puts a space before every third number
of such a run. A generator that compacts numbers needs the same guard, or the commit hook stops it on the first icon
that happens to spell an address.

## A module that arrives between a drawing and its effect is missed for good (#39882)

`LaterNodes` drew an empty frame while the later icons loaded, and subscribed in an effect that began with
`if (later) return`. When the icons came after the drawing and before the effect, nothing drew them again and the
frame stayed empty. It was rare while only one module loaded late; once the table of file icons loaded on demand too,
both modules landed together and most file links in a reply kept an empty icon in four runs of six.

Use `onDemand(...).useModule()` (`web/src/lib/on-demand.ts`): `useSyncExternalStore` reads the value again when it
subscribes, and a failed load is asked for again. A hand-written effect has to draw again when the value is already
there. `Icon.later.test.tsx` holds React's scheduler tasks back (`setImmediate`, stubbed before `react-dom` loads) to
put the arrival between the two every time.

## The first screen's icon list comes from what it draws, not from what its code names (#31830)

A static scan of the first screen's modules finds about twice the icon names the first screen draws: extension
vocabularies and route names spell icon names too. Measured by tracing the icons drawn on the mock hub's first screens,
58 of 200 icons are enough (an icon only a lazily loaded page draws loads beside that page); `web/src/ui/icon-library/
first-screen-icons.json` lists them, and its test keeps the other names the code writes in a "later" list that only
shrinks. An icon not on the list is an empty frame until `nodes-rest.ts` loads, right after the first screen.

## Idle app ownership still needs takeover confirmation (#17419)

A Codex takeover plan's `running` and `app_owned` flags describe different things. An idle app-owned session still
requires explicit confirmation and `confirm_stop: true`; use both flags when opening the dialog and building the POST
body. Keep the running-turn warning for active turns and show app-ownership copy for idle App sessions.

## Closed history extends the to-do list without replacing the board (#17695)

The hub projects the board and its direction counts before bounding the closed rows in GET /todos. Use those counts to
offer a direction review even before its first completed row is loaded. Keep that review selected while the cursor reads
older rows. Append those rows to Done or Cancelled without feeding them back into active board groups. Calendar shows
the dated rows already in memory.

Use `board.counts.needs_you` for the Web attention total. The section's visible count includes surfaced rows that
do not add to that total, and Batch decide counts the immediate projected rows with an open decision. A merged
board has hub-wide totals. Read the selected assistant's board when the browser shows one of several assistants.

The canonical board keeps delivered work in Needs you until it is seen (#20161). Use the projected row reason for
the cue and spoken status. A missing view can use the board's generic owner cue, while a known `finished_unseen`
view gives the row a quiet completion cue.

## A bounded to-do list's silence is not a deletion (#32769)

The Web's list keeps every open to-do but only the first 20 closed ones by `created_at`. A task made weeks ago and
closed a minute ago is not in it. A hand-off card took a caught-up list without its row for proof of deletion and said
"This task no longer exists" for a closed task. Ask the row itself (`GET /api/v1/todos/{id}`, `lookUpTodo` in
`lib/todo-lookup.ts`): a closed row joins the older closed rows, and only a 404 makes it gone. A failed read decides nothing.
Keep the card's `ensureTodo` trigger off anything that flips with a list read in flight: when its gone state came and went
with `todoRefreshing`, each read re-armed the next one and the page read the full list dozens of times a second.

## Keep to-do projections from one list response (#18344)

Read the selected assistant's board from `boards_by_manager` in the same response as its rows. A legacy scoped read
can only fill in the list response that asked for it. A Seen write overlays the latest list while pending so a refresh
can deliver other edits and a failed mark can restore the current server state.

## Channel refreshes keep the routing draft (#17664)

A channel read updates the current configuration document under one resource key. A refresh counter in that key or a
different component tree at the split-pane breakpoint discards unsaved input. A committed PUT acknowledges the edit even
when a GET overlaps it. Read again after the PUT to reconcile the displayed state and ignore the overlapping reply once
that follow-up starts.

## Extension view parsing belongs with the response readers (#18029)

The sidebar needs slot metadata, and idle extension renderers need presentation helpers. Keep both independent of the
declarative view decoder so opening the shell and preloading the renderer can skip parsing code. Check both the
language-specific first-screen budgets and the idle budget in the same production build.

## A later projection read needs a fresh request (#18332)

A view can ignore earlier responses by sequence and still join a GET that sampled the assistant before a write or sign-in
change. Use a fresh read on the bound client for confirmation. The pending readers take the new answer, and other
assistants' reads keep their own request. Build links from that same assistant binding, including links to its Admin page.

## Configuration editors share the resource's write order (#17762)

A layout can remount an editor while its save is in flight. Put the confirmed snapshot, draft and write queue under the
same scoped resource key as its requests. When an endpoint receives a whole document, read a fresh baseline before
applying the edited fields. A follow-up read can confirm a lost response for the named fields without repeating the
write. Test a remount and a credential replacement separately, since only the latter retires the resource's queue.

## A TypeError is not a network failure (#16182)

fetch rejects a failed connection with a TypeError, and JavaScript throws one for a bug in the page's own code.
`errorText` mapped every TypeError to "Can't reach the hub". The Agents lists run their answer's processing, and the
store subscribers each publish reaches, inside the read's `try`, so a row the page tripped over showed as a network gap
that Retry could never close, while the hub logged the read as a 200. `lib/api.ts` now turns fetch's own rejection,
and a body that breaks off, into `HubUnreachableError`. Only that, or a TypeError carrying the browser's fetch-failure
message, is a gap (`isNetworkFailure`). Any other TypeError says what broke ("Something went wrong on this page: …") and
is not retried. When code needs to know whether a request reached the hub, use `isNetworkFailure`, not `instanceof TypeError`.

## Closed-task links keep native navigation and the app base (#6819)

Build closed-task banner links with the router's `href` and handle clicks with `onLinkClick`. Plain clicks stay
in-app, modified clicks retain native navigation, and native destinations retain the reverse-proxy base path.
Test the rendered anchor and its click behavior at both the root and a nested base path, not only the router helper.

## Reopening a model picker can reuse the computer's catalog (#15481)

The browser's repeat read and the computer's forced discovery are separate. Use the opening read for fast results
and send `refresh=1` for an explicit refresh or Retry. Keep the previous list visible while the request runs, and
verify that a changed catalog replaces its rows in the same opening.

## A state set by a ref callback re-renders right after mount: keep a fade through it (#31932)

The graph canvas measures its box through a callback ref that sets state, so every mount renders twice. The node fade
was computed against the last committed signatures, so the second render saw nothing new and dropped the `fade-in`
style a few milliseconds after the first commit put it there: the very first open never faded. Keep the set of fading
nodes in a `useMemo` keyed on the signatures, so a render that changes nothing they read keeps the same set.

## A label box sized from an estimate has no room for a border (#31932)

`graph-route.ts` sizes an edge label from per-character widths, exact for CJK. A 1 px border on the pill (with
`box-sizing: border-box`) took 2 px from the text, and every Chinese label ended in an ellipsis. Draw the pill's edge
with a box shadow (`shadow-hairline`) and give the estimate a few pixels of slack for glyph rounding.

## A text shimmer needs an opaque source color (#15367)

Setting `color: transparent` also clears any gradient stop that reads `currentColor`.
Use a transparent glyph fill for the animated gradient and check the painted text in a browser.

## A folder of trees names its repository, it is not one (#13453)

Path inference keys a tree in a folder kept apart from its repository (herdr's `~/.herdr/worktrees/<repository>/<tree>`)
by that folder. Nothing is checked out there, so a Repo section keyed by it never meets the repository's own section,
which Git keys by the main checkout. When a tree was removed after its work merged, or has not been read yet, Git places
none of its Agents, and the repository showed as a second section with its name. Treat such a folder as naming its
repository, and resolve it against what Git placed on the same computer: another tree of that folder, else the one
section of that name. When either is ambiguous, keep it apart. A fixture where every session carries `repo_root` never
reaches this fallback, so test sessions with a removed tree's bare `cwd`. Check the folder is at the computer's home: a
cwd in a folder of a repository's own tree (`/code/app/.worktrees/feature/src`) has the same shape, and joining by the
tree's name moved its Agent into an unrelated repository's section.

## Approval waiting is not delivery waiting (#9762)

Settings and the Sent ledger can share a localization namespace. Keep the
permission-card waiting message separate from a pending delivery outcome;
reusing `pending` silently replaced the approval instructions with a delivery
badge. Exercise the pending card and the outcome badge independently.

## A folded launcher must retain its identity (#10249)

When replacing a launcher rail, do not promote the current launcher's models into a separate Recommended group or
cap its rows in a second view: both hide the account behind another navigation step. Keep one disclosure per launcher,
reuse the existing row/setup projection, and flatten search without duplicating recommended or favorite models.
On touch screens the model-ID line may replace the usual second line; search must keep the launcher name as well,
or identical model names from different accounts become indistinguishable. Test typed-ID picks against their named
launcher, not only the ID, and keep failed picks out of Recent.

## A lazy waiting row needs a lazy ordering boundary (#9390)

Ordering an unopened tray from its shared classifier imports the age computation on the first screen even when the
row is lazy. Keep canonical classification and counts unchanged; order the waiting list inside its existing lazy
boundary. To-dos similarly orders only the already-classified waiting groups in its lazy page, preserving the other
sections and counts. Check the boundary regression and every language's measured first-screen budget; do not hide
growth with an exemption, a larger budget or unrelated catalog changes. New waiting copy stays in its own lazy namespace.
On a clickable task row, stop propagation only for links, controls and the portalled editor. Stopping every click
on a metadata wrapper makes its plain text a dead area: test both text-to-row selection and separate control actions.
Copying a reminder should dismiss the editor only after success, so the phone's confirmation toast does not cover
its footer. Keep the editor on failure, and do not discard text edited while clipboard permission was pending.

## Transcript cut sizes are bytes, not characters (#9442)

A page's `full_size` signals a truncated item and measures the original UTF-8 bytes; the displayed text may also
include a truncation note. Request full text by the marker, not by subtracting character counts. If it remains cut,
the missing character count is unknown; reserve numeric counts for clipping locally held complete text.

## A stalled export page is incomplete history (#9430)

When a page promised older history, an empty page or one without an older new item must stop paging and mark the export
partial. A page outside the requested range must not overwrite collected messages. Show the incomplete warning even
when no usable timestamp was returned; a file that stopped safely must not look complete.

## Historical times need their own UTC offset (#9422)

Do not format a past event with the UTC offset at page load: daylight-saving changes can shift the displayed time
and date. Resolve the browser's local offset at the event's instant, and test both seasonal directions across midnight.
Chart axes too (#9863): a step added to one offset-shifted start drifts an hour off midnight across a change; lay each
day's round times out with `Date`'s local fields (`clockTicks` in `web/src/lib/machine-detail.ts`).

## ZIP preview limits must check actual bytes (#9384)

A central-directory size is untrusted: limiting only its declared uncompressed size still allows a small deflate
stream to inflate far beyond the limit. Count the streamed output and cancel on overflow; also bound the directory
range before requesting it. Exercise both with forged ZIP metadata, not only normal generated archives. A Range
request can also receive a full 200 or a malformed 206: bound the HTTP body itself, validate the returned range,
and test with real streamed responses (#9405).

## Vite module IDs use forward slashes on Windows (#9341)

`fileURLToPath` returns host-native paths, while Vite's module IDs use forward slashes. Normalize config directories
with Vite's `normalizePath` before comparing allowlisted module IDs or removing build-machine paths from a graph.
Keep the isolation rules strict: verify the actual public viewer build on Windows, its relative graph paths, and
the rejection of an injected module outside the allowed graph.

The Vite 8 chunk plan repeated it (#25293): `vite.config.ts` `src()` gave `web/src/chunk-groups.ts` backslash roots,
so on Windows App's group matched nothing and the idle pages' groups took App's code. Only the Windows desktop build
saw it: the palette, the extension chart and Files find on the first screen (en 534 KB against 446 KB elsewhere), which
startup-preload reported as unlisted first-screen keys. Listing those namespaces (#25235) hid the symptom. A plan root
the graph does not hold now stops the build. When a Windows-only build reports first-screen keys that macOS and Linux
builds do not, compare the module ids before adding keys: simulate by making `src()` return backslashes.
The same bug, under Vite 7's `manualChunks`, was behind the two "Windows gzip drift" raises of `IDLE_TIER_BUDGET`
(#24868, #25001): with it fixed, Windows and Linux builds of one commit send the same idle tier (#25313). Before raising
a byte budget for one platform, build that platform and Linux at the same commit with the same Node and compare.

## Translate the full item, not the page's preview (#8650)

A hub-paged answer's `text` is only a prefix until `useFullText` loads its full item. Passing that prefix to a
translation action produced a partial translation and replaced the very control that could load the rest.
Load through the existing full-text hook before the model request; share manual/in-flight loads and keep its
loading/failure control readable. Use the item's stable source identity while the visible text expands, so the
translation is not discarded as a stale result. A regression must render the real `Answer` with `full_size`,
not only `MessageActions` around already complete text; assert the exact full payload and no spend on load failure.

Reuse the existing translation module on intent rather than adding request/cache code to the first screen. Check
owner/item/unmount both before loading the full text and after it; a module or source load can outlive the reply.

Measure the normalized first-screen chunks, not a helper's standalone compressed size: a small lazy state wrapper
can cost more than it removes. Menu-only actions and text selection can share the existing reply-controls chunk
through `lazyOverlay` / `lazyDialog`, preserving the visible phone actions and dialog exits. List only their
remaining eager translation keys in the startup catalog; moving code alone still ships a whole namespace's words.
Build the touch menu's Select text action there as well as its dialog, so its label does not remain eager.
Use `Menu.point` for a right-click position instead of creating and cleaning up a zero-sized DOM anchor.
The fork action's label and callback belong in that same cold chunk; its opener needs only eligibility. Read the
conversation context and filter the reply's More actions there too, rather than preparing closed-menu state.
The side bar's clipping measurement can share it on pointer/focus intent: keep the same buttons safely below
until it arrives, and do not publish placement for disconnected elements.
Keep one anchor and scope for the message's overlay: opening its full context menu from an open More menu must
replace that menu, not leave two copies with different action scopes.
Check whole startup namespaces: an already lazy dialog (such as New main chat) can still ship all its words there.
Keep its header and immediate feedback keys eager, and let the existing dialog loader bring the rest.
When merging a new menu row, keep its label and callback in that cold menu too, preserving the upstream scope and
payload. Select messages belongs last in the full menu, not the compact More menu; await the intent-loaded menu
in its regression rather than dropping the original selection assertions.

## A refused credential-mirror write must not erase the readable legacy login (#9023)

Migration reads are on the startup path, so a `setItem` quota or permission failure can otherwise leave the whole app blank before any page boundary mounts. Return the already-read legacy token and its matching device id when the canonical mirror cannot be written; `storedValue` must use that same accepted fallback, never revive a legacy token beside an orphan canonical id or override a canonical empty sign-out. Re-read the canonical value after attempting migration so another tab's newer write still wins. Test token and device-id write failures separately, plus a real browser startup with synthetic storage; never clear a user's profile to make the migration succeed.

## Compact buttons need their touch targets when moved into a dialog (#7446)

The shared `Button` is drawn 32 px tall. Keep `touch-hit` on every dialog, file-picker and Undo action when replacing
an older `min-h-11` button. Its pseudo-element expands the target without changing the drawn box: browser acceptance
must check coarse-pointer hit testing and actual edge taps, rather than the button's bounding rectangle alone.

## Drop targets must cancel navigation before filtering drag types or busy states (#7446)

Cancel every `dragover` and `drop` default before filtering for files or a busy state: ignoring a link, text or a
second file must not let the browser navigate away from the app. Keep the file-type and busy guards on the upload
and drag highlight. `Skills.test.tsx` checks link/text drags without upload or highlight, and both file events while
a ZIP preview is pending, including that the first check completes and no second check starts.

## A paging hub pushes no sessions: a computer's Agents are not in `sessions[mid]` (web audit items 3 and 30)

A connection that asked for `sessions_list` gets no `sessions` / `sessions_delta` pushes (docs/protocol/protocol.md
"Bounded Agents lists"), so the store's `sessions[mid]` stays empty and `sessionSummaries` holds only the list's first
page. The Machines cards and a computer's page read `sessions[mid]` and said "No agents running" / "Agent 0" for every
computer. Read a computer's Agents the way the Agents list does (`useFullAgentSessions`, folded, without the assistant's
conversations), and keep the older hub's pushed path working (the same hook returns the store's rows there). A count
whose source has not been read yet, or failed, is unknown, not zero: `useFullAgentSessions().loaded` / `error` and
`useAgentListStatus()` tell the page to say "Loading…" or "Couldn't load …" instead. Take that status from the same
source as the count: with several assistants Overview counts from the complete list, and a status read from the paged
list said "loaded" while the complete list was still on its way or had failed (`useScopedAgentListStatus`). A count of
the first pages (`sessionSummaries`) is not a computer's count either while the list has more pages. Check with
`MOCK_SESSIONS_LIST=1` and without it, with the default roster (several assistants) and `MOCK_MANAGERS=1`, and with
`GET /api/v1/sessions` answering 500 in the browser.

## A name the web gives a session row does not reach the paged list's groups (#24421)

The web names a computer's home space My terminals from `space_role: "home"` on a session row (`lib/space-name.ts`),
and every list built from rows followed it. The paged Agents list's By space is not built from rows: its groups are the
hub's catalog, which the hub names from the first row's `space_name` and which carries no role, so on every current hub
that group read the node's label (`Persona ~/`) while the tests, all on the complete list, passed. Wherever the web
derives a name or a rule from a row's fields, check the paged path's groups too (`catalogGroups`, `countGroups`,
`heldGroupForSession`) and test it with a hello that has `sessions_list`, `sessions_agents_only` and
`sessions_catalog` (in the browser: the mock with `MOCK_SESSIONS_LIST=1 MOCK_SESSIONS_CATALOG=1 MOCK_MANAGERS=1` and
its pins cleared, or the sidebar stays on the complete list). Where the catalog lacks the fact, learn it from the rows
and listings the page reads (`noteHomeRows`, `noteHomeListing`) and say which group can still show the hub's name.

## A date field's change fires per typed segment; a list hidden under a narrow detail drops the focus (web audit, 2026-11-14)

- `<input type="date">`, `time` and `datetime-local` fire `input` (React's `onChange`) whenever the typed segments make
  a valid value: the "1" of a day "15" is already the 1st. A field that saves on `onChange` and disables itself while
  saving stores the half-typed day and takes the focus away before the next digit. Save typed changes on blur or Enter
  and a change with no key before it (the browser's picker) at once, and never disable a field mid-edit
  (as in the former To-dos page's `PlanField`). A half-typed field reads `""` with `validity.badInput`: go back to the
  saved value, do not clear it. Chrome's first Tab out of the last segment stops on the picker button. Playwright's
  `fill` sends no keys, so a test needs real `keyboard.type`. See the original
  keyboard regression (`todos-keyboard-layout.mjs`, removed in #27863).
- A list hidden with `display: none` under a phone-width detail takes the focused row with it: the focus falls to
  `<body>`. Move it to the detail's Back when a row opens it, and back to that row on the way back (Back, Esc, the
  browser's Back). Chrome keeps a hidden scroller's offset but reads `scrollTop` as 0 while hidden and fires a scroll
  event, so a scroll memory that saves on every event can store 0.
- A count shown under one name ("Done") must come from the rule that fills the section of that name, in every
  grouping: the header counting closed to-dos by `done_at` disagreed with the Done section (seen or 24 hours old) and
  with a failed start the sections show open. Count a merged row's to-dos under the row's section, as the section titles
  do, not each under its own.
- A grouping drawn from a hub list that holds only some to-dos (the pinned directions' tree lists only open ones,
  `server/internal/assistant/direction_tree.go`) must still place the ones it leaves out: a to-do moved out of the
  page's Done fold vanished from 常驻 and was counted as "open, under no direction". Check every grouping for each
  to-do state a rule change moves.

## A read that only handles the expected failure loads forever (2026-11-14, workflow board)

The board's switch started as "not answered yet" (`enabled: null`) and its read handled only 404; a 500 left it null,
so `/workspace-board` and Settings showed their loaders until the next reconnect. Any state that a page draws as
"loading" needs an exit on every failure: keep the reason next to it and draw it with Retry. The same page also read
every 503 as "this hub has no board, update it", while the manager answers 503 `assistant_offline` while it restarts:
tell an unsupported hub from a passing failure by the error's `code` (`not_supported`), not by its status, and offer
Retry only for what a retry can fix. A message about the hub's version belongs on its own, without the controls of a
page that cannot work there. The switch's module is on the first screen and its pages are lazy: exporting its read for
their Retry renamed the first screen's imports (ja +120 B), while handing `retry` out through the hook they already
import, and keeping the 404 as the stored failure rather than a flag of its own, kept it within a few dozen bytes of main.

## A folded sidebar group kept every row mounted (web usability audit, 2026-11-14)

`Collapse` keeps its children unless it is `lazy`, and the sidebar's folds were not: with 400 Agents the rows under
folded groups stayed in the DOM, inert, about 8,800 elements that every page switch laid out again (230–310 ms long
tasks on a 4x-throttled phone, none with 74 Agents). Sidebar folds are lazy by default now, so a test that looks for a
folded group's rows (to check they are inert) opens the group first. Two smaller costs hid behind the big DOM: each
group heading read its height in a layout effect (`getBoundingClientRect`), and one set a custom property on the
scroller, which restyles everything under it before the next heading's read. Take such heights from a
`ResizeObserver`: its first report comes after the browser's own layout and before the paint. Do not synchronously flush
another React layout pass from that delivery: the shared group-heading observer did that and reproduced
`ResizeObserver loop completed with undelivered notifications` in the desktop smoke. Let React batch those reports, and
verify the real browser console, not only a jsdom test. A callback's target or timestamp alone does not identify the
writer; use a before/after control and keep the warning in the verdict (`web/e2e/sidebar-resize-observer.mjs`, #7701).
Measure with a production build (`vite preview`), CDP CPU throttling and a `longtask`
observer, against the same mock with fewer sessions (`web/e2e/sidebar-many-agents.mjs`).

Dropping what is not drawn has three costs to pay for. A broadcast to mounted listeners (Collapse all / Expand all)
misses the groups that are gone, so note each broadcast and have a group take the one it missed when it mounts again
(`src/lib/fold-all.ts`). Rows split into one wrapper per part remount when they cross a part boundary (React keys are
per parent), losing focus to `body`: keep every row a keyed sibling under one parent and mark where parts start. And a
lazily loaded chunk rendered by something always on screen (the sidebar) takes the whole app down when its download
fails, since no error boundary sits above it: keep such code in the always-loaded bundle, or put a boundary with a
plain fallback around it.

## Removing a client-only prompt includes its hooks and fixture documentation (#6570)

The star toast was browser-local, but readiness refresh and successful Agent creation loaded its rule lazily.
Remove those producers as well as the rendered prompt and all language namespaces; do not reset real setup or
conversation state to retire an unused local-storage value. Keep shared fixtures while another client consumes
them, and update their README's test paths. A readiness regression should wait for dynamic imports to settle:
a synchronous negative assertion can miss the delayed toast that caused the report.

## Pending cards need exact session metadata outside the loaded page (#6432)

A task row can render from `taskRows` even when `getSession` has no row for its Agent. On a paging hub, hydrate every
pending card's missing session, not only `folded_under` children, before checking approval capabilities. Keep missing
and explicitly read-only sessions disabled. Test a root Agent outside the list window, and type without submitting.
An expanded Needs you title opens the asking Agent; keep folding on its separate chevron, never on that title.

## A grey text selection over sidebar rows reads as a stuck highlight (#6458)

The theme paints `::selection` with `--accent-tint`, a neutral grey in the default theme close to the hover fill. A
press-and-drag that started on a group's always-shown explanation (trying to drag an Agent onto a to-do) selected the
group titles, state words and explanations below it, line by line, and pressing the fold buttons afterwards kept it
(a press on a button does not move the selection), so the owner reported it as a highlight style leaking. Rows that
fold or group (`Section`'s heading, `TreeBranch`) are `select-none`; a drag test in `web/e2e/todo-grouping.mjs` keeps
it so. Before calling a stray grey block a style bug, check `String(getSelection())`.

## Live acceptance must distinguish a lookup POST from a mutation (#5753)

The live composer driver rejected the app's normal `POST /api/v1/launchers/catalog`, although the handler is a
built-in metadata lookup that fetches and stores nothing. Permit that exact route, not every POST, while blocking
main-chat records and mutations. Save a private test-session record and reuse it after a slow start; check the
synthetic prompt and side-conversation URL before typing. Capture an expanded editor only after its finite
animations finish: a half-transparent opening frame can look like text overlaps the chat behind it.

## The live screen's later words go in a lazy component, not in a startup namespace (#5685)

`main.tsx` imports `screen/ScreenView` without waiting for the rest of the catalog, so the build counts every namespace
ScreenView names as first-screen code, and a namespace in `src/i18n/startup-namespaces.json` ships in every page's first
screen: the live screen and the App share that catalog. Four Displays-menu strings in `screen-screenview` took the ja first
screen 49 B over its budget. Words the live screen needs only once it is connected go in a component ScreenView imports
dynamically (`screen/DisplayMenu.tsx`, namespace `screen-displays`): the build makes that import wait for the rest of the
catalog, so the first screen does not grow and nothing has to wait for it at run time. Gating ScreenView's own rendering
on `i18nRest()` does not pass the build: the check reads which namespaces a chunk names, not when it reads them.

Since #14404 the live screen is the screen-share module's page of its own (`web/src/modules/screen-share/standalone.tsx`):
its namespaces (`screen-share-*`) are the module's catalog, loaded before its code, so they are in no first screen at all.
What that file imports statically still runs without waiting for the rest of the catalog, so a core key it reads must be
in the startup list; the build still names one that is not.

## A mouse event sent again comes out on whole pixels (#5729)

Keeping a drag inside a clipping box meant stopping a move outside it and dispatching a new `MouseEvent` at the nearest
point inside. A centered box rarely has whole-pixel edges, and Chrome hands a constructed event's `clientX` / `clientY`
back as whole pixels: kept at 81.5, the event read 81, outside again, and was sent again without end. The release never
reached noVNC, so the Mac's button stayed down. Keep such a point on a whole pixel inside the edges (`ceil` the near edge,
`floor` the far one), and guard the handler against the event it sends itself. Unit tests with whole-pixel boxes passed;
`web/e2e/screen-displays.mjs` sizes its window so the edge is fractional.

## Check the keyboard-sized viewport before declaring that a composer grows (#5645)

A 390 × 844 phone showed seven draft lines, but the same phone with 500px visible above the keyboard stopped at
four: its growth cap used 22% of the visible height, not a six-line limit. Desktop instead stopped at 240px, cutting
through a twelfth line. Measure the real textarea's line height and padding at both widths and with the keyboard's
remaining height; cap at six whole lines while retaining the dock's short-viewport safety share. A manual scroll
was stable at both widths before the fix (idle, hub update and viewport resize), so leave the native scrolling alone
and pin that behavior with browser tests rather than adding a caret-follow timer for a bug that was not reproduced.
The follow-up #5682 keeps the six-line limit in `COMPOSER_LINES` and leaves exceptionally short-viewport safety to
CSS, removing the redundant viewport React state/subscription and keeping the original startup budget unchanged.

## A lazy page importing a first-screen module can split it into a chunk of its own (#3962)

Step 4c's settings pages imported `referenceState` from `lib/extensions.ts`, which the first screen already loaded inside
another chunk. Rollup puts each module in the chunk shared by everything that imports it, so the new lazy importers moved
`lib/extensions.ts` into a chunk of its own, still on the first screen, and the first screen grew 1.5 kB in every
language (the same delta everywhere is the sign) although no first-screen code changed: a separate file compresses worse
and adds its import and export lists. Put what a lazy page needs from such a module in a small module of its own
(`lib/secret-reference.ts`). To find the file that moved, build main and the branch with the budget at 1 (the build then
prints every language's count), and compare the first-screen files' brotli sizes with hashes blanked out.

## Feedback cache eviction must not cancel a send (#5258)

A bounded UI cache owns only the progress projection, not the request's lifetime. Using its entry identity as an
`isAuthContextCurrent` fence rejects still-authorized queued messages when the first overlay is evicted. Keep credential,
manager and explicit attempt retirement separate from cache membership; process the durable HTTP result even if the
projection is gone. Test a queue longer than the cache limit, not only one send and one retry. For visible timing,
inspect ancestor display/opacity and the viewport, then wait for frames: a DOM mutation can precede a delayed fade and
an image labelled Sending can still be blank. Keep these browser estimates distinct from physical GPU timing.

Completed-ID observations belong to the same credential/manager generation as the flight. Apply that scope check
at every cache read, including transcript-driven completion: after a manager switch, an empty items snapshot must
not finish a new same-ID message using the previous manager's completed record. Test switching to another manager
and switching back; neither the manager name alone nor a current flight proves ownership of an old observation.

## A deferred dialog's caller labels must stay cold-ready (#5258)

Making ChatSearch lazy does not reduce its translations while `chat-chatsearch` stays in the startup catalog.
Keep menu, jump, return and load-result labels in the already-startup `chat-chatview` namespace, copying their
three-language values unchanged; leave the dialog-only namespace deferred. Test both the built startup/rest
catalogs and the actual menu, search hit and return flow. A primary page must not read a deferred key before
`i18nRest` finishes; the existing lazy-import guard waits for that resource before running the dialog.

## A size budget over built files must not count their content hashes (#5164)

The first-screen budget added up the brotli copies of files that import and preload each other by content-hashed name.
A change to a lazy chunk, or to strings off the first screen, renames those chunks, and every first-screen file that
names them gets eight new near-random characters per reference, which brotli cannot shrink: #5145, a strings-only
change, measured 34 B more for ja (19 B over the budget) while the first screen's code was unchanged. Count a fixed
string in place of each built file's hash (`firstScreenBytes` in `web/src/startup-preload.ts`), so only a change to what
the code does moves the number. Any other compressed-size check over Vite's output needs the same.

## A lazy chunk's new import renames a first-screen chunk's exports (#5331)

Rollup gives each export of a shared chunk a minified alias in the chunk's own order (`a`, `b`, …, `eu`, `ev`) and sorts
the chunk's `export{…}` list by alias. When a lazy page imports a name from a first-screen chunk that the chunk did not
export yet (#5310's lazy workflow board took `CATALOG_POLL_MS` and `isResumed` from `App`), the chunk gains one export,
every later alias moves on by one, the list reorders and every first-screen import of those names is renamed: `App`
grew 9 B, but the ja count grew 255 B and `main` failed the build, with no first-screen code changed. `firstScreenBytes`
now counts imported names as one fixed string and export lists as empty ones. To check a surprising move, compare the
number of entries in each first-screen chunk's `export{…}` between the two builds.

## A chunk that can load before App takes first-screen code through App (#10226)

#3962's fix (a small module of its own) does not work for a chunk that may load before App, such as the Developing
Persona recorder's: a module both it and App import becomes a new chunk on the first screen. The To-dos view's shadow
reads `lib/todo-triage.ts` through App's re-export instead (`todo-view-shadow.test.ts` fails on a value import there); a direct
import split the triage out at about 700 B. Under `npm run dev` an edit to the triage then reloads the page rather than
refreshing it in place.

Moving a lazy entry also moves its path in `web/src/i18n/early-entries.json`. Vitest can resolve the new import even
while the production build rejects the old catalog entry.

## Whatever the main conversation's first messages wait for must be an early entry (#35494)

On a cold load of `/` the rest catalog waits for the first messages, and every lazy import not in `early-entries.json`
waits for the rest catalog. #33477 made the transcript read its IndexedDB page cache before its first page, through a
lazy `lib/feed-cache-idb.ts` that was not an early entry, so the two waited for each other until the gate's ten-second
deadline: "Loading conversation" for ten seconds on every load, unless the user clicked or pressed a key first. Unit
tests load all catalogs and cannot see it, and the main thread is idle meanwhile. A production build against the mock
hub shows it as a gap with no requests; wrapping `globalThis.__personaI18nRest` to log each caller's stack names the
held import.

The first cache read also waits for every import in `useTranscript.ts`'s `loadReconcile()`, including the helper that
keeps a reader's place across history changes (#51004). Even a helper with no strings waits for a catalog in production.
`main-i18n-order.test.ts` checks each import against the build's gate. Keep the browser check too, since it covers
waits outside that loader.

## A dynamic import of a first-screen module keeps all of its exports there (#34631)

#34361 bound the recorder's triage loader in `App.tsx` with `const m = await import("./lib/todo-triage")` and read three
names off `m`. The module was already on the first screen, so the import loaded nothing new, but the build keeps every
export of a dynamically imported module, and the parts of `lib/todo-triage.ts` that only lazy pages use came back onto
the first screen (+1,798 raw bytes, about 380 B counted for ja). Hand such a loader the statically imported bindings
instead (`async () => ({ triage, … })`).

## A change's first-screen cost depends on the main it is measured on (#6348)

The paged Agents list's groups measured +1,402 B for ja on one `main`, then +1,510 B, +1,396 B and +1,501 B on the
next three, within two hours and with the change's own code untouched: brotli counts a change against everything around it,
and each merge moved what it compresses against. For the same reason a lazy split saves far less than the module weighs
alone: the sections' view is about 1.5 KB minified and compressed on its own, and moving it to its own chunk took 407 B
off. Measure the branch and `main` at the same commit, after the last merge, and write that pair beside
`FIRST_SCREEN_BUDGET`; never carry a delta over from an earlier base, and never estimate a split from a module's own
size. Every build prints each language's count (#7418; before, a build under its budget printed none, and the way to
see them was a scratch build with the constant at 1 B). While the PR waits, `main` may raise the budget for its own
changes: merge it, keep its note, and append yours with a new pair.

## An automatic pager needs a stop that its own scrolling cannot reset (#36511)

- The chat pages older history by itself while the top is in reach, at most `MAX_AUTO_EARLIER_FILLS` in a row. The scroll that keeps the reader's place after a page lands is a scroll too: counted as the reader's (any `scrollTop >= 300`, any upward delta), it re-armed the pager forever, and a page that came back with nothing new while it said more was left was asked for again at the same cursor. In production that was the same 703-byte page every few hundred milliseconds, and the chat redrawing each time. Re-arm only on the reader's own wheel, touch, key or scrollbar drag, and don't ask again for a cursor that brought nothing.

## A key that changes the page makes every layout read in its event a whole-page layout (#36790)

- Typing into a text box lays the box out as part of the edit, so a size check that reads the box's `scrollHeight` in the key's event costs nothing on its own (on the mock, 30 keys in a new comment forced 1 layout). It costs a whole-page layout when the key also changed something else on the page. A quote card's note writes itself to the quote store on every key, and the card in the composer shows the new words. On a page where a layout took about 30 ms, that was 29.3 s in ten minutes of writing one note.
- Skip the read when it cannot change anything: while the box holds one line, keep the line's room (font and width, read right after a measurement, when the page is already laid out) and measure the words on a canvas, which lays nothing out. And give derived lists the same identity when their entries are the same: `CommentMarks` rebuilt its marks from the quote list on every key and measured every mark's range again, though none had moved.
- Measure with the dev server and a trace with JS stacks (`disabled-by-default-devtools.timeline.stack`): count the `Layout` events that carry a stack, per key, by the source line on top.

## A chat's live items go on its end, not through all of it (#39416)

- `mergeItems` went through the whole conversation for each batch: a map of it, two sorts, the folds and the messages
  that bound them, and a comparison with the list before. One item in a chat of 2,500 took 1 to 2 ms, on every version
  since at least 2026-12-15, and nobody saw it with one chat open.
- It runs in a state updater, so React does it while it draws, and again for each waiting update when a draw is
  interrupted. With three such chats in the split stage the merges took longer than the items took to come. The waiting
  ones piled up, each draw had more to do than the last, and one frame reached 26 s.
- A chat the page follows is cut to about its newest 128 items, but was kept whole once an older item had started a
  subagent or was queued. The chats that do the most were the ones that only grew. `followingWindowStart` now lets a
  finished subagent go (#39468): what still needs its place keeps its own turn and all after it, never a hole, because
  an older page is read from the window's first item.
- `appendLive` (`web/src/lib/turns.ts`) now puts a batch at the end, or renews its items in place, and gives up for the
  whole merge when the batch may do anything else. `turns.live-merge.test.ts` holds both to the same result over
  thousands of made-up conversations, has one case for each condition, and counts how much of the chat is read.
- Cutting the oldest items off keeps this only through `withoutOldest`: a plain `slice` is a list `mergeItems` does not
  know, and the next item goes the long way.
- Measure a page that stays open for minutes: `web/e2e/split-stream-long-tasks.mjs`. In its first half minute the page
  was fine.

## A merge that changes nothing returns what it was given (#36534)

- `mergeItems` built a new array on every call, so a batch that only repeated what the chat had still gave React new items. Every line was then recomputed, every effect keyed on the items ran again, and the scroll effect read `scrollHeight` (a forced page layout). In production, after a switch into some chats, the page did this eight to ten times a second for over a minute: React's scheduler ran each round, with no input, request or socket message behind it.
- A merge keeps an unchanged item's object and returns `have` when nothing changed (`stabilizeById` in `lib/stable-lines.ts`), so the same batch merged again is dropped before any render. Any loop that repeats such a batch then ends by itself.
- An effect that runs on every items change must stay cheap. `restoreOutbox` read every localStorage key on each update; it now reads them only when the kept copies, the store's list or the sends in flight changed. Another tab's writes reach the page as `storage` events.

## A check that can fail must say so where its feature is offered (#39511)

The sidebar's groups bind each menu and drag to the exact profile object it started on, which is right before a write.
The same check also decided whether to draw the menu items and whether a drop did anything, and it answered only
"nothing". So the feature vanished without a word while a change was being saved, on a saved copy of the profile, and
whenever a push replaced the profile with the same content (the chat count alone did). Keep the two apart: offer the
feature when the hub has it, give the reason when it cannot be used now, and compare again just before the write. A
push that touches none of what an edit depends on carries the snapshot over (`withSidebarCount`).

## A new top-level function moves the first screen by more than its own bytes (#36378)

- The minifier names a chunk's top-level bindings in order. One more top-level function (a helper, a new hook module) renames everything after it in `app-first`, and the first screen's brotli count moves with the renames. #36378's few dozen lines measured +179, +295, +307 and +369 B for ja depending on how they were arranged, and inlining its hook into ChatView came out larger than keeping it in a module of its own. A helper used by only one function costs less nested inside it.
- Compare arrangements with full builds in the same tree, each into a fresh `--outDir`: `vite build --outDir` outside `web/` does not empty the directory, so older chunks stay beside the new ones. Report the real pair; do not chase a smaller number by rewriting other code.

## A startup namespace ships every one of its strings in every first screen (#7418)

The first-screen budget had 0 B of room after weeks of raises of 11 B, 25 B and 187 B, while the startup catalog sent
whole namespaces for a key or two: `settings` (157 keys) for the sidebar's Avatar label, `terminal-full` (46) for one
shortcut's name, `todos` (274) for 26 kicker and stage words, and five listed namespaces that no first-screen code named
any more. That was about 54 KB of raw Japanese the first screen never read; ja pays the most, its strings being the
longest in bytes. Listing those keys (`settings.avatar` in `startup-namespaces.json` takes every key that begins with
it) took 8.3 to 8.8 KB off each language, and keeping test files and e2e scripts out of Tailwind's scan 157 B more:
their assertions and fixtures (`not.toContain("outline-white")`, `[typed:zzz]`) had been written into every page's
stylesheet. Before raising the budget, look at what the first screen sends and never reads: per startup namespace, the
keys the built first-screen chunks name against all of its keys, and the CSS rules only words in tests produce.

## An idle-contracted chunk's growth raises the idle budget, it cannot move to on-intent (#5386)

`code-views-lazy.test` asserts that `ExtensionChart` loads with `{ idle: true }`, so adding the single-category share
bar to that chunk grew the idle tier 183 gzip bytes and failed `IDLE_TIER_BUDGET` (the headroom was 58 B). Moving the
renderer to its own on-intent chunk was not an option: the test pins the loading mode on purpose, and splitting the
module just moves the same bytes into another file the idle tier still pulls. Measure the real baseline before touching
the constant — a clean main build measured 43,782 B against the 43,840 B limit — then raise `IDLE_TIER_BUDGET` to the
new measured value and record both numbers and the reason in the comment above it, as the constant's own convention
requires ("raise it on purpose, in the change that needs it"). A build whose only failure is the startup-preload budget
still exits non-zero even when the last log lines look like warnings; always check the plugin error text.

## A new list of sessions folds child sessions too (#5120)

Child sessions (`folded_under`) are left out of lists and counts in one place, `foldRows` (`lib/folded-rows.ts`), which
`useAgentSessions` / `useFullAgentSessions` apply. A view that reads the store's `sessions[mid]` or `sessionSummaries`
itself (a space's page, a computer's page, the chat header's same-space menu, Forward's list) bypasses it and lists every
child as an Agent of its own: pass the rows through `foldRows` in its selector (it keeps row identities, so memos hold).
A count of cards goes by the card's home (`requestHome`, `homeKey`), not its `session_id`. The paged list folds on the
hub: send `roots=1` on every page and count read while hello lists `sessions_hierarchy`.

## A menu opened from a layer above the menus' own goes inside that layer (#4991)

- `Menu` portals to `document.body` at `z-50`. The image editor is a full-screen `z-[60]` layer, so a menu opened from it
  drew under it, out of sight. Pass the layer as `container`: the menu is put inside it, above its content, and takes its
  look (the editor's `dark`).
- A layer that closes on Esc from a capture-phase `keydown` on the window runs before an open menu's handler (also capture,
  registered later). It has to leave Esc alone while its menu is open, or Esc closes the editor instead of the menu.

## Review dismissal must not be bypassed by an old runtime error (#5311)

A task can have both a current `needs_user` review and an idle Agent with a transient `turn_error`. The latter makes its
status `interrupted`; guarding dismissal and Later with `!waits` therefore leaves the decision visible even after a
successful persisted dismissal. Protect actual Agent input (`asks` or `needs_you`), not every attention status. Hide the
review round optimistically in the existing local deferral store, replace that mask with the confirmed receipt, and
remove the mask on failure. Finish loading in `finally`; unmounting is not a completion signal. Regress both note-only
and structured reviews with a runtime error, delayed writes, stale list reads, failure recovery, Undo and new rounds.

## Review state is not an answerable decision (#4808)

An old task can remain `supervision.state: needs_user` without any acceptance-book `ask`. Render its original review
explanation and the same dismiss/defer controls as a structured decision, but never invent options or send a review
timestamp as `asked_at` to acceptance. Dismiss the exact review, not the task: completing it or accepting its recommendation
changes what the owner asked to ignore. Keep persistence and receipt-scoped Undo on the manager, and Later in the browser
session. Give all mixed actions one synchronous admission guard, fence late replies against the review and credential
owner, and exercise both the legacy row and structured choices with a real browser. Load the extra controls lazily;
the collapsed tray does not need their code on the first screen.

## Bound the navigation range, not only transcript bodies (#4836)

A complete lightweight position index can still render hundreds of marks while the transcript loads only two turns.
Expose its latest 50 positions first, preserve the full-history ordinal offset, and extend the range when backward
transcript pages reach earlier inputs. Capture the initial loaded boundary separately: a restored large cache must
not silently change the initial range, and metadata arrival or hovering must not download old bodies. Test the real
main conversation as well as session pages with hundreds of genuine inputs and interleaved automated records.

## Viewport ownership must not create a second hover-width peak (#4792)

The user-input rail's viewport-current identity is separate from the pointer or keyboard preview. Apply the existing
preview-centered bell width to every mark, rather than imposing a minimum width on the current input. Preserve idle
geometry and current-position accessibility/color. Browser acceptance must hover well away from the current input
and check all rendered widths against the bell in both themes; a screenshot with both identities on one input hides
this regression.

## Profile selections do not follow the catalog revision (#4528)

The model-profile revision versions definitions, not the active selection or rollback. Retire earlier reads, errors,
and authentication side effects when a newer read, action, manager generation, or credential generation takes over.
An event received while a switch is pending needs a read after that write settles; its earlier snapshot cannot establish
the final server state. Admit one profile write per manager across view and credential changes, because ignoring an old
response cannot undo an already dispatched write. After it settles, refresh the current view and keep later selections
and action errors intact. Exercise the mounted component and real API client with deferred synthetic responses, including
old hubs without a revision and current versus retired authentication failures.

## Lazy features can add shared startup bookkeeping (#4597)

The file-mutation UI loads lazily, while its credential-owner generation is shared with authentication at startup.
After the localization savings in #4595, main still exceeded the Japanese first-screen budget by 63 B. The 64 B
allocation is documented beside `FIRST_SCREEN_BUDGET`; the production build continues to measure every locale.

## A Go toolchain's files are not always under GOROOT (#4559)

Homebrew's Go sets `GOROOT` to the formula's `libexec` directory and keeps `LICENSE` one level up, so a build step that
reads `$(go env GOROOT)/LICENSE` works with the official distribution and fails on a Homebrew machine. Look in every
place a supported install keeps the file and, when none has it, fail naming each place tried
(`web/scripts/go-license.mjs`). Check a build script that reads the toolchain's files on Homebrew's Go too.

## Remembered task rules need their exact owner and retry context (#4418)

A remembered task rule's key is opaque: encode the returned value as a query parameter, not a reconstruction from its
computer and directory. A manager may flag a key as ambiguous; show its raw identifier as unresolved rather than
presenting a guessed directory. A failed or unconfirmed removal can be omitted by a later list read, so keep the rule
and its retry context in session memory scoped to the assistant and credential generation, including across unmounts.
When a lost reply is followed by a not-remembered response, let the user dismiss the local warning without calling
the removal confirmed; a later list can show the rule again. Include access type in each row action's spoken name.
Synchronous admission prevents a second delete after reopening while the first is pending. Fence reads, confirmation,
refresh and callbacks on manager changes (including a round trip), credential replacement and unmount. A retired
request's 401 must not sign out a later view, even when it uses the same credential; a current request keeps the normal
401 policy. A proxy login page or redirect can also reload the whole app: apply the same context and credential fence
before that side effect, while retaining unowned pairing probes and validated 304 responses. A successful removal does not rule out a matching plan remembering it
again, and an older manager's empty response is not proof that storage was read successfully.

## Dismiss a draft, not its source item (#3743)

A task-progress reply card has its own feed id; its Inbox reference can be shared by later progress drafts. Persist
Don't handle on the card, not by marking the Inbox item done or hiding every card with that reference. Send and
Dismiss need one synchronous admission guard, and only a successful send may show a sent receipt. Undo sends the
dismissal receipt back to the same manager and applies the full returned body so omitted dismissal fields really clear.
A feed read started before the write must not roll it back, and a late write response must not erase newer sent/filed
pushes. Capture a live card's manager on arrival and name even the default explicitly: API auto-routing otherwise
substitutes a later assistant selection on card-id-only routes.
Check a reload and a new same-reference draft in the actual tray, not only the historical card renderer.
Keep the draft editor and its toast handlers behind a local lazy boundary; the collapsed startup tray does not need
that UI. Pass existing task helpers into the editor instead of importing the whole Tasks module back into its lazy
chunk. Static-render tests exercise the extracted editor directly; mounted tray tests wait for the lazy card and still
exercise its actions. Leave Send/Dismiss admission, owner capture and revision fences in the synchronous feed layer.

## Gate identity chrome by displayable identity, not installed-assistant count (#3967, #3978)

The #3978 simplification hid assistant identity again with one installed assistant; that is not the rule. With a
displayable current assistant, even one installed assistant shows its name, first-character avatar with a status dot,
and status line at the desktop sidebar's and phone drawer's head, and opens the roster. A single-assistant roster has
one row with no Default tag and still includes New assistant and Manage assistants…, so creation is not confined to
Settings. On an older hub whose roster route is unsupported, restore the earlier product header and its existing
controls rather than hiding the whole header, which would also remove appearance, Settings and Disconnect: keep
AppMark, Persona, connection/computer status and the original menu. Keep product branding and the user's chosen Persona
look separate from roster name/monogram attribution.

Remember the last header id and name per hub for display only, including the default assistant's, whose pick is not
otherwise stored. A reload or transient roster-read failure must not flash the product header; the cached identity does
not choose an assistant or enable manager behavior. Only an unsupported-roster 404 clears it. An empty roster or no
displayable current identity must make the product header, 220 px menu and Appearance heading agree, rather than
pairing an assistant header with the product menu or vice versa.

The behavior gate remains `multiManager`: with one installed assistant or no roster, filtering, badges, extra requests,
`X-Persona-Manager`, `?manager=` and `needs_you` reads stay off. Conversation titles and message identity also remain
under `multiManager`, so one assistant keeps the Persona title and existing message identity. Do not reuse roster
availability for those behaviors, or the installed-assistant count for identity chrome.

Regress no roster → one → two → one on a mounted view, along with one installed plus a pending install, cached default
and non-default identities across reloads and transient failures, unsupported 404 clearing, and an empty roster or no
current identity. Assert the rendered labels, avatars, status, Default tag, New assistant / Manage assistants… rows and
264 / 220 px menu widths, not only the count helper. The header button's `aria-describedby` must reference its visible
status line so a screen reader hears the same connection or assistant state. Also assert that single-assistant
filtering and manager-routing requests stay off, and that its offline header does not disable the composer. A phone's
menu and drawer own separate history entries: wait for each closing entry to pop before the next full-page navigation,
or a late Back can replace the requested Inbox page with the previous main conversation. Prefer the built web preview
for broad E2E runs on a busy machine; thousands of Vite development modules can exhaust Chromium's renderer resources.

## Retention mode changes must not save an intermediate window (#3780, #3862)

Switching from forever to finite retention only exposes a local draft: saving a default such as 365 days first can
irreversibly delete older minutes before the user commits a longer window. Submit only the number committed on Enter
or blur. Regress the absence of a PUT on mode change, cancellation, and restoring the saved mode after a refusal.

## Same-state list updates can change background progress (#3588)

The task tray often has only list summaries, whereas the chat header has complete Session detail. A comparison of
state, pending cards and hub work alone cannot detect a workflow's phase/count updates or background completion.
Keep a compact activity projection on the list, prefer its fresh revision for task rows, and treat absent run metadata
and omitted zero counts as clears rather than partial merges. When complete detail replaces a summary hint, remove
all summary-only fields so they cannot override the detail arrays. Sum distinct active task bindings, not just the lead.
Test running commands → workflow progress → subagents → real external wait on the same mounted row.

## A panel's entry point is not its displayed conversation (#3562)

A task panel embeds its selected Agent's `ChatView`, but its header menu used the task's route for **Open in new window**. Build that destination from the same selected machine/session pair passed to the chat, including after switching Agents and before the session roster arrives. Only a task panel without an Agent opens the task page; the chat's separate linked-task action retains its own destination. Regress the real side panel, chat header and menu together, not only a route helper.

## Fixture display labels can match a deployment's private values (#3552)

Generic fixture IDs are not enough: a display name can still match a configured machine identifier and block the mandatory prebuild privacy scan on another machine. Use neutral test labels, and update their expected summaries and click targets together without changing IDs or assertions. Keep privacy checks enabled; do not exempt a configured value just to make a fixture pass.

## Ancestor package metadata can break Vite config loading (#3301)

When Vite/esbuild reports invalid `package.json` content outside the checkout, inspect the exact reported ancestor: the web package can be valid while package-scope resolution reads a broken parent file. A successful Go build does not prove that the bundled web build or deployment succeeded. Do not change application code or overwrite another worker's shared file just to silence this error.

If the original configuration loads again later, verify a fresh normal build and the serving artifacts before declaring recovery. Retain the earlier failure, and distinguish stale-source refusals from compilation errors. Never bypass freshness checks or reset the failure budget to force publication.

## A clipping fold left a tall card's buttons out of sight (2026-11-10, #3112)

- **A sticky footer sticks in its nearest clipping ancestor, not the box that scrolls**: #2026 made a waiting card `shrink-0` with an `overflow-clip` root and a `sticky -bottom-1` footer, which works where the cards sit straight in the dock. On a phone and in a side panel (an agent's or task's chat over the main one, `compactDock`) PendingCards puts the open cards in a `Collapse`, whose clip box was `overflow-hidden`: a scroll container of its own, so the footer stuck inside it and stayed at the card's natural bottom, below `data-chat-cards`. A Feishu permission card with a long `python3 -c …` command showed half of its "Always allow covers…" line and no Allow / Deny. Open folds are `unclipped` now. Look for every `overflow-hidden` between a sticky element and the scroller you mean.
- **Check every place a card is drawn**: the main chat's tray, an agent's own page, the side panel and a phone each wrap the cards differently; the fix for one passed while another stayed broken. `scripts/test/web_card_scroll_e2e.py --path` covers each one against the mock hub's `MOCK_ASK_LONG`.
- **Drive real gestures**: in headless Chromium CDP `Input.synthesizeScrollGesture` scrolled nothing even where a finger does; use `Input.dispatchTouchEvent` start / move / end, start the swipe off a box that scrolls by itself (a command block), and aim the wheel at the card, not the window's middle (a side panel is off to the right).

## A completed task's omitted ask must clear the partial store merge (#3038)

`putTodo` merges partial records. A completed to-do response omits `ask`, so passing it directly leaves the old decision card in the attention tray until another list read. Explicitly clear the returned optional ask when applying completion, invalidate earlier list reads with `todosAsked.forget()`, then refresh the list. Regress a delayed pre-completion read followed by a failed refresh: an accepted write must not roll back. Admit completion and recommendation acceptance through one synchronous guard: disabling buttons after a React render does not block mixed actions in the same event batch. Regress successful completion with JSON-omitted optional fields, not an object containing `ask: undefined`. Offer direct completion only on the live Pending row, never a historical briefing snapshot that may describe an earlier run.

## Shared wire projections need one property declaration (#2947)

Two independently merged features can add the same optional field to an interface without a text conflict. Keep one declaration backed by the shared wire type, including its compatibility with unknown values; an older inline union can disagree with the extracted type and break the production TypeScript build. Derived projections such as a brief's acceptance row should reference that shared field type too, rather than maintain another narrower union. Run the normal build on the integrated branch: focused runtime tests alone do not detect duplicate interface properties.

## Stable task rows need lifecycle evidence, not stale progress (#2878)

A completed or accepted task can still retain its last blocked progress report. Completion labels/checkmarks must use the current review or receipt summary, not keep a stale “stuck” subtitle underneath. Reused tasks also retain old plan and card upserts: deduplicate by to-do id, prefer its current durable plan, and scope completion evidence to that run's creation time. Test delayed upserts and owner acceptance changes while a previous `asked_at` request is in flight. The palette guard reads the first `:root` block; add shared geometry tokens there instead of introducing another block that hides the palettes from the guard.


## A collapsed execution default is more than an open-state flag (#2602)

The old Agent work line was called folded, but still previewed five tool/thinking steps and left every intermediate text visible. The assistant-only default-open change then exposed the full trace. Removing just that default does not implement a single replace-in-place text segment: grouping, stream-to-item handoff, preview rendering and manual history loading must agree. Keep a stable text-slot identity, put every tool kind and older text inside the same summary, and do not use text length or Markdown shape to exempt intermediate narration. Retain all plan updates for manual inspection even when the composer selects only the latest plan.

External jump/search reveals use the expansion-memory API, not the summary button. When run overrides are separate from remembered history state, bridge those reveals into the live override and collapse both at completion. Mark untouched resumed runs too: otherwise an earlier historical expansion can return automatically at completion. A fold's virtual block ID can differ from its first real nonzero block; test the real segment parser and stabilize both the transcript row and summary identity, while leaving wire IDs unchanged. Preserve existing input-backed segment identities.

When narration placement depends on expansion (#20988), the turn layout needs the same keyed expansion state as the summary header. Subscribe to both manual toggles and external reveals. Keep the reveal notification separate because it tells long timelines to draw every step immediately for a jump.

A background wake can reopen an exchange before its recap. Find the live exchange from the latest source item rather than the last drawn block; keep continuation calls in the normal summary, not a second drawer. Test actual browser replacement, manual expansion, folded history, recap wakes and reload. A lazy collapse can retain its children during its closing animation; checking raw `textContent` then is not a visibility assertion. Use the latest-text slot and folded header state, or browser-visible locators.


## Optional sidebar entries need both setup and list results (#2934)

A paged list can publish rows before its independent source-status request completes. Gate the optional Personal agents section on both results, not merely a loaded count, and keep its subscription mounted while hidden. An `agents` event that says the list changed (`session_ids: []`, which the hub sends when a source is added or removed, when its listing starts or stops failing, and for an extension's keyless `agentsrc.updated`) must reread source status as well as sessions in bounded mode; otherwise enabling a source leaves the entry hidden until a reload. An event naming sessions rereads only the sessions, and the status with them once it is a minute old (#7681): the status read asks every source's extension in turn, and a session's new message does not change it. Cold failures with no conversations stay hidden, while refresh errors for existing conversations retain their retry UI. Regress both result orders and live empty/setup transitions under StrictMode.

## Edit the saved sidebar arrangement by group ID (#28869)

An assistant switch changes the visible groups. Merge its group edits into the saved order by ID so other assistants' groups keep their titles, positions, and assignments. Legacy navigation replaces the whole `pages` object on a write. Carry along unedited fields, including another client's `more: false`, even when the Web sidebar does not use them to render.

## Report evidence is separate from report prose (#2554)

The supervision feed's `body.evidence` is a separate array, not part of `body.text`. Hide that array only in the report renderer: preserve authored links and newlines in the body, as well as review-checklist evidence. The server also carries report evidence into its supervision prompt and uses it to validate completion handoffs; removing the wire field would change supervision behavior and break compatibility. Check the actual feed renderer, including expanded progress reports, rather than filtering URL-shaped text.

## Extension lifecycle controls use manager metadata, not configuration (#2355)

- `source: installed` does not grant a full-rights web client owner-only management of local or attached installations. Market lifecycle actions follow the manager-owned `origin` and the existing endpoint policy; a manifest field or arbitrary URL cannot grant that capability. Keep unavailable controls visible with a reason rather than inventing an API request.
- A saved Auto-upgrade preference is not its effective execution state. Show the saved value while separately explaining extension-disabled, removed-market and manager-global pauses. Read global preferences and catalog refreshes with the same explicit manager as the extension; a default-manager read can describe the wrong same-ID copy.
- Preserve dirty configuration when maintenance reads or lifecycle writes return an entire detail. A catalog with a newer version must not become a misleading “no new version” notice merely because the background upgrade list has not caught up; use the catalog's authoritative `upgradable` result and retain the consent preview.

## Leaving a page is more than its Back button (#2800)

- A guard on the page's own Back covers one way out of several: another row in a list beside it, another category, the sidebar, browser Back and a reload all unmount it without asking. Keep unsaved edits outside the component (in memory, keyed by owner and item, cleared on a new credential) and put them back after the first read is shown, so the existing save bar marks them; mark the list row too, and use `beforeunload` only for a reload or a closed tab, which memory cannot survive.
- Keep what the user changed, not the whole form: store the draft with the configuration it was made on and, on return (or a newer read), put only the changed fields on the configuration just read. A whole-form snapshot shows another device's change as the old value, and Save quietly puts it back.
- An item page pushed over its list needs its own Back to go back (`history.back()`), not to replace the entry with the list's URL: a replace leaves the item's entry under it, so the next browser Back reopens the item. An overlay open over the item has its own entry on top; take its marker (`takeOverlayEntry`) and go back past both.

## Chat states need their way out, and fallbacks need a second trigger (#2450)

- An action that ends a card leaves the same receipt an answer does; a card that just vanishes reads as a failure. Name it in words on its own row, not an icon in the head, so it is not mistaken for "close".
- When the composer says Working…, Interrupt and Esc must work too: derive both from the same condition (`state === "working" || awaiting`), not one from `state` alone. A state that otherwise only times out (`awaiting` lasts `AWAIT_MS`) must also end on the action that ends it: once the hub takes the interrupt, or Working… and Interrupt stay and a second press sends another stop.
- Do not put a native `confirm()` in front of a reversible step such as replacing the draft: replace at once and offer Undo that restores the text, its quotes and the caret. Offer it for everything the step drops: a box with no text but a quote or a comment card on its bar loses the user's own writing too.
- An older-hub fallback that re-reads on an event the older hub never sends stays stale. Re-read when the data it reads first arrives (here: the chat's row in the store), and stop watching once it has.

## Cards in a scrolling flex box: `shrink-0`, and `overflow-clip` for sticky (#2017)

- A flex child with `overflow-hidden` has a `min-height:auto` of 0, so flex squeezes it below its content when the box above the input is full. The card's footer (the answer buttons) then sits below the fold, and a receipt can be squeezed to a fraction of its content. Give every card in that box `shrink-0`, not only the one that was reported (`Card`, `AnsweredCard`, `DelegatedCard`).
- An `overflow-hidden` ancestor is the scroll container a sticky footer sticks to; clip with `overflow-clip` instead (`scripts/ci/web_token_ratchet.py` refuses both in one class list). The sticky offset also has to cancel the scroller's padding (`-bottom-1` for the dock's `p-1`), or the body shows under the footer.
- The same holds for a box's own child: a code block that hid its overflow for its rounded corners (`.prose-j .code-block` in `styles.css`) was the scroll container of its sticky title bar, so the bar never left the block's top while a long block scrolled (#25133). `overflow: clip` keeps the corners; a sticky child with an opaque fill (`background: inherit` from the block) keeps the code from showing through it.
- **A header can't stick inside a box that scrolls sideways** (#40436): `overflow-x: auto` makes the box a scroll container both ways, so a wide table's `position: sticky` header sticks to the table and never moves (`overflow: auto clip` frees it in Chrome 156 and later only). A scroll-driven animation (`view-timeline` on the table, `translateY` on its `<thead>`) works in every current engine. Three traps: put it inside `@supports (animation-timeline: …)`, or an older browser plays it once and leaves the header at the table's bottom; Chromium keeps an animation that starts out finished on the main thread for good, where it trails the scroll, and a chat opens at its end with the table already past, so run the range far beyond the distance and hold the last keyframe; and the page reads the header's rectangle a few frames behind what the compositor draws, so a browser test polls it. Check the compositor by scrolling (CDP `Input.synthesizeScrollGesture`) while the page's script is blocked and comparing screencast frames.
- jsdom has no layout; check it in a browser with `scripts/test/web_card_actions_e2e.py`, which asserts the button row's box is inside the viewport and the dock's visible area.
- The assistant's Pending tray is itself the scroller, so cards inside it must not open a second scroll box (`PendingCards narrow`): the sticky answer row then sticks to the inner box and sits below the tray's fold. The action bar holding the tray also has to `shrink` with the dock (`min-h-0`), or on a short window it stands taller than the dock and the card's answer row ends up under the composer (#3083). Check with `web/e2e/ask-card-dock.mjs`.

## A native select's arrow ignores the field's padding (#2314)

- A `<select>` styled as a field (`bg-field`, `px-2.5`) but left at `appearance: auto` still gets the browser's arrow, drawn where the browser likes: Chrome pins a bold black arrow 2 px from the right edge and adds its own inset on the left, Safari drops the author padding altogether and draws ⇕. Every select in the app showed it, differently in each browser, so measure in both Chrome and WebKit.
- Fix it once, in `styles.css`: `appearance: none`, the icon's chevron as a background image, and right padding for it. The rule has to be unlayered (like the touch-screen font-size rule), or the `px-*` utilities win and long options run under the chevron. A background image cannot read `var()`, so the chevron's color is written into a light / dark token and a test keeps it equal to `--ink-3`.
- To check the arrow in a screenshot, diff the select with and without its background image; with the text made transparent too, the right padding must be plain fill, which also proves no native arrow is left (`scripts/test/web_select_chevron_e2e.py`).

## Settings layout tests need real scroll regions (#2197)

- A flex child with `overflow-y-auto` also needs `min-h-0` and `min-w-0`; otherwise adding a sidebar can expand the page rather than give each side its own scroll area. Check geometry and wheel input in short windows, not just class names in jsdom, and retain 640 px / 320 px boundary checks.
- `lib/viewport.ts` caches each MediaQueryList. A responsive test mock must expose a live `matches` getter (and deliver change events when testing an in-place resize), rather than capture its first value. Pin the test language explicitly: a shared Chrome's browser preferences can differ from the test driver's locale.
- A host-owned secondary page under a connector route must opt out of the connector split-detail layout (#2412); otherwise the record ledger keeps an unrelated connector list beside it. Scope category-button assertions to the settings navigation: a secondary page's Back button can have the same label as its parent category. Legacy path aliases also need normalization on browser history events, not only on initial mount.
- Continuous deep-link reloads hit a Vite development-module fetch failure during this check. Keep the failure record and rerun against the production build with the same mock hub; a working initial dev screenshot does not prove reload/share behavior.
- A route change in lazy Settings can still alter the first screen. Calling `useShownOffline` with options kept its controlled-hook branches on the startup path. Match the existing offline result to the route owner in Settings. Importing the Settings path parser before the URL builder also reordered Vite's preload dependencies for other pages. Keep the parser behind the integration codec and compare the normalized production counts for each language on the same base (#17762).

## Message provenance is independent of model roles (#2125)

- An automatic or relayed input can legitimately have model role `user` without belonging in a user bubble, pending-message echo matching or the user-input navigator. Carry structured provenance through display parsing and cached pages; test these consumers together. Legacy relay inference requires the complete machine template, and an app user's protected quotation must suppress inference. Use transcript-backed metadata for long-lived history rather than a short-lived echo record.
- Source folding uses the chat typography tokens. Unlayered `.prose-j` rules override component-layer inheritance unless the component deliberately pins that inheritance; otherwise narrow-screen folds can clip half a line.

## Pushed batches follow more_after too (#1118)

- A contiguous reconnect replay can still be incomplete when its final batch carries `more_after`. Follow that flag on pushed batches as well as HTTP pages, continuing from the updated contiguous coverage cursor through the existing gap-fill timer; do not wait for another push to reveal a gap.

## A poll that keeps its last answer must still redraw on failure (#1905)

- `useUsageWindows` keeps the last answer when a refresh fails, and the bars judge its age (`stale_at`) at render time. A failure that sets nothing renders nothing, so kept numbers would stay "fresh" until something else redrew the sidebar. On failure it hands back a copy of what it keeps (`kept.slice()`): every consumer renders again once per poll and judges with the time now. Anything judged against the clock needs a clock or a render, not only new data.

## State updaters stay pure under StrictMode (#1165)

- Keep React state updaters free of mutations to refs. Echo matching claims transcript IDs, so do it in the effect, then pass captured IDs and a timestamp into a pure pending-message filter. Exercise sending and transcript delivery under StrictMode to catch double-invocation failures.

## A cancelled frame must clear its pending marker (#2060)

- An animation-frame ref used as a coalescing guard must be reset to zero whenever cleanup cancels it, including the final unmount cleanup. React StrictMode replays initial effects: a cancelled nonzero marker can then prevent every later scroll, resize and transcript change from scheduling another measurement. Test the empty-to-loaded transition under StrictMode, and exercise the actual browser; non-StrictMode component tests can miss a navigator that never appears.

## A "still mounted" ref is set on mount, not only cleared (#24423)

- `const alive = useRef(true)` with `useEffect(() => () => { alive.current = false }, [])` breaks under StrictMode in
  development: React mounts, runs the cleanup, and mounts again, so the ref stays false and every `if (!alive.current)
  return` after an `await` drops the work. Put in terminal's button spun forever in the dev server (and so in every
  Playwright run against vite) while its component tests, rendered without StrictMode, passed. Set the ref in the same
  effect (`alive.current = true; return () => { alive.current = false }`), and render the component under `<StrictMode>`
  in at least one test that awaits something before it acts.

## A hand-over to another page keeps its own deadline (#24423)

- Put in terminal leaves a command in memory for the Terminal page and navigates there. Its first fallback ("copy it
  after 15 s") ran in the receiving page and started only once that page showed the command's terminal; a page that
  never got there (the shell closed on another device, so the page showed another; the computer offline; the user
  leaving) dropped the command after a minute without a word. The sender now starts the deadline when it hands over
  (`lib/pending-paste.ts`), so it fires wherever the user is, and the receiver gives up at once when what it shows for
  the address is final and is not that terminal (`missedBecause`). Test the hand-over with the receiver never mounted and
  with the address's target gone.

## Hover ownership is not an idle-fade timer (#2168)

- The navigation rail may linger after activity, but a hover card must leave in its mouse-leave handler. Connect rail/card hit zones with the card wrapper's padding rather than a grace timeout; clicking or selecting card text must not bubble into the rail's pointer-capture gesture. Keep captured drags and keyboard selections distinct from pointer-owned previews.
- The current viewport input is not an interactive preview (#2298). Without a preview, every mark stays at the short tick width and height; current-position emphasis uses color only. Generate bell-shaped shoulders only for hover, keyboard selection or captured dragging, and check equal idle geometry after scrolling and pointer exit in the actual browser.
- An interactive preview can appear under a stationary pointer while keyboard selection moves. Entering that card must retain the selected identity/window, not recenter it on the viewport owner. Browser tests must move outside both hit zones before checking idle fade, and measure actual exit-to-removal time rather than waiting for the old delay to expire.

## Full-history positions are not a tail-window count (#2338)

The web's `turns=2` initial page and two-turn cache deliberately preserve a small first screen; projecting ticks from those lines cannot enumerate the conversation. Fetch only server count/identity/sequence metadata for the rail, and wait for selection before loading older bodies. Keep backward coverage contiguous; do not merge isolated target windows into live coverage. Count genuine queued inputs by identity, deduplicate text/image siblings, and never use model-role `user` or `session.info.turns` alone as the total. The compact index and its per-history excerpt cache can now sit in the lazy rail chunk. Keep a selected historical window's cursors separate from the live subscription. Using the live view's last sequence for either direction can silently skip records or cause an unbounded continuity pull (#15813).

## Render-count tests must separate store pushes from live clocks (#1989)

A Profiler counts every commit beneath it, including status clocks and deferred mount work unrelated to the store update under test. Drain mount timers before taking the baseline, keep time fixed during the measured push sequence, and explicitly flush the real store's batched notifications inside `act`. Freezing timers without delivering those notifications can make a zero-redraw test pass vacuously: retain all negative assertions and add a positive control proving a current-conversation update still redraws and changes the DOM. Clear timers and restore real time after unmounting each test.

## A scroll handler sets state only when its answer changes (#2998)

A handler that runs on every scroll event (each frame of snap scrolling or a smooth `scrollBy`) and every `ResizeObserver` report must not call `setState` with a new object each time: `Object.is` never matches, so the component and all its children render on every frame (an extension carousel rendered its tiles once per scroll event). Returning the previous state from an updater is not enough either: React skips that render only while the component has no pending work, so a same-state resize report still rendered once and the next real change rendered twice. Keep what is shown in a ref and skip `setState` when nothing changed (`Carousel` in `web/src/views/extensions/ViewBody6.tsx`). Count `<Profiler>` commits for unchanged scrolls, unchanged resize reports and one real change (`web/src/views/extensions/ViewBody6.renders.test.tsx`).

## Streamed stat grids need the same text bounds as snapshots (#1703)

Fixed grid columns do not constrain a value's painted text. Give each cell `min-w-0` and its value `truncate`, retaining the full DOM text and title. The legacy renderer can already have these guards while a separate native stream renderer omits them. A six-column grid exposed overlapping values that looked fine with two columns. Regress the native snapshot/delta DOM contract, then check real wide/narrow light/dark browser geometry; jsdom cannot prove clipping.

## Notification preference writes need hub ordering (#1285)

Ignoring an older PUT response cannot stop its request from committing last. Serialize notification and manager-push writes together, keep confirmed preferences separately from queued intents, and send only the changed fields. Remove a failed intent before rebuilding the optimistic view, so another field's save does not silently retry it. Reads started during a write need completion fencing too. Regress authoritative commits and reloads with a deferred transport; response-only checks can pass while the hub retains the wrong choice.

A queue also survives in-place sign-out and re-pairing. Bind it to the credential generation when enqueuing, retire unsent intents and fence late responses, rollback and cache writes when that generation ends. Exercise the real REST client with synthetic token A/B fetches: an `api()` mock hides its deferred token lookup. A late old-session 401 must not invoke the new login's sign-out callback; current-session 401 handling must still work.

Retiring a generation must also wake mounted consumers to read the next generation's preferences. Another tab's token replacement can leave Settings mounted; an effect that loads only on mount strands an aborted initial read or a hidden manager switch. Subscribe to the generation independently of the preference value, bind loading state to it, and test actual components with abort-aware fetches rather than manually loading the new login in the test.

## Connector sends acknowledge one draft revision (#1286)

- Keep an editable composer's text and quote together: clear them after success only if neither changed during the send or its refresh. Comparing final text alone misses edits away and back to the same words. A synchronous ref admits one send before React rerenders, and the manager, item, source and thread scope its local draft and pending state. Exercise delayed success, failure/retry, quote changes and ownership switches in both chat and GitHub comment modes.

## Task detail saves acknowledge each field independently (#1478)

A fresh task object can be an unchanged list read or an unrelated status update. Keep title and notes drafts with separate local and saved revisions: clean fields follow authoritative changes, while dirty fields survive reads and the other field's save. A successful PATCH acknowledges only its submitted revision, including edits away and back during that request; a failure leaves the draft available for another blur. Admit saves synchronously, and retire callbacks when the task or credential generation changes before starting a follow-up read or reporting an error. Regress the mounted detail through the real store and REST client with deferred synthetic responses, rather than asserting helper state alone.

## Mail send admission must precede React updates (#1251)

A busy button protects only its click path after rerender. Mail shortcuts and form submission need the same synchronous ref guard inside the send function, acquired after validation and released on failure. Keep it held after success until the composer closes. Regress mixed events in one React batch with a deferred transport, then check failure/retry, successful close, recipient validation and IME controls.

## Optional recipient fields participate in the whole draft lifecycle (#1290)

Adding Bcc to the request alone leaves Bcc-only edits lost on dismissal and Bcc-only sends blocked by a To-only button gate. Use all three recipient fields for admission and validation, and include Bcc in draft initialization and dirty detection. Test an edit that changes only Bcc, then dismiss/unmount, reopen, fail, cancel and succeed; also run the existing owner and send-once suites with Bcc to retain their thread-header and manager-routing guarantees. Browser send stubs prove request construction and UI behavior, not provider delivery.

## A word turned into an icon at a row's end (2026-11-07, sidebar source marks)

- Everything at a sidebar row's end steps aside while the row is hovered (`group-hover/row:invisible`, for the ⋯). An icon's own `title` therefore never shows to a mouse user: the pointer that would hover the icon has already hidden it. Put the icon's name into the row's own tooltip as well, and keep `role=img` + `aria-label` on the icon for screen readers.
- A source can only be told from fields the row already carries: there is no single "kind" field. Terminal engines put a pane ref in `pane_id` (`orca:` / `herdr-core:` prefixes, herdr bare); desktop apps' own chats have no pane and say so elsewhere (`space_kind: codex_app`, `host: paseo`, the `orca` runtime's `source_instance_id`). Test each with the fields a real node sends; the mock hub has none of the desktop ones.
- In Playwright, `scroll_into_view_if_needed` did not scroll the sidebar's own `overflow-y-auto` list when the row was in the last few pixels of the window; `hover()` then fell outside it and `:hover` stayed false. Scroll with `page.mouse.wheel` over the list, then assert `el.matches(':hover')` before checking a hover state.
- Two marks that differ only in color fail color-blind users, and at 16 px two framed icons (terminal box vs window box) read as the same rounded square, next to the todo icon's box as well. Give each kind its own silhouette (a frameless prompt vs a framed window).
- A row's title is `flex-1` (basis 0) and an end tag `shrink-0`: the tag keeps its whole width and the title takes what is left, so a selected row with a mark, a runtime tag and the ⋯ cut the title to about 5 characters. Give the title `basis-auto` when end words exist and let those words shrink first (`min-w-6 shrink-[20]`). Screenshot the selected row with the mouse moved away, and a sidebar tall enough that the usage card does not cover the list.

## Listeners on an element React may replace (2026-11-07, #1309)

- The chat's scroller is a different element once an agent's session arrives: the page's frame changes (a terminal to switch to), and React reuses the old `div` for something else (it became the composer dock). Effects that bound a `ResizeObserver` and wheel / touch listeners to `scroller.current` once (`[]` deps) kept watching the old one, so on an agent's page opened by its address the chat stopped following content that grows after layout (streamed Markdown): the live reply's last lines sat under the composer. Navigating from the sidebar never showed it, because the session was already there. Keep the element in state through a callback ref and list it in those effects' deps (`ChatView.tsx` `scrollEl`); `web/e2e/agent-live.mjs` checks a page opened by its address.

## Live text and older pages (2026-11-07, #1309)

- `useTranscript` once ended the live text whenever a batch of items had any of the agent's words, and older pages and opened folds go through the same `apply`. The main chat did not show it (its delta comes again 80 ms later); an agent's does not come again while a tool runs, so scrolling up or opening "Worked for …" blanked it for minutes. Only the newest items (pushes, the first page, a pull) may touch live text, and an agent's is recomputed against them from the last delta, not cleared.

## Native extension delta boundaries (#5956)

- Keep the generated native wire tree canonical until display. `readView` is intentionally a lossy legacy display reader; reducing its output loses field presence, required empty collections and unsupported native nodes. Validate/stage complete operations before committing, and never turn an invalid `before` into append.
- Callback IDs are not globally unique or authority: bind handlers to stable node keys and their event slots. Keep drafts outside section/run React lifetimes; a move can remount a composer even when its node key is unchanged. Snapshot recovery never replays an action.
- Validate raw version literals before `JSON.parse` rounds them, but do not mistake scalar-map fields named `version` for envelope versions. Injected-transport and jsdom checks are not Deno/backend or browser-geometry evidence; leave real activation and screenshots gated on that integration.
- Bind callbacks to the snapshot that rendered their control. An old DOM handler must not borrow a newer callback/version; equally, rebinding observers or moving a run must not replay an unchanged More callback. Remember automatic observations in the keyed session, separately from explicit presses. Late failures from a retired epoch must not cancel the recovered epoch's work.
- Same-version snapshot equality ignores object-property order but preserves absent versus present-empty fields. Schema validation alone does not enforce chart-series alignment: reject differing label counts/order before rendering. Reuse native field defaults with safe temporary names (wire field names may be `__proto__`), never prefill secrets, and use the shared UUID helper for plaintext LAN origins.
- The opt-in native wrapper now binds root chrome/search/filter/tabs, diff loading/context/viewed callbacks, reply/inline-comment drafts, row controls/actions/sparks, and media/grid/carousel fields. The legacy drawing is unchanged without the adapter. Native callbacks and confirmations carry the displayed key/action/version; collect and freeze submit values before awaiting confirmation. Keep native drafts until the manager's canonical update confirms their removal, not merely until transport delivery resolves.
- Tag negotiation is not field negotiation. `nativeStreamGap` / `nativeRenderGap` suspend native interaction and return the caller's unchanged legacy fallback with `onGap`: advanced chart kinds (area/candlestick/donut/pie), explicit chart-series and badge colors, legacy `refresh_after` timers, assistant nested `pages` / assistant-only action navigation, hues absent from the web design system (amber/yellow/teal/indigo/pink), and missing native icon glyphs are still gaps. `action.push` requires a navigation adapter, hub ref/path images require an owner-bound media resolver, and diff `context` requires a manager-correlated, validated native lines result. Secrets are blank and non-editable in this stream seam and are excluded from submit/confirmation values. Never infer media provenance or invent an endpoint/envelope from a ref.
- Local native state is scoped to a page and node, with diff state/caches fenced by path/revision and epoch. Persist reply boxes, inline drafts, menus, file-tree filters, line selections, focused selection and keyed scroll independently of run/section lifetimes. An automatic diff load is remembered separately from explicit loads; successful transport delivery without new hunks must not cause an observer loop. Normalize an absent negotiation gap to `undefined`: changing an effect dependency from `null` to `undefined` after the first snapshot accidentally suspends and resumes the newly ready page.
- The app socket routes canonical native UI envelopes separately from broadcast replay. Callback receipts settle only after the matching session/epoch reaches their consumed revision; empty deltas can retain their revision or advance exactly one, and nonempty deltas advance exactly one. Receipt presentation deduplicates by session/epoch/event ID rather than request correlation. Explicit uncertain-event retries preserve the original event and values across recovery, even when the tree's callback has changed; they never borrow the new callback.
- Native event slots come from the component surface, not `Action.submit`: a button that collects fields is still a `press`; review/composer buttons use `submit`, while ordinary diff draft/comment/reply/viewed actions use `press`. Match the manager's saved-tree locality check. Native SDK callbacks receive string-value records: send `{}` for a plain press, not the protocol's valid-but-different `null`, which the default callback parser rejects as ambiguous. A large update may arrive as a full snapshot with the event's request ID; apply it atomically, but settle only read requests on snapshots. Settling an event there drops its later receipt, losing toasts and native push/pop results.
- A cached feature list and a WebSocket's open event are not the new connection's authenticated hello. Wait for that hello before choosing a full-page HTTP/native path: briefly mounting the HTTP component page allocates an invisible source session, twice under StrictMode, and repeated navigation exhausts the manager's page quota. Retain the negotiated native stack across reconnects; bind it to the current credential generation, hub group and actual default manager. Dispose sessions on non-cached `pagehide` as well as React cleanup, since a full document navigation does not unmount React first.
- Settings extension pages must pass their resolved owner into `ExtensionUI` (#1487). A pinned REST prefix only routes HTTP; dropping the prop lets a non-default owner's page allocate the default manager's native stream and execute its same-id extension actions. Cover explicit and inferred routes through the real REST client and native adapter, including redraws, page switches and late-allocation cleanup.
- Native page sessions are not Agent sessions. A manager's `extension.ui` confirmation must match the active page's actual manager, session and pending saved Action exactly before the shell presents it. Use the existing manager-routed interaction endpoint only after an explicit native choice; never manufacture an Agent session or weaken the generic Agent approval guard. Retire the event pump before presenting navigation receipt effects, since a synchronous page disposal otherwise rejects a successfully completed action.
- A real browser can flush an external-store publication between capture and bubbling listeners. Recording focus/selection in input capture restored the previous controlled value before `onChange` could read the user's text; jsdom's `act` batching hid it. Record after the event in a timer task (not a microtask), and do not overwrite saved selection while programmatically restoring focus. Verify typing and a keyed move in Chrome, not just jsdom.
- Capture the slider's dispatch when its gesture begins; a same-key replacement must not lend it a new callback at release. Scope optimistic controls by kind/name/action, reconcile drafts when their canonical value changes, and refuse secret drafts at the session boundary. An unchanged empty canonical value is not an invented submit acknowledgement; authoritative correlation still belongs to the manager. A version change cancels a pending search debounce while retaining its unsent local query; the user must edit again rather than replaying a stale event.
- Observer attempts rejected while another request is pending are not delivered callbacks. Do not consume More/diff-load observations until the page is actually available. Successful mutations can have no lines projection; `readResult` returning null must not turn successful transport into a viewed rollback. Diff picker/cancel closures must follow their native local identity, and unknown-end expansion must convert `Infinity` into the returned finite extent before persisting JSON-only state. Hub avatar/thumbnail refs need the same provenance resolver as full images, including avatars nested in headers and comments.

- Bound initial hello negotiation when authenticated HTTP works but WebSocket upgrades fail, and keep the selected HTTP page after a late hello to avoid allocating another source session. Only a correlated `expired` lifecycle error permits reopening with a new open ID; transient `inactive` and unclassified failures retain the page for a read-only retry. A lost initial snapshot must instead reuse the original open ID and complete body, with deduplication owned by the manager.
- A mixed native/HTTP stack needs one history owner. Delegate fallback pushes/pops to it, mount a gap fallback only in that owner, and replace the top at the existing eight-page limit. `bare` suppresses headings, not full-page chart axes or split layouts. Ambiguous/rejected receipts settle native controls as false for optimistic rollback, without fresh callbacks; bounded receipt history evicts entries instead of terminating a healthy page.

## Delete chat follows what the hub keeps hidden (2026-11-07, #6433)

- "Delete chat" is the agent sessions' archive (out of every list, back when used again), and its client rule drifted from the hub's: the hub widened what stays hidden (`done` / `unknown` in #1461, `interrupted` in #5974) while the web kept `status === "offline"`. Codex App threads report `done` / `idle` / `unknown` for 72 hours and have no terminal to close them from, so their rows had no way out of the sidebar. Gate on the statuses `stillDeleted` keeps out, not on what the hub merely accepts. Since the follow-up, `idle` is kept out too: the user asked for it to go, and status alone (done → idle when seen, a Codex App thread reading done / idle for days) is not new work; only a running turn, a newer `updated_at` or a pending card brings it back.

## Neutralizing status colors without losing selection or code meaning (2026-11-07, #6183)

- Pending permissions, plans and needs-you counters are routine work. Use the semantic attention role through marks, pills, rows, task docks, automatic groups and the phone shell; changing only the approval card leaves the sidebar and header red.
- Legacy tint names are consumed across built-in pages and selected extension themes. Keep success/caution/AI tints pale in both paths; approvals and Needs you must use explicit neutral surface tokens instead of borrowing those tints (#6451). Retain a distinct neutral selected surface and separate solid danger fill from readable dark-mode error text.
- Status tints also used to color code comparisons. Give content diffs dedicated diff tokens so added/deleted lines remain independent of status-surface changes. Update color-specific regression expectations to the intended semantics, not merely remove them.
- Pale blue sent-message bubbles need contrast checks of their children, not only their body text: dark `ink-3` reaches only 4.38:1 on `#1d3557`, so locally use `ink-2`; accent focus indicators fall below 4.5:1 in both schemes, so locally use `ink`. Keep quote/attachment semantic text instead of restoring white labels (#6451).
- Before/after browser captures need the same synthetic HTTP/WS fixtures, viewport, fonts and time. Open the actual app and exercise Allow / Approve; a screenshot of a standalone component or a real-data page is not interchangeable evidence. Compare computed neutral fills rather than inferring color from a legacy class name.

## A live card inside work the hub folded (2026-11-06, #3434)

- **`fold_work` hides the step a card hangs on**: a chat opened (or reloaded) while a workflow runs gets the turn's work as one `fold` item, the Workflow call inside it, so "the run's card stays in the open" never sees the call. Pulling the step out of the client's groups is not enough: find the folds whose `[ts, fold.until]` holds the run's `started_at` exactly (the node sets it from the call's own line; a tolerance picks the fold that ended just before the call) and fetch them (`foldsHoldingCalls`, `SegmentView`; since #2631 the card stays inside the folded summary, so the web fetches the folds when the reader opens it and `foldsHoldingCalls` is gone). Remember what was asked per mounted exchange, not per page: `useTranscript` keeps no cache, so another chat and back (or a rewrite) brings the same fold id back, and a page-wide "asked" set left the card buried for good. Check with the mock hub's `fold_work` on, not only with live pushes, which are never folded.
- **A card that only stays out of the fold while running vanishes when it ends**: the step becomes an activity, folds into "Worked Xs" and remounts there folded, so its end (the chip turning, the summary, a failed run's error) is never seen where the reader was looking. Keep it out of the fold for as long as it is a card (the hub lists the run), and let it fold itself in place.
- **The hub's newest-60 cap shifts a block shown from its first rows**: each new agent anywhere in the run drops the oldest listed one, so a block that shows its first 12 loses its top row each time. A block the cap cut into shows its last rows, with what is hidden (and what is not listed) above them.
- **Progress pushed every ~1.5 s must not reach every exchange**: putting `session.workflows` in the chat context rendered the whole chat on each push. The context carries only which calls have a run and which still run (`workflowCallsKey`), and each card reads its own run from the store.
- **Element screenshots of a card taller than the window** come out clipped under the sticky header: make the window tall enough for the card, shoot, and size it back (`web_workflow_cards_e2e.py`).

## Working marks on assistant conversation rows (2026-11-06, #5862)

- Assistant conversation rows use `showState={false}` to retain their chat / pin icon and timestamp rather than the full Agent-row presentation. That must not suppress the working `StatusMark`: use the existing status token while working, restore the idle icon when work ends, and leave the timestamp and layout alone.
- Automatic conversation groups have their own working tally; that does not cover individual recent or pinned conversations. Regress first load and live session updates for both, including pinned `/agent` chats and legacy hubs that only report `status`.

## Unread marks on Persona chat rows (2026-11-23, #13425)

- **A row that hides its state hides every state it does not let through**: `showState={false}` kept the chat icon in the slot, and #5870 let only the working arc back in, so an unread Persona chat under Pinned or Recent looked read on the web while the main row and the iOS and Android drawers marked it. When a row turns its state column off, list each state it must still say (working, Unread, Just finished, needs you's count) and regress each one on that row.
- **One slot, one rank**: a lead's arc for work running under it and the lead's own state compete for the same 14 px. Decide by the list rank, as iOS's `RowStateMark` does: its own needs you, working or Unread wins; Just finished ranks after Working and gives way. Draw Unread with the predicate the row uses (`unreadShown`: a turn a usage limit stopped is drawn seen), and count with the same one, or a folded heading counts a chat its row draws read.
- **Count what the reference tally counts, in its words**: the folded heading reuses the Agents list's `StateTally`, which counts Unread but not Just finished, and whose spoken label said "Folded agents"; a list of chats needs its own noun (`chats`), or a screen reader hears agents.
- **A chat on screen is seen on every store update**: `set` marks each viewed chat that turns Unread seen at once (`seeViewed`), so a test of "a later reply brings the mark back" must close the chat's view first; with it open, the reply is seen as it lands, as it should be. In the browser, the open chat's row is the current row, medium weight like every current row: check a read title's weight after leaving the chat.

## Knowledge counts change pill wrapping (2026-11-06, #4047)

- **Rendering categories before counts still shifts the first screen**: on a narrow screen, one extra digit in the selected category can wrap the final pill onto another line. Do not guess digit width or fix the width of loaded pills. Without a cached list, show only the existing `Loading` below search, then mount filters and content together when the list arrives. Keep the loading notice in that branch too, so newly inserted filters cannot push it down (following #4029's one-time display approach).
- **Loading gates distinguish empty lists from failures**: an empty list object is loaded and cached data can display immediately; a first-load failure must still allow category switching or retry. Search is independent of category lists and must not be blocked by this gate.
- **Validate real layout**: jsdom checks timing only. Measure wrapping with Playwright + mock hub at width 390, using `layout-shift` over 4 seconds after navigation, excluding `hadRecentInput`, with 3 repetitions per group. Also delay list responses and capture light / dark loading and loaded states. Pin time and animation frames for before / after comparisons, checking loaded pixels rather than mistaking timers or animation for layout changes.
- **Later (2026-11-14): the count left the pills**. Holding the pills back until the count arrived kept the first paint still, but picking another kind still changed the selected pill's width, so the row re-wrapped and every pill after it moved, and an uncached kind took the whole row away while it loaded. The pills now carry no count (each section under them says how many it holds), so they paint at once and never move; `web/e2e/knowledge-kind-chips.mjs` measures every pill's box while each picked kind's list read is held (a mock answers in milliseconds, so without the hold the loading state is never measured) and once the list is drawn. The iOS app still shows the count on its selected pill. A width that depends on the selection is the bug: remove what varies before reaching for reserved widths.

### Confirmed facts belong to the requested entry (#1341)

- A detail pane can retain its old response while its route changes. Key the editing boundary by requested kind/id, opaque credential generation and the actual default manager; capture that manager and token on reads and writes, and fence late results as well as submission. The server canonicalizes source IDs, including recording UUID case, so response ownership follows the captured request rather than raw ID equality. After a successful write, a failed authoritative read needs a read-only retry; returning to the save action can repeat an already accepted mutation. Admit saves synchronously before React renders busy state, and send only the confirmed-facts field so unrelated metadata and locks stay intact.
- Captured credentials must still use normal sign-out on a current-owner 401. Explicit token requests opt in with their opaque credential generation, and recovery checks both that generation and the current token. This keeps retired requests and pairing/probe tokens isolated without making expired Knowledge credentials look like retryable save failures.

### Relationship removal needs two authoritative ends (#1482)

- Related-entry display includes provenance such as an item's source chat; eligibility must inspect raw metadata membership and the supported update mapping. Project-to-item corrections update the item with a project removal. A linked item carries its raw source ID, while project item references and detail responses use the canonical storage ID; preserve both identities through eligibility, dispatch and readback. Verify absence, whole-list protection and cleared field provenance on both records rather than relying on the visible links or the PUT status. A rejected attribution write can leave both edges removed and locked while an extension still owns one list.
- Multi-entity removals can fail after saving one end. Keep the original intent outside the rendered row and retain an accessible pending correction after dialog dismissal, refresh both ends after rejection, and offer the same idempotent correction even when the row disappears. After an accepted request, retry failed verification with reads only. A successful HTTP status from an older hub can still leave the relationship unchanged.
- React Strict Mode rehearses effect cleanup on mount. Recreate a verification abort controller and restore its live flag in setup, then exercise the actual detail component under Strict Mode; a permanently retired mount can otherwise leave every confirmation inert.

### Persisted computer-app approvals survive live control being unavailable (#1489)

- The approvals list and revoke use manager settings, so render them outside the online/enabled control gates. Display and encode the returned identifier verbatim: it may be a bundle ID, a `name:` identifier or `screen`.
- Apply the successful DELETE's complete list, and invalidate earlier reads when admitting the write. Aborting a request alone cannot fence a transport that already has a response. Machine routes ignore the manager header in favor of current ownership: a captured header is not a precondition. Enforce `expected_manager` against the hub's single captured routing target before relay; a receiving-manager check cannot protect a handover to an older receiver. Mint the acknowledgement at the hub and retire prior mutation admission on refresh. Use a guarded mutation path that legacy receivers cannot match, so a hub downgrade after the capability read also fails safely. Removing a saved record does not enable `app_approval`; future-prompt copy must be conditional. Bind confirmation, retry and finalizers to the machine, actual manager and credential generation; pass captured credentials with their owner so current 401 recovery still works.

## An empty grouping can hide another grouping (#42116)

The Overview digest returns clusters for one grouping at a time. A to-do without a category can still belong to a
project or direction chat. Use the manager's `has_named_clusters` across all three groupings to decide whether to
show the switch. Test a project with only closed items too, since the switch leads to its history.

## Overview with no computers (2026-11-06, #3729)

- No pending Agent does not mean an Agent can be started. Overview's idle summary and cards distinguish "No computers" from "Computers exist, no tasks"; the header must not keep suggesting New Agent. Use the total computer count, not treating offline computers as never connected.
- `loaded` means the first refresh finished, not that every endpoint succeeded. Initial empty arrays must not trigger setup guidance while loading. Regress loading, zero computers, and existing online / offline computers; verify in-browser that buttons open Machines in the same tab. Shared `Button` `href` opens a new tab; use `navigate` for in-app routing.

## Settings titles and paths in help text (2026-11-06, #3595)

- Group titles state their purpose first, keeping any necessary nickname in parentheses; a nickname alone does not explain that the section controls message display. When changing a title, also find Settings paths in help text and check each language, not just catalog keys and placeholders. Assert that help contains the actual title in the same language, avoiding errors pointing to the old name after a rename.

## Retrying failed Settings reads (2026-11-06, #4493)

- Combining settings pages combines their mount-time reads too: moving General's read-only "Runs on" into the full Assistant page duplicates `/assistant` and breaks single-pending-read retry tests. Keep the more complete existing component instead of mounting two readers for the same information.
- Legacy category links need to retain both a nested dialog's query (`purpose`, `manager`) and its new section fragment. Keep legacy query aliases when canonicalizing `tab`; the nested component otherwise opens nothing after an apparently successful redirect.

- Initial hub / assistant reads were inline in `useEffect`; extract a reusable `load` before adding Retry, so first open and button use the same path. Assistant reloads status, scheduled tasks, and memory; avatars use existing `refreshPersonas` with shared-request deduplication.
- Successful retries clear old errors; disable the button or show loading while in flight. Read retries only repeat reads: hub "Check for updates" / "Update hub" are separate write operations, not substitutes for rereading.
- `npm ci` rebuilds `node_modules`; never run it alongside Vite screenshots that depend on them, or temporary services may report missing modules. Finish installation before starting your temporary service; after reinstalling dependencies, stop and restart only your own Vite by port.

## Extension sign-in startup belongs to its identity (#1296)

An auth status push rerenders the sign-in group and replaces inline completion callbacks. Keep those callbacks current independently of startup, or their effect dependency chain sends another empty step and restarts authentication. Key the flow by extension identity and fence success, error and finally with its request lifetime; a shared mounted flag can accept an old identity's response after replacement. Retire on cancel before the parent unmounts, clean up scheduled and in-flight polling, and serialize Next, form submission and Restart before React rerenders. Regress the real group with synthetic transport, status-only pushes, retained fields, late responses, explicit retry and StrictMode effect replay.

## Provider probes belong to an editor opening and its connection (#1314)

- Settings keeps the provider wizard mounted while closed. Fence discovery and connection-test success, failure and busy cleanup by an editor generation and the inputs used by the request, including headers and protocol. Comparing values only at completion misses close/reopen and input changes followed by restoration. Invalidate at commit before promise continuations can affect a replacement editor, and release retired busy indicators so the current editor can retry. Discovery still merges through a functional form update to preserve model edits made while waiting; model selection is not a connection change. Regress with the actual component and deferred HTTP responses, including the saved payload and a fresh request still pending when the retired request settles.
- An import POST keeps running when its dialog closes or changes computer/alias (#8230). Retire that view's close and inline-error callbacks, while preserving the completed import's result notice and the mounted provider list's refresh. Keep the synchronous pending guard until the mutation settles, including across close/reopen; releasing it with the view would admit a duplicate write. A failure after leaving that view uses the existing error toast and names the original computer, so it neither disappears nor replaces the current preview's error.

## About me saves outlive the settings page (#1338)

- Manual Save and leave-page auto-save must share actual PUT ordering, including across remounts. Ignoring an earlier response cannot undo an older write committed after the latest text. Retain the queue only while an editor or request exists, keyed by manager and opaque credential generation; capture the token and check its generation again before dispatch. A replacement login must never lend its token to queued notes.
- A credential generation read during render is only a snapshot. Subscribe mounted editors to same-document token changes and cross-tab storage events, then remount and re-read for the new owner without transferring the retired draft. Explicit-token API requests bypass ordinary 401 recovery; opt into it with the captured generation and require a matching current token, so a current 401 signs out while a retired request or a different probe token cannot sign out the replacement.
- Acknowledgements advance the saved baseline without replacing current text. On leave, compare against the last admitted snapshot too: typing back to the original baseline while A is pending still needs a restoring write. Deduplicate an unchanged pending snapshot, let rejection release the queue for retry, and fence retired callbacks from newer editors.
- Regress the actual settings component through the real API with deferred, abort-aware synthetic fetches. Assert authoritative stored notes, remounted drafts, rejection/retry, empty overrides versus hub fallback, and owner isolation; response-only mocks hide dispatch-time credential lookup.

## Whole-document knowledge settings keep their owner and original identity (#2217)

A settings editor must wait for the loaded document, preserve history, optional rule fields, nulls and tied priority levels, and target the selected manager on every read, picker request and write. Retire old responses when the credential, manager or picker changes. Chat and document `read` without `store` have different fallthrough rules; null document days does not schedule default pruning. Display names and sanitized KB filenames are not item identities: read the original source/id in document metadata. An observed change can fence a dirty draft, but a whole-document PUT without a revision precondition cannot promise atomic conflict prevention.


## Panel identity for workspaces without sessions (2026-11-04, #1646)

- **File and Git panel keys must include the directory**: without an Agent, `sid` is empty, so two empty workspace cards on one machine share the same `mid/sid` key. Open files or a commit in A, then the same panel type from B, and React retains A's preview or Git subview, leaking state across directories. Generate stable keys from machine, session, and directory. Regression tests must cover same machine, empty sid, different cwd, not just static card HTML.
- **Separate workflow state from Agent presentation**: session refreshes recalculate only Agent count and state inside a card, never card order or columns. Board writes use revisions; on conflicts, restore and refetch. Foreground polling and refresh on visibility recovery discover changes; hidden pages stop polling.

- **Stash confirmation must retain identity (#1480)**: keep the listed object ID in the selected row and confirmation, send it with the index, and disable unsafe actions when an older node omits it. A stale refusal refreshes the list but never retries the action; the user must reselect. List responses can contain a null status, so do not publish them as a repository status. Component regressions should use the actual write hook and HTTP client, including cancel, error and refresh paths.

### File upload queues also belong to a credential generation (#1366)

A panel can stay mounted when another tab replaces its credential. Capture the opaque generation and matching authorization when admitting files, including when opening the native chooser. Retire queued files, conflicts and retry controls on replacement or sign-out; fence dispatch, progress and completion independently of React cleanup. Settle cancellation before asking XHR to abort, since transports can ignore abort or deliver late callbacks. An already dispatched server write may still finish.

Exercise the actual hook and upload helper together with a synthetic XHR transport and a real storage event, keeping the same panel mounted. Assert both file identity and Authorization headers: a helper mock can hide a queued file borrowing the next credential. Also cover same-document changes, sign-out followed by the same token, fresh selection recovery, normal progress/cancel/retry and both conflict choices.

### Pending file changes belong to their admitted context (#4453)

Capture the credential generation and panel context before opening a confirmation, editing a name or offering Undo. Retire the action, its retries and its success, error and cleanup callbacks when that context changes; check again immediately before each dispatch. A completed delete's Undo belongs to its workspace and absolute trash identity, so ordinary navigation to another folder does not discard it. Explicit-token requests must still opt into current-owner 401 recovery, while a retired context cannot sign out or reload its replacement. An already dispatched write can still finish on the server.

Hand off the move picker to its conflict question as one sheet, retaining the chosen destination. If a fast replacement closes two stacked history entries together on a phone, their Back cleanup can close the underlying Files panel.

A successful new sign-in is a new generation even when the token is identical. A nonsecret shared epoch lets another tab and its feed cache observe that change synchronously before the storage event. Token and epoch are separate storage writes: a tab that admits work between them retires it when the epoch arrives, and a write already dispatched may still finish remotely. Older web clients that do not read the epoch cannot observe a same-token generation change; if shared storage rejects the epoch, only the signing-in tab can retire that generation. Exercise mounted file controls, the real REST client and synthetic deferred responses, including same-token reauthentication, conflict retry, Undo and ordinary current-owner behavior.

## Popup menus

- React event `currentTarget` is valid only during event handling. Do not read `e.currentTarget` in a functional `setState` updater: deferred execution can see `null`, making the menu open once but fail after closing (found in browser validation of the same-space menu, 2026-11-02). Save the target element in the handler, then use it in the updater. Test deferred updater execution and open / close / reopen.
- A button that toggles a `Menu` must sit inside the menu's `anchor` (#174). `Menu` (`web/src/ui/atoms.tsx`) closes on a `pointerdown` outside its panel and its anchor, so a press on a toggle outside the anchor closes the menu, and the `click` that follows opens it again: the handler's toggle never fires. A sidebar row's ⋯ is a sibling of the row's `<a>`, so it anchors on their parent (`RowMenuFn` in `web/src/views/SidebarParts.tsx`). jsdom's `click()` sends no `pointerdown` and jsdom has no `CSS.escape`, so a test that only clicks passes either way: dispatch `pointerdown`, then `click`, with a `CSS.escape` polyfill (`web/src/views/SidebarRowMenuToggle.test.tsx`).
- After adding status labels, keep titles single-line with truncation, prevent labels from shrinking, and provide full-title tooltips. Constrain actual menu width to viewport minus side margins before positioning by that width, rather than merely moving the left edge; desktop fixed-width menus overflow narrow screens.
- A menu row that opens a dialog must give the focus back to the menu's button first (#2434). The menu keeps the DOM focus on its button and only draws the highlight (other fields on the page keep their keys), but a click focuses the row's own button. `useModalFocus` notes that row as the opener, the row unmounts with the menu, and on close the focus fell to `<body>`; the keyboard path never showed it. `Menu` notes what had the focus as it opened and hands it back (else the anchor, else the anchor's first control: a sidebar row's ⋯ is hidden once the pointer leaves) before `onSelect`, so a row that moves the focus itself (Quote to the composer) still wins. For the same reason Tab closes the menu without `preventDefault`: the browser moves on from the button, not from a control behind an open menu. A test must focus the row before clicking it, as a browser does, or it passes either way (`web/src/ui/dialog-focus.test.tsx`).
- Browser tests closing a menu must wait for removal (`detached`), not just `hidden`; its hidden initial-positioning phase can satisfy `hidden` too early. Wait for specific rows and status text before assertions, avoiding false "missing state" reports before rendering finishes.
- Cards use `overflow-hidden` for rounded corners (`Group` in Settings), clipping overlays opened from rows: the last row's "Confirm delete" / "Confirm revoke" shows only an edge; clicking the button center hits the description below the card (2026-11-04, #1504). `z-index` cannot defeat clipping. Confirm row actions inline (`RowConfirm`), or put real overlays outside the card (portal). Measure the last row; the first row cannot reveal this.

## Modal focus and autoFocus (2026-11-09, #1822)

- A dialog in a React root of its own (`askConfirm`, What's New, the export and fork dialogs) must not take the focus from a passive effect (#36199). React 19.1 and later can hold a Suspense reveal in the app's root on a timer, and that timer can fire before the dialog root's passive effects have run. React flushes them first, the focus move runs the app root's blur handlers (a synchronous update), and the held commit then throws #177 "Cannot commit the same tree as before" from the timer (react/react#37762). `useModalFocus` moves the focus in from a layout effect, inside the dialog's own commit. Giving it back stays in the passive cleanup. Right after a commit's DOM changes, React DOM focuses again whatever had the focus before them, if it is still in the document. So a focus move from a layout-effect cleanup is undone while the dialog is still mounted (its exit). The race only shows with real timers and two roots: `act()` runs everything in order (`web/src/ui/overlay.focus-roots.test.tsx`).
- React focuses an `autoFocus` field (and runs a child's `useLayoutEffect` focus) while it commits, before any `useEffect`. A modal that reads `document.activeElement` in its effect to learn where focus goes back on close sees its own field, so a closed `Dialog` gave focus to that field during the exit and then to `<body>`. `useModalFocus` (`web/src/ui/overlay.ts`) notes the opener while rendering the first open frame. StrictMode then replays the effect of a dialog mounted open: its cleanup gives the focus to the opener and `autoFocus` does not run again, so the hook puts the focus back on what had it inside. A modal can open in the same render another closes (a Palette command such as Keyboard shortcuts, or a Dialog button that opens the next Dialog): the opener read while rendering is then inside the closing modal, which unmounts after its exit, so the closing modal's cleanup notes its own opener by element and the new one takes that over (every cleanup in a commit runs before any setup). A focus-return test needs a body with an `autoFocus` field (a plain button inside never takes the focus first), a case under `StrictMode` and a handoff case (`web/src/ui/dialog-focus.test.tsx`, `web/src/views/Palette.a11y.test.tsx`).

## New sessions and multimodal input

- Worktree preparation belongs to one New Agent opening and admitted target/credential. Retire it on dismiss, unmount or ownership changes, and fence success, failure and finally even if fetch ignores abort. Abort cannot prove a remote checkout was not created; never remove user files as rollback. Keep the existing launch flow behind that boundary. A successful current preparation acknowledges only its submitted prompt revision and attachment IDs; later edits survive, and launch previews need independent ownership. Regress the actual component through launch and REST with deferred synthetic responses (#1496).
- 2026-11-02: New Agent navigation must not wait for the creation HTTP request. Generate a local temporary ID, preserve text / attachments, close the dialog, and show the local session first. Create remotely, encode images, and upload files in subsequent tasks. Never fetch transcript using the temporary ID; call `/messages` only after real session creation succeeds.
- Ordinary Agent creation uses `async:true` and `name_hint`; send initial content only once through `/messages`. Creation `prompt` is string-only; an extra `images` field cannot make it multimodal. Retry messages with the same `client_msg_id`; never recreate an already-created session. Creation is not idempotent, so uncertain results require checking the list first.
- The unified default launcher may be Codex; do not infer Agent type from launcher name. Use the old synchronous text creation only when creation explicitly returns `codex_needs_prompt`. Never silently turn initial attachments into later steer messages or fake initialization messages. Failed content must be editable, with attachment removal and retry.
- Multiple images of 8 MB each may exceed `/messages`' 32 MiB JSON limit in aggregate; account for base64 expansion before sending. Carry images in optimistic bubbles across real-session navigation, clearing only after transcript text and images arrive.
- Browser regression tests delay creation / sending to prove the dialog closes and local session opens before backend completion. Check image selection, removal, same-ID draft-conflict retry, and navigation without focus theft. Screenshot images cannot be transparent-pixel placeholders; verify `naturalWidth` and use visible demo images.

## Separate admin entry point (web/admin, docs/operations/admin.md)

- Vite multi-page builds: after adding `admin/index.html` to `build.rollupOptions.input`, dev-server SPA fallback still returns root `index.html`, so routes such as `/admin/machines`
  open the ordinary app. A dev-only plugin in `vite.config.ts` rewrites `/admin/*` to `/admin/index.html`.
- Admin-only code must output to `admin/assets/` (`entryFileNames` / `chunkFileNames` by module path), letting hub gate the entire prefix by access scope.
  After building, check `dist/assets/` contains no strings such as `/api/v1/admin`.
- Headless Chrome (`--headless=new`) has a minimum window width of 500. For 390-wide captures, use CDP `Emulation.setDeviceMetricsOverride`; set dark mode via
  `Emulation.setEmulatedMedia` with `prefers-color-scheme`.

## This round of mobile parity (#297, 2026-11-02)

### Dependencies and development environment

- `npm ci` rebuilds `node_modules`; stop only your own Vite port first, then restart and capture screenshots after installation, avoiding stale modules or screenshots covered by the Vite error overlay. Screenshot scripts must check not only page exceptions but also absence of `vite-error-overlay`: an existing visible title does not prove the screen is unobscured (2026-11-06, #3595).
- Add dependencies with `--registry=https://registry.npmjs.org/`: a mirror's host in `package-lock.json` `resolved` fails `scripts/privacy_check.py` (`npm_lock_problems`).
- Running production preview outside the repository with `npm --prefix <web> exec -- vite preview` does not change cwd to the web root (2026-11-05, #2196): the port starts, but `/settings` returns 404. Pass Vite's root explicitly (`node <web>/node_modules/vite/bin/vite.js preview <web> …`) and check the actual page over HTTP, not just a listening port.
- xterm is dynamically imported only when Terminal opens. On first encounter, Vite dev prebundles dependencies and reloads the page, leaving that panel at "Connecting to terminal." Prebundle it with `optimizeDeps.include` in `vite.config.ts` (dev only; production bundles are fine).

### xterm.js

- With 0 scrollback, xterm translates the wheel into ↑ / ↓ through `onData`. Handle wheels with `attachCustomWheelEventHandler`, returning false in both control and view-only modes.
- Returning false from a custom key handler does not stop propagation; call `preventDefault` + `stopPropagation` yourself (Shift+Enter). Keys xterm handles itself (including Esc) already stop propagation,
  so Esc in Terminal does not trigger chat's "Esc interrupts."
- xterm 6's scrolling layer clips to its outer element. For view-only, set `.xterm` dimensions to `.xterm-screen`, enabling horizontal scrolling through outer `overflow:auto`. FitAddon measures the parent; keep that parent at panel dimensions so takeover computes correct rows / columns.
- The DOM renderer does not fill both cells with a Chinese glyph, leaving gaps between characters.

### Rendering and components

- Validate device icons in actual device rows, not just the icon table (2026-11-06, #3596). `IconName` comes from a string-indexed table; a missing glyph can still produce an empty SVG, and an existing glyph does not prove device-type mapping is correct. Regress visible phone / Watch outlines, active / revoked groups, and web / unknown-type fallbacks.
- react-markdown does not render raw HTML (README `<img>`, `<br>` in exported Lark tables appear literally); default URL filtering clears `data:` / `blob:` / `persona:` links.
  Convert HTML to Markdown / placeholder characters first, and allow required schemes through custom `urlTransform`.
- Keyframes such as `pop-in` animate `transform`, overriding inline `transform: translate(...)`; position overlays with CSS `translate` instead.
- Virtualized lists lag one frame when row count decreases (formatted JSON switched to raw). Clamp the window to the new row count first to avoid out-of-bounds access.
- Hide hover-only row buttons entirely on touchscreens (`@media (hover:hover)`), or they become invisible touch targets.
- Two-pane pages (Inbox, Knowledge) switch to single-pane by their own width (Tailwind v4 `@container` / `@3xl:` since #1996; Messages still `@4xl:`), not window width. A right panel narrows the main area; window-based checks crush it.
- A bar inside one of those panes fits itself by its own width too (`@container/<name>`), never `sm:` (#33232). The Inbox selection bar kept its labels in any window wider than a phone, so in the 380 px list column its buttons (which don't shrink) ran past the edge. What lay past it was drawn over the item's pane, which, as a later positioned sibling, took the click: Mark as done looked enabled and did nothing. jsdom has no layout; `web/e2e/ui/inbox-selection-bar.spec.ts` checks the boxes and the click in a browser.
- Draw SVG curves using actual pixel width (ResizeObserver), not `preserveAspectRatio="none"`, which stretches axis labels.
- Stores that fully reload after reconnect cannot replace state with the response directly (#4574): pushes not replayed by hub (`extension_operation`, outside the event log) may arrive while GET is in flight; the response was read before the push. Old `running` then overwrites final `succeeded` forever; operations started during the request are also removed. Number list requests, accept only the latest, and retain the newer `updated_at` for entries `track`ed during the request.
- Subscribe to module-level stores and start initial fetches in `useEffect`, never render, or React reports "Updating another component while rendering."
- `JSON.parse` moves integer-like keys first and loses 64-bit precision. For display formatting alone, reindent without parsing values.

### Talking to hub

- Explicit task diagnostics are reads even when their endpoint uses POST (#1373). Give them a bounded timeout past the hub’s own judgment limit, admit once synchronously and keep their result separate from status and supervised review. Scope admission, result, error and finally to task, manager and credential generation; abort retirement and test late responses with the real REST client so stale 401 handling is exercised. A stamped manager on a merged task list belongs on the diagnostic request, while an unstamped task follows the default. Only route-level 404 evidence identifies an unsupported endpoint; a missing task must remain a missing task.

- **Per-chat rule removal has a durable retry state** (#1481): DELETE `store_failed` disables the live rule before its durable removal succeeds. Retain the original opaque ID and destination separately from the GET list, which can already omit it, and keep Retry revoke until a successful DELETE. Fence both ledger and rule reads at mutation admission and across credential generations, navigation and manager changes; an old page must not revive a removed rule. Exercise the actual settings component with the real REST client and deferred synthetic responses, including normal current-owner 401 handling.

- **A failed to-do read is not an empty list** (#5173): both the full refresh and the dedicated retry must record the shared `errorText` result and clear it on success. Apply the existing request-order guard to errors as well as lists: a late failure must not overwrite a newer success or repopulate state after sign-out. Show the failure only when the underlying list is empty, not when a search merely filters out existing rows; retain 404 as the unsupported-hub case. Hide the header counts during an empty-list failure too: zero counts imply a successful empty read even when the body explains the failure.

- **Check error-text consumers before localizing shared errors** (#3728): besides display, `errorText` drives login, worktree compatibility checks, missing-session explanations, and offline-toast coalescing. After adding explanations to 5xx errors, `^unsupported` no longer matches the localized prefix; compatibility checks use `ApiError.message` instead. Display retains full original text and HTTP status, preserving session-specific explanations and coalesced 502 / 503 / 504 offline notices. Keep 401 `invalid token` unchanged.

- When one page fetches multiple areas through `Promise.allSettled`, handle each area's failure separately (2026-11-06, #4494). Keeping `null` for first load but omitting a run-history rejected branch leaves a failed request permanently at "Loading." Record errors individually and clear on success; retries reuse the same loader and request sequence, so old failures cannot overwrite newer results.
- Any 401 logs the browser out when `api()` has no explicit token; losing Lark gateway login also returns 401. Proxy requests such as `/lark/raw` / `/lark/moments` explicitly pass `token: getToken()`.
- `PUT /assistant/tasks/{id}` replaces all fields (omitting `session_id` clears it), so even toggles must send the full task. Go zero time is `0001-01-01T00:00:00Z`; omit absent `at`, never send an empty string.
- File pagination: later pages use the original request's `path` + `cwd`, not the server-normalized `path`. First-page `truncated` is always true; determine "Only the beginning shown" by whether the first page has `next`.
- Inbox item IDs contain `:`; filter Lark by `source`, not `account` (real-hub Lark items use account `feishu`, mock hub `lark`).
- Email HTML iframe: `sandbox="allow-same-origin"`, without `allow-scripts`, allows height measurement and link interception but no scripts.
- Sending an empty tag array to Knowledge tagging does not change hub tags (`omitempty`), so they cannot be cleared; same on iOS.
- Other pages write `<persona-context>` attributes in `kind`, `title`, `url` order: iOS parsing regex requires all three in that order.

### Browser validation

- Vite import-error overlays do not necessarily trigger `pageerror` (2026-11-06, #3596). Device rows remain in the DOM and geometry assertions can pass while the overlay covers the whole screenshot. Also check that `vite-error-overlay` is absent and actually open the image. Confirm dependency failures on unchanged mainline first; obscured screenshots are not acceptance evidence.
- 2026-11-05 (#1854): installation-confirmation screenshots must wait for a `role=dialog` node, then its animation completion. Waiting only for text such as "Install together" may match the background explanation early. `every` on an empty node collection also returns true immediately, producing a pre-dialog background capture that is not screenshot acceptance.
- 2026-11-05 (#1854): palette pixel regressions must pin fonts, animations, focus, and hover. "No theme" versus "new theme added but not selected" must have exactly zero difference. Separately verify exact token restoration and screenshots after switching colors back and forth. Do not count selector focus outlines or raster-edge noise as default-palette changes, or report a nonzero difference as zero. Vite HMR occasionally caches mixed old / new modules (type check passes, page still references a removed constant); compare disk and served modules first. Restart only Vite on your own port and bypass cache on test pages; old-page screenshots do not validate new code.
- Screenshots and clicks use Playwright (`playwright-core` + local Chrome, `channel: "chrome"`), with scripts outside the repository. `page.routeWebSocket` can modify WS messages:
  if mock hub lacks linked-hub fields, add two `hub_id`s to `machines` pushes and `/machines` to preview linked hubs without changing `mock_hub.py`.
- When multiple people share mock hub, write endpoints (`/reply`, `/doc/status`, `/reconnect`, Claude settings, tags) mutate shared state. Intercept with `page.route` to verify bodies, or restore after testing.
  Mock `/reconnect` really changes offline machines to online.
- `page.evaluate(() => import("/src/lib/x.ts"))` may not return the module instance used by the page (Vite adds `?t=` to importers after edits); find the `?t=` URL in `performance.getEntriesByType("resource")`.

## Second parity round (#433, 2026-11-03)

Six parallel lanes (chat rendering, message actions, Agents list / Machines, Terminal, assistant, Inbox / translation), merged into one branch for unified browser validation.

### Merging and validation

- Parallel chat changes concentrated conflicts in `ChatView.tsx`: each lane added its own conditions for sending bubbles (local `pending`, queued messages to hide, cross-page `outbox`). Merge into one
  "Still in flight" count (`outgoing` = local bubbles not queued + nonfailed outbox). Both "Is the last row live?" and "Can retry?" use it; otherwise queued messages keep the last section spinning.
- When New Agent opens with a preset, the effect "if current computer is offline, select first online" and the preset `setMid` execute in the same commit, with the latter winning: the preset fails silently (the default is already the first computer).
  Yield that effect while the preset is pending.
- Viewer images using `max-w-full max-h-full` make small images (screenshot thumbnails, 36 px icons) smaller than chat thumbnails. Compute fitted dimensions from the container (`fitRect`, allow upscaling); show original size only on double-click.
- Playwright `locator.click({ button: "right" })` tests context menus. `text=` first matches the same-named sidebar session (`韩梅梅`, a sample contact name); scope to `main`.
- Mock hub's terminal push thread writes to a closed socket after browser closure, producing a `Bad file descriptor` stack; concurrent proxied requests may return 500. Check this first for occasional 500s; it is not a web bug.

### Chat page

- Message context actions must target the message's `ChatActions.draftKey`, not the most recently focused composer (2026-11-07, #4528): a side panel can own that focus. Set `canCompose` from the session's send capability (subagents no longer open as transcripts of their own, #5030). Handoff to Persona remains available in read-only Agent chats. Use the conversation title for context cards, not `speaker`, which is only the generic quote attribution. Own-message hover bars sit to the left of the bubble: adding direct buttons clips them in narrow mouse windows or side panels. Put additional actions in their existing More menu and check it at narrow widths with mouse input, not only touch emulation.

- TypeScript still narrows a closure-mutated `let` to its initial value in an outer loop (`let x: T | null = null` remains `null`, so `x.id` reports `never`); wrap in an object (`const last = { raw: null as T | null }`).
- `encodeURIComponent` encodes `@` in sub-Agent session IDs as `%40`; real hub (Go `PathValue`) decodes it, but mock routing must `unquote` explicitly.
- Passing the same `now` / `streaming` to every row invalidates all row `memo`s every second / delta; pass them only to the active row.
- Implement touch long-press timing ourselves (iOS Safari sends no `contextmenu`; Android sends another after about 500 ms). On `pointerType === "touch"` `pointerdown`, start 450 ms; cancel after movement over 8 px. For 1 second after opening,
  `contextmenu` only `preventDefault`s. Messages use `select-none` + `-webkit-touch-callout:none`, so the menu needs "Select text."
- `Menu` anchors only to elements: temporarily place a `position:fixed`, 0×0 span at the click point; delete on close (not as a side effect in a setState updater).
- Own message bubbles originally had no action row; adding one changes chat spacing. Put an `absolute right-full` hover bar left of the bubble (already 12% margin there).
- Browsers prohibit top-level navigation to `data:`; use `fetch(dataURL).blob()` then `URL.createObjectURL`. Image clipboard writes (`ClipboardItem`) require a secure context; hide the button on plaintext-HTTP hubs.
- An image that displayed successfully can fail its separate download request (#1588). Check `Response.ok` before reading the body or creating a save link; use the existing failure toast and leave Download available for retry. Regress the actual viewer with JSON/HTML HTTP errors, then a successful retry, preserving original bytes, MIME, filename and Blob URL cleanup. Inspect the toast in the built app: DOM visibility alone misses a toast painted behind the full-screen viewer at the same stacking level.
- Viewer / editor Esc handlers must run in window capture phase and `stopPropagation`, or chat's Esc interrupt fires too.

### Sidebar and Machines

- **Usage totals belong to the complete report scope** (#1567): bind accepted data and request status to the machine, range, model and launcher. Keep selector catalogs separately while another scope loads or fails; they are navigation options, not evidence of that scope's totals. Show current failures with retry, and label retained same-scope data as potentially stale. A scope cleanup alone does not order overlapping polls: ignore superseded success, error, unsupported and completion handlers even when transport cancellation arrives late. Exercise the actual component through the REST client with deferred synthetic fetch responses, including machine changes and empty launcher encoding.

- **A `seen` the page only sends is lost without a word** (#6493): the web sent `{"type":"seen"}` on open and drew whatever the hub pushed next. `send` drops the message while the socket is still connecting (opening a chat link, a reload, a tab coming back after its socket went quiet), a half-open socket swallows it, and the next list still says Unread: the green dot stays after reading. Mark it seen locally at once and keep the mark until the hub's own rows say it was recorded (a later `seen_at`), with an HTTP retry after 5 s and a resend after hello (`lib/seen-outbox.ts`, the app's `SeenOutbox`). Hold the mark in the store's `set` so every way rows come in (pushes, paged-list pages, HTTP answers) is drawn seen, and hold it in `SessionRow` too: the paged sidebar draws the list's own rows, not the store's. The mock hub always takes the socket's `seen` and pushes back at once, so a plain mock run does not show this; rewrite or drop frames with `page.routeWebSocket` to check it.
- **A mark the hub recorded still holds the lists that have not read since** (#12766): the page reads several lists of the same agents, each on its own hints and at most once in two seconds (the chat's lookup, the store's list, the sidebar's root list, a filtered list, the groups' counts). Letting a seen mark go as soon as the first of them showed `seen_at` recorded put the sidebar's row, still the one read before the look, back to green until its own list read: up to two seconds on a fleet whose working agents hint all the time. Keep the recorded mark for a while (`SEEN_SETTLE_MS`), held only against rows that still carry the old `seen_at`, and drop it at once when a row shows a new turn, work or a question. The plain mock hides it (every list reads at once): bump a working agent every 300 ms (`/mock/bump?what=last`) so each list reads on its own window.
- **Correct a count only against the rows of the same read** (#12766): the hub's Unread counts still count an agent the page holds seen until a read after the record. Subtract a held agent only when it is among rows that came in the same answer as those counts (`sessions_page_counts`: the root list's or a filtered list's own page, published in one `SessionList` update since then; without the feature the hub's counts are left as they are); a separate counts read (a grouping while Lark-bot sessions are hidden) against another list's older rows took the agent off twice, one too few for up to two seconds, and one newer row against older counts put it back for a moment. Counts read on their own are read on every hint and follow the hub within one round trip.
- **Do not compare the page's own `seen_at` with the hub's**: "Mark all as seen" writes a local `seen_at` into its copy, which would read as "recorded" and drop the mark before the hub ever had it. Remember the value written and ignore it.
- **A folded unread dot can belong to a side session**: before debugging the seen outbox, compare the parent's own `state` and `seen_at` with `children.sides_unread`. A roots page can return an idle parent in its Unread filter, and the sidebar can draw its folded dot next to the parent's own completion line. Read the folded children with `parent_session_id` to find the unread key. Viewing the parent records only the parent's key; a side is seen when its own chat is viewed. Since #13496 the parent's row names the unread side and opens it, so the user can tell the two cases apart too; a row whose dot stays with no such line is the bug to chase.
- **A row that reads rows for itself keeps reading until the hub agrees** (#13496): the sidebar's parent row reads its side rows to name an unread one, and they are what clears its dot at once when that side is seen. Mounting the reader only while the row looks Unread would drop those rows the moment they clear it, and the row would fall back to the hub's older `sides_unread` for a round trip (green again). Keep it on the hub's rollup (or the held rows) instead, and draw nothing while it agrees with the page.
- **Mark a turn that ends while the chat is shown in the same update that brings it**: a React effect on the session's state runs after the green frame is drawn (and was the only path that re-marked). The store knows which chats are on screen (`viewSession`) and marks them inside `set` while the tab is visible and its window has focus (`pageFocused`). Keep data-refresh gates (`pageInFront`, `visibilityState === "visible"`) separate from automatic read receipts so unfocused desktop windows still sync without clearing unread marks, and defer `window` `focus` read catch-up until pointer clicks settle so clicking another sidebar session in an unfocused window does not mark the outgoing session seen.

- A paging fallback must change its data source as well as its component (#6362). `useAgentSessions` exposes only the bounded window on paging hubs, and those hubs suppress full socket snapshots. Pins and groups require a query-free complete `/sessions` read, refreshed by invalidation hints and scoped to the fallback's lifetime. Test a pin beyond the first page without injecting a full socket list. Bulk actions must also accept displayed rows absent from the detail cache: iterating only cached rows silently skips them. Overlay changed local details without replacing newer HTTP rows with unchanged old cache entries.
- Serializing full-list reads is not throttling (#6362): working agents can continuously invalidate display data, producing back-to-back complete downloads. Enforce a completion-based cooldown with one trailing read at a fixed deadline; preserve immediate reconnects and clear scheduled reads on reset/unmount.
- A throttle that lets "a read is out" skip its window does nothing on a busy fleet (#9215): the next hint always lands mid-read, so `SessionList` read back to back and `loading` never cleared. Every Load more, infinite scroll and auto-load waits for `!loading`, so the button vanished under the pointer. Every hint waits for a window counted from when the last read came back, a page someone asked for goes before a queued refresh, and Load more hides only while its own page is out (`loadingMore`), never for a background refresh. The mock hub only shows this with `/mock/delay` plus `/mock/bump?what=rev` every few hundred ms.
- Treat loading counts as unknown, not zero (#6362). Clearing scoped counts before a refresh, or copying a temporary null root count during rebaseline, removes state chips and changes list height. Keep the last successful counts until a valid replacement arrives, including real zero counts; test deferred responses after root-count changes as well as filter changes.

- Never nest buttons in link rows: make row ⋯ a sibling of `<a>`, absolutely positioned with `group-hover/row:flex` (Tailwind v4 `group-hover` already works only under `@media (hover:hover)`). Row-end hints / badges yield on hover with
  `group-hover/row:invisible`, or ⋯ covers half of them. Right-click / menu key uses `<a>`'s `onContextMenu`.
- `Icon` is `aria-hidden` and does not accept `aria-label` (TS does not check hyphenated JSX attributes, so it gives no error). For announcements, wrap with `<span title>` + `sr-only` text.
- `SessionRow` is `memo`ized (#3026): unchanged sessions retain object identity after pushes (`lib/sessions-delta.ts`), so only the changed session's row rerenders. Functions must be stable (`useGo`, `onRowMenu` use `useCallback`);
  pass `prefix` as a string, not JSX; compare routes by `routePath`. Adding a freshly created prop per render (inline arrow, object, element) rerenders the whole list on every push again (/agents under mock: 580 renders in 20 seconds vs 100).
  Rows calculating "N minutes ago" from `Date.now()` (offline row suffix, detail row) no longer update on other sessions' pushes; age-displaying rows use their own `useNow(60_000)` to rerender every minute.
- **`memo` on a row holds only if a refetch keeps unchanged objects** (#2294): a push or poll that reads JSON again gives every row a new prop, so `memo` alone still draws the whole list. Keep the old object of each item that reads the same (`sameValue` in `lib/stable-lines.ts`; `lib/lark-reuse.ts`, `LarkChatsStore.refresh`, `BoardModel.refresh`), keep the array itself when nothing changed, and notify no one for a patch that changes nothing. A label the row derives from the clock (`shortTime`, `clock`) is then worked out by the list and passed as a string, or a kept row still says 10:00 after midnight; where the list itself skips the render (an unchanged page) or rows sit in other components (threads, dialogs), the rows read a context that changes with the day (`Today` in `LarkThread.tsx`).
- A roughly 280 px sidebar wraps four filter pills (dots and counts) with `px-2 gap-1`; tighten to `px-[7px] gap-0.5`.
- Reference-line labels on charts ("N cores" on load) get crossed by data lines when drawn underneath. Draw after the lines, with a page-background outline (`paint-order: stroke`).
- **A dialog opened from inside a clickable card gets the card's clicks** (#8037): `Dialog` portals into `<body>`, but React still bubbles a portal's events through the component tree, so a click on a button in an alert sheet rendered inside a Machines card reached the card's `onClick`, and `openFromCard`'s `currentTarget.contains(target)` check (a DOM check) did not see the button as the card's own: the page navigated away. Render such a dialog once at the page level, outside every card, and open it through a stable callback (which also keeps the memoized cards' props stable).
- **Whatever a page computes for every card on each render counts as a card render in `MachinesCardMemo.test.tsx`** (#8037): the cards' order needs each computer's alerts, and an alert model that called `machineDeployment` made a sessions push "render" every card. Read the two deployment booleans the order needs directly, or memoize per computer.
- Machine details has three monitoring cells per row; at 390 width a subtitle gets about 94 px, while "56.5 GB / 64.0 GB" takes 92 px (2026-11-06, #3637). Headless Chrome at 390 just fits and hides truncation in screenshots; 15 px narrower (desktop scrollbar), or a slightly wider font, cuts the total. Measure natural text width (`Range.getBoundingClientRect`) against cell `clientWidth`, not just 390-wide screenshots. Show a shared unit once (`usedOfTotal`, "56.5 / 64.0 GB", 74 px).

### Terminal (xterm.js)

- A Linux Fontconfig preference can substitute a missing desktop family such as Menlo with a proportional face
  (#5768). Check W and i widths through the entire computed stack. Add explicit Linux monospace faces before
  platform fallbacks. Put the unicode-range-limited CJK face first so substituted named fonts cannot shadow its
  size adjustment. Verify the actual xterm row spacing after asynchronous CJK loading in both terminal surfaces.

- DOM-renderer Chinese gaps come from `DomRendererRowFactory`: `spacing = width * cellWidth - measured glyph width`, written as `letter-spacing`. Make Chinese glyphs measure exactly two cells to eliminate gaps. `FontFace` `size-adjust`
  scales only this fallback font; restrict `unicode-range` to CJK, leaving English cell width unchanged.
- xterm 6 public API has no cursor-hidden state (DECTCEM). When drawing the screen ourselves, read `_core.coreService.isCursorHidden`; if unavailable, draw no cursor.
- Freezing while reading history means not writing to xterm (cannot write without displaying); buffer frames ourselves. `FrameOrder` still advances. If too many accumulate, discard and resubscribe for a full frame without epoch on return, rather than continuing from a never-rendered seq.
- After prepending history above xterm, maintain scroll position and disable browser scroll anchoring (`overflow-anchor: none`), or both add offsets and cause a jump.

### Assistant and Inbox

- Animated avatars are APNG: `<img>` plays automatically, but `prefers-reduced-motion` cannot stop it (not CSS animation). To stop, draw to canvas (`drawImage` captures the first frame).
- When another page sends to a session, waiting for HTTP before navigation means the bubble appears only after pushed history returns. Navigate first and store the bubble by `mid/sid`. New assistant `POST /assistant/conversations`
  returns only once the chat starts (hub timeout 110 seconds), so that phase can only spin on the original page; after response, record the prompt as a "Delivered" bubble and navigate.
- Dialog text cannot save only in `onClose` (#4563): while manually replying to email, a new message in the same thread makes `MailBody` load the latest email, rendering only "Loading." The dialog unmounts without `onClose`, losing text. Render outside loading state, fix the template on open (otherwise `dirty` compares with the new email template and is always true), and save on unmount using close rules. Key by item/thread, not changing latest uid. Mark handled on Send, restoring on failure, or an in-flight unmount saves already-sent text back as a draft.
- Reply all needs its own retained mode within each manager/item (#1329); restoring a Reply draft would silently lose participants. Freeze recipients and thread metadata when opened, and let a late send close only that exact opening. Reopening also retires an older send's right to restore its failed draft, or it overwrites newer saved edits and resurrects canceled text. Wait for the matching receiving account address; scope cached account state by manager so a same-id account from the previous owner cannot identify self. Deduplicate bare addresses across To/Cc, excluding self; display names containing commas or semicolons cannot round-trip through the composer. With only Cc participants, promote the first to To; with only self, leave To empty for deliberate editing.
- AI reply drafts need the same protection (#1253): retain edited text and accepted generations as they change, keyed by manager and item, including an intentionally empty reply. Incidental dismissal or navigation then needs no cleanup write that could resurrect a sent draft. Cancel discards, as with manual mail; send owns clearing and failure restoration. Invalidate generation requests on cleanup with a sequence: StrictMode reactivates a shared boolean, allowing an older response to overwrite manual edits.
- Connector reads need both request freshness and a mounted owner (#1328): key the body by manager, item, source and thread, and admit only the latest newest-page response or error. Serialize older-page and quote reads with a synchronous guard, retire their continuations and notices on identity changes, and merge fetched history into the current page rather than merging the quote jump's stale snapshot. A disjoint newest page also retires the old history request and its busy state: retry from the replacement cursor, or installing the old cursor skips the discarded middle. Apply window replacement synchronously before another response in the same React batch; a retired request's finally must not release its replacement. A successful provider send remains delivered if its refresh fails; deferred component tests must include reverse responses, StrictMode, owner replacement and overlapping/disjoint history-refresh interleavings.
- Hub `/mail/send` `references` is a **string** (`mail.SendRequest`), while iOS `SendMail.references` is `[String]`; iOS manual replies with References get hub 400 (inferred from code, not tested). Web sends a string.
- Visible-means-read needs a recheck trigger: IntersectionObserver callbacks occur only when intersection ratios cross thresholds. Messages arriving while backgrounded / behind a dialog get no callback upon return or close. Track current in-viewport positions,
  then reapply gates on `visibilitychange` and `<body>` child changes (dialogs portal into body). Use dense thresholds (every 0.1) so taller-than-list messages can meet "occupies half the list height."
- Expanded-thread reply positions are not conversation positions; add `data-seen-pos` only to top-level list messages.

## Pending bubbles and transcript echoes (2026-11-03, #950)

- Match sent messages in the transcript with more than exact equality and no time check: an older identical "Continue" among recent entries immediately removes a new bubble (hiding later send failure); one entry can also remove two identical bubbles. Match iOS / Android rules (`lib/echo.ts`: normalization, computer clock at most 2 minutes behind, prefix matching for truncated text, one transcript entry claims only one bubble, recorded in `claimed`).
- A transcript echo can arrive before the send's HTTP 200 (#2792). Keep accepted messages across reloads until their copy arrives, but mark acceptance only on an entry still in storage: recreating one already removed by the echo revives the pending bubble on reload. Test both response orders, and keep storage writes and echo claims outside React state updaters so StrictMode cannot repeat them. Browser reload checks must also wait for the chat to finish loading, advancing an installed test clock while waiting; `DOMContentLoaded` alone can expose an empty loading shell and mistake it for a lost message. Check readiness independently of the message under test.

- Local storage is shared across tabs (#2792). Restoring accepted messages on every conversation visit is safe, but unconfirmed or failed entries need the original once-per-page, per-conversation guard: an entry written after this page opened may still be sending in another tab. Test both the initial restoration and later transcript updates, and reset the guard only when simulating a fresh page.

## A delivered message must not depend on finding its copy

A sent bubble goes once the transcript shows its copy, but the copy can be on a page that is not loaded, or written
differently (the terminal runner types a picture as `[Image attached: <path>]`). The hub's receipt then turned the bubble
back into a fresh send at every focus and reconnect, so it stayed under every newer turn, and the running turn above it was
drawn as finished (`outgoing > 0`).

Delivered is not read. The receipt says the computer took the message, and it can still be lost in the runtime's queue when
the process ends, so neither the receipt nor a later message lets the bubble go: only its copy, or the hub's word that the
model read it (`model_input: "read"`, `modelInput` in `web/src/lib/outbox-receipts.ts`; no field means unconfirmed). What keeps it
from sinking is its place. It stands before the messages sent after it, told by this tab's own times or by the receipts'
`created_at`, one clock at the hub, and it no longer counts as on its way.

The other way round, the same words in the chat are no answer to a send (#41269). Three places matched by words, each with
its own book, and dropped a message whose send was refused or lost because somebody had typed "Continue" at the computer
just before. Two fixes that each covered the case a review had named opened others. What worked was a table first: every
answer × receipt × what the chat holds × when it was sent, run on the old code (1,488 cells, 40 seconds), then one rule read
off the table, then the same cells again to see that none that was right went wrong.

An item marked `queued` is that copy: the owner's message, absorbed by the running turn. What still waits is
`Session.queued`. Skipping `queued` items left the bubble under its own message for good. And the two ends of a reload:

- A send the reload cut off has no answer, which is no failure. It says "Checking whether it was delivered" until the hub's
  receipt answers; only "no such operation" or a failed one brings the failure and Retry, under the same id. Until its delivery
  is known, equal words do not settle it: the copy may be of another message that said the same.
- When the turn ends, a receipt read while it ran may be out of date. Resend waits for a read that began after the end
  (`OutboxEntry.asked`), or it shows for a moment next to a message the model already has.

## Composer cleared only after delivery (#1176)

- Chat first shows a Sending bubble, then waits for `POST …/messages` (hub delivers to the Agent on that computer; cold start takes seconds). Previously the composer cleared only on success, leaving the same text in bubble and composer, looking unsent.
  Now clear text, images, and context on Send; restore only on failure. Text typed while waiting appends below restored text (`withUnsent`).
- Debounced drafts must flush pending writes on composer unmount, session change, and `pagehide` (#4591). Cleanup with only `clearTimeout` loses final text when switching within 250 milliseconds (chat remounts by session `key`). On the render changing `draftKey`, text is still old but key is new; write only when keys match. Clearing on send also clears the pending write.
- Reproduce slow delivery / failure locally with mock hub `MOCK_SEND_DELAY_MS=<milliseconds>`, `MOCK_SEND_FAIL=1`.
- Restoration must check whether the composer still belongs to that session (#4551): switching away during send remounts chat, making old `setDraft` ineffective after the saved draft was deleted; changing only `draftKey` instead puts text into another session. Restore through `sendDraft(key, { type: "unsent" })`: use that session's open composer, otherwise saved draft. Images, context, and references already followed this separation; text was missed.
- Image previews and their original object URLs belong to the draft store across composer unmounts (#17179). A
  confirmed refusal puts the held URLs back into the sending conversation. The IndexedDB layer saves original
  image bytes so an edited draft can make a new source URL on reload. Fence pending reads and writes when the
  draft or credentials change.

## Smooth, stable expansion / collapse (2026-11-04, #1124)

- Measured jumps mostly occur at the latest edge: content immediately unmounts (`{open && …}` inside `Collapse`), collapsing height in one frame and clamping scroll, moving the clicked row 88px. Mid-viewport / above-viewport expansion already moves 0px (changes occur below the clicked row).
  Include "position before click → first frame" in per-frame displacement; comparing adjacent frames misses the initial jump.
- First mounting a long 650-step trace takes over 100 ms to layout (4× CPU slowdown). If combined with `0fr → 1fr` in one frame, transition timing starts there and the next frame is already mostly open. Mount at `0fr`, then open next frame.
- Setting `inert` on the whole subtree during collapse triggers a full style calculation (34ms for 650 steps, unthrottled). Do it after the transition, before unmount, not alongside the first collapse frame.
- Correct scroll in ResizeObserver (after layout, before paint); rAF is one frame late and causes jitter. Browser `overflow-anchor` often chooses an element below expanded content and pushes the clicked row away; disable it for chat and anchor the clicked row ourselves.
- Fetching folded steps while following latest can add thousands of pixels in one frame; staying bottom-pinned throws the group header to the top. If movement exceeds 64px in a frame, stop following and hold this row.
- Validation: Playwright (`playwright-core` + cached Chrome for Testing), CDP `Emulation.setCPUThrottlingRate`, `long-animation-frame`, and `Page.startScreencast` frames. Playwright's bundled ffmpeg decodes only MJPEG; record JPEG frames, combining into a file before reading if no pipe.
  `recordVideo` produces no file on this machine (ffmpeg version mismatch errors, then silent after symlinking). Measuring dev Vite is meaningless: React dev expansion takes 700ms; production builds are what users see.

## Skipping off-screen exchanges in a chat without browser scroll anchoring (2026-11-09, #2485)

- `content-visibility: auto` on finished exchanges takes most of the layout and style cost of a long chat off sends and cold opens. With `overflow-anchor: none` (#1124), each exchange that is drawn for the first time above the view swaps its guessed height for its real one and moves the reader.
  Correct this in the ResizeObserver that already pins rows (after layout, before paint): add up the height changes of exchanges whose top was above the view's top before the change, and add the total to `scrollTop`. An exchange the view's top cuts through counts too, so its end and everything under it stay in place.
- A ResizeObserver's first report of an element is its size when the observer looks, and for a new `content-visibility: auto` element Chromium settles whether it is near the view earlier in that frame. An exchange an earlier page adds just above the view is drawn before that first report, so the change from the guess to its drawn height is never reported, while the page's own scroll correction (in the layout effect) used the guess: the view jumped 230-570 px per page. Count from the height read when the element starts being watched, in the same layout effects.
- `contain-intrinsic-size: auto` remembers a height only while the element has it. Putting it on an exchange at the moment it starts skipping (a new exchange came in) leaves nothing remembered, and an off-screen one drops to the guess. Give every exchange `auto` ahead of time and switch only `content-visibility`.
- The checks that hand the chat its whole history at once miss both: one needs pages arriving while the reader scrolls up, the other an exchange arriving while the reader is scrolled up (`web_chat_scroll_e2e.py --hub`).
- A good guess matters less than the correction, but a bad one makes the scroll bar thumb jump. Counting the reply's lines at the bubble's width guessed 1.8 times the drawn height (median). Counting them at 2.5 times the bubble's characters to a line brought that to 1.25.
- The browser's smooth `scrollTo` aims once. When rows above the target change height on the way, it lands off the row (rail jumps at 200 turns landed thousands of px away). Setting `scrollTop` to fix that cancels the smooth scroll, and calling `scrollTo` again each frame restarts its curve, so it never arrives (10 s instead of 1.5 s).
  Drive the jump instead: read the target each frame and ease toward it (`glide.ts`, at Chromium's pace of √distance × 15 ms, at most 1.5 s), then hold the row while things settle.
- A script that sets `scrollTop` while the chat still follows the end is pulled straight back, because a scroll from a script is not the reader leaving. Leave the end with a wheel first.
- Paint containment clips overflow and outlines, and Chromium applies `overflow-clip-margin` to it. Fixed-position descendants are contained as well: the zoomed Mermaid diagram is `fixed inset-0` and not portaled, so exchanges holding `[aria-modal="true"]` are excluded.
- With the exchanges skipped, a cold open still forced a layout of the whole chat before its first paint: each bubble reads its own height in a layout effect (`getComputedStyle` + `scrollHeight`) to decide whether it folds, and then `useFoldScroll` reads its scroll height for the fade.
  A message that cannot pass 14 lines even in a bubble far narrower than any real one now skips the first read, and a block that is not folded skips the second. Skipping only the first moved the whole cost to the second read (in the profile `moreBelow` took what the bubble's effect had taken): after removing a forced layout, profile again, because the next read in the same commit pays for it.
  Two more reads remained in that frame (#2905): each table placed its copy button from `offsetTop` / `offsetWidth` in a mount effect, and the lazy highlighter read each code block's position. Place the button from the table's ResizeObserver, whose first report comes after layout and is not made for a table in a skipped exchange until that exchange is drawn (the synchronous placement stays only where there is no ResizeObserver). A block's own `getBoundingClientRect` inside a skipped exchange lays that exchange out; the exchange's own box does not, so read it first and leave the chat's blocks in a far exchange to the IntersectionObserver. A block in a box of its own (an open quote, a fold) is still read: it is near by its place in that box, and was colored before that box came into view.
- Context that every row reads but only an open menu uses (why "Rewind to here" is off) belongs in a small store, read with `useSyncExternalStore` only while the menu is open. A set that every reader checks for its own id (fresh words) becomes a per-id subscription. With these, a send and a pushed item render the rows they touch instead of every exchange.

## A node added anywhere can restyle the whole page through `:has()` (#35531, #35633)

- In Chrome a `:has()` rule can turn each node added to or removed from the page into a style recalculation of every
  element under its anchor. In a long chat that was about 2,000 elements for each streamed word, each row the virtual
  list mounted while scrolling, and (#35531) each key in the composer, where React rewrote the controlled textarea's
  `defaultValue`, its text child. Streaming and scrolling at 4× CPU went from 22–29 FPS to 39–53 FPS once it was gone.
- Two shapes did it. Tailwind v4's `group-has-*` utilities come out as `.u:is(:where(.group\/n):has(…) *)`; the same
  rule as `:where(.group\/n):has(…) .u` (the same elements, the same specificity) does not, so the build rewrites that
  shape (`src/lib/has-selectors.ts`). A hand-written `[data-chat-call]:has(> [data-chat-stage-cover]:not(:empty))`
  anchored on an ancestor of the chat did it in every selector shape tried; it now keys on an attribute set while the
  cover holds anything (`ui/chat-stage-cover.ts`).
- Never anchor `:has()` on the root, the body or the app shell, and never give it a descendant that is any element
  (`:has(…) > :first-child`) (#38721). Every change that some `:has()` argument could match checks the changed element's
  ancestors, and a hit restyles what any `:has()` rule names under them. With `:root:has(…)` and the task bar's
  `> :first-child`, each node added or removed anywhere restyled the whole page several times over (4,500 elements,
  about 50 ms). A style sheet the app cannot see, as a browser extension's `:has([style*="…"])` is, made each inline
  style write do the same, on some page loads only; `document.styleSheets` does not list it. The state goes on the
  anchor as an attribute (`data-mac-windowed` on `<html>`, `data-main-covered` on the shell).
- To find one: a trace with `disabled-by-default-devtools.timeline.invalidationTracking` shows "Affected by :has()" and
  `UpdateLayoutTree` events with thousands of elements; delete every `:has()` rule from the page's style sheets
  (CSSOM) to confirm, then put them back by halves while one DOM change repeats. Probe single mutations too: setting a
  textarea's `.value` was free, its `defaultValue` was not.

## Opening and refreshing chats stays at latest (2026-11-04, #1340)

- Do not determine latest-following solely from distance to bottom at scroll-event time. Events caused by our `scrollTop = scrollHeight` arrive next frame;
  meanwhile new content (incrementally decoded images, task cards, Today cards, history pages) makes that event see hundreds of pixels from bottom. Previously interpreted as user scrolling upward, it stopped following,
  leaving refreshed long chats (especially main chat) above the latest message. Mock hub lays out synchronously, so ordinary refresh does not reproduce it; inject chunks faster than one frame, one task per chunk, for reliable reproduction.
- Upward scroll position does not necessarily mean user action: composer height remeasurement briefly collapses it, growing the viewport and causing the browser to clamp `scrollTop` upward a few pixels; again, the event arrives late.
  Stop following only when the user is scrolling (upward wheel, touch, scroll keys, scrollbar drag, and within 700ms afterward) and position moves upward (`followsAfterScroll`).
- When content below the list (composer, task dock, question card) grows, content stays unchanged but viewport shrinks. ResizeObserver must observe the viewport too, or the latest row is covered.
- Detect prepends against the chat's last rendered front (#19778). A newest page or socket replay can add earlier
  rows over a cached tail before the reader has asked for an older page. Once the reader scrolls up, keep the
  reading row at its offset on any such prepend. `ChatView.cachedTurn.test.tsx` covers both arrivals.
- Regression: `scripts/test/web_chat_scroll_e2e.py` (usage in `docs/web/web.md`, "Running it").

## Spreadsheet viewer (2026-11-04, #1310)

- **npm `xlsx` is an unmaintained old release**: since 2023, SheetJS distributes new versions only through its own CDN. npm 0.18.5 has public prototype-pollution / ReDoS vulnerabilities when reading untrusted files. Repository privacy checks and Dockerfile accept only registry.npmjs.org, so `npm i https://cdn.sheetjs.com/…` is blocked by `prebuild` (`unapproved npm source`). Put the tarball in `web/vendor/`, install with relative `file:`, and allow `file:vendor/` in Dockerfile checks.
- **Dragging cell selection scrolls the table horizontally**: cells are ordinary text, so the browser selects text and autoscrolls near the edge. Use `preventDefault()` on pointer-down plus `select-none`.
- **Translucent selection backgrounds reveal cells underneath**: sticky row numbers cover horizontally scrolled cells, whose text shows through selected `bg-accent/12`. Sticky layers must be opaque: `color-mix(in srgb, var(--accent) 14%, var(--inset))`.
- **Do not estimate column width by average glyph width**: 12.5px digits / uppercase letters are wider; 7.2px per character truncates fixed-length values such as `SO-260000`, `2026-08-04`. They fit at 8px. Excel character widths are often too narrow too; take the larger estimate.

## Models created on open and stop()ped on close (#1327, Lark Pins)

- A model created with `useState(() => new XxxModel())`, refreshed in an effect, and `stop()`ped in cleanup encounters dev StrictMode's "mount → cleanup → remount." It is already stopped on the second mount,
  so the list stays empty despite working in production. Call `start()` before reading in the effect. When an invalidated read returns, do not simply `return`; run the queued refresh or `loading` stays stuck.
- Headless Chromium renders Chinese as squares when this machine lacks Chinese fonts. Put Noto Sans CJK in a scratch directory, create `fonts.conf` including system fonts and that directory, and launch with `FONTCONFIG_FILE=…`.

## Office previews (2026-11-04, #1345)

- **Our own JS cannot run in a sandbox iframe**: `sandbox="allow-scripts"` without `allow-same-origin` makes an opaque origin, so module scripts use CORS and fail without hub `Access-Control-Allow-Origin`. Render through a detached node in the current page instead, placing results (data-URL images, escaped text) in a scriptless `srcdoc` iframe.
- **`innerHTML` event attributes execute even in detached nodes**: `<img src=x onerror=…>` in a detached div still loads and runs `onerror`. Never use libraries assembling file content into in-page `innerHTML` (pptx-preview does, and its source is not public). docx-preview uses `createElement`, reads images from the package, and does not network.
- **Heavy-looking Chinese serif text is font fallback**: if named docx fonts (Calibri, DengXian) are missing, the browser falls back to its default, a Chinese serif. Setting sans-serif only on the outer wrapper is insufficient: docx-preview writes `font-family` in stylesheets and elements. Add fallback lists everywhere; use serif only when the document explicitly names a serif font.
- **iWork files are ZIPs with embedded previews**: new formats (after 2013) contain first-page images such as `preview.jpg`; older ones have `QuickLook/Preview.pdf` (all pages). ZIP directory is at the end; Range-read the final 64 KiB to find the central directory, then fetch that entry without downloading the whole file. Previews are usually stored uncompressed.
- **Playwright `addInitScript` injects every frame**, including sandbox frames. Screenshot-log "document is sandboxed and lacks the allow-same-origin flag" comes from the test script reading localStorage, not the page.

## Unlayered global styles override all Tailwind utilities (2026-11-04, #1381)

- Rules outside `@layer` in `styles.css` cascade after every layer and override Tailwind v4 utilities (all in `@layer utilities`) regardless of weak selectors.
  Global `* { scrollbar-width: thin }` defeated every `[scrollbar-width:none]`, leaving thin bars on horizontal task dock, sub-Agent labels, and terminal key rows.
  macOS defaults to overlay scrollbars with no layout space, hiding this during development; Linux / Windows and Macs with "Always show scrollbars" reserve pixels and push pills upward, making centered "All" beside them look lower.
- Put global element styles in `@layer base`; horizontal rows without scrollbars use `scrollbar-none` (`@utility`, including `::-webkit-scrollbar` needed before WebKit 18.2).
- Headless Chrome defaults to `--hide-scrollbars`, so captures never show them. Launch Playwright with `ignore_default_args=["--hide-scrollbars"]` to inspect scrollbar cases (always-visible classic bars on Linux).
- Headless Chrome ignores CDP `Input.synthesizeScrollGesture`; simulate touch horizontal swipes with `Input.dispatchTouchEvent` touchStart / touchMove / touchEnd.
- Playwright WebKit cannot run on a Linux development machine missing desktop system libraries; run checks on Mac (`ssh -R` forwards the web port).

## Mermaid (2026-11-04, #1376)

- **Mermaid has global state; concurrent diagrams interfere**: `initialize` is global, and `render` inserts temporary body nodes. Queue every render sequentially; reinitialize only when the theme changes.
- **`parse` before `render`, with `suppressErrorRendering`**: otherwise syntax errors leave a "Syntax error" bomb diagram at the page bottom.
- **The app's stylesheet must not reach the frame Mermaid measures in**: under Reduce Motion it gives every element a 1 ms transition, so Mermaid reads a size from before its own style change and spreads flowchart nodes about 1,000 px apart. The build's preload list for the lazy Mermaid import once named that stylesheet. `web/e2e/ui/mermaid-layout.spec.ts` checks the built app; the dev server does not show it. When drawn diagrams were wrong, bump `SCHEMA_VERSION` in `lib/mermaid-cache.ts` too, or browsers keep showing the stored ones.
- **Default pie-chart themes are unusable**: dark sectors are nearly black; default is pastel, and `pieOpacity` 0.7 washes out on white. Set `pie1…pie8` in `themeVariables`, with `pieOpacity: "1"`.
- **`ui/Markdown.tsx` must not import `views/` components**: `views/chat/Steps.tsx` imports Markdown, so a cycle returns undefined during initialization. Mermaid has its own zoom overlay.

## Jupyter notebooks (2026-11-04, #1407)

- **react-markdown filters data: URLs by default** (`defaultUrlTransform` accepts common schemes only); replacing notebook cell `attachment:x.png` directly with a data URL yields empty src. Rewrite first to an allowed fragment such as `#nb-attachment=<name>`, replacing with the real image in a layout effect after rendering.
- **Tracebacks contain ANSI color codes** and terminal-width-aligned columns. Strip codes, use `white-space: pre` and horizontal scrolling; wrapping (`pre-wrap`) mangles the Traceback line.

## HTML previews (2026-11-04, #1413)

- **CSP meta must follow doctype**: putting it before `<!DOCTYPE html>` enables quirks mode and changes layout. Place after doctype, before `<html>`; the parser puts initial `<meta>` into implicit `<head>`, before any page resources.
- **CSP is the only way to disable networking in a srcdoc sandbox**: sandbox has no network-off switch; even without scripts, `<img src="https://…">` tracking pixels load. Inject `default-src 'none'`.

- **Read same-directory resources outside the sandbox and inject them** (#1413): srcdoc has no URL, so `<img src="chart.png">` resolves under `about:srcdoc` and returns 404, even with networking allowed. The outer page (same-origin, authenticated) fetches through `file/download`, converting to data URLs / inline styles / scripts. Resolve stylesheet `url()` relative to that stylesheet's own directory, recursively fetch `@import`. Escape `</script` inside inline scripts to avoid premature element closure.

## Web media (2026-11-04, #1422)

- **`<video>` / `<audio>` can seek with direct `file/download` URLs**: hub uses `http.ServeContent` Range responses, and the browser fetches on demand. Do not fetch to blob first (large video must fully download and fills memory). Include `?token=` because media elements cannot send Authorization headers.
- **Only Safari supports HEIC**: Chrome / Firefox `<img>` fails. libheif is LGPL, outside allowed licenses, so fall back to a thumbnail generated by that computer (Mac Quick Look reads HEIC).

## Document comparison (2026-11-04, #1437)

- **Do not send old versions through JSON**: node writes `git cat-file blob` to cache (blob-ID filename with original extension; stable name for unchanged content) and returns a path. Clients Range-read through existing `file/download`, reusing viewer, PDF, and Office rendering directly.
- **pdf.js 6 changed APIs**: `getDocument` no longer has `isEvalSupported`; release through loading task `destroy()` (not document object). Let Vite resolve worker `pdfjs-dist/build/pdf.worker.min.mjs?url`.


## File links in sessions (2026-11-04, #1555)

- Markdown `/workspace/report.md` is a path on the Agent computer, not a hub web page. Pass machine and working directory into Markdown for answers (including streaming) and execution text; normal clicks reuse the file sidebar, with relative paths resolved from the session directory. Real href uses machine file download, so modifier / middle-click does not produce site 404.
- `new URL()` accepts incomplete `%` escapes, but later `decodeURIComponent()` still throws `URIError`. Model-produced `persona://session/…` / `persona://session/…` links are classified during rendering; decoding failures must become invalid links, not blank the whole chat. Regress through real Markdown rendering.

## Question cards remain after answering (2026-11-04, #1673)

- **`refresh()` snapshots restore just-resolved cards**: it concurrently fetches `/sessions` (seconds on busy hub) and `/interactions`, replacing state when all finish. An intervening `interaction_resolved` removes the card; the old snapshot restores it, still clickable, and another click gets 410 "no longer pending." Number every pending-card change (`changeInteraction` in `store.ts`); snapshots update only state predating the request. Android `HubInteractionCenter` uses the same approach.
- **Collapse cards locally on successful submission**, not only on WS events (late or lost on disconnection); iOS / Android already do this. Hub idempotently returns 200 with the original answer (`already`) for answered cards; 410 only for expiry, withdrawal, or hand-back to computer. See `docs/protocol/protocol.md`.

## Sessionless requests are cards, not missing sessions (#1882)

- Only an explicitly empty `session_id` bypasses session approval capability checks. A nonempty id whose session is absent or restricted must still refuse. Use the same decision for card forms, quick answers and notification actions.
- A script request has no conversation to open. Route it by interaction id from Overview, Inbox and notifications, and reuse the existing card renderer and answer receipt. Give each sessionless request its own notification identity so answering one cannot close another's notification; retain initial-snapshot suppression and device preferences.

## Chat rendering aligned with a reference client (2026-11-05, #1963)

- **Claude Code in herdr has no token stream**: transcript writes only complete blocks; thinking blocks are mostly empty (5 tested sessions, 1698 of 2066 blocks with empty bodies). Screen text also appears in whole chunks (20 consecutive reads every 0.4 s verified). Only the bottom status line changes each second, so real-time information uses node status-line `live` pushes; replies can only "fade in word by word after a whole block arrives." Only assistant main chat has true deltas.
- **Overlay scrollbars are pressed inside the view**: macOS / iOS scrollbars overlay content, so `offsetX < clientWidth` on pointer-down. Detect "pressed the scroll view itself, not its content" for scrollbar dragging; comparing `offsetX` to `clientWidth` never stops following.
- **E2E must not leave token-bearing URLs before credential exchange finishes**: opening `/overview?token=…` then immediately navigating lands at Login, resembling "The list never stabilizes." Wait for sidebar `aside` before navigating.

## Mobile web (2026-11-05, #1996)

- **Measure actual text widths for icon-grid labels** (#3579): a five-column phone drawer gives labels about 47 px. English Overview / Scheduled tasks / Knowledge / Machines and Japanese 受信トレイ / ヘルスケア / 定期タスク (Inbox / Healthcare / Scheduled tasks) are truncated; fitting Chinese does not prove other languages fit. Even the proposed short label Routines measures about 47.7 px and truncates, so scheduled tasks use Tasks. Give grid labels separate `nav_*_short` entries, retaining full names for hints and accessibility. In-browser, compare text Range width with label `clientWidth`, including selected-state font weight. Inspect the whole navigation group in every language, not just the initially failing English entries, or Japanese Inbox / Health issues are missed. jsdom does not layout; it checks only entries, links, and accessibility semantics.
- **Unlayered global styles override utilities**: `.prose-j { font-size:14px }` outside `@layer` defeated answer-wrapper `[&_.prose-j]:text-[15px]`. #1990's intended 15 / 1.6 rendered as 14 / 1.7, desktop too; only built CSS or computed style reveals it. Temporarily add `!` on Answer; later put `.prose-*` in `@layer components`.
- **StrictMode immediately closes "pushState on open, back() on close" overlays**: dev effects run twice; cleanup `history.back()` is asynchronous and removes the newly pushed record when it executes, triggering popstate and closing. `lib/back-close.ts` delays back one tick on close, reusing the record (`replaceState`) if reopened immediately. Production alone misses this.
- **A reload keeps the overlay's history entry, not the overlay** (#5134): `history.state` and the stack survive a reload, so a panel opened over a chat leaves a same-URL entry on top and the first Back only lands on the copy under it. Rewriting the marker with `replaceState` is not enough (the two entries stay); the first load has to `history.back()` off it before the app renders (`settleOverlayEntry` in `lib/back-close.ts`, which records the address the overlay opened on so a page that moved under it is not navigated away from). Reproduce with `scripts/test/web_overlay_reload_e2e.py`.
- **A `page.goto` right after closing an overlay can fail with `net::ERR_ABORTED`**: closing goes `history.back()` a tick later (`lib/back-close.ts`), and that navigation cuts the next one short. In Playwright, wait for the dialog to go and go once more when aborted (`go` in `scripts/test/web_managers_e2e.py`).
- **Anything that calls `useRoster` reads the roster** (`GET /managers`, `lib/managers.ts` `watchRoster`): in a component test an `api` mock that answers `{}` for it puts an empty roster over one set with `setRoster`, and the page draws as with one manager. Answer `/managers` with the roster the test means.
- **iOS keyboard opening does not change `vh`; fixed overlays use layout viewport**: keyboard-covered space still counts toward height. Derive visible area from visualViewport into CSS variables (`--kb-top` / `--kb-h`) and position overlays with them; `max-h-[40vh]` is unreliable on phones.
- **iOS Safari long-press sends no `contextmenu` and previews links**: right-click-only actions are absent on phones; also expose in ⋯ menus. Outside-click `mousedown` closes a newly opened menu when long-press release synthesizes mousedown; use `pointerdown` and skip touch.
- **CDP touch simulation**: dispatch a gesture's `Input.dispatchTouchEvent` start / move / end on the same CDP session, or the page receives unrelated touches.

## Home-screen app status bar becomes a gray strip (2026-11-05, #2102)

- **iOS uses the background of a full-screen fixed element at the page top as status-bar color, ignoring opacity**. #1996 kept a closed drawer mask (`bg-black/20`) mounted at `opacity: 0` to fade out. Home-screen status bars therefore stayed 20% darker than page color: light theme #FAFAFB × 0.8 = #C8C8C8. Closed overlays must truly leave the page (`display: none` or unmount), finishing fade-out beforehand (`useLingers`). Simulator Safari does not show this; only a real-device home-screen app does. `web_mobile_shell_e2e.py` checks that no background-colored full-screen fixed element remains at the top with all overlays closed.

## Composer Enter yields to the IME first (2026-11-05, #2733)

- **Every composer `onKeyDown` handling Enter / Esc must start with `if (composing(e.nativeEvent)) return;`** (`lib/send-history.ts`, checks `isComposing || keyCode === 229`). Browsers still deliver Enter used to confirm Japanese conversion or commit English through Pinyin. Without a composition check, incomplete text creates to-dos, saves titles, or adds list items. Esc likewise cancels composition and closes the whole row. Test in jsdom with `new KeyboardEvent("keydown", { key: "Enter", isComposing: true })` (`views/ime-enter.test.tsx`).
- **macOS Safari and WKWebView fire `compositionend` just before the committing Enter's `keydown`**, which then has `isComposing` false (#11237). A field whose Enter sends or picks a row tracks the composition itself: `useComposition` (`lib/ime.ts`) spreads `onCompositionStart` / `onCompositionEnd` on the field and `busy(e.nativeEvent)` also treats a key within `COMPOSITION_TAIL_MS` of the end as the input method's. Native capture listeners use `imeKey` with their own state. Menus that a typed `/` or `@` opens wait for the composition to end, and the chat composer is not collapsed to measure its height mid-composition. Test by dispatching `compositionstart` / `compositionend` and then a plain `keydown` Enter.

## Pushes are best-effort; pages need their own fallback (2026-11-05, #3139)

Pages follow chats through WebSocket pushes. Full queues, apparently-open dead connections, or server bugs can lose a push; after the Agent stops, no next batch exposes it. Session lists still push (`sessions_delta`), so pages can detect stale content: list `updated_at` newer than latest item's `ts`, with no items for a while, triggers an `after_seq` fetch (`lib/stale-page.ts`, 10-second throttle, foreground only). Compare "file changed" with "page content," not "push arrived," avoiding dependence on any particular healthy push path. Merge retrieved data silently; label "Not real-time" only if fallback repeats.
Writes without items (titles, modes) also advance `updated_at`, returning empty fetches. Record "Already checked this `updated_at`" to avoid refetching every 10 seconds. Deduplicate fetched items against concurrent pushes (count only `seq` above `covered`), or healthy streams appear to lose data.

## Time cannot tell the last line of a burst was lost, and a push cannot settle a rev (2026-11-10, #1179)

- **What went wrong**: the fallback above ignored an `updated_at` within `STALE_SLACK_MS` (1 s) of the newest line's `ts`, since the file's mtime and the line's own clock compare loosely. When the last line of a burst came 0.3 s after the line before and its push was lost, the page never asked, until the agent wrote again.
- **Now**: the page also watches the session's `rev` (the list's row and the hub's `revs` event, which moves only the rev; `RevWatch` in `lib/stale-page.ts`) and asks once quiet when it moved since the page's newest read was *sent*. The time rule stays for subagents, which have no rev.
- **Remembering the list's version when items last came does not work** (#1193's first take): the list comes from the node's poll and the push from its transcript watch, so a list can come before the push for an earlier line, and that push then "acknowledges" a version whose last line never came. Nothing says which lines a rev covers; only a read sent after the move does.
- **A read's arrival is not its coverage**: a rev that moves while the read is on its way may be for a line written after the node read the file. The watch counts moves and keeps how many it had heard when the read went out.
- **Cost**: the node reports revs on its next tick, mostly after the items, so an open chat makes one empty `after_seq` read each time it goes quiet, as on iOS (#1189).
- **Tests that restart the clock**: `lastPulls` in `useTranscript` outlives a page on purpose (reopening a chat does not ask again at once). The sync scenarios start every case at the same fake time with the same session, so an earlier case's ask lay in the future and its pacing silently blocked the next case's: they call `resetStalePullsForTests`.
- Tests: `useTranscript.gap.test.tsx` ("a lost last line of a burst"), `stale-page.test.ts`, the shared case `burst_last_push_lost_pulls`.

## Scripted scrolling ignores reduced motion (2026-11-05, #2664)

- Global `prefers-reduced-motion` rules in `styles.css` reduce CSS animation / transition duration to 1 ms, but cannot control explicit JS `scrollTo({ behavior: "smooth" })` / `scrollIntoView({ behavior: "smooth" })`.
  All scripted scrolling must use `scrollBehavior()` (`src/ui/stream/motion.ts`, reuses `prefersReducedMotion`), not duplicate `matchMedia` strings.
- Since 2026-11-10 (#2998) `src/ui/stream/scroll-motion.test.ts` enforces it: it scans `web/src` and fails on `behavior: "smooth"`, an inline `reduce ? "auto" : "smooth"`, or a scroller styled `scroll-behavior: smooth` / `scroll-smooth` (that one animates `"auto"` too) anywhere outside `motion.ts`.
  Pick the target before scrolling: `a?.scrollIntoView() ?? b?.scrollIntoView()` runs both, since `scrollIntoView` returns `undefined`, and the second scroll wins (diff review's open-threads button always went to the first thread).

## Reduced motion and busy indicators (2026-11-05, #3475)

- **Globally reducing animations to 1ms × 1 iteration freezes spinners and breathing dots**, hiding ongoing work. Busy indicators (spinners, Working / Connecting dots, loading shimmer / pixel grids, skeleton pulses) use `busy-motion`; its class selector overrides `*` `!important` by specificity (both important), slowing cycles to 2.4 seconds. Redefine `breathe` as opacity-only under reduced motion. `phaseTone().color` includes the class, so both sidebar dots (the account row's in `Sidebar.tsx`, the folded rail's in `SidebarRail.tsx`) inherit it without changes.
- **Tailwind scans source for class names**: variants such as `group-hover/sec:invisible` must appear as complete literal strings, not assembled with `replaceAll`, or CSS omits them.
- **Aligned count rows must not reserve space for right-side buttons**: machine rows have no ⋯, workspace rows do, shifting counts 24px left. Absolutely position ⋯ over the row end; hide counts on hover / keyboard focus with `invisible`. Touch ⋯ is always visible; all tree heading rows reserve 44px (like session rows), preserving right alignment.

## Context bodies must not retain closing tags (2026-11-06, #3676)

- A single `replace` stripping closing tags from `<persona-context>` / `<persona-context>` bodies fails on nesting: removing from `</persona-</persona-context>context>` leaves another closing tag. The block ends early, making external email / message content handed from Inbox to assistant look like user-written instructions. Repeating until stable blocks this, but iterations equal nesting depth, so malicious hundreds-of-KB bodies block the main thread for seconds. Always assemble through `contextBody` in `lib/context-body.ts`: strip once, then escape newly formed `<` as `&lt;` (without deleting characters, no new tags can form). Two linear passes; matching agrees with hub `closingTag` (case and whitespace around slash / before `>`). Regression parses the whole generated message with `parseUserText`, verifying only the user's own text remains outside blocks.

## Infinite CSS animations cost resources even while idle (2026-11-06, #4065)

- **React listens for `animationiteration` and other animation events at the root**, so every `infinite` CSS animation emits an event each cycle, triggering whole-page style recalculation (and layout for SVG), even offscreen or unwatched. Measured in production Chrome over 30 idle seconds: 6 spinning Working markers on `/` used 0.64 s TaskDuration and 668 recalculations; five avatars in `/settings` used 1.68 s, 646 recalculations and layouts each.
- **Spinners**: `spin-long` turns 100 rotations per cycle, duration ×100 (`SPIN_TURNS` / `spinStyle(ms)` in `lib/busy-motion.ts`; state markers do the same in `styles.css`). Same visual speed, 100× fewer events. Reduced motion uses `--busy-cycles` (noninherited `@property`) to scale 2.4 seconds back up, keeping 2.4 seconds per rotation. Do not add `spin 700ms linear infinite`; `busy-motion.test.ts` rejects it.
- **Nonlinear loops** (avatar blinks, sways, pulses) cannot be stretched this way. Use Web Animations (`el.animate(…, { iterations: Infinity })`, `views/assistant/face-motion.ts`), which emits no CSS animation events, dropping style / layout counts to 0. Put easing on each keyframe (CSS timing applies segment by segment; WAAPI overall `easing` does not). Start in `useLayoutEffect` for the same initial frame.
- **A loop the compositor cannot run costs a main-thread frame 60 times a second, and each frame restyles every other running animation too**, the spinners the compositor turns included. The `chat-shimmer` label animated `background-position`: with 60 working Agents in the sidebar an idle chat page used about 260 ms of main thread a second, 11 ms with the label paused. `steps()` does not help, the frames still run. Animate `transform` or `opacity`: the light is now a masked band with a brighter copy of the words, and the copy slides back as far as the band moves (`ShimmerBand`, `ui/atoms.tsx`). To find such a loop, let one of `document.getAnimations()` run at a time and read `RecalcStyleCount`.
- Verify unchanged appearance by pausing both versions' `document.getAnimations()` at the same `currentTime`, taking screenshots, and comparing byte-for-byte. Measure cost through CDP `Performance.getMetrics` differences in TaskDuration / RecalcStyleCount / LayoutCount.

## Wrap horizontal rows when they do not fit; do not rely on horizontal scrolling (#3594)

Scrollbars are globally hidden, and mouse wheels scroll vertically only. Overflowing horizontal rows (Settings categories) hide later items from mouse users, who cannot scroll to them. Wrap the row (button text stays single-line) or use a menu.
A row that has to stay on one line (the sidebar's computer tabs, a filter strip) instead takes `useSidewaysRow` (`ui/use-sideways-row.ts`, #26203), which turns the wheel sideways over it. React's `onWheel` is passive, so a hand-written handler there cannot stop the page from scrolling too, and the two ad-hoc ones (Inbox sections, the team panel) also kept the wheel at the row's end, trapping the sidebar under them. The hook listens without `passive`, gives the turn back at either end, and leaves `deltaX` (a trackpad's swipe), Shift and Ctrl to the browser. A notch that lands mid-glide would count from `scrollLeft`, wherever the glide had reached, and fall short, so quick notches count from the pending target instead. Playwright's `page.mouse.wheel(0, 100)` is a real wheel through Chrome's input path and shows the hand-back (`scrollLeft` stops at the end, then the sidebar's `scrollTop` moves).
Nothing may float under a page's header assuming its height: the connection-status pill once sat at `--page-header` (Settings wrote its taller header's height there) and still covered fields and titles, so it is now a strip above the page that pushes it down (`App.tsx`, web usability audit item 87).

## Do not fade answers in again after remounting (2026-11-06, #4107)

- **Chat answers remount wholesale**: when streaming ends, item `Answer` replaces the streaming version. When another answer joins the same segment, `SegmentView`'s live-dependent `cut` changes and moves the old answer between `WorkNodes` groups. Remounting `Markdown` with `fade` creates a new timeline: already-visible text visibly fades out / in, one span per word, then switches back to ordinary Markdown after 0.35 s. This explains CPU-profile long frames at both start and end; more answers in a segment make it slower. Now remember recent timelines by text (`rememberShown` / `shownBefore` in `wordFade.ts`); remounts reuse them, and finished words render normally.
- **Measure these frames with 2× CPU throttling first**: unthrottled, longest frames with fade on / off both lie at 50–100 ms, obscured by other processes; 2× gives stable differences. Restart mock hub before each measurement group; `/mock/say` appends replies to the same ever-growing segment.
- **Write nothing to the page as each word finishes fading** (#2905): taking the word's class and the list marker's attribute off at `animationend` was a DOM write per word, and each made the next frame recompute style and layout (8.7 layouts per frame at 200 turns while a reply streamed). The animation's fill keeps the finished word as it ends, so `animationend` only marks the word settled, and the next parse of its chunk draws it without the class (`FadeSpan.tsx`, `wordFade.ts`).
- **`useSyncExternalStore` updates are always synchronous**, even within `startTransition`. To redraw answers in a transition after a lazy-loaded plugin arrives, use `useState` + subscription. Plugins are functions: `useState(plugin)` / `setState(plugin)` calls them as initializer / updater, so use `() => plugin`. A reply's own sync render before that transition commits (another store's answer, such as path presence) must still draw without the plugin: returning the loaded module there parsed every waiting reply again with KaTeX in that one non-yielding frame, 0.4-0.6 s on a 200-turn chat whenever the answer landed in the transition's window (#2905, `lazy-plugin.ts`).

## A lazy rehype plugin re-renders every reply; keep finished trees by content (#2465)

- **Whole-reply plugins make their arrival a full re-render**: rehype-highlight ran as a plugin of each reply, so when its chunk arrived every reply with a fenced block re-rendered and was parsed again from scratch, off-screen ones included (about 2,600 component renders while scrolling right after opening a 200-turn chat). Work that only a part of a block needs belongs in that part's component, which can then take it up near the viewport only (`CodeBlock`, `stream/highlight.ts`).
- **rehype-highlight builds its lowlight inside the plugin**: `createLowlight(common)` runs every time a processor is made, that is once per block per draw; a shared instance cost 156 ms for all 325 blocks of the same history against about 1.7 s through the plugin.
- **react-markdown's `Markdown()` is a plain function** (no hooks: create processor, parse, `runSync`, to JSX), so its result can be kept and drawn again. The key must hold everything the tree is made from: the text, the remark plugin list, each rehype plugin that runs, and whatever the components close over (machine, directory); a new input to the tree joins the key, or a kept tree is drawn stale. Components built in a `useMemo` per mount make a kept tree's component types differ from a fresh one's; share them per key instead.
- **Find the scroll container by a mark, not by computed style** (#2905): walking up a new block's ancestors with `getComputedStyle` to find the box that scrolls it made the browser resolve the styles of the whole chat as it opened. The chat, a fold and the other scrolling boxes that hold Markdown carry a mark (`data-chat-scroll`, `data-fold-scroll`, `data-scroll-box`) and a block takes the nearest with `closest()`; a page with no marked box still walks up. Every box that scrolls between a block and a marked one must be marked too, or the block takes the outer box. With the walk gone, the profile put the cost in the next read (each block's `getBoundingClientRect`, which laid out skipped exchanges, see #2485): profile again after each removed read.
- **A transition is drawn with every other pending one** (#2905): React renders all pending transitions together, so a small update put in a transition waits for the slowest one with it. Once a long chat opened faster, the grammars and KaTeX came in together, and the code in view was colored only after KaTeX had drawn every reply with a formula, in the same frame. Code blocks take their colors in an ordinary update now (`show` in `stream/highlight.ts`). Such an update is drawn before transitions that have not started, but it does not interrupt one that is already rendering.
- **Count with a `<Profiler>` per block and a probe on a hook the reply calls** (`highlight-lazy.test.tsx`): a Profiler's `onRender` fires for any commit in its subtree, so it tells which blocks updated, not whether the reply itself rendered again.

## Cleanup warnings after successful uninstall (#4757)

- Success responses may include warnings requiring user action; do not discard them behind an "Uninstalled" toast. Keep all directory-cleanup notices in the result dialog until confirmation, then close and refresh. Short-lived toasts lack the space and duration for this.
- No uninstall button in the result phase, avoiding retry of a successful operation into "Extension not found." No-warning success follows the original path; real errors retain retry semantics. Test with a parent that truly unmounts the child in onDone, proving warnings stay visible beyond shallow model tests.

## Service workers and pages must not share modules with runtime values (2026-11-06, #4464)

- `sw.js` is a classic-script entry: a runtime value shared between a page and `sw.ts` becomes a Rollup chunk that `sw.js` imports, and the worker never installs. `npm run build` fails on it and says how to fix it (`classic-worker` in `vite.config.ts`, `web/src/sw-entry-check.ts`, #5070).

## Catalog keys must not end in plural suffixes (2026-11-05)

- Web keys ending `_zero` / `_one` / `_two` / `_few` / `_many` / `_other` are treated as plural forms (`catalog.test.ts`, `t()` `pluralKey`). An "Other" entry named `kind_other` fails "Key does not exist" because only suffix-free `kind` is recognized. Use names such as `_generic` for Other / General.

## Personal-Agent sidebar failures (#5175)

- A hover-only title does not explain a failed request on touch devices. Render the shared error explanation in the sidebar and keep an explicit retry action there.
- Reuse the list store's refresh path and disable the local retry action until its promise settles. A failed retry stays retryable; a successful one clears the error. Preserve the last successful session list while requests fail. Test these transitions through the actual sidebar and mocked HTTP responses.

## Back lands where the page was scrolled (2026-11-06, #5133)

- Pages scroll in their own `overflow-y-auto` box under `<main>`, not the window, so the browser's scroll restoration does nothing for them. Overview unmounts when a card opens a conversation, and Settings' phone list shares one scroller with every category (the category's shorter content clamps `scrollTop`), so Back landed at the top. The inbox never had the problem: its list stays mounted, hidden, under the opened item.
- `useScrollMemory(ref, key)` (`lib/scroll-memory.ts`) remembers `scrollTop` per key and restores it only when the router saw Back / Forward land on the current address (`takeReturn`); a link or a tap starts at the top. Decide the target once per key: React's StrictMode runs the layout effect twice in development, and the second run would find the return already taken.
- Checking it in a browser: an edit made while Vite is running can keep serving the old module (the "negative control" passed with the hook disabled). Restart Vite with `--force` and fetch the module to confirm before trusting a before/after comparison.
- The key names the page the scroller shows, not everything in the address. Settings keyed it `settings/<tab>/<sub>`, and on Models `sub` is the purpose whose dialog is open: opening and closing the dialog each read as a fresh visit and put the page at the top, away from the row just saved (#4282). Include an item in the key only where it replaces the page (`itemIsPage`). A row opened from the page in view also passes no section to `pick`: naming one scrolls that section to the top of the page the row is already on. A link from another page still names it.
- A remembered Settings page can need an assistant's Labs mode before its URL is valid (#18426). Keep the bare entry pending until validation completes, and give any explicit navigation priority. An entry replaced with a remembered phone detail uses the existing shared-link Back path. Test that separately from browser Back to the category list while Settings stays mounted.

## Keep background task drawers open across turn status changes (2026-11-06)

- `SegmentView` draws its wake chip above live work and below finished work. Moving an unkeyed stateful child between these sibling slots remounts it and closes its drawer. A fragment with the same key in both mutually exclusive slots preserves identity because both slots have the same parent; it adds no DOM or layout changes. Keys do not preserve identity across different parents.
- Test both live-to-finished and finished-to-live transitions with the real `ChatLineView` and `Dialog`, checking that the open dialog and chip retain their DOM nodes.

## Growing composer leaves chat above the latest row (2026-11-06, #5375)

- Autosizing textareas set `height: 0` before reading `scrollHeight`. In that layout, the dock shrinks and chat grows; the browser clamps chat `scrollTop` to the larger viewport, so restoring composer height leaves chat above the latest row by exactly that height. Below the cap, chat keeps shrinking and ResizeObserver restores the bottom, hiding the issue. At the 240px cap, chat height no longer changes, ResizeObserver does not fire, and every keystroke leaves the gap. Hold the textarea parent's original height with `min-height` during measurement.
- Cap the dock (`[data-chat-dock]`) at `DOCK_MAX` at every width, putting content above the composer in a shrinkable, independently scrolling `[data-chat-dock-above]`. Previously only narrow screens / side panels were capped; in short wide windows, main-chat task questions + cards + composer exceeded available height and squeezed chat to 0. On capped narrow screens, dock contents overflowed upward over chat.
- Test beyond the cap (20–30 lines), measuring "chat bottom = dock top" and `scrollHeight - scrollTop - clientHeight`. An e2e test typing only 6 lines cannot expose it.

## Composer: one layout per key (#36302)

- The collapse-and-measure above forces four synchronous layouts of the whole page per key (the holder's rect, the box's `scrollTop`, `scrollHeight` at `height: 0`, the `scrollTop` written back) and a style pass for `getComputedStyle`. Each costs what one layout of the page costs, not what the box costs. Production profiles of a heavy page measured 25–60 ms per forced layout, so 40–90 ms of every key went into this effect. In some bursts keys queued for seconds.
- Words only added (longer, no fewer line breaks, same box and conversation) cannot make the box shorter. While `scrollHeight <= clientHeight` the effect keeps the height and returns after one read. A new line, a deletion, another conversation or a new box still take the full measure. The test fakes `clientHeight` from the set height (jsdom lays nothing out) and counts the writes that leave `height: 0px` behind.
- When a key feels slow, count the forced layouts per key before shaving render work: CDP `Performance.getMetrics` `LayoutCount` per key went from 5.4 to 1.5 in the mock with this change.
- Every other autosizing box needs the same treatment. The selection's comment bar (`CommentBar.tsx`, #36369) also collapsed to measure on every key, re-placed itself from an effect keyed on the words (the bar's width is fixed; only the box's lines and an empty note change its size), and let React rewrite the controlled textarea's `defaultValue` (the `:has()` lesson below). That cost about 72 ms a key in production. In the mock at 4x CPU, style time per key fell from 10.0-13.0 ms to 2.1-2.7 ms and layouts per key from 3.4-3.5 to 1.4-1.7.

## A layout read after every render is a whole-page layout per render (#36378)

- A `useLayoutEffect` with no dependencies that reads a box (`offsetWidth`, `getBoundingClientRect`) makes the browser lay out the whole page every time its component renders, at whatever one layout of the page costs: 24–48 ms in production profiles of a heavy page. Three of them sat in components that render on every push and click (`SegmentedTrack` in the sidebar, the sidebar's `useReorderGlide` while the pointer is in it, ChatView's flow-row preview). Together with the composer they made about 11 forced layouts per chat switch, about 0.34 s.
- Read a box when what it depends on changes. Compare something that reads no layout first (which element is chosen, which rows are mounted). Leave size changes to a `ResizeObserver`, whose callbacks come after layout. Or note the box after the next paint (`requestAnimationFrame`, then `setTimeout(…, 0)`), when layout is already clean.
- Count forced layouts with a CDP trace (`devtools.timeline`): the forced ones are the `Layout` events inside a script event (`FunctionCall`, `RunMicrotasks`, `EventDispatch`, `TimerFire`, `FireAnimationFrame`).
- The first forced layout of a commit only does the frame's own layout early; the ones read after a write cost extra. Taking away a read that comes first hands its cost to the next read in the commit (#36404 measured that in the sidebar), so a commit saves only once none of its reads follows a write. The mock hub's later layouts cost about 1 ms where production's cost 24–48 ms, so it shows the count, not the time (#36422 opened the comment bar with one layout instead of two).

## A 14 px mark slid ⓘ under Interrupt only in English (2026-11-06, #3428)

- The composer's mode chips sit in a `shrink-0` span, so their labels never truncate: when the row is too wide the next item (the phone-width ⓘ) slides under the red Interrupt button, which is drawn on top, so tapping the visible part of ⓘ can stop the agent. The ultracode mark added 14 px; Chinese at 390 px still fit, English overlapped by 15 px. Letting an agent's chips shrink only at phone width (`max-sm:min-w-0 max-sm:shrink`, where the path beside them is hidden) changes nothing that fits and truncates the labels where it would overlap.
- Screenshots in one language prove nothing about room: measure the row's right-most items against each other in English and Japanese at 360 and 390 px (`scripts/test/web_ultracode_e2e.py` `check_narrow_languages`), and run the check once with the fix taken out to see it fail.
- A one-line notice with a long sentence and a button gets cut in English / Japanese the same way: keep the words short enough for 390 px in every language and put the whole sentence in `title`.

## "Applies next turn" read as another device's change after a rebase onto frame-batched pushes (2026-11-07, #3428)

- The ultracode switch keeps what this page asked until the node's push answers, judged by object identity: `answered` is the session in the state when the request came back, and the ask is spent once the drawn session is neither it nor queued. After #5905 a push changes `state` at once but tells the views at the next frame, so the node's "queued" push (sent before the request returns) was in `answered` while the row still drew the older session: the ask looked spent, was dropped, and one frame later the queue read as "A change is queued for the next turn" (another device's). Unit tests that hand the row a session prop never go through the socket, so only the e2e run saw it.
- Anything that pairs page-local state with the store's session by identity must read the state and the drawn props in step: call `flushPushes()` before reading the state (it tells the views of pending pushes now), or compare by content. `views/chat/Ultracode.push.test.tsx` drives the real store through a fake socket and hand-run frames.

## Full-list consumer handoffs (#739)

A narrow shell can unmount its sidebar list and mount the same list in the Agents page in one React commit. A hook-local snapshot and cooldown make every handoff download the whole inventory again. Share the credential-scoped snapshot, in-flight request and refresh deadline; a one-second last-consumer grace permits handoff but does not keep the full inventory indefinitely. Reset must synchronously abort and invalidate even when the same credentials reload in one commit. Test simultaneous consumers, StrictMode, expiry, late responses and local-edit overlays. An 8,356-row synthetic fixture with 20 handoffs went from 21 GETs (159,636,834 response bytes) to one (7,601,754 bytes); those are uncompressed test response bytes, not production transfer bytes.

## Route public layout invalidations by their own source (#28869)

The public layout carrier may differ from the assistant on screen. Match placement invalidations against the
Hub scope and public owner from the authenticated socket hello, before page-event routing checks the displayed
assistant. Keep the credential fence in that placement dispatch so other hello handlers can still refresh for the
current sign-in. Test with a different assistant selected and let a retired read finish after switching credentials.

## The hello's features are a snapshot (#42743)

After a hub restart a page can reconnect before the assistant does. Its hello then lacks every capability that depends on
a connected manager, and the layout page stayed read-only for hours on a healthy hub. Do not treat a missing feature as
final: `features_changed` replaces the list on the same connection. It repeats every feature, so compare what a reader
depends on before resetting anything: the same placements must not end an edit or be read again. When the owner leaves,
keep the layout on screen and only lock it, or each assistant restart would flash the bundled layout. In a test, push the
hello first and the capability second. A fixture whose first hello already has the feature cannot show this.

## Cache the main page without trusting old identity (#5025)

- The saved device-token id can outlive the credential it described: pasting a device token and falling back to an old hub do not replace that id. Bind cache identity to a credential fingerprint as well as the device id, and include the proxy prefix in hub identity. Clear cached pages on sign-out/account change and fence asynchronous writes across logout followed by the same login.
- Keep the cached main reference outside the authoritative assistant store. The hub can change or remove it; apply `/assistant` independently of slow sidebar reads, discard superseded references, and remount the chat when its machine changes even if its session id stays the same.
- Persist a separate latest-page snapshot. Saving the entire displayed transcript after pagination or fold expansion silently turns a first-screen cache into a history archive. Keep retries from resetting the visible cached items; reconcile matching ids, transcript rewrites, and pushes that arrived while HTTP was pending explicitly. Deleting a superseded cache alone does not fence a pending writer: check the current main conversation and manager immediately before every write, and invalidate rewritten transcript requests before React cleanup.
- A screenshot of a warm chat does not prove startup caching. Warm the browser, hold API responses on reload, and capture the pending-response frame in both themes. The `/assistant` and `/todos` startup reads begin while the socket connects (#24675). Let the mock socket deliver `hello` to trigger the remaining startup reads (`/sessions`, `/interactions`, and `/machines`) and allow the `loaded` gate to open.

## Third-party license list in the web build (#5840)

- The published hub binary embeds `web/dist`, and the release privacy scan refuses any real email address in it. Package license files routinely name their authors with addresses, so `third-party-licenses.ts` drops the addresses (names and years stay) and its test checks none is left. A generator that copies license texts verbatim passes every web check and fails only at release.
- Count what the client ships from `package-lock.json` (entries not marked `dev`, `optional` or `devOptional`), not from `node_modules`: a local install also holds dev tools and platform-specific optional binaries the browser never loads.
- `scripts/release/publish.sh` and the Docker image run `npm run build`, never `npm test`. A rule a release must keep goes in the build: the plugin fails on whatever `uncovered()` returns, and the test asserts the same function returns nothing, so the rule is written once.

## Resizing a column without re-rendering the shell (2026-11-07, #6466)

- A drag that sets React state on every `pointermove` re-renders whatever owns that state. The sidebar sits in the app shell, so keeping its width in shell state would re-render the whole app on every move. Instead, a leaf component (`views/SidebarResize.tsx`) writes the width straight to a CSS variable on the column (`--sidebar-w`, read by `lg:w-[var(--sidebar-w,284px)]`) while dragging, and writes the store (`lib/layout.ts`) once when the drag ends. To catch a regression, count renders or DOM mutations in the shell over a 30-step drag; it should stay at zero.
- On the first commit a child's `useLayoutEffect` runs before React attaches its parent's ref, so a child that reads `parentRef.current` there gets `null` and the column renders without its width. Pass the column's `id` (`useId`) and look it up with `document.getElementById` instead.
- Modules mocked by `AppShellRenders.test` (for example `views/shell/overlays/SidePanel`) expose only the exports the mock defines, so a new shell component that imports a constant from such a module fails with `No "X" export is defined on the mock`. Shared layout constants (`CHAT_MIN`, `PANEL_MIN`) belong in `lib/layout.ts`.

## Rows that keep their memo across pushes (2026-11-10, #2914)

- `memo` helps only when the row's props keep their identity. A value rebuilt on every push (the "By to-do" tree from `buildTodoTree`, the rail's ticks from the chat lines) breaks it even when nothing changed. Share the rebuilt value with the previous one (`shareTree`, `stabilizeLines`), or cache the result per input object in a `WeakMap`. Store the parts the result was read from next to it and check them, because callers and tests can change a line in place.
- A prop that every row receives but only one row uses (the open row's key, the list of computers) re-renders all of them when it changes. Pass the open row's key only to the branch that holds it ("" elsewhere), and pass a lookup that keeps its identity while the labels it returns stay the same.
- Sharing a rebuilt tree does not avoid building it (#3059). Subscribe to the machine fields the tree and its descendants read, including the never-connected predicate (trust and whether `last_seen` exists), so telemetry-only pushes keep the memo input unchanged. Memoized bars also need stable count objects and handlers; handlers must read the latest committed sessions when the bar skips a push. Keep usage and notice subscriptions inside their memo boundaries so their own updates still arrive.
- A shortcut on text must give the same result as the full pass. `navRailExcerpt` reads only the head of a long answer, and only when no comment or link runs past the cut. Its test compares it with the whole-text excerpt on random Markdown; removing either check must make that test fail.
- `querySelectorAll` on the chat scroller searches every message's markup. The line wrappers (`[data-line]`) are direct children of `[data-chat-content]`, so read those children instead.

## A chart hover redraws its crosshair, not its lines (#2998)

- A hover moment that several charts share re-renders whatever owns it on every `pointermove`. The machine page kept it in the page component, so each move rendered the page, the now tiles and all four charts, and every chart built each `points` string again (two `toFixed` a point, about 360 points a range): 20 moves cost 20 page renders and 71,505 `toFixed` calls. Keep the moment in the smallest component that renders everything following it (`Charts` in `views/machines/MachineDetail.tsx`), and draw what does not depend on it as `memo` layers (`YGrid` / `Lines` in `MetricChart.tsx`, `ThroughputLayers` / `HitRateLine` in `UsageSection.tsx`).
- A memo holds only on stable props: memoized series, formatters at module level (an inline `(v) => ...` is new every render), primitives instead of a fresh `{ value, label }`, and memoized derived arrays (`kinds` filtered on each render recomputed the usage chart's layers on every move). Pin it in jsdom by counting `Number.prototype.toFixed` calls or renders over 20 moves, and compare the SVG markup before and after the change to show the look did not move.

## A finger on a chart reads it; the drawer and the history stay out (health charts)

- A touch read-out cleared on `pointerleave` vanishes the moment the finger lifts: a touch fires `pointerleave` right after `pointerup`. Clear on leave only for a mouse; keep a finger's last read-out until a `pointerdown` outside the plot, a `pointercancel` (the page took the drag for scrolling), a `scroll` anywhere (a capturing, passive listener on the document: scroll does not bubble) or a redraw with other labels.
- `touch-action: pan-y` alone does not make a sideways drag the chart's. The drawer's root listener took it (mark the plot `[data-chart-hit]` so `yields` in `lib/drawer.ts` leaves it), and once nothing cancelled the move, Chromium read the drag as a swipe back through the history and left the page. Cancel `touchmove` on the plot only once the drag is decided sideways (8px from where the finger went down, `dragAxis`, then locked for the touch; a non-passive listener of its own: React's are passive). Deciding on the first move lets a small sideways wobble cancel a whole upright scroll on a browser that reports every move.
- A line chart forced to zero squashes values far from it (a weight between 67 and 69 kg) into a flat line at the top. `valueAxis` hugs a line's values when zero is further away than they spread; bars and areas keep zero. Rounding the ends to a coarse step (a compact chart's two ticks) can carry them back to zero, so finer steps are tried until the axis stays off it; a compact chart then draws no zero line.

## Manual mail drafts belong to their manager and item (#1252)

- The merged Inbox can contain the same item id under two managers. Scope retained drafts and the live form's React key to both owner and item; resolve an omitted owner to the roster default so explicit and implicit default stamps share one draft. The mail body's open-reply key also needs the owner, or switching managers can leave the previous reply template open. Exercise late send failures after unmount while another owner's same-id draft is open, and verify recipients, account and reply headers as well as text through mocked sends.

## Text page revisions and complete reads (#1297)

- Check each known page revision before appending; retain known revisions across unversioned pages, but remove the aggregate revision when any accepted page lacks metadata. Legacy compatibility cannot prove a snapshot.
- A complete-read helper must reject page failures, caps and retired owners instead of resolving the loaded prefix. Share the actual pending page result with concurrent readers, and scope callbacks to machine, path, working directory and reload so an old reader cannot borrow the new file. Keep an ordinary failed page retryable at its original offset; a known revision change requires a fresh read from the beginning. Explicit bounded previews need a separate completion flag, preserving a deliberate CSV/TSV cap without permitting partial exports. Go omits an empty text field: complete zero-byte text metadata is a valid empty file, while arbitrary missing content is not.

## Validate MCP scalar text before JavaScript normalizes it (#3332)

`Date.parse` can normalize an impossible day, and `Number.isInteger(Number(text))` can accept a rounded fraction or underflowed value. Check the original date-time components and decimal/exponent wholeness before constructing an answer; also require a safe numeric integer. A safe-integer check alone misses fractions that round to a safe integer. Preserve exact integral forms such as `2.0`, `2e3` and zero with a negative exponent. Test both the public validation/resolution helpers and the card: invalid input must disable Submit and produce no resolve request, while correcting it submits the intended value once.

## Explicit default ports disappear during URL normalization (#4233)

`URL.port` is empty for both an implicit port and an explicitly written HTTP `:80` or HTTPS `:443`. When recognizing links to an Agent's dev server, retain explicit authority-port intent from the original text after validating its URL, protocol and host. Do not infer a scheme default for a URL with no port, or borrow a colon from credentials, a path, query or fragment. Regress the public helper, reply chips and click routing together; keep hub-owned pages and preview capability/session/folder checks ahead of opening a preview. Recognition alone does not establish HTTPS preview transport support.

For reply tokenization (#4498), distinguish a bracketed IPv6 authority from surrounding Markdown brackets. A direct URL helper can accept the address while the prose tokenizer drops it, leaving no chip. Exercise scheme links, Markdown/autolinks and existing bare forms through the public chip renderer as well as the helper; keep URL/host admission and delimiter boundaries unchanged.

An HTTP(S) URL also owns addresses embedded in its path, query or fragment (#4716). Keep balanced parentheses/brackets in that envelope and end it at an unmatched closing delimiter; otherwise a foreign URL can produce a local chip and port probe. Apply ownership to both scheme and bare candidates. Regress a genuinely separate bare address immediately after a Markdown link, not just whitespace-separated examples; a blanket until-whitespace mask would hide it too. Leave host/port validation and preview transport at their existing owners.

## Connection tests must use the form's credential choice (#1903)

A saved credential and an empty input are different from explicitly removing that credential. Send the removal flag through the test API and give it the same precedence as saving, including when a new key was typed before removal was selected. Changing the credential choice invalidates both the displayed test result and any pending result for the old form. Test against a synthetic source and assert that the saved configuration stays unchanged.

## Pairing fallback needs an unsupported-route response (#1916)

A successful token check does not prove the subsequent device-token exchange succeeded: a redeemed pairing code can still read during its grace period. Keep the legacy credential only when the exchange returns 404 for an old hub. Authentication refusal, server failure and transport failure must reject sign-in without replacing browser credentials. Both opened and pasted links should classify a 401 by status, not by the exact error sentence returned by the hub.

## A gateway status is not an outage diagnosis (#1915)

Classify stable business codes before generic status messages, including in toast folding. A 503 can mean disabled knowledge, an unready index or a disconnected manager; it does not prove the hub or a computer is down. Keep old-hub compatibility at the REST boundary, requiring the route, status, code and exact known diagnostic together. Retain diagnostics on the error object, not inside business messages, and exercise the rendered page through the real decoder.

## An op receipt keeps the hub's answer and the digest covers the body (#2459)

A write under an op id can be repeated only unchanged: the hub replays the answer it kept for that id (a refusal included) and answers `409 op_id_reused` when the body changed. So a retry after a gap keeps the id and the request as they were, which means a start that may have reached the hub cannot reopen its form; a retry after a refusal needs a new id. Another request of the same flow, such as the Codex start with a prompt, has its own id. A repeat can also come back `202 {"state":"pending"}` or `{"state":"unknown"}`, which `res.ok` reads as success, so a caller that needs the real answer has to look at `state`.

## A control meant to look like the chips must reuse the chip's class (#2999)

#2920 drew the Assistant's Pending / Progress / Agents entries as a new three-column grid of 36 px rounded rectangles with
14 px type, next to the dock's 32 px "All" / task capsules, and they read as heavy buttons. The capsule was a local
constant inside `TaskDock`, so nothing pointed the new code at it. Shared look lives in one exported class
(`DOCK_CAPSULE`) used by every chip that should match; tests assert the classes are shared and the e2e measures the rendered
height against 2 rem in a real browser.

## A progress count must follow "not closed", not "an agent is running" (#3162)

The old dock's pills and iOS's Progress count kept a task only while its agent was working, waiting or unseen. A
supervised task spends most of its life stopped between rounds (`follow_up`: the agent's turn ended and was seen, the task
is not done), so the owner saw one task out of four and asked what the others were doing. The #2920 Progress tray went the
other way and listed every slot ever dispatched, closed ones included. "Open" is a property of the task (`done_at`,
`start_error`, an open plan), not of its agent: filter on that, sort what needs the user first, and fold the closed ones.

## A deploy is not seen until the open page checks for it (#4331)

A sidebar change was deployed and checked with a fresh load, yet the owner's tab, open since before, kept the old build
and its old sidebar: the service worker answers navigations with the new shell, but a single-page app that stays open
never navigates again. "Deployed" meant new for new loads only. The page now compares the shell's entry script with its
own and reloads when idle (docs/web/web.md "New versions"). When verifying a web deploy, also check a tab that was open
before it, not only a fresh load.
## Workspace identity outlives its Agents

An optional lazy panel needs a local error boundary at every mount (#7100).
Settings' boundary did not protect the Todo detail: a naming import failure
reached the route boundary and unmounted its dirty title and notes. Exercise the
real Todo lifecycle with the import pending, reject it after both fields are
dirty, and check that the same editors can still save. Test actual chunk failure
and Reload in a browser too; saved-field recovery after a full reload is distinct
from retaining unsaved drafts while the local error is displayed.

Naming-preview retries must reconcile selected repository IDs after reloading task associations (#7100). Keeping a
draft does not mean keeping IDs for removed repositories: an invisible stale ID made every retry fail even after
reloading. Intersect the selection with the fetched associations, preserve unchecked choices, and leave newly added
repositories unselected. Verify the request after a real association removal, not only the rendered checkbox list.

An Agent collection cannot serve as a workspace inventory: empty ancestors disappear, and pinning or filtering can remove the only row carrying a parent edge. Keep discovery independent of the board and count actual Agents separately from catalog containers. Bind actions to credential generation, manager, computer, host and runtime workspace ID; matching paths do not grant ownership. A combined browser fixture must stamp its sessions and discovery with the same manager, or it correctly exercises isolation instead of navigation.

The current assistant and the roster's default are different scopes. Workspace discovery and management entry points follow `shownManager`, while an item without a manager still belongs to `defaultManager`. A choice change must cancel reads and invalidate deletion previews immediately, even if the user switches back before a response arrives; subscribing only to changes of the roster's default misses that transition.

## Preserve referenced design section numbers during integration

When parallel design additions occupy the same section number, keep the upstream
section and its references together. Move the feature section to the next free
number instead of replacing either contract (#3223). The pending-request rules
remain section 4.8; workspace selection and management follow in section 4.10.

## Keep workspace action resolution behind its lazy entry

A lazy menu still adds to the first screen when its always-mounted opener imports
its permission and catalog resolvers. Keep only request routing and immediate scope
invalidation in that opener module; import resolution and child-request assembly
from the lazy menu (#3223).
Check the real production bundle against the fixed main baseline and retain the
same owner, manager, host and workspace safety checks.

The same boundary applies to keyboard shortcuts and node menus: the eager dispatcher and tree need only structural
ids, chords and node shapes, while localized names and action builders belong to the lazy palette/settings/menu. The
startup guard scans every locale-looking literal, not only `t(...)` calls, so merely renaming a label to a key in cold
data saves nothing. Controlled menu variants should use the same lazy view with injected actions/dependencies rather
than importing the action builder back into the opener; this also keeps default hub dependencies untouched in tests.

## Preserve workspace controls when adopting shared fold motion

A workspace row has separate disclosure, selection and action controls. When merging shared sidebar fold timing, keep that structure and apply `foldMotion` to its disclosure chevron and `sidebarFold` to the matching `Collapse`. Choosing either side wholesale drops either workspace controls or the shared timing; child-workspace folds need the same motion contract.

The first screen also counts startup translations. Keep generic request-owner and uncertain-creation errors in the existing worktree catalog; load the advanced composer catalog with the composer. A pair of eager error labels should not make every advanced-field description part of the first screen.

## Split a sidebar summary from a lazy message index (#12038)

A compact index shared by the sidebar and every message can put the message menu's identity map and per-message subscriptions on the first screen even when its writes are lazy. Give the sidebar a small count/access store and let the lazy message controls own the full index. Do not remove read-only markers or duplicate request logic to save bytes. Measure the production bundle: merely moving translation keys or splitting type files may add bytes instead of reducing them.

## Archive refusals must roll back optimistic removal (#4277)

A connected delta hub keeps its pushed session rows during REST refresh. Refresh cannot restore a row the page
optimistically removed. Keep the pre-request session snapshot and restore it immediately on archive failure,
before refreshing. Preserve a newer pushed row if one arrived meanwhile. Exercise mounted rows and the real
store refresh with both delta and bounded list negotiation.

## Recovering from an expired page cursor must not shrink the list
The hub keeps a session list's frozen view for 5 minutes and at most 32 of them (`server/internal/sessionlist/index.go`).
Reaching the end of an Agents list open longer than that asked for the next page with an expired cursor, and both
clients recovered by starting over: the web emptied the list (`clearBaseline`) and the iPhone replaced its rows with the
first page. A list 300 rows deep became 50, the scroller clamped its offset, and the reader was thrown back near the top
every time they reached the bottom. Recover by reading a fresh view as deep as the reader has scrolled plus one page,
keeping the old rows on screen until it arrives (web `SessionList.reread`, #4431; iOS `SessionListModel.rebaseline`); any
recovery that publishes fewer rows than are on screen moves the reader.

The same applies to the open Tasks list after another client changes a task (#44279). The shared list refresh is a
signal to revalidate the current query, not its answer: its scope, filter and cursors can differ. A page's validator
only covers that page. Follow the fresh cursor chain to the loaded depth before replacing multiple pages together.

## Running an assistant's HTML card (2026-11-12, #4215)

- **WebKit runs no listener in a frame without `allow-scripts`, the parent's included**: a listener the page adds to a sandboxed `srcdoc` frame's document never fires in Safari ("Blocked script execution in 'about:srcdoc'"), while Chromium runs it. To hear what the user does in such a frame, the frame needs a script of its own: `sandbox="allow-scripts"` without `allow-same-origin` (an opaque origin), a CSP whose `script-src` is a per-frame nonce, and only that script in it. It must sit at the end of the body: from the head, `document.body` is still null.
- **QuickJS lets a script redefine a non-configurable data property of the global object** (`Object.defineProperty(globalThis, "x", { value: 1 })` succeeds where a browser throws), but not a non-configurable accessor. Lock a global with a getter.
- **CSP doesn't stop a `<meta http-equiv="refresh">` in a sandboxed `allow-scripts` frame**: the frame navigates itself (one request). Only never drawing a `meta` (or any HTML from the card) stops it. Chromium also opens a connection, without a request, for an `<iframe src>` its CSP refuses. A check of the frame by itself shows both (`web/e2e/html-runtime-security.mjs`, raw mode).
- **A sync bridge needs its "asking" slot taken synchronously**: a card that calls `persona.reply` 200 times in one turn gets all 200 through a check on React state set in the same tick. Take the slot in the call, not in the render.

## Connector context is not a conversation (#856)

A collected context string loses message boundaries, individual timestamps and
direction. Do not recover them by splitting on sender names or colons: descriptions
can contain both. Use `Threads` for structured pages and retain a literal fallback
for old items. Parse a textual card envelope only inside one source message, and
keep incomplete or unknown card shapes readable. Capability errors need their own
code; a 409 without `Threads` is different from a temporary failure or lost access.
A failed page refresh must not erase a loaded page or its pending reply draft.

## A conversation link is not an answer to a task decision (#5929)

Carry the task and its original decision round when offering Answer in chat. An ordinary chat message, an Agent
question's answer in the task's ledger, and a pending needs-user closeout are distinct: a decision record alone
does not settle that closeout. Reuse explicit task routing, show what the next message will answer, reject stale
rounds, and refresh the pending card only after delivery and recording. A parked review likewise takes precedence
over stopped/seen turn signals: seeing a turn cannot complete the task.

Keep completed session ownership separate from active task membership. Filling active `session.todo` with a closed
task would make older consumers treat history as current work. The optional `completed_todo` display reference keeps
the Web menu useful without changing active links, supervision, counts or quiet rules.
Put its completion marker before the variable-length title: end truncation can hide a suffix even when a DOM-text
test finds it. Regress the order in every translation and inspect the actual long-title menu.

## Measure a dialog after it has opened (#7189)

`Dialog` slides its panel up with `slide-up` (`translateY(12px) scale(.985)` to none). A browser check that measures it
right after `getByRole("dialog").waitFor()` reads the first frame: `getBoundingClientRect()` of a 44 px button gives 43.3
px, while `offsetHeight` and the computed height say 44. Reduced motion only shortens the animation to 1 ms; the first
frame is still drawn. Wait for the panel's animations before measuring:
`await dialog.evaluate(el => Promise.all(el.getAnimations({ subtree: true }).map(a => a.finished)))`
(`web/e2e/standing-authorizations.mjs`).

## A focus trap that lists only controls misses Chrome's focusable scrollers

Chrome lets the keyboard focus a scrolling element with no focusable child of its own (the shortcut help's list). A
modal's Tab trap that only knows the controls from `focusables()` sees the focus "outside" its list there and jumps back
to the first control, so the controls after the scroller are never reached by Tab. Decide from where the focus is in
the document instead: inside the modal but on no listed control, let the browser's order go on and wrap only past either
end (`trapTabIn` in `web/src/ui/overlay.ts`). Check a trap with Tab in a real browser, not only in jsdom, which has no such
focus stops.

## Uppercase label styles rewrite names

A heading styled as a label (`uppercase tracking-[0.06em]`) also capitalizes whatever is put in it. A menu header or a
palette section that holds a space, project or computer name then shows "weather" as "WEATHER", a name the user never
typed. Give those headings their text as written (`Menu`'s `headerAsWritten`, the palette's `sectionAsWritten`) and
keep the label style for label words.

## A reload another tab asks for waits for a calm page

A `storage` listener that reloads the page (a language picked in another tab) runs whatever the page holds: a half-typed
dialog or field is lost, and a page with a `beforeunload` guard pops a leave-page prompt from a background tab. Reuse
the calm test a new build waits for (`mayReload(pageCalm())` in `web/src/lib/new-version.ts`: no draft, no open dialog or
menu, the page hidden or left alone) and offer the reload in a toast meanwhile (`web/src/lib/language-sync.ts`). Its
words come from the catalog's rest, which `main.tsx`'s own imports do not wait for: wait for `i18nRest()` before `t()`.

## Testing Web Push in Playwright needs a real profile (2026-11-14, #7459)

- Chrome has no push messaging in an incognito-like context, and every `browser.newContext()` is one: `pushManager.subscribe` fails with "AbortError: Registration failed - permission denied" whatever permissions are granted, headless or not. `chromium.launchPersistentContext(<temp dir>)` gives a real profile, where headless Chrome subscribes at FCM and receives pushes; drop `--disable-background-networking` from Playwright's default switches (`ignoreDefaultArgs`), which push needs.
- A push can be handed to the service worker without a push service: DevTools' `ServiceWorker.deliverPushMessage` with the registration id from `ServiceWorker.workerRegistrationUpdated` (`web/e2e/web-push.mjs`).
- FCM now and then answers 410 for a subscription a fresh headless profile made moments before; subscribing again works. A live check retries once that way instead of failing.
- Vite's dev server registers no service worker (`lib/pwa.ts`): anything that depends on it is checked against the built app under `vite preview`, which keeps the dev server's `/api` proxy.

## An IntersectionObserver says nothing about a jump across its view (audit item 51)

An observer reports a target only when it crosses a threshold. A mark that goes from below a scroller's view to above it
in one frame (a long scroll, `scrollTop` set by script, a reveal) is "not intersecting" both times, so no entry comes and
code that tells "above" from "below" by `boundingClientRect.top < rootBounds.top` keeps the old answer. When only "above
the view" matters, open the view far below the scroller (`rootMargin: "0px 0px 1000000px 0px"`): a mark is then either
in it or above it, and every change between the two is reported (`watchPin` in `web/src/views/SidebarSection.tsx`, the
sidebar's pinned headings). Check such code with a jump, not only with a scroll a few pixels at a time.

## An uncertain send must keep the computer's reason, not a generic "not sure" (#8975)

`failureText` turned every `delivered: unknown` into "Not sure it arrived. Check the chat", under the failed bubble's
"Not sent:" prefix, and **Check** could only find the same unknown receipt. A message a Claude desktop session held for
approval (bypass permissions mode holds Persona's peer messages) read as "Not sent: not sure it arrived" forever, and the
owner retyped it on the computer. Keep the node's code on the entry and word the bubble from it (`entryReason`, also for
entries kept from before), draw an uncertain one as waiting (caution color, no "Not sent"), and make a Check that finds
nothing new say so. The node tells held from merely unconfirmed by the session's permission mode (`peer_held`).

- Keep delivery receipts on the synchronous send path when deferring optional failure UI. The kept-message renderer and its retry/delete actions can load together, while receipt validation and row reconciliation stay immediate. Put the deferred row under a local error boundary and show the existing user bubble while it loads; verify that a failed import leaves the composer and its draft mounted. Keep words used only by deferred dialogs in the full client catalog: the existing lazy-import wait loads it before rendering. The startup literal-key guard and normal app/public build must still pass without changing the budget or counter. Startup selectors are prefixes: rewind.editing also selects rewind.editing_hint, so do not list both.

### Flat work traces keep expansion separate from execution (#10247)

Changing a live action group's header must not change its identity: search and jump-to-step open those keys, and folded history may replace the first visible item. Close a superseded run inside an already inspected trace, preserve explicit reopen/jump choices, and keep the outer summary's live override separate so completion still collapses it. Count action kinds from the complete group, not the progressive rendering budget; otherwise headers change as idle batches mount. Edits no longer preview in the current run (#32362): every edit row starts folded, opens in place, and has its own button for the complete changes view.

A second button on a row that is itself a button (an edit row's Open in side panel, #32362) goes in the same grid cell as the row, over an empty slot the row keeps for it, not inside it (no button in a button) and not in a wrapper around the row. Give the second button a span of its own as the grid item: as a direct child it also matched `[data-action-row] > button`, which `querySelector` hides (it takes the first) but a strict Playwright locator refuses. The chevron column stays where every other row has it.

## Filter history after folding, and reconcile search snapshots (#10240)

A stopped parent can own a working child or a pending side request. Fold the complete sidebar rows before selecting non-running history, or the parent disappears from live work and its children become duplicate history rows. A frozen content-search result can also outlive Resume or deletion: use the current complete row for its identity and drop identities removed from a loaded snapshot. Compute day headings and counts after all filters, with local calendar fields rather than UTC date substrings.

## A terminal menu must own focus before taking typing keys (#10239)

An open Menu listens in the window's capture phase. Merely hiding pane controls from session rows does not make its
N, I and Backspace accelerators safe: a program or a field can regain focus while the menu is still open. The terminal
toolbar opts into Menu's focus scope, accepts keys only from its own trigger or menu levels, and explicitly focuses the
trigger when opening. Check a real xterm textarea and a non-editable element as well as ordinary search input. Raw
pane addresses also need to resolve a listed Agent before closing, or they would fall back to a shell confirmation
and lose the busy-Agent warning.

## Local font preferences (#10243)

A stylesheet's normal custom property loses to a theme's inline value. An explicit font preference needs precedence while keeping the inline default intact for reset and fallback. Do not replace the theme's token in place. Keep before-paint validation and runtime validation contract-tested, quote a custom family as one CSS string, and treat FontFaceSet checks as advisory: they cannot reliably establish whether every installed family exists.

Full UI retains a machine's xterm feed between surfaces. Reading font family only in `mount()` misses a newly opened surface that reuses that feed. Refresh its family on attachment, preserve font size, and guard asynchronous local CJK loading against a later family choice.

## Deep tree rows need space for their counts (#10477)

A shrinking file name cannot protect an end count when the row itself has unbounded indentation padding. Put the indentation and icon inside the name's shrinkable, clipped region; keep the count outside it with no wrapping. Bound deep indentation to a share of that region so the file name still has room for an ellipsis. Measure bounds against the containing panel, not the viewport, and keep the requested width separate from its temporary fitted width. Verify deep rows at minimum width in a real browser: jsdom cannot detect a clipped minus sign.

### A local preference moving to shared settings (#10241)

A read-then-write migration can overwrite a choice another browser just saved.
Use an insert-if-absent at the database's unique key, not a service mutex or an
unconditional PUT after a GET. Return the current value even when migration loses.
Keep the legacy key on read/write failure and guard delayed reads with a save and
credential generation. Filtering must consume the acknowledged shared value in
both complete and paged lists before grouping/counts; a quick filter must never
turn the display preference back on as a side effect.

## Live turn clock ownership stays on the live line (#12446)

A foreground dock timer flag in `ChatContext` invalidates every historical exchange when a turn starts or ends,
even through memoized rows. Carry it as a prop only on live transcript lines (including live children of an opened
background round). Compare message-action renders for starting and ending separately against different history
lengths, and retain the single-timer tests for Agent and Persona chats.

## Direct links and local selection both drive the split pane (#19908)

The address identifies the to-do to cold-read. In the wide To-dos workspace, a row or prerequisite click can select
another item immediately. Keep the local selection for those clicks, and synchronize it to a changed link before
paint. The existing row, prerequisite and subtask tests exercise this alongside the direct-link tests.

## Same-address history replacements need a route snapshot change (#12055)

`history.replaceState` can change a drill-down's origin while leaving its URL unchanged. Calling the router's listeners is
not enough when `useRoute` snapshots only `location.pathname + location.search`: React sees the same snapshot and keeps the
old sidebar highlight. Snapshot a router revision that advances on every actual navigation, including same-address replace,
and test the visible row as well as the cleared `handoff` state. A component that copied that origin into `useState` still
keeps the old way-back strip, so read the current entry when the revision changes. Keep an explicit sidebar reselection as
a replace, not a push, so it cannot add a duplicate history entry.

- A standalone Vite component screenshot fixture still needs the production language-catalog and page-token plugins, plus the text-scale PostCSS transform. Loading the raw locale metadata as a catalog fails before React renders. Initialize localization before importing the component and capture browser page errors so a missing table reports its initialization error instead of only a selector timeout.

## Two projections of one tree need one flat rule (#13454)

By repo builds a repository's rows two ways: from the hosts' workspace catalog, and from sessions alone where no host
lists the place. The session-only projection drew a lone main checkout flat (`showsWorktreeLevel`), but a catalog
workspace always kept its level, so a folder with a herdr workspace read `notes › notes › Agents` while the same folder
without one read `notes › Agents`; every Agent row under it then ended with `<repository> › <tree>`, a third copy of
the headings' names. Give both projections the same rule: a level that only repeats its heading's name is left out, and
the heading takes the row's marks and menu. A host that does not say which workspace is the main checkout (herdr has no
`is_main`) leaves it to the folder, the workspace at the repository's own folder, and that guess may only mark and
order the tree: actions keep reading what the host said. Guess only for a host that names no project: a desktop app's
project lists each of its folders as its own `project_path`, so the section's first folder wore the home mark (#14497).

## Keep a native select's label separate from its choices (#15518)

Use a label linked by ID, with the select beside it. When a label wraps the native select, browser label lookup can
include the option text in the label. Check the label in a real browser and attach any inherited-policy hint with
`aria-describedby` so it stays available without changing the control's name.

## Resolve Integrations support for the owning assistant (#17762)

The roster announces the projection per assistant. Wait for that credential's roster before selecting the catalog
reader. A failed projection read stays with its assistant and can be retried. A connector referenced by a detail
section is loaded for that owner even when the sidebar shows another assistant with an identically named connector.

The roster advertises capabilities for connected assistants. A missing projection flag on an offline assistant
requires checking that assistant again before choosing legacy reads. Authentication changes replace a projected
connector read for the same assistant. Its existing waiters follow the replacement read, so a pre-sign-in
response cannot set the connection status after the refresh.

Keep a successful projection for the same assistant during a transient 503. A 403 or 404 invalidates the snapshot and
its edit controls. Legacy catalog rows describe installed resources. Use the device's verified access and the
domain detail's permissions before offering edits (#22476).

Validate the URL's assistant claims together with the one supplied by the Settings action before probing any assistant.
Apply the remembered-page allowlist before writing a canonical route. The legacy Sources query key is also used by OAuth,
so verify that the saved source state describes a source even when an earlier navigation already rewrote its URL (#22476).

## A cached first screen is not evidence of an outcome (#16286)

The chat draws its cached page at once and reads the hub's newest page behind it (`useTranscript`, `firstRead`). The
cache can be older than the last turn's reply, so anything that judges an outcome from it is a guess. "No response
returned" with Retry was drawn from the cache. While a stalled hub held the read (#16214), each reload showed it again,
and Retry sent the question a second time although the reply was in the transcript. Draw verdicts and offer actions that
act on them only once the page holds the newest read, `firstRead` without an `error` (`chatLines` `stale`). A failed
read keeps its "Refresh failed" pill, which reloads and sends nothing. Test with a cache that lacks the reply and a held
read (`sync/fake-hub.ts` `hold`), not with a mocked transcript.

## Anchor comments to the reply before looking for its words (#18902)

A translated reply replaces the source DOM and can change all offsets. Give both renderings the same transcript item
identity, keep the selection's displayed version and quote, and resolve deferred rows through transcript navigation
before matching words. When the current rendering has no reliable match, highlight the reply itself.

## A pending next prompt does not own the previous reply (#19309)

Keep the busy segment aligned with the transcript's outgoing guard. A locally pending prompt belongs to the next
exchange, not the completed answer still at the end of the transcript. Hiding that answer's reply bar also hides
its translation and toggle, even though the translation hook retains its result. Regress the real ChatView from
idle through a pending send and the next streamed answer, including a translation requested before sending.
A stream and its end marker can both arrive before the new prompt's transcript echo. Render that preview after
its pending bubble, never in the previous persisted answer's slot, and retain it until the echo takes ownership.
Cover both the active stream and the end-marker / saved-item gap; a test that echoes the prompt before streaming
misses this ordering and can pass while the deployed page still replaces the previous translation.

## Async chat creation checks the conversation, not the URL (#19455)

A query, fragment or session-to-tab normalization can change the address while the same chat stays open.
After creating a continuation, compare the source conversation identity before navigating; preserve a deliberate
move elsewhere and offer an explicit Open new chat action so the created conversation stays reachable.
Assistant chats also render on `/tracks/<slug>/<sid>`: include that route in the identity check and test both
an unchanged track address and navigation away while creation is pending.

## A comment's selection can start outside its reply wrapper (#19560)

A DOM Range whose start or end is on a parent element can still select only one reply. Resolve the selected child at
each boundary and check that both belong to the same reply. When the words are streamed, retain the prompt's item ID
until the reply has its own. A draft with missing source metadata can search paginated and folded replies for its quote
and use the existing message outline when the passage cannot be matched in the displayed Markdown.

## Keep active rolling text in flex flow inside `<button>`

In Chromium, placing a child with `position: absolute` inside a shrink-to-fit (`w-fit`) `<button>` alongside `min-w-0 shrink` makes `border-box` width measurement subtract the button's horizontal padding and collapse the active label box down to ~18 px, prematurely ellipsizing short labels during blur-roll transitions. Keep the active label (`TurnStatusVerb` in `web/src/views/chat/TurnStatusCapsuleBody.tsx`) in normal flex flow so the button measures its natural width, and position only the transient outgoing ghost text (`verb.outgoing`) absolutely (`top-0 left-0 pointer-events-none`) with no inline `width` freeze.

- Generic permission cards must render and submit their declared fields, not just Allow/Deny (#21204). Mail-account
  settings require a secret even though they are not terminal password cards. Keep secrets local, disable Allow
  until required fields are present, and redact receipts. Missing fields are client validation failures, not 502.
- A non-resumable prepared card whose caller has stopped must retire before validating an obsolete answer (#21204),
  so a queued Allow receives Gone and the UI removes it. Keep resumable reconnect grace and clarified operations.

## Reconcile queue ownership when dispatch metadata arrives (#20181)

A queue push can arrive before a local send learns the queue that preceded its POST. Revisit unmatched server rows
when the local candidates change, even if the queue snapshot is unchanged. Compare occurrence counts with the queue
at dispatch so an older equal message never settles a new send. Transcript reconciliation must also inspect every
loaded user segment: background supervision can push a real message beyond an arbitrary tail window before React
observes its echo. Preserve exact `client_msg_id` matches and one-copy-per-send matching for untagged transcripts.

Optimistic reconciliation does not reconcile two transcript records for the same send. When an accepted input is
replayed under a different record ID, render its latest `client_msg_id`-owned record once, keeping its full set of
blocks and the earlier work. Keep the transport items unchanged for history coverage. Never deduplicate historical
inputs by their visible text: two deliberate sends can contain the same quote and comment. A browser sample that
only observes a pending bubble becoming one history row does not exercise transcript-to-transcript replay; record
both transcript IDs and their client message IDs before attributing a reported duplicate to that path.

### Quote headings are not send identities

A comment starts with a shared heading and selected passage. Matching only the first twelve normalized characters
can bind a later comment to an older unmatched send, leaving the actual send as a second optimistic bubble. Compare
every available normalized character while preserving prefix compatibility for clipped records and pages. Exercise
the node receipt binding as well as the Web projection: client-side reconciliation correctly rejects an authoritative
tag naming a different send, so removing that identity check would hide independent messages.

## Targeted quota checks must not fan out to other collectors (#19387)

After a native launcher query has collected its windows, read back the hub's stored windows with GET. Do not follow it
with the all-account Refresh action: another provider's collector can time out and keep the target's successful query
waiting. Propagate readback failures to the check button instead of swallowing them and reporting success. Preserve the
shared reading sequence and credential fence so stale polls or another sign-in cannot overwrite the new result. Regress
both a successful native check followed by changed readings and a successful check followed by a failed readback.

A browser's `no-store` does not invalidate the manager's merged usage cache (#33701). When an explicit check
publishes a new snapshot, invalidate the merge even if another machine is still answering the collector round.
Test both completion orders and distinguish a successful request from a current reading for each sign-in.

## New Agent directory labels are not launch paths (#21085)

Inbox forwards context without a directory preset. New Agent restores the computer's last folder from browser storage;
nonempty text there is not proof of an absolute path. Gate both the Start button and keyboard admission, and send the
resolved directory through normal starts, worktree preparation and comparisons. A tilde expansion belongs to the matching
computer, manager, credential and directory request. Keep discovery failures and blocked-start recovery visible even when
Advanced options is collapsed.


## Cached discovery and acknowledged mutations (#21085)

A quick snapshot read is not a refresh-after-write barrier. Keep ordinary polling fast, but explicitly request bounded
fresh discovery after a workspace mutation or a user's refresh. An already-running poll can have captured the host
before the mutation: finish it, then read again within the same deadline. Mark timeout fallback stale, and never
mutate a shared flight's response map to annotate one caller.

## Assistant background rounds need their own composer presentation (#21177)

Runtime background flags describe commands, workflows and subagents after a foreground turn ends. An Assistant
supervision round is itself a model turn, so those flags can remain absent while the transcript correctly folds it
as background activity. Reuse its supervision source and `backgroundSource` for the latest input-bearing segment
when presenting Send/Stop, including streamed background output. A new owner input must restore foreground controls. Test both empty and
typed drafts, sending, and the transition back to an interruptible owner turn. Include generic session routes:
the session's Assistant identity is authoritative even when the page does not pass the `assistant` prop.


## A sent record's row number belongs to one assistant (#22476)

Bind the ledger, pagination, recall and chat rules to the same assistant as the page title. A linked Settings page
can name another assistant while the sidebar still shows the current one. Key the dialog and scoped requests by
the visit as well as the assistant. After a switch away and back, an earlier write can finish and otherwise cancel
the new visit's reads for the same resource.

## Measure a fading-in block by layout, not by its box on screen (#23000)

The open pinned card (`views/chat/PinnedCard.tsx`, removed in #25535 when the summary moved into the capsule row) ended its height at the bottom of one of its blocks, so no row is cut in
half. Measured with `getBoundingClientRect`, the blocks read about 5 px off while the sections' 280 ms fade-up transform
ran, and the card stopped through the wrong row. Sum `offsetTop` up the `offsetParent` chain to the scroller (make it
`relative`) instead: layout alone, which neither a transform nor the scroller's own scrolling moves. Colored words on
the card's gray are another trap: the named `--hue-*` colors are for marks (3:1) and read at about 3:1 as text there, so
the card mixes them 70% toward `--ink` (`pinnedInk`, 4.5:1 or more in every theme, a test holds it).

Mandatory scroll snapping (`scroll-snap-type: y mandatory`) on the same card moved its first page by about 12 px as it
opened: the browser re-snaps whenever layout changes, and the sections were still fading up, so it settled on a moved
target and the card's lower edge then cut the next row. Turn snapping on only once a hand scrolls the card (wheel,
touch, pointer, key), and leave its opening position alone. An open card that pushes the conversation down must also
leave the conversation room for its newest turn: at phone width 60vh of card left 83 px of conversation, less than one
turn, and its first line sat cut under the card. A fade at the conversation's top edge only dims what crosses it, and at
a card's contrast a half bell icon still reads as cut: once the conversation rests, mask it out down to the bottom of
the lowest box crossing the edge (its text's line boxes from `Range.getClientRects`, elements with a ground, a border
or a picture), so the mask's hard edge falls in the gap under it; keep the fade only while it scrolls.

## Keep the selected history version through a page change (#24098)

A transcript page can drop both the version group and its anchor while a historical version is loading. Keep the
selected group and the visible prefix at the time of the click. Commit the new snapshot when it arrives, and suppress
live reply previews from the moment history opens. Version counts come from hub metadata even when the active
message is outside the loaded page.

## A Playwright click on a touch page turns it into a mouse page (#24422)

`locator.click()` in a context with `hasTouch` still sends mouse pointer events (`pointerType: "mouse"`). The page takes
the first one as a mouse plugged in (`lib/viewport.ts` `useFinePointer`, its one-time mouse promotion) and switches to
its fine-pointer layout halfway through the test: on the Terminal page the bar under the terminal moved into the header,
the key bar stopped being the way to saved commands, and a tap on the open tab no longer opened its menu, so the phone
run tested the desktop. A touch run uses `locator.tap()` for every press, and a long press goes through CDP
(`Input.dispatchTouchEvent` `touchStart`, wait for the menu, `touchEnd`), since Playwright has no touch hold
(`web/e2e/shell-tabs.mjs`). A failed hub request whose code is `internal` is shown with the hub's generic words, not the
node's, so an e2e check on a refusal matches the action's prefix ("Couldn't rename"), not the node's text. A touch
target checked right after its popover opens is measured by layout (`offsetHeight`), as a fading-in block is (#23000): its
box on screen (`getBoundingClientRect`) still has the `pop-in` animation's 0.96 scale, which Playwright's
`reducedMotion: "reduce"` does not stop for an inline animation, so a 44 px row read 42.24 px.

## The build's typecheck reads the tests; `tsc -p .` does not (2026-12-08, #26233)

`npm run build` starts with `node scripts/typecheck.mjs`, which also checks the `tsconfig.tests-*.json` projects. A bare
`npx tsc --noEmit -p .` checks no test file. #25950 passed the bare run and broke `main`'s build with two TS2345s in a
test: the fixture gave a due bucket's `todo_ids` as plain strings, and `TodoBoardDueGroup.todo_ids` is `TodoID[]`, a
branded type (`lib/ids-wire.ts`). After editing any `*.test.ts(x)`, run `npm run typecheck`; build wire ids in fixtures
with their constructors (`todoID("a")`) and type the fixture as the wire type, so the compiler checks it where it is
written.

## A signed URL on screen may only move forward; one failed face load is not final (#29512)

`useSignedURL` used to return the shared cache's URL while it was fresh and otherwise the first URL the hook had signed.
A picture that stays on screen for minutes (the assistant's face in the sidebar and on the main conversation's row)
showed the newer URL another copy of the same file had just signed, and on a later render went back to its own first
one, expired by then. Signed answers are `private, no-store`, so the browser fetched it again, the hub answered 401,
and the face fell back to the dumpling until the page reloaded. A hook that hands out signed URLs keeps the newest one
it has shown, and a component that falls back on a load error signs the file again (`signURL(url, { fresh: true })`)
and tries once more first. The mock signs like the hub with `MOCK_URL_SIGN=1` (and `MOCK_URL_SIGN_TTL=<seconds>` for
short lives in a shot run); without it, the web takes the blob path and never meets this.

## An `<img>` without its own failure path keeps the browser's broken icon (#39379)

A chat picture drawn by a bare `SignedImg` (a message's own images, a work step's thumbnail) had no `onError`: one failed
load left Chromium's broken-image icon in a 200 px square (an `<img alt="">` sized by CSS draws the icon once its `src`
failed, and nothing while it has none). Opening it full screen worked, because the viewer asks for the original with a
new signature. `AttachedPhotos` did fall back, but counted failures for the life of the component, so a passing failure
of both its sources was final, and a failed `POST /auth/url-sign` left every one of them an empty box with no error
event at all. Every chat picture from the hub goes through `views/chat/ChatPicture.tsx`: its sources in order, a
failed one signed afresh once, a failed sign counted as a failed load, a probe for the status, rounds with growing
delays for passing failures, its own placeholder only for a picture that is gone. Image loads do not pass through
`lib/api.ts`, so they leave no breadcrumb of their own; the component records them itself. Reproduce such a failure in
real Chromium (`web/e2e/ui/chat-picture-retry.spec.ts`): jsdom draws no broken icon. A `SignedImg` whose caller has a
failure path of its own (a file card, a glyph, a tile whose click retries) passes `errorOnSignFailure`, so a failed sign
fires the `<img>`'s `error` event and that path runs (#39424). It is opt-in: an `onError` that tries the same URL again at
once would sign in a loop.

## Scan what the card shows, not the addresses the app made (#31897)

The share studio clones the staged card and its redaction removes any attribute whose text matches a detector. The
face's `src` always matched: a signed server URL carries its own `sig`, and the in-memory `blob:` URL that replaced it
(#31681) holds the page's own origin, an IP when the page was opened by one. Chromium draws a cloned `<img>` whose `src`
was removed as a broken image (an `<img alt="">` that never had one draws nothing), and the PNG copies the preview. A
scan that guards shared text leaves out the parts of an attribute the app produced itself (`scannedText` in
`lib/share-redact.ts`). Reproduce such a case against the mock at `127.0.0.1` and at `localhost`, because a `blob:` URL's
text depends on the origin.

## A verdict on the session row reaches only the latest turn (#27007)

The hub classifies a failed turn on the session row (`turn_error_kind`, `turn_error_resets_at`), and the chat draws that
verdict on its last error line only. An earlier turn has just its transcript item. Since #26970 an Antigravity quota
refusal is such an item (`API Error: Individual quota reached. … Resets in 91h5m36s.`): the latest turn read "Usage limit
· resets …" while the one before it read the generic "Model request failed". When the hub reads a meaning from an
error's text, the client reads the item's text with the same rule (`assistantwire.AgyQuotaText` and `agyQuotaLimit` in
`web/src/lib/api-errors.ts`), and a relative reset counts from the item's own time, not from now.

## Words someone typed are not Markdown; a stylesheet two pages share is one namespace (#27787)

The public share page rendered the owner's messages through its Markdown renderer, and the Share dialog did the same in
its snippets: `find … -not -path '*/.*'` lost both stars to emphasis, and `1) … 2) …` became a list that swallowed the
next line, while the chat bubble showed them as typed. The answered-card receipt ran `plainMarkdown()` over a Bash
approval's ask, which is the command itself. Render the owner's own messages as plain text (`white-space: pre-wrap`)
wherever they are shown, and take a card's one-line ask from `interactionAskLine` (lib/inbox.ts): a tool approval's or a
terminal prompt's text stays verbatim, only a question's or a plan's Markdown is stripped. A snippet the hub prepares for
Markdown must keep its line breaks (devices `shareRecentSnippet`): run onto one line, a table is just pipes.

The public viewer imports `src/ui/share-tokens.css`, so the dialog's `.share-footer` / `.share-footer-note` rules laid out
the viewer's own footer (a stray dot pushed to the far end). Give an isolated page's elements class names the shared
stylesheet does not use (`public-share/render.test.ts` checks the footer's against it).

## A selection that sets no text color shows the highlight's under it; shipped faces load after `fonts.ready` (#28581)

`::selection` paints above every CSS custom highlight, and a highlight layer without `color` takes the text color of the
layer below it. The global `::selection` sets only a background, so the open comment draft, painted with the flash's
`--accent-ink` fill and `--page` words, came out as white words on the selection's pale `--accent-tint` while the bar was
open (dark on dark in the dark theme). WebKit draws the selection fill translucently instead, which gives a muddy
mid-tone. A highlight that can lie under the live selection must read under the selection's fill too: the draft now
matches the selection that picked it (`::highlight(persona-comment-draft)`, and the quote's own colors in quotes), and a
jump clears a selection lying on the words it flashes (`clearSelectionOver` in `lib/comment-highlights.ts`).
`ui/theme-contrast.test.ts` paints every state alone and under the selection with this layer rule.

`--accent-tint` is the accent mixed over the white `--surface`, so on the gray `--page` of a light tone it can be as
light as the page itself (1.03:1 for coral on graphite): a fill meant to mark words there is mixed over `--page`
(`--comment-pending`). A darker fill eats the margin of every text color tuned to just 4.5:1 on the page (links,
status colors), so it also sets the text color, and the dark mix is at its edge (`--ink` at 4.79:1).

A Playwright spec that measures words before dragging across them must wait for the shipped faces
(`ui/font-startup.ts` imports `font-assets/faces.css` after the first paint). `document.fonts.ready` resolves before
those faces are registered, Inter then widens the words by a few pixels, and the drag ends a letter short; on a busy
machine this failed 2 of 12 runs on `main`. Wait until an `Inter` face in `document.fonts` reports `loaded`.

## Module links resolve against the assistant's catalog (#28451)

Settings search can name a built-in module before its detail has loaded. Resolve that module ID against the target
assistant's capability catalog before making the detail request. A registered provider may have a different ID from
the module. An older assistant's integration projection omits standalone modules, so tests should exercise both the
catalog entry and the older module switch receipt for the same assistant. Review notifications still open the saved
review on `/reviews/<id>` when the weekly review module is off.

## A smaller lazy chunk does not make a cold deep link faster (2026-12-12, #29794)

Splitting Settings into a page per chunk cut its shell from ~560 KB to ~50 KB and made opening Settings from a loaded
app about three times faster, yet a cold `/settings` under 4x CPU throttling drew 0.3-0.5 s later. During a cold start
the main thread is busy from first paint until the sidebar settles, and the browser runs a loaded module only when it
gets a turn: the smaller shell arrived earlier but ran later, after the sidebar's renders instead of before them.
Two things helped the warm path and are worth keeping in mind: React holds a suspended `React.lazy` retry back until
300 ms after its fallback showed, which a chunk that arrives quickly then waits out (`lazyPage` draws on arrival); and
a chunk asked for by another lazy chunk's code starts only once that code has run, so start the page a route shows
from the shell's own module. Measure a split under CPU throttling, cold and warm; the two can move in opposite
directions.

## Tailwind scans `web/public` unless told not to (2026-12-12, #29794)

Tailwind v4 writes a rule for every class-like word in the files it scans, and `web/public/` is under the project. A
vendored `tailwindcss.min.js` there names every utility, which added about 290 unused rules to every page's blocking
CSS. `styles.css` excludes `../public` with `@source not`; anything vendored into the web tree belongs there or under
an excluded path.

## State a reply keeps in the browser survives the tests that draw it (#29428)

Remembering a reply's translation by its item id (`lib/reply-translation-memory.ts`) made the paged-answer translation
tests restore and request a translation the previous test left showing: they draw the same `m/s/paged-reply#0`, and
jsdom's localStorage lasts for the whole file. Tests that start from an untouched reply clear the storage in
`beforeEach`. To test a reload, load the page's modules afresh (`vi.resetModules()` and dynamic imports of i18n, api,
the contexts and the component) and keep localStorage: React and the other packages are not reloaded, so the fresh
components still render with the test's `createRoot` and `act`. Check that such a test fails with the old code before
trusting it: the "behaves as before" cases (another language, Show original) pass either way.

A reloaded page fetches its lazy chunks again, so on a busy machine a fixed number of `act` rounds is not enough: wait
for the state you expect. Do not wait with `vi.waitFor` around an `act()` call: on timeout it gives up while that
`act()` is still running, and the next test renders inside it and fails for no reason of its own. Loop instead,
finishing each round before checking (`until` in `views/chat/Answer.translation-memory.test.tsx`).

## A short linear fade over a picture shows where it starts; a tinted band behind media reads as a bar (2026-12-11, #29853)

The voice call's avatar frame sat on a full-width band one step darker than the page (`bg-canvas/60`), with a rule
under it and a page-coloured fade below that: three edges in a row, which read as a grey bar under the video. A first
fix that laid a `from-transparent to-page` overlay over the picture's bottom fifth drew a new line where the gradient
began: a linear ramp over a short distance has a visible start (a Mach band), worst over a flat backdrop. What looks
finished is the media on the page itself, and a mask with eased stops over a longer run (`.avatar-tile-fade`: opaque
to 60%, then 86/58/26/7% to clear), which also meets any background instead of assuming the page colour. Look at it
over a flat colour in both themes before deciding a fade is invisible.

## Off-main-thread Markdown: keep the worker lazy and the first-screen chunk graph stable (2026-12-16)

Moving Markdown compilation and lowlight highlighting into a Web Worker (`ui/markdown.worker.ts`, spawned by
`ui/markdown-worker.ts` with `new Worker(new URL(...), { type: "module" })`) left first-screen bytes unchanged, but an
earlier draft raised the first-screen count by tens of bytes without touching a first-screen source file. Rolldown had
renamed or reordered the shared `ReplyBlocks` + `lib/agent-embed` chunk after reordering `Markdown.tsx`'s imports, which
changed the chunk names in the preload map measured by `src/startup-preload.ts` (`firstScreenBytes`). Name shared
lazy chunks explicitly in the `src/chunk-groups.ts` plan (`named`), keep their imports in a stable order, and compare
the exact printed first-screen line, not just "the build passed". Keep the
worker protocol plain structured-clone data (a compact HAST render IR, token IR, tiny control messages): functions such
as page override rehype plugins stay on the main thread and run on the returned tree. Tests without `Worker` take the
synchronous same-pipeline fallback; test the worker protocol with a fake `Worker` and the service directly
(`createMarkdownWorkerService`), never by moving Mermaid into the worker — it needs layout in its isolated iframe.

## A saved chat page must accept items it does not know

The browser's copies of a chat (IndexedDB, and `localStorage` for the main chat) were checked item by item against a closed
list of kinds, and one unknown item refused the whole page without a word. `turn_duration`, which ends every finished turn,
was not on the list, so the copy stayed at the moment before a turn ended, and each reload opened on it. Check the types of
the fields the chat reads, and leave kinds and optional fields open: the live chat already draws such items. A page the
conversation has long moved past (`feedCacheOutdated`) also waits for the newest one, up to 5 seconds, instead of being
painted first. Whenever it is shown, offline too, it says when it is from, until the newest page is read or a catch-up's last
frame (no `more_after`, no `batch_more`, no hole) has joined on. An update of the last item is a frame too and says nothing
about what follows it, so the time also stays while missing items are owed or a read is on its way. Clear the time when the
newest page comes in instead of hiding it: a later rewrite would show it again. A page held back still gets the older
history from IndexedDB, or a reader without the hub has nothing to scroll through.

## Desktop Hub changes must replace the session and contain menu rejections (#42370)

- A different Hub base path on the same origin still needs its own persistent Electron partition. Reuse the window
  replacement lifecycle, and stop route recovery before switching so an old probe cannot restore a retired owner.
- Keep the legacy Setup persistence statement intact when extending its state: source-level regression tests pin its
  `hub`, `hubRoute` and pin-spread order. Add the per-Hub map after those fields rather than weakening the assertions.
- A menu invokes `onSelect` without awaiting it. Catch switch failures at that boundary, while leaving `goToHub`
  rejecting for the server lists that already show errors and release their busy state.
- A collapsible settings group puts its disclosure button before the action row. Desktop smoke drivers must expand
  the group and click its `data-row` action; selecting the first button only opens the group and never calls the bridge.
- Give each synthetic desktop run an empty Persona home as well as a fresh Electron profile. An installed local
  Link service must not control the absent-Link assertion or be probed by the smoke driver.

## The layout workbench: notices take no space, single edits undo through the adoption (#42754)

- A notice in the document flow above a canvas moves it, and in fullscreen its `ResizeObserver` turns the lost height into
  another zoom. Workbench notices live in one fixed place in the toolbar row (`WorkbenchNotices.tsx`). Add new ones there.
  `useStageScale` ignores a height change that comes without a window resize.
- The first edit of a recommended control also adopts it. Clearing the edited setting leaves the control adopted, so only
  `undo_grouped_adoption` at the revision that edit returned restores it. Once another write voids that marker, say so.
- A protected undo marker does not say whether one edit or a bulk adoption made it, and native clients show both. The
  page hides only the markers its own single edits made, which the call site declares with `singleEdit`. The layout can
  be reread before the PATCH answers, so a new marker is not judged while a single edit is in flight.
- Never disable every control for the length of a save. `usePlacementSaveQueue` sends edits one at a time, moves each
  adoption to the revision the previous save returned, and marks only the control being saved.
- An undo's "before" is the layout the edit was made on: with every edit already sent, even if it is not reread yet, and
  without the edit's own preview. Public edits take it from `editBase`, never from `displaySnapshot`, which also shows an
  indent still being adjusted. Private edits have no preview, so theirs comes from the save queue (`unread`).

## Layout templates: whose defaults, and what an untouched area draws (#44011)

- The released defaults in `ui-placements-released.gen.ts` are the Standard template. An older hub releases others and says
  so in `resolved`. Read its answer before this build's constants, also in the layout workbench and while an edit is still
  unanswered, when `resolved` is dropped and `released` stands in for it.
- A projector that returns fixed values while nobody has accepted anything (`if (!resolved.live) return fallback`) must draw
  what the hub declares. Otherwise the first change in that area, or a template that changes one entry, moves its neighbours
  too. `ui-placements-untouched.test.ts` compares both answers for every area the templates touch.
- A setting kept in this browser only counts while the layout is read-only. Do not let its default mask what the hub shows.
- While Web shows a built-in template, nothing counts as the person's change. A custom arrangement counts from Standard.
- Recommendation updates (`/plan`) are off while Web is edited on a hub with templates: they would offer to hide entries the
  templates keep, or to turn Compact back into Standard. Native layouts and older hubs still get them.
- The settings page keeps a `transform`, so a `position: fixed` dialog rendered inside it is centred on the whole page, off
  screen, although every DOM assertion passes. Mount it through the portal host in `InterfaceLayoutPage.tsx` and look at it.
- Tests of a feature that starts hidden place it themselves with `web/src/test/placed-entries.ts`, so a later change of the
  defaults does not break them.

## Keeping list state during a hub restart (#45541)

A session delta can return 409 when its revision belongs to the previous index epoch. A task read can also return
409 while the manager reconnects. Status logs alone cannot identify the response code. Drop stale cursors, retain
the rows and retry with bounded backoff. Keep first reads pending until success or a recoverable failure.

An early successful probe can precede the real page by many seconds. Check the same shell and all three reads
over a stable interval before reloading. Load recovery with the reader so an expired asset cannot disable it.
Measure visible conversation content and list rows separately from the sidebar.

- Readiness probes go through `api()`. The hub takes the bearer token, not a cookie, so a bare `fetch` was answered 401
  on every tick and the reload never came. Every mocked test passed, because no mock looked at the header.
- 503 `assistant_offline` is not the 409 of a restart. It means the manager is not connected, so show the error and close
  creation at once. Keep the held rows and the bounded retry, since a restart can pass through it for a moment.
- 409 `tasks_contracts_unavailable` has two meanings. A restart gives it for seconds; an older manager, or one with the
  setting off, gives it for good. Only time tells them apart, so the readiness gate accepts it after five steady minutes
  with every other read answering, and starts the wait again when the answer changes.
- When a bounded retry ends in an alert, clear the alert on every later success, not only on a manual refresh.

## A control that changes files counts as a new one (#50239)

`changed_ratchets.py --ui-only` compares controls by file, handler and the text of the condition around them. Moving the
sidebar's Bots section to a lazy file to save first-screen bytes was reported as a dozen new controls, though nothing on
screen had changed. Leave the controls in the registered file and load what they draw on demand instead: the row's
content (`views/agents/paged-list.ts` `BotRow`), hooks only a lazy list needs, and functions only lazy pages call. More
lines of an existing kind are data, not controls: `PagedSessionList`'s `expand` draws a bot's questions with the list's
own row. A dialog's body belongs in `web/src/pages/`.

## A page can leave by itself when its session folds (#50239)

A bot's former Home Chat stayed open for two seconds against a real hub, then the page went to the new Home Chat and the
draft was out of sight. The mock in the tests had no `folded_under`, so all of them passed. Two rules met: `App.tsx`
`pageTarget` sends a folded session's address to the row it folds under, and a paged list (`roots=1`) reports a row that
starts to fold as removed, which also dropped the open chat's details. While two lists disagreed, each of the two chats
was folded under the other and the redirects looped until React gave up (error 185). When a session may keep its own page,
test it with the fold fields the hub sends, both orders of the two updates included.

## Two sources for "closed", one of them late (#50239)

A bot's `waiting[].closed` said that a question's chat was closed, and an answer to it went to the bot's Home Chat. After
one message in that chat Orca had it open again and the next answer stayed there, but the flag did not change back (26 s
watched on Orca 1.4.327). The chat's own session row changed within about a second. Before a page promises where
something goes, change the state under it on a real server and see which source follows. Go by the row of the thing
itself, the one that is sent on every change, and say nothing without it. A copy on a parent's row or on a card is sent
again only when that changes: later the hub's flag was put right within a second, and a card still kept the chat's old name.

Agreement was not enough. A message sent from the page itself opened the chat at once, while the row went on saying closed
for a second, longer when its reads were held back: the card promised the Home Chat and the answer stayed. An action of
the page's own that can change a state takes back what was said about it when it starts, not when the news arrives. To say
it again, ask the program that owns the state (`GET …/chats` reads Orca), not an index that follows it, and count only what
was asked after the action ended.

`position: sticky; bottom: 0` stops at the scroll container's padding in Chromium, so rows show below the stuck part. In
the dialog body give it the padding back as a negative `bottom` (`BotDialog.tsx`).

## A rule for one form has to reach every form that starts the same thing (#50538)

New Agent has two forms, the work-session dialog (`views/NewAgent.tsx`) and the page at `/agents/new`
(`pages/staged-new-agent/`), with one `firstStartBlocker`. A new blocker was an optional input, so the page compiled
without it and went on starting Agents in a bot's own folder. Search for every caller of a shared check when you add an
input to it, and test each form.

In the same way a made-up row inside a real list has to lose every action of the real row: hiding its buttons left the
right click. And the store puts a card that comes again behind the others: where cards are answered, one that asks the
same has to be drawn where it was, or the one under the reader's hand is swapped for another. The same rule in the store
weighed about 100 B on the first screen, in the card stack nothing. Two builds of equal code can differ by as much, as
brotli splits its blocks elsewhere: compare more than one build before you trim for bytes.

## One static use keeps a whole card on the first screen (#50577)

Every hand-off card in the chat loaded on demand except one rare line that used the same component directly, so 16 KB of
source and its words came with each cold start. Words do not follow their code: their entries move to
`early-namespaces.json` by hand, and the build's log names those the first screen no longer reads (#50622). When the
first screen is over its budget, look for such an edge before
you split small helpers: moving a few hundred bytes of code measured anywhere from -50 to +100 B, as brotli cuts its
blocks elsewhere, and words weigh most in Japanese. The UI governance counts a control that moves to a lazy file as new,
so the frame with the button stayed where it was and what it says moved.

Look for words too (#50952): the text of a model error's fix and of a `/loop` draft came with every cold start, because
their namespaces were listed whole. The functions that read them moved to files of their own, and the words went along.
What waits for such a chunk must not offer the wrong thing meanwhile: the error card holds its Retry back until
it knows the fix. A further divider of 2.4 KB freed 39 B, as its lazy frame costs as much, so it stayed.

Catalog entries match prefixes. The first screen's `lib-inbox.undo` entry also covers `lib-inbox.undone_failed`,
which a single-item action can read before the full catalog arrives (#51337). Check both directions of the
action with the rest of the catalog held back, then release it and check the bulk action.

## A missing field can be an answer, not a gap (#50607)

Cards had a chain of stand-ins for an empty or generic title: direction, session row, to-do, folder. For a bot's card the
hub leaves the title out on purpose, and each stand-in put it back. Before you fill in what the hub left out, ask whether
it may have meant that, and give a surface one function for the name rather than `a || b || c` of its own: the sidebar,
the system notification, Main chat's tray and the answered history each had one, and a fix of the chain alone would have
missed them. Test it with a page that does know the name, and with the field going away while the card waits.

## A rule the first screen must know can keep its answer there and its reasoning elsewhere (#51013)

A blocked bot has to be known from the first frame, or its cached chat shows for a moment after a reload. The code that
works it out cost 630 B of the first screen, most of the room left. Only the kept answer and a short queue stayed there
(`lib/bot-shut.ts`, 260 B with the calls). The rest loads after the first render and reads what the queue held, in order.

## What answers a refusal must not bring back what was refused (#51599)

A refused chat had the waiting cards read, with the one function there was for that, which also reads the list of chats. The list
had the chat, so it opened, asked again and was refused again: 300 requests a second, without an end. There was a count against
that, but each list set it back. The test of it had a hub whose list lacks the chat, so it passed. Give such a test a hub that
answers everything else as a real one does, and count the requests in the built app as well.

A review then asked for random orders (#51690). The order it was worried about was right already, but within 150 seeds the model had one
that nobody had thought of: a wait of "three changes at most" ran out while the hub had not answered at all. Count answers for
such a limit, not events that happen to pass by. A failed read is no answer either: one function returned `undefined` for "none"
and for "no idea", so three errors counted as three times none. Return the two apart. Let the made-up hub contradict itself, be
late, have nothing and lose answers in every way a read can fail, run some thousand seeds once, and check that the model fails
when each rule is taken out (`bot-blocked.refused.model.test.ts`).

## Ask the list a row is drawn from, and let the newest read win (#50839)

The hover card looked its row up in the whole list of Bots. By account each section reads by itself, so the whole list can
have the row older or not at all, and the card went back to words the row had already dropped. A lookup by id across lists
needs the list as well. The test had one list, where both are the same: give the two different answers.

One dialog guarded its own reads against a late answer, and a title kept on the side was written by every read, also those of
another view. What more than one reader writes has to check the order itself, by when each read was asked.
