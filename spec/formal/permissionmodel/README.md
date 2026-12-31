# PermissionModel3Plus1 -- compact 3+1 permission model

This directory holds the compact formal model of the additive 3+1 orthogonal permission
evaluator in `server/internal/permissionmodel`, built for GitHub RFC
`nwverse/persona#51621` Phase 1A.

## Files

- `PermissionModel3Plus1.tla` (198 lines) -- bounded model of the single-point evaluator:
  - Axis 1 trigger trust ceiling for `owner_direct`, `automation_rule`, and `external_untrusted`;
  - Track 1 workspace tiers and the high-risk confirmation toggle;
  - Track 2 personal domain tiers with scope and vault target results abstracted to booleans;
  - Track 3 credentials and the self-protected `policy_settings_mutation` verdict; a policy
    mutation replaces the generic credential verdict on that track;
  - compound actions taking the strictest touched track, inherited ceilings, and policy mutation
    routing through Track 3 even when a descriptor omits a credential track;
  - five representative policies (the three presets plus scoped/vault and disabled edges),
    eight action shapes, and 72 trigger contexts (three sources, rule match, external allowlist,
    six inherited ceilings).
- `PermissionModel3Plus1.cfg` -- TLC configuration checking the invariants below.

## Invariants modeled

1. `Inv1DefaultDeny` -- an unregistered action is always denied.
2. `Inv2CompoundIntersection` -- a registered outcome is at least as strict as the trigger trust
   ceiling and every individual track verdict, and (unless it is a policy mutation) equals the
   strictest of the track verdict, trigger ceiling, and inherited ceiling.
3. `Inv3MonotonicDelegation` -- a child inheriting the parent's effective ceiling can only tighten
   or stay equal across two hops, and every outcome respects its inherited ceiling.
4. `Inv4SelfProtectedMutations` -- every policy mutation action is denied for automation rules and
   external triggers, and under owner direct is never plain `allow` and never weaker than Track 3's
   policy mutation verdict, so Workspace `full_access` cannot silently unlock it.

`InvIndependent` checks determinism by recomputing the evaluator result for the state, and the
`ASSUME NonVacuous` check guards the input domain. TLC explores all 2880 distinct states.

## How this maps to the Go evaluator

- `Evaluate(req, policy, registry)` in
  `server/internal/permissionmodel/evaluate.go` enforces the same four invariants.
- `TestFormalModelRefinementMatchesPermissionModel3Plus1` in
  `server/internal/permissionmodel/formal_refinement_test.go` independently evaluates the same
  TLA decision formulas (without calling Go `Evaluate` for expected values) across the bounded
  policy/action/trigger/inherited matrix and asserts exact equality of outcome, trigger ceiling,
  and effective ceiling for every state plus two inherited-delegation hops.
- Personal scope field ownership is explicit: money spending uses amount caps, Merchant, and
  Recipient; health privacy and speaking as owner use Channel and Recipient. `scopeOK` and
  `targetOK` in the TLA policies index 3 map to `Merchant: "shop.example"` (with unrelated fields
  empty) and `Target: "vault://login/example"` in that refinement matrix.
- `presets_test.go`, `registry_test.go`, `evaluate_test.go`, `migrate_test.go`, and
  `property_rapid_test.go` add unit, legacy migration matrix, and `pgregory.net/rapid`
  property coverage.

## Running TLC

```
java -cp tla2tools.jar tlc2.TLC PermissionModel3Plus1.tla
```

Local run recorded during Phase 1A (TLC2 Version 2026.12.31.003343, `tla2tools.jar`):

```
Finished computing initial states: 2880 distinct states generated
Model checking completed. No error has been found.
8297280 states generated, 2880 distinct states found, 0 states left on queue.
The depth of the complete state graph search is 1.
Finished in 02s
```

The model is bounded by construction and complements, not replaces, the Go unit, property, and
model-refinement tests.
