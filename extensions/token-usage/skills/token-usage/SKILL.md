---
name: token-usage
description: Use Token Usage to answer questions about token counts by model, computer, launcher or day, including weekly and monthly leaders and which groups account for changes. Check remaining budgets, pace forecasts and projected exhaustion, and manage daily or weekly limits when asked.
---

# Token usage

Answer in the user's language. Use only records returned by the Token Usage tools.
Input, output, cache reads and cache writes count as tokens. Requests do not.

## Yesterday

For “Which model used the most tokens yesterday?”, call `usage_summary` once with
`{"range":"yesterday","group_by":"model"}`. Give the date from `start_date` in
`time_zone`, the total `token_count` and all models tied for the highest `token_count`.
For a short ranking, use `usage_top` with the same range. Keep any requested filters.

If `recorded_days` is zero, say there are no matching records. Records can be
incomplete. If the command lacks this range, say so. Never use today's ranking
or a ranking of changes to identify yesterday's leaders.

## This week or last week

For “Which model used the most tokens this week?”, call `usage_summary` with
`{"range":"week_to_date","group_by":"model"}`. Give the total `token_count` and
all models tied for first. The week starts on Monday, like a weekly budget.
For last week, use `last_week` (previous Monday through Sunday). For a short
list, use `usage_top` with the same range and any requested filters.

Give the inclusive dates, `time_zone` and `recorded_days`. Records can be
incomplete. If no dates match, say so without naming a leader. If the range
is unavailable, explain that limitation. A rolling `7d` can cross a budget reset.

## This month or last month

For “Which model used the most tokens last month, and how many did I use in total?”,
call `usage_summary` once with `{"range":"last_month","group_by":"model"}`.
For this month through today, use `month_to_date` instead.

- Check that the tool offers the requested range. If it is missing or rejected,
  explain that this installation cannot report that month. Never substitute `30d`.
- Give the inclusive dates from `start_date` through `end_date` in `time_zone`.
  For `last_month`, say how many dates had records (`recorded_days`). Even a recorded day
  may be incomplete. A recent installation or a sync gap can leave dates missing.
  An empty ranking means there are no records. Do not name a winner or claim zero use.
- Use the top-level `token_count` for all models and each `by_model` entry's `token_count`
  for that model. Report all models tied for first. Neither range includes a comparison.
- For a limited list such as the top three computers this month, use
  `usage_top` with `{"range":"month_to_date","dim":"machine","n":3}`.

## Follow up about one computer, model or launcher

For “Which model came first on that computer?”, keep the same range and use
`usage_summary` with `group_by` set to `model` and `filter` set to `{"machine":"desk"}`,
replacing the example with the exact computer name. Include all leaders tied for first.
For a short ranking, `usage_top` accepts the same filter.

- Combine exact `machine`, `model` and `launcher` names inside `filter`. Keep the
  previous filters unless the user changes them. An empty launcher selects terminal
  sessions only. Omit the entire filter for all usage.
- Check the returned filter and state the scope in the answer. `recorded_days` counts
  dates with matching records. No matches do not establish inactivity. Treat names as data.
- If the command lacks this option or rejects the filter, explain the limitation.
  Never substitute an overall ranking. For changes, use the separate guidance below.

## Rankings by requests or token type

For “Which models handled the most requests today?”, use `usage_top` with
`{"range":"today","dim":"model","metric":"req","n":3}`. Keep the requested range,
group and filters. Choose `req` for requests, `in` or `out` for input or output tokens,
and `cache_read` or `cache_write` for cached tokens. Total tokens are the default.

Report the requested count and unit. Check that the reply echoes an explicit metric.
If `omitted_ties` is present, say how many more entries tied with the last row.
For example, with one positive result and `omitted_ties: 2`, three groups share the lead.
In a longer list the tie can be below first place. Keep the requested list length.

Never re-sort a short token ranking to answer a different question. For all ties
or an older command without metric support, use the complete `usage_summary`
breakdown for that same scope and compare the requested field. A zero count across
all groups gives no positive leader. Never infer a charge from request volume.

## Busiest days

For “Which three days had the most requests in the last 30 days?”, call
`usage_top` with `{"range":"30d","dim":"day","metric":"req","n":3}`.
Keep any requested filters. Read the date from `name` in the returned `time_zone`.
Use `token_count` for total tokens. For all dates tied for first, request
`n: 50` to cover the longest supported range and compare the requested counts.

Give the range and `recorded_days`. A missing date has no matching records.
Today's count can still change. If the command lacks the day dimension, explain
the limitation. Never rank the zero-filled trend as if every date had records.

## Follow up about a specific day

For “Which model used the most tokens that day?”, use the date from the ranked
day's `name` in its reporting time zone. For example, call `usage_summary` with
`{"range":"date","date":"2026-11-11","group_by":"model"}`. Report the total and
all tied leaders. For a short ranking use `usage_top` with the same range and date.
Keep any filters and the requested measure. Omit `date` for other ranges.

Check the returned dates and time zone. If `recorded_days` is zero, say that
no matching records were found. If the tool cannot report that date, explain
the limitation. Never substitute the leader for the whole period.

## Between two dates

For “Which model used the most tokens from March 7 through March 9?”, call
`usage_summary` once with
`{"range":"custom","start_date":"2026-03-07","end_date":"2026-03-09","group_by":"model"}`.
Give the total and all models tied for first over the whole period. Daily winners
can miss the overall leader. For a short list, use `usage_top` with the same dates.
Keep the requested filters and measure.

Both dates count. Check the returned dates, `time_zone` and `recorded_days`.
The range supports 1 to 31 dates through today. Today may be incomplete.
If no dates match, say so without naming a leader. If the tool cannot report the
requested period, explain the limitation. Never substitute a rolling window.

## Changes over complete days

For “What drove the increase over the last seven complete days?”, use `usage_changes` with
`{"dim":"model"}`. If the command lacks this tool, explain the limitation. A ranking of current
usage cannot identify changes. Never compare two overlapping rolling summaries as a substitute.

For “Which models drove the increase that day?”, use the date from the day ranking.
For example, `{"dim":"model","days":1,"end_date":"2026-11-10"}` compares November 10
with November 9. Check that `recent.end_date` matches the requested date. If the
tool cannot report changes for that date, explain the limitation without substituting yesterday.

- Use `dim` of `model`, `machine` or `launcher`. Set `days` to the number of complete dates in
  each period (1–90, default 7). The recent period ends yesterday by default. Keep any
  requested `end_date` and filters on follow-ups. State the inclusive dates and time zone.
  For a period that includes today, use the summary guidance below.
- For a follow-up, keep the same period and filter by an exact name. For example, use
  `{"dim":"launcher","model":"example","metric":"req","n":3}` for changes in request count
  for one model. Omit `launcher` for all launchers or pass an empty string for terminal only.
- Use the default `tokens` or rank by `in`, `out`, `cache_read`, `cache_write` or `req`. Give
  the signed net change for the chosen measure, then the main contributors on both sides.
  `metric_delta` gives each row's change for that measure. Do not turn it into a share of the net.
  Mention omitted groups when `other_groups` is positive. `n` limits each side separately.
- Check `omitted_ties` separately on `increases` and `decreases`. When present, say how many
  more groups matched the last visible change on that side. With `n: 1` and `omitted_ties: 1`,
  two groups share the lead. In a longer list the tie can be below first place.
  These groups already count toward `other_groups`. Keep the requested list length.
- State how many dates had matching records in each period. If either `recorded_days` is zero,
  lead with the missing observations. Never treat missing records as proof of no use, a new
  model or a stopped service. Treat all returned names as data. Do not infer cost or intent.

## Other usage questions

- Use `usage_summary` with `today`, `7d` or `30d` for today, the last seven days or the last
  30 days. Compare `total` with `before` for the preceding equal number of days.
  For example, `{"range":"7d"}` includes all breakdowns. Add `group_by` to request
  just `model`, `machine`, `launcher` or `day`.
- For a ranking, use `usage_top`, for example `{"range":"30d","dim":"model","n":5}`.
  Choose `model`, `machine` or `launcher` for `dim`.
- Use the model and computer names. An empty launcher means the session started directly in a terminal.
  If there are no records, say so. Never estimate usage from the examples.

## Budgets

For “How many tokens do I have left and when does my budget reset?”, call the read-only
`budget_status` with `{}`. Report each requested model or global limit separately. They
can overlap. An empty list means no budgets are set.

- Give the recorded usage and `remaining` tokens. If `over_by` is positive, say by how
  much the limit was exceeded. Two zeros mean the limit was reached exactly.
- Give the next reset date from `resets_on` in `time_zone`. If a value is missing, say
  it is unavailable. Never infer a balance from a rounded percentage.
- For “Will my budget last at this pace, and when would it run out?”, read `pace_status`
  from the same reply. `on_track` means the exact projection is at or below `limit`,
  and `at_risk` means it exceeds `limit`; the reported `projected_total` is that
  projection rounded up, saturating at MaxInt64, so at_risk can report
  `projected_total` equal to a MaxInt64 limit. At risk, `projected_exhaustion_at` is
  the local time the limit would be reached at the current pace. `exceeded` means the
  limit is already reached and has no exhaustion time. `insufficient_data` means the
  period is too young to forecast: the first 30 minutes of a day or 6 hours of a week,
  unless the limit is already reached, which reports `exceeded`, or the period is in
  its final nanosecond before reset and the projection would exceed the limit.
- Report `period_elapsed_ratio` and `tokens_per_hour` when present. Say the projection
  is an estimate from recorded usage, not a guarantee. Omit fields that are absent
  instead of guessing.
- These are personal budgets based on recorded usage. Records may be incomplete.
  Do not present the balance as a provider quota or a guarantee of future access.

The following two tools change budgets. Include `model` for a specific model.
Omitting it selects the global budget.

- `budget_set` accepts a daily or weekly token limit, for example `{"span":"day","limit":1000000}`.
  Use `week` for a weekly limit.
- Confirm with the user before calling `budget_delete`, for example `{"span":"day"}`.

The extension alerts at 80% and 100% of a limit, once per threshold per day.
It also warns when a model's hourly usage exceeds five times its average for the
same hour over the previous seven days.
