// Pure helpers and side-effect routines for Inbox-to-Task dialogs (#22810 P4-20d).
// Imported only inside lazy-loaded dialog chunks so FIRST_SCREEN_BUDGET is untouched.

import { readExternalDirections } from "../../features/external-sources/api";
import { undoTaskInboxFiling } from "../../features/tasks/api";
import type { TaskInboxBindingInput, TaskInboxUndo } from "../../features/tasks/types";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { isDone, reloadInbox, type InboxExternalEntity, type InboxItem } from "../../lib/inbox";
import { refreshInboxItem } from "../../lib/inbox-more";
import { itemHeaders } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import type { IconName } from "../../ui/icons";

export interface DirectionChoice {
  id: string;
  label: string;
}

export interface EntityDisplayInfo {
  /** Concrete entity title (mail subject, chat/topic name, PR title), falling back to localized `label` on older hubs. */
  name: string;
  /** Compact localized entity type label (`entity.label`), omitted when identical to `name` to avoid duplication. */
  label?: string;
  /** Container or account context (e.g. `user@example.com · INBOX`, `Release Team`, `owner/repo`). */
  detail?: string;
  /** Entity icon honoring provider (mail threads always render the envelope icon). */
  icon: IconName;
  /** True when the entity represents an email thread (`provider === "mail"` and `kind === "thread"`). */
  isMailThread: boolean;
}

export interface InboxSourceDisplay {
  icon: IconName;
  title: string;
  context?: string;
}

/** Stable selection key for an external entity option across both Inbox-to-Task dialogs. */
export function entityKey(entity: InboxExternalEntity): string {
  return JSON.stringify([
    entity.ref.provider,
    entity.ref.channel ?? "",
    entity.ref.container?.kind ?? "",
    entity.ref.container?.id ?? "",
    entity.ref.item?.kind ?? "",
    entity.ref.item?.id ?? "",
  ]);
}

/** Picks the default bindable entity: first with `default_bind === true`, else the first entity. */
export function defaultEntityFor(item: InboxItem | undefined): InboxExternalEntity | undefined {
  const list = item?.external_entities;
  if (!list?.length) return undefined;
  return list.find((e) => e.default_bind) ?? list[0];
}

/** Icon representing an external entity's kind and provider in the link / create dialogs. */
export function entityKindIcon(kind: string, provider?: string): IconName {
  const p = provider?.trim().toLowerCase() ?? "";
  if (p === "mail" || p === "email") return "mail";
  const k = kind.trim().toLowerCase();
  if (k === "merge_request" || k === "mr" || (p === "gitlab" && (k === "pull_request" || k === "pr"))) return "merge";
  if (k === "pull_request" || k === "pr") return "pullRequest";
  if (k === "issue") return "target";
  if (k === "mail" || k === "email" || k === "mailbox" || k === "mail_thread") return "mail";
  if (k === "chat" || k === "group" || k === "topic" || k === "thread" || k === "lark_chat" || k === "lark_thread") return "chat";
  if (k === "doc" || k === "document" || k === "lark_doc") return "file";
  if (k === "repository" || k === "repo") return "git";
  return "link";
}

/** Formats concrete display metadata for a bindable external entity, degrading cleanly for older hubs without `name`/`detail`. */
export function formatEntityDisplay(entity: InboxExternalEntity): EntityDisplayInfo {
  const provider = entity.ref.provider?.trim().toLowerCase() ?? "";
  const kind = entity.kind.trim().toLowerCase();
  const rawName = entity.name?.trim() ?? "";
  const rawLabel = entity.label?.trim() ?? "";
  const rawDetail = entity.detail?.trim() ?? "";
  const fallbackName =
    rawLabel ||
    rawDetail ||
    entity.ref.item?.id?.trim() ||
    entity.ref.container?.id?.trim() ||
    entity.kind.trim() ||
    entity.ref.provider;
  const name = rawName || fallbackName;
  const label = rawLabel && rawLabel !== name ? rawLabel : undefined;
  const detail = rawDetail && rawDetail !== name ? rawDetail : undefined;
  const isMailThread = (provider === "mail" || provider === "email") && (kind === "thread" || kind === "mail_thread");
  return {
    name,
    ...(label ? { label } : {}),
    ...(detail ? { detail } : {}),
    icon: entityKindIcon(entity.kind, entity.ref.provider),
    isMailThread,
  };
}

/** Builds the `bindInboxEntityToTask` request payload, forwarding optional concrete display hints when present. */
export function buildEntityBindingInput(entity: InboxExternalEntity): TaskInboxBindingInput {
  const label = entity.name?.trim() || undefined;
  const detail = entity.detail?.trim() || undefined;
  return {
    external_ref: entity.ref,
    ...(label ? { label } : {}),
    ...(detail ? { detail } : {}),
  };
}

/** Picks a representative icon for an Inbox source item in dialog context headers. */
export function inboxItemSourceIcon(item: InboxItem): IconName {
  const preferred = defaultEntityFor(item);
  if (preferred) return entityKindIcon(preferred.kind, preferred.ref.provider);
  const src = item.source?.trim().toLowerCase() ?? "";
  if (item.mail || src === "mail" || item.kind === "mail") return "mail";
  if (item.doc || item.kind === "doc") return "file";
  if (item.lark || src === "lark" || src === "larkcli") return "chat";
  if (item.connector) {
    const thread = item.connector.thread ?? "";
    if (src === "gitlab" && thread.includes("!")) return "merge";
    if (src === "github" || src === "gitlab") return "pullRequest";
    return "link";
  }
  return "inbox";
}

/** Formats compact source-item identity (icon, title, and concise sender/where/account context) for dialog headers. */
export function formatInboxSourceDisplay(item: InboxItem): InboxSourceDisplay {
  const title = item.title?.trim() || item.summary?.trim() || item.preview?.trim() || item.id;
  const parts: string[] = [];
  const pushUnique = (value?: string) => {
    const trimmed = value?.trim();
    if (!trimmed || trimmed === title) return;
    if (parts.some((existing) => existing.toLowerCase() === trimmed.toLowerCase())) return;
    parts.push(trimmed);
  };

  if (item.mail || item.source === "mail") {
    const from = item.mail?.from;
    const sender = from?.name?.trim() || from?.email?.trim() || item.sender?.trim();
    pushUnique(sender);
    pushUnique(item.account_name || item.mail?.account_id);
  } else if (item.lark || item.source === "lark" || item.source === "larkcli") {
    pushUnique(item.where);
    pushUnique(item.sender);
    if (!parts.length) pushUnique(item.account_name);
  } else if (item.connector) {
    pushUnique(item.where || item.account_name);
    pushUnique(item.sender);
  } else {
    pushUnique(item.sender);
    pushUnique(item.where);
    if (!parts.length) pushUnique(item.account_name);
  }

  return {
    icon: inboxItemSourceIcon(item),
    title,
    ...(parts.length ? { context: parts.slice(0, 2).join(" · ") } : {}),
  };
}

/** i18n key for the tiered routing and three-gate transparency hint. */
export function entityRouteHintKey(route: InboxExternalEntity["delivery_route"]): string {
  return route === "agent_if_live"
    ? "inbox-task-link.route_agent_if_live"
    : "inbox-task-link.route_supervisor_first";
}

/** Default notes/summary prefill when creating a Task from one or more Inbox items. */
export function prefillNotesFromInbox(items: readonly InboxItem[]): string {
  if (!items.length) return "";
  if (items.length === 1) {
    const it = items[0]!;
    return (it.summary?.trim() || it.preview?.trim() || "").trim();
  }
  const blocks: string[] = [];
  for (const it of items) {
    const detail = it.summary?.trim() || it.preview?.trim() || "";
    const title = it.title.trim();
    const text = title && detail && detail !== title ? `${title}\n${detail}` : detail || title;
    if (text) {
      blocks.push(text.split(/\r?\n/).map((line) => `> ${line}`).join("\n"));
    }
  }
  return blocks.join("\n\n");
}

/** Whether at least one selected item is still open (not yet marked done). */
export function hasOpenInboxItems(items: readonly InboxItem[]): boolean {
  return items.some((it) => !isDone(it));
}

/** Refreshes affected Inbox items (and reloads the Inbox list when filing changed done status or affected a batch). */
export async function refreshAfterInboxTaskAction(items: readonly InboxItem[], markDone: boolean): Promise<void> {
  const results = await Promise.allSettled(items.map((it) => refreshInboxItem(it)));
  if (markDone || items.length > 1 || results.some((r) => r.status === "rejected")) {
    void reloadInbox();
  }
}

/** Undoes the Inbox done-filing performed alongside linking or creating a task. */
export async function undoInboxTaskFilingAction(
  taskId: string,
  undo: TaskInboxUndo,
  manager: string | undefined,
  items: readonly InboxItem[],
): Promise<void> {
  try {
    await undoTaskInboxFiling(taskId, undo, manager);
    await refreshAfterInboxTaskAction(items, true);
    toast(t("inbox-task-link.undo_done"), "ok");
  } catch (e) {
    toast(t("inbox-task-link.undo_failed", { error: errorText(e) }), "error");
    void reloadInbox();
  }
}

/** Reads active directions for optional placement when `task-workspace` is enabled. */
export async function fetchWorkspaceDirections(manager?: string, signal?: AbortSignal): Promise<DirectionChoice[]> {
  try {
    const res = await api<{ directions?: { id: string; name?: string; title?: string; ended_at?: string }[] }>(
      "/modules/task-workspace/directions",
      { headers: itemHeaders(manager), signal },
    );
    if (Array.isArray(res?.directions)) {
      return res.directions
        .filter((d) => d.id && !d.ended_at)
        .map((d) => ({ id: d.id, label: (d.name || d.title || d.id).trim() }));
    }
  } catch {
    if (signal?.aborted) return [];
  }
  if (!manager) return [];
  try {
    const leaders = await readExternalDirections(manager, signal);
    return leaders
      .filter((d) => d.id && !d.ended)
      .map((d) => ({ id: d.id, label: (d.name || d.title || d.id).trim() }));
  } catch {
    return [];
  }
}
