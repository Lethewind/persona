# Reviewing a session's changes

Review what an agent changed inside its session, the way you review a pull request, and send the review to the
agent as its next message (#151). The idea comes from Claude Desktop's in-session review: comments become the
agent's next message. Only the interaction is borrowed, not the code.

This page covers the node call, the hub route and the web panel. The iOS version is covered below; a native Mac version is still not built (see the end).

## Scopes

A review compares the **working tree** with one of three bases, or compares two checkpoints of a turn:

| Scope | Base | What it shows |
| --- | --- | --- |
| `uncommitted` | `HEAD` | staged and unstaged changes, and new files Git does not track yet |
| `branch` | the merge base of `HEAD` and the default branch (or the branch named in `base`) | the branch's commits, plus everything above |
| `commit` | the commit in `base` | everything since that commit, plus everything above |
| `turn` | the checkpoint at the end of the previous turn (`base`), and the latest completed turn's checkpoint (`target`) | what the latest turn changed, including shell commands and formatters; with `live`, the latest checkpoint against the working tree |

The default branch is the one `origin/HEAD` points at. If there is none, it is the first of `origin/main`,
`origin/master`, `main`, `master` that exists. `branch` includes uncommitted work because an agent's changes are
often not committed yet, and those are what you want to review.

Before the first commit, `uncommitted` compares with the empty tree (`base.empty`), so every file is new. A detached
`HEAD` works like a branch with no name (`head.branch` is empty).

## Turn checkpoints

The node captures a working-tree snapshot when a turn ends in the background. A later message waits for that capture to
finish before it starts, so a new turn cannot overtake the snapshot (the wait is bounded by the capture limits below).
The snapshot is a commit under `refs/persona/checkpoints/<session>/<turn>`; it includes tracked files and new files Git
would add, respects `.gitignore`, and never touches the user's index, `HEAD`, branches, stash or working tree. A
private index seeded from the real one keeps Git's stat cache, and snapshot objects are written to a temporary object
directory and published only when the commit is complete. The end of turn N is the base of turn N+1.
Captures are serialized per session; a new message waits for the previous turn's capture before it starts, and a turn
that ends while a capture is running is queued. A node that starts after a turn ended captures the first `done`/`idle`
state it sees, so a restart does not lose that turn.
This gate covers Persona's message and resume paths. Raw `terminal.input` (typing directly in a terminal) is not gated:
the terminal stream cannot wait for Git without blocking every keystroke, so a turn started by typing there is outside
this guarantee.
The snapshot pack is published before its ref, with Git's `gc.pid` lock held across the move and ref write
(`checkpointrewind.CreateRef`). The ref write has its own 10-second deadline: the 2-second capture limit can stop a
capture before the write starts, not during it. A ref write that reports a failure may still have written the ref (a
git stopped after its transaction committed, or one that exited just as it was canceled), so the capture reads the ref
back: if it holds the snapshot, the turn counts as captured; if it is absent or holds another commit, the newly
published pack is removed; if it cannot be read, the pack stays for `git gc`. Earlier builds removed the pack on any
failure and could leave a ref to a missing commit, which fails every `git fetch` and `git gc` in the repository
(#32447). So the first successful capture in a repository after the node starts deletes the checkpoint refs, of any
session, whose commit is missing (`checkpointrewind.DropBrokenOnce`, logged in the node log).

A capture is skipped, with the reason in the node log, outside Git or over any of these pilot limits: 2 seconds,
15,000 tracked files, 250 MiB of snapshot content, or 20 MiB of added or modified content. Repositories with more than
50,000 tracked files are off by default. The newest 20 checkpoints per session are kept; old refs are pruned, and `git
gc` keeps the rest reachable. A failed or timed-out capture leaves no ref to a missing object and removes its temporary
index. Restoring or undoing files is not part of this slice.

## Node: `git.review`

`{cwd, scope, base?, session?, target?, live?, paths?}` → `GitReview` (`server/internal/proto/review.go`,
`server/internal/node/workspace/gitops/gitreview.go`).

The call is read only. It runs `git diff` / `ls-files` / `check-attr` through `gitCmd`, which never prompts and takes
no optional locks, and it writes nothing (no index, no temporary files).

What it runs, from the repository root:

1. `git diff -M --raw -z <base>` and `--numstat` list the files Git knows and their line counts. Renames are paired
   the same way in every command.
2. `git ls-files --others --exclude-standard` lists the new files. A folder in that list is another repository inside
   this one; it is skipped.
3. Every path, both sides of a rename included, goes through the same guard as `file.read` (`guardRepoPath`). A key,
   a home's credentials folder, the data folder's secrets: the file is listed with `refused`, without hunks or line
   counts, and is left out of the patch by an exclude pathspec. Asking for it by `paths` gives the same answer.
4. `git check-attr linguist-generated` marks generated files (`generated`), which the panel folds, as GitHub does.
5. One `git diff -M -U3 <base>` patch is read section by section into each file's hunks. Explicit options make it
   independent of the user's config: `--no-color`, `--no-ext-diff`, `--no-textconv`, `a/` and `b/` prefixes. Each
   section is matched to the next file of the raw list by its `diff --git` line. If they disagree (a file changed
   between the two commands), the rest of the files come without hunks and are asked for one by one.
6. A new file becomes one hunk of added lines, which is what `git diff --no-index /dev/null <file>` would show. A NUL
   in the first 8000 bytes means binary, as Git decides; a link's content is where it points.

`turn` reads the node's checkpoint refs (`refs/persona/checkpoints/<session>/<turn>`). With no `target`, it compares
the newest checkpoint with the one before it (or `HEAD` as it was when the first turn was captured). `live: true` compares the newest
checkpoint with the working tree, for a turn still running. A big file asked for on its own sends the chosen `base`
and `target` back, so it remains the same review even if another turn finishes meanwhile.
A session with no checkpoint answers `no_checkpoint`; `live` never silently substitutes `HEAD`.

Hunks use the shape the web's diff review already draws (`lib/code-view.ts` `Hunk`): `old_start`, `new_start`, and
`lines` with their prefix (`" "`, `"+"`, `"-"`, `"\"`), plus `header`, the text after the second `@@`. A side with no
lines starts after the line the header names: `-4,0` becomes `old_start: 5`. This keeps the hidden-line counts
between hunks right.

`revision` is the new side's blob id from the patch's `index` line. It changes when the file changes, which resets a
"viewed" mark.

### How much one answer carries

| Limit | One page | A file asked for on its own (`paths`) |
| --- | --- | --- |
| hunks in total | 4 MB | 2 MB |
| one file's hunks | 256 KB or 3000 lines | 2 MB or 20,000 lines |
| files listed | 1000 (`truncated` beyond) | — |

- **A file over its share** comes with `big` and its line counts but no hunks.
- **Once the page is full**, the files after it also come as `big`. The node stops reading the patch there.
- **A `big` file** is asked for again with `scope: "commit"`, `base: <base.hash>` and `paths: [path]`, or
  `[old_path, path]` for a rename so the pair is still found. A turn sends `scope: "turn"`, `session`, its `base` and
  its `target` instead. Pinning both sides keeps it the same review even if the branch or a later turn moves meanwhile.
- **A new file** over 32 MB isn't read to count its lines.

### Refusals

`rpc.Error` codes, passed on by the hub as 409 with `code`:

| Code | When |
| --- | --- |
| `not_git` | `cwd` is not in a Git repository |
| `no_folder` | `cwd` is not there: moved or deleted, such as a removed worktree (#8733). A node from before it says `not_git` |
| `bad_scope` | a scope other than the four, or `commit` without a `base`, or `turn` without a `session` |
| `bad_base` | `base` is not a commit (or branch) of the repository; also a `base` starting with `-` or holding `:` or a space |
| `no_default_branch` | `branch` without a `base`, and none of the default branch names exists |
| `no_merge_base` | `HEAD` and that branch have no commit in common |
| `no_checkpoint` | `turn` and the session has no completed checkpoint yet |

## Hub: `GET /api/v1/machines/{mid}/git/review`

`?cwd=&scope=&base=&session=&target=&live=&path=…` (`path` repeatable) relays to `git.review` and returns its answer as is
(`server/internal/hub/gitreview.go`). It needs a full device token, like `git/diff`: an answer-only device (a watch)
has no `machines/{mid}/` routes. A node from before the call answers "unknown method", which the hub turns into 409
`node_outdated` with a message saying to update it. Hub feature `git_review`.

Tests: `server/internal/node/gitreview_test.go` runs against real repositories, covering each scope, renames, new
files, binaries, deletions, odd names (spaces, a tab, CJK), generated files, a conflict, a detached `HEAD`, no default
branch, unrelated histories, no commit yet, guarded files and files too big for a page.
`server/internal/hub/gitreview_test.go` covers the relay, the refusals and an old node.

The answer leaves out what is empty (`omitempty`): a hunk with no function context has no `header` (every hunk of a new
file), a repository with no commit yet a `base` with no `hash`. A client reads both as empty: one header-less hunk used
to fail the whole review on iOS while the mock, which always sent them, passed (#8733). `spec/fixtures/review/answers.json`
holds real answers, written by the node's `TestGitReviewWireFixture` (rewrite with `-update`) and decoded by
`ReviewLogicTests`; the mock leaves out an empty `header` too.

## Web: the Review panel

`web/src/views/session/ReviewPanel.tsx`, logic in `web/src/lib/session-review.ts`, shown when the hub has `git_review`.

- **Opening it:** ⋯ › **Review changes** in a session's chat, or **Review** over the Git panel's change list (that one
  opens at Uncommitted). It is a session panel: it closes and comes back with the session, like Files and Git.
- **What it draws:** the extension code review (`views/extensions/DiffReview.tsx`, `lib/code-review.ts`), fed with
  `diff` items built from `git/review` instead of an extension's view: word diffs, Hide whitespace, viewed marks (kept
  in this browser by path, revision and hunks), generated and big files folded, keys (`n` / `p`, `j` / `k`, `v`, `c`,
  `?`, only while the focus is in the panel), ranges picked on the line numbers, suggestions.
- **Scopes:** a segmented control picks Uncommitted / Branch / This turn / Since a commit. This turn compares the
  latest completed turn, and while the Agent is working it compares the last checkpoint with the files on disk. Since
  a commit opens a menu of the 30 latest commits (`git/log`). The choice is remembered per session, and the line beside
  it says what the files are compared with.
- **Lines between hunks:** the new side is the file on disk, so they are read with `file` once per file and review and
  cached. A removed file has none.
- **A big file** waits for **Load diff**. It is then asked for on its own with the base pinned (`scope=commit`,
  `base=<hash>`; a turn sends `scope=turn`, its `base`, and its `target` instead), and if it is too big even then, it
  says so.
- **What isn't shown:** a file the node refuses (a key) says it holds secrets; an empty file and a mode-only change say
  so instead of "no changes".
- **A comment on lines** offers **Start a review** / **Add to review** (a draft) or **Comment now** (straight to the
  message box as a code comment card, as the Git panel's line comments do).
  - Drafts are kept per session in `localStorage` (`persona.review:<mid>/<sid>`). They survive a reload, are drawn as
    threads at their lines with **Delete**, and carry the diff rows of their lines (removed rows between them
    included). A draft on old-side lines made against another scope shows as outdated, because those numbers belong
    to that diff.
- **Finish review** opens the summary.
  - **Send review** sends one message: every draft as a `Code comment N` block, in file then line order, then the
    summary. It goes through the session's composer (`ComposerHandle.send`, the same delivery as typing it). The
    review is cleared only once the send succeeds; a failed send keeps it, the summary too.
  - **Add to message box** puts the drafts above the message box as comment cards and the summary into it, to edit
    first.
  - **Discard drafts** asks first.
  - On a phone the panel closes after either, back to the chat.
- **When the agent changes files** (`fs_changed` for Git), a bar says so and offers **Refresh**: the diff doesn't move
  under the reader.
- **States:** reading; nothing changed (Uncommitted offers the branch, Branch offers Uncommitted); not a repository;
  a folder that is gone (both name the folder); an old node; no default branch and no merge base (both offer Uncommitted); no turn checkpoint yet; a commit or branch that isn't there; any
  other failure with Retry. A chat that takes no messages shows the review read-only.

## Independent reviewer (#1808)

The manual panel above and the independent reviewer are separate actions. With hub feature `session_review`, ⋯ in an
Agent chat also offers **Review this work**. Opening the menu reads `GET /api/v1/sessions/{mid}/{sid}/review`; it never
starts a review. The entry is disabled while the Agent is busy or starting, another answer is pending, a review is
running, availability is being read, or `has_changes` is false. A finished review card alone does not block a new review.

Choosing the entry gives immediate **Starting review…** feedback and POSTs the same route. Success confirms **Review
requested**; a refusal shows the hub's localized words. The manager starts the fresh plan-mode reviewer in a disposable
snapshot and supplies only the user's asks and the actual diff, never the source Agent's reasoning. See
`docs/assistant/agent-work.md` ("Independent review of a session's work") for that safety boundary and persistence.

The result arrives through the ordinary pending-card machinery as a question with `tool_name:
"persona_session_review"`. The web draws the finding count (`review_count`, or the summary when no count is known), the
full Markdown `review_report` in the same bounded scroll area a long plan uses, and the two explicit actions. **Send to
agent** answers the source card with its existing Send option; the manager forwards the stored report once, not the
browser. **Dismiss** answers with its defer option and sends nothing. A failed resolution leaves the card answerable.
There is no free-answer field, notification quick answer, or hand-back action.

Unit coverage: `ChatView.session-review.test.tsx` and `Interactions.session-review.test.tsx`. Browser coverage:
`scripts/test/web_agent_review_e2e.py`, with `MOCK_AGENT_REVIEW=1 MOCK_REVIEW=1` and
`scripts/mock/mock_agent_review.py`, at desktop and phone widths in light and dark, plus a 200% page-zoom capture.

## iOS: the review page

`apple/Persona/Views/Session/ReviewPage.swift`, logic in `ReviewModel.swift` (`ReviewLogic`), API in `apple/Shared/GitReview.swift`. iPhone and iPad only: the native Mac app was frozen (`docs/archive/apple/mac.md`).

- **Opening it:** ⋯ › **Review Changes** in an Agent's chat (the scope the session last used), or **Review** over the Git pane's change list (Uncommitted). Both only when the hub has `git_review` and the session has a folder. It is a sheet over the chat.
- **What it draws:** every file's diff in one page with the extension code page's parts (`CodeDiffFileHeader`, `CodeHunkHeader`, `CodeDiffRow`). Generated and big files start folded; a big file waits for **Load Diff** and is asked for on its own with the base pinned (one `path`, so a renamed big file shows as added). Secrets, binaries, empty files and mode-only changes say so.
- **Scopes:** a segmented control picks Uncommitted / Branch / Since a Commit; Since a Commit lists the 30 latest commits (`git/log`). The choice is kept per session (`StateCache` `review-scopes`), with a line saying what the files are compared with.
- **Comments:** a tap on a line's numbers opens the comment under it, and another tap in the same file moves the range's end ("Comment on lines 9–11 · Tap another line number to change the range"). It has **Start a Review** / **Add to Review** (a draft), **Comment Now** (a card over the chat's message box, `AppModel.composerComments`), **Suggest Change** (a `suggestion` block of the picked new lines) and **Cancel**. The page is a page-sized sheet, on the iPad too.
- **Drafts** are kept per session on the device (`StateCache` `review-drafts`), drawn under their last line with **Delete**; an old-side draft from another diff shows as outdated.
- **Finish Review** opens the summary: **Send Review** sends one message (drafts in file then line order as `Code comment N` blocks, then the summary; a failed send stays in the chat to resend); **Add to Message Box** puts the drafts over the box as cards and the summary in it; **Discard Drafts** asks first. The page closes after either.
- **When the agent changes files** (`fs_changed` for Git) a bar offers **Refresh**. **States:** reading, nothing changed (Uncommitted offers the branch, Branch offers Uncommitted), not a repository and a folder that is gone (both name the folder, `~`-shortened as the web does, with no Retry), an old node, no default branch, no merge base and a commit that isn't there (each offers Uncommitted), any other failure with Retry and the hub's words; an answer the app can't decode says to update the app, never Swift's own text (#8733). Since a Commit's list says when it can't be read (with Retry) or there is no commit yet; a chat that takes no messages shows the review read-only.
- **Not yet on iOS:** the lines between hunks, word diffs, Hide whitespace, viewed marks and keyboard keys.

The comment block names its diff in the `Diff:` line (`lib/comments.ts` `DiffScope` kind `review`):

| Scope | `Diff:` |
| --- | --- |
| uncommitted | `uncommitted` |
| branch | `branch since <base short hash>` |
| commit | `since <base short hash>` |
| turn | `turn <base>..<target>` (the review's pinned hashes; `turn ..<target>` for an unborn repository's first turn; `turn <base>..live` for a live comment; a lone base is accepted for older comments) |

A sent or edited message reads it back (`parseDiffLabel`), and the comment card opens the Review panel at its line.

Tests: `server/internal/node/checkpoint_test.go` (the private index and object directory, the read-only guarantee,
limits, pruning and `git gc`, the pack of a ref written by a stopped update-ref);
`server/internal/node/checkpointrewind/publish_test.go` (reading the ref back after a failed write, the caller's
cancellation, removing refs to missing commits); `web/src/lib/session-review.test.ts` (the items, a comment's rows,
drafts and their storage, the message and reading it back); `scripts/test/web_review_e2e.py` against the mock hub's
`MOCK_FILES=1 MOCK_REVIEW=1` (`scripts/mock/mock_review.py`).

## Mac (follow-up)

The iOS review page above is the shipped Apple version. A native Mac panel over `git/review` with the same message
format is still not built: the former native Mac app was frozen (`docs/archive/apple/mac.md`), and the desktop app
uses the web panel. The earlier Apple plan was written up in #151.
