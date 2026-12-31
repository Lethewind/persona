// Click-triggered AI semantic search controls and result card for the Command Palette (⌘K).
// Never auto-triggers while typing: only explicit user clicks invoke POST /api/v1/assistant/ai-search.
// Prioritizes fast, low-cost models by default and lets users jump straight to a chat or Split Stage.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import {
  AI_SEARCH_AUTO_MODEL_ID,
  AI_SEARCH_LOCAL_MODEL_ID,
  collectAiSearchCandidates,
  fetchAiSearchModels,
  readPreferredAiSearchModel,
  resolveSelectedAiSearchModel,
  runAiSessionSearch,
  savePreferredAiSearchModel,
  type AiSearchMatch,
  type AiSearchModelOption,
  type AiSearchResponse,
} from "../../lib/ai-search";
import { errorText } from "../../lib/api";
import { activityOf, ago, sessionTitle } from "../../lib/format";
import { machineWithHub } from "../../lib/mesh";
import type { Route } from "../../lib/router";
import { recordSmartSessionFocus } from "../../lib/smart-agent-sort";
import type { Machine, Session } from "../../lib/types";
import { cx, Menu, Spinner, useMenu, type MenuItem } from "../../ui/atoms";
import { PALETTE_TYPE } from "./palette-type";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { conversationTitle } from "../assistant/conversations";
import { spaceLabel } from "../../lib/space-name";

export interface UsePaletteAiSearchOptions {
  open: boolean;
  enabled: boolean;
  scope?: string;
  query: string;
  sessions: readonly Session[];
  assistantConversations: readonly Session[];
  machines: readonly Machine[];
  preferTab: boolean;
}

export interface PaletteAiSearchState {
  models: AiSearchModelOption[];
  catalogState: "loading" | "ready" | "unsupported";
  selectedModelId: string;
  selectedModel: AiSearchModelOption | null;
  selectModel: (modelId: string) => void;
  status: "idle" | "loading" | "done" | "error";
  result: AiSearchResponse | null;
  error: string;
  triggerSearch: (bypassCache?: boolean) => void;
}

export function usePaletteAiSearch({
  open,
  enabled,
  scope = "",
  query,
  sessions,
  assistantConversations,
  machines,
  preferTab,
}: UsePaletteAiSearchOptions): PaletteAiSearchState {
  const [models, setModels] = useState<AiSearchModelOption[]>([]);
  const [catalogState, setCatalogState] = useState<"loading" | "ready" | "unsupported">("loading");
  const [selectedModelId, setSelectedModelId] = useState<string>(() => readPreferredAiSearchModel());
  const [status, setStatus] = useState<"idle" | "loading" | "done" | "error">("idle");
  const [result, setResult] = useState<AiSearchResponse | null>(null);
  const [error, setError] = useState("");

  const searchAbortRef = useRef<AbortController | null>(null);
  const lastQueryRef = useRef(query);
  const lastScopeRef = useRef(scope);
  const latestDataRef = useRef({ sessions, assistantConversations, machines, preferTab });
  latestDataRef.current = { sessions, assistantConversations, machines, preferTab };

  // Load eligible hub models when the palette opens or manager scope changes.
  useEffect(() => {
    if (!open || !enabled) return;
    const ac = new AbortController();
    setCatalogState("loading");
    void fetchAiSearchModels(ac.signal)
      .then((res) => {
        if (ac.signal.aborted) return;
        setModels(res.models);
        setCatalogState("ready");
        setSelectedModelId((cur) => {
          const resolved = resolveSelectedAiSearchModel(
            res.models,
            cur || readPreferredAiSearchModel(res.blocked_families),
            res.default_model_id,
            res.blocked_families,
          );
          return resolved;
        });
      })
      .catch(() => {
        if (ac.signal.aborted) return;
        setModels([]);
        setCatalogState("unsupported");
      });
    return () => ac.abort();
  }, [enabled, open, scope]);

  // Any query edit, scope switch, or palette close cancels in-flight AI searches and clears stale results immediately.
  useEffect(() => {
    if (!open || lastQueryRef.current !== query || lastScopeRef.current !== scope) {
      lastQueryRef.current = query;
      lastScopeRef.current = scope;
      searchAbortRef.current?.abort();
      searchAbortRef.current = null;
      setStatus("idle");
      setResult(null);
      setError("");
    }
  }, [open, query, scope]);

  useEffect(() => {
    return () => {
      searchAbortRef.current?.abort();
      searchAbortRef.current = null;
    };
  }, []);

  const executeSearch = useCallback(
    (modelIdOverride?: string, bypassCache = false) => {
      const trimmed = query.trim();
      if (!trimmed || (catalogState === "loading" && !modelIdOverride)) return;
      searchAbortRef.current?.abort();
      const ac = new AbortController();
      searchAbortRef.current = ac;

      const modelToUse = modelIdOverride ?? selectedModelId;
      const isAuto = modelToUse === AI_SEARCH_AUTO_MODEL_ID && models.length >= 2;
      const latest = latestDataRef.current;
      const candidates = collectAiSearchCandidates(
        latest.sessions,
        latest.assistantConversations,
        latest.machines,
        latest.preferTab,
        trimmed,
      );

      setStatus("loading");
      setError("");
      const startedAt = typeof performance !== "undefined" ? performance.now() : 0;
      try { performance.mark("persona.palette.ai_search.start"); } catch {}

      void runAiSessionSearch(
        {
          query: trimmed,
          modelId: isAuto ? undefined : modelToUse || AI_SEARCH_LOCAL_MODEL_ID,
          limit: 10,
          bypassCache,
          // Only allow cross-provider failover when the user explicitly selects Auto; pinned models respect strict single-provider consent.
          allowFallback: isAuto,
          candidates,
        },
        ac.signal,
      )
        .then((res) => {
          if (ac.signal.aborted) return;
          try {
            performance.mark("persona.palette.ai_search.ready");
            try {
              performance.measure("persona.palette.ai_search", { start: startedAt, end: performance.now() });
            } catch {
              performance.measure("persona.palette.ai_search", "persona.palette.ai_search.start", "persona.palette.ai_search.ready");
            }
          } catch {}
          setResult(res);
          setStatus("done");
        })
        .catch((err: unknown) => {
          if (ac.signal.aborted) return;
          setError(errorText(err));
          setStatus("error");
        });
    },
    [catalogState, models.length, query, selectedModelId],
  );

  const selectModel = useCallback(
    (modelId: string) => {
      setSelectedModelId(modelId);
      savePreferredAiSearchModel(modelId);
      // If the user already explicitly triggered AI search (including an in-flight request), re-run with the newly chosen model.
      if (status === "done" || status === "error" || status === "loading") {
        executeSearch(modelId, true);
      }
    },
    [executeSearch, status],
  );

  const triggerSearch = useCallback(
    (bypassCache = false) => {
      executeSearch(undefined, bypassCache);
    },
    [executeSearch],
  );

  const selectedModel = useMemo(() => {
    if (selectedModelId === AI_SEARCH_LOCAL_MODEL_ID || selectedModelId === AI_SEARCH_AUTO_MODEL_ID) return null;
    return models.find((m) => m.id === selectedModelId) ?? models[0] ?? null;
  }, [models, selectedModelId]);

  return useMemo(
    () => ({
      models,
      catalogState,
      selectedModelId,
      selectedModel,
      selectModel,
      status,
      result,
      error,
      triggerSearch,
    }),
    [catalogState, error, models, result, selectModel, selectedModel, selectedModelId, status, triggerSearch],
  );
}

/** Renderless state driver mounted as a sibling so loading this lazy chunk never remounts Palette's search input. */
export function AiSearchDriver({
  onChange,
  ...opts
}: UsePaletteAiSearchOptions & { onChange: (state: PaletteAiSearchState | null) => void }) {
  const state = usePaletteAiSearch(opts);
  useEffect(() => {
    onChange(state);
  }, [onChange, state]);
  useEffect(() => () => onChange(null), [onChange]);
  return null;
}

export function AiSearchHeaderControls({
  ai,
  hasQuery,
}: {
  ai: PaletteAiSearchState;
  hasQuery: boolean;
}) {
  const menu = useMenu();

  if (!hasQuery || ai.catalogState === "unsupported") return null;

  const isCatalogLoading = ai.catalogState === "loading";
  const isAutoSelected = !isCatalogLoading && ai.selectedModelId === AI_SEARCH_AUTO_MODEL_ID && ai.models.length >= 2;
  const isLocalSelected = !isCatalogLoading && !isAutoSelected && (ai.selectedModelId === AI_SEARCH_LOCAL_MODEL_ID || !ai.selectedModel);
  const modelBadge = isCatalogLoading
    ? t("palette-ai-search.model_loading")
    : isAutoSelected
      ? t("palette-ai-search.model_auto")
      : isLocalSelected
        ? t("palette-ai-search.model_local")
        : ai.selectedModel!.label;
  const modelItems: MenuItem[] = [
    { key: "ai-model-heading", label: t("palette-ai-search.model_menu_title"), heading: true, onSelect: () => {} },
    ...(ai.models.length >= 2
      ? [
          {
            key: "ai-model-auto",
            label: t("palette-ai-search.model_auto_option"),
            hint: t("palette-ai-search.model_auto_hint"),
            radio: true,
            checked: isAutoSelected,
            onSelect: () => ai.selectModel(AI_SEARCH_AUTO_MODEL_ID),
          },
        ]
      : []),
    ...ai.models.map((m): MenuItem => ({
      key: `ai-model-${m.id}`,
      label: m.label,
      hint: m.default
        ? t("palette-ai-search.model_recommended")
        : m.provider && m.provider !== "env" && m.provider !== "hub"
          ? m.provider
          : undefined,
      radio: true,
      checked: !isAutoSelected && !isLocalSelected && m.id === ai.selectedModel?.id,
      onSelect: () => ai.selectModel(m.id),
    })),
    {
      key: "ai-model-local-hybrid",
      label: t("palette-ai-search.model_local_option"),
      hint: t("palette-ai-search.model_local_hint"),
      radio: true,
      checked: isLocalSelected,
      divider: ai.models.length > 0,
      onSelect: () => ai.selectModel(AI_SEARCH_LOCAL_MODEL_ID),
    },
  ];

  return (
    <div className="flex shrink-0 items-center gap-1" onMouseDown={(e) => e.stopPropagation()}>
      <button
        type="button"
        data-ai-search-model-btn
        disabled={ai.status === "loading" || isCatalogLoading}
        aria-label={t("palette-ai-search.model_label")}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        title={`${t("palette-ai-search.model_label")}: ${modelBadge}`}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          menu.open(e);
        }}
        className="flex h-7 max-w-28 items-center gap-1 rounded-full border border-line bg-inset px-2 text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink disabled:opacity-60"
      >
        <span className="truncate">{modelBadge}</span>
        <Icon name="chevron" size={11} className="shrink-0 text-ink-3" />
      </button>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={276} items={modelItems} />}

      <button
        type="button"
        data-ai-search-trigger
        disabled={ai.status === "loading" || isCatalogLoading}
        aria-label={t("palette-ai-search.trigger_title")}
        title={t("palette-ai-search.trigger_title")}
        onClick={(e) => {
          e.preventDefault();
          e.stopPropagation();
          menu.close();
          ai.triggerSearch(false);
        }}
        className={cx(
          "flex h-7 shrink-0 items-center gap-1 rounded-full border border-line px-2.5 text-label font-medium transition-colors",
          ai.status === "loading"
            ? "bg-inset text-ink-3"
            : "bg-ai-tint text-accent-ink hover:bg-hover-2",
        )}
      >
        {ai.status === "loading" ? <Spinner /> : <Icon name="sparkles" size={12} />}
        <span>{t("palette-ai-search.trigger")}</span>
      </button>
    </div>
  );
}

function localizeFallbackReason(code: string | undefined): string {
  switch (code) {
    case "model_unavailable":
      return t("palette-ai-search.fallback_model_unavailable");
    case "no_external_model_configured":
    case "no_non_claude_model_configured":
      return t("palette-ai-search.fallback_no_model");
    case "switched_to_backup_model":
      return t("palette-ai-search.fallback_backup_model");
    default:
      return "";
  }
}

function localizeMatchReason(m: AiSearchMatch): string {
  if (m.reason?.trim()) return m.reason.trim();
  if (!m.match_fields || m.match_fields.length === 0) return "";
  const names = m.match_fields
    .map((f) => {
      switch (f) {
        case "title":
          return t("palette-ai-search.match_field_title");
        case "space":
          return t("palette-ai-search.match_field_space");
        case "content":
          return t("palette-ai-search.match_field_content");
        case "workspace":
          return t("palette-ai-search.match_field_workspace");
        default:
          return "";
      }
    })
    .filter(Boolean);
  if (names.length === 0) return "";
  return t("palette-ai-search.matched_fields", { fields: names.join(" / ") });
}

export function AiSearchResultsPanel({
  ai,
  sessions,
  assistantConversations,
  machines,
  preferTab,
  onOpenRoute,
  onOpenInSplit,
  resolveConversationRoute,
}: {
  ai: PaletteAiSearchState;
  sessions: readonly Session[];
  assistantConversations: readonly Session[];
  machines: readonly Machine[];
  preferTab: boolean;
  onOpenRoute: (route: Route) => void;
  onOpenInSplit: (mid: string, sid: string) => void;
  resolveConversationRoute: (session: Session) => Route;
}) {
  const sessionMap = useMemo(() => {
    const map = new Map<string, { session: Session; assistant: boolean }>();
    for (const s of sessions) {
      map.set(`s:${s.machine_id}/${s.session_id}`, { session: s, assistant: false });
    }
    for (const c of assistantConversations) {
      map.set(`j:${c.session_id}`, { session: c, assistant: true });
    }
    return map;
  }, [assistantConversations, sessions]);

  if (ai.status === "idle") return null;

  const tookLabel = ai.result
    ? `${(Math.max(1, ai.result.took_ms) / 1000).toFixed(ai.result.took_ms >= 1000 ? 1 : 2)}s`
    : "";

  const fallbackNote = ai.result ? localizeFallbackReason(ai.result.fallback_reason) : "";

  return (
    <div
      data-ai-search-panel
      role="status"
      aria-live="polite"
      className="mx-1 mb-2 overflow-hidden rounded-card border border-line bg-surface shadow-hairline"
    >
      <div className="flex items-center justify-between gap-2 border-b border-line bg-inset px-2.5 py-1.5">
        <div className={cx("flex min-w-0 items-center gap-1.5", PALETTE_TYPE.detail)}>
          <Icon name="sparkles" size={13} className="shrink-0 text-accent-ink" />
          <span className="font-medium text-ink">{t("palette-ai-search.heading")}</span>
          {ai.status === "loading" && (
            <span className="text-ink-3">{t("palette-ai-search.searching")}</span>
          )}
          {ai.status === "done" && ai.result && (
            <>
              {tookLabel && <span className="text-ink-3 tabular-nums">{tookLabel}</span>}
              {ai.result.engine === "local-hybrid" ? (
                <span className="rounded-full border border-line bg-surface px-1.5 py-0.5 text-label text-ink-3">
                  {ai.result.fallback_reason
                    ? t("palette-ai-search.fallback_local")
                    : t("palette-ai-search.model_local")}
                </span>
              ) : ai.result.model_label ? (
                <span className="max-w-36 truncate rounded-full border border-line bg-surface px-1.5 py-0.5 text-label text-ink-3">
                  {ai.result.model_label}
                </span>
              ) : null}
              {ai.result.cached && (
                <span className="rounded-full border border-line bg-surface px-1.5 py-0.5 text-label text-ink-3">
                  {t("palette-ai-search.cached_badge")}
                </span>
              )}
            </>
          )}
        </div>

        <button
          type="button"
          data-ai-search-rerun
          disabled={ai.status === "loading"}
          onClick={() => ai.triggerSearch(true)}
          className="shrink-0 text-label font-medium text-accent-ink transition-opacity hover:opacity-80 disabled:opacity-40"
        >
          {t("palette-ai-search.rerun")}
        </button>
      </div>

      {ai.status === "done" && fallbackNote && (
        <div className="border-b border-line bg-inset px-2.5 py-1 text-label text-ink-3">
          {fallbackNote}
        </div>
      )}

      {ai.status === "loading" && (
        <div className={cx("flex items-center gap-2 px-3 py-3 text-ink-3", PALETTE_TYPE.detail)}>
          <Spinner />
          <span>{t("palette-ai-search.searching")}</span>
        </div>
      )}

      {ai.status === "error" && (
        <div role="alert" className={cx("px-3 py-2.5 text-red", PALETTE_TYPE.detail)}>
          {t("palette-ai-search.failed", { error: ai.error })}
        </div>
      )}

      {ai.status === "done" && ai.result && ai.result.matches.length === 0 && (
        <div className={cx("px-3 py-3 text-ink-3", PALETTE_TYPE.detail)}>{t("palette-ai-search.no_matches")}</div>
      )}

      {ai.status === "done" && ai.result && ai.result.matches.length > 0 && (
        <div className="divide-y divide-line">
          {ai.result.matches.map((m: AiSearchMatch) => {
            const resolved = sessionMap.get(m.id);
            const s = resolved?.session;
            const isAssistant = Boolean(resolved?.assistant ?? m.assistant);
            const title = s
              ? isAssistant
                ? conversationTitle(s)
                : sessionTitle(s, preferTab)
              : m.title || m.session_id || m.id;
            const place = s
              ? isAssistant
                ? "Persona"
                : [machineWithHub(s.machine_id, machines as Machine[]), spaceLabel(s)].filter(Boolean).join(" › ")
              : isAssistant
                ? "Persona"
                : m.space || (m.machine_id ? machineWithHub(m.machine_id, machines as Machine[]) : "");
            const st = s ? activityOf(s) : "idle";
            const updatedAt = s?.updated_at || m.updated_at || "";
            const route: Route | null = s
              ? isAssistant
                ? resolveConversationRoute(s)
                : { name: "session", mid: s.machine_id, sid: s.session_id }
              : isAssistant && m.session_id
                ? resolveConversationRoute({
                    machine_id: m.machine_id ?? "",
                    session_id: m.session_id,
                    title: m.title ?? "",
                    cwd: "",
                    status: "idle",
                    assistant: true,
                  } as Session)
                : m.machine_id && m.session_id
                  ? { name: "session", mid: m.machine_id, sid: m.session_id }
                  : null;
            const displayReason = localizeMatchReason(m);
            const canSplit = Boolean(!isAssistant && (s ? s.machine_id && s.session_id : m.machine_id && m.session_id));

            return (
              <div
                key={m.id}
                data-ai-search-hit={m.id}
                className="group flex items-center gap-2 px-2.5 py-2 transition-colors hover:bg-hover"
              >
                <button
                  type="button"
                  onClick={() => {
                    if (!route) return;
                    const mid = s?.machine_id ?? m.machine_id;
                    const sid = s?.session_id ?? m.session_id;
                    if (!isAssistant && mid && sid) recordSmartSessionFocus(mid, sid);
                    onOpenRoute(route);
                  }}
                  className="flex min-w-0 flex-1 items-start gap-2 text-left"
                >
                  <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center">
                    {isAssistant ? (
                      <Icon name="spark" size={13} className="text-ink-3" />
                    ) : (
                      <StatusMark state={st} size="sm" />
                    )}
                  </span>
                  <span className="min-w-0 flex-1">
                    {/* 13 px as every other palette row (it was 14 px, a size above the rows around it) */}
                    <span data-ai-search-title className={cx("block truncate font-medium text-ink", PALETTE_TYPE.row)}>{title}</span>
                    <span className={cx("block truncate text-ink-3", PALETTE_TYPE.detail)}>
                      {place && <span>{place}</span>}
                      {place && displayReason && <span> · </span>}
                      {displayReason && <span className="text-accent-ink">{displayReason}</span>}
                    </span>
                  </span>
                </button>

                <span className="shrink-0 rounded-full bg-ai-tint px-1.5 py-0.5 text-label font-medium text-accent-ink tabular-nums">
                  {m.confidence}%
                </span>
                {updatedAt && (
                  <span className="shrink-0 text-label text-ink-3 tabular-nums">{ago(updatedAt)}</span>
                )}
                {canSplit && (
                  <button
                    type="button"
                    data-ai-search-open-split={m.id}
                    title={t("palette-ai-search.open_in_split")}
                    aria-label={t("palette-ai-search.open_in_split")}
                    onClick={() => {
                      const mid = s?.machine_id ?? m.machine_id ?? "";
                      const sid = s?.session_id ?? m.session_id ?? "";
                      if (mid && sid) onOpenInSplit(mid, sid);
                    }}
                    className="flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
                  >
                    <Icon name="grid" size={12} />
                  </button>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
