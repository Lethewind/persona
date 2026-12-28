// @vitest-environment jsdom
// Every change is conditional on the snapshot shown in Settings.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import type { CompanionBot } from "../../../lib/feishu-bot";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { FeishuCompanions } from "./FeishuCompanions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const inbox: CompanionBot = { kind: "inbox", name: "Inbox", icon: "", app_id: "cli_inboxbot01" };
const helper: CompanionBot = { kind: "other", name: "Helper", icon: "H", app_id: "cli_helperbot1" };

const read = vi.fn();
const request = vi.fn();
const client = { read, request } as unknown as ScopedAssistantClient;

let host: HTMLDivElement;
let root: Root;
const render = () => act(async () => root.render(<FeishuCompanions client={client} />));
const buttons = (text: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === text);
const click = (el: HTMLElement) => act(async () => el.click());
const type = (label: string, value: string) =>
  act(() => {
    const el = host.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`)!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
const sent = () => request.mock.calls.map(([, mutation]) => mutation.json.bots);

beforeEach(() => {
  read.mockReset();
  request.mockReset();
  request.mockImplementation(async (_path, mutation) => mutation.json);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("FeishuCompanions", () => {
  it.each([403, 404, 405])("stays hidden on %i", async (status) => {
    read.mockRejectedValue(new ApiError(status, "no", {}));
    await render();
    expect(host.textContent).toBe("");
  });

  it("shows a failed read and retries it", async () => {
    read.mockRejectedValueOnce(new ApiError(503, "Unavailable for now", {}));
    read.mockResolvedValueOnce({ bots: [inbox] });
    await render();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Unavailable for now");
    await click(buttons(t("settings-feishubot.companions_refresh"))[0]);
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).toContain(inbox.app_id);
  });

  it("saves an addition against the displayed empty list", async () => {
    read.mockResolvedValueOnce({ bots: [] });
    await render();
    expect(host.textContent).toContain(t("settings-feishubot.companions_empty"));
    await click(buttons(t("settings-feishubot.companions_add"))[0]);
    expect(buttons(t("common.save"))[0].disabled).toBe(true);
    type(t("settings-feishubot.companions_name"), " Helper ");
    type(t("settings-feishubot.companions_icon"), "H");
    type(t("settings-feishubot.companions_app_id"), helper.app_id);
    await click(buttons(t("common.save"))[0]);
    expect(read).toHaveBeenLastCalledWith("/assistant/feishu/companions", { fresh: true });
    expect(request).toHaveBeenCalledWith("/assistant/feishu/companions", {
      method: "PUT", json: { expected_bots: [], bots: [{ ...helper, kind: "inbox" }] },
    });
    expect(host.querySelector("form")).toBeNull();
  });

  it("updates an entry in place", async () => {
    read.mockResolvedValue({ bots: [inbox, helper] });
    await render();
    await click(buttons(t("settings-feishubot.companions_edit"))[0]);
    type(t("settings-feishubot.companions_name"), "Mail");
    await click(buttons(t("common.save"))[0]);
    expect(sent()).toEqual([[{ ...inbox, name: "Mail" }, helper]]);
  });

  it.each(["add", "edit"])("refuses a duplicate App ID on %s, even with whitespace", async (action) => {
    read.mockResolvedValue({ bots: [inbox, helper] });
    await render();
    await click(buttons(action === "add" ? t("settings-feishubot.companions_add") : t("settings-feishubot.companions_edit"))[0]);
    type(t("settings-feishubot.companions_name"), "Mail");
    type(t("settings-feishubot.companions_app_id"), ` ${helper.app_id} `);
    const alert = host.querySelector('[role="alert"]');
    expect(alert?.textContent).toBe(t("settings-feishubot.companions_duplicate"));
    expect(host.querySelector('input[aria-invalid="true"]')?.getAttribute("aria-describedby")).toBe(alert?.id);
    expect(buttons(t("common.save"))[0].disabled).toBe(true);
    await act(async () => { host.querySelector("form")!.requestSubmit(); });
    expect(request).not.toHaveBeenCalled();
    type(t("settings-feishubot.companions_app_id"), "cli_newbot01");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    await click(buttons(t("common.save"))[0]);
    expect(sent()[0]).toContainEqual(helper);
  });

  it("edits and removes just the selected duplicate, with a cancellable confirmation", async () => {
    const second = { ...inbox, name: "Second" };
    read.mockResolvedValue({ bots: [inbox, second, helper] });
    await render();
    await click(buttons(t("settings-feishubot.companions_edit"))[1]);
    type(t("settings-feishubot.companions_name"), "Mail");
    await click(buttons(t("common.save"))[0]);
    const edited = [inbox, { ...second, name: "Mail" }, helper];
    expect(sent()).toEqual([edited]);
    const remove = () => click(buttons(t("settings-feishubot.companions_remove"))[1]);
    await remove();
    expect(buttons(t("settings-feishubot.companions_confirm"))).toHaveLength(1);
    await click(buttons(t("common.cancel"))[0]);
    expect(buttons(t("settings-feishubot.companions_confirm"))).toHaveLength(0);
    await remove();
    expect(request).toHaveBeenCalledTimes(1);
    await click(buttons(t("settings-feishubot.companions_confirm"))[0]);
    expect(request).toHaveBeenLastCalledWith("/assistant/feishu/companions", {
      method: "PUT", json: { expected_bots: edited, bots: [inbox, helper] },
    });
  });

  it.each(["add", "edit", "delete"])("keeps the %s action open after a failed write and retries the same snapshot", async (action) => {
    const initial = [inbox, helper];
    read.mockResolvedValue({ bots: initial });
    request.mockRejectedValueOnce(new ApiError(503, "Unavailable", {}));
    await render();
    const entry = { ...inbox, name: "Mail", icon: "M", app_id: "cli_mailbot01" };
    const submit = action === "delete" ? t("settings-feishubot.companions_confirm") : t("common.save");
    let next: CompanionBot[];
    if (action === "delete") {
      await click(buttons(t("settings-feishubot.companions_remove"))[0]);
      next = [helper];
    } else {
      await click(buttons(action === "edit" ? t("settings-feishubot.companions_edit") : t("settings-feishubot.companions_add"))[0]);
      type(t("settings-feishubot.companions_name"), " Mail ");
      type(t("settings-feishubot.companions_icon"), entry.icon);
      type(t("settings-feishubot.companions_app_id"), entry.app_id);
      next = action === "edit" ? [entry, helper] : [...initial, entry];
    }
    await click(buttons(submit)[0]);
    expect(request).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[role="alert"]')?.textContent).toBe(t("settings-feishubot.companions_save_failed"));
    expect(host.textContent).toContain(inbox.app_id);
    expect(host.textContent).not.toContain(entry.app_id);
    expect(buttons(submit)[0].disabled).toBe(false);
    if (action !== "delete") {
      expect([...host.querySelectorAll("form input")].map((el) => (el as HTMLInputElement).value)).toEqual([" Mail ", "M", entry.app_id]);
    }
    await click(buttons(submit)[0]);
    expect(request.mock.calls.map(([, mutation]) => mutation.json)).toEqual([
      { expected_bots: initial, bots: next }, { expected_bots: initial, bots: next },
    ]);
    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[role="alert"], form')).toBeNull();
    expect(buttons(submit)).toHaveLength(0);
    expect(host.textContent?.includes(inbox.app_id)).toBe(action === "add");
    expect(host.textContent?.includes(entry.app_id)).toBe(action !== "delete");
  });

  it.each(["edit", "delete"])("requires a refresh after a concurrent change during %s", async (action) => {
    read.mockResolvedValueOnce({ bots: [inbox] }).mockResolvedValueOnce({ bots: [helper] });
    request.mockRejectedValueOnce(new ApiError(409, "conflict", {}));
    await render();
    if (action === "edit") {
      await click(buttons(t("settings-feishubot.companions_edit"))[0]);
      type(t("settings-feishubot.companions_name"), "Mail");
      await click(buttons(t("common.save"))[0]);
    } else {
      await click(buttons(t("settings-feishubot.companions_remove"))[0]);
      await click(buttons(t("settings-feishubot.companions_confirm"))[0]);
    }
    expect(request.mock.calls[0][1].json.expected_bots).toEqual([inbox]);
    expect(host.querySelector('[role="alert"] p')?.textContent).toBe(t("settings-feishubot.companions_stale"));
    expect(host.querySelector("form")).toBeNull();
    await click(buttons(t("settings-feishubot.companions_refresh"))[0]);
    expect(read).toHaveBeenLastCalledWith("/assistant/feishu/companions", { fresh: true });
    expect(request).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain(helper.app_id);
    expect(host.textContent).not.toContain(inbox.app_id);
  });
});
