# Token usage

A navigation page and an overview card show how many tokens each computer used. The extension keeps up to 400 days of records.

The page has three tabs:

- **总览** — today's, 7-day and 30-day totals, each against the period before it; a daily bar chart for 7, 30 or 90 days; the top models, machines and launchers, with the rest folded into 其他.
- **明细** — the same ranges filtered by machine, model or launcher, one row per day. 「显示 CSV 文本」 shows the rows as CSV text in a code block on the page, to copy into a spreadsheet: the extension protocol has no way to hand the apps a file (an action answers with a view, a toast, a link, a page or lines).
- **预算** — a daily or weekly limit, for one model or for everything, with the share used so far and a one-line pace forecast or cold-start note under each row that is not already over budget.

The overview card, titled 「Token 用量 · 概况」 so that the hub's settings page does not list it as a second 「Token 用量」, shows today's total against the 7-day daily average and the model that used the most today.

Numbers are written in K and M. The page redraws itself once a minute and is readable at a phone's width.

## Where the numbers come from

Only the hub's existing endpoints, nothing added for this extension:

- `GET /api/v1/machines` for the computers, and `GET /api/v1/machines/{id}/usage?range=1h|24h|7d` for each one's usage per minute, model and launcher (the `machines.read` scope).
- `usage.gateway_accounts` for the account-pool gateways' quota, shown on the overview when the hub provides it and hidden when it does not (the `usage_gateways` permission).

The extension checks each computer every 10 minutes. It asks for the last 7 days on startup and normally reads the last 24 hours after that. If a computer has gone too long without a successful sync for the 24-hour window to cover the gap, the extension asks for the available week again. Other computers keep their usual schedule. Each minute's total for a model and launcher replaces the previous value, so repeated pulls do not count it twice.

## What is stored

Usage is kept for 400 calendar days in one compact JSON file in the extension's data directory. Minute buckets cover the latest recorded date and the preceding eight calendar days. Older dates retain hourly totals per machine, model and launcher. A write takes an exclusive `flock` and replaces the file atomically when usage changes. The first such write also upgrades a legacy minute-only file.

Budgets and the record of sent alerts live in a second file in the same directory. The assistant and the extension take the same directory lock before reading and updating this file, so simultaneous changes preserve each other. Read-only queries still use the last complete snapshot. Invalid or unsupported files are left untouched.

If the budget file contains unknown fields or more than one limit for the same model and period, budget edits and alerts pause. Keep a copy of the file before repairing it. Restore a compatible file with one limit per scope. The next read picks up the correction without a restart.

## Budgets and alerts

A budget alerts through `POST /api/v1/notify` (the `notify` scope) at 80% and at 100%, each once per day. A model whose current hour is more than five times its average for that same hour over the past seven days alerts once that day too. Alerts already sent are remembered, so the same one is not sent again the same day.

## Budget pace forecast

Every budget also reports how the current period is going at the average pace so far. The forecast uses the real length of the local calendar period in the reporting time zone, so a one-hour spring-forward day is 23 hours, a fall-back day is 25 hours, a week that crosses a clock change is 167 or 169 hours, and zones with other clock shifts get their exact calendar length. Budget entries keep only the model, span and limit; the forecast is computed on each read and adds no stored fields.

- A daily budget needs at least 30 minutes elapsed and a weekly budget at least 6 hours before forecasting, so usage just after midnight or on Monday is not extrapolated into a wild number. Until then a budget below its limit reports `insufficient_data` and no projection is shown; a budget already at or over its limit reports `exceeded`. A period ending within the next nanosecond has no representable exhaustion time, so if the projection would exceed the limit there the forecast is withheld as `insufficient_data` instead.
- `on_track` means the projected total for the period is at or below the limit. With no usage yet after the observation window it reports zero.
- `at_risk` means the projected total exceeds the limit; `projected_exhaustion_at` is the local time the limit would be reached at the current pace, strictly before the period resets.
- `exceeded` means the limit is already reached or passed; no future exhaustion time is projected.
- `tokens_per_hour` is whole tokens per hour rounded up and `projected_total` is whole tokens rounded up. Calculations use exact rational arithmetic and saturate at the largest 64-bit count, so very large limits and usage never wrap around. The status is decided from the exact projection before saturation, so a budget whose limit is MaxInt64 still reports `at_risk` with an exhaustion time when the exact projection exceeds it, while `projected_total` saturates at MaxInt64. The projection is an average over the elapsed period, not a promise: recorded usage can lag and spending can change.

## The assistant

For “Which model used the most tokens yesterday?”, call `usage_summary` with
`{"range":"yesterday","group_by":"model"}`. Use `usage_top` with the same range
for a short list. Both use the previous calendar date in the reporting time zone.
A stable leader may be absent from a change ranking. Today's `before` field has
the previous total but no breakdown. Use `recorded_days` to distinguish a date
with records from an empty history.

For “Which model used the most tokens since my weekly budget reset?”, call
`usage_summary` with `{"range":"week_to_date","group_by":"model"}`. The week starts
on Monday in the reporting time zone. A rolling `7d` can include last week's usage.
For the three busiest days by request count last week, call `usage_top` with
`{"range":"last_week","dim":"day","metric":"req","n":3}`. This covers the previous
Monday through Sunday. Both ranges report how many dates have matching records.

Ask the Claude assistant “Which model used the most tokens this month, and how many did I use in total?”
One `usage_summary` call with `{"range":"month_to_date","group_by":"model"}` returns the total
`token_count` and the ranked models with their own counts, including cache reads and writes.
Use `usage_top` with `{"range":"month_to_date","dim":"model","n":3}` for a short list.

For “Which model used the most tokens on this computer this month?”, call
`usage_summary` with `{"range":"month_to_date","group_by":"model","filter":{"machine":"desk"}}`.
Use the exact computer name from the records. For the top three computers running one model,
use `usage_top` with `{"range":"7d","dim":"machine","n":3,"filter":{"model":"alpha"}}`.

Both tools apply every field in `filter` before counting, grouping and truncating. The same
scope applies to the preceding totals where available. Omit `launcher` to include all launchers
or pass `"launcher":""` for terminal sessions alone. Omit `filter` entirely for all records.
A filtered reply echoes the filter and counts distinct matching dates in `recorded_days`.
Check the installed command supports the filter before relying on a scoped answer.
The separate `usage_changes` tool still takes its exact names at the top level.

For “Which model handled the most requests today?”, use `usage_top` with
`{"range":"today","dim":"model","metric":"req","n":1}`. Choose `in`, `out`,
`cache_read` or `cache_write` for one token component. The tool ranks the entire
filtered breakdown by that count before limiting the list. Ties sort by name.
An explicit `metric` is echoed in the reply. Omit it to rank by total tokens.
The change report ranks differences between periods instead.

If the limit cuts through a tie, `omitted_ties` counts additional entries with
the same value as the last row. For counts of 12, 7, 7 and 2, asking for two
results returns 12 and 7 with `omitted_ties: 1`. The leader is still unique.
Asking for three returns both rows with 7 and omits the field.

For “Which three days had the most requests in the last 30 days?”, use
`usage_top` with `{"range":"30d","dim":"day","metric":"req","n":3}`.
Each `name` is a date in the reporting time zone. The ranking combines matching
records from all computers on that date and breaks ties by earlier date.
Each row includes `token_count` even when ranking by requests.

`recorded_days` counts matching dates before the limit. A day with requests and
zero tokens still qualifies. Dates with no matching records appear as zeros in
the daily trend and are omitted from the ranking. Today can still be in progress.

For “Which model used the most tokens on that day?”, take the date from the
ranked day's `name`. For example, call `usage_summary` with
`{"range":"date","date":"2026-11-11","group_by":"model"}`. For a short list
of computers on that date, use `usage_top` with the same range and date and
`"dim":"machine"`. Keep any filters. The date must be today or earlier in the
reporting time zone. A result with `recorded_days: 0` means no matching records
were found. History may be incomplete or the date may be outside retention.

For “How many tokens did I use from March 7 through March 9, and which model led?”,
call `usage_summary` once with
`{"range":"custom","start_date":"2026-03-07","end_date":"2026-03-09","group_by":"model"}`.
The total and ranking come from the same snapshot. The model with the largest single
day can differ from the leader over the whole period. For a short list, use
`usage_top` with the same dates, filters and `"dim":"model"`.

Both dates count. Choose 1 to 31 calendar dates ending today or earlier in the reporting
time zone. This keeps the longest report the size of a full month. Today may still change.
The reply includes `recorded_days` and omits `before`, just like a single-date report.

For “Which model used the most tokens last month?”, use
`usage_summary` with `{"range":"last_month","group_by":"model"}`. For the top three computers
last month, use `usage_top` with `{"range":"last_month","dim":"machine","n":3}`.
Both tools use the stored time zone. `last_month` covers the previous calendar month from
its first through its last date. `month_to_date` starts on the first of this month and ends today.
Neither includes `before` because an equally long window can cross a month boundary.

For `last_month`, `recorded_days` counts dates with usage records across all computers.
Two computers on the same date count once. The initial sync covers up to a week, so a new
installation may have little or no history for last month. Even a date with records may
be incomplete. An empty ranking cannot establish that there was no usage.

Check that the installed `token-usage` command advertises the requested range in `tools/list`
and reads the extension's data directory. The rolling `30d` window can rank a different model first.

For “How much is left in my token budget and when does it reset?”, call `budget_status`
with `{}`. Read `remaining` and `over_by` as token counts for each budget separately.
Both are zero at the limit. The existing `ratio` can round to 1 even with a token left.
The next period starts on `resets_on` in the reported `time_zone`, tomorrow for daily
budgets and next Monday for weekly budgets. Missing balances mean the command is older
or the underlying numbers are invalid. Recorded usage can lag behind activity, and these
limits do not measure remaining provider credit.

For “Will my daily or weekly budget last at this pace, and when would it run out?”,
call `budget_status` with `{}`. Each budget includes `pace_status` and, when applicable,
`period_elapsed_ratio`, `tokens_per_hour`, `projected_total` and `projected_exhaustion_at`.
Report them as estimates from the recorded usage in `time_zone`. `insufficient_data`
means the period is too young to forecast, `exceeded` means the limit is already reached
and has no exhaustion time, and `on_track` carries no `projected_exhaustion_at`.
Fields that do not apply are omitted.

For budget changes, omit `model` to target the global budget. For a single model, pass its name in `model`.
Unknown fields and null arguments return a tool error before any budget changes.
Omit `group_by` for all summary groups. The ranking size `n` defaults to 8 and accepts 1 through 50.

## What changed since the previous period?

Ask “Which models account for the increase over the last seven complete days?”
The Assistant calls `usage_changes` with `{"dim":"model"}`. It compares yesterday and the six days
before it with the preceding seven calendar dates in the reporting time zone. Today is still in progress,
so its records are excluded. Both inclusive ranges appear in the answer.

For “Which model accounted for the spike on November 10?”, use the date from
the day ranking. For example, `{"dim":"model","days":1,"end_date":"2026-11-10"}`
compares November 10 with November 9. The model with the largest total can have
no increase at all. The optional `end_date` is the last date of the recent
period and must be before today in the reporting time zone.

- Choose `model`, `machine` or `launcher` for `dim`. Set `days` to 1–90 for each period.
- The default metric is `tokens`. To investigate a specific component, choose `in`, `out`,
  `cache_read`, `cache_write` or `req`. Requests count separately from tokens.
- To narrow the result, combine exact `model`, `machine` and `launcher` filters. Omit a filter for
  all values. An empty launcher selects only sessions started directly in a terminal.
- For example, `{"days":14,"dim":"machine","metric":"out","model":"example","n":3}`
  ranks the computers with the largest increases and decreases in recorded output for one model.

Each period shows its `total`, the number of distinct matching dates (`recorded_days`) and how many
of those dates include hourly totals (`hourly_days`). Multiple computers on one date count once.
A date without a match may reflect inactivity, a filter, a sync gap or an installation with a short history.
Even a date with records may be incomplete. No additional sync runs during a comparison.

The signed `delta` is recent minus previous. Both `increases` and `decreases` include a full group
count and delta. The `top` names on each side are ordered by the size of the selected change, then by
name for ties. The per-side limit `n` defaults to 5 and accepts 1–20. `other_groups` and `other_delta`
account for the rest. `unchanged` includes groups with a flat selected metric whose other counts may
still have changed. Add all three deltas to recover the overall change for every counter.

When the limit splits a tie, that side reports `omitted_ties`, the number of additional
groups with the same `metric_delta` as its last row. These groups are already included in
`other_groups` and `other_delta`. For example, increases of 10, 10 and 2 requests and
increases of 10, 6 and 6 both leave 12 requests outside a one-row list. Only the first
list reports `omitted_ties: 1`. With a longer list the tie may be below first place.

A model with 300 more tokens and another with 300 fewer produce a net change of zero. The report keeps
both rows and avoids dividing their changes by that net. `previous_only` and `recent_only` describe
where records were seen. They cannot establish that a model was introduced or retired.

The comparison uses one local snapshot and up to 4,096 distinct group names of at most 512 bytes each.
If a limit is exceeded, narrow the period or filters. The tool refuses invalid counts and arithmetic
overflow instead of presenting partial rankings. It never estimates prices or changes budgets.

## Command setup

`token-usage mcp` serves six tools over stdio. `usage_summary`, `usage_top`, `usage_changes` and
`budget_status` are read-only. `budget_set` and `budget_delete` change a budget.
The `skills/token-usage` skill guides the Assistant. Put the `token-usage` binary on `PATH` or in
`~/bin`, or set `PERSONA_TOKEN_USAGE_BIN` to its path. Check `tools/list` before using a new tool
with a separately installed command.
