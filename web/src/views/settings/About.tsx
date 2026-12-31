import { isDesktopApp } from "../../lib/desktop-runtime";
import { install, useInstall, type InstallState } from "../../lib/pwa";
import { useStore } from "../../lib/store";
import { Button, cx } from "../../ui/atoms";
import { Group, Pill, Row } from "./SettingsParts";
import { useDisconnect } from "../DisconnectBrowser";
import { t } from "../../i18n";

export function About() {
  const machines = useStore((s) => s.machines);
  const hubName = useStore((s) => s.hubName);
  // interconnected hubs (docs/archive/operations/plan-hub-mesh.md 2.6): this page talks to one hub and sees its whole group
  const mesh = useStore((s) => s.mesh);
  const others = mesh.filter((h) => !h.self);
  const disconnect = useDisconnect();
  const desktop = isDesktopApp();
  return (
    <Group
      title={t(desktop ? "settings.this_app" : "settings.this_browser")}
      footer={t(desktop ? "settings.this_app_footer" : "settings.this_browser_footer")}
      anchor="this-browser"
      collapsible
      reveal={others.length > 0}
    >
      <Row label={t("settings.hub_address")} mono anchor="hub-address">
        {location.host}
      </Row>
      {hubName && <Row label={t("settings.hub")}>{hubName}</Row>}
      {others.length > 0 && (
        <Row label={t("settings.linked_hubs")} hint={t("settings.linked_hubs_hint")} wrapHint>
          {others.map((h) => (
            <span key={h.hub_id} className="flex items-center gap-1.5">
              <span className={cx("size-1.5 rounded-full", h.online === false ? "bg-ink-3" : "bg-green")} />
              {h.name || h.hub_id}
            </span>
          ))}
        </Row>
      )}
      <Row label={t("settings.computers")} anchor="computers">{t("settings.computers_online", { online: machines.filter((m) => m.online).length, total: machines.length })}</Row>
      {!desktop && <InstallRow />}
      <div className="flex justify-end px-4 py-2.5" data-settings-row="disconnect">
        <Button tone="quiet" icon="logout" onClick={disconnect.start} busy={disconnect.busy} className="text-red enabled:hover:text-red">
          {t(desktop ? "settings.disconnect_app" : "settings.disconnect_browser")}
        </Button>
      </div>
      {disconnect.dialog}
    </Group>
  );
}

// Installing the web client as an app (lib/pwa.ts): the browser's prompt where it has one, else where to find it.
const INSTALL_HINT: Record<InstallState, string> = {
  installed: t("settings.install_installed"),
  prompt: t("settings.install_prompt"),
  ios: t("settings.install_ios"),
  safari: t("settings.install_safari"),
  insecure: t("settings.install_insecure"),
  menu: t("settings.install_menu"),
};

function InstallRow() {
  const state = useInstall();
  return (
    <Row label={t("settings.install_app")} hint={INSTALL_HINT[state]} wrapHint anchor="install-app">
      {state === "installed" && <Pill tone="green">{t("settings.installed")}</Pill>}
      {state === "prompt" && (
        <Button icon="download" onClick={() => void install()}>
          {t("settings.install")}
        </Button>
      )}
    </Row>
  );
}
