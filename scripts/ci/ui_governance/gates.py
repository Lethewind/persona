"""Parent gates: a region or entry may declare a switch that currently keeps it hidden.

A managed placement normally starts hidden (policy.failures). When its whole region (or one entry) belongs to a
parent gate that is **provably off by default**, the gate's new sub-placements may declare their target visibility
(``more`` or ``pinned``) without another exception row. The gate's default state is never taken from the change
under review: feature stages are read from the trusted Git base's ``spec/features.yaml`` (``dev``/``beta`` are off on
the default ``stable`` channel; ``stable``/``deprecated`` ship on; ``removed`` ships on only when
``removed.graduated`` is true, while ``removed.graduated: false`` is a withdrawal that never graduated and stays off),
and opt-in modules are read from the trusted
``modapi.OptInModules`` list. A PR cannot add a fake feature to its own copy of features.yaml and claim it is off.

When a gate graduates (its stage moves to an on state, its id disappears, or its binding is removed), the
``graduation`` findings enumerate every still-visible entry under it so the exposure cannot silently become default.

See docs/architecture/core-ui-governance.md, "Parent gates" (#36134).
"""
from __future__ import annotations

import json
import re
from typing import NamedTuple

from .lexical import source_without_comments
from .parity import Key

PATH = "spec/ui-governance/parent-gates.json"
FEATURES_PATH = "spec/features.yaml"
# The trusted opt-in module authority (docs/architecture/core-and-modules.md, "The switch"); kept in sync with
# module manifests by scripts/test/test_module_schema.py. Read from the Git base, never from the change.
MODAPI_PATH = "server/internal/modapi/modapi.go"

# Stages that are off for a fresh manager on the default stable channel (docs/architecture/feature-channels.md).
# stable and deprecated ship on. A removed feature is on only when its removed.graduated flag is true; an explicit
# false is a withdrawal that never graduated and stays off, and a missing/malformed flag cannot prove it off.
OFF_STAGES = frozenset({"dev", "beta"})
ON_STAGES = frozenset({"stable", "deprecated"})

REGION_ID = re.compile(r"^(?:core|module)/[a-z0-9][a-z0-9./_-]*$")
FEATURE_ID = re.compile(r"^[a-z][a-z0-9_]*$")
MODULE_ID = re.compile(r"^[a-z][a-z0-9-]*$")
GATE_STRING = re.compile(r"^(feature|module):([a-z0-9][a-z0-9_-]*)$")
# features.yaml lists entries as "  - id: <id>" and their stage as "    stage: <stage>". The registry's format check
# owns the schema; this small line reader avoids a YAML dependency in the sparse CI guard.
FEATURE_ID_LINE = re.compile(r"^ {2}-\s+id:\s*([A-Za-z0-9_-]+)\s*(?:#.*)?$")
STAGE_LINE = re.compile(r"^ {4}stage:\s*([a-z]+)\s*(?:#.*)?$")
# A removed entry carries "    removed: {graduated: true}" inline (the tree's shape) or the equivalent nested block
# "    removed:\n      graduated: false". Only an explicit boolean is trusted; anything else stays unclassified.
REMOVED_KEY_LINE = re.compile(r"^ {4}removed:\s*(.*?)\s*$")
GRADUATED_INLINE = re.compile(r"\bgraduated:\s*(true|false)\b")
GRADUATED_NESTED_LINE = re.compile(r"^ {6}graduated:\s*(true|false)\s*(?:#.*)?$")
OPT_IN_BLOCK = re.compile(r"func\s+OptInModules\s*\(\s*\)\s*\[\]string\s*\{(.*?)\}", re.S)
STRING_LITERAL = re.compile(r'"([^"]+)"')


class Gate(NamedTuple):
    kind: str  # "feature" | "module"
    id: str

    def __str__(self):
        return f"{self.kind}:{self.id}"


class Binding(NamedTuple):
    region: str
    entry: str | None  # None means the whole region
    gate: Gate

    @property
    def pair(self):
        return self.region, self.entry or ""


class Graduation(NamedTuple):
    binding: Binding
    reason: str


def parse_gate(value):
    """Accept "feature:side_workspace" or {"kind": "feature", "id": "side_workspace"}."""
    if isinstance(value, str):
        match = GATE_STRING.match(value)
        if not match:
            raise ValueError(f'{PATH}: parent_gate must be "feature:<id>" or "module:<id>"')
        kind, gate_id = match.groups()
    elif isinstance(value, dict):
        kind, gate_id = value.get("kind"), value.get("id")
        if kind not in ("feature", "module") or not isinstance(gate_id, str):
            raise ValueError(f'{PATH}: parent_gate needs kind "feature" or "module" and a string id')
    else:
        raise ValueError(f"{PATH}: parent_gate must be a string or an object with kind and id")
    pattern = FEATURE_ID if kind == "feature" else MODULE_ID
    if not isinstance(gate_id, str) or not pattern.match(gate_id):
        raise ValueError(f"{PATH}: {kind} gate id {gate_id!r} is not a valid {kind} id")
    return Gate(kind, gate_id)


def parse(data):
    """The manifest's bindings list. Returns a list of Binding; {} / missing data yields []."""
    if data is None:
        return []
    table = json.loads(data.decode("utf-8") if isinstance(data, bytes) else data)
    rows = table.get("gates") if isinstance(table, dict) else None
    if not isinstance(rows, list):
        raise ValueError(f'{PATH}: expected an object with a "gates" list')
    bindings = []
    seen = set()
    for number, row in enumerate(rows, 1):
        where = f"{PATH}: gate {number}"
        if not isinstance(row, dict) or "region" not in row or "parent_gate" not in row:
            raise ValueError(f"{where}: needs region and parent_gate (optional entry)")
        if set(row) - {"region", "entry", "parent_gate"}:
            raise ValueError(f"{where}: only region, entry and parent_gate are allowed")
        region, parent = row["region"], row["parent_gate"]
        entry = row.get("entry")
        if not isinstance(region, str) or not REGION_ID.match(region):
            raise ValueError(f"{where}: region is a core/ or module/ placement region id")
        if entry is not None and (not isinstance(entry, str) or not REGION_ID.match(entry)):
            raise ValueError(f"{where}: entry is a core/ or module/ placement id")
        gate = parse_gate(parent)
        binding = Binding(region, entry, gate)
        if binding.pair in seen:
            raise ValueError(f"{where}: {region}" + (f" {entry}" if entry else " (whole region)") + " is bound twice")
        seen.add(binding.pair)
        bindings.append(binding)
    return bindings


def feature_stages(data):
    """{feature id: stage} from spec/features.yaml text. The format check guarantees the two-line shape."""
    if data is None:
        return {}
    text = data.decode("utf-8") if isinstance(data, bytes) else data
    stages = {}
    current = None
    for line in text.splitlines():
        if match := FEATURE_ID_LINE.match(line):
            current = match.group(1)
        elif match := STAGE_LINE.match(line):
            if current is not None:
                stages[current] = match.group(1)
    return stages


def strip_yaml_comment(line):
    """Remove a trailing YAML ``#`` comment while respecting quoted scalars.

    A ``#`` starts a comment only at column 0 or when preceded by whitespace (the YAML rule); a ``#`` inside a
    single- or double-quoted scalar is literal. The sparse gate reader needs this so a comment such as
    ``removed: # graduated: false`` cannot be mistaken for the value and hide the real nested ``graduated: true``.
    """
    in_single = in_double = False
    escaped = False
    index = 0
    while index < len(line):
        char = line[index]
        if in_double:
            if escaped:
                escaped = False
            elif char == "\\":
                escaped = True
            elif char == '"':
                in_double = False
        elif in_single:
            if char == "'":
                # YAML escapes an apostrophe inside single quotes by doubling it.
                if index + 1 < len(line) and line[index + 1] == "'":
                    index += 2
                    continue
                in_single = False
        elif char == '"':
            in_double = True
        elif char == "'":
            in_single = True
        elif char == "#" and (index == 0 or line[index - 1].isspace()):
            return line[:index]
        index += 1
    return line


def feature_removed_graduated(data):
    """{feature id: bool} for ``stage: removed`` entries with an explicit boolean ``removed.graduated``.

    Only well-formed ``true``/``false`` values are recorded. A missing ``removed`` block, a missing ``graduated`` key
    or a non-boolean value is absent from the map, so :func:`gate_state` fails closed instead of guessing. The
    registry's format check owns full YAML validation; this sparse reader supports the inline flow mapping the tree
    uses (``removed: {graduated: true}``) and the equivalent nested block form.
    """
    if data is None:
        return {}
    text = data.decode("utf-8") if isinstance(data, bytes) else data
    flags = {}
    current = None
    nested_removed = False
    for raw_line in text.splitlines():
        # Drop trailing YAML comments first (quote-aware): a decoy "graduated: false" in a comment must not be read
        # as the real flag, and must not prevent the nested block value from being seen.
        line = strip_yaml_comment(raw_line)
        if match := FEATURE_ID_LINE.match(line):
            current = match.group(1)
            nested_removed = False
            continue
        if current is None:
            continue
        removed_match = REMOVED_KEY_LINE.match(line)
        if removed_match:
            rest = removed_match.group(1)
            nested_removed = False
            inline = GRADUATED_INLINE.search(rest)
            if inline:
                flags[current] = inline.group(1) == "true"
            elif rest.strip() == "":
                # Block form:
                #     removed:
                #       graduated: false
                nested_removed = True
            continue
        if nested_removed:
            if line.startswith("    ") and not line.startswith("      "):
                # A sibling field at the entry's four-space indent closes the removed block.
                nested_removed = False
            elif match := GRADUATED_NESTED_LINE.match(line):
                flags[current] = match.group(1) == "true"
                nested_removed = False
    return flags


def opt_in_modules(data):
    """The trusted module ids OptInModules() returns; {} when the Go source is absent or unreadable."""
    if data is None:
        return frozenset()
    text = data.decode("utf-8") if isinstance(data, bytes) else data
    # Drop // and /* */ comments first so a commented-out OptInModules cannot be read as the authority. The shared
    # lexer keeps quoted strings (double quotes, raw backtick literals) intact, including // or /* inside them.
    clean = source_without_comments(text)
    match = OPT_IN_BLOCK.search(clean)
    if not match:
        return frozenset()
    return frozenset(STRING_LITERAL.findall(match.group(1)))


def gate_state(gate, stages, opt_in, removed=None):
    """Classify a gate against trusted base facts.

    Returns ("off", detail) only when the gate is objectively default-off; ("on", detail) when it is known to ship
    on; ("unknown", detail) when the trusted facts cannot prove it off (fail closed).
    """
    if gate.kind == "feature":
        stage = stages.get(gate.id)
        if stage is None:
            return "unknown", f'feature "{gate.id}" is absent from the trusted base {FEATURES_PATH}'
        if stage in OFF_STAGES:
            return "off", f"stage {stage}"
        if stage in ON_STAGES:
            return "on", f"stage {stage} ships on by default"
        if stage == "removed":
            graduated = (removed or {}).get(gate.id)
            if graduated is True:
                return "on", "stage removed with removed.graduated: true (the feature graduated and stayed on)"
            if graduated is False:
                return "off", "stage removed with removed.graduated: false (the withdrawal never graduated)"
            return "unknown", (
                f'feature "{gate.id}" is stage removed but the trusted base {FEATURES_PATH} has no explicit '
                "removed.graduated true/false; a removed gate must prove whether it stayed on")
        # Any other stage is not a known default-off stage; the feature registry's enum makes this unreachable for
        # valid manifests, and treating it as on refuses the gate rather than assuming it is off.
        return "on", f"stage {stage} is not a default-off stage"
    if gate.id in opt_in:
        return "off", "an opt-in module (manifest default off)"
    if not opt_in:
        return "unknown", f"the trusted {MODAPI_PATH} opt-in module list could not be read"
    return "on", f'module "{gate.id}" is not in the trusted opt-in list, so it is on by default'


class Evaluation(NamedTuple):
    # Region ids and (region, entry) pairs whose new non-hidden defaults are allowed by a trusted-off gate.
    regions: frozenset
    entries: frozenset
    problems: list
    graduations: list
    # (region, entry-or-"") -> "kind:id" for every allowed binding, for callers that label facts.
    gate_names: dict = None  # type: ignore[assignment]

    def gate_name(self, region, entry):
        return (getattr(self, "gate_names", None) or {}).get((region, entry or ""))


def evaluate(before, after, base_stages, after_stages, base_opt_in, after_opt_in,
             base_removed=None, after_removed=None):
    """Resolve the candidate bindings against the trusted base and detect off->on/unbound transitions.

    ``before``/``after`` are parsed binding lists from the base and merged manifests. Gate state for the allow rule
    comes from the base facts only; the after facts exist solely to notice a graduation inside this change.
    """
    problems = []
    regions, entries, gate_names = set(), set(), {}
    for binding in after:
        state, detail = gate_state(binding.gate, base_stages, base_opt_in, base_removed)
        if state == "off":
            gate_names[binding.pair] = str(binding.gate)
            if binding.entry is None:
                regions.add(binding.region)
            else:
                entries.add((binding.region, binding.entry))
        elif state == "on":
            problems.append(
                f"{PATH}: {binding.region}" + (f" {binding.entry}" if binding.entry else " (whole region)")
                + f' declares parent_gate {binding.gate}, but {detail}; a gate that is on by default cannot justify '
                "a non-hidden default (keep the entry hidden, or keep a pinned default within the trusted-base "
                "region pinned_budget; #36134)")
        else:
            problems.append(
                f"{PATH}: {binding.region}" + (f" {binding.entry}" if binding.entry else " (whole region)")
                + f" declares parent_gate {binding.gate}, but {detail}; parent gates must be verifiably default-off "
                "in the trusted Git base (fail closed)")

    graduations = []
    after_by_pair = {binding.pair: binding for binding in after}
    seen_events = set()

    def add_graduation(binding, reason):
        event = Graduation(binding, reason)
        marker = (binding.pair, reason)
        if marker not in seen_events:
            seen_events.add(marker)
            graduations.append(event)

    # 1. Stage/module state transitions for every gate the manifests reference on either side. A feature that is off
    #    in the base and on (or unknowable) in the merge graduates, even when the binding itself is new in the same
    #    change: otherwise a simultaneous "add pinned entry + flip stable" would bypass the gate.
    referenced = {}
    for binding in (*before, *after):
        referenced.setdefault(str(binding.gate), binding.gate)
    for gate in referenced.values():
        base_state, base_detail = gate_state(gate, base_stages, base_opt_in, base_removed)
        if base_state != "off":
            continue
        after_state, after_detail = gate_state(gate, after_stages, after_opt_in, after_removed)
        if after_state == "off":
            continue
        reason = f"parent gate {gate} graduated from {base_detail} to {after_detail}"
        for binding in (*before, *after):
            if binding.gate == gate:
                add_graduation(binding, reason)

    # 2. A binding the change removes un-gates its region/entry even when the switch itself stays off.
    for binding in before:
        if binding.pair not in after_by_pair:
            state, detail = gate_state(binding.gate, base_stages, base_opt_in, base_removed)
            if state == "off":
                add_graduation(binding, f"parent_gate {binding.gate} binding was removed while {detail}")
    return Evaluation(frozenset(regions), frozenset(entries), problems, graduations, gate_names)


def is_gated(key, evaluation):
    return key.region in evaluation.regions or (key.region, key.entry_id) in evaluation.entries


def graduation_failures(graduations, defaults, budgets=None):
    """One unified exposure-gate line per non-hidden entry under a graduating/unbound binding.

    ``defaults`` is the merged snapshot's ``{Key: parity.Default}``. The check is intentionally exhaustive: every
    entry with a non-hidden default under the affected region (or exact entry) is named, so a graduation cannot quietly
    promote a whole region's exposure.

    ``budgets`` is the **trusted-base** ``budgets.BudgetTable``. A ``pinned`` entry is exempt when the whole
    region/scope's merged pinned total fits the base budget (a standalone region's slot or a high-density swap); an
    over-budget graduation still emits the line and is blocked. ``more`` is never covered by a pinned budget, so it
    must be lowered to hidden.
    """
    totals = None
    if budgets is not None:
        from .budgets import pinned_totals  # local import: budgets imports parity only
        totals = pinned_totals(defaults)
    lines = []
    for event in graduations:
        binding = event.binding
        for key in sorted(defaults):
            if key.region != binding.region:
                continue
            if binding.entry is not None and key.entry_id != binding.entry:
                continue
            default = defaults[key]
            if not default.supported or default.default_visibility is None:
                continue
            if default.default_visibility == "hidden":
                continue
            if (budgets is not None and default.default_visibility == "pinned"):
                scope = f"{key.host}:{key.form_factor}"
                limit = budgets.budget_for(key.region, scope)
                if limit is not None and totals.get((key.region, scope), 0) <= limit:
                    continue
            lines.append(
                f"{key} is {default.default_visibility} by default under a parent gate that is no longer "
                f"default-off: {event.reason}. The graduation exposure gate requires an explicit owner decision "
                "(lower the default to hidden, or keep a pinned default within the trusted-base region pinned_budget; "
                "#36134)")
    return lines


def _conflict_sentinel():
    # changed_ratchets imports this package at module load, so resolve its merge sentinel lazily.
    import changed_ratchets  # scripts/ci is on sys.path for the runners and tests
    return changed_ratchets.CONFLICT


def context_from_change(change):
    """Read both manifests and the trusted feature/module facts for one Change.

    Returns ``(base_bindings, after_bindings, base_stages, after_stages, base_opt_in, after_opt_in)``. Missing files
    are empty, which keeps synthetic repositories and older bases working. A merge conflict on a gate input is an
    error the caller reports; it never reads as an off gate.
    """
    repo = change.repo
    base_blobs = repo.blobs(change.base, [FEATURES_PATH, MODAPI_PATH, PATH])
    base_features = feature_stages(base_blobs.get(FEATURES_PATH))
    base_removed = feature_removed_graduated(base_blobs.get(FEATURES_PATH))
    base_modules = opt_in_modules(base_blobs.get(MODAPI_PATH))
    base_bindings = parse(base_blobs.get(PATH))

    merged = change.as_merged([FEATURES_PATH, MODAPI_PATH, PATH])
    conflict = _conflict_sentinel()
    feature_data = merged.get(FEATURES_PATH)
    module_data = merged.get(MODAPI_PATH)
    gates_data = merged.get(PATH)
    if any(data is conflict for data in (feature_data, module_data, gates_data)):
        raise ValueError("parent gate input conflicts with the base; resolve the merge conflict and retry")
    after_features = feature_stages(feature_data)
    after_removed = feature_removed_graduated(feature_data)
    after_modules = opt_in_modules(module_data)
    after_bindings = parse(gates_data)
    return (base_bindings, after_bindings, base_features, after_features, base_modules, after_modules,
            base_removed, after_removed)
