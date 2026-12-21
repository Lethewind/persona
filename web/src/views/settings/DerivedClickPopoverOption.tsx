// Sub-option inside Settings › Labs › "Separate chats and work in the sidebar": controls whether a plain click on a
// conversation row also opens the derived work popover. Defaults to on (the historical behavior); turning it off keeps
// the count hint as the keyboard-accessible opener. It uses the same configuration source/controller as every Labs
// field so manager sync, optimistic pending state and conflict handling stay consistent.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { sidebarDerivedClickPopoverLabsSource } from "../../lib/labs-sidebar-derived-click-popover";
import { ConfigurationController } from "../../lib/configuration/controller";
import { Switch } from "../../ui/atoms";
import { problemText } from "./configuration/ConfigurationForm";

export function DerivedClickPopoverOption({ manager }: { manager: string }) {
  const [ctl, setCtl] = useState<ConfigurationController | null>(null);
  useEffect(() => {
    const controller = new ConfigurationController(sidebarDerivedClickPopoverLabsSource(manager));
    setCtl(controller);
    controller.start();
    return () => controller.dispose();
  }, [manager]);
  const state = useSyncExternalStore(
    (l) => ctl?.subscribe(l) ?? (() => {}),
    () => ctl?.snapshot() ?? null,
  );
  if (!ctl || !state || state.phase !== "ready" || !state.doc) {
    return <div data-sidebar-derived-click-popover className="mt-2" />;
  }
  const fieldId = "sidebar_derived_click_popover";
  const field = state.doc.groups[0]?.fields[0];
  const fs = state.fields[fieldId] ?? {};
  const shown = (fs.pending as boolean | undefined) ?? (state.doc.values[fieldId] as boolean | undefined) ?? true;
  const can = ctl.canWrite(fieldId);
  const error = fs.error ?? state.formError;
  return (
    <div data-sidebar-derived-click-popover className="mt-2 rounded-control border border-line bg-inset/40 p-3">
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1">
          <div className="text-meta text-ink">{t("settings-labs.sidebar_derived_click_popover_title")}</div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-labs.sidebar_derived_click_popover_hint")}</p>
        </div>
        {field ? (
          <Switch
            on={shown === true}
            onChange={(on) => ctl.choose(fieldId, on)}
            disabled={!can}
            label={t("settings-labs.sidebar_derived_click_popover_title")}
          />
        ) : null}
      </div>
      {error ? <p role="alert" className="mt-1.5 text-submeta leading-snug text-red">{problemText(error)}</p> : null}
    </div>
  );
}
