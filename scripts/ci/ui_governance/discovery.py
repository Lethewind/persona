"""Production client boundaries and the small, shared interaction allowlist."""
from collections import Counter
from html.parser import HTMLParser
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "test"))
import module_classification as classification


CLASSIFICATION = "schema/module-classification.txt"
# Runtime resolution probes these file extensions in order before any index module.
SCRIPTS = (".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs")
ROOTS = ("web/src/", "apple/", "android/", "harmony/", "desktop/", "browser-extension/")
# Third-party vendored minified render bundles (e.g. mermaid.min.js, katex.min.js) live under
# client resource render directories alongside first-party scripts (render.js, preview_pick.js).
# Keep the exclusion strictly to those render-resource directories and *.min.{js,mjs,cjs} so
# first-party scripts and application sources under ROOTS remain governed.
VENDORED_RENDER_BUNDLE = re.compile(
    r"^(?:android/core/designsystem/src/main/assets/render/"
    r"|apple/Persona/Resources/Render/"
    r"|harmony/entry/src/main/resources/rawfile/render/)"
    r"[^/]+[.]min[.](?:js|mjs|cjs)$"
)
TEST = re.compile(r"(?:^|/)(?:__tests__|tests?|androidTest|ohosTest|testdata|fixtures|node_modules|build|e2e|"
                  r"[^/]*Tests)/|(?:[.](?:spec|test)|Tests?)\.[^.]+$", re.I)
SETTINGS = re.compile(r"^web/src/views/settings(?:-v2)?/|^apple/Persona/Views/Settings/|"
                      r"^android/feature/settings/|^harmony/.*/settings/", re.I)
CATEGORY = re.compile(r"^Settings(?:Home|Entries|Navigation|View|V2|Categor)|^Categor|^registry\.", re.I)


def loom_screen(path):
    """Historical helper retained for archived slot retirement ledger paths (#45641)."""
    return (path.startswith("apple/Mac/Sources/PersonaMacLoom/Screens/") and path.endswith(".loom")
            and not TEST.search(path))


def android_xml(path):
    return (path.startswith("android/") and not TEST.search(path)
            and re.fullmatch(r".+/src/main/res/xml(?:-[^/]+)?/[^/]+[.]xml", path) is not None)


def system_manifest(path):
    if TEST.search(path):
        return False
    if path.startswith("apple/"):
        return path.endswith((".yml", ".yaml", "/Info.plist", "-Info.plist", ".entitlements"))
    if path.startswith("android/"):
        return path.endswith("/src/main/AndroidManifest.xml")
    if path.startswith("harmony/"):
        return (path.endswith("/module.json5") or
                "/resources/base/profile/" in path and path.endswith((".json", ".json5")))
    return False


def vendored_render_bundle(path):
    """Third-party minified JS bundles stored in client render resource directories."""
    return bool(VENDORED_RENDER_BUNDLE.match(path))


def production(path):
    if go_ui_host(path):
        return True
    if vendored_render_bundle(path):
        return False
    return (path.startswith(ROOTS) and not TEST.search(path) and
            (path.endswith(SCRIPTS + (".swift", ".kt", ".ets", ".html", ".xml")) or
             loom_screen(path) or path == "browser-extension/manifest.json" or system_manifest(path)))


# Go-hosted companion UI surfaces do not live under a client root, but they are still managed UI hosts. The Windows
# Link tray (server/internal/linktray) projects one Go action catalog into both its native Win32 menu and its embedded
# WebView2 panel. Recognition stays narrow to that package's production UI sources so ordinary server Go stays out of
# the client guards.
GO_UI_HOST_PREFIX = "server/internal/linktray/"
GO_UI_SUFFIXES = (".go", ".js", ".html", ".css")


def go_ui_host(path):
    """A production source of the Go-hosted Windows Link UI surface."""
    return (path.startswith(GO_UI_HOST_PREFIX) and path.endswith(GO_UI_SUFFIXES)
            and not TEST.search(path))


def _without_go_rules(text):
    """Blank Go classification lines for client-only ownership.

    Ownership only classifies client units (web/apple/gradle/harmony paths; desktop and browser-extension prefixes carry
    no rules yet), so Go rules are irrelevant to it. `classification.parse` rejects a duplicate `go` line, and an
    unrelated Go PR temporarily landing one would otherwise make every UI governance run fail closed. Drop those lines
    while preserving line numbers, so malformed or duplicate client lines still report the original file location.
    The strict whole-repo check in scripts/test/module_classification.py keeps validating every Go line unchanged.
    """
    lines = text.splitlines()
    for index, raw in enumerate(lines):
        if raw.split("#", 1)[0].strip().split()[:1] == ["go"]:
            lines[index] = ""
    return "\n".join(lines) + ("\n" if text.endswith("\n") else "")


class Ownership:
    def __init__(self, text, pages=()):
        self.pages = pages
        self.modules, self.rules = classification.parse(_without_go_rules(text))

    def internal(self, path):
        """Identify cross-owner mounts and moves. Never skip a source based on ownership."""
        if SETTINGS.match(path) and not CATEGORY.match(path.rsplit("/", 1)[-1]):
            return True
        kind = path.partition("/")[0]
        if kind == "android":
            unit = ":" + path.partition("/src/")[0].partition("/")[2].replace("/", ":")
            target, _ = classification.classify(unit, "gradle", self.rules)
            return target in self.modules
        unit = path.rpartition("/")[0]
        while unit:
            target, _ = classification.classify(unit, kind, self.rules)
            if target is not None:
                return target in self.modules
            unit = unit.rpartition("/")[0]
        return False


# Match the operation, never a substring of an action ID, a test selector or translated copy.
REQUIRED = re.compile(r"(?:on|handle)?(?:confirm|cancel|close|dismiss|expand|collapse|toggleExpanded|"
                      r"copy(?:Text|ToClipboard|Message|Link)?|writeText|(?:go|navigate)?back|retry|"
                      r"send(?:Message)?|stop(?:Generation)?|approve(?:Request)?|pair(?:Device)?|"
                      r"recover|restore|openSettings|showSettings)(?:Button)?", re.I)


def atomic(target):
    if not re.fullmatch(r"[\w.:]+", target):
        return False
    return bool(REQUIRED.fullmatch(re.split(r"[.:]", target)[-1]))


# Managed core shell hosts do not get the broad callback-name exemption. A verb-shaped name is
# trivially renamed to launder a real business action inside a shell (`val expand = onOpen`, a
# renamed `onConfirm`/`onStop` prop), so matching the broad REQUIRED family cannot prove a
# harmless operation there. Only the two operations whose sole effect is dismissing the immediate
# surface stay name-atomic. Everything else in a registered shell must come from a managed slot,
# placement or protected essential control instead of relying on its callback name.
SHELL_REQUIRED = re.compile(r"(?:on|handle)?(?:close|dismiss)(?:Button)?", re.I)


def shell_atomic(target):
    if not re.fullmatch(r"[\w.:]+", target):
        return False
    return bool(SHELL_REQUIRED.fullmatch(re.split(r"[.:]", target)[-1]))


class Markup(HTMLParser):
    def __init__(self, path):
        super().__init__()
        self.ids = set()
        self.entries = Counter()
        self.shortcut_resource = android_xml(path)
        self.preferences = ({"toggle-selection-btn", "toggle-annotate-btn", "toggle-inpage-hotkeys",
                             "toggle-context-menus"} if path == "browser-extension/popup.html" else set())

    def handle_starttag(self, tag, attrs):
        if tag == "shortcut" and self.shortcut_resource:
            return  # Only enabled shortcuts linked to a public component ship.
        fields = dict(attrs)
        if fields.get("id"):
            self.ids.add(fields["id"])
        if (tag == "input" and fields.get("type") == "checkbox" and fields.get("id") in self.preferences
                and "checked" not in fields and "role" not in fields and not any(k.startswith("on") for k in fields)):
            self.preferences.remove(fields["id"])
            return
        if (tag in {"button", "a", "option", "switch", "imagebutton", "togglebutton", "shortcut"}
                or tag == "input" and fields.get("type") in {"button", "checkbox", "radio"}
                or tag == "item" and "android:id" in fields
                or fields.get("role") in {"button", "link", "switch", "menuitem"} or "onclick" in fields):
            target = fields.get("onclick") or fields.get("android:onclick") or ""
            if not atomic(target.removesuffix("()")):
                key = tuple(fields.get(k) or "" for k in ("id", "href", "value", "android:id", "android:shortcutid"))
                self.entries[tag, key, target] += 1


def system_entries(path, text):
    if path == "browser-extension/manifest.json":
        manifest = json.loads(text or "{}")
        entries = Counter(("command", name) for name in manifest.get("commands", {}))
        for name in ("action", "side_panel", "options_ui"):
            if name in manifest:
                value = manifest[name]
                entries[name, value.get("default_popup") or value.get("default_path") or value.get("page")] += 1
        return entries
    parser = Markup(path)
    parser.feed(text)
    parser.close()
    return parser.entries
