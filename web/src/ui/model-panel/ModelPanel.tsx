// Shared launcher-first model column (#10249). Selection and setup controls stay in Row and Flyout.
import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useMemo, useReducer, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { agyBindings, agyProduct, isAgyAccount, isAgyProvider } from "../../lib/agy-account-group";
import type { ModelPickerIntent } from "../../lib/model-switch";
import { useAgyProfiles } from "../../lib/use-agy-profiles";
import { machinePath } from "../../lib/machine-route";
import { AgyAccountStrip } from "./AgyAccountStrip";
import { askConfirm } from "../confirm";
import "./ModelPanel.css";
import { t } from "../../i18n";
import { QuotaRecheckButton } from "../QuotaRecheckButton";
import { afterBack, useCloseOnBack } from "../../lib/back-close";
import {
  cleanSetup,
  engineChoices,
  engineSetup,
  levelSetup,
  panelSections,
  rowBlock,
  rowCustomizable,
  shownEffort,
  type PanelConfig,
  type PanelPreset,
  type PanelOverride,
  type PanelProvider,
  type PanelRow,
  type PanelScope,
  type PanelSection,
  type PanelState,
  waitingLevel,
} from "../../lib/model-panel";
import { launcherSections, launcherSearch, quickPicks } from "../../lib/launcher-column";
import { modelFirstView, type ModelFirstRecommendation } from "../../lib/model-first";
import type { PanelBlock } from "../../lib/model-families";
import { navigate } from "../../lib/router";
import { quotaReset, weeklyQuota, type LauncherQuotaAnswer } from "../../lib/quota";
import { hasFinePointer, keyboardFrame } from "../../lib/viewport";
import { settingsHref } from "../../lib/settings-href";
import { Button, cx, Spinner, toast } from "../atoms";
import { Icon } from "../icons";
import { NARROW_QUERY, returnFocus, SHEET_QUERY, useMedia } from "../overlay";
import { AxisColumn, HiddenLaunchersButton, LauncherColumn, LevelColumn, SAVED_SIDE, SpeedSwitch } from "./Columns";
import { axisChoices, entryOf, pairSource, routeAxes, routeWords, runtimeName, sourceFor } from "../../lib/route-axes";
import { effortTitle } from "../../lib/session-actions";
import { AUTO_EFFORT } from "../../lib/session-models";
import { Flyout, type FlyoutMode } from "./Flyout";
import { LauncherRow } from "./LauncherRow";
import { Row } from "./Row";
import { useHiddenLaunchers, useModelGroupRules, usePanelStore } from "./store";

/** A model's thinking efforts in a few words, for a row its list describes no further (#26534): "Thinking effort: Low to
 *  Max", one level by its name, or that it takes none. */
function effortRange(efforts: readonly string[]): string {
  if (!efforts.length) return t("ui-modelpanel.desc_no_efforts");
  if (efforts.length === 1) return t("ui-modelpanel.desc_effort", { level: effortTitle(efforts[0]) });
  return t("ui-modelpanel.desc_efforts", { from: effortTitle(efforts[0]), to: effortTitle(efforts[efforts.length - 1]) });
}

export interface ModelPanelProps {
  /** The element it opens from (the pill); the panel opens above it, right edges aligned. */
  anchor: HTMLElement;
  onClose: () => void;
  providers: PanelProvider[];
  state: PanelState;
  scope: PanelScope;
  /** Applies a whole setup (a row, a favorite, a recent entry); true when it was applied: the panel then records it in
   *  Recent and closes. false: the caller has said why; the panel stays open with the old setup. */
  onPick: (config: PanelConfig) => Promise<boolean>;
  onPickAccount?: (config: PanelConfig) => Promise<boolean>;
  /** A live effort or speed edit on the current model keeps the panel open. */
  onApplyCurrent?: (patch: PanelOverride) => Promise<boolean>;
  /** Refreshes a provider's catalog (also used for Retry). */
  onReload?: (provider: string) => void;
  onCheckQuota?: (provider: string) => Promise<void>;
  /** Forgets a typed model ID (#1644). */
  onForget?: (provider: string, model: string) => void;
  /** Drawn inside the flyout of the model that runs now, under its controls (Claude Code's ultracode switch, #3428). */
  currentExtra?: ReactNode;
  /** Resets an explicit choice in currentExtra when the current setup is reset. */
  currentExtraReset?: () => void;
  /** The launcher's existing quota answer, read by the chat for this computer; unknown providers have no entry. */
  quotas?: Readonly<Record<string, LauncherQuotaAnswer>>;
  /** A strip above the search (a Persona chat's "Following the default" / "Picked for this chat", #5033). */
  header?: ReactNode;
  /** A row on top of the list, in no group (Cindy's "follow" row): following a default instead of a model of one's own
   *  (New Agent: Model settings › New agent). Checked while `active`; a click applies it, and the panel closes once it did. */
  follow?: {
    active: boolean;
    label: string;
    detail?: string;
    warning?: string;
    onFollow: () => boolean | Promise<boolean>;
  };
  /** Ready-made setups listed as a group after the favorites (New Agent's presets); a pick of one goes to `onPreset`. */
  presets?: PanelPreset[];
  onPreset?: (key: string) => boolean | Promise<boolean>;
  /** The flyout lists the other engines its model runs with here (other providers listing it) and picks one on a click. */
  engines?: boolean;
  /** "How to fix" after the reason under a provider that can't take a pick (New Agent's launcher that failed its check);
   *  the panel closes first. */
  onHelp?: (provider: string) => void;
  /** "Configure models" instead of opening Settings › Model providers from here (a dialog that closes first). */
  onConfigure?: () => void;
  /** A dialog the caller opened about the pick on its way is above the panel: the panel sits under its backdrop and
   *  doesn't close on its clicks, focus or Escape (they are the dialog's). */
  held?: boolean;
  /** Enables dual-view mode starting on the specified view ("models" = deduplicated model-first, "routes" = launcher-first 3-column picker with optional advanced Engine × Channel routing). */
  initialView?: "models" | "routes";
  /** Server-recommended execution combinations used to prefer the best runnable route in model-first view. */
  recommended?: readonly ModelFirstRecommendation[];
  /** Display name supplied by the execution catalog for an explicit channel. */
  routeChannelLabel?: (channel: string) => string;
  /** Compact banner rendered above the search bar (e.g. last-known-good recovery bar). */
  banner?: ReactNode;
  /** Inline combination verdict rendered above the model list. */
  routeNote?: ReactNode;
  /** Notifies parent when the inspected config, active view, or displayed effort row changes so 4D validation and model-specific quotas stay in sync. */
  onInspect?: (config: PanelConfig | null, view: "models" | "routes", display?: PanelConfig | null) => void;
  /** Machine ID for browser-local hidden launcher choices (when set, unavailable/redundant launchers can be hidden and restored). */
  machineId?: string;
  intent?: ModelPickerIntent;
  onManageAccounts?: () => void;
}

/** The body's height (rail and list) when the window has room; the panel's own cap (Cindy's max-h). */
const BODY = 428;
const BODY_MIN = 160;
const PANEL_MAX = 560;
const GAP = 6;
const EDGE = 8;
/** Wide enough for the four columns (engine, channel, models, thinking levels; #12315, four-dimension picker); narrower groups
 *  the launchers under their engine, each named by its channel. */
const COLUMNS_QUERY = "(min-width: 768px)";
/** The columns' body height: their rows are one line each, so the same list needs less room. */
const COLUMNS_BODY = 352;
/** A star just saved stays filled this long on the row it was saved from. */
const STAR_FLASH_MS = 700;

interface Geometry {
  left: number;
  top: number;
  body: number;
  /** The first placement's clip from the pill's shape (the opening animation); set once. */
  from?: string;
  shift?: number;
}

const rowsOf = (list: HTMLElement | null) => (list ? [...list.querySelectorAll<HTMLElement>("[data-panel-row], [data-panel-launcher]")] : []);

export function ModelPanel({ anchor, onClose, providers, state, scope, onPick, onPickAccount = onPick, onApplyCurrent, onReload, onCheckQuota, onForget, quotas, currentExtra, currentExtraReset, header, follow, presets, onPreset, engines, onHelp, onConfigure, held, initialView, recommended, routeChannelLabel, banner, routeNote, onInspect, machineId, intent, onManageAccounts }: ModelPanelProps): ReactNode {
  const store = usePanelStore(scope, machineId);
  const accountData = useAgyProfiles(machineId ?? "", providers.some(provider => isAgyAccount(provider.id)));
  const profiles = accountData.data?.profiles ?? [];
  const bindings = agyBindings(profiles);
  const accountCount = (items: PanelProvider[]) => !accountData.loading && !accountData.error && items.length &&
    items.every(item => profiles.some(profile => profile.launcher === item.id)) ? bindings.count(items) : undefined;
  const retryAccounts = accountData.error ? accountData.retry : undefined;
  const [stackKey, setStackKey] = useState<string>();
  const [chosenAccount, setChosenAccount] = useState<string>();
  const hiddenStore = useHiddenLaunchers(scope, machineId);
  const effectiveHidden = useMemo(() => {
    const out = new Set<string>();
    for (const id of hiddenStore.hidden) {
      if (id !== state.current?.provider) out.add(id);
    }
    return out;
  }, [hiddenStore.hidden, state.current?.provider]);
  const shownProviders = useMemo(() => {
    if (!effectiveHidden.size) return providers;
    const kept = providers.filter((p) => !effectiveHidden.has(p.id));
    return kept.length ? kept : providers;
  }, [providers, effectiveHidden]);
  const hiddenProviders = useMemo(() => {
    if (!effectiveHidden.size || shownProviders === providers) return [];
    return providers.filter((p) => effectiveHidden.has(p.id));
  }, [providers, shownProviders, effectiveHidden]);
  const listId = useId();
  const dualView = initialView !== undefined;
  const [view, setView] = useState<"models" | "routes">(intent ? "routes" : initialView ?? "routes");
  const [routingMode, setRoutingMode] = useState<"launchers" | "axes">("launchers");
  const initialProvider = intent ? shownProviders.find(item => item.id === intent.launcher)?.id
    ?? shownProviders.find(item => isAgyAccount(item.id))?.id ?? intent.launcher : state.current?.provider;
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set(initialProvider ? [initialProvider] : []));
  const [query, setQuery] = useState("");
  // families unfolded during this opening ("Earlier versions"); a new opening starts folded again
  const [openFamilies, setOpenFamilies] = useState<ReadonlySet<string>>(() => new Set());
  // the user's own model groups (Settings › Models › Connections), before the series the panel recognizes by itself
  const groupRules = useModelGroupRules();
  const searching = query.trim() !== "";
  // reference prices per one million tokens are an Agents detail: a Persona chat says what a reply cost only in plain
  // words (docs/web/web.md "What it cost", super rules 0 and 4), so its panel draws none, not even "Price unknown"
  const showPrice = scope === "agent";
  // a wide screen draws three columns: the launcher chosen on the left lists its models in the middle
  const columns = useMedia(COLUMNS_QUERY);
  const [side, setSide] = useState<string>(() => initialProvider ?? shownProviders[0]?.id ?? SAVED_SIDE);
  // the model whose levels and extras the right column and the footer show: the one picked here, else the one that runs
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const input = useMemo(
    () => ({
      providers: shownProviders,
      state,
      query,
      favorites: store.favorites,
      recent: store.recent,
      overrides: store.overrides,
      presets,
      openFamilies,
      groupRules,
    }),
    [shownProviders, state, query, store.favorites, store.recent, store.overrides, presets, openFamilies, groupRules],
  );
  const sections = useMemo(() => launcherSections(input), [input]);
  const quick = useMemo(() => quickPicks(input), [input]);
  const found = useMemo(() => (searching ? launcherSearch(input) : []), [input, searching]);
  const presetSections = useMemo(() => panelSections({ ...input, view: { kind: "all" } }).filter((s) => s.kind === "presets"), [input]);
  const modelFirst = useMemo(
    () =>
      dualView && view === "models"
        ? modelFirstView({
            providers: shownProviders,
            state,
            query,
            favorites: store.favorites,
            recent: store.recent,
            overrides: store.overrides,
            openFamilies,
            recommended,
            groupRules,
          })
        : null,
    [dualView, view, shownProviders, state, query, store.favorites, store.recent, store.overrides, openFamilies, recommended, groupRules],
  );
  const toggleLauncher = (id: string) => {
    setFly(null);
    setExpanded((now) => {
      const next = new Set(now);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  };
  const toggleFamily = (key: string) =>
    setOpenFamilies((now) => {
      const next = new Set(now);
      if (!next.delete(key)) next.add(key);
      return next;
    });
  const sideSection = columns && side !== SAVED_SIDE ? sections.find((s) => s.provider?.id === side) : undefined;
  // the four dimensions (four-dimension picker): the providers split into engines (runtimes only) and channels (gateways, sign-ins,
  // launchers); the side is the provider of the chosen engine × channel
  const axes = useMemo(() => routeAxes(shownProviders.map((p) => p.unavailable && p.unavailableUntil ? {
    ...p,
    unavailable: [p.unavailable, t("ui-modelpanel.quota_exhausted"), t("ui-modelpanel.quota_reset_estimate", { reset: quotaReset(p.unavailableUntil) })].join(" · "),
  } : p)), [shownProviders]);
  // a hub route its launcher already stands for is deduplicated (the route that runs now stays)
  const visibleProviders = useMemo(
    () => shownProviders.filter((p) => isAgyAccount(p.id) || !entryOf(axes, p.id)?.alias || p.id === state.current?.provider),
    [shownProviders, axes, state.current?.provider],
  );
  const { accounts, products } = useMemo(() => agyProduct(visibleProviders, isAgyAccount(side) ? side : state.current?.provider),
    [visibleProviders, side, state.current?.provider]);
  const visibleSections = useMemo(() => {
    const byId = new Map(sections.map(section => [section.provider?.id, section]));
    return products.flatMap(provider => byId.get(provider.id) ?? []);
  }, [products, sections]);
  useEffect(() => {
    if (side !== SAVED_SIDE && !shownProviders.some((p) => p.id === side)) {
      setSide(state.current?.provider ?? visibleProviders[0]?.id ?? shownProviders[0]?.id ?? SAVED_SIDE);
    }
  }, [side, shownProviders, visibleProviders, state.current?.provider]);
  const canHideLauncher = useCallback(
    (p: PanelProvider) => Boolean(machineId) && p.id !== state.current?.provider && (Boolean(p.unavailable || p.locked) || visibleProviders.length > 1),
    [machineId, state.current?.provider, visibleProviders.length],
  );
  const hideLauncher = useCallback(
    (id: string) => {
      if (id === state.current?.provider) return;
      hiddenStore.hide(id);
      if (side === id) {
        const next = visibleProviders.find((p) => p.id !== id)?.id ?? state.current?.provider ?? SAVED_SIDE;
        setSide(next);
        setSelectedKey(null);
      }
    },
    [state.current?.provider, hiddenStore, side, visibleProviders],
  );
  const matches = products.filter((p) =>
    query
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .every((word) => [p.name, p.id, p.engineLabel].some((value) => value?.toLowerCase().includes(word))),
  );
  const sideEntry = side !== SAVED_SIDE ? entryOf(axes, side) : undefined;
  const choices = useMemo(() => axisChoices(axes, { runtime: sideEntry?.runtime, channel: sideEntry?.channel }), [axes, sideEntry?.runtime, sideEntry?.channel]);
  // In advanced 4D Engine × Channel routing, filter column 2 strictly to compatible channels and keep column 1 free of
  // cross-channel mismatch clutter (genuine unavailability reasons on muted engines stay visible).
  const axisRuntimes = useMemo(
    () => choices.runtimes.map((r) => (r.muted ? r : { id: r.id, label: r.label })),
    [choices.runtimes],
  );
  const axisChannels = useMemo(
    () => choices.channels.filter((c) => !c.disabled),
    [choices.channels],
  );
  const channelName = (id: string | undefined) => {
    const e = entryOf(axes, id);
    return e ? axes.channels.find((c) => c.id === e.channel)?.label : undefined;
  };
  const rows = useMemo(
    () =>
      modelFirst
        ? searching
          ? modelFirst.rows
          : [...modelFirst.quick, ...presetSections.flatMap((s) => s.rows), ...modelFirst.rows]
        : searching
          ? found
          : columns
            ? side === SAVED_SIDE
              ? [...quick, ...presetSections.flatMap((s) => s.rows)]
              : (sideSection?.rows ?? [])
            : [...quick, ...presetSections.flatMap((s) => s.rows), ...visibleSections.filter((s) => expanded.has(s.provider!.id)).flatMap((s) => s.rows)],
    [modelFirst, searching, found, quick, presetSections, visibleSections, expanded, columns, side, sideSection],
  );
  const levelRow = columns
    ? (rows.find((r) => r.key === selectedKey) ?? rows.find((r) => r.current) ?? (modelFirst ? modelFirst.rows[0] : undefined))
    : undefined;
  // the effort column never goes blank on an engine or channel whose models don't include the one that runs: it shows
  // the new route's default model (else its first) until another is pointed at
  const effortRow =
    levelRow ??
    (columns && !modelFirst && side !== SAVED_SIDE
      ? (rows.find((r) => r.kind === "model" && r.model.currentDefault) ?? rows.find((r) => r.kind === "model" && r.model.providerDefault) ?? rows.find((r) => r.kind === "model"))
      : undefined);

  // the default view (model + effort) says which engine · channel · model · effort it picked for you (a Default row: the
  // model it runs)
  const autoRow = modelFirst ? (levelRow ?? rows.find((r) => r.current) ?? modelFirst.quick[0] ?? modelFirst.rows[0]) : undefined;
  let autoRoute = "";
  if (autoRow) {
    const { runtime, channel } = autoRow.setup;
    const explicit = Boolean(runtime || channel);
    const channelLabel = channel?.startsWith("native:") ? t("ui-modelpanel.axis_native")
      : channel ? routeChannelLabel?.(channel) || channelName(channel) || channel
        : channelName(autoRow.provider.id);
    const route = explicit
      ? [runtimeName(runtime ?? entryOf(axes, autoRow.provider.id)?.runtime ?? ""), channelLabel].filter(Boolean).join(" · ")
      : routeWords(axes, autoRow.provider.id);
    const effort = explicit ? autoRow.setup.effort : shownEffort(autoRow.setup, autoRow.model);
    autoRoute = [route, autoRow.model.runs || autoRow.model.name, effort && effortTitle(effort)].filter(Boolean).join(" · ");
  }

  const onInspectRef = useRef(onInspect);
  onInspectRef.current = onInspect;
  useEffect(() => {
    if (!onInspectRef.current) return;
    const inspected: PanelConfig | null =
      levelRow?.setup ?? (view === "routes" && side !== SAVED_SIDE ? { provider: side, model: "" } : null);
    onInspectRef.current(inspected, view, effortRow?.setup ?? null);
  }, [levelRow, effortRow, view, side]);

  const panel = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const search = useRef<HTMLInputElement>(null);
  const glide = useRef<HTMLDivElement>(null);
  const live = Boolean(onApplyCurrent);
  const phone = useMedia(SHEET_QUERY);
  const narrow = useMedia(NARROW_QUERY);

  // a pick on its way (everything waits); a flyout edit of the model that runs now on its way (its new value shows)
  const [picking, setPicking] = useState(false);
  const [applying, setApplying] = useState<{
    key: string;
    patch: PanelOverride;
  } | null>(null);
  const [fly, setFly] = useState<{
    key: string;
    el: HTMLElement;
    keyboard: boolean;
  } | null>(null);
  const [flash, setFlash] = useState("");
  const closeFly = useCallback(() => setFly(null), []);
  const mounted = useRef(true);
  const activeMachine = useRef(machineId);
  activeMachine.current = machineId;
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const flyRow = fly ? rows.find((r) => r.key === fly.key) : undefined;
  // a row that went (a search, another view, a favorite removed) takes its flyout with it; so does a dialog over the panel
  useEffect(() => {
    if (fly && (held || !flyRow || !fly.el.isConnected)) setFly(null);
  }, [fly, flyRow, held]);

  useEffect(() => {
    if (!flash) return;
    const timer = setTimeout(() => setFlash(""), STAR_FLASH_MS);
    return () => clearTimeout(timer);
  }, [flash]);

  // ── where it sits ──
  const [geo, setGeo] = useState<Geometry | null>(null);
  const [width, setWidth] = useState(0);
  // placed again after every render; this asks for one when only the window moved
  const [, replace] = useReducer((n: number) => n + 1, 0);
  useLayoutEffect(() => {
    const el = panel.current;
    const b = body.current;
    if (!el || !b) return;
    // as wide as it has been in single-column mode; desktop column mode tracks the active 2/3 column width directly
    if (!columns && el.offsetWidth > width) setWidth(el.offsetWidth);
    const a = anchor.getBoundingClientRect();
    const frame = narrow ? keyboardFrame(innerHeight, window.visualViewport) : undefined;
    const lo = (frame?.top ?? 0) + EDGE;
    const hi = frame ? frame.top + frame.height - EDGE : innerHeight - EDGE;
    const chrome = el.offsetHeight - b.offsetHeight;
    const natural = chrome + (columns ? COLUMNS_BODY : BODY);
    const cap = Math.min(PANEL_MAX, innerHeight - 120);
    const above = a.top - GAP - lo;
    const below = hi - (a.bottom + GAP);
    const up = above >= Math.min(natural, cap) || above >= below;
    const room = up ? above : below;
    const bodyH = Math.max(BODY_MIN, Math.min(natural, Math.max(cap, BODY_MIN + chrome), room) - chrome);
    const h = chrome + bodyH;
    const w = columns ? el.offsetWidth : Math.max(el.offsetWidth, width);
    const left = Math.max(EDGE, Math.min(a.right - w, innerWidth - w - EDGE));
    let top = up ? a.top - GAP - h : a.bottom + GAP;
    top = Math.max(lo, Math.min(top, hi - h));
    setGeo((was) => {
      if (was && was.left === left && was.top === top && was.body === bodyH) return was;
      if (was) return { ...was, left, top, body: bodyH };
      // the first placement: the opening grows out of the pill (its shape at the panel's edge nearest to it)
      const shift = up ? a.bottom - (top + h) : a.top - top;
      const inset = (v: number, max: number) => Math.max(0, Math.min(max, Math.round(v)));
      const it = inset(a.top - (top + shift), h);
      const ib = inset(top + shift + h - a.bottom, h - it);
      const il = inset(a.left - left, w);
      const ir = inset(left + w - a.right, w - il);
      return {
        left,
        top,
        body: bodyH,
        shift,
        from: `inset(${it}px ${ir}px ${ib}px ${il}px round ${Math.round(a.height / 2)}px)`,
      };
    });
  });

  // the keyboard sliding in on a phone, a window that changes height: placed again; one that changes width: closed
  useEffect(() => {
    let w = innerWidth;
    const resize = () => {
      if (innerWidth !== w) {
        w = innerWidth;
        onClose();
      } else replace();
    };
    const vv = window.visualViewport;
    const again = () => replace();
    addEventListener("resize", resize);
    vv?.addEventListener("resize", again);
    vv?.addEventListener("scroll", again);
    return () => {
      removeEventListener("resize", resize);
      vv?.removeEventListener("resize", again);
      vv?.removeEventListener("scroll", again);
    };
  }, [onClose]);

  // ── closing from outside ──
  const [confirming, setConfirming] = useState(false);
  const latest = useRef({ fly, onClose, held });
  latest.current = { fly, onClose, held: held || confirming };
  // On a narrow screen Back closes it, its flyout with it, and stays where it opened
  useCloseOnBack(true, onClose, narrow);
  // Going elsewhere from it (Configure models, a provider's How to fix) waits for its entry to come off first: the caller
  // may also close a sheet under it and navigate, which would otherwise leave the sheet's entry under the new page.
  const leave = (go: () => void) => {
    onClose();
    if (narrow) afterBack(go);
    else go();
  };
  const help = onHelp && ((provider: string) => leave(() => onHelp(provider)));
  useEffect(() => {
    const inside = (n: Node | null) => Boolean(n && (panel.current?.contains(n) || anchor.contains(n) || (n instanceof Element && n.closest("[data-model-flyout], [data-menu]"))));
    const down = (e: PointerEvent) => {
      if (!latest.current.held && !inside(e.target as Node | null)) latest.current.onClose();
    };
    const focus = (e: FocusEvent) => {
      if (!latest.current.held && !inside(e.target as Node | null)) latest.current.onClose();
    };
    const key = (e: globalThis.KeyboardEvent) => {
      if (latest.current.held || e.key !== "Escape" || e.isComposing || e.keyCode === 229) return;
      if (document.querySelector("[data-menu]")) return;
      e.preventDefault();
      e.stopPropagation();
      const { fly: open, onClose: close } = latest.current;
      if (open) {
        setFly(null);
        if (open.el.isConnected) open.el.focus({ preventScroll: true });
        return;
      }
      close();
      if (panel.current) returnFocus(panel.current, anchor);
    };
    addEventListener("pointerdown", down, true);
    document.addEventListener("focusin", focus);
    addEventListener("keydown", key, true);
    return () => {
      removeEventListener("pointerdown", down, true);
      document.removeEventListener("focusin", focus);
      removeEventListener("keydown", key, true);
    };
  }, [anchor]);

  // the search has the focus once it shows (a touch screen keeps its keyboard down until the search is tapped)
  const placed = Boolean(geo);
  useEffect(() => {
    if (placed && hasFinePointer()) search.current?.focus({ preventScroll: true });
  }, [placed]);

  // Keep the follow row and launcher summaries visible on opening; a new search or view starts at the top.
  const viewKey = query.trim().toLowerCase();
  useLayoutEffect(() => {
    if (!list.current) return;
    list.current.scrollTop = 0;
    if (intent && !viewKey && view === "routes") list.current.querySelector("[data-agy-accounts]")?.scrollIntoView?.({ block: "nearest" });
  }, [viewKey, view, side, intent?.launcher, placed]);

  // ── the hover that glides from row to row ──
  const hot = useRef<HTMLElement | null>(null);
  const glideTo = (row: HTMLElement | null) => {
    const g = glide.current;
    const container = list.current;
    if (!g || !container) return;
    if (hot.current && hot.current !== row) delete hot.current.dataset.glide;
    hot.current = row;
    if (!row) {
      g.style.opacity = "0";
      return;
    }
    row.dataset.glide = "";
    const appearing = g.style.opacity !== "1";
    // Compute position relative to `list.current` (the glide overlay's containing block) rather than `row.offsetParent`,
    // because groups like `data-panel-quick` and `data-panel-section="presets"` establish their own `position: relative`
    // offset parents (#22232).
    const cr = container.getBoundingClientRect();
    const rr = row.getBoundingClientRect();
    let left: number;
    let top: number;
    let rowW: number;
    let rowH: number;
    if (cr.width > 0 || cr.height > 0 || rr.width > 0 || rr.height > 0) {
      left = rr.left - cr.left + container.scrollLeft;
      top = rr.top - cr.top + container.scrollTop;
      rowW = rr.width;
      rowH = rr.height;
    } else {
      left = 0;
      top = 0;
      let cur: HTMLElement | null = row;
      while (cur && cur !== container) {
        left += cur.offsetLeft;
        top += cur.offsetTop;
        cur = cur.offsetParent as HTMLElement | null;
      }
      rowW = row.offsetWidth;
      rowH = row.offsetHeight;
    }
    // it appears where it is wanted and glides only between rows
    if (appearing) g.style.transition = "none";
    g.style.transform = `translate(${left}px, ${top}px)`;
    g.style.width = `${rowW}px`;
    g.style.height = `${rowH}px`;
    g.style.opacity = "1";
    if (appearing) {
      void g.offsetHeight;
      g.style.transition = "";
    }
  };
  const restingRow = (): HTMLElement | null => {
    if (fly?.el.isConnected) return fly.el;
    const a = document.activeElement;
    return a instanceof HTMLElement && a.matches("[data-panel-row]:focus-visible") ? a : null;
  };
  // Clear stale hover highlight when the list switches view, side, or search filter (#22232).
  useLayoutEffect(() => {
    glideTo(restingRow());
    // eslint-disable-next-line react-hooks/exhaustive-deps -- intentionally clears glide on list-scope switches
  }, [view, side, viewKey]);
  // rows drawn again (a list read, a star, follow-row or note changes, or panel reposition) keep their glide aligned
  useLayoutEffect(() => {
    const h = hot.current;
    if (h && !h.isConnected) glideTo(null);
    else if (h) glideTo(h);
    else if (fly?.el.isConnected) glideTo(fly.el);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- follows the rows, layout shifts, and the flyout
  }, [sections, modelFirst, view, side, fly, follow?.active, follow?.detail, follow?.warning, state.busy, state.note, state.hint, routeNote, geo]);

  // ── what a row does ──
  // a pick of a row, a preset, an engine in a flyout or the follow row: everything waits for it; once applied, the setup
  // (not the follow row's: it is no model of its own) goes into Recent and the panel closes. The columns stay open for
  // the effort and the speed after a model (#12315): they close from outside, and Recent takes the last setup applied.
  const lastApplied = useRef<(() => void) | null>(null);
  useEffect(() => () => {
    lastApplied.current?.();
    lastApplied.current = null;
  }, [machineId, scope]);
  const remember = (setup: PanelConfig) => {
    if (columns && mounted.current && activeMachine.current === machineId) lastApplied.current = () => store.pushRecent(setup);
    else store.pushRecent(setup);
  };
  const apply = async (run: () => boolean | Promise<boolean>, setup: PanelConfig | null): Promise<boolean> => {
    if (picking) return false;
    setPicking(true);
    let ok = false;
    try {
      ok = await run();
    } catch {
      ok = false;
    }
    if (ok && setup) remember(setup);
    if (!mounted.current) return ok;
    setPicking(false);
    if (ok && !columns) onClose();
    return ok;
  };
  const needsAccount = (row: PanelRow) => intent && state.starting && accounts.length > 1 &&
    row.kind === "model" && isAgyAccount(row.provider.id) && chosenAccount !== row.provider.id;
  const pick = async (row: PanelRow, fromAccount = false) => {
    if (!fromAccount && (row.accounts || needsAccount(row))) {
      setStackKey(row.key);
      return false;
    }
    if (legacySaved(row) && !await confirmSaved(row)) return false;
    if (columns) setSelectedKey(row.key);
    const was = state.current?.effort;
    const select = isAgyAccount(row.provider.id) ? onPickAccount : onPick;
    const ok = await apply(() => (row.kind === "preset" && row.preset && onPreset ? onPreset(row.preset.key) : select(row.setup)), row.setup);
    // a switch keeps the effort (rowSetup); one the new model doesn't take is said, never dropped quietly (#26534)
    if (ok && row.kind === "model" && !row.current && !state.starting && was && was !== AUTO_EFFORT && !row.setup.effort && !row.model.variants) {
      toast(t("ui-modelpanel.effort_not_kept", { model: row.model.name, effort: effortTitle(was) }), "info");
    }
    return ok;
  };

  function legacySaved(row: PanelRow) {
    return (row.kind === "favorite" || row.kind === "recent") && isAgyProvider(row.provider.id) && !row.setup.machineId;
  }

  async function confirmSaved(row: PanelRow) {
    if (!machineId) return false;
    setConfirming(true);
    try {
      const accepted = await askConfirm({ title: t("agy-profiles.confirm_machine", { launcher: row.provider.id, machine: machineId }),
        confirmLabel: t("agy-profiles.use_account") });
      if (!accepted || !mounted.current || activeMachine.current !== machineId) return false;
      store.claimSaved(row.favorite ?? row.setup);
      return true;
    } finally {
      setConfirming(false);
    }
  }

  const star = async (row: PanelRow) => {
    if (row.kind === "favorite" && row.favorite) store.removeFavorite(row.favorite.uid);
    else if (row.kind === "recent" && row.starredUid) store.removeFavorite(row.starredUid);
    else {
      if (legacySaved(row) && !await confirmSaved(row)) return;
      store.addFavorite(row.setup);
      setFlash(row.key);
    }
  };

  const applyLive = async (row: PanelRow, patch: PanelOverride): Promise<boolean> => {
    if (!onApplyCurrent) return false;
    setApplying({ key: row.key, patch });
    let ok = false;
    try {
      ok = await onApplyCurrent(patch);
    } catch {
      ok = false;
    }
    if (mounted.current) setApplying(null);
    return ok;
  };

  const edit = async (row: PanelRow, patch: PanelOverride): Promise<boolean> => {
    if (row.kind === "favorite" && row.favorite) {
      store.updateFavorite(row.favorite.uid, patch);
      return true;
    }
    if (row.kind !== "model") return false;
    const variants = row.model.variants;
    if (variants && patch.effort !== undefined) {
      // a model listed per level: its effort is another model ID. The one that runs now switches to it (or picks itself
      // back to drop a pending switch), as a pick does; any other row stands for the level chosen, and the list's first
      // needs no override
      if (row.current) {
        const setup = levelSetup(row, patch.effort);
        if (!setup || (setup.model === row.model.id && !state.pending)) return false;
        const ok = await apply(() => onPick(setup), setup);
        if (ok) store.setOverride(row.provider.id, variants.base, { effort: patch.effort === variants.first ? undefined : patch.effort });
        return ok;
      }
      store.setOverride(row.provider.id, variants.base, { effort: patch.effort === variants.first ? undefined : patch.effort });
      return true;
    }
    if (row.current && live) {
      if (!(await applyLive(row, patch))) return false;
      if (columns) remember(cleanSetup({ ...row.setup, ...patch }));
    }
    store.setOverride(row.provider.id, variants?.base ?? row.model.id, patch);
    return !row.current || live;
  };

  const reset = async (row: PanelRow) => {
    if (row.kind !== "model") return;
    // a folded row's level comes back to the list's first; the one that runs keeps running until another is picked
    if (row.model.variants) return store.resetOverride(row.provider.id, row.model.variants.base);
    if (row.current && live) {
      const patch: PanelOverride = {};
      // An agy or codex start uses its configured default when the request omits effort.
      const d = state.starting && (row.provider.engine === "agy" || row.provider.engine === "codex") ? undefined : row.model.defaultEffort;
      if (d && row.setup.effort && row.setup.effort !== d) patch.effort = d;
      // no default known: back to none, the model's own (an Agent not started yet; a running one sends nothing for it)
      else if (!d && row.setup.effort) patch.effort = "";
      if (row.setup.speed && row.setup.speed !== "standard" && row.model.speeds?.some((choice) => choice.id === "standard")) patch.speed = "standard";
      if (Object.keys(patch).length && !(await applyLive(row, patch))) return;
      currentExtraReset?.();
    }
    store.resetOverride(row.provider.id, row.model.id);
  };

  // the right column: a level of the model that runs applies at once as its flyout's slider does; any other model is
  // picked with that level (a model listed per level: that level's own model). Either way the level is kept as the
  // one this model opens at next time.
  const chooseLevel = async (row: PanelRow, effort: string) => {
    if (row.accounts || needsAccount(row)) {
      setStackKey(row.key);
      return;
    }
    if (legacySaved(row) && !await confirmSaved(row)) return;
    if (row.current && row.kind === "model") {
      await edit(row, { effort });
      return;
    }
    const setup = row.model.variants ? levelSetup(row, effort) : cleanSetup({ ...row.setup, effort });
    if (!setup) return;
    setSelectedKey(row.key);
    const ok = await apply(() => onPick(setup), setup);
    if (ok && row.kind === "model") {
      const variants = row.model.variants;
      if (variants) store.setOverride(row.provider.id, variants.base, { effort: effort === variants.first ? undefined : effort });
      else store.setOverride(row.provider.id, row.model.id, { effort });
    }
  };
  const levelOff = (row: PanelRow | undefined) =>
    picking || Boolean(applying) || !row || row.kind === "preset" || row.kind === "typed" || (Boolean(rowBlock(row.provider, state, row.current, row.model)) && !(row.current && rowCustomizable(row, state, live)));
  const chooseSide = (id: string) => {
    setFly(null);
    setSelectedKey(null);
    setQuery("");
    setSide(id);
  };
  const manageAccounts = machineId ? () => leave(onManageAccounts ?? (() => navigate(`${machinePath(machineId, { subview: "management" })}#agy-accounts`))) : undefined;
  const accountStrip = (provider: PanelProvider) => isAgyAccount(provider.id) && (
    <AgyAccountStrip accounts={accounts} profiles={profiles} onRetry={retryAccounts} selected={provider.id} frozen={picking}
      model={intent?.model || levelRow?.setup.model || (isAgyAccount(state.current?.provider) ? state.current?.model : undefined)}
      onManage={manageAccounts} onSelect={account => {
        setChosenAccount(account.id);
        chooseSide(account.id);
        setExpanded(now => new Set([...Array.from(now).filter(id => !isAgyAccount(id)), account.id]));
        const target = intent?.model && account.models?.find(item => item.id === intent.model && !item.custom);
        const profile = profiles.find(item => item.launcher === account.id);
        if (target && !account.error && !account.loading && profile?.signed_in !== false && profile?.enabled !== false && !rowBlock(account, state, false, target)) {
          const setup = { provider: account.id, model: target.id };
          void apply(() => onPickAccount(setup), setup);
        }
      }} />
  );
  // an engine moves to its route on the channel chosen now, else its own sign-in, else its first; a channel to the
  // chosen engine's route on it (a channel the engine has no route on is greyed and can't be chosen)
  const chooseRuntime = (runtime: string) => {
    const id = sourceFor(axes, runtime, sideEntry?.channel);
    if (id) chooseSide(id);
  };
  const chooseChannel = (channel: string) => {
    const runtime = sideEntry?.runtime ?? axes.entries.find((e) => e.channel === channel)?.runtime;
    const id = pairSource(axes, runtime, channel);
    if (id) chooseSide(id);
  };
  const toggleView = () => {
    setFly(null);
    setSelectedKey(null);
    setQuery("");
    if (view === "models") {
      const target = levelRow?.provider.id ?? state.current?.provider ?? visibleProviders[0]?.id ?? providers[0]?.id ?? SAVED_SIDE;
      setSide(target);
      if (target !== SAVED_SIDE) setExpanded(new Set([target]));
      setRoutingMode("launchers");
      setView("routes");
    } else {
      setView("models");
    }
  };
  const toggleRoutingMode = () => {
    setFly(null);
    setSelectedKey(null);
    setQuery("");
    setRoutingMode((m) => (m === "launchers" ? "axes" : "launchers"));
  };

  const openFlyout = (row: PanelRow, el: HTMLElement, toggle: boolean, keyboard: boolean) => {
    if (toggle && fly?.key === row.key) return setFly(null);
    setFly({ key: row.key, el, keyboard });
  };

  // ── keys ──
  const focusRow = (to: HTMLElement | undefined) => {
    if (!to) return;
    to.focus({ preventScroll: true });
    to.scrollIntoView?.({ block: "nearest" });
    glideTo(to.getAttribute("aria-disabled") ? null : to);
  };
  const searchKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return;
    const all = rowsOf(list.current);
    if (e.key === "ArrowDown" || (e.key === "Tab" && !e.shiftKey)) {
      if (!all.length) return;
      e.preventDefault();
      focusRow(all.find((r) => r.hasAttribute("data-current")) ?? all[0]);
    } else if (e.key === "Enter" && searching) {
      // a search and Enter: the first row that can be picked (a typed ID's "Use …" too)
      e.preventDefault();
      const first = (intent && rows.find(row => row.accounts)) ??
        rows.find(row => row.accounts || !rowBlock(row.provider, state, row.current, row.model));
      if (first) void pick(first);
    }
  };
  const listKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const all = rowsOf(list.current);
    const at = all.indexOf(e.target as HTMLElement);
    if (at < 0) return;
    e.preventDefault();
    if (e.key === "ArrowUp" && at === 0) return search.current?.focus();
    focusRow(all[Math.max(0, Math.min(all.length - 1, at + (e.key === "ArrowDown" ? 1 : -1)))]);
  };

  const second = (row: PanelRow): { text: string; describes?: boolean } => {
    const name = row.provider.name;
    if (row.kind === "typed") return { text: `${name} · ${t("ui-modelpanel.use_typed_note")}` };
    if (row.kind === "preset") return { text: `${name} · ${row.preset?.description || row.model.name}` };
    if (row.model.custom) return { text: `${name} · ${t("ui-modelpanel.typed_before")}` };
    if (modelFirst && !columns && row.kind === "model") {
      const q = isAgyAccount(row.provider.id) ? undefined : weeklyQuota(quotas?.[row.provider.id]);
      const via = q ? `${name} · ${q.remaining}%` : name;
      return { text: row.model.description ? `${via} · ${row.model.description}` : via };
    }
    if (row.kind === "model" && row.model.providerDefault && row.model.description) {
      return { text: searching ? `${name} · ${row.model.description}` : row.model.description };
    }
    if (!searching && !columns && row.kind === "model" && shownProviders.some((p) => p.id !== row.provider.id && p.models?.some((m) => m.name === row.model.name))) return { text: name };
    // every model row says what it is in a line (#26534): its list's description, else the thinking it takes (the
    // provider is the left column's already)
    if (!searching && row.kind === "model") return { text: row.model.description || effortRange(row.model.efforts), describes: true };
    return { text: name };
  };

  const routeTagOf = (row: PanelRow) => {
    if (!modelFirst || !columns || row.kind === "favorite" || row.kind === "recent" || row.kind === "typed") return undefined;
    const q = isAgyAccount(row.provider.id) ? undefined : weeklyQuota(quotas?.[row.provider.id]);
    if (!modelFirst.multiProvider && !q) return undefined;
    return {
      label: row.provider.name,
      ...(q ? { quota: { remaining: q.remaining, tone: q.tone } } : {}),
      title: q ? t("ui-modelpanel.weekly_left", { label: row.provider.name, percent: q.remaining }) : row.provider.name,
    };
  };

  const renderRow = (row: PanelRow) => {
    const customizable = rowCustomizable(row, state, live);
    const removes = row.kind === "favorite" || (row.kind === "recent" && Boolean(row.starredUid));
    const two = second(row);
    const stack = row.accounts ?? (stackKey === row.key && needsAccount(row) ? [row] : undefined);
    const first = stack?.find(item => item.provider.id === row.provider.id) ?? stack?.[0];
    const extra = stack ? (accountCount(stack.map(item => item.provider)) ?? 1) - 1 : 0;
    const identity = first?.provider.id === "agy" ? t("agy-profiles.default_badge") : first?.provider.id.slice(4);
    return (
      <Fragment key={row.key}>
      <Row
        stack={stack && { label: `${identity}${extra ? ` +${extra}` : ""}`, open: stackKey === row.key,
          toggle: () => setStackKey(stackKey === row.key ? undefined : row.key) }}
        row={row}
        asButton
        dense={columns}
        showPrice={showPrice}
        routeTag={routeTagOf(row)}
        second={two.text}
        keepSecond={searching || row.kind === "recent" || row.kind === "favorite" || Boolean(modelFirst && !columns) || Boolean(row.kind === "model" && row.model.providerDefault)}
        describes={two.describes || row.kind === "preset"}
        blocked={rowBlock(row.provider, state, row.current, row.model)}
        customizable={customizable}
        flyoutOpen={fly?.key === row.key}
        starred={removes || flash === row.key}
        starRemoves={removes}
        frozen={picking}
        onPick={() => void pick(row)}
        onStar={() => star(row)}
        onCustomize={(el, toggle) => openFlyout(row, el, toggle, false)}
        onCustomizeKey={(el) => openFlyout(row, el, false, true)}
        onForget={onForget && (() => onForget(row.provider.id, row.model.id))}
      />
      {stack && stackKey === row.key && <AgyAccountStrip accounts={stack.map(item => item.provider)} rows={stack}
        model={row.model.variants ? row.model.id : undefined}
        selected={state.current?.provider} profiles={profiles} onRetry={retryAccounts} frozen={picking || Boolean(state.busy)}
        onManage={manageAccounts} onSelect={account => {
          const choice = stack.find(item => item.provider === account);
          if (choice && !rowBlock(account, state, choice.current, choice.model)) void pick(choice, true);
        }} />}
      </Fragment>
    );
  };
  // why the launcher chosen in the left column can't take a pick, its check's status or its list's error: said once,
  // above its models (the left column says it only in a tooltip)
  const sideNote = (p: PanelProvider, hideUnavailable = false) => {
    const unavailable = p.unavailable && p.unavailableUntil
      ? [p.unavailable, t("ui-modelpanel.quota_exhausted"), t("ui-modelpanel.quota_reset_estimate", { reset: quotaReset(p.unavailableUntil) })].join(" · ")
      : p.unavailable;
    const why = hideUnavailable && !(p.unavailable && help) ? undefined : (unavailable || p.locked);
    const status = p.status && p.status !== why ? p.status : undefined;
    if (!why && !status && !p.error) return null;
    return (
      <div role="note" data-panel-side-note className="flex w-0 min-w-full items-start gap-1.5 px-2.5 pt-1.5 pb-2 text-submeta leading-[1.5] text-ink-3">
        <Icon name="info" size={12} className="mt-[2.5px] shrink-0" />
        <div className="min-w-0 break-words">
          {why && (
            <div>
              {why}{" "}
              {p.unavailable && help && (
                <button type="button" disabled={picking} onClick={() => help(p.id)} className="text-accent-ink hover:underline">
                  {t("ui-modelpanel.how_to_fix")}
                </button>
              )}
            </div>
          )}
          {status && <div>{status}</div>}
          {p.error && (
            <div role="alert">
              {p.error}{" "}
              {onReload && (
                <button type="button" disabled={picking} onClick={() => onReload(p.id)} className="text-accent-ink hover:underline">
                  {t("ui-modelpanel.retry")}
                </button>
              )}
            </div>
          )}
        </div>
      </div>
    );
  };

  const catalogActions = (s: PanelSection) => {
    const p = s.provider!;
    const loading = s.loading || p.loading;
    const refresh = onReload && p.models !== null && !p.error && !p.unavailable && !p.locked;
    const checkQuota = onCheckQuota && p.engine === "agy";
    if (!loading && !refresh && !checkQuota) return null;
    return (
      <div className="flex items-center justify-end gap-1 px-2">
        {loading && (
          <div role="status" className="mr-auto flex items-center gap-2 px-1 py-2 text-label text-ink-3">
            <Spinner size={12} />
            {t("ui-modelpanel.loading")}
          </div>
        )}
        {checkQuota && <QuotaRecheckButton key={`${machineId}\n${p.id}`} onCheck={async () => {
          await onCheckQuota!(p.id);
          if (isAgyAccount(p.id)) accountData.retry();
        }} />}
        {refresh && (
          <Button
            tone="quiet"
            size="sm"
            icon="retry"
            className="touch-hit"
            aria-label={t("ui-modelpanel.refresh_provider_models", { provider: p.name })}
            disabled={picking || loading}
            onClick={() => onReload(p.id)}
          >
            {t("ui-modelpanel.refresh_models")}
          </Button>
        )}
      </div>
    );
  };

  // a list's rows by family (lib/model-families.ts): a family's header and its fold, then its rows;
  // trailing unclassified/custom rows sit under a localized "Other" header so they never appear under the last family
  const renderFamilyBlocks = (blocks: PanelBlock[] | undefined, fallbackRows: PanelRow[]) => {
    if (!blocks) return fallbackRows.map(renderRow);
    const hasFamilies = blocks.some((b) => Boolean(b.family));
    return blocks.map((b) => {
      const heading = b.family?.label ?? (b.other && hasFamilies ? t("ui-modelpanel.other") : undefined);
      return heading ? (
        <div key={b.key} role="group" aria-label={heading} data-panel-family={b.family?.key ?? "other"}>
          <div className="flex min-w-0 items-center gap-2 px-3 pt-1.5 pb-0.5">
            <span aria-hidden className="min-w-0 truncate text-submeta leading-[1.4] text-ink-3">
              {heading}
            </span>
            {b.family && b.older > 0 && (
              <button
                type="button"
                aria-expanded={Boolean(b.open)}
                aria-label={
                  b.open
                    ? t("ui-modelpanel.hide_older_of", {
                        family: b.family.label,
                      })
                    : t("ui-modelpanel.older_of", {
                        family: b.family.label,
                        count: b.older,
                      })
                }
                data-panel-fold={b.key}
                disabled={picking}
                onClick={() => toggleFamily(b.key)}
                className="ml-auto flex shrink-0 items-center gap-0.5 rounded-control px-1.5 py-0.5 text-submeta leading-[1.4] whitespace-nowrap text-ink-3 transition-colors duration-150 outline-none enabled:hover:bg-hover-2 enabled:hover:text-ink focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed"
              >
                {b.open
                  ? t("ui-modelpanel.hide_older")
                  : t("ui-modelpanel.older", {
                      count: b.older,
                    })}
                <Icon name="chevron" size={11} className={cx("shrink-0 transition-transform duration-150", b.open && "rotate-180")} />
              </button>
            )}
          </div>
          {b.rows.map(renderRow)}
        </div>
      ) : (
        <div key={b.key}>{b.rows.map(renderRow)}</div>
      );
    });
  };
  const renderBlocks = (s: PanelSection) => renderFamilyBlocks(s.blocks, s.rows);
  const flyMode = (row: PanelRow): FlyoutMode => {
    if (row.kind === "favorite") return "favorite";
    return row.customized || (row.kind === "model" && row.current && currentExtraReset) ? "customized" : "recommended";
  };
  const loading = modelFirst ? modelFirst.loading : sections.some((s) => s.loading);
  const empty = modelFirst ? !modelFirst.rows.length && !modelFirst.loading && (searching || !modelFirst.quick.length) : searching ? !found.length && !matches.length && !loading : !sections.length;
  const notes = [
    state.busy && {
      icon: "info" as const,
      text: state.busy,
      tone: "text-ink-3",
    },
    state.hint && {
      icon: "info" as const,
      text: state.hint,
      tone: "text-ink-3",
    },
    state.note && {
      icon: "warning" as const,
      text: state.note,
      tone: "text-orange",
    },
  ].filter(Boolean) as {
    icon: "info" | "warning";
    text: string;
    tone: string;
  }[];

  const room = phone ? "calc(100vw - 16px)" : "calc(100vw - 48px)";
  const desktopWidth = dualView && view === "models" ? "520px" : routingMode === "axes" ? "800px" : "640px";
  const style: CSSProperties & Record<string, string | number | undefined> = {
    left: geo?.left ?? 0,
    top: geo?.top ?? 0,
    // desktop columns: 520px for 2-col model-first view, 640px for 3-col launcher-first view, 800px for 4-col advanced Engine × Channel routing; one column: as wide as it has been
    ...(columns ? { width: `min(${desktopWidth}, ${room})` } : { minWidth: width ? `max(300px, min(${width}px, ${room}))` : undefined, maxWidth: `min(460px, ${room})` }),
    visibility: geo ? undefined : "hidden",
    "--model-panel-from": geo?.from,
    "--model-panel-shift": geo?.shift === undefined ? undefined : `${geo.shift}px`,
    animation: geo ? "model-panel-morph var(--model-panel-morph) var(--model-panel-ease) backwards" : undefined,
  };

  return createPortal(
    <>
      {/* under a dialog's backdrop (z-40) while one asks about the pick, above the page otherwise */}
      <div
        ref={panel}
        role="dialog"
        aria-label={t("ui-modelpanel.list")}
        data-model-panel
        data-panel-view={dualView ? view : undefined}
        data-panel-routing={columns && !modelFirst ? routingMode : undefined}
        data-held={held || confirming || undefined}
        className={cx("fixed flex w-max min-w-[300px] flex-col overflow-hidden rounded-[12px] bg-surface text-ink shadow-overlay", held || confirming ? "z-30" : "z-50")}
        style={style}
      >
        <div
          className="flex min-h-0 flex-col"
          style={{
            animation: geo ? "model-panel-content var(--model-panel-fade) var(--model-panel-ease) var(--model-panel-fade-delay) backwards" : undefined,
          }}
        >
          {header && <div className="shrink-0">{header}</div>}
          {banner && <div className="shrink-0">{banner}</div>}
          {autoRoute && (
            <div data-panel-auto-route title={autoRoute} className="shrink-0 truncate border-b border-line px-3.5 py-1.5 text-submeta text-ink-3">
              {t("ui-modelpanel.axis_auto_route", { route: autoRoute })}
            </div>
          )}
          <div className="flex shrink-0 items-center gap-2 border-b border-line px-3.5 py-3 text-ink-3">
            <Icon name="search" size={14} className="shrink-0" />
            <input
              ref={search}
              type="text"
              value={query}
              onChange={(e) => {
                setFly(null);
                setQuery(e.target.value);
              }}
              onKeyDown={searchKey}
              placeholder={t("ui-modelpanel.search")}
              aria-label={t("ui-modelpanel.search")}
              aria-controls={listId}
              spellCheck={false}
              autoComplete="off"
              className="min-w-0 flex-1 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3"
            />
          </div>
          <div ref={body} className="flex min-h-0 min-w-0 shrink" style={{ height: geo?.body ?? BODY }}>
            {columns && !modelFirst && (
              routingMode === "axes" ? (
                <>
                  <AxisColumn axis="runtime" title={t("ui-modelpanel.axis_runtime")} options={axisRuntimes} selected={sideEntry?.runtime} frozen={picking} saved={quick.length > 0 || presetSections.length > 0} savedOn={side === SAVED_SIDE} onSaved={() => chooseSide(SAVED_SIDE)} onSelect={chooseRuntime} />
                  <AxisColumn axis="channel" title={t("ui-modelpanel.axis_channel")} options={axisChannels} selected={sideEntry?.channel} frozen={picking} onSelect={chooseChannel} />
                </>
              ) : (
                <LauncherColumn
                  providers={products}
                  accountCount={machineId || accounts.length > 1 ? accountCount(accounts) ?? null : undefined}
                  state={state}
                  quotas={quotas}
                  side={side}
                  saved={quick.length > 0 || presetSections.length > 0}
                  frozen={picking}
                  onSide={chooseSide}
                  canHide={machineId ? canHideLauncher : undefined}
                  onHide={machineId ? hideLauncher : undefined}
                  hiddenProviders={hiddenProviders}
                  onRestore={machineId ? hiddenStore.restore : undefined}
                  onRestoreAll={machineId ? hiddenStore.restoreAll : undefined}
                />
              )
            )}
            <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
              <div
                ref={list}
                id={listId}
                role="group"
                aria-label={t("ui-modelpanel.list")}
                aria-busy={picking || undefined}
                onKeyDown={listKey}
                onPointerMove={(e) => {
                  const row = (e.target as Element).closest?.<HTMLElement>("[data-panel-row]");
                  if (row && row === hot.current) return;
                  if (row && !row.getAttribute("aria-disabled")) glideTo(row);
                  else if (!row) glideTo(restingRow());
                }}
                onPointerLeave={() => glideTo(restingRow())}
                onFocus={(e) => {
                  const row = e.target as HTMLElement;
                  if (row.matches?.("[data-panel-row]:focus-visible") && !row.getAttribute("aria-disabled")) glideTo(row);
                }}
                className={cx("relative flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto overscroll-contain [scrollbar-gutter:stable]", columns ? "p-1.5" : "p-2 pb-3")}
              >
                <div ref={glide} aria-hidden className="pointer-events-none absolute top-0 left-0 z-0 rounded-control bg-hover-2 opacity-0 transition-[transform,height,opacity] duration-(--model-panel-glide) ease-out" />
                {follow && <FollowRow follow={follow} frozen={picking} onPick={() => void apply(follow.onFollow, null)} />}
                {notes.map((n) => (
                  <div key={n.icon + n.text} role="note" className={cx("flex w-0 min-w-full items-start gap-1.5 px-2.5 pt-1.5 pb-1 text-[11px] leading-[1.5]", n.tone)}>
                    <Icon name={n.icon} size={12} className="mt-[2.5px] shrink-0" />
                    <span className="min-w-0 break-words">{n.text}</span>
                  </div>
                ))}
                {modelFirst ? (
                  <>
                    {routeNote && <div className="mb-1.5 px-1">{routeNote}</div>}
                    {empty ? (
                      <div className="w-0 min-w-full px-3 py-6 text-center text-meta text-ink-3">{t("ui-modelpanel.no_match")}</div>
                    ) : searching ? (
                      <>
                        {modelFirst.rows.map(renderRow)}
                        {modelFirst.loading && <div role="status" className="flex items-center gap-2 px-3 py-2 text-label text-ink-3"><Spinner size={12} />{t("ui-modelpanel.loading")}</div>}
                      </>
                    ) : (
                      <>
                        {modelFirst.quick.length > 0 && (
                          <div role="group" aria-label={t("ui-modelpanel.quick_picks")} data-panel-quick className="relative mb-1 border-b border-line pb-1">
                            {modelFirst.quick.map(renderRow)}
                          </div>
                        )}
                        {/* the presets stay one tap away in the default view too (New Agent's Agent presets) */}
                        {presetSections.map((s) => (
                          <div key={s.key} role="group" aria-label={t("ui-modelpanel.presets")} data-panel-section="presets" className="relative mb-1 border-b border-line pb-1">
                            {s.rows.map(renderRow)}
                          </div>
                        ))}
                        {renderFamilyBlocks(modelFirst.blocks, modelFirst.rows)}
                        {modelFirst.loading && <div role="status" className="flex items-center gap-2 px-3 py-2 text-label text-ink-3"><Spinner size={12} />{t("ui-modelpanel.loading")}</div>}
                      </>
                    )}
                  </>
                ) : columns ? (
                  searching ? (
                    <>
                      {found.map(renderRow)}
                      {loading && <div role="status" className="flex items-center gap-2 px-3 py-2 text-label text-ink-3"><Spinner size={12} />{t("ui-modelpanel.loading")}</div>}
                      {!found.length && !loading && <div className="w-0 min-w-full px-3 py-6 text-center text-meta text-ink-3">{t("ui-modelpanel.no_match")}</div>}
                    </>
                  ) : side === SAVED_SIDE ? (
                    <>
                      {quick.length > 0 && (
                        <div role="group" aria-label={t("ui-modelpanel.quick_picks")} data-panel-quick className="relative">
                          {quick.map(renderRow)}
                        </div>
                      )}
                      {presetSections.map((s) => (
                        <div key={s.key} role="group" aria-label={t("ui-modelpanel.presets")} data-panel-section="presets">
                          {s.rows.map(renderRow)}
                        </div>
                      ))}
                    </>
                  ) : sideSection ? (
                    <div role="group" aria-label={sideSection.provider!.name} data-panel-section="provider">
                      {accountStrip(sideSection.provider!)}
                      {sideNote(sideSection.provider!, Boolean(routeNote))}
                      {routeNote && <div className="mb-1.5 px-1">{routeNote}</div>}
                      {catalogActions(sideSection)}
                      {renderBlocks(sideSection)}
                    </div>
                  ) : null
                ) : empty ? (
                  <div className="w-0 min-w-full px-3 py-6 text-center text-[13px] text-ink-3">{t("ui-modelpanel.no_match")}</div>
                ) : (
                  <>
                    {routeNote && <div className="mb-1.5 px-1">{routeNote}</div>}
                    {!searching && quick.length > 0 && (
                      <div role="group" aria-label={t("ui-modelpanel.quick_picks")} data-panel-quick className="relative mb-1 border-b border-line pb-1">
                        {quick.map(renderRow)}
                      </div>
                    )}
                    {!searching &&
                      presetSections.map((s) => (
                        <div key={s.key} role="group" aria-label={t("ui-modelpanel.presets")} data-panel-section="presets">
                          {s.rows.map(renderRow)}
                        </div>
                      ))}
                    {searching ? (
                      <>
                        {matches.map((p) => (
                          <LauncherRow
                            key={p.id}
                            provider={p}
                            product={isAgyAccount(p.id) && accounts.length > 1}
                            state={state}
                            quota={quotas?.[p.id]}
                            expanded={false}
                            frozen={picking}
                            onToggle={() => {
                              setQuery("");
                              setExpanded((now) => new Set([...now, p.id]));
                            }}
                            onReload={onReload}
                            onHelp={help}
                          />
                        ))}
                        {found.map(renderRow)}
                        {loading && <div role="status" className="flex items-center gap-2 px-3 py-2 text-label text-ink-3"><Spinner size={12} />{t("ui-modelpanel.loading")}</div>}
                      </>
                    ) : (
                      <>
                        {visibleSections.map((s) => (
                          <div key={s.key} role="group" aria-label={s.provider!.name} data-panel-section="provider">
                            <LauncherRow
                              provider={s.provider!}
                              product={isAgyAccount(s.provider!.id) && accounts.length > 1}
                              state={state}
                              quota={quotas?.[s.provider!.id]}
                              expanded={expanded.has(s.provider!.id)}
                              frozen={picking}
                              onToggle={() => toggleLauncher(s.provider!.id)}
                              onReload={onReload}
                              onHelp={help}
                              onHide={canHideLauncher(s.provider!) ? () => hideLauncher(s.provider!.id) : undefined}
                            />
                            {expanded.has(s.provider!.id) && (
                              <div className="ml-2 border-l border-line pl-1">
                                {accountStrip(s.provider!)}
                                {catalogActions(s)}
                                {renderBlocks(s)}
                              </div>
                            )}
                          </div>
                        ))}
                        {hiddenProviders.length > 0 && machineId && (
                          <div className="mt-1 border-t border-line pt-1">
                            <HiddenLaunchersButton providers={hiddenProviders} frozen={picking} onRestore={hiddenStore.restore} onRestoreAll={hiddenStore.restoreAll} />
                          </div>
                        )}
                      </>
                    )}
                  </>
                )}
              </div>
            </div>
            {columns && <LevelColumn row={effortRow} showPrice={showPrice} waiting={waitingLevel(effortRow, state)} disabled={levelOff(effortRow)} onLevel={(effort) => effortRow && void chooseLevel(effortRow, effort)} />}
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-t border-line px-3.5 py-[9px]">
            {columns && levelRow?.model.speeds && levelRow.kind !== "preset" && (
              <SpeedSwitch options={levelRow.model.speeds} speed={levelRow.setup.speed} disabled={picking || Boolean(applying) || !rowCustomizable(levelRow, state, live)} onSpeed={(speed) => void edit(levelRow, { speed })} />
            )}
            {columns && levelRow?.kind === "model" && levelRow.current && currentExtra && <div data-panel-extra className="min-w-0">{currentExtra}</div>}
            <div className={cx("flex shrink-0 items-center gap-3", (columns || dualView) && "ml-auto")}>
              {columns && !modelFirst && (routingMode === "axes" || axes.channels.length > 1) && (
                <button
                  type="button"
                  data-panel-routing-toggle
                  disabled={picking}
                  onClick={toggleRoutingMode}
                  className="flex shrink-0 items-center gap-1 text-meta whitespace-nowrap text-ink-2 transition-colors duration-150 hover:text-ink disabled:opacity-50"
                >
                  {routingMode === "axes" && <Icon name="chevronLeft" size={13} className="shrink-0" />}
                  <span>{t(routingMode === "axes" ? "ui-modelpanel.choose_route" : "ui-modelpanel.advanced_routing")}</span>
                  {routingMode === "launchers" && <Icon name="chevronRight" size={13} className="shrink-0" />}
                </button>
              )}
              {dualView && (
                <button
                  type="button"
                  data-panel-view-toggle
                  disabled={picking}
                  onClick={toggleView}
                  className="flex shrink-0 items-center gap-1 text-meta whitespace-nowrap text-ink-2 transition-colors duration-150 hover:text-ink disabled:opacity-50"
                >
                  {view === "routes" && <Icon name="chevronLeft" size={13} className="shrink-0" />}
                  <span>{t(view === "models" ? "ui-modelpanel.choose_route" : "ui-modelpanel.back_to_models")}</span>
                  {view === "models" && <Icon name="chevronRight" size={13} className="shrink-0" />}
                </button>
              )}
              <button
                type="button"
                onClick={() => leave(() => {
                  if (onConfigure) onConfigure();
                  else navigate(settingsHref("models", null, phone, null, "providers"));
                })}
                className="flex shrink-0 items-center gap-1.5 text-[13px] whitespace-nowrap text-ink-2 transition-colors duration-150 hover:text-ink"
              >
                <Icon name="plus" size={14} className="shrink-0" />
                <span>{t("ui-modelpanel.configure")}</span>
              </button>
            </div>
          </div>
        </div>
      </div>
      {fly && flyRow && panel.current && (
        <Flyout
          rowEl={fly.el}
          panelEl={panel.current}
          row={flyRow}
          setup={applying?.key === flyRow.key && applying.patch.effort !== undefined ? { ...flyRow.setup, effort: applying.patch.effort } : flyRow.setup}
          mode={flyMode(flyRow)}
          starred={flyRow.kind === "favorite" || flash === flyRow.key}
          disabled={picking || Boolean(applying)}
          focusOnOpen={fly.keyboard}
          reposition={sections}
          extra={!columns && flyRow.kind === "model" && flyRow.current ? currentExtra : undefined}
          setupElsewhere={columns}
          showPrice={showPrice}
          engines={engines ? engineChoices(shownProviders, flyRow, state) : undefined}
          onEngine={(choice) => {
            const setup = engineSetup(choice, flyRow.setup);
            void apply(() => onPick(setup), setup);
          }}
          onEffort={(effort) => void edit(flyRow, { effort })}
          onSpeed={(speed) => void edit(flyRow, { speed })}
          onReset={() => void reset(flyRow)}
          onStar={() => star(flyRow)}
          onClose={closeFly}
        />
      )}
    </>,
    document.body,
  );
}

/** The follow row (Cindy's "follow session" row): on top of the list in no group, its label and, under it, what the
 *  default runs; checked while it is followed. A row like the model rows for the keys (↑↓, Enter). */
function FollowRow({ follow, frozen, onPick }: { follow: NonNullable<ModelPanelProps["follow"]>; frozen: boolean; onPick: () => void }) {
  return (
    <>
      <div
        role="button"
        aria-pressed={follow.active}
        aria-disabled={frozen || undefined}
        tabIndex={0}
        data-panel-row="follow"
        data-follow-row
        // followed: the list opens at the top, where this row is (the panel scrolls to the first row marked current)
        data-current={follow.active || undefined}
        onClick={() => !frozen && onPick()}
        onKeyDown={(e) => {
          if (e.target !== e.currentTarget || e.nativeEvent.isComposing || (e.key !== "Enter" && e.key !== " ")) return;
          e.preventDefault();
          if (!frozen) onPick();
        }}
        className={cx(
          "group/row relative z-[1] flex w-full items-center gap-2 rounded-control px-3 py-2 text-[14px] leading-[1.43] text-ink outline-none select-none",
          "focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
          follow.active && "bg-hover-2 data-[glide]:bg-transparent",
          frozen ? "cursor-not-allowed" : "cursor-pointer",
        )}
      >
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="truncate leading-5 font-medium">{follow.label}</span>
          {(follow.detail || follow.warning) && (
            <span title={[follow.detail, follow.warning].filter(Boolean).join(" · ")} className="flex min-w-0 items-center gap-1 pt-px text-[12px] leading-[1.4] text-ink-2">
              {follow.warning && <Icon name="warning" size={11} className="shrink-0 text-orange" />}
              <span className="truncate">{follow.detail || follow.warning}</span>
            </span>
          )}
        </span>
        {follow.active && <Icon name="check" size={14} stroke={2.5} className="shrink-0 text-ink" />}
      </div>
      <div aria-hidden className="mx-1 my-1 h-px bg-line" />
    </>
  );
}
