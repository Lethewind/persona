// Lightweight control, page, extension, and hidden-item search for the Interface Layout Workbench (#28869 Phase 12-1).
// Consumes only lightweight catalog / resolved layout / sidebar metadata — NEVER imports preview scenes.
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { t } from "../../../i18n";
import { DEFAULT_ROW_DISPLAY } from "../../../lib/sidebar-display";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { Icon, type IconName } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import type { WorkbenchPlatform, WorkbenchScene } from "../interface-layout-catalog";
import { navPagePlacementId } from "./preview/previewShared";
import type { WorkbenchController } from "./useWorkbenchController";
import type { PreviewHost } from "./useWorkbenchNavigation";
import { SIDEBAR_ROW_META_DESCRIPTORS } from "./useWorkbenchSidebar";
import { formatClients } from "./workbenchFormatters";

type SearchStatus = "visible" | "more" | "hidden" | "local_hidden" | "protected";
type SearchKind = "control" | "page" | "extension" | "prompt" | "region";

interface SearchEntry {
  key: string;
  kind: SearchKind;
  regionId: string;
  itemId?: string;
  title: string;
  subtitle: string;
  scene: WorkbenchScene;
  icon: IconName;
  status: SearchStatus;
  supportedHosts: readonly WorkbenchPlatform[];
  supportedOnPreviewHost: boolean;
  searchText: string;
  aliasText: string;
}

const KNOWN_HOSTS: readonly WorkbenchPlatform[] = ["web", "ios", "android", "harmony", "macos"];

/** Trilingual everyday search-matching keywords (search input matching data, not rendered UI text). */
const ENTRY_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.context-meter": "上下文 token tokens 百分比 进度条 环形 余量 容量 窗口 context percentage percent ring bar meter capacity コンテキスト トークン パーセント リング", // i18n-ignore
  "core/composer.status-workspace": "分支 git 工作区 仓库 目录 branch repo repository workspace ブランチ リポジトリ ワークスペース", // i18n-ignore
  "core/composer.status-quota": "额度 配额 用量 费用 余额 quota usage limit cost billing 使用量 残高 クォータ", // i18n-ignore
  "core/composer.status-source": "来源 引擎 运行时 模型来源 source runtime provider engine ソース プロバイダ", // i18n-ignore
  "core/composer.open-attachments": "附件 加号 文件 图片 命令 attach attachment plus upload file 添付 プラス ファイル", // i18n-ignore
  "core/composer.add-files": "附件 上传 图片 文件 attach upload image photo file 添付 画像 アップロード", // i18n-ignore
  "core/composer.permission-mode": "权限 审批 安全 自动批准 permission approval safety mode 権限 承認", // i18n-ignore
  "core/composer.model": "模型 切换模型 llm model ai claude codex gemini モデル", // i18n-ignore
  "core/composer.plan-mode": "计划 规划 方案 plan planning プラン", // i18n-ignore
  "module/voice/dictation": "语音 听写 麦克风 说话 voice dictation mic microphone speech 音声 マイク", // i18n-ignore
  "core/conversation.tasks": "任务 待办 task tasks todo todos タスク", // i18n-ignore
  "core/conversation.share": "分享 链接 导出 share link 共有", // i18n-ignore
  "core/conversation.compact": "压缩 上下文 总结 compact summarize context 要約 圧縮", // i18n-ignore
  "core/conversation.clear": "清空 上下文 重来 clear reset context クリア", // i18n-ignore
  "core/navigation.sidebar-quota": "额度 配额 用量 费用 quota usage cost 使用量", // i18n-ignore
  "core/navigation.conversation-row-machine": "机器 电脑 设备 主机 machine computer host device マシン", // i18n-ignore
  "core/navigation.conversation-row-origin": "来源 标记 分支来源 origin source badge ソース", // i18n-ignore
  "core/navigation.conversation-row-timestamp": "时间 时间戳 日期 time timestamp date 時刻", // i18n-ignore
  "core/navigation.conversation-row-secondary-hints": "提示 次级提示 副标题 摘要 hint subtitle secondary ヒント", // i18n-ignore
  "core/navigation.conversation-row-direction-badge": "方向 标识 徽标 靶心 direction badge target indicator ディレクション バッジ", // i18n-ignore
  "core/navigation.phone-messages": "手机 底部 标签栏 消息 tab mobile phone messages タブ", // i18n-ignore
  "core/navigation.phone-external-chats": "手机 底部 标签栏 外部会话 群聊 tab mobile phone external タブ", // i18n-ignore
  "core/message.usage": "用量 token tokens 费用 额度 usage cost 使用量 トークン", // i18n-ignore
};

const REGION_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.actions": "输入框 状态栏 底栏 composer status bar input 入力欄 ステータスバー", // i18n-ignore
  "core/composer.status-bar": "状态栏 底栏 分支 额度 status bar branch quota", // i18n-ignore
  "core/conversation.header": "顶栏 标题栏 header topbar ヘッダー", // i18n-ignore
  "core/navigation.sidebar-pages": "侧栏 侧边栏 功能页 导航 扩展 sidebar pages extension サイドバー", // i18n-ignore
  "core/navigation.mobile-tab-bar": "手机 底部 标签栏 mobile phone tab bar タブバー", // i18n-ignore
  "core/message.footer": "消息 底栏 回复 message footer メッセージ", // i18n-ignore
};

const HIDDEN_KEYWORDS = "隐藏 已隐藏 仅本机隐藏 hidden omitted masked 非表示 隠す"; // i18n-ignore
const NAV_PAGE_KEYWORDS = "侧栏 页面 导航 sidebar page nav サイドバー"; // i18n-ignore
const EXTENSION_PAGE_KEYWORDS = "扩展 extension 拡張"; // i18n-ignore
const SAVED_PROMPT_KEYWORDS = "提示词 快捷指令 prompt slash saved プロンプト"; // i18n-ignore

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
}

function collectServerHostsByEntry(snapshot: PublicPlacements | undefined): Map<string, readonly WorkbenchPlatform[]> {
  const byKey = new Map<string, Set<WorkbenchPlatform>>();
  if (!snapshot) return new Map();

  const record = (regionId: string, entryId: string, hosts: readonly string[] | undefined) => {
    if (!hosts?.length) return;
    const mapKey = `${regionId}::${entryId}`;
    let set = byKey.get(mapKey);
    if (!set) {
      set = new Set();
      byKey.set(mapKey, set);
    }
    for (const host of hosts) {
      if ((KNOWN_HOSTS as readonly string[]).includes(host)) {
        set.add(host as WorkbenchPlatform);
      }
    }
  };

  for (const bucket of snapshot.recommendation.baseline) {
    for (const entry of bucket.entries ?? []) {
      record(bucket.region_id, entry.id, entry.binding?.hosts);
    }
  }
  for (const bucket of snapshot.layout.baseline) {
    for (const entry of bucket.entries ?? []) {
      record(bucket.region_id, entry.id, entry.binding?.hosts);
    }
  }

  const out = new Map<string, readonly WorkbenchPlatform[]>();
  for (const [k, set] of byKey) {
    out.set(k, KNOWN_HOSTS.filter((h) => set.has(h)));
  }
  return out;
}

function scoreEntry(entry: SearchEntry, tokens: readonly string[]): number {
  let score = 0;
  const titleLower = entry.title.toLowerCase();
  const aliasLower = entry.aliasText;
  const allLower = entry.searchText;

  for (const token of tokens) {
    if (titleLower === token) score += 100;
    else if (titleLower.startsWith(token)) score += 60;
    else if (titleLower.includes(token)) score += 40;
    else if (aliasLower.includes(token)) score += 32;
    else if (allLower.includes(token)) score += 14;
    else return -1;
  }

  if (entry.kind === "control" || entry.kind === "page" || entry.kind === "extension") score += 6;
  if (entry.status === "hidden" || entry.status === "local_hidden") score += 3;
  return score;
}

export interface WorkbenchSearchProps {
  controller: WorkbenchController;
}

export function WorkbenchSearch({ controller }: WorkbenchSearchProps) {
  const { navigation, layout, sidebar } = controller;
  const { previewHost, locateTarget } = navigation;
  const { snapshot, visibleRegions, privateResolved, assistantName } = layout;
  const {
    purePages,
    navArrangement,
    sharedOmittedEntries,
    localHiddenPageEntries,
    localRowDisplay,
  } = sidebar;

  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(false);
  const [onlyHidden, setOnlyHidden] = useState(false);
  const [activeIndex, setActiveIndex] = useState(0);

  const wrapRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  const serverHostsByEntry = useMemo(() => collectServerHostsByEntry(snapshot), [snapshot]);

  const entries = useMemo<SearchEntry[]>(() => {
    const list: SearchEntry[] = [];
    const localRowByPlacementId = new Map(
      SIDEBAR_ROW_META_DESCRIPTORS.map((desc) => [
        desc.placementId,
        DEFAULT_ROW_DISPLAY[desc.key] && !localRowDisplay[desc.key],
      ]),
    );

    const hostSupported = (hosts: readonly WorkbenchPlatform[], host: PreviewHost) => hosts.includes(host);

    // 1. Public controls + regions
    for (const resolved of visibleRegions) {
      const { region, items } = resolved;
      const regionTitle = t(region.titleKey);
      const sceneLabel = t(`settings-ui-layout.scene_${region.scene}`);
      const regionAliases = REGION_ALIASES[region.id] ?? "";

      const regionHostSet = new Set<WorkbenchPlatform>();
      for (const entry of items) {
        const serverHosts = serverHostsByEntry.get(`${region.id}::${entry.item.id}`);
        if (serverHosts?.length) {
          for (const h of serverHosts) regionHostSet.add(h);
        }
      }
      const regionHosts: readonly WorkbenchPlatform[] =
        regionHostSet.size > 0 ? KNOWN_HOSTS.filter((h) => regionHostSet.has(h)) : region.clients;

      const regionHasHidden = items.some((e) => e.visibility === "hidden");
      list.push({
        key: `region:${region.id}`,
        kind: "region",
        regionId: region.id,
        title: regionTitle,
        subtitle: sceneLabel,
        scene: region.scene,
        icon: region.icon,
        status: regionHasHidden ? "hidden" : "visible",
        supportedHosts: regionHosts,
        supportedOnPreviewHost: hostSupported(regionHosts, previewHost),
        aliasText: regionAliases.toLowerCase(),
        searchText: `${regionTitle} ${t(region.descKey)} ${sceneLabel} ${regionAliases}`.toLowerCase(),
      });

      if (region.containerKind === "grouped_nav") continue;

      for (const entry of items) {
        const { item, visibility, source } = entry;
        const title = t(item.titleKey);
        const desc = t(item.descKey);
        const localMasked = localRowByPlacementId.get(item.id) === true;
        const status: SearchStatus =
          source === "protected" || item.visibilityLocked
            ? "protected"
            : visibility === "hidden"
              ? "hidden"
              : localMasked
                ? "local_hidden"
                : visibility === "more"
                  ? "more"
                  : "visible";
        const serverHosts = serverHostsByEntry.get(`${region.id}::${item.id}`);
        const supportedHosts = serverHosts && serverHosts.length > 0 ? serverHosts : region.clients;
        const aliases = `${ENTRY_ALIASES[item.id] ?? ""} ${regionAliases}`.trim();
        const hiddenWords = status === "hidden" || status === "local_hidden" ? ` ${HIDDEN_KEYWORDS}` : "";

        list.push({
          key: `control:${region.id}:${item.id}`,
          kind: "control",
          regionId: region.id,
          itemId: item.id,
          title,
          subtitle: `${regionTitle} · ${sceneLabel}`,
          scene: region.scene,
          icon: item.icon,
          status,
          supportedHosts,
          supportedOnPreviewHost: hostSupported(supportedHosts, previewHost),
          aliasText: `${aliases}${hiddenWords}`.toLowerCase(),
          searchText: `${title} ${desc} ${regionTitle} ${sceneLabel} ${aliases}${hiddenWords}`.toLowerCase(),
        });
      }
    }

    // 2. Sidebar pages & dynamic extension pages (including shared-omitted and browser-local hidden pages)
    const navRegionTitle = t("settings-ui-layout.slot_sidebar_nav");
    const chatSceneLabel = t("settings-ui-layout.scene_chat");
    const morePageKeys = new Set(navArrangement.more.map((p) => p.k));
    const sharedOmittedKeys = new Set(sharedOmittedEntries.map((e) => e.page.k));
    const localHiddenKeys = new Set(localHiddenPageEntries.map((e) => e.page.k));
    const seenNavKeys = new Set<string>();

    const allNavPages = [
      ...purePages,
      ...sharedOmittedEntries.map((e) => e.page),
      ...localHiddenPageEntries.map((e) => e.page),
    ];

    for (const page of allNavPages) {
      if (seenNavKeys.has(page.k)) continue;
      seenNavKeys.add(page.k);
      const isExt = page.k.startsWith("p:");
      const extSlug = isExt ? page.k.slice(2).replace(/[/:_-]+/g, " ") : "";
      const isSharedHidden = sharedOmittedKeys.has(page.k);
      const isLocalHidden = localHiddenKeys.has(page.k);
      const status: SearchStatus = isSharedHidden
        ? "hidden"
        : isLocalHidden
          ? "local_hidden"
          : morePageKeys.has(page.k)
            ? "more"
            : "visible";
      const navHosts: readonly WorkbenchPlatform[] = isExt ? ["web"] : ["web", "ios", "android", "harmony"];
      const hiddenWords = isSharedHidden || isLocalHidden ? ` ${HIDDEN_KEYWORDS}` : "";
      const extWords = isExt ? ` ${EXTENSION_PAGE_KEYWORDS} ${extSlug}` : "";
      const aliasStr = `${NAV_PAGE_KEYWORDS}${extWords}${hiddenWords}`;

      list.push({
        key: `nav:${page.k}`,
        kind: isExt ? "extension" : "page",
        regionId: "core/navigation.sidebar-pages",
        itemId: navPagePlacementId(page.k),
        title: page.label,
        subtitle: `${navRegionTitle} · ${chatSceneLabel}`,
        scene: "chat",
        icon: page.icon,
        status,
        supportedHosts: navHosts,
        supportedOnPreviewHost: hostSupported(navHosts, previewHost),
        aliasText: aliasStr.toLowerCase(),
        searchText: `${page.label} ${page.short ?? ""} ${page.k} ${navRegionTitle} ${aliasStr}`.toLowerCase(),
      });
    }

    // 3. Assistant-private Saved Prompts
    if (privateResolved.items.length > 0) {
      const promptRegionTitle = t("settings-ui-layout.slot_composer_saved_prompts");
      for (const prompt of privateResolved.items) {
        const displayName = prompt.name ? `/${prompt.name}` : prompt.promptId;
        const status: SearchStatus =
          prompt.visibility === "hidden" ? "hidden" : prompt.visibility === "more" ? "more" : "visible";
        const hiddenWords = status === "hidden" ? ` ${HIDDEN_KEYWORDS}` : "";
        const aliasStr = `${SAVED_PROMPT_KEYWORDS} ${assistantName}${hiddenWords}`;
        list.push({
          key: `prompt:${prompt.id}`,
          kind: "prompt",
          regionId: COMPOSER_SAVED_PROMPTS_REGION,
          itemId: prompt.id,
          title: displayName,
          subtitle: `${promptRegionTitle} · ${chatSceneLabel}`,
          scene: "chat",
          icon: "spark",
          status,
          supportedHosts: ["web"],
          supportedOnPreviewHost: previewHost === "web",
          aliasText: aliasStr.toLowerCase(),
          searchText: `${displayName} ${prompt.text} ${promptRegionTitle} ${aliasStr}`.toLowerCase(),
        });
      }
    }

    return list;
  }, [
    assistantName,
    localHiddenPageEntries,
    localRowDisplay,
    navArrangement.more,
    previewHost,
    privateResolved.items,
    purePages,
    serverHostsByEntry,
    sharedOmittedEntries,
    visibleRegions,
  ]);

  const hiddenEntriesCount = useMemo(
    () =>
      entries.filter((e) => e.kind !== "region" && (e.status === "hidden" || e.status === "local_hidden")).length,
    [entries],
  );

  const results = useMemo<SearchEntry[]>(() => {
    const trimmed = query.trim().toLowerCase();
    const base = onlyHidden
      ? entries.filter((e) => e.kind !== "region" && (e.status === "hidden" || e.status === "local_hidden"))
      : entries;

    if (!trimmed) {
      // Show helpful quick-jump set: hidden items first if any, then high-frequency controls.
      const prioritized = base.filter(
        (e) =>
          e.status === "hidden" ||
          e.status === "local_hidden" ||
          e.itemId === "core/composer.context-meter" ||
          e.itemId === "core/composer.model" ||
          e.itemId === "core/composer.status-workspace" ||
          e.itemId === "core/composer.status-quota" ||
          e.itemId === "core/composer.permission-mode" ||
          e.itemId === "core/conversation.tasks" ||
          e.kind === "extension",
      );
      return (prioritized.length ? prioritized : base).slice(0, 12);
    }

    const tokens = trimmed.split(/\s+/).filter(Boolean);
    const scored: { entry: SearchEntry; score: number }[] = [];
    for (const entry of base) {
      const s = scoreEntry(entry, tokens);
      if (s >= 0) scored.push({ entry, score: s });
    }
    scored.sort((a, b) => b.score - a.score || a.entry.title.localeCompare(b.entry.title));
    return scored.slice(0, 16).map((row) => row.entry);
  }, [entries, onlyHidden, query]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, onlyHidden, open]);

  // Global `/` shortcut to focus workbench search without hijacking active form inputs.
  // SettingsV2Shell registers an earlier capture-phase `/` listener on window that moves focus to its
  // sidebar search box without stopping propagation; when the keydown originated on a non-editable
  // target and that capture listener moved focus away, reclaim focus for the workbench search input.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return;
      if (isEditableTarget(e.target)) return;
      const active = document.activeElement;
      const reclaimedFromShellSearch =
        e.defaultPrevented &&
        active instanceof HTMLInputElement &&
        active !== inputRef.current &&
        !wrapRef.current?.contains(active);
      if (isEditableTarget(active) && !reclaimedFromShellSearch) return;
      if (!inputRef.current) return;
      e.preventDefault();
      inputRef.current.focus();
      setOpen(true);
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (open && wrapRef.current && target && !wrapRef.current.contains(target)) {
        setOpen(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("pointerdown", onPointerDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("pointerdown", onPointerDown);
    };
  }, [open]);

  const handlePick = useCallback(
    (entry: SearchEntry) => {
      setOpen(false);
      setQuery("");
      inputRef.current?.blur();
      locateTarget({
        regionId: entry.regionId,
        itemId: entry.itemId,
        isHidden: entry.status === "hidden" || entry.status === "local_hidden",
      });
    },
    [locateTarget],
  );

  const handleInputKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setOpen(true);
      setActiveIndex((idx) => (results.length ? (idx + 1) % results.length : 0));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setOpen(true);
      setActiveIndex((idx) => (results.length ? (idx - 1 + results.length) % results.length : 0));
    } else if (e.key === "Enter") {
      if (open && results[activeIndex]) {
        e.preventDefault();
        handlePick(results[activeIndex]!);
      }
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      if (query) {
        setQuery("");
      } else {
        setOpen(false);
        inputRef.current?.blur();
      }
    }
  };

  const statusBadgeOf = (status: SearchStatus): { label: string; tone: "hidden" | "local" | "muted" } | null => {
    switch (status) {
      case "hidden":
        return { label: t("settings-ui-layout.search_status_hidden"), tone: "hidden" };
      case "local_hidden":
        return { label: t("settings-ui-layout.search_status_local_hidden"), tone: "local" };
      case "more":
        return { label: t("settings-ui-layout.search_status_more"), tone: "muted" };
      case "protected":
        return { label: t("settings-ui-layout.protected_short"), tone: "muted" };
      default:
        return null;
    }
  };

  return (
    <div className="uil-search-wrap" ref={wrapRef} data-testid="uil-search-wrap">
      <div className="uil-search-field" data-open={open ? "true" : undefined}>
        <Icon name="search" size={13} stroke={1.9} className="uil-search-icon" />
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-expanded={open}
          aria-controls="uil-search-listbox"
          aria-autocomplete="list"
          aria-label={t("settings-ui-layout.search_aria")}
          data-testid="uil-search-input"
          className="uil-search-input"
          placeholder={t("settings-ui-layout.search_placeholder")}
          value={query}
          onFocus={() => setOpen(true)}
          onChange={(e) => {
            setQuery(e.target.value);
            if (!open) setOpen(true);
          }}
          onKeyDown={handleInputKeyDown}
        />
        {query ? (
          <button
            type="button"
            className="uil-search-clear"
            data-testid="uil-search-clear"
            aria-label={t("settings-ui-layout.search_clear")}
            onClick={() => {
              setQuery("");
              inputRef.current?.focus();
            }}
          >
            <Icon name="x" size={11} stroke={2.1} />
          </button>
        ) : (
          <kbd className="uil-search-kbd" aria-hidden="true">/</kbd>
        )}
      </div>

      {open && (
        <div
          id="uil-search-listbox"
          className="uil-locate-menu uil-search-menu"
          role="listbox"
          data-testid="uil-search-results"
          aria-label={t("settings-ui-layout.search_results_aria")}
        >
          <div className="uil-search-menu-head">
            <div className="uil-filter-tabs" role="group" aria-label={t("settings-ui-layout.search_filter_aria")}>
              <button
                type="button"
                className="uil-filter-tab"
                data-testid="uil-search-filter-all"
                aria-pressed={!onlyHidden}
                onClick={() => setOnlyHidden(false)}
              >
                {t("settings-ui-layout.filter_all")}
              </button>
              <button
                type="button"
                className="uil-filter-tab"
                data-testid="uil-search-filter-hidden"
                aria-pressed={onlyHidden}
                onClick={() => setOnlyHidden(true)}
              >
                {t("settings-ui-layout.filter_hidden", { count: hiddenEntriesCount })}
              </button>
            </div>
            <span className="uil-search-scope-note">{t("settings-ui-layout.search_keeps_scope_hint")}</span>
          </div>

          {results.length === 0 ? (
            <p className="uil-pop-empty" data-testid="uil-search-empty">
              {t("settings-ui-layout.search_empty")}
            </p>
          ) : (
            <div className="uil-search-list">
              {results.map((entry, idx) => {
                const badge = statusBadgeOf(entry.status);
                const isActive = idx === activeIndex;
                const platformSummary = entry.supportedOnPreviewHost
                  ? formatClients(entry.supportedHosts)
                  : t("settings-ui-layout.search_unsupported_on_host", {
                      host: t(`settings-ui-layout.platform_${previewHost}`),
                    });

                return (
                  <button
                    key={entry.key}
                    type="button"
                    role="option"
                    aria-selected={isActive}
                    data-active={isActive ? "true" : undefined}
                    data-search-result={entry.itemId ?? entry.regionId}
                    data-search-kind={entry.kind}
                    data-search-status={entry.status}
                    data-platform-supported={entry.supportedOnPreviewHost ? "true" : "false"}
                    className="uil-search-item"
                    onMouseEnter={() => setActiveIndex(idx)}
                    onClick={() => handlePick(entry)}
                  >
                    <span className="uil-search-item-icon">
                      <Icon name={entry.icon} size={13} stroke={1.85} />
                    </span>
                    <span className="uil-search-item-copy">
                      <span className="uil-search-item-top">
                        <span className="uil-search-item-title">{entry.title}</span>
                        {badge && (
                          <span className="uil-search-pill" data-tone={badge.tone}>
                            {badge.label}
                          </span>
                        )}
                      </span>
                      <span className="uil-search-item-meta">
                        <span className="uil-search-item-sub">{entry.subtitle}</span>
                        <span
                          className="uil-search-platform"
                          data-unsupported={!entry.supportedOnPreviewHost ? "true" : undefined}
                        >
                          {platformSummary}
                        </span>
                      </span>
                    </span>
                  </button>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
