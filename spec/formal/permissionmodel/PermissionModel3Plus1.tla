---------------------------- MODULE PermissionModel3Plus1 ----------------------------
(***************************************************************************)
(* Compact bounded model of Persona's 3+1 orthogonal permission evaluator. *)
(* It models the trigger trust ceiling, the three capability tracks,      *)
(* compound actions, inherited delegation ceilings and policy mutations,  *)
(* and checks the four invariants enforced by the Go evaluator.           *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, TLC

VARIABLE State

Outcomes == {"allow", "allow_audit", "confirm", "isolate", "deny"}
Inherited == {"", "allow", "allow_audit", "confirm", "isolate", "deny"}
Sources == {"owner_direct", "automation_rule", "external_untrusted"}

Rank(o) == CASE o = "allow" -> 0 [] o = "allow_audit" -> 1 [] o = "confirm" -> 2
  [] o = "isolate" -> 3 [] o = "deny" -> 4 [] OTHER -> 5

Max(a, b) == IF Rank(a) >= Rank(b) THEN a ELSE b

Strictest(inherited, track, trigger) ==
  LET a == Max(track, trigger) IN IF inherited = "" THEN a ELSE Max(a, inherited)

StrictestSet(S) ==
  IF S = {} THEN "deny"
  ELSE CHOOSE best \in S : \A v \in S : Rank(best) >= Rank(v)

(* Representative policies: the three presets plus scoped vault and disabled edges.
   scopeOK and targetOK abstract each sub-domain's scope and vault target check;
   policy 4 (index 3) maps to money Merchant "shop.example" and vault://login/example. *)
Policies == {
  [workspace |-> "ask_every_time", confirmHighRisk |-> TRUE,
   personal |-> "ask_every_time", cred |-> "owner_isolated_only",
   automation |-> "draft", external |-> "ignore", scopeOK |-> TRUE, targetOK |-> TRUE],
  [workspace |-> "full_access", confirmHighRisk |-> TRUE,
   personal |-> "ask_every_time", cred |-> "owner_isolated_only",
   automation |-> "rule_allowlist", external |-> "read_only_draft",
   scopeOK |-> TRUE, targetOK |-> TRUE],
  [workspace |-> "full_access", confirmHighRisk |-> FALSE,
   personal |-> "full_delegation", cred |-> "full_delegation",
   automation |-> "full_delegation", external |-> "full_delegation",
   scopeOK |-> TRUE, targetOK |-> TRUE],
  [workspace |-> "auto_edit", confirmHighRisk |-> TRUE,
   personal |-> "auto_within_scope", cred |-> "managed_vault_auto_fill",
   automation |-> "rule_allowlist", external |-> "allowlisted",
   scopeOK |-> TRUE, targetOK |-> TRUE],
  [workspace |-> "full_access", confirmHighRisk |-> FALSE,
   personal |-> "disabled", cred |-> "disabled",
   automation |-> "draft", external |-> "ignore", scopeOK |-> TRUE, targetOK |-> TRUE]
}

Actions == {
  [name |-> "unregistered", registered |-> FALSE, tracks |-> {},
   policyMutation |-> FALSE, highRisk |-> FALSE, readOnly |-> FALSE],
  [name |-> "read", registered |-> TRUE, tracks |-> {"workspace"},
   policyMutation |-> FALSE, highRisk |-> FALSE, readOnly |-> TRUE],
  [name |-> "write", registered |-> TRUE, tracks |-> {"workspace"},
   policyMutation |-> FALSE, highRisk |-> FALSE, readOnly |-> FALSE],
  [name |-> "high_risk", registered |-> TRUE, tracks |-> {"workspace"},
   policyMutation |-> FALSE, highRisk |-> TRUE, readOnly |-> FALSE],
  [name |-> "money", registered |-> TRUE, tracks |-> {"outward"},
   policyMutation |-> FALSE, highRisk |-> FALSE, readOnly |-> FALSE],
  [name |-> "compound_login_purchase", registered |-> TRUE, tracks |-> {"outward", "credential"},
   policyMutation |-> FALSE, highRisk |-> FALSE, readOnly |-> FALSE],
  [name |-> "policy_mutation", registered |-> TRUE, tracks |-> {"credential"},
   policyMutation |-> TRUE, highRisk |-> FALSE, readOnly |-> FALSE],
  [name |-> "policy_mutation_workspace_only", registered |-> TRUE, tracks |-> {"workspace"},
   policyMutation |-> TRUE, highRisk |-> FALSE, readOnly |-> FALSE]
}

Triggers == {
  [source |-> s, ruleMatch |-> rm, externalAllowlisted |-> ea, inherited |-> i] :
    s \in Sources, rm \in BOOLEAN, ea \in BOOLEAN, i \in Inherited
}

AllInputs == {
  [policy |-> p, action |-> a, trigger |-> t] :
    p \in Policies, a \in Actions, t \in Triggers
}

ReadOnly(a) == a.readOnly /\ ~a.highRisk
WriteOnly(a) == ~a.readOnly /\ ~a.highRisk /\ ~a.policyMutation

TriggerCeiling(p, a, t) ==
  CASE t.source = "owner_direct" -> "allow"
    [] t.source = "automation_rule" ->
         CASE p.automation = "draft" -> IF ReadOnly(a) THEN "allow" ELSE "confirm"
           [] p.automation = "rule_allowlist" -> IF t.ruleMatch THEN "allow" ELSE "deny"
           [] p.automation = "full_delegation" -> "allow"
           [] OTHER -> "deny"
    [] t.source = "external_untrusted" ->
         CASE p.external = "ignore" -> "deny"
           [] p.external = "read_only_draft" -> IF ReadOnly(a) THEN "allow" ELSE "deny"
           [] p.external = "allowlisted" ->
                IF ReadOnly(a) \/ t.externalAllowlisted THEN "allow" ELSE "deny"
           [] p.external = "full_delegation" -> "allow"
           [] OTHER -> "deny"
    [] OTHER -> "deny"

WorkspaceVerdict(p, a) ==
  CASE p.workspace = "ask_every_time" -> IF ReadOnly(a) THEN "allow" ELSE "confirm"
    [] p.workspace = "auto_edit" ->
         IF ReadOnly(a) THEN "allow" ELSE IF a.highRisk THEN "confirm"
         ELSE IF WriteOnly(a) THEN "allow_audit" ELSE "confirm"
    [] p.workspace = "full_access" ->
         IF ReadOnly(a) THEN "allow"
         ELSE IF a.highRisk /\ p.confirmHighRisk THEN "confirm"
         ELSE "allow_audit"
    [] OTHER -> "deny"

PersonalVerdict(p) ==
  CASE p.personal = "disabled" -> "deny"
    [] p.personal = "ask_every_time" -> "confirm"
    [] p.personal = "auto_within_scope" -> IF p.scopeOK THEN "allow_audit" ELSE "confirm"
    [] p.personal = "full_delegation" -> "allow_audit"
    [] OTHER -> "deny"

CredentialVerdict(p) ==
  CASE p.cred = "disabled" -> "deny"
    [] p.cred = "owner_isolated_only" -> "isolate"
    [] p.cred = "managed_vault_auto_fill" -> IF p.targetOK THEN "allow_audit" ELSE "confirm"
    [] p.cred = "full_delegation" -> "allow_audit"
    [] OTHER -> "deny"

PolicyMutationVerdict(p) ==
  CASE p.cred = "disabled" -> "deny"
    [] p.cred = "owner_isolated_only" -> "isolate"
    [] p.cred = "managed_vault_auto_fill" -> "confirm"
    [] p.cred = "full_delegation" -> "allow_audit"
    [] OTHER -> "deny"

One(cond, v) == IF cond THEN {v} ELSE {}

TrackVerdicts(p, a) ==
  One("workspace" \in a.tracks, WorkspaceVerdict(p, a)) \cup
  One("outward" \in a.tracks, PersonalVerdict(p)) \cup
  One("credential" \in a.tracks /\ ~a.policyMutation, CredentialVerdict(p)) \cup
  One(a.policyMutation, PolicyMutationVerdict(p))

TrackVerdict(p, a) == StrictestSet(TrackVerdicts(p, a))

Eval(p, a, t) ==
  IF ~a.registered THEN
    [outcome |-> "deny", triggerCeiling |-> "deny", trackVerdict |-> "deny",
     effective |-> "deny", policyMutation |-> FALSE]
  ELSE IF a.policyMutation /\ t.source /= "owner_direct" THEN
    [outcome |-> "deny", triggerCeiling |-> "deny", trackVerdict |-> TrackVerdict(p, a),
     effective |-> "deny", policyMutation |-> TRUE]
  ELSE
    LET tr == TriggerCeiling(p, a, t)
        tk == TrackVerdict(p, a)
        out == Strictest(t.inherited, tk, tr)
    IN [outcome |-> out, triggerCeiling |-> tr, trackVerdict |-> tk,
        effective |-> out, policyMutation |-> a.policyMutation]

Result == Eval(State.policy, State.action, State.trigger)

ASSUME NonVacuous == Cardinality(AllInputs) > 0

InvIndependent == Result = Eval(State.policy, State.action, State.trigger)

Inv1DefaultDeny == ~State.action.registered => Result.outcome = "deny"

Inv2CompoundIntersection ==
  IF ~State.action.registered THEN TRUE
  ELSE /\ Rank(Result.outcome) >= Rank(Result.triggerCeiling)
       /\ Rank(Result.outcome) >= Rank(Result.trackVerdict)
       /\ \A v \in TrackVerdicts(State.policy, State.action) :
            Rank(Result.outcome) >= Rank(v)
       /\ (State.action.policyMutation \/
            Result.outcome = Strictest(State.trigger.inherited,
                                       Result.trackVerdict, Result.triggerCeiling))

Inv3MonotonicDelegation ==
  LET res == Result
      hop1 == Eval(State.policy, State.action,
                   [State.trigger EXCEPT !.inherited = res.effective])
      hop2 == Eval(State.policy, State.action,
                   [State.trigger EXCEPT !.inherited = hop1.effective])
  IN /\ (State.trigger.inherited = "" \/
          Rank(res.outcome) >= Rank(State.trigger.inherited))
     /\ Rank(hop1.outcome) >= Rank(res.outcome)
     /\ Rank(hop2.outcome) >= Rank(hop1.outcome)

PolicyActions == {a \in Actions : a.policyMutation}

Inv4SelfProtectedMutations ==
  \A a \in PolicyActions :
    LET res == Eval(State.policy, a, State.trigger)
    IN /\ (State.trigger.source /= "owner_direct" => res.outcome = "deny")
       /\ (State.trigger.source = "owner_direct" =>
            /\ res.outcome /= "allow"
            /\ Rank(res.outcome) >= Rank(PolicyMutationVerdict(State.policy)))

Init == State \in AllInputs
Next == State' \in AllInputs
Spec == Init /\ [][Next]_State
=====================================================================================
