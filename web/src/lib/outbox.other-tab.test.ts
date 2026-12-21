// @vitest-environment jsdom
// restoreOutbox reads every key in localStorage only when something it keeps may have changed: this page's own writes,
// or another tab's, which reach this page as a storage event. A copy another tab accepted comes back on the next
// transcript update, as before.
import { beforeEach, expect, it } from "vitest";
import { resetRestoredForTests, restoreOutbox } from "./outbox";
import { getState } from "./store";

beforeEach(() => {
  localStorage.clear();
  resetRestoredForTests();
});

it("reads the kept copies again once another tab changed one", () => {
  restoreOutbox("m", "s");
  const now = Date.now();
  localStorage.setItem("outbox-msg:m/s/elsewhere", JSON.stringify({ id: "elsewhere", text: "Sent from another tab", at: now, state: "sent", acceptedAt: now }));
  restoreOutbox("m", "s");
  expect(getState().outbox["m/s"]).toBeUndefined();

  window.dispatchEvent(new StorageEvent("storage", { key: "outbox-msg:m/s/elsewhere" }));
  restoreOutbox("m", "s");
  expect(getState().outbox["m/s"]).toMatchObject([{ id: "elsewhere", state: "sent", restored: true }]);
});
