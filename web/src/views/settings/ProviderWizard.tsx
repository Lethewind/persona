// Settings › Model providers › Add / Edit (docs/assistant/onboarding.md 4.3 "Three routes" B): (1) "Choose a provider" lists what the hub offers
// (GET /api/v1/launchers/presets: its built-in providers, then the extensions'), a compatible gateway typed by hand last.
// A preset needs only ② the key: it is tested on its own (POST /launchers/test with the preset) and saved with
// assign, and (3) says what now runs on it. The gateway goes (2) "Connect" (a display name in any language, address, auth, key, the
// startup ID under "More options" where the hub makes one up, #5029; optional request headers sit beside the checks,
// and once address and key are in it fetches the models
// and tests one by itself, and "Test connection" and "Fetch models" stay for doing it by hand; where the hub finds the
// sign-in method, #5329, that check finds it, a line names it and the choice waits under "More options") (3) "Choose models"
// (context window, thinking levels, the default; an ID typed by hand is looked up in the hub's catalog) and, for Claude Code, its tiers
// (#4975: filled in from the checked models, a summary with Adjust), the rest under "Advanced". Editing opens at "Connect" with the
// same form. The logic is lib/providers.ts, lib/provider-tiers.ts and lib/launcher-presets.ts. It reads the main conversation's readiness (4.3 B.3 / B.4): with a
// Claude Code that already answers, "Use it for the main conversation and new Agents" starts off; a key saved for a computer with no Claude Code
// says so (the main conversation still starts claude there) with how to install it. On a hub that reads pasted settings
// (#5193), ① also offers "Paste a configuration" (ProviderPaste: a draft fills in this form, or opens a stored provider
// on the same address with its models or key) and lists the rc-file aliases found on the computers, each opening the
// import for itself. Opened from a provider import link (#5420), Add starts on that paste view with the link in it.
// "This computer's CLI" is one step of its own (ProviderLocal.tsx, lib/local-launcher.ts): picked on ①, opened on a
// launcher found on a computer (`register`), or editing a registration.
import { ClaudeAPIWarning, useClaudeAPIWarning } from "./ClaudeAPIWarning";
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText } from "../../lib/api";
import {
  assignByDefault,
  assignSummary,
  regionBlocked,
  BUILTIN_PLUGIN,
  displayNameProblem,
  launcherNameProblem,
  loadPresets,
  presetBody,
  presetChoices,
  presetDefaultModel,
  presetHost,
  presetModelLabel,
  presetPickEntries,
  presetRunsClaude,
  presetSubtitle,
  presetTestBody,
  presetTestable,
  presetTitle,
  presetVariantTitle,
  signupHref,
  testableKey,
  type AddResult,
  type LauncherPreset,
  type PresetForm,
} from "../../lib/launcher-presets";
import {
  AUTH_AUTO_FEATURE,
  applyTestedReportedModel,
  asksAuth,
  authLabel,
  AUTO_CHECK,
  autoCheckable,
  chosenAuth,
  EFFORT_LEVELS,
  LAUNCHER_REMOTE_BASE_URLS_FEATURE,
  fallbackTitle,
  fillFromCatalog,
  formFromView,
  formModel,
  connectProblems,
  firstConnectProblem,
  formProblems,
  hasConfiguredRemoteBaseUrls,
  headerRuntimeHint,
  headersProblem,
  hostOf,
  isLoopbackBaseUrl,
  mergeDiscovered,
  legacyChatClears,
  newForm,
  probeBody,
  providerBody,
  referencePending,
  supportsRemoteBaseUrls,
  testModel,
  testText,
  withoutAutoAuth,
  type ConnectField,
  type FormModel,
  type ProviderForm,
  type ProviderModel,
  type ProviderView,
  type TestResult,
} from "../../lib/providers";
import { forgetProviderNames, providerTitle } from "../../lib/provider-names";
import { draftForm, editDraft, newPaste, PASTE_FEATURE, pasteChoice, withEditDraft, type EditDraft, type FoundAlias, type PasteState } from "../../lib/provider-paste";
import { applyTiers, checkedIds, hasTiers, setTier, tierAdvice, tierLines, tiersSplit, withAutoTiers, type TierAdvice, type TierRow, type Tiers, type TierSlot } from "../../lib/provider-tiers";
import { hasCustomDeviceScope, LAUNCHER_SCOPE_FEATURE, newDefaultScopeBody, newScope, scopeBody, scopeFromView, scopeProblem, type ScopeForm } from "../../lib/provider-scope";
import { currentReadiness, readinessChanged, readinessSettled, useReadiness, type Readiness } from "../../lib/readiness";
import { claudeMissing, claudeWorks } from "../../lib/readiness-claude";
import { effortLabel } from "../../lib/routines";
import { composing } from "../../lib/send-history";
import { hubHas, useStore } from "../../lib/store";
import { Button, cx, Dialog, Loading, Spinner, toast } from "../../ui/atoms";
import { SearchField } from "../../ui/SearchField";
import { Icon, type IconName } from "../../ui/icons";
import { ProviderBrandMark, providerGroupBrand, providerPresetBrand, type ProviderBrandId } from "../../ui/ProviderBrandMark";
import { Segmented } from "../assistant/parts";
import { InstallClaudeHelp } from "../assistant/ReadinessHelp";
import { Pill, Switch } from "./SettingsParts";
import { SettingsSelect } from "./SettingsSelect";
import { AUTO_TEST_MS, BusyLine, CheckMark, Disclosure, FIELD, INPUT, KeyField, Labelled, LineAction, SecretField, SMALL, TextField } from "./ProviderFields";
import {
  channelConfigFromWizard,
  channelNameProblem,
  defaultGatewayEndpoints,
  DIRECT_API_PROTOCOLS,
  endpointsFromDraft,
  endpointsProblem,
  GATEWAY_PROTOCOLS,
  gatewayProbeBody,
  hasAnthropicEndpoint,
  primaryProbeConfig,
  type ChannelSaveTarget,
} from "../../lib/provider-channel";
import { saveExecutionChannel, type ChannelEndpoint } from "../../lib/execution";
import { protocolLabel } from "./RuntimesCard";
import { localBody, localFormFromLauncher, localFormFromView, localProblem, newLocalForm, type LocalForm, type RegisterFrom } from "../../lib/local-launcher";
import { ProviderLocal } from "./ProviderLocal";
import { ProviderPaste } from "./ProviderPaste";
import { ProviderRemoteUrls } from "./ProviderRemoteUrls";
import { ProviderScope } from "./ProviderScope";
import { t } from "../../i18n";

type Step = "pick" | "key" | "done" | "connect" | "models" | "devices" | "local";
const CUSTOM = "custom";
const LOCAL = "local-cli";
const NO_PRESET_FORM: PresetForm = { name: "", display_name: "", api_key: "", model: "" };
/** The hub's hello feature for built-in presets, a name it makes up and assign (docs/integrations/launchers.md "Built-in presets"). */
const BUILTIN_PRESETS_FEATURE = "builtin_presets";
/** The hub's hello feature for making up a gateway's startup ID when none is typed (#5029). */
const AUTO_NAME_FEATURE = "launcher_auto_name";
/** How long "Change" keeps "More options" in view while it opens: its fold's transition (Collapse) and a little more. */
const REVEAL_MS = 500;
const stepTitle = (s: Step) =>
  ({
    pick: t("settings-providerwizard.step_pick"),
    key: t("settings-providerwizard.step_key"),
    done: t("settings-providerwizard.step_done"),
    connect: t("settings-providerwizard.step_connect"),
    models: t("settings-providerwizard.step_models"),
    devices: t("settings-providerwizard.step_devices"),
    local: t("settings-providerlocal.title"),
  })[s];

/** The address field's hint: what the base is, and whether its /v1 stays. A Messages base reaches Claude Code (or
 *  omp) as ANTHROPIC_BASE_URL and the hub drops a trailing /v1 from it; Responses, Chat Completions, Codex and
 *  Antigravity bases are used as typed (docs/integrations/launchers.md "A Messages Base URL is stored without a
 *  trailing /v1"). */
function urlHint(f: ProviderForm): string {
  const api = f.kind === "api";
  if (api && f.api === "chat") return t("settings-providerwizard.url_chat_hint");
  if (api && f.api === "responses") return t("settings-providerwizard.url_responses_hint");
  if (!api && f.agent === "codex") return t("settings-providerwizard.url_codex_hint");
  if (!api && f.agent === "agy") return t("settings-providerwizard.url_agy_hint");
  return t("settings-providerwizard.url_gateway_hint");
}

/** Default starter model seeded when picking Codex or omp in a fresh custom provider form. */
const ENGINE_SEED_MODELS: Partial<Record<ProviderForm["agent"], { id: string; name: string }>> = {
  codex: { id: "gpt-5.4", name: "GPT-5.4" },
  omp: { id: "google-antigravity/gemini-4-argon:high", name: "Gemini 4 Argon (High)" },
};

type ProviderKindChoice = "launcher" | "codex" | "agy" | "omp" | "api";

function providerKindChoice(f: Pick<ProviderForm, "kind" | "agent">): ProviderKindChoice {
  if (f.kind === "api") return "api";
  if (f.agent === "codex" || f.agent === "agy" || f.agent === "omp") return f.agent;
  return "launcher";
}

function isUntouchedEngineSeed(f: ProviderForm): boolean {
  if (f.kind !== "launcher") return false;
  const seed = ENGINE_SEED_MODELS[f.agent];
  if (!seed || f.models.length !== 1 || f.model !== seed.id) return false;
  const [only] = f.models;
  return (
    only.id === seed.id &&
    only.name === seed.name &&
    only.checked &&
    !only.context_window &&
    !only.efforts.length &&
    !only.default_effort &&
    !Object.keys(only.meta).length
  );
}

const CLEARED_CLAUDE_TIERS: Pick<ProviderForm, "opus_model" | "sonnet_model" | "haiku_model" | "fable_model" | "small_model" | "subagent_model" | "subagent_force" | "tier_source"> = {
  opus_model: "",
  sonnet_model: "",
  haiku_model: "",
  fable_model: "",
  small_model: "",
  subagent_model: "",
  subagent_force: false,
  tier_source: {},
};

/** Switch custom provider kind/agent while clearing untouched engine starter seeds and preserving user models. */
export function switchProviderKind(x: ProviderForm, v: ProviderKindChoice): ProviderForm {
  if (v === providerKindChoice(x)) return x;
  const seeded = isUntouchedEngineSeed(x);
  const models = seeded ? [] : x.models;
  const model = seeded ? "" : x.model;
  if (v === "api") return { ...x, kind: "api", agent: "claude", api: "messages", models, model };
  if (v === "agy") return { ...x, ...CLEARED_CLAUDE_TIERS, kind: "launcher", agent: "agy", api: "messages", models, model };
  if (v === "codex" || v === "omp") {
    const seed = ENGINE_SEED_MODELS[v]!;
    return {
      ...x,
      ...CLEARED_CLAUDE_TIERS,
      kind: "launcher",
      agent: v,
      // Codex speaks OpenAI Responses; omp speaks Anthropic Messages. The
      // protocol selector is hidden for engine launchers, so the kind default
      // has to carry the right wire protocol or execution reports no common
      // protocol.
      api: v === "codex" ? "responses" : "messages",
      ...(models.length ? { models, model } : { models: [formModel(seed)], model: seed.id }),
    };
  }
  return { ...x, kind: "launcher", agent: "claude", api: "messages", models, model };
}

/** What a single-line field keeps of pasted text: no line breaks, no space at the ends. */
const oneLine = (s: string) => s.replace(/[\r\n]+/g, "").trim();

/** A preset's key test: running, or what it answered. */
type KeyTest = { running: true } | { running: false; result: TestResult };

/** What fetching a gateway's models found: how many, or why not; `check` when it was the Connect step's check
 *  (which goes on to test), `seq` the request it answers. */
type Found = { n: number; error?: string; check: boolean; seq: number };

export function ProviderWizard({ existing, onClose, onSaved, draft = null, link = null, found: aliases = [], register = null, onImportAlias, onEditWith, channelTarget = null }: {
  existing: ProviderView | "new" | null;
  onClose: () => void;
  onSaved: () => void;
  /** What a stored provider opens with, from a paste (#5193): applied once, as it opens. */
  draft?: EditDraft | null;
  /** An import link the page was opened with (#5420): Add opens on the paste view reading it. */
  link?: string | null;
  /** The rc-file aliases ① lists under "Found on your computers". */
  found?: FoundAlias[];
  /** A launcher found on the computers to register as their own CLI: Add opens on that form. */
  register?: RegisterFrom | null;
  /** One of `found` picked: the wizard closes and the import opens for it. */
  onImportAlias?: (alias: FoundAlias) => void;
  /** A paste goes on with a stored provider: the wizard opens it with `draft`. */
  onEditWith?: (provider: string, draft: EditDraft) => void;
  /** Present when the hub supports /execution/channels: new custom gateways save as unified multi-protocol channels. */
  channelTarget?: ChannelSaveTarget | null;
}) {
  const isNew = existing === "new";
  const old = existing && existing !== "new" ? existing : null;
  const channelMode = isNew && channelTarget !== null;
  const [step, setStep] = useState<Step>("pick");
  const [f, setForm] = useState<ProviderForm>(() => newForm());
  const [endpoints, setEndpoints] = useState<ChannelEndpoint[]>(defaultGatewayEndpoints);
  const [endpointsOptionsOpen, setEndpointsOptionsOpen] = useState(false);
  const [disableOneMillionSuffix, setDisableOneMillionSuffix] = useState(false);
  const endpointsKey = useMemo(
    () => endpoints.map((e) => `${e.protocol}:${(e.base_url ?? "").trim()}:${e.api ? 1 : 0}`).join("|"),
    [endpoints],
  );
  // Every change goes through the tiers' fill-in (#4975): a new Claude Code provider's tiers follow the checked models
  // and the default until the user picks one, in the same render; a saved provider's never change by themselves.
  const setF = useCallback<React.Dispatch<React.SetStateAction<ProviderForm>>>((u) => setForm((x) => withAutoTiers(typeof u === "function" ? u(x) : u)), []);
  // one per opening: an answer for an earlier one is dropped (Settings keeps the wizard mounted)
  const opening = useRef(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [advanced, setAdvanced] = useState(false);
  const [tiersOpen, setTiersOpen] = useState(false);
  const [clearLegacyChat, setClearLegacyChat] = useState(false);
  const [testing, setTesting] = useState(false);
  const [test, setTest] = useState<TestResult | null>(null);
  const [probeModel, setProbeModel] = useState("");
  const [discovering, setDiscovering] = useState(false);
  const [found, setFound] = useState<Found | null>(null);
  const connectionGeneration = useRef(0);
  const discoverySeq = useRef(0);
  const connectionTestSeq = useRef(0);
  // The Connect step's own check (#4881): whether this connection was already checked (by itself or by hand); the
  // discovery (its sequence number) whose end starts the check's test, 0 when none; whether the address is being typed
  // (a key never goes to a half-typed address: it counts once its field is left, the step is, or a paste fills all of
  // it), and the text such a paste is putting there.
  const [checked, setChecked] = useState(false);
  const testAfter = useRef(0);
  const [urlTyping, setUrlTyping] = useState(false);
  const urlPaste = useRef<string | null>(null);
  // the latest test still standing: its model and how it went, so fetching the list again never repeats a test of the
  // same model that is running or passed (a ref: the effect that reads it may run before a newer answer renders)
  const lastTest = useRef<{ model: string; state: "running" | "ok" | "failed" } | null>(null);
  const modelToTest = probeModel.trim() || testModel(f);
  // the hub's providers (built-in ones, then the extensions'); null while loading
  const [presets, setPresets] = useState<LauncherPreset[] | null>(null);
  const [presetsError, setPresetsError] = useState("");
  // a preset's id, or CUSTOM for a gateway typed by hand; "" before anything is picked
  const [choice, setChoice] = useState("");
  const [pf, setPf] = useState(NO_PRESET_FORM);
  // ① shows the paste view instead of the list; what was pasted and read stays for this opening (#5193)
  const [pasting, setPasting] = useState(false);
  const [paste, setPaste] = useState<PasteState>(newPaste);
  // the gateway's form holds a paste's draft: picking the gateway by hand starts from an empty one
  const pasteFilled = useRef(false);
  // "More options": a preset's names and model, a gateway's startup ID and sign-in method
  const [more, setMore] = useState(false);
  // "Change" on the sign-in line opened it: the fold is brought into view (it may open below the dialog's fold) and
  // the choice focused, the button that opened it being gone
  const moreRef = useRef<HTMLDivElement>(null);
  const authRef = useRef<HTMLDivElement>(null);
  const revealAuth = useRef(false);
  // Next pressed on Connect with something wrong (audit item 19): each field says its own problem under it, and the
  // first one's field takes the focus and comes into view (`flagged`, a new object per press)
  const [tried, setTried] = useState(false);
  const [flagged, setFlagged] = useState<{ field: ConnectField } | null>(null);
  const formRef = useRef<HTMLFormElement>(null);
  // the focus going to a flagged field: the address it leaves is not "entered" by that (a half-typed one stays waiting)
  const flagging = useRef(false);
  // null: not touched, so it follows the readiness (off while Claude Code already answers)
  const [assignSet, setAssign] = useState<boolean | null>(null);
  const [keyTest, setKeyTest] = useState<KeyTest | null>(null);
  const testSeq = useRef(0);
  const [added, setAdded] = useState<Added | null>(null);
  // pending: the first readiness answer has not come (it can take seconds): the switch waits for it, and so does "Save"
  const { readiness, pending } = useReadiness(isNew);
  const works = claudeWorks(readiness);
  const assign = assignSet ?? assignByDefault(works, keyTest && !keyTest.running ? keyTest.result : null);
  const preset = presets?.find((p) => p.id === choice);
  const apiRisk = useClaudeAPIWarning(existing !== null && step !== "local" ? { name: old?.name, base_url: step === "key" ? preset?.base_url : f.base_url, model: step === "key" ? pf.model || preset?.model : probeModel || f.model, preset: step === "key" ? preset?.id : undefined } : null);
  // a hub with built-in presets names a provider itself and takes assign; an older one needs the name and knows no assign
  const hubNames = useStore((s) => hubHas(s.features, BUILTIN_PRESETS_FEATURE, true));
  // a hub that makes up a gateway's startup ID too: the ID waits under "More options"; an older one needs it typed
  const autoName = useStore((s) => hubHas(s.features, AUTO_NAME_FEATURE));
  // a hub that reads pasted settings and imports one alias: ① offers both
  const canPaste = useStore((s) => hubHas(s.features, PASTE_FEATURE));
  // Device scope (docs/integrations/launchers.md "Device scope and on-demand delivery"): new providers sync to all
  // confirmed computers automatically without showing a Devices section or step; editing keeps the Devices step only
  // for existing providers that already have non-default multi-machine isolation or per-machine keys.
  const hubFeatures = useStore((s) => s.features);
  const hubScopeOn = hubFeatures.includes(LAUNCHER_SCOPE_FEATURE);
  const showDevicesStep = hasCustomDeviceScope(old);
  const machines = useStore((s) => s.machines);
  // A provider's key may be a secret provider's reference (docs/extensions/secret-providers.md "Launcher keys").
  const keyRefs = useStore((s) => hubHas(s.features, "launcher_secret_references"));
  // Cross-computer Base URLs (remote_base_url / machine_base_urls): only a hub that advertises the capability accepts
  // them, so an older hub keeps the section hidden and never receives the fields (same hello-feature gate as above).
  const remoteUrlsOn = useStore((s) => hubHas(s.features, LAUNCHER_REMOTE_BASE_URLS_FEATURE));
  // a hub that finds a gateway's sign-in method (#5329): a new gateway starts on Automatic, the choice waits under "More
  // options" and a line names the method; an older one keeps Bearer / x-api-key on the step, Bearer for a new gateway
  const autoAuth = useStore((s) => hubHas(s.features, AUTH_AUTO_FEATURE));
  const fitAuth = (x: ProviderForm) => (autoAuth ? x : withoutAutoAuth(x));
  const [scope, setScope] = useState<ScopeForm>(() => newScope());
  const [remoteUrlsOpen, setRemoteUrlsOpen] = useState(false);
  const wasLoopback = useRef(false);
  const [local, setLocal] = useState<LocalForm>(newLocalForm);

  // Settings keeps this component mounted when closed. A request belongs to one opening and connection,
  // even if the user later returns to the same provider or restores the same input values.
  // The name is not part of the connection: typing it keeps what was found and tested.
  // What the check found the gateway signs in with belongs to the connection too (the field is not one of these).
  useLayoutEffect(() => {
    ++connectionGeneration.current;
    setDiscovering(false);
    setFound(null);
    setTesting(false);
    setTest(null);
    setChecked(false);
    setForm((x) => (x.auth_found ? { ...x, auth_found: "" } : x));
    lastTest.current = null;
    return () => { ++connectionGeneration.current; };
  }, [existing, choice, f.kind, f.agent, f.api, f.base_url, f.auth, f.api_key, f.headers, f.headers_touched, f.proxy, f.no_proxy, f.via_machine, channelMode ? endpointsKey : ""]);

  // Changing the probe model retires only its test; model edits must still merge with pending discovery.
  useLayoutEffect(() => {
    ++connectionTestSeq.current;
    setTesting(false);
    setTest(null);
    lastTest.current = null;
    return () => { ++connectionTestSeq.current; };
  }, [modelToTest]);

  // Each opening starts afresh: a link opened while Add is open (#5420) is another opening, on that link.
  useEffect(() => {
    if (existing === null) return;
    ++opening.current;
    setError("");
    setAdvanced(false);
    setTiersOpen(false);
    setClearLegacyChat(false);
    setTest(null);
    setFound(null);
    setProbeModel("");
    setUrlTyping(false);
    setEndpoints(defaultGatewayEndpoints());
    setEndpointsOptionsOpen(false);
    setDisableOneMillionSuffix(false);
    // a stored provider opened from a paste: with the models it lacks, at "Choose models", or the pasted key at "Connect"
    const openedForm = old ? (draft ? withEditDraft(formFromView(old), draft) : formFromView(old)) : fitAuth(newForm());
    setF(openedForm);
    const initialLoopback = supportsRemoteBaseUrls(openedForm) && isLoopbackBaseUrl(openedForm.base_url);
    wasLoopback.current = initialLoopback;
    setRemoteUrlsOpen(initialLoopback || hasConfiguredRemoteBaseUrls(openedForm));
    setScope(scopeFromView(old) ?? newScope());
    const from = isNew ? register : null;
    setLocal(old?.local ? localFormFromView(old) : from ? localFormFromLauncher(from) : newLocalForm());
    setMore(false);
    // a link opens Add on the paste view, read at once (ProviderPaste)
    const fromLink = isNew && !!link;
    setPasting(fromLink);
    setPaste(fromLink ? { ...newPaste(), text: link!, link: true } : newPaste());
    pasteFilled.current = false;
    setStep(old?.local || from ? "local" : old ? draft?.step ?? "connect" : "pick");
    if (!isNew) return;
    setChoice(from ? LOCAL : "");
    setPf(NO_PRESET_FORM);
    setAssign(null);
    setKeyTest(null);
    setAdded(null);
    setPresets(null);
    setPresetsError("");
    let live = true;
    loadPresets()
      .then((list) => live && setPresets(list))
      .catch((e) => live && (setPresets([]), setPresetsError(errorText(e))));
    return () => void (live = false);
  }, [existing, link]);

  // A preset's key is tested by itself once it stops changing: the hub fills in the address and the default model.
  useEffect(() => {
    const seq = ++testSeq.current;
    // a reference is checked by the save, never sent to a test (lib/providers.ts referencePending)
    if (!apiRisk.ready || step !== "key" || !preset || !presetTestable(preset) || pf.key_by_reference || !testableKey(pf.api_key)) {
      setKeyTest(null);
      return;
    }
    const timer = setTimeout(() => void runKeyTest(seq), AUTO_TEST_MS);
    return () => clearTimeout(timer);
  }, [step, preset?.id, pf.api_key, pf.key_by_reference, pf.model, apiRisk.ready]);

  const runKeyTest = async (seq = ++testSeq.current) => {
    // here as well as at its callers: a reference sent as the key would hand its value to the preset's address
    if (!preset || pf.key_by_reference) return;
    setKeyTest({ running: true });
    let result: TestResult;
    try {
      result = await api<TestResult>("/launchers/test", { method: "POST", json: presetTestBody(preset, pf.api_key, pf.model === presetDefaultModel(preset) ? "" : pf.model) });
    } catch (e) {
      result = { ok: false, ms: 0, error: errorText(e) };
    }
    if (seq === testSeq.current) setKeyTest({ running: false, result });
  };

  const set = <K extends keyof ProviderForm>(k: K) => (v: ProviderForm[K]) => setF((x) => ({ ...x, [k]: v }));
  const savedMachineUrlIds = useMemo(() => new Set(Object.keys(old?.machine_base_urls ?? {})), [old]);
  // In multi-protocol channel mode, the client always derives a valid name when left blank; remote_base_url fields
  // belong to legacy launcher edits, and endpoint selection/sub-URL validation joins the Connect step.
  const effectiveAutoName = channelMode || autoName;
  const effectiveRemoteUrls = !channelMode && remoteUrlsOn;
  const endpointErrRaw = channelMode ? endpointsProblem(endpoints) : "";
  const endpointErr = endpointErrRaw === "empty" ? t("execution.err_endpoints") : endpointErrRaw;
  const rawProblems = formProblems(f, isNew, !!old?.has_key, effectiveAutoName, !!old?.has_headers, savedMachineUrlIds, effectiveRemoteUrls);
  const rawFieldProblems = connectProblems(f, isNew, !!old?.has_key, effectiveAutoName, savedMachineUrlIds, effectiveRemoteUrls);
  const nameErr = channelMode ? channelNameProblem(f.name) : rawFieldProblems.name;
  const fieldProblems: Record<ConnectField, string> = channelMode ? { ...rawFieldProblems, name: nameErr } : rawFieldProblems;
  // In channel mode, passthrough policy allows saving with 0 models listed; if models ARE checked, validate their fields.
  const channelModelsProblem = channelMode && f.models.every((m) => !m.checked) ? "" : rawProblems.models;
  const problems = channelMode
    ? {
        reach: rawProblems.reach || endpointErr,
        connect: fieldProblems.display_name || fieldProblems.name || rawProblems.reach || endpointErr,
        models: channelModelsProblem,
        advanced: rawProblems.advanced,
      }
    : rawProblems;
  const gatewayPrimary = useMemo(() => primaryProbeConfig(endpoints, f.base_url), [endpoints, f.base_url]);
  const channelAnthropic = channelMode && hasAnthropicEndpoint(endpoints);
  const formAsksAuth = channelMode ? channelAnthropic : asksAuth(f);
  const formHasTiers = channelMode ? channelAnthropic : hasTiers(f);
  const formChatOnly = channelMode ? gatewayPrimary.chatOnly : f.kind === "api" && f.api === "chat";
  // what a field says under it once Next was pressed (the display name's and a typed startup ID's say it as typed)
  const shownProblem = (k: ConnectField) => (tried ? fieldProblems[k] || undefined : undefined);
  // models were found for this connection: choosing them is what comes next
  const foundModels = !!found && !found.error && found.n > 0;
  const hasLegacyChat = Object.keys(legacyChatClears(old)).length > 0;
  const canProbe = !problems.reach && !hasLegacyChat && !referencePending(f) && !!f.base_url.trim();
  // a paste goes on like the gateway typed by hand
  const presetFlow = isNew && choice !== CUSTOM && choice !== LOCAL && !pasting;
  const localFlow = !!old?.local || (isNew && choice === LOCAL);
  const presetReady = !!preset && (hubNames || !!pf.name.trim()) && !launcherNameProblem(pf.name) && !displayNameProblem(pf.display_name) && !!pf.api_key.trim() && !keyTest?.running;
  const devicesProblem = showDevicesStep ? scopeProblem(scope) : "";
  const canSave = step === "local" ? !localProblem(local, old) : !devicesProblem && (step === "key" ? presetReady : !problems.connect && !problems.models && !problems.advanced && (!hasLegacyChat || clearLegacyChat));

  const pick = (id: string) => {
    setError("");
    if (id !== choice) {
      const p = presets?.find((x) => x.id === id);
      // The key belongs to the provider it was typed for: carried over, it would be tested against (and saved for)
      // another provider's endpoint.
      setPf({ ...NO_PRESET_FORM, model: p ? presetDefaultModel(p) : "" });
      setMore(false);
    }
    if (id === CUSTOM && pasteFilled.current) {
      pasteFilled.current = false;
      setF(fitAuth(newForm()));
      setEndpoints(defaultGatewayEndpoints());
      setEndpointsOptionsOpen(false);
      setDisableOneMillionSuffix(false);
      setMore(false);
    }
    setChoice(id);
    setStep(id === CUSTOM ? "connect" : id === LOCAL ? "local" : "key");
  };

  // Continue on a paste: a new provider fills in the gateway's form (its check then runs by itself); a stored one on the
  // same address opens in its own edit wizard, with the models to add or the key to put in.
  const pasted = pasteChoice(paste);
  const continuePaste = () => {
    if (!pasted) return;
    const { draft: d, action } = pasted;
    if (action.type !== "new") return onEditWith?.(action.provider, editDraft(d, action.type));
    setError("");
    const nextForm = fitAuth(draftForm(d));
    setF(nextForm);
    if (channelMode) {
      const nextEndpoints = endpointsFromDraft(nextForm);
      setEndpoints(nextEndpoints);
      setEndpointsOptionsOpen(nextEndpoints.some((e) => e.api || e.base_url));
    }
    pasteFilled.current = true;
    setChoice(CUSTOM);
    setStep("connect");
  };

  const runTest = async () => {
    if (hasLegacyChat || !f.base_url.trim() || (channelMode && endpoints.length === 0)) return;
    setChecked(true);
    const model = modelToTest;
    lastTest.current = { model, state: "running" };
    const generation = connectionGeneration.current;
    const seq = ++connectionTestSeq.current;
    const current = () => generation === connectionGeneration.current && seq === connectionTestSeq.current;
    const answered = (result: TestResult) => {
      lastTest.current = { model, state: result.ok ? "ok" : "failed" };
      setTest(result);
      // a test sent with "Automatic" says which method worked: later probes and the save send it (a model list may
      // answer without checking the key, so only the test's counts); a passing test that echoes a different upstream
      // model ID records it on the tested model row unless the user already set or edited one (#43195).
      const method = result.ok ? result.auth : undefined;
      const reported = result.ok ? result.reported_model?.trim() : undefined;
      const testedId = result.model?.trim() || model;
      if (method || (reported && testedId)) {
        setF((x) => {
          if (!current()) return x;
          const nextAuth = method && x.auth === "auto" ? method : x.auth_found;
          const nextModels = reported && testedId ? applyTestedReportedModel(x.models, testedId, reported) : x.models;
          if (nextAuth === x.auth_found && nextModels === x.models) return x;
          return { ...x, auth_found: nextAuth, models: nextModels };
        });
      }
    };
    setTesting(true);
    setTest(null);
    try {
      const payload = channelMode ? gatewayProbeBody(f, endpoints, model) : probeBody(f, old?.name ?? null, model);
      const result = await api<TestResult>("/launchers/test", { method: "POST", json: payload });
      if (current()) answered(result);
    } catch (e) {
      if (current()) answered({ ok: false, ms: 0, error: errorText(e) });
    } finally {
      if (current()) setTesting(false);
    }
  };
  const testByHand = () => {
    testAfter.current = 0;
    void runTest();
  };
  /** `check`: part of the step's check, so its end tests the connection (by hand it only fetches). */
  const runDiscover = async (check = false) => {
    if (hasLegacyChat || !f.base_url.trim() || (channelMode && endpoints.length === 0)) return;
    setChecked(true);
    const generation = connectionGeneration.current;
    const seq = ++discoverySeq.current;
    testAfter.current = check ? seq : 0;
    const current = () => generation === connectionGeneration.current && seq === discoverySeq.current;
    setDiscovering(true);
    setFound(null);
    try {
      const payload = channelMode ? gatewayProbeBody(f, endpoints) : probeBody(f, old?.name ?? null);
      const r = await api<{ models?: ProviderModel[]; error?: string }>("/launchers/discover", { method: "POST", json: payload });
      if (!current()) return;
      const list = r.models ?? [];
      setF((x) => {
        if (!current()) return x;
        // Bound model slots survive a re-discovery that no longer reports their id (#22753).
        // A discover response carrying an error is a partial catalog: merge it additively without pruning.
        const keepIds = [x.model, x.small_model, x.subagent_model, x.opus_model, x.sonnet_model, x.haiku_model, x.fable_model].filter(Boolean);
        const models = mergeDiscovered(x.models, list, formChatOnly, { keepIds, prune: !r.error });
        return { ...x, models, model: x.model || models.find((m) => m.checked)?.id || "" };
      });
      setFound({ n: list.length, error: r.error, check, seq });
    } catch (e) {
      if (current()) setFound({ n: 0, error: errorText(e), check, seq });
    } finally {
      if (current()) setDiscovering(false);
    }
  };
  // A gateway's address and key are checked by themselves once they stop changing, once per connection (#4881):
  // the models are fetched, then the connection is tested.
  const autoReady = existing !== null && step === "connect" && !checked && !hasLegacyChat && !endpointErr && autoCheckable(f, old);
  const autoCheck = autoReady && !urlTyping && apiRisk.ready;
  useEffect(() => {
    if (!autoCheck) return;
    const timer = setTimeout(() => void runDiscover(true), AUTO_TEST_MS);
    return () => clearTimeout(timer);
  }, [autoCheck, existing, f.kind, f.agent, f.api, f.base_url, f.auth, f.api_key, f.headers, f.headers_touched, f.proxy, f.no_proxy, f.via_machine, channelMode ? endpointsKey : ""]);

  // The check's test, after the render that put the fetched models in the form (and retired any test of the model
  // before them): the default model, else the first found, else the one typed to test with, whatever the list said (a
  // key may answer without being allowed to list models); none known, nothing is tested. A test of the same model that
  // is running or passed is not sent again (Retry on the list); a test or fetch pressed by hand meanwhile takes over.
  useEffect(() => {
    if (!found || found.seq !== testAfter.current) return;
    testAfter.current = 0;
    const standing = lastTest.current?.model === modelToTest && lastTest.current.state !== "failed";
    if (modelToTest && !standing) void runTest();
  }, [found]);
  // Another hub, or an older one, that does not find the method: Automatic is Bearer there, never sent as "auto".
  useEffect(() => {
    if (!autoAuth) setF((x) => withoutAutoAuth(x));
  }, [autoAuth]);
  // Follows the opening fold until it settles, so the choice ends up whole in view. The fold's outer box is the one
  // scrolled to: scrollIntoView on something inside a Collapse still opening also scrolls its clipped box (Sidebar reveal).
  useEffect(() => {
    if (!more || !revealAuth.current) return;
    revealAuth.current = false;
    authRef.current?.querySelector<HTMLElement>('[role="radio"][aria-checked="true"]')?.focus({ preventScroll: true });
    const until = performance.now() + REVEAL_MS;
    let frame = 0;
    const follow = () => {
      moreRef.current?.scrollIntoView?.({ block: "nearest" });
      if (performance.now() < until) frame = requestAnimationFrame(follow);
    };
    follow();
    return () => cancelAnimationFrame(frame);
  }, [more]);
  // Auto-open the cross-computer address section when the main URL turns into a loopback address.
  useEffect(() => {
    const nowLoopback = supportsRemoteBaseUrls(f) && isLoopbackBaseUrl(f.base_url);
    if (nowLoopback && !wasLoopback.current) setRemoteUrlsOpen(true);
    wasLoopback.current = nowLoopback;
  }, [f.kind, f.api, f.base_url, f.remote_base_url, f.machine_base_urls]);
  // Leaving the step is leaving the URL field (a field removed while focused never blurs).
  useEffect(() => {
    if (step !== "connect") setUrlTyping(false);
    setTried(false);
  }, [step]);
  // The field Next flagged takes the focus and is followed into view while a fold it is in opens, its problem with it.
  useEffect(() => {
    if (!flagged) return;
    const box = formRef.current?.querySelector<HTMLElement>(`[data-provider-field="${flagged.field}"]`);
    flagging.current = true;
    box?.querySelector<HTMLElement>("input, select, textarea")?.focus({ preventScroll: true });
    flagging.current = false;
    const until = performance.now() + REVEAL_MS;
    let frame = 0;
    const follow = () => {
      box?.scrollIntoView?.({ block: "nearest" });
      if (performance.now() < until) frame = requestAnimationFrame(follow);
    };
    follow();
    return () => cancelAnimationFrame(frame);
  }, [flagged]);

  const save = async () => {
    if (busy || !canSave) return;
    setBusy(true);
    setError("");
    try {
      if (step === "key" && preset) {
        // a direct API cannot run the main conversation or Agents: nothing to assign, so nothing to wait for
        const direct = !presetRunsClaude(preset);
        let give = false;
        let noClaude = false;
        if (!direct) {
          // never decide on "not known yet": a Claude Code that already answers must not be moved off (4.3 B.3)
          await readinessSettled();
          const before = currentReadiness();
          give = hubNames && (assignSet ?? assignByDefault(claudeWorks(before), keyTest && !keyTest.running ? keyTest.result : null));
          noClaude = claudeMissing(before);
        }
        const result = await api<AddResult>("/launchers", { method: "POST", json: { ...presetBody(preset, pf, give), ...newDefaultScopeBody(hubFeatures, preset.kind) } });
        forgetProviderNames();
        onSaved();
        setAdded({ result, asked: give, fallback: pf.display_name.trim() || pf.name.trim() || presetTitle(preset), noClaude, direct });
        setStep("done");
        void readinessChanged();
      } else if (channelMode && step !== "local" && channelTarget) {
        const config = channelConfigFromWizard(f, endpoints, channelTarget.existingNames, disableOneMillionSuffix);
        // The wizard can create a channel or edit an existing one. A new record's proxy is an explicit value even
        // when the form did not touch it; existing-channel payloads preserve the view's proxy for N-1 hubs.
        const r = await saveExecutionChannel(config, channelTarget.revision, f.proxy.trim() !== "", false);
        const name = providerTitle(r?.channel ?? { name: config.name, display_name: config.display_name });
        forgetProviderNames();
        toast(t("settings-providerwizard.added", { name }), "ok");
        onSaved();
        void readinessChanged();
        onClose();
      } else {
        const scopeFields = isNew ? newDefaultScopeBody(hubFeatures, f.kind) : showDevicesStep ? scopeBody(scope, old, machines) : {};
        const body: Record<string, unknown> = step === "local" ? localBody(local, old) : { ...providerBody(f, old, clearLegacyChat, remoteUrlsOn), ...scopeFields };
        // both answer {launcher}: a new one's startup ID and display name may be the hub's (#5029)
        const r = await api<AddResult>(isNew ? "/launchers" : `/launchers/${enc(String(body.name))}`, { method: isNew ? "POST" : "PUT", json: body });
        const name = providerTitle(r?.launcher ?? { name: String(body.name), display_name: String(body.display_name) });
        forgetProviderNames();
        toast(isNew ? t("settings-providerwizard.added", { name }) : t("settings-providerwizard.saved", { name }), "ok");
        onSaved();
        void readinessChanged();
        onClose();
      }
    } catch (e) {
      // folded into a channel since the list was read: the hub refuses the alias's edit (400), so say where it is edited
      // now. Loaded only then, so the wizard's chunk does not take the Channels card along.
      if (old && e instanceof ApiError && e.status === 400) {
        const alias = await import("./ChannelAliasNote");
        const channel = await alias.aliasChannelNow(old.name);
        if (channel) {
          alias.launcherWriteFailed(e, channel);
          onSaved();
          onClose();
          return;
        }
      }
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  const devices: Step[] = showDevicesStep ? ["devices"] : [];
  const steps: Step[] = localFlow ? (isNew && !register ? ["pick", "local"] : ["local"]) : !isNew ? ["connect", "models", ...devices] : presetFlow ? ["pick", "key", "done"] : ["pick", "connect", "models"];
  const at = steps.indexOf(step);
  const stepProblem = step === "connect" ? problems.connect : step === "models" ? problems.models || problems.advanced : step === "devices" ? devicesProblem : "";
  const next = () => {
    const field = step === "connect" ? firstConnectProblem(fieldProblems) : null;
    if (field) {
      // said by the field it is about, which takes the focus; folded sections open to reveal it
      if (field === "name") setMore(true);
      if (field === "remote_base_url" || field === "machine_base_urls") setRemoteUrlsOpen(true);
      setError("");
      setTried(true);
      return setFlagged({ field });
    }
    if (step === "connect" && channelMode && endpointErr) {
      if (endpoints.length > 0) setEndpointsOptionsOpen(true);
      setTried(true);
      return setError(endpointErr);
    }
    if (stepProblem) return setError(stepProblem);
    setError("");
    setStep(steps[at + 1]);
  };
  const back = () => (setError(""), setStep(steps[at - 1]));
  // done is only reached by saving, and once there the provider exists: nothing before it is open again
  const reachable = (s: Step) => {
    if (step === "done") return s === "done";
    if (s === "done") return false;
    const i = steps.indexOf(s);
    return i <= at || !isNew || (s === "models" && !problems.connect) || (s === "devices" && !problems.connect && !problems.models && !problems.advanced);
  };
  const done = step === "done";
  // A gateway's startup ID: typed for a new one (where the hub or channel wizard makes one up, only if wanted, under "More options"), and
  // read-only on a saved one, whose launches and settings refer to it (#5029).
  const idInMore = effectiveAutoName || !isNew;
  // How the gateway is signed in to: under "More options" with Automatic where the hub finds it (#5329), except where it
  // chooses nothing (asksAuth: Responses and Chat Completions always use Bearer, Codex and Antigravity launch with their
  // own key variables); an older hub keeps its two-way choice on the step as it was.
  const authInMore = autoAuth && formAsksAuth;
  const authField = (
    <Labelled label={t("settings-providerwizard.auth")}
      hint={f.auth === "auto" ? t("settings-providerwizard.auth_auto_hint") : f.auth === "bearer" ? t("settings-providerwizard.auth_bearer_hint") : t("settings-providerwizard.auth_key_hint")}>
      <Segmented<ProviderForm["auth"]> label={t("settings-providerwizard.auth")} value={f.auth} onChange={set("auth")}
        options={[...(autoAuth ? [{ v: "auto" as const, label: t("settings-providerwizard.auth_auto") }] : []), { v: "bearer", label: authLabel("bearer") }, { v: "api_key", label: authLabel("api_key") }]} />
    </Labelled>
  );
  const idField = (
    <TextField field="name" label={t("settings-providerwizard.startup_id")} value={f.name} onChange={set("name")} disabled={!isNew} mono
      placeholder={!isNew ? undefined : effectiveAutoName ? t("settings-providerwizard.startup_id_auto") : t("settings-providerwizard.name_placeholder", { example: "my_gateway" })}
      error={shownProblem("name") ?? (isNew ? (channelMode ? channelNameProblem(f.name) : launcherNameProblem(f.name)) : undefined)} hint={isNew ? t("settings-providerwizard.startup_id_hint") : t("settings-providerwizard.startup_id_fixed")} />
  );
  const endpointOf = (p: string) => endpoints.find((e) => e.protocol === p);
  const toggleEndpoint = (p: string, on: boolean) =>
    setEndpoints((list) => (on ? (list.some((e) => e.protocol === p) ? list : [...list, { protocol: p }]) : list.filter((e) => e.protocol !== p)));
  const patchEndpoint = (p: string, patch: Partial<ChannelEndpoint>) =>
    setEndpoints((list) => list.map((e) => (e.protocol === p ? { ...e, ...patch } : e)));
  const hasEndpointOverrides = endpoints.some((e) => Boolean((e.base_url ?? "").trim()) || Boolean(e.api));
  const connectUrlHint = channelMode ? t("settings-providerwizard.url_channel_hint") : urlHint(f);

  // A busy save owns the dialog: closing it cannot strand an unanswered create/update or reopen over its result.
  return (
    <Dialog
      open={existing !== null}
      onClose={() => busy || onClose()}
      width={580}
      title={isNew ? (register ? t("settings-providerlocal.register_title", { name: register.name }) : t("settings-providerwizard.title_new")) : t("settings-providerwizard.title_edit", { name: old ? providerTitle(old) : "" })}
      footer={
        done ? (
          <>
            <span className="flex-1" />
            <Button tone="primary" onClick={onClose}>
              {t("settings-providerwizard.finish")}
            </Button>
          </>
        ) : (
          <>
            <Button tone="quiet" disabled={busy} onClick={onClose}>
              {t("common.cancel")}
            </Button>
            <span className="flex-1" />
            {at > 0 && (
              <Button tone="secondary" onClick={back}>
                {t("settings-providerwizard.back")}
              </Button>
            )}
            {step === "pick" && pasting && (
              <>
                <Button tone="secondary" onClick={() => (setError(""), setPasting(false))}>
                  {t("settings-providerwizard.back")}
                </Button>
                <Button tone="primary" disabled={!pasted} onClick={continuePaste}>
                  {t("settings-providerwizard.paste_continue")}
                </Button>
              </>
            )}
            {step === "connect" && (
              <Button tone={isNew || foundModels ? "primary" : "secondary"} onClick={next}>
                {t("settings-providerwizard.next")}
              </Button>
            )}
            {step === "models" && showDevicesStep && (
              <Button tone="secondary" onClick={next}>
                {t("settings-providerwizard.next")}
              </Button>
            )}
            {(step === "key" || step === "models" || step === "devices" || step === "local" || !isNew) && step !== "pick" && (
              // one primary per step: once models were found, choosing them (Next) comes before saving
              <Button tone={step === "connect" && foundModels ? "secondary" : "primary"} busy={busy} disabled={!canSave} onClick={() => void save()}>
                {t("common.save")}
              </Button>
            )}
          </>
        )
      }
    >
      <form
        ref={formRef}
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (step === "key" || step === "models" || step === "devices" || step === "local") void save();
          else if (step === "connect") next();
        }}
      >
        <ClaudeAPIWarning warning={apiRisk.warning} />
        {steps.length > 1 && <ol aria-label={t("settings-providerwizard.steps")} className="flex items-center gap-2">
          {steps.map((s, i) => (
            <li key={s} className="flex min-w-0 items-center gap-2">
              {i > 0 && <span aria-hidden className="h-px w-4 shrink-0 bg-line-strong sm:w-8" />}
              <button
                type="button"
                disabled={!reachable(s)}
                aria-current={s === step ? "step" : undefined}
                onClick={() => (setError(""), setStep(s))}
                className="touch-hit flex min-w-0 items-center gap-1.5 rounded-control text-[12px] disabled:opacity-50"
              >
                <span className={cx("flex size-5 shrink-0 items-center justify-center rounded-full text-[11px] font-semibold tabular-nums", s === step ? "bg-accent text-white" : i < at ? "bg-accent-tint text-accent" : "bg-inset text-ink-3 shadow-hairline")}>
                  {i < at || (done && s === step) ? <Icon name="check" size={10} stroke={3} /> : i + 1}
                </span>
                <span className={cx("truncate whitespace-nowrap", s === step ? "font-medium text-ink" : "text-ink-3")}>{stepTitle(s)}</span>
              </button>
            </li>
          ))}
        </ol>}

        {hasLegacyChat && <label className="flex items-start gap-2 rounded-card bg-inset p-3 text-meta leading-relaxed text-ink-2">
          <input type="checkbox" className="mt-0.5 shrink-0 accent-[var(--accent)]" checked={clearLegacyChat} onChange={(e) => setClearLegacyChat(e.target.checked)} />
          <span>{t("settings-providerwizard.chat_clear_legacy")}</span>
        </label>}

        {step === "pick" && (pasting ? <ProviderPaste paste={paste} setPaste={setPaste} /> : (
          <PickStep presets={presets} error={presetsError} choice={choice} onPick={pick} local={hubScopeOn}
            onPaste={canPaste ? () => (setError(""), setPasting(true)) : undefined} found={canPaste ? aliases : []} onFound={(a) => onImportAlias?.(a)} />
        ))}

        {step === "key" && preset && (
          <KeyStep keyRefs={keyRefs} preset={preset} pf={pf} setPf={setPf} keyTest={keyTest} onRetest={() => void runKeyTest()} onOther={() => (setError(""), setChoice(""), setStep("pick"))} assign={hubNames ? assign : null} setAssign={setAssign} checking={pending && assignSet === null} works={works ? readiness?.machine?.name ?? "" : null} more={more} setMore={setMore} />
        )}

        {step === "done" && added && <DoneStep added={added} readiness={readiness} />}

        {step === "local" && <ProviderLocal form={local} setForm={setLocal} old={old} from={register} />}

        {step === "connect" && (
          <div className="flex flex-col gap-3">
            {/* left empty, the provider shows what the placeholder says (the hub names a new one after its host) */}
            <TextField field="display_name" label={t("settings-providerwizard.display_name")} value={f.display_name} onChange={set("display_name")}
              placeholder={fallbackTitle(f, effectiveAutoName) || t("settings-providerwizard.display_name_placeholder")} error={displayNameProblem(f.display_name)} hint={t("settings-providerwizard.display_name_hint")} />
            {!idInMore && idField}
            {channelMode ? (
              <div className="flex flex-col gap-2" data-testid="wizard-channel-protocols">
                <fieldset className="flex flex-col gap-2">
                  <legend className="mb-1 text-label font-medium text-ink-2">{t("execution.channel_endpoints")}</legend>
                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                    {GATEWAY_PROTOCOLS.map((p) => {
                      const on = Boolean(endpointOf(p));
                      return (
                        <label
                          key={p}
                          className={cx(
                            "flex cursor-pointer items-center gap-2 rounded-control px-3 py-2 text-meta transition-colors",
                            on ? "bg-accent-tint/60 text-ink ring-1 ring-inset ring-accent" : "bg-inset text-ink-2 shadow-hairline hover:text-ink",
                          )}
                        >
                          <input
                            type="checkbox"
                            className="accent-[var(--accent)]"
                            data-testid={`wizard-endpoint-${p}`}
                            checked={on}
                            onChange={(ev) => toggleEndpoint(p, ev.target.checked)}
                          />
                          <span className="truncate">{protocolLabel(p)}</span>
                        </label>
                      );
                    })}
                  </div>
                  <p className="text-submeta leading-relaxed text-ink-3">{t("execution.channel_endpoints_note")}</p>
                </fieldset>
                {endpoints.length > 0 && (
                  <Disclosure
                    title={t("settings-providerwizard.endpoint_options")}
                    open={endpointsOptionsOpen}
                    onToggle={() => setEndpointsOptionsOpen((o) => !o)}
                    badge={endpointsOptionsOpen ? undefined : hasEndpointOverrides ? t("settings-providerwizard.remote_urls_configured") : t("settings-providerwizard.remote_urls_optional")}
                  >
                    <div className="flex flex-col gap-3">
                      {endpoints.map((ep) => (
                        <div key={ep.protocol} data-wizard-endpoint-options={ep.protocol} className="flex flex-col gap-1.5">
                          <span className="text-label font-medium text-ink-2">{protocolLabel(ep.protocol)}</span>
                          <div className="grid grid-cols-1 gap-2 sm:grid-cols-[1fr_auto]">
                            <input
                              aria-label={`${protocolLabel(ep.protocol)} ${t("execution.endpoint_base_url")}`}
                              data-testid={`wizard-endpoint-url-${ep.protocol}`}
                              placeholder={t("execution.endpoint_base_url")}
                              value={ep.base_url ?? ""}
                              onChange={(ev) => patchEndpoint(ep.protocol, { base_url: ev.target.value })}
                              spellCheck={false}
                              inputMode="url"
                              className={cx(INPUT, "font-mono")}
                            />
                            {DIRECT_API_PROTOCOLS.has(ep.protocol) && (
                              <label className="flex items-center gap-1.5 whitespace-nowrap text-meta text-ink">
                                <input
                                  type="checkbox"
                                  className="accent-[var(--accent)]"
                                  data-testid={`wizard-endpoint-api-${ep.protocol}`}
                                  checked={Boolean(ep.api)}
                                  onChange={(ev) => patchEndpoint(ep.protocol, { api: ev.target.checked })}
                                />
                                {t("execution.endpoint_api")}
                              </label>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  </Disclosure>
                )}
                {tried && endpointErr && <p role="alert" className="text-submeta text-red">{endpointErr}</p>}
              </div>
            ) : (
              <>
                {isNew && (
                  <Labelled label={t("settings-providerwizard.kind")} hint={f.kind === "api" ? t("settings-providerwizard.kind_api_hint") : t("settings-providerwizard.kind_launcher_hint", { agent: f.agent === "codex" ? "Codex" : f.agent === "agy" ? "Antigravity" : f.agent === "omp" ? "omp" : "Claude Code" })}>
                    <Segmented<ProviderKindChoice>
                      label={t("settings-providerwizard.kind")}
                      value={providerKindChoice(f)}
                      onChange={(v) => setF((x) => switchProviderKind(x, v))}
                      options={[{ v: "launcher", label: "Claude Code" }, { v: "codex", label: "Codex" }, { v: "agy", label: "Antigravity" }, { v: "omp", label: "omp" }, { v: "api", label: t("settings-providerwizard.direct_api") }]}
                    />
                  </Labelled>
                )}
                {isNew && f.kind === "api" && (
                  <Labelled label={t("settings-providerwizard.api_protocol")}>
                    <Segmented<ProviderForm["api"]> wrap label={t("settings-providerwizard.api_protocol")} value={f.api} onChange={set("api")} options={[{ v: "messages", label: "Anthropic Messages" }, { v: "responses", label: "OpenAI Responses" }, { v: "chat", label: t("settings-providerwizard.protocol_chat") }]} />
                  </Labelled>
                )}
              </>
            )}
            <TextField field="base_url" label={t("settings-providerwizard.base_url")} value={f.base_url} mono inputMode="url" placeholder="https://…" error={shownProblem("base_url")}
              onChange={(v) => {
                // typed, or a paste into part of it; a paste over all of it is the address as the user has it
                setUrlTyping(urlPaste.current === null || oneLine(urlPaste.current) !== v.trim());
                urlPaste.current = null;
                set("base_url")(v);
              }}
              onPaste={(e) => {
                const el = e.currentTarget;
                const whole = el.selectionStart === 0 && el.selectionEnd === el.value.length;
                const text = e.clipboardData.getData("text/plain");
                urlPaste.current = whole ? text : null;
                // the same text again changes nothing, so no change follows: it counts here
                if (whole && oneLine(text) === el.value.trim()) setUrlTyping(false);
              }}
              // left for another field or the page; the window losing focus keeps the field focused, and the URL unfinished
              onBlur={(e) => !flagging.current && document.activeElement !== e.currentTarget && setUrlTyping(false)}
              hint={connectUrlHint} />
            {effectiveRemoteUrls && supportsRemoteBaseUrls(f) && (
              <ProviderRemoteUrls
                f={f}
                setF={setF}
                machines={machines}
                savedMachineUrlIds={savedMachineUrlIds}
                open={remoteUrlsOpen}
                onToggle={() => setRemoteUrlsOpen((o) => !o)}
                tried={tried}
              />
            )}
            {formAsksAuth && !autoAuth && authField}
            <KeyField field="api_key" error={shownProblem("api_key")} label={isNew || !old?.has_key ? "API Key" : t("settings-providerwizard.key_keep")} value={f.api_key} onChange={set("api_key")} placeholder={old?.has_key ? t("settings-providerwizard.key_set") : "sk-…"} hint={f.key_by_reference ? undefined : t("settings-providerwizard.key_hint")}
              byReference={f.key_by_reference} stored={old?.key_reference}
              onByReference={keyRefs ? (on) => setF((x) => ({ ...x, key_by_reference: on, api_key: "" })) : undefined} />
            {!channelMode && f.kind === "api" && (
              <Labelled label={t("settings-providerwizard.via")} hint={t("settings-providerwizard.via_hint")}>
                <SettingsSelect
                  value={f.via_machine}
                  onChange={set("via_machine")}
                  ariaLabel={t("settings-providerwizard.via")}
                  fullWidth
                  align="left"
                  className="h-9 px-3"
                  options={[
                    { value: "", label: t("settings-providerwizard.via_hub") },
                    ...[...machines.map((m) => [m.id, m.name || m.id]), ...(f.via_machine && !machines.some((m) => m.id === f.via_machine) ? [[f.via_machine, f.via_machine]] : [])].map(([id, name]) => ({
                      value: id,
                      label: name,
                    })),
                  ]}
                />
              </Labelled>
            )}
            <RequestHeaders f={f} setF={setF} hadHeaders={!!old?.has_headers} savedNames={old?.header_names} error={f.headers_touched ? headersProblem(f.headers) : ""} channelMode={channelMode} />
            <div className="flex flex-col gap-2 rounded-card bg-inset p-3 shadow-hairline">
                <div className="flex flex-wrap items-center gap-2">
                  <input value={probeModel} onChange={(e) => setProbeModel(e.target.value)} placeholder={testModel(f) || t("settings-providerwizard.test_model")} aria-label={t("settings-providerwizard.test_model")} autoComplete="off" spellCheck={false}
                    className={cx(FIELD, "h-8 w-full min-w-0 px-2.5 font-mono text-[12.5px] sm:w-auto sm:flex-1")} />
                  <Button tone="secondary" icon="run" busy={testing} disabled={!canProbe} onClick={testByHand}>
                    {t("settings-providerwizard.test")}
                  </Button>
                  <Button tone="secondary" icon="download" busy={discovering} disabled={!canProbe} onClick={() => void runDiscover()}>
                    {t("settings-providerwizard.discover")}
                  </Button>
                </div>
                <p className="text-submeta text-ink-3">{hasLegacyChat ? t("settings-providerwizard.chat_probe_legacy") : referencePending(f) ? t("settings-providerfields.reference_saved") : testModel(f) ? t("settings-providerwizard.test_cost_current", { model: testModel(f) }) : t("settings-providerwizard.test_cost")}</p>
                {!hasLegacyChat && (
                  <ConnectStatus
                    discovering={discovering}
                    found={found}
                    testing={testing}
                    test={test}
                    // before anything ran: a new gateway says it checks itself, and both say when it is about to
                    waiting={autoCheck ? "wait" : autoReady ? "leave" : isNew && !checked ? "hint" : null}
                    onRetryFetch={() => void runDiscover(!!found?.check)}
                    onRetryTest={testByHand}
                    onChooseModels={next}
                    auth={authInMore && <AuthLine f={f} onChange={more ? undefined : () => ((revealAuth.current = true), setMore(true))} />}
                  />
                )}
              </div>
            {(idInMore || authInMore) && (
              <div ref={moreRef}>
                <Disclosure title={t("settings-providerwizard.more_options")} open={more} onToggle={() => setMore((o) => !o)}
                  badge={more ? undefined : idInMore && authInMore ? t("settings-providerwizard.more_options_badge_auth") : authInMore ? t("settings-providerwizard.auth") : t("settings-providerwizard.startup_id")}>
                  {authInMore && <div ref={authRef}>{authField}</div>}
                  {idInMore && idField}
                </Disclosure>
              </div>
            )}
          </div>
        )}

        {step === "devices" && <ProviderScope scope={scope} setScope={setScope} old={old} kind={f.kind} agent={f.agent} />}

        {step === "models" && (
          <div className="flex flex-col gap-3">
            <ModelList f={f} setF={setF} opening={opening} chatOnly={formChatOnly} />
            {formHasTiers && <ClaudeTiers f={f} setF={setF} saved={!!old} open={tiersOpen} onToggle={() => setTiersOpen((o) => !o)} />}
            <Disclosure title={t("settings-providerwizard.advanced")} open={advanced} onToggle={() => setAdvanced((o) => !o)}
              badge={advanced ? undefined : formHasTiers ? t("settings-providerwizard.advanced_badge_claude") : t("settings-providerwizard.advanced_badge")}>
              <Advanced
                f={f}
                setF={setF}
                set={set}
                hadEnv={!!old?.has_env}
                channelMode={channelMode}
                channelAnthropic={channelAnthropic}
                disableOneMillionSuffix={disableOneMillionSuffix}
                onDisableOneMillionSuffix={setDisableOneMillionSuffix}
              />
            </Disclosure>
          </div>
        )}

        {(error || (step === "models" && !canSave && (problems.models || problems.advanced))) && <p role="alert" className="text-meta text-red">{error || problems.models || problems.advanced}</p>}
        <button type="submit" hidden />
      </form>
    </Dialog>
  );
}

/** A provider's tile in the list: known built-in providers draw their brand mark, unknown built-in ones a spark, an extension's its piece, the gateway a link. */
function Tile({ icon, brand }: { icon: IconName; brand?: ProviderBrandId }) {
  return (
    <span aria-hidden className="flex size-8 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
      {brand ? <ProviderBrandMark brand={brand} size={18} fallbackIcon={icon} fallbackSize={15} /> : <Icon name={icon} size={15} />}
    </span>
  );
}

const presetIcon = (p: LauncherPreset): IconName => (p.plugin === BUILTIN_PLUGIN ? "spark" : "extension");

/** A row of ①: its tile, title (an alias's in monospace), a line on what it is and a quieter one under it. */
function PickRow({ icon, brand, title, mono, detail, meta, badge, current, testId, onClick }: {
  icon: IconName;
  brand?: ProviderBrandId;
  title: string;
  mono?: boolean;
  detail?: string;
  meta?: string;
  badge?: string;
  current?: boolean;
  testId?: string;
  onClick: () => void;
}) {
  return (
    <li className="border-b border-line last:border-b-0">
      <button type="button" data-testid={testId} onClick={onClick} aria-current={current ? "true" : undefined}
        className={cx("flex w-full items-center gap-3 px-3 py-2.5 text-left transition-colors pointer-coarse:min-h-14", current ? "bg-accent-tint" : "hover:bg-hover")}>
        <Tile icon={icon} brand={brand} />
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-2">
            <span className={cx("truncate text-meta font-medium text-ink", mono && "font-mono")}>{title}</span>
            {badge && <Pill>{badge}</Pill>}
          </span>
          {detail && <span className="mt-0.5 block truncate text-submeta text-ink-2">{detail}</span>}
          {meta && <span className="mt-0.5 block truncate text-submeta text-ink-3">{meta}</span>}
        </span>
        <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
      </button>
    </li>
  );
}

/** ①: the hub's providers in its order, the gateway typed by hand last. Picking one goes on. A built-in one says who
 *  it is for, not its address (that is on ②); an extension's says its kind and host. On a hub that reads pasted
 *  settings (`onPaste`), "Paste a configuration" after them, then the aliases found on the computers, when there are any. */
function PickStep({ presets, error, choice, onPick, local, onPaste, found, onFound }: {
  presets: LauncherPreset[] | null;
  error: string;
  choice: string;
  onPick: (id: string) => void;
  /** Offer "This computer's CLI" (the hub takes a device scope, which it needs). */
  local: boolean;
  onPaste?: () => void;
  found: FoundAlias[];
  onFound: (alias: FoundAlias) => void;
}) {
  const foundId = useId();
  const [openGroup, setOpenGroup] = useState("");
  if (!presets) return <Loading />;
  return (
    <div className="flex flex-col gap-3">
      <p className="text-meta leading-relaxed text-ink-2">{t("settings-providerwizard.pick_intro")}</p>
      <ul aria-label={t("settings-providerwizard.provider_type")} className="overflow-hidden rounded-card bg-surface shadow-btn">
        {presetPickEntries(presets).map((e) => e.kind === "group" ? (
          <li key={e.key} className="border-b border-line last:border-b-0">
            <button type="button" aria-expanded={openGroup === e.key} onClick={() => setOpenGroup(openGroup === e.key ? "" : e.key)}
              className="flex w-full items-center gap-3 px-3 py-2.5 text-left transition-colors pointer-coarse:min-h-14 hover:bg-hover">
              <Tile icon="spark" brand={providerGroupBrand(e.key, e.presets)} />
              <span className="min-w-0 flex-1">
                <span className="block truncate text-meta font-medium text-ink">{e.title}</span>
                {e.description && <span className="mt-0.5 block truncate text-submeta text-ink-2">{e.description}</span>}
              </span>
              <Icon name={openGroup === e.key ? "chevronDown" : "chevronRight"} size={12} stroke={2} className="shrink-0 text-ink-3" />
            </button>
            {openGroup === e.key && (
              <ul aria-label={e.title} className="border-t border-line bg-inset/40">
                {e.presets.map((p) => (
                  <li key={p.id} className="border-b border-line last:border-b-0">
                    <button type="button" onClick={() => onPick(p.id)} aria-current={choice === p.id ? "true" : undefined}
                      className={cx("flex w-full items-center gap-3 py-2.5 pl-14 pr-3 text-left transition-colors pointer-coarse:min-h-14", choice === p.id ? "bg-accent-tint" : "hover:bg-hover")}>
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-meta font-medium text-ink">{presetVariantTitle(p)}</span>
                        {p.description && <span className="mt-0.5 block truncate text-submeta text-ink-2">{p.description}</span>}
                      </span>
                      <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </li>
        ) : (
          <PickRow key={e.key} icon={presetIcon(e.preset)} brand={providerPresetBrand(e.preset)} title={presetTitle(e.preset)} detail={e.preset.description} meta={e.preset.plugin === BUILTIN_PLUGIN ? "" : presetSubtitle(e.preset)}
            badge={e.preset.plugin === BUILTIN_PLUGIN ? undefined : t("settings-providerwizard.extension_badge")} current={choice === e.preset.id} onClick={() => onPick(e.preset.id)} />
        ))}
        <PickRow icon="link" testId="provider-pick-custom" title={t("settings-providerwizard.custom")} detail={t("settings-providerwizard.custom_detail")} current={choice === CUSTOM} onClick={() => onPick(CUSTOM)} />
        {local && <PickRow icon="terminal" title={t("settings-providerlocal.title")} detail={t("settings-providerlocal.pick_detail")} current={choice === LOCAL} onClick={() => onPick(LOCAL)} />}
      </ul>
      {error && <p className="text-meta text-orange">{t("settings-providerwizard.presets_failed", { error })}</p>}
      {onPaste && (
        <ul aria-label={t("settings-providerwizard.paste_title")} className="overflow-hidden rounded-card bg-surface shadow-btn">
          <PickRow icon="paste" title={t("settings-providerwizard.paste_title")} detail={t("settings-providerwizard.paste_detail")} onClick={onPaste} />
        </ul>
      )}
      {found.length > 0 && (
        <section aria-labelledby={foundId} className="flex flex-col gap-1.5">
          <div className="px-1">
            <h3 id={foundId} className="text-label font-medium text-ink-2">{t("settings-providerwizard.found_title")}</h3>
            <p className="mt-0.5 text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.found_hint")}</p>
          </div>
          <ul aria-labelledby={foundId} className="overflow-hidden rounded-card bg-surface shadow-btn">
            {found.map((a) => (
              <PickRow key={a.name} icon="terminal" title={a.name} mono detail={hostOf(a.base_url)}
                meta={a.online ? t("settings-providerwizard.found_on", { computer: a.computer }) : t("settings-providerwizard.found_on_offline", { computer: a.computer })} onClick={() => onFound(a)} />
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

/** (2) for a preset: only the key; it is tested by itself. The names and another model wait under "More options". */
function KeyStep({ preset, pf, setPf, keyTest, onRetest, onOther, assign, setAssign, checking, works, more, setMore, keyRefs }: {
  preset: LauncherPreset;
  pf: PresetForm;
  setPf: React.Dispatch<React.SetStateAction<PresetForm>>;
  keyTest: KeyTest | null;
  onRetest: () => void;
  /** Back to the providers (a region block: another key will not help, #4526). */
  onOther: () => void;
  /** null: the hub takes no assign and wants the name (an older hub). */
  assign: boolean | null;
  setAssign: (on: boolean) => void;
  /** Still asking whether the main conversation already runs: the switch waits (it follows the answer). */
  checking: boolean;
  /** The computer whose Claude Code already answers the main conversation (its name, maybe ""); null: none does. */
  works: string | null;
  more: boolean;
  setMore: (fn: (o: boolean) => boolean) => void;
  /** The hub takes a secret provider's reference for the key (`launcher_secret_references`). */
  keyRefs?: boolean;
}) {
  const signup = signupHref(preset);
  const choices = presetChoices(preset);
  const nameProblem = launcherNameProblem(pf.name);
  const hiddenProblem = displayNameProblem(pf.display_name) || (assign !== null ? nameProblem : "");
  const builtin = preset.plugin === BUILTIN_PLUGIN;
  const nameField = (
    <TextField label={t("settings-providerwizard.startup_id")} value={pf.name} onChange={(v) => setPf((x) => ({ ...x, name: v }))} mono
      placeholder={assign === null ? t("settings-providerwizard.name_placeholder", { example: "jv_team" }) : t("settings-providerwizard.startup_id_auto")} error={nameProblem} hint={t("settings-providerwizard.startup_id_hint")} />
  );
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-3 rounded-card bg-inset p-3 shadow-hairline">
        <Tile icon={presetIcon(preset)} brand={providerPresetBrand(preset)} />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-meta font-medium text-ink">{presetTitle(preset)}</span>
          <span className="block truncate text-submeta text-ink-3">{builtin ? presetHost(preset) : t("settings-providerwizard.extension_note", { plugin: preset.plugin })}</span>
        </span>
      </div>
      {assign === null && nameField}
      <KeyField label="API Key" value={pf.api_key} onChange={(v) => setPf((x) => ({ ...x, api_key: v }))} placeholder={t("settings-providerwizard.key_paste")}
        hint={pf.key_by_reference ? undefined : preset.key_hint ? t("settings-providerwizard.key_hint_with", { hint: preset.key_hint }) : t("settings-providerwizard.key_hint")}
        byReference={!!pf.key_by_reference} onByReference={keyRefs ? (on) => setPf((x) => ({ ...x, key_by_reference: on, api_key: "" })) : undefined} />
      {signup && (
        <a href={signup} target="_blank" rel="noopener noreferrer" className="touch-hit inline-flex items-center gap-1 self-start whitespace-nowrap text-[12px] font-medium text-accent hover:underline">
          {t("settings-providerwizard.where_key")}
          <Icon name="external" size={11} stroke={2} />
        </a>
      )}
      {pf.key_by_reference ? (
        <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerfields.reference_saved")}</p>
      ) : presetTestable(preset) ? (
        <KeyTestStatus keyTest={keyTest} hasKey={!!pf.api_key.trim()} onRetest={onRetest} onOther={onOther} />
      ) : (
        <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.key_test_responses")}</p>
      )}
      {!presetRunsClaude(preset) && <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.direct_note")}</p>}
      {assign !== null && presetRunsClaude(preset) && (
        <div className="flex items-center gap-3 rounded-card bg-surface p-3 shadow-btn">
          <span className="min-w-0 flex-1">
            <span className="block text-meta text-ink">{t("settings-providerwizard.assign_label")}</span>
            <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">
              {checking
                ? t("settings-providerwizard.assign_checking")
                : works === null
                ? t("settings-providerwizard.assign_hint")
                : works
                  ? t("settings-providerwizard.assign_hint_works", { machine: works })
                  : t("settings-providerwizard.assign_hint_works_here")}
            </span>
          </span>
          {checking ? <Spinner /> : <Switch on={assign} onChange={setAssign} label={t("settings-providerwizard.assign_label")} />}
        </div>
      )}
      <Disclosure title={t("settings-providerwizard.more_options")} open={more} onToggle={() => setMore((o) => !o)}
        badge={more ? undefined : assign === null ? t("settings-providerwizard.more_options_badge_no_id") : t("settings-providerwizard.more_options_badge")}>
        {/* left empty, it shows the preset's name, or the startup ID when one is typed */}
        <TextField label={t("settings-providerwizard.display_name")} value={pf.display_name} onChange={(v) => setPf((x) => ({ ...x, display_name: v }))}
          placeholder={pf.name.trim() || presetTitle(preset)} error={displayNameProblem(pf.display_name)} hint={t("settings-providerwizard.display_name_hint")} />
        {assign !== null && nameField}
        <Labelled label={t("settings-providerwizard.default_model")} hint={preset.models_error ? t("settings-providerwizard.preset_models_error", { error: preset.models_error }) : t("settings-providerwizard.default_model_hint")}>
          {choices.length ? (
            <SettingsSelect
              value={pf.model}
              onChange={(v) => setPf((x) => ({ ...x, model: v }))}
              ariaLabel={t("settings-providerwizard.default_model")}
              fullWidth
              mono
              align="left"
              className="h-9 px-3"
              options={choices.map((m) => ({ value: m.id, label: presetModelLabel(m) }))}
            />
          ) : (
            <input value={pf.model} onChange={(e) => setPf((x) => ({ ...x, model: e.target.value }))} placeholder={t("settings-providerwizard.main_model")} aria-label={t("settings-providerwizard.default_model")} autoComplete="off" spellCheck={false} className={cx(INPUT, "font-mono")} />
          )}
        </Labelled>
      </Disclosure>
      {/* folded with a mistake in it: Save is off, so say why here (#5029) */}
      {!more && hiddenProblem && <p role="alert" className="text-meta text-red">{hiddenProblem}</p>}
    </div>
  );
}

function KeyTestStatus({ keyTest, hasKey, onRetest, onOther }: { keyTest: KeyTest | null; hasKey: boolean; onRetest: () => void; onOther: () => void }) {
  if (!keyTest) return <p className="text-submeta leading-relaxed text-ink-3">{hasKey ? t("settings-providerwizard.key_test_wait") : t("settings-providerwizard.key_test_cost")}</p>;
  if (keyTest.running) return <BusyLine>{t("settings-providerwizard.key_testing")}</BusyLine>;
  const r = keyTest.result;
  return (
    <div role="status" className={cx("flex items-start gap-2 rounded-card p-3 text-meta", r.ok ? "bg-green-tint text-green" : "bg-red-tint text-red")}>
      <Icon name={r.ok ? "check" : "warning"} size={13} stroke={2.4} className="mt-0.5 shrink-0" />
      <span className="min-w-0 flex-1 break-words">
        {r.ok ? t("settings-providerwizard.key_test_ok", { model: r.model ?? "", ms: r.ms }) : r.error || t("settings-providerwizard.key_test_failed")}
      </span>
      {!r.ok && (
        // the region, not the key: testing again or another key will not help, another provider will (#4526)
        <LineAction onClick={regionBlocked(r) ? onOther : onRetest}>
          {regionBlocked(r) ? t("settings-providerwizard.other_provider") : t("settings-providerwizard.retest")}
        </LineAction>
      )}
    </div>
  );
}

/** The Connect step's check: the connection test, the sign-in method, then what fetching the models found (it runs
 *  first; its line offers "Choose models", the next step, where they are checked). A failure says the hub's own words
 *  and offers Retry, like a preset's key test (KeyTestStatus). */
function ConnectStatus({ discovering, found, testing, test, waiting, onRetryFetch, onRetryTest, onChooseModels, auth }: {
  discovering: boolean;
  found: Found | null;
  testing: boolean;
  test: TestResult | null;
  /** Nothing ran yet: "wait" the address and key are in and the check starts when typing stops; "leave" it starts once
   *  the address being typed is left; "hint" it will once they are in. */
  waiting: "wait" | "leave" | "hint" | null;
  /** Fetches again, and tests too when the failed fetch was the step's check. */
  onRetryFetch: () => void;
  onRetryTest: () => void;
  /** Goes on to "Choose models", like Next: offered on the line of the models found. */
  onChooseModels?: () => void;
  /** The line naming how the gateway signs in (AuthLine), shown whether or not anything ran. */
  auth?: React.ReactNode;
}) {
  if (!discovering && !found && !testing && !test) {
    const line = waiting === "wait" ? t("settings-providerwizard.check_wait") : waiting === "leave" ? t("settings-providerwizard.check_leave_url") : t("settings-providerwizard.check_hint");
    return (
      <>
        {waiting && <p className="text-submeta leading-relaxed text-ink-3">{line}</p>}
        {auth}
      </>
    );
  }
  return (
    <>
      {testing
        ? <BusyLine>{t("settings-providerwizard.testing")}</BusyLine>
        : test && (
            <div role="status" className={cx("flex items-start gap-1.5 text-meta", test.ok ? "text-green" : "text-red")}>
              <Icon name={test.ok ? "check" : "warning"} size={12} stroke={2.4} className="mt-0.5 shrink-0" />
              <span className="min-w-0 flex-1 break-words">{testText(test)}</span>
              {!test.ok && <LineAction onClick={onRetryTest}>{t("settings-providerwizard.retry")}</LineAction>}
            </div>
          )}
      {auth}
      {discovering
        ? <BusyLine>{t("settings-providerwizard.discovering")}</BusyLine>
        : found && (
            <div role="status" className={cx("flex items-start gap-1.5 text-meta", found.error ? "text-orange" : "text-ink-2")}>
              <span className="min-w-0 flex-1 break-words">
                {found.error ? t("settings-providerwizard.discover_failed", { error: found.error }) : t("settings-providerwizard.discover_found", { count: found.n })}
              </span>
              {found.error && <LineAction onClick={onRetryFetch}>{t("settings-providerwizard.retry")}</LineAction>}
              {!found.error && found.n > 0 && onChooseModels && (
                <LineAction onClick={onChooseModels}>{t("settings-providerwizard.step_models")}</LineAction>
              )}
            </div>
          )}
    </>
  );
}

/** The Connect step's line naming how the gateway signs in (#5329): what the check found while Automatic, or the
 *  method chosen (a saved provider's, or one picked by hand); nothing while Automatic has found nothing yet. "Change"
 *  opens "More options", where it is chosen (absent once that is open). */
function AuthLine({ f, onChange }: { f: ProviderForm; onChange?: () => void }) {
  const method = chosenAuth(f);
  if (!method) return null;
  const name = authLabel(method);
  return (
    <div className="flex items-start gap-1.5 text-meta text-ink-2">
      <span className="min-w-0 flex-1 break-words">
        {f.auth === "auto" ? t("settings-providerwizard.auth_found", { method: name }) : t("settings-providerwizard.auth_current", { method: name })}
      </span>
      {onChange && <LineAction onClick={onChange}>{t("settings-providerwizard.auth_change")}</LineAction>}
    </div>
  );
}

/** What saving a preset gave: the hub's answer, and whether the readiness said, before it, that the computer has no
 *  Claude Code (after it the step may read `unknown`: the hub does not say a provider of its own misses claude).
 *  `direct`: a direct API, which the main conversation and Agents cannot run on (no Claude Code involved). */
type Added = { result: AddResult; asked: boolean; fallback: string; noClaude: boolean; direct: boolean };

/** The computer has no Claude Code: now (asked again after saving) or before saving and not found since. */
function stillNoClaude(added: Added, r: Readiness | null): boolean {
  if (claudeMissing(r)) return true;
  return added.noClaude && r?.steps.find((s) => s.id === "claude")?.state !== "ok";
}

/** ③ for a preset: it is saved; what runs on it now and what was left as it was; that Claude Code is still missing. */
function DoneStep({ added, readiness }: { added: Added; readiness: Readiness | null }) {
  const [help, setHelp] = useState(false);
  const name = added.result.launcher ? providerTitle(added.result.launcher) : added.fallback;
  const s = assignSummary(added.result, added.asked);
  const machine = readiness?.machine?.name ?? "";
  const noClaude = !added.direct && stillNoClaude(added, readiness);
  // "the main conversation can use it" only where the key went to it
  const toMain = added.asked && !!added.result.assigned?.includes("assistant");
  return (
    <div role="status" className="flex flex-col items-center gap-2 py-4 text-center">
      <span className="flex size-10 items-center justify-center rounded-full bg-green-tint text-green">
        <Icon name="check" size={18} stroke={2.6} />
      </span>
      <p className="text-card-title font-semibold text-ink">{t("settings-providerwizard.done_title", { name })}</p>
      {s.assigned && <p className="text-meta text-ink-2">{s.assigned}</p>}
      {s.kept.map((k) => (
        <p key={k} className="max-w-[420px] text-meta leading-relaxed text-ink-3">
          {k}
        </p>
      ))}
      {!s.assigned && (
        <p className="max-w-[420px] text-meta leading-relaxed text-ink-3">
          {added.direct ? t("settings-providerwizard.direct_note") : t("settings-providerwizard.done_pick_later")}
        </p>
      )}
      {noClaude && (
        <div data-testid="wizard-no-claude" className="mt-2 flex w-full max-w-[460px] items-start gap-2.5 rounded-card bg-orange-tint p-3 text-left">
          <Icon name="warning" size={14} stroke={2.2} className="mt-0.5 shrink-0 text-orange" />
          <span className="min-w-0 flex-1 text-meta leading-relaxed text-ink">
            {toMain
              ? machine ? t("settings-providerwizard.done_no_claude", { machine }) : t("settings-providerwizard.done_no_claude_any")
              : machine ? t("settings-providerwizard.done_no_claude_kept", { machine }) : t("settings-providerwizard.done_no_claude_kept_any")}
          </span>
          {!help && (
            <Button tone="secondary" onClick={() => setHelp(true)}>
              {t("settings-providerwizard.how_install")}
            </Button>
          )}
        </div>
      )}
      {noClaude && help && (
        <div className="w-full max-w-[460px] text-left">
          <InstallClaudeHelp machine={machine} singleCliOnly />
        </div>
      )}
    </div>
  );
}

/** ③: the models this provider offers. Checked ones are saved; the default is one of them. */
function ModelList({ f, setF, opening, chatOnly }: { f: ProviderForm; setF: React.Dispatch<React.SetStateAction<ProviderForm>>; opening: React.RefObject<number>; chatOnly: boolean }) {
  const [adding, setAdding] = useState("");
  const update = (i: number, patch: Partial<FormModel>) =>
    setF((x) => {
      const models = x.models.map((m, j) => (j === i ? { ...m, ...patch } : m));
      // unchecking the default moves it to the first checked one
      const model = models.some((m) => m.checked && m.id === x.model) ? x.model : models.find((m) => m.checked)?.id ?? "";
      return { ...x, models, model };
    });
  const add = () => {
    const id = adding.trim();
    if (!id) return;
    const known = f.models.some((m) => m.id === id);
    setF((x) => (x.models.some((m) => m.id === id) ? { ...x, models: x.models.map((m) => (m.id === id ? { ...m, checked: true } : m)) } : { ...x, models: [...x.models, { ...formModel({ id }), manual: true }], model: x.model || id }));
    setAdding("");
    if (!known) void lookUp(id);
  };
  // What the hub's catalog knows of a typed ID (#4975), as discovery fills a listed one: only what is still empty.
  const lookUp = async (id: string) => {
    const at = opening.current;
    try {
      const r = await api<{ models?: ProviderModel[] }>("/launchers/catalog", { method: "POST", json: { ids: [id] } });
      const found = r.models ?? [];
      if (found.length && at === opening.current) setF((x) => ({ ...x, models: fillFromCatalog(x.models, found, chatOnly) }));
    } catch {
      // an older hub has no catalog: the row keeps what was typed
    }
  };
  const checked = f.models.filter((m) => m.checked).length;
  const chat = chatOnly;
  // A gateway that lists more than the wizard checks by itself gets a filter over ID and name: its rows are hard to scan.
  const [query, setQuery] = useState("");
  const long = f.models.length > AUTO_CHECK;
  const q = long ? query.trim().toLowerCase() : "";
  const shown = f.models.map((m, i) => ({ m, i })).filter(({ m }) => !q || m.id.toLowerCase().includes(q) || m.name.toLowerCase().includes(q));
  // "Set as default" on any row: an unchecked one is checked too, as the default must be one of the provider's models.
  const makeDefault = (i: number) => setF((x) => ({ ...x, model: x.models[i].id, models: x.models.map((m, j) => (j === i ? { ...m, checked: true } : m)) }));
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-baseline justify-between gap-2">
        <span className="text-label font-medium text-ink-2">{t("settings-providerwizard.models")}</span>
        <span className="text-submeta text-ink-3 tabular-nums">{t("settings-providerwizard.checked_count", { checked, total: f.models.length })}</span>
      </div>
      {long && <SearchField value={query} onChange={setQuery} placeholder={t("settings-providerwizard.filter_models")} tone="inset" />}
      {f.models.length === 0 ? (
        <p className="rounded-card bg-inset px-3 py-4 text-center text-meta text-ink-3 shadow-hairline">{t("settings-providerwizard.no_models")}</p>
      ) : shown.length === 0 ? (
        <p className="rounded-card bg-inset px-3 py-4 text-center text-meta text-ink-3 shadow-hairline">{t("settings-providerwizard.filter_none")}</p>
      ) : (
        <ul aria-label={t("settings-providerwizard.models")} className="overflow-hidden rounded-card bg-surface shadow-btn">
          {shown.map(({ m, i }) => (
            <ModelRow key={m.id + i} m={m} showEffort={!chat} isDefault={m.checked && f.model === m.id} onChange={(p) => update(i, p)} onDefault={() => makeDefault(i)} />
          ))}
        </ul>
      )}
      {chat && <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.chat_effort_hint")}</p>}
      <div className="flex gap-2">
        <input value={adding} onChange={(e) => setAdding(e.target.value)} onKeyDown={(e) => e.key === "Enter" && !composing(e.nativeEvent) && (e.preventDefault(), add())} placeholder={t("settings-providerwizard.add_model_id")} aria-label={t("settings-providerwizard.add_model_id")} autoComplete="off" spellCheck={false} className={cx(INPUT, "font-mono")} />
        <Button tone="secondary" icon="plus" disabled={!adding.trim()} onClick={add}>
          {t("settings-providerwizard.add")}
        </Button>
      </div>
    </div>
  );
}

const MODEL_DEFAULT = "touch-hit shrink-0 whitespace-nowrap rounded-chip px-2 py-0.5 text-[11px]";

function ModelRow({ m, showEffort, isDefault, onChange, onDefault }: { m: FormModel; showEffort: boolean; isDefault: boolean; onChange: (p: Partial<FormModel>) => void; onDefault: () => void }) {
  const toggleEffort = (e: string) => {
    const efforts = m.efforts.includes(e) ? m.efforts.filter((x) => x !== e) : EFFORT_LEVELS.filter((x) => x === e || m.efforts.includes(x));
    onChange({ efforts, default_effort: efforts.length && !efforts.includes(m.default_effort) ? "" : m.default_effort });
  };
  const levels = m.efforts.length ? m.efforts : [...EFFORT_LEVELS];
  return (
    <li data-model={m.id} className="group border-b border-line px-3 py-2.5 last:border-b-0">
      <div className="flex items-center gap-2.5">
        <button type="button" role="checkbox" aria-checked={m.checked} aria-label={t("settings-providerwizard.use_model", { id: m.id })} onClick={() => onChange({ checked: !m.checked })}
          className="touch-hit shrink-0">
          <CheckMark on={m.checked} />
        </button>
        <span className="min-w-0 flex-1">
          <span className="block truncate font-mono text-meta text-ink">{m.id}</span>
          {m.name && <span className="block truncate text-submeta text-ink-3">{m.name}</span>}
        </span>
        {isDefault ? (
          <span className={cx(MODEL_DEFAULT, "bg-accent-tint font-medium text-accent")}>{t("settings-providerwizard.default")}</span>
        ) : (
          // on an unchecked row it also checks it; there it shows on hover and focus (always on touch), so a long list
          // stays quiet, like the row actions of the other lists
          <button type="button" onClick={onDefault}
            className={cx(MODEL_DEFAULT, "text-ink-3 hover:bg-hover hover:text-ink",
              !m.checked && "opacity-0 focus-visible:opacity-100 group-hover:opacity-100 group-focus-within:opacity-100 [@media(hover:none)]:opacity-100")}>
            {t("settings-providerwizard.set_default")}
          </button>
        )}
      </div>
      {m.checked && (
        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2 pl-6.5">
          <label className="flex items-center gap-1.5 text-submeta text-ink-3">
            <span className="whitespace-nowrap">{t("settings-providerwizard.context")}</span>
            <input value={m.context_window} onChange={(e) => onChange({ context_window: e.target.value })} inputMode="numeric" placeholder="200000" aria-label={t("settings-providerwizard.context_window", { id: m.id })}
              className={cx(SMALL, "w-[104px] font-mono tabular-nums")} />
          </label>
          {showEffort && <><div role="group" aria-label={t("settings-providerwizard.efforts_supported", { id: m.id })} className="flex flex-wrap gap-1">
            {EFFORT_LEVELS.map((e) => (
              <button key={e} type="button" aria-pressed={m.efforts.includes(e)} onClick={() => toggleEffort(e)}
                className={cx("touch-hit h-6 whitespace-nowrap rounded-chip px-2 text-[11px] transition-colors duration-150", m.efforts.includes(e) ? "bg-accent-tint font-medium text-accent" : "bg-inset text-ink-3 shadow-hairline hover:text-ink-2")}>
                {effortLabel(e)}
              </button>
            ))}
          </div>
          <div className="flex items-center gap-1.5 text-submeta text-ink-3">
            <span className="whitespace-nowrap">{t("settings-providerwizard.default_effort_short")}</span>
            <SettingsSelect
              value={m.default_effort}
              onChange={(v) => onChange({ default_effort: v })}
              ariaLabel={t("settings-providerwizard.model_default_effort", { id: m.id })}
              align="left"
              className="h-7 w-auto min-w-24 px-2 text-submeta"
              options={[
                { value: "", label: t("settings-providerwizard.unspecified") },
                ...levels.map((e) => ({ value: e, label: effortLabel(e) })),
              ]}
            />
          </div></>}
          <label className="flex min-w-0 max-w-full items-center gap-1.5 text-submeta text-ink-3">
            <span className="whitespace-nowrap">{t("settings-providerwizard.reported_model")}</span>
            <input
              value={m.reported_model}
              onChange={(e) => onChange({ reported_model: e.target.value, reported_model_manual: true })}
              placeholder={t("settings-providerwizard.reported_model_placeholder")}
              aria-label={t("settings-providerwizard.reported_model_aria", { id: m.id })}
              autoComplete="off"
              spellCheck={false}
              className={cx(SMALL, "min-w-0 w-44 max-w-full font-mono")}
            />
            {m.reported_model && (
              <button
                type="button"
                onClick={() => onChange({ reported_model: "", reported_model_manual: true })}
                aria-label={t("settings-providerwizard.reported_model_clear", { id: m.id })}
                className="touch-hit shrink-0 whitespace-nowrap rounded-chip px-1.5 py-0.5 text-submeta text-ink-3 hover:bg-hover hover:text-ink"
              >
                {t("settings-providerwizard.clear")}
              </button>
            )}
          </label>
        </div>
      )}
    </li>
  );
}

function RequestHeaders({ f, setF, hadHeaders, savedNames, error, channelMode = false }: {
  f: ProviderForm;
  setF: React.Dispatch<React.SetStateAction<ProviderForm>>;
  hadHeaders: boolean;
  savedNames?: string[];
  error?: string;
  channelMode?: boolean;
}) {
  const names = hadHeaders && !f.headers_touched && savedNames?.length ? t("settings-providerwizard.headers_names", { names: savedNames.join(", ") }) : "";
  return (
    <SecretField
      field="headers"
      label={t("settings-providerwizard.headers")}
      multiline
      value={f.headers}
      onChange={(v) => setF((x) => ({ ...x, headers: v, headers_touched: true }))}
      placeholder={hadHeaders && !f.headers_touched ? t("settings-providerwizard.headers_set") : t("settings-providerwizard.headers_placeholder")}
      error={error || undefined}
      hint={
        <span className="flex flex-col gap-1">
          {!channelMode && <span>{t(`settings-providerwizard.${headerRuntimeHint(f)}`)}</span>}
          <span>{t("settings-providerwizard.headers_hint")}</span>
          {names && <span>{names}</span>}
          {hadHeaders && !f.headers_touched ? (
            <button type="button" onClick={() => setF((x) => ({ ...x, headers: "", headers_touched: true }))} className="touch-hit self-start text-red hover:underline">
              {t("settings-providerwizard.headers_clear")}
            </button>
          ) : f.headers_touched && hadHeaders && !f.headers.trim() ? (
            <span>{t("settings-providerwizard.headers_cleared")}</span>
          ) : null}
        </span>
      }
    />
  );
}

function Advanced({ f, setF, set, hadEnv, channelMode = false, channelAnthropic = false, disableOneMillionSuffix = false, onDisableOneMillionSuffix }: {
  f: ProviderForm;
  setF: React.Dispatch<React.SetStateAction<ProviderForm>>;
  set: <K extends keyof ProviderForm>(k: K) => (v: ProviderForm[K]) => void;
  hadEnv: boolean;
  channelMode?: boolean;
  channelAnthropic?: boolean;
  disableOneMillionSuffix?: boolean;
  onDisableOneMillionSuffix?: (on: boolean) => void;
}) {
  const ids = useMemo(() => checkedIds(f), [f.models]);
  const launcher = !channelMode && f.kind !== "api";
  const chat = !channelMode && !launcher && f.api === "chat";
  const showClaudeAdvanced = channelMode ? channelAnthropic : launcher && hasTiers(f);
  return (
    <>
      {chat && <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.chat_advanced_hint")}</p>}
      {showClaudeAdvanced && (
        // the tiers people change most are in "Claude Code tiers" above (#4975); Fable and forcing stay here
        <div className="grid items-start gap-3 sm:grid-cols-2">
          <TierSelect label={t("settings-providerwizard.tier_model", { tier: "Fable" })} value={f.fable_model} ids={ids} def={f.model.trim()} auto={f.tier_source.fable === "auto"} onChange={(v) => setF((x) => setTier(x, "fable", v))} />
          <div className="flex items-center gap-3 sm:pt-5">
            <span className="min-w-0 flex-1">
              <span className="block text-meta font-medium text-ink-2">{t("settings-providerwizard.force_subagent")}</span>
              <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.force_subagent_hint")}</span>
            </span>
            <Switch on={f.subagent_force} onChange={set("subagent_force")} label={t("settings-providerwizard.force_subagent")} />
          </div>
        </div>
      )}
      {!channelMode && !chat && (
        <SecretField
          label={t("settings-providerwizard.env")}
          multiline
          value={f.env}
          onChange={(v) => setF((x) => ({ ...x, env: v, env_touched: true }))}
          placeholder={hadEnv && !f.env_touched ? t("settings-providerwizard.env_set") : t("settings-providerwizard.env_placeholder")}
          hint={
            hadEnv && !f.env_touched ? (
              <button type="button" onClick={() => setF((x) => ({ ...x, env: "", env_touched: true }))} className="touch-hit text-red hover:underline">
                {t("settings-providerwizard.env_clear")}
              </button>
            ) : f.env_touched && hadEnv && !f.env.trim() ? (
              t("settings-providerwizard.env_cleared")
            ) : (
              t("settings-providerwizard.env_hint")
            )
          }
        />
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <TextField label={t("settings-providerwizard.proxy")} value={f.proxy} onChange={(v) => setF((x) => ({ ...x, proxy: v, proxy_touched: true }))} mono placeholder="http://127.0.0.1:7890" hint="HTTP_PROXY / HTTPS_PROXY" />
        <TextField label="NO_PROXY" value={f.no_proxy} onChange={set("no_proxy")} mono placeholder="localhost,127.0.0.1" />
        {!channelMode && !chat && <TextField label={t("settings-providerwizard.timeout")} value={f.timeout_ms} onChange={set("timeout_ms")} mono inputMode="numeric" placeholder="3000000" />}
        {(!channelMode || channelAnthropic) && !chat && (
          <>
            <TextField label={t("settings-providerwizard.compact_window")} value={f.compact_window} onChange={set("compact_window")} mono inputMode="numeric" placeholder={t("settings-providerwizard.same_as_model_context")} hint={t("settings-providerwizard.compact_window_hint")} />
            <TextField label={t("settings-providerwizard.max_context")} value={f.max_context} onChange={set("max_context")} mono inputMode="numeric" placeholder={t("settings-providerwizard.same_as_model_context")} />
            <Labelled label={t("settings-providerwizard.default_effort")}>
              <SettingsSelect
                value={f.effort}
                onChange={set("effort")}
                ariaLabel={t("settings-providerwizard.default_effort")}
                fullWidth
                align="left"
                className="h-9 px-3"
                options={[
                  { value: "", label: t("settings-providerwizard.follow_model") },
                  ...EFFORT_LEVELS.map((e) => ({ value: e, label: effortLabel(e) })),
                ]}
              />
            </Labelled>
          </>
        )}
      </div>
      {channelMode && channelAnthropic && onDisableOneMillionSuffix && (
        <div className="flex items-center gap-3">
          <span className="min-w-0 flex-1">
            <span className="block text-meta font-medium text-ink-2">{t("execution.channel_claude_no_1m")}</span>
            <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">{t("execution.channel_claude_no_1m_hint")}</span>
          </span>
          <Switch on={disableOneMillionSuffix} onChange={onDisableOneMillionSuffix} label={t("execution.channel_claude_no_1m")} />
        </div>
      )}
      {channelMode && channelAnthropic && (
        <TextField label={t("settings-providerwizard.args")} value={f.args} onChange={set("args")} mono placeholder="--dangerously-skip-permissions" hint={t("settings-providerwizard.args_hint")} />
      )}
      {launcher && (
        <>
          <div className="grid gap-3 sm:grid-cols-2">
            <TextField label={t("settings-providerwizard.custom_model")} value={f.custom_model} onChange={set("custom_model")} mono placeholder={t("settings-providerwizard.custom_model_placeholder")} />
            <TextField label={t("settings-providerwizard.custom_model_name")} value={f.custom_model_name} onChange={set("custom_model_name")} />
          </div>
          <TextField label={t("settings-providerwizard.custom_model_description")} value={f.custom_model_description} onChange={set("custom_model_description")} hint={t("settings-providerwizard.custom_model_hint")} />
          <TextField label={t("settings-providerwizard.args")} value={f.args} onChange={set("args")} mono placeholder="--dangerously-skip-permissions" hint={t("settings-providerwizard.args_hint")} />
        </>
      )}
    </>
  );
}

/** A tier's model: empty (the session's model, `def` unless the session picks another; `empty` names what else it
 *  follows) or one of the checked models; a stored one that is not checked stays on the list. The default model is not
 *  offered again by name: empty already runs it, and follows the session when it picks another. "Auto" when it filled
 *  itself in (#4975). */
function TierSelect({ label, hint, value, ids, def, auto, empty, onChange }: { label: string; hint?: string; value: string; ids: string[]; def: string; auto: boolean; empty?: string; onChange: (v: string) => void }) {
  const id = useId();
  const options = [...ids.filter((m) => m !== def || m === value), ...(value && !ids.includes(value) ? [value] : [])];
  return (
    <Labelled htmlFor={id} hint={hint} label={
      // one height with or without the pill, so fields side by side line up
      <span className="inline-flex min-h-5 items-center gap-1.5">
        {label}
        {auto && <Pill>{t("settings-providerwizard.tier_auto")}</Pill>}
      </span>
    }>
      <SettingsSelect
        id={id}
        value={value}
        onChange={onChange}
        ariaLabel={label}
        fullWidth
        mono
        align="left"
        className="h-9 px-3"
        options={[
          { value: "", label: empty ?? (def ? t("settings-providerwizard.same_as_default_named", { model: def }) : t("settings-providerwizard.same_as_default")) },
          ...options.map((m) => ({ value: m, label: m })),
        ]}
      />
    </Labelled>
  );
}

const TIER_NAME: Record<TierSlot, () => string> = {
  opus: () => "Opus",
  sonnet: () => "Sonnet",
  light: () => t("settings-providerwizard.tier_light"),
  fable: () => "Fable",
};
const ROW_NAME: Record<TierRow, () => string> = {
  opus: TIER_NAME.opus,
  sonnet: TIER_NAME.sonnet,
  light: TIER_NAME.light,
  haiku: () => "Haiku",
  small: () => t("settings-providerwizard.small_model"),
  subagent: () => t("settings-providerwizard.tier_subagents"),
};
const ROW_HINT: Partial<Record<TierRow, () => string>> = {
  light: () => t("settings-providerwizard.tier_light_hint"),
  small: () => t("settings-providerwizard.small_model_hint"),
  subagent: () => t("settings-providerwizard.subagent_hint"),
};

/** "Sonnet → x, Haiku / small model → y": what taking a suggestion sets. */
const tierList = (tiers: Tiers) =>
  (Object.keys(TIER_NAME) as TierSlot[])
    .filter((s) => tiers[s])
    .map((s) => t("settings-providerwizard.tier_pair", { tier: TIER_NAME[s](), model: tiers[s]! }))
    .join(t("settings-providerwizard.tier_separator"));

/** The suggestion line's words: which of the Haiku tier and the background requests sit on the Opus model, if any. */
function adviceText(a: TierAdvice): string {
  const list = tierList(a.tiers);
  if (!a.sameAsOpus) return t("settings-providerwizard.tiers_suggested", { list });
  const v = { model: a.sameAsOpus, list };
  if (a.haiku && a.small) return t("settings-providerwizard.tiers_same_as_opus", v);
  return a.haiku ? t("settings-providerwizard.tiers_haiku_as_opus", v) : t("settings-providerwizard.tiers_small_as_opus", v);
}

/** ③ for a Claude Code provider (#4975): the model each tier, the background requests and subagents run, under the
 *  models, with "Auto" on what filled itself in; Adjust opens the editor in place. Below it, when the Haiku tier lands
 *  on the Opus model while a lighter one is checked, or a saved provider's empty tiers could use a checked model, one
 *  line says so and Apply takes it. Fable and forcing the subagent model stay under Advanced. */
function ClaudeTiers({ f, setF, saved, open, onToggle }: { f: ProviderForm; setF: React.Dispatch<React.SetStateAction<ProviderForm>>; saved: boolean; open: boolean; onToggle: () => void }) {
  const titleId = useId();
  const bodyId = useId();
  const ids = useMemo(() => checkedIds(f), [f.models]);
  const def = f.model.trim();
  // apart or together as the step opened: a row never disappears under the user while they edit it
  const [split] = useState(() => tiersSplit(f));
  const lines = tierLines(f, split);
  const advice = tierAdvice(f, saved);
  const value = (row: TierRow) => ({ opus: f.opus_model, sonnet: f.sonnet_model, light: f.small_model, haiku: f.haiku_model, small: f.small_model, subagent: f.subagent_model })[row];
  const change = (row: TierRow) => (v: string) =>
    setF((x) => (row === "haiku" ? { ...x, haiku_model: v } : row === "subagent" ? { ...x, subagent_model: v } : setTier(x, row === "small" ? "light" : row, v)));
  return (
    <section aria-labelledby={titleId} className="flex flex-col gap-2.5 rounded-card bg-inset p-3 shadow-hairline">
      <div className="flex items-start gap-3">
        <span className="min-w-0 flex-1">
          <span id={titleId} className="block text-label font-medium text-ink-2">{t("settings-providerwizard.tiers_title")}</span>
          <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.tiers_intro")}</span>
        </span>
        <button type="button" onClick={onToggle} aria-expanded={open} aria-controls={bodyId}
          className="touch-hit inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-[12px] font-medium text-accent hover:underline">
          {open ? t("settings-providerwizard.tiers_close") : t("settings-providerwizard.tiers_adjust")}
          <Icon name="chevron" size={10} stroke={2.4} className="transition-transform duration-150" style={{ transform: open ? "rotate(180deg)" : "none" }} />
        </button>
      </div>
      <div id={bodyId}>
        {open ? (
          <div className="grid gap-3 sm:grid-cols-2">
            {lines.map((l) => (
              <TierSelect key={l.row} label={ROW_NAME[l.row]()} hint={ROW_HINT[l.row]?.()} value={value(l.row)} ids={ids} def={def} auto={l.auto} onChange={change(l.row)}
                // left empty, the Haiku tier runs the small model
                empty={l.row === "haiku" && f.small_model.trim() ? t("settings-providerwizard.same_as_small", { model: f.small_model.trim() }) : undefined} />
            ))}
          </div>
        ) : (
          <dl className="grid grid-cols-[max-content_minmax(0,1fr)] items-baseline gap-x-3 gap-y-1.5">
            {lines.map((l) => (
              <div key={l.row} className="contents">
                <dt className="text-submeta text-ink-3">{ROW_NAME[l.row]()}</dt>
                <dd className="flex min-w-0 items-center gap-1.5">
                  <span className={cx("truncate font-mono text-[12px]", l.model ? "text-ink" : "text-ink-3")}>{l.model || t("settings-providerwizard.same_as_default")}</span>
                  {l.auto ? <Pill>{t("settings-providerwizard.tier_auto")}</Pill> : l.follows && l.model ? (
                    <span className="shrink-0 whitespace-nowrap text-submeta text-ink-3">{l.follows === "small" ? t("settings-providerwizard.tier_follows_small") : t("settings-providerwizard.tier_is_default")}</span>
                  ) : null}
                </dd>
              </div>
            ))}
          </dl>
        )}
      </div>
      {lines.some((l) => l.auto) && <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.tiers_auto_note")}</p>}
      {advice && (
        <div role="status" className={cx("flex items-start gap-1.5 text-meta leading-relaxed", advice.sameAsOpus ? "text-orange" : "text-ink-2")}>
          <Icon name={advice.sameAsOpus ? "warning" : "sparkles"} size={12} stroke={2.2} className="mt-1 shrink-0" />
          <span className="min-w-0 flex-1 break-words">
            {adviceText(advice)}
          </span>
          <LineAction onClick={() => setF((x) => applyTiers(x, advice.tiers))}>{t("settings-providerwizard.tiers_apply")}</LineAction>
        </div>
      )}
    </section>
  );
}
