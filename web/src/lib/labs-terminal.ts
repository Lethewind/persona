// Settings › Labs' terminal trial (#27036): merging this computer's terminal output in a single pane, as a
// configuration Document (lib/configuration/contract.ts) the Labs page draws with the generic form. Local to this
// browser: no request leaves the page. The terminal renderer switch that shared this module graduated in #36568.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { subscribeTerminalLocalOutput, terminalLocalOutputEnabled, writeTerminalLocalOutput } from "./labs";
import { TERMINAL_LOCAL_OUTPUT_LABS_ID } from "./labs-catalog";

export const TERMINAL_LOCAL_OUTPUT_FIELD = "local_output";

function localOutputDocument(): ConfigurationDocument {
  const enabled = terminalLocalOutputEnabled();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: TERMINAL_LOCAL_OUTPUT_LABS_ID,
    revision: String(enabled),
    title: t("settings-labs.area_agents"),
    groups: [{
      id: "terminal",
      title: t("settings-labs.trial"),
      fields: [{
        id: TERMINAL_LOCAL_OUTPUT_FIELD,
        kind: "toggle",
        title: t("settings-labs.terminal_local_output_title"),
        description: t("settings-labs.terminal_local_output_hint"),
        default: false,
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.terminal_local_output_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.terminal_local_output_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.terminal_local_output_rollback") },
        ],
      }],
    }],
    values: { [TERMINAL_LOCAL_OUTPUT_FIELD]: enabled },
  };
}

export function terminalLocalOutputLabsSource(): ConfigurationSource {
  return {
    key: `labs:${TERMINAL_LOCAL_OUTPUT_LABS_ID}`,
    read: async () => localOutputDocument(),
    update: async (update) => {
      const refused = checkUpdate(localOutputDocument(), update);
      if (refused) throw refused;
      if (!writeTerminalLocalOutput(update.changes?.[TERMINAL_LOCAL_OUTPUT_FIELD] === true)) {
        throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      }
      return localOutputDocument();
    },
    subscribe: subscribeTerminalLocalOutput,
  };
}
