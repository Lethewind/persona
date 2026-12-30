// A segment's fold state for the measured height cache: the expansion keys opened for this exchange (work summaries,
// folded rows, review panels, sources) plus the expanded fold ranges that cover its steps. A chat's other exchanges'
// expansions do not change it.
import type { Segment } from "../../../lib/turns";
import { expandedEntries, expansionVersion, foldRangesFor } from "../expanded";

// The last answer for each segment object (which does not change after it is built). It holds for one scope, identity
// and expansion version: every parent render asks again for every row, offscreen ones included.
const known = new WeakMap<Segment, { scope: string; identity: string; version: number; state: string }>();

/** Stable string describing how this segment is folded. Keys in the expansion store are scoped by `${scope}` and
 *  name the group/turn/item they opened; only those relating to this exchange (id/identity/item id, or a fold range
 *  covering its seq span) are included, sorted, so cap eviction does not change the string. */
export function segmentFoldState(scope: string, seg: Segment, identity = seg.id): string {
  const version = expansionVersion();
  const last = known.get(seg);
  if (last && last.version === version && last.scope === scope && last.identity === identity) return last.state;
  const state = readFoldState(scope, seg, identity);
  known.set(seg, { scope, identity, version, state });
  return state;
}

function readFoldState(scope: string, seg: Segment, identity: string): string {
  const opened = expandedEntries(scope);
  const ranges = foldRangesFor(scope);
  if (!opened.length && !ranges.length) return "";
  const ids = new Set([seg.id, identity]);
  let first = Infinity, last = -Infinity;
  const include = (item: { id: string; seq?: number }) => {
    ids.add(item.id);
    if (item.seq !== undefined) {
      first = Math.min(first, item.seq);
      last = Math.max(last, item.seq);
    }
  };
  if (seg.user) {
    ids.add(seg.user.id);
    seg.user.rawInput?.forEach(include);
    seg.user.images.forEach(include);
  }
  for (const step of seg.steps) include(step.kind === "tool" ? step.use : step.item);
  if (seg.answer) include(seg.answer);
  for (const fold of seg.folds) ids.add(fold.id);
  const keys: string[] = [];
  for (const [key, open] of opened) {
    if (!open) continue;
    for (const id of ids) {
      if (id && key.includes(id)) {
        keys.push(key);
        break;
      }
    }
  }
  for (const [from, through] of ranges) {
    if (first <= through && last >= from) keys.push(`range:${from}-${through}`);
  }
  return keys.sort().join(",");
}
