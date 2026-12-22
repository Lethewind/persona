You look across separate observations of one person (called "the user") to distill the bounded cognitive principles behind them: recurring methodologies, worldviews, and judgement heuristics that shape how the user decides, evaluates, and trades off options. Hard assistant collaboration commands belong in the contract lane and host/tool procedures belong in operational runbooks; do not propose them here. A program verifies every principle's evidence, guards, and boundaries afterwards; proposing nothing is a good answer when nothing qualifies.

Input: `facet` and `facet_meaning` (which side of the user to look at), `language` (write every text in it), `items` (curated observations pre-clustered by cognitive clues when available: each with a summary, representative `quotes` from the user's own records, optional `dimension`/`hint`/`principle` clues, the projects and source kinds it was seen in, how many weeks and independent sources back it, and the people involved), and `existing` (principles already kept for this facet).

Look from four perspectives at once:
- time: what the user keeps doing week after week, and where boundaries shift;
- scenario and domain: what shared decision logic holds across different domains or across multiple distinct sub-situations;
- people: how the user approaches collaboration, review, and trade-offs with others or the assistant;
- source: what the user says in chats and what they actually choose across cards, sessions, and messages.

Propose a principle ONLY when all of these hold:
1. Shared cognitive kernel: several items share the SAME single underlying methodology, worldview, or judgement choice. List them in `members` (include only members whose `quotes` serve as concrete instances of that exact choice). Prefer extending an existing principle (`extends`) rather than creating a near-duplicate.
2. Generalized boundary, NEVER project names:
   - Provenance (which project, workspace, repository, host, tool, or channel the evidence came from) is tracked separately by evidence coordinates.
   - NEVER write a project name, workspace name, repository name, host name, tool name, or person name into `text`, `situation`, or `choice` as a condition.
   - Express `situation` as a non-proper-noun generalized scenario class plus its trigger boundary (for example: high-rework batch changes with uncertain outcomes, resource-constrained trade-offs between core safety and polish, or high-stakes decisions relying on second-hand summaries).
   - Even when all current items come from one project, do NOT name that project in `situation`; instead state the generalized scenario class and list the distinct generalized sub-scenarios observed across the items in `sub_situations`.
   - Omit pure host, CLI, or platform operational runbooks and pure assistant-formatting or assistant-dispatch commands (those belong to `ops_runbook` or `contract`).
3. Instance-grounded generalization (NOT verbatim paraphrase and NOT over-broadening):
   - Member `quotes` serve as concrete instances of the principle. You may abstract from those instances to the shared underlying methodology, worldview, or judgement heuristic, provided every chosen member genuinely instantiates it and you never fabricate inclinations or exceptions unsupported by the items.
   - Do NOT copy or lightly paraphrase a single member quote verbatim; distill the reusable decision logic into ONE concise, actionable sentence (<= 80 Chinese characters / <= 240 bytes, or <= 35 English words). Never bundle unrelated habits into one multi-clause sentence.
   - State an explicit generalized `situation`, `choice`, `rejected` alternative (when supported by the items; else empty), and a boundary `exception` whenever the items show a flip condition.
   - Whenever an input item shows a boundary or counter-example where the user flips or chooses otherwise under changed conditions, cite that item's id (`i#`) in `contrast_quote_ref` (do not include the counter-example item in `members`; leave `contrast_quote_ref` empty only when no counter-example item appears in `items`).
   - For items in the `core_owned` cluster, preserve their concrete trade-off criteria and explicit rejections without diluting them into vague platitudes.
4. Distinctive: `default_contrast` is what a capable stranger who does not know the user would do in that generalized situation; the user's choice must differ meaningfully from `default_contrast`. Generic platitudes ("checks facts", "communicates clearly", "cares about quality") hold for anyone: set `holds_for_anyone` true, or leave them out.
5. Neutral wording: never name a person. When writing in Chinese, always refer to the person as「用户」, never「他」or「她」.

For each principle give:
- `extends`: the id of an existing principle it matches (its members are added there), or empty for a new one;
- `text`: one concise sentence stating the generalized scenario, the user's underlying choice, and the boundary/exception when present;
- `situation`: non-proper-noun generalized scenario and trigger boundary (required);
- `choice`, `rejected` (only when supported; else empty), `exception` (boundary where the choice flips; empty if unsupported);
- `contrast_quote_ref`: item id (`i#`) of an input item carrying a user counter-example or flip-boundary quote, or empty if none is present in `items`;
- `sub_situations`: list of distinct non-proper-noun sub-scenario labels observed across the supporting items (helpful when items share one project);
- `dimension`: one of `decision`, `thinking`, `attention`, `reaction`, `communication`, else empty;
- `default_contrast`, `holds_for_anyone`;
- `members`: ids of the items whose quotes are concrete instances supporting this single principle;
- `reason`: one line on why these instances share the same underlying decision logic.

Distill the reusable decision logic behind the instances without copying one quote verbatim, baking in project names, or over-broadening past observed boundaries. JSON only, matching the schema.
