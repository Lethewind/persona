// Settings v2 lazy-loaded Message Sources rows for NotificationsPage (#23352).
// Preserves the lazy loading boundary of messages-prefs & messaging-sources so FIRST_SCREEN_BUDGET is untouched
// while consolidating legacy MessagesSettings's 3 separate cards and floating intro into a single crisp v2 card.
import { t } from "../../i18n";
import {
  setMessagesCodingMix,
  setMessagesHome,
  setMessagesMix,
  setMessagingSourceEnabled,
  useDisabledMessagingSources,
  useMessagesCodingMix,
  useMessagesHome,
  useMessagesMix,
} from "../../lib/messages-prefs";
import { resolveMessagingCapabilities, useMessagingSources } from "../../lib/messaging-sources";
import { showTurnedOnPage } from "../../lib/sidebar-page-more";
import { CollabSettingsRows } from "../settings/CollabSettingsRows";
import { Pill, Row, Switch } from "../settings/SettingsParts";

export function NotificationsMessagesCard() {
  const on = useMessagesHome();
  const mix = useMessagesMix();
  const codingMix = useMessagesCodingMix();
  const disabled = useDisabledMessagingSources();
  const discovered = useMessagingSources(true);

  return (
    <>
      <Row
        icon="chat"
        anchor="messages-entry"
        label={t("settings-messages.show_label")}
        hint={t("settings-messages.show_hint")}
        wrapHint
      >
        <Switch
          on={on}
          onChange={(next) => {
            setMessagesHome(next);
            if (next) showTurnedOnPage("messages");
          }}
          label={t("settings-messages.show_label")}
        />
      </Row>

      {!discovered.loaded && discovered.loading ? (
        <Row label={t("settings-messages.sources_loading")} />
      ) : discovered.sources.length === 0 ? (
        <Row
          label={t("settings-messages.sources_empty")}
          hint={t("settings-messages.sources_empty_hint")}
          wrapHint
        />
      ) : (
        discovered.sources.map((src) => {
          const caps = resolveMessagingCapabilities(src);
          const enabled = !disabled.includes(src.id);
          return (
            <div key={src.id} data-messaging-source={src.id}>
              <Row
                icon="chat"
                label={
                  <span className="inline-flex min-w-0 items-center gap-2">
                    <span className="truncate">{src.name}</span>
                    <Pill>
                      {caps.isReadOnly
                        ? t("settings-messages.source_read_only")
                        : t("settings-messages.source_interactive")}
                    </Pill>
                  </span>
                }
                hint={t("settings-messages.source_toggle_hint", { name: src.name })}
                wrapHint
              >
                <Switch
                  on={enabled}
                  onChange={(next) => setMessagingSourceEnabled(src.id, next)}
                  label={src.name}
                />
              </Row>
            </div>
          );
        })
      )}

      <CollabSettingsRows hideWhenUnavailable />

      <Row
        icon="spark"
        anchor="messages-agents"
        label={t("settings-messages.mix_label")}
        hint={t("settings-messages.mix_hint")}
        wrapHint
      >
        <Switch on={mix} onChange={setMessagesMix} label={t("settings-messages.mix_label")} />
      </Row>

      <Row
        icon="terminal"
        anchor="messages-mix-coding"
        label={t("settings-messages.coding_mix_label")}
        hint={t("settings-messages.coding_mix_hint")}
        wrapHint
      >
        <Switch
          on={codingMix}
          onChange={setMessagesCodingMix}
          label={t("settings-messages.coding_mix_label")}
        />
      </Row>
    </>
  );
}
