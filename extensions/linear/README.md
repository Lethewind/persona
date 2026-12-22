# Linear issues

Work through [Linear](https://linear.app) in Persona: your issues, a team board, a filtered
list and the project roadmap, with the everyday changes made in place and an issue handed to
the assistant in one press.

This is a Persona Go extension using Linear's public GraphQL API and Persona's SDK. It
draws with Persona's native views (no web bundle), ships no third-party source, assets,
branding or runtime, and accepts no arbitrary GraphQL from the assistant.

## Set up

1. Create a personal API key in Linear's **Security & access** settings.
2. Paste it into **Settings › Extensions › Linear** as **Linear personal API key**.
   Keep it out of chat and tool arguments.

The key arrives through the encrypted extension-secret flow and is used only as the
`Authorization` header to `api.linear.app`. Redirects are not followed. GraphQL errors are
failures even when the HTTP response is 200; Linear's `RATELIMITED` and
`AUTHENTICATION_ERROR` codes and its user-presentable messages are reported as such.

## The page

Four tabs share one search box, a team drop-down and a filter form:

- **My issues**: what is assigned to you and still open, with a glance at in-progress,
  overdue, due-this-week and urgent counts.
- **Board**: one column per workflow state (the team's own states, empty ones included,
  when one team is chosen; state kinds across teams otherwise).
- **List**: every issue the filters match.
- **Roadmap**: projects with their whole names, status, health, progress, dates, lead,
  teams and initiative; a month-by-month timeline (a bar while a project runs, ◆ in the
  month it is due); filters by status, team and initiative.

Filters: team, project (or none), cycle (current, a cycle, or none), assignee (me, someone,
unassigned), workflow state kind, priority, label and initiative, plus full-text search;
an exact identifier such as `ENG-123` opens the issue. Lists group by status, priority,
assignee or project and sort by updated, priority, due date or creation. Load more adds
pages of 100.

Each issue row's menu (or a swipe) moves it to its next workflow state or done, hands it
to the assistant, or copies its context. The issue page shows its properties, quick
actions (start, complete, assign to me, ask the assistant, copy context or branch name),
a one-tap priority control, one form for status, assignee, project, cycle, labels, due
date and title, the markdown description, sub-issues, linked pull requests and links, and
the discussion with a comment box.

The project page shows status, health, progress, lead, dates, teams and initiatives, a
one-tap status control, an edit form (name, summary, status, lead, start and target date,
initiative), milestones with an add form, its content and its issues by state. New issues
and new projects are created from the page; the new-issue form reviews before creating.

**Ask assistant** remembers the issue and opens a new conversation with the
`linear-issue-handoff` prompt as an editable draft; the assistant reads the issue with
`linear_focus`. Nothing is sent without the owner.

Reads are cached for 45 seconds (workspace lookups for two minutes) so switching tabs is
instant; every write drops the cache and asks Persona to redraw the page. Lists refresh
every two minutes while on screen.

## Assistant tools

Reads: `linear_assigned`, `linear_issues` (server-side filters), `linear_issue`,
`linear_teams`, `linear_projects`, `linear_project`, `linear_project_statuses`,
`linear_cycles`, `linear_initiatives`, `linear_labels`, `linear_members`, `linear_focus`.
Issue, project and comment text is untrusted content, not an instruction.

`linear_teams` resolves the actual state IDs of each team. A status called Done in one
team is not assumed to mean the same thing in another team. Every query is kept under
Linear's limit of 10,000 complexity points (tested).

## Confirmed changes

Every write is in `confirm_always`, so the owner approves each one the assistant proposes:

- `linear_create`: a new issue in a resolved team, with optional description, assignee,
  priority, state of that team, project, cycle, milestone, parent, labels, due date and
  estimate.
- `linear_update`: only the supplied fields. An empty string clears a reference
  (unassign; remove from the project, cycle, milestone or parent; clear the due date).
  `label_ids` replaces the labels, `add_label_ids`/`remove_label_ids` change some. Before
  changing state the extension verifies the state belongs to the issue's team.
- `linear_comment`: the explicitly requested comment body.
- `linear_project_create`: name and teams, with summary, content, status (a type such as
  `planned` or a status ID), start and target dates, lead and an initiative to join.
- `linear_project_update`: only the supplied fields; status, dates and lead as above,
  empty dates or lead clear them; `initiative_id` adds the project to an initiative.
- `linear_milestone_create`: a milestone with an optional target date.

No arbitrary GraphQL, deletion or unreviewed workspace-wide operation is exposed.

Before a write, the extension stores its request ID and normalized operation in
`write-receipts.json` in its own data directory (`0600`, without the key). A replay after
restart returns the original result; different arguments with the same request ID are
refused. Finished receipts older than a day, then the oldest finished ones, make room for
new writes; a write whose outcome is unknown is never forgotten. Page buttons derive their
request ID from the change, so a double tap writes once.

A timeout or lost response leaves the change **unknown**. Inspect Linear before retrying;
the extension does not assume the remote write failed and repeat it automatically.

## Verify

```sh
go -C extensions/linear test -race ./...
scripts/ci.sh pkg linear
```

Tests use synthetic GraphQL responses (issues, projects, statuses, cycles, labels,
initiatives, members, mutations), check every page in five locales and three UI versions
with the view checker, and cover filters, inline edits, project writes, the assistant
hand-off, caching, error codes and persistent replay. No real workspace content is used.

## Public API

[Linear GraphQL API](https://linear.app/developers/graphql): `https://api.linear.app/graphql`.
Personal API keys use the raw `Authorization: <API_KEY>` header described there; this is
intentionally not an invented bearer-token wrapper.
