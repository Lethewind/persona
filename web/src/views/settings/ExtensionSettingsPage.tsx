import { useEffect, useId, useState } from "react";
import { errorText } from "../../lib/api";
import { ago, safeWebURL } from "../../lib/format";
import { extensionTypeText, extensionUpgrades, sourceText, upgradeAction, upgradeDetail, upgradeNote, type ExtensionUpgrade, type HubExtensionDetail } from "../../lib/extensions";
import { getCatalog, marketOf, type CatalogItem } from "../../lib/extension-market";
import { toolText } from "../../lib/extension-auth";
import { formatNumber, t } from "../../i18n";
import { packageDownloads } from "../../ui/ExtensionDownloads";
import { Button } from "../../ui/atoms";
import { Row, Switch, SettingsHint } from "./SettingsParts";

/** What the Enabled switch does. A pack's takes its members along only on a hub that says so (#1830). */
export function enableFooter(d: HubExtensionDetail, names?: ReadonlyMap<string, string>): string {
  if (!d.extension_pack?.length) return t("settings-extensions.enable_footer");
  if (!d.pack_members_follow) return t("settings-extensions.enable_footer_pack_alone");
  if (d.enabled === false && d.pack_off?.length) {
    return t("settings-extensions.enable_footer_pack_off", { names: d.pack_off.map((id) => names?.get(id) || id).join(t("settings-extensionmarket.list_separator")) });
  }
  return t("settings-extensions.enable_footer_pack");
}

/** Capabilities follow the full-rights market routes, not a manifest's configuration or arbitrary source URL. */
export function lifecycleReason(d: HubExtensionDetail, removing: boolean): string {
  if (d.source === "builtin") return t(removing ? "settings-extensions.builtin_uninstall" : "settings-extensions.builtin_updates");
  if (d.read_only || d.source === "hub.json" || d.source === "dev" || d.attached || d.source === "installed") {
    return t(removing ? "settings-extensions.external_uninstall" : "settings-extensions.external_updates");
  }
  return t("settings-extensions.action_unknown");
}

export function Updates({ d, manager, busy, market, canCheck, automatic, reason, onToggle, onUpgrade, onChecked, onUpgradeDetected }: {
  d: HubExtensionDetail; manager?: string; busy: boolean; market: string; canCheck: boolean; automatic: boolean; reason: string;
  onToggle: (on: boolean) => void; onUpgrade: (market: string, id: string) => void; onChecked: () => Promise<void>;
  onUpgradeDetected?: (upgrade: ExtensionUpgrade | null) => void;
}) {
  const [checking, setChecking] = useState(false);
  const [checkError, setCheckError] = useState("");
  const [checked, setChecked] = useState(false);
  const [candidate, setCandidate] = useState<CatalogItem | null>(null);
  const [missing, setMissing] = useState(false);
  const [globalAuto, setGlobalAuto] = useState<boolean | null>(null);
  useEffect(() => { setCandidate(null); setChecked(false); setMissing(false); }, [d.version]);
  // Its market dropped it and the official market carries it: the hub offers that version for confirmation (#36381).
  const moved = !!d.upgrade?.moved_from;
  useEffect(() => {
    if (!automatic) return;
    let live = true;
    setGlobalAuto(null);
    void extensionUpgrades(manager).then((auto) => live && setGlobalAuto(auto));
    return () => { live = false; };
  }, [automatic, manager]);
  const check = async () => {
    if (!canCheck || checking || busy) return;
    setChecking(true);
    setCheckError("");
    setChecked(false);
    setMissing(false);
    try {
      const catalog = await getCatalog(undefined, market, true, manager);
      const source = catalog.markets.find((m) => m.id === market);
      if (!source || source.error) throw new Error(t("settings-extensions.market_unavailable"));
      // A renamed extension is in its market under its new ID (#2511).
      const item = catalog.extensions.find((e) => e.market === market && e.id === d.id) ?? catalog.extensions.find((e) => e.market === market && e.rename_from === d.id);
      if (!item) {
        // The details read again say whether it moved to the official market (`moved_from`), which the market's list cannot.
        await onChecked();
        setMissing(true);
        return;
      }
      await onChecked();
      setCandidate(item);
      setChecked(true);
    } catch (error) {
      setCheckError(errorText(error));
    } finally {
      setChecking(false);
    }
  };
  // A version under a new ID is never installed automatically: it waits for the owner's confirmation.
  const renamed = !!candidate && candidate.id !== d.id;
  const u: ExtensionUpgrade | null = d.upgrade || (candidate?.upgradable ? { id: d.id, market, from: candidate.installed || d.version || "", to: candidate.version,
    state: renamed ? "needs_permission" : "available", rename_to: renamed ? candidate.id : undefined } : null);
  const detectedTo = u?.to;
  const detectedState = u?.state;
  const detectedMarket = u?.market;
  const detectedRename = u?.rename_to;
  const detectedFrom = u?.from;
  const detectedId = u?.id;
  useEffect(() => {
    onUpgradeDetected?.(
      detectedId && detectedMarket && detectedTo && detectedState
        ? { id: detectedId, market: detectedMarket, from: detectedFrom ?? "", to: detectedTo, state: detectedState, rename_to: detectedRename }
        : null,
    );
  }, [detectedId, detectedMarket, detectedFrom, detectedTo, detectedState, detectedRename, onUpgradeDetected]);
  const action = u ? upgradeAction(u) || (u.state === "available" ? t("lib-extensions.action_upgrade") : null) : null;
  const note = d.upgrade_note ? upgradeNote(d.upgrade_note) : null;
  const paused = d.auto_upgrade_paused;
  // A reason already in Update status's row stays there: the auto-upgrade row adds one only when it has its own.
  const footer = !automatic ? (canCheck ? reason : null) : paused === "market_removed" ? t("settings-extensions.market_removed") : paused ? t("settings-extensions.upgrade_paused_footer")
    : moved ? t("settings-extensions.upgrade_moved_footer") : t("settings-extensions.upgrade_footer");
  const autoNote = globalAuto === false ? t("settings-extensions.global_upgrade_off") : footer;
  const descriptionId = useId();
  return (
    <div className="divide-y divide-line">
      <Row label={t("settings-extensions.update_status")} hint={!canCheck ? reason : u ? upgradeDetail(u) : checked && candidate?.upgradable === false ? t("settings-extensions.up_to_date") : t("settings-extensions.check_updates_hint")} wrapHint>
        <Button tone="secondary" icon="retry" busy={checking} disabled={busy || !canCheck} onClick={() => void check()}>{t("settings-extensions.check_updates")}</Button>
      </Row>
      {(checkError || (missing && !moved)) && <SettingsHint alert>{checkError || t("settings-extensions.market_extension_missing")}</SettingsHint>}
      {u && (
        <Row label={t("settings-extensions.new_version", { version: u.to })} hint={upgradeDetail(u)} wrapHint>
          {action && <Button tone="secondary" disabled={busy || checking || !canCheck} onClick={() => onUpgrade(u.market, u.rename_to || u.id)}>{action}</Button>}
        </Row>
      )}
      {/* While the manager's master switch is off, the extension's own switch keeps its value but can't be flipped: it applies
          again once the master switch is back on (#1828). */}
      <Row label={t("settings-extensions.auto_upgrade")}>
        <Switch on={d.auto_upgrade ?? false} onChange={onToggle} disabled={busy || checking || !automatic || !!paused || globalAuto === false}
          label={t("settings-extensions.auto_upgrade")} describedBy={autoNote ? descriptionId : undefined} />
      </Row>
      {autoNote && <SettingsHint id={descriptionId} caution={globalAuto === false}>{autoNote}</SettingsHint>}
      {note && d.upgrade_note && <Row label={note} hint={ago(d.upgrade_note.at)} wrapHint />}
      {d.previous_version && <Row label={t("settings-extensions.previous_version")} mono wrapValue>{d.previous_version}</Row>}
    </div>
  );
}

export function Information({ d }: { d: HubExtensionDetail }) {
  const home = safeWebURL(d.homepage, true) ?? "";
  const missing = t("settings-extensions.not_provided");
  const source = d.attached ? t("settings-extensions.source_attached") : d.source === "hub.json" ? t("settings-extensions.source_configured") : d.source === "dev" ? t("settings-extensions.source_development") : sourceText(d.source) || missing;
  const provenance = d.attached ? t("settings-extensions.source_attached") : d.source === "installed" && d.origin && !marketOf(d.origin) ? t("settings-extensions.local_source") : d.origin || missing;
  const outsideMarket = !!d.attached || d.source === "hub.json" || d.source === "dev" || (d.source === "installed" && !marketOf(d.origin));
  const type = extensionTypeText(d.kind);
  return (
    <div className="divide-y divide-line">
      <Row label={t("settings-extensions.version")} mono wrapValue>{d.version || missing}</Row>
      {d.attached?.version && <Row label={t("settings-extensions.reported_version")} mono wrapValue>{d.attached.version}</Row>}
      <Row label={t("settings-extensions.extension_id")} mono wrapValue><span className="select-text">{d.id}</span></Row>
      <Row label={t("settings-extensions.source")} wrapValue>{source}</Row>
      <Row label={t("settings-extensions.extension_type")} wrapValue>{type || missing}</Row>
      <Row label={t("settings-extensions.installed_from")} mono wrapValue><span data-extension-provenance className="min-w-0 break-all select-text">{provenance}</span></Row>
      {d.source === "builtin" && <SettingsHint>{t("settings-extensions.builtin_updates")}</SettingsHint>}
      {outsideMarket && <SettingsHint><span data-extension-source-notice>{t("settings-extensions.source_outside_market")}</span></SettingsHint>}
      {packageDownloads(d.downloads) !== null && <Row label={t("settings-extensions.package_downloads_label")} hint={t("settings-extensions.package_downloads_definition")} wrapHint><span data-extension-downloads>{formatNumber(d.downloads!)}</span></Row>}
      {d.publisher && <Row label={t("settings-extensions.publisher")} wrapValue>{d.publisher}</Row>}
      {(d.tools ?? []).map((x) => <Row key={x.name} label={x.title || x.name} hint={t("settings-extensions.tool_title")}>{toolText(x)}</Row>)}
      {home && <Row label={t("settings-extensions.homepage")}><Button tone="quiet" href={home}>{new URL(home).host}</Button></Row>}
      {(d.warnings ?? []).map((warning) => <Row key={warning} label={t("settings-extensions.warning")} hint={warning} wrapHint />)}
    </div>
  );
}
