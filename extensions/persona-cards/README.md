# Persona (人设)

Drafts tone cards from the owner's own history, previews them, and asks the owner to confirm every save on the phone.
It is an ordinary market extension: nothing changes for anyone who does not install it, and after installing nothing
is read until the owner starts it in the chat.

The extension only writes cards. The hub's tone cards (`style.*`, nwverse/persona#28422) store the cards and their
bindings, decide which card speaks where, wrap the card in the core guardrail and put it in the prompt. A card changes
wording only (tone, length, form of address, phrasing, emoji), never facts, commitments, safety rules, confirmations or
what a tool does, and never who speaks.

## The three cards

| Card | `default_use` and default binding | Drafted from |
| --- | --- | --- |
| **对我** (To me): how Persona talks to the owner | `owner`: the owner audience (main chat, briefings, voice, push) | what the owner said to Persona: corrections, complaints, praise and explicit style instructions |
| **我的语气·熟人** (My voice · casual): how the owner writes to people they know well | `outward_casual`: the `familiar` setting (direct chats and small groups the owner writes in often) | lines the owner typed in chats the hub resolves as `familiar` |
| **我的语气·正式** (My voice · formal): how the owner writes in big groups and outside | `outward_formal`: the `large_group` and `public_professional` settings | lines the owner typed in chats the hub resolves as `large_group` or `public_professional`, and in chats whose setting cannot be resolved |

The first save of the three drafts is one `style.propose`: the hub binds each card by its `default_use` and binds
Agents to no card, so the owner confirms once. Inbox drafts, tone adapt and channel replies then pick the casual or
the formal card by the setting the hub derives for each chat. Briefs for Agents, Agent-to-Agent messages and
supervision never carry a card.

## How it works

Start in the chat: "学学我平时怎么说话", "learn how I talk", or "给你设个人设". The skill
([`skills/persona/SKILL.md`](skills/persona/SKILL.md)) walks the owner through it:

1. A scope card: the last 3 months of Persona chats and the chat lines the owner typed; never recordings, call
   archives or mail. "Don't read history" goes to a short interview instead (at most 6 questions, three templates).
2. `personacards_scan` drafts the three cards in the background (a few minutes).
3. The owner sees every rule with 1–2 quotes, each with its date and source, and keeps, changes or drops it. The
   watching list and conflicts come below. At most 3 questions over all three cards: conflicts first, then gaps
   (form of address, emoji, and how the owner writes in a setting whose card found no rule).
4. `personacards_preview` answers 5 owner-facing prompts (a briefing paragraph, bad news, an action to confirm, small
   talk, a question in English) or 5 outward prompts (a reply to a colleague, a group progress update, declining a
   request, a technical update in English, an `/agent` reply); `card: as_owner` answers the same outward prompts
   once with the casual card and once with the formal one, side by side. Each prompt is a separate model call in a
   clean context: no chat history. `compare` adds the replies without a card. An optional blind test per setting
   mixes up to 10 held-out real lines from that setting with as many lines that setting's card writes and asks the
   owner which are theirs.
5. `personacards_save` sends a proposal (`style.propose`). The owner's phone shows the hub's confirmation card; nothing
   changes until the owner taps Allow. Declined or unanswered for 24 hours, nothing changes.
6. Plain-language edits ("shorter", "less formal", "don't call me boss", "this one sounds too slick") change only the
   lines concerned, show the changed lines and a new preview, then save the same way.

Versions: each allowed save is a hub revision. The extension logs what each one changed and how; `personacards_get` and
the page list them, and a rollback (`rollback_to`) saves an earlier revision's content as a new revision. Turning
the persona off is a save with no bindings: the cards stay.

Weekly proposals: the `weekly` job (Mondays, in the owner's time zone) reads only what is new since the last scan,
and only once the owner has started; each outward card looks only at new lines from its own setting. Rules the new
evidence supports and the card does not have become proposals in
`personacards_proposals` and on the page. Accepting one is a save the owner allows on the phone; declining keeps it quiet
for 30 days unless the owner gives the same explicit instruction again. A card is never edited silently.

## What is read, and what is left out

**To me** reads `assistant.conversations` / `assistant.messages` (`assistant.read`) of conversations the owner opened
(origin `user`), and the assistant's own `dreaming.md` note (`assistant.memory.read`) as context only, never as a
quote. Only user messages count, and of those it leaves out:

- messages a voice call passed on (`via: "voice"`, nwverse/persona#28344) or any other non-empty `via` mark: the owner
  did not write their text as it stands;
- the pasted parts the hub marks (`pasted`, keeping `own_text`); quoted lines, code blocks, Persona's paste wrapper,
  forwards, slash commands and messages that are only links;
- text copied back from Persona's previous reply.

**My voice** (both cards) reads `kb.list` / `kb.day` (`kb.read`, `sent.read`) and keeps only the owner's lines (`我`) on days whose
provenance the hub could match (`sent_origin: available`). It leaves out every line a model wrote and Persona sent
from the owner's account (`sent_by`, `authored: model` or `model_edited`, nwverse/persona#28377), agent replies with
the "AI 代答" footer, forwards, voice messages, attachments, overlong (pasted) lines and lines copied from someone
else. Bot and system chats are skipped. Each chat's setting comes from `style.resolve`, the same derivation the hub
uses when it picks a card. The hub files a chat as `familiar` only when it is known to stay inside the owner's
organisation (`reach: internal`), and the knowledge base does not record that: the extension passes `reach: internal`
only for chats from the sources the owner lists in the **internal sources** setting (for example `lark`), plus each
group's member count from its `meta.json`. Without that setting every chat resolves as formal, and the draft asks the
owner which sources are internal instead of leaving the casual card silently empty. Then: `familiar` lines teach only the casual card; `large_group` and `public_professional` lines,
and lines from chats whose setting cannot be resolved, teach only the formal card. Each card has its own sample,
statistics, model call, held-out lines and evidence file, and a quote counts only when it is found among that
setting's lines.

**Style only.** Before anything is stored or sent to a model, people's names (the owner's, from `kb.owner`, plus at most
400 people, 400 chats and 400 projects loaded from the knowledge base), group and project names, mentions, links, email
addresses, phone numbers, dates and numbers become placeholders. Rules and examples the model writes are scrubbed again;
a "my voice" quote must be found in the owner's real lines, and an example that copies one is refused.

## Counting

Statements are counted by day, not by message. An explicit long-term instruction ("以后", "always", "from now on")
weighs 3, a correction 2, praise 1, an inference 0.5, decaying with a 90-day half-life. A rule needs a long-term
instruction, corrections on two different days, or 4 points. A one-day emotional outburst without a long-term word
goes to the watching list, as do inferences. A later explicit instruction overrides an earlier opposite one (the card
says since when and what it replaced); opposite statements that neither settles become a question. At most 8 rules a
card. A cheap model labels the candidates (40 at a time, within the configured batch budget); a strong model groups
them into candidate rules; the counting above is done by the program.

Each outward card ends with a short baseline for its setting, because generated outward text tends to come out too
polished. The casual one: short, as if typed in passing, no explaining or polite tails, cause and effect not spelled
out too smoothly, English casual but correctly capitalized and formatted. The formal one: careful and complete but not
like AI text, no polite or explaining tails, English always formal with correct capitalization, punctuation and
formatting. Both: long content as a conclusion followed by bullet points. The drafting and preview prompts ask for the
same.

## Tools

All five are read tools: `personacards_save` and accepting a proposal only ask, and the hub's own confirmation card on the
owner's phone is the single approval (a write tool would ask twice).

| Tool | Does |
| --- | --- |
| `personacards_get` | Saved cards and bindings (or an earlier `revision`), saves waiting on the phone, drafts with evidence, waiting proposals, recent versions, `templates` |
| `personacards_scan` | `start` / `status` of the background scan; `months`, `cards` (`to_owner`, `as_owner` for both outward cards, `as_owner_casual`, `as_owner_formal`) |
| `personacards_preview` | 5 prompts per card in a clean context (`as_owner`: both outward cards on the same prompts); `rules` / `examples` to try an edit of one card; `compare`; `blind` (one test per setting) and `blind_check` |
| `personacards_save` | `drafts` (`as_owner` is both outward cards), `cards`, `bindings`, `retire`, `rollback_to` (alone), `conversation`, `reason` |
| `personacards_proposals` | `list`, `accept` (with an optional `scope`), `decline`, `refresh` |

## Settings and permissions

Settings: months of history for the first scan (1–6, default 3), whether to read chats for the two "my voice" cards,
the internal sources (channel families such as `lark` whose chats are all with colleagues; empty by default, so
nothing is guessed internal), the most chats to read (default 40), the most classification batches (default 30; a
weekly pass uses at most a third), and optional candidate model lists for sorting and for drafting. Model calls run on
the extension's own purpose in Settings › Model configuration.

Hub scopes: `assistant.read`, `kb.read`, `sent.read`, `assistant.memory.read`, `models`, `style.read` and
`style.write`. A hub without tone cards refuses a manifest that names the style scopes; with `style.read` or
`style.write` withheld the extension still drafts and previews but cannot save.

## Data directory

| File | Holds |
| --- | --- |
| `cards/to_owner.json`, `cards/as_owner_casual.json`, `cards/as_owner_formal.json` | The drafts: rules with quotes, watching list, questions, examples, the saved card id |
| `versions.json` | The local version log: revision, time, how, summary |
| `pending.json` | Saves waiting for the owner's answer |
| `evidence/to_owner.json` | Classified statements ("to me") |
| `evidence/as_owner_casual.json`, `evidence/as_owner_formal.json` | Each outward card's scrubbed sample from its own setting, with its statistics |
| `evidence/holdout.json` | Up to 10 scrubbed real lines per setting held out of drafting for the blind test |
| `watermarks.json` | How far each conversation and chat has been read |
| `proposals.json` | Weekly proposals and their decisions |
| `scan.json` | The last scan's counts and token use |
| `blind/<id>.json` | An open blind test's answer key, removed once checked |

## Page

One read-only extension page: the current cards (version, source, rules), the bindings in plain words, the versions
(the current one marked), and the drafts, waiting saves and proposals as counts. Every change is made in the chat.

## Limits in v0.1

- Recordings, call archives and mail are not read; meetings, guests and the Lark bot's proxy replies carry no card in
  the hub's v0.1, so the skill does not offer them.
- Briefs for Agents cannot be bound.
- Weekly proposals are listed when the owner asks or opens the page: the extension does not push a chat card.
- A rule's scope is written into its text; scoped bindings per surface are a later step.
- While a save is in progress, read-only refreshes do not block on it, so a save in progress (or one allowed during it)
  can still show as waiting until the next refresh.
- The SDK has no method to list pending proposals without an approval id (`style.proposal` queries one known id), so if
  `style.propose` times out or is canceled before the hub answers, a later save or refresh cannot automatically pick up
  an untracked proposal on the hub; the extension reports the outcome as unknown and asks the owner to check their phone
  for a confirmation card before retrying.

## Refusals

Before asking, `personacards_save` removes characters the hub refuses in card text (control and format characters such as
bidi controls, zero-width spaces, BOM and tag characters — keeping ZWJ `U+200D` and ZWNJ `U+200C` for emoji sequences
and scripts that need them — plus line and paragraph separators, blank-drawing characters, supplementary and stray
variation selectors, and line breaks or tabs in card names) from card names, rules and examples it authors or edits
(when editing an already-saved card — by card id, by draft key in `cards`, or via `personacards_proposals` `accept` —
unchanged hub fields are forwarded verbatim; `drafts` explicitly proposes the local draft), and does not send a third
proposal while two of its own are still waiting. The hub's refusals reach the owner in plain words, in en, zh-Hans and ja: `tone_busy`
(two proposals already waiting, or one declined within the last hour: try later), `tone_too_large` (the confirmation
card would pass 30,000 characters: save in parts), `tone_invalid` (a rule the hub refuses, such as invisible or
blank-drawing characters, line or paragraph separators, text over a limit or a duplicate name) and `tone_conflict`
(two bindings that could match one place, or cards changed in the meantime).

## Requirements

A hub with tone cards (`style_cards` in `hub.capabilities`, nwverse/persona#28422; the copied SDK is synced from
`nwverse/persona` `main`, see `sdk/VERSION`). `style.current` needs `style.read` granted by name; the legacy full-hub
grant does not cover it. The owner-words marks (nwverse/persona#28344) and the authorship marks on archive lines
(nwverse/persona#28377) are decoded from the SDK's `wire.AssistantMessage` and `wire.KBDayMessage` types to make the
exclusions above far more reliable; the hub marks only unique sent-ledger matches, so an ambiguous match or a message
sent outside Persona remains unmarked. Without those marks on an older hub, the extension falls back to its own rules
(pasted-looking parts, overlong lines) and to `sent_by`, and skips any day whose provenance is not available.

## Id and tool names

The extension's id is `persona-cards` and its assistant tools are `personacards_get`, `personacards_scan`,
`personacards_preview`, `personacards_save` and `personacards_proposals`. It was published once as `persona` 0.1.0,
which no current hub can install: a hub requires each tool name to start with the id-derived prefix (`persona_` for
`persona`), and it also refuses any tool whose first word before `_` is that of one of its own tools (`persona_settings`,
`persona_tool_call`, `persona_tools_search`), so every name `persona` could declare was refused. 0.1.1 is the same
extension under the new id and declares `replaces: "persona"`, so the market drops the old entry and an install of
`persona` from the official market resolves to `persona-cards`. `scripts/manifest.py check` now refuses a tool name in
a hub-reserved family (`scripts/hub_tools.py`).

## Development

```sh
go -C extensions/persona-cards test -race ./...
scripts/ci-pkg.sh persona-cards
scripts/package.sh persona-cards
```

Tests run against the SDK's fake hub with an invented history (`internal/app/fake_test.go`): no real message, name
or address.
