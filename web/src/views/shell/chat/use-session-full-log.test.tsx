// @vitest-environment jsdom
// The ··· "Expand full log / Restore default fold" override is session-local (#35466): it starts folded, toggles for
// the active conversation, and resets to the default fold when the session changes.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { useSessionFullLog } from "./use-session-full-log";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let current: { fullLog: boolean; toggleFullLog: () => void } | undefined;

function Probe({ sid }: { sid: string | undefined }) {
  current = useSessionFullLog(sid);
  return null;
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const render = (sid: string | undefined) => act(() => root.render(<Probe sid={sid} />));

describe("useSessionFullLog", () => {
  it("starts on the default fold and toggles the temporary full log", () => {
    render("c1");
    expect(current?.fullLog).toBe(false);
    act(() => current?.toggleFullLog());
    expect(current?.fullLog).toBe(true);
    act(() => current?.toggleFullLog());
    expect(current?.fullLog).toBe(false);
  });

  it("resets to the default fold when the session id changes and never carries an expansion across sessions", () => {
    render("c1");
    act(() => current?.toggleFullLog());
    expect(current?.fullLog).toBe(true);
    // Switching to another conversation clears the temporary expansion.
    render("c2");
    expect(current?.fullLog).toBe(false);
    // Toggling in c2 then switching back to c1 starts folded again; the earlier expansion is not remembered.
    act(() => current?.toggleFullLog());
    expect(current?.fullLog).toBe(true);
    render("c1");
    expect(current?.fullLog).toBe(false);
  });

  it("tolerates an undefined session id and keeps toggling", () => {
    render(undefined);
    expect(current?.fullLog).toBe(false);
    act(() => current?.toggleFullLog());
    expect(current?.fullLog).toBe(true);
    render("c1");
    expect(current?.fullLog).toBe(false);
  });
});
