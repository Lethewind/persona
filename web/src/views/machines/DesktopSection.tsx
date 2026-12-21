// "Desktop" on a Linux or Windows computer's page while the live screen (module screen-share) is on
// (docs/extensions/computer-use.md "Linux and Windows desktops"; the iOS app's DesktopSection): what its node read of
// its VNC server, never signing in. VNC that answered
// with a sign-in this page can do opens the live screen (/screen/<mid>) on the port it greeted on; otherwise the section
// says how to set one up, or why the server's sign-in can't be used. Nothing offline or with the module off (desktopEntry).
import { screenPath } from "../../lib/computer";
import { desktopEntry, desktopVNCPort, type MachineDesktop } from "../../lib/desktop";
import { Button, EASE } from "../../ui/atoms";
import { t } from "../../i18n";

export function DesktopSection({ mid, desktop, online, screenModule }: { mid: string; desktop: MachineDesktop; online: boolean; screenModule: boolean }) {
  const entry = desktopEntry({ online, desktop }, screenModule);
  if (entry === "hidden") return null;
  const detail =
    entry === "vnc"
      ? t("machines-desktopsection.vnc_detail", { port: String(desktopVNCPort(desktop)), version: desktop.version ?? "RFB" })
      : entry === "unsupported"
        ? t("machines-desktopsection.unsupported")
        : t("machines-desktopsection.no_server");
  return (
    <section data-testid="desktop-section">
      <div className="mb-2.5 flex min-h-7 items-center gap-2 px-1">
        <h2 className="text-meta font-medium text-ink">{t("machines-desktopsection.title")}</h2>
      </div>
      <div className="overflow-hidden rounded-card bg-surface shadow-card" style={{ animation: `fade-up 420ms ${EASE} both` }}>
        <div className="flex items-center gap-3 px-4 py-3">
          <div className="min-w-0 flex-1">
            <div className="text-meta text-ink">{entry === "vnc" ? t("machines-desktopsection.vnc") : t("machines-desktopsection.not_ready")}</div>
            <div className="mt-0.5 text-submeta text-ink-3">{detail}</div>
          </div>
          {entry === "vnc" && (
            <Button icon="monitor" href={screenPath(mid)}>
              {t("machines-desktopsection.open")}
            </Button>
          )}
        </div>
      </div>
    </section>
  );
}
