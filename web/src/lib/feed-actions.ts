// Plan, task and draft actions load with the cards and panels that offer them.
import { t } from "../i18n";
import { askConfirm } from "../ui/confirm";
import { api, ApiError, credentialOwner, enc } from "./api";
import {
  applyDraftReceipt, cardDismissed, cardFiled, cardSent, clearTaskRoutes, conversationHeaders,
  currentCard, draftHeaders, field, getFeedState, markDraftSent, receiveFeedItems, recordPlanDecision,
  routeTodoId, setFeedActionBusy, setRoute, type FeedItem, type PlanPermissionPreview, type PlanStartOptions, type PlanTask, type TaskPlan,
} from "./feed";
import { getInbox, itemPath, loadRoutedItem } from "./inbox-more";
import { MANAGER_HEADER, managerHeaderFor, sameManager, stampedHeaders } from "./manager-choice";
import { closePanel, getPanel } from "./panel";
import { apiTaskTwin } from "./task-twin";
import { getState, putTodo, refreshTodos } from "./store";
import { deleteTodo, type TaskResultReport, type Todo } from "./todos";

function planTaskSelection(edits?: Partial<PlanTask>[], options?: PlanStartOptions) {
  return {
    tasks: edits,
    ...(options?.skipIndices?.length ? { skip_indices: options.skipIndices } : {}),
    ...(options?.allowOverlapIndices?.length ? { allow_overlap_indices: options.allowOverlapIndices } : {}),
  };
}

export async function previewPlanPermissions(plan: Pick<TaskPlan, "id" | "conversation" | "manager">, edits: Partial<PlanTask>[] | undefined, options: PlanStartOptions | undefined, signal: AbortSignal): Promise<PlanPermissionPreview> {
  return api<PlanPermissionPreview>(`/task-plans/${enc(plan.id)}/permission-preview`, {
    method: "POST", headers: plan.manager ? stampedHeaders(plan.manager) : conversationHeaders(plan.conversation), json: planTaskSelection(edits, options), signal,
  });
}

/** Starts an open plan. `scheduleGrant` (#8045): the owner lets the scheduled task whose run planned it start this kind
 *  of task by itself from now on; sent only when ticked, so a hub before it never sees the key. */
export async function startPlan(plan: TaskPlan, remember: boolean, edits?: Partial<PlanTask>[], scheduleGrant = false, options?: PlanStartOptions): Promise<TaskPlan | undefined> {
  const owner = credentialOwner(), alive = () => owner === credentialOwner();
  if (getFeedState().busy[plan.id]) return;
  setFeedActionBusy(plan.id, true);
  try {
    const json = {
      ...planTaskSelection(edits, options),
      remember,
      ...(scheduleGrant ? { schedule_grant: true } : {}),
      ...(options?.permissions ? { permissions: options.permissions } : {}),
      ...(options?.startReadyOnly ? { start_ready_only: true } : {}),
      ...(options?.confirmUnverified?.length ? { confirm_unverified: options.confirmUnverified } : {}),
    };
    const path = `/task-plans/${enc(plan.id)}`;
    const headers = plan.manager ? stampedHeaders(plan.manager) : conversationHeaders(plan.conversation);
    const operation = options?.permissions ? "permission-start" : "start";
    const res = await api<{ plan: TaskPlan; auto_covered?: boolean }>(`${path}/${operation}`, { method: "POST", json, headers }).catch(async (err) => {
      if (err instanceof ApiError && err.code === "plan_overlap") {
        const bodyPlan = err.body.plan;
        if (bodyPlan && typeof bodyPlan === "object" && typeof (bodyPlan as TaskPlan).id === "string" && Array.isArray((bodyPlan as TaskPlan).tasks)) {
          const updated = bodyPlan as TaskPlan;
          if (alive()) recordPlanDecision(updated, plan.manager);
        }
        throw err;
      }
      if (options?.permissions) throw err;
      // An older hub can refuse a delayed tap, or the response can be lost after admission.
      const current = await api<{ plan: TaskPlan }>(path, { headers }).catch(() => undefined);
      const settled = current?.plan?.state === "started" || (current?.plan?.state === "dismissed" && current?.plan?.resolution === "covered");
      if (!settled) throw err;
      return current!;
    });
    if (!alive()) return undefined;
    recordPlanDecision(res.plan, plan.manager);
    void refreshTodos();
    return res.plan;
  } finally {
    if (alive()) setFeedActionBusy(plan.id, false);
  }
}

export async function dismissPlan(plan: TaskPlan) {
  const owner = credentialOwner(), alive = () => owner === credentialOwner();
  if (getFeedState().busy[plan.id]) return;
  setFeedActionBusy(plan.id, true);
  try {
    const res = await api<{ plan: TaskPlan }>(`/task-plans/${enc(plan.id)}/dismiss`, { method: "POST", headers: conversationHeaders(plan.conversation) });
    if (alive()) recordPlanDecision(res.plan, plan.manager);
  } finally {
    if (alive()) setFeedActionBusy(plan.id, false);
  }
}

/** The busy key of a task's "Retry" (busy is keyed by plan id otherwise). */
export const retryKey = (todoId: string) => `retry:${todoId}`;

export const sendResultKey = (todo: Todo) => `send-result:${todo.manager ?? ""}:${todo.id}:${todo.result_report?.id}`;

export async function sendTaskResult(todo: Todo) {
  const result = todo.result_report;
  const key = sendResultKey(todo);
  if (!result?.can_send || getFeedState().busy[key]) return;
  setFeedActionBusy(key, true);
  try {
    // Core twin first (#34278); stamp the row's owner explicitly because /tasks writes select the manager by
    // request only, unlike the legacy /todos owner lookup. Rows that omit manager still resolve the legacy note.
    const owner = todo.manager ?? managerHeaderFor(`/todos/${enc(todo.id)}`);
    const next = await apiTaskTwin<TaskResultReport>(`/tasks/${enc(todo.id)}/send-result`, `/todos/${enc(todo.id)}/send-result`, {
      method: "POST", headers: stampedHeaders(owner), json: { result_id: result.id },
    });
    const current = getState().todos.find((item) => item.id === todo.id && sameManager(item.manager, todo.manager));
    if (current?.result_report?.id === result.id && current.result_report.state === result.state) {
      putTodo({ ...current, result_report: next });
    }
  } finally {
    setFeedActionBusy(key, undefined);
    void refreshTodos();
  }
}

/**
 * "Retry" on a task whose agent did not start (#1396): the hub starts the same task again (its plan's machine, directory,
 * prompt, launcher, model and permission) in the same todo, which it reopens at once — the card shows it starting
 * where it was. Taps while one is on its way do nothing; the hub starts one agent however many arrive. On a task the
 * model service cut off (#1516) it is "Continue": the hub tells its agent to go on, once. `on`: "Use … instead", the
 * launcher (and model) of the same computer to start it on (#10365), sent by lib/start-retry.ts retryOnLauncher, which
 * checks the hub takes it.
 */
export async function retryTask(todo: Todo, on?: { launcher: string; model?: string }) {
  const key = retryKey(todo.id);
  if (getFeedState().busy[key]) return;
  setFeedActionBusy(key, true);
  try {
    const encodedId = enc(todo.id);
    // The legacy call relied on buildHeaders' path note (/todos/<id>) for owner routing; the /tasks relay selects by
    // request selector only, so carry the row manager (or the same noted owner) explicitly.
    const owner = todo.manager ?? managerHeaderFor(`/todos/${encodedId}`);
    const res = await apiTaskTwin<{ todo: Todo }>(`/tasks/${encodedId}/retry`, `/todos/${encodedId}/retry`, {
      method: "POST",
      headers: stampedHeaders(owner),
      ...(on ? { json: on } : {}),
    });
    if (res.todo) putTodo(res.todo);
    void refreshTodos();
  } finally {
    setFeedActionBusy(key, false);
  }
}

/**
 * Removes a task that does not run: its todo goes (its agents and their chats stay on the Agents page), and with it
 * its card, pill and panel. It always asks first in the app's own dialog (#18014; the hub cannot undo the delete), with
 * what stays when its agents ran. Answers whether it went.
 */
export async function removeTask(todo: Todo, ask: (message: string) => boolean | Promise<boolean> = askRemoveTask): Promise<boolean> {
  const ran = (todo.agents ?? []).length > 0;
  if (!(await ask(t(ran ? "lib-feed.remove_confirm" : "lib-feed.remove_confirm_unstarted", { title: todo.title })))) return false;
  await deleteTodo(todo.id);
  clearTaskRoutes(todo.id);
  const panel = getPanel();
  if (panel?.kind === "task" && panel.todo === todo.id) closePanel();
  await refreshTodos();
  return true;
}

/** removeTask's question: the shared destructive dialog, its button repeating the verb. */
function askRemoveTask(message: string): Promise<boolean> {
  return askConfirm({ title: t("lib-feed.remove_title"), message, confirmLabel: t("lib-feed.remove_action"), destructive: true });
}

/** The Handled button of a question in a `brief` item's `later` list: "marked", or "handled" when the hub says it is not in
 *  the queue any more (marked before, its to-do ended, or 7 days). Any other failure throws. */
export async function handledLater(id: string, conversation: string): Promise<"marked" | "handled"> {
  try {
    await api(`/later/${enc(id)}/handled`, { method: "POST", headers: conversationHeaders(conversation) });
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) return "handled";
    throw e;
  }
  return "marked";
}

/** A blank a draft leaves to fill in (a phrase in full-width lenticular brackets, {{link}}): it would go out as it is. */
export function draftPlaceholder(text: string): string | undefined {
  return /【[^】\n]*】|\{\{[^}\n]*\}\}/.exec(text)?.[0];
}

/** Returns the route's delivery marker, or undefined when the route was unavailable or retired. */
export async function sendRoutedAnswer(conversation: string, text: string, decision: { todoId: string; askedAt: string; manager?: string; verification?: boolean } | undefined,
  route: string | { todoId: string; askedAt: string }, owner: string, token: string): Promise<string | undefined> {
  if (owner !== credentialOwner()) return undefined;
  const todoId = routeTodoId(route)!;
  const askedAt = typeof route === "object" ? route.askedAt : undefined;
  const res = await api<{ item: FeedItem; delivered?: string }>(`/assistant/conversations/${enc(conversation)}/route`, {
    method: "POST",
    json: { todo_id: todoId, text, ...(askedAt ? { asked_at: askedAt } : {}), ...(decision?.verification ? { verification: true } : {}) },
    headers: stampedHeaders(decision?.manager),
    token,
    tokenOwner: owner,
    isAuthContextCurrent: () => owner === credentialOwner(),
  });
  if (owner !== credentialOwner()) return undefined;
  if (!decision && getFeedState().routes[conversation] === route) setRoute(conversation, null);
  if (res.item?.id) receiveFeedItems([res.item]);
  if (askedAt) void refreshTodos();
  return res.delivered ?? "";
}

/**
 * "Send" on a message card: the (edited) draft goes out through the inbox, which files the item as done and records it
 * on the card (the hub sends once per card, however many taps or devices). The card shows it sent once the hub says
 * so; taps while it is on its way do nothing. A draft with a blank to fill in is not sent.
 */
export async function sendMessage(card: FeedItem, text: string, selectedSender?: string, clientId?: string) {
  const owner = credentialOwner(), alive = () => owner === credentialOwner();
  const itemId = card.ref;
  const latest = () => currentCard(card);
  // Handled elsewhere (#5095): the hub would refuse it, so nothing goes out.
  if (!itemId || getFeedState().busy[card.id] || cardSent(latest()) || cardFiled(latest()) || cardDismissed(latest())) return;
  const blank = draftPlaceholder(text);
  if (blank) throw new Error(t("lib-feed.draft_blank", { blank }));
  setFeedActionBusy(card.id, true);
  try {
    const { items, history } = getInbox();
    const listed = items.filter((it) => it.id === itemId);
    const headers = draftHeaders(card, listed.length === 1 ? listed[0].manager : undefined);
    const manager = headers[MANAGER_HEADER];
    if (!listed.some((it) => sameManager(it.manager, manager))
      && !history.some((it) => it.id === itemId && sameManager(it.manager, manager))) await loadRoutedItem(itemId, manager);
    if (!alive()) return undefined;
    await api(`${itemPath(itemId)}/reply`, {
      method: "POST",
      json: {
        text,
        card: card.id,
        ...(selectedSender ? { selected_sender: selectedSender } : {}),
        ...(clientId ? { client_id: clientId } : {}),
      },
      headers,
    });
    // The hub's assistant_feed event brings the card as it recorded it; this draws it sent without waiting.
    if (!alive()) return undefined;
    markDraftSent(card, text);
    return true;
  } finally {
    if (alive()) setFeedActionBusy(card.id, false);
  }
}

/** Resolve only this draft on the hub. Send and dismiss share a synchronous admission guard. */
export async function dismissMessage(card: FeedItem): Promise<string | undefined> {
  const owner = credentialOwner(), alive = () => owner === credentialOwner();
  const latest = currentCard(card);
  if (card.kind !== "message" || getFeedState().busy[card.id] || cardSent(latest) || cardFiled(latest) || cardDismissed(latest)) return;
  const headers = draftHeaders(card);
  const beforeBody = currentCard(card).body;
  setFeedActionBusy(card.id, true);
  try {
    const result = await api<{ item: FeedItem; dismissal_id: string }>(`/assistant/feed/${enc(card.id)}/dismiss`, {
      method: "POST", json: { draft: field(card, "draft") ?? "" }, headers,
    });
    if (!alive()) return undefined;
    applyDraftReceipt(card, beforeBody, result.item, headers[MANAGER_HEADER]);
    return result.dismissal_id;
  } finally {
    if (alive()) setFeedActionBusy(card.id, false);
  }
}

/** Undo names the dismissal receipt, so a newer draft or decision cannot be overwritten. */
export async function undoDismissMessage(card: FeedItem, dismissalId: string): Promise<boolean> {
  const owner = credentialOwner(), alive = () => owner === credentialOwner();
  if (!dismissalId || getFeedState().busy[card.id]) return false;
  const headers = draftHeaders(card);
  const beforeBody = currentCard(card).body;
  setFeedActionBusy(card.id, true);
  try {
    const result = await api<{ item: FeedItem }>(`/assistant/feed/${enc(card.id)}/undo-dismiss`, {
      method: "POST", json: { dismissal_id: dismissalId }, headers,
    });
    if (!alive()) return false;
    applyDraftReceipt(card, beforeBody, result.item, headers[MANAGER_HEADER]);
    const now = currentCard(card);
    return !cardDismissed(now) && !cardSent(now) && !cardFiled(now);
  } finally {
    if (alive()) setFeedActionBusy(card.id, false);
  }
}
