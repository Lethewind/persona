import { useCallback, useMemo, useState } from "react";
import { enabledNavItems, useModuleStates } from "../../../core/module-host";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import { useLoadedArtifactsEnabled } from "../../../lib/artifacts-availability";
import { useLoadedExtensionSlot } from "../../../lib/extension-slots";
import { useChosenManager } from "../../../lib/manager-choice";
import { useMessagesHome } from "../../../lib/messages-home";
import {
  DEFAULT_ROW_DISPLAY,
  isProtectedNavPage,
  resetHiddenNavPages,
  resetSidebarRowDisplay,
  restoreHiddenNavPages,
  restoreSidebarRowDisplay,
  setNavPageHidden,
  setSidebarRowDisplayOption,
  useHiddenNavPages,
  useSidebarRowDisplay,
  useSyncedSidebarVisibility,
  type SidebarRowDisplayKey,
} from "../../../lib/sidebar-display";
import { useSidebarIconMode } from "../../../lib/sidebar-icons";
import { arrangeSections, pageKey as canonicalPageKey, readSidebarOmitted, removePageGroup, placePage, sidebarPageEnabled, useSidebarOmitted, type SidebarPrefs } from "../../../lib/sidebar-pages";
import { addPageGroup, movePage, renamePageGroup } from "../../../lib/sidebar-page-more";
import { useLoadedStarredCount, useStarredSetting } from "../../../lib/starred-summary";
import { patchSidebarVisibility } from "../../../lib/start-page";
import { useStore } from "../../../lib/store";
import { useTodosSplitReadOnly } from "../../../lib/todos-split";
import { useLoadedWorkspaceBoardEnabled } from "../../../lib/workspace-board-setting";
import { toast } from "../../../ui/atoms";
import { SIDEBAR_ROW_META_DESCRIPTORS } from "../../display-placement-edits";
import { arrangePageList, MORE_GROUP, movePageIn, type PageArrangement } from "../../SidebarPageList";
import { buildSidebarPages, type NavPage } from "../../SidebarParts";

export const OMITTED_DESTINATION = "__omitted__";

export type SidebarMaskSource = "local" | "shared" | "both";

export interface HiddenNavEntry {
  page: NavPage;
  source: SidebarMaskSource | "default";
  returnDestination: string;
  returnLabel: string;
  dormant?: boolean;
}

export { SIDEBAR_ROW_META_DESCRIPTORS };

function fallbackDormantPage(key: string): NavPage {
  return {
    k: key,
    to: { name: "persona" },
    icon: "layers",
    label: key,
  };
}

function destinationOfIn(arrangement: PageArrangement, key: string): { id: string; label: string } {
  if (arrangement.more.some((p) => p.k === key)) {
    return { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more") };
  }
  const grp = arrangement.groups.find((g) => g.pages.some((p) => p.k === key));
  if (grp) {
    return { id: grp.id, label: grp.title || grp.id };
  }
  return { id: "", label: t("settings-ui-layout.nav_group_top") };
}

function formatOmissionError(err: unknown): string {
  if (err instanceof ApiError) {
    const serverMsg = typeof err.body?.error === "string" ? err.body.error.trim() : "";
    if (serverMsg) return serverMsg;
  }
  return t("settings-ui-layout.nav_omit_error_generic");
}

/** Pure, side-effect-free complete sidebar page catalog aligned 1:1 with `SidebarParts.tsx` `useNavPages().all` (zero fetches, never drops locally hidden or omitted entries). */
export function useAllSidebarPages(): NavPage[] {
  const moduleStates = useModuleStates();
  const split = useTodosSplitReadOnly();
  const todosSupported = useStore((s) => s.todosSupported);
  const messagesHome = useMessagesHome();
  const starredSupported = useStore((s) => s.features.includes("starred_messages"));
  const starredSetting = useStarredSetting();
  const loadedStars = useLoadedStarredCount(starredSupported);
  const boardEnabled = useLoadedWorkspaceBoardEnabled();
  const artifactsEnabled = useLoadedArtifactsEnabled();
  const slotManager = useChosenManager() ?? undefined;
  const extensionPages = useLoadedExtensionSlot("nav_page", slotManager);
  const colored = useSidebarIconMode() === "colored";

  return useMemo(() => {
    void moduleStates;
    return buildSidebarPages({
      modules: enabledNavItems(), extensionPages, shown: slotManager, colored, split, todosSupported, messagesHome,
      stars: starredSetting && starredSupported ? loadedStars ?? 0 : null, board: boardEnabled, artifactsEnabled,
    });
  }, [
    artifactsEnabled,
    boardEnabled,
    colored,
    extensionPages,
    loadedStars,
    messagesHome,
    moduleStates,
    split,
    slotManager,
    starredSetting,
    starredSupported,
    todosSupported,
  ]);
}

export function useWorkbenchSidebar(sidebarPrefs: SidebarPrefs, applyLocalEdit: (edit: () => void) => void) {
  // Sidebar navigation group create & rename state
  const [creatingGroup, setCreatingGroup] = useState(false);
  const [newGroupName, setNewGroupName] = useState("");
  const [renamingGroupId, setRenamingGroupId] = useState<string | null>(null);
  const [renameGroupValue, setRenameGroupValue] = useState("");
  const [pendingOmissionKeys, setPendingOmissionKeys] = useState<ReadonlySet<string>>(() => new Set());
  const [omissionError, setOmissionError] = useState<string | null>(null);

  // Real sidebar-pages.ts & sidebar-display.ts state (zero network fetches on read, zero silent local upload).
  const purePages = useAllSidebarPages();
  const localHiddenPages = useHiddenNavPages();
  const localRowDisplay = useSidebarRowDisplay();
  const sharedOmittedPages = useSidebarOmitted();
  const sidebarVisibilitySupported = useSyncedSidebarVisibility();

  const canonicalLocalHidden = useMemo(
    () => (localHiddenPages.size ? readSidebarOmitted([...localHiddenPages]) : localHiddenPages),
    [localHiddenPages],
  );

  const combinedHiddenPages = useMemo(
    () =>
      localHiddenPages.size
        ? readSidebarOmitted([...localHiddenPages, ...sharedOmittedPages])
        : sharedOmittedPages,
    [localHiddenPages, sharedOmittedPages],
  );

  const unmaskedArrangement = useMemo(() => {
    const { sections, more, keys } = arrangeSections(purePages, sidebarPrefs);
    return arrangePageList(sections, more, keys);
  }, [purePages, sidebarPrefs]);

  const navArrangement = useMemo(() => {
    const { sections, more, keys } = arrangeSections(purePages, sidebarPrefs, combinedHiddenPages);
    return arrangePageList(sections, more, keys);
  }, [purePages, sidebarPrefs, combinedHiddenPages]);

  const pagesByKey = useMemo(() => new Map(purePages.map((p) => [p.k, p])), [purePages]);

  const navGroupOptions = useMemo(
    () => [
      { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false },
      ...unmaskedArrangement.groups.map((g) => ({
        id: g.id,
        label: g.title || g.id,
        custom: g.id.startsWith("u:"),
      })),
      { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false },
    ],
    [unmaskedArrangement.groups],
  );

  const navPageGroupOf = useCallback(
    (key: string): string => destinationOfIn(unmaskedArrangement, key).id,
    [unmaskedArrangement],
  );

  const sharedOmittedEntries = useMemo<HiddenNavEntry[]>(() => {
    // Unchosen Core candidates use the existing hidden section. Showing one is a page placement,
    // including on older hubs with no sidebar_omitted support.
    const unchosen = purePages.filter((p) => !sidebarPageEnabled(p, sidebarPrefs) && !combinedHiddenPages.has(p.k));
    const orderedKeys: string[] = [];
    const seen = new Set<string>();
    for (const k of unmaskedArrangement.keys) {
      if (sharedOmittedPages.has(k) && !isProtectedNavPage(k)) {
        orderedKeys.push(k);
        seen.add(k);
      }
    }
    for (const k of sharedOmittedPages) {
      if (!seen.has(k) && !isProtectedNavPage(k)) orderedKeys.push(k);
    }
    const entries = orderedKeys.map<HiddenNavEntry>((k) => {
      const page = pagesByKey.get(k);
      const dest = destinationOfIn(unmaskedArrangement, k);
      return {
        page: page ?? fallbackDormantPage(k),
        source: canonicalLocalHidden.has(k) ? "both" : "shared",
        returnDestination: dest.id,
        returnLabel: dest.label,
        ...(page ? {} : { dormant: true }),
      };
    });
    for (const page of unchosen) {
      entries.push({ page, source: "default", returnDestination: "", returnLabel: t("settings-ui-layout.nav_group_top") });
    }
    return entries;
  }, [canonicalLocalHidden, pagesByKey, sharedOmittedPages, unmaskedArrangement, purePages, sidebarPrefs, combinedHiddenPages]);

  const localHiddenPageEntries = useMemo<HiddenNavEntry[]>(() => {
    if (!localHiddenPages.size) return [];
    const rawByCanonical = new Map<string, string>();
    for (const rawKey of localHiddenPages) {
      if (isProtectedNavPage(rawKey)) continue;
      const canonical = canonicalPageKey(rawKey);
      if (isProtectedNavPage(canonical)) continue;
      if (!rawByCanonical.has(canonical)) rawByCanonical.set(canonical, rawKey);
    }
    const orderedCanonical: string[] = [];
    const seen = new Set<string>();
    for (const k of unmaskedArrangement.keys) {
      if (rawByCanonical.has(k)) {
        orderedCanonical.push(k);
        seen.add(k);
      }
    }
    for (const k of rawByCanonical.keys()) {
      if (!seen.has(k)) orderedCanonical.push(k);
    }
    return orderedCanonical.map((canonical) => {
      const page = pagesByKey.get(canonical);
      const dest = destinationOfIn(unmaskedArrangement, canonical);
      return {
        page: page ?? fallbackDormantPage(rawByCanonical.get(canonical) ?? canonical),
        source: sharedOmittedPages.has(canonical) ? "both" : "local",
        returnDestination: dest.id,
        returnLabel: dest.label,
        ...(page ? {} : { dormant: true }),
      };
    });
  }, [localHiddenPages, pagesByKey, sharedOmittedPages, unmaskedArrangement]);

  const localHiddenRowEntries = useMemo(
    () => SIDEBAR_ROW_META_DESCRIPTORS.filter((entry) => DEFAULT_ROW_DISPLAY[entry.key] && !localRowDisplay[entry.key]),
    [localRowDisplay],
  );

  const hasLocalMasks = localHiddenPageEntries.length > 0 || localHiddenRowEntries.length > 0;

  const setKeyPending = useCallback((key: string, pending: boolean) => {
    setPendingOmissionKeys((prev) => {
      if (prev.has(key) === pending) return prev;
      const next = new Set(prev);
      if (pending) next.add(key);
      else next.delete(key);
      return next;
    });
  }, []);

  const handlePlaceNavPage = useCallback(
    (key: string, place: Parameters<typeof movePageIn>[2]) => {
      applyLocalEdit(() => movePageIn({ ...navArrangement, keys: unmaskedArrangement.keys }, key, place));
    },
    [applyLocalEdit, navArrangement, unmaskedArrangement.keys],
  );

  const handleStepNavPage = useCallback(
    (key: string, direction: -1 | 1) => {
      applyLocalEdit(() => movePage(navArrangement.keys, key, direction));
    },
    [applyLocalEdit, navArrangement.keys],
  );

  const handleCreateNavGroup = useCallback(() => {
    const trimmed = newGroupName.trim();
    if (!trimmed) return;
    applyLocalEdit(() => addPageGroup(unmaskedArrangement.ids, trimmed));
    setNewGroupName("");
    setCreatingGroup(false);
  }, [unmaskedArrangement.ids, newGroupName, applyLocalEdit]);

  const handleCommitRenameGroup = useCallback(
    (groupId: string) => {
      applyLocalEdit(() => renamePageGroup(unmaskedArrangement.ids, groupId, renameGroupValue));
      setRenamingGroupId(null);
      setRenameGroupValue("");
    },
    [unmaskedArrangement.ids, applyLocalEdit, renameGroupValue],
  );

  const handleDeleteNavGroup = useCallback(
    (groupId: string) => {
      applyLocalEdit(() => removePageGroup(groupId));
    },
    [applyLocalEdit],
  );

  const handleOmitNavPage = useCallback(
    async (key: string): Promise<boolean> => {
      const canonical = canonicalPageKey(key);
      if (!canonical || isProtectedNavPage(canonical) || !sidebarVisibilitySupported) return false;
      setKeyPending(canonical, true);
      setOmissionError(null);
      try {
        const result = await patchSidebarVisibility("omit_page", canonical);
        if (result === "unsupported") {
          const msg = t("settings-ui-layout.nav_omit_error_unsupported");
          setOmissionError(msg);
          toast(msg, "info");
          return false;
        }
        const label = pagesByKey.get(canonical)?.label ?? canonical;
        toast(t("settings-ui-layout.nav_omitted_done", { name: label }), "ok");
        return true;
      } catch (err) {
        const msg = formatOmissionError(err);
        setOmissionError(msg);
        toast(msg, "error");
        return false;
      } finally {
        setKeyPending(canonical, false);
      }
    },
    [pagesByKey, setKeyPending, sidebarVisibilitySupported],
  );

  const handleRestoreOmittedNavPage = useCallback(
    async (key: string, moveTo?: string): Promise<boolean> => {
      const canonical = canonicalPageKey(key);
      const page = pagesByKey.get(canonical);
      const unchosen = page && !sidebarPageEnabled(page, sidebarPrefs);
      const place = () => applyLocalEdit(() => placePage(unmaskedArrangement.keys, canonical, { group: moveTo === MORE_GROUP ? null : moveTo ?? "" }));
      if (unchosen && !sharedOmittedPages.has(canonical)) {
        place();
        return true;
      }
      if (!canonical || isProtectedNavPage(canonical) || !sidebarVisibilitySupported) return false;
      setKeyPending(canonical, true);
      setOmissionError(null);
      try {
        const result = await patchSidebarVisibility("restore_page", canonical);
        if (result === "unsupported") {
          const msg = t("settings-ui-layout.nav_omit_error_unsupported");
          setOmissionError(msg);
          toast(msg, "info");
          return false;
        }
        if (unchosen) place();
        else if (moveTo !== undefined && moveTo !== OMITTED_DESTINATION) {
          const currentDest = destinationOfIn(unmaskedArrangement, canonical).id;
          if (moveTo !== currentDest) {
            applyLocalEdit(() => movePageIn(unmaskedArrangement, canonical, { to: moveTo }));
          }
        }
        const label = pagesByKey.get(canonical)?.label ?? canonical;
        toast(t("settings-ui-layout.nav_restored_done", { name: label }), "ok");
        return true;
      } catch (err) {
        const msg = formatOmissionError(err);
        setOmissionError(msg);
        toast(msg, "error");
        return false;
      } finally {
        setKeyPending(canonical, false);
      }
    },
    [applyLocalEdit, pagesByKey, setKeyPending, sidebarVisibilitySupported, unmaskedArrangement, sharedOmittedPages, sidebarPrefs],
  );

  const handleSelectNavDestination = useCallback(
    (key: string, destination: string) => {
      const canonical = canonicalPageKey(key);
      if (destination === OMITTED_DESTINATION) {
        void handleOmitNavPage(canonical);
        return;
      }
      if (sharedOmittedEntries.some((entry) => entry.page.k === canonical)) {
        void handleRestoreOmittedNavPage(canonical, destination);
        return;
      }
      handlePlaceNavPage(key, { to: destination });
    },
    [handleOmitNavPage, handlePlaceNavPage, handleRestoreOmittedNavPage, sharedOmittedEntries],
  );

  // Browser-local recovery actions: strictly localStorage-only, never upload preferences to Hub.
  const handleShowLocalNavPage = useCallback(
    (key: string) => {
      const canonical = canonicalPageKey(key);
      const matchingRawKeys = [...localHiddenPages].filter((raw) => raw === key || canonicalPageKey(raw) === canonical);
      const keysToClear = matchingRawKeys.length ? matchingRawKeys : [key];
      for (const raw of keysToClear) setNavPageHidden(raw, false);
      const label = pagesByKey.get(canonical)?.label ?? key;
      toast(t("settings-ui-layout.nav_local_restore_page_done", { name: label }), "ok", {
        label: t("settings-ui-layout.nav_local_clear_undo"),
        run: () => {
          for (const raw of keysToClear) setNavPageHidden(raw, true);
        },
      });
    },
    [localHiddenPages, pagesByKey],
  );

  const handleShowLocalRowMeta = useCallback((key: SidebarRowDisplayKey) => {
    setSidebarRowDisplayOption(key, true);
    const descriptor = SIDEBAR_ROW_META_DESCRIPTORS.find((entry) => entry.key === key);
    const label = descriptor ? t(descriptor.labelKey) : key;
    toast(t("settings-ui-layout.nav_local_restore_row_done", { name: label }), "ok", {
      label: t("settings-ui-layout.nav_local_clear_undo"),
      run: () => setSidebarRowDisplayOption(key, false),
    });
  }, []);

  const handleClearLocalMasks = useCallback(() => {
    const beforePages = resetHiddenNavPages();
    const beforeRows = resetSidebarRowDisplay();
    toast(t("settings-ui-layout.nav_local_clear_done"), "ok", {
      label: t("settings-ui-layout.nav_local_clear_undo"),
      run: () => {
        restoreHiddenNavPages(beforePages);
        restoreSidebarRowDisplay(beforeRows);
      },
    });
  }, []);

  const dismissOmissionError = useCallback(() => setOmissionError(null), []);

  return {
    purePages,
    navArrangement,
    unmaskedArrangement,
    navGroupOptions,
    navPageGroupOf,
    creatingGroup,
    setCreatingGroup,
    newGroupName,
    setNewGroupName,
    renamingGroupId,
    setRenamingGroupId,
    renameGroupValue,
    setRenameGroupValue,
    handlePlaceNavPage,
    handleStepNavPage,
    handleCreateNavGroup,
    handleCommitRenameGroup,
    handleDeleteNavGroup,
    sidebarVisibilitySupported,
    sharedOmittedPages,
    localHiddenPages,
    localRowDisplay,
    sharedOmittedEntries,
    localHiddenPageEntries,
    localHiddenRowEntries,
    hasLocalMasks,
    pendingOmissionKeys,
    omissionError,
    dismissOmissionError,
    handleOmitNavPage,
    handleRestoreOmittedNavPage,
    handleSelectNavDestination,
    handleShowLocalNavPage,
    handleShowLocalRowMeta,
    handleClearLocalMasks,
  };
}
