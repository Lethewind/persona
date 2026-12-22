// To-do pushes arrive in bursts. This loop loads on the first push, after the first screen: settle a short window,
// check the cheap hub-wide revision when one is available, and read the complete list only when it changed.
// While the list keeps changing (agents working on several to-dos), complete reads that pushes cause are at least
// TODO_PUSH_MIN_GAP apart: a hub pushing about once a second had one tab read the whole list (megabytes) 50–60
// times a minute. The first change after a quiet spell still reads after the short settle; the page's own changes
// never wait (store.ts refreshTodos).
import type { api } from "./api";

type Hooks = [
  revision: () => string,
  refresh: () => Promise<void>,
  inFront: () => boolean,
  request: typeof api,
  refreshDetails: () => void,
  /**
   * Revision endpoint for the active backbone. The strict domain backbone uses `GET /tasks/revision`
   * (`X-Persona-Tasks-Revision`); an N-1 legacy hub keeps `GET /todos/revision`. Defaults to the canonical route.
   */
  revisionPath?: () => string,
  /**
   * Whether the revision validator covers the whole merged list. The legacy `/todos/revision` does; the strict
   * `/tasks/revision` covers only the Core snapshot, so a 304 there must still take the coarse merged refresh
   * (which re-reads the personal domain). Defaults to true (legacy behavior).
   */
  revisionCoversWholeList?: () => boolean,
];

const TODO_PUSH_SETTLE = 200;
const TODO_PUSH_MIN_GAP = 2000;
let hooks: Hooks | undefined;
let lastPushedRead = -Infinity; // when a push last started a complete read
let pushedRead = false;
let pushedAgain = false;
let pushedHidden = false;
let pushedTimer: ReturnType<typeof setTimeout> | undefined;
let pushedEpoch = 0;

async function refreshPushedTodos(epoch: number) {
  const h = hooks!;
  const revision = h[0]();
  if (!revision) {
    lastPushedRead = Date.now();
    await h[1]();
    return;
  }
  let status = 0;
  try {
    await h[3](h[5] ? h[5]() : "/tasks/revision", {
      headers: { "If-None-Match": revision },
      onResponse: (_headers, code) => { status = code; },
    });
    if (epoch !== pushedEpoch) return;
    if (status === 304) {
      h[4]();
      // A Core-only revision does not witness the personal domain: keep the coarse merged refresh so a personal
      // push is never swallowed by a Core 304. Legacy whole-list revisions keep the cheap details-only path.
      if (h[6] && h[6]() === false) {
        // fall through to the full read below
      } else {
        return;
      }
    }
  } catch {
    // A manager can become old or unavailable between hello and this request. The original full read is the fallback
    // for 404/409/503 and network failures alike, and remains responsible for the page's error state.
  }
  if (epoch !== pushedEpoch) return;
  if (!h[2]()) {
    pushedHidden = true;
    return;
  }
  lastPushedRead = Date.now();
  await h[1]();
}

function run() {
  const h = hooks!;
  if (!h[2]()) {
    pushedHidden = true;
    return;
  }
  pushedHidden = false;
  if (pushedRead) {
    pushedAgain = true;
    return;
  }
  if (pushedTimer !== undefined) return;
  const epoch = pushedEpoch;
  pushedTimer = setTimeout(() => {
    pushedTimer = undefined;
    if (epoch !== pushedEpoch) return;
    if (!h[2]()) {
      pushedHidden = true;
      return;
    }
    pushedRead = true;
    void refreshPushedTodos(epoch).finally(() => {
      if (epoch !== pushedEpoch) return;
      pushedRead = false;
      if (!pushedAgain && !pushedHidden) return;
      pushedAgain = false;
      pushedHidden = false;
      run();
    });
  }, Math.max(TODO_PUSH_SETTLE, lastPushedRead + TODO_PUSH_MIN_GAP - Date.now()));
}

export function push(h: Hooks) {
  hooks = h;
  run();
}

/** The login reset in store calls this synchronously once this lazy loop has loaded. */
export function reset() {
  pushedEpoch++;
  clearTimeout(pushedTimer);
  pushedTimer = undefined;
  pushedRead = false;
  pushedAgain = false;
  pushedHidden = false;
  lastPushedRead = -Infinity;
}

if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (hooks && document.visibilityState === "visible" && pushedHidden) run();
  });
}
