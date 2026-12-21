// The Agents page's half of lib/agents.ts (personal agents, docs/protocol/protocol.md): what only the Agents page, a
// personal agent's menu, the sidebar's hover card and the quota bar use (the quota gauge, a conversation's messages,
// sending and read marks, attachments, the hidden list, the list view's labels and settings). It loads with those lazy
// chunks, so the first screen carries only the session list lib/agents.ts keeps.

import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api } from "./api";
import { agentPath, changedListeners, emit, hideSession, list, refreshAgentSessions, unhideSession, viewOf } from "./agents";
import type {
  AgentBlock, AgentListView, AgentMessage, AgentOutboxEntry, AgentPrefs, AgentQuota, AgentSession, BlockView, GroupBy, HideDeps,
  MessagePage, QuotaGauge, QuotaTone, SendResult, ShowMode, SortBy,
} from "./agents";

const finite = (n: unknown): n is number => typeof n === "number" && Number.isFinite(n);

/** The charge to draw for a quota, or null when there is no figure to draw (no quota, or neither remaining nor percent
 * and not exhausted). `show: false` is not a reason to hide it: accounts made before the switch say false by default. */
export function quotaGauge(q: AgentQuota | null | undefined): QuotaGauge | null {
  if (!q || typeof q !== "object") return null;
  const exhausted = q.state === "exhausted";
  let level: number | null = null;
  if (finite(q.percent)) level = q.percent / 100;
  else if (finite(q.remaining)) level = q.remaining > 1 ? q.remaining / 100 : q.remaining;
  else if (exhausted) level = 0;
  if (level === null) return null;
  level = Math.min(1, Math.max(0, level));
  if (exhausted) level = 0;
  const percent = Math.round(level * 100);
  const tone: QuotaTone = q.stale || q.state === "stale" ? "stale" : level <= 0 ? "exhausted" : level <= 0.2 || q.state === "low" ? "low" : "ok";
  const reset = typeof q.resetsAt === "string" ? Date.parse(q.resetsAt) : q.resetsAt;
  return { level, percent, tone, ...(finite(reset) && reset > 0 ? { resetsAt: reset } : {}) };
}

export function fetchMessages(id: string, cursor?: string, limit = 50, signal?: AbortSignal) {
  const q = new URLSearchParams({ limit: String(limit) });
  if (cursor) q.set("cursor", cursor);
  return api<MessagePage>(`${agentPath(id)}/messages?${q}`, { signal }).then((p) => ({ ...p, messages: p.messages ?? [] }));
}

export const personalAgentDraftKey = (id: string) => `agent:${id}`;

export function fetchAgentOutbox(id: string, limit = 100) {
  const q = new URLSearchParams({ session_id: id, limit: String(limit) });
  return api<{ outbox: AgentOutboxEntry[] | null }>(`/agents/outbox?${q}`).then((r) => ({ ...r, outbox: r.outbox ?? [] }));
}

export function sendMessage(id: string, clientId: string, text: string) {
  return api<SendResult>(`${agentPath(id)}/messages`, { method: "POST", json: { clientId, text, origin: "app" } });
}

export function markRead(id: string) {
  return api(`${agentPath(id)}/read`, { method: "POST" });
}

export function fetchHiddenSessions() {
  return api<{ sessions: AgentSession[] | null }>("/agents/hidden").then((r) => r.sessions ?? []);
}

/** The hub and the toasts, for the app; tests pass their own. */
export const personalHideDeps: HideDeps = {
  hide: hideSession,
  unhide: unhideSession,
  refresh: () => refreshAgentSessions(),
  notify: (text, tone, action) => toast(text, tone, action),
};

// Pages come back in position order with the odd swap: merge by externalId, newest copy wins, sort by position.
export function mergeMessages(a: AgentMessage[], b: AgentMessage[]): AgentMessage[] {
  const m = new Map<string, AgentMessage>();
  for (const x of [...a, ...b]) m.set(x.externalId, x);
  return [...m.values()].sort((x, y) => x.position - y.position || x.createTimeMs - y.createTimeMs);
}

/** An attachment's `url` when it is an absolute https:// address with a host and no credentials, else null: a
 *  `javascript:`, `data:`, `file:`, plain `http:` or relative value is never loaded or linked. */
export function safeAttachmentURL(raw: unknown): string | null {
  if (typeof raw !== "string" || !raw.trim()) return null;
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || !u.hostname || u.username || u.password) return null;
  return u.href;
}

/** Whether an attachment's `kind` names an image: "image" or a MIME type under image/. */
export function isImageAttachmentKind(kind: unknown): boolean {
  if (typeof kind !== "string") return false;
  const k = kind.trim().toLowerCase();
  return k === "image" || k.startsWith("image/");
}

/** The name an attachment shows: the last part of its `name` (a source may send a whole path on its computer, which is
 *  never shown), else of its safe URL's path, else "". Control characters are dropped and the result is capped. */
export function attachmentName(name: unknown, url: string | null): string {
  const base = (s: string) => s.split(/[\\/]/).filter(Boolean).pop() ?? "";
  const clean = (s: string) => s.replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, 200);
  const own = typeof name === "string" ? clean(base(name)) : "";
  if (own) return own;
  if (!url) return "";
  try {
    return clean(base(decodeURIComponent(new URL(url).pathname)));
  } catch {
    return clean(base(new URL(url).pathname));
  }
}

export function blockView(b: AgentBlock): BlockView {
  if (b.type === "text" && typeof b.text === "string") return { kind: "text", text: b.text };
  if (b.type === "reaction" && typeof b.emoji === "string" && b.emoji) return { kind: "reaction", emoji: b.emoji };
  if (b.type === "tool-call" || b.type === "tool_call") {
    const { type: _t, name, ...rest } = b;
    return { kind: "tool", name: String(name ?? "tool"), detail: Object.keys(rest).length ? JSON.stringify(rest, null, 2) : "" };
  }
  if (b.type === "attachment") {
    const url = safeAttachmentURL(b.url);
    return { kind: "attachment", name: attachmentName(b.name, url), image: isImageAttachmentKind(b.kind), url };
  }
  return { kind: "raw", json: JSON.stringify(b, null, 2) };
}

export function onAgentsChanged(l: (ids: string[]) => void) {
  changedListeners.add(l);
  return () => {
    changedListeners.delete(l);
  };
}

export function setLocalRead(id: string) {
  if (list.sessions.some((s) => s.id === id && s.unreadCount)) emit({ sessions: list.sessions.map((s) => (s.id === id ? { ...s, unreadCount: 0 } : s)) });
}

export const GROUP_LABEL: Record<GroupBy, string> = { date: t("lib-agents.group_date"), provider: t("lib-agents.group_provider"), none: t("lib-agents.group_none") };
export const SORT_LABEL: Record<SortBy, string> = { updated: t("lib-agents.sort_updated"), unread: t("lib-agents.sort_unread"), name: t("lib-agents.sort_name") };
export const SHOW_LABEL: Record<ShowMode, string> = { all: t("lib-agents.show_all"), unread: t("lib-agents.show_unread"), sendable: t("lib-agents.show_sendable") };

export function assignSection(p: AgentPrefs, id: string, section: string | null): AgentPrefs {
  const assign = { ...p.assign };
  if (section) assign[id] = section;
  else delete assign[id];
  return { ...p, assign };
}
export function addSection(p: AgentPrefs, name: string, id = `s${Date.now().toString(36)}`): AgentPrefs {
  return { ...p, sections: [...p.sections, { id, name: name.trim() }] };
}
// "Reset to default" resets the view only; pins and sections stay.
export const resetView = (p: AgentPrefs): AgentPrefs => ({ ...p, view: {} });
export function setView(p: AgentPrefs, patch: AgentListView): AgentPrefs {
  return { ...p, view: { ...p.view, ...patch } };
}
export function toggleProvider(p: AgentPrefs, provider: string): AgentPrefs {
  const cur = viewOf(p).providers;
  return setView(p, { providers: cur.includes(provider) ? cur.filter((x) => x !== provider) : [...cur, provider] });
}
