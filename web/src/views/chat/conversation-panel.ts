// The side panel an extension opens from a conversation (docs/extensions/extensions.md "Opened from a conversation"),
// which the header offers at its placement core/conversation.extension-panels. It comes from the place list the
// sidebar already read, so drawing the entry asks nothing and starts no extension; the panel asks once it is opened.
import { useEffect } from "react";
import { useLoadedExtensionSlot } from "../../lib/extension-slots";
import { uIConversationID, uIConversationMachineID, type UIConversationKind } from "../../lib/extension-wire";
import { otherManager } from "../../lib/manager-choice";
import { dataSaverEnabled } from "../../lib/lazy-page";
import { isExtensionPanel, preloadSidePanel, toggleExtensionPanel, usePanel } from "../../lib/panel";
import { setShownConversation } from "../../lib/shown-conversation";
import { ExtensionUI, navIcon } from "../extensions/ExtensionSlots";

/** Loads the code the panel is drawn with, all of it at once: a press would ask for each part after the one before. */
function preload() {
  preloadSidePanel();
  void import("../extensions/ExtensionSidePanel").catch(() => {});
  void ExtensionUI.preload().catch(() => {});
}

/** `at`: the conversation the header names (`mid` for an Agent session); null when extensions are not told of it (not found, unlisted, Health). */
export function useConversationPanel(at: { kind: UIConversationKind; sid: string; mid?: string } | null, owner?: string) {
  const { kind, sid = "", mid = "" } = at ?? {};
  useEffect(() => {
    setShownConversation(kind && sid ? { kind, id: uIConversationID(sid), ...(mid ? { machine_id: uIConversationMachineID(mid) } : {}) } : null);
  }, [kind, sid, mid]);
  const manager = otherManager(owner);
  const panel = usePanel();
  const places = useLoadedExtensionSlot("side_panel", manager).filter((place) => kind && place.conversations?.includes(kind));
  // One entry stands for them all: the open one, else the first the hub lists. The rest open from ⌘K.
  const place = places.find((p) => isExtensionPanel(panel, p.extension, p.id)) ?? places[0];
  const offered = Boolean(place);
  useEffect(() => {
    if (!offered || dataSaverEnabled()) return;
    const timer = setTimeout(preload, 300); // after the conversation itself is drawn
    return () => clearTimeout(timer);
  }, [offered]);
  return place && {
    title: place.title,
    glyph: navIcon(place.icon),
    shown: isExtensionPanel(panel, place.extension, place.id),
    preload,
    toggle: () => toggleExtensionPanel(place.extension, place.id, manager),
  };
}
