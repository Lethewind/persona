"""Compare effective public Core placements and client declarations by device scope (#28869)."""
from __future__ import annotations
from collections import defaultdict
import json
import re
from typing import NamedTuple

from .lexical import source_without_comments


CATALOG = "server/internal/assistant/uiplacements/uiplacementshttp/"
BEHAVIOR = "spec/fixtures/ui-placements/behavior.json"
WEB = "web/src/lib/ui-placements-registry.ts"
WEB_LEGACY = "web/src/lib/ui-placements-legacy-compat.ts"
WEB_SIDEBAR = "web/src/lib/sidebar-display.ts"
NAV_PREFS = "server/internal/assistant/navprefs/sidebar.go"
WEB_VIEWS = "web/src/views/"
APPLE = "apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/"
APPLE_HEADER = APPLE + "ConversationHeaderPlacement.swift"
APPLE_ACTIONS = APPLE + "ConversationActionPlacements.swift"
APPLE_PROCESS = APPLE + "MessageProcessPlacement.swift"
APPLE_SECONDARY = APPLE + "SecondaryPagePlacements.swift"
APPLE_READERS = {"ios": "apple/Persona/App/HubLinks.swift", "macos": "apple/Mac/Sources/PersonaMac/AppController.swift"}
ANDROID_CHAT = "android/feature/chat/src/main/kotlin/persona/feature/chat/"
ANDROID_HEADER = ANDROID_CHAT + "ConversationHeaderPlacement.kt"
ANDROID_ACTIONS = ANDROID_CHAT + "ChatActionPlacement.kt"
ANDROID_SECONDARY = "android/core/moduleapi/src/main/kotlin/persona/core/moduleapi/SecondaryPlacement.kt"
HARMONY = "harmony/entry/src/main/ets/core/"
HARMONY_CHAT = HARMONY + "ConversationPlacements.ts"
HARMONY_SECONDARY = HARMONY + "SecondaryPlacements.ts"
SOURCES = {BEHAVIOR, WEB, WEB_LEGACY, WEB_SIDEBAR, NAV_PREFS,
           APPLE_HEADER, APPLE_ACTIONS, APPLE_PROCESS, APPLE_SECONDARY, *APPLE_READERS.values(),
           ANDROID_HEADER, ANDROID_ACTIONS, ANDROID_SECONDARY, HARMONY_CHAT, HARMONY_SECONDARY}
VISIBILITIES = ("hidden", "more", "pinned")
STRING = r'''["']([^"']+)["']'''
VALUE = r'''(?:["'][\w./-]+["']|\w+)'''
DELIMITERS = re.compile(r'''"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`|[{}()\[\],;\n]''')


class PlacementError(ValueError):
    """A placement declaration or guard configuration could not be read."""


class Key(NamedTuple):
    region: str
    entry_id: str
    host: str
    form_factor: str

    def __str__(self):
        return f"{self.host}:{self.form_factor} {self.region}: {self.entry_id}"


class Default(NamedTuple):
    supported: bool
    default_visibility: str | None
    protected: bool = False


UNSUPPORTED = Default(False, None)


class Snapshot(NamedTuple):
    defaults: dict[Key, Default]
    problems: list[str]


def web_binding(path):
    return path.startswith(WEB_VIEWS) and path.endswith("-placements.ts")


def catalog_source(path):
    return (path.startswith(CATALOG + "recommendation") and "/" not in path[len(CATALOG):]
            and path.endswith(".go") and not path.endswith("_test.go"))


def required(pattern, text):
    match = re.search(pattern, text)
    if not match:
        raise PlacementError(f"UI placement parity: cannot read declaration matching {pattern}")
    return match[1]


def boundaries(text, start, separators=","):
    """Visit separators and the closing delimiter outside nested expressions and strings."""
    depth = 0
    for token in DELIMITERS.finditer(text, start):
        if token[0] in ("{", "(", "["):
            depth += 1
        elif token[0] in ("}", ")", "]"):
            if depth == 0:
                yield token
                return
            depth -= 1
        elif token[0] in separators and depth == 0:
            yield token


def blocks(pattern, text):
    """Read the balanced body after a declaration ending with its opening delimiter."""
    for match in re.finditer(pattern, text):
        end = next((token.start() for token in boundaries(text, match.end()) if token[0] != ","), None)
        if end is None:
            raise PlacementError(f"UI placement parity: unclosed {match[0]}")
        yield match, text[match.end():end]


def body(pattern, text):
    for _, content in blocks(pattern, text):
        return content
    raise PlacementError(f"UI placement parity: cannot find {pattern}")


def parts(text, separators=","):
    """Split a literal, argument list or declaration block only at its own separators."""
    start = 0
    for token in boundaries(text + separators[0], 0, separators):
        if item := text[start:token.start()].strip():
            yield item
        start = token.end()


def resolve(value, constants):
    if value.startswith(('"', "'")):
        return value[1:-1]
    if value not in constants:
        raise PlacementError(f"UI placement parity: unknown ID {value}")
    return constants[value]


def catalog_constants(declarations):
    text = "\n".join(item for item in declarations if item.startswith("const"))
    assignment = r'\b(\w+)\s*(?:assistantwire\.UIPlacement\w+|string)?\s*=\s*'
    constants = dict(re.findall(assignment + STRING, text))
    for name, value in re.findall(assignment + r'assistantwire\.UIPlacementVisibility(\w+)', text):
        constants[name] = value.lower()
    return constants


def visibility(value):
    if value not in VISIBILITIES:
        raise PlacementError(f"UI placement parity: unknown visibility {value}")
    return value


def go_visibility(value, constants):
    if value.startswith("assistantwire.UIPlacementVisibility"):
        return visibility(value.removeprefix("assistantwire.UIPlacementVisibility").lower())
    return visibility(resolve(value, constants))


def catalog_literal(contents, ids, expand):
    fields = {}
    for field in parts(contents):
        key, _, value = field.partition(":")
        fields[key.strip()] = value.strip()
    if {"Scope", "RegionID", "Entries"} <= fields.keys():
        return resolve(fields["Scope"], ids), resolve(fields["RegionID"], ids), expand(fields["Entries"])
    if "ID" not in fields:
        raise PlacementError(f"{CATALOG}: incomplete placement literal: {contents[:80]}")
    hosts = None
    if fields.get("Binding", "nil") != "nil":
        hosts = [resolve(host, ids) for host in parts(body(r"Hosts\s*:\s*\[\]string\s*\{", fields["Binding"]))]
    default = go_visibility(fields["Visibility"], ids) if "Visibility" in fields else None
    return resolve(fields["ID"], ids), hosts, default


def public_catalog(sources):
    """Follow only the static builders reachable from publicRecommendation, never private or unused buckets."""
    declarations = [item for path, text in sources.items() if catalog_source(path) for item in parts(text, "\n;")]
    constants = {**{value: value for value in VISIBILITIES}, **catalog_constants(declarations)}
    functions = {match[1]: body(r"\{", item) for item in declarations
                 if (match := re.match(r"func\s+(\w+)\s*\(", item))}
    variables = {match[1]: match[2] for item in declarations
                 if (match := re.fullmatch(r"var\s+(\w+)\s*=\s*(.*)", item, re.S))}
    hosted_default = (required(r"\bVisibility\s*:\s*([^,}]+)", functions["hostedPlacement"]).strip()
                      if "hostedPlacement" in functions else "visibility")

    def build(name):
        if name in variables:
            statements = ["return " + variables[name]]
        elif name in functions:
            statements = list(parts(functions[name], "\n;"))
        else:
            raise PlacementError(f"{CATALOG}: missing builder {name}")
        ids = {**constants, **catalog_constants(statements)}
        values = {}
        helpers = dict(functions)

        def expand(expr):
            expr = expr.removesuffix("...").strip()
            if expr in values:
                return values[expr]
            if expr in variables:
                return build(expr)
            if items := re.fullmatch(r"\[\]assistantwire\.UIPlacement(?:Bucket|Entry)\s*\{(.*)\}", expr, re.S):
                return [value for item in parts(items[1]) for value in expand(item)]
            if literal := re.fullmatch(r"(?:assistantwire\.UIPlacement(?:Bucket|Entry)\s*)?\{(.*)\}", expr, re.S):
                return [catalog_literal(literal[1], ids, expand)]
            invocation = re.fullmatch(r"([\w.]+)\s*\((.*)\)", expr, re.S)
            if not invocation:
                raise PlacementError(f"{CATALOG}: unknown placement expression in {name}: {expr[:80]}")
            call, args = invocation[1], list(parts(invocation[2]))
            if call in ("recommendation", "append", "slices.Concat"):
                return [value for arg in args for value in expand(arg)]
            if not args:
                return build(call)
            if call != "hostedPlacement" and call in helpers:
                wrapped = list(parts(body(r"return\s+hostedPlacement\s*\(", helpers[call])))
                args = [args[0], args[1] if wrapped[1] == "visibility" else wrapped[1], *wrapped[2:]]
            elif call != "hostedPlacement":
                raise PlacementError(f"{CATALOG}: unknown entry builder {call}")
            default = args[1] if hosted_default == "visibility" else hosted_default
            return [(resolve(args[0], ids), [resolve(host, ids) for host in args[2:]], go_visibility(default, ids))]

        for statement in statements:
            if re.match(r"const\b", statement):
                continue
            if returned := re.match(r"return\s+", statement):
                return expand(statement[returned.end():])
            if empty := re.fullmatch(r"var\s+(\w+)\s+\[\]assistantwire\.UIPlacement(?:Bucket|Entry)", statement):
                values[empty[1]] = []
                continue
            assignment = re.fullmatch(r"(?:var\s+)?(\w+)\s*:?=\s*(.*)", statement, re.S)
            if not assignment:
                raise PlacementError(f"{CATALOG}: unsupported declaration in {name}: {statement[:80]}")
            key, expr = assignment.groups()
            if re.match(r"func\s*\(", expr):
                helpers[key] = body(r"\{", expr)
            else:
                values[key] = expand(expr)
        raise PlacementError(f"{CATALOG}: missing return in {name}")

    return build("publicRecommendation")


def server_projection(sources):
    """Scope.layers and combine overlay bindings and visibility independently, never union host lists."""
    bindings, defaults = defaultdict(dict), defaultdict(dict)
    pairs = set()
    clients = {host for host, _ in SCOPES}
    layers = {"global", *(size for _, size in SCOPES), *(f"{h}:{s}" for h, s in SCOPES)}
    for scope, region, entries in public_catalog(sources):
        if scope not in layers:
            raise PlacementError(f"{CATALOG}: no client reader for scope {scope}")
        # A Core region governs every contribution, including entries owned by modules.
        if not region.startswith("core/"):
            continue
        for entry, hosts, default in entries:
            pairs.add((region, entry))
            if hosts is not None:
                unknown = set(hosts) - clients
                if unknown:
                    raise PlacementError(f"{CATALOG}: no client reader for {sorted(unknown)}")
                bindings[scope][region, entry] = hosts
            if default is not None:
                defaults[scope][region, entry] = default
    projection = {}
    for host, size in SCOPES:
        scope = f"{host}:{size}"
        effective = bindings["global"] | bindings[size] | bindings[scope]
        values = defaults["global"] | defaults[size] | defaults[scope]
        for pair in pairs:
            key = Key(*pair, host, size)
            if pair in values and pair not in effective:
                raise PlacementError(f"{CATALOG}: {key} has no binding to inherit")
            if host in effective.get(pair, ()):
                projection[key] = Default(True, visibility(values.get(pair)))
            else:
                projection[key] = UNSUPPORTED
    return projection


def supported_scopes(projection):
    scopes = {f"{host}:{size}": set() for host, size in SCOPES}
    for key, default in projection.items():
        if default.supported:
            scopes[f"{key.host}:{key.form_factor}"].add((key.region, key.entry_id))
    return scopes


def server_scopes(sources):
    return supported_scopes(server_projection(sources)).items()


def header_defaults(text, legacy, size):
    fallback = body(r"function\s+bundledHeaderVisibility\b[^{]*\{", text)
    tasks = body(r"function\s+bundledConversationTasks\b[^{]*\{", legacy)
    defaults = {}
    for cases, expression in re.findall(r"((?:case\s+\w+\s*:\s*)+)return\s+([^;]+)", fallback):
        if expression.strip() == "bundledConversationTasks(formFactor)":
            expression = required(r"return\s+([^;]+)", tasks)
        if conditional := re.fullmatch(r"formFactor\s*===\s*" + STRING + r"\s*\?\s*" + STRING + r"\s*:\s*" + STRING, expression.strip()):
            value = conditional[2] if size == conditional[1] else conditional[3]
        else:
            value = required(r"^" + STRING + r"$", expression.strip())
        for name in re.findall(r"case\s+(\w+)", cases):
            defaults[name] = visibility(value)
    return defaults


def web_runtime(sources, size):
    """Typed bindings also identify live regions in otherwise pending Web inventory areas."""
    for path, text in sources.items():
        if not web_binding(path):
            continue
        constants = dict(re.findall(r"\bconst\s+(\w+)\s*=\s*" + STRING, text))
        for _, binding in blocks(r"\bconst\s+\w+PlacementBinding\s*=\s*\{", text):
            region = resolve(required(r"\bregion\s*:\s*(" + VALUE + ")", binding), constants)
            if not region.startswith("core/"):
                continue
            named = re.search(r"\bentries\s*:\s*(\w+)", binding)
            entries = (body(r"\bconst\s+" + named[1] + r"\b[^=]*=\s*\{", text) if named
                       else body(r"\bentries\s*:\s*\{", binding))
            header = region == "core/conversation.header"
            defaults = header_defaults(text, sources[WEB_LEGACY], size) if header else {}
            excluded = set(re.findall(r"if\s*\(\s*compact\s*&&\s*item\.id\s*===\s*(\w+)\s*\)\s*continue", text))
            if size == "compact":
                for _, overlay in blocks(r"const\s+\w+_COMPACT_DEFAULTS\b[^=]*=\s*\{", text):
                    defaults.update(re.findall(r"\[(\w+)\]\s*:\s*" + STRING, overlay))
            for field in parts(entries):
                key = required(r"^\[?(" + VALUE + r")\]?\s*:", field)
                entry = resolve(key, constants)
                if size == "compact" and key in excluded:
                    continue
                default = defaults.get(key)
                if size == "compact" and (compact := re.search(r"\bcompactVisibility\s*:\s*" + STRING, field)):
                    default = compact[1]
                if default is None:
                    default = required(r"(?:^\s*|\bdefaultVisibility\s*:\s*)" + STRING, field.partition(":")[2])
                protected = bool(re.search(r"\bnonHideable\s*:\s*true\b", field))
                yield region, entry, Default(True, visibility(default), protected)


def web_registry(text, live):
    registry = body(r"\bWEB_UI_PLACEMENT_REGISTRY\s*=\s*\{", text)
    for _, area in blocks(STRING + r"\s*:\s*\[", registry):
        for declaration in parts(area):
            if "migratedHosts" not in declaration and not declaration.startswith("items"):
                continue
            call = re.search(r"\b(items|surface)\s*\(", declaration)
            if not call:
                raise PlacementError(f"{WEB}: unrecognized live region {declaration[:80]}")
            args = parts(body(r"\(", declaration))
            region = required(STRING, next(args))
            if region not in live and "migratedHosts" not in declaration:
                continue
            if call[1] == "surface":
                args = parts(body(r"\bentries\s*:\s*\[", declaration))
            for entry in args:
                yield region, required(r"^(?:managed\(\s*)?" + STRING, entry)


def swift_cases(text):
    return dict(re.findall(r"\bcase\s+(\w+)\s*=\s*" + STRING, text))


def hosted_cases(cases, predicate):
    predicate = predicate.strip()
    if predicate in ("true", "false"):
        return set(cases) if predicate == "true" else set()
    if re.fullmatch(r"self\s*!=\s*\.\w+", predicate):
        return set(cases) - {predicate.split(".")[-1]}
    return {required(r"^self\s*==\s*\.(\w+)$", term.strip()) for term in predicate.split("||")}


def swift_defaults(enum, device):
    defaults = body(r"(?:func|var)\s+defaultVisibility\b[^{]*\{", enum)
    if "switch" not in defaults:
        return dict.fromkeys(swift_cases(enum), visibility(required(r"^\s*\.(\w+)\s*$", defaults)))
    values = {}
    for cases, condition, first, second in re.findall(
            r"case\s+([.\w,\s]+):\s*(?:return\s+)?(?:scope\s*==\s*\.(\w+)\s*\?\s*)?\.(\w+)(?:\s*:\s*\.(\w+))?", defaults):
        for name in re.findall(r"\.(\w+)", cases):
            values[name] = visibility(second if condition and condition != device else first)
    return values


def apple_registry(sources, host, size):
    reader = body(r"UIPlacementReader\s*\(", sources[APPLE_READERS[host]])
    mac = host == "macos"
    device = "mac" if mac else "iPhone" if size == "compact" else "iPad"
    for path in (APPLE_HEADER, APPLE_ACTIONS, APPLE_PROCESS):
        for match, enum in blocks(r"\benum\s+(\w+)[^{]*\{", sources[path]):
            registration = match[1] + r"\.(?:region\b|registration\s*\()"
            if not re.search(r"\b" + registration, reader):
                continue
            only = re.search(r"placementScope\s*==\s*\.(\w+)\s*\?\s*\[\s*" + registration, reader)
            if only and only[1] != device:
                continue
            region = required(r"UIPlacementRegionID\(\s*" + STRING, enum)
            cases = swift_cases(enum)
            names = cases.keys()
            protected = set()
            declares_defaults = path == APPLE_HEADER or match[1] == "ComposerActionPlacement"
            defaults = swift_defaults(enum, device) if declares_defaults else None
            if path == APPLE_HEADER:
                predicates = dict(re.findall(r"case\s+\.(\w+)\s*:\s*(.*?)(?=\bcase\b|\})",
                                             body(r"func\s+isHosted\b[^{]*\{", enum), re.S))
                names = hosted_cases(cases, predicates[device])
            elif path == APPLE_PROCESS:
                if mac:
                    selected = body(r"scope\s*==\s*\.mac\s*\?\s*\[", enum)
                    names = re.findall(r"\.(\w+)", selected)
                if re.search(r"protectedEntries\s*:\s*Set\s*\(\s*blocks\.filter\s*\{\s*!\s*\$0\.canHide\s*\}", enum):
                    protected = cases.keys() - hosted_cases(cases, body(r"var\s+canHide\b[^{]*\{", enum))
            elif re.search(r"entries\s*:\s*\[", enum):
                cases = dict(re.findall(r"let\s+(\w+)\s*=\s*UIPlacementID\(\s*" + STRING, enum))
                names = parts(body(r"entries\s*:\s*\[", enum))
            for name in names:
                yield region, cases[name], Default(True, defaults[name] if defaults is not None else None, name in protected)
    if not re.search(r"SecondaryPlacementRegion\.registrations\s*\(", reader):
        return
    enums = {match[1]: enum for match, enum in blocks(r"\benum\s+(\w+)[^{]*\{", sources[APPLE_SECONDARY])}
    secondary = enums["SecondaryPlacementRegion"]
    regions = swift_cases(secondary)
    if mac:
        mac_default = required(r"\bisHostedOnMac\s*\?\s*(macDefaultVisibility|\.\w+)\s*:\s*defaultVisibility\b",
                               sources[APPLE_SECONDARY])
    for key, name in re.findall(r"case\s+\.(\w+):\s*(\w+)\.allCases", secondary):
        enum = enums[name]
        cases = swift_cases(enum)
        names = cases.keys()
        defaults = swift_defaults(enum, device)
        if mac:
            predicate = re.search(r"var isHostedOnMac:\s*Bool\s*\{([^}]+)\}", enum)
            names = hosted_cases(cases, predicate[1]) if predicate else []
            if mac_default == "macDefaultVisibility":
                if override := re.search(r"var macDefaultVisibility:\s*UIPlacementVisibility\s*\{\s*\.(\w+)\s*\}", enum):
                    defaults = dict.fromkeys(names, visibility(override[1]))
            else:
                defaults = dict.fromkeys(names, visibility(mac_default[1:]))
        for action in names:
            yield regions[key], cases[action], Default(True, defaults[action])


def kotlin_entries(parameters, enum):
    fallback = required(r"defaultVisibility\s*:\s*UIPlacementVisibility\s*=\s*(?:UIPlacementVisibility\.)?(\w+)", parameters)
    for item in parts(enum.split(";", 1)[0]):
        override = re.search(r"(?:UIPlacementVisibility\.)?\b(Pinned|More|Hidden)\s*,?\s*\)$", item)
        yield item, Default(True, visibility((override[1] if override else fallback).lower()))


def android_registry(sources):
    for path in (ANDROID_HEADER, ANDROID_ACTIONS):
        for match, enum in blocks(r"enum\s+class\s+\w+[^{]*\{", sources[path]):
            region = required(r"UIPlacementRegionID\(\s*" + STRING, sources[path] if path == ANDROID_HEADER else enum)
            template = re.search(r'UIPlacementID\("([^"]+)\$placementName"', enum)
            for item, default in kotlin_entries(match[0], enum):
                yield region, (template[1] if template else "") + required(STRING, item), default
    text = sources[ANDROID_SECONDARY]
    surfaces = body(r"enum\s+class\s+SecondaryPlacementRegion\b[^{]*\{", text)
    regions = dict(re.findall(r"(\w+)\(\s*" + STRING, surfaces.split(";", 1)[0]))
    actions = body(r"enum\s+class\s+SecondaryAction\b[^{]*\{", text)
    parameters = body(r"enum\s+class\s+SecondaryAction\s*\(", text)
    region_template = required(r"UIPlacementRegionID\(\s*" + STRING, surfaces)
    entry_template = required(r"UIPlacementID\(\s*" + STRING, actions)
    for item, default in kotlin_entries(parameters, actions):
        key = required(r"SecondaryPlacementRegion\.(\w+)", item)
        entry = required(STRING, item)
        namespace = regions[key].split(".", 1)[0]
        region = region_template.replace("$surface", regions[key])
        yield region, entry_template.replace("${surface.namespace}", namespace).replace("$name", entry), default


def harmony_registry(sources, size):
    text = sources[HARMONY_CHAT]
    constants = dict(re.findall(r"\bconst\s+(\w+)(?:\s*:\s*\w+)?\s*=\s*" + STRING, text))
    messages, composer = re.findall(STRING, required(r"id:\s*section\s*===\s*['\"]messages['\"]\s*\?([^,]+)", text))
    sections = {"HEADER_ACTIONS": constants["headerID"], "messageActions": messages, "composerActions": composer}
    header_size = required(r"formFactor\s*===\s*" + STRING + r"\s*\|\|\s*!action\.compactOnly", text)
    for name, region in sections.items():
        actions = body(r"const\s+" + name + r"\b[^=]*=\s*\[", text)
        for action in parts(actions):
            if size != header_size and re.search(r"\bcompactOnly\s*:\s*true\b", action):
                continue
            value = required(r"\bid\s*:\s*(" + VALUE + ")", action)
            default = required(r"\bdefaultVisibility\s*:\s*" + STRING, action)
            yield region, resolve(value, constants), Default(True, visibility(default))
    # Optional in historical snapshots: the process-blocks array was introduced with the
    # background-activity placement, so a base source may predate it. A current source that drops
    # a catalogued entry still fails the host/catalog cross-check below.
    for _, process_blocks in blocks(r"const\s+messageProcessBlocks\b[^=]*=\s*\[", text):
        for action in parts(process_blocks):
            value = required(r"\bid\s*:\s*(" + VALUE + ")", action)
            default = required(r"\bdefaultVisibility\s*:\s*" + STRING, action)
            yield "core/message.process-blocks", resolve(value, constants), Default(True, visibility(default))
    text = sources[HARMONY_SECONDARY]
    secondary = body(r"const\s+regions\b[^=]*=\s*\[", text)
    fallback = required(r"defaultVisibility\s*:\s*UIPlacementVisibility\s*=\s*" + STRING, text)
    compact = required(r"formFactor\s*===\s*" + STRING + r"\s*\)\s*return\s+value\.options", text)
    for _, declaration in blocks(r"\bregion\s*\(", secondary):
        _, _, region, _, options = parts(declaration)
        for _, option in blocks(r"\boption\s*\(", options):
            args = list(parts(option))
            default = required(STRING, args[2]) if len(args) > 2 else fallback
            if size != compact:
                if len(args) > 4 and args[4] == "true":
                    continue
                if len(args) > 3 and args[3] != "undefined":
                    default = required(STRING, args[3])
            yield required(STRING, region), required(STRING, args[0]), Default(True, visibility(default))


def core_pairs(pairs):
    return {(region, entry) for region, entry in pairs if region.startswith("core/")}


def check_behavior(fixture, scopes):
    """Check coverage against scoped V1 bindings. HTTP tests compare the negotiated choices and defaults."""
    def require(condition, message):
        if not condition:
            raise PlacementError(message)

    actions, status = "core/composer.actions", "core/composer.status-bar"
    model, meter = "core/composer.model", "core/composer.context-meter"
    web, mobile = fixture["web"], fixture["mobile"]
    require(fixture["view"] == "ui_placements_entry_presentation_v1" and
            fixture["visibilities"] == ["pinned", "more", "hidden"], "missing negotiated view or visibility")
    groups = {"web": web["scopes"], "mobile": mobile["scopes"], "unsupported": fixture["unsupported"]}
    expected = defaultdict(set)
    for scope, bindings in scopes.items():
        group = "web" if scope.startswith("web:") else "mobile" if (actions, model) in bindings else "unsupported"
        expected[group].add(scope)
    for group, names in groups.items():
        require(sorted(names) == sorted(expected[group]), f"{group} scopes must match {sorted(expected[group])}")
    model_hosts = {scope.split(":")[0] for scope, bindings in scopes.items() if (actions, model) in bindings}
    require(fixture["model"]["id"] == model and fixture["model"]["visibility"] == "pinned" and
            set(fixture["model"]["binding"]["hosts"]) == model_hosts, "model hosts disagree with catalog")
    require(mobile["variants"] == ["full", "compact"] and mobile["invalid_variant"] == "ring" and
            "slots" not in mobile, "mobile model needs full/compact, a rejected variant and no slots")
    require(web["slots"] == ["in-composer", "bottom-bar"], "missing Web dock")
    choices = {choice["id"]: choice for choice in web["choices"]}
    require(len(web["choices"]) == len(choices) == 6, "expected six distinct Web choices")
    bindings = set.intersection(*(scopes[scope] for scope in web["scopes"]))
    status_ids = {entry for region, entry in bindings if region == status}
    action_ids = {entry for region, entry in bindings if region == actions}
    require(choices.keys() == status_ids | {model, meter, "core/composer.permission-mode"} and
            choices.keys() <= action_ids | status_ids, "Web choices disagree with Composer bindings")
    for key, choice in choices.items():
        variants = choice["variants"]
        require(choice["slot"] in web["slots"] and isinstance(variants, list) and len(variants) == len(set(variants)) >= 2
                and all(isinstance(value, str) and value for value in variants), f"invalid slot or variants for {key}")
    targets = {
        ("core/message.footer", "core/message.turn-usage"),
        *(("core/conversation.header", f"core/conversation.{name}") for name in
          ("tasks", "locate-in-sidebar", "session-overview", "files", "new-chat", "terminal")),
        *(("core/navigation.sidebar-header", f"core/navigation.{name}") for name in
          ("search-chats", "open-split", "theme", "fullscreen")),
        ("core/navigation.sidebar-footer", "core/navigation.sidebar-spaces"),
        ("core/navigation.sidebar-footer", "core/navigation.sidebar-usage"),
    }
    entries = web["entry_choices"]
    require(len(entries) == len(targets) and {(item["region_id"], item["id"]) for item in entries} == targets <= bindings,
            "Web entry choices must cover the supported chat and sidebar bindings in both scopes")
    variants_by_id = {
        "core/message.turn-usage": ["summary", "compact"],
        "core/navigation.sidebar-spaces": ["icon-label", "icon", "icon-badge"],
        "core/navigation.sidebar-usage": ["summary", "compact", "icon"],
    }
    for item in entries:
        key = item["id"]
        toggle = item["region_id"] == "core/navigation.sidebar-footer" or key in {"core/navigation.search-chats", "core/navigation.open-split"}
        require(set(item) == {"region_id", "id", "variants", "visibilities"}, f"unexpected Web entry fields for {key}")
        require(item["variants"] == variants_by_id.get(key, ["icon", "icon-label"]), f"wrong Web variants or default for {key}")
        require(item["visibilities"] == (["pinned", "hidden"] if toggle else fixture["visibilities"]),
                f"unsupported Web visibility for {key}")
    require(fixture["edit"] == {"id": meter, "variant": "ring"} and "ring" in choices[meter]["variants"],
            "expected a meter-only ring edit")
    histories = {"neither": [], "actions": [actions], "status": [status], "both": [status, actions]}
    require(sorted(case["name"] for case in fixture["cases"]) == sorted(histories), "expected four distinct histories")
    for case in fixture["cases"]:
        name, baseline = case["name"], case["baseline"]
        require([bucket["region_id"] for bucket in baseline] == histories[name], f"{name}: wrong historical buckets")
        for bucket in baseline:
            ids = [entry["id"] for entry in bucket["entries"]]
            require(bucket["scope"] == "global" and ids and sorted(ids) == sorted(bucket["order"]) and
                    all((bucket["region_id"], key) in bindings for key in ids),
                    f"{name}: historical order or binding disagrees with catalog")
        before = [key for bucket in baseline for key in bucket["order"]]
        require(case["before"] == before and case["after"] == (before if meter in before else before + [meter]),
                f"{name}: missing original order or non-minimal adoption")
        rendered = case["inComposer"] + case["bottomBar"] + web["overflow"]
        require(meter in case["bottomBar"] and sorted(rendered) == sorted(action_ids | status_ids),
                f"{name}: incomplete Web plan")
    mixed = fixture["mixed"]
    move = mixed["legacy_move"]
    require({move["id"], move["before_id"]} <= status_ids and sorted(mixed["after"]) == sorted(choices),
            "incomplete V1 status reorder")
    require(mixed["entry"] == {"id": "core/composer.status-source", "slot": "in-composer", "variant": "icon"} and
            [(step["visibility"], step["legacy"]) for step in mixed["steps"]] ==
            [("more", "pinned"), ("hidden", "hidden"), ("pinned", "pinned")], "incomplete V1 fallback and restoration")
    sidebar = fixture["sidebar"]
    mask = sidebar["initial"]["sidebar_omitted"]
    require(sidebar["protected"] == "settings" and "settings" in sidebar["more"] and "settings" not in mask and
            mask and mask == sidebar["expected"]["sidebar_omitted"] and set(sidebar["legacy"]) == {"pages"} and
            sidebar["shown"] and all(record["pages"]["hidden"] and set(mask).isdisjoint(record["pages"]["hidden"])
                                     for record in (sidebar["initial"], sidebar["legacy"], sidebar["expected"])),
            "missing independent sidebar mask, protected Settings or legacy write")


# A device joins parity only with its own declaration reader. Static-only slots
# (for instance a system menu) need no invented Go placement scope.
SIZES = ("compact", "regular")
SCOPES = {
    **{("web", size): lambda files, host, size: web_runtime(files, size) for size in SIZES},
    **{("ios", size): apple_registry for size in SIZES},
    ("macos", "regular"): apple_registry,
    **{("android", size): lambda files, host, size: android_registry(files) for size in SIZES},
    **{("harmony", size): lambda files, host, size: harmony_registry(files, size) for size in SIZES},
}


def client_projection(sources, problems):
    clients = {}
    for (host, size), reader in SCOPES.items():
        declarations = reader(sources, host, size)
        for region, entry, default in declarations:
            if region.startswith("core/"):
                clients[Key(region, entry, host, size)] = default
    runtime = {(key.region, key.entry_id) for key in clients if key.host == "web"}
    inventory = core_pairs(web_registry(sources[WEB], {region for region, _ in runtime}))
    for region, entry in sorted(inventory ^ runtime):
        problems.append(f"{WEB}: Web registry and runtime binding disagree for {region}: {entry}")
    return {key: default for key, default in clients.items() if key.host != "web" or key[:2] in inventory}


def host_protections(sources, projection, problems):
    """Host-owned recovery routes are not optional Go entries. Track their declarations, not a second catalog."""
    pages = body(r"\bPROTECTED_NAV_PAGES\b[^=]*=\s*new\s+Set(?:<string>)?\s*\(\s*\[", sources[WEB_SIDEBAR])
    predicate = body(r"func\s+canOmitPage\b[^{]*\{", sources[NAV_PREFS])
    protected = "settings" in re.findall(STRING, pages) and "settings" in re.findall(r"key\s*!=\s*" + STRING, predicate)
    if not protected:
        problems.append("Sidebar settings must stay protected in the hub and Web navigation")
    registry = sources[WEB]
    helper = body(r"function\s+protectedSurface\b[^{]*\{", registry)
    surfaces = re.findall(r"\bprotectedSurface\s*\(\s*" + STRING, registry)
    if not re.search(r"\baccess\s*:\s*['\"]host_protected['\"]", helper):
        problems.append(f"{WEB}: protected surfaces must retain host protection")
        surfaces = []
    for host, size in SCOPES:
        if host != "web":
            continue
        projection[Key("core/navigation.sidebar", "settings", "web", size)] = Default(True, None, protected)
        for region in surfaces:
            projection[Key(region, "", "web", size)] = Default(True, None, True)


def shipped_header_fallback(key, recommended, fallback):
    """These three pre-adoption Web buttons still ship pinned on phones, not in the recommended menu."""
    return (key.host == "web" and key.form_factor == "compact" and key.region == "core/conversation.header"
            and recommended == "more" and fallback == "pinned" and key.entry_id in {
                "core/conversation.locate-in-sidebar", "core/conversation.session-overview", "core/conversation.new-chat"})


def snapshot(files, *, include_legacy=True):
    """Incremental callers include historical mismatches so they cannot return after being fixed."""
    sources = {path: text if path == BEHAVIOR else source_without_comments(text) for path, text in files.items()}
    problems = []
    projection = server_projection(sources)
    scopes = supported_scopes(projection)
    clients = client_projection(sources, problems)
    for key in sorted(projection.keys() | clients.keys()):
        server = projection.get(key, UNSUPPORTED)
        client = clients.get(key, UNSUPPORTED)
        if server.supported != client.supported:
            reason = "missing registration" if server.supported else "no server binding"
            problems.append(f"{key.host}: {reason} for {key.region}: {key.entry_id} ({key.host}:{key.form_factor})")
        if not server.supported:
            continue
        if client.protected:
            projection[key] = server._replace(protected=True)
        if key.entry_id == "core/message.answer-body" and (not client.protected or server.default_visibility != "pinned"):
            problems.append(f"{key} must stay protected and pinned")
        recommended, fallback = server.default_visibility, client.default_visibility
        if fallback and recommended != fallback and (include_legacy or not shipped_header_fallback(key, recommended, fallback)):
            problems.append(f"{key} recommends {recommended} but the client defaults to {fallback}")
    host_protections(sources, projection, problems)
    try:
        check_behavior(json.loads(sources[BEHAVIOR]), scopes)
    except PlacementError as error:
        problems.append(f"{BEHAVIOR}: {error}")
    except (KeyError, TypeError, ValueError, AttributeError, IndexError) as error:
        raise PlacementError(f"{BEHAVIOR}: cannot read behavior fixture: {error}") from error
    return Snapshot(projection, problems)


def failures(sources):
    return snapshot(sources, include_legacy=False).problems
