// Live Before / After miniature for assistant.main_background_to_notifications (docs/design/PRINCIPLES.md #2).
// Loaded only inside lazy Settings chunks; zero static assets, zero first-screen bytes, light/dark & reduced-motion safe.
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";

export function MainBackgroundDetachPreview({ enabled }: { enabled: boolean }) {
  return (
    <div
      data-main-background-detach-preview={enabled ? "on" : "off"}
      className="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2"
    >
      <PreviewCard
        label={t("settings-assistantsettings.main_background_detach_preview_off")}
        active={!enabled}
      >
        <div className="flex justify-end">
          <span className="rounded-control bg-hover px-2 py-0.5 text-submeta text-ink">
            {t("settings-assistantsettings.main_background_detach_sample_owner")}
          </span>
        </div>
        <div className="rounded-control border border-line bg-field px-2 py-1 text-submeta text-ink-3">
          {t("settings-assistantsettings.main_background_detach_sample_folded")}
        </div>
        <div className="rounded-control bg-field px-2 py-1 text-submeta text-ink-2">
          {t("settings-assistantsettings.main_background_detach_sample_reply")}
        </div>
      </PreviewCard>

      <PreviewCard
        label={t("settings-assistantsettings.main_background_detach_preview_on")}
        active={enabled}
      >
        <div className="flex justify-end">
          <span className="rounded-control bg-hover px-2 py-0.5 text-submeta text-ink">
            {t("settings-assistantsettings.main_background_detach_sample_owner")}
          </span>
        </div>
        <div className="rounded-control bg-field px-2 py-1 text-submeta text-ink-2">
          {t("settings-assistantsettings.main_background_detach_sample_reply")}
        </div>
        <div className="mt-0.5 flex items-center justify-between rounded-control bg-inset px-2 py-0.5 text-submeta text-ink-3">
          <span>{t("settings-assistantsettings.main_background_detach_sample_routed")}</span>
          <span className="font-medium text-green">{t("settings-assistantsettings.main_background_detach_sample_clear")}</span>
        </div>
      </PreviewCard>
    </div>
  );
}

function PreviewCard({ label, active, children }: { label: string; active: boolean; children: React.ReactNode }) {
  return (
    <div
      className={cx(
        "flex flex-col gap-1.5 rounded-card border p-2.5 transition-colors",
        active ? "border-accent bg-surface shadow-card" : "border-line bg-inset opacity-60",
      )}
    >
      <div className="flex items-center justify-between text-submeta font-medium">
        <span className={active ? "text-ink" : "text-ink-3"}>{label}</span>
        {active && <span className="h-1.5 w-1.5 rounded-full bg-accent" aria-hidden />}
      </div>
      <div className="flex flex-col gap-1">{children}</div>
    </div>
  );
}
