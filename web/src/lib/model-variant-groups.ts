import { withoutEffortQualifier } from "./launcher-models";

/** Keep catalog order, putting siblings at the position of their first variant. */
export function groupVariants<M>(models: readonly M[], baseOf: (model: M) => string | undefined): M[][] {
  const groups: M[][] = [];
  const byBase = new Map<string, M[]>();
  for (const model of models) {
    const base = baseOf(model);
    const group = base ? byBase.get(base) : undefined;
    if (group) {
      group.push(model);
    } else {
      const own = [model];
      groups.push(own);
      if (base) byBase.set(base, own);
    }
  }
  return groups;
}

export function variantName(names: string[], base: string): string {
  const plain = names.map(withoutEffortQualifier);
  return plain.every((name) => name === plain[0]) ? plain[0] || base : base;
}

/** Medium when listed, otherwise the first variant in the catalog. */
export function defaultVariant<M>(models: readonly M[], effortOf: (model: M) => string | undefined): M {
  return models.find((model) => effortOf(model) === "medium") ?? models[0];
}

const AGY_EFFORT_LEVELS = new Set(["low", "medium", "high", "xhigh", "max"]);
const AGY_ORCHESTRATOR_RE = /^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$/i;

/** Splits a concrete Antigravity effort-variant model ID (preserving any trailing `[1m]` window marker) into its base,
 *  effort suffix, and window marker. Returns undefined for non-variant and Orchestrator IDs. */
export function splitAgyEffortVariant(id: string | undefined): { base: string; effort: string; window: string } | undefined {
  const trimmed = id?.trim();
  if (!trimmed || AGY_ORCHESTRATOR_RE.test(trimmed)) return undefined;
  const windowMatch = /\[1m\]$/i.exec(trimmed);
  const window = windowMatch ? windowMatch[0] : "";
  const core = window ? trimmed.slice(0, -window.length) : trimmed;
  const dash = core.lastIndexOf("-");
  if (dash <= 0) return undefined;
  const effort = core.slice(dash + 1).toLowerCase();
  if (!AGY_EFFORT_LEVELS.has(effort)) return undefined;
  return { base: core.slice(0, dash), effort, window };
}

/** Resolves an effort-suffixed Antigravity model ID (e.g. `gemini-4-neon-medium`) plus an explicit effort level
 *  (`xhigh`) to the concrete sibling variant ID (`gemini-4-neon-xhigh`), preserving any `[1m]` window marker. */
export function resolveAgyEffortVariant(model: string | undefined, effort: string | undefined): string | undefined {
  const eff = effort?.trim().toLowerCase();
  if (!eff || !AGY_EFFORT_LEVELS.has(eff)) return undefined;
  const parts = splitAgyEffortVariant(model);
  if (!parts) return undefined;
  return `${parts.base}-${eff}${parts.window}`;
}
