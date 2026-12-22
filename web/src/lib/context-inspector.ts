import { findLeadingContextBlocks } from "./compatibility";
import { injectedOf } from "./injected";
import { tagAttrs } from "./turns";
import type { ContextMCPServer, ContextRuleSource, Item } from "./types";
import type { ContextBreakdownCategory, SessionContextBreakdown } from "./session-insights";

export const INSPECTOR_BUCKETS = ["system_and_rules", "skills", "tools_and_mcp", "injections", "turns_and_outputs"] as const;
const SPLIT_BUCKETS = ["system_and_rules", "skills", "tools_and_mcp", "injections", "conversation", "tool_outputs"] as const;
export type InspectorBucketKey = typeof INSPECTOR_BUCKETS[number] | typeof SPLIT_BUCKETS[number];
export const PREVIEW_LIMIT = 6000;
export const SEGMENT_LIMIT = 80;
const CONTEXT_SCAN_LIMIT = 64_000;
export interface ContextDocument extends ContextRuleSource {
  id: string;
  scope: "global" | "assistant" | "workspace" | "supervision" | "user" | "builtin";
  name?: string;
  description?: string;
  preview: string;
  truncated: boolean;
}
export interface ContextServer extends ContextMCPServer {
  eager_tool_names?: string[];
  lazy_tool_names?: string[];
}
export interface ContextDetail {
  rules?: ContextDocument[];
  skills?: ContextDocument[];
  memory_index?: ContextDocument;
  mcp_servers?: ContextServer[];
  truncated?: boolean;
}

export interface ContextSegment {
  document?: ContextDocument;
  server?: ContextServer;
  bucket?: InspectorBucketKey;
  id: string;
  label?: string;
  kind: "runtime" | "system" | "tools" | "context" | "recovery" | "user" | "assistant" | "tool" | "other";
  flag: "estimated" | "R--" | "INJ" | "RW+";
  weight: number;
  tokens: number;
  itemId?: string;
  parts: { text?: string; input?: Record<string, unknown> }[];
  truncated?: boolean;
}
export interface InspectorCategory extends Omit<ContextBreakdownCategory, "key"> { key: InspectorBucketKey }
export interface InspectorBreakdown extends Omit<SessionContextBreakdown, "segments" | "topConsumer"> {
  segments: InspectorCategory[];
  topConsumer: InspectorCategory | null;
}
export interface InspectorBucket {
  unavailable?: boolean;
  key: InspectorBucketKey;
  segments: ContextSegment[];
  tokens: number;
}

/** Stop traversing before serializing: slicing JSON.stringify afterwards still visits huge inputs. */
export function payloadPreview(value: unknown): { text: string; truncated: boolean } {
  if (typeof value === "string") return { text: value.slice(0, PREVIEW_LIMIT), truncated: value.length > PREVIEW_LIMIT };
  let text = "", visited = 0, truncated = false;
  const seen = new Set<object>();
  const append = (s: string) => {
    const room = PREVIEW_LIMIT - text.length;
    text += s.slice(0, room);
    if (s.length > room) truncated = true;
  };
  const visit = (v: unknown, depth: number) => {
    if (text.length >= PREVIEW_LIMIT || ++visited > 256 || depth > 8) { truncated = true; return; }
    if (v === null || typeof v !== "object") {
      if (typeof v === "string" && v.length > PREVIEW_LIMIT) truncated = true;
      append(JSON.stringify(typeof v === "string" ? v.slice(0, PREVIEW_LIMIT) : v) ?? "null");
      return;
    }
    if (seen.has(v)) { truncated = true; return; }
    seen.add(v);
    const array = Array.isArray(v);
    append(array ? "[" : "{");
    let count = 0;
    for (const key in v) {
      if (!Object.hasOwn(v, key)) continue;
      if (text.length >= PREVIEW_LIMIT || visited >= 256) { truncated = true; break; }
      if (count++) append(", ");
      if (!array) append(JSON.stringify(key.slice(0, PREVIEW_LIMIT)) + ": ");
      visit((v as Record<string, unknown>)[key], depth + 1);
    }
    append(array ? "]" : "}");
    seen.delete(v);
  };
  visit(value, 0);
  return { text, truncated };
}

export function segmentPreview(segment: ContextSegment): { text: string; truncated: boolean } {
  if (segment.document) return { text: segment.document.preview, truncated: segment.document.truncated };
  if (segment.flag === "INJ") return { text: segment.parts[0]?.text ?? "", truncated: Boolean(segment.truncated) };
  let text = "", truncated = Boolean(segment.truncated);
  for (const part of segment.parts) {
    const preview = payloadPreview(part.input ?? part.text ?? "");
    const next = (text ? "\n\n" : "") + preview.text;
    const room = PREVIEW_LIMIT - text.length;
    text += next.slice(0, room);
    truncated ||= preview.truncated || next.length > room;
    if (text.length >= PREVIEW_LIMIT) { truncated ||= part !== segment.parts.at(-1); break; }
  }
  return { text, truncated };
}

/** Presentation only: loaded transcript weights are not runtime token or prompt-cache telemetry. */
export function buildContextInspector(items: readonly Item[], reported?: SessionContextBreakdown | null, window?: number, split = false, detail?: ContextDetail) {
  const buckets: InspectorBucket[] = (split ? SPLIT_BUCKETS : INSPECTOR_BUCKETS).map(key => ({ key, segments: [], tokens: 0 }));
  const bucket = (key: InspectorBucketKey) => buckets.find(b => b.key === key)!;
  const weights = new Map<InspectorBucketKey, number>();
  const tools = new Map<string, ContextSegment>();
  const names = new Set<string>();
  const top: ContextSegment[] = [];
  let limited = false;
  const rank = (segment: ContextSegment) => {
    const old = top.indexOf(segment);
    if (old >= 0) top.splice(old, 1);
    const at = top.findIndex(s => s.weight < segment.weight);
    top.splice(at < 0 ? top.length : at, 0, segment);
    if (top.length > 5) top.pop();
  };
  const add = (key: InspectorBucketKey, segment: ContextSegment) => {
    segment.bucket = key;
    weights.set(key, (weights.get(key) ?? 0) + segment.weight);
    const list = bucket(key).segments;
    if (list.length < SEGMENT_LIMIT) list.push(segment);
    else {
      limited = true;
      let rest = list.at(-1)!;
      if (rest.kind !== "other") {
        rest = { id: key + "-other", kind: "other", flag: "estimated", weight: 0, tokens: 0, parts: [] };
        list.push(rest);
      }
      rest.weight += segment.weight;
    }
  };
  for (const item of items) {
    const call = item.kind === "tool_result" && item.tool_use_id ? tools.get(item.tool_use_id) : undefined;
    if (call && !split) {
      const weight = (item.text?.length ?? 0) / 4;
      call.weight += weight;
      if (call.parts.length < 16) call.parts.push({ text: item.text });
      else call.truncated = true;
      weights.set("turns_and_outputs", (weights.get("turns_and_outputs") ?? 0) + weight);
      const rest = bucket("turns_and_outputs").segments.find(s => s.kind === "other");
      if (rest && !bucket("turns_and_outputs").segments.includes(call)) rest.weight += weight;
      rank(call);
      continue;
    }
    const input = item.tool_input ? payloadPreview(item.tool_input) : null;
    const segment: ContextSegment = {
      id: item.id, kind: item.kind === "tool_use" || item.kind === "tool_result" ? "tool" : item.role,
      flag: item.role === "system" ? "R--" : "RW+", label: item.tool_name?.slice(0, 160) || call?.label, itemId: item.id,
      weight: ((item.text?.length ?? 0) + (input?.text.length ?? 0)) / 4, tokens: 0,
      parts: [{ text: item.text }, ...(input ? [{ text: input.text }] : [])], truncated: input?.truncated,
    };
    if (item.kind === "tool_use") {
      if (item.tool_use_id) tools.set(item.tool_use_id, segment);
      if (item.tool_name && names.size < SEGMENT_LIMIT) names.add(item.tool_name.slice(0, 160));
    }
    if (item.role === "user" && item.kind === "text" && item.text) {
      const { blocks, end } = findLeadingContextBlocks(item.text.slice(0, CONTEXT_SCAN_LIMIT));
      limited ||= item.text.length > CONTEXT_SCAN_LIMIT;
      for (const [i, block] of blocks.entries()) {
        const attrs = tagAttrs(block.attrs);
        add("injections", {
          id: item.id + "-context-" + i, kind: attrs.kind === "compaction-recovery" ? "recovery" : "context", flag: "INJ",
          label: attrs.title?.slice(0, 160), itemId: item.id, weight: (block.end - block.start) / 4, tokens: 0,
          parts: [{ text: item.text.slice(block.start, block.end) }],
        });
      }
      segment.parts[0] = { text: item.text.slice(end) };
      segment.weight = (item.text.length - end) / 4;
    }
    const injected = item.injected ?? (item.text && item.text.length > CONTEXT_SCAN_LIMIT ? null : injectedOf(item));
    if (injected || item.compact || item.kind === "recap" || item.source?.kind === "supervision") {
      segment.kind = item.compact || item.kind === "recap" ? "recovery" : "context";
      segment.flag = "INJ";
      segment.label = (injected?.title || item.source?.title)?.slice(0, 160);
      if (!segment.parts[0]?.text && injected) {
        const text = [injected.line, injected.detail].filter(Boolean).join("\n");
        segment.parts = [{ text }];
        segment.weight = text.length / 4;
      }
      if (segment.weight || !item.text) add("injections", segment);
      continue;
    }
    const key = split && item.kind === "tool_result" ? "tool_outputs"
      : item.role === "system" ? "system_and_rules" : split ? "conversation" : "turns_and_outputs";
    if (segment.weight > 0 || item.kind === "tool_use") add(key, segment);
    if (segment.weight > 0 && key !== "system_and_rules") rank(segment);
  }
  const documents = (docs: readonly (ContextRuleSource | ContextDocument)[]): ContextSegment[] =>
    docs.map((entry, index) => {
      const doc = "id" in entry ? entry : undefined;
      return { id: doc?.id ?? "rule-" + index, label: doc?.name ?? entry.label, document: doc,
        kind: "system", flag: "R--", weight: entry.estimated_tokens, tokens: entry.estimated_tokens, parts: [] };
    });
  const sources = reported?.ruleSources ?? [];
  const listing = sources.filter(r => r.label === "skills");
  const rules = sources.filter(r => r.label !== "skills");
  const skills = documents(detail?.skills?.length ? detail.skills : listing);
  skills.sort((a, b) => (a.document?.scope ?? "").localeCompare(b.document?.scope ?? ""));
  const skillEstimate = listing.length ? listing.reduce((n, s) => n + s.estimated_tokens, 0) : skills.reduce((n, s) => n + s.tokens, 0);
  const memory = detail?.memory_index;
  if (memory) add("injections", { ...documents([memory])[0], kind: "context", flag: "INJ" });
  const servers = new Map<string, ContextServer>((reported?.mcpServers ?? []).map(m => [m.name, m]));
  for (const m of detail?.mcp_servers ?? []) {
    const summary = servers.get(m.name);
    if (!summary || summary.configured_only || !m.configured_only) servers.set(m.name, m);
  }
  const inventory: Partial<Record<InspectorBucketKey, ContextSegment[]>> = {
    system_and_rules: documents(detail?.rules?.length ? detail.rules : rules),
    skills,
    tools_and_mcp: Array.from(servers.values(), server => ({
      id: "mcp-" + server.name, kind: "tools", flag: "estimated", server, label: server.name,
      weight: server.estimated_tokens, tokens: server.estimated_tokens, parts: [],
    })),
  };
  // Missing protocol fields are unknown. Keep that distinct from a measured zero,
  // including when recorded event labels happen to be visible in the transcript.
  const raw = (key: string) => reported?.segments.find(s => s.key === key)?.tokens;
  const weight = (key: InspectorBucketKey) => weights.get(key) ?? 0;
  const conversation = raw("conversation");
  const outputs = raw("tool_outputs");
  const history = (conversation ?? 0) + (outputs ?? 0);
  const prose = weight(split ? "conversation" : "turns_and_outputs");
  const injected = Math.max(0, weight("injections") - (memory?.estimated_tokens ?? 0));
  const injectionTokens = (injected || memory) && conversation !== undefined
    ? Math.min(conversation, (memory?.estimated_tokens ?? 0) + (injected ? Math.round((split ? conversation : history) * injected / (injected + prose)) : 0))
    : undefined;
  const system = raw("system_and_rules");
  const skillTokens = skills.length && system !== undefined ? Math.min(system, skillEstimate) : undefined;
  const counts: Record<InspectorBucketKey, number | undefined> = {
    system_and_rules: system === undefined ? undefined : system - (skillTokens ?? 0),
    skills: skillTokens,
    tools_and_mcp: raw("tools_and_mcp"),
    injections: injectionTokens,
    conversation: conversation === undefined ? undefined : conversation - (injectionTokens ?? 0),
    tool_outputs: outputs,
    turns_and_outputs: conversation === undefined && outputs === undefined ? undefined : history - (injectionTokens ?? 0),
  };
  for (const b of buckets) {
    const entries = inventory[b.key] ?? [];
    const cost = entries.reduce((sum, e) => sum + e.tokens, 0);
    const count = reported ? counts[b.key] : weight(b.key) || cost ? Math.ceil(weight(b.key)) + cost : undefined;
    b.unavailable = count === undefined;
    b.tokens = count ?? 0;
    const visible = weights.get(b.key) ?? 0;
    let remaining = b.tokens;
    if (b.key === "system_and_rules" || b.key === "tools_and_mcp") {
      remaining = Math.max(0, b.tokens - cost);
      if (!entries.length || remaining > visible || b.unavailable) {
        b.segments.unshift({ id: b.key + "-runtime", kind: "runtime", flag: "estimated", weight: Math.max(0, remaining - visible), tokens: 0, parts: [] });
      }
    }
    const totalWeight = b.segments.reduce((n, s) => n + s.weight, 0);
    let cumulative = 0, allocated = 0;
    for (const s of b.segments) {
      cumulative += s.weight;
      const next = totalWeight ? Math.round(remaining * cumulative / totalWeight) : 0;
      s.tokens = next - allocated;
      allocated = next;
    }
    b.segments.unshift(...entries);
    if (b.key === "tools_and_mcp" && names.size) b.segments.push({ id: "observed-tools", kind: "tools", flag: "estimated", weight: 0, tokens: 0, parts: [{ text: [...names].join("\n") }] });
  }
  for (const s of top) {
    // A late top item may have been folded into its bucket's overflow row.
    const owner = bucket(s.bucket!);
    if (!owner.segments.includes(s)) s.tokens = Math.round(owner.tokens * s.weight / weight(owner.key));
  }
  const occupiedTokens = buckets.reduce((n, b) => n + b.tokens, 0);
  const capacity = typeof window === "number" && Number.isFinite(window) && window > 0 ? window : 0;
  const totalTokens = reported?.totalTokens || (capacity ? Math.max(capacity, occupiedTokens) : 0);
  const freeTokens = reported?.freeTokens ?? null;
  const categories = buckets.map(b => ({ key: b.key, tokens: b.tokens, unavailable: b.unavailable, windowShare: totalTokens ? 100 * b.tokens / totalTokens : 0, usedShare: occupiedTokens ? 100 * b.tokens / occupiedTokens : 0 }));
  const breakdown: InspectorBreakdown = {
    source: "estimated", partial: reported?.partial ?? !reported, segments: categories, occupiedTokens, totalTokens,
    freeTokens, freeShare: reported?.freeShare ?? null,
    autoCompactThreshold: reported?.autoCompactThreshold ?? null, autoCompactShare: reported?.autoCompactShare ?? null,
    topConsumer: categories.reduce<InspectorCategory | null>((best, s) => s.tokens > (best?.tokens ?? 0) ? s : best, null),
  };
  return { buckets, breakdown, top, limited: limited || Boolean(detail?.truncated) };
}
