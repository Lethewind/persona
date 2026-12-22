"""schema/wire (#9117, #7891 stage 5): the generated hub wire types match their schemas, and every sample the shared
fixtures hold for them is exactly what the schema describes.

    python3 scripts/test/test_wire_schema.py

The generator's --check covers all generated files (schema/extension and schema/wire), so nobody can edit one by hand.
A sample must name no field the schema lacks, at any depth, and miss no required one: a generated client type would
otherwise drop it or fail on it, changing the bytes it writes back. Every definition is reached by some sample.
"""

import functools
import importlib.util
import json
import os
import re
import subprocess
import sys
import unittest
from pathlib import Path

IMPLEMENTATION_ROOT = Path(__file__).resolve().parents[2]


def _source_root():
    configured = os.environ.get("PERSONA_CI_SOURCE_ROOT")
    if configured:
        if not Path(configured).is_absolute():
            raise ValueError("PERSONA_CI_SOURCE_ROOT must be absolute")
        return Path(configured)
    return IMPLEMENTATION_ROOT


ROOT = _source_root()
WIRE = ROOT / "schema" / "wire"
FIXTURES = ROOT / "spec" / "fixtures"
GENERATOR = IMPLEMENTATION_ROOT / "scripts" / "gen" / "extension_schema.py"

spec = importlib.util.spec_from_file_location("test_extension_schema", IMPLEMENTATION_ROOT / "scripts/test/test_extension_schema.py")
ext = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ext)


def cases(name):
    return json.loads((FIXTURES / name).read_text())["cases"]


def recent_setups():
    """(definition, sample) of every setup in recents/recent_setups.json."""
    for c in cases("recents/recent_setups.json"):
        i, e = c.get("input", {}), c.get("expected", {})
        for key in ("before", "entries"):
            for s in i.get(key, []):
                yield "RecentSetup", f"{c['name']}.input.{key}", s
        if "setup" in i:
            yield "RecentSetup", f"{c['name']}.input.setup", i["setup"]
        for s in e.get("after", []):
            yield "RecentSetup", f"{c['name']}.expected.after", s


def domain_cases(domain):
    """(where, case) of every case in spec/fixtures/<domain>/*.json."""
    for path in sorted((FIXTURES / domain).glob("*.json")):
        for c in cases(f"{domain}/{path.name}"):
            yield f"{domain}/{path.name} {c['name']}", c


def todo_views():
    """(definition, sample) of every view todo-view expects, every counts and places todo-counts expects, every
    timeline, result and recap todo-rounds expects with what the item route carries of them, every answer and
    reply todo-asks holds, and every decision push's todo todo-push expects."""
    for where, c in domain_cases("todo-view"):
        view = c["expected"]["view"]
        yield "TodoSummary", f"{where}.expected.view", view
        if line := view.get("line"):
            # Verify the present producer's vocabulary. A consumer can still read a newer, unknown line or argument.
            yield "TodoLineKey", f"{where}.expected.view.line.key", line["key"]
            for key in line.get("args", {}):
                yield "TodoLineArg", f"{where}.expected.view.line.args", key
    for where, c in domain_cases("todo-counts"):
        yield "TodoCounts", f"{where}.expected.counts", c["expected"]["counts"]
        yield "TodoPlaces", f"{where}.expected.places", c["expected"]["places"]
    for where, c in domain_cases("todo-rounds"):
        e = c["expected"]
        yield "TodoTimeline", f"{where}.expected.timeline", e["timeline"]
        for i, r in enumerate(e.get("results", [])):
            yield "TodoResult", f"{where}.expected.results[{i}]", r
        if "recap" in e:
            yield "TodoRecap", f"{where}.expected.recap", e["recap"]
        yield "TodoItemDetail", f"{where} (the item route's)", item_detail(e)
    for where, c in domain_cases("todo-push"):
        yield "TodoDecidePush", f"{where}.expected.todo", c["expected"]["todo"]
    for where, c in domain_cases("todo-asks"):
        yield "TodoAskAnswer", f"{where}.input.answer", c["input"]["answer"]
        if "answered" in c["expected"]:
            yield "TodoAskAnswered", f"{where}.expected.answered", c["expected"]["answered"]
    # What the owner's close replies say the task's Agent still runs (#25811), sampled with the Core Task contracts.
    yield from task_contracts("todo-view")


def item_detail(expected):
    """What GET /api/v1/todos/{id} carries beside the row for a todo-rounds case (#10465): the rounds the paper shows
    (the case's latest), how many there are, its recap and results."""
    rounds = expected["timeline"]["rounds"]
    detail = {"rounds": [r for r in rounds if r["id"] in expected.get("latest", [])], "rounds_total": len(rounds)}
    for key in ("recap", "results"):
        if key in expected:
            detail[key] = expected[key]
    return detail


def counts_views():
    """(definition, sample) of every view counts/view_samples.json expects (#15512), and of every view a device keeps
    or gets in counts/views.json (#15893)."""
    for c in cases("counts/view_samples.json"):
        yield "CountsView", f"counts/view_samples.json {c['name']}.expected.view", c["expected"]["view"]
    for c in cases("counts/views.json"):
        where = f"counts/views.json {c['name']}"
        for part in ("given", "then"):
            for i, k in enumerate(c[part]["kept"]):
                yield "CountsView", f"{where}.{part}.kept[{i}].view", k["view"]
        if "view" in c["when"]:
            yield "CountsView", f"{where}.when.view", c["when"]["view"]


def conversation_trays():
    """(definition, sample) of every tray spec/fixtures/entries expects (#25810), and of every whole tray in
    entries/tray/views.json."""
    for name in ("entries/cases.json", "entries/tray/cases.json"):
        for c in cases(name):
            yield "ConversationTrayEntries", f"{name} {c['name']}.expected.tray", c["expected"]["tray"]
    for c in cases("entries/tray/views.json"):
        yield "ConversationTray", f"entries/tray/views.json {c['name']}.view", c["view"]


def inbox_sources():
    """Stored-source facts and source filter options."""
    for where, c in domain_cases("inbox-sources"):
        if stored := c["input"].get("stored_sources"):
            yield "InboxStoredSources", f"{where}.input.stored_sources", stored
        for option in c["input"].get("source_options", []):
            yield "InboxSourceChoice", f"{where}.input.source_options", option


def inbox_offers():
    """(definition, sample) of every item, suggestion and hand-off offer inbox-offers expects (#19151)."""
    for where, c in domain_cases("inbox-offers"):
        e = c["expected"]
        if "handoff" in e:
            yield "InboxHandoffOffers", f"{where}.expected.handoff", e["handoff"]
        elif "actions" in e["offers"]:
            yield "InboxSuggestionOffers", f"{where}.expected.offers", e["offers"]
        else:
            yield "InboxItemOffers", f"{where}.expected.offers", e["offers"]
            for key, offered in e["offers"].items():
                yield "InboxOffered", f"{where}.expected.offers.{key}", offered


def card_actions():
    """(definition, sample) of every card the shared card-actions table expects (#24104)."""
    for where, c in domain_cases("card-actions"):
        yield "PendingCard", f"{where}.expected", c["expected"]


def wire_ids():
    """(definition, sample) of every ID and AgentRef in ids/ids.json."""
    for where, c in domain_cases("ids"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def agent_views():
    """(definition, sample) of every session's view agent-view expects (#15397)."""
    for where, c in domain_cases("agent-view"):
        for i, v in enumerate(c["expected"]["views"]):
            yield "AgentView", f"{where}.expected.views[{i}] {v['id']}", v["view"]


def todo_waits():
    """(definition, sample) of every waiting reason todo-wait expects (#16168)."""
    for where, c in domain_cases("todo-wait"):
        wait = c["expected"].get("wait")
        if wait is not None:
            yield "TodoWait", f"{where}.expected.wait", wait
    for where, c in domain_cases("todo-board"):
        for row in c["expected"].get("list", {}).get("todos", []):
            if "primary_wait" in row:
                yield "TodoPrimaryWait", f"{where}.{row['id']}.primary_wait", row["primary_wait"]


def todo_boards():
    """Current manager and hub responses. The future-enum input is tested by consumers."""
    for where, c in domain_cases("todo-board"):
        expected = c["expected"]
        if att := expected.get("owner_attestation"):
            yield "TodoOwnerAttestation", f"{where}.owner_attestation", att
        if "list" not in expected:
            continue
        replies = {"merged": expected["list"], **c["input"].get("managers", {})}
        for name, reply in replies.items():
            for definition, keys in [
                ("TodoBoardRead", ("board", "shared_blockers", "closed_cursors", "count_revision",
                                   "count_revisions_by_manager", "settings_revisions_by_manager")),
                ("TodoReadMetadata", ("settings_revision", "todo_contract")),
            ]:
                yield definition, f"{where}.{name}", {k: reply[k] for k in keys if k in reply}
            for row in reply["todos"]:
                for key, definition in (("child_summary", "TodoChildSummary"), ("repo_gate", "RepoGate")):
                    if key in row:
                        yield definition, f"{where}.{row['id']}.{key}", row[key]
                for blocker in row.get("active_blockers", []):
                    yield "TodoActiveBlocker", f"{where}.{row['id']}.active_blockers", blocker
        if page := expected.get("page"):
            yield "TodoPageMetadata", f"{where}.page", {k: v for k, v in page.items() if k != "todos"}
            cursor = expected["list"]["closed_cursors"]["assistant"]
            yield "TodoClosedWindow", f"{where}.window", {"closed_" + k: v for k, v in cursor.items()}
        for key, definition in (("decision_groups", "TodoDecisionGroupsResponse"), ("write", "TodoWriteDelta")):
            if key in expected:
                yield definition, f"{where}.{key}", expected[key]


def todo_external_runs():
    """(definition, sample) of every external run todo-external-run expects (#16160)."""
    for where, c in domain_cases("todo-external-run"):
        run = c["expected"].get("run")
        if run is not None:
            yield "TodoExternalRun", f"{where}.expected.run", run


def task_contracts(schema):
    """Flat task lists, waiting reasons and external run observations for Core Task (#19908), and what its owner-close
    replies say still runs (todo-view's TodoStillRunning, #25811)."""
    for where, c in domain_cases("task-contracts"):
        if c["schema"] == schema:
            yield c["expected"]["definition"], where, c["expected"]["value"]


def capabilities_catalogs():
    """Catalog and detail samples for the assistant's Capabilities API."""
    for where, c in domain_cases("capabilities-catalog"):
        for key, name in (("catalog", "CapabilityCatalog"), ("detail", "CapabilityDetail")):
            if key in c["expected"]:
                yield name, f"{where}.expected.{key}", c["expected"][key]


def integrations_projections():
    """Catalog and detail samples for the owning assistant's Integrations API."""
    for where, c in domain_cases("integrations-projection"):
        for key, name in (("catalog", "IntegrationCatalog"), ("detail", "IntegrationDetail")):
            if key in c["expected"]:
                yield name, f"{where}.expected.{key}", c["expected"][key]


def machine_handoffs():
    """Request and stored feed job shapes."""
    for where, c in domain_cases("machine-handoff"):
        yield "MachineHandoffRequest", f"{where}.input.request", c["input"]["request"]
        yield "MachineHandoffJob", f"{where}.expected.job", c["expected"]["job"]


def model_inheritance():
    fixture = json.loads((FIXTURES / "model-inheritance/catalogs.json").read_text())
    catalog = fixture["inheritance"]
    yield "ModelInheritanceCatalog", "catalog", {
        key: catalog[key] for key in ("layout_version", "overrides_revision", "counts")
    }
    for row in catalog["purposes"]:
        yield "ModelPurposeInheritance", row["id"], row["inheritance"]
    yield "ModelPurposeInheritance", "purpose detail", fixture["detail"]["purpose"]["inheritance"]
    commands = json.loads((FIXTURES / "model-inheritance/commands.json").read_text())
    for definition, samples in commands.items():
        for i, sample in enumerate(samples):
            yield definition, f"commands.json {definition}[{i}]", sample


def model_switch_all():
    commands = json.loads((FIXTURES / "model-switch-all/commands.json").read_text())
    for definition, samples in commands.items():
        for i, sample in enumerate(samples):
            yield definition, f"model-switch-all/commands.json {definition}[{i}]", sample


def plan_permissions():
    """(definition, sample) of every plan permission review plan-permissions pins (#35900)."""
    for where, c in domain_cases("plan-permissions"):
        review = c["expected"]["review"]
        yield "PlanPermissionReview", f"{where}.expected.review", review
        for i, preview in enumerate(review["permissions"]):
            yield "TaskPermissionPreview", f"{where}.expected.review.permissions[{i}]", preview


def plan_starts():
    """(definition, sample) of every open-plan start presentation plan-start expects (#17853)."""
    for where, c in domain_cases("plan-start"):
        yield "PlanStartView", f"{where}.expected.start", c["expected"]["start"]
        if "covered_by" in c["expected"]:
            yield "PlanTaskCoveredBy", f"{where}.expected.covered_by", c["expected"]["covered_by"]


def prompt_caches():
    """(definition, sample) of every session's prompt cache prompt-cache replays (#18249)."""
    for where, c in domain_cases("prompt-cache"):
        yield "PromptCache", f"{where}.input.prompt_cache", c["input"]["prompt_cache"]


def plan_snapshots():
    """(definition, sample) of every plan plan-snapshot expects a plan call's result to carry (#29553)."""
    for where, c in domain_cases("plan-snapshot"):
        for i, plan in enumerate(c["expected"]["plan_snapshots"]):
            if plan is not None:
                yield "PlanSnapshot", f"{where}.expected.plan_snapshots[{i}]", plan


def weekly_reviews():
    """(definition, sample) of every weekly review shape weekly-review pins (#19125)."""
    for where, c in domain_cases("weekly-review"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def collab_values():
    """(definition, sample) of every group collaboration and org/OKR wire value (#18605)."""
    for where, c in domain_cases("collab"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def urgent_call_values():
    """(definition, sample) of every urgent-call bus wire value."""
    for where, c in domain_cases("urgent-call"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def device_pref_frames():
    for where, case in domain_cases("device-prefs"):
        yield case["expected"]["definition"], f"{where}.expected.value", case["expected"]["value"]


def live_calls_values():
    """(definition, sample) of every value of the calls going on now (#21320)."""
    for where, c in domain_cases("live-calls"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def lark_meeting_join_values():
    """(definition, sample) of every value of joining a Feishu meeting the owner picks."""
    for where, c in domain_cases("lark-meeting-join"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def meetings_values():
    """(definition, sample) of every value of the meetings the assistant joins and books, at any provider."""
    for where, c in domain_cases("meetings"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def map_tiles():
    """(definition, sample) of every answer GET /api/v1/map-tiles gives for a manager.json map-tiles pins (#20774)."""
    for c in cases("map-tiles/descriptors.json"):
        yield "MapTiles", f"map-tiles/descriptors.json {c['name']}.expected.map_tiles", c["expected"]["map_tiles"]


def extension_schedules():
    """(definition, sample) of every owner-facing schedule view extension-schedules/views.json pins (#13402)."""
    for c in cases("extension-schedules/views.json"):
        yield ("ExtensionScheduleView",
               f"extension-schedules/views.json {c['name']}.expected.view", c["expected"]["view"])


def extension_notifications():
    """(definition, sample) of the ExtensionAlertCategories list extension-notifications/categories.json pins (#13402)."""
    for c in cases("extension-notifications/categories.json"):
        categories = c["expected"]["categories"]
        yield ("ExtensionAlertCategories",
               f"extension-notifications/categories.json {c['name']}.expected.categories", categories)


def speech_setups():
    """(definition, sample) of the SpeechSetup answers speech-setup/setup.json pins (#23457)."""
    for c in cases("speech-setup/setup.json"):
        yield "SpeechSetup", f"speech-setup/setup.json {c['name']}.expected.setup", c["expected"]["setup"]


def session_clear_support():
    for where, c in domain_cases("session-clear-support"):
        yield "SessionClearSupport", f"{where}.expected", c["expected"]


def hub_upgrade_statuses():
    for where, c in domain_cases("hub-upgrade"):
        if "http" in c:
            yield "HubUpgradeStatus", where, c["http"]["upgrade"]
        elif status := c["event"]["update"].get("upgrade"):
            if "affected_clients" in status:
                raise AssertionError(f"{where}: device details must not enter hub_update")
            yield "HubUpgradeStatus", where, status


def agent_engine_switch():
    for where, case in domain_cases("agent-engine-switch"):
        yield case["expected"]["definition"], where, case["expected"]["value"]


def criterion_evidence():
    for where, c in domain_cases("criterion-evidence"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def card_links():
    for where, c in domain_cases("card-links"):
        yield c["expected"]["definition"], f"{where}.expected.value", c["expected"]["value"]


def memory_dream_statuses():
    for where, case in domain_cases("memory-dream"):
        yield "MemoryDreamStatus", where, case["expected"]


def memory_quality_values():
    for where, case in domain_cases("memory-quality"):
        yield case["expected"]["definition"], f"{where}.expected.value", case["expected"]["value"]


def memory_dream_proposals():
    for where, case in domain_cases("memory-dream-proposals"):
        yield case["expected"]["definition"], f"{where}.expected.value", case["expected"]["value"]


def voice_lint_values():
    for where, case in domain_cases("voice-lint"):
        yield case["expected"]["definition"], f"{where}.expected.value", case["expected"]["value"]


def assistant_timeline():
    """Every source entry's placement eligibility and stable anchor (#37328)."""
    for where, c in domain_cases("assistant-timeline"):
        yield "TimelineEntryMeta", f"{where}.input.meta", c["input"]["meta"]


def ui_placements():
    for c in cases("ui-placements/wire.json"):
        for side, members in (
            ("input", {"layout": "UIPlacementLayout", "recommendation": "UIPlacementRecommendation", "patch": "UIPlacementPatch"}),
            ("expected", {"receipt": "UIPlacementReceipt", "invalidation": "UIPlacementInvalidation", "rejection": "UIPlacementRejection"}),
        ):
            for key, definition in members.items():
                yield definition, f"{c['name']}.{side}.{key}", c[side][key]
    for case in cases("ui-placements/entry-presentation.json"):
        yield "UIPlacementRecommendation", f"{case['name']}.input.recommendation", case["input"]["recommendation"]
        yield "UIPlacementPatch", f"{case['name']}.input.patch", case["input"]["patch"]
    for case in cases("ui-placements/timeline.json"):
        for key, definition in (("layout", "UIPlacementLayout"), ("recommendation", "UIPlacementRecommendation"), ("patch", "UIPlacementPatch")):
            yield definition, f"{case['name']}.input.{key}", case["input"][key]


SAMPLES = {"agent-engine-switch.schema.json": agent_engine_switch,
           "assistant-timeline.schema.json": assistant_timeline,
           "capabilities-catalog.schema.json": capabilities_catalogs,
           "card-actions.schema.json": card_actions,
           "card-links.schema.json": card_links,
           "criterion-evidence.schema.json": criterion_evidence,
           "device-prefs.schema.json": device_pref_frames,
           "extension-notifications.schema.json": extension_notifications,
           "extension-schedules.schema.json": extension_schedules,
           "agent-view.schema.json": agent_views, "collab.schema.json": collab_values, "conversation-tray.schema.json": conversation_trays,
           "counts.schema.json": counts_views, "ids.schema.json": wire_ids,
           "hub-upgrade.schema.json": hub_upgrade_statuses,
           "inbox-offers.schema.json": inbox_offers, "inbox-sources.schema.json": inbox_sources,
           "integrations-projection.schema.json": integrations_projections, "live-calls.schema.json": live_calls_values,
           "lark-meeting-join.schema.json": lark_meeting_join_values,
           "machine-handoff.schema.json": machine_handoffs, "meetings.schema.json": meetings_values, "map-tiles.schema.json": map_tiles, "memory-dream.schema.json": memory_dream_statuses, "memory-dream-proposals.schema.json": memory_dream_proposals, "plan-permissions.schema.json": plan_permissions, "plan-start.schema.json": plan_starts, "prompt-cache.schema.json": prompt_caches,
           "memory-quality.schema.json": memory_quality_values,
           "model-inheritance.schema.json": model_inheritance,
           "model-switch-all.schema.json": model_switch_all,
           "recents.schema.json": recent_setups, "session-clear-support.schema.json": session_clear_support,
           "speech-setup.schema.json": speech_setups,
           "urgent-call.schema.json": urgent_call_values,
           "task-core.schema.json": functools.partial(task_contracts, "task-core"),
           "task-external-run.schema.json": functools.partial(task_contracts, "task-external-run"),
           "task-wait.schema.json": functools.partial(task_contracts, "task-wait"),
           "plan-snapshot.schema.json": plan_snapshots,
           "todo-board.schema.json": todo_boards,
           "todo-external-run.schema.json": todo_external_runs,
           "todo-view.schema.json": todo_views, "todo-wait.schema.json": todo_waits,
           "ui-placements.schema.json": ui_placements,
           "voice-lint.schema.json": voice_lint_values,
           "weekly-review.schema.json": weekly_reviews}


def walk(validator, here, schema, value, at, reached):
    """The fields value names that schema lacks, at any depth; every definition value reaches goes into reached."""
    if "$ref" in schema:
        ref = schema["$ref"]
        resolved, filename = validator.resolve(ref, here)
        reached[filename].add(ref.rsplit("/", 1)[1])
        return walk(validator, filename, resolved, value, at, reached)
    if "anyOf" in schema and "type" not in schema:
        for option in schema["anyOf"]:
            if not validator.errors(option, value, here, at):
                return walk(validator, here, option, value, at, reached)
    unknown = []
    if isinstance(value, dict) and "oneOf" in schema and schema.get("x-discriminator"):
        disc = schema["x-discriminator"]  # a tagged union: the variant its tag names
        for option in schema["oneOf"]:
            variant, _ = validator.resolve(option["$ref"], here)
            if variant.get("properties", {}).get(disc, {}).get("const") == value.get(disc):
                return walk(validator, here, option, value, at, reached)
        return [f"{at}.{disc}"]
    if isinstance(value, dict) and "properties" in schema:
        properties = schema["properties"]
        if schema.get("x-embed"):
            ref = schema["allOf"][0]["$ref"]
            base, _ = validator.resolve(ref, here)
            reached[here].add(ref.rsplit("/", 1)[1])
            properties = base["properties"] | properties
        for k, v in value.items():
            if k in properties:
                unknown += walk(validator, here, properties[k], v, f"{at}.{k}", reached)
            else:
                unknown.append(f"{at}.{k}")
    elif isinstance(value, dict):
        for k, v in value.items():
            if isinstance(schema.get("propertyNames"), dict):
                walk(validator, here, schema["propertyNames"], k, f"{at}.<key>", reached)
            if isinstance(schema.get("additionalProperties"), dict):
                unknown += walk(validator, here, schema["additionalProperties"], v, f"{at}.{k}", reached)
    elif isinstance(value, list) and isinstance(schema.get("items"), dict):
        for i, v in enumerate(value):
            unknown += walk(validator, here, schema["items"], v, f"{at}[{i}]", reached)
    return unknown


# ---- hand-written copies ----
# A schema's names are declared only by its generated files, in every language it generates (x-out) and in the ones it
# guards before or instead of generating them (x-guard): its definitions and the names it reserves for later
# (x-reserved). Per schema, so a schema that guards only TypeScript and Swift (recents) does not fail on copies in other
# languages that predate the rule.

ANNOTATED = r"^[ \t]*(?:@\w+(?:\([^)\n]*\))?\s+)*"  # Swift, Kotlin and ArkTS attributes or annotations first
TS_DECL = r"(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?"
# A type alias, not an inline `type` specifier on its own line in a wrapped import or export (`  type TodoSummary,`).
TS_ALIAS = r"type(?=\s+(?:NAMES)\s*[<=])"
LANGUAGES = {  # language: (suffixes, a declaration of one of NAMES)
    "swift": ((".swift",), ANNOTATED + r"(?:(?:public|private|fileprivate|internal|package|open|final|nonisolated|"
                                       r"indirect)\s+)*(?:struct|class|enum|protocol|actor|typealias)\s+(NAMES)\b"),
    "ts": ((".ts", ".tsx", ".mts", ".cts"),
           r"^[ \t]*" + TS_DECL + r"(?:class|interface|enum|const\s+enum|" + TS_ALIAS + r")\s+(NAMES)\b"),
    "arkts": ((".ets",), ANNOTATED + TS_DECL + r"(?:class|interface|enum|struct|const\s+enum|" + TS_ALIAS +
              r")\s+(NAMES)\b"),
    "kotlin": ((".kt", ".kts"), ANNOTATED + r"(?:(?:public|private|internal|protected|data|sealed|enum|value|inline|"
                                            r"annotation|open|abstract|inner|fun|companion|expect|actual)\s+)*"
                                            r"(?:class|interface|object|typealias)\s+(NAMES)\b"),
    "go": ((".go",), r"^[ \t]*type\s+(NAMES)\b"),  # and the specs of a type ( … ) group, below
    "rust": ((".rs",), r"^[ \t]*(?:#\[[^\]\n]*\]\s*)*(?:pub(?:\([^)\n]*\))?\s+)?(?:struct|enum|type|trait|union)"
                       r"\s+(NAMES)\b"),
}
LANGUAGE_BY_SUFFIX = {suffix: language for language, (suffixes, _) in LANGUAGES.items() for suffix in suffixes}
GO_TYPE_GROUP = re.compile(r"([ \t]*)type\s*\(\s*(?://.*)?$")


def declared(text, declaration, go_spec):
    """The guarded names declared by this source file."""
    for match in declaration.finditer(text):
        yield match.group(1)
    if go_spec is None:
        return
    group = None  # indentation of the current type group. Its specs are one tab deeper, its fields deeper still.
    for line in text.splitlines():
        if group is None:
            if match := GO_TYPE_GROUP.match(line):
                group = match.group(1)
        elif line.startswith(group + ")"):
            group = None
        elif line.startswith(group) and (match := go_spec.match(line, len(group))):
            yield match.group(1)


# core's opaque agentref (server/internal/agentref) declares MachineID, SessionID and InteractionID on purpose: they are
# not copies of the contract IDs but their opaque counterparts, which an adapter converts once (typed core plan 2.3).
# The Conversation Topics domain (server/internal/assistant/conversationtopics) follows the same value-object rule:
# ConversationID/MachineID/TodoID are parsed and validated inside the domain (outcome.Of, private struct fields) and
# leave through Wire()/the adapter as plain strings; they are not the generated wireids contract types.
# Exempt only that package's files and only those names; any other Go file declaring them still fails.
OPAQUE_COUNTERPARTS = (
    ("go", "/internal/agentref/", {"MachineID", "SessionID", "InteractionID"}),
    ("go", "/internal/assistant/conversationtopics/", {"ConversationID", "MachineID", "TodoID"}),
    ("go", "/internal/assistant/custody/", {"ConversationID"}),
)


# ---- hand-written decoders ----
# A decoder that reads the JSON key by key declares no type (HarmonyOS's Wire.text(obj, 'key')), so the name guard above
# never sees it. A schema's x-guard-keys are keys and values distinctive enough that a quoted one in a Swift, Kotlin or
# ArkTS source it guards, outside its generated files and the tests, is such a copy. TypeScript and Go are left out:
# plain code there compares the generated types' string values, and the Go hub produces them.
KEY_LANGUAGES = {"swift", "kotlin", "arkts"}
TEST_SOURCE = re.compile(r"(?:^|/)(?:src/[A-Za-z]*[Tt]est[A-Za-z]*|[^/]*Tests)/")  # src/test, src/androidTest, XTests


def scan_handwritten(schemas, read, tracked):
    """Return sorted (file, name) declarations and (file, key) decoder literals prohibited by the wire schemas."""
    generated = {rel for doc in schemas.values() for rel in doc["x-out"].values()}
    names_by_language, keys_by_language = {}, {}
    for doc in schemas.values():
        languages = set(doc["x-out"]) | set(doc.get("x-guard", []))
        for language in languages:
            names = names_by_language.setdefault(language, set())
            names.update(doc["$defs"])
            names.update(doc.get("x-reserved", []))
        if not doc.get("x-guard-keys"):
            continue
        # Keep each schema's non-overlapping quoted matches independent.
        quoted = re.compile(r"""(["'])(""" + "|".join(map(re.escape, sorted(doc["x-guard-keys"]))) + r")\1")
        for language in languages & KEY_LANGUAGES:
            keys_by_language.setdefault(language, []).append(quoted)

    declarations = {}
    go_spec = None
    for language, names in names_by_language.items():
        alt = "|".join(map(re.escape, sorted(names)))
        declarations[language] = re.compile(LANGUAGES[language][1].replace("NAMES", alt), re.M)
        if language == "go":
            go_spec = re.compile(r"\t(" + alt + r")\b")

    copies, decoders = set(), set()
    for rel in tracked:
        # Standalone marketplace extensions under top-level extensions/ are independent Go/TS modules
        # that cannot import server/internal/* packages and maintain their own generated wire copies.
        if rel.startswith("extensions/"):
            continue
        _, dot, suffix = rel.rpartition(".")
        language = LANGUAGE_BY_SUFFIX.get(dot + suffix)
        if rel in generated or language not in declarations:
            continue
        # Other guards plant declarations in testdata fixtures. Decoder guards have their own test-source exclusions.
        path = "/" + rel
        check_declarations = "/testdata/" not in path
        quoted = keys_by_language.get(language, ()) if not TEST_SOURCE.search(rel) else ()
        if not check_declarations and not quoted:
            continue
        text = read(rel)
        if check_declarations:
            exempt = set().union(*(names for lang, part, names in OPAQUE_COUNTERPARTS if lang == language and part in path))
            names = declared(text, declarations[language], go_spec if language == "go" else None)
            copies.update((rel, name) for name in names if name not in exempt)
        for pattern in quoted:
            decoders.update((rel, match.group(2)) for match in pattern.finditer(text))
    return sorted(copies), sorted(decoders)


def schema_words(doc):
    """Every property name and enum value doc's definitions use."""
    words = set()
    for d in doc["$defs"].values():
        words |= set(d.get("properties", {})) | {v for v in d.get("enum", []) if isinstance(v, str)}
    return words


def wire_schemas():
    return {p.name: json.loads(p.read_text()) for p in sorted(WIRE.glob("*.schema.json"))}


class WireSchema(unittest.TestCase):
    def test_generated_files_are_current(self):
        r = subprocess.run([sys.executable, str(GENERATOR), "--check"], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_every_schema_has_samples(self):
        self.assertEqual({p.name for p in WIRE.glob("*.schema.json")}, set(SAMPLES))

    def test_schema_keywords_are_known(self):
        unknown = set()
        for name, doc in wire_schemas().items():
            unknown |= ext.unknown_keywords(doc, name)
        self.assertEqual(sorted(unknown), [])

    def test_guarded_languages_are_known(self):
        for name, doc in wire_schemas().items():
            self.assertLessEqual(set(doc["x-out"]) | set(doc.get("x-guard", [])), set(LANGUAGES), name)
            self.assertFalse(set(doc.get("x-reserved", [])) & set(doc["$defs"]), f"{name}: reserved and defined")
            # A key the schema does not use (a typo, a field renamed since) would guard nothing.
            self.assertLessEqual(set(doc.get("x-guard-keys", [])), schema_words(doc), f"{name}: x-guard-keys")

    def test_samples_are_exactly_the_schema(self):
        docs = wire_schemas()
        validator = ext.Validator(docs)
        reached = {name: set() for name in docs}
        for fname, source in SAMPLES.items():
            count = 0
            for definition, where, sample in source():
                count += 1
                reached[fname].add(definition)
                schema = docs[fname]["$defs"][definition]
                errs = validator.errors(schema, sample, fname)
                unknown = walk(validator, fname, schema, sample, "$", reached)
                self.assertEqual(errs, [], f"{fname} {where}")
                self.assertEqual(unknown, [], f"{fname} {where}: fields the schema lacks")
            self.assertGreater(count, 0, fname)
        for fname, doc in docs.items():
            self.assertEqual(sorted(set(doc["$defs"]) - reached[fname]), [], f"{fname}: definitions no sample reaches")

    def test_ui_placement_scope_ids(self):
        scope = wire_schemas()["ui-placements.schema.json"]["$defs"]["UIPlacementScope"]
        self.assertEqual(scope["x-id"], "UIPlacementScope")
        self.assertNotIn("enum", scope)
        for case in cases("ui-placements/scope-ids.json"):
            raw = case["input"]
            with self.subTest(scope=raw):
                self.assertEqual(re.fullmatch(scope["pattern"], raw) is not None, case["valid"])

    def test_ui_placement_entry_presentation(self):
        docs = wire_schemas()
        name = "ui-placements.schema.json"
        defs = docs[name]["$defs"]
        validator = ext.Validator(docs)
        sample = cases("ui-placements/entry-presentation.json")[0]["input"]
        choice = sample["recommendation"]["entry_choices"][0]
        for key in ("scope", "region_id", "id"):
            with self.subTest(missing=key):
                incomplete = {field: value for field, value in choice.items() if field != key}
                self.assertTrue(validator.errors(defs["UIPlacementEntryChoices"], incomplete, name))
        for tag, field in (("set_slot", "slot"), ("set_entry_variant", "variant")):
            with self.subTest(op=tag):
                operation = {"op": tag, "target": {key: choice[key] for key in ("scope", "region_id", "id")}}
                self.assertTrue(validator.errors(defs["UIPlacementOp"], operation, name))
                self.assertTrue(validator.errors(defs["UIPlacementOp"], operation | {field: ""}, name))
                self.assertEqual(validator.errors(defs["UIPlacementOp"], operation | {field: "future-mode"}, name), [])

    def test_places_carry_the_list_counts(self):
        for where, c in domain_cases("todo-counts"):
            self.assertEqual(c["expected"]["places"]["counts"], c["expected"]["counts"], where)

    def test_core_task_list_has_no_board(self):
        defs = wire_schemas()["task-core.schema.json"]["$defs"]
        for name in ("TaskList", "TaskSummary"):
            self.assertNotIn("board", defs[name]["properties"], name)

    def test_no_hand_written_copy_returns(self):
        tracked = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, capture_output=True, text=True,
                                 check=True).stdout.split("\0")
        tracked = [rel for rel in tracked if rel and (ROOT / rel).is_file()]

        def read(rel):
            return (ROOT / rel).read_text(errors="ignore")

        copies, decoders = scan_handwritten(wire_schemas(), read, tracked)
        for rel, name in copies:
            self.fail(f"{rel} declares {name}, which schema/wire generates or reserves")
        for rel, key in decoders:
            self.fail(f"{rel} reads {key!r} by hand: use the type schema/wire generates for it")

    def test_hand_decoder_guard_reads_quoted_keys(self):
        schemas = {
            "a.schema.json": {"x-out": {"ts": "web/a.ts", "swift": "apple/A.swift"}, "$defs": {},
                              "x-guard-keys": ["next_change_at"]},  # no Kotlin or ArkTS
            "b.schema.json": {"x-out": {"kotlin": "android/B.kt"}, "x-guard": ["arkts"], "$defs": {},
                              "x-guard-keys": ["default_at", "finished_seen"]},
        }
        files = {
            "apple/A.swift": 'case nextChangeAt = "next_change_at"\n',  # generated
            "apple/Row.swift": 'let at = view["next_change_at"] as? String\n',
            "apple/PersonaTests/RowTests.swift": 'let json = #"{"next_change_at": "x"}"#\n',
            "android/B.kt": '@SerialName("default_at") val defaultAt: String? = null\n',  # generated
            "android/app/src/main/Row.kt": 'if (reason == "finished_seen") hide()\n',
            "android/app/src/test/RowTest.kt": 'val sample = """{"default_at": "x"}"""\n',
            "android/app/src/main/Next.kt": 'val k = "next_change_at"\n',  # b.schema.json does not guard it
            "harmony/entry/src/main/ets/Todo.ets": "const at = Wire.text(view, 'default_at')\n",
            "harmony/entry/src/ohosTest/ets/Todo.test.ets": "expect(Wire.text(v, 'default_at'))\n",
            "harmony/entry/src/main/ets/Words.ets": "const s = 'the default_at field'\n",
            "web/src/row.ts": 'const order = ["next_change_at", "since"]\n',  # a.schema.json's TypeScript is not scanned
        }
        _, decoders = scan_handwritten(schemas, files.__getitem__, sorted(files))
        self.assertEqual(decoders, [
            ("android/app/src/main/Row.kt", "finished_seen"), ("apple/Row.swift", "next_change_at"),
            ("harmony/entry/src/main/ets/Todo.ets", "default_at"),
        ])

    def test_hand_copy_guard_reads_each_language(self):
        schemas = {
            "a.schema.json": {"x-out": {"ts": "web/a.ts", "swift": "apple/A.swift"}, "$defs": {"Thing": {}}},
            "b.schema.json": {"x-out": {"go": "server/b_gen.go", "kotlin": "android/B.kt"},
                              "x-guard": ["arkts", "rust"], "x-reserved": ["Later"], "$defs": {"Widget": {}}},
        }
        files = {
            "android/B.kt": "@Serializable\ndata class Widget(\n",  # generated
            "android/Thing.kt": "internal data class Thing(\n",  # a.schema.json guards no Kotlin
            "android/Widget.kt": "@Serializable\ninternal data class Widget(\n",
            "server/b_gen.go": "type Widget struct {}\n",  # generated
            "server/group.go": "type (\n\tLater struct {\n\t\tWidget Widget\n\t}\n)\n",
            "server/field.go": "type Holder struct {\n\tWidget Widget\n\tLater  string\n}\n",
            "server/local.go": "func f() {\n\ttype Widget int\n}\n",
            "core/src/thing.rs": "pub struct Thing {}\n",  # a.schema.json guards no Rust
            "core/src/widget.rs": "#[derive(Debug)]\npub(crate) struct Widget {}\n",
            "harmony/Widget.ets": "@Observed\nexport class Widget {\n",
            "harmony/use.ets": "let w: Widget = new Widget()\n",
            "apple/Thing.swift": "@MainActor private final class Thing {}\n",
            "apple/use.swift": "let thing: Thing = .init()\n",
            "web/thing.ts": "export type Thing = {\n",
            "web/generic.ts": "type Thing<T> =\n  T[]\n",
            "web/import.ts": "import {\n  type Thing,\n  other,\n} from \"./a\";\n",  # a wrapped import uses it
            "harmony/export.ets": "export {\n  type Widget,\n} from \"./widget\";\n",
            "web/use.ts": "const x: Thing = y;\n",
            "web/a.ts": "export interface Thing {}\n",  # generated
            "web/notes.md": "struct Widget\n",
        }
        copies, _ = scan_handwritten(schemas, files.__getitem__, sorted(files))
        self.assertEqual(copies, [
            ("android/Widget.kt", "Widget"), ("apple/Thing.swift", "Thing"), ("core/src/widget.rs", "Widget"),
            ("harmony/Widget.ets", "Widget"), ("server/group.go", "Later"), ("server/local.go", "Widget"),
            ("web/generic.ts", "Thing"), ("web/thing.ts", "Thing"),
        ])

    def test_testdata_fixtures_are_not_copies(self):
        schemas = {"ids.schema.json": {"x-out": {"go": "server/internal/wireids/ids_gen.go"}, "$defs": {"InteractionID": {}}}}
        files = {
            "server/internal/archguard/testdata/domainrules/planted/internal/assistantwire/wire.go": "type InteractionID string\n",
            "extensions/voice/internal/assistantwire/wire_gen.go": "type InteractionID string\n",
            "server/internal/assistantwire/wire.go": "type InteractionID string\n",
        }
        copies, _ = scan_handwritten(schemas, files.__getitem__, sorted(files))
        self.assertEqual(copies, [("server/internal/assistantwire/wire.go", "InteractionID")])

    def test_agentref_exemption_is_narrow(self):
        schemas = {"ids.schema.json": {"x-out": {"go": "server/internal/wireids/ids_gen.go"}, "$defs": {"SessionID": {}, "TodoID": {}}}}
        files = {
            "server/internal/agentref/ref.go": "type SessionID struct{}\n",  # core's opaque counterpart
            "server/internal/other/ref.go": "type SessionID string\n",
            "server/internal/agentref/other.go": "type TodoID string\n",  # not a name the exemption covers
        }
        copies, _ = scan_handwritten(schemas, files.__getitem__, sorted(files))
        self.assertEqual(copies, [
            ("server/internal/agentref/other.go", "TodoID"), ("server/internal/other/ref.go", "SessionID")])

    def test_conversationtopics_exemption_is_narrow(self):
        schemas = {"ids.schema.json": {"x-out": {"go": "server/internal/wireids/ids_gen.go"},
                                       "$defs": {"ConversationID": {}, "MachineID": {}, "TodoID": {}, "SessionID": {}}}}
        files = {
            # The domain's parsed value objects are the documented opaque counterparts.
            "server/internal/assistant/conversationtopics/values.go":
                "type ConversationID struct{ conversation string }\ntype MachineID struct{ machine string }\ntype TodoID struct{ todo string }\n",
            # The adapter subpackage is the same domain's conversion layer and stays under the exempt tree.
            "server/internal/assistant/conversationtopics/conversationtopicsadapt/adapt.go":
                "type ConversationID string\n",
            # Another package declaring the same wire name is still a copy.
            "server/internal/assistant/other/values.go": "type ConversationID string\n",
            # A name the exemption does not list stays flagged even inside the package.
            "server/internal/assistant/conversationtopics/other.go": "type SessionID string\n",
        }
        copies, _ = scan_handwritten(schemas, files.__getitem__, sorted(files))
        self.assertEqual(copies, [
            ("server/internal/assistant/conversationtopics/other.go", "SessionID"),
            ("server/internal/assistant/other/values.go", "ConversationID")])

    def test_empty_strings_are_samples(self):
        # "" is a value, not an absent field: a generated type must write it back (Go omitempty would not).
        setups = [s for _, _, s in recent_setups()]
        self.assertTrue(any(s["launcher"] == "" for s in setups))
        self.assertTrue(any(s["mode"] == "" for s in setups))
        places = [p for d, _, s in todo_views() if d == "TodoPlaces" for p in s["places"]]
        self.assertTrue(any(p["title"] == "" for p in places))


if __name__ == "__main__":
    unittest.main()
