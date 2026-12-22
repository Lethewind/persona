// The collapsed Composer capsule (SidePanel / split pane / narrow viewport, #26163) has no room for the full
// ModelPill, but the owner still needs to see which engine + model (and effort) a running Agent or Assistant chat
// uses without expanding the composer (which auto-collapses again after idle). This is the read-only compact
// summary drawn only inside the collapsed bar; the expanded composer keeps the real ModelPill, so the model is
// never shown twice. It reuses the same name shortening and engine/effort labels as the pill.
import { agentName } from "../../lib/agent-kind";
import { effortTitle } from "../../lib/session-actions";
import type { PillSetup } from "../../lib/session-models";
import { Icon } from "../../ui/icons";
import { pillDisplayName, pillShortName } from "./ModelPill";

export interface CollapsedModelParts {
  /** The compact visible text: engine · short model name, plus effort when present. */
  text: string;
  /** The full detail for the hover tooltip / accessible name: engine, launcher/provider, full model, effort. */
  title: string;
  effort?: string;
}

/** Derive the collapsed summary from a resolved pill setup. null when no model is known yet (the segment is omitted). */
export function collapsedModelParts(view: PillSetup): CollapsedModelParts | null {
  const model = pillDisplayName(view)?.trim();
  if (!model) return null;
  const engine = agentName(view.engine, view.engineLabel);
  const short = pillShortName(model);
  const effort = effortTitle(view.effort);
  const text = [engine, short].filter(Boolean).join(" · ");
  const title = [engine, view.launcherName || view.provider, model, effort].filter(Boolean).join(" · ");
  return { text, title, effort: effort || undefined };
}

/**
 * A single truncating engine · model mark for the collapsed composer bar. The outer span owns the bounded width and
 * ellipsis; the full names live in `title`. Purely presentational and read-only (the collapsed bar itself expands
 * the composer on click; this mark does not add a second hit target).
 */
export function CollapsedModelSummary({ view, testId = "collapsed-model-summary" }: { view: PillSetup; testId?: string }) {
  const parts = collapsedModelParts(view);
  if (!parts) return null;
  return (
    <span
      data-collapsed-model={testId}
      title={parts.title}
      className="flex min-w-0 max-w-[46%] shrink-0 items-center gap-1 text-ink-2"
    >
      <Icon name="agent" size={12} stroke={2} className="shrink-0 text-ink-3" />
      <span className="min-w-0 truncate">{parts.text}</span>
      {parts.effort && <span className="shrink-0 text-ink-3">{parts.effort}</span>}
    </span>
  );
}
