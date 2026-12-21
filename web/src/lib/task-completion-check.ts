import { t } from "../i18n";
import { ApiError, enc, HubTimeoutError, isNetworkFailure, pastHub } from "./api";
import { itemHeaders } from "./manager-choice";
import { apiTaskTwin } from "./task-twin";
import { parseDeliveryVerification, type DeliveryVerification } from "./delivery-verification";
import { isLegacySpacesRouteError, type TodoDelivery } from "./todos";

/** One diagnostic's display fields. Unrecognized fields and future codes never imply completion. */
export interface TaskDoneCheck {
  verdict: string;
  reason: string;
  would_close: boolean;
  skip: string;
  delivery?: TodoDelivery;
  delivery_verification?: DeliveryVerification;
  /** The hub wrote the result to the task (Re-check applies it, #4867); false or absent: nothing changed. */
  applied: boolean;
}

const record = (value: unknown): Record<string, unknown> =>
  value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
const text = (value: unknown): string => typeof value === "string" ? value.trim() : "";

export async function checkTaskCompletion(id: string, manager: string, signal: AbortSignal): Promise<TaskDoneCheck> {
  // W2-S5a: the same handler and verdict shape are served at the /tasks done-check peer (it is a TaskWriteRoute); try
  // it first and fall back to /todos only on a provably pre-handler absence. The init (manager header, apply body,
  // timeout, signal) is reused unchanged, so a handler refusal or timeout never replays the apply judgment.
  const raw = record(await apiTaskTwin<unknown>(`/tasks/${enc(id)}/done-check`, `/todos/${enc(id)}/done-check`, {
    method: "POST", json: { apply: true }, headers: itemHeaders(manager), signal, timeout: pastHub(90_000),
  }));
  const delivery = record(raw.delivery);
  const deliveryVerification = parseDeliveryVerification(raw.delivery_verification);
  return {
    verdict: text(raw.verdict), reason: text(raw.reason), would_close: raw.would_close === true, skip: text(raw.skip),
    applied: raw.applied === true,
    ...(raw.delivery && typeof raw.delivery === "object" && !Array.isArray(raw.delivery) ? {
      delivery: { state: text(delivery.state), gate: text(delivery.gate), unblock: text(delivery.unblock) },
    } : {}),
    ...(deliveryVerification ? { delivery_verification: deliveryVerification } : {}),
  };
}

export function completionCheckError(error: unknown): string {
  if (error instanceof HubTimeoutError) return t("todos.check_timeout");
  if (isLegacySpacesRouteError(error)) return t("todos.check_unsupported");
  if (error instanceof ApiError) {
    switch (error.status) {
      case 401: return t("todos.check_auth");
      case 403: return t("todos.check_forbidden");
      case 404: return t("todos.check_missing");
      case 502: return t("todos.check_model_error");
      case 503: return t("todos.check_unavailable");
    }
  }
  return t(isNetworkFailure(error) ? "todos.check_network" : "todos.check_failed");
}
