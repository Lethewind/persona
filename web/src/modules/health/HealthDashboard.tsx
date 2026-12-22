import { Suspense, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { t } from "../../i18n";
import type { Track } from "../../lib/tracks";
import { Button, IconButton, Loading, Menu, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { lazyPage } from "../../lib/lazy-page";
import { useEscapeClose } from "../../ui/overlay";
import { lazyOverlay } from "../../views/LazyOverlay";
import { HealthItemsAsk, HealthItemsEditor } from "./HealthItems";
import { HealthMemory } from "./HealthMemory";
import { HealthReports } from "./HealthReports";
import type { StrengthDetail } from "./HealthStrengthDashboard";
import { HealthTodayCards } from "./HealthToday";
import type { HealthIntake } from "./useHealthIntake";
import type { HealthItems } from "./useHealthItems";

const HealthDispatchDialog = lazyOverlay(() => import("./HealthDispatchDialog").then((m) => m.HealthDispatchDialog));

const Detail = lazyPage(() => import("./HealthStrengthDashboard").then((m) => m.HealthStrengthDetail), { listed: false });

export function HealthDashboard({ panel, overlay, onClose, trial, enhanced, onSummary, onCoach, items, intake, mid, error, reportsVersion, uploadButton, healthTrack, onTrackChange, pillMid, reload }: {
  panel: RefObject<HTMLElement | null>;
  overlay: boolean;
  onClose: () => void;
  trial: boolean;
  enhanced: boolean;
  onSummary: (summary: string | null) => void;
  onCoach: () => void;
  items: HealthItems;
  intake: HealthIntake;
  mid?: string;
  error: string;
  reportsVersion: number;
  uploadButton: ReactNode;
  healthTrack?: Track;
  onTrackChange?: (track: Track) => void;
  pillMid?: string;
  reload: () => void;
}) {
  const menu = useMenu();
  const [editing, setEditing] = useState(false);
  const [editingDispatch, setEditingDispatch] = useState(false);
  const body = useRef<HTMLDivElement>(null);
  const reportButton = useRef<HTMLButtonElement>(null);
  const reportRequested = useRef(false);
  const [reportsOpen, setReportsOpen] = useState(false);
  const backButton = useRef<HTMLButtonElement>(null);
  const returnTo = useRef<{ focus: Element | null; top: number } | null>(null);
  const [detail, setDetail] = useState<StrengthDetail | null>(null);
  const activeDetail = enhanced ? detail : null;

  function openDetail(page: StrengthDetail) {
    returnTo.current = { focus: document.activeElement, top: body.current?.scrollTop ?? 0 };
    setDetail(page);
  }
  function closeDetail() {
    setDetail(null);
  }
  useEscapeClose(overlay && Boolean(activeDetail), closeDetail);
  useLayoutEffect(() => {
    if (activeDetail) {
      backButton.current?.focus({ preventScroll: true });
      return;
    }
    const previous = returnTo.current;
    returnTo.current = null;
    if (!previous) return;
    if (body.current) body.current.scrollTop = previous.top;
    if (previous.focus instanceof HTMLElement && body.current?.contains(previous.focus)) {
      previous.focus.focus({ preventScroll: true });
    }
  }, [activeDetail]);
  useEffect(() => {
    if (!enhanced) setDetail(null);
  }, [enhanced]);

  function openReports() {
    reportRequested.current = true;
    setReportsOpen(true);
    reportButton.current?.focus();
  }
  useLayoutEffect(() => {
    if (!reportsOpen || !reportRequested.current) return;
    reportRequested.current = false;
    reportButton.current?.focus();
  }, [reportsOpen]);
  useEffect(() => {
    if (!items.state) setEditing(false);
  }, [items.state]);
  useEffect(() => {
    if (!healthTrack?.dispatch_editable) setEditingDispatch(false);
  }, [healthTrack?.dispatch_editable]);
  const menuItems = [
    ...(items.enabled ? [{ key: "items", label: t("health.items_edit"), disabled: !items.state, onSelect: () => setEditing(true) }] : []),
    ...(healthTrack?.dispatch_editable ? [{ key: "model", label: t("health.dispatch_edit"), onSelect: () => setEditingDispatch(true) }] : []),
    { key: "refresh", label: t("health.refresh"), onSelect: reload },
  ];

  const manage = (
    <>
      <Button tone="quiet" icon="gear" className={enhanced ? "health-dashboard-action" : undefined}
        expanded={enhanced ? Boolean(menu.anchor) : undefined} onClick={menu.open}>{t("health.manage")}</Button>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" items={menuItems} />}
    </>
  );
  return (
    <aside
      id="health-dashboard"
      className="health-dashboard"
      ref={panel}
      role={overlay ? "dialog" : undefined}
      aria-modal={overlay || undefined}
      aria-labelledby="health-dashboard-heading"
      tabIndex={overlay ? -1 : undefined}
    >
      <header className="health-dashboard-header">
        {activeDetail && <IconButton icon="chevronLeft" size={44} label={t("health.dashboard_back")} buttonRef={backButton} onClick={closeDetail} />}
        <h2 id="health-dashboard-heading">{activeDetail?.title || t("health.dashboard")}</h2>
        {enhanced && !activeDetail && manage}
        <IconButton icon="x" size={enhanced ? 44 : undefined} label={t("health.close_dashboard")} onClick={onClose} />
      </header>
      <div className="health-dashboard-body" ref={body} hidden={Boolean(activeDetail)}>
        {items.enabled && items.ask && <HealthItemsAsk items={items} />}
        {items.enabled && !items.ask && items.shown?.length === 0 && (
          // nothing added: say so where Today goes, with the editor one press away (#36574)
          <section className="mb-7 flex flex-col items-center rounded-card bg-surface px-4 py-5 text-center shadow-card" data-testid="health-items-none">
            <h3 className="text-meta font-medium text-ink">{t("health.items_none")}</h3>
            <Button className="mt-3" icon="sliders" onClick={() => setEditing(true)}>{t("health.items_edit")}</Button>
          </section>
        )}
        <HealthTodayCards workspace compact={enhanced} intake={intake} items={items.enabled ? { kinds: items.shown, error: items.error, reload: items.reload } : undefined}
          dashboard={trial ? { onSummary, onOpen: openDetail, onReports: openReports, onCoach } : undefined} />
        <section className="health-resources">
          <Disclosure title={t("health.reports")} button={reportButton} expanded={reportsOpen} onExpanded={setReportsOpen}>
            {uploadButton}
            <HealthReports mid={mid} unavailable={error} version={reportsVersion} />
          </Disclosure>
          <Disclosure title={t("health.memory")}>
            <HealthMemory />
          </Disclosure>
          <Disclosure title={t("health.sources_privacy")}>
            <div className="health-privacy">
              <dl>
                <dt>{t("health.source_phone")}</dt><dd>{t("health.source_phone_body")}</dd>
                <dt>{t("health.source_write")}</dt><dd>{t("health.source_write_body")}</dd>
                <dt>{t("health.source_upload")}</dt><dd>{t("health.source_upload_body")}</dd>
              </dl>
              <ul>
                <li>{t("health.privacy_separate")}</li>
                <li>{t("health.privacy_memory")}</li>
                <li>{t("health.privacy_where")}</li>
                <li>{t("health.privacy_doctor")}</li>
              </ul>
            </div>
          </Disclosure>
        </section>
        {!enhanced && <div className="health-management">{manage}</div>}
      </div>
      {activeDetail && (
        <div className="health-dashboard-body" data-health-detail>
          <Suspense fallback={<Loading />}><Detail page={activeDetail} onClose={closeDetail} /></Suspense>
        </div>
      )}
      {items.enabled && items.state && <HealthItemsEditor items={items} open={editing} onClose={() => setEditing(false)} />}
      {healthTrack?.dispatch_editable && editingDispatch && (
        <HealthDispatchDialog open={editingDispatch} track={healthTrack} mid={pillMid} onTrackChange={onTrackChange} onClose={() => setEditingDispatch(false)} />
      )}
    </aside>
  );
}

/** Mount private resources only when requested, and keep their state while the workspace is open. */
function Disclosure({ title, children, button, expanded, onExpanded }: {
  title: string; children: ReactNode; button?: RefObject<HTMLButtonElement | null>;
  expanded?: boolean; onExpanded?: (open: boolean) => void;
}) {
  const id = useId();
  const [local, setOpen] = useState(false);
  const open = expanded ?? local;
  const [visited, setVisited] = useState(false);
  useEffect(() => {
    if (open) setVisited(true);
  }, [open]);
  return (
    <div>
      <button type="button" className="health-disclosure" ref={button} aria-expanded={open} aria-controls={id} onClick={() => {
        (onExpanded ?? setOpen)(!open);
      }}>
        <span>{title}</span>
        <Icon name={open ? "chevron" : "chevronRight"} size={14} />
      </button>
      <div className="health-resource-content" id={id} hidden={!open}>{(visited || open) && children}</div>
    </div>
  );
}
