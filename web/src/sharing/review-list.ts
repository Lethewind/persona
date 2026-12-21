// The review-share list request and its error type: all the first screen needs (review-unread.ts's badge poll).
// The rest of the review client (review-client.ts) loads with the review screens.
import { CLIENT_HTTP_HEADERS } from "../lib/early-contract";
import { credentialOwner, getToken, isAppTooOld, isCompatCode, noteClientCompatRefusal } from "../lib/api";
import { BASE } from "../lib/base";
import { currentLanguage } from "../i18n";
import type { ReviewSnapshotSummary } from "./review-client";

export class ReviewShareError extends Error {
  constructor(readonly code: string, readonly status = 0) {
    super(code);
  }
}

export async function requestReviewAPI<T>(path: string, method = "GET", body?: unknown): Promise<T> {
  if (isAppTooOld()) {
    throw new ReviewShareError("app_too_old", 409);
  }
  const owner = credentialOwner();
  const token = getToken();
  const res = await fetch(`${BASE}/api/v1${path}`, {
    method,
    cache: "no-store",
    headers: {
      ...CLIENT_HTTP_HEADERS,
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      "Accept-Language": currentLanguage(),
      Accept: "application/json",
      ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
    },
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  let data: Record<string, unknown> = {};
  try {
    data = (await res.json()) as Record<string, unknown>;
  } catch {
    throw new ReviewShareError("invalid_response", res.status);
  }
  if (!res.ok) {
    if (res.status === 409 && isCompatCode(data.code) && owner === credentialOwner()) {
      noteClientCompatRefusal(data.code, typeof data.error === "string" ? data.error : "");
    }
    throw new ReviewShareError(typeof data.code === "string" ? data.code : "request_failed", res.status);
  }
  return data as T;
}

export function listReviewShares(filter?: { source_machine?: string; source_session?: string }): Promise<{ reviews: ReviewSnapshotSummary[] }> {
  const q = new URLSearchParams();
  if (filter?.source_machine) q.set("source_machine", filter.source_machine);
  if (filter?.source_session) q.set("source_session", filter.source_session);
  const qs = q.toString();
  return requestReviewAPI(`/review-shares${qs ? `?${qs}` : ""}`);
}
