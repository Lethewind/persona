# Lessons: transcript parsing, synchronization, and pagination

Pitfalls, unusual behavior, and the trade-offs made at the time (originally in "Lessons" in `CLAUDE.md`; see the index in `docs/lessons/README.md`). Add new lessons to the relevant section, or start a section if none fits.

## Anchor trailers belong to the wire body (#15410)

An inline reference's trailer ends one text item. A forward can join another item after it, and a paged transcript
can cut it partway. Hide the trailer line in both cases. Global chat search also has to strip trailers from rows
already in its index, before cutting snippets. Preserve the complete wire body for edit and replay.

## Inline HTML is not one Markdown node (#9420)

An inline script or style can have its tags in separate raw HTML nodes and its body in ordinary text, emphasis or code-span nodes. Track the hidden element across nodes when building searchable prose, but keep literal code examples and ordinary preview formatting. Render separate source fields independently so an unclosed tag in one cannot hide text from another; test the real search index, not only the text helper.

## Visible supervision replies do not exempt tool execution from folding (#2705)

A promoted supervision round must expose its input and final reply, not pull visibility tools out of the work
summary. `task_review` and `supervision_finish` were extracted by tool name even on failure: a trace with two ordinary
calls, compaction, a review and a failed finish displayed a two-tool summary plus two uncollapsible rows. Compaction
was already inside the same turn; the display extraction, not the turn boundary or failure icon, caused the leak.
Keep every call and compaction step in one summary, including subagent and workflow calls. Manual expansion is the
only path that exposes those rows, during execution, after completion and after serialized-history reload.
A compaction after the latest assistant text is not necessarily idle: that text can be narration, with later calls
still running or already failed. Keep the divider in the work summary unless the turn is stopped and nothing but
compaction notices follows its answer.
The generic screenshot mock folds tool calls without production's `fold.supervision_user` evidence. An accepted
review hidden in such a fold falsely makes the entire synthetic round quiet. Emit the same retained evidence as
production when testing this case; do not disable folding or force-open the UI to make the screenshot pass.

Keep a successful silent finish's call and receipt in the paged transcript (#10418). The clients need both even
when a partial merge replaces an adjacent work fold. Either one alone does not establish that the round finished
silent. They still appear inside the ordinary work summary when the reader opens the round.

## An exchange ends where its turn ends: a wake starts the next one (#9140; replaces #2796's rule)

The chat grouped everything between two of the user's messages into one exchange and showed its last words as the
answer. A turn is not that: a background command's notification (`wake`) starts a turn with no message. With the
woken work kept in the exchange before it, each woken turn's last words took the answer's place, so a complete
answer to a newer question was folded into "work" as soon as an older background command reported back (four final
texts between two messages, one shown). The wire already says where the turn ended (`Item.wake`: delivered while the
agent was idle); every client now closes the exchange there and opens one for the woken work, which draws the notice
where a message would be and has an ordinary summary of its own, never a wake chip or drawer.
When grouping is ported or changed, check all of them together: the web's `buildBlocks`, iOS `ChatBlock.build`,
Android `buildBlocks`, the Rust core's `turns::project`, the per-reply usage split (`chatUsage` on iOS and Android),
and the two shared fixtures that pin it (`spec/fixtures/lines/wakes.json`, `spec/fixtures/sync/wake.json`). Cover the
interval between the wake and its first step (the live work row must exist and keep its id) as well as the finished turn.


Persona's `conversation_send` relay is model input with role `user`, not the user's own words. Its existing `from`
field belongs to runtime peer messages, not Persona conversation ids. Prefer structured source metadata; an older-server
fallback must require the complete leading delivery envelope and exclude app-sent `client_msg_id` messages. Do not
classify arbitrary clock/clipboard prefixes or source titles. Preserve unknown source kinds as external provenance,
bump the item cache version, and carry the provenance into Watch's derived text model as well as the shared chat view.
Group labels after feed and date insertion; adjacent rows with the same title but different conversation ids are not
the same speaker. `JSONValue.string` coerces booleans and numbers for generic UI: provenance fields must pattern-match
actual JSON strings, or malformed metadata can become an invented source instead of protecting a user quotation.
Use synthetic conversations for screenshots, not the user's real main conversation.

- A session's "last edited" time must be the timestamp of its last real conversation entry (user / assistant / tool): Claude Code appends recap, ai-title,
  mode, and other lines to idle sessions, refreshing the file's mtime. Leave the timestamp blank for sessions whose transcript cannot be found; do not fall back to now (it would always show "Just now").
- Queued messages: transcript queue-operation entries (enqueue / dequeue / remove / popAll) reconstruct the queue precisely. In the TUI, ↑ brings **all** queued messages back into the input field.
  ctrl+u clears only the current line (for multiple lines, use ctrl+u + backspace one line at a time). Long text sent through herdr bracketed paste is wrapped in `<pasted_content id=…>`; strip it before display.
- Messages entered while Claude is working (from a computer or phone) are "absorbed mid-turn" and stored in the transcript as `attachment/queued_command` (commandMode=prompt,
  origin.kind=human), not as user messages. The parser must handle them separately, or they will not appear on the phone.
- Newer Claude Code versions write narration between tool calls into nonempty `thinking` blocks, not `text`. The UI must not hide all thinking indiscriminately.
  With `thinking.display = "updates"`, a progress-update block carries summary text rather than verbatim narration; `conversation_read` therefore labels it `(agent, progress summary)`. Content the user must read completely belongs in the final response, not only between tool calls.
  A live preview must also survive a cold load: `fold_work` hides those original blocks, so folds carry a bounded `latest_thinking` preview without changing their range or counts (#6319).
- A new session (a headless assistant or a newly launched herdr Agent) has no transcript until claude writes its first line. The phone requests a backlog as soon as it subscribes to the hub. `session.items`
  must return an empty list rather than not found for these "starting" sessions (`startingSession`). Once watch sees the file appear, it must first replay the lines already written, or the chat page briefly flashes an error.
  Only a session that may not have written yet counts (running, waiting for its first message, starting, or started within the start bound): an empty list for every known session showed a conversation whose file Claude Code had cleaned up as an empty chat, as if nothing had been said. The rest answer `not_found` with `reason: no_transcript`; a watch still waits for any known session (#11388).
  "May not have written yet" has more forms than a record's start time: a Codex app-server thread before its first message has no rollout, a Codex waiting row is known only by its record until a host refresh after a reconnect, and a Resume keeps the record's first start time while `healClaudeRefusalTranscript` may have just removed the file. An older page (`before_seq`) must still end paging with an empty page: released apps ask an older page again on an error (#11450).
- A missing list row, a readable archive and `no_transcript` all leave execution uncertain. For a supervised external wait,
  request `session.info` with `check_stopped` after a complete list miss. Only a fresh, matching `confirmed_stopped`
  reply establishes that retained history is idle. A history row still needs its native turn end before settlement.
  Keep proof of absence separate for replacement and inbox reconciliation. An older node can ignore the new request
  field, so its normal successful reply or saved stop cause cannot establish a current stop.
- On the clients, an exact 404 `not_found` ends the history read: the latest page shows the hub's sentence instead of its loading placeholder, and an older page goes through the same continuity input as an empty `has_more: false` page so the paging effect cannot restart. Match both status and code, and apply the terminal input only while the requested history is still current; a late response must not close a replacement's paging. A plain 404 or another failure keeps the previous loading and explicit-retry behavior. Cover the synchronous and asynchronous continuity paths (#11451).
  A rename is the same: the Feishu /agent names its conversation right after starting it, and the custom-title line had nowhere to go, so the node
  answered "transcript … not found" and the manager kept no title. The node now keeps the title of a running assistant conversation and writes it once the
  transcript appears; if renamed again meanwhile, the newest title wins; if the process ends first, the title is dropped (`retitle`, #5866).
- A two-turn page or cache must count user questions, not every `role=user` text item (#2011, 2026-11-09). Automatic supervision is model input too; counting it can leave only the latest real question in both Apple and web. The node pages before the hub attaches `injected`, so its page predicate must recognize the same exact templates, with user provenance taking precedence. Apply the same predicate to `PageTurns`, its window-loading boundary, and client cache tails; retain the automatic messages as rows. Test several real questions, repeated compactions, and supervision interleaved, including older-page recovery. Invalidate old shallow Apple caches, whose `covered` cursor otherwise only catches up forward.
- Only a response paginated from the newest end knows "whether there are earlier messages" (`has_more`). Subscription catch-up with since_seq used to send `has_more: false`;
  if it arrived before the first HTTP page, the App assumed it had reached the start of history and stopped upward scrolling at the earliest loaded message (2026-10-26). The hub now omits this field in catch-up,
  and the App treats its absence as unknown. A batch that does not cover the earliest local message must not set it to false either. Reproduce with `-showScrollToOldest YES`, scrolling all the way up while logging.
- A runtime rewatch's eight-page replay cap needs the same `more_after` recovery marker as the hub's HTTP backlog, propagated through the live `session.items` path too. Without it, contiguous batches look complete and a reconnect leaves everything after page eight missing until another append (#1621).
- When the chat page is "not following," the list freezes at the messages present at that moment (`frozen`, so content stays still while scrolling up). Only a **change** in the bottom sentinel's visibility enables following. If the landing point (the last read position,
  or the start of an unread reply) is on the last screen, landing already puts the list at the bottom. The sentinel stays visible and never changes; later replies are all held back, with no "Back to latest" either (2026-10-31, TestFlight 50/51:
  "stuck on the message I sent"). Rule: if the list is at the newest end and no finger is down, it must follow (`landed` / `contentArrived`). Run `ChatFollowTests` when changing follow logic.
- In sessions with many screenshots, one page of earlier messages is 1–5 MB (images embedded as base64). Decode pagination on a background thread, and prefetch the previous page as soon as the earliest dozen or so lines appear.
- Do not implement background sync by "subscribing to every session": subscriptions make the node refresh transcripts every 250ms and read terminals every 400ms (herdr process calls). Use an IM-style push/pull combination instead:
  the hub pushes only each session's `rev` (transcript byte count), and the App pulls increments with `after_seq` (`docs/apple/ios.md`, background sync). The full session list is about 130 KB;
  do not resend it for rev changes—use a separate `revs` event. The Lark gateway has a real-time event WebSocket (`/agent/v1/events`, `message.upserted` /
  `conversation.upserted`); Lark pushes come from there.
- Validate changes to transcript parsing or the sync protocol against a real corpus (`docs/archive/integrations/msg-render-verification.md`). `corpus_test.go` compares the old and new parsers file by file;
  `continuity_corpus_test.go` simulates lost pushes, gap filling, and rewrites using the App's rules. Keep the corpus only in `~/persona-corpus`. Active session files grow while being read, so take a snapshot before comparing.
  To view real sessions in the simulator App, use a local test hub (fake HOME, no herdr connection, separate database), not the production hub.
- Cold-opening a large transcript parses only a tail window (`transcript/window.go`). A line's parsed result depends on preceding lines through just three things: background task notifications already displayed
  (duplicates are dropped), the previous "! cmd" input, and Codex recording the same item twice. If a parser change introduces "cross-line state," the window's starting point must also be able to reconstruct it
  (`seeded` / `seeNotifications`), or windowed and full reads will disagree. `TestFixtureWindowedEqualsFull` and the corpus's `TestCorpusWindowed` catch this.
- Model-only mid-turn context must be removed at the transcript boundary as well as hidden by clients (#10088). The interjection note is an attributed context, so the bare snapshot regex does not remove it. Leaving its words in echo matching prevents `client_msg_id` reconciliation and can retain a second optimistic message after later input. Cover ordinary and absorbed input with and without images, preserve model stdin and owner-selected context, and change the history identity when existing item IDs disappear.
- User images take two paths: ordinary messages contain user image blocks; messages sent while Claude is working are "absorbed mid-turn" as `attachment/queued_command`, with images in the prompt's block array
  (before 2026-10-29, the parser took only text blocks, so bubbles showed no images). In App turns awakened by background tasks, keep the user's images together with their message in the original position, not in the work trace.
- A long chat's slow first screen is not caused by the hub / node (cold read: 0.12 s), but by the page being too large: one long Codex session's last two turns contained 1412 entries and 1.08 MB, with just 6 reply entries; the rest were tools and thinking already collapsed in the UI.
- A navigation read can seek to a cold source line using the file's offset table (#15736). Establish the branch
  topology first so an old question and its reply stay hidden after a rewind in the parsed tail. A detached window
  has its own covered interval. Attach it to a chat view at that interval so the ordinary continuity fill can
  still detect actual gaps. Scope preview extraction at the source because filtering positions after excerpt
  extraction cannot remove a reply already copied from a frozen segment's tail.
- Codex commentary is assistant text, not `Reasoning` (#5853). Keep an internal-only `Narration` marker so folding can handle completed narration without exposing a new wire kind or counting it as thinking. Only the latest page leaves the newest commentary visible until a final answer follows; a historical page may end before a final answer stored on the next page. Changing only the item kind let 110 commentary rows escape the fold and broke the long-session 40-item / 32 KB budget; cover real running pages, completed folds, expansion merging and golden output together.
- The App requests `fold_work`. Pages read backward from the end replace each work segment with one `kind: fold` entry (counts and ranges only). Expanding a work row fetches it with `from_seq` / `through_seq`
  (`docs/protocol/protocol.md`, "Folded work"). `after_seq` catch-up and live pushes are not folded. Neither are tool_use entries still running or tool_result entries whose other half is outside the page, or they cannot be paired.
- Claude Code writes `&gt;`, `&lt;`, and `&amp;` itself into the summary / event / result of background task notifications (`<task-notification>`); decode them during parsing. For background commands without a description,
  the summary is the whole command (a heredoc can span dozens of lines). Do not use the summary as notice text: the node parses it into `Item.task`, and the App renders a single tool-style row (`TaskNoteRow`).
  Monitor events carry only task-id; map them back to the call using the tool_result `Monitor started (task <id>` (`TaskIndex`).
  An event notification is non-terminal (#10356): keep the Monitor's background record and expiry until its stream
  ends, it is stopped or it expires. Do not remove every task named by a notification; use its parsed kind/status.
- The App merges its on-disk chat cache by item id. If the hub changes the contents of a type of item (for example, adding fields to notices), new pages do not overwrite old cached items. When the item structure or the hub's kind / text for an existing item changes,
  bump the `ChatCache` directory version (`ChatCache.folder`) so the old representation is dropped.
- A completed Codex rollout `image_gen.generation` with `savedPath` maps to a `Read` call and result. Its path appears once in the folded work's viewed-image strip; failed or pathless events remain notices. The parser does not read image bytes. Invalidate Codex `File.History` and the App chat cache when changing this projection so saved notices do not outlive the mapping.
- Backward pagination has a parsing budget, but must not return an empty page while earlier content remains. An empty page + `has_more: true` leaves the App with no seq to fetch next, making earlier history permanently inaccessible (large Codex rollouts can have tens of MB of lines that produce no entries between two turns).
- Parsing `<persona-context>` must not assume all attributes are present or in a fixed order (2026-11-03, #876). iOS once recognized it only when all three of `kind`, `title`, and `url` were present. Lark /agent contexts had no `url`, so the tag went unrecognized, leaving the whole prompt and large blank areas in the bubble.
  Truncating user messages for pagination must also avoid cutting through tags: a cut in the middle leaves an unclosed `<persona-context`, which every client displays as body text (`lightContexts` in `transcript/contexts.go` trims only the body of each block).

- Whole-round supervision folding must cover the independent streaming-answer view as well as transcript rows (#2092).
  Recaps can close a turn without ending its supervision round; only the next actual input does that. A queued genuine
  input must not be absorbed into the quiet round. Preserve successful visibility evidence when overlapping raw pages
  replace server folds, persist that client-side evidence and invalidate caches when adding the fields. Structure-only
  chat diagnostics must also handle the new line kinds without logging the input or answer. Opening a supervision
  trace does not automatically open its nested work summary; rule 2 requires manual inspection for both. Keep the pending
  stream hidden after the turn stops too: the store can retain it until its transcript item arrives. Determine its
  newest transcript owner, not only whether the round is still running.

## Removing a silent round is a projection split, not a row filter

Dropping a quiet wrapper alone leaves two leaks: `task`, `routed` and `answered` feed cards merge back by timestamp, and a done session still reads unread. Split the main timeline from Background activity before work or supervision expansion, retain only those three feed kinds inside the round's half-open interval, and leave plans, messages, notices and decisions visible. Keep full transcript and feed APIs unchanged and use the full renderer for inspection. Unread needs its own rule: compare `seen_at` with the latest non-silent round's end, preserve earlier visible unread, and fail open when the history scan cannot prove it. Opening Background activity never calls `markSeen`.

A queued send is intent to start an exchange. The running supervision delivery retains its exact relay identity
after releasing the conversation-wide push hold. Once a competing input exists, check the latest live transcript
before accepting a silent finish or suppressing a completion. A working session can run consecutive turns without
a stopped row between them. A user item already absorbed mid-turn belongs to the user. Retrying the same relay ID
keeps its push release and user-facing promotion through the next delivery attempt.

## Refusal fallback is session state, not a model setting (#2203)

A `system/model_refusal_fallback` row with session scope can explain a model-route 404 several turns later. Preserve
its original models, category, scope and raw record; do not infer a configuration mistake from the synthetic error's
`<synthetic>` model. Quick metadata tails can lose the fallback row, so reconstruct active state through the existing
incremental scan and clear it on evidence of a model change. A non-session fallback must not leak into the next turn.
Tests need the system row followed by a real-shaped synthetic assistant error, plus a later turn, a model change and
an out-of-window record. A new error code alone does not change old clients' error buttons: document that client work
and the item-cache version bump separately.

Behind a gateway the switch itself was the failure (#7319): Claude Code picks the fallback model's ID on its own, so a
gateway without it answers 404 after two requests that cannot succeed. A gateway-shaped managed provider whose model
list lacks one of Claude Code's fallback models (`refusalFallbackModels`, `node/launcherenv.go`) now launches with
`CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1`, and the refusal ends the turn instead: a `system/model_refusal_no_fallback`
row and a synthetic `stop_reason: "refusal"` reply. Keep both endings tested: the no-fallback one must stay a
safeguards refusal for the assistant's recovery whether the reply carries `isApiErrorMessage`, an error code or neither,
and must not become `model_fallback_unavailable` (no fallback row); the fallback 404 must stay
`model_fallback_unavailable`, the user's, for every start that keeps the switch: Anthropic's own API, gateways whose list
has every fallback model, unmanaged launchers, providers from before #2455, providers with no model list and providers
that turn the switch back on. The fallback IDs are Claude Code's and change with its versions: when a transcript's
`fallbackModel` names one the constant does not have, update the constant and its test.

## Subagent peer reports are nonterminal tool output (#3378)

A peer display name such as `general-purpose` does not prove a subagent relationship. Associate `origin.from` /
`senderTaskId` with the actual Agent/Task launch receipt or explicit notification call ID before normalizing its
reports. A launch receipt and an interim SendMessage are `task.status: running`, not completed merely because
`kind` is `tool_result`. Keep every result item, not just the last per call; status-only completion pointers do not
replace the report. Seed launches, peer origins and terminal status across cold windows and incremental catch-up.
When historical user text becomes tool output at the same item ID, change the opaque history version so existing
client caches cannot preserve the old standalone peer card. Full-text reparse also needs the call association for
hidden handback lines. Validate both the bounded preview and the full report, not only a short fixture.

A report card is only mounted inside manually opened work. Load it on that intent rather than enlarging the cold
first screen for everyone. Keep the same component, disclosure state and running-summary bar; verify manual opening
in a real browser as well as mounted tests. A later main merge can consume prior bundle headroom: compare against
unmodified main and reduce eager code, never raise the first-screen budget for the report feature.

## A tail window may contain no words at all (2026-11-04, #1163)

When listing offline sessions, the node reads only the last 384 KB of a transcript (`quickTail`) to get its title and last words. Claude Code now writes an entire `api-request-blob` on one transcript line, 300–500 KB per line;
a single line can fill the tail window. If the last turn stops between tool calls (thinking → tool_use → tool_result), the tail contains no text at all. `scanOffline` used to treat every session with
"neither a title nor last words" as a hook probe and skip it—even a kept main chat. The main chat disappeared from every list, the App and web could not find it, and the input field became completely unresponsive.
Now it skips only small files that have been read in full (no larger than the tail window) and genuinely contain no output. The main chat is listed regardless of its tail contents. Before "filtering" based on a tail, remember that one large data line can fill it.

The same window also lost the last words of online sessions (#1583): after the Agent said something and then made dozens of tool calls, tool results, hook receipts (`async_hook_response`), and request lines quickly exceeded 384 KB.
`last_text` became empty, leaving task cards and main-chat snapshots showing "No activity yet" for 7 minutes. `readQuickMetaSince` now reuses the previously read text when the window contains none;
if there is no previous value (the node has just started), it searches backward in segments (`lookBack`, up to 8 MB). For any "last X" value found only in the tail, consider that it may already be outside the window.

That retained preview belongs to the last visible words, not necessarily the latest turn (#6221). A later silent BotMux reply, or a turn with only tools and thinking, can leave an older API error there even after the structured `TurnError` cleared. Retire that error-only preview only when a newer `turn_duration` closes a turn with a visible non-synthetic model reply and no newer error; a prompt, an unclosed reply or process exit is not recovery. The reply and its close can straddle the quick-tail boundary, so backward recovery must reread an expanding window through the current end, not treat a close without the reply as success. Do not rewrite the historical error item.
- **A Claude Code transcript is a tree** (`uuid` / `parentUuid`): rewinding (`/rewind`) or editing and resending with ↑ writes the next message as a sibling of an earlier one. Rewound turns remain in the file. See
  `transcript/branch.go` (two messages from the user under the same parent, with an assistant reply to the earlier one → the earlier message's entire subtree produces no items) and `docs/protocol/protocol.md` ("Rewinding to a message");
  **pressing Esc to cancel a message before any reply, then sending again, also writes the same pair of siblings** (#3036; observed: two identical messages under the same "[Request interrupted by user]" line, with no reply to the first).
  This is not a rewind. Older versions treated any "two siblings" as a rewind, added `.r1` to `history`, made all clients discard and refetch local content, and removed the interrupted turn from the chat too.
  Since #24231 the first one is marked withdrawn (`transcript/withdrawn.go`): Claude took it back and the model never had it. Its items stay; the token moves once, naming it (`.w<hash>`), never `.r`.
  To detect a rewind, check whether the earlier message received a reply. Persona's own rewind does not rely on this inference (`File.Rewound` is marked by the node).
  Do not walk backward from the end along parentUuid (parallel tool results are normal branches, and `compact_boundary` has a null parent). Abandoning a branch changes only the `history` token (`.r<n>`),
  not the item structure, so there is no need to bump the App's `ChatCache` directory version. Clients already discard and refetch local content when the token changes. Validate against a real corpus:
  build one old and one new binary with `go test -c ./internal/transcript`, compare item counts file by file with `-test.run 'TestCorpus$' -corpus <directory> -out <file>`, then run `TestCorpusWindowed`.

### The head speaks for the start, never for the end (2026-11-13, #5896)

`readQuickMetaSince` also reads the transcript's head, up to its first prompt, for the title and the starting directory. It used to parse the head and the tail into one `transcript.Meta`,
so whenever the tail held no exchange, the first prompt's time, its open turn and its mode were the session's latest: the row's `updated_at` jumped back to the first message (by days for a session days old,
so it sank in every time-sorted list), the session showed as working for up to 45 s after every turn had ended, in the mode it was started in, and a question in its last reply stopped counting as asked.
A tail holds no exchange when its last exchange is one line bigger than the window (a screenshot's tool result, cut by the window's start and dropped as a partial line) or when a recap's `api-request-blob` fills it.
On one machine's real transcripts: 1 of 124 was in that state when scanned, and 21 transcripts had been in it 107 times, the longest for 37 minutes.

- The head and the tail each get a `Meta` of their own. Only what belongs to the start crosses over: the first prompt, the starting directory, and what a Codex rollout says once on its first line (directory, version, client).
  One `Meta` fed from two places leaks every field by default, including the ones added later; a fresh one leaks none.
- What the tail does not say stands as it stood before it, for every "last X" the quick read reports (words, last exchange, last prompt, turn, mode): the last read's when nothing written since is out of the tail
  and no turn in it was gone back over (after a rewind all of that read's state may be the abandoned turn's, not only its words), else what the lines further back say (`lookBack`), starting with the line
  the window's start cuts. No exchange known at all leaves the file's time (`lastUsed`), never the first prompt's.
- Reading back, parse one stretch ending at the boundary into one `Meta`, a longer one each time (as `transcripttail.LastWordsBefore` does), and take every field from it. A fresh `Meta` per window,
  each field kept from the nearest window that set it, mixes turns, and a window that starts mid-way misreads context: a local command whose output is in a newer window than the command left an ended session working.
- The leak also hid a gap: a long turn's prompt leaves the tail after 384 KB, and the turn only read as open because the first prompt's did. Removing a wrong source of a value means supplying the right one
  (the turn seen starting stays open until the tail ends it), and testing the case the wrong one happened to cover.
- Check such a change against real transcripts, not only fixtures: compare the quick read with a read of the whole file, per field, and print ids and counts only.

## A round resumed at the first turn is a branch, not a rewind (2026-11-14, #7315)

The background supervisor's rounds each resume at the end of its first turn (`claude -p --resume <id> --resume-session-at <uuid>`), so every round's message is a user line under the same parent as the round before it, and that earlier one got a reply: exactly the shape `transcript/branch.go` reads as a rewind. Without an exception the reader hid every round but the last and moved `history`'s `.r<n>` at every wake, so every client dropped and refetched the conversation each time. The shape cannot tell the two apart; only the sender knows, so the manager marks the message (`<persona-supervision-round />` on its own line, `prompts.IsSuperviseRound`) and the tree never abandons a marked prompt's earlier siblings nor a marked prompt for a later sibling (`treeRec.round`, also in `share_projection.go`). A system line written beside the rounds at the anchor (a recap) does not hide them either. Attachment lines never take part in the rule, and an owner's message between rounds continues the latest round's branch: an ordinary chain (`branch_round_shapes_test.go` holds the attachment lines Claude Code 2.1.322 writes around each turn, and the first deploy's file of chained rounds followed by one from the first turn). Files without the marker read exactly as before, so `ChatCache` needed no bump. A real rewind of the owner's that sits beside a round now shows both branches: the price of not guessing. When a new way of starting a turn writes a sibling on purpose, decide in `branchTree.add` before it ships, and check `history` stays the same over a few such turns (`TestSuperviseRoundsStayVisible`).

## A subagent's report is a tool call now (2026-11-06, #5886)

Since Claude Code 2.1.318 the Agent tool always launches the subagent async ("Async agent launched successfully", even when asked for the foreground), and the subagent reports by calling `SubagentHandback` with its report as `message`.
The parent gets the report on a hidden user line (`isMeta: true`, `origin: {kind: "peer", from: <agent id>, handback: true, handbackReportText}`), and the agent's `<task-notification>` only points at it ("This agent's report was delivered to you as a message from … (its SubagentHandback call)").
Read the old way, the report was nowhere: the hidden line was skipped, the notice's detail was the pointer, the subagent's `last_text` was its first words, and the hand-back counted as a step and was its `last_tool` ("Calling SubagentHandback").
`transcript` now reads the call as the subagent's last words (a text item, `LastText`; its "Report delivered to your caller." result is not shown) and gives the parent's notice the handed-back report as its detail (`reportFor`; a pointer with no report known is dropped).
When Claude Code changes how something reports back, record a real session and look at what is hidden (`isMeta`) as well as what is shown.

Claude Code 2.1.319 adds two more shapes (#6381). A hand-back that arrives while the session works is a `queued_command` attachment with the same peer origin, so it was drawn as a message "from general-purpose" with Claude Code's `[Subagent hand-back]` framing; it now goes to the notification like the hidden line.
A subagent that waits on its own background work gets an interim notification ("This agent has not reported yet … SubagentHandback"), and the notification that ends it names only the subagent, no `<tool-use-id>`.
The apps find a task's card by `tool_use_id`, else by the id in the launch receipt, and the 2.1.319 receipt's first sentence says "including the agentId below": their pattern took "below" for the id. So the report stayed off the card, which kept the interim text as its result.
The node now gives such a notification the call an earlier notification of the task named (`noteCall`), drops the interim text, and seeds both, with the reports handed back, into windows read from a file's end (`window.go`), so a cold open of a big file gives the same notices.

## Apple subagent results (#3377)

A background Agent launch receipt is not a completion result. Keep its progress card until authoritative terminal
state arrives, then use the ordinary collapsed tool-result row. Keep report deliveries separately from lifecycle
state: an empty completion pointer must not erase earlier report bodies, and `running`, `waiting` or unknown
statuses must not stop the progress bar. Preserve exact tool-use IDs; a shared subagent type
or title cannot safely identify a report's call. Legacy notice detail and notice text are separate payloads: do not
reuse a notice's text-truncation metadata for its report detail. When the hub changes peer input into tool results,
bump the Apple chat cache so old peer cards are not retained. Retain referenced launch exchanges when trimming
cached tails, and treat `wake` as turn evidence without drawing another message card. Run the shared result tests
in both Apple app targets.

## Work opened in the App folded again by the same page (2026-11-07, #6038)

As a chat opens, the latest page can arrive twice: once over HTTP (`loadInitial`, when the socket is not up yet) and once in the socket's subscribe backlog, both with `fold_work`. With "open all work" on, the first fold row fetched its steps (`AppModel.unfold`) before the second page came; that page carried the same fold, `dropFolded` took the steps out again and the fold came back under the same row id.
`FoldedWorkRow` fetches in `.task(id: attempt)`, which had already run for that id, so the row stayed on "Loading N steps…" (about 1 run in 3 on the mock hub). `ChatStore` now remembers the folds it opened (`opened`): a page with the same fold over the same or a shorter range leaves the work open, a fold that reaches further folds it again, and starting over (`reset`, `replace`) forgets them.
A view that fetches once per id cannot recover when the store puts the same id back: the store must not undo what the view already did.
## A queued message is taken in at the next tool boundary, not at the end of the turn (measured Claude Code 2.1.2xx; re-check)

- See also "Queued messages" in `docs/integrations/claude-integration.md` (#6088, measured on 2.1.319), which also covers "send now".
- Extending the "absorbed mid-turn" entry above: Enter while Claude is working queues the text, and Claude takes it in as soon as the current tool call returns: the
  transcript gets it as `attachment/queued_command` (`commandMode=prompt`, `origin.kind=human`) and the queue-operation line
  records `reason: "absorbed_mid_turn"`. It is not held until the turn ends, so a message sent during a long turn can be
  half-way through the reply before the phone shows it.
- Esc stops only the tool call that is running. The queue survives and starts the next turn, so "stop" and "the queued
  message" are independent; after an interrupt, look for the queued message becoming a new turn rather than assuming the
  interrupt cancelled it. The parser must not treat that later turn as a new user message typed after the stop.

## Messages queued behind a turn with no tool call come back as one line (2026-11-24, #14338, Claude Code 2.1.330)

- A turn that makes no more tool calls has no tool boundary left to take a queued message at. When it ends, Claude Code
  dequeues every message queued meanwhile and writes them as **one** `user` line. Each message keeps its own blocks, in
  the order typed: the assistant's live snapshot, interjection note, pictures and text.
- Seen with bursts of five and six channel messages sent within seconds. The first message had its own line. The others
  shared the next one.
- Anything that ties a send to "its line" must let one line hold several sends. The echo now splits such a line into
  each send's items (`docs/protocol/protocol.md`, "Matching pending messages"). Before that, a folded channel run waited
  for messages that were never tied, and ended asking for a resend.

## A herdr started from inside a Claude session makes its panes write no transcript (measured Claude Code 2.1.2xx; re-check)

- Claude Code sets `CLAUDE_CODE_CHILD_SESSION` for the processes it starts. A herdr that someone launches from inside a
  Claude session therefore passes it to every pane, and Claude in those panes treats itself as a child session and writes no
  `~/.claude/projects/…/<session id>.jsonl`. The Agent then appears in lists with no transcript: no title, no last words, and
  a chat that stays empty while the terminal is clearly working.
- `CLAUDE_CODE_FORCE_SESSION_PERSISTENCE=1` overrides it and writes the transcript again. Set it on the Agent command (like
  `HERDR_AGENT=claude`) rather than exporting it into the pane shell, and only when the parent environment has the child flag:
  an agent started normally must keep whatever its launcher decided.
- Symptom to recognize: a pane whose Claude works and herdr reports an id, and a `sessions/<pid>.json` that names a session
  id whose `projects/…/<id>.jsonl` never appears. (The pid file has no transcript path; node derives it from the session id —
  `transcriptPath` in `node/transcript_files.go` looks for `<config dir>/projects/*/<id>.jsonl`.) Check the node's own environment
  for the child flag first (`/proc/<pid>/environ`, on macOS `KERN_PROCARGS2`), then the pane shell's.

## A session's cwd follows `cd` (#2368, Claude Code 2.1.319)

- Claude Code writes the Bash tool's current directory into every transcript line's `cwd`, and into every hook input's `cwd`, once the model `cd`s (there is a `CwdChanged` hook too). The transcript file stays in `~/.claude/projects/<encoded start directory>/`, and its first lines carry the start directory.
- So "a session's latest `cwd`" is where its shell is now, not where the session is. A Persona conversation whose Lark `/agent` turn `cd`'d into `~/.persona/assistant/.claude/skills/<skill>` was listed there: the hub's exact directory check said `assistant: false`, the conversation lost its origin and title and showed under Agents. A health conversation that `cd`s into `reports/` or `/tmp` would have left the health space, with its cards on the lock screen.
- Codex rollouts record `cwd` only in `session_meta`; a later `turn_context` directory does not move it.
- Decide placement (assistant, space, health redaction) by where the session started: the node's start record, else the transcript's first `cwd` (`quickMeta.start`), else its own project directory's name (a first prompt bigger than the 256 KB head read hides the first line). Agents keep reporting their latest directory: their git place walks up to `.git`, so a `cd` into a subfolder keeps the repository. Except an assistant or health directory itself: an agent started in the home directory that `cd`s into one is listed where it started, or the hub, going by the exact directory, takes it for one of their conversations at rest.
- Hiding and confirming may count a directory inside a health space (`identity.InHealthSpace`); classifying must not (`SpaceOf`, `IsAssistantDirOf` stay exact): a pane-less Claude the user runs in a subfolder of the assistant directory is theirs.
- Reproduce with Stop, not the 20-minute reap: Stop kills `claude -p`, and the conversation is listed from its transcript at once.

## A tool call's outcome is in its record, not in its text (#2912, Claude Code up to 2.1.314)

- Claude Code writes `toolUseResult` next to every tool result, and its shape depends on the tool and on how the call
  went: a failed call records a string (`"Error: …"`), an MCP call its content blocks, the rest an object that holds the
  whole output again (`stdout`, a Read's `content`, an Edit's `originalFile`). Decode only the fields you read, through a
  type that takes any value (`claudeToolResult`): a plain struct field fails the whole line on the first string, and a
  `json.RawMessage` copies megabytes per line (`TestToolUseResultNotCopied`). The same goes for any new top-level
  field such as `toolDenialKind`: a value of another type there fails the whole line, so read it through a type that
  takes any value.
- Strings an outcome takes from a result's text (the output's tail, a saved output's path) are copies
  (`strings.Clone`): a slice keeps the whole output alive in every light item a node keeps, a megabyte per result
  where the page holds 4 KB (`TestLightResultRetainsNoOutput`).
- The tail starts where the page's text stops (`pageCut`), not at a fixed 4 KB: `light` ends the page at a newline
  up to 512 bytes earlier, so a fixed start dropped the line across the cut, often the one that says what failed.
- A denial is marked by the line's top-level `toolDenialKind` (`user-rejected`, `permission-rule` for rules, the
  permission mode and hooks, `automode-*`; `interrupted` / `cancelled` are aborts, not denials). Lines from older
  versions only have the words, and a hook's denial says whatever the hook printed.
- `timedOutAfterMs` came with `backgroundTaskId` every time: the command was moved to the background, not killed.
  A Write that creates a file records no hunks; its lines are the content's.
- One machine's transcripts (2026-11-10): 76k records, 4.4k of them strings and 554 arrays, none with a field of an
  unexpected type; parsing them before and after the change gave the same items in all 2,023 files.

## A rollout line is told by its own top-level type (#3159)

- Open UTF-8 exports with `utf-8-sig` so the decoder consumes an optional byte order mark at the start of each file.
  Otherwise the JSON parser rejects the first record, losing version metadata or leaving a line-one fixture empty (#35034).
- A transcript directory named `[a]` selected its sibling `a` in both diagnostics. Escape each literal root before
  appending a glob pattern, including directories returned by a previous glob. Keep the filename patterns intact (#34439).
- The Assistant token report lost a whole rollout when an empty or damaged line preceded its session metadata.
  Use the same first typed record for discovery and accounting. Stop there even if the directory does not match,
  so later metadata cannot pull an unrelated session into the report (#31656).
- A JSON escape can decode to a lone surrogate even when every input byte is valid UTF-8. Strictly encoding that
  prompt again stopped the whole token report. Count the six bytes of its escape in round and supervision sizes,
  as the request inventory does, so later usage still counts (#33356).
- `ParseLine` switches a file to the Codex parser for good on the first rollout line. A substring test for
  `"type":"event_msg"` and `"payload"` also matched a Claude line whose tool input had that shape (an MCP call is
  enough), and every later line of the session then parsed to nothing. `isCodexLine` keeps the substring test as a cheap
  filter and then reads only the line's top-level keys (`rolloutHead`), without decoding the line.
- Checked on one machine's transcripts (2026-11-10): 10,597 files and 1.9M lines gave the same answer before and after
  for every line, rollout lines included.

## A list hint is not a reason to read the whole list (2026-11-11, #3759)

- A client that negotiates `sessions_list` gets no session rows over the socket, only a `sessions_list` hint for every
  change to the list's revision: about one or two a second while agents work. Views that need every row (iOS grouping,
  filters, search, pins or mutes, including the default By Repository; the web's pins, saved grouping and per-assistant
  lists; Android always) fell back to the no-query `GET /api/v1/sessions` and read it again for each hint. On a hub with
  269 sessions (373 KB a list) the hub's traffic counters showed an iOS app reading it 49 times a minute (15 MB) and a
  web page 17 times a minute, while the socket carried 20–32 KB a minute.
- The paged API already serves complete rows: `summary=0` pages make a baseline with a `revision`, and `since` returns
  only changed and removed rows. Keep a complete copy that way (iOS `SessionListModel.complete`, web
  `lib/complete-sessions.ts`) and read complete pages again only on first use, an expired revision (`409
  revision_expired`: every hub restart), a changed hub or pull to refresh.
- A hint carries the hub's revision; one the copy already holds (the hint on every connect, a burst's repeat) needs no read.
- On iOS, hydrate the list on the first hello that advertises `sessions_list`. Pairing and a direct foreground launch
  may have no scene transition to trigger a refresh. The Assistant response can arrive before hello or the first page,
  so let it populate the sidebar while no authoritative session list is held (#24081).
- A loop that follows `next_cursor` stops on a cursor it has already seen: a web test fake that answered every page
  with the same cursor kept the new baseline reading pages until the test runner ran out of memory.
- A one-shot recovery budget must be refilled after a successful read: iOS allowed one `409` recovery per query for
  the life of the list, so the second hub restart left a list with a stale checkpoint that failed every later read.
- The hub's `traffic` journal lines count by route template, not query, so a complete list and a small delta look the
  same there; divide `body_bytes` by `count` to tell them apart. On the mock, `GET /mock/sessions_reads` counts by kind
  of read (`docs/operations/testing.md`, "Session list reads").

## A directory behind a symbolic link is written two ways (2026-11-11, #4492)

- On a computer whose home is on another mount (`/home/me` → `/data/home/me`; macOS's `/tmp` → `/private/tmp` is the
  same case), the records of one repository's sessions do not agree on its path. Claude Code records the physical
  directory as `cwd`, Codex the directory it was started in, and git the physical one, so a host that asks git for the
  project (Paseo) names that. A linked worktree's `.git` file keeps the spelling `git worktree add` was run with.
- The apps compare `repo_root` and `worktree` as strings: By Repository groups on `repo_root`, and `worktree ==
  repo_root` is the main checkout. Read as written, one repository was two projects of the same name (91 sessions under
  one and 56 under the other on a real hub), and a main checkout whose host named its project was a linked worktree of
  itself.
- Resolve the directory first and then walk up to `.git`, as git does (`physicalGitPlace` in
  `node/workspace/gitops/gitplace.go`): walking up the path as written puts a link into a repository (`~/.config/nvim` →
  `~/dotfiles/nvim`) in no project, and a link that leads out of one in the wrong project. Resolve what a host names
  too: only one side resolved is the same split again. Leave `cwd` as recorded: it is what the session's own record
  says.
- A test that makes a repository under `t.TempDir()` and compares paths needs the physical temporary directory
  (`physicalTempDir`): macOS's is behind a link, so the test passes on Linux and fails on a Mac.

## The background scan never sees a long line (2026-11-13, #6003)

- The node's background scan (`node/bgscan.go`) parses only lines of at most 64 KiB that name a marker: request blobs
  repeat the whole conversation, markers included, and are 100–500 KB each. Lines over its 256 KiB buffer come in
  pieces and are skipped too. Anything the session list needs from that scan has to be readable from a short line.
- A Workflow call carries its script inline (`input.script`), so the call is as long as the script: a 42 KB script
  made a 94 KB call line. The call was skipped, never parked in `bgPending`, and its short result ("Workflow launched in
  background. Task ID: …") then registered nothing, so a running workflow had no card. The result names the task, the
  run (`Run ID`, `Transcript dir`) and the script file on its own, so `backgroundStarted` now starts the run from it
  when the call was not read; it only takes a result that starts with those words and names a run.
- Before blaming the line limit, measure the lines: in the same session the earlier runs' calls were 2–27 KB and listed
  fine; the 69–115 KB lines near them were request blobs and attachments.

## A quoted marker slows the cold line scan; a window needs the plan before it (2026-12-11, #29553)

- A big transcript opened cold is parsed from a window at its end (`transcript/window.go`), so anything a result carries
  that depends on earlier lines has to be seeded from them. Each plan call's result carries the whole plan
  (`Item.PlanSnapshot`): without a seed, the window's first results counted only the tasks made inside the window. The
  line scan now notes the plan calls' lines and `planSeed` parses them, and the results that answer them, before the
  window.
- The scan searches each marker with `bytes.Index`, which stops at every byte that starts the marker. Nearly every few
  bytes of a transcript are a quote: five quoted markers (`"name":"TaskCreate"` …) made the cold scan of the 96 MB
  benchmark transcript 55–95% slower. Markers that start with a rarer byte (`Task`, then a check of the rest and of the
  quote before it; `TodoWrite"`; `__update_plan"`) add a few percent. Measure a new marker's scan with and without it
  before adding it.

## A per-row lookup slower than its cache's life is never cached (2026-11-12)

- Each row of the session list whose transcript path was found more than 30 seconds ago is looked up again
  (`findTranscriptPath`), and each lookup globbed `<projects>/*/<id>.jsonl`: Go's `filepath.Glob` reads and sorts every
  project directory to match one name, so a lookup costs a read of the whole tree (66 ms for 2,600 directories and
  27,000 transcripts). A chat bridge kept 567 compatible-CLI threads listed; with 58 live Claude sessions that was 625
  lookups, 41 s a rebuild, longer than the 30 s the found paths were trusted for, so every rebuild found them all expired
  again and the cache never hit. Five rebuild sources overlapped, and the node used up to four cores, half of it in the
  kernel reading directories.
- Below the threshold (rows × lookup < trust window) the cost is near zero; above it it jumps to the full price. Check
  per-row work against the list's real size, not a dozen test rows.
- A rollout (Codex, the compatible CLI) has no copy in Claude's projects directories: once found it stays the thread's
  file while it exists, and a live rollout agent is looked up in its rollouts only (`isClaudeTranscript`,
  `rolloutAgent`). Claude rows still look again every half minute; a shared read per list pass would bound them, but it
  must not hide a newer copy that appears in another config directory meanwhile
  (`TestAssistantResumeKeepsARunningProcessProfile`).

## A whole-file read behind a request must not hold the file's lock, nor start over (2026-12-10, #28382)

- The user input index (`items?user_inputs=1&meta_only=1`) needs every line before the parsed window
  (`ensureColdInputStructure`). It ran under `File.mu` with the request's context. On a 1.83 GB, 158k-line live
  transcript it took 2 min 39 s, and the hub cancels a node call at 29.5 s. Each cancelled request threw away what it had
  read, so the next one started from line 1 and the index never finished. Meanwhile every other read of the session
  (pages, catch-up, watch, info, the send path) queued behind the lock for up to 29.5 s. The page showed only its last few
  messages, and sends failed with 502.
- A read whose cost grows with the file runs off the lock on its own goroutine, keeps its progress, and is installed
  under the lock only if the file, its window and its tree's kept roots are still the ones it read
  (`transcript/cold_scan.go`). A request waits for it until its own deadline only.
- Most of the 2 min 39 s was not decoding (about 5 s) but building the branch tree. `goesOnFrom` walked a line's
  ancestry once per withdrawn message and allocated a `seen` map each time: 56k records × 13 withdrawn messages. One
  walk that checks the withdrawn set as it goes gives the same result. The index then builds in 11 s, and the lock is
  never held longer than 55 ms. Profile on the real file (`go test -cpuprofile` on a throwaway test that reads it, timings
  only) before choosing what to move off the lock: moving the work to the install step held the lock for 65 s instead.
- Paging is not cut at a compaction: `before_compact` only limits rewind and edit. When a long session seems to stop at
  its last compaction, look for reads queuing behind one slow read first.

## Structural tool-input clipping must count its own marker (#2907)

- A size-indexed clip pass must include the appended marker, its root comma and every change in the omission counts before
  deciding to stop. Excluding the marker makes an exactly full result cross the budget only when the final JSON is encoded.
  Keep the marker as a fixed root suffix: ordinary tail removal would otherwise delete it when the root is the widest object.
- Dropping an ancestor detaches its whole subtree. Mark those descendants inactive instead of resizing their ancestors again;
  lazy heap removal then skips them. Compare the optimized size index with a deliberately naive reference that re-encodes after
  every removal, including nested arrays, root-wide objects and marker-key collisions.
- Walking every ancestor to update its size after each drop is quadratic on deep nesting. Keep one running total, sum a subtree
  only when detaching it, and pin the work with a node-visit counter rather than a clock. Each indexed node is then visited at
  most once after the initial tree walk, plus its deactivation.
- A top-level string metadata field becomes the title in clients that name a call by its first string argument, including
  already-installed versions. Use an object holding the note instead. Go and the web find that note recursively; Apple and
  Android's `cutText` handling applies to item text, not recursive tool-input detection.
- JavaScript's `Object.keys` order (integer-like keys first) and default UTF-16 sort do not match Go's UTF-8/code-point key
  order. Sort only the SDK's removal and preorder keys with UTF-8 bytes; delete from the original object so surviving fields
  retain their own output order. Compare shared cases as parsed values and keep known encoder differences platform-specific.

## A Codex command can outlive its turn (#8868)

- Codex records one `CommandExecution` twice when a command is backgrounded: first with `status: backgrounded` and its
  start output, later with `completed` or `failed` and the final output under the same item id. The first record is a
  pending `tool_use`, not a finished call; emitting a result there discards the real output and exit status.
- Suppress a repeated background record through genuinely pending state, which survives `task_started`, and mark the id
  as seen only when its terminal record arrives. If the pending cap evicted the id, its completion must still keep the
  final output: fall back to a standalone call and result pair, as a cold read does when it no longer tracks the call.
- Keep the pending queue and map in sync and remove the entry on completion. Otherwise a later command that reuses the
  id inherits the old queue position, and the cap evicts it instead of the oldest live command.

## Codex's scheduled checks are not user-authored XML (#10251)

- The desktop scheduler writes a whole `<heartbeat>` item with the automation id, scheduled time and instructions;
  the final answer writes the same envelope with a decision and optional message. Decode these before clipping the
  transcript. Only recognize the complete role-specific shapes, so an example in prose or fenced code stays a message.
- Keep the request as a user-role turn boundary with explicit scheduled provenance and its existing item id. Show the
  instructions in a constrained preview. The quiet decision is an answer with no updates, not protocol text or a signal
  to close a turn early; `task_complete` still determines completion and recorded duration.

## Progress while an Assistant process is busy (#34274)

A process can receive a child event or a tool-use stop reason while the parent is still waiting for a tool. Those
events advance liveness but cannot hide that tool (#34339). Record parent text as it arrives, including deltas still
waiting to be forwarded. Use the latest live or transcript exchange for the row and keep the original start of the
tool for its activity. A file timestamp alone does not show progress. Check an open turn, the gap before the next
prompt reaches disk, a recovery handoff and a late command after completion.

Carry the parent text timestamp with the partial answer through runner handover (#34359). A child event can move
the process clock again before the snapshot. Test adoption with a pending tool approval and rollback from a
periodic record, both before any new text can repair a missing timestamp.

## Late Codex completions are not new turns

Codex can append a command completion after `task_complete`. It remains visible in the transcript but must not
advance `LastActivity` or `updated_at`: doing so makes a finished, seen turn look newly completed. If a bounded
read starts after the turn closed, recover its state from the previous read or bounded lookback before using the
command's timestamp.

## Antigravity background results can complete in place (#13594)

The CLI exports parallel tool results by completion order. Match each result to the planner call by its step index.
A later record for the same running step can replace the task announcement with final output. Keep the task ID and
its start metadata through that replacement, along with the intervening steps. Tool arguments can be JSON strings
inside JSON, including both the action and the task ID in a `manage_task` kill.

A one-shot timer can report its firing through a system message whose `sender` is the task ID. Use the message
step's creation time for completion. Cron iterations and heartbeat messages leave the schedule active.

- Terminal Codex paginated history needs the database originator and CLI source to include its running turn. Keep the
  old-schema sidebar fallback, decode compressed rollout metadata as a stream, and bump the projection cache version
  when adding item types so existing history rebuilds instead of retaining dropped items (#17768).
- A Codex desktop chat without a live subscription can report Working while its history projection still ends at the
  previous turn. Verify the active continuation, desktop process, and recent activity in that turn before sending
  stored assistant text. Stopped turns can remain indexed as running. At the live preview limit, keep the newest
  text. The completed transcript uses the ordinary append path (#33662).

## Antigravity can defer task completions until the next turn (#25468)

A CLI exit can leave a finished reply and running task entries in the export. A restart or completion notice may
arrive only after a user resumes the conversation. Check the live owner before counting those entries as work.
Use the completed transcript for history and keep task outcomes tied to the native records.

## Antigravity keeps an error that ends a turn out of its export (#26936)

On a quota error (HTTP 429, `Individual quota reached` or `Third-party quota reached`) agy ends the turn about a second
after the input. The CLI shows `⚠ <message>` and `Error ID: <conversation>-<step index>` on its screen and logs
`agent executor error: …`. `transcript.jsonl` and `transcript_full.jsonl` skip that step index (agy 1.5.25–1.5.27), while
503 capacity retries are exported as `API error (attempt N)` steps. A turn with nothing after its input is therefore not
proof that the model returned nothing: read the screen's `Error ID` block before calling it empty, and accept it only for
the pane's own conversation and an index after the input.

## Antigravity's live steps and its export do not line up step for step (#35542)

While a turn runs, the companion builds its live steps from ACP updates: a tool call gets a synthetic
`live_call_<turn>_<n>` id, while the export names it `call_<line>_<n>`. Keep one `PLANNER_RESPONSE` step per model
response (`thinking`, `content`, and parallel `tool_calls` together, reserving each call's `GENERIC` result slot at
`step_index + 1 + callIndex` so out-of-order completions still align; #35572). Concatenate streamed text chunks arriving
across tool calls or in-flight sibling completions onto the open `PLANNER_RESPONSE` (preserving whitespace-only chunks
when continuing existing `content`), and reserve the optional `content` sub-index before `tool_calls` in `map.js` (with
`:tool-slots` in both CLI `historyOf` and Desktop `transcriptHistory`) so late post-tool text fills `#0`/`#1` without
overwriting an already-pushed `tool_use` ID in client `mergeItems`. Close `PLANNER_RESPONSE` (`status: DONE`,
`liveStep = null`) only once every known call on that step has a result: this keeps parallel siblings open on early
completion while opening a fresh step for consecutive thoughtless/textless tool rounds (ACP carries no model-response
delimiter). Flush deferred mid-turn steers only once the prior reply step is already committed (`completedReply`): an
incoming `agent_thought_chunk` closes the prior reply before flushing, while uncommitted `streamingText` ahead of a tool
call or text chunk stays intact until export (`publishSteeredInput`) because ACP has no response delimiter to tell a
steered continuation apart from the prior round's pre-tool narration or reply continuation. Keep live
`PERSONA_AUTONOMOUS_WAKE` at `nextStepIndex` (reserving a model-step gap only on unexported tool/thinking wakes and
allowing exact-ID wake notices to advance `seq` forward at handoff): text-only wakes with 0, 1, or 2+ `SYSTEM_MESSAGE`
steps and 1-notice thinking/tool wakes hand off without false `field=seq` rotations, while 0- or 2+-notice thinking/tool
wakes safely rotate because ACP does not expose the final system-message count before export. In `pendingReplaced`, match
earlier pre-tool narration steps strictly on `PLANNER_RESPONSE` with matching content (`matchesReply`, never `GENERIC`
tool results) and release stalled `waitForInput` or partial exports after the settle window so rewritten narration,
dropped steers, branch rewrites, and truncated tails still reach `projectedHandoff` and rotate history. When the export
replaces the live steps, match tool calls by pairing each live id with exactly one exported id, never by the literal id.
Any remaining shape mismatch moves items to other slots: that is a real divergence, and the history token has to rotate.
The rotation log names both kinds (`field=kind kinds=<shown>/<exported>`).

## Fold range reads carry the source history generation (#22899)

- Logical conversations read folded steps from the runtime when durable history is stale. Return `history`, `from_seq`,
  and `to_seq` on fold range reads, including reads served from a cached tail. When there is another page, keep all items
  from the same source record together and report the covered sequence so the next page can resume without skipping steps.

## Archived Antigravity replies can outlive the compact export (#23011)

A conversation can leave the recent-session list before Antigravity writes its full transcript.
Its durable history then has no listed revision to compare and no periodic sweep. On a read from a
reachable machine, an empty page before sequence one identifies the source generation. If it changed,
serve the requested item or page from the runtime and refill durable history from sequence zero.
Check the generation on each source page before recording coverage. Frozen segments keep their
pinned history. Text that quotes a truncation marker is valid message content.

## Incremental re-reads must replace a synthetic tail, not merge beside it (#26915)

A live synthetic projection can push `covered` past persisted history while the page reports `committed_to_seq`.
When the line is persisted it may keep its `seq` but get a new item id, so merging by id leaves both copies: the user
sees their message twice, and the first copy looks like a turn with no reply. An incremental read that starts at or
below the watermark (or continues such a read page by page) is complete for its range: drop uncommitted items in
`(max(watermark, from_seq), to_seq]` before merging, and let it settle the watermark once it reaches the tip. A live
push above the watermark and an empty answer change nothing. Never cache the synthetic tail as committed history: an
Android cache stores only the prefix up to the watermark, and a cache from an older build that holds two copies of one
user message is cut before that line so catch-up reads it again.
