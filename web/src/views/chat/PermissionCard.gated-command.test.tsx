// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { interactionAsk } from "../../lib/inbox";
import type { Interaction } from "../../lib/types";
import { PermissionBody, PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
// Details opens beside the chat (a sheet here, with no side panel on the page, #24195): what it shows is in the document
const details = () => host.querySelector<HTMLButtonElement>("[data-testid=approval-details-toggle]")!;
const shown = (selector: string) => document.querySelector(selector);
const base: Interaction = { id: "ix_gate", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash" };
const claim = "Just a harmless sign-in check";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("gated command permission card", () => {
  it.each([
    ["en", "Write operation", "Change data in a remote service."],
    ["zh-Hans", "写操作", "更改远程服务中的数据。"],
    ["ja", "書き込み操作", "外部サービスのデータを変更。"],
  ])("describes a pending write without claiming approval in %s", async (language, label, title) => {
    await initI18n(language);
    try {
      const ix: Interaction = {
        ...base,
        tool_name: "Lark",
        tool_input: { command: "lark-cli docs +update" },
        gated_command: { risk: "write", references: ["lark-cli docs +update"], line_count: 1 },
      };
      act(() => root.render(<PermissionCard ix={ix} />));
      expect(host.textContent).toContain(title);
      expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(label);
      expect(interactionAsk(ix)).toBe(`${label} · lark-cli docs +update`);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it.each([
    { risk: "read", command: "lark-cli auth status", label: "lib-inbox.gated_read" },
    { risk: "write", command: "lark-cli im +messages-send", label: "lib-inbox.gated_write" },
  ] as const)("shows the Node's $risk classification and operation", ({ risk, command, label }) => {
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: command,
      tool_input: { command, description: claim, toolSummary: claim },
      gated_command: { risk, references: [command], line_count: 1 },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t(label));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(command);
    expect(host.textContent).not.toContain(claim);
    act(() => details().click());
    expect(shown("[data-gated-command]")?.textContent).toBe(command);
  });

  it("opens the exact script and raw parameters on request without promoting the Agent's description", () => {
    const script = ["set -e", "python3 - <<'PY'", "import subprocess", "subprocess.run(['lark-cli', 'auth', 'status'])", "PY"].join("\n");
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: script,
      reason: claim,
      tool_input: { command: script, description: claim, toolSummary: claim, timeout: 120 },
      gated_command: {
        risk: "unknown", script: true, references: ["lark-cli auth status"], interpreters: ["python3"], line_count: 5, local_files: true,
      },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t("lib-inbox.gated_unknown"));
    const preview = host.querySelector("[data-approval-command-preview]");
    const commandToggle = host.querySelector<HTMLButtonElement>("[data-approval-command-toggle]");
    expect(preview?.textContent).toBe("set -e");
    expect(preview?.classList.contains("truncate")).toBe(true);
    expect(commandToggle?.textContent).toBe(t("ui-disclosure.expand"));
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("false");
    expect(commandToggle?.getAttribute("aria-controls")).toBe(preview?.id);
    act(() => commandToggle!.click());
    expect(preview?.textContent).toBe(script);
    expect(preview?.classList.contains("whitespace-pre-wrap")).toBe(true);
    expect(commandToggle?.textContent).toBe(t("ui-disclosure.collapse"));
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("true");
    act(() => commandToggle!.click());
    expect(preview?.textContent).toBe("set -e");
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("false");
    expect(host.textContent).not.toContain(claim);

    const toggle = details();
    expect(toggle.textContent).toBe(t("ui-disclosure.details"));
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(shown("[data-gated-command]")?.textContent).toBe(script);
    // the raw parameters are the Original under Details: named, closed, then whole with Copy (#24195)
    const parameters = shown("[data-approval-parameters]")!;
    const json = JSON.stringify({ description: claim, toolSummary: claim, timeout: 120 }, null, 2);
    expect(parameters.textContent).toContain(t("chat-interactions.gated_parameters"));
    expect(parameters.textContent).not.toContain(json);
    act(() => parameters.querySelector<HTMLButtonElement>("[data-testid=approval-parameters-original] button")!.click());
    expect(parameters.textContent).toContain(json);
    expect(parameters.querySelector("[data-copy-original]")).not.toBeNull();

    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(shown("[data-gated-command]")).toBeNull();
    expect(host.textContent).not.toContain(claim);
  });

  it("keeps the extra approval step for a script routed to the owner with unverified effects", () => {
    act(() => root.render(<PermissionCard ix={{
      ...base,
      tool_name: "Lark",
      outward_write: true,
      message_preview: { body: "Review script output" },
      tool_input: { command: "python3 review.py lark-cli", description: claim },
      gated_command: { risk: "unknown", script: true, references: ["lark-cli"], line_count: 1 },
    }} />));
    expect(host.textContent).toContain(t("chat-interactions.gated_script_unknown"));
    expect(host.textContent).toContain(t("approval-impact.external"));
    const allow = [...host.querySelectorAll<HTMLButtonElement>("[data-card-actions] button")]
      .find((button) => button.textContent === t("chat-interactions.allow"))!;
    act(() => allow.click());
    expect(host.textContent).toContain(t("approval-impact.confirm"));
  });

  it("shows a trusted node-generated summary alongside an ID-only classified command, without promoting unknown summaries", () => {
    const trusted = 'Reply to Alex in #release-notes: "Shipped v2"';
    const command = "lark-cli im +messages-reply --message-id om_123 --text 'Shipped v2'";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: trusted,
      tool_input: { command },
      gated_command: { risk: "write", references: ["lark-cli im +messages-reply"], line_count: 1 },
    }} />));
    act(() => details().click());
    expect(shown("[data-gated-trusted-summary]")?.textContent).toBe(trusted);
    expect(shown("[data-gated-command]")?.textContent).toBe(command);

    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: claim,
      tool_input: { command },
      gated_command: { risk: "unknown", references: ["lark-cli im +messages-reply"], line_count: 1 },
    }} />));
    expect(shown("[data-gated-trusted-summary]")).toBeNull();
    expect(host.textContent).not.toContain(claim);
  });

  it("keeps Details for a complete short command and preserves exact trailing newlines", () => {
    const oneLineWithNewline = "lark-cli auth status\n";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { command: oneLineWithNewline },
      gated_command: { risk: "read", references: ["lark-cli auth status"], line_count: 1 },
    }} />));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(oneLineWithNewline.trimEnd());
    expect(shown("[data-gated-command]")).toBeNull();
    act(() => details().click());
    expect(shown("[data-gated-command]")?.textContent).toBe(oneLineWithNewline);
    expect(details().textContent).toBe(t("ui-disclosure.hide"));
    expect(shown("[data-approval-parameters]")).toBeNull();

    const twoLinesWithNewline = "lark-cli docs +update --doc d1\necho done\n";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { command: twoLinesWithNewline },
      gated_command: { risk: "write", references: ["lark-cli docs +update"], line_count: 2 },
    }} />));
    expect(shown("[data-gated-command]")?.textContent).toBe(twoLinesWithNewline);
  });

  it("preserves argument boundaries for commands supplied as an array", () => {
    const cmd = ["git", "log", "--grep", "release notes"];
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { cmd, timeout: 60 },
    }} />));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(JSON.stringify(cmd));
    expect(shown("[data-approval-parameters]")).toBeNull();
    act(() => details().click());
    expect(shown("[data-approval-command]")?.textContent).toBe(JSON.stringify(cmd));
    const parameters = shown("[data-approval-parameters]")!;
    const original = parameters.querySelector<HTMLButtonElement>("[data-testid=approval-parameters-original] button")!;
    expect(parameters.textContent).not.toContain("timeout");
    act(() => original.click());
    expect(parameters.textContent).toContain(JSON.stringify({ cmd, timeout: 60 }, null, 2));
  });
});

describe("approval command collapsible row", () => {
  const preview = () => host.querySelector<HTMLDivElement>("[data-approval-command-preview]");
  const toggle = () => host.querySelector<HTMLButtonElement>("[data-approval-command-toggle]");

  it.each([
    ["en", "Expand", "Collapse"],
    ["zh-Hans", "展开", "收起"],
    ["ja", "展開", "折りたたむ"],
  ])("uses concise Expand / Collapse wording in %s", async (language, expandLabel, collapseLabel) => {
    await initI18n(language);
    try {
      const multiline = "echo first\necho second\necho third";
      act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: multiline } }} />));
      expect(preview()?.textContent).toBe("echo first");
      expect(toggle()?.textContent).toBe(expandLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");

      act(() => toggle()!.click());
      expect(preview()?.textContent).toBe(multiline);
      expect(toggle()?.textContent).toBe(collapseLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");

      act(() => toggle()!.click());
      expect(preview()?.textContent).toBe("echo first");
      expect(toggle()?.textContent).toBe(expandLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("omits the toggle for short single-line commands", () => {
    act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: "git status" } }} />));
    expect(preview()?.textContent).toBe("git status");
    expect(preview()?.classList.contains("truncate")).toBe(true);
    expect(toggle()).toBeNull();
  });

  it("shows the toggle when a single-line command overflows horizontally and expands in place", () => {
    const longLine = "git log --oneline --decorate --graph --stat --all --grep='release notes' --author='example'";
    const sw = vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(600);
    const cw = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(240);
    try {
      act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: longLine } }} />));
      expect(preview()?.textContent).toBe(longLine);
      expect(preview()?.classList.contains("truncate")).toBe(true);
      expect(toggle()?.textContent).toBe(t("ui-disclosure.expand"));

      act(() => preview()!.click());
      expect(preview()?.classList.contains("whitespace-pre-wrap")).toBe(true);
      expect(toggle()?.textContent).toBe(t("ui-disclosure.collapse"));
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");

      act(() => toggle()!.click());
      expect(preview()?.classList.contains("truncate")).toBe(true);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    } finally {
      sw.mockRestore();
      cw.mockRestore();
    }
  });

  it("resets expanded state when switching to a different interaction id", () => {
    const first = { ...base, id: "ix_first", tool_input: { command: "echo one\necho two" } };
    const second = { ...base, id: "ix_second", tool_input: { command: "echo alpha\necho beta" } };
    act(() => root.render(<PermissionBody ix={first} />));
    act(() => toggle()!.click());
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
    expect(preview()?.textContent).toBe("echo one\necho two");

    act(() => root.render(<PermissionBody ix={second} />));
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    expect(preview()?.textContent).toBe("echo alpha");
  });

  it("lets Enter on the focused toggle button expand without triggering card-level Allow", () => {
    const fetcher = vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetcher);
    try {
      const ix: Interaction = {
        ...base,
        id: "ix_keys",
        tool_input: { command: "echo one\necho two" },
      };
      act(() => root.render(<PermissionCard ix={ix} />));
      const button = toggle()!;
      act(() => button.focus());
      expect(document.activeElement).toBe(button);

      let defaultPrevented = false;
      act(() => {
        const event = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
        button.dispatchEvent(event);
        defaultPrevented = event.defaultPrevented;
        if (!event.defaultPrevented) button.click();
      });

      expect(defaultPrevented).toBe(false);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
      expect(preview()?.textContent).toBe("echo one\necho two");
      expect(fetcher).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
