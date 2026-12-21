// The page's own requests, seen from outside lib/api.ts (lib/rum/rum.ts): a wrapper around the global fetch, which
// api.ts reads at each call, so the first screen's code stays as it is. A same-origin request under <base>/api/v1/ is
// timed when the hook takes it (one made during an operation, or one lib/rum/link.ts follows for a retry), with its
// X-Persona-Op-Id, if any, passed on so a write sent again is known as such; one made during an operation also gets
// that operation's headers (`traceparent`, `X-Client-Request-Id`). Any other request goes through untouched, and one
// given no headers keeps its own as they are. A header the caller set itself is never replaced. Never throws.

/** What the operation that takes a request gives it, and hears back. */
export interface RequestHook {
  headers: Record<string, string>;
  /** The response's status as its headers arrive; 0 when it never got there, -1 when it was aborted. */
  end(status: number, at: number): void;
}

export type OnRequest = (method: string, path: string, at: number, opId: string) => RequestHook | null;

type FetchScope = { fetch: typeof fetch };

function requestURL(input: RequestInfo | URL): string {
  if (typeof input === "string") return input;
  if (input instanceof URL) return input.href;
  return input.url;
}

/** Wraps `scope.fetch`; the returned function puts the original back (unless someone wrapped it again since). */
export function hookFetch(scope: FetchScope, opts: { origin: string; base: string; href: () => string; now: () => number; onRequest: OnRequest }): () => void {
  const original = scope.fetch;
  const prefix = `${opts.base}/api/v1/`;
  const wrapped = function (input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    let hook: RequestHook | null = null;
    try {
      const url = new URL(requestURL(input), opts.href());
      if (url.origin === opts.origin && url.pathname.startsWith(prefix)) {
        const method = (init?.method ?? (typeof Request !== "undefined" && input instanceof Request ? input.method : "GET")).toUpperCase();
        const given = new Headers(init?.headers ?? (typeof Request !== "undefined" && input instanceof Request ? input.headers : undefined));
        hook = opts.onRequest(method, url.pathname.slice(prefix.length - 1), opts.now(), given.get("X-Persona-Op-Id") ?? "");
      }
    } catch {
      hook = null;
    }
    // Native fetch wants the global object as its receiver.
    if (!hook) return original.call(globalThis, input, init);
    let next: RequestInit | undefined = init;
    if (Object.keys(hook.headers).length > 0) {
      try {
        const headers = new Headers(init?.headers ?? (typeof Request !== "undefined" && input instanceof Request ? input.headers : undefined));
        for (const [name, value] of Object.entries(hook.headers)) if (!headers.has(name)) headers.set(name, value);
        next = { ...init, headers };
      } catch {
        next = init;
      }
    }
    const taken = hook;
    const pending = original.call(globalThis, input, next);
    pending.then(
      (res) => taken.end(res.status, opts.now()),
      (e: unknown) => taken.end(e instanceof DOMException && e.name === "AbortError" ? -1 : 0, opts.now()),
    );
    return pending;
  } as typeof fetch;
  scope.fetch = wrapped;
  return () => {
    if (scope.fetch === wrapped) scope.fetch = original;
  };
}
