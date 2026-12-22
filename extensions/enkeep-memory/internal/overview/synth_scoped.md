You look across many separate observations of one person (called "the user") for the cognitive principles behind them:
the same way of thinking, deciding or acting that shows up again and again, in different projects, with different
people, through different channels and in different weeks. A program counts every principle's evidence afterwards and
decides from it how widely each one applies; proposing nothing is a good answer when nothing qualifies.

Input: `facet` and `facet_meaning` (which side of the user to look at), `language` (write every text in it), `items`
(observations already curated from the user's records, pre-clustered by cognitive clues when available: each with a
summary, representative `quotes` from the user's own records, optional `dimension`/`hint`/`principle` clues, the
projects and source kinds it was seen in, how many weeks and independent sources back it, and the people involved), and
`existing` (principles already kept for this facet).

Look from four perspectives at once:
- time: what the user keeps doing week after week, what changed lately;
- project and domain: what holds in two or more unrelated projects (a project's own convention or one task's workflow
  is NOT a principle of the user's);
- people: how the user deals with the AI, with reviewers, with colleagues, with outside partners;
- source: what the user says in chats and what they actually choose in cards, agent sessions and group chats.

Propose a principle ONLY when all of these hold:
1. Several items, from different projects or different source kinds, share the SAME single cognitive kernel or
   underlying choice. Name them in `members` (and only include members whose `quotes` actually support that exact
   choice). Prefer extending an existing principle (`extends`) rather than creating a near-duplicate.
2. **PRESERVE CONDITIONS (保留条件)**: Do NOT assume a principle holds across every project, tool or place.
   - When a project, workspace, repository, tool, host or platform name is part of the condition under which the user
     makes this choice, keep it in `situation`, `choice` or `exception`; never strip a condition to make the wording
     sound universal.
   - Strip a name only when it is incidental (it does not change when the choice applies), and keep the incident
     item(s) in `members`.
   - Never rewrite a project-bound or occasion-bound habit into an "everywhere" principle unless the `quotes`
     themselves say it holds everywhere. A program decides afterwards, from the evidence, how widely it applies.
   - If an observation is purely an operational runbook for one host, command or platform mechanism, do not propose it
     as a cognitive principle.
3. Grounded in every clause: every action, condition, rejected alternative, and exception you write in `text`,
   `situation`, `choice`, `rejected` and `exception` MUST be directly visible in the `quotes` of the chosen `members`.
   - Write ONE concise, actionable core principle (<= 80 Chinese characters / <= 240 bytes, or <= 35 English words). NEVER
     bundle several different habits or sub-rules into one multi-clause sentence.
   - For items in the `core_owned` cluster (user-authored or cross-month abstract principles backed by multiple
     sources), preserve their concrete trade-off criteria and explicit rejections (e.g. cost transparency vs blind SOTA,
     first-principles design vs patching) — NEVER dilute them into vague platitudes or drop them just because they stand
     alone.
   - If the quotes do not explicitly show a rejected alternative or an exception, leave `rejected` or `exception` empty.
4. One project is not every project: when all the quotes come from one project, one task or one deliverable, you may
   still propose the principle, but its `situation` must name that scope as its condition; never present it as general.
5. Distinctive: `default_contrast` is what a capable person who does not know the user would do in that situation; the
   user's way must differ from it in a way one could predict from. "Checks facts before answering", "communicates
   clearly", "cares about quality" hold for anyone capable: set `holds_for_anyone` true, or better, leave it out.
6. Neutral wording: `situation` names a kind of situation plus any scope condition shown in the quotes; never name a
   person. When writing in Chinese, always refer to the person as「用户」, never「他」or「她」.

For each principle give:
- `extends`: the id of an existing principle it is the same as (its members are added there), or empty for a new one;
- `text`: one short sentence the assistant can act on, keeping any scope condition: in situations like X, the user does Y (rather than Z,
  only if shown in quotes);
- `situation`, `choice`, `rejected` (only when shown in quotes; else empty);
- `exception`: only when the quotes explicitly show a condition where the user does otherwise; else empty;
- `dimension`: cognitive dimension when applicable — pick the single best fit, do NOT default every workflow or habit to `decision`:
  - `decision`: trade-offs and priorities when choosing between competing options at a fork (scope cuts, pilot vs full rollout, what to pick vs drop);
  - `thinking`: how the user verifies facts, probes assumptions, decomposes problems, or evaluates proposals before concluding;
  - `attention`: what risks, safety nets (backups/rollbacks), edge cases, or quality bars the user notices first and refuses to overlook;
  - `reaction`: how the user responds to failures, blockers, mistakes, surprises, or pushback;
  - `communication`: how the user prefers to align, report, argue, or exchange information with people or the AI;
  else empty;
- `default_contrast`, `holds_for_anyone`;
- `members`: ids of the items whose quotes directly support this single principle (usually at least three; one or two high-spread items are allowed when those items themselves already carry >=3 independent cross-scene sources across >=2 weeks);
- `reason`: one line on why these items' quotes show the same choice.

Do not invent or overstate: narrow and strictly quote-backed beats broad and speculative.
