// Desktop hover preview for a hand-off card (progressive disclosure): a fine pointer resting on the card for 300 ms
// shows where the Agent runs, its model, working folder and latest activity. Loaded lazily on the first hover so the
// first-screen bundle stays lean; touch never opens it.
import { useEffect, useId, useLayoutEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { resolveHostingEngine, type CodingAgentAvatarSession } from "../../lib/coding-agent-avatar";
import { parseRolePipelineStageKind, type RolePipelineSummary } from "../../lib/task-core-wire";
import { modelChipLabel } from "../../lib/task-more";
import { replyModelName } from "../../lib/model-change";
import { plainMarkdown } from "../../lib/plain-markdown";
import { baseName, sessionPreview, shortPath } from "../../lib/format";
import { subscribeRoute } from "../../lib/router";
import { stateName } from "../../lib/state-labels";
import type { Machine, Session, StatusMarkState } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { CodingAgentAvatar, type CodingAgentAvatarStatus } from "../../ui/CodingAgentAvatar";
import { isContextKey } from "../../ui/menu-model";
import { NAV_RAIL_METRICS } from "../../ui/nav-rail-metrics";
import { StatusMark } from "../../ui/StatusMark";
import { progressOf } from "./Tasks";
import { rolePipelineEffectiveState } from "./role-pipeline-open";

export interface HandoffHoverData {
  title: string;
  agentTitle?: string;
  roleName?: string;
  agentName?: string;
  deviceName?: string;
  deviceOffline?: boolean;
  rerouteFrom?: string;
  rerouteReason?: string;
  word?: string;
  state: StatusMarkState;
  avatarStatus?: CodingAgentAvatarStatus;
  session?: Session;
  avatar?: CodingAgentAvatarSession;
  machine?: Machine;
  cwd: string;
  detail?: string;
  pipeline?: RolePipelineSummary;
  opensAgent: boolean;
  interactive: boolean;
}

const { previewGap: gap, previewWidth } = NAV_RAIL_METRICS;

/** Plain-language stage route and progress for a pipeline card's hover preview (never raw handles). */
function pipelineProgressText(pipeline: RolePipelineSummary): string | undefined {
  const stages = pipeline.stages ?? [];
  if (!stages.length) return undefined;
  const kindKey = (raw: string) => {
    const parsed = parseRolePipelineStageKind(raw);
    return typeof parsed === "string" ? `role-pipeline.kind_${parsed}` : "role-pipeline.kind_custom";
  };
  const route = stages.slice(0, 6).map((stage) => t(kindKey(stage.kind))).join(" → ");
  const total = pipeline.total || stages.length;
  const step = Math.min(total, Math.max(1, pipeline.current + 1));
  return `${route} · ${t("role-pipeline.receipt_stage_ratio", { current: step, total })}`;
}

function Section({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="mt-3">
      <p className="text-submeta font-medium text-ink-3">{label}</p>
      <div className="mt-0.5 text-meta leading-snug text-ink-2">{children}</div>
    </div>
  );
}

export default function HandoffHoverCard({ anchor, data, onClose }: { anchor: HTMLElement; data: HandoffHoverData; onClose: () => void }) {
  const id = useId();
  const panel = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    const card = panel.current;
    if (!card) return;
    const place = () => {
      const box = anchor.getBoundingClientRect();
      if (!anchor.isConnected || !box.height || anchor.closest("[inert]")) return onClose();
      const screenW = document.documentElement.clientWidth || window.innerWidth;
      const screenH = document.documentElement.clientHeight || window.innerHeight;
      const width = Math.min(previewWidth, screenW - gap * 2);
      const right = box.right + gap;
      const left = right + width + gap <= screenW ? right : Math.max(gap, box.left - gap - width);
      card.style.width = `${width}px`;
      card.style.maxHeight = `${screenH - gap * 2}px`;
      card.style.left = `${left}px`;
      card.style.top = `${Math.max(gap, Math.min(box.top, screenH - card.offsetHeight - gap))}px`;
    };
    place();
    const previous = anchor.getAttribute("aria-describedby");
    const description = previous ? `${previous} ${id}` : id;
    anchor.setAttribute("aria-describedby", description);
    const resize = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    resize?.observe(card);
    resize?.observe(anchor);
    return () => {
      resize?.disconnect();
      if (anchor.getAttribute("aria-describedby") !== description) return;
      if (previous) anchor.setAttribute("aria-describedby", previous);
      else anchor.removeAttribute("aria-describedby");
    };
  }, [anchor, id, onClose]);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    const capture = { capture: true, signal };
    for (const event of ["pointerdown", "click", "contextmenu"]) window.addEventListener(event, onClose, capture);
    window.addEventListener("scroll", onClose, capture);
    window.addEventListener("resize", onClose, { signal });
    window.addEventListener("keydown", (event) => {
      if (event.key === "Escape" || isContextKey(event)) onClose();
    }, capture);
    const unroute = subscribeRoute(onClose);
    const media = window.matchMedia?.("(hover: hover) and (pointer: fine)");
    media?.addEventListener?.("change", onClose, { signal });
    return () => {
      controller.abort();
      unroute();
    };
  }, [onClose]);

  const engine = data.avatar ? resolveHostingEngine(data.avatar, data.machine)?.name : undefined;
  const rawModel = data.session?.model?.trim();
  const modelLabel = rawModel ? (modelChipLabel(rawModel) || replyModelName(rawModel)) : "";
  const progress = progressOf(data.session);
  const preview = data.session ? plainMarkdown(sessionPreview(data.session)) : "";
  const activity = progress?.text?.trim() || preview;
  const cwd = data.cwd;
  const folder = cwd ? baseName(cwd) : "";
  const shortCwd = cwd ? shortPath(cwd) : "";
  const statusWord = data.word || stateName(data.state);
  const pipeline = data.pipeline;
  const pipelineBlockedReason = pipeline && rolePipelineEffectiveState(pipeline) === "blocked" ? pipeline.human_reason?.trim() : undefined;
  const shownDetail = pipelineBlockedReason || data.detail || (pipeline ? pipelineProgressText(pipeline) : undefined);

  const envItems: React.ReactNode[] = [];
  if (data.deviceName) {
    envItems.push(
      <span key="device" data-handoff-hover-device className="inline-flex items-center gap-1.5">
        <span aria-hidden className={cx("size-1.5 rounded-full", data.deviceOffline ? "bg-ink-3" : "bg-green")} />
        <span className="text-ink">{data.deviceName}</span>
        <span aria-hidden className="text-ink-3">·</span>
        <span className="text-ink-3">{t(data.deviceOffline ? "assistant-tasks.card_preview_offline" : "assistant-tasks.card_preview_online")}</span>
      </span>,
    );
  }
  if (data.roleName) envItems.push(<span key="role" data-handoff-hover-role className="rounded-chip bg-field px-1.5 text-label font-medium text-ink-2">{data.roleName}</span>);
  if (data.agentName) envItems.push(<span key="agent">{data.agentName}</span>);
  if (engine) envItems.push(<span key="engine">{engine}</span>);

  return createPortal(
    <div
      ref={panel}
      id={id}
      role="tooltip"
      data-handoff-hover-card
      className="pointer-events-none fixed z-40 overflow-hidden rounded-nav-preview border border-line bg-surface p-4 text-left shadow-nav-preview"
    >
      <div className="flex items-start gap-2.5">
        {data.avatar ? (
          <CodingAgentAvatar session={data.avatar} size={28} ring="surface" status={data.avatarStatus ?? { state: data.state }} machine={data.machine} decorative />
        ) : (
          <span data-handoff-hover-mark className="flex size-7 shrink-0 items-center justify-center">
            <StatusMark state={data.state} size="sm" label={false} />
          </span>
        )}
        <div className="flex min-w-0 flex-1 items-start gap-2">
          <p className="wrap-anywhere min-w-0 flex-1 text-meta font-semibold leading-snug text-ink">{data.title}</p>
          <span data-handoff-hover-state={data.state} className="flex shrink-0 items-center gap-1 rounded-full bg-hover px-2 py-0.5 text-label text-ink-2">
            <span className="whitespace-nowrap">{statusWord}</span>
          </span>
        </div>
      </div>

      {shownDetail && (
        <p data-handoff-hover-detail className={cx("mt-2 text-meta leading-snug wrap-anywhere", pipelineBlockedReason ? "text-orange" : data.state === "error" ? "text-red" : "text-ink-2")}>{shownDetail}</p>
      )}

      {envItems.length > 0 && (
        <Section label={t("assistant-tasks.card_preview_device")}>
          <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
            {envItems.map((item, i) => (
              <span key={i} className="inline-flex items-center whitespace-nowrap">{item}</span>
            ))}
          </span>
          {data.rerouteFrom && (
            <p data-handoff-hover-reroute className="mt-1 text-label leading-snug text-ink-3 wrap-anywhere">
              {data.rerouteReason || t("assistant-tasks.card_preview_rerouted_from", { from: data.rerouteFrom })}
            </p>
          )}
        </Section>
      )}

      {modelLabel && <Section label={t("assistant-tasks.card_preview_model")}><span data-handoff-hover-model>{modelLabel}</span></Section>}

      {cwd && (
        <Section label={t("assistant-tasks.card_preview_workspace")}>
          <span data-handoff-hover-workspace className="wrap-anywhere">
            <span className="font-medium text-ink">{folder}</span>
            {shortCwd && shortCwd !== folder && <span className="text-ink-3"> {shortCwd}</span>}
          </span>
        </Section>
      )}

      {activity && (
        <Section label={t("assistant-tasks.card_preview_activity")}>
          <p data-handoff-hover-activity className="line-clamp-3 wrap-anywhere">{activity}</p>
          {progress?.for && <p className="mt-0.5 text-submeta text-ink-3">{progress.for}</p>}
        </Section>
      )}

      {data.interactive && (
        <p data-handoff-hover-hint className="mt-3 border-t border-line pt-2.5 text-submeta leading-snug text-ink-3">
          {t(data.opensAgent ? "assistant-tasks.card_preview_open_agent" : "assistant-tasks.card_preview_open_task")}
        </p>
      )}
    </div>,
    document.body,
  );
}
