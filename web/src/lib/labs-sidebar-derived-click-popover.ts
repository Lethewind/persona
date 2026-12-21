// Settings › Labs sub-option for "Separate chats and work in the sidebar" (#25221): whether a plain click on a
// conversation row also opens the derived work popover. The historical behavior is on, so an unset manager choice and
// a reset mean on; only an explicit false is stored. It follows the manager like the parent lab, with localStorage as
// the fallback for older managers.
import { t } from "../i18n";
import type { ConfigurationDocument, ConfigurationSource } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const SIDEBAR_DERIVED_CLICK_POPOVER_ID = "sidebar_derived_click_popover";
export const SIDEBAR_DERIVED_CLICK_POPOVER_FIELD = SIDEBAR_DERIVED_CLICK_POPOVER_ID;

export function sidebarDerivedClickPopoverLabsSource(manager?: string): ConfigurationSource {
  return uiLabFormSource(
    manager,
    SIDEBAR_DERIVED_CLICK_POPOVER_ID,
    SIDEBAR_DERIVED_CLICK_POPOVER_FIELD,
    (enabled, revision): ConfigurationDocument => ({
      schema_version: 1,
      id: SIDEBAR_DERIVED_CLICK_POPOVER_ID,
      revision,
      title: t("settings-labs.sidebar_derived_click_popover_title"),
      groups: [{
        id: SIDEBAR_DERIVED_CLICK_POPOVER_ID,
        title: t("settings-labs.trial"),
        fields: [{
          id: SIDEBAR_DERIVED_CLICK_POPOVER_FIELD,
          kind: "toggle",
          default: true,
          title: t("settings-labs.sidebar_derived_click_popover_title"),
          description: t("settings-labs.sidebar_derived_click_popover_hint"),
        }],
      }],
      values: { [SIDEBAR_DERIVED_CLICK_POPOVER_FIELD]: enabled },
    }),
    undefined,
    true,
  );
}
