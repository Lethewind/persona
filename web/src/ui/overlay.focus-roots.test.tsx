// @vitest-environment jsdom
// useModalFocus (overlay.ts) moves the focus in from a layout effect. From a passive effect, a dialog in a root of its own
// (askConfirm, What's New) made React throw #177 "Cannot commit the same tree as before" (react/react#37762, React 19.1
// and later). The app's root was holding a Suspense reveal on a timer. The timer fired before the dialog root's passive
// effects had run, so React flushed them first. The focus move ran the app root's blur handler, a synchronous update
// that committed the tree the held commit was about to commit. Real timers and scheduling here: act() would run
// everything in order and hide the race.
import { lazy, Suspense, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, it } from "vitest";
import { Dialog } from "./atoms";

/** React holds a Suspense reveal that comes less than this long after a fallback (FALLBACK_THROTTLE_MS). */
const THROTTLE_MS = 300;

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
async function until(check: () => boolean, what: string, ms = 3000) {
  const end = Date.now() + ms;
  while (!check()) {
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await sleep(1);
  }
}
/** Holds the thread, as a render this long would. */
function hold(ms: number) {
  const end = performance.now() + ms;
  while (performance.now() < end) {
    // the render is still going
  }
}

const roots: Root[] = [];
const hosts: HTMLElement[] = [];
const errors: string[] = [];
const onError = (e: ErrorEvent) => {
  errors.push(String(e.error?.message ?? e.message));
  e.preventDefault();
};
const onUncaught = (e: unknown) => {
  errors.push(String(e instanceof Error ? e.message : e));
};

afterEach(() => {
  for (const root of roots.splice(0)) root.unmount();
  for (const host of hosts.splice(0)) host.remove();
  window.removeEventListener("error", onError);
  process.off("uncaughtException", onUncaught);
  errors.length = 0;
});

function mount(): { host: HTMLElement; root: Root } {
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  hosts.push(host);
  roots.push(root);
  return { host, root };
}

it("a dialog in its own root takes the focus without breaking the app root's held Suspense reveal", async () => {
  window.addEventListener("error", onError);
  process.on("uncaughtException", onUncaught);

  let reveal!: () => void;
  let revealRendered = false;
  function Shown() {
    revealRendered = true;
    return <p>content</p>;
  }
  const Content = lazy(
    () => new Promise<{ default: typeof Shown }>((resolve) => (reveal = () => resolve({ default: Shown }))),
  );
  function App() {
    const [blurs, setBlurs] = useState(0);
    return (
      <>
        <input aria-label="field" onBlur={() => setBlurs((n) => n + 1)} />
        <output>{blurs}</output>
        <Suspense fallback={<p>loading</p>}>
          <Content />
        </Suspense>
      </>
    );
  }
  function SlowDialog() {
    hold(THROTTLE_MS + 50);
    return (
      <Dialog open onClose={() => {}} title="Dialog">
        <p>body</p>
      </Dialog>
    );
  }

  const app = mount();
  app.root.render(<App />);
  await until(() => app.host.textContent?.includes("loading") ?? false, "the fallback");
  app.host.querySelector("input")!.focus();
  reveal();
  await until(() => revealRendered, "the reveal's render");
  await sleep(0);
  // the setup reached the race: the reveal is rendered, and React holds its commit on a timer
  expect(app.host.textContent).toContain("loading");

  // the dialog's render outlasts the hold, so the app root's timer is due before the dialog root's passive effects run
  const dialog = mount();
  dialog.root.render(<SlowDialog />);
  await until(() => document.querySelector("[role=dialog]") !== null, "the dialog");
  await sleep(50);
  expect(errors).toEqual([]);
  await until(() => app.host.textContent?.includes("content") ?? false, "the reveal");
  expect(document.querySelector("[role=dialog]")?.contains(document.activeElement)).toBe(true);
  expect(app.host.querySelector("output")?.textContent).toBe("1");
});
