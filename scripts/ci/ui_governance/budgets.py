"""Region pinned budgets: an objective per-region, per-scope capacity contract.

``policy.failures`` normally lets a newly supported placement start hidden and forbids an existing entry from
gaining exposure. The pinned budget is the objective capacity that refines that default for the one visibility
that occupies a visible slot: ``pinned``. Each managed region declares a tier and one non-negative budget per
``host:form_factor`` scope:

* ``core-high-density`` is a mature, crowded primary surface (conversation header/composer, navigation pages,
  the main toolbars). Its budget is the trusted baseline's existing pinned count with no free slot, so the only
  way to add a pinned entry is to move another one out ("one in, one out"). The budget can never rise and the
  tier can never be downgraded in a change.
* ``standalone-low-density`` is a newer, standalone surface (for example ``core/shell.side-workspace``). It may
  declare a small bounded budget, at most :data:`LOW_DENSITY_MAX` pinned entries per scope, so a graduated
  standalone region can admit its pinned entry without another exception channel.

Like ``parent-gates.json``, the budget table used by the allow rules is read
**only from the trusted Git base**: a change cannot raise its own region's budget and pin a new control in the
same PR. The diff rules in :func:`change_problems` validate the table the change itself proposes, and
:func:`coverage_problems` proves the merged tree's pinned counts are declared and within the proposed table.

See docs/architecture/core-ui-governance.md, "Region pinned budgets" (#36134, part of #28869).
"""
import json
import re
from typing import NamedTuple

PATH = "spec/ui-governance/region-budgets.json"

TIER_HIGH = "core-high-density"
TIER_LOW = "standalone-low-density"
TIERS = frozenset({TIER_HIGH, TIER_LOW})

# A standalone low-density region never gets more than this many pinned slots in one scope. The bound is the
# abuse guard for the "small bounded budget" class; mature surfaces belong to the high tier and are frozen.
LOW_DENSITY_MAX = 2

REGION_ID = re.compile(r"^(?:core|module)/[a-z0-9][a-z0-9./_-]*$")
SCOPE = re.compile(r"^(?:web|ios|macos|android|harmony):(?:compact|regular)$")
REGION_FIELDS = {"region", "tier", "pinned_budget"}


class RegionBudget(NamedTuple):
    region: str
    tier: str
    scopes: dict  # host:form_factor -> non-negative int


class BudgetTable(NamedTuple):
    regions: dict  # region id -> RegionBudget

    def budget_for(self, region, scope):
        row = self.regions.get(region)
        return row.scopes.get(scope) if row is not None else None

    def tier_of(self, region):
        row = self.regions.get(region)
        return row.tier if row is not None else None


def _reject_duplicate_keys(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"{PATH}: duplicate JSON object key {key!r}")
        result[key] = value
    return result


def parse(data):
    """Parse the manifest into a :class:`BudgetTable`. ``None``/missing yields an empty table.

    Every structural problem, negative or non-integer budget, duplicate region/scope and low-tier value above
    :data:`LOW_DENSITY_MAX` raises :class:`ValueError` naming ``PATH`` (fail closed).
    """
    if data is None:
        return BudgetTable({})
    if isinstance(data, (bytes, bytearray)):
        data = data.decode("utf-8")
    try:
        table = json.loads(data, object_pairs_hook=_reject_duplicate_keys)
    except json.JSONDecodeError as error:
        raise ValueError(f"{PATH}: malformed JSON: {error}") from error
    if not isinstance(table, dict) or not isinstance(table.get("regions"), list):
        raise ValueError(f'{PATH}: expected an object with a "regions" list')
    regions = {}
    for number, row in enumerate(table["regions"], 1):
        where = f"{PATH}: region {number}"
        if not isinstance(row, dict):
            raise ValueError(f"{where}: must be an object with region, tier and pinned_budget")
        if set(row) != REGION_FIELDS:
            raise ValueError(f"{where}: exactly region, tier and pinned_budget are allowed")
        region, tier, budgets = row["region"], row["tier"], row["pinned_budget"]
        if not isinstance(region, str) or not REGION_ID.match(region):
            raise ValueError(f"{where}: region is a core/ or module/ placement region id")
        if tier not in TIERS:
            raise ValueError(f"{where}: tier must be {TIER_HIGH!r} or {TIER_LOW!r}")
        if not isinstance(budgets, dict) or not budgets:
            raise ValueError(f"{where} {region}: pinned_budget must be a non-empty "
                             "object of host:form_factor -> non-negative integer")
        scopes = {}
        for scope, limit in budgets.items():
            if not isinstance(scope, str) or not SCOPE.match(scope):
                raise ValueError(f"{where} {region}: scope {scope!r} must be host:compact or host:regular")
            # bool is a subclass of int but is not a budget.
            if isinstance(limit, bool) or not isinstance(limit, int) or limit < 0:
                raise ValueError(f"{where} {region} {scope}: pinned_budget must be a non-negative integer")
            if tier == TIER_LOW and limit > LOW_DENSITY_MAX:
                raise ValueError(
                    f"{where} {region} {scope}: a standalone-low-density pinned_budget is capped at "
                    f"{LOW_DENSITY_MAX}; move the region to {TIER_HIGH} only when it is a mature core surface")
            scopes[scope] = limit
        if region in regions:
            raise ValueError(f"{where}: region {region} is declared twice")
        regions[region] = RegionBudget(region, tier, scopes)
    return BudgetTable(regions)


def scope_pinned(defaults):
    """``{(region, "host:form_factor"): [Key, ...]}`` for every supported pinned default."""
    pinned = {}
    for key, default in defaults.items():
        if default.supported and default.default_visibility == "pinned":
            pinned.setdefault((key.region, f"{key.host}:{key.form_factor}"), []).append(key)
    return pinned


def pinned_totals(defaults):
    """``{(region, "host:form_factor"): count}`` of supported pinned defaults."""
    return {scope_key: len(keys) for scope_key, keys in scope_pinned(defaults).items()}


def _is_pinned(default):
    return default is not None and default.supported and default.default_visibility == "pinned"


def covered_entries(table, defaults):
    """``{(region, entry_id)}`` pinned entries the trusted-base budget objectively covers on Web.

    The Web projection facts are entry-level (one fact per registered entry), while budgets are per scope. An
    entry is covered only when every Web scope in which the merged catalog pins it is within the base budget;
    any over-capacity scope withholds the credit, so the host guard never credits an entry the capacity gate
    would block. Non-Web scopes do not participate in the Web host guard.
    """
    if table is None or not table.regions:
        return frozenset()
    totals = pinned_totals(defaults)
    pinned_by_entry = {}
    for key, default in defaults.items():
        if key.host != "web" or not _is_pinned(default):
            continue
        pinned_by_entry.setdefault((key.region, key.entry_id), []).append(key)
    covered = set()
    for pair, keys in pinned_by_entry.items():
        region, _entry = pair
        fits = True
        for key in keys:
            scope = f"{key.host}:{key.form_factor}"
            limit = table.budget_for(region, scope)
            if limit is None or totals.get((region, scope), 0) > limit:
                fits = False
                break
        if fits:
            covered.add(pair)
    return frozenset(covered)


def coverage_problems(table, defaults):
    """Completeness and truthfulness of the proposed table against one merged snapshot.

    Every region/scope that carries a pinned default must be declared and its count must not exceed the
    declared budget. This runs against the candidate (merged) table so a manifest that omits or under-counts a
    real pinned surface fails. A missing table (``None``) is not checked: repositories that have not adopted
    the contract keep the legacy rules.
    """
    if table is None or not table.regions:
        return []
    problems = []
    for (region, scope), keys in sorted(scope_pinned(defaults).items(), key=lambda item: item[0]):
        row = table.regions.get(region)
        count = len(keys)
        if row is None:
            problems.append(
                f"{PATH}: {region} has {count} pinned default(s) in {scope} but no region-budget entry; "
                "declare its tier and pinned_budget from the trusted baseline (#36134)")
            continue
        if scope not in row.scopes:
            problems.append(
                f"{PATH}: {region} does not declare {scope}, which has {count} pinned default(s); "
                "add the scope budget from the trusted baseline (#36134)")
            continue
        limit = row.scopes[scope]
        if count > limit:
            problems.append(
                f"{PATH}: {region} {scope}: {count} pinned entries exceed the declared pinned_budget {limit}; "
                "lower a pinned entry or correct the budget to the truthful baseline (#36134)")
    return problems


def excess_problems(table, before, after):
    """Precise over-budget lines against the **trusted-base** table.

    Compares the merged pinned total per scope to the base budget and names the entries this change newly made
    pinned (newly supported or promoted), so a net increase is attributed to the controls that caused it.
    """
    if table is None or not table.regions:
        return []
    problems = []
    for (region, scope), keys in sorted(scope_pinned(after).items(), key=lambda item: item[0]):
        limit = table.budget_for(region, scope)
        count = len(keys)
        if limit is None or count <= limit:
            continue
        involved = [key for key in sorted(keys) if not _is_pinned(before.get(key))]
        named = involved or sorted(keys)
        ids = ", ".join(key.entry_id for key in named)
        tier = table.tier_of(region)
        rule = ("one in, one out: lower another pinned entry before adding one"
                if tier == TIER_HIGH else
                f"keep the standalone-low-density total within its bounded cap of {LOW_DENSITY_MAX}")
        problems.append(
            f"{PATH}: {region} {scope}: merged {count} pinned entries exceed the trusted-base pinned_budget "
            f"{limit} ({rule}); new or promoted pinned entry/entries: {ids} (#36134)")
    return problems


def change_problems(before, after, merged_defaults=None):
    """Validate a base->head diff of the budget manifest.

    The trusted-base table is ``before`` and the proposed table is ``after`` (both :class:`BudgetTable`). The
    rules protect the contract from the same PR that relies on it:

    * a ``core-high-density`` region cannot be re-tiered to low, cannot lose a scope/row and its per-scope
      budget cannot rise (it may only stay or fall);
    * a ``standalone-low-density`` region stays within :data:`LOW_DENSITY_MAX` (enforced at parse) and may be
      promoted to high only without raising any existing scope budget;
    * a brand-new region is validated structurally by :func:`parse` and truthfully by
      :func:`coverage_problems`.

    When ``merged_defaults`` is the merged snapshot's ``{Key: parity.Default}`` map, the zero-free-slot rule
    is also enforced for newly declared high-density capacity: a brand-new high-density row, or a scope added
    to an existing high-density row, may declare only the pinned count the merged tree already carries. A larger
    positive budget would reserve unearned headroom for a later PR; together with :func:`coverage_problems`
    (which forbids ``count > limit``) this forces the declared limit to equal the merged count.
    """
    before_regions = before.regions if before is not None else {}
    after_regions = after.regions if after is not None else {}
    totals = pinned_totals(merged_defaults) if merged_defaults is not None else {}
    problems = []

    def headroom_problem(region, scope, limit, count):
        return (
            f"{PATH}: {region} {scope}: newly declared {TIER_HIGH} capacity sets pinned_budget {limit} but the "
            f"merged tree has {count} pinned default(s); a new high-density row or scope has zero free slots and "
            "must declare exactly the current pinned count, so no headroom can be reserved for a later change "
            "(#36134)")

    for region in sorted(set(before_regions) | set(after_regions)):
        old = before_regions.get(region)
        new = after_regions.get(region)
        if old is None:
            # A brand-new high-density row cannot pre-declare free slots; parse + coverage own its legality, and
            # the optional merged counts close the reserved-headroom gap.
            if merged_defaults is not None and new is not None and new.tier == TIER_HIGH:
                for scope, limit in sorted(new.scopes.items()):
                    count = totals.get((region, scope), 0)
                    if limit > count:
                        problems.append(headroom_problem(region, scope, limit, count))
            continue
        if new is None:
            if old.tier == TIER_HIGH:
                problems.append(
                    f"{PATH}: {region} is a {TIER_HIGH} region; its budget row cannot be removed while the "
                    "region is governed (remove or retire the pinned defaults first, in a separate owner-reviewed "
                    "change; #36134)")
            continue
        if old.tier == TIER_HIGH and new.tier != TIER_HIGH:
            problems.append(
                f"{PATH}: {region} is a {TIER_HIGH} region and cannot be re-tiered to {new.tier}; high-density "
                "capacity is locked to one-in-one-out (#36134)")
        for scope in sorted(set(old.scopes) | set(new.scopes)):
            old_limit = old.scopes.get(scope)
            new_limit = new.scopes.get(scope)
            if old_limit is not None and new_limit is None:
                if old.tier == TIER_HIGH:
                    problems.append(
                        f"{PATH}: {region} {scope}: a {TIER_HIGH} scope budget cannot be removed (#36134)")
                continue
            if old_limit is None or new_limit is None:
                # A scope newly added to a row that is high-density in the proposed tier has the same
                # zero-free-slot rule as a new row. Keying off the target tier also covers a
                # low->high promotion that adds a previously missing scope in the same change (#36134 P2).
                if (old_limit is None and new_limit is not None and new.tier == TIER_HIGH
                        and merged_defaults is not None):
                    count = totals.get((region, scope), 0)
                    if new_limit > count:
                        problems.append(headroom_problem(region, scope, new_limit, count))
                continue
            if old.tier == TIER_HIGH and new_limit > old_limit:
                problems.append(
                    f"{PATH}: {region} {scope}: {TIER_HIGH} pinned_budget cannot rise {old_limit} -> {new_limit}; "
                    "the baseline is frozen at the existing pinned count (one in, one out; #36134)")
            elif old.tier == TIER_LOW and new.tier == TIER_HIGH and new_limit > old_limit:
                problems.append(
                    f"{PATH}: {region} {scope}: promoting a {TIER_LOW} region to {TIER_HIGH} cannot raise its "
                    f"pinned_budget {old_limit} -> {new_limit}; freeze the current capacity (#36134)")
    return problems


def changes(before, after):
    """One line per region the change adds, changes or removes, for the checker to print."""
    before_regions = before.regions if before is not None else {}
    after_regions = after.regions if after is not None else {}
    lines = []
    for region in sorted(set(before_regions) | set(after_regions)):
        old, new = before_regions.get(region), after_regions.get(region)
        if old == new:
            continue
        if old is None:
            lines.append(f"region budget added: {region} ({new.tier}) {new.scopes}")
        elif new is None:
            lines.append(f"region budget removed: {region} ({old.tier}) {old.scopes}")
        else:
            lines.append(f"region budget changed: {region} {old.tier} -> {new.tier} {old.scopes} -> {new.scopes}")
    return lines
