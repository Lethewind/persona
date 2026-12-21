// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { IntegrationDetail } from "../../test/legacy-integration-detail";
import { Permissions } from "./integrations/ExtensionAccess";
import { setPairedToken } from "../../lib/api";
import type { HubExtensionDetail } from "../../lib/extensions";
import { resetManagerChoice } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let requests: { url: string; manager: string | null; method: string }[];
let catalog: unknown;
let globalAuto: boolean;
let detail: HubExtensionDetail;
const BASE: HubExtensionDetail = { id: "example-extension", name: "Example extension", kind: "process", source: "installed", status: "running", version: "1.0.0", enabled: true, origin: "market:official/example-extension", auto_upgrade: true };
const ROSTER = { default: "assistant", managers: [{ id: "assistant", name: "Example manager", builtin: true, online: true }] };
const reply = (body: unknown) => ({ ok: true, status: 200, text: async () => JSON.stringify(body), headers: new Headers() });
const flush = async () => { for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); }); };
const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label || b.getAttribute("aria-label") === label)!;
const updatesPanel = () => host.querySelector('[data-disclosure-content="updates"]');
const about = () => host.querySelector('[data-disclosure-content="about"]')!;
const detailReads = () => requests.filter(({ url }) => url.includes(`/${BASE.id}/-/?entry_lists=1`)).length;

beforeEach(() => {
  setPairedToken("synthetic-extension-settings");
  detail = BASE;
  requests = [];
  globalAuto = true;
  catalog = { markets: [{ id: "official", name: "Official", error: "" }], extensions: [{ id: BASE.id, market: "official", version: "1.0.0", installed: "1.0.0", upgradable: false }] };
  resetManagerChoice();
  setRoster(ROSTER);
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    requests.push({ url, method: init?.method || "GET", manager: new Headers(init?.headers).get("X-Persona-Manager") });
    if (url.includes("/-/catalog")) return reply(catalog);
    if (url.endsWith("/-/upgrades")) return reply({ auto: globalAuto });
    return reply(detail);
  }));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); vi.unstubAllGlobals(); setRoster(null); resetManagerChoice(); });

function render(next: HubExtensionDetail = BASE, { manager = "assistant", offline = false } = {}) {
  detail = next;
  setRoster({ ...ROSTER, managers: [
    { ...ROSTER.managers[0], online: !offline || manager !== "assistant" },
    ...(manager === "assistant" ? [] : [{ id: manager, name: "Other assistant", online: !offline }]),
  ] });
  const onUpgrade = vi.fn();
  act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: BASE.id, manager }} onUpgrade={onUpgrade} />));
  return { onUpgrade };
}

describe("host-owned extension settings", () => {
  it.each([
    { name: "built-in", fields: { source: "builtin", origin: undefined, auto_upgrade: undefined }, supported: false },
    { name: "market", fields: {}, supported: true },
    { name: "local installation", fields: { origin: "file:/example/package", auto_upgrade: undefined }, supported: false },
    { name: "attached", fields: { attached: { online: true }, auto_upgrade: undefined }, supported: false },
    { name: "configured", fields: { source: "hub.json", read_only: true, auto_upgrade: undefined }, supported: false },
    { name: "development", fields: { source: "dev", auto_upgrade: undefined }, supported: false },
    { name: "unknown old manager", fields: { source: undefined, origin: undefined, auto_upgrade: undefined }, supported: false },
  ])("limits lifecycle actions for $name", async ({ fields, supported }) => {
    render({ ...BASE, ...fields }); await flush();
    expect(about()).not.toBeNull();
    expect(button("启用")).toBeDefined();
    expect(button("卸载")?.disabled ?? true).toBe(!supported);
    expect(button("检查更新")?.disabled ?? true).toBe(!supported);
    expect(button("自动升级")?.disabled ?? true).toBe(!supported);
  });

  it("does not call a market installation externally managed when an older manager omits auto-upgrade", async () => {
    render({ ...BASE, auto_upgrade: undefined }); await flush();
    expect(button("检查更新").disabled).toBe(false);
    expect(button("自动升级").disabled).toBe(true);
    expect(updatesPanel()?.textContent).toContain("未提供此操作");
    expect(updatesPanel()?.textContent).not.toContain("不由扩展市场管理");
  });

  it("keeps the enabled switch visible but disabled for configured extensions", async () => {
    render({ ...BASE, source: "hub.json", read_only: true }); await flush();
    const sw = button("启用"); expect(sw.disabled).toBe(true); act(() => sw.click());
    expect(requests.some((r) => r.method === "PUT")).toBe(false);
  });

  it("keeps the saved auto-upgrade preference checked while disabled and explains the pause", async () => {
    render({ ...BASE, enabled: false, auto_upgrade_paused: "disabled" }); await flush();
    expect(button("自动升级").getAttribute("aria-checked")).toBe("true");
    expect(button("自动升级").disabled).toBe(true);
    expect(host.textContent).toContain("扩展停用期间会暂停自动升级");
    expect(document.getElementById(button("自动升级").getAttribute("aria-describedby")!)?.textContent).toContain("自动升级");
  });

  it("distinguishes a removed market from a disabled extension", async () => {
    render({ ...BASE, auto_upgrade_paused: "market_removed" }); await flush();
    expect(host.textContent).toContain("市场已被删除，自动升级已暂停");
    expect(host.textContent).not.toContain("扩展停用期间");
  });

  it("says how a removed market's upgrades come back, and checks nothing until then (#1895)", async () => {
    render({ ...BASE, auto_upgrade_paused: "market_removed" }); await flush();
    const updates = updatesPanel()!.textContent;
    // the switch keeps the saved preference, greyed out; its footer says the way back
    expect(button("自动升级").getAttribute("aria-checked")).toBe("true");
    expect(button("自动升级").disabled).toBe(true);
    expect(document.getElementById(button("自动升级").getAttribute("aria-describedby")!)?.textContent).toContain("使用相同地址重新添加该市场后将自动恢复");
    // a check would only read a market the hub no longer has
    expect(button("检查更新").disabled).toBe(true);
    expect(updates).toContain("请使用相同地址重新添加该市场后，再检查新版本");
    expect(updates).not.toContain("扩展市场暂不可用");
    expect(requests.some((r) => r.url.includes("/-/catalog"))).toBe(false);
  });

  it("reads the same manager's global preference and does not disguise it as the per-extension value", async () => {
    globalAuto = false;
    render(BASE, { manager: "example-manager" }); await flush();
    expect(requests.find((r) => r.url.endsWith("/-/upgrades"))?.manager).toBe("example-manager");
    expect(button("自动升级").getAttribute("aria-checked")).toBe("true");
    expect(host.textContent).toContain("助手已关闭扩展自动升级");
  });

  it.each([true, false])("greys out the switch while the master switch is off, keeping its value (%s), and frees it once it is on (#1828)", async (own) => {
    globalAuto = false;
    render({ ...BASE, auto_upgrade: own }); await flush();
    expect(button("自动升级").getAttribute("aria-checked")).toBe(String(own));
    expect(button("自动升级").disabled).toBe(true);
    act(() => button("自动升级").click());
    expect(requests.some((r) => r.method === "PUT")).toBe(false);
    expect(document.getElementById(button("自动升级").getAttribute("aria-describedby")!)?.textContent).toContain("重新开启后将自动恢复");
    // the master switch back on: the page opened again reads it and the extension's own value applies
    act(() => root.unmount()); root = createRoot(host);
    globalAuto = true;
    render({ ...BASE, auto_upgrade: own }); await flush();
    expect(button("自动升级").getAttribute("aria-checked")).toBe(String(own));
    expect(button("自动升级").disabled).toBe(false);
    await act(async () => button("自动升级").click());
    expect(requests.some((r) => r.method === "PUT" && r.url.includes("/-/auto-upgrade"))).toBe(true);
    expect(host.textContent).not.toContain("重新开启后将自动恢复");
  });

  it("leaves the switch alone on a hub without the master switch (#1828)", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => (url.endsWith("/-/upgrades") ? { ok: false, status: 404, text: async () => "", headers: new Headers() } : reply(BASE))));
    render(); await flush();
    expect(button("自动升级").disabled).toBe(false);
    expect(host.textContent).not.toContain("助手已关闭扩展自动升级");
  });

  it("checks the selected manager's market without installing and refreshes the detail", async () => {
    const callbacks = render(BASE, { manager: "example-manager" }); await flush();
    const before = detailReads();
    await act(async () => button("检查更新").click()); await flush();
    expect(requests.find((r) => r.url.includes("catalog"))).toMatchObject({ manager: "example-manager", method: "GET" });
    expect(requests.find((r) => r.url.includes("catalog"))!.url).toContain("refresh=1");
    expect(detailReads()).toBeGreaterThan(before);
    expect(callbacks.onUpgrade).not.toHaveBeenCalled();
    expect(host.textContent).toContain("未发现新版本");
    expect(requests.every((r) => r.method === "GET")).toBe(true);
  });

  it("offers an available checked version through the existing consent route", async () => {
    catalog = { markets: [{ id: "official" }], extensions: [{ id: BASE.id, market: "official", version: "1.1.0", installed: "1.0.0", upgradable: true }] };
    const callbacks = render(); await flush();
    await act(async () => button("检查更新").click()); await flush();
    expect(host.textContent).toContain("1.1.0");
    expect(host.textContent).not.toContain("未发现新版本");
    act(() => button("升级").click()); expect(callbacks.onUpgrade).toHaveBeenCalledWith("official", BASE.id, "assistant");
  });

  it("finds a renamed extension under its new ID and upgrades it there (#2511)", async () => {
    catalog = { markets: [{ id: "official" }], extensions: [{ id: "example-successor", market: "official", version: "1.1.0", installed: "1.0.0", upgradable: true,
      replaces: BASE.id, rename_from: BASE.id }] };
    const callbacks = render(); await flush();
    await act(async () => button("检查更新").click()); await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).toContain("1.1.0");
    // never "upgrades automatically later": a new ID waits for the owner's confirmation
    expect(host.textContent).toContain(`将 ${BASE.id} 更名为 example-successor 并升级`);
    expect(host.textContent).not.toContain("稍后自动升级");
    act(() => button("去确认").click()); expect(callbacks.onUpgrade).toHaveBeenCalledWith("official", "example-successor", "assistant");
  });

  it("opens a waiting rename under the ID its market lists it under", async () => {
    const detail = "此次更新会将扩展 ID 从 example-extension 更改为 example-successor，需要明确确认。";
    const callbacks = render({ ...BASE, upgrade: { id: BASE.id, market: "official", from: "1.0.0", to: "1.1.0", state: "needs_permission", rename_to: "example-successor", detail } }); await flush();
    expect(host.textContent).toContain(detail); // the hub's words for the ID change, not "permissions changed"
    act(() => button("去确认").click()); expect(callbacks.onUpgrade).toHaveBeenCalledWith("official", "example-successor", "assistant");
  });

  it("says an extension its market dropped is gone when nothing took its place", async () => {
    catalog = { markets: [{ id: "official" }], extensions: [] };
    const callbacks = render(); await flush();
    const before = detailReads();
    await act(async () => button("检查更新").click()); await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toBe("扩展市场已不再提供此扩展，已安装的版本将会保留。");
    expect(detailReads()).toBeGreaterThan(before);
    expect(host.textContent).not.toContain("未发现新版本");
    expect(callbacks.onUpgrade).not.toHaveBeenCalled();
  });

  it("offers the official market's version of one that moved there instead of calling it gone (#36381)", async () => {
    const source = { ...BASE, origin: `market:private/${BASE.id}` };
    catalog = { markets: [{ id: "private" }], extensions: [] };
    const callbacks = render(source); await flush();
    expect(host.textContent).toContain("当扩展市场发布新版本时");
    // The hub offers the move once the check reads the details again.
    detail = { ...source, upgrade: { id: BASE.id, market: "official", moved_from: "private", from: "1.0.0", to: "1.1.0", state: "needs_permission", detail: "已改由官方扩展市场提供" } };
    await act(async () => button("检查更新").click()); await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).not.toContain("已不再提供");
    expect(host.textContent).toContain("有新版本 1.1.0");
    expect(host.textContent).toContain("已改由官方扩展市场提供");
    expect(host.textContent).toContain("确认升级一次后，以后会从官方扩展市场自动升级");
    expect(host.textContent).not.toContain("当扩展市场发布新版本时");
    expect(host.textContent).not.toContain("稍后自动升级");
    act(() => button("去确认").click()); expect(callbacks.onUpgrade).toHaveBeenCalledWith("official", BASE.id, "assistant");
  });

  it("reports market failures without claiming the installed version is current", async () => {
    catalog = { markets: [{ id: "official", error: "read failed" }], extensions: [] };
    const callbacks = render(); await flush();
    await act(async () => button("检查更新").click()); await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("暂不可用");
    expect(host.textContent).not.toContain("未发现新版本");
    expect(callbacks.onUpgrade).not.toHaveBeenCalled(); expect(button("检查更新").disabled).toBe(false);
  });

  it("shows unknown versions and approved/reported attached versions without exposing socket paths", async () => {
    render({ ...BASE, version: undefined, attached: { online: true, version: "2.0.0" }, origin: "remote:/example/socket" }); await flush();
    const info = about();
    expect(info.textContent).toContain("未提供"); expect(info.textContent).toContain("程序自报版本（未批准）");
    expect(info.textContent).toContain("2.0.0"); expect(info.textContent).not.toContain("/example/socket");
  });

  it("names the extension type without showing hub keys", async () => {
    render({ ...BASE, kind: "connectors" }); await flush();
    const info = about();
    expect(info.textContent).toContain("扩展类型");
    expect(info.textContent).toContain("连接器");
    expect(info.textContent).not.toContain("connectors");
  });

  it("explains network hosts and the agent-runtime socket in user terms", async () => {
    const html = renderToStaticMarkup(<Permissions permissions={[
      { key: "network", title: "访问网络", detail: "notes.example.com（在沙箱里时只能连这些）" },
      { key: "agent_runtimes", title: "接入节点", detail: "在沙箱里只多一个通到 Persona 的 runtime.sock 的口子" },
    ]} />);
    expect(html).toContain("可访问的外部网站");
    expect(html).toContain("这些地址是扩展声明需要访问的外部服务");
    expect(html).toContain("在 Agents 中显示其管理的 Agent");
    expect(html).toContain("Persona 的本地 Agent 服务");
    expect(html).not.toContain("runtime.sock");
  });

  it("states an outside-market source once and keeps the lifecycle reasons short", async () => {
    render({ ...BASE, source: "installed", origin: "file:/example/package", auto_upgrade: undefined }); await flush();
    const info = about();
    expect(info.querySelectorAll("[data-extension-source-notice]")).toHaveLength(1);
    expect(info.textContent).toContain("此扩展并非通过扩展市场安装");
    const updates = updatesPanel()!;
    expect(updates.textContent?.match(/请前往来源端查看新版本/g)).toHaveLength(1);
    expect(button("卸载")).toBeUndefined();
    expect(host.textContent?.match(/此扩展并非通过扩展市场安装/g)).toHaveLength(1);
  });

  it("opens the common uninstall confirmation with version and keeps data unless explicitly changed", async () => {
    const onBack = vi.fn();
    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: BASE.id, manager: "assistant" }} onUninstalled={onBack} />)); await flush();
    act(() => button("卸载").click()); await flush();
    let dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain(BASE.name); expect(dialog.textContent).toContain("1.0.0");
    expect(dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')?.checked).toBe(true);
    act(() => [...dialog.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "取消")!.click());
    expect(requests.some((r) => r.method === "DELETE")).toBe(false);
    act(() => button("卸载").click()); await flush();
    dialog = document.querySelector('[role="dialog"]')!;
    await act(async () => [...dialog.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "卸载")!.click()); await flush();
    expect(requests.find((r) => r.method === "DELETE")?.url).toContain("keep_data=1");
    expect(onBack).toHaveBeenCalledOnce();
  });

  it("disables lifecycle actions while offline without hiding the configuration", async () => {
    render({ ...BASE, form: { fields: [{ name: "note", title: "Example configuration", type: "string" }] } }, { offline: true }); await flush();
    for (const label of ["启用", "自动升级", "检查更新", "卸载"]) expect(button(label).disabled).toBe(true);
    expect(host.textContent).toContain("助手当前离线"); expect(host.textContent).toContain("Example configuration");
    act(() => button("卸载").click()); expect(document.querySelector('[role="dialog"]')).toBeNull();
  });
});
