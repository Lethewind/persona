"""Check ArkUI ownership and compare component mounts with the branch point.

Use the native slot inventory and its ArkTS lexer. The Git parent supplies existing
mounts, so there is no second list of feature exceptions to maintain.
"""
import argparse
from collections import Counter
from pathlib import Path
import posixpath
import sys
from typing import NamedTuple

ROOT = Path(__file__).resolve().parents[2]
ETS = 'harmony/entry/src/main/ets/'
sys.path.insert(0, str(ROOT / 'scripts/ci'))
from changed_ratchets import CheckError, Repository
from ui_governance import native_host_guard as native, slots

CATALOG = slots.local()
SURFACES = {'navigation', 'conversation-row', 'conversation-header', 'hover-deck', 'message-actions', 'conversation-tools'}
HOSTS = {path.removeprefix(ETS).removesuffix('.ets') for (path, _), roles in CATALOG.locations.items()
         if path.startswith(ETS) and any(surface in SURFACES for _, surface, _, _ in roles)}
# Composition and controller files with no independent action slots of their own.
HOSTS.update({'pages/IndexRouteHelpers', 'components/ShellOverlayHost', 'components/ConversationControllers',
              'components/ConversationVoiceHost', 'components/ConversationFallbackSlot', 'components/AssistantWelcome',
              'components/ShellNeedsYou', 'components/ConversationArchivedBanner', 'components/ConversationAsideProvenanceBanner',
              'components/ConversationDesktopWaitCard', 'components/ConversationSpaceCategoriesStrip'})

# Fragments are private leaves of Index, not hosts. The value is the original
# Index builder; an import alone, or a call in a different builder, is not a mount.
INDEX = 'pages/Index.ets'
NAV = 'components/ShellNavigationHost'
BANNER = 'components/ShellBannerOverlayHost'
SHEETS = 'components/ShellTransientSheets'
FOLD = 'components/ShellFoldWorkbenchHost'
MODALS = 'components/ShellModalSheetsHost'
# The scanner is generation-keyed in Index. Only these existing modal anchors
# cross the split; a new presentation isn't a layout-only change.
MODAL_CONTENT = ('quickPaletteSheet', 'groupEditorSheet', 'topicsSheetContent', 'phoneSettings',
                 'directionPermissionsSheet', 'backgroundActivitySheet', 'forwardPickerContent', 'inChatScreenSheetSystem')

ROUTES = 'models/ShellRoutes'
LAUNCH = 'models/ShellAgentLaunch'
PHONE = 'models/ShellPhoneNavigation'
WORKSTATION = 'models/ShellWorkstation'
MODELS = {PHONE: 'ShellPhoneNavigation', WORKSTATION: 'ShellWorkstation',
          ROUTES: 'ShellRoutes', LAUNCH: 'ShellAgentLaunch',
          'models/ShellNavigationCommands': 'executeShellQuickCommand'}
INDEX_FRAGMENTS = {
    **{model: {} for model in MODELS},
    NAV: {'ShellNavigationHost': 'primaryContent', 'ShellPhonePlaces': 'themedPhonePlaces',
          'ShellPeerTitle': 'peerTitle', 'ShellPeerSegment': 'compactPlaces',
          'ShellDrawerLabel': 'spaceRowLabel', 'ShellAssistantLabel': 'assistantHeading',
          'ShellTopScrim': 'phoneTopScrollScrim', 'ShellDrawerBackdrop': 'build'},
    FOLD: {'ShellFoldWorkbenchHost': 'build', 'ShellFoldTopPane': 'build', 'ShellFoldScreenPane': 'build'},
    MODALS: {'ShellModalSheetsHost': 'build'},
    BANNER: {'ShellBannerOverlayHost': 'build'}, SHEETS: {'ShellTransientSheets': 'build'},
}
HELPERS = {BANNER: {'activeVoiceTarget', 'isViewingActiveVoiceChat', 'toastBottomOffset',
                    'confirmStopWorkspaceRecording', 'sendClipboardOffer', 'insertClipboardOffer'},
           SHEETS: {'ShellSheetState'}}
# Typed inputs introduced by the split (not a license to import other symbols
# from these modules). Every other dependency must come from the Git owner.
INPUTS = {NAV: {(PHONE, MODELS[PHONE])}, BANNER: {(WORKSTATION, MODELS[WORKSTATION])},
          FOLD: {(WORKSTATION, MODELS[WORKSTATION])}, MODALS: {(ROUTES, MODELS[ROUTES])}}
ARKUI = 'package:@kit.ArkUI'
TYPE_INPUTS = {owner: {(ARKUI, 'UIContext')} for owner in (BANNER, PHONE, WORKSTATION)}

CONVERSATION = 'components/Conversation.ets'
TRANSCRIPT = 'components/ConversationTranscriptList'
ROW = 'components/ConversationMessageRow'
STREAM = 'components/ConversationStreamOverlay'
DOCK = 'components/ConversationDecisionDock'
DOCK_MODEL = 'models/ConversationDecisionDockModel'
MESSAGES = 'models/ConversationMessages.ets'
CONVERSATION_MODELS = {DOCK_MODEL: 'ConversationDecisionDockModel', MESSAGES.removesuffix('.ets'): 'ConversationMessages'}
MODELS[DOCK_MODEL] = CONVERSATION_MODELS[DOCK_MODEL]
INPUTS[DOCK] = {(DOCK_MODEL, MODELS[DOCK_MODEL])}
TYPE_INPUTS[DOCK_MODEL] = {(ARKUI, 'UIContext')}
UI_PATHS = ('components/', 'pages/', 'modules/', 'features/')
PRESENTATIONS = {
    'bindSheet', 'bindContextMenu', 'bindMenu', 'bindPopup', 'bindSelectionMenu', 'showAlertDialog',
    'bindContentCover', 'bindTips', 'openCustomDialog', 'openCustomDialogWithOptions', 'updateCustomDialog',
    'closeCustomDialog', 'showDialog', 'showActionMenu', 'CustomDialogController', 'AlertDialog.show',
    'ActionSheet.show', 'TextPickerDialog.show', 'DatePickerDialog.show', 'TimePickerDialog.show', 'CalendarPickerDialog.show',
}

# Slots render host-owned controls without importing them. Count calls per builder,
# including both compactPlaces branches and the two distinct agentsList owners.
SLOT_CALLS = {
    NAV: {'railShell': ('personaButton', 'agentsButton', 'expandButton', 'palette', 'agentsList'),
          'build': ('projectRoot', 'agentsList'), 'personaRail': ('railEntries',),
          'personaList': ('connectionState', 'mainEntry', 'sidebarChats', 'widePlaces'),
          'ShellPeerTitle.build': ('shellMenu',), 'ShellPhonePlaces.build': ('compactPlaces', 'compactPlaces'),
          'ShellPeerSegment.build': ('persona', 'agents')},
    FOLD: {'build': ('panes',), 'ShellFoldTopPane.build': ('navigation',), 'ShellFoldScreenPane.build': ('screen',)},
    MODALS: {'quickPaletteSheet': ('palette',), 'groupEditorSheet': ('editor',), 'topicsSheetContent': ('topics',),
             'phoneSettings': ('settings',), 'directionPermissionsSheet': ('permissions',),
             'inChatScreenSheetSystem': ('screen',)},
    BANNER: {'build': ('demo', 'activeRecording')},
    SHEETS: {'autoChatsSheetContent': ('autoChats',), 'TransientSheetTheme.build': ('content',)},
    # Include the fallback item generator and each specialized Repeat template.
    TRANSCRIPT: {'transcriptList': ('notice', 'welcome', 'history', 'unreadSeparatorRow',
                                    *('message',) * 6, 'questionCard', 'questionCard',
                                    'workBody', 'workBody', 'processHeader', 'processHeader'),
                 'readingContent': ('latest',)},
    DOCK: {'build': ('history', 'editor', 'tasks', 'fallback'), 'ConversationInteractionDock.build': ('controls',)},
    ROW: {'messageBody': ('inlineEdit',), 'MessageSurface.build': ('content',)},
    STREAM: {'readingContent': ('navigation',), 'ConversationLatestOverlay.build': ('latestControl',)},
    CONVERSATION.removesuffix('.ets'): {'MessageTimeTarget.build': ('content', 'content')},
}

# Only Conversation may wire these exports. Each is imported and mounted exactly
# once in its owning builder. Fragments inherit budgets, not host privileges.
CONVERSATION_FRAGMENTS = {
    DOCK: {'ConversationDecisionDock': 'decisionDock', 'ConversationInteractionDock': 'interactionPane'},
    TRANSCRIPT: {'ConversationTranscriptList': 'readingPane'},
    ROW: {'ConversationMessageRow': 'messageRow', 'ConversationMessageBubble': 'messageBody',
          'ConversationReplyAttribution': 'messageBody'},
    STREAM: {'ConversationStreamOverlay': 'readingContent', 'ConversationLatestOverlay': 'readingLatestSlot',
             'ConversationStreamActivity': 'messageBody'},
}
TRACKED = HOSTS | CONVERSATION_FRAGMENTS.keys()
CONVERSATION_FILES = {CONVERSATION} | {target + '.ets' for target in CONVERSATION_FRAGMENTS}
# Index fragments share shell import restrictions but have their own transfer budget.
GOVERNED = TRACKED | INDEX_FRAGMENTS.keys() | CONVERSATION_MODELS.keys()


def conversation_wiring(target):
    yield 'import declaration', target, 'named'
    for name, scope in CONVERSATION_FRAGMENTS[target].items():
        yield 'import', target, name
        yield scope, target, name


# Mixed files also export ordinary controls and helpers. A named import of these
# never grants access to the menu builders or the sidebar itself.
SHARED = {
    'components/RemovalActions': {'canDeleteConversationRecord', 'confirmAndDeleteAssistantConversation',
                                   'MachineRemoveSection', 'LookSheetScope'},
    'components/SidebarConversationGroups': {'sidebarGroupColor'},
    'components/WorkspacePlacementTabs': {'WorkspacePlacementTabs'},
}


class Binding(NamedTuple):
    name: str
    type_only: bool = False


def imports(source):
    """Yield declaration spans and original/local names, including re-exports."""
    w = source.words
    for i, token in enumerate(w[:-1]):
        if token not in ('import', 'export', 'require') or (i and w[i - 1] == '.'):
            continue
        j = i + 1
        names = {}
        if w[j] == '(':
            if w[j + 2:j + 3] != [')'] or not native.literal(w[j + 1:j + 2]) or '${' in w[j + 1]:
                yield '<computed module>', {}, i, j + 1
                continue
            j += 1
        elif w[j][0] not in "'\"`":
            j += w[j] == 'type'
            if token == 'import' and w[j] not in ('{', '*'):
                names[w[j]] = Binding('default')
                j += 1
                j += w[j] == ','
            if w[j] == '{':
                for a, b in source.arguments(j):
                    inline_type = w[a] == 'type' and a + 1 < b and w[a + 1] != 'as'
                    names[w[b - 1]] = Binding(w[a + 1] if inline_type else w[a], inline_type)
                j = source.ends[j] + 1
            elif w[j] == '*':
                if w[j + 1:j + 2] == ['as'] and j + 2 < len(w):
                    names[w[j + 2]] = Binding('*')
                    j += 3
                else:
                    names['*'] = Binding('*')
                    j += 1
            if w[j:j + 1] != ['from']:
                continue
            j += 1
        target = native.literal(w[j:j + 1])
        if target:
            yield target, names, i, j + 1


def dependencies(path, source):
    for specifier, names, start, end in imports(source):
        if specifier.startswith('.'):
            target = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
            target = target.removesuffix('.ets').removesuffix('.ts')
        else:
            target = 'package:' + specifier
        yield target, names, source.words[start:end]


def named_import(declaration, bindings):
    return (declaration[:2] == ['import', '{'] and bindings and
            all(not binding.type_only for binding in bindings.values()))


def violations(path, source, new_component):
    owner = path.rsplit('.', 1)[0]
    for target, bindings, declaration in dependencies(path, source):
        names = {binding.name for binding in bindings.values()}
        if target == 'package:<computed module>':
            yield f'{path}: cannot verify ownership of a computed module import'
        elif '\\' in target:
            yield f'{path}: cannot verify ownership of an escaped module specifier'
        elif owner in MODELS and (target in HOSTS or target.startswith(('components/', 'pages/'))):
            yield f'{path}: non-UI fragment cannot import {target}'
        elif owner in MODELS and (target == ARKUI or target.startswith('package:@ohos.arkui.')) and (
                declaration[:2] != ['import', 'type'] and (not bindings or any(not b.type_only for b in bindings.values()))):
            yield f'{path}: non-UI fragment cannot import runtime symbols from {target}'
        elif target in INDEX_FRAGMENTS:
            allowed = ({MODELS[target]} if target in MODELS else INDEX_FRAGMENTS[target].keys() | HELPERS.get(target, set()))
            if path != INDEX:
                allowed = {name for provider, name in INPUTS.get(owner, set()) if provider == target}
            if not named_import(declaration, bindings) or not names <= allowed:
                yield f'{path}: {target} is a private Index fragment; use only its named inputs'
        elif target == DOCK_MODEL:
            if path not in (CONVERSATION, DOCK + '.ets') or declaration[:2] != ['import', '{']:
                yield f'{path}: only Conversation and its dock may import {target} directly'
            elif path == CONVERSATION and any(local != binding.name for local, binding in bindings.items()):
                yield f'{path}: do not alias imported UI from {target}'
        elif target in CONVERSATION_FRAGMENTS:
            module = target.split('/')[-1]
            specifiers = [token for name in CONVERSATION_FRAGMENTS[target] for token in (name, ',')][:-1]
            if (path != CONVERSATION or declaration[:-1] != ['import', '{', *specifiers, '}', 'from']
                    or native.literal(declaration[-1:]) != './' + module):
                yield f'{path}: only Conversation may directly import the named {module} fragment'
        elif target in HOSTS and (owner in INDEX_FRAGMENTS or new_component) and owner not in CONVERSATION_FRAGMENTS:
            yield f'{path}: components cannot acquire a shell host dependency on {target}'
        elif owner.startswith('core/') and target.startswith(UI_PATHS):
            yield f'{path}: Core cannot import UI from {target}'
        elif owner not in HOSTS and target in HOSTS:
            if owner in CONVERSATION_FRAGMENTS or not names or not names <= SHARED.get(target, set()):
                yield f'{path}: {target} is a shell implementation. Use a Core contract or a callback.'
        elif owner in GOVERNED and target not in HOSTS and target.startswith(('pages/', 'features/', 'modules/')):
            yield f'{path}: route {target} through Core instead of importing a feature into the shell'
        elif owner in GOVERNED and target in ('core/ConversationPlacements', 'core/SecondaryPlacements', 'core/UIPlacementProjection'):
            if not names or names & {'conversationHeaderLayout', 'conversationActionLayout',
                                                  'secondaryPlacementLayout', 'projectUIPlacements', 'nativePlacementActions'}:
                yield f'{path}: use ShellHosts for the owner and window placement projection'


def structs(source):
    w = source.words
    for i, word in enumerate(w[:-2]):
        if word == 'struct' and w[i + 2] == '{':
            yield w[i + 1], i + 2


def builder_regions(path, source):
    """Real ArkUI declarations, not calls to a builder or methods with the same spelling."""
    w = source.words
    owner = Path(path).stem
    for struct, start in structs(source):
        for j in source.direct(start):
            if w[j + 1:j + 2] != ['(']:
                continue
            decorator = j - 1
            if w[decorator] in ('private', 'public', 'protected'):
                decorator -= 1
            if w[j] != 'build' and not (w[decorator - 1] == '@' and w[decorator] in ('Builder', 'LocalBuilder')):
                continue
            body = source.body(j)
            if body is not None:
                scope = w[j] if struct == owner else f'{struct}.{w[j]}'
                yield body + 1, source.ends[body], scope


def slot_violations(path, source):
    """Check both ends of every slot even when the comparison tree is HEAD."""
    w = source.words
    contract = SLOT_CALLS[path.removesuffix('.ets')]
    expected = Counter((scope, slot) for scope, slots in contract.items() for slot in slots)
    fields = {(scope.rpartition('.')[0] or Path(path).stem, slot) for scope, slot in expected}
    declared = Counter((owner, w[i + 2]) for owner, start in structs(source) for i in source.direct(start)
                       if w[i:i + 2] == ['@', 'BuilderParam'])
    for owner, name in fields | declared.keys():
        if declared[owner, name] != int((owner, name) in fields):
            yield f'{path}: unexpected or missing @BuilderParam {owner}.{name}'

    # The question sheet now binds directly on the transcript mount, not inside the fragment.
    if path == CONVERSATION:
        expected['readingPane', 'questionContent'] = 1
    slots = {name for _, name in expected}
    regions = list(builder_regions(path, source))
    calls = Counter()
    for i, name in enumerate(w):
        if name not in slots or w[i - 2:i] != ['this', '.']:
            continue
        scope = next((s for a, b, s in regions if a <= i < b), '<outside builder>')
        if path in CONVERSATION_FILES:
            # Transcript slots may take an entry; Index slots are always nullary.
            if w[i + 1:i + 2] != ['(']:
                yield f'{path}: invoke slot {name} directly in its builder'
                continue
            if path == DOCK + '.ets' and w[i + 2] != ')':
                yield f'{path}: dock slot {name} must be parameterless'
        elif w[i + 1:i + 3] != ['(', ')']:
            yield f'{path}: invoke builder slot {name} directly'
        calls[scope, name] += 1
    for scope, name in expected.keys() | calls.keys():
        count, actual = expected[scope, name], calls[scope, name]
        if actual != count:
            if path in CONVERSATION_FILES:
                yield f'{path}: expected {count} calls to slot {name} in {scope}, found {actual}'
            else:
                yield f'{path}: builder slot {name} in {scope}: expected {count} calls, got {actual}'


def component_imports(path, source):
    for target, names, declaration in dependencies(path, source):
        if target.startswith(('components/', 'pages/')):
            kind = declaration[0] + (' type' if declaration[1] == 'type' else '')
            yield kind, target, names


def import_budget(kind, target, names):
    yield kind + ' declaration', target, 'named' if names else '*'
    for binding in names.values():
        yield kind + (' type' if binding.type_only else ''), target, binding.name


def component_providers(declarations):
    """Only value imports introduce local component bindings, never re-exports or type imports."""
    return {local: (target, binding.name) for kind, target, names in declarations if kind == 'import'
            for local, binding in names.items() if not binding.type_only}


def component_annotation(source, index):
    """Recognize declarations, not object initializers or the false arm of a ternary."""
    w = source.words
    j = index - 1
    while j >= 2 and w[j] in ('|', '&') and w[j - 1].isidentifier():
        j -= 2
    if w[j] == '=':
        return j >= 2 and w[j - 2] == 'type'
    if j < 2 or w[j] != ':':
        return False
    if w[j - 1] == ')':
        # `flag ? foo() : Control` also has a ')' before the colon. A method
        # return type must lead into its body (or an arrow), not a value.
        end = index + 1
        while w[end:end + 2] == ['[', ']']:
            end += 2
        return w[end:end + 1] in (['{'], ['=>'], ['|'], ['&'])
    if w[j - 2] in ('const', 'let', 'var', 'private', 'public', 'protected', 'readonly', '(') or w[j - 3:j - 2] == ['@']:
        return True
    if w[j - 2] in ('{', ';', ','):
        # A parameter or field may follow a comma or brace just like `{ Body: Control }`.
        start = max((a for a, b in source.ends.items() if a < j < b), default=0)
        return w[start] == '(' or (start >= 2 and w[start - 2] in ('class', 'struct', 'interface', 'type'))
    return False


def component_aliases(path, source):
    """A local alias bypasses call counting even when every budgeted mount remains."""
    providers = component_providers(component_imports(path, source))
    for target, bindings, declaration in dependencies(path, source):
        if declaration[0] == 'import' and declaration[1] != 'type' and target.startswith('design/') and target not in {
                'design/Tokens', 'design/Strings', 'design/Motion', 'design/Colors', 'design/PhoneStyle',
                'design/Controls', 'design/IconActions', 'design/Symbols'}:
            for local, binding in bindings.items():
                if not binding.type_only:
                    providers[local] = (target, binding.name)
    controls = {local for local, (_, name) in providers.items() if name[0].isupper()}
    w = source.words
    imported = {i for _, _, a, b in imports(source) for i in range(a, b)}
    for i, name in enumerate(w):
        if name not in controls or i in imported or w[i + 1:i + 2] == ['('] or not i:
            continue
        # Look through grouping parentheses, and also catch call-argument aliasing (`identity(Control)`).
        j = i - 1
        while j and w[j] == '(':
            j -= 1
        call_arg = False
        if w[i - 1] == '(' and i >= 2 and (w[i - 2].isidentifier() or w[i - 2] in (')', ']')) and w[i - 2] not in (
                'if', 'while', 'for', 'switch', 'catch', 'return', 'typeof'):
            call_arg = path != CONVERSATION or (i >= 3 and w[i - 3] in ('=', '=>', 'return', '?', ':', '[', '|', '&'))
        elif w[j] == ',' and path == CONVERSATION:
            open_call = max((a for a, b in source.ends.items() if a < i < b), default=None)
            if open_call is not None and w[open_call] == '(' and open_call >= 1 and w[open_call - 1].isidentifier():
                if open_call < 2 or w[open_call - 2] not in ('=', '=>', 'return', '?', ':', '[', '|', '&'):
                    continue
        if (w[j] in ('=', '=>', 'return', '?', ':', '[', '|', '&', ',') or call_arg) and not component_annotation(source, i):
            yield f'{path}: do not alias imported control {name}; mount it directly'


def component_calls(path, source, declarations):
    providers = component_providers(declarations)
    split_host = path in CONVERSATION_FILES
    scopes = CATALOG.builders.get(ETS + path, set())
    regions = list(builder_regions(path, source) if split_host else native.regions(ETS + path, source, scopes))
    words = source.words
    for i, name in enumerate(words[:-1]):
        if name in providers and words[i + 1] == '(' and words[i - 1] not in ('.', 'new'):
            target, original = providers[name]
            scope = next((s for a, b, s in regions if a <= i < b), 'shell')
            yield i, ('shell' if target in HOSTS and not split_host else scope), target, original


def mounts(path, source):
    """Count calls by provider and slot, separately from declaration and symbol budgets."""
    declarations = list(component_imports(path, source))
    for kind, target, names in declarations:
        if path == INDEX and target in INDEX_FRAGMENTS:
            continue  # Checked by index_wiring.
        if path in CONVERSATION_FILES:
            yield from import_budget(kind, target, names)
        else:
            yield 'import', target, 'named' if names else '*'
    for _, scope, target, name in component_calls(path, source, declarations):
        if path != INDEX or name not in INDEX_FRAGMENTS.get(target, {}):
            yield scope, target, name


def destination(scope, target, name):
    """Map an original mount to the fragment and builder that inherit it, never a pooled budget."""
    if target in HOSTS or target in CONVERSATION_FRAGMENTS:
        return None
    if (scope, target, name) == ('blockingContent', 'components/AgentPendingCards', 'AgentPendingCards'):
        return DOCK, 'build'
    if scope == 'transcriptList' or (scope, target, name) == (
            'readingContent', 'components/ChatEdgeScrubOverlay', 'ChatEdgeScrubOverlay'):
        return TRANSCRIPT, scope
    if scope == 'readingContent':
        return STREAM, scope
    if scope == 'replyAttribution':
        return ROW, 'ConversationReplyAttribution.build'
    if scope in ('workImages', 'userImages', 'workBody', 'taskInstructions'):
        return ROW, scope
    if scope == 'messageBody':
        # Disclosure, attached replies and child session navigation remain in the host.
        if name in ('Disclosure', 'CardReplyAttachedList', 'ChildSessionCard'):
            return None
        if name in ('AssistantMessage', 'MarkdownText'):
            return ROW, 'ConversationMessageBubble.messageBody'
        return ROW, scope
    return None


def split_baselines(source, splitting):
    """Partition the original host's inventory without taking any credit from the new files."""
    host = Counter()
    children = {target: Counter() for target in splitting}
    declarations = list(component_imports(CONVERSATION, source))
    excluded = {i for _, _, start, end in imports(source) for i in range(start, end)}
    moved = {target: set() for target in splitting}
    for i, scope, target, name in component_calls(CONVERSATION, source, declarations):
        route = destination(scope, target, name)
        if route and route[0] in splitting:
            child, builder = route
            children[child][builder, target, name] += 1
            excluded.add(i)
            moved[child].add(source.words[i])
        elif TRANSCRIPT in splitting and (scope, target, name) == (
                'transcriptList', 'components/AssistantWelcome', 'AssistantWelcome'):
            host['transcriptWelcomeSlot', target, name] += 1
        else:
            host[scope, target, name] += 1

    # One declaration can supply multiple owners, but only once per owner, with
    # only the symbols used there. Keep non-call references in the host too.
    remaining = {word for i, word in enumerate(source.words) if i not in excluded}
    for kind, target, names in declarations:
        transferred = set()
        for child, locals_ in moved.items():
            bindings = {local: binding for local, binding in names.items()
                        if kind == 'import' and not binding.type_only and local in locals_}
            if bindings:
                children[child].update(import_budget(kind, target, bindings))
                transferred.update(bindings)
        retained = {local: binding for local, binding in names.items() if local not in transferred or local in remaining}
        if retained or not transferred:
            host.update(import_budget(kind, target, retained))
    for child in splitting:
        host.update(conversation_wiring(child))
    return {CONVERSATION: host, **{child + '.ets': budget for child, budget in children.items()}}


def message_model_imports(path, source):
    """Presentation state may measure and scroll, but cannot import a UI surface."""
    for provider, names, declaration in dependencies(path, source):
        specifier = provider.removeprefix('package:')
        target = posixpath.normpath(specifier).removesuffix('.ets').removesuffix('.ts')
        if (target.startswith(UI_PATHS) or target in HOSTS or
                (target.startswith('design/') and target not in {'design/Tokens', 'design/Strings', 'design/Motion'})):
            yield f'{path}: message model cannot import UI from {target}'
        if specifier.startswith('@ohos.arkui'):
            yield f'{path}: message model cannot import ArkUI module {specifier}'
        if specifier == '@kit.ArkUI':
            allowed = all(binding.name == 'LengthMetrics' or
                          (binding.name == 'UIContext' and (binding.type_only or declaration[1] == 'type'))
                          for binding in names.values())
            if declaration[0] != 'import' or not names or not allowed:
                yield f'{path}: message model only permits LengthMetrics and type UIContext from @kit.ArkUI'


def model_ui(path, source):
    """Reject passive mounts and local components even when comparing against HEAD."""
    message = path.removesuffix('.ets') in CONVERSATION_MODELS
    label = 'message model' if message else 'non-UI fragment'
    decorators = {'Builder', 'LocalBuilder', 'BuilderParam', 'Component', 'ComponentV2'}
    conversions = {'Number', 'String', 'Boolean'}
    if message:
        decorators.update({'Entry', 'CustomDialog', 'Styles', 'Extend'})
        conversions.update({'Date', 'Array'})
    w = source.words
    for i, word in enumerate(w[:-1]):
        if word == '@' and w[i + 1] in decorators:
            content = '@' + w[i + 1] if message else 'ArkUI content'
            yield f'{path}: {label} cannot declare {content}'
        if word == 'struct' or (message and word == 'build' and w[i + 1] == '(' and w[i - 1] != '.'):
            content = 'a UI ' + word if message else 'ArkUI content'
            yield f'{path}: {label} cannot declare {content}'
        if not word[0].isupper() or word in conversions or w[i - 1] == 'new':
            continue
        if not message and (w[i - 1] == '.' or native.in_type_position(w, i)):
            continue
        if w[i + 1] == '(' or (message and word == 'Repeat' and w[i + 1] == '<'):
            yield f'{path}: {label} cannot mount {word}'


def fragment_controls(path, source):
    # Check even an unchanged child: a shallow checkout must not grandfather actions.
    conversation = path.removesuffix('.ets') in CONVERSATION_MODELS or path in CONVERSATION_FILES
    for _, kind, name, _ in native.page_actions(source, set(), strict=True):
        if conversation:
            yield f'{path}: keep page action {kind} {name} in Conversation'
        else:
            yield f'{path}: fragment cannot publish {kind} {name}'
    for kind, name in native.display_edges(source):
        if conversation:
            yield f'{path}: keep shell display rule {kind} {name} in Conversation'
        else:
            yield f'{path}: fragment cannot publish display edge {kind} {name}'
    w = source.words
    for i, word in enumerate(w):
        name = word
        if word == 'show' and i >= 2 and w[i - 1] == '.':
            receiver = i - 3 if w[i - 2] == '?' else i - 2
            name = w[receiver] + '.show'
        if name in PRESENTATIONS and (w[i + 1:i + 2] == ['('] or w[i + 1:i + 4] == ['?', '.', '(']
                                      or word == 'CustomDialogController' and i and w[i - 1] == 'new'):
            if conversation:
                yield f'{path}: keep {name} in Conversation'
            elif (path, name) not in {(SHEETS + '.ets', 'bindSheet'), (MODALS + '.ets', 'bindSheet'), (BANNER + '.ets', 'showAlertDialog')}:
                yield f'{path}: keep {name} in Index'
    if not conversation:
        return
    for i, word in enumerate(w[:-1]):
        if (w[i + 1] in ('(', '{') and (word in native.CONTROLS or native.extra_control(word))
                and not native.in_type_position(w, i) and native.control(source, i, strict=True)[1] is None):
            yield f'{path}: keep {word} in Conversation'
    for _, kind, name, _ in native.actions(ETS + path, source, 0, len(w), 'fragment', strict=True):
        yield f'{path}: keep shell action {kind} {name} in Conversation'


def fragment_dependencies(path, source):
    for target, bindings, declaration in dependencies(path, source):
        if declaration[:2] == ['import', '{'] and bindings:
            for type_only in (False, True):
                names = {local: b.name for local, b in bindings.items() if b.type_only == type_only}
                if names:
                    yield target, names, 'type' if type_only else 'import'
        else:
            form = 'type' if declaration[:3] == ['import', 'type', '{'] else 'unsupported'
            yield target, {local: binding.name for local, binding in bindings.items()}, form


def direct_calls(source, local):
    w = source.words
    return [i for i, word in enumerate(w[:-1]) if word == local and w[i + 1] == '(' and w[i - 1] not in ('.', 'new')]


def index_wiring(source, files):
    deps = list(fragment_dependencies(INDEX, source))
    regions = list(builder_regions(INDEX, source))
    w = source.words
    for target, components in INDEX_FRAGMENTS.items():
        if target + '.ets' not in files:
            yield f'{INDEX}: missing fragment file {target}.ets'
        imports = [names for provider, names, _ in deps if provider == target]
        if len(imports) != 1:
            yield f'{INDEX}: expected one named import from {target}'
        for names in imports:
            for local, original in names.items():
                if original in HELPERS.get(target, set()) and original != 'ShellSheetState':
                    # Only direct calls, not a second callable exported via an alias.
                    sites = direct_calls(source, local)
                    # A matching property key (toastBottomOffset: ...) is not a use.
                    uses = sum(word == local and w[i + 1:i + 2] != [':'] for i, word in enumerate(w))
                    if len(sites) > 1 or uses != 1 + len(sites):
                        yield f'{INDEX}: {target}.{original} may only be called directly once'
        for name, builder in components.items():
            locals_ = [local for names in imports for local, original in names.items() if original == name]
            sites = direct_calls(source, locals_[0]) if len(locals_) == 1 else []
            # An imported component is used directly, once. Do not let a second
            # mount escape the counter through an assignment or a builder alias.
            if (len(locals_) != 1 or w.count(locals_[0]) != 2 or len(sites) != 1 or
                    not any(a <= sites[0] < b and method == builder
                            for a, b, method in regions)):
                yield f'{INDEX}: mount {target}.{name} exactly once in Index.{builder}'


def imported_names(path, source, *, runtime_only=False):
    return Counter((target, name) for target, names, form in fragment_dependencies(path, source)
                   if not runtime_only or form == 'import' for name in names.values())


def mount_bindings(path, source):
    return {local: (target, name) for target, names, form in fragment_dependencies(path, source)
            if form == 'import' and (target.startswith(('components/', 'pages/')) or target == ARKUI)
            for local, name in names.items()}


def presentation_slots(path, source):
    fragment = path.removesuffix('.ets')
    expected = Counter(MODAL_CONTENT) if fragment == MODALS else Counter()
    regions = list(builder_regions(path, source))
    actual = Counter()
    w = source.words
    for i, name in enumerate(w[:-1]):
        # Dismiss-only controls have no page action, but still belong to Index.
        if (w[i + 1] in ('(', '{') and (name in native.CONTROLS or native.extra_control(name))
                and not native.in_type_position(w, i) and native.control(source, i, strict=True)[1] is None):
            yield f'{path}: keep {name} in Index'
        if name not in PRESENTATIONS:
            continue
        if w[i + 1:i + 4] == ['?', '.', '(']:
            yield f'{path}: unexpected optional presentation {name}'
        if w[i + 1] != '(':
            continue
        args = list(source.arguments(i + 1))
        if name == 'bindSheet' and len(args) >= 2 and any(a <= i < b and scope == 'build' for a, b, scope in regions):
            start, stop = args[1]
            if w[start:start + 2] == ['this', '.'] and w[start + 3:stop] == ['(', ')']:
                actual[w[start + 2]] += 1
                continue
        yield f'{path}: unexpected presentation {name}'
    for slot in expected.keys() | actual.keys():
        if actual[slot] != expected[slot]:
            yield f'{path}: sheet {slot}: expected {expected[slot]} anchors, got {actual[slot]}'


def arkui_type_reference(source, i):
    w = source.words
    if not native.in_type_position(w, i):
        return False
    if w[i - 1] != ':':
        return True
    # A colon also introduces an object value or a ternary branch. Accept
    # annotations on variables, return types, parameters and declared fields only.
    if w[i - 3] in ('let', 'const', 'var'):
        return True
    if w[i - 2] == ')':
        # Only a return-type annotation follows a function/method parameter list,
        # never a call inside a ternary branch (`flag ? fallback() : Control`).
        open_paren = next((a for a, b in source.ends.items() if b == i - 2), None)
        if open_paren is None:
            return False
        j = i + 1
        while j < len(w) and (w[j] in ('|', '&', '.', '<', '>', '[', ']', ',') or (
                j > i + 1 and w[j - 1] in ('|', '&', '.', '<', ',') and w[j][0].isalnum())):
            j += 1
        if w[j:j + 1] == ['=>']:
            return open_paren == 0 or w[open_paren - 1] in ('=', '(', ',', ':', '?', 'return', '=>', 'async', '{', ';')
        if w[j:j + 1] == ['{']:
            if open_paren >= 1 and w[open_paren - 1] == 'function':
                return True
            if open_paren >= 2 and w[open_paren - 2] == 'function':
                return True
            enclosing = max((a for a, b in source.ends.items() if a < open_paren < b), default=None)
            if enclosing is not None and w[enclosing] == '{' and (open_paren - 1) in source.direct(enclosing) and w[open_paren - 2] not in ('?', '=', ':'):
                k = enclosing - 1
                while k >= 0 and w[k] not in (';', '{', '}', '(', ')'):
                    if w[k] in ('struct', 'class', 'interface'):
                        return True
                    k -= 1
            return False
        return False
    parent = max((a for a, b in source.ends.items() if a < i < b), default=None)
    if parent is None:
        return False
    if w[parent] == '(':
        return w[i - 3] in ('(', ',')
    return w[parent] == '{' and w[parent - 2] in ('struct', 'class', 'interface')


def indirect_mounts(path, source):
    providers = mount_bindings(path, source)
    w = source.words
    declarations = {i for _, _, start, end in imports(source) for i in range(start, end)}
    for i, word in enumerate(w):
        if word not in providers or i in declarations:
            continue
        if w[i + 1:i + 2] == ['('] and w[i - 1] not in ('.', 'new'):
            continue
        target, name = providers[word]
        if target == ARKUI:
            if arkui_type_reference(source, i):
                continue
            # Metrics and segment items are data inputs, not callable controls.
            if name in ('ColorMetrics', 'LengthMetrics') and w[i + 1:i + 2] == ['.']:
                continue
            if name == 'SegmentButtonV2Items' and w[i - 1] == 'new':
                continue
        yield f'{path}: use imported {target}.{name} directly; indirect mounts cannot be verified'


def extracted_edges(path, source, *, landed=False):
    """Keep the original builder as the accounting unit even if its body became build()."""
    fragment = path.removesuffix('.ets')
    scopes = []
    for a, b, scope in builder_regions(path, source):
        if not landed and fragment in INDEX_FRAGMENTS:
            owner, _, method = scope.rpartition('.')
            scope = INDEX_FRAGMENTS[fragment].get(owner or Path(path).stem, method) if method == 'build' else method
        scopes.append((a, b, scope))
    providers = mount_bindings(path, source)
    # Include free helpers and local structs: moving a new menu outside build()
    # must not take it outside the action guard.
    end = 0
    w = source.words
    for a, b, scope in scopes + [(len(w), len(w), '')]:
        for start, stop, label in ((end, a, '<outside builder>'), (a, b, scope)):
            for i in range(start, stop):
                if w[i] in providers and w[i + 1:i + 2] == ['('] and w[i - 1] not in ('.', 'new'):
                    yield 'mount', label, *providers[w[i]]
            for _, kind, name, binding in native.actions(native.INDEX, source, start, stop, label, strict=True):
                yield 'action', label, kind, name, binding
        end = b


def check_index_fragments(files, before):
    paths = [p + '.ets' for p in INDEX_FRAGMENTS if p + '.ets' in files]
    if not paths:
        return
    old_index, index = (native.Source(tree.get(INDEX, ''), 'ets') for tree in (before, files))
    # A first extraction can spend only what Index actually gave up, and the
    # fragments cannot spend the same import/mount twice. Once landed, each
    # fragment ratchets against its own blob, not a replenishable Index budget.
    inherited = imported_names(INDEX, old_index)
    inherited_runtime = imported_names(INDEX, old_index, runtime_only=True)
    ui_imports = inherited - imported_names(INDEX, index)
    transferred = Counter(extracted_edges(INDEX, old_index)) - Counter(extracted_edges(INDEX, index))
    for path in paths:
        fragment = path.removesuffix('.ets')
        source = native.Source(files[path], 'ets')
        if fragment in (MODALS, FOLD) or fragment in MODELS:
            yield from presentation_slots(path, source)
        previous = native.Source(before[path], 'ets') if path in before else None
        if previous is not None:
            allowed = imported_names(path, previous)
            runtime = imported_names(path, previous, runtime_only=True)
        else:
            inputs = Counter(INPUTS.get(fragment, set()))
            allowed = inherited + inputs + Counter(TYPE_INPUTS.get(fragment, set()))
            runtime = inherited_runtime + inputs
        if fragment in MODELS:
            yield from model_ui(path, source)
        yield from indirect_mounts(path, source)
        exported = {source.words[i + 2] for i, w in enumerate(source.words[:-2])
                    if w == 'export' and source.words[i + 1] == 'struct'}
        if exported != INDEX_FRAGMENTS[fragment].keys():
            yield f'{path}: unexpected or missing exported fragments: {sorted(exported ^ INDEX_FRAGMENTS[fragment].keys())}'
        for target, names, form in fragment_dependencies(path, source):
            if form not in ('import', 'type') or not names or 'default' in names.values():
                yield f'{path}: only explicit named imports are allowed from {target}'
        current = imported_names(path, source)
        excess = (current - allowed) | (imported_names(path, source, runtime_only=True) - runtime)
        for target, name in excess:
            yield f'{path}: new import {target}.{name} outside the original owner'
        if not previous:
            for key, count in current.items():
                if key[0].startswith(('components/', 'pages/')):
                    ui_imports[key] -= count
                    if ui_imports[key] < 0:
                        yield f'{path}: UI import {key[0]}.{key[1]} was not transferred from Index'
        if fragment in MODELS:
            budget = Counter()  # Neither the split nor an existing blob can fund UI here.
        else:
            budget = Counter(extracted_edges(path, previous, landed=True)) if previous else transferred
        for edge, count in Counter(extracted_edges(path, source, landed=previous is not None)).items():
            # These leaves have no action allowance, even against their own landed blobs.
            if fragment in (FOLD, MODALS) and edge[0] == 'action':
                yield f'{path}: new {" ".join(edge)} must remain in Index'
                continue
            budget[edge] -= count
            if budget[edge] < 0:
                yield f'{path}: new {" ".join(edge)} outside the original owner'
        # The page owns interactive controls. Inspect even unregistered helpers
        # and controls nested inside another control's closure.
        yield from fragment_controls(path, source)
        for i, word in enumerate(source.words[:-1]):
            if word in INDEX_FRAGMENTS[fragment] and source.words[i - 1] != 'struct':
                yield f'{path}: only Index can mount {word}'
            if (word.startswith('on') and source.words[i + 1] == '(' and source.words[i - 1] == '.'
                    and source.words[i - 2] != 'this'):
                yield f'{path}: fragment cannot install an event handler {word}'


def dock_dependencies(path, source, before):
    """New dock inputs must come from Conversation, then ratchet against each leaf."""
    owner = path.removesuffix('.ets')
    original = path if path in before else CONVERSATION
    prior = native.Source(before.get(original, ''), 'ets')
    inputs = Counter(INPUTS.get(owner, set())) if path not in before else Counter()
    allowed = imported_names(original, prior) + inputs
    runtime = imported_names(original, prior, runtime_only=True) + inputs
    for target, bindings, form in fragment_dependencies(path, source):
        if form not in ('import', 'type') or not bindings or 'default' in bindings.values():
            yield f'{path}: only explicit named imports are allowed from {target}'
        if target == ARKUI or target.startswith('package:@ohos.arkui'):
            if form != 'type' or any((target, name) not in TYPE_INPUTS.get(owner, set()) for name in bindings.values()):
                yield f'{path}: no runtime ArkUI or unapproved ArkUI types from {target}'
        if (target == DOCK_MODEL or target.startswith(('components/', 'design/'))) and any(k != v for k, v in bindings.items()):
            yield f'{path}: do not alias imported UI from {target}'
    for target, name in (imported_names(path, source) - allowed) | (imported_names(path, source, runtime_only=True) - runtime):
        yield f'{path}: new import {target}.{name} outside the original owner'
    yield from indirect_mounts(path, source)
    if owner == DOCK:
        if not any(dock_slot_order(source, start) for start, _, scope in builder_regions(path, source) if scope == 'build'):
            yield f'{path}: call tasks only in the non-agent branch and fallback after the branch'
        if imported_names(path, source, runtime_only=True)[DOCK_MODEL, MODELS[DOCK_MODEL]] != 1:
            yield f'{path}: expected one direct dock model input'
        exported = Counter(source.words[i + 2] for i in range(len(source.words) - 2)
                           if source.words[i:i + 2] == ['export', 'struct'])
        if exported != Counter(CONVERSATION_FRAGMENTS[DOCK].keys()):
            yield f'{path}: unexpected or missing exported dock fragments'
        for name in exported:
            if source.words.count(name) != 1:
                yield f'{path}: only Conversation can mount {name}'


def dock_slot_order(source, start):
    """Check direct siblings, not just lexical order inside nested callbacks or branches."""
    w = source.words
    if w[start:start + 2] != ['Column', '(']:
        return False
    root = source.ends[start + 1] + 1
    if w[root:root + 3] != ['{', 'if', '(']:
        return False
    condition_end = source.ends[root + 2]
    condition = w[root + 3:condition_end]
    first = condition_end + 1
    if w[first:first + 1] != ['{']:
        return False
    second = source.ends[first] + 2
    if w[second - 1:second + 1] != ['else', '{']:
        return False
    if condition == ['!', 'this', '.', 'agent']:
        ordinary = first
    elif condition == ['this', '.', 'agent'] or (condition[:-1] == ['this', '.', 'pendingHost', '==', '=']
                                                 and native.literal(condition[-1:]) == 'agent'):
        ordinary = second
    else:
        return False
    tasks = w[ordinary + 1:source.ends[ordinary]]
    fallback = w[source.ends[second] + 1:source.ends[root]]
    return tasks == ['this', '.', 'tasks', '(', ')'] and fallback == ['this', '.', 'fallback', '(', ')']


def dock_wiring(source):
    """Slots cannot be dropped or swapped while the fragment still calls each one once."""
    for name, slots in {
        'ConversationDecisionDock': {'dock': 'dock', 'history': 'branchReadOnlyComposer', 'editor': 'composer',
                                     'tasks': 'taskDock', 'fallback': 'blockingContent'},
        'ConversationInteractionDock': {'dock': 'dock', 'controls': 'interactionContent'},
    }.items():
        for call in direct_calls(source, name):
            fields = source.fields(call + 2) if source.words[call + 2] == '{' else {}
            for slot, builder in slots.items():
                if fields.get(slot) != ['this', '.', builder]:
                    yield f'{CONVERSATION}: bind {name}.{slot} directly to this.{builder}'


def check(files, before):
    if INDEX in before and INDEX not in files:
        yield f'{INDEX}: missing fragment owner'
    yield from check_index_fragments(files, before)
    if (DOCK + '.ets' in files or DOCK_MODEL + '.ets' in before) and DOCK_MODEL + '.ets' not in files:
        yield f'{DOCK_MODEL}.ets: missing governed model'
    splitting = set()
    for target in CONVERSATION_FRAGMENTS:
        path = target + '.ets'
        if path in files:
            if CONVERSATION not in files:
                yield f'{path}: missing Conversation host'
            if path not in before:
                splitting.add(target)
                if CONVERSATION not in before:
                    yield f'{path}: missing original Conversation for split comparison'
        elif path in before:
            yield f'{path}: missing governed fragment'
    baselines = split_baselines(native.Source(before.get(CONVERSATION, ''), 'ets'), splitting) if splitting else {}
    for path, text in files.items():
        source = native.Source(text, path.rsplit('.', 1)[1])
        yield from violations(path, source, path.startswith('components/') and path not in before)
        if path == INDEX:
            yield from index_wiring(source, files)
        if path in (DOCK + '.ets', DOCK_MODEL + '.ets'):
            yield from dock_dependencies(path, source, before)
        if path in CONVERSATION_FILES:
            yield from component_aliases(path, source)
        if path.removesuffix('.ets') in SLOT_CALLS:
            yield from slot_violations(path, source)
        if path.removesuffix('.ets') in CONVERSATION_MODELS:
            yield from message_model_imports(path, source)
            yield from model_ui(path, source)
        if path.removesuffix('.ets') in CONVERSATION_MODELS or path.removesuffix('.ets') in CONVERSATION_FRAGMENTS:
            yield from fragment_controls(path, source)
        if path.removesuffix('.ets') not in TRACKED:
            continue
        current = Counter(mounts(path, source))
        if path == CONVERSATION:
            if DOCK + '.ets' in files:
                yield from dock_wiring(source)
            for target, exports in CONVERSATION_FRAGMENTS.items():
                actual = Counter({key: count for key, count in current.items() if key[1] == target})
                present = target + '.ets' in files
                if actual != (Counter(conversation_wiring(target)) if present else Counter()):
                    scopes = ', '.join(exports.values())
                    yield f'{path}: expected one direct {Path(target).name} import and one mount in {scopes} with its fragment'
            # Only these new adapter builders are action-free. Existing registered
            # messageBody and readingContent retain their native action inventories.
            adapters = {'readingPane': TRANSCRIPT, 'messageRow': ROW, 'readingLatestSlot': STREAM,
                        'decisionDock': DOCK, 'interactionPane': DOCK}
            for start, end, scope in builder_regions(path, source):
                if scope in adapters and adapters[scope] + '.ets' in files:
                    for _, kind, name, _ in native.actions(ETS + path, source, start, end, scope, strict=True):
                        yield f'{path}: {scope} wires the fragment, not a shell action {kind} {name}'
        if path not in baselines and text == before.get(path):
            continue
        if path in baselines:
            expected = baselines[path]
            for scope, target, name in expected - current:
                yield f'{path}: split loses {target}.{name} in {scope}'
        else:
            expected = Counter(mounts(path, native.Source(before.get(path, ''), 'ets')))
        if path == INDEX:
            for target in HELPERS:
                if target + '.ets' not in before:
                    # Wiring enforces the exact builder independently. Helpers
                    # can add at most one direct call each in the initial split.
                    for name in HELPERS[target] - {'ShellSheetState'}:
                        scope = 'activeRecordingWorkspaceBanner' if name == 'confirmStopWorkspaceRecording' else 'shell'
                        expected[scope, target, name] = 1
        for scope, target, name in current - expected:
            yield f'{path}: new {target}.{name} in {scope}. Supply shell entries through Core.'
        full = ETS + path
        yield from native.compare({full: before.get(path, '')}, {full: text}, CATALOG,
                                  moved=(full,) if splitting and path == CONVERSATION else ())


def comparison_base(repo, base):
    # A depth-one checkout can have origin/main but no reachable common ancestor.
    try:
        return repo.merge_base(base or 'origin/main', 'HEAD')
    except CheckError:
        if base or repo.run(['rev-parse', '--is-shallow-repository']).strip() != b'true':
            raise
        print('Shallow checkout: checking imports and local mounts against HEAD', file=sys.stderr)
        return 'HEAD'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', help='Compare mounts from the merge base with this ref (default origin/main)')
    args = parser.parse_args()
    repo = Repository(ROOT)
    base = comparison_base(repo, args.base)
    parent = repo.blobs(base, [ETS + name + '.ets' for name in GOVERNED])
    before = {path.removeprefix(ETS): data.decode() for path, data in parent.items()}
    # Existing ordinary components may still import the named SHARED helpers.
    for path in repo.tree_entries(base, ETS + 'components/'):
        before.setdefault(path.removeprefix(ETS), '')
    root = ROOT / ETS
    files = {path.relative_to(root).as_posix(): path.read_text(encoding='utf-8')
             for path in root.rglob('*') if path.suffix in ('.ets', '.ts')}
    failures = list(check(files, before))
    for error in failures:
        print(error, file=sys.stderr)
    print(f'ArkUI shell boundaries: {len(files)} files, {len(failures)} violations')
    return int(bool(failures))


if __name__ == '__main__':
    sys.exit(main())
