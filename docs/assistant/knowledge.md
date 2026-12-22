# Knowledge base (`~/.persona/data`)

For Persona and the AI twin to "work in my place", they first need to know as much as I do: who is who, what each group does, where each project stands, and what concerns me.
This doc explains how Lark and email data become a knowledge base with **files as the primary store and a database as the index**, shared by Persona, the AI twin and Agents.
(Direction decided 2026-10-30: all data ultimately settles in `.persona`; files first, database for indexing; text retained 365 days, attachments 30 days.)
Since 2026-11-04 the knowledge base belongs to the manager (the assistant process `personad assistant`); since 2026-11-05 sources (connectors) also belong to the manager and feed the knowledge base in the same process (`server/internal/extmgr`, `docs/extensions/extensions.md` ("Who owns what")); see below.

## Who owns what

As part of moving hub business logic into managers (`docs/assistant/assistant.md` ("Boundary with hub")), the entire knowledge base moved into the manager (currently there is just one, the assistant):

- **The manager runs the knowledge base** (the component `server/internal/assistant/knowledge`, which reaches the rest of the assistant only through its `Host`, wired in `server/internal/assistant/knowledge_wire.go`; #22547): the engine (`server/internal/kb`: archiving, model-based compression and organization, indexing, timezone, people / groups / projects, attaching Moments posts to projects),
  its loop (every 2 minutes, or 5 seconds after a source has new data; its work runs in lanes, "Pipeline" below), and its state (files in the data directory, the `kb_entities` index table, `handles.key`; same layout as before, only the manager writes).
  The assistant's `kb_*` tools, knowledge base in live snapshots, and knowledge directory in the assistant directory's CLAUDE.md are local manager calls (no longer `app.call kb.*`).
- **Sources** (in the manager's `internal/extmgr` since 2026-11-05; the methods below are unchanged but now called directly in-process, without the bus; attachments also no longer have a 4 MB limit): data delivered by connectors and plugins (chat messages, posts…). The knowledge base asks sources (`app.call connectors.*`, data in and out):
  `connectors.archives` (which connectors to read now: signed in with "Include in knowledge base" on, their polling intervals, other archive names, attachment support; and those with documents / meetings / events),
  `connectors.changes` (a connector's changes since a cursor), `connectors.archive_media` (attachments for a message; when the manager is elsewhere, up to 4 MB, since one bus message must not occupy a slow link longer than a heartbeat; larger ones leave `[附件]` ("[attachment]") on the line), `connectors.items` / `connectors.doc_title` (documents, meetings, events). A connector declaring `history` also offers its older history, read-only: `connectors.history_chats`, `connectors.history` and `connectors.history_anchors` (`docs/protocol/connector-protocol.md` "History").
  **The manager owns the cursor** (`cursors/<connector>.json`, same file as before), which advances only after writing the data. For Moments posts submitted by plugin programs (`posts.*`, `archive.chats`), the hub first checks
  whether "Include in knowledge base" is on, then forwards them unchanged to the manager (`kb.posts_put`, `kb.posts_comments`, `kb.posts_pending`, `kb.archived_chats`).
- **iMessage archive disable**: each read is tagged with its source manager's generation. Before writing a page and its cursor, the assistant obtains a durable commit reservation for that generation; turning "Hand to Persona" off retires the generation and waits for already reserved pages to finish. A successful response therefore follows those commits and excludes late replies, including after an off/on cycle. Previously saved messages remain, and a later enabled round retries from the last committed cursor. The boundary covers archive ingestion, not in-flight read tools or a completed deletion.
  The manager stores outstanding reservation tokens in its settings and reloads them after an uncertain write before acknowledging cleanup. The assistant journals each reservation's token, generation and exact source/chat pairs under `archive-recovery/` before `Begin`, then advances its begin/settle/end stage. A replacement assistant reloads and retries those records before any new archive read: it aborts pre-admission work, settles an unfinished ingest only for the recorded pairs, or ends post-cursor work without replaying its write. An unreadable journal fails closed instead of looking like no work. A failed ingest can leave a journal that would publish messages during recovery, so its reservation remains held until the journal is settled. Retirement is signaled before waiting on reservation storage, even if the request later fails. A failed or cancelled off request may already have saved the off choice, but does not attest that an already admitted commit has finished; it returns an error until outstanding commits end or the reservation store is readable. If the saved switch cannot be read at startup, the source stays off and retries the choice on a settings refresh or later source pass. An uncertain release or journal recovery is retried on a later archive round. Reservations are not expired automatically: if their owner disappears before confirming completion and no recovery journal identifies the work, disabling can remain blocked for investigation rather than reporting a false success.
  New managers require the reservation protocol for iMessage; new assistants skip an older manager that does not advertise it. The guarantee assumes one authoritative source manager and writers that use this protocol: it cannot fence work already admitted by an older manager or independent source managers acting on the same data. Current production runs the source manager and assistant together; a synthetic bus relay exercises the remote call protocol, but the current hub does not route these connector calls between independent managers.
- **The hub itself no longer reads the knowledge base.** The extension manager reaches it through its own `kbAsk` (`server/internal/extmgr/kb.go`): deleting a source's data (`kb.forget`) and the extensions' public `kb.*` calls.
  Triage after an Agent's turn stops moved into the assistant (`docs/assistant/agent-work.md` ("Responsibilities")), which reads the project owning a directory directly; `kb.context` and `kb.projects` still answer on the bus, but nothing calls them now.
  Events seen by the hub are one-way: new source data (connector live events, enabling "Include in knowledge base", enabling "Hand to Persona" for "Information", `kb.kick`),
  and an Agent finishing a turn (before deciding notifications, `kb.agent_turn`, the project timeline entry).
- **Models**: the knowledge base uses the manager's model configuration (`kb.compress`, `kb.project`, `kb.items`, `kb.dedupe`, `kb.moments`, `kb.topics`, and `meeting.minutes` for meetings' minutes, defaulted by `kb.ai` in its `manager.json`),
  resolved at every call, all in one place, `assistant/knowledge/kb_model.go`.
- **Where data lives**: by default the manager is a hub child process on the same machine. Its knowledge base is the data directory's `~/.persona/data` (`kb_dir` in its `manager.json` can move it), and its `handles.key` is in its own directory, `~/.persona/managers/assistant/` (copied there once from `~/.persona`, [managers.md](managers.md) ("The built-in manager's own files")).
  Storage **follows the manager's `manager.json`**: its `kb` section (`enabled`, `text_days`, `attachment_days`, `extra_dirs`, and `ai` for the models; `docs/operations/config.md` ("manager.json")). Since 2026-11-06 the hub neither reads it nor hands it over in its handshake response (`docs/protocol/protocol.md` ("Handshake")), except raw, once, to a built-in manager it did not start (`legacy_config`, [managers.md](managers.md) ("Configuration"));
  a manager that runs elsewhere reads the `manager.json` on its own machine. With `enabled: false`, the manager does not open the knowledge base and its sources provide nothing
  (`connectors.archives` is empty; other source methods and plugin posts reply "The knowledge base is off for this manager"); source deletion does not ask the knowledge base.
  When hub.json sets `assistant.external` (manager elsewhere, `docs/assistant/assistant.md` ("Process")), the knowledge base is in **that machine's** data directory, and its `kb` section is in the `manager.json` there: the original `data/` on the hub machine stops updating.
  To continue using it, copy the entire directory, and the hub machine's `~/.persona/managers/assistant/handles.key` into the same place on that machine (or into its `~/.persona` before the manager first starts there; otherwise future identity-hint hashes will not match); `extra_dirs` refers to paths on that machine; the index table stays in shared Postgres and need not move.
  The app's knowledge API still goes to the hub, which forwards it unchanged; the interface stays the same. CLAUDE.md still calls it "the directory on the hub" (accurate when the manager is on the hub machine).
- **When it opens**: on the manager's first need (first loop iteration, tool call or request), requiring all three: the hub's `kb` settings have arrived (handshake),
  the user's timezone can be read (archives are placed in that timezone first, avoiding writes in another timezone), and the data directory lock (`data/.lock`, only one manager process writes at a time).
  Before opening: `kb_*` tools say "Not ready yet; try again later"; app APIs return `503 kb_unavailable`; plugin posts get the same error (resubmit next round); source deletion gets 503;
  Agent-finished entries wait in the manager (latest per Agent, at most 200) and are written once open. On disconnect from the hub, the manager closes the knowledge base and releases the lock,
  preventing a process the hub no longer recognizes (token replaced) from writing alongside its replacement; it reopens on reconnect. When the manager stops (its connection to the hub is no longer served), it closes for good: a call that comes later, such as a debounced timer firing while the process winds down, finds it not open, so it neither takes the lock back from the manager taking over nor writes into the directory (#5510). Changed hub `kb` settings (handshake after hub restart) trigger reopening with the new settings.
- **When the manager is disconnected** (restart, crash, newly started hub):
  - Archiving waits; **nothing is lost**: connectors redeliver by cursor (on return the manager reads from the last written position, reading every due connector in its first round); plugin post calls
    wait up to 30 seconds for the manager (plugins start with the hub, before the manager; manager restarts), then return `assistant_offline` if still absent; the plugin stops this round there and rereads next round;
    documents, meetings and events are reread normally next round (30 minutes).
    Agent-finished entries are **queued by the hub** (latest per Agent, at most 200) and sent when the manager connects. `kb.kick` is not queued (the first round after return reads anyway).
  - `kb_*` tools fail like the assistant's other tools; app `/api/v1/kb…` returns `503 assistant_offline`, "The assistant is temporarily unreachable; try again later";
    "Delete stored data", "Delete stored knowledge content", and `DELETE /api/v1/imessage/data` return the same 503, leaving the knowledge data undeleted (the connector / "Include in knowledge base" is already disabled; tap again);
    Inbox items are deleted normally (without waiting on the knowledge base). For a very large source deletion the hub waits up to 10 minutes.
  - The Inbox AI twin cannot start (the assistant is unreachable anyway); triage prompts carry no project name; the plugin's `/agent` cannot get chat context (503).
- **Timezone**: when opening (above), the knowledge base places archives according to the manager's stored user timezone (`timezone` in `assistant` settings; it does not open if unreadable), so restarting does not reorganize everything;
  every archive round rechecks it. If settings cannot be read (database did not respond), that round neither archives nor moves files.
- **Visible differences**: only those under "disconnected" above. The old connector interface the hub read one chat at a time (`connector.Chats`; no connector implements it since the Lark gateway path was removed)
  is no longer read; plugin posts never used it.

### Replaying the move out of the root package (#22547)

The knowledge base left `server/internal/assistant` as the first component (`docs/server/architecture.md` "The
assistant root package"). The move was made with the codemod `server/scripts/assistant_extract`, and
`server/scripts/assistant_extract/knowledge.map` describes all of it: the mappings, and a `stay` line for each of the
root's integration tests that did not go along. A draft written against the old paths replays it instead of merging
file by file:

1. copy `server/scripts/assistant_extract` and `server/internal/assistant/platform` from `main` onto the branch;
2. run the command in the header of `knowledge.map` (`rewrite` mode, from `server/`);
3. make the hand edits that header lists (the `Host` methods for the root's settings, to-dos, hub and extension
   grants, `module.go`, `hooks.go`, and `withKnowledge` in the root's tests);
4. rebase on `main` and drop what the replay already did.

The codemod's output is sorted, so two runs of the same command give the same tree.

## Deleting a connector's saved knowledge (#1836)

The connector settings actions `DELETE /api/v1/connectors/{id}/archive` and `DELETE /api/v1/connectors/{id}/data` share the same knowledge-base cleanup.
The former switches off knowledge ingestion; the latter switches off the connector and also removes its Inbox entries. They remove:

- Chats and people owned by the connector, including conversations filed under its declared `archive_sources`, with messages, attachments and summaries.
- Archived posts whose `source` is this connector, including their Markdown and metadata; the Moments index is rewritten from the remaining posts.
- Documents, meetings and events whose `source` is this connector, with their database index rows.
- References to the removed entities in projects, the connector's archive cursor and deleted chats' history-import state. Affected projects are marked dirty for rewriting from the remaining content.
- Knowledge points that came from the removed chats, or from project timeline lines the removal dropped ("Topics" below): a point keeps its other sources or goes, a topic left empty is removed
  (reported under `items` as `topics`, so its index row goes too), and a project whose timeline lost lines is distilled again from its remaining lines.

The deletion result and audit include `chats`, `people`, `posts` and `items` counts; the HTTP result also includes `inbox` (zero for archive-only deletion).
New connector ingestion records `connector` on chats and people and `source` on items; document links discovered in chats inherit the chat's connector.
These fields identify the writer separately from the archive namespace. Explicit ownership prevents one connector from deleting another's records even when their archive source names overlap.
For older chats and people without `connector`, the connector's own namespace and its unshared archive aliases remain usable for deletion; another registered connector's ID is never an alias for this purpose.
Legacy items without `source` are deleted only when `where` identifies a chat being deleted. Items without a known owner or source chat, posts without `source`, and legacy records under shared aliases remain saved because their writer cannot be established safely. Old timeline lines that identify chats only by a shared display name also remain; deleting those lines would risk removing another source's history.
Turning knowledge ingestion off stops items as well as conversations and posts (`docs/extensions/connectors.md`, "Settings › Connectors"). Re-enabling it lets the connector sync again from the reset cursor.

## Recordings (#3235)

Transcribed text from phone recordings (and watch recordings relayed through the phone) is synced by the phone via `PUT /api/v1/recordings/{id}` ([protocol.md](../protocol/protocol.md) ("Recording sync"), [recording.md](../apple/recording.md)); audio is not uploaded.

- One item per recording, keyed by the phone's UUID; each upload replaces the whole record, and a `revision` below the stored one is not written (out-of-order and replayed uploads retain only the latest). With `complete: false`, it is stored and searchable but no model is called.
- Recording revisions commit metadata, timestamped segments and rendered transcript together. Before replacing any of the three existing files, the store syncs a `.recording-undo.json` snapshot of their accepted bytes (including missing files for a first upload). Removing that journal after all replacements is the commit point. Failed uploads publish no index or change notification and attempt to restore the accepted files; equal revisions remain retryable.
- Detail, segment, reconciliation, search and summarization readers wait for active replacements and use a coherent accepted snapshot while a journal remains. Writable open restores pending snapshots before returning a store; a recovery error prevents opening or further recording metadata edits. Read-only open refuses an archive requiring recovery. Legacy directories need no migration, and the existing file paths and transcript links stay valid.
- Recovery assumes one writable store owns the archive directory. Individual file contents are synced before replacement and directory syncing is best effort where supported; subprocess interruption and replacement failures are tested, not arbitrary hardware or filesystem corruption. External filesystem readers must wait for writable recovery if a journal remains: raw files can contain unfinished replacements after interruption or failed restoration. The journal covers upload content, not a transaction with generated summaries, project links or the database index; that index remains rebuildable from files.
- For completed transcripts (`complete: true`) whose current revision has not been summarized, each manager round makes at most 3 model calls for them, newest first, failed ones included (same purpose as chat compression, `kb.compress`, prompt `prompts/kb/recording.md`). A recording whose summary failed waits 10 minutes, doubled with each failure in a row up to 6 hours, and the next one goes on; a new revision of it is tried at once (#4246; before, the first failure stopped the round and that recording was sent again every round). A paused model connection, or no model set up, stops the round without counting:
  produces a summary, one-line description, title (used if neither the user nor a calendar named it; a meeting's minutes then settle the title, and a recording still recording is named by `meeting.title` once it has enough text, [meeting-minutes.md](meeting-minutes.md) "Titles (#8873)"), tags and mentioned projects, written in the recording's language (else the owner's; [meeting-minutes.md](meeting-minutes.md) "How the hub generates them"); projects are linked normally (a "Recording · Title" project timeline entry). At most 24k characters go to the model (keeping the beginning and end).
- Retention follows assistant setting `recording_text_days` (#16412; forever by default, or 1–3650 days; independent of `text_days`): each round deletes directories and index rows whose start time predates a finite window; tombstones are kept for `recording_audio_days` (14 days by default, old name `recording_days`; forever with it), the window the phone keeps its copies for.
  A recording with minutes is **trimmed** instead (#3780): past a finite `recording_text_days` its directory keeps only `meta.json` (with `trimmed_at`), `minutes.json`, `minutes.md`, a meeting's `meeting.json` (its private mark and its room, which the manager deletes then; never searched, [meeting-minutes.md](meeting-minutes.md) "Upload fields") and the photos the minutes cite (their files in `attachments/`, their entries in `photos.json` and `photos.md`; [meeting-minutes.md](meeting-minutes.md) "Phase 3: photos"), and everything else (`segments.json`, `transcript.md`, `summary.md`, `live.json`, the other photos, a pending undo journal, which is restored first) is deleted; its index row stays. It is deleted like any other once it started before assistant setting `minutes_days` (forever by default: unset or `0`; otherwise 1–3650 days, never below `recording_text_days`, forever while the text is). With forever, retention never deletes these minutes; the user can still delete the recording and its minutes together. A trimmed recording is still listed, read and searched by its minutes; it takes no upload (`expired`), gets no summary and no new minutes, and its attendance is off. Tombstones keep the `recording_audio_days` window: the phone never uploads anything older (`server/internal/kb/recordings_keep.go`, `PruneRecordings`).
- `kb_list` / `kb_get` / `kb_search` and the app's Knowledge page gain the `recordings` category; `kb_get` includes summary, bookmarks and any transcription still retained (up to 12k characters). Recording content cannot be edited via `kb_update` (the phone is authoritative); only tags can change.
- A recording that is a meeting (`kind: meeting`, overlapping a calendar item, or minutes asked for) also gets structured minutes besides the short summary ([meeting-minutes.md](./meeting-minutes.md)): `minutes.json` and `minutes.md` in the same directory, from chunked calls to the Meeting minutes model (`meeting.minutes`, which follows Information processing until it is set apart; `kb.compress` before #7980, [model-config.md](model-config.md) "Meeting minutes and the in-meeting conversation (#7980)"), removed with the recording and kept past its transcript until `minutes_days` (above), returned as `detail.minutes`. `kb_get` prints them before the transcript, followed by where each action item stands (a suggestion, or its to-do open, done, cancelled or deleted); `kb_search` and the app search find them, and `kb_search kind=recordings` searches the recordings alone (finding a meeting by its title, the phone's calendar title or the matched calendar item's name). `kb_list` shows the start time of meetings and events as it does for recordings, and `kb_get` on a meeting or event lists the recordings matched to it.
- An all-day recording (`kind: day`, #4741, [day-recap.md](day-recap.md)) grows by appends (`POST /api/v1/recordings/{id}/segments`) and gets a daily recap instead of a summary or minutes: `recap_notes.json` (notes per hour of its clock, which go with the transcript), `recap.json` and `recap.md` (kept past the transcript like minutes), written by the knowledge base's own recap lane, pushed once a day and told to the evening routine; `kb_get` prints the recap and where its suggested to-dos stand before the transcript (`server/internal/modules/recording/writers/day_recap.go`, `server/internal/modules/recording/kb_day.go`).

### Recordings without the recording module

The recording module (`docs/architecture/core-and-modules.md` "Recording") can be switched off or left out of a build.
What it wrote earlier stays the user's: stored recordings are still listed, opened (`GET /api/v1/kb/recordings/{id}`,
`kb_get`: transcript, minutes, day recap, photo texts) and found by search, and their files are not touched. Their
tags, pinned facts and projects can still be edited, they can still be deleted (`DELETE /api/v1/kb/recordings/{id}`,
"App API" below), and retention (`recording_text_days`, `recording_audio_days`, `minutes_days`) keeps its schedule. What stops is everything that
makes new data: uploads, appends, transcription, minutes, titles, recaps and summaries. The writers of a
recording's minutes, recap, title, photos, audio and hub transcript are the module's code
(`server/internal/modules/recording/writers`); the knowledge base keeps the readers, delete, retention with the trim
and the recovery.

Stored photos are read through the same routes with or without the module: `GET /api/v1/recordings/{id}/photos` lists
them and `GET …/photos/{n}` serves an image. These are the knowledge base's own read-only routes
(`assistant/knowledge/kb_recording_media.go`, full credentials only), answering as the module's did before they moved. Photo
upload and delete are the module's. No route serves stored audio, with the module or without: the chunks of a
recording in flight are the module's input and stay on disk untouched.

A recording that was in flight when the module went (an upload not complete, minutes or a recap `pending`, a hub
transcription `live` or `finishing`) is shown as stored, with `paused: "module_off"` on its list entry and its detail.
The field is derived when the response is built and never written, so the module continues from the stored state when
it is back. It is absent with the module, on a recording that is settled, and on a read-only knowledge base.

## Extra notes directories (`kb.extra_dirs`)

`kb.extra_dirs` in the manager's `manager.json` lists user-maintained notes directories on the manager's machine (the hub machine by default), for example a git repo of facts, lessons and decisions synced by its own tools.
Without a kind filter, `kb_search` also searches `.md` files in these directories (skipping dot-prefixed directories such as `.git`); matching paths are absolute. The assistant's CLAUDE.md lists these directories
and tells it to read their AGENTS.md / CLAUDE.md before reading or writing. Persona does not write, sync or index them.
If an extra notes directory does not answer its initial read within two seconds, `kb_search` skips it and adds a `[skipped]` notice after the coverage header.

## Remote knowledge folders (`kb.remote_folders`)

Add a named source in the manager's `manager.json` under `kb.remote_folders`. Use the connected personal computer's machine ID and an absolute path or `~/` path on that computer.

```json
{
  "kb": {
    "remote_folders": [{
      "name": "handbook",
      "machine": "laptop",
      "path": "~/notes/handbook",
      "exclude_dirs": ["private", "projects/drafts"],
      "exclude_extensions": ["pdf", ".key"]
    }]
  }
}
```

In a private assistant or Agent conversation, ask to search the source by name. The `kb_folder_search` tool lists source names when called without arguments, or searches file names and UTF-8 text for a case-insensitive literal substring. Use a returned relative path with `kb_folder_read`. The tools report an unreachable computer and flag partial results when a search reaches its work limit or a read reaches 64 KiB. Files can change between search and read.

### Share project and topic notes with coding Agents

An Agent on a personal computer that Persona has linked to an open dispatched task can use `kb_agent_search` and `kb_agent_read` to look up notes the owner has shared, including notes from other projects. A fresh archive shares nothing. To publish a note, write a new standalone UTF-8 file named `agent-notes.md` (up to 16 KiB) in the existing `projects/<slug>/` or `topics/<slug>/` entry under the knowledge archive on the manager's computer. Use it for the parts of a project summary, timeline or topic that you would put in a coding Agent's prompt. Review the text and remove private quotes, people's names and source links before publishing. Generated summaries, timelines and topic points can contain those details and stay private by default.

The search matches a literal substring of the shared note or its entry slug. It returns paths for the read tool and indicates when it stopped at its work limit. The tools read the file in place, so updating or deleting it changes subsequent calls. Previously returned text remains in the Agent's transcript. The owner's rules take precedence over the task brief and yield to the owner's explicit decisions and approvals. If unsure, the Agent should stop and ask.

Owners who dispatch coding Agents can enable `assistant.agent_notes_dispatch` in `persona_settings`. A note can specify when to carry its full Markdown body:

```yaml
---
agent_notes:
  always: true
  repos: [example/widget]
  dirs: ["**/widget-*"]
---
```

The first message for an eligible `task_plan` or `agent_start` dispatch includes one block. It carries `always` notes first, then notes matching the final workspace's Git origin (a repository path such as `example/widget` or one prefixed with its host) or directory (including ancestor directories), and then notes named by project or topic slug in the optional `agent_notes` list on the start or plan item, together with the project note of the knowledge-base project the task's to-do is filed under (`project` on the plan item, or the to-do named by `agent_start`'s `todo_id`). Within each group notes follow path order. The dispatcher can name a note without frontmatter. The full notes share a budget of 8192 bytes (8 KiB) by default, including their headings and separators. Use `assistant.agent_notes_dispatch_bytes` in `persona_settings` to read or change the budget with owner confirmation. It accepts whole numbers from 1024 to 32768 bytes inclusive. The corresponding integer field in `GET` and `PUT /api/v1/assistant` is `agent_notes_dispatch_bytes`. Other notes appear in an index by path and title, using the slug if the note has no opening title. Whole notes that exceed the remaining budget appear in the index and count toward the omission notice. Every new dispatch reads the latest published files. When the index is not empty the block also says how to call `kb_agent_read` if the Agent's tool list does not show it: under tool folding it is reached through `persona_tools_search` and `persona_tool_call` (`persona_call` where only that is offered).

`assistant.agent_background_search` adds matching project and topic `summary.md` files to search. Turn it on only for Agents that should see generated summaries, which may contain details drawn from private sources. Search opens only project and topic summaries up to 16 KiB and never opens chat archives, people, mail, recordings, timelines, or source records. Each `kind: "background"` result includes its text, file modification time and a reminder that it can be outdated and ranks below the owner's rules. The read tool continues to read only published `agent-notes.md` files.

Both switches default to false and can also be changed with the corresponding unprefixed boolean fields in `PUT /api/v1/assistant`. With either switch enabled, eligible search responses also include `results` with `kind: "rule"` for published notes. The original `paths` array continues to contain paths that can be passed to the read tool. With both switches off, the response retains its original shape and dispatch adds no notes block.

Exclusions are case-insensitive. Directory paths are relative to the configured folder with slash separators. Extension exclusions match filename suffixes. The node skips symlink entries and applies its ordinary remote-file protections. The manager keeps no index or archive of these folders. Text returned to a conversation is subject to that conversation's normal history and model processing. Restart the manager after editing this configuration, and reconnect the conversation’s tools if they were already loaded. Removing an entry and restarting revokes subsequent knowledge-folder calls. The tools are off by default and unavailable when the knowledge base is disabled.

## Why files

- Files and grep are natural for Claude Code: the assistant, AI twin and Agents in herdr need no new API; `rg keyword ~/.persona/data` searches directly.
- People can read and edit directly too (an edited `summary.md` is treated as existing context on the next compression).
- Postgres holds only the index needed for sorting and filtering (`kb_entities`: type, name, importance, relevance, tags, path, updated time); it can be rebuilt from files if lost.
- The full-text search index is files as well (`.search/` in the data directory, "Search index" below): worked out from the files, built again from them when it is lost, and gone when they go.
- The manager keeps the decoded `meta.json` of chats and projects in memory (`kb/meta_cache.go`, #21982). An entry is
  used while its file has the same size, modification time and inode, so a file rewritten by the manager, another process
  or a hand edit is read again. Listing every chat or project then costs a `stat` per file instead of a read and decode.

## Directory layout

```
~/.persona/data/
  README.md                 # Directory guide (generated by the knowledge base), for AI
  chats/<chat id>/          # One directory per chat: Lark lark-<feedId>, mail mail-<account>-<other address>
    meta.json               # Name, type (dm / group / bot / mail), members, linked people and projects, tags, archive cursor
    messages/YYYY-MM-DD.md  # Full text, one file per day, appended to (imported history merged in); deleted after 365 days
    attachments/YYYY-MM-DD/ # Images, files; deleted after 30 days (per source: kb.attachment_days_by_source)
    summary.md              # Compressed context (AI-maintained, rolling updates)
    .receipts.json          # Receipt baseline: live-ingestion source/chat message IDs and original times (not searched)
    .receipts.log           # Optional receipt deltas (not searched)
    retention.json          # Retention ledger baseline: rules for lines decided by a rule other than the chat's usual one (not searched)
    .retention.log          # Optional retention ledger deltas (not searched)
    .ingest.json            # Pending live-ingestion recovery intent, removed after completion (not searched)
  people/<person id>/       # One directory per person: Lark lark-<userId>, mail mail-<address>
    meta.json               # Name, chats, linked projects, tags
    summary.md              # Who they are, relationship to me, recent conversations with me
  projects/<slug>/          # One directory per project
    meta.json               # Name, type (short requirement / long mission), status, members, related chats / docs / meetings / Agent directories
    summary.md              # Goal, current state, decisions with reasons/results/source times, next steps, risks, my role
    log.md                  # Timeline: append an entry for each update (date · source · one line)
    memory.jsonl            # Typed worker outcomes, decisions with reasons, pitfalls, and lessons from accepted tasks (todos.md "Lessons from accepted tasks"); provenance/time/supersession (not searched)
    .topics.json            # How far the knowledge points curation read the timeline ("Topics"; bookkeeping, not searched; a chat has one too)
  topics/<slug>/            # One directory per topic of knowledge points ("Topics" below, #3783)
    meta.json               # Name, one line, aliases, how many points, the projects and chats they came from, tags
    points.json             # The points (kind, text, reason, subtopic path, sources, date) and the candidates waiting to be merged; bookkeeping, not searched
    summary.md              # The points as Markdown by subtopic, written from points.json; searched
  docs/<id>.json            # Documents / meetings / events: title, link, time, tags, linked projects
  meetings/<id>.json
  events/<id>.json
  recordings/<uuid>/        # One directory per recording (synced from phone, #3235, "Recordings" below)
    meta.json               # Start / end, duration, language, source device, bookmarks, revision, transcription complete, tags, linked projects
    segments.json           # Timestamped segments (start / end in seconds from the beginning)
    transcript.md           # One line per segment, with clock times in the user's timezone; searched by kb_search
    summary.md              # Model summary after transcription completes
    minutes.json            # Meeting minutes (meeting-minutes.md): structured, each item at a transcript time
    minutes.md              # The same minutes as Markdown with clock times; searched
    live.json               # An attended meeting's live sentences and questions (meeting-minutes.md "Attending a meeting"); never searched or shown
    photos.json             # A meeting's photos (meeting-minutes.md "Phase 3: photos"): their bookkeeping (digests, deletions, the room's queue); never searched
    photos.md               # A line per listed photo: its number, clock time, caption, recognized text and the room's note; searched
    attachments/p<n>.jpg    # The photos themselves (or .png); never searched
  recordings/.deleted.json  # Deleted recording UUIDs (tombstones); late uploads within retention return 410
  cursors/<connector>.json  # A connector's archive cursor (bookkeeping, not searched)
  select/<chat id>.json     # The selection's mine-rule context of a chat between daily batches (not searched)
  history/                  # The history import's bookkeeping ("History import" below; not searched)
    state/<chat id>.json    # A chat's progress
    plan-<source>.json      # Which chats of a source to import and how
    anchors-<source>.json   # The owner's messages a searchable source found, by year
    status.json             # Each source's state, last call, slowdown, pause and stop
    run.lock                # One import at a time (file lock + lease with a heartbeat)
    STOP                    # There: nothing is read until a person resumes
    log-YYYY-MM-DD.jsonl    # One line per call, no contents
    log.key                 # The key of the log's chat hashes
    media-staging/          # Fetched page images kept across an aborted page's resume (#26616); bounded, TTL-pruned, rebuildable, excluded from backups
  .search/                  # The search index ("Search index" below): worked out from the files above, never searched itself
    manifest.json           # Which of the files below make up the index, and what it was built with
    seg-<n>.idx             # Segments: of each file read, its path, mtime, size and keys
    log-<n>.log             # The files read since the last segment was written
```

Beside the data directory, `kb-backups/kb-YYYYMMDDHHMMSS.tar.gz` are the backups taken before each history import run ("History import", "Backups").

## Tags

Every chat, person, project, document, meeting and event has three fields, generated by AI during compression and editable by people:

| Field | Values | Meaning |
| --- | --- | --- |
| `importance` | `P0` / `P1` / `P2` / `P3` | Importance: P0 critical (manager, core project, production incident), P1 important, P2 normal, P3 ignorable |
| `relevance` | 0–100 | Relevance to me: directly addressed / my responsibility → high; merely seen in a group → low |
| `tags` | String array | No preset list; AI generates 2–6 short terms, preferring existing tags (`kb_tags` returns existing tags and counts) |

A value the model writes that doesn't fit is dropped on its own, not with the rest of its answer. An `importance` other than `P0`–`P3` is ignored. A `relevance` written as a numeric string (`"80"`) or a fraction counts as that number, rounded. Anything else, including a number outside 0–100, is ignored and the existing score stays (`server/internal/kb/score.go`, #1099). Before this, a quoted score failed the chat's whole summary, a project's rewrite, a recording's title and summary, or a batch of up to 40 tagged items.

## Pipeline (manager background, `server/internal/kb`, loop in `assistant/knowledge/kb.go`)

The loop's work runs in **lanes** (`assistant/knowledge/kb_lanes.go`, #4247), each in its own goroutine, so a slow step in one (a meeting's
minutes, a slow model) no longer holds back the others. Every round (2 minutes, a wake, or 5 seconds after a kick) starts each lane
that is not still running; a lane that became due while it ran starts again as soon as it ends. The lanes are split by what they write,
so no two write the same files at once:

- **archive**: steps 1–5 below except knowledge points and minutes, one after another in the order given (the project rewrites see
  what the same run's compression made due): sources, compression, project rewrites, recordings' summaries and retention, duplicate
  projects and Moments links, item tagging, pruning. It writes chats, projects, people, recordings' summaries and items. The
  sources are read at every run. Compression, project rewrites and finishing projects look at every chat or project, so they run
  at most once a minute (`kbScanEvery`, #21952). They run again sooner only when the last run stopped at its cap with work left.
  A kick comes with every message a connector delivers, and on a large archive one such pass read tens of thousands of files.
  New messages are archived at once; a chat's summary, a project's rewrite or its finished state may come up to a minute later.
- **topics**: knowledge points (step 3b), two distill calls then two merges, two at a time (topics and their sources' marks, under
  the store's topic lock, a merge applied only while its topic is as it was asked about). Like the archive lane's scans, at most
  once a minute, sooner while a step used all its calls. The scan checks file metadata before reusing source marks, chat
  summary hashes, or project timeline entry counts, and skips checking a chat's summary during its 12-hour cooldown.
- **minutes**: meeting minutes from recordings ([meeting-minutes.md](meeting-minutes.md)), whose calls can take many minutes.
- **index**: the search index ("Search index" below; `.search/`, which only this lane writes). A run reads the files changed since the
  last one and calls no model; its first run on an existing archive reads every file, which is why it does not share a lane.

Before starting lanes a round only checks, quickly, that the knowledge base is writable and the user's zone readable;
moving the archive into the user's zone ("Time zones") is the archive lane's first step, so the loop never waits behind a
lane's writes. The steps' backoffs (a failed source put off, `retryWait`) live with the manager's knowledge base, not the
engine, so they carry over when the hub's settings change and a new engine is built; a lane already running finishes
its run with the engine it started with. Each lane run that called the model, or took longer than a round, logs one line: `kb: <lane> lane: <duration>, <n> model call(s),
<n> failed, <n> put off` (put off: a paused connection, "Upstream rate limits" in [model-config.md](model-config.md)). A call with
no model set up for it (no provider with a key for the step's purpose) is neither a call nor a failure: the lane logs
`kb: <lane> lane: no model is set up for <purpose> …` once for each purpose, and `kb: <lane> lane: a model answers <purpose>
again` once a call for that purpose gets an answer (a failed call is no answer) (#10435; before, such a lane logged "1 model call(s), 1 failed" every 2 minutes). While the
assistant is not connected, the knowledge base closes once no lane runs; a lane started goes on to the end of its run, as a round did.

After a lane run with a real model failure, the manager sends one P1 owner notice if a model use has been failing for
at least an hour. The notice names the uses still failing and shows the latest short error. New failing uses join the
same outage. An answer clears its use, as do six hours without a successful or failed call for that use. Paused,
unconfigured, and cancelled calls do not reset that clock. The outage ends once every use clears. The manager saves
the failure times and notice receipt in `assistant.kb_outage` so they survive a restart.

1. **Archive**: every 2 minutes (5 seconds after a Lark live event), inspect the 100 recently active chats in Lark's Messages list, reading only when the list timestamp is newer than the last archive.
   Fetch incrementally by cursor (`afterPosition`); a newly seen chat starts with its latest 100 messages. Append to that day's `messages/*.md` (dates and times in the user's timezone, see "Time zones" below).
   Download images / files / rich-text images to `attachments/<date>/` (up to 20 MB each), leaving `[附件](相对路径)` ("attachment; relative path") in the line; record Lark document links in `docs/`.
   Topic groups read only the newest topic page. Every 6 minutes, read new messages in each account's INBOX and eligible folders (the same selection as the assistant Inbox; 40 per page, at most 5 pages per folder per round; with multiple pages, take the newest first, then fill the middle page by page and continue next time if unfinished),
   reading at most 10 full bodies per round (summaries for the rest), into `mail-<account>-<other address>` chats. Cursors are in `cursors/mail.json` (per-mailbox UIDs, plus `<key>#v` for UIDVALIDITY,
   `#t` for the latest archived message time, `#f` / `#h` for unfilled gaps; on UIDVALIDITY change, restart from the newest page and only take messages later than `#t`; before 2026-11-03 it was `mail-cursors.json`, used as fallback when the new file is absent).
   INBOX keeps its account-only cursor key and its existing decimal receipt IDs until a change between two known, nonzero validity values is observed. Other folders use the account plus `:m:` and the unpadded base64url of the exact folder name as the cursor key. Their receipt IDs include that key, so one correspondent can have messages with the same UID in different folders.
   After that, `<key>#e` records an identity epoch, and IDs include the epoch, last known validity and UID.
   A retry keeps the same identity if ingestion succeeded before checkpoint publication; a further known change before publication gets a different identity.
   Each folder has its own cursor and epoch. An absent prior validity or a zero response cannot establish that a change occurred, so it does not start an epoch or reset the cursor.
   A cursor already advanced by an older version cannot reconstruct mail previously skipped by a UID collision. A rollback to an older writer is not identity-safe: it ignores the epoch and emits decimal IDs, and may advance the validity without recording the change. Do not run mixed-version archive writers against the same data.
   The existing later-than-`#t` filter and newest-page restart still limit recovery: same-second or older messages and an oversized renumbered tail are not guaranteed to be archived.
   Connectors (`docs/plans/plan-connectors.md`, implementing `connector.Archive`) read chats with new messages "since last time" by cursor every 10 minutes,
   with cursor `cursors/<connector>.json` and chat id `<connector>-<chat>`. Older history comes in separately ("History import", step 5).
   Source subscriptions (#2039) are read the same way, one archive per subscription with "Add to knowledge base" on (`connectors.changes` with the subscription's id, a cursor on its held items; [subscriptions.md](../extensions/subscriptions.md) "Destinations").
   - **GitHub**: only PRs / issues involving me (`involves:@me`, last 30 days initially), not entire repositories.
   - One PR / issue per chat, `github-<owner>-<repo>-<number>` (`kind` is `pr` / `issue`), in this order: description (starts with `【标题】`, "[Title]"); comments; reviews (`（review）批准了`, "(review) approved"); inline comments ("(file:line)…").
   - Bots are marked `(bot)`. Each entry is at most 4000 characters. Skip the round when the request quota is low.
   - Every chat carries the thread's state (`open`, `merged`, `closed`), and a merge, close or reopen adds one line (`（状态）已合并`, "(state) merged"), though no one commented ("Chat state and finished projects").
2. **Compress**: once a chat has 50 new messages or has been quiet for 10 minutes, send the old `summary.md` + new messages (up to 24,000 bytes, keeping the latest and cut at a message or line start, or inside a long line at a whole character when the next start would drop more than half of them) to a small model,
   producing a new summary (fixed sections: what this is / progress / to-dos and unresolved issues / about me), one line, tags, mentioned projects and people; write `summary.md` and `meta.json`.
   At most 8 chats per round, most relevant first. Direct-chat / email tags propagate to the other person; a person's `summary.md` is assembled from metadata and direct-chat context without a model call.
   When the model declines the batch (a `refusal` stop reason, e.g. a safety classifier), it would decline it again: the batch is marked covered without a new summary and the chat continues with later messages.
   Any other failure puts the chat off for 10 minutes, doubled with each failure in a row up to 6 hours (`compress_failures` / `compress_retry_at` in `meta.json`, cleared on success);
   a paused model connection, or no model set up for it, does not count: the chat stays due without a log line of its own, and the round's compression stops there (#10435; before, no model counted as a failure of each chat, put it off up to 6 hours and logged a line for each). Before this, a chat whose batch the model refused was sent again every round, every two minutes for days.
3. **Evolution (evo)**: merge projects mentioned in compression into `projects/` (names or aliases equal after stripping punctuation and case are merged; otherwise create), append progress to `log.md`
   and mark dirty. A chat the user holds to no project (`held_off_projects` in its `meta.json`, below) is not linked into any of them, nor are its people; its progress is still logged (before, it was linked again into every project it named that had not excluded it). Only aliases belonging to this project are accepted: names / aliases of other unmerged projects, single characters or two-letter abbreviations, and generic terms are rejected; at most 12 automatic aliases per project
   (#2546: previously, several projects accumulated hundreds of aliases after a week and crossed into each other). Manual aliases from `kb_update` have no limit; `remove_aliases` deletes them. If several unmerged projects match a name,
   exact names outrank aliases; ties use most recently updated, not directory order.
   Aliases collected before these rules are pruned when the knowledge base opens (`PruneProjectAliases`): another unmerged project's name or slug, the project's own name, repeats, generic ones,
   and everything past the first 12 go; names of projects merged into it (directly or through another merged project) stay and do not count. An alias two unmerged projects share stays on both (whose it is cannot be told),
   and projects whose aliases are locked (set by hand) are not touched.
   Rewrite dirty project summaries, at most 3 calls per round with failed ones counted (#4246), each from the old summary + latest 40 timeline entries + bounded `memory.jsonl` records + summaries of up to 8 related chats, the most recently summarized (`compressed_at`; before #15308 the first 8 linked, so a project with dozens of chats read where it started); a failed one waits like a chat whose compression failed. Person / chat / project associations are written into each
   `meta.json` bidirectionally. Long-term projects (`long`) never revert to short-term.
   The memory input has at most 5 outcomes, 5 effective decisions and 3 pitfalls, newest first by kind. Each decision keeps its reason, the outcome matched by its durable record ID (never the legacy turn/item tuple), source time and verification; distinct conflicting IDs stay separate, and missing fields stay unrecorded. `summary.md` has a fixed **Decisions and reasons** section. The exact memory records join the frozen-input commit guard and freshness evidence, so a change during the model call cannot commit a stale summary. For freshness, each bounded record's ID and content hash are compared with the summary's recorded cutoff; new or changed records contribute to the existing uncovered-evidence review count. A `memory.jsonl` with no usable records (missing, empty, malformed or unreadable) adds no memory block, creates no file and needs no migration; the old summary/timeline/chat input is unchanged.
3b. **Topics** (#3783, `kb/topic_distill.go`, `kb/topic_merge.go`; "Topics" below): in the topics lane, at most 2 distill calls (new timeline lines or a changed chat summary → candidate
   knowledge points) and 2 merges (a topic's candidates folded into its points) per run, two calls at a time, while `assistant.kb_topics` is on.
3c. **Daily tidy of topics** (`assistant/knowledge/kb_organize.go`; "Daily tidying of topics (Labs)" below): in the organize lane, beside the topics lane, once a day after the user's day is over,
   while `kb.organizing` is on (off by default): new points under the subtopics a topic has, small subtopics folded, new topics filed under a parent.
3d. **Rewrite pacing** (`kb/pacing.go`, `assistant.kb_rewrite_pacing`): each step that rewrites a summary also waits its own
   time since it last wrote, so the news that comes in meanwhile is folded into one later rewrite. Before it, the steps had only
   triggers and one busy chat ran the chain (compression, project rewrite, distill, merge) end to end several times an hour; an
   owner's hub rewrote 81 chat, 85 project and 57 topic summaries in a day.
   - A chat compressed less than `chat_min_interval` (3h) ago waits while fewer than `chat_min_lines` (50) new messages wait;
     50 or more compress it at once, as before. A summary is read as context; the messages themselves are read live.
     A compression reads the pending messages oldest first, whole minutes up to one call's 24 KB (`kb/compress_window.go`), in
     time order rather than file order, since a late message is written after newer ones: a chat with more, such as long
     messages that waited out the interval, is compressed in as many calls as it takes, so each is read once. The calls go on
     at once (`compress_more`) only through the backlog there was when the first read (`compress_until`); messages that come
     meanwhile wait for the pacing. A late message or a reaction to an old one reopens the coverage back to its minute, and
     the next compression reads again from there, skipping nothing. A chat's first compression reads the newest of its recent
     history, and a single minute longer than one call its newest part, as before. A compression that loses the race with
     messages archived while it runs leaves them pending and is due again once the chat is quiet or 50 more came
     (`compress_raced`), not at every round of a burst; duplicates removed later take their count off it too.
   - A project rewritten less than `project_cooldown` (4h) ago stays dirty; every mark inside the window is one rewrite at its end.
     `rewritten_at` in its `meta.json` keeps the cooldown across restarts, as `dirty` keeps the mark. A `kb_update` (or
     `PUT /api/v1/kb/projects/{id}`) with `refresh: true`, the owner's request (the assistant asks on their behalf), sets
     `refresh_asked` and the next round rewrites it whatever the cooldown, as it does every project a forgotten source touched
     and the projects the owner merges or unmerges. Others may not: an extension's token gets 403, a conversation that writes
     to other people (the Inbox's, Lark `/agent`'s) or a Lark private-DM visitor's full session gets an error (its start
     notes the visitor with its origin; what it or an outward conversation opens with `conversation_new`, or schedules with `schedule_followup` or `schedule_routine` (the task keeps the note, which an app's edit cannot change, and gives it to the conversation a run starts; a task of the owner's it changes gets the note and lets go of the owner's conversations its runs went on in), is noted too, also in its first turn before its start notes it, so it holds
     for the conversation's life; while the origins cannot be read, no conversation may ask), and a
     reference-only project, which has no summary to rewrite, refuses it; their merges and unmerges (an extension's `merge_into` through `kb.extension_update` too) only mark
     the projects, and the background writers' log lines (Agents' turns, to-dos' outcomes) wait for the cooldown. Only a
     rewrite clears `refresh_asked` or moves `rewritten_at`. A background pass can also clear `dirty` without a model call
     when the last generated summary and its effective inputs still match. The comparison ignores empty chat links,
     adjacent identical timeline lines and changes in the global tag suggestions. The timeline itself stays intact.
     A change in time, source, state, writing instructions or summary requires a rewrite, as does an explicit refresh.
     Older summaries without an input fingerprint follow the usual rewrite path. A writer never lowers a mark (except to retire the
     project: ignored, merged away), and raises one it set itself, or one its copy holds when that copy was read after the
     last rewrite: a copy read before it carries marks that rewrite took in, so writing it back brings back neither a refresh
     nor a rewrite. A rewrite that finds the project changed while the model wrote leaves the marks for the next round.
   - A project distilled to the end of its timeline less than `distill_cooldown` (6h) ago waits; a pass its input cap cut short goes on
     at once. Chats are distilled at most every 12 hours, as before.
   - A topic's candidates are merged once `merge_batch` (20, half of one merge call's 40) wait or the oldest has waited `merge_wait`
     (12h); `waiting` and `waiting_since` in the topic's `meta.json` say so. A topic written before them merges as before.
   Nothing is dropped: the marks (a chat's pending count, a project's dirty flag, a topic's candidates) stay set and persisted until
   the step runs and has read what they cover, and every wait ends. The document is read every five minutes; a field left out takes its default, and `0s` waits
   (with `merge_batch` 1) wait for nothing, as before pacing. A synthetic busy day (`TestPacingBusyDayReplay`: 1,012 messages in 12 chats about
   4 projects) went from 200 compressions, 197 project rewrites, 81 distill calls and 79 merges to 73, 21, 52 and 11, counting what
   waited past the day until everything settled.
4. **Documents / meetings / events**: every 30 minutes read Lark calendar (yesterday through 8 days ahead, busy events) and the latest 30 meetings, fill titles for 10 documents (first line of Markdown export),
   and send new or changed items to the model in batches of 40 for tags and project links, at most 3 calls per round; items left over are tagged in the next rounds without reading the sources again.
   The items of a batch whose call failed wait like a chat whose compression failed, and the next batch goes on; an item whose title, time or place changed since is tried at once (#4246; before, tagging had no per-round limit and the same failing batch was sent every half hour).
5. **History import**: the live archive only reads forward from each connector's cursor, so a chat's messages from before it began come in through a separate import
   ("History import" below). The old backfill (`Engine.Backfill`, a few pages backwards per round for the most relevant chats) no longer ran once the knowledge base moved into
   the manager and has been removed; `oldest` / `backfill_done` in old `meta.json` files are still read and otherwise ignored.
5b. **Moments** (2026-11-01, provided by the Lark plugin, formerly hub kb_moments.go): my posts and posts involving me in notifications each become `moments-<post id>` chats, with the body as the first message
   and comments afterwards (incremental by time), compressed, tagged and linked normally. All comments are read initially, so no backfill.
5c. **All Moments** (2026-11-01, provided by the Lark plugin, formerly hub kb_moments_crawl.go; `kb/moments.go`, off by default): every 30 minutes page through each tab (recommended + categories),
   storing one post per `moments/posts/<id>.md` (body + all comments) and `<id>.json` (author, category, likes, comment count, whether it involves me),
   one line per post in `moments/index.jsonl`, latest round stats in `moments/stats.json`. **Archive only, no model calls**; posts involving me also remain normal `chats/moments-<id>` chats.
   - The API sorts by popularity, not time. Each round reads the top `head_pages` (3 × 50) of each tab for new posts, stopping on a page with neither new posts nor changed comment counts;
     then reads `pages_per_tab` (10) from the previous stopping point. At the bottom, mark the tab finished (`moments/tabs.json`; invalid page tokens restart from the top).
     A post counts only on its first sighting in a round. This approaches full coverage over time but does not guarantee no omissions.
   - First round measured (2026-11-01): 12 tabs, 114 pages, 190 requests, 3 minutes 24 seconds, 5073 posts, 9.2 MB (comments read for only 76 posts).
   - Comments: reread only if the count changed (or never read), new posts first, at most `comments_per_round` (150) posts per round (posts without comments consume no slots); remaining ones continue next round. Requests are spaced by `delay_ms` (300).
     Stop the round on rate limiting (429 / rate).
   - Search (`kb_search`) ranks these posts alongside other original records in mixed searches. Expire posts by `text_days`.
   - Switch: the Lark extension's `moments_crawl` setting (`docs/plans/plan-extensions.md`); the old `"kb": {"moments": {"enabled": true, "interval_minutes": 30, "head_pages": 3, "pages_per_tab": 10, "comments_per_round": 150, "delay_ms": 300, "max_days": 365}}` in `hub.json` is no longer read.
     It reads company-wide Moments with your account, so it is off by default.
   - **External posts** (#1444): post archiving is generic; any connector declaring `archive` can write through connector protocol `posts.put` (`docs/protocol/connector-protocol.md` ("Knowledge base")),
     with `posts.pending` listing posts whose comments need rereading (submit through `posts.comments`). Posts record source (`source`) and feed name (`feed`, used in archive titles); other connectors cannot overwrite them.
     The archive remains under `moments/` (`GET /api/v1/kb/moments/{id}` unchanged). Indexing, daily text-retention cleanup and project linking ("Project Moments" below) belong to the knowledge base (manager); the hub only forwards plugin submissions.
     Once the plugin takes over the Lark connector, hub crawling stops and the plugin crawls (paging state in its own data directory; on first takeover it pages from the top, with existing posts merely "seen");
     posts involving me are archived normally by the plugin into `moments-<id>` chats (manifest `archive_sources: ["moments"]`), initially reading each post's knowledge-base position through `archive.chats` before continuing.
   - Only the last year (requested 2026-11-01, to avoid overloading upstream): posts before `max_days` (default 365, or `kb.text_days` if shorter) are not stored
     and their comments are not read. A full page older than a year marks the tab `done`; subsequent rounds only read its head pages for new posts. The feed is popularity-ranked, not strictly chronological,
     so stop only when the **whole page** is old; mixed pages continue normally. Clean archives older than `max_days` once daily.
6. **Cleanup**: once daily, delete `messages/*.md` older than 365 days and `attachments/*` older than 30 days (days configured in the `kb` section of the manager's `manager.json`;
   attachments by each chat's source when `kb.attachment_days_by_source` names it, `Engine.AttachmentDaysFor`). With the selection, each line is kept its own rule's days
   ("Selection" below, `Store.PruneSelected`); with every `days` null that removes exactly the same files.
   Messages outside text retention are never written: initial chat archives, initial email ingestion and imported history all stop at midnight on the earliest retained day (`kb.Engine.textCutoff`,
   using the same `text_days` as cleanup's `Engine.Prune`),
   otherwise another initially archived chat writes expired daily files again after cleanup (observed in production 2026-11-02: 47 returned 6 seconds after deletion).

### Connector replay and recovery (#1343)

Live connector batches go through `Engine.Ingest`. A nonempty `SourceMessage.ID` is a stable identity within the exact source and chat, recorded in that chat's
`.receipts.json` baseline and `.receipts.log` deltas. `Position` is a pagination token, not an identity. Repeated or reordered IDs add no line and change neither `messages` nor `pending`; distinct IDs
with identical timestamp, sender and text remain distinct. The archive is append-only: the first durable version of an ID wins, so redelivering an edited source
message does not update its old text or attachments. Sources that need to archive revisions must give those revisions distinct IDs.

Ingestion installs `.ingest.json` before changing the archive. Version 2 holds complete intended day contents, chat metadata including both counters, and the batch's
receipt and retention ledger assignments. It flushes the log appends and atomically replaces the day and metadata files. Recovery can repeat the same assignments and
file replacements, and still completes version 1 intents containing full snapshots. The logs are folded into the baselines when they exceed the larger of 256 KiB and
one tenth of their respective baselines, during daily pruning, and when the manager releases the archive. A writable `NewStore` finishes pending intents before
returning. `Ingest`, history, compression, archive metadata updates and hand edits
of a chat (`kb_update`, the app) also recover before reading counters. A hand edit reads the chat again under the same chat lock and changes only the fields the user
set, so it never writes back older counters, cursor or last-message time over an ingest that ran meanwhile. Until recovery succeeds, other writes to that chat refuse to overwrite the pending snapshots, timezone conversion waits, and cleanup
keeps the files. A read-only open refuses an unfinished intent because it cannot repair it. Remove the filesystem obstruction and retry the operation or reopen
the writable store; retain the intent for recovery. The directory has one owning writer, with concurrent callers serialized by the Store's locks. Operations needing
both persistence locks acquire metadata before message files, matching project commit's frozen-input check when it reads the timeline.

Receipt and retention readers apply newline-terminated delta records with the baseline's `gen` in order, treating an omitted baseline `gen` as zero.
Each delta sets the supplied entries. A full replacement advances `gen` before removing the old log. Ingestion continues to write complete snapshots.

The connector checkpoint advances only after every batch on its page succeeds, using atomic replacement so a failed replacement preserves the previous cursor.
A failed later batch, an interrupted ingestion, or failure between ingestion and checkpoint can therefore replay a page without adding any already receipted ID.
This transaction covers archive text, identity and chat metadata; people/document indexing and change notifications remain derived, best-effort work. A replay
refreshes the chat's database index from its durable metadata. Compression compares both the latest timestamp and pending count before clearing work or advancing
its coverage boundary; distinct IDs arriving during a model call can share the same timestamp or minute. A refusal uses the same snapshot gate: it settles an
unchanged batch without a summary, but leaves concurrent work pending and eligible without adding a refusal cooldown. Ingesting a new ID in a previously
settled minute moves coverage back to that minute so later processing can read it. Other model failures retain their backoff; paused or cancelled calls do not
settle pending work.

New attachment filenames use a full SHA-256 digest of the raw message ID, plus the attachment index and bounded extension, under `attachments/<day>/messages/`.
The separate subdirectory also protects old filenames that happen to resemble the new hashes.
This avoids the older sanitized-name collisions from punctuation, case-insensitive filesystems and truncated long IDs. Distinct raw IDs cannot overwrite each
other's saved attachment through those filename collisions. Missing IDs use a fresh random filename per attachment, preserving append behavior without inventing
a durable source identity. Existing filenames and Markdown links stay untouched; a known receipted ID skips downloads on replay, including after restart. The
first newly receipted delivery from a legacy unreceipted archive may create a new hashed file alongside its old file; it does not overwrite or relink that old file.
Attachment retention still deletes the same day directories.

Compatibility is explicit: messages without IDs keep the previous append behavior, and a retry may append them again; a `Position` or text hash cannot safely
invent an identity. Existing Markdown has no IDs to reconstruct. The first newly receipted delivery can therefore repeat an older unreceipted line with matching
text. Direct `AppendMessages` writes and imported history keep their existing behavior and do not reconstruct live receipts; history's formatted-text matching
remains described below. No public message wire fields or Markdown line format change. Receipts expire with their original text day during pruning (original
instants keep them correct across timezone changes). Pruning does not decrement `messages` or `pending`, matching existing behavior. Forgetting a source removes
its entire chat directories, including receipts and any completed recovery state, so importing it again is allowed.

### What sources report for the selection (#1523)

Which chats and documents the knowledge base keeps is decided by one selection config with priority rules (the issue has the design). The rules read only what the
connector reports (`docs/protocol/connector-protocol.md` "Chat flags and document signals"): a chat's kind (dm, group, bot, official, system; a non-chat source's other kinds such as mail, issue, pr or subscription match no kind rule) and the
owner's flags `bot` (the other side is a bot/app/agent regardless of kind), `muted`, `collapsed` and `done` (`kbwire.SourceChat` on every `archive.changes` batch, `connectorwire.HistoryChat` on every `history.chats` entry; both carry `bot`), a message's
`mine`, `mentioned` (the owner by name) and `mentioned_all` (an @all, which counts only with the mentions rule's `include_all`), and its `sender_type` (`"user"` / `"bot"` / `"agent"`; empty when the source does not report the class, `kbwire.SourceMessage.SenderType` on archive batches and history pages), daily batches and history pages alike; a document's `signals` (`mentions`, `comment_mentions`, `authored`, `viewed`; `kbwire.Item.Signals`, kept with the item as the source last reported them). A connector that does
not report one never matches its rule; an unreported `sender_type` is treated as a human sender (fail open) so a source that has not adopted the field can never drop a real person's mention.

### Selection (#1523)

`server/internal/kb/selection.go` is the selection document (`kb.Selection`: `messages`, `docs`, `items`, `history`, the JSON of #1523), with its validation
(`selection_validate.go`) and its evaluator for messages and documents (`selection_messages.go`, `selection_docs.go`), pure and table-tested (`selection_test.go`
covers every example of the issue). `kb.Defaults()` is what a missing document means; `Validate` / `ParseSelection` refuse
unknown fields and rule names, an `order` that does not hold every rule exactly once, `days` / `attachment_days` / `back_days` outside 1…36500 (null is fine),
`context` outside 0…200 on `mine` or `mentions` (it is refused on every other rule), `include_all` and `ignore_bot_senders` on a rule other than `mentions`, per-source overrides
(`messages.sources`, and any `sources` nested inside a `history.<source>.messages` document) with an illegal/empty source key, an unknown rule name or a rule field out of bounds, and items without a source, a kind (`chat` / `doc`) or an id, twice, or stored without being read.
Each `history.<source>.messages`, when present, is a complete `messages` document validated by the same shared `validateMessageRules` as the top level, including its nested per-source overrides.
The manager hands the document to the engine (`Engine.Selection`); an engine without one keeps everything as before.

- **Per-source rule overrides (G1, #23939)**: `messages.sources` is `map[source]map[ruleName]MessageRule` (JSON `sources,omitempty`, e.g. `sources.<source>.<rule>`; absent in every older document). The flat map of maps adds no new exported record type to the frozen `internal/kb` domain baseline. A source key is a connector id or one of its manifest `archive_sources` (`^[a-z][a-z0-9]*$`, the same namespace as `items[].source` and `history`). Each named rule is a complete rule value for that source with the same fields and bounds as the global rule; every evaluation and retention read resolves it through the single `Selection.EffectiveMessageRule(source, name)` (override first, global otherwise), including the mentions `include_all`, the mine `context` (`Selection.MineContext(source)`), rule days and the retention ledger. The priority `order` stays global and cannot be overridden per source. An override changes only that source: the default document has no `sources`, so old `selection.json` files parse, validate and evaluate as before; the manager's tidy drops empty source/rule maps. The Web editor (Settings → Knowledge selection) has a per-source section that reuses the existing rule controls and seeds each rule from its effective value; the other clients keep editing the global document and preserve unknown `sources` JSON losslessly (Android's whole-document save and the iOS unsupported-document guard already treat unknown fields opaquely).

- **Web settings** (#2217): Settings → Knowledge selection targets an explicit manager independently of the chat switcher. Item overrides always precede the movable priority levels. Rules can share a level, split into a separate level, or move up/down. Chat candidates carry their source and chat id; document overrides use the original source/id from the selected document metadata, never its KB filename or display name. Failed/unsupported reads enable no save. Manager and credential changes retire pending work, and observable `kb_selection` events block dirty drafts until an explicit reload. Android's Settings › Knowledge Selection uses the same optimistic fresh-read/whole-document PUT without a page Save and preserves unknown JSON losslessly; its compact rows, level menus and unsupported-document notice are in `docs/android/android.md` ("Knowledge selection"). Android reloads for an observable `kb_selection` event only while idle (neither loading nor saving) and defers one that arrives while busy; a selection GET 404 hides its Settings entry and search result, while a PUT 403 latches read-only controls with one explanation. Whole-document PUT has no revision precondition: neither the web's warning nor Android's fresh read makes the sequence compare-and-swap, so a write between GET and PUT can still be overwritten. Turning a rule off stops new writes; blank document days do not introduce default pruning. The Web page also edits `messages.sources` per-source overrides (#23939): choose a chat-history source and adjust its nine rules with the same controls (each rule is seeded from the effective global value); reset one rule or the whole source to the global rules. The priority levels remain global.

- **Storage and API** (`server/internal/assistant/knowledge/kb_selection.go`): the manager keeps the document in its settings table under `kb.selection` (as the workflow
  board's switch), so every client and process agrees; the Web app edits it in Settings → Knowledge selection (#2217), and `kb_history_plan` keeps its existing import controls. The Web editor preserves the whole loaded document, including history and optional rule fields. The iPhone and iPad edit it in Settings › Knowledge Selection (`docs/apple/ios.md`, "Knowledge selection"): each change is applied to the document as the hub has it at that moment and saved at once, a document with a version or field the app does not know is shown as unsupported instead of being replaced, and a per-item setting is picked from the chats and documents already in the knowledge base (their `source` and `source_id` / `id`), so a chat of a source without `history_chats` can get one too. Android edits it in Settings › Knowledge Selection (`docs/android/android.md`, "Knowledge selection"), preserving the complete raw JSON document, including unknown fields and rule names, across its immediate whole-document saves. `GET /api/v1/kb/selection` is the document (the defaults when none was saved);
  `PUT /api/v1/kb/selection` takes the whole document, validated as above (400 with what is wrong; 403 from a read-only device), stores it, puts it in force at once
  and tells the apps (`kb_selection` event); `GET /api/v1/kb/selection/candidates?source=<connector id>` lists the source's chats (`connectors.history_chats`: id,
  name, kind, flags, estimate, the `source` a per-item setting names, the setting itself, and what the selection reads of it: `whole`, `personal` or `none`). While the
  history import runs or is stopped, the candidates come from its plan's list instead (`cached: true`), so the paced import is never interleaved with another call.
  `GET /api/v1/kb/selection/sources` (K2b of #16266) is the manager's authoritative list of the sources the picker can add: `{available, reason?, sources:[{id, history_anchors?}]}`
  computed from the same `connectors.archives` projection the driver's chat listing checks (a source is advertised only when its archive is in the knowledge base and it declares
  `history`), sorted by id. With the knowledge-history module compiled out or switched off the answer is `available: false`, `reason: "history_unavailable"` and an empty list, so
  Web and Android show the no-sources state instead of listing connectors whose candidates call would 404. Both clients read the advertisement when the hub sends it and keep today's
  `GET /api/v1/connectors` `history`-capability filter (scoped to the selected manager) when an older hub answers `404` or the read fails; the connector roster still supplies names.
  Listing refreshes the names of per-item settings by their ids, so a renamed chat keeps its setting and shows its new name. The engine reads the document through
  a cache refreshed on every PUT and every five minutes; a read that fails keeps the document read before for another minute before the database is asked again.
  A document that cannot be read and never was (no database, an outage at start) never means the defaults, which would drop what a chat sends: until it reads,
  `kb.KeepEverything` stands in (every rule on, null days, how everything was kept before the selection). It is a stopgap (`Selection.Stopgap`): nothing is
  pruned under it (a line kept longer than `text_days` must not go because the document did not read), the history import waits with its approval kept
  (`selection_unavailable`), and `kb_history_plan` / `kb_history_resume` refuse to list, change or approve until it reads.
- **Kinds and the chat-domain boundary (G2/G3, #23939)**: the five chat kinds are `dm`, `group`, `bot`, `official`, `system`. Every path resolves a reported kind through the one `kb.NormalizeChatKind(kind, chatDomain)` rule (`ChatFacts.EffectiveKind`): a known kind passes through; an empty or unrecognized kind from a **chat-domain source** — a connector declaring the `history` capability (the archives projection's `History` flag, wired to the daily `Source` via `kb.ChatDomainSource`) or a built-in chat module, and every history-plan/checkpoint fact (`ChatDomain: true`) — normalizes to `group`, fail closed exactly as the history import always did (the default `group` rule is off; the personal `mentions`/`mine` levels still apply). A kind of a **non-chat source** (`mail`, `issue`, `pr`, `subscription`, …) passes through unchanged and stays outside the selection: daily ingestion writes everything for `text_days` and notes no rule, the history write keeps a chat already filed with such a kind on that durable contract, and pruning keeps every line of it no ledger entry names for `text_days`. A chat the import finds by search alone, not filed yet (the plan's synthetic `unlisted` kind), is chat-domain and judged as a group. The `bot` fact is now reported on both paths: `kbwire.SourceChat.Bot` (every `archive.changes` batch, schema `ConnectorArchiveChat.bot`) is propagated by `ChatFactsOf`, exactly as `connectorwire.HistoryChat.Bot` already was for `history.chats`; the `bot` rule matches `kind: "bot"` or `bot: true`, and a bot-flagged dm/group is excluded from the person-dm/plain-group matches. A connector should still report bot chats with kind `bot` in both shapes.
- **Priority** (the default `messages.order`; a per-item setting always comes first):

  | Priority | Rule | Matches |
  | --- | --- | --- |
  | 0 (not movable) | per-item setting | every message of that chat |
  | 1 | `mentions` | a message that mentions the owner (an @all too with `include_all`); bot/agent senders are not mentions when `ignore_bot_senders` is on |
  | 1 | `mine` | a message the owner sent, and the `context` messages before and after it |
  | 2 | `dm` | a direct chat with a person |
  | 3 | `group` | a group that is not muted, collapsed or done |
  | 4 | `bot` | a chat with a bot, an app, an AI agent |
  | 5 | `official` | an official or service account, a system account |
  | 6 | `muted` | a muted chat |
  | 7 | `collapsed` | a folded chat |
  | 8 | `done` | a chat marked done |

  With the defaults (`mentions`, `mine`, `dm` on, the others off) daily ingestion keeps direct messages, the owner's own messages with 50 on each side, and
  mentions of the owner; a plain message in a group is no longer written. Documents: `mentions` and `comment_mentions`, then `authored`, then `viewed`, all on.

- **History-only message rules** (`HistorySelection.Messages`): a `history.<source>` entry may carry a complete `messages` document (same `order`/`rules` shape and
  strict validation as the top level). When it does, the history import plans the read (`Need` → `Selection.HistoryReadChat`), builds its anchor windows, runs the
  backward filter and writes the batch (`Engine.WriteHistory` with `HistoryWrite.Selection` set to `Selection.HistoryView(source)`) all against that source's view,
  while daily ingestion keeps using the top-level `Selection.Messages` untouched. When the field is absent the history view inherits the daily rules exactly, so older
  documents and plans behave as before. Per-chat `items` stay shared between the two views and keep their precedence over the rules. `mentions.context` (0…200) sets
  the messages read on each side of a mention anchor; a nil context means 0 (the mentioned message alone, the historical behavior), unlike `mine.context` whose nil
  keeps the 50-message default (`Selection.MentionContext`). `ReadPlan.mention_context` is part of the approval fingerprint (the `historyconsent.Read` value and the
  plan record's `mention_context`, expand-only): growing it is a widening (`ReadPlan.Wider` / `Read.Wider`) that revokes the source plan's approval and asks the owner
  to confirm again, symmetric to growing `mine` context. `kb_history_plan`'s `back_days` edit updates only the horizon and preserves the entry's `messages`.

- **Ignoring bot/agent mention senders (`ignore_bot_senders`, #24855)**: the `mentions` rule carries an optional
  `IgnoreBotSenders *bool` (JSON `ignore_bot_senders,omitempty`; nil or false keeps every sender and every older
  document's behavior). When true, a mention whose `sender_type` is `bot` or `agent` (matched case- and
  surrounding-space-insensitively by `kb.SenderIsBot`; `kb.MessageFacts.SenderBot` is set from `MessageFactsOf`) is
  not a valid mention: it neither matches `RuleMentions` (named @-mention and @all alike, the latter still subject
  to `include_all`) nor opens a `NearMention` context window. Empty/unreported `sender_type` and `"user"` are false,
  so the hub fails open and never drops a real person's mention. The single predicate `Selection.MentionOwns(source,
  MessageFacts)` — resolving the effective rule through `EffectiveMessageRule`, so global rules, `messages.sources`
  overrides and a `history.<source>.messages` view all share it — serves `matches(RuleMentions)` in daily ingestion
  and `WriteHistory`, the backward `AnchorFilter` seed predicates, and the positional around-page re-judgement;
  there is no parallel mention implementation. The filter changes only the mentions anchor class: bot messages inside
  a `mine` window (or a valid human-mention window) are still kept as context through `NearMine` / `NearMention`.
  The resolved flag is part of the read fingerprint (`ReadPlan.ignore_bot_senders` and the `historyconsent.Read`
  field / plan record `ignore_bot_senders`, expand-only with old records restoring false): enabling the filter is a
  narrowing and never revokes an approval or restarts a state, while turning it off again (bot/agent mentions read
  again) is a widening under `ReadPlan.Wider` / `Read.Wider` and takes the source plan's approval back exactly like
  a larger context. The positional search path cannot see `sender_type` on `history.anchors` hits; after an around
  page returns the full messages, a mention-class search anchor proved to be a filtered bot/agent sender is dropped
  before its window is built (no `NearMention`, no standalone write). When an unreadable chat falls back to the
  search hits' thin anchor messages (`refreshAnchorHits`), those anchors carry no sender class, so the same fail-open
  behavior applies: a bot hit the search returned without a full message is kept and re-judged by `WriteHistory` with
  an empty sender type.

- **Evaluation** (`Evaluate`): a per-item setting first (`read: false` stores nothing; `read, store` everything, with the item's days or else the rule that would
  otherwise decide; `read` alone only what `mentions` and `mine` keep), then the levels of `messages.order`: the first level with a matching rule decides, stored when
  one of its matching rules is on (days: the most of theirs), not stored when all are off; no match is not stored. `Decision.Rule` names what decided (a rule,
  `a+b` for a level's union, `item`). Days null are `kb.text_days`; attachment days null are the source's (`attachment_days_by_source`, else `attachment_days`),
  never more than the line's text days. Chat rules match the normalized kind (`ChatFacts.EffectiveKind`) and the flags, and every rule value resolves through
  `EffectiveMessageRule` so `messages.sources` overrides apply (the history view resolves the same way inside a `history.<source>.messages` document); a non-chat
  source's kind no rule knows (mail, issues, pull requests, subscriptions) is outside the selection and archived as before, while an unknown/empty kind of a
  chat-domain source normalizes to group (see "Kinds and the chat-domain boundary").
  `ReadChat` is the read plan (not read / whole / only around the owner's messages and mention anchors, with the mine and mention context widths, the resolved
  `ignore_bot_senders` filter and how far back); `ReadPlan.Wider` says a changed plan reads more, including a larger `mention_context` or re-enabling bot/agent
  mention senders. `EvaluateDoc` does the same for documents by their signals (Documents below).
- **Daily ingestion** (`Engine.Ingest`): every batch goes through the evaluator; only what it stores is written, with its rule's days (a line past them is not
  written). For `mine.context` each chat keeps the last N messages in `select/<chat id>.json` (whole while not stored, the id alone once stored; no identity hints)
  and how many of the next still follow one of the owner's, saved after the commit, so a restart or a replayed batch loses and doubles nothing. Context messages
  stored when the owner's message comes go in at their time, not at the end of the day file.
- **History writes** (`Engine.WriteHistory`): the same evaluator, with the chat's flags (`HistoryWrite.Chat`), the import's windows around the owner's messages
  (`HistoryWrite.NearMine`) and around mention anchors (`HistoryWrite.NearMention`), and — for a source with independent history rules — `HistoryWrite.Selection`
  (the `Selection.HistoryView` the plan used); each message is kept its own rule's days (`Engine.CutoffFor`). Omission lines have the chat's usual rule.
- **Retention ledger** (`retention.go`): a day file holds lines of different rules, so `chats/<id>/retention.json` records the rule (by name, not days: a rule's
  days changed later apply to what is stored) of every line another rule decided than the ledger's own, the chat's usual rule when the ledger began
  (`Selection.UsualRule`, also kept as the chat's `rule`). Lines are keyed by their day and a hash of minute, sender and text (attachments folded as
  `MergeMessages` compares them); identical lines of different rules get the union; a timezone change moves the entries with their lines. Lines written before
  the ledger, and every line of a chat without one, have the chat's rule (none: `text_days`). Live ingestion appends changed entries to `.retention.log` before
  replacing the day files. History writes its ledger baseline before the day files.
- **Pruning** (`Store.PruneSelected`): a day file goes when every line in it is past its days, stays when none is, and is otherwise rewritten without the lines
  that are, every other row byte for byte and in its order (headers, blank rows, hand-written rows, which always stay). A property test over thousands of random
  files and a fuzz target check it, as for merging. Attachments go with the last line that links them (the most attachment days of those lines); a file no line
  links keeps the source's attachment days. Only the days that may differ are read: with every `days` null nothing is read and exactly what the old pruning
  removed goes (`TestPruneSelectedDefaultsPruneAsBefore` over random chats of every kind, with and without a ledger).
- **Documents** (`CollectItems` in `items.go`, `pruneDocs` in `items_retention.go`): documents are brought in as items as before; the selection only decides
  which are kept, by the signals each carries (no new reading). `DocSelected` decides a document a source hands over: a per-item `read: false` keeps it out
  (and its title is not looked up), one without signals is stored as before (its source cannot tell why it concerns the owner), and one with signals is
  stored when `EvaluateDoc` stores it: a per-item setting first (`read, store`: kept, with its days or else the deciding rule's), then the first level of
  `docs.order` with a matching signal, stored when one of its matching rules is on (an off rule does not fall through). A document not selected is not
  written, and one already stored is left untouched. Retention (`DocDays`, in `Engine.Prune`) deletes a document whose time (`at`, else when it was first
  seen) is past its days, but only days the user set apply: documents had no retention before the selection, so with the defaults (every `days` null) none
  is deleted, and a deciding rule that is off or has null days, a per-item `read: false` and a document without a matching signal keep it. A per-item
  setting that stores it with days applies with or without signals. A document that is pinned, locked, tagged to a project or linked from one is kept
  whatever its days; one past its days that a source still lists is not written again. A document link in a chat (`noteDoc`) writes no stub for a
  document with a per-item `read: false`, nor for one already past the per-item days the user set. Meetings and events are not decided by the selection.

  What a chat connector can tell about documents and the owner, read-only (only these are offered as rules):

  | Rule | Supported | How a connector tells |
  | --- | --- | --- |
  | `comment_mentions` (a comment mentions me) | yes | the documents notification feed's comment and reply cards that mention the owner |
  | `mentions` (the document mentions me) | yes | the documents notification feed's mention cards |
  | `authored` (I wrote it) | yes, as "I own it" | the drive's list of the owner's own documents; documents the owner edited but does not own cannot be told apart |
  | `viewed` (I viewed it) | yes | the recently opened documents list |
  | I shared it | no | no read-only list of documents shared *by* the owner (the drive's shared view lists those shared *with* them) |
  | I commented on it | no | the owner's own comments raise no notification, and finding them means reading every document's comments |

- **Safety**: the selection never deletes or rewrites what is stored because a rule was turned off. An off rule only stops new writes; its lines keep `text_days`.
  A per-item `read: false` stops future reads only. Shorter days apply only once the user sets them. A ledger that does not read holds up no write, and that
  chat's lines are kept the most days any rule has.

### Reading a selected import from an extension

A manager administrator can let one installed extension monitor a single approved chat import.
In `manager.json`, add a `kb.import_provider` object alongside the existing `kb.history` configuration:

```json
{
  "extension": "example-reader",
  "storage_id": "example-reader",
  "installed_at": "2026-01-02T10:00:00Z",
  "connector": "example-chat",
  "source_id": "account-a/thread-12",
  "filed_as": "example-chat"
}
```

Use the installation's saved storage key and timestamp, the connector ID, its exact account-qualified chat ID and its
filing namespace. For a connector that uses its own name as the namespace, set `filed_as` to the connector ID.
A reinstall has a new timestamp and requires the administrator to update the binding. History import must already
be enabled and the owner's current approved selection must include that chat.

With the explicit `kb.import_status` grant, the provider can call `kb.import_checkpoint` with `{}` to read the
state, messages read, lines written and an opaque approval token. The host keeps the cursor and continues the
import using its existing pacing and restart rules. With the additional explicit `sent.read` grant, the provider
can pass `{"day":"2026-01-02","approval":"<token>"}` to `kb.sent_markers`. The reply lists up to 100 marked
line numbers and their provenance. Pass `next_after` back as `after` for the next page. Refresh the checkpoint
after a selection or approval change. The host applies the selection and retention window on each request.

`kb.import_checkpoint` is a core read: the owner's consent plan, its approval and widening rules, the `STOP` record
and the checkpoint projection are the declared core slice `server/internal/kb/historyconsent` (its
`historyconsentadapt` owns the on-disk `history/plan-<source>.json` and `history/STOP` shapes, unchanged from the
import's own files). The checkpoint therefore answers in a build without the knowledge-history module
(`persona_without_knowledge_history`, the legacy `persona_without_knowledge_ui`, `persona_core_only`) or with the
module switched off (as `knowledge-history`, or as `knowledge-ui`, which switches the import off too) for an import
the host still holds on disk; with no binding, plan or approval it answers `permission_denied` as for an unselected
provider. `kb.sent_markers` requires the importer to remain active through the ledger read.
Lines an import
already wrote stay in the day files and are read like any other. The marks themselves are the core's: they come from
the sent ledger and the day files, so an extension's `kb.day` with `sent.read` is marked with or without the module
(`docs/extensions/extensions.md`, "Messages sent as the user").

### History import

A chat source that can read a conversation backwards hands its older history to the knowledge base page by page: the live archive only reads forward from each connector's cursor,
so a chat's messages from before it began come in through this separate, read-only import (connector side: `docs/protocol/connector-protocol.md` "History"). The host writes
the imported pages through `server/internal/kb/history.go`. It uses `server/internal/kb/history_consent.go` for both the driver's consent checks and the provider checkpoint.
The approval, revocation and widening rules stay in `server/internal/kb/historyconsent`, and its adapter owns the plan and STOP files.
The built-in and signed package run the same scheduling program from `server/extensions/knowledge-history`.
The program chooses the next sources from anonymous status records. It has no KB grant.
The manager runs the shared driver for pacing, chat selection and recovery, using the trusted adapter in
`server/internal/knowledgeuihost/historyadapt` to back up the open archive. A replacement process must
start a new round from the saved plan, anchor journal and chat checkpoints. Disabling or removing the
program cancels its work and leaves the archive and sent ledger in place.
The assistant's `kb_history_*` tools control the import. It is **off by default**.

#### Writing

- **`Engine.WriteHistory`**: messages in any order go through the same line format as the live archive (the owner as `我`, an unknown sender as `?`), then
  `Store.MergeMessages` puts each into the day file it belongs to, in time order. A day file it touches is rewritten atomically, and every line it held stays byte for byte and in
  its order (headers, blank lines, hand edits, lines out of order or doubled); new lines go in front of the first existing message of a later minute. Day files carry no message
  id, so a duplicate is the same minute, sender and text, where an attachment counts the same however it was written (a saved link, `[附件]` or the placeholders below):
  the boundary with the live archive and a page read twice after a restart add nothing. A property test over thousands of
  random files and a fuzz target check that no existing line changes or goes missing.
- **Archive only**: imported lines are searchable and counted in `messages`, and their senders are noted as people, but they add nothing to `pending` (no compression, tagging
  or project linking), never move the live archive's `cursor` or `last_at`, note no documents and reach neither the Inbox nor reminders. Messages past their rule's days
  (without a selection, `text_days`) are skipped ("Selection" above).
  `meta.json` records `history_mode` (`full` for a whole read, `anchor` for a personal one).
- **Attachments**: only images are downloaded, and only within the source's attachment days; video, files and voice become `[视频]`, `[文件]`, `[语音]` ("video", "file",
  "voice"), anything else `[附件]`. A rich-text post's media are its inline images, but a post can embed a video or a file: a reference whose file type is no picture keeps the
  placeholder for its kind, and the driver also refuses anything the source hands back that is not `image/*`. A source whose history comes with its images needs
  `kb.attachment_days_by_source` set first, or old images are neither downloaded nor kept. Attachment days never go past `text_days` (`Engine.AttachmentDaysFor`): an
  attachment belongs to its line, a message past the text retention is never written, and its day file is deleted, so a longer attachment retention would only keep files no
  line points to. Set `text_days` as long as the attachments you want (for example 3650 days for both on imported chats).
- **Personal reads** (`AnchorFilter`): for a chat read backwards, keep each anchor with its class's context on either side: the owner's own message with the `mine`
  rule's `context` (`Span`; a negative span keeps the anchor alone), and a message that mentions the owner with the `mentions` rule's `context` (`MentionSpan`; zero
  means the mentioned message alone, in which case `Keep` picks it on its own), splitting the gap it falls in; overlapping windows merge, everything else is counted
  and dropped. The mention seed predicate is `Selection.MentionOwns` over the chat's resolved history view (the same predicate `WriteHistory` evaluates with), so
  `include_all` and `ignore_bot_senders` apply here exactly as in daily ingestion: a bot/agent @-mention the rule ignores is neither an anchor nor a `NearMention`
  window seed. Window-kept messages are reported to the writer as `NearMine` / `NearMention` by the anchor class that kept them; a bot message inside a `mine` window
  is still reported `NearMine` and kept as context. Each gap next to a kept window becomes one line `[……此处省略 N 条]` ("N messages left out
  here", sender `·`). The design first said a line before and after every window; one line per gap says the same without two lines for one gap between close windows. The line
  is stamped with the oldest message it stands for, not the window's edge: that time is in the gap, so the line sorts between the two windows in the day files (written in the
  same batch after the older window), and it lands on the right day when a gap spans days. The filter buffers at most the largest configured span, and its state is saved with the chat's
  progress, so an import resumes mid-window (the current window's anchor class is part of the state). Sources that can search for anchors build the windows by position instead and write the gaps with `OmissionLine` ("What is read" below).
- **Progress** (`Store.HistoryState` / `PutHistoryState`): one `history/state/<chat id>.json` per chat (mode, cursor, read and written counts, state `running` / `done` /
  `paused` / `error` / `deferred` / `unreadable`, last error, the anchor filter's state, the position windows read), written atomically after every page; a crash between writing a page and
  saving its state rereads the page, which adds nothing. A temporary failure (pacing) is `paused`, a chat the source refuses `error`, and a conversation the account left or
  that was dissolved `unreadable`: skipped for good, not a failure. A page that answers `deferred` (a range unavailable in the source's current read mode) makes the chat
  `deferred`: its cursor, positions and filter are kept, it is not done, and it leaves the active queue until the source's reported `history_fill` changes or
  `kb_history_resume` is called with `requeue_deferred: true`. Search, lists and cleanup ignore `history/`; forgetting a source removes its chats' states.
- A deferred page with `retry` keeps the same query and yields to other conversations. A positive decrease from the
  previous `remaining` resets the stall count, even after a restart raised the estimate. The first observation,
  a missing estimate or a non-decrease costs one stall. Wait 5, 10, 20, 40 and 60 minutes respectively. A decrease
  is asked again at once the first time; after that every further empty answer at the same checkpoint waits 30 seconds,
  doubled each time up to 30 minutes, so a chat whose estimate keeps falling no longer takes a paced call on every
  turn. This progress backoff counts all deferred answers since the last committed page, not only consecutive
  decreases: a stall followed by a decrease keeps the larger answer count (and the stall count itself resets), while
  a new stall uses the longer stall schedule above. A committed page starts over. Six stalls
  in a row or 256 retry answers at one checkpoint enter `deferred` with a `stalled:` reason. Deadlines and both
  budgets survive restarts. When all chats wait, the run keeps its backup and checks STOP every 30 seconds.
  `retry_chats` counts active retries and `error_chats` counts failures. A failed chat prevents a completed source label.
- Ordinary deferrals keep the cursor, covered positions and buffered context. The next page must pass the visibility
  check before the filter can write. Only `visibility_excluded` discards that checkpoint on release and starts a fresh
  backward read under the approved selection. Existing archive lines stay in place.
  Restored coverage alone cannot authorize writing omission lines. An empty anchor window needs an explicit
  continuous deleted interval containing the anchor before the reader can mark any part of the gap covered.
- Page sizes are not exact (around a position a source may return more than asked for), so readers go on from the returned cursor or position, never from a count.

#### When it runs

The driver runs in its own goroutine (`knowledge.Component.historyLoop` in `assistant/knowledge/kbhistory_service.go`, never inside the knowledge base's loop), looks every minute (at once after `kb_history_resume`) and reads a source only when
**all** of these hold:

1. the knowledge base is on, open and writable (not `read_only`), and the manager is connected and not a mesh member's standby;
2. `kb.history.enabled` is `true` in `manager.json` and `kb.history.sources` lists the source (a missing section is off);
3. the owner approved the source's plan in the assistant chat (`kb_history_resume` records `approved_at` and what the selection reads of every chat then). Listing
   a plan or changing the selection never starts anything; a change that reads more than was approved takes the approval back ("Plans");
4. there is no `history/STOP`;
5. the source does not wait for the search index: `needs_search_index` (default `true`) holds a source back until the archive has one (`Store.SearchIndexReady`: the index
   lane has been through every file once, minutes at most on an existing archive, and no check of the index has failed since; "Search index"). Without it a search reads every
   archived line, which a benchmark showed is too slow at millions of lines (#1273). A source with modest history sets `needs_search_index: false` to run before it;
6. the connector archives into the knowledge base now and declares `history` (`connectors.archives`).

Sources run one at a time, in the order `kb.history.sources` lists them. Everything is on disk, so a redeploy at any time loses nothing: a restart takes the lock again, backs up,
and goes on from each chat's state and at the pace it had (a rest or pause under way is waited out first; "Pacing"). A shutdown is no stop either: a write or save of the
import's own that fails once the run's context has ended (whatever the error says) ends the run without saving the page's state, and the next start reads that page again,
which adds nothing twice; one that fails while the run goes on still stops (`write_failed`, `state_save_failed`, `anchors_save_failed`, `plan_save_failed`; #10975).

#### Plans (`history/plan-<source>.json`)

```json
{
  "source": "<connector id>",
  "generated_at": "2026-11-08T10:00:00Z",
  "approved_at": "2026-11-08T10:05:00Z",
  "chats": [
    { "id": "<chat id>", "name": "<name>", "kind": "dm", "estimate": 12000 },
    { "id": "<chat id>", "name": "<name>", "kind": "group", "muted": true, "estimate": 80000 }
  ],
  "approved": { "<chat id>": { "read": true, "whole": true, "days": 365 } },
  "approved_unlisted": { "read": true, "personal": true, "mine": true, "mentions": true, "days": 365 }
}
```

The plan is the source's candidate list (`connectors.history_chats`: names, kinds, flags, estimates, refreshed by `kb_history_plan`; a chat not in the list is
never imported) and the approval. **What is read of each chat is the selection's** ("Selection" above), per-item settings included, the same rules as daily
ingestion: `Selection.ReadChat` says not read, whole, or personal (only what `mentions` and `mine` keep), and how far back: the most days of the rules that can
store its messages, bounded by the source's `history.<source>.back_days` when set. A chat a searchable source found the owner's messages in that the list does not
have (often one the account left) is added as `unlisted` and judged as a group, as is a kind the source made up.

Approving (`kb_history_resume`) records each readable chat in `approved` and the default discovery rule in `approved_unlisted`.
A refresh or anchor search can add a new chat under that rule when it uses the same filing source, has no per-chat override,
and needs only an anchor read covered by the approved personal rule. The host saves the new per-chat read with the listing,
preserves the original approval time and records `plan_expanded` in the import log. Previously excluded chats cannot inherit this rule.

Before every call the driver checks the listed reads and the discovery rule against their approvals. A new whole-chat read,
a longer effective horizon, a wider anchor window or including previously filtered senders requires another approval.
The driver also requires confirmation when a readable discovery lacks a stored rule. Narrower reads apply from the next page.
When approval is withdrawn the source stops, the owner receives a push request and the notification log keeps the request
even if delivery fails. Scheduled checks suppress repeat reminders for the same blocked state.

#### What is read

- **whole**: read backwards from the newest page with `connectors.history` (`before` = the cursor the last page answered), until the start of the conversation
  (`HistoryPage.AtStart`, a message at position 0, or no older cursor) or as far back as the chat's days go. A source answering the same cursor again is a chat
  `error` (`cursor_stuck`). When a personal rule reads context, the filter around that class's anchors runs too, so those lines keep the rule's days.
- **personal**, from a source that cannot search: the same backward read through `AnchorFilter`: the owner's messages with the `mine` rule's `context` on each
  side, and messages that mention the owner (`mentioned`, `mentioned_all`) with the `mentions` rule's `context` on each side (zero: the mentioned message alone,
  kept by `Keep`). Both mention seed predicates are the selection's unified `MentionOwns`, so `ignore_bot_senders` filters bot/agent senders before any window opens.
  For such chats the import pages through the whole conversation to find
  them; the plan shows the estimate so the owner can exclude big chats per item.
- **personal**, from a source with `history_anchors`, whose positions are consecutive numbers:
  1. The owner's messages are gathered for the whole account, one calendar year at a time from this year back as far as a personal read goes
     (`connectors.history_anchors`, paged), into `history/anchors-<source>.json` (resumable; identity hints never written; a selection that goes further back
     later adds the years before), then grouped by chat. Search hits carry the mine/mention flags and position but no `sender_type`. A year is the fallback
     unit but its search is split into newest-first natural-month periods in the store zone, clipped to the year's exact bounds; each period keeps its own
     cursor, hits and partial flag while the year keeps its old aggregate fields. A file from before periods is read without migration: a completed year
     stays done, an unfinished year without a cursor expands into months, and one with a cursor continues as a single inherited window.
     Each window records its page count, peak cursor size and earliest and latest hit times. At 256 KiB of cursor data or after a window splits,
     the driver divides unopened windows longer than ten days into roughly ten-day sections. The adjacent older year starts with sections of up to
     15 days. Preventive subdivision alone does not trigger subdivision in further years. Boundaries cover every second exactly once.
     A cursor over 512 KiB is never sent. An oversized cursor or a rejected window splits the search by month or bisection and restarts the children
     from their first page. When every page certifies `monotonic_order: "desc"` and all hit times are valid and nonincreasing,
     the importer keeps the newer prefix as complete. It searches through one second past the oldest hit again to protect ties.
     Missing declarations, rewinds, unknown times and legacy cursors without a proof retain the full window.
     A rejected period at most 24 hours wide becomes partial. The year
     aggregates that into the same fallback as before. Authorization, unreadable, timeout and rate-limit outcomes keep their existing handling. Repeated hits
     from overlapping windows merge by chat and position. The journal writes only new or enriched hits alongside search progress.
     Search logs count new keys (`new`), merges that add information (`upgraded`) and the returned cursor length (`cursor_bytes`).
     Zero counts are omitted. Logs exclude the cursor itself and message content.
  2. In each chat, the window around every anchor is read: the `mine` context positions on each side of the owner's own message and the `mentions` context
     positions on each side of one that only mentions the owner (zero leaves that anchor at its own position). Around the anchor first (`around`), then `before` or `after` until covered. Windows that overlap or touch merge, and positions already
     kept are never asked for again (the state keeps the ranges covered). A message read that is the owner's or mentions the owner becomes an anchor too, since a
     search can miss one. Because the around page returns the full `SourceMessage`, it is also the first place a search mention anchor's `sender_type` is known:
     when `ignore_bot_senders` is on and the page proves a mention-class anchor is a `bot`/`agent` sender, that anchor is removed before the windows are rebuilt, so
     it opens no `NearMention` window and is not written as a mention; a same-page human mention or owner window is unaffected, and bot messages inside a `mine`
     window still keep their context. A page that omits `sender_type` leaves the search anchor in place (fail open). A mention the search finds only after
     its position was covered (or a window whose only missing position is its center) is read again for its full message; that read reaches the other
     unchecked mentions of the chat whose positions are covered within 24 positions of it (`around` it, `limit` up to 49), so one page checks them all
     with the same exclusions and coverage rules instead of one one-message read each; with nothing pending nearby it stays a one-message read. Covered means kept: a position a page returned outside every window is not covered, so when a later anchor widens a window over it, it
     is read again there (otherwise it would be missing with no omission line for it).
  3. Once every window is read, each gap between two windows gets one omission line with the number of positions it leaves out, stamped with the older window's newest
     message (its time is all that is known of the gap); the gap below the oldest window gets one stamped a minute before it. None is written above the newest window: those
     messages may be in the live archive.
  4. A year whose search found nothing is taken as not covered (an index may not reach back that far), and so is a year whose search did not finish (a later page
     refused, or `more` with no new cursor), whatever its first pages found: in that year only, the chat is read backwards through
     `AnchorFilter`, starting below the oldest window already read in a newer year when there is one. Years before the conversation began are skipped: unless a window
     reached position 0 or the start of the conversation (`HistoryPage.AtStart`, its oldest message), one page `around` position 0 says when it began. Without it, a long `text_days` would make every empty year stream the whole chat below its
     windows, the cost a personal read is there to avoid.
  5. A legacy `unreadable` page can keep only hits returned again by one paced search for that chat at known positions.
     Cached bodies, prior deferrals and error responses cannot supply this fallback.
  A chat whose positions are not numbers is read backwards through the filter.
- **not read**: never asked for.

Either way `WriteHistory` judges every message again by the selection; the read only bounds what it is handed. A chat's state records the read plan it ran under
(`history/state/<chat id>.json` `plan`, the narrowest one it went on under): a finished chat is read again only when the selection reads more of it, and a read
under way starts over when the selection widens it (what was written stays; a page read twice adds nothing).

#### Pacing

One request is in flight at any time, the driver's and the tools' alike (a shared mutex); a stop never cancels it (its context ends only on its own timeout). Every wait is
drawn afresh, and the chat order is shuffled each run; after 20–200 pages (drawn) the driver moves to another chat. Which ready chat
goes next is ranked, not just rotated: direct messages, and the chat a stopped or restarted run left in the middle of its turn
(a `paused` checkpoint with `stopped` or `source_stop`, or the hashed `turn` reference in `status.json`), come first; the rest by
messages per page, observed in this run once a chat has had a page, before that what is left of its listed estimate (one page at
most; a personal read that only visits anchor windows starts at one message per page because the whole-chat estimate does not
describe those windows), and nothing while it waits out deferred answers. The turn note survives only a gate or authorization
refusal, an ended context and a source-requested stop; any other halt clears it before the run exits. Yields are grouped by powers of two (a full page of 32 or more is one
group), and chats in the same group take turns in the shuffled order. The chat whose turn just ended goes again only when no
other is ready, `run_last` chats still come after every other ready chat, and a turn that gives under two messages a page ends
early once a better ranked chat is ready. Ranking does not age a low-yield chat: while higher-ranked chats keep becoming ready it can be
postponed, but it still runs when they finish or wait, and a later run starts again from its checkpoint seed rather than carrying
this run's observed average. A pace pause, source stop, call stop or other failed outcome is not a page and does not change the
chat's observed yield; only a committed page or a deferred answer does. No pace, quiet period, night pause, threshold or approval changes. Each source keeps two independent pacing tracks:

- **Remote track** (`profile`, defaulting to `careful`): governs remote calendar-year `connectors.history_anchors`, `connectors.archive_media`, `connectors.history_chats`, and admission for every `connectors.history` read that might contact the source. It is never accelerated by `history_fill: "local"`.
- **Local track** (`local`): accounts for successful pages marked `local_only: true` without a pace hint. It also governs all page reads while the connector's active fill mode is confirmed `"local"` (from `history_fill: "local"` or a page's `fill`), even when `profile` is set to `careful`, `standard` or `steady` to protect remote calls. When the connector also declares `history_local_anchors` and the anchor cache is not yet done, the local track first runs a fast local-only anchor seed (`connectors.history_anchors` with `fill: "local"`, omitting `chat`/`since`/`until`) persisted under `local_seed` in `history/anchors-<source>.json`, immediately feeding newly discovered hits into incremental personal chat scheduling while the remote track continues completing the calendar-year anchor search. If a local-seed response without error or `pace` omits `fill: "local"`, its duration observation is charged immediately to the remote track and local seeding is disabled for the remainder of the run (without marking `local_seed.done`). Any `connectors.history` response reporting a non-local `fill` immediately routes subsequent `connectors.history` calls back to the remote track.

The importer waits for the first remote interval and starts a new cooldown after each remote call. A certified cache hit
keeps the paid interval available. Consecutive hits observe local pacing and leave remote batches and latency samples alone.
Quiet periods, rests and pauses still block requests that might contact the source. During discovery, a mixed-source turn
yields after three remote pages or 50 local pages, whichever comes first, subject to the chat switch limit.
The call log records the charged `track` as `local` or `remote`.

Choose a pacing profile for each source. The default stays `careful`. For a large backlog on a source that supports larger pages, opt into `steady`.

| | `standard` | `careful` (remote default) | `steady` | `local` |
| --- | --- | --- | --- | --- |
| Between calls | 3–8 s, uniform | 2–6 s, usually short, 5% at 10–20 s | 1.5–3.5 s, usually short, 3% at 6–12 s | 0.08–0.22 s, usually short |
| Batch, then a rest | 50–150 calls, 2–10 min | 40–120 calls, 3–15 min | 100–200 calls, 1.5–4.5 min | 500–1000 calls, 3–9 s |
| Long rest | none | 30–90 min every 2–4 h | none | none |
| Quiet periods | none | 1–2 a day of 1–3 h, drawn daily in the user's zone | none | none |
| Default page limit | 50 | 50 | 90 | 200 |
| Between images | 3–8 s | 6–15 s | 3–8 s | 1–3 s |
| Slow floor / very slow | 2 s / 5 s | 2 s / 5 s | 4 s / 10 s | 5 s / 15 s |
| Interval cap | 60 s | 60 s | 60 s | 2 s |
| Rest after repeated slow calls | 10–20 min | 10–20 min | 5–10 min | 10–30 s |
| Rest after a very slow call | 30 min | 30 min | 15 min | 30 s |

A first page or directional read uses the full page limit. An automatic remote `around` read asks for at most 50 messages because a source may
fetch additional context on both sides. A positive connector `history_page_limit` supplies the remote default for history pages
and bounds both tracks, including explicit requests. One-message probes stay at one. Anchor search keeps its own profile limit. The next call picks up changes to
`page_limit` (maximum 200). The implicit local track keeps 200 even with a smaller remote setting. It shares `switch_chat_pages` and `slow_factor`.
An explicit `profile: "local"` shares all overrides across both tracks and is intended for local-only sources.

STOP, `pace.stop`, source `retry_after` pauses, slowness backoff and the source's disk gate keep their highest priority in every profile. Every value can be overridden per source (`kb.history` in `docs/operations/config.md`). Images are each a call of their own (`connectors.archive_media`) on the remote track; a source that hands an image over in chunks paces those itself (the hub returns the whole image). Set `media: false` on a source to skip history attachment fetches entirely; omitted or `true` keeps downloading them when the connector offers media.

**Slowness** follows the median of each method's first 20 successful calls each day on each track. One-message probes still count toward batches
and backoff but stay out of the baseline. A call is slow above the greater of three times the baseline and the slow floor. Images also use three
times their own baseline as a lower bound on the very slow threshold. The next call picks up overrides to `slow_floor_ms` and `very_slow_ms`.

Only successful history pages returning more than 50 messages scale both thresholds by `min(returned / 50, 2.5)`. The scaled very slow threshold
is capped at the greater of 30 seconds and the configured very slow threshold. Divide the sample duration by the same factor before computing the median. Empty, small, deferred and failed pages,
source pacing responses and other methods keep their original thresholds.

One slow call doubles the interval up to the profile cap unless the drawn base interval is already longer. Three slow calls among the last 20
trigger a rest and the slowest pace. On `steady`, the third slow call instead doubles the multiplier with a minimum of 4 and the same cap.
An empty `deferred` history page that is slow (below the very slow threshold) is isolated to per-chat retry backoff (at least 2 minutes) while fewer than three distinct chats show deferred slowness within the last 20 calls: it leaves the source-wide multiplier and healthy recovery streak intact. Once three distinct chats show deferred slowness in the window, or on any non-deferred slow call, error, source pace hint, or very slow response, global backoff applies in full.
Each run of 25 normal calls on `careful` or `standard`, or 15 on `steady`, reduces the multiplier by 20%. Ten normal local calls halve it.
Restoring after two hours without calls applies one recovery step while respecting the slow-start floor. Snapshots without a call time retain
their multiplier. Another very slow call within 30 minutes after the very slow rest stops remote imports (`very_slow_twice`). The one exception is a connector's coded read timeout: a page answered `deferred` with `retry` and reason `read_timeout`, or an anchor search answered with no anchors and a pace (not a stop) with reason `read_timeout`. That chat backs off on its own retry schedule, or the anchor search goes again from the same cursor, and the source rests once more for the longest very slow rest (30 minutes) with a new watch window, instead of stopping. A timed-out anchor search that was very slow rests for the very slow rest rather than only the pace's shorter wait. Local reads
disable this watch and still back off. `kb_history_resume` with
`slow` holds the slowest pace for two hours from the first call after it on both tracks (not from the approval: a quiet period or a rest may come first). After a stop the import itself
caused, doubling every interval and rest is `slow_factor: 2` on the source (`docs/operations/config.md`).

**Across restarts**: each track keeps its own state in `history/status.json` — `pace` for the remote track (backward-compatible with existing files) and optional `local_pace` for the local track: a rest or pause under way and when it ends, the multiplier, the very-slow watch, the recent
slow calls, the batch and long rest, today's quiet periods and baseline, and how long the source has been paused. Track-local rests and quiet periods stay isolated to their own track (so a carried-over remote quiet period or long rest does not stall local `connectors.history` reads, and vice versa), while a source-level `paused` wait (such as `retry_after`) still holds back both tracks before the first call and preserves the two-hour pause limit. `kb_history_resume` resets only that limit (a person looked); a rest or pause a source asked for still holds.

#### Errors and stops

| What came back | What happens |
| --- | --- |
| `pace.retry_after_ms`, or the codes `busy`, `not_ready`, `rate_limited`, `too_many_requests` | Pause (that long plus 5–30 s; for a code 5–10 min), chat `paused`, then the same read again |
| `not_ready` right after a call of ours went through (nothing but the interval between) | Stop (`not_ready_after_call`): the call may have caused it |
| A pause that would pass 2 hours since the last call that went through | Stop |
| `unreadable`, or `not_found` / `gone` | Chat `unreadable`, skipped; not a failure |
| `deferred` / `deferred_reason` | Chat `deferred`, cursor and position state kept, not done and out of the active queue; retried after a read-mode change or `requeue_deferred`. A `retry` deferred chat stalls to `stalled:<reason>` after 6 non-decreasing answers or 8 consecutive zero-yield deferred answers (even when `remaining` decreases). Chats listed in `defer_chats` stay `deferred` (`config_deferred`) without modifying `kb.Selection` until unlisted and requeued |
| A refused query (`connectorwire.ErrQuery`), `forbidden`, `permission_denied`, `not_member` | Chat `error`, never retried |
| `pace.stop`, a timeout of any kind, a closed connection, any other code, an error without one | Stop |
| Two very slow calls within 30 minutes | Stop |

Images follow the same table, one image at a time: a pause asks for the same image again; a gone or refused image keeps its placeholder. When a stop, a pause that ran out or
the gate cuts a page's images short, nothing of the page is written and its cursor stays (`kb.ErrDownloadAborted`): after the resume the page is read again and its images
downloaded then, the ones already saved not asked for twice. Writing it with placeholders would lose those images for good, since a line with its image is not the same line
as one without and a later read could only add a duplicate.

A **stop** writes `history/STOP` (`{at, code, args, text, by: "driver", source}`), marks the chat `paused`, logs the reason and pushes "History import stopped" with it;
nothing is retried by itself. Reasons are kept as a code with arguments (`call_timeout {method, code, chat}`, `very_slow_twice`, `pause_too_long`, `source_stop`,
`not_ready_after_call`, `write_failed`…) and put into words in the reader's language only when shown (`assistant-kb_history.reason_<code>`); a source's own error code is
kept lowercased with `-` as `_` (`MAIN_QUEUE_TIMEOUT` reads `main_queue_timeout`). `text` holds words that came from a person or from the source (`pace.reason`): kept in
STOP and the status, never in the log. Any of these stops the import before its next call: `kb_history_stop`, a `history/STOP` made by hand (empty is fine), `kb.history.enabled: false` (or the
source removed from the list), the plan's approval taken back, the connector's own switch (a source may refuse history requests), or turning the connector off. Only a person
resumes: `kb_history_resume`, or deleting `STOP` (the plan stays approved). Look at `kb_history_status` and the log first. The design's "pause switch in the
configuration" is `kb.history.enabled: false`: it stops the run before its next call and keeps everything, and `true` again goes on (with the plan still approved).

#### Lock, log and status

- `history/run.lock`: an exclusive file lock plus a lease `{pid, instance, source, started_at, heartbeat}` (no host name), renewed at least every minute while running,
  including during rests. Another process's fresh lease is respected even where file locks do not work; one whose heartbeat is older than 10 minutes is taken over, and the
  log says so.
- `history/log-YYYY-MM-DD.jsonl` (the user's zone): one line per call `{at, source, method, chat, ms, result, n, pace}` and per event (`start`, `backup`, `takeover`, `rest`,
  `slow`, `pause`, `stop`, `resume`, `done`, `end`) with its reason's `code` and `args`. `chat` is the first 12 hex digits of HMAC-SHA256 over source and chat id with
  `history/log.key`; never a message's text, a name or a chat id. Errors are logged by code only, and the owner's words given to `kb_history_stop` are not logged at all.
- `history/status.json`: per source, the state (`running`, `resting`, `quiet`, `paused`, `stopped`, `deferred`, `done`, `idle`, `unavailable`), when a rest ends, the last call (with
  its chat hash), the last slowdown, pause and stop with their reasons, the slow start (`slow_pending`, then `slow_until`), the last reported `history_fill`, source totals
  (`read`, `written`, `deferred`, `deferred_chats`) and a `chats` map keyed by the same 12-hex HMAC chat reference as the call log (never the raw source chat id) with each conversation's state, `read`, `written`, `deferred` count and
  deferral reason, and the remote and optional local pacer states (`pace`, `local_pace`).
  For operators, `kb_history_status` pairs `pace.mult` with `remote_last_slow` and `local_pace.mult` with `local_last_slow`.
  A multiplier of 1 means the interval has returned to its base value. The last slow request remains visible after recovery.
  A slow list refresh can precede the first remote interval. Unused tracks are omitted. The source-wide `last_slow` stays
  available to older readers. If it is the only event recorded, the tool shows it without guessing the track.
  `kb_history_status` reads it with the plans and chat states and prints the same totals; by default it names the deferred
  conversations with their counts, and `chats: true` lists every conversation.

#### Backups

The import rewrites day files, so before every run (every time it takes the lock) the data directory is archived to `<parent of the data directory>/kb-backups/kb-YYYYMMDDHHMMSS.tar.gz`
(UTC; written to a temporary name and renamed; the file 0600, the directory 0700). Every `attachments/` directory is left out (never rewritten by the import, and possibly tens
of gigabytes), and so are the search index (`.search/`: built again from the files wherever they are restored), the lock files and anything that is not a regular file or a directory. A data directory that is a link is archived where it leads, and a
backup that would hold no file fails (the import's own plan is there at least), so an empty archive never counts as one of the three. If the backup fails, the run does not
start. Then only the newest three are kept: the oldest by the time in the name are deleted, and only regular files named `kb-<14 digits>[-n].tar.gz` in that directory are ever considered.

#### Tools

| Tool | What it does |
| --- | --- |
| `kb_history_plan` | Without `set` or `back_days`: refreshes the plan from the source's list (not while the import runs, is stopped, or is in a rest or pause) and lists it by what the selection reads (whole / only the owner's messages and mentions / not read), largest first, compact for a phone, with ids and per-item settings. The list call is treated as the driver's: the chat turn ending does not cancel it, and a timeout, a closed connection or an unknown code stops the whole import (STOP, a push). With `{"source", "set": [{"chat": "<id or exact name>", "read", "store", "days"} \| {"chat", "reset": true}], "back_days": <days or null>}`: changes the selection's per-item settings and the source's `back_days`, all or nothing (a name two chats share is refused with their ids, one no chat has gets close names); a change that reads more takes the approval back |
| `kb_history_status` | Per source: state, approval, chats done / to go / paused / deferred / retrying / in error / unreadable with messages read and written and deferred page counts, calls and messages in the last hour, last slowdown, pause and stop, last call; deferred chat counts by default, every chat's counts with `chats: true` |
| `kb_history_stop` | Writes `STOP` (with a reason) and logs it |
| `kb_history_resume` | `{"source", "slow", "requeue_deferred"}`: approves the plan as the selection reads it now (the fingerprint), removes `STOP`, with `slow` holds the slowest pace for the first two hours, and with `requeue_deferred` resumes deferred chats at their preserved cursors except for visibility exclusions, which require a fresh read |

The flow the tool descriptions ask for: list the plan, show it, apply the owner's exceptions, show the result, and call `kb_history_resume` only when the owner says to start.
Replies go through `server/internal/i18n/locales/*/assistant-kb_history.json`; with `kb.history` off the tools say so and ask no connector anything. In the health space only
`kb_history_status` works: the others change what goes into the knowledge base.

### Lark minutes and documents (`kb.lark_minutes`, 2026-11-21)

The manager can bring the owner's Feishu / Lark **meeting minutes** and **document titles** into the knowledge base
through `lark-cli` on the manager's computer, with the adapter the Lark connector uses (the Lark module's
`server/internal/modules/lark/larkcli`, reached through the core's port `server/internal/cliport`;
`server/internal/assistant/kblark`). It runs in the archive lane (`kb_lark.go`), inside the manager process — not as an
external timer — and is **off by default**. A build without the Lark module, or with it switched off, logs that lark-cli
is not part of the build and skips the run.

What it does, each run:

- **Minutes**: `minutes +search --participant-ids me` over `since_days` (default 30; at most 20 pages of 30), then
  `minutes +detail --summary --todo --chapter` for a minute whose note is not there yet. Each minute becomes one
  `meetings/lark-minutes-<token>` item: `Title` from the first line of `display_info`, `URL` from `app_link`, `At` from
  the start time in `description` (read in the archive's zone), `Where` `lark-cli`, `Source` `larkcli`. The note keeps
  one line of the summary, the first three to-dos and the first five chapter titles — **never the transcript**.
  Its labels (summary, to-dos, chapters) are in the owner's language (`kb-lark.json`); what Lark sent is kept as it
  came, and a note keeps the language it was first written in.
- **Document titles**: documents under `docs/` with no title whose link is a Lark / Feishu one get it from
  `drive +inspect` (at most 10 a run). The title is written and the document is listed by `GET /api/v1/kb/docs`.
- **Document discovery** (`doc_search`, empty: off): each keyword's first `docs +search` page becomes `docs/<token>`
  items, through the same selection rules as the connectors' documents.

De-duplication and user edits: a minute's id is its token, so a re-import updates the item rather than adding one.
What the source does not send (tags, projects, first seen) is kept, the item is tagged again, and a note already there
— the owner's or an earlier run's — is never overwritten. A note the import writes is locked (`locked_fields: note`),
so item tagging does not replace it; `kb_update` still can.

Scheduling and failures: `interval_minutes` (default 60) is the least time between two runs. A missing or failing
`lark-cli` (not installed, not signed in, no permission, timeout) is logged and the round goes on; nothing else waits
for it. A minute whose detail cannot be read is stored without a note and retried next run. Read-only mode skips the
import entirely. `binary` sets lark-cli's path when it is not on the service's `PATH` (the adapter also tries the login
shell's `PATH`, where npm global installs live), and `profile` names a lark-cli profile (empty: its default one).

Enable it in the built-in manager's `manager.json` and restart the manager
(`systemctl --user restart persona-manager-assistant`; the hub restarts it with the hub too):

```json
"kb": {
  "lark_minutes": { "enabled": true, "since_days": 30, "interval_minutes": 60 }
}
```

### Time zones

Archive dates and times (daily files, each line's "- 15:04", timeline "- 2006-01-02 15:04", Moments timestamps) are in the user's local time. The user's timezone is the one reported by the phone to assistant settings
(since 2026-11-04 the manager reads its own settings, falling back to its machine's timezone if never reported; previously `Hub.userLocation`). Before, writes used the hub machine's timezone; with the hub in UTC and the user in UTC+8:

- Messages before 8 AM went into the previous day;
- Every line was 8 hours early, and AI read the wrong time too.

Files record clock times, not timezones, so each file declares its timezone and all data moves once on a timezone change (`kb/zone.go`):

- **Chats:** `messages/.zone` records the timezone name. It is bookkeeping: search never reads it as a day. Without this file, the data predates timezone tracking and was written in the hub's timezone.
  - `Store.Rezone` converts each line to an instant using the old timezone, then regroups by day and rewrites clock times in the new one.
  - Write first to `messages.rezone/`, then swap with `messages/`, so each chat is entirely new or entirely old.
  - Interrupted work resumes next time: before the swap, original files remain untouched; after it, only `messages.old/` needs deletion. The same data is never converted twice.
- **Timelines:** `log.md`'s heading includes the timezone (`# 时间线 · Asia/Shanghai`, "Timeline"; bare `# 时间线` means the hub's timezone). Rewrite the whole file once.
- **When to move:** call `Rezone` when the manager opens the knowledge base (`kbOpenLocked` in `assistant/knowledge/kb.go`) and before each archive round (`kbArchiveLane`); do not move if the user timezone cannot be read. Once all data is moved, the same timezone does not trigger another traversal.
  If the phone changes timezone (travel), the next round moves everything to it.
- **Reads and writes use the same timezone:**
  - Before reading or writing a chat, ensure it is in the current timezone;
  - `Since` (messages since the last compression) converts each line back to an instant in the current timezone before comparing with the starting point, so date boundaries neither omit nor duplicate messages.
- **Effect on old data:** after the first deployment, every chat's daily files are regrouped in the user's timezone.
  - Lines at UTC 0–16 (Beijing 8–24) remain on the same day; UTC 16–24 (Beijing 0–8 next day) move to the next;
  - Clock times increase by 8 hours;
  - Timelines likewise.
  - Attachment directories `attachments/<date>/` stay put (messages link by path), but cleanup dates inferred from directory names may differ by up to a day.
  - Existing Moments Markdown is not rewritten; the next comment refresh writes in the new timezone.
  - Times AI wrote into compressed profiles and project summaries are prose and unchanged.

## Identity hints (2026-11-03, connector v2 · V4, #687)

The same person in Lark, email, Messages, Telegram and GitHub has separate records (`people/<source>-<id>`). To recognize them as one person later, connectors attach sender hints to messages
(`kb.SourceMessage.SenderHandles`, in memory only): email address, Messages email or phone number, GitHub login, Telegram user, Lark user id.

- After normalization (lowercase emails, phone numbers reduced to `+` and digits), the knowledge base uses the hub key for HMAC-SHA256, stores `<kind>:<32 hex digits>`, append-only,
  in a separate `handles.json` under the person's directory (`kb/handles.go`). Raw numbers and addresses never touch disk.
- **Hidden from the model**: absent from `meta.json`; `kb_get`, search and prompts only read `meta.json` / `summary.md` / `log.md`, never `handles.json` (guarded by tests).
- Key: the manager's own `handles.key` (the built-in manager's in `~/.persona/managers/assistant/`, copied there once from `~/.persona`, [managers.md](managers.md) ("The built-in manager's own files")), on the manager's machine (hub machine by default), 32 random bytes, 0600, generated on first use; never in the database or logs. Losing it only means future hashes no longer match.
- The same email in email and Messages gets the same hash. **Merging records into one person is not part of this step**: a separate future design must address splitting wrong merges and who confirms them.

## Project deduplication

The same work often has different names in different groups. Previously the model only saw project names during compression, so each group grew its own project (2026-11-01: "Codex integration proposal" and
"multi-window single agent support", 10 people overlapping, no shared words in the names). Now prevent this from both ends (`kb/dedupe.go`):

- **At the source**: "known projects" during compression includes each project's one-line description (`kb/known_projects`); prompts require recognizing the same work by that description, using its original name,
  and adding this group's name to aliases.
- **The shown form is not a name** (#5824): known projects are listed as 「名字（别名、…）：一句话」 and models sometimes copied the whole line as the name, so lookups
  found nothing and a new project 「X（a、b）」 appeared; dedupe then merged the real X into it, and the copy's name was shown and copied again (2026-11-06: about 15 such projects in a day).
  The compression prompt now says the name is only the name; `FindProject` retries without the one line and trailing bracket groups (not when what is left is too generic, like 「无」);
  a new project drops bracket groups that list aliases; dedupe never asks about a project and one named in its shown form.
- **Periodic merging**: every 30 minutes, find pairs among active projects: shared people are at least 30% of the smaller side and at least 3, shared chats / documents,
  or at least two matching non-generic name terms. Rank by score, ask the model about at most 4 pairs per round (`kb/dedupe`: both names, aliases, one-line descriptions, goals, profiles and source groups),
  "when unsure, treat as different". Even if the model says they are the same, merge only with `sure: true` and no uncertainty words such as `存疑` / `不确定` ("doubtful" / "uncertain") in the reason; otherwise record them as different.
  Judged pairs go in `projects/.dedupe.json`; different pairs are not asked again for 14 days, pairs the user unmerged (`split`) never.
- **Merge** (`MergeProjects`): the survivor absorbs the other's name and aliases (as aliases; reject collisions with a third unmerged project; the merged project's name is always accepted, possibly one beyond 12, while its existing aliases only fill up to 12), people, chats, documents, code directories, keywords and Moments;
  timelines interleave by time and add "Merged project …"; references from chats, people and documents change to the survivor; mark it dirty for profile rewriting next round.
  The merged project remains on disk (`status: merged`, `merged_into`) but is excluded from lists, prompts and Agent directory ownership; looking up the old name finds the survivor;
  opening it in the app shows "Merged" and a link to the survivor. The manually tagged (`locked`) side always survives.
- **Manual**: send `merge_into: <other project>` through `kb_update` / `PUT /api/v1/kb/projects/<id>` (other fields do not apply simultaneously).
- **Unmerge** (`kb/unmerge.go`): send `unmerge: true` for the merged project (slug or name) through `kb_update` / `PUT /api/v1/kb/projects/<id>` (other fields do not apply simultaneously;
  not part of the extension protocol). The merge records on the merged project what it gave the survivor (`merge`: aliases, people, chats, items, code directories, keywords, Moments posts,
  its own Moments posts the merged project's newer ones pushed past the cap, the chats / people / items it moved from the merged project, and the survivor's pinned facts and locks before a manual merge).
  Unmerging takes exactly that back, points the moved chats, people and items
  at the merged project again, restores its status, removes its lines from the survivor's timeline (its own timeline keeps them), marks both dirty for profile rewriting,
  and records the pair as `split` so dedupe never merges it again (a verdict a running dedupe pass reaches afterwards does not replace it). Pinned facts and locks changed since the merge stay. A chain comes apart from its last merge back.
  When several projects went into the same survivor, what a project merged there later (and still merged) brought too stays on the survivor (and keeps naming it), and goes on that project's record, so unmerging it later takes it off.
  Moments posts pushed past the cap come back as far as the room allows, the newest first; those that still do not fit wait on the records of the projects still merged there.
  Merges made before the record (no `merge`) cannot tell which shared people, chats and items the survivor already had, and dedupe pairs projects by exactly those:
  they stay on the survivor as well (take them off with `remove_people` / `remove_chats`), the merged project's chats, people and items name it again besides the survivor,
  and only the merged project's name and aliases leave the survivor.

## Project Moments

Rather than sending every full Moments archive post (5c above) to the model, projects find relevant posts (`kb/moments_link.go`):

- Project profile length follows project size (limits relaxed as requested 2026-11-04, #1001): short-term projects up to 1500 characters, long-term directions up to 2500 (`prompts/kb/project.md`);
  existing overlong profiles are shortened on their next rewrite. `kb.project` allows 8000 output tokens, doubling and retrying once on truncation (#1000), with room for "body + thinking".
- While rewriting the profile, the model also produces `keywords` (3–8 terms used in public discussion: product names, features, public names; not internal codenames or overly generic terms).
  After keywords were added, active projects touched within 60 days but lacking keywords are marked dirty at the first manager startup and filled over a few rounds.
  It runs once: `projects/.keywords-seeded` marks it done, so a project the model gives no keywords is not marked and rewritten again after every restart.
  A read-only knowledge base marks nothing and writes no marker, and a project that could not be marked leaves the marker unwritten, so the next start tries again.
- Every 30 minutes, for the 3 most relevant projects with keywords: rank posts from the last year by keyword hits, comment count and recency; take the top 20 unjudged posts
  with the project profile and ask the model (`kb/moments_link`) whether each discusses this work and for one line explaining the relationship. Keywords are noisy (165 archived posts mention
  codex, almost none related to the "Codex integration proposal"), so model checking is essential. Ignore ASCII keywords shorter than 3 characters or Chinese keywords shorter than 2 ("AB" matches half the posts).
- Judged posts go into `projects/<slug>/moments-judged.json` and are not asked again; newly crawled posts become candidates next round. Relevant posts go into `meta.json`'s
  `moments` (up to 50, newest first); those within two weeks also add a timeline entry ("Moments · Author") and mark the project dirty. Rewrites include the 5 most-commented posts
  (the prompt requires user feedback and outside voices in the current state or risks).
- Used in project details' **Related Moments** (author, time, comment count, relationship; open full text and comments through `GET /api/v1/kb/moments/{id}`),
  and listed when `kb_get` fetches a project.

Posts involving me (5b above) remain normal chats: first compression reads the entire post (within a year before ingestion); previously it only read the preceding 30 days, leaving most older posts never compressed. Posts older than a year no longer create chats.

## Projects that are not projects

The model may mistake product names in notification emails (each App Store app, subscription services) for projects. So only chats **with real people talking** can create projects
(`kb.HasPeople`: not bot chats; email either has a reply from me or a sender unlike automated noreply / newsletter / support addresses),
and prompts (`server/internal/prompts/kb/`, `docs/assistant/prompts.md`) explicitly exclude notifications, marketing and billing. At startup the manager marks projects sourced only from these chats and never manually tagged as `ignored`:
no more updates, snapshots or prompts; the app groups them under **Not projects**. Changing their status in tags restores them.

## Chat state and finished projects

A pull request merged or closed adds no message, so the archive alone never learned it: chats and projects stayed at "waiting for review" long after the work was done, and the
live snapshot kept repeating them (#9427). State is the source's fact, so it comes from the source, never from a model reading comments.

- **The chat's state.** A connector may report a chat's `state` (`open`, `merged`, `closed`) and `state_at` with any batch (`kbwire.SourceChat`, the extension schema's
  `ConnectorArchiveChat`). `Ingest` keeps them in the chat's `meta.json` (`state`, `state_at`), also from a batch without new lines, and only for a chat it already has.
  A change marks the chat's projects dirty, so they are rewritten. It is not the owner's `done` flag, and the selection does not read it.
- **GitHub** (`server/extensions/github/archive_state.go`) sends every thread it reads with its state. A change since the state it last sent (the cursor keeps the ended ones per thread,
  forgotten with the thread after 90 days) adds one system line, merged at the merge time, closed at the close time, reopened at the thread's update. The line's ID is the state and
  its time (`state-merged-<unix>`), so a replay or a cursor that starts over adds it once. The line is what compression reads, so the chat's summary follows. A cursor from before
  states were sent reads each thread it knows once (`recheck`, one request each, paused while the quota is low), so pull requests merged before then are recorded too.
  The reader returns a proposed cursor with each successful page. The knowledge base saves it only after ingesting all batches on that page.
  If reading or ingestion fails, the next attempt starts from the last saved cursor and reuses the same chat and message IDs.
- **Project rewrites** list each linked chat's state as a fact next to its summary (`prompts/kb/project_input.md`). A rewrite no longer moves a `done` project back to active
  or paused; news still revives it (`evolveProject`), as before.
- **Finished projects.** After the rewrites, each knowledge-base round finishes, without a model (`kb.FinishProjects`), a project that is `active` or `paused`, not `long`,
  whose `status` is not locked, that has no unfinished to-do filed under it, that links at least one chat with every linked chat `merged` or `closed`, and to which nothing happened for
  3 days (a linked chat's last message or state change, a timeline entry). Its status becomes `done`, as if set by a rewrite; the user can set it back, which locks it.
- **The snapshot** (`kb.Engine.Prompt`) leaves out ended chats, and projects whose linked chats have all ended, besides `done` and `ignored` projects.

## Deleting a project

A project can be deleted from the knowledge list on the web (#4412) and on the iPhone and iPad (#7077: a project row's swipe or context menu); both ask first and then offer Undo. The delete is soft (`kb/project_trash.go`):

- The project's directory moves to `.trash/<id>/project` in the data dir, so it drops out of lists, search, prompts and the pipeline, which only read `projects/`. Its index rows go.
- The chats, people and items that named it stop naming it. `.trash/<id>/trash.json` records which ones (`unlinked`, as `<kind>/<id>`), with the slug, the name and `deleted_at`.
- Restoring moves the directory back, re-adds the project to the recorded entities that still exist, reindexes it and removes the trash entry. A project created with the same slug since then blocks the restore (`409`); nothing is overwritten.
- Projects merged into it go with it (`.trash/<id>/merged/<slug>`, listed in `merged`) and come back with it, so their unmerge record still points at a project that exists.
- Relation edges touching the deleted projects are stored in the trash entry's `relations` field and removed from the live ledger; a restore brings them back when their endpoints are still available.
- Projects under it move up to its parent and are listed in `children`; a restore moves back those still there ("Project parents and milestones").
- The trash is never searched, and compression running while a project is deleted doesn't link it again. Documents linked only from a project in the trash are kept by document retention, so a restore finds them.
- Forgetting a source (`ForgetSource`) removes for good every trash entry that holds something the source brought in (its chats, people, items or posts, or timeline lines it wrote), so a restore can't bring forgotten data back.
- Merged projects can't be deleted (`404`), and a read-only knowledge base refuses both (`403 kb_read_only`). Nothing else empties the trash yet; entries stay until restored or removed by hand. Entry ids are a timestamp; the slug and name are in `trash.json`.
- The routes are for full credentials only: an extension's token opens none of them (`extwire.RouteScopes`).

## Project parents and milestones (#12927)

Projects are clustered automatically and flat; people think of them as a tree: an initiative with sub-projects
under it. A project can sit under another (its **parent**) and carry **milestone flags**. Both are the user's: set in
the web knowledge map ("Project tree" view: drag, or Move to… in a node's menu), over `PUT /api/v1/kb/projects/{id}`,
or by the assistant's `kb_update` at the user's word (so a voice or chat request can move a project or flag it). The
code is `kb/project_tree.go`.

- **Stored** in `projects/<slug>/meta.json`: `"parent": "<slug>"` (absent at the top level) and `"milestones":
  [{"id", "title", "target": "YYYY-MM-DD", "state": "open" | "accepted" | "not_accepted"}]` (at most 30, a title
  of 1 to 200 characters, the target optional).
- **Locked**: setting or clearing either adds `parent` / `milestones` to `locked_fields`, so a pipeline write with an
  older copy keeps the file's value, and automatic organizing never changes it. Dedupe never asks about, nor merges,
  a project with a parent (it is locked) or one with projects under it, so a parent is not merged with its children
  and siblings are not merged with each other.
- **Depth is not limited**. The hub refuses only: the project itself (`parent_self`), a project below it
  (`parent_cycle`), a parent that is missing, merged or marked not a project (`parent_not_found`), and a parent or
  milestone change in the same call as `merge_into` / `unmerge` (`parent_with_merge`); a bad milestone is
  `milestone_invalid`, an unknown id `milestone_not_found`. Each is a `400` with that `code` and a localized
  `error`. Past three levels the apps show a soft hint and `kb_update` says so; nothing is refused for depth.
- **Reading**: a parent that was merged is followed to the project kept; one that is missing, deleted or not a project
  leaves the child at the top level without changing the file, so it comes back when the parent does. Files edited by
  hand into a cycle are read with the cycle broken at its smallest slug.
- **Merge**: the projects under the merged-away one move under the kept one (beside it, under the merged one's own
  parent, when the kept one is itself below them); the merge record lists them (`merge.children`) and an unmerge moves
  back those still where the merge put them. These moves keep each child's lock as it was.
- **Delete**: the projects under a deleted one move up to its parent (the top level when it had none), listed in the
  trash entry's `children`; a restore moves back those still there. A child that was moved again meanwhile stays.
- **Undo**: a `PUT` that changes the parent or milestones answers `undo` (the update that puts them back:
  `{"parent": "<before>"}`, `{"milestones": [...before]}`) and the project's new `tree`; `kb_update` ends with
  "To undo, if the user asks: kb_update {…}".
- **Not inherited**: a child's yesterday notes and its other fields are its own; nothing is copied from its parent.

Read only for extensions in this version: `kb.get` returns the fields in `meta`; `kb.update` does not take them. The
iOS and Android apps decode the new fields and ignore them for now; moving projects is on the web.

## Relation graph

Projects, people and topics can carry directed statements about one another. The graph is an optional, file-first
layer beside the entity directories; existing `meta.json`, `summary.md`, search indexes and app detail responses are
unchanged.

- **Ledger**: `.relations.json` in the knowledge-base root contains `{"version":1,"relations":[...]}`. Writes use a
  temporary file and an atomic rename. The store keeps a mutex-protected copy and reloads it when the file's modification
  time or size changes. A read-only store rejects updates, removals and restores.
- **Kinds**: `owns` and `decides_for` point from people to projects or topics; `reports_to` from people to people;
  `depends_on` from projects to projects or topics; `consumes_from` between projects; and `overlaps_with` between two
  projects or two topics. Self-links and other endpoint combinations are invalid. Overlap is stored with the lower
  reference first and can be read from either endpoint.
- **Provenance and limits**: origins are `human` and `agent`. An agent statement does not replace a human statement for
  the same endpoints and space. A basis is one line of at most 160 bytes. Each source reference has at most 64 edges and
  the ledger at most 20,000; overflow evicts only the lowest-weight, oldest agent edge. Human edges are never evicted
  automatically.
- **Spaces**: an empty space is shared. A caller sees its own space and shared edges. Another space is visible only to a
  known caller when the policy explicitly does not deny that space; missing policy fails closed. Relation writes from
  an assistant turn require a known space and a writable knowledge-base policy, even when the basis is empty. The usual
  text-sensitivity check still examines the basis and source.
- **Deletion and forgetting**: deleting a project removes every edge touching it and any projects deleted with it, and
  records those edges in the trash entry. Recreating the same slug therefore starts without the old graph. Restore
  puts the recorded edges back only when both endpoints still exist and are eligible. Forgetting a connector source
  removes edges with that source and edges touching people or topics physically removed by the operation.
- **Writing through the assistant**: the deferred `kb_relations` tool accepts `kind` and `id` for the source entity, plus
  `relations_add` entries with `kind`, `to`, optional `weight`, `basis` and `source`, and `relations_remove` entries with
  `kind` and `to`. `to` is a full `projects/<id>`, `people/<id>` or `topics/<id>` reference. The call requires a known
  writable space, validates every complete edge with the same rules as the store, and never runs ordinary entity update,
  list locking or tree-undo paths.
- **Reading**: the deferred `kb_graph` tool takes `entity`, optional `depth` 1 or 2, optional relation `kinds`, and
  `max_bytes` (clamped to 1024–9000). It resolves merged projects, drops dangling endpoints, applies visibility before
  every count and truncation, and bounds the result to 40 root edges, 8 second-hop edges per node and 100 edges overall.
  Meeting rooms, guests and outward-facing sessions cannot call it. Its first line is compact JSON with visible node and
  edge counts and a truncation flag; `more:` reports omitted visible edges.
- **People folding**: when a project has more than 20 people in the full view or more than 8 in compact view, visible
  owners and decision makers come first, followed by one-hop managers of those people, then self, previously ranked
  links and stored order. At most 12 relation-priority seats are used in the full view and 5 in compact view. With no
  visible key edge, ordering and the explanatory line stay exactly as before. Outward reads receive no relation
  priority and no graph-read hint.

## Topics (#3783)

Projects and chats are filed by where knowledge came from, and their summaries follow fixed status sections (what this is, progress, next steps, risks). They say where a piece of work
stands, not what the owner knows: how a system works, what was decided and why, the commands and steps that work, the pitfalls already hit. Those facts sit in timeline lines (the main
chat's progress, each Agent's last words, to-do conclusions) and chat summaries, and compression drops them over time. Topics file them by subject (`kb/topics.go`):

- **A topic** is a subject (a system, a product, an area), `topics/<slug>/`. It holds **knowledge points** under up to two levels of subtopics (`path`). A point has a kind
  (`concept`, `decision` with its reason, `practice`, `pitfall` with its cause, `fact`, `question` for what is still open), a text of at most 60 characters asked for (200 kept),
  the entries it came from (`sources`: `projects/<slug>` or `chats/<id>` and the day) and the day it was last confirmed (`when`). `points.json` is the record; `summary.md` is
  written from it after every change, grouped by subtopic, and is what search and the assistant read.
- **Distill** (`kb/topic_distill.go`, prompt `kb/topic_distill`): a project is due once its timeline has 8 new lines, or fewer and it has been quiet 30 minutes; a chat (not P3, with
  real people, `HasPeople`) once its summary changed and it was last distilled more than 12 hours ago. One call takes up to 6 KB of a project's timeline lines from where the last one
  stopped (each clipped to 600 characters, oldest first), or a chat's summary (clipped to 6 KB, not split), plus the names, aliases and one lines of the 80 biggest topics, and
  returns at most 12 candidates, each with a topic name and a path. The sizes keep a call's answer well inside its 6-minute deadline (`topicModelTimeout`) also on a model that writes
  30–40 tokens a second (#4350: with 12 KB and 25 points a third of the calls ran out of the 3 minutes they had then). The input starts with the
  owner's today (in their zone), which the prompt reads dates without a year against (a chat's summary writes "12-04"), and each candidate's `when`
  is kept between the source's earliest day (a project stretch's first line, a chat's oldest day file) and today (`distillWhen`): a date after
  today goes a year back when that lands it in range. A date before the source goes whole years forward the same way only when the text the
  call sent does not write its year and month together ("2025-03-10", "2025/3/10", "2025.03", or the CJK year and month marks): then the year was the model's guess. One the
  text writes out stays as it is, because the earliest day may be later than the source's real first day (text retention, `kb.text_days`,
  removes a chat's oldest day files). Any other date out of range, like a missing one, becomes today. A point dated a year early would
  otherwise sort as old and be the first to go when a topic is over its limit. A project call that ran out of time, or whose answer did not fit even in twice the room, is tried
  again (after the usual wait) with half the lines it carried, at least 2, halving again while it keeps failing; a success lifts the cap. A name matching a topic's name or alias (`normName`, as projects match) files it there; a new name opens a topic, at most 4 a call and 150 in all (the
  rest of that call's points for new topics are dropped and logged). How far a source was read is its mark, `.topics.json` in its directory: a project's line count and the size of
  `log.md` when it read to the end (an unchanged size means nothing new, and the timeline is not read again), a chat's summary hash. The first pass over existing timelines is the
  same step from line one, so a knowledge base with long timelines fills in over some rounds.
- **Merge** (`kb/topic_merge.go`, prompt `kb/topic_merge`): a topic with candidates sends its points and up to 40 candidates; the model answers with edits only, never the whole list,
  so the answer stays short however big the topic grows: `add` (a new point from some candidates), `update` (attach candidates to an existing point, optionally reworded) or `drop`
  (outdated, contradicted, or progress rather than knowledge). The engine checks each edit (known point ids, known candidates, kinds, lengths), takes each point's sources and day
  from the candidates it names, and lets go of candidates no edit names. The answer is applied only if the points and that batch are unchanged since the question (a source forgotten
  meanwhile changes them; the topic is merged again next round). A topic keeps at most 300 points (the model is asked to stay under it; past 350 the oldest go).
- **Pinned facts and hand edits**: `pinned` on a topic is read-only input to the merge, which drops points contradicting it. By hand (`kb_update`, `PUT /api/v1/kb/topics/<id>`) a topic's
  name, `note` (its one line), aliases, tags and pinned facts change and lock as for other kinds; its summary cannot be replaced (it is written from the points).
- **Failures** wait like a project rewrite's (`retryWait`, in memory) per source and per topic. Both steps use the model use `kb.topics`.
- **Switch**: `assistant.kb_topics`, on by default (Settings › Knowledge on the web, Settings › Knowledge Selection on the iPhone and iPad, and Persona's settings tool after the user confirms). Off, neither step calls the model; the topics
  already written stay readable, and turning it back on continues from the marks.
- **Reading**: topics list (the most points first), open (`points` in the detail, `links` to the projects and chats they came from), search (`summary.md` and `meta.json`) and change
  events (`kb.changed` with kind `topics`) like the other kinds, through the app API, the assistant's `kb_list` / `kb_get` / `kb_search` and the extension `kb.*` RPC. `kb.recent`
  does not include them by default (it is what came in, and topics are derived). The web shows them under Knowledge › Topics and in the knowledge map (`docs/web/web.md`); the iPhone
  and iPad too (#7251: Knowledge › Topics, a topic's points by subtopic, a point in a sheet, and the map as an outline, with a detail
  column where there is room; `docs/design/DESIGN_SYSTEM.md` "Knowledge map outline"). The Android app shows them too (#7678: Knowledge › Topics, a topic's points by subtopic, a point in a sheet, and the map as an outline; `docs/android/android.md` "Inbox AI drafting and handoff; knowledge base categories, entries and tagging"), without the web's graph canvas.
- **Deleting a source** removes the points that came only from it ("Deleting a connector's saved knowledge" above).

### Organizing topics

An organizing pass (the built-in pipeline, or an extension with `kb.write` over `kb.update`) changes the topics' tree and a
topic's subtopics only through these edits (`kb/topic_organize.go`). One call names one topic (`kind: "topics"`, `id`)
and carries its edits, without the topic's own fields (name, note, aliases, tags and pinned stay a plain `kb.update`):

| Field | Edit |
| --- | --- |
| `new_group` | `{name, note}`: the topic `id`, which is not there yet, made as a group: a topic with a name and one line and no points of its own, for other topics to sit under (below) |
| `parent` | The topic to sit under, by slug (or name); `""` is the top level |
| `move_points` | `[{ids, to}]`: points filed under a subtopic that exists or a new one; `to: []` is the topic itself |
| `rename_path` | `[{path, name}]`: a subtopic's last level renamed; what is under it moves along (onto a sibling's name, the two join) |
| `fold_path` | `[{path}]`: a subtopic folded into the level above |
| `merge_into` | A whole-topic merge, in a call of its own: only ever proposed (below) |

- **Each edit is checked on its own** and a failing one is dropped with its reason, the others applied: ids the topic
  does not hold (`point_not_found`, naming them: one unknown id refuses the whole move), a path with no point at or
  under it (`path_not_found`), a bad level (`bad_path`, `bad_name`: empty, over 40 characters, over 400 in all; a
  rename that would take a point below it past 400 too), no change, a parent that is the topic, below it or missing
  (`parent_self`, `parent_cycle`, `parent_not_found`), and a parent someone else holds (`held`, below). No edit adds,
  drops or changes a point beyond its path; the engine checks this before writing and reads the file back after.
- **`expected_fingerprint`**, required: the topic's `fingerprint` from `kb.get` (which topic it is, its parent and who
  holds it, its points' ids, paths, kinds and texts, its name, note, aliases and pinned facts). When the topic changed
  since, the call is refused whole: `organize.stale`, every edit `stale`, nothing written, and no fingerprint back:
  read the topic again. Edits made against an older tree can pass every other check and still undo what changed since
  (a subtopic another pass folded away, filed into again). An applied answer gives the topic's new `fingerprint` for a
  next call.
- **`dry_run: true`** answers the same and writes nothing. Every answer (`organize`) lists each edit's `outcome`
  (`applied`, `dropped`, `pending`, `proposed`) and the `hints` the call adds, never the ones already there: over 30 points
  directly under one subtopic, over 12 subtopics or topics under one, a subtopic of fewer than 2 points in a topic of
  20 or more, deeper than 3 levels (the same soft limits the hub refuses nothing for). `evidence`, `unlock`, `log`,
  `source` and `profile` on an organizing call are answered in `ignored`, as is `lock` on a pending call or a batch
  action.
- **Batches**: an applied call opens a batch (`organize.batch`); `batch` adds a later call of the same writer to it, so
  one pass is one batch, of at most 200 calls. `undo_batch` (that writer, or the user) puts back within 45 days what
  the batch changed, the newest first. What is not as the batch left it stays as it is now and is named (`skipped`):
  a point or parent changed again since (`changed`), a topic gone or made again under the same slug (`topic`,
  `changed`), a parent that is gone or would close a cycle now (`parent_not_found`, `parent_cycle`).
- **Kept** in `topics/.organize.json`. Every write is recorded there first (`applying`, with what puts it back), then
  made, then marked `applied`. A stop in between is settled the next time an organizing call reads the file: the
  user's confirmation is finished (below), any other write is put back. One that cannot be settled yet (a topic it
  names cannot be read or written) stays `applying` and is logged; calls on its topics are refused as a conflict
  (HTTP 409) until it is, and every other call goes on. A decided batch (applied, undone, rejected, stale) is kept 45
  days after it was decided, and past 1,000 decided ones the oldest go; pending ones stay until answered. A file that
  does not decode is kept aside as `.organize.json.broken-<time>`, logged, and organizing goes on without it: the
  pending batches and the rejected merges in it are no longer offered or remembered, and the user is told nothing
  beyond that log line. The first read that meets it does this, a topic's `kb.get` included, even on a read-only
  knowledge base.
- **Holders** follow "Who holds a field": a parent the user or another extension holds is not changed (`held`, with the
  holder); an extension's parent is its own, unless it writes it with `lock: false` while nobody holds it (as
  elsewhere, `lock: false` adds no lock and removes none, and only `undo_batch` hands back a parent the extension
  set); the pipeline writes only a free parent and holds nothing.
  The user's own `parent` (`PUT`, `kb_update`) takes over an extension's hold. Nobody holds a point's path: the points
  are the curation's.
- **New groups**: `new_group` on a topic `id` that does not exist yet makes it as a group, a topic with no points of its own
  for others to sit under. The call carries a `parent` if the group is to sit under a topic itself, and nothing that arranges
  points; it carries no `expected_fingerprint`, there being no topic to read (one sent is answered in `ignored`). What stands
  in for the fingerprint is that the slug and the name are free, and a call that checks them can be dropped with its reason:
  a slug that is not a plain one, or no name or one over 40 characters (`bad_name`), a slug a topic or a directory has
  (`slug_taken`), a name or slug that another topic has as its name, slug or alias, read as `findTopic` reads them
  (`name_taken`, naming that topic), and a knowledge base of 150 topics already (`too_many_topics`): the limit the pipeline
  stops opening topics at, which counts every topic on disk, one with no points too, so a group takes a place. A group
  dropped takes its `parent` with it. The group is written, as every edit is, with its undo recorded first.
  Whoever makes a group holds it as one (the user, for a confirmed batch): `locked_fields` names `group` and
  `provenance.group.by` says who, in the topic's `meta` from `kb.get`; `unlock` does not take it. The hold keeps forgetting
  sources from removing the group: a topic left with no points and no candidates is removed, and a group that the pipeline
  once filed a candidate under would go with the last of them, leaving the topics under it with a parent that is gone.
  A group that is held stays, with nothing in it. A topic with no points that never had any is left alone, as ever. The
  topic list leaves a group out, and `?groups=1` adds it once a topic with points sits under it. `undo_batch` takes a
  group away again when it is empty, no points, no candidates and no topic under it (the batch's own parents are put
  back first, newest first), and names it when it is not (`skipped`, `not_empty`, with what it holds), leaving it and its
  parent as they are.
- **Pending for the user**: `pending: true` checks the edits and keeps them in a pending batch, nothing written (a
  knowledge base's first grouping, which the user sees before it lands); a writer keeps at most 50 waiting. The user
  answers with `kb.update` from the hub or an app (no extension) or `PUT /api/v1/kb/topics/<id>/organizing` with
  `{"action": "confirm" | "reject" | "undo", "batch": "<id>"}`, where the id names a topic of the batch.
  Confirming applies the whole batch as the user's own write, so its parents are locked as the user's (as `PUT` with
  `parent`) and later passes only propose changing them. It is all or nothing:
  - every topic must still be the one the edits were made for, with the same parent and holder; one whose points the
    edits move must have the same points too. New points or a reworded one line do not stop a parent edit;
  - every edit must still apply, checked in order on the tree as the ones before it leave it, and a parent must be
    the very topic the edit named: by its slug, not another topic that took the name, nor one made again under it. A
    pending batch may make groups, and a call that joins it may name one as its `parent` (by slug or name; a dry run of
    it knows the group too) before it exists. Confirming makes every group first, then sets the parents, and each group
    must still have a free slug and name and room under the topic limit, or the batch turns stale and nothing is made;
  - otherwise nothing is written, the batch turns `stale` and the answer names what stopped it. A write that fails
    partway is put back and the batch waits again. A stop partway is finished instead: the user said yes, so the next
    organizing call writes what is missing where a topic is still as the confirmation found it, counts as written what
    already is as it would write it (the user may have set it by hand meanwhile), and leaves, in the log, a topic
    changed otherwise, gone or made again, and a parent gone, made again or closing a cycle now. Confirming a batch
    already confirmed answers as the first time did.

  Rejecting keeps it, `rejected`. A pending batch whose topics have all been removed turns `stale`.
- **Merges are only proposed**: an extension's `merge_into` on a topic (with `expected_fingerprint`, and only `why`
  and `dry_run` besides) becomes a pending batch of its own (`proposed`, its id in the detail, flagged when either side
  has confirmed facts or held fields or the reason doubts itself). It is refused past 300 points together
  (`too_many_points`: set a parent instead), and when the same merge waits already or the user rejected it
  (`rejected`): a rejection is remembered apart from the batches, so it outlives them. Applying a merge is not
  available yet: the user can reject one or leave it. A proposal one side of which is removed turns `stale`.
- **Reading back**: `kb.get` on a topic gives `organizing`, the pending, applying, stale and rejected batches that name
  it (merge proposals into it among them), so a pass puts what waits and what the user turned down into its next prompt. `GET /api/v1/kb-organizing` lists
  every batch kept, newest first.

For example, an extension moves two points of a topic `greenhouse` into a new subtopic, checked first:

```json
{"kind": "topics", "id": "greenhouse", "expected_fingerprint": "<fingerprint from kb.get>", "dry_run": true,
 "move_points": [{"ids": ["p5", "p6"], "to": ["Watering", "Drip lines"]}], "why": "split the large subtopic"}
```

Grouping flat topics for the user to confirm once: the group first, in a pending batch, then the topics that go under it:

```json
{"kind": "topics", "id": "workshop", "new_group": {"name": "Workshop", "note": "Tools and what is kept in the shed"},
 "pending": true, "why": "first grouping"}
{"kind": "topics", "id": "tools", "expected_fingerprint": "<fingerprint from kb.get>", "parent": "workshop",
 "pending": true, "batch": "<batch from the first answer>"}
```

### Daily tidying of topics (Labs)

A Labs trial, off by default, in the organize lane (`assistant/knowledge/kb_organize.go`), which runs beside the topics lane: once a
day it keeps the topics' subtopics and tree in order, through the edits above and nothing else. It is the built-in pipeline's
(`kb.PipelineWriter`) organizing pass; the weekly pass that comes after it is a later change.

- **The switch** is the settings document `kb.organizing` (`kb_organizing_settings.go`), kept in the settings table as `kb.selection` is,
  read through a cache that is refreshed after a `PUT` and every 5 minutes. A missing document, or one that cannot be read, is off.
  The document is `{"enabled": false, "limits": {"daily_topics": 20, "daily_calls": 16}}`: `enabled` is the one switch (the Labs card
  "Organize the knowledge map regularly"); `limits` is optional, 1 to 60 topics and 1 to 48 model calls a day, and absent or 0
  means the defaults shown. `GET` and `PUT /api/v1/kb/organizing/settings` are the user's own: an extension or a read-only device
  is refused (403). The `PUT` takes the whole document (an unknown field is refused; `limits` left out keeps the saved ones)
  and an optional `expected_enabled`, the value the caller read, answered with 409 when the switch is not that any more. The weekly
  pass will add `weekly` (a boolean; absent follows `enabled`), `machine`, `launcher` and `model` to this same document, so
  a document saved now reads on as it is. The assistant's root package has no field for it.
- **Off means stopped, and nothing is lost.** With the switch off, or the topics off (`assistant.kb_topics`), the lane returns before it
  reads a topic or calls a model, and a run in progress stops before its next model call and its next topic. Turning it off keeps
  `kb.organizing_daily` and every batch: what was applied can still be undone, and turning it on again goes on from where it was.
- **When it runs.** All of: the switch is on; the user's local time (the saved zone) is 03:00 or later; today was not tidied
  (one run a day); the topics lane ran and left no work (its last run did not stop at its cap); the user has not changed a topic
  in the last 10 minutes (`Engine.TopicEditedByUserAt`: a `PUT` or `kb_update` on a topic, since the process started; their
  answers to an organizing batch do not count); and something is new. The first time it looks (the switch just turned on) it only records every topic
  as it is: those points are old, and the tidy places the points that come after. A look that finds nothing new uses up neither the
  day nor a model call, and is not repeated for 30 minutes.
- **What it does**, in this order, for at most 20 topics a day (most new points first; the rest wait for the next day with their
  marks unmoved) and 16 model calls (placement first; a topic with no call left for it waits):
  1. **New points go under the topic's subtopics.** The new points are those at a topic's root with a number above the highest it
     saw. The model (purpose `kb.topics`, thinking off, at most 4,000 tokens of answer, several small topics to one call, each call's
     input at most 9 KB: samples go first, then deep subtopics, then the newest of the new points) is shown the topic's
     numbered subtopics and answers a number for each new point, or 0 to leave it at the root. Only a listed new point, only a
     listed subtopic: a number the topic does not have, or a point that was not listed as new, is dropped before anything is sent. It
     never makes a subtopic and never moves an old point. An answer that ran out of room is asked again once, in halves. A topic
     whose top-level subtopics alone do not fit one call keeps its new points where they are (seen, not asked again), and
     one topic's points go to at most 50 subtopics a day.
  2. **A subtopic of fewer than 2 points is folded** into the level above, in a topic of 20 points or more, the deepest first, at
     most 10 a topic a day. No model.
  3. **A subtopic whose name is clearly wrong is renamed**: at most 2 a topic a day, never onto a sibling's name.
  4. **A topic made since the first look is filed under a parent**, asked once, in one call: the model is shown the new topics and the
     others, and a parent it names that was not listed is dropped. A parent the user (or another extension) holds is not changed.
  It does not merge topics, make group topics, rename topics or touch a pending batch of the user's.
- **Only through the interface.** Each topic's edits go through `Engine.OrganizeTopic` twice: as a dry run, then for real, with the
  fingerprint of the topic as the model was shown it (`kb.get`'s `fingerprint`). A topic that changed since (the answer is `stale`)
  is given up for the day whole, nothing written, its marks unmoved; the lane never sends it again with a newer fingerprint. The folds
  are worked out on the topic as it is after the first call, with its own fingerprint. All the day's calls go into one batch,
  which the first call opens and the others join.
- **Undo.** The day's batch is in `GET /api/v1/kb-organizing` and in the state (`today.batch`, then `runs[].batch`); `PUT
  /api/v1/kb/topics/{id}/organizing` with `{"action": "undo", "batch": …}` for any topic it names puts back the whole batch, newest
  first, leaving what changed since (45 days, as every batch).
- **Progress** is the settings document `kb.organizing_daily`, which only the organize lane writes: a mark per topic (the highest point
  number seen, a sum of its points, name and parent), today's calls, topics, batch and tally, the reason it waits (`new_content`,
  `done_today`, `topics_lane`, `user_editing`, `model`), and a summary of each of the last 30 days. It does not use Memory
  dreaming's journal (no `memorydream` import): the batch log is the interface's own.
- **The two lanes write one directory.** The topics lane (`DistillTopics`, `RefreshTopics`) and this one both write `topics/`. Every
  write of a topic's points takes `Store.topicMu`: the distill step's filing of candidates, the merge step's write (it asks the model with
  no lock held and applies the answer only if the points and the candidates are what it asked about, `topicFingerprint`, paths
  included), forgetting a source, the user's `PUT`, and an organizing call, which takes `applyMu` and then `topicMu` for its whole read,
  check and write (nothing takes them the other way round). A merge asked before an organizing write answers for a tree that is gone
  and is dropped, to be asked again next round. The tidy's fingerprint leaves out the candidates the topics lane files (`pending`), so
  those do not stop it; a merge that landed, or any change of the points, name, one line, aliases, pinned facts or parent, does. The
  merge step's repair of a topic left marked dirty with no candidates by a stop between its two writes (`settleDirtyTopic`) reads the
  points under `topicMu` too: it used to write a copy read before the lock was let go, which could put back paths an organizing
  pass moved in between.

For example, with the switch on, a topic `greenhouse` has subtopics `Watering` and `Watering / Drip lines`, and two new points at its root.
The lane shows the model both subtopics and the two points, the model answers the number of `Watering / Drip lines` for one and 0 for
the other, and the lane sends `{"kind": "topics", "id": "greenhouse", "expected_fingerprint": "…", "dry_run": true, "move_points":
[{"ids": ["p41"], "to": ["Watering", "Drip lines"]}], "why": "daily tidy"}` and then the same without `dry_run`.

## Who uses it

- **Persona (main chat and other chats)**: CLAUDE.md describes the layout and requires "keep context flowing"; MCP tools `kb_search` (full text) / `kb_list` (sorted list) /
  `kb_get` (profile + last 7 days' messages) / `kb_update` (create projects, edit profiles, tag, link, add timeline entries; manual tags lock and are not overwritten by compression);
  live snapshots include the 6 most important projects and 8 chats that have not ended ("Chat state and finished projects"). These four tools belong to the assistant (parameter defaults and limits in `assistant/knowledge/kb_get_fit.go` and `kb_get_render.go`, model-facing copy in `prompts/mcp/kb/kb_get.md`),
  and since 2026-11-04 so does the knowledge base, so they call the engine directly (formerly bus calls to hub `kb.search` / `kb.list` / `kb.get` / `kb.update`).
- **What `kb_get` hands the model** (#7316, `assistant/knowledge/kb_get_fit.go`): a project's people (every member of each group chat linked to it, thousands for a large one)
  are folded to 20, ranked as the detail's links are (importance, relevance, last seen), with a line giving the total and the meta.json that has them all. Any result
  past 20,000 estimated tokens (a CJK character as 1.25, an ASCII one as half) is cut at a line's end (inside the line when it began over 2,000 bytes back), with a
  line saying how much was left out and where the files are: Claude Code refuses an MCP tool's output past 25,000 tokens. Only the tool's text changes; the
  files, `kb.get` and the apps' detail pages are as before.
- **Recording clock windows and the hour index**: `kb_get(kind="recordings")` accepts optional `from` and `to` clock values in the recording's local zone
  (`HH:MM` or `HH:MM:SS`, `from` inclusive and `to` exclusive). Invalid values, a reversed interval, or `from`/`to` on another kind return an English error.
  A window selects from the complete retained transcript before `section="messages"` and `limit`/`offset` line pagination; `max_bytes` and the token ceiling
  still bound the answer, and an explicit `recent_chars` keeps its usual prefix cap. When automatic clipping or output fitting omits transcript lines, no
  window was supplied, and the caller did not choose explicit pagination, the result ends with a compact directory of active hours: clock span, line and
  character counts, speaker shares where a speaker timeline exists, segment ranges for numbered all-day transcripts, and bookmark hints. Fully shown and
  short transcripts, windowed reads, and explicit pagination get no index, so their output stays unchanged.
- **Main chat**: hub settings `assistant.main` stores its session id (set by `POST /api/v1/assistant/conversations` with `main: true`,
  cleared by `PUT /api/v1/assistant {"main":"-"}`). When requesting a snapshot per message, node passes the session id to `assistant.context`; main-chat snapshots start with "This is the main chat".
- **AI twin**: Agent prompts end with this chat's profile and its first 3 projects (`<persona-context>`), requiring new conclusions to be written back to the project timeline through `kb_update`.
- **Scheduled tasks** (morning briefing, evening review and user-created): every run's prompt ends with instructions to review important projects first, report by project and record new progress.
- **Agent finishes**: after an Agent in herdr ends a turn (before notification decisions), its final words go into the timeline of the project owning its directory,
  or of the projects the session was placed in ("Placing Agent sessions in projects" below)
  ("Agent · Title · Machine", once per Agent within 30 minutes), triggering a summary rewrite. Once the hub decides the turn stopped, it sends `kb.agent_turn` to the manager,
  queuing it while disconnected (see "Who owns what" above).
- **Task finishes** (#2820): when a task dispatched by the main chat completes (automatically or by user action), the assistant extracts a one-line conclusion and links from the Agent's final reply and adds them to the project timeline for the working directory ("To-do · Title";
  if no registered code directory matches, use the directory name to find a project without registered directories). This bypasses the 30-minute limit above; the next Agent started in this project's directory receives the project description and latest 5 "To-do ·" conclusions as
  `<persona-context>` before its first message. See `docs/assistant/todos.md` ("Record conclusions on completion").
- **Agents**: project `dirs` stores `<machine>:<path>`; `GET /api/v1/kb/projects/<slug>` returns Agents running there. Starting an Agent from a project in the app,
  or asking Persona, includes the project profile as context.

## Configuration

The manager's `manager.json` (`~/.persona/managers/assistant/manager.json` for the built-in manager, `docs/operations/config.md` ("manager.json")):

```json
"kb": {
  "enabled": true,
  "text_days": 3650,
  "attachment_days": 30,
  "attachment_days_by_source": { "<source>": 3650 },
  "history": { "enabled": false, "sources": { "<connector id>": { "profile": "careful" } } },
  "lark_minutes": { "enabled": false, "since_days": 30, "interval_minutes": 60, "doc_search": [] },
  "ai": { "base_url": "<gateway address>", "api_key_file": "<key file>", "model": "<model>" }
}
```

If `kb.ai` is omitted, use `inbox.triage_ai`, then `ai`. `attachment_days_by_source` overrides `attachment_days` for the sources it names; both are capped at `text_days`
("History import" above), so a source whose images are imported for years needs `text_days` that long too.
`kb.history` turns on the history import (off when missing; `docs/operations/config.md`). `kb.lark_minutes` turns on the Lark minutes and document-title import ("Lark minutes and documents" above; off when missing).
`enabled: false` disables everything. Only the manager reads this section ("Who owns what" above; the hub neither reads it nor hands it over), and its model configuration takes `kb.ai` as the default for the `kb.*` purposes.

## Extensions organizing the knowledge base (#1908)

Extensions can call `kb.list`, `kb.recent`, `kb.get`, `kb.day`, `kb.search`, `kb.update`, `kb.owner` directly over RPC without a full hub token.
The hub checks the extension's actually granted `kb.read` / `kb.write`, then forwards to the manager owning the knowledge base, including when it runs on another machine.
`kb.write` does not include read permission. Legacy `hub_api` HTTP and RPC remain available, but internal calls such as `kb.forget` and `kb.posts_*` are not exposed to extensions.
For parameters, pagination, errors and event subscriptions, see [Extensions](../extensions/extensions.md#knowledge-base-rpc-1908).

### Corrections, locks and unlinking

Metadata of all six entity types can include `pinned` (user-confirmed facts) and `locked_fields` (protected fields). `kb.update`, the original HTTP PUT and assistant `kb_update` share write logic:

- Omitted or `null` `tags` keeps the current value; explicit `[]` clears; a nonempty array replaces. After explicit clearing, metadata retains `tags: []`, allowing clients to replace cached tags with the latest empty value.
- Only explicit updates change `pinned`; an empty string clears it. Compression and project rewrites receive it as read-only input; the model cannot overwrite stored facts. Person corrections also feed related chat compression.

Recording detail responses advertise `supports_expected_pinned: true` beside `detail` when a correction can be
conditional. On that manager, send `expected_pinned` with `pinned` to compare the previously displayed facts in
the same recording transaction. Use `""` for previously empty facts. A mismatch returns HTTP 409 and keeps the
existing facts. Read the latest facts before applying a retained draft. Omitting the condition preserves the
original update behavior.
- People accept `status: active`, `ignored` (an account excluded from automatic person notes, summaries and new chat/project associations), or `self` (the owner, excluded from external participant rosters). Missing or empty metadata status retains normal active-contact behavior. In updates, omitted or empty status keeps the current value; use `active` to restore a contact. Other nonempty person statuses are rejected before changing fields or links.
- Historical associations and summaries remain on disk; linked-entity rosters and project deduplication member counts omit ignored/self accounts without deleting those records. `kb.list` for people omits ignored accounts before ranking and pagination, so totals and offsets count only listed people; self accounts remain listed. Ignored accounts can still be explicitly read by ID with `kb.get` and corrected with `kb.update`. This does not synchronize `self` into the separate encrypted `kb.owner` record.
- Manual writes lock fields touched by default, including person `note` and `status`, summaries, project descriptions and associations. Background writes reread current protected fields at write time so corrections made during a model call cannot be overwritten by stale objects.
- `lock: false` adds no locks in this update, letting extensions choose continued background maintenance; it does not remove existing locks. Legacy `locked` tag protection remains effective.
- `remove_people`, `remove_chats`, `remove_projects`, `remove_aliases` remove associations or project aliases, not entities. A batch adds first then removes, so removal wins; existing reverse associations are removed too. `remove_aliases` applies to projects. The user's removals also keep that one link out of automatic writes ("Removed links" below).
- Automatic deduplication skips manually protected projects and associations. Explicit merging retains existing merge precedence, updates locked reverse associations and concatenates both pinned values; the source remains a merged record with its original protected metadata readable.

For example, remove a project member while recording a confirmed fact:

```json
{"kind":"projects","id":"example","remove_people":["person-a"],"pinned":"This project is maintained jointly by the team."}
```

This is not a cross-file transaction and adds neither `If-Match` nor a revision log. Write failures return errors; do not automatically retry a failure as a new user confirmation.

### Removed links (#10333)

Removing one wrong person or chat used to lock the **whole** list on both entries, so a project stopped picking up new people and chats for good. Now a removal by the user keeps out just that link (`kb/exclude.go`):

- **Recorded on both entries**: the user's `remove_people` / `remove_chats` / `remove_projects` (app, assistant `kb_update`, HTTP `PUT`, `kb.update` without an extension) add the id to the entry's `excluded` under the list it left, and the entry's own id to the other one's, for example `"excluded": {"people": ["alice"], "chats": ["team-chat"]}` on project `billing-migration` and `"excluded": {"projects": ["billing-migration"]}` on `alice` and `team-chat`. Items are named as in the project's `items` (`docs/<id>`). Only ids of existing entries are recorded.
- **Automatic writes** (compression, project linking, connectors, history import, merges: every `putEntity` without `manual`) leave excluded ids out of the list they write and keep `excluded` as it is on disk; everything else in the list is added and removed as before. Linking a chat by hand brings its people except the ones the user took off the project.
- **Extensions** cannot make an excluded link: `kb.update` drops it from `people` / `chats` / `projects`, applies the rest, and names it in `ignored`. An extension's own removals exclude nothing.
- **Linking again by hand** lifts the exclusion on both entries. `allow_people` / `allow_chats` / `allow_projects` (user paths only: HTTP `PUT` and `kb_update`) lift it without linking, so Persona may link it again on its own. They follow the kind's lists (projects: people, chats; chats: people, projects; people: chats, projects; docs, meetings, events and recordings: projects); others land in `ignored`.
- **Whole-list lock**: `lock_lists: true` also locks the lists a removal touches, on both entries (`locked_fields`), as before. `lock_lists: false` keeps out only the removed link. Unset, a removal locks as `lock` says (unset or `true` locks): what older clients asked for, so they keep getting it. The web, iPhone, iPad and assistant `kb_update` send `false` unless the user asks for the lock. Existing `locked_fields` keep their meaning; nothing is migrated.
- **Held to no project**: the user's removal from a chat's own side that locks its lists (`lock_lists: true`, or unset with `lock` unset or `true`) and leaves it no project sets `held_off_projects` on the chat. It applies only while the chat's `projects` stay locked: compression links the chat into none of the projects it names, new ones included, and adds none of its people (Evolution above); a project it names still gets the progress logged. The user linking a project to it by hand (from either side) or allowing one again (`allow_projects`, or `allow_chats` on a project) clears it; an extension's link (`kb.update`) does not. A lock alone does not hold a chat: linking by hand locks by default, and a removal with `lock_lists: false` leaves that lock, so such a chat is still linked into new projects. Automatic writes keep the flag.
- **Detail**: `GET /api/v1/kb/{kind}/{id}` (and `kb.get`) adds `removed`, the excluded links named as `links` are, for the app to list with Allow again.
- **Merges** keep what the user removed from either project off the kept one, both ways, unless the kept project links it; the merge record (`merge.excluded`) lets an unmerge give it back. Forgetting a source drops its ids from `excluded` too.

On iPhone and iPad (#10481), **Remove Link** is available from a row's swipe actions or menu. The confirmation keeps both
entries and offers an off-by-default switch to protect both lists. The row disappears immediately. The app confirms the
change only after both details show the link absent and excluded, and both lists locked when requested. If a read fails
or an older hub returns only locks, **Check Again** reads both entries without sending another write. **Removed by you**
shows the links this entry keeps out. **Allow again** clears the exclusion and reads the entry back. For a project's
linked document or other item, the write goes to the item. Allowing the link leaves existing locks in place and lets a
future automatic update link it if the lists permit it.

### Who holds a field (#6100)

Locks used to say only "a person wrote this"; an extension's write counted as the user's, so a curation extension could overwrite what the user corrected.
Now every locked field has a holder, and writes follow **the user > an extension > the built-in pipeline** (`kb/attribution.go`):

- **Holder**: a locked field (in `locked_fields`, the legacy `locked` for importance / relevance / tags, or a non-empty `pinned`) is the user's unless the entity's `provenance` names an extension for it:
  `"provenance": {"summary": {"by": "ext:<extension id>", "at": "…", "evidence": [{"chat": "<chat id>", "day": "2026-01-02", "n": 12}]}}`. A field nobody holds is free.
- **The built-in pipeline** writes only free fields (as before: background writes keep `locked_fields`, `pinned` and now `provenance` as they are on disk).
- **An extension** (`kb.update` over RPC, attributed by the manager; the extension cannot name itself) may write free fields and fields it already holds. A field the user or another extension holds, on the entity or on the other side of a link it adds or removes,
  refuses the **whole** update with `conflict` and the holders; nothing is written. The fields it writes with a lock (the default) become its own, with its `evidence`. With `lock: false` nothing is held: the value is a suggestion the pipeline may replace.
  Its importance / relevance are held through `locked_fields`, never the user's legacy `locked`. `unlock` hands fields it holds back to the pipeline (unlocking `pinned` clears it). `merge_into` is refused when anything on the project folded away is held by someone else.
- **The user** (app, assistant `kb_update`, HTTP `PUT`) writes anything, as before, and takes over every locked field touched: its provenance is dropped, so the extension can no longer change it.
- The answer carries `before`: each written field's previous value (`summary` the old text), so the extension can keep its own undo log; undo is another `kb.update` with those values, plus `unlock` when the field was free before.
- **Without extensions nothing changes**: no write adds `provenance`; the user's writes only remove entries that exist. The legacy `hub_api` HTTP `PUT` from an extension token still counts as the user.

### Project freshness and reference-only sources

A project's `updated` time records its latest project change. Its `freshness` records what the saved `summary` and
`one_line` cover. HTTP project list and detail and RPC `kb.list` and `kb.get` use the same projection. For people browsing through the assistant,
`kb_list` keeps each navigation row within 300 UTF-8 bytes including its newline. Projects show the ID, title,
importance and relevance, a brief summary and `needs_review`. Use `kb_get` or set `include_provenance=true` on
`kb_list` for full project freshness and sources, including review reasons, responsible parties, timeline positions
and uncovered counts. The navigation budget excludes these explicit details. Read exact body timestamps and
recording gap intervals with `kb_get`.

- `freshness.fields.summary` and `freshness.fields.one_line` describe the value actually saved. `writer` and `source`
  identify a recorded write. `review_by` names the current maintainer, either `persona`, `user` or `ext:<id>`. A
  legacy lock still belongs to the user under the lock contract. It supplies no historical writer or evidence cutoff.
- `cutoff.timeline_from` and `cutoff.timeline_through` are byte offsets into the project's `log.md`, with an
  exclusive end. `cutoff.sources` names the other inputs and their opaque revisions. A rewrite reads at most the
  latest 40 timeline entries, the first eight linked chat summaries and delivery states, up to five linked Moments
  posts, and pinned facts. The cutoff describes that input window. `timeline_truncated` marks earlier entries
  outside it. Raw chat messages waiting for compression are also outside the recorded coverage.
- `freshness.timeline_end` and `freshness.evidence` describe the current evidence positions in that scope.
  `uncovered_evidence_count` counts newer timeline entries and current source revisions absent from the field's
  cutoff. An uncompressed chat contributes one pending source revision. Where no cutoff is recorded, the count
  describes retained evidence whose coverage is unknown. If the recorded timeline was replaced or cannot be read,
  the count can be absent. Byte offsets include late-arriving entries with an older source timestamp.
- A successful rewrite advances coverage only for the nonempty outputs it saves. A lock, omitted output, failed
  model call, or metadata edit leaves the previous evidence record alone. The review gap is visible even when the
  project is no longer `dirty`. A changed summary edited through `kb_update` or HTTP has a recorded writer and
  unknown cutoff. A previously saved `one_line` keeps its own cutoff and shows `summary_edited` until refreshed.
  The existing pipeline can refresh an unlocked one-line field. A locked line retains its text, cutoff and maintainer.

When the authoritative knowledge lives elsewhere, set `project_mode: "reference-only"` through the owner's HTTP PUT
or `kb_update`. Add external HTTP(S) pointers with `source_urls`, alongside a name, aliases or routing fields.
`source_urls` replaces the list, an empty list clears it, and omitting it preserves it. The list accepts up to 30
URLs of at most 2048 bytes each, without embedded credentials. This example is a body for
`PUT /api/v1/kb/projects/garden`.

```json
{
  "project_mode": "reference-only",
  "source_urls": ["https://example.org/garden"],
  "aliases": ["Garden guide"]
}
```

- Reference-only projects remain available for routing by name, alias, source and linked entities. The pipeline
  skips project rewrites and records skipped derived timeline writes in its logs without the payload. The policy
  also blocks project worker-memory writes. Independently configured source archives keep their own data and
  retention settings.
- Writes carrying `summary`, `log`, `goal`, `my_role`, `note` or `pinned` are refused as a whole, naming the
  fields, on the user and extension paths. A request that enables reference-only cannot carry those fields either.
  Extensions cannot change the source settings. Merges and unmerges involving a reference-only project are refused.
- Existing project text, history and locks stay on disk and remain readable. The mode marks that text as retained
  history. To resume local detail writes, send `project_mode: "full"` in a separate request first. Previously
  skipped writes are not replayed.
- `sources` projects canonical identities without merging projects or moving history. A GitHub issue or pull
  request is identified by the lowercased repository and its number, regardless of a comment anchor or issue / PR
  URL spelling. Local references stay available in `refs`. `delivery_state` and `delivery_at` come from the
  current archive observation. `environment_verification: "unverified"` means the Hub has no independent
  deployment or acceptance evidence in this contract. A merged PR is a delivery fact, and verification still
  requires evidence from the target environment.

### Fields each kind takes

Every write path (`kb.update`, HTTP `PUT`, the assistant's `kb_update`) takes only the fields the entry's kind uses (`kb/fields.go`). Everything else is taken out of the update before it applies, so it is neither written, nor locked, nor attributed. The answer names it in `ignored: [{field, reason}]` (the assistant's tool says "Not saved: …"); fields used are written as before. Any kind takes `importance`, `relevance`, `tags`, `pinned` and `lock`, and in addition:

| Kind | Also takes |
| --- | --- |
| projects | `name`, `project_kind`, `status`, `goal`, `my_role`, `note`, `summary`, `log` (with `source`), `aliases` / `remove_aliases`, `chats` / `remove_chats`, `people` / `remove_people`, `dirs`, `merge_into`; on the user's paths also `parent`, `milestone`, `milestones` ("Project parents and milestones") |
| chats | `name`, `summary`, `projects` / `remove_projects`, `remove_people` |
| people | `note`, `status`, `profile`, `projects` / `remove_projects`, `remove_chats` |
| docs, meetings, events | `note`, `projects` / `remove_projects` |
| topics | `name`, `note`, `aliases` / `remove_aliases` (`summary` is refused: it is written from the points); organizing edits in a call of their own ("Organizing topics") |
| recordings | `projects` / `remove_projects` |

The user's paths (HTTP `PUT`, `kb_update`) also take `lock_lists` and the kind's `allow_*` lists ("Removed links" above).
For projects the owner can also send `project_mode` and `source_urls` ("Project freshness and reference-only sources").
These settings are unavailable to extensions. `one_line` has no public write field. Unknown keys are rejected.

A person's `summary` and `log` used to be dropped without a word (and `summary` was even locked, for nothing): summary.md is written from what is known of the person. What an extension knows of them goes in its `profile`.

### Person profiles

A person's summary.md (`WritePersonSummary`) is written from what is known: the user's confirmed facts (`pinned`), the note, the projects and chats, the direct chat's summary. Group-chat entries show the name and link, while the group's current one-line update lives in the chat's metadata. Project entries show only the name and link, and the current progress is on the project's own page. What a writer has learned about the person (an extension that keeps track of the people the user deals with, or the user) goes in a **profile** of its own, in four parts kept apart (`kb/profile.go`):

| Part | What | Each item |
| --- | --- | --- |
| `facts` | Their role, what they are in charge of, how they relate to the user | `text`, `sources` |
| `views` | What the user said of them, in the user's own words | `text` (quoted), `sources` |
| `inferences` | What the writer infers and nobody stated; only a hint | `text`, `basis` (required), `sources` |
| `commitments` | Promises and to-dos between them, either way | `text`, `owes` (`user`: the user to them; `them`: they to the user), `due?` (YYYY-MM-DD), `done?`, `sources` |

- **Sources** are required on every item (1 to 5): a knowledge-base path (`chats/<id>/messages/<day>.md`, `recordings/<id>`), a URL, or `user` for the user's own word.
- **Bounds**: at most 30 items a part, 500 characters a text, 300 a basis, and 8000 bytes for one profile as summary.md shows it. A profile that breaks a rule is refused whole (`invalid_params` over RPC, 400 over HTTP) and nothing of the update is written; nothing is cut to fit.
- **Whose**: each writer has its own (`ext:<id>` for an extension, `user` for the user's writes). A write of `profile` replaces only the writer's own as a whole; one with no items removes it. Nobody else's profile, nor the person's `pinned` and `note`, is touched, so a profile never conflicts with another holder and adds nothing to `locked_fields` or `provenance`. The answer's `before.profile` is the writer's profile before (or `null`).
- **Stored** in `people/<id>/profiles.json`, outside meta.json and outside search.
- **Shown** in summary.md after the pinned facts and the note. There is one section per writer (the user's first, then the extensions' by id), headed with who wrote it, when, and that it is the user's private knowledge, for reference only and never to be passed on to the person or written into anything sent to others. Each part has its own subheading, and every line carries its part (`[事实]`, `[用户原话]`, `[推断·仅供参考]` with its basis, `[承诺·…]`), so a line a search returns still says whether it is a fact or a guess. All profiles together are at most 16000 bytes; a profile that would go past that is named but not shown.
- **Read**: `kb_get` and `kb.get` show it in `summary`, and `kb.get` also gives `profiles` by writer as written, for an extension to read its own back. `kb_search` and `kb.search` find its lines in summary.md, labelled. An ignored person (`status: ignored`) has no summary.md, so its profiles are kept but not shown.

#### Who reads the private parts

`views` and `inferences` are the user's private view of someone. A conversation that writes to other people on the user's behalf never reads them; the hub enforces this by the conversation's origin, without relying on the heading's instruction (`assistant/outward_reader.go`):

| Conversation | Origin | Reads |
| --- | --- | --- |
| The inbox's AI twin (drafts and sends replies) | `inbox` | Facts and commitments only |
| Lark `/agent` (answers in chats other people read) | `lark_agent` | Facts and commitments only |
| Any conversation an extension opens (its answers go to the extension, which may send them on) | `extension`, or any origin with `opened_by` | Facts and commitments only |
| A private-DM visitor's: the larkx guest, its opt-in full session, and every conversation, scheduled run or Agent that session's tree opens, schedules or starts (told by where it came from: noted `dm` before its start, the conversation that opened it, the start's own record kept before it is made, an Agent's custody and to-do, so a restart keeps it) | `channel` + `dm`, a `larkx_dm` guest | Facts and commitments only |
| The main conversation, the user's other conversations, a channel's (the owner's private chat) | `user`, `channel`, … | Everything |
| An extension with `kb.read` (`kb.get`, `kb.search`) | — | Everything, as before |

- **How**: for such a conversation the hub drops every line of a private part, and the parts' subheadings, from whatever any of its tools returns: `kb_get`'s summary.md, `kb_search`'s hits (passed over during the search, so they do not use up its limit), and quotes in `conversation_read`, `agent_read` or any other tool's text. summary.md writes every line of these parts on one line with its label (`[用户原话]`, `[推断·仅供参考]`), even for a profiles.json edited by hand, so a line is recognized wherever it turns up (`kb.PrivateProfileLine`).
- **When unsure, less**: while the origins cannot be read, every conversation is treated as one of these; so is a conversation not noted yet while a start on its machine is under way (its first tool calls can come before its origin is noted).
- **Not covered**: the conversation's own file and shell tools (Read, Bash) on a computer that also holds the knowledge base can open `people/<id>/summary.md` or `profiles.json` directly, and an extension's own MCP tools answer it without passing through the hub. A paraphrase, rather than a quote, of a private line in another conversation is not recognized either.

### Built-in organization and extensions side by side (#6100)

An extension that curates (a daily and weekly pass: triage, sourced summaries, deterministic checks, proposals for review, merges and splits) runs **on top of** the built-in pipeline, not instead of it:

- **Raw data stays with the built-in pipeline.** Archiving, the per-day message files, compression (`compress`), documents / meetings / events (`items`), project evolution and timelines (`project_commit`), deduplication (`dedupe`) keep running every round, installed extension or not.
  Every source (Lark, mail, WeChat, iMessage, GitHub, calendar, documents, recordings…) lands in the same entities, so an extension reads all of them the same way: `kb.recent {since, until}` is one feed of what came in across kinds and sources (chats carry `source`), `kb.day` a chat's text with line numbers, `kb.get` anything else.
  Extensions never write raw messages.
- **Extension results go in through `kb.update`** (summaries, notes, goals, tags, pinned facts, links and their removal, aliases, timeline lines with `source`, merges), with evidence pointing at the day file and line they rest on.
- **The pipeline yields per field, by holder, not by a global switch.** A summary the extension holds is not rewritten by compression; held links are not restored; deduplication skips protected projects. Everything the extension doesn't hold keeps being maintained.
  The extension decides how much it takes over (it can write with `lock: false` to suggest, or hand fields back with `unlock`); the user decides the boundary: granting `kb.read` only (a shadow run that writes nothing), or also `kb.write`, the extension's own settings (sources, kinds, what it may apply without asking), and any edit of their own, which wins.
- **Order**: the pipeline runs continuously (every 2 minutes, 5 seconds after new data); a curation extension runs its daily pass after the day has closed in the user's time zone (reading `kb.recent` for that day) and its weekly pass on top of the daily ones; between passes it may follow `kb.changed`.
  A field the extension wrote then holds until the user edits it or the extension unlocks it.
- **Conflicts**: the user wins over any extension, an extension over the pipeline; between two extensions the first holder keeps the field. A `conflict` answer is a question for the user, not an error to retry: the extension puts it in its review queue (proposals, review and undo are the extension's, kept in its own data directory).
- **Scheduling** is the extension's own: `on_startup` with its own timer, remembering the last pass in its data directory and catching up after a restart. **Model calls** for extensions are #6102.

### Placing Agent sessions in projects (#19980)

By default an Agent session belongs to the projects whose code directories (`dirs`) hold its working directory. That
cannot tell sessions apart when many of them run in one directory for unrelated matters: all of them land in the one
project that owns the directory. An extension that can tell what a session works on (from its content, a to-do, a
ticket) says so with a **placement**:

- `PUT /api/v1/kb/agent-projects/<machine>~<session>` with `{"projects": [...]}` (scope `kb.write`) names the projects,
  each by slug, else by name or alias the way every other reference to a project is resolved (a name beats an alias,
  then the most recently updated project); a merged project stands for the one it was merged into, however long the
  chain of merges, and a project that does not exist is `404` and changes nothing. An empty list removes the
  placement. The answer is `{id, projects}` with the slugs kept.
- `GET /api/v1/kb/agent-projects` (scope `kb.read`) lists the placements, newest first
  (`{items: [{machine_id, session_id, projects, updated}]}`).

A placement replaces the directory answer for that session wherever the session is known: the timeline line of a
finished turn ("Agent finishes" above), a project's Agents in `GET /api/v1/kb/projects/{id}` (a project without
`dirs` lists Agents once a session is placed in it), and the project names in the Agent triage and delegate prompts.
A session without a placement, or whose placed projects are all gone, gets the directory answer as before, so an
install without such an extension behaves exactly as it did. Where only a directory is known (a new Agent's routing,
`kb.projects` for a directory) the directory answer is used.

A placement keeps naming its project through later merges: the sessions follow the project into the one it went
into. Deleting a project takes it (and the projects merged into it) out of the placements, so a new project that
later takes the slug does not inherit the sessions; the trash entry records what each placement lost (`placed`), and
restoring the project gives it back, except to a session placed anew in between.

The hub does not decide placements and makes no model call for them. They are kept in one file,
`projects/.agent-projects.json` (a dot file: listings and search skip it), bounded to the newest 5000.

### Owner information and change notifications

`kb.owner` returns `{name, aliases, handles:[{kind,value}]}`. Name comes from `assistant.owner`; aliases are edited by fully authorized users through existing
`PUT /api/v1/assistant` field `owner_aliases` (omitted keeps, `[]` clears). An extension with only `kb.write` cannot change the global owner identity.
Handles combine configured email addresses whose knowledge archiving remains enabled and sender identities explicitly marked `Mine` in later archives; they are neither reverse-engineered from other people's identity hashes nor guessed from historical "me" messages.

Ordinary people's raw identity hints still never touch disk. Owner identity uses a separate private encrypted record isolated from ordinary entities, full-text search and profile snapshots; its key comes from the manager's
`handles.key`, using a distinct encryption purpose. Without the key, observed identities stay only in memory and must be synced again after restart. Deleting a source clears that source's observations;
an identity jointly confirmed by other sources remains. Disabling an email archive source also stops returning its live account identity.
Corrupt ciphertext, a mismatched key, or existing ciphertext with a missing key causes owner reads and identity cleanup to fail, while normal knowledge-base functions remain available; new observations never overwrite an unreadable record.

Extensions declaring `events` subscriptions to `kb.changed`, `kb.forgotten` and granted `kb.read` receive body-free notifications:
`{kind,id,what}` (`what`: `metadata`, `summary`, `messages`, `log`) or `{source}`. Manual and background writes share the notification path;
forgotten is sent only after source files and index deletion succeed. Notifications are best-effort, not a durable change log; disconnects or congestion can lose them, so extensions should list/get again at startup to reconcile state.

### Discussion anchors

A discussion anchor is the bounded working context of one space conversation: its title and goal, up to five bound
projects, eight knowledge relations, six provenance-backed boundaries and five open questions. Anchors are stored in
PostgreSQL (`assistant_space_anchors`), at most eight cards per space, with a partial unique index enforcing one active
card. `PUT` uses `base_revision` for compare-and-swap (`0` creates), activation atomically deactivates the previous card,
and a stale revision is a conflict. The management routes are `GET`, `PUT` and `DELETE` under
`/api/v1/assistant/tracks/{slug}/anchors`; they require the user's full credential, return 404 for unknown or archived
spaces, and are deliberately absent from extension space scopes.

Only a resolved, non-archived space conversation with an effective context mode other than `none` receives the
independent `<discussion-anchor>` section, after its short space context. Main conversations, unresolved or ambiguous
spaces, other spaces and unknown tracks receive nothing. The read renderer has its own 2048-byte cap, escapes every
dynamic field with `prompts.ContextBody` and neutralizes every remaining `<`, and degrades in a fixed order: relation
display names and evidence, then relations, then the oldest open questions. Boundaries are never shortened; if they
and the other required fields cannot fit, the whole card is omitted and one actionable repair notice is emitted. A
malformed or oversized stored row is never copied into context.

When a project-bound space has no active card, the assistant derives an ephemeral card instead of storing one. Its goal
and pinned fact come from the first bound project, its projects are the first five bindings, and its relations are the
visible edges whose endpoints are bound projects or their key people, ordered by `owns`, `decides_for`,
`depends_on`, `consumes_from` and then deterministic references. Project-memory decisions are included only for
`owner` and `accepted` verification (never `agent_reported`), and only when the record's todo belongs to the current
space or is unscoped while no deny-main-read condition applies. A project shared with another deny-main-read space
contributes neither pinned facts nor decisions to a non-sensitive space; missing registry information fails closed.
Derived `open` questions are always empty. An active card wins, except that an empty relation list may be supplemented
with the same visible derived relations.

## App API

Since 2026-11-04 the hub forwards these APIs unchanged to the manager (`assistantwire.Routes`, `assistant/knowledge/kb_routes.go`), preserving paths and fields; disconnected managers return `503 assistant_offline`,
and a disabled knowledge base (`kb.enabled: false`) returns 503 as before.

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/kb/{kind}?tag=` | Sorted list (`items`) and common tags (`tags`); a project row also has `parent` (the parent it shows under; absent at the top level) and `milestones`; kind is projects / chats / people / docs / meetings / events / recordings / topics (topics: the most points first, `extra` is the count; docs, meetings and events: `extra` is the link and `source` the connector that supplied it, #8872; meetings leave out the other join entries of a meeting a recording carries or its connector names, #28748, [meeting-minutes.md](./meeting-minutes.md)) |
| `GET /api/v1/kb/{kind}/{id}` | `detail` (meta, summary, project timeline, last 7 days' chat messages, a topic's `points`, the links the user removed as `removed`); projects also include `agents` and `tree` (`parent`, `ancestors`, `children`: `{id, name, status, one_line, updated, children, milestones}`, `milestones`, `parent_locked`, `depth`; "Project parents and milestones"); a chat also `inbox`, its Inbox items ("A chat's Inbox items" below) |
| `PUT /api/v1/kb/{kind}/{id}` | Edit (fields as in `kb_update`); create a project if absent. A project's `parent` / `milestone` / `milestones` change answers `undo` and `tree` too |
| `PUT /api/v1/kb/topics/{id}/organizing` | The user's `confirm`, `reject` or `undo` of an organizing batch that names the topic (`{"action", "batch"}`, "Organizing topics"); answers the outcomes; 404 for a batch that does not name it |
| `GET /api/v1/kb-organizing` | Every organizing batch kept, newest first (`batches`), those no topic names any more included |
| `GET /api/v1/kb/organizing/settings` | The organizing switch and its limits (`enabled`, `limits`), the defaults filled in; off when none was saved ("Daily tidying of topics (Labs)"); the user's own: 403 for an extension or a read-only device |
| `PUT /api/v1/kb/organizing/settings` | The whole document, validated (`enabled` is required, an unknown field and a limit out of range are 400); `expected_enabled` is compare-and-swap (409); the user's own: 403 for an extension or a read-only device |
| `DELETE /api/v1/kb/projects/{id}` | Soft-delete a project ("Deleting a project" above); returns its trash entry (`id`, `kind`, `slug`, `name`, `deleted_at`, `unlinked`); 404 for unknown or merged projects |
| `DELETE /api/v1/kb/recordings/{id}` | Delete a stored recording (files, index row, project links; a tombstone stays for `recording_audio_days`); `{"deleted": bool}`, `false` when there was none; 400 for an id that is no UUID. The knowledge base's own route: it answers with or without the recording module ("Recordings without the recording module" above) |
| `GET /api/v1/kb-trash` | Deleted projects, newest first (`items`: trash entries) |
| `POST /api/v1/kb-trash/{id}/restore` | Put a deleted project and its links back; returns the entry; 404 if there is no such entry, 409 if a project with its slug exists again |
| `GET /api/v1/kb-search?q=&messages=0` | Full-text search by line for older apps. The assistant ranks its own tool results. |
| `GET /api/v1/kb-search?q=&results=1` | App search: grouped and sorted by entry (`results`: `entry`, `count`, first 3 `hits` lines, `in_name`), see "Search" below |
| `GET /api/v1/kb-search?q=&kind=` | Either search within one kind (`projects` … `topics`, as `kb_search`'s `kind`; with `results=1`, the ranked entries of that kind); another kind is a 400. The voice `search_knowledge` passes it, `recordings` for past meetings (#3862 phase 6) |
| `GET /api/v1/kb/{kind}/{id}?q=` | Open from search: adds `matches` (every hit in this entry; messages include `day` and two neighboring messages each in `before` / `after`), up to 40 |
| `GET /api/v1/kb/moments/{id}` | One archived Moments post (`post`, `markdown`: body + all comments), opened from a project's Related Moments |
| `GET /api/v1/kb/chats/{id}/context` | What the knowledge base knows about a chat (`chat_id`, `chat_name`, `kind`, `summary`, first three projects as `projects: [{name, summary}]`), same context the hub puts in prompts; read-only, used by plugin /agent (#1484) |
| `GET /api/v1/kb/chats/{id}/days/{day}` | All messages for a chat day (`messages[].n` is the file line number), and neighboring days with messages (`prev` / `next`) |
| `GET /api/v1/kb/stats` | The knowledge base at a glance, for the Overview (hub feature `kb_stats`, full credentials only, `assistant/knowledge/kb_stats.go`): see "Stats" below |

### Stats

`GET /api/v1/kb/stats` answers `{entries, disk, search_index}` (`assistantwire.KBStats`), worked out in the manager so
every client shows the same numbers:

- **`entries`**: how many entries each kind's list shows (`Engine.List`, as `GET /api/v1/kb/{kind}`: a person marked
  ignored, a document, meeting or event without a title and a merged project are in none), one field per kind, and
  `total`, their sum. A recording counts under `recordings` whether or not an imported meeting is its too.
- **`disk`**: the size of the files in the data directory in bytes (`kb.Store.DiskUse`: what the files hold, not the
  blocks they take; links are not followed). `bytes` leaves the search index out, since `.search/` is a cache worked
  out from the files that can be removed at any time, and `index_bytes` is the index's own, so the two add up to the
  directory. Notes directories outside it (`kb.extra_dirs`) and the history import's backups beside it
  (`kb-backups/`) are not counted. The walk stats every file, about a second at a few hundred thousand files, so the
  manager keeps a measure for 10 minutes (`kbStatsDiskEvery`) and says when it took it (`measured_at`); requests
  during a walk wait for its answer.
- **`search_index`**: `ready` once the index's first build finished (`kb.Store.SearchIndexReady`), and `updated_at`
  when it last took in a change: the time its manifest was written, which an update does whenever it read, dropped
  or merged anything (`kb.Store.SearchIndexUpdated`; "Search index" below). Absent while there is no index; an index
  that is up to date with files that have not changed keeps the time of its last change.

## Command line: `personad kb put-doc`

Local scripts and scheduled automation on a computer write a controlled document as the owner with the official,
credential-free CLI (the same channel family as `personad notify` / `personad ask`, [../integrations/script-cli.md](../integrations/script-cli.md)):

```bash
personad kb put-doc \
  --id monthly-summary-2026-11 \
  --title "Monthly Summary 2026-11" \
  --body-file ./monthly-summary.md \
  --category finance \
  --tags finance,monthly,auto-sync \
  --projects my-project \
  --at 2026-11-30T12:00:00Z \
  --json
```

`--body` takes the text directly; `--body-file <path>` reads a file and `--body-file -` reads the body from stdin.
`--input-json <file|->` feeds a full `kbwire.DocWrite` object with the same fields as
`PUT /api/v1/kb/docs/{id}/content` (`id`, `title`, `summary`, `body`, `category`, `tags`, `sensitive`, `at`,
`projects`, `expected_revision`); explicit flags override the feed, and the feed is decoded strictly (unknown fields
are rejected). Repeatable `--tags` / `--projects` accept comma-separated lists (and repeated flags). `--json` prints
the `DocWriteResult` (`id`, `revision`, `created` / `unchanged`, `sensitive`, `category`, `modified_at`) as one JSON
line on success and a JSON error on failure; without `--json` the command prints one human line such as
`personad kb put-doc: monthly-summary-2026-11 revision 1 (created) [sensitive]`. Exit codes: `0` written or unchanged,
`1` the write was rejected (`permission_denied` for another writer, `conflict` for a stale `--expected-revision`, …),
`2` a bad command line / payload or a manager `invalid_params`, `3` the local node, hub link or knowledge base is
unavailable (including an older node answering `unknown kind`), `130` interrupted.

The command never reads `hub.json` or any token. It sends one request line to the local node's socket (`node.sock`,
`0600` in the user's data directory); the resident node forwards `kb.cli_put_doc` on its authenticated Persona Link
to the machine's manager, where the knowledge module calls `Engine.PutUserDoc` — the owner writer (`writer="user"`)
behind the full-role HTTP route. A machine that runs the hub itself uses the same socket and entry; there is no
separate hub-only path. The manager applies the unchanged `kb.put_doc` contract (#19192):

- `id` is the same traversal-safe ASCII slug as the HTTP path id (letters, digits, `.`, `_`, `-`, alphanumeric first
  and last, no `..`, at most 120 bytes); title ≤ 200 runes, summary ≤ 1000 runes, body ≤ 512 KiB, category ≤ 40
  bytes as a lowercase slug, at most 32 tags of ≤ 64 runes and 20 projects.
- A SHA-256 digest of the normalized payload makes an identical retry return `unchanged: true` with the same revision
  and no disk rewrite; a changed payload increments `revision` (the first write is revision 1).
- `projects` must name existing projects (a slug, or a name/alias the engine resolves); an unknown project is rejected
  as `invalid_params` (`no project "<name>"`).
- `category` of `health`, `finance`, `relationships`, `emotion` or `legal_id` always marks the document sensitive even
  without `--sensitive`; extension readers then see it only when their trust is owner or their category grants cover
  it ("Extensions organizing the knowledge base" below and [health.md](health.md) "Information categories").
- A document already owned by another writer (a connector or an extension) is refused with
  `permission_denied` (`kb.ErrNotDocWriter`); `--expected-revision` adds optimistic concurrency (`conflict` on
  mismatch). The stored document is locked and tagged, so background LLM tagging neither overwrites its tags nor
  sends its summary to a model.

This channel is for the owner's own periodic summaries (for example aggregated finance or health reports): the
calling script stays token-free and the write is attributed to the user rather than to an extension. Extension-owned
periodic writes still use the extension RPC envelope `kb.extension_put_doc`
([../extensions/extensions.md](../extensions/extensions.md) "Knowledge base RPC").

## A chat's Inbox items

A chat's page leads to the Inbox items that came from it, and an item leads back to the chat's page (#15356,
`assistant/knowledge/kb_inbox.go`, with the Inbox's side in `assistant/inbox_kb_chat.go`). Neither side keeps a message id, so a message is matched on its time, sender and text.

- **Which items**: an item is a chat's when its connector and thread are the chat's `connector` (in an older file, its
  `source`) and `source_id`, whatever the connector, or when the chat is the one the AI twin reads for it (`kbChatOf` in
  `assistant/inbox_agent.go`: a Feishu chat, a mail correspondent, a subscription's thread). The chat's `connector` is the
  connector that wrote it whatever name it is filed under, its id or one of its manifest's archive sources, so a chat
  filed under an archive source counts too. Nothing else relates an Inbox thread to an archive chat of another id. A row
  merged into another counts for the one it was merged into, which is the row the Inbox lists: that one is listed on the
  chat of each row it stands for, and on each it holds the messages the row of that chat received (a merged row keeps its
  own chain and its source keeps collecting into it). An item the source visibility boundary quarantined
  (`visibility_excluded`, [inbox.md](inbox.md) ("One item = one row")) is listed too, as the Inbox lists it: that boundary
  keeps a chat's content from collection and the AI, not from the owner, and this page asks no model.
- **`GET /api/v1/kb/chats/{id}`** adds `inbox`: the chat's items as the Inbox list has them (with `sources=all`: the open ones
  and the done ones the list still carries), the open ones first, each group newest first, at most 50. Each has `id`,
  `title`, `tier`, `status` (an open item's section), `summary`, `preview`, `updated_at`, `done_at` and `messages`: the rows
  of the page's `recent` that it holds, each as `{day, line}`, the row's lines exactly as `recent` has them, so a client
  finds the row by reading `line` as it reads `recent`. A row is an item's when its sender and text are a message the
  item's chain received (a message the chain cut, ending in "…", by its start; spacing aside) and its minute, in the
  chat's zone, is that message's own time or, for a message the chain keeps without one, within its batch: from the
  received entry before it (the item's start for the first) to its own entry. A row goes to the newest item that holds it.
  A chat with no items has no `inbox`.
- **`GET /api/v1/inbox/{id}`** adds `kb_chat: {id, path}` when the knowledge base has the item's chat: the one its
  connector archives the thread under (`<connector>-<thread>`, else a chat ending in `-<thread>` that it wrote under an
  archive source) or the one the AI twin reads; `path` is its page
  (`deeplink.KnowledgeEntry`). Not in the Inbox list: the apps read it when an item is opened.
- **Who gets them**: only the user's own apps (a full-access device). An extension's token reads the knowledge base and
  the Inbox by its own scopes (`kb.read`, `inbox.read`), so neither route tells it about the other; the watch reads
  neither.
- **The web**: a chat's page shows **In Inbox** with the open items (title, summary, tier pill, time), the done ones folded
  under **N done**, each opening its item, and a row of its last 7 days that an item holds opens that item
  (`web/src/views/knowledge/KBInbox.tsx`); an item's page has **Knowledge page** (`web/src/views/inbox/InboxKBChat.tsx`).
  Both write their links with the route table's builder (`web/src/lib/deep-links.ts`).
- **The iPhone** (`apple/Persona/Views/Knowledge/KBChatInbox.swift`, `apple/Persona/Views/Inbox/InboxKBChat.swift`): the
  same **In Inbox** section on a chat's page, the done ones folded under **N done**, and in **Messages from the Last 7
  Days** a row an item holds opens that item, drawn as a link with an Inbox mark at its end; the text is drawn as before when no item
  holds a row. An item opens in the Inbox as a link to it does (`/inbox/<id>`, [deep-links.md](../protocol/deep-links.md)),
  naming the Inbox list's own stamp of it; a chat's page in a sheet closes first, and while the hub's navigation hides
  the Inbox page the section and the row marks are left out. An item's **More** menu has **Knowledge Page** when its read
  names a chat, for an item of the current assistant, opening that chat's page over the item as a link to it does.
  Details in [ios.md](../apple/ios.md) ("A chat's Inbox items").

## Alias lexicon and read-time domains

The primary knowledge-base directory may contain a hidden `.lexicon.json` file. It is not an entity and never enters search results, listings or the document index. A read-only shared archive does not load its own copy; the assistant supplies the primary directory explicitly. The file has this shape:

```json
{
  "version": 1,
  "equivalents": [["alpha", "alpha alias", "ALP"]],
  "domains": [{"id": "platform", "names": ["Platform"], "terms": ["gateway"]}]
}
```

The loader keeps at most 2,000 equivalence groups, 12 entries per group and 64 domains. Missing or invalid JSON leaves the built-in vocabulary in place and logs one warning for that state. File statistics are checked at most once every five seconds, and an unchanged file is not parsed again.

Without a readable `.lexicon.json`, direct name, slug and alias lookup still works; equivalence expansion is unavailable rather than reported as a search error. A file over 1 MiB or a non-regular path is ignored with a warning.

`kb.alias_expand` in `manager.json` defaults to `false`. When enabled, a query word in an equivalence group may match up to three alternatives in the same scan. Each original query word remains an AND group whose alternatives are ORed; the existing field weighting, recency decay, entity quotas, shared limit and coverage counters apply. `alias_expanded` appears in the `kb_search` JSON header only when alternatives were added. With the switch off, query and output behavior are unchanged.

`kb_list kind=topics group=domain` groups the current ranked topic page at read time. A top-level ancestor's domain match comes first; otherwise the topic name, aliases and note are scored against domain terms, and the remaining topics form the uncategorized group. With no configured domains, topics instead group by their top-level ancestor. The default `kb_list` output and the stored parent tree are unchanged. When `kb_get` cannot resolve an entity, the joint project/topic/person name index can suggest `kind/id` candidates, including alias-equivalent matches.

Project rewrite prompts name the owner in the third person and can return an optional `my_role` sentence. A non-locked, non-empty generated role is saved on refresh. Compression only fills an empty role when the chat contains owner-authored speech; it never replaces an existing role. Project-input memory lines identify user-written and agent-reported records, and injected project memory states that a residual first-person pronoun in a legacy summary refers to the owner.

## Search

Reworked after feedback on 2026-10-31: "I find results but can't locate them after opening; going back errors too" (`kb/find.go`):

- Results are entries, not lines: find every line containing all keywords (profiles, timelines, records and all chats, ~420k lines / 25 MB; first check the whole file for all keywords, with 8 concurrent readers, ~150 ms on real data),
  group by entry, name matches first, then importance, relevance, hit count and updated time. Previously the first 60 lines in directory traversal order were often filled by a few group profiles.
- Matching ignores case and Unicode normalization (`fold`: lowercase, then NFC), so a precomposed "café" finds the decomposed `cafe` + U+0301 that macOS text and file names often carry, and the other way round; `Find`, `Matches` and `Search` all compare folded text, while hits show the line as written. Already composed text passes norm's quick check uncopied: warm search is unchanged, cold ~+15% (one quick-check pass per file read).
- Search as you type (#2632): the Engine remembers data read by the previous search, then only `stat`s and rereads changes: directory listings (directory mtime),
  original and lowercase file content (mtime + size, up to 64 MB total; excess is read every time), and entries of each kind (mtime + size of all JSON files).
  Files and directories changed within 2 seconds are not cached, avoiding invisible same-timestamp rewrites with unchanged size. On synthetic ~33 MB archives (37k files), median warm search ~360 ms → 85 ms, cold ~350 ms → 270 ms (`go test -bench BenchmarkFind ./internal/kb`, median of 5); cache ~35 MB, results identical to uncached (`find_test.go`). 35 MB is a lower bound: the synthetic data has almost no uppercase, so original and lowercase are the same string stored once; files with uppercase (English names, Build, etc.) need both, roughly 2× text size. With uppercase on every line, the same archive reaches the 64 MB cap (36k of 37k files cached, others reread); warm search remains ~85 ms.
- Find keeps of each file only what a result can show: its first 3 distinct matching lines and a count up to 99 (`hitsPerResult`, `foundCap`); a file whose text folds to itself has its lines matched as written instead of folded one by one. Legacy line search (`Search`) takes the data dir's files from the same cached walk instead of walking the whole directory on every call, so all of `history/` is skipped (its `messages/` too) and a data dir that is a symlink is searched. Results are otherwise identical to the previous code (`find_hits_test.go`, `search_walk_test.go`; `BenchmarkFind/every`, `BenchmarkSearch`).
- The assistant's `kb_search` ranks strict same-line matches by field weight times exponential decay with a 30-day half-life.
  Titles and names weigh 4, summaries and minutes 2, and body text and messages 1. Chat days, recording start times
  and document modification dates take precedence over file timestamps. Future dates receive no boost.
  The tool includes archived messages by default. A kind filter excludes extra notes and Moments.
- Each entity can supply at most `max(3, floor(limit/8))` lines across files, even when that leaves spare slots.
  A mixed page reserves the highest-ranked hit for each matching kind among documents, recordings, chats and projects.
  If space is tight the best of those hits win. Remaining slots follow the original and derived quotas with backfill.
  The coverage counter saturates at `max(500, 10 * limit)`. Later matches can still improve the page.
  A query with no strict hits can try split terms, nearby lines and finally any term.
- Opening a chat from a search (`Matches`) checks each day for all the words through the same cache and reads only the days that have them, instead of reading and folding every day until it has 40 hits. In a 365-day chat of the synthetic archive, a rare word takes ~9 ms → 2 ms right after a Find; a new engine pays one more `stat` per day (~+10-20%, ~9 ms → 10 ms), and a common word that fills the limit within a few days stays ~0.5 ms (`BenchmarkMatches`; results identical to reading every file, `matches_test.go`).
- Since #1273 a persistent index says which files cannot hold the words ("Search index" below). `Find`, `kb_search` and `Matches` check the index against current file metadata before pruning. Ranked search can also skip a chat day whose best possible match cannot improve the result once coverage counting is complete. `Find` reads them entry by entry in rounds (16 files, then four times as many) and stops reading an entry that has its 99 lines and the three it shows, which no later file can change: a chat with the word on every day costs its newest days. The timings above are from before the index; on the same synthetic archive (37k files, a 32-CPU Linux machine) a warm Find went ~37 ms → 13–19 ms, a cold one ~196 ms → 76 ms, `kb_search` for a word no file has ~113 ms → 11 ms, and a cold `Matches` for a rare word ~6.2 ms → 1.1 ms; `Matches` for a common word pays ~0.06 ms for asking the index (`go test -bench 'BenchmarkFind|BenchmarkSearch|BenchmarkMatches' ./internal/kb`, which build the index first; `BenchmarkSearchIndex` times the first index, 1.1 s, and a run with nothing changed, 25 ms).
- Find only counts lines in the files opening an entry shows (`Matches`): profile, timeline and metadata (`summary.md`, `log.md`, `meta.json`; a recording's `transcript.md`), a chat's day files, a doc's JSON. Bookkeeping under an entry (`moments-judged.json`, `handles.json`, any other file) is not searched, so every result with hits shows them once opened (`TestFindAgreesWithMatches`). A limit of zero or less gives no results.
- Opening an entry shows **Search "term"** at the top: every hit in this entry, with one message before and after each message hit. Tapping opens that day (`KBDayView`), scrolls to and highlights the message, and allows paging to adjacent days.
- Going back no longer errors: the Knowledge page itself is pushed by `navigationDestination(isPresented:)`; using `NavigationLink(value:)` inside to push an entry
  inserts the new page beneath it (`docs/lessons/ios.md` ("Navigation")), making the tap appear ineffective and exposing the entry page's yellow warning only on Back. Knowledge links now all use view-based navigation.
  Returning reruns `.task(id: query)`; do not search again if the same term already has results, and cancellation is not an error.

## Search index (#1273)

A search used to open and read every file. That was fine at the ~420k lines search was written for, not at the millions a history import brings: on a
synthetic archive of that size (3,982,000 lines in 362,000 day files of 2,000 chats, every message a text of its own; `kb/search_scale_test.go`),
the first search of a new engine took ~2 s and ~1 GB of memory (4.3–4.6 s with `GOMAXPROCS=2`), and `kb_search` for a word no file has 7.6 s.
The 64 MB content cache cannot hold an archive of that size, so every search read most of it again.

**What it is.** `.search/` in the data directory holds, for each file it has read, the path, mtime and size the file had then and the file's
*keys* (below). It is asked one thing only: "can this file, as it is now, hold every word of the query?", and it may answer no only for a
file whose path, mtime and size are exactly the ones it read. `Find`, `Search`, `SearchKind` and `Matches` `stat` every file, pass over those the
index rules out, and read the others with the code that read them all before. The index never says what a result is, only which files need not
be opened, so results, their order and the limits are the scan's.

**An index that is missing, half built, behind or damaged costs time and nothing else.** A file added, changed or renamed since the index read it has
no entry with its path, mtime and size, and is read; a deleted one is not there to `stat`. A segment, key block or list that fails its checksum, a
manifest that was read and is not one (it does not decode, whatever the decoder minds: not JSON, a value of another type, a time that is not a
time; or it names a file under a name the index gives none of its files), a manifest that names a missing file, an index written with other
Unicode tables (the keys are taken from `fold`'s output, so the manifest records `unicode.Version` and `norm.Version`) or in another format: the
search goes on without the index (one log line), and the next update starts it again from the files. Only a manifest that cannot be read at all
(the disk, a permission) is tried again as it is. A failed check is held against the index it was made of and no other: by the time a search or
an update reports it, another index may be in use (built again, or read again from disk), and that one is asked instead. A segment file that is
not the one a search read its file table from ("A name is never used twice" below) is not read either: the search asks the index as it is on
disk now. `rm -r <data dir>/.search` is always safe, also while the manager runs, searches or updates the index
(`TestSearchesWhileTheIndexIsUpdatedAndRemoved`, which every `-race` run of the package includes).

Tests: `kb/search_index_query_test.go` compares `Find`, `Search`, `SearchKind` and `Matches` with the scan over generated archives (Chinese and
English mixed) and random queries, at several limits, with the index absent, half built, built, behind (files changed, added, renamed and deleted
since), up to date and damaged in each of its parts; `kb/search_index_test.go` covers the update itself, with a hook at the moments where
another process or search can act and no test could time it (after an update's look at the files, around its read of one, between a search's
failed check and its report), and flips every bit of the manifest. A search opens every entry's files
whatever the index says, and on some machines a file open costs most of a millisecond, so every run of the package does a light comparison: small
archives, the scan's answers worked out once for each state of an archive, each query at one limit and on one of the two engines by turns, and
the tests that flip every byte of a segment and of a log do it in memory. `PERSONA_KB_DIFF_DEPTH=2` does the whole grid (larger archives, every
query at every limit on both engines, in every state), each step above 2 adds as many random queries again, and `PERSONA_KB_DIFF_SEED` draws other
archives and queries.
For the review fixes of 2026-11-13 the whole grid ran at depth 2 with the default seed and with seed 7 (36 s each on the Linux machine of the
numbers below), at depth 4 with seed 20261113 (51 s) and at depth 2 on the benchmarks' 37,000-file archive (`PERSONA_KB_BENCH_ARCHIVE=1`, 87 s),
without a difference from the scan; the light comparison takes 3.5 s there.

**Keys.** A search finds a file when every word of the query is a *substring* of the file's folded text (`fold`: lowercase, then NFC; the words are
the query split at white space), and then looks for the lines. So the index answers "which files can hold this substring", never "which files
hold this word": `uild` finds `build`, `#127` finds `#1273`. A word index for Latin text, as the issue first proposed, would lose those. Instead
every character of the folded text that is not white space gives one key, made of itself and what follows:

- a wide character (U+2E80 and up: CJK, kana, Hangul, full-width forms, emoji), or a narrow one followed by a wide one: the pair of the two;
- a narrow character followed by a narrow one: the three (the third may be wide, or the end of the token);
- the last character before white space or the end of the file: the pair of it and "end".

Pairs for CJK because most words are two characters: with triples a two-character query, the usual one, could not be answered. Triples for
Latin text because nearly every file has every common pair of letters. A word of the query gives the keys inside it, and a file is read only if
it has them all; several words are several such conditions, anywhere in the file (the scan's whole-file check).

| Query | What the index does |
| --- | --- |
| One CJK character (`周`), one letter or digit, or two narrow characters (`ab`) | No key lies inside the word, but every key that *starts* with it is next to the others in the sorted keys: the files of any of them are candidates. Exact for one character; ~3 ms at 4M lines for a single letter, the slowest case |
| Mixed scripts (`v2版本`, `周报draft`) | The pair at each boundary links the two sides, so the word's keys run through it without a gap |
| Punctuation (`#1273`, `foo.go`, `a-b`) | A character like any other, as it is to the scan: no word boundaries, stemming or stop words |
| Case and normalization (`Café`, decomposed `é`) | Both the files' keys and the query's come from `fold`, the scan's own folding. Nothing else is folded: a full-width `Ａ` is not `a` to the scan, nor to the index |
| White space | `unicode.IsSpace`, where `strings.Fields` splits the query: no word holds any and no key spans it |

A file can have all the keys of a word without the word (the keys come from different places): it is read and the scan says no. The other way
round cannot happen: `TestGramsNeverRuleOutAFileThatHoldsTheWords` and its fuzz target check that a file holding the words is never ruled out.

**On disk** (`kb/search_index_segment.go`): immutable segments (`seg-<n>-<id>.idx`: the files' paths, mtimes and sizes, the sorted keys in blocks
of 64 with a checksum each, and for every key the list of its files as a bitmap, gaps or "all"), a log of the files read since the last segment
(`log-<n>-<id>.log`, appended to, a checksum per entry, a torn tail ignored) and `manifest.json`, replaced by rename, which names the files that
make up the index. A file's newest entry wins. Of a segment only the file table and one entry per key block stay in memory; the lists are read
per query. The directory is 0700 and the files 0600, like the rest of the data directory. A segment is synced before the manifest that names it
is written, and the manifest before it is renamed into place; the directory is not synced and the log never is. After a power loss the manifest
can therefore be the one before, or name a segment that is not there: both are found when it is read, and the index is built again.

**A name is never used twice.** A key's list is numbers into its own segment's file table, and a reader keeps that table in memory while it opens
the file again for every query. A list read through another segment's table rules out the wrong files with every checksum passing, which is the
one way this index could lose a result. So no file of the index ever gets a name another had: `<id>` is 64 bits drawn at random for each file
(`<n>` only orders them for someone reading the directory), whether the index goes on, is built again after a failed check, starts over because
`.search` was removed, or is put back from a copy. A counter alone would start again with the index, and a second `seg-000001.idx` of the same
size is what a read-only store once read through the first one's table. As a second guard a segment's footer carries a random id of its own, and
whoever holds a segment's table compares the footer on disk with the one it read every time it opens the file, for a query or a merge: when
they differ a search reads the index from disk again and asks that, and a merge stops. An update makes the same check of every segment before
it goes on from what it has in memory. This also holds inside the writing process: a search that began before a rebuild holds the snapshot from
before, finds its segment gone or not the one it read, and asks the index that is there now. The manifest's `format` is 2 since then; an index
in another format is built again.

**Why beside the files and not in Postgres.** Server state lives in Postgres, and the entries' own index is there (`kb_entities`), so this one
was measured there first: the same 4M-line archive (366,521 files, 286 MB of folded text, 97 million pairs of a key and a file) in a disposable
`postgres:18` container with its default settings.

| Where | First build | On disk | WAL the build writes | What it does not do |
| --- | --- | --- | --- | --- |
| `.search/` | 30 s | 155 MB | none | |
| Each file's folded text in a table, `pg_trgm` GIN | 310 s | 1.45 GB, 329 MB of it a second copy of the text | 1.1 GB | A word under three characters reads the whole table (`周报` 0.26 s, `周` 0.73 s); needs an extension the hub's database does not use today |
| The keys above as one `bigint[]` per file, GIN | 175 s | 1.14 GB | 1.3 GB | One character or two letters (a range of keys) cannot be asked; a word nearly every file has reads the whole table (2.7 s); an import's 36,000 changed files take 93 s and 3.2 GB of WAL |
| One row per key and file, B-tree (measured at 396,000 lines, times ten) | ~140 s | ~8 GB | ~9 GB | Every query can be asked, in under 20 ms at that size; the size rules it out |

None of them saves what a search still pays: people and Agents edit the files directly, so a search `stat`s every file whichever index it
asks, and asking this one takes milliseconds. In the database the index would also be a second thing to keep in step with the files (a data
directory restored without the database, or the other way round), and its writes would go through the WAL and the commits that "Disk writes"
in `docs/operations/docker.md` is about; here a run that found changes syncs one small manifest (at most once a minute while it follows the
files), a first build, an import's batch or a merge one segment and the manifest each time, and the log is not synced at all, since what a
crash loses is read again. SQLite was not measured: every release binary is built with
`CGO_ENABLED=0` for its platform, so it would be a new pure-Go database dependency, and its trigram tokenizer cannot answer a word under three
characters either. This was decided for #1273 on 2026-11-13 on these measurements (the index stays in files beside the knowledge base, a cache
of what the files say that can be removed at any time), and what would reopen it is the index having to hold something that cannot be worked out
from the files again: that would be state, which belongs in Postgres.

**Updates** (`Engine.UpdateSearchIndex`, the manager's **index** lane). A run `stat`s every file and reads those that are new or changed, once
their mtime is 10 seconds old (`indexSettle`; a file still being appended to is read by searches, as before) and if they are no larger than 4 MB
(`indexMaxFile`; larger files are always read). The look and the read are two moments, and in a first build the look at every file lies between
them. An entry says that the bytes which had this mtime and size have these keys, so a run keeps a file's keys only when that is what it saw: it
opens the file, asks the open file for its mtime and size, reads through the same handle and asks it again, and both answers have to be the ones
the look got. A file that is another one by then (replaced, even by text of the same size, and even if the first is back under its own mtime
later) or that changes while it is read is left out of that run and counted as waiting: searches read it, and the next run looks again. Asking
the path a second time would not do, since by then it can name the first file again while the bytes read were the other's. Nothing else in the
index pairs the `stat` of a file of the archive with bytes read at another moment: the log, a merge and a purge carry entries as they were
written and read no file of the archive. The index's own manifest is the one other file looked at and read at two moments, in the order that
is safe: its mtime and size are taken before it is read, so one replaced in between is read again at the next look, and no result depends on
it. A few changed files go to the log; more than 4,096 (a first build, an import) are written
as segments of at most 2 million keys, each published as it is finished, so a run that is cut short loses one batch and searches use what is
done. More than 8 segments are merged into one, streaming. The lane runs at most once a minute while it only follows the files (a run looks at
every file, and live messages kick a round every few seconds), and at once for a first build, an index that failed a check or a deletion (below).
A run that fails (a full disk, a directory the manager may not write) is not tried again at the next kick, since every try looks at all the files
and reads a batch first: the next run is no sooner than 15 seconds later, then twice as long after each failure in a row, up to 5 minutes
(`kbIndexRetry`, `kbIndexRetryMax`). Nothing starts it when the wait is over: it starts at the first round after that (a kick, or the loop's
tick every two minutes), which is what the log line says. The log has a failure once while the runs fail the same way, and a line when updating
works again; searches read the files meanwhile. Failures are told apart by the operation, the kind of index file (its name without the number,
id or temporary ending that is new at every try) and the system's error, so `permission denied` when the directory is made and
`permission denied` when the manifest is written are two failures, and the second is logged after the first was put right. A run told to stop
(the manager ends) returns within a moment while it looks at the files or merges, and after the batch in hand while it reads them. A read-only
knowledge base (`kb.read_only`) never writes the index: it uses the one the writing process keeps, and looks every 30 seconds whether the
manifest is still the one it read. That look does not depend on what the store holds: one that holds no index (none was there, or the one it
read failed a check) reads what is on disk at its next look, so a read-only process never stays without an index while a whole one is there.

**One writer, and what two would cost.** The process that holds the data directory's lock writes the index, one run at a time; a search in that
process that has to read the index from disk again (it was removed) does not touch what a run under way works with. The lock is let go when the
manager's service ends, without waiting for a run under way, so at a hand-over the old process's run can overlap the new one's until it notices
it was told to stop. Two writers cannot make a search wrong: every entry, in a segment or in the log, says only that the file with this path,
mtime and size has these keys, each under a checksum, and no list is read through another segment's table (above). What they can do is undo each
other's work: one's clean-up removes a segment the other is about to name, one manifest replaces the other's, or both append to the log at the
same place. Each of these is a manifest that names a missing file, a segment that is not the one read, or a log that ends at an entry failing its
checksum. Searches read the files meanwhile, and the next update reads the index again and, when it does not check out, builds it again. The
worst case is one more first build.

**The first build of an existing archive** runs in the index lane, in its own goroutine: the manager's start does not wait for it, and neither
does a search, which reads the files the index has not reached yet (what every search did before) and gets faster as segments are published. At
4M lines it takes ~30 s with four readers and ~43 s with `GOMAXPROCS=2` (one reader), and holds ~500 MB at most (numbers below); a search
meanwhile takes what it took before the index (up to ~2 s for Find and ~7 s for `kb_search` of an absent word there, 6–8 s with `GOMAXPROCS=2`). The history import
waits for it (`needs_search_index`).

**Deletions.** An entry of a file that is gone is never used, but its keys would stay on disk until the next merge. So after text is deleted on
purpose (a source forgotten, with its topics; retention pruning days, Moments posts or recordings; a recording, one of its photos or a project
deleted) the next index run, within one round, writes the index again without it; entries of files that went another way are dropped within
10 minutes (`indexPurgeEvery`), and the older versions of files that changed within 24 hours (`indexMergeEvery`) or as soon as they are a quarter
of the index. Both are counted from the last merge, whose time is in the manifest; a time that is yet to come (the clock was set back, or the
manifest's time is not the one written) counts as long ago, not as a reason to wait for it. The index holds no text,
only keys of two or three characters next to paths, mtimes and sizes; it is in the data directory, so it has the same owner and modes and goes when the
directory goes, and the history import's backups leave it out.

**Limits.** A file's content is known by its mtime and size, as in the content cache, but the index outlives the process. A file whose text
changed while both stayed the same is searched by what it said before, and there are three ways to get there, none of them something Persona
does (nothing in it sets a file's mtime) and none of them the index's own doing (it keeps a file's keys only under the mtime and size the open
file had before and after it was read, "Updates" above):

- the file is rewritten to the same size and its mtime set back to what it was (`os.Chtimes`, `touch -d`), which is also the one thing an
  update's two looks at the open file cannot see when all of it happens within that file's read;
- a copy that keeps times puts other text of the same size under the mtime the index read (`cp -p`, `rsync -t`, `touch -r`): two versions of a
  file with the same mtime and size, one of them indexed and the other copied over it;
- the clock is set back by more than the 10 seconds an update waits for a file to settle, on a filesystem that keeps mtimes to the second, and the
  file is rewritten to the same size within the very second (by the clock as set back) that its mtime already said.

A new process does not heal any of them: it reads the same index. Removing `.search` does (the next run builds it again), and so does anything
that gives the file another mtime or size. Notes directories (`kb.extra_dirs`) are outside the data directory and read on every search, as before,
and so are a recording's `meta.json` and `transcript.md` (searched from the committed snapshot, not the disk). What a cold search still costs is
listing the directories and one `stat` per file.

**Numbers** (`PERSONA_KB_SCALE_LINES=4000000 PERSONA_KB_SCALE_TEXT=varied go test ./internal/kb -run '^TestSearchScale$' -v -timeout 0`; a 32-CPU Linux
machine shared with other work, files in the OS page cache; median of 5, of 3 for `kb_search`; cold is a new engine and a new store, the index
read from disk):

| 3,982,000 lines, 362,000 day files | Before | With the index |
| --- | --- | --- |
| Cold Find: rare word / word on every line / absent word | 1.85 s / 1.97 s / 2.33 s | 0.89 s / 1.09 s / 0.90 s |
| The same with `GOMAXPROCS=2` | 4.62 s / 4.53 s / 4.26 s | 1.27 s / 1.63 s / 1.18 s |
| Warm Find (the same engine again) | 0.94 s / 1.02 s / 1.22 s | 0.20 s / 0.28 s / 0.15 s |
| The same with `GOMAXPROCS=2` | 3.10 s / 3.27 s / 2.96 s | 0.55 s / 0.61 s / 0.52 s |
| Cold `kb_search`: rare word / absent word | 0.78 s / 7.63 s | 0.76 s / 0.93 s |
| The same with `GOMAXPROCS=2` | 0.75 s / 6.92 s | 0.78 s / 1.21 s |
| Peak memory of the process: Find / `kb_search` | 974 MB / 481 MB (1,123 MB / 528 MB with `GOMAXPROCS=2`) | 499 MB / 356 MB (493 MB / 364 MB) |
| First index: time, size on disk, peak memory | | 30 s, 155 MB, 493 MB (42 s and 505 MB with `GOMAXPROCS=2`) |
| An index run with nothing changed | | 0.5–0.8 s (0.95 s with `GOMAXPROCS=2`) |

At 396,000 lines (36,000 day files): cold Find 0.25 s → 0.15 s for a rare or absent word and unchanged, 0.27 s, for a word on every line (a chat
has 18 days there, fewer than the first round reads); `kb_search` for an absent word 0.74 s → 0.10 s; the first index takes 2 s and 27 MB. With
the one repeated line the benchmarks used before, the 4M index is 22 MB and builds in 14 s: measure an index on text that varies.

## Pages (checked with real data 2026-10-31)

- All six type pills fit in one row (drop icons first, then wrap if needed), not a horizontal scroll view (the navigation bar mistakes it for the page's scroll view, also pushing events offscreen).
- The list's tag menu only offers common tags for that kind (`kb.KindTags`); previously it used chat and project tags, which filtered out everything in people / documents.
- Nearly two thousand people, mostly untagged group members: organized ones first, the rest under **Not organized yet**, expanded on demand. Chats likewise.
- Names allow two lines (documents and meetings differ in the second half of their titles).
- Document / meeting / event details show time and **Open document** (in-app), with source chat among associations; project associations include documents, meetings and events (up to 30 each, newest first).
- If a profile is empty after removing content already in the page header, do not show an empty card.

### Equivalent Lark archive representations

Gateway alignment also recognizes Markdown links versus `label (URL)` (including self-labeled and empty-label links),
escaped text entities, bold rich-text titles, card prefixes, emoji codes, `@all` versus `@所有人`, named file
wrappers, standalone card/sticker placeholders, and Chinese/English inline or explicit media placeholders backed by
media references. This additional path requires exact receipt timestamps on both sides (within the existing
two-second bucket window) — or, on chats already paired in `.crosswalk.json` whose legacy gateway archive lacks
`.receipts.json`, the sync message's exact timestamp inside the gateway line's minute widened by one two-second bucket
on each side — equal attachment counts, a non-empty equivalent body (or matching explicit media-kind
placeholders on both sides) and exactly one matching gateway line. Unpaired same-name chats also require exact receipt
timestamps on both sides, the same known sender and exactly one matching chat before a crosswalk is written; chats
already paired in `.crosswalk.json` allow an unknown sender (`?`) to match a non-owner gateway line (requiring a
non-empty body when the gateway line has only minute precision) so bot/app and pre-backfill external-member lines
still deduplicate. URL destinations and case, file names and code stay literal. Unpaired minute-only, attachment-only,
changed-content and ambiguous matches are retained. Repair version 3 rechecks archived sync lines even when earlier
repair versions completed, preserving all receipt IDs and connector ownership. Regression cases live in
`server/internal/kb/align_gateway_test.go`.

A loose tier (`server/internal/kb/align_loose.go`) then catches four kinds of difference the format tier refuses, inside
the same frame (same chat, same known sender or the paired-chat unknown-sender rule, exact receipt times in neighbouring
two-second buckets — or minute-level window fallback on already-paired gateway chats without `.receipts.json` — and
exactly one candidate line): a media/sticker/card placeholder on one side only (English case-insensitive and Chinese
placeholders in `[...]` or `【...】`, or one-sided standard Lark inline emoticons), whatever the attachment counts;
a leading @mention written otherwise, spaced otherwise or left out (at most 40 characters, followed by the same text of
at least four characters); a card or rich post one side gives only as its title (the shorter text is the longer one's
first lines); and long texts at least 98 % alike (both at least 40 characters, at most one differing character per 50,
the same numbers and links, so template alerts that differ by a host index or build number stay apart). The fuller copy
stays: when the gateway's line holds less (a card title only), the sync message is written and the gateway line is
dropped, keeping its receipt ID so a replay never writes it again; a gateway line that cannot be told from an identical
line of its day is never dropped, and both copies stay. Repair version 5 re-runs the updated format and loose tiers
idempotently over archived lines (including legacy paired gateway chats without `.receipts.json`).
No model-based match is used. Regression cases live in `server/internal/kb/align_loose_test.go`.
