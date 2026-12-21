// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const card: Interaction = {
  id: "ix_read", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash",
  tool_input: { command: "cat reports/summary.txt" }, read_only_command: true,
};
const subtitle = () => host.querySelector("[role=status]")?.textContent ?? "";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("read-only command its computer did not confirm", () => {
  it.each([
    ["en", "May read files outside its working directory"],
    ["zh-Hans", "可能会读到工作目录外面的文件"],
    ["ja", "作業ディレクトリの外のファイルを読む可能性があります"],
  ])("says so in one plain line in %s", async (language, line) => {
    await initI18n(language);
    try {
      act(() => root.render(<PermissionCard ix={{ ...card, read_paths_unconfirmed: true }} />));
      expect(subtitle()).toContain(line);
      act(() => root.render(<PermissionCard ix={card} />));
      expect(subtitle()).not.toContain(line);
    } finally {
      await initI18n("zh-Hans");
    }
  });
});
