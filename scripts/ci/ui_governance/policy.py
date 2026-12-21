"""Compare effective defaults, never the order or spelling of the declarations that produced them."""
from . import budgets
from .parity import UNSUPPORTED, VISIBILITIES


def _scope(key):
    return f"{key.host}:{key.form_factor}"


def _budget_allows(table, totals, key, new):
    """Whether the trusted-base region budget admits this pinned default in the merged tree."""
    if table is None or new.default_visibility != "pinned":
        return False
    limit = table.budget_for(key.region, _scope(key))
    if limit is None:
        return False
    return totals.get((key.region, _scope(key)), 0) <= limit


def _budget_governed(table, key):
    return table is not None and table.budget_for(key.region, _scope(key)) is not None


def failures(before, after, gated=None, budget_table=None):
    """``gated`` is a ``gates.Evaluation`` (or any object with ``regions`` and ``entries`` sets) describing region/entry
    bindings whose parent gate is objectively off by default in the trusted base. A newly supported entry under such a
    gate may start at any non-hidden value the catalog declares; the graduation transition is checked separately.

    ``budget_table`` is the trusted-base ``budgets.BudgetTable``. It admits a ``pinned`` default when the merged
    region/scope total stays within the budget: a standalone region with a free slot or a high-density region that
    swapped one pinned entry out for another. A budgeted scope that is over capacity is reported once by
    :func:`budgets.excess_problems`; the per-key generic message is suppressed there so the capacity line is the
    authoritative finding. ``protected`` rules are never relaxed by any of these channels.
    """
    gated_regions = getattr(gated, "regions", frozenset()) or frozenset()
    gated_entries = getattr(gated, "entries", frozenset()) or frozenset()
    totals = budgets.pinned_totals(after) if budget_table is not None else {}
    problems = []
    for key in sorted(before.keys() | after.keys()):
        old, new = before.get(key, UNSUPPORTED), after.get(key, UNSUPPORTED)
        if old == new:
            continue
        if old.protected:
            if not new.supported or not new.protected:
                problems.append(f"{key} loses a protected entry or its protection")
            elif old.default_visibility != new.default_visibility:
                problems.append(f"{key} changes a protected default: {old.default_visibility} -> {new.default_visibility}")
        elif not new.supported or new.default_visibility is None:
            continue
        elif not old.supported:
            gate_ok = key.region in gated_regions or (key.region, key.entry_id) in gated_entries
            budget_ok = _budget_allows(budget_table, totals, key, new)
            if new.default_visibility != "hidden" and not (gate_ok or budget_ok):
                # A budget-declared pinned scope over capacity is explained by the precise excess line below.
                if not (new.default_visibility == "pinned" and _budget_governed(budget_table, key)):
                    problems.append(f"{key} is newly supported: default must be hidden, not {new.default_visibility}")
        elif VISIBILITIES.index(new.default_visibility) > VISIBILITIES.index(old.default_visibility):
            if new.default_visibility == "pinned" and _budget_governed(budget_table, key):
                # Within budget the promotion is objectively admitted; over budget the excess line reports it.
                continue
            problems.append(f"{key} increases exposure: {old.default_visibility} -> {new.default_visibility}")
    if budget_table is not None:
        problems.extend(budgets.excess_problems(budget_table, before, after))
    return problems
