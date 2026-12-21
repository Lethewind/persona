// Everyday plain-language watch list inside /routines (docs/design/DESIGN_SYSTEM.md "Watching for you", #21594).
// Stays inside the lazy Routines chunk so FIRST_SCREEN_BUDGET adds zero bytes.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { listViewCache } from "../../lib/list-view-cache";
import { defaultKnown, messageManager, sameManager } from "../../lib/manager-choice";
import { isResumed } from "../../lib/reconnect";
import { onHubEvent } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import {
  computeWatchCounts,
  watchActionLabel,
  watchLastMatchedLine,
  watchLifecycleLabel,
  watchMatchLine,
  watchStatusLabel,
  type ExternalWatchCounts,
  type ExternalWatchListResponse,
  type ExternalWatchStatus,
  type ExternalWatchView,
} from "../../lib/watches";
import { Button, cx, Dialog, IconButton, Menu, toast } from "../../ui/atoms";
import type { IconName } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { Pill } from "../settings/SettingsParts";
import { IconTile, SectionTitle } from "./parts";
import { projectSchedulesAutomationToolbar, SCHEDULES_REMOVE_WATCH } from "./schedules-automation-placements";

interface WatchesSnapshot {
  watches: ExternalWatchView[];
  counts: ExternalWatchCounts;
}

const watchViews = listViewCache<WatchesSnapshot>();

function watchIcon(source: string): IconName {
  switch (source) {
    case "mail":
      return "mail";
    case "lark":
      return "chat";
    case "github":
      return "git";
    case "subscription":
      return "bell";
    default:
      return "eye";
  }
}

function statusPillTone(status: ExternalWatchView["status"]): "green" | "accent" | undefined {
  if (status === "active") return "green";
  if (status === "completed") return "accent";
  return undefined;
}

function tileTone(status: ExternalWatchView["status"]): "accent" | "green" | "muted" {
  if (status === "active") return "accent";
  if (status === "completed") return "green";
  return "muted";
}

export function ExternalWatchesSection({
  viewKey,
  cacheAllowed = true,
  originManager,
  readOptions,
  current,
  now,
  refreshSignal,
}: {
  viewKey: string;
  cacheAllowed?: boolean;
  originManager: string;
  readOptions?: Parameters<typeof api>[1];
  current: () => boolean;
  now: Date;
  refreshSignal: number;
}) {
  const [snapshot, setSnapshot] = useState<WatchesSnapshot | null>(() => (cacheAllowed ? watchViews.read(viewKey) : undefined) ?? null);
  const [unsupported, setUnsupported] = useState(false);
  const [error, setError] = useState("");
  const [busyIds, setBusyIds] = useState<Record<string, boolean>>({});
  const [deleting, setDeleting] = useState<{ watch: ExternalWatchView; busy: boolean; error: string } | null>(null);
  const [watchMenu, setWatchMenu] = useState<{ watch: ExternalWatchView; anchor: HTMLElement } | null>(null);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const removeWatchVis = useMemo(
    () => projectSchedulesAutomationToolbar(publicPlacements, narrow ? "compact" : "regular").visibility[SCHEDULES_REMOVE_WATCH],
    [publicPlacements, narrow],
  );
  const seq = useRef(0);

  const load = useCallback(() => {
    if (!current()) return;
    const mine = ++seq.current;
    void api<ExternalWatchListResponse>("/assistant/watches", readOptions).then(
      (reply) => {
        if (mine !== seq.current || !current()) return;
        const watches = Array.isArray(reply.watches) ? reply.watches : [];
        const next: WatchesSnapshot = { watches, counts: computeWatchCounts(watches, reply.counts) };
        if (cacheAllowed) watchViews.keep(viewKey, next);
        setSnapshot(next);
        setUnsupported(false);
        setError("");
      },
      (err) => {
        if (mine !== seq.current || !current()) return;
        if (err instanceof ApiError && err.status === 404) {
          setUnsupported(true);
          setError("");
          return;
        }
        setError(errorText(err));
      },
    );
  }, [cacheAllowed, current, readOptions, viewKey]);

  useEffect(() => {
    void load();
  }, [load, refreshSignal]);

  useEffect(() => {
    let timer: number | undefined;
    const scheduleReload = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => void load(), 250);
    };
    const offWatch = onHubEvent("assistant_watches", (msg) => {
      if (!defaultKnown() || sameManager(messageManager(msg), originManager)) scheduleReload();
    });
    const offHello = onHubEvent("hello", (msg) => {
      if (!isResumed(msg)) scheduleReload();
    });
    return () => {
      offWatch();
      offHello();
      clearTimeout(timer);
    };
  }, [load, originManager]);

  const applyConfirmed = useCallback((update: (watches: ExternalWatchView[]) => ExternalWatchView[]) => {
    if (!current()) return;
    setSnapshot((prev) => {
      const nextWatches = update(prev?.watches ?? []);
      const next: WatchesSnapshot = { watches: nextWatches, counts: computeWatchCounts(nextWatches) };
      if (cacheAllowed) watchViews.keep(viewKey, next);
      return next;
    });
  }, [cacheAllowed, current, viewKey]);

  const toggleStatus = async (watch: ExternalWatchView) => {
    if (!current() || busyIds[watch.id]) return;
    const pausing = watch.status === "active";
    const nextStatus: ExternalWatchStatus = pausing ? "paused" : "active";
    const previous = watch;
    setBusyIds((prev) => ({ ...prev, [watch.id]: true }));
    setSnapshot((prev) => {
      if (!prev) return prev;
      const watches = prev.watches.map((item) => (item.id === watch.id ? { ...item, status: nextStatus } : item));
      return { watches, counts: computeWatchCounts(watches) };
    });
    seq.current++;
    try {
      const action = pausing ? "pause" : "resume";
      const reply = await api<{ watch: ExternalWatchView }>(`/assistant/watches/${enc(watch.id)}/${action}`, {
        ...readOptions,
        method: "POST",
        json: {},
      });
      if (!current()) return;
      if (reply.watch?.id === watch.id) {
        applyConfirmed((list) => list.map((item) => (item.id === watch.id ? reply.watch : item)));
      }
      toast(t(pausing ? "assistant-watches.paused_toast" : "assistant-watches.resumed_toast", { title: watch.title }), "ok");
    } catch (err) {
      if (!current()) return;
      setSnapshot((prev) => {
        if (!prev) return prev;
        const watches = prev.watches.map((item) => (item.id === watch.id ? previous : item));
        return { watches, counts: computeWatchCounts(watches) };
      });
      if (err instanceof ApiError && err.status === 409 && err.code === "watch_already_completed") {
        toast(t("assistant-watches.already_completed"), "error");
      } else {
        toast(errorText(err), "error");
      }
      void load();
    } finally {
      if (current()) {
        setBusyIds((prev) => {
          const next = { ...prev };
          delete next[watch.id];
          return next;
        });
      }
    }
  };

  const confirmDelete = async () => {
    if (!deleting || deleting.busy || !current()) return;
    const target = deleting.watch;
    setDeleting({ watch: target, busy: true, error: "" });
    seq.current++;
    try {
      await api(`/assistant/watches/${enc(target.id)}`, {
        ...readOptions,
        method: "DELETE",
      });
      if (!current()) return;
      applyConfirmed((list) => list.filter((item) => item.id !== target.id));
      setDeleting(null);
      toast(t("assistant-watches.deleted", { title: target.title }), "ok");
    } catch (err) {
      if (!current()) return;
      setDeleting({ watch: target, busy: false, error: errorText(err) });
    }
  };

  const sectionRef = useRef<HTMLElement>(null);
  const scrolledToHash = useRef(false);
  useEffect(() => {
    if (scrolledToHash.current || location.hash !== "#watches" || !sectionRef.current) return;
    scrolledToHash.current = true;
    sectionRef.current.scrollIntoView?.({ block: "start" });
  }, [snapshot, error]);

  if (unsupported) return null;
  // Wait quietly until the first response resolves so revisiting /routines never flashes Loading.
  if (snapshot === null && !error) return null;

  const watches = snapshot?.watches ?? [];
  const counts = snapshot?.counts ?? computeWatchCounts(watches);
  const countParts: string[] = [];
  if (counts.active > 0) countParts.push(t("assistant-watches.active_count", { count: counts.active }));
  if (counts.paused > 0) countParts.push(t("assistant-watches.paused_count", { count: counts.paused }));

  return (
    <section ref={sectionRef} id="watches" data-assistant-watches="" className="mb-6">
      <SectionTitle
        right={
          countParts.length > 0 ? (
            <span className="text-submeta text-ink-3 tabular-nums">{countParts.join(" · ")}</span>
          ) : undefined
        }
      >
        {t("assistant-watches.title")}
      </SectionTitle>

      {error && (
        <div className="mb-3 flex items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card">
          <p role="alert" className="min-w-0 flex-1 break-words text-label text-red">
            {t("assistant-watches.load_failed", { error })}
          </p>
          {/* retries failed external watches load */}
          <Button tone="secondary" icon="retry" onClick={() => void load()}>
            {t("assistant-watches.retry")}
          </Button>
        </div>
      )}

      {snapshot !== null && watches.length === 0 && (
        <div className="rounded-card bg-surface px-4 py-6 text-center shadow-card">
          <p className="text-meta font-medium text-ink">{t("assistant-watches.empty_title")}</p>
          <p className="mt-1 text-label leading-relaxed text-ink-3">{t("assistant-watches.empty_body")}</p>
        </div>
      )}

      {watches.length > 0 && (
        <>
          <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
            {watches.map((watch) => {
              const busy = !!busyIds[watch.id];
              const isPaused = watch.status === "paused";
              const isCompleted = watch.status === "completed";
              const toggleText = watch.status === "active"
                ? t("assistant-watches.pause")
                : isCompleted
                  ? t("assistant-watches.watch_again")
                  : t("assistant-watches.resume");
              const toggleAria = watch.status === "active"
                ? t("assistant-watches.pause_label", { title: watch.title })
                : t("assistant-watches.resume_label", { title: watch.title });
              return (
                <article
                  key={watch.id}
                  data-watch-row=""
                  className="flex items-start gap-3 px-4 py-3 transition-colors hover:bg-hover focus-within:bg-hover"
                >
                  <span className={cx("mt-0.5", isPaused && "opacity-60")}>
                    <IconTile icon={watchIcon(watch.source)} tone={tileTone(watch.status)} />
                  </span>
                  <div className={cx("min-w-0 flex-1", isPaused && "opacity-75")}>
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                      <span className="truncate text-meta font-medium text-ink">{watch.title}</span>
                      <Pill tone={statusPillTone(watch.status)}>{watchStatusLabel(watch)}</Pill>
                      {watch.space_label && <Pill>{watch.space_label}</Pill>}
                    </div>
                    <div className="mt-0.5 break-words text-label text-ink-2">{watchMatchLine(watch)}</div>
                    <div className="mt-0.5 break-words text-submeta text-ink-3">
                      {watchActionLabel(watch)} · {watchLifecycleLabel(watch)}
                    </div>
                    {watch.instruction && (
                      <div className="mt-0.5 truncate text-submeta text-ink-3">{watch.instruction}</div>
                    )}
                    <div className="mt-0.5 text-submeta text-ink-3 tabular-nums">
                      {watchLastMatchedLine(watch, now)}
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-1.5">
                    {/* host-owned watch pause/resume status control */}
                    <Button
                      size="sm"
                      tone="secondary"
                      icon={watch.status === "active" ? "pause" : "play"}
                      busy={busy}
                      disabled={busy || !!deleting}
                      aria-label={toggleAria}
                      className="whitespace-nowrap"
                      onClick={() => void toggleStatus(watch)}
                    >
                      {toggleText}
                    </Button>
                    {removeWatchVis === "pinned" && (
                      <span data-ui-placement={SCHEDULES_REMOVE_WATCH} className="inline-flex">
                        {/* projected remove-watch action */}
                        <IconButton
                          icon="trash"
                          label={t("assistant-watches.delete_label", { title: watch.title })}
                          disabled={busy || !!deleting}
                          onClick={() => setDeleting({ watch, busy: false, error: "" })}
                        />
                      </span>
                    )}
                    {removeWatchVis === "more" && (
                      /* overflow menu trigger for tucked remove-watch action */
                      <IconButton
                        icon="more"
                        label={t("assistant-watches.delete_label", { title: watch.title })}
                        disabled={busy || !!deleting}
                        active={watchMenu?.watch.id === watch.id}
                        onClick={(event) => setWatchMenu((cur) => (cur?.watch.id === watch.id ? null : { watch, anchor: event.currentTarget }))}
                      />
                    )}
                  </div>
                </article>
              );
            })}
          </div>
          <p className="mt-1.5 px-1 text-submeta leading-relaxed text-ink-3">{t("assistant-watches.footer")}</p>
        </>
      )}

      {removeWatchVis === "more" && watchMenu && (
        /* overflow menu for projected remove-watch action */
        <Menu
          anchor={watchMenu.anchor}
          onClose={() => setWatchMenu(null)}
          align="right"
          items={[
            // overflow row for projected remove-watch action
            {
              key: "remove-watch",
              label: t("assistant-watches.delete_confirm"),
              icon: "trash",
              danger: true,
              onSelect: () => setDeleting({ watch: watchMenu.watch, busy: false, error: "" }),
            },
          ]}
        />
      )}

      <Dialog
        open={!!deleting}
        onClose={() => { if (!deleting?.busy) setDeleting(null); }}
        title={t("assistant-watches.delete_title")}
        footer={
          <>
            {/* cancels the watch deletion confirmation dialog */}
            <Button
              className="min-h-11 whitespace-nowrap"
              disabled={deleting?.busy}
              onClick={() => setDeleting(null)}
            >
              {t("common.cancel")}
            </Button>
            {/* confirms watch deletion inside the confirmation dialog */}
            <Button
              className="min-h-11 whitespace-nowrap"
              tone="danger"
              busy={deleting?.busy}
              onClick={() => void confirmDelete()}
            >
              {t("assistant-watches.delete_confirm")}
            </Button>
          </>
        }
      >
        {deleting && (
          <div className="space-y-3 break-words text-meta text-ink">
            <p>{t("assistant-watches.delete_body", { title: deleting.watch.title })}</p>
            <p className="text-label text-ink-2">{watchMatchLine(deleting.watch)}</p>
            {deleting.error && (
              <p role="alert" className="text-label text-red">{deleting.error}</p>
            )}
          </div>
        )}
      </Dialog>
    </section>
  );
}
