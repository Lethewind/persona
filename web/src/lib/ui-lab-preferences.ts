import { useCallback, useSyncExternalStore } from "react";
import { channelChoice, localUILabChoice, uiLabStorageKey as key, type UILabId } from "./labs-catalog";
import { sameManager, shownManager } from "./manager-choice";
import { getState, subscribe, useStore } from "./store";

export function writeLocalUILab(id: UILabId, enabled: boolean | null) {
  // The sidebar trials store an explicit opt-out separately from a reset: their unset default is on.
  const explicitOff = id === "sidebar_keep_place" || id === "sidebar_derived_click_popover";
  const value = enabled ? "1" : explicitOff && enabled === false ? "0" : null;
  try {
    if (value === null) localStorage.removeItem(key(id));
    else localStorage.setItem(key(id), value);
    if (localStorage.getItem(key(id)) !== value) return false;
  } catch {
    return false;
  }
  window.dispatchEvent(new Event(key(id)));
  return true;
}

export function subscribeLocalUILab(id: UILabId, changed: () => void) {
  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === key(id)) changed();
  };
  window.addEventListener(key(id), changed);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(key(id), changed);
    window.removeEventListener("storage", onStorage);
  };
}

// A choice saved on the manager wins, then this browser's own, then the manager's feature channel.
export function useUILab(id: UILabId, manager?: string) {
  const saved = useStore(({ assistant }) => sameManager(assistant?.manager, manager) ? assistant?.[id] : undefined);
  const channel = useStore(({ assistant }) => sameManager(assistant?.manager, manager) ? channelChoice(assistant, id) : undefined);
  const subscribe = useCallback((changed: () => void) => subscribeLocalUILab(id, changed), [id]);
  const local = useSyncExternalStore(subscribe, () => localUILabChoice(id), () => null);
  return saved ?? local ?? channel ?? false;
}

/**
 * The derived-sidebar row click keeps opening its popover by default; the new
 * `sidebar_derived_click_popover` lab only adds an explicit opt-out. The manager's saved choice wins, then this
 * browser's, and an unset choice is on. Older managers omit the field entirely, so the browser choice still applies.
 */
export function useSidebarDerivedClickPopover(manager?: string): boolean {
  const saved = useStore(({ assistant }) => sameManager(assistant?.manager, manager) ? assistant?.sidebar_derived_click_popover : undefined);
  const subscribe = useCallback((changed: () => void) => subscribeLocalUILab("sidebar_derived_click_popover", changed), []);
  const local = useSyncExternalStore(subscribe, () => localUILabChoice("sidebar_derived_click_popover"), () => null);
  if (saved !== undefined) return saved ?? local ?? true;
  return local ?? true;
}

// Some features read their preference outside React, including sidebar navigation.
export function uiLabPreference(id: UILabId) {
  const read = () => {
    const { assistant } = getState();
    const shown = sameManager(assistant?.manager, shownManager());
    return (shown ? assistant?.[id] : undefined) ?? localUILabChoice(id) ?? (shown ? channelChoice(assistant, id) : undefined) ?? false;
  };
  return {
    read,
    writeLocal: (on: boolean | null) => writeLocalUILab(id, on),
    subscribe(changed: () => void) {
      let previous = read();
      const refresh = () => {
        const next = read();
        if (previous === next) return;
        previous = next;
        changed();
      };
      const stopHub = subscribe(refresh);
      const stopLocal = subscribeLocalUILab(id, refresh);
      return () => { stopHub(); stopLocal(); };
    },
  };
}
