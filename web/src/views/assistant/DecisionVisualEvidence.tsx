import { Suspense, useEffect, useRef, useState } from "react";
import { ApiError, apiBlob, credentialOwner } from "../../lib/api";
import { safeWebURL } from "../../lib/format";
import { defaultManager, MANAGER_HEADER } from "../../lib/manager-choice";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import type { Todo, TodoAsk } from "../../lib/todos";

const ImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));

/**
 * Strict grammar for the task id segment shared by the `/tasks` and legacy `/todos` image domains.
 * Canonical ids are `todo_<hex>`; the suffix set also covers the `todo-…` fixtures and other safe
 * ids, while excluding dots, slashes and any decoded separator so an encoded traversal cannot pass.
 */
const DECISION_IMAGE_ID_RE = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
/** Hub manager ids match the server's `busManagerID` (`^[a-z][a-z0-9-]{0,31}$`). */
const DECISION_IMAGE_MANAGER_RE = /^[a-z][a-z0-9-]{0,31}$/;
/**
 * The decision image key after `decision-`: the server stamps `AskedAt.UTC().Format(RFC3339Nano)`
 * (an optional 1–9 digit fraction, always `Z` for UTC) followed by `-<non-negative index>`.
 */
const DECISION_IMAGE_KEY_RE =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?Z-(\d+)$/;

export interface ParsedDecisionImagePath {
  /** The domain the URL targets: the new Core `/tasks` read path or the legacy `/todos` twin. */
  domain: "tasks" | "todos";
  /** Decoded, grammar-checked task id segment. */
  id: string;
  /** The full key after the `decision-` prefix (timestamp-index). */
  key: string;
  /** Validated optional `?manager=` selector; undefined when absent. */
  manager?: string;
  /** The validated absolute API path (identity key for the blob cache). */
  path: string;
}

/**
 * Validates a decision-evidence image URL against both legal domains
 * (`/api/v1/tasks/{id}/images/decision-…` and `/api/v1/todos/{id}/images/decision-…`).
 *
 * The task id is checked against a strict grammar and, when `expectedId` is supplied (the row this
 * evidence belongs to), must equal it after decoding. The image key must be a real RFC3339Nano UTC
 * stamp plus a safe non-negative index. An optional `?manager=` parameter is the only query key
 * accepted and its value must be a legal manager id. Anything else — traversal, encoded separators,
 * protocol-relative URLs, extra/duplicate query params, malformed keys — returns `null`.
 */
export function parseDecisionImagePath(raw: unknown, expectedId?: string): ParsedDecisionImagePath | null {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > 2048) return null;
  // Only same-origin absolute API paths. Reject protocol-relative (`//host`), full URLs, backslashes
  // and fragments before the structural match.
  if (!raw.startsWith("/api/v1/") || raw.includes("//") || raw.includes("\\") || raw.includes("#") || /\s/.test(raw)) {
    return null;
  }
  const queryIndex = raw.indexOf("?");
  const pathPart = queryIndex >= 0 ? raw.slice(0, queryIndex) : raw;
  const queryPart = queryIndex >= 0 ? raw.slice(queryIndex + 1) : "";
  const match = /^\/api\/v1\/(tasks|todos)\/([^/]+)\/images\/(decision-[^/]+)$/.exec(pathPart);
  if (!match) return null;
  const [, domain, idSegment, imageSegment] = match;

  let id: string;
  try {
    id = decodeURIComponent(idSegment);
  } catch {
    return null;
  }
  if (!DECISION_IMAGE_ID_RE.test(id)) return null;
  if (expectedId !== undefined) {
    let expected = expectedId;
    try {
      expected = decodeURIComponent(expectedId);
    } catch {
      expected = expectedId;
    }
    if (id !== expected || !DECISION_IMAGE_ID_RE.test(expected)) return null;
  }

  const key = imageSegment.slice("decision-".length);
  const keyMatch = DECISION_IMAGE_KEY_RE.exec(key);
  if (!keyMatch) return null;
  // Structural digits are not enough: reject calendar rollover (e.g. month 13, Feb 30 or hour 99) that a loose
  // Date.parse would normalize, and reject unsafe/negative indexes.
  const [, yearS, monthS, dayS, hourS, minuteS, secondS, indexS] = keyMatch;
  const year = Number(yearS);
  const month = Number(monthS);
  const day = Number(dayS);
  const hour = Number(hourS);
  const minute = Number(minuteS);
  const second = Number(secondS);
  const index = Number(indexS);
  if (
    month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59
    || !Number.isSafeInteger(index) || index < 0
  ) {
    return null;
  }
  const daysInMonth = new Date(Date.UTC(year, month, 0)).getUTCDate();
  if (day > daysInMonth) return null;

  let manager: string | undefined;
  if (queryPart) {
    let managerOccurrences = 0;
    for (const pair of queryPart.split("&")) {
      const equals = pair.indexOf("=");
      const rawKey = equals < 0 ? pair : pair.slice(0, equals);
      const rawValue = equals < 0 ? "" : pair.slice(equals + 1);
      let queryKey: string;
      let queryValue: string;
      try {
        queryKey = decodeURIComponent(rawKey);
        queryValue = decodeURIComponent(rawValue);
      } catch {
        return null;
      }
      if (queryKey !== "manager") return null; // this route carries only the manager selector
      managerOccurrences += 1;
      if (managerOccurrences > 1 || !DECISION_IMAGE_MANAGER_RE.test(queryValue)) return null;
      manager = queryValue;
    }
  }

  return { domain: domain as "tasks" | "todos", id, key, manager, path: raw };
}

// Bounded retries for a failed image. The hub flattens some transient legacy source-read
// failures (a node briefly unreachable or a read timeout) into a 404, so a 404 is not treated
// as permanently gone until this budget is spent. Unchanged 304 polls keep the same `shots`
// reference and do not re-run the reconciliation effect; these timers also retry on that path.
const MAX_FETCH_ATTEMPTS = 4; // initial attempt plus three retries
const RETRY_DELAYS_MS = [1_000, 3_000, 8_000] as const;
// Statuses that cannot recover by retrying from this client. 404 is deliberately excluded:
// the decision-image route collapses transient source reads into it (see todo_images.go).
const PERMANENT_STATUSES = new Set([400, 401, 403, 410]);

/** Visual evidence shared by the Needs you tray and overview decision rows. */
export function DecisionVisualEvidence({ ask, todo }: { ask: TodoAsk; todo: Pick<Todo, "id" | "manager"> }) {
  const [open, setOpen] = useState<string>();
  const [files, setFiles] = useState<Record<string, string>>({});
  // Image URLs the hub could not serve (deterministic rejection or a transient read failure).
  const [failed, setFailed] = useState<Record<string, boolean>>({});
  const manager = todo.manager ?? defaultManager();
  const owner = credentialOwner();
  const todoId = todo.id;
  const shots = ask.visual_evidence?.screenshots;
  // Per-path blob registry: a loaded image stays mounted across polling refreshes (which re-parse
  // the JSON into fresh array/object references) instead of being revoked and refetched. Failed
  // paths are not in this map, so the next refresh retries them and recovers from transient errors.
  const blobUrlsRef = useRef(new Map<string, string>());
  const inflightRef = useRef(new Set<string>());
  const controllersRef = useRef(new Map<string, AbortController>());
  // Paths whose bounded retry budget is spent, including a 404 after retries. They stay marked
  // unavailable and are not refetched until the list identity or scope changes.
  const terminalFailedRef = useRef(new Set<string>());
  // Attempts already made per path and pending backoff timers, so unchanged 304 polls still retry.
  const attemptsRef = useRef(new Map<string, number>());
  const timersRef = useRef(new Map<string, ReturnType<typeof setTimeout>>());

  function isLoadablePath(path: string | undefined): path is string {
    return parseDecisionImagePath(path, todoId) !== null;
  }

  function isPermanentBlobError(error: unknown): boolean {
    if (!(error instanceof ApiError)) return false;
    return PERMANENT_STATUSES.has(error.status);
  }

  // A change of todo scope, manager or owner invalidates every cached blob and in-flight request.
  const firstScopeRef = useRef(true);
  useEffect(() => {
    if (firstScopeRef.current) {
      firstScopeRef.current = false;
      return;
    }
    controllersRef.current.forEach((controller) => controller.abort());
    controllersRef.current.clear();
    timersRef.current.forEach((timer) => clearTimeout(timer));
    timersRef.current.clear();
    inflightRef.current.clear();
    terminalFailedRef.current.clear();
    attemptsRef.current.clear();
    blobUrlsRef.current.forEach((url) => URL.revokeObjectURL(url));
    blobUrlsRef.current.clear();
    setFiles({});
    setFailed({});
  }, [todoId, manager, owner]);

  // Revoke every blob and cancel every retry on unmount.
  useEffect(() => {
    const controllers = controllersRef.current;
    const blobUrls = blobUrlsRef.current;
    const timers = timersRef.current;
    return () => {
      controllers.forEach((controller) => controller.abort());
      blobUrls.forEach((url) => URL.revokeObjectURL(url));
      timers.forEach((timer) => clearTimeout(timer));
      controllers.clear();
      blobUrls.clear();
      timers.clear();
      inflightRef.current.clear();
      terminalFailedRef.current.clear();
      attemptsRef.current.clear();
    };
  }, []);

  // Reconcile the latest screenshot list. A fresh `shots` reference (a 200 poll that re-parsed the
  // JSON) kicks a failed path immediately; a 304 poll keeps the same reference and does not rerun
  // this effect, so pending backoff timers perform the retry instead. Loaded/in-flight/terminal
  // paths are skipped, so successful images never churn or flash.
  useEffect(() => {
    const clearTimer = (path: string) => {
      const timer = timersRef.current.get(path);
      if (timer) clearTimeout(timer);
      timersRef.current.delete(path);
    };

    const attemptFetch = (path: string) => {
      if (blobUrlsRef.current.has(path) || inflightRef.current.has(path) || terminalFailedRef.current.has(path)) return;
      clearTimer(path);
      const controller = new AbortController();
      controllersRef.current.set(path, controller);
      inflightRef.current.add(path);
      void apiBlob(path.slice("/api/v1".length), {
        signal: controller.signal,
        tokenOwner: owner,
        headers: { [MANAGER_HEADER]: manager },
      })
        .then((blob) => {
          if (controller.signal.aborted || credentialOwner() !== owner) return;
          if (controllersRef.current.get(path) === controller) {
            controllersRef.current.delete(path);
            inflightRef.current.delete(path);
          }
          clearTimer(path);
          attemptsRef.current.delete(path);
          const url = URL.createObjectURL(blob);
          blobUrlsRef.current.set(path, url);
          terminalFailedRef.current.delete(path);
          setFiles((previous) => ({ ...previous, [path]: url }));
          setFailed((previous) => {
            if (!previous[path]) return previous;
            const next = { ...previous };
            delete next[path];
            return next;
          });
        })
        .catch((error: unknown) => {
          if (controller.signal.aborted || credentialOwner() !== owner) return;
          if (controllersRef.current.get(path) === controller) {
            controllersRef.current.delete(path);
            inflightRef.current.delete(path);
          }
          // A rejected path or a vanished file must leave an explicit marker, not just a bare label (#28548).
          setFailed((previous) => (previous[path] ? previous : { ...previous, [path]: true }));

          const attempt = (attemptsRef.current.get(path) ?? 0) + 1;
          attemptsRef.current.set(path, attempt);
          // 401/403/… are permanent. 404 is retried because the route collapses transient source
          // reads (a node outage/timeout) into it; only the bounded budget makes it terminal.
          if (isPermanentBlobError(error) || attempt >= MAX_FETCH_ATTEMPTS) {
            terminalFailedRef.current.add(path);
            clearTimer(path);
            return;
          }
          const delay = RETRY_DELAYS_MS[attempt - 1] ?? RETRY_DELAYS_MS[RETRY_DELAYS_MS.length - 1];
          const timer = setTimeout(() => {
            timersRef.current.delete(path);
            attemptFetch(path);
          }, delay);
          timersRef.current.set(path, timer);
        });
    };

    const wanted = new Set<string>();
    for (const shot of shots?.slice(0, 4) ?? []) {
      const path = shot.image_url;
      // The server marks deterministically rejected images unavailable and sends no URL for them.
      if (shot.unavailable || !isLoadablePath(path)) continue;
      wanted.add(path);
      if (blobUrlsRef.current.has(path) || inflightRef.current.has(path) || terminalFailedRef.current.has(path)) continue;
      // A fresh poll supersedes the pending backoff and retries immediately; the shared attempt
      // count still bounds the total number of requests for this path.
      attemptFetch(path);
    }

    // Reclaim every path that left the list (image_url changed, the shot became unavailable, or the
    // list shrank): revoke loaded blobs, abort requests in flight and cancel pending retries,
    // including transient failures that only live in the timer/attempt maps (ARK P3).
    const tracked = new Set([
      ...blobUrlsRef.current.keys(),
      ...controllersRef.current.keys(),
      ...terminalFailedRef.current,
      ...timersRef.current.keys(),
      ...attemptsRef.current.keys(),
    ]);
    for (const path of tracked) {
      if (wanted.has(path)) continue;
      const url = blobUrlsRef.current.get(path);
      if (url) URL.revokeObjectURL(url);
      blobUrlsRef.current.delete(path);
      controllersRef.current.get(path)?.abort();
      controllersRef.current.delete(path);
      inflightRef.current.delete(path);
      terminalFailedRef.current.delete(path);
      clearTimer(path);
      attemptsRef.current.delete(path);
      setFiles((previous) => {
        if (!(path in previous)) return previous;
        const next = { ...previous };
        delete next[path];
        return next;
      });
      setFailed((previous) => {
        if (!(path in previous)) return previous;
        const next = { ...previous };
        delete next[path];
        return next;
      });
    }
    // `isLoadablePath` and the refs are stable; `shots` is the per-refresh retry trigger.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [shots, todoId, manager, owner]);
  const screenshots = (ask.visual_evidence?.screenshots ?? []).slice(0, 4);
  const images = screenshots.flatMap((shot, index) => {
    const url = files[shot.image_url ?? ""] || safeWebURL(shot.preview_url);
    if (!url) return [];
    const name = shot.label?.trim() || t("todos.image_label", { n: index + 1 });
    return [{ id: `decision-visual-${index}`, name, url, caption: shot.caption?.trim() }];
  });
  if (!screenshots.length) return null;
  const start = images.findIndex((image) => image.id === open);
  const isUnavailable = (shot: (typeof screenshots)[number]) =>
    shot.unavailable === true || (!!shot.image_url && failed[shot.image_url] === true);
  return (
    <section data-decision-visual-evidence aria-label={t("todos.images_section", { count: screenshots.length })} className="flex min-w-0 flex-col gap-1.5 pt-1">
      <span className="text-submeta font-medium text-ink-3">{t("todos.images_section", { count: screenshots.length })}</span>
      <div className="flex min-w-0 flex-wrap gap-2">
        {images.map((image) => (
          <button key={image.id} type="button" onClick={() => setOpen(image.id)} className="group flex w-40 min-w-0 flex-col gap-1 text-left" aria-label={t("todos.image_open", { name: image.name })}>
            <img src={image.url} alt={image.name} className="h-24 w-40 rounded-control object-cover ring-1 ring-inset ring-line transition-shadow group-hover:ring-2 group-hover:ring-accent" />
            <span className="truncate text-label font-medium text-ink-2">{image.name}</span>
            {image.caption && <span className="truncate text-submeta text-ink-3">{image.caption}</span>}
          </button>
        ))}
      </div>
      {screenshots.map((shot, index) => {
        if (images.some((image) => image.id === `decision-visual-${index}`)) return null;
        const name = shot.label?.trim() || t("todos.image_label", { n: index + 1 });
        return (
          <span
            key={`missing-${index}`}
            data-image-unavailable={isUnavailable(shot) ? "true" : undefined}
            className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 text-submeta text-ink-3"
          >
            <span className="truncate">{name}</span>
            {isUnavailable(shot) && (
              <span className="shrink-0 font-medium text-ink-3">{t("todos.image_unavailable")}</span>
            )}
          </span>
        );
      })}
      {start >= 0 && (
        <Suspense fallback={null}>
          <ImageViewer images={images.map((image) => ({ id: image.id, src: image.url, label: image.name, name: image.name }))} start={start} onClose={() => setOpen(undefined)} />
        </Suspense>
      )}
    </section>
  );
}
