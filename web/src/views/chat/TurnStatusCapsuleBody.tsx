import { useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { BUSY_MOTION } from "../../lib/busy-motion";
import { liveActivity } from "../../lib/live-action";
import { useStore } from "../../lib/store";
import { resolveTurnLoadingIcon, useTurnLoadingIcon, useTurnLoadingSurface, type TurnLoadingIcon } from "../../lib/turn-loading-style";
import { workDuration } from "../../lib/work-groups";
import { cx, PixelGrid, ShimmerBand, Spinner, useNow } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { prefersReducedMotion } from "../../ui/stream/motion";
import { t } from "../../i18n";
import { usePersona } from "../assistant/Persona";
import { PackagePersonaDot } from "../assistant/PersonaFaces";
import { LiveClockContext } from "./chat-context";
import type { TurnCapsuleMode, TurnCapsulePhase, TurnStatusCapsuleProps } from "./TurnStatusCapsule";
import "./turn-capsule.css";

export { liveToolLabel } from "../../lib/live-action";

function PersonaDotLeading({ working }: { working: boolean }) {
  const current = usePersona();
  return <PackagePersonaDot size={20} state={working ? "working" : "thinking"} persona={current?.info ?? null} current />;
}

/** Living left indicator for turn transport and active work, customizable in Settings › Appearance. */
export function TurnStatusLeading({ mode, phase, icon = "auto" }: { mode: TurnCapsuleMode; phase: TurnCapsulePhase; icon?: TurnLoadingIcon }) {
  const resolved = resolveTurnLoadingIcon(icon, mode);
  const working = phase === "working";
  const haloTone = working ? "warm" : "neutral";

  if (resolved === "persona") {
    return (
      <span className="relative inline-flex size-5 shrink-0 items-center justify-center" aria-hidden="true">
        <span className={cx("turn-mochi-halo pointer-events-none absolute rounded-full", BUSY_MOTION)} data-tone={haloTone} />
        <span className="relative inline-flex size-5 items-center justify-center">
          <PersonaDotLeading working={working} />
        </span>
      </span>
    );
  }

  return (
    <span className="inline-flex size-3.5 shrink-0 items-center justify-center text-ink-3" aria-hidden="true">
      {resolved === "ring" ? <Spinner size={14} />
        : resolved === "grid" ? <PixelGrid className="turn-grid-mark" />
          : resolved === "pulse" ? (
            <span className="relative inline-flex size-3.5 items-center justify-center">
              <span className={cx("turn-mochi-halo turn-pulse-halo pointer-events-none absolute rounded-full", BUSY_MOTION)} data-tone={haloTone} />
              <span className={cx("turn-pulse-orb relative size-[7px] rounded-full", BUSY_MOTION)} data-working={working ? "true" : undefined} />
            </span>
          ) : working ? <StatusMark state="working" size="sm" label={false} />
            : phase === "processing" ? <Spinner size={14} />
              : <span className={cx("turn-prep-dot size-1.5 rounded-full bg-ink-3", BUSY_MOTION)} />}
    </span>
  );
}

/** Masked vertical blur-roll label keeping active text in flex flow so natural width never clips prematurely. */
export function TurnStatusVerb({ label, shimmer = true, className }: { label: string; shimmer?: boolean; className?: string }) {
  const [verb, setVerb] = useState<{ current: string; outgoing: string | null; seq: number }>({ current: label, outgoing: null, seq: 0 });
  const boxRef = useRef<HTMLSpanElement>(null);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    if (label === verb.current) return;
    if (timerRef.current !== null) clearTimeout(timerRef.current);
    const el = boxRef.current;
    if (prefersReducedMotion() || !el || !(el.getBoundingClientRect().width > 0 || el.scrollWidth > 0)) {
      timerRef.current = null;
      setVerb((p) => ({ current: label, outgoing: null, seq: p.seq }));
      return;
    }
    setVerb((p) => ({ current: label, outgoing: p.current, seq: p.seq + 1 }));
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      setVerb((p) => ({ ...p, outgoing: null }));
    }, 220);
  }, [label, verb.current]);

  useEffect(() => () => {
    if (timerRef.current !== null) clearTimeout(timerRef.current);
  }, []);

  const tone = cx("turn-capsule-line block h-[1lh] max-w-full truncate text-[length:var(--chat-secondary)] font-medium text-tool-ink", shimmer && "chat-shimmer", className);
  return (
    <span ref={boxRef} className="turn-verb-box" data-rolling={verb.outgoing !== null ? "true" : undefined}>
      {verb.outgoing !== null && (
        <span key={`o${verb.seq}`} aria-hidden="true" className={cx(tone, "turn-verb-exit pointer-events-none absolute top-0 left-0")}>{verb.outgoing}{shimmer && <ShimmerBand text={verb.outgoing} />}</span>
      )}
      <span key={`i${verb.seq}`} className={cx(tone, verb.seq > 0 && "turn-verb-enter")}>{verb.current}{shimmer && <ShimmerBand text={verb.current} />}</span>
    </span>
  );
}

const progressClass = "turn-capsule-line h-[1lh] shrink-0 whitespace-nowrap text-label text-tool-ink tabular-nums";

/** The dock yields its foreground clock as soon as this turn's clock is on screen. */
function Elapsed({ since }: { since: number }) {
  const now = useNow(1000, useStore((s) => s.conn === "online"));
  const count = useContext(LiveClockContext);
  useLayoutEffect(() => {
    count?.(1);
    return () => count?.(-1);
  }, [count]);
  const seconds = Math.max(0, Math.floor((now - since) / 1000));
  return <span data-work-elapsed className={progressClass}>{workDuration(seconds * 1000, { minimumSeconds: 0 })}</span>;
}

/** Full turn status capsule loaded lazily off the first screen via TurnStatusCapsule. */
export function TurnStatusCapsuleBody({
  mode, phase, label, tone = phase === "working" ? "warm" : "neutral", shimmer = true, meta, metaDivider = false, metaOpen = Boolean(meta),
  metaYields = false, disclosure, trailing, opens = false, open = false, onClick, title, liveGroup, breathSignal = 0, iconOverride, surfaceOverride, className,
}: TurnStatusCapsuleProps) {
  const storedIcon = useTurnLoadingIcon();
  const storedSurface = useTurnLoadingSurface();
  const icon = iconOverride ?? storedIcon;
  const surface = surfaceOverride ?? storedSurface;
  const resolved = resolveTurnLoadingIcon(icon, mode);
  const activity = useMemo(() => liveGroup && liveActivity(liveGroup, label), [liveGroup, label]);
  const displayLabel = activity?.label ?? label;
  const signal = activity?.calls ?? breathSignal;
  const completed = activity?.completed ?? 0;
  const since = liveGroup?.startedAt;
  const timed = since !== undefined && since > 0;
  const showMeta = metaOpen || timed || completed > 0;
  const [breathing, setBreathing] = useState(false);
  const lastSignal = useRef(signal);

  useEffect(() => {
    const prev = lastSignal.current;
    lastSignal.current = signal;
    if (surface === "plain") {
      setBreathing(false);
      return;
    }
    if (signal > prev) {
      setBreathing(true);
      const t = window.setTimeout(() => setBreathing(false), 700);
      return () => {
        clearTimeout(t);
        setBreathing(false);
      };
    }
  }, [signal, surface]);

  const plain = surface === "plain";
  const interactive = onClick !== undefined;
  const attrs = {
    "data-mode": mode,
    "data-surface": surface,
    "data-lead": resolved === "persona" ? "avatar" : "mark",
    "data-tone": surface === "glow" && tone === "warm" ? "warm" : "neutral",
    "data-expandable": opens && interactive ? "true" : "false",
    className: cx("turn-capsule relative inline-flex w-fit max-w-full items-center rounded-full text-left select-none", opens && interactive && "cursor-pointer", breathing && "turn-pill-breath", className),
  };

  const inner = (
    <>
      <span className={cx("inline-flex shrink-0 items-center", plain ? "mr-1.5" : "mr-2")}>
        <TurnStatusLeading mode={mode} phase={phase} icon={icon} />
      </span>
      <TurnStatusVerb label={displayLabel} shimmer={shimmer} />
      {(meta !== undefined || timed || completed > 0) && (
        <span className={cx("turn-slot-h", plain ? "ml-1.5" : "ml-2")} data-slot="meta" data-open={showMeta ? "true" : "false"} data-yield={metaYields ? "narrow" : undefined} aria-hidden={!showMeta || undefined}>
          <span className={cx("flex min-w-0 items-center overflow-hidden", plain ? "gap-1.5" : "gap-2")}>
            {metaDivider && (plain
              ? <span aria-hidden="true" className="turn-capsule-line h-[1lh] shrink-0 text-label text-ink-3">·</span>
              : <span aria-hidden="true" className="h-3 w-px shrink-0 bg-line" />)}
            {completed > 0 && <span data-work-steps className={progressClass}>{t("chat-live-action.completed", { count: completed })}</span>}
            {completed > 0 && timed && <span aria-hidden="true" className="turn-capsule-line h-[1lh] shrink-0 text-label text-ink-3">·</span>}
            {timed && <Elapsed since={since} />}
            {meta}
          </span>
        </span>
      )}
      {disclosure !== undefined && (
        <span className="turn-slot-h ml-1.5" data-slot="chev" data-open={opens ? "true" : "false"} aria-hidden={!opens || undefined}>
          <span className="flex min-w-0 items-center overflow-hidden">{disclosure}</span>
        </span>
      )}
      {trailing}
    </>
  );

  if (interactive) {
    return (
      <button type="button" onClick={opens ? onClick : undefined} disabled={!opens} aria-expanded={opens ? open : undefined} title={title} onAnimationEnd={(e) => { if (e.target === e.currentTarget) setBreathing(false); }} {...attrs}>
        {inner}
      </button>
    );
  }
  return <div role="status" {...attrs}>{inner}</div>;
}
