// @vitest-environment jsdom
// Settings › Labs' local terminal output trial as a configuration source (labs-terminal.ts). The terminal renderer
// switch that shared this module graduated in #36568; its old key is only checked to stay untouched.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { parseDocument, type ConfigurationDocument } from "./configuration/contract";
import { TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputEnabled } from "./labs";
import { terminalLocalOutputLabsSource } from "./labs-terminal";

const KEY = "persona.terminal.webgl";

beforeEach(() => localStorage.clear());
afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("the local terminal output Lab", () => {
  const localOutput = terminalLocalOutputLabsSource();
  const readOutput = async () => await localOutput.read() as ConfigurationDocument;
  const saveOutput = (doc: ConfigurationDocument, enabled: boolean) => localOutput.update({
    schema_version: 1, id: doc.id, revision: doc.revision, changes: { local_output: enabled },
  });

  it("defaults to off and leaves unknown or unreadable values off", async () => {
    const doc = await readOutput();
    expect(parseDocument(doc).writable).toBe(true);
    expect(doc.values).toEqual({ local_output: false });
    expect(doc.groups[0].fields[0]).toMatchObject({ id: "local_output", kind: "toggle", default: false });
    localStorage.setItem(TERMINAL_LOCAL_OUTPUT_KEY, "unknown");
    expect(terminalLocalOutputEnabled()).toBe(false);
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new DOMException("denied", "SecurityError"); });
    expect(terminalLocalOutputEnabled()).toBe(false);
  });

  it("notifies views of toggles, cross-tab disable and reset, and leaves the retired renderer key alone", async () => {
    localStorage.setItem(KEY, "0");
    const heard: boolean[] = [];
    const unsubscribe = localOutput.subscribe!(() => heard.push(terminalLocalOutputEnabled()));
    try {
      const start = await readOutput();
      const enabled = await saveOutput(start, true) as ConfigurationDocument;
      expect(enabled.values).toEqual({ local_output: true });
      await expect(saveOutput(start, false)).rejects.toMatchObject({ code: "configuration_conflict" });

      localStorage.removeItem(TERMINAL_LOCAL_OUTPUT_KEY);
      window.dispatchEvent(new StorageEvent("storage", { key: TERMINAL_LOCAL_OUTPUT_KEY }));
      const reenabled = await saveOutput(await readOutput(), true) as ConfigurationDocument;
      await localOutput.update({ schema_version: 1, id: reenabled.id, revision: reenabled.revision, reset: ["local_output"] });
      expect(heard).toEqual([true, false, true, false]);
      expect(localStorage.getItem(KEY)).toBe("0");
      expect(localStorage.getItem(TERMINAL_LOCAL_OUTPUT_KEY)).toBeNull();
    } finally {
      unsubscribe();
    }
    window.dispatchEvent(new StorageEvent("storage", { key: TERMINAL_LOCAL_OUTPUT_KEY }));
    expect(heard).toHaveLength(4);
  });
});
