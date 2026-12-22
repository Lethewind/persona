# dispatch-policy

A stateless, read-only model-dispatch policy extension for Persona. It implements the
`dispatch.decide` judgement defined by the shared hub/plugin dispatch contract (request
schema version 1, contract batches 1–9) as a single MCP read tool named
`dispatchpolicy_decide`. The logical method stays `dispatch.decide`; the MCP contribution
name is fixed by contract batch 6 and has no alias.

## Boundary

The extension only returns a proposal:

- classification is taken from the hub's trusted structured `task_type` (plan records),
  never from raw text;
- routing follows the deliverable table (architecture/complex plan → native AGY
  Neon XHigh → Astra; plan/development/frontend/review → Seed → Sol Max; visual →
  Neon High → Opus 5.5; diagnose → Seed → Neon High; ordinary `research` and
  `unknown` keep the original dispatch);
- execution-phase quality counts follow the authoritative deduped snapshot: missing
  count or zero never escalates, `1` retries the same route without a route change
  (an empty `allowed_routes` does not block this non-handoff retry), `2` hands off to
  the next tier **inside** `allowed_routes`, `3+` stays. The handoff fails closed on
  an omitted/empty whitelist (an empty list is never read as "all routes allowed");
  an unrecognized non-empty `task_type` is kept distinct from the valid `unknown`
  enum and refuses both retry and handoff;
- stall signals are observation-only under contract batch 8 (the observation week
  overrides the batch-3 stall escalation): regardless of `stall_confirmed`, identity
  completeness, chain depth or mode, the response is `action: keep` with an empty
  route. The plugin never retries, sleeps, hands off or changes counts on a stall;
  stall marking belongs to the rework line and the hub;
- manual lock / explicit model choice, unsupported schema, invalid enums, a missing
  or non-whitelisted route at a route/handoff step, timeout, cancellation and
  internal panic all resolve to `action: keep`, which is exactly the hub's existing
  dispatch path. A first-failure retry changes no route, so it is not gated by
  `allowed_routes`; only the second-failure handoff needs a whitelisted next tier.

It has no shell, network, credentials, writes, configuration or execution authority.
The hub owns settings (`assistant.dispatch_mode`, default `off`), authorization,
leases, waiting, the rework signal source and the original dispatch fallback. The first
rollout is shadow observation only: the hub records the proposal and its difference
from the original decision without applying it.

## Request / response

The tool receives one JSON object and returns one JSON object as plain text (no
Markdown). Opaque version fields (`revision`, `policy_version`, `action_key`, …) are
echoed verbatim. See `policy.go` for the full field set and stable reason codes.

## Development

```sh
go -C extensions/dispatch-policy mod tidy
go -C extensions/dispatch-policy test -run 'TestInitialRoutesTable|TestSameCoreResearchVsComplexPlan|TestExplicitLockPrecedence|TestAllowedRoutesGate|TestQualityFailureCountRules|TestQualityWhitelistFailClosed|TestInvalidTaskTypeQualityFallback|TestStallObservationOnly|TestStallDoesNotTouchQualityCounter|TestOutOfOrderSignals|TestMixedTaskRejudgedPerPhase|TestInvalidEnvelopeFallsBack|TestTimeoutAndCancellationFallback' -count=1 ./policy/
go -C extensions/dispatch-policy test -run 'TestToolNameContract|TestCallReturnsSingleJSONText|TestCallMalformedArgsFallsBackToKeep|TestCallWrongContributionIsNoContribution|TestCallPreservesEchoOnPartialBadJSON|TestMCPConfirmedStallAlwaysKeeps|TestMCPQualityRulesUnchangedByStallLockdown|TestMCPQualityEmptyWhitelistFailsClosed|TestMCPInvalidTaskTypeBlocksQualityActions|TestExttestMCPConformance' -count=1 .
gofmt -l extensions/dispatch-policy
```

The full module and repository gates run in CI; local verification stays on targeted
cases per repository rules.
