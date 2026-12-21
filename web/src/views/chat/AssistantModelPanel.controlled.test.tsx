// @vitest-environment jsdom
// Controlled panels supply catalog, capabilities, quotas, and mutation callbacks without touching default singletons; default callers still use every fallback.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearExecutionCatalogCache, type ExecutionCatalog } from "../../lib/execution";
import type { AssistantChat, AssistantSetup } from "../../lib/assistant-models";
import type { ConversationSwitchRequest, ConversationSwitchState } from "../../lib/conversation-switch";
import type { LauncherQuotaAnswer } from "../../lib/quota";
import type { AssistantLaunchers, ModelList } from "../../lib/session-models";
import type { Machine, Session } from "../../lib/types";
import type { ModelPanelProps } from "../../ui/model-panel/ModelPanel";
import type { AssistantModelPanelProps } from "./AssistantModelPanel";

const mocks = vi.hoisted(() => ({
  panelProps: null as ModelPanelProps | null,
  api: vi.fn(),
  toast: vi.fn(),
  useStore: vi.fn(),
  getSession: vi.fn(),
  upsertSession: vi.fn(),
  refreshAssistant: vi.fn(),
  useChosenManager: vi.fn(),
  useModelLists: vi.fn(),
  assistantLaunchers: vi.fn(),
  modelList: vi.fn(),
  readModels: vi.fn(),
  forgetModel: vi.fn(),
  usePanelQuotas: vi.fn(),
  assistantSetup: vi.fn(),
  pickLauncher: vi.fn(),
  pickModel: vi.fn(),
  pickEffort: vi.fn(),
  pickServiceTier: vi.fn(),
  dropConversationPick: vi.fn(),
  conversationSwitchState: vi.fn(),
  prepareConversationSwitch: vi.fn(),
  submitConversationSwitch: vi.fn(),
  setServiceTier: vi.fn(),
}));

vi.mock("../../ui/model-panel/ModelPanel", () => ({
  ModelPanel: (props: ModelPanelProps) => {
    mocks.panelProps = props;
    return <div data-testid="mock-model-panel">{props.header}{props.banner}{props.routeNote}</div>;
  },
}));
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));
vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  api: (...args: unknown[]) => mocks.api(...args),
}));
vi.mock("../../lib/store", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/store")>()),
  useStore: (selector: (s: unknown) => unknown) => mocks.useStore(selector),
  getSession: (...args: unknown[]) => mocks.getSession(...args),
  upsertSession: (...args: unknown[]) => mocks.upsertSession(...args),
  refreshAssistant: (...args: unknown[]) => mocks.refreshAssistant(...args),
}));
vi.mock("../../lib/manager-choice", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/manager-choice")>()),
  useChosenManager: () => mocks.useChosenManager(),
}));
vi.mock("../../lib/session-models", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/session-models")>()),
  useModelLists: () => mocks.useModelLists(),
  assistantLaunchers: (...args: unknown[]) => mocks.assistantLaunchers(...args),
  modelList: (...args: unknown[]) => mocks.modelList(...args),
  readModels: (...args: unknown[]) => mocks.readModels(...args),
}));
vi.mock("../../lib/session-model-more", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/session-model-more")>()),
  forgetModel: (...args: unknown[]) => mocks.forgetModel(...args),
}));
vi.mock("../../lib/panel-quotas", () => ({
  usePanelQuotas: (...args: unknown[]) => mocks.usePanelQuotas(...args),
}));
vi.mock("../../lib/assistant-models", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-models")>()),
  assistantSetup: (...args: unknown[]) => mocks.assistantSetup(...args),
}));
vi.mock("../../lib/assistant-chat", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-chat")>()),
  pickLauncher: (...args: unknown[]) => mocks.pickLauncher(...args),
  pickModel: (...args: unknown[]) => mocks.pickModel(...args),
  pickEffort: (...args: unknown[]) => mocks.pickEffort(...args),
  pickServiceTier: (...args: unknown[]) => mocks.pickServiceTier(...args),
}));
vi.mock("../../lib/assistant-pick", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-pick")>()),
  dropConversationPick: (...args: unknown[]) => mocks.dropConversationPick(...args),
}));
vi.mock("../../lib/conversation-switch", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/conversation-switch")>()),
  conversationSwitchState: (...args: unknown[]) => mocks.conversationSwitchState(...args),
  prepareConversationSwitch: (...args: unknown[]) => mocks.prepareConversationSwitch(...args),
  submitConversationSwitch: (...args: unknown[]) => mocks.submitConversationSwitch(...args),
}));
vi.mock("./SessionDialogs", () => ({
  setServiceTier: (...args: unknown[]) => mocks.setServiceTier(...args),
}));

const { AssistantModelPanel } = await import("./AssistantModelPanel");
const { ApiError } = await import("../../lib/api");
const { t } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const claudeList: ModelList = {
  list: {
    agent: "claude",
    models: [
      { id: "default", name: "Default", default: true, resolved: "claude-opus-5-5", efforts: ["low", "high"] },
      { id: "opus", name: "Opus 5.5", resolved: "claude-opus-5-5", efforts: ["low", "high"] },
      { id: "sonnet", name: "Sonnet 5.5", resolved: "claude-sonnet-5-5", efforts: ["low", "high"] },
    ],
  },
};

const codexList: ModelList = {
  list: {
    agent: "codex",
    models: [
      {
        id: "gpt-fast",
        name: "GPT Fast",
        efforts: ["low", "high"],
        service_tiers: [{ id: "default", name: "Standard" }, { id: "priority", name: "Fast" }, { id: "ultrafast", name: "Ultrafast" }],
      },
    ],
  },
};

const launchersInfo: AssistantLaunchers = {
  launchers: [
    { name: "claude", source: "builtin", agent: "claude" },
    { name: "relay", source: "zshrc", agent: "claude", display_name: "Relay" },
    { name: "hosted-claude", source: "runtime-other", agent: "claude", assistant: true, supervision_policy: false },
    { name: "codex", source: "builtin", agent: "codex", agent_type: "codex" },
  ],
  def: { provider: "claude", model: "opus", effort: "high" },
  unavailable: [],
};

const makeSession = (extra: Partial<Session> = {}): Session => ({
  machine_id: "example-machine",
  session_id: "example-conv",
  title: "Assistant",
  cwd: "/workspace/example",
  status: "idle",
  state: "idle",
  assistant: true,
  agent: "claude",
  launcher: "claude",
  model: "claude-opus-5-5",
  effort: "high",
  ...extra,
});

const makeChat = (extra: Partial<AssistantChat> = {}): AssistantChat => ({
  session: makeSession(),
  isMain: true,
  followsDefault: true,
  kept: true,
  config: "claude",
  ...extra,
});

const lists: Record<string, ModelList> = {
  claude: claudeList,
  relay: claudeList,
  "hosted-claude": claudeList,
  codex: codexList,
};
const controlledListOf = (provider: string): ModelList => lists[provider] ?? {};
const sampleQuotas: Readonly<Record<string, LauncherQuotaAnswer>> = {
  claude: { checked_at: "2026-11-25T10:00:00Z", quota: { gateway: "claude", gateway_name: "Claude", budget: [] } },
};

let host: HTMLDivElement;
let anchor: HTMLButtonElement;
let root: Root;
let onClose: ReturnType<typeof vi.fn<() => void>>;

const mount = async (props: Partial<AssistantModelPanelProps> = {}) => {
  await act(async () => {
    root.render(
      <AssistantModelPanel
        chat={makeChat()}
        mid="example-machine"
        anchor={anchor}
        onClose={onClose}
        {...props}
      />,
    );
  });
};

const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

async function chooseComputer(trigger: HTMLButtonElement, name: string) {
  await act(async () => { trigger.click(); });
  const choices = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  const target = choices.find((item) => item.textContent?.includes(name));
  expect(target).toBeDefined();
  await act(async () => { target!.click(); });
}

const dialogButton = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label)!;

const expectNoDefaultSingletons = () => {
  expect(mocks.api).not.toHaveBeenCalled();
  expect(mocks.toast).not.toHaveBeenCalled();
  expect(mocks.useStore).not.toHaveBeenCalled();
  expect(mocks.getSession).not.toHaveBeenCalled();
  expect(mocks.upsertSession).not.toHaveBeenCalled();
  expect(mocks.refreshAssistant).not.toHaveBeenCalled();
  expect(mocks.useChosenManager).not.toHaveBeenCalled();
  expect(mocks.useModelLists).not.toHaveBeenCalled();
  expect(mocks.assistantLaunchers).not.toHaveBeenCalled();
  expect(mocks.modelList).not.toHaveBeenCalled();
  expect(mocks.readModels).not.toHaveBeenCalled();
  expect(mocks.forgetModel).not.toHaveBeenCalled();
  expect(mocks.usePanelQuotas).not.toHaveBeenCalled();
  expect(mocks.assistantSetup).not.toHaveBeenCalled();
  expect(mocks.pickLauncher).not.toHaveBeenCalled();
  expect(mocks.pickModel).not.toHaveBeenCalled();
  expect(mocks.pickEffort).not.toHaveBeenCalled();
  expect(mocks.pickServiceTier).not.toHaveBeenCalled();
  expect(mocks.dropConversationPick).not.toHaveBeenCalled();
  expect(mocks.conversationSwitchState).not.toHaveBeenCalled();
  expect(mocks.prepareConversationSwitch).not.toHaveBeenCalled();
  expect(mocks.submitConversationSwitch).not.toHaveBeenCalled();
  expect(mocks.setServiceTier).not.toHaveBeenCalled();
};

beforeEach(() => {
  clearExecutionCatalogCache();
  vi.clearAllMocks();
  mocks.panelProps = null;
  mocks.useStore.mockImplementation((selector: (s: { features: string[] }) => unknown) =>
    selector({ features: ["assistant_segments", "typed_models", "assistant_start_service_tier"] }),
  );
  mocks.useChosenManager.mockReturnValue(null);
  mocks.useModelLists.mockReturnValue(1);
  mocks.assistantLaunchers.mockReturnValue({ info: launchersInfo });
  mocks.modelList.mockImplementation((_mid: string, provider: string) => controlledListOf(provider));
  mocks.usePanelQuotas.mockReturnValue({});
  mocks.assistantSetup.mockReturnValue({ provider: "claude", model: "opus", effort: "high", source: "default" } satisfies AssistantSetup);
  mocks.conversationSwitchState.mockResolvedValue({ enabled: true, epoch: 4, supervision_required: false } satisfies ConversationSwitchState);
  mocks.api.mockResolvedValue({ ok: true });
  mocks.forgetModel.mockResolvedValue("");
  mocks.setServiceTier.mockResolvedValue(true);
  mocks.dropConversationPick.mockResolvedValue(true);
  mocks.refreshAssistant.mockResolvedValue(undefined);
  host = document.createElement("div");
  anchor = document.createElement("button");
  document.body.append(anchor, host);
  root = createRoot(host);
  onClose = vi.fn();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  anchor.remove();
});

describe("AssistantModelPanel with controlled props", () => {
  it("renders controlled catalog, setup, quotas, and forwards reload, forget, configure, keepPick, serviceTier, and dropPick without touching defaults", async () => {
    const session = makeSession({
      model_pick: { launcher: "relay", model: "sonnet", effort: "low" },
      service_tiers: [{ id: "default", name: "Standard" }, { id: "priority", name: "Fast" }],
    });
    const chat = makeChat({ session });
    const setup: AssistantSetup = { provider: "relay", model: "sonnet", effort: "low", source: "pick" };
    const onKeepPick = vi.fn().mockResolvedValueOnce(true).mockResolvedValueOnce(false);
    const onDropPick = vi.fn();
    const onSetServiceTier = vi.fn().mockResolvedValue(true);
    const onReload = vi.fn();
    const onForget = vi.fn();
    const onConfigure = vi.fn();
    const onNotice = vi.fn();

    await mount({
      chat,
      launchersInfo,
      getModelList: controlledListOf,
      setup,
      canSwitch: false,
      typed: true,
      startServiceTier: false,
      supervisionRequired: false,
      quotas: sampleQuotas,
      getLatestSession: () => session,
      onKeepPick,
      onDropPick,
      onSetServiceTier,
      onReload,
      onForget,
      onConfigure,
      onNotice,
    });

    const props = mocks.panelProps!;
    expect(props.scope).toBe("assistant");
    expect(props.quotas).toBe(sampleQuotas);
    expect(props.onConfigure).toBe(onConfigure);
    expect(props.providers.find((p) => p.id === "claude")?.typable).toBe(true);
    expect(host.querySelector("[data-pick-strip]")?.getAttribute("data-pick-strip")).toBe("pick");
    expect(host.textContent).toContain("Relay · Sonnet 5.5");

    // PickStrip reset routes through onDropPick
    const backBtn = host.querySelector<HTMLButtonElement>("[data-pick-strip] button")!;
    act(() => backBtn.click());
    expect(onDropPick).toHaveBeenCalledWith(session);

    // Reload and forget route through controlled callbacks
    props.onReload?.("claude");
    expect(onReload).toHaveBeenCalledWith("claude");
    props.onForget?.("claude", "vendor/custom-1");
    expect(onForget).toHaveBeenCalledWith("claude", "vendor/custom-1");

    // Persisted pick success and rejection
    await expect(props.onPick({ provider: "claude", model: "opus", effort: "high" })).resolves.toBe(true);
    expect(onKeepPick).toHaveBeenNthCalledWith(1, session, { launcher: "claude", model: "opus", effort: "high" });
    await expect(props.onPick({ provider: "claude", model: "sonnet", effort: "low" })).resolves.toBe(false);

    // Live speed change on the current setup
    await expect(props.onApplyCurrent?.({ speed: "fast" })).resolves.toBe(true);
    expect(onSetServiceTier).toHaveBeenCalledWith(session, "priority");

    expectNoDefaultSingletons();
    expect(onNotice).not.toHaveBeenCalled();
  });

  it("handles draft picks, start speed pinning, older-hub effort updates, and draft reset via controlled callbacks", async () => {
    const draftChat = makeChat({ session: undefined, kept: true });
    const draftSetup: AssistantSetup = { provider: "codex", model: "gpt-fast", effort: "low", source: "pick" };
    const onPickDraft = vi.fn();
    const onPickServiceTier = vi.fn();
    const onDropPick = vi.fn();

    await mount({
      chat: draftChat,
      launchersInfo,
      getModelList: controlledListOf,
      setup: draftSetup,
      canSwitch: false,
      typed: false,
      startServiceTier: true,
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => undefined,
      onPickDraft,
      onPickServiceTier,
      onDropPick,
    });

    await expect(mocks.panelProps!.onPick({ provider: "codex", model: "gpt-fast", effort: "high", speed: "fast" })).resolves.toBe(true);
    expect(onPickDraft).toHaveBeenCalledWith({ launcher: "codex", model: "gpt-fast", effort: "high" });
    expect(onPickServiceTier).toHaveBeenCalledWith("priority");

    onPickDraft.mockClear();
    onPickServiceTier.mockClear();
    await expect(mocks.panelProps!.onApplyCurrent?.({ speed: "ultrafast", effort: "high" })).resolves.toBe(true);
    expect(onPickDraft).toHaveBeenCalledWith({ launcher: "codex", model: "gpt-fast", effort: "high" });
    expect(onPickServiceTier).toHaveBeenCalledWith("ultrafast");

    await expect(mocks.panelProps!.onApplyCurrent?.({ speed: "standard" })).resolves.toBe(true);
    expect(onPickServiceTier).toHaveBeenLastCalledWith("default");

    const backBtn = host.querySelector<HTMLButtonElement>("[data-pick-strip] button")!;
    act(() => backBtn.click());
    expect(onDropPick).toHaveBeenCalledWith(undefined);

    // Older hub (`kept: false`) writes draft pick + effort via onSetEffort
    const legacySession = makeSession({ effort: "low" });
    const onSetEffort = vi.fn().mockResolvedValue(true);
    await mount({
      chat: makeChat({ session: legacySession, kept: false }),
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "low", source: "default" },
      canSwitch: false,
      typed: false,
      startServiceTier: false,
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => legacySession,
      onPickDraft,
      onSetEffort,
    });

    await expect(mocks.panelProps!.onPick({ provider: "relay", model: "sonnet", effort: "high" })).resolves.toBe(true);
    expect(onPickDraft).toHaveBeenLastCalledWith({ launcher: "relay", model: "sonnet", effort: "high" });
    expect(onSetEffort).toHaveBeenCalledWith(legacySession, "high");

    expectNoDefaultSingletons();
  });

  it("handles controlled conversation switching, custom switch-state loading, uncertain retries, and synchronous refresh throws", async () => {
    const session = makeSession();
    const request: ConversationSwitchRequest = {
      operation_id: "op-stable-1",
      expected_epoch: 7,
      source_machine_id: session.machine_id,
      machine_id: session.machine_id,
      launcher: "codex",
      model: "gpt-fast",
      effort: "high",
    };
    const onLoadSwitchState = vi.fn().mockResolvedValue({ enabled: true, epoch: 7, supervision_required: true });
    const onPrepareSwitch = vi.fn().mockResolvedValue(request);
    const onSubmitSwitch = vi.fn()
      .mockRejectedValueOnce(new Error("network drop"))
      .mockRejectedValueOnce(new ApiError(409, "epoch mismatch", { delivered: "none", error: "epoch mismatch" }))
      .mockResolvedValueOnce(undefined);
    const onRefreshAssistant = vi.fn(() => {
      throw new Error("refresh failed synchronously");
    });
    const onNotice = vi.fn();

    await mount({
      chat: makeChat({ session }),
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      canSwitch: true,
      typed: false,
      startServiceTier: false,
      onLoadSwitchState,
      quotas: {},
      getLatestSession: () => session,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice,
    });
    await flush();

    // Custom switch-state loader ran once and marked non-supervision runtime launcher unavailable
    expect(onLoadSwitchState).toHaveBeenCalledTimes(1);
    expect(onLoadSwitchState).toHaveBeenCalledWith({ machine_id: "example-machine", session_id: "example-conv" });
    expect(mocks.panelProps!.providers.find((p) => p.id === "hosted-claude")?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));

    // Re-rendering with a fresh inline onLoadSwitchState wrapper does not refetch for the same session
    await mount({
      chat: makeChat({ session }),
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      canSwitch: true,
      typed: false,
      startServiceTier: false,
      onLoadSwitchState: (target) => onLoadSwitchState(target),
      quotas: {},
      getLatestSession: () => session,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice,
    });
    await flush();
    expect(onLoadSwitchState).toHaveBeenCalledTimes(1);

    // Picking a cross-engine launcher opens the confirmation dialog and holds the panel
    let picked = true;
    await act(async () => {
      picked = await mocks.panelProps!.onPick({ provider: "codex", model: "gpt-fast", effort: "high" });
    });
    expect(picked).toBe(false);
    expect(mocks.panelProps!.held).toBe(true);
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();

    // First confirm fails uncertainly: shows Close + unconfirmed alert, keeps prepared request
    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();
    expect(onPrepareSwitch).toHaveBeenCalledTimes(1);
    expect(onSubmitSwitch).toHaveBeenCalledTimes(1);
    expect(onSubmitSwitch).toHaveBeenLastCalledWith(session, request);
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("network drop");
    // The footer's first button reads the translated Close, never the raw key a missing catalog entry falls back to.
    const footerFirst = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
      .find((b) => b.textContent?.trim() !== t("chat-modelpanel.switch_confirm") && b.textContent?.trim())!;
    expect(footerFirst.textContent?.trim()).not.toBe("common.close");
    expect(t("common.close")).not.toBe("common.close");
    expect(["Close", "关闭", "閉じる"]).toContain(footerFirst.textContent?.trim());
    expect(dialogButton(t("common.close"))).toBe(footerFirst);

    // Second confirm reuses exact request without calling onPrepareSwitch again; delivered:"none" restores Cancel
    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();
    expect(onPrepareSwitch).toHaveBeenCalledTimes(1);
    expect(onSubmitSwitch).toHaveBeenCalledTimes(2);
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("epoch mismatch");
    expect(dialogButton(t("common.cancel"))).toBeDefined();

    // Third confirm succeeds: notifies, tolerates sync throw in refresh, and closes
    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();
    expect(onPrepareSwitch).toHaveBeenCalledTimes(1);
    expect(onSubmitSwitch).toHaveBeenCalledTimes(3);
    expect(onNotice).toHaveBeenCalledWith(t("chat-modelpanel.switch_requested"), undefined);
    expect(onRefreshAssistant).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);

    expectNoDefaultSingletons();
  });

  it("bypasses individual default singletons independently for partial controlled props", async () => {
    const session = makeSession();
    const onLoadSwitchState = vi.fn();

    await mount({
      chat: makeChat({ session }),
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      canSwitch: true,
      supervisionRequired: true,
      onLoadSwitchState,
      startServiceTier: false,
      quotas: {},
      getLatestSession: () => session,
    });
    await flush();

    // Explicit supervisionRequired bypasses both conversationSwitchState and onLoadSwitchState
    expect(mocks.conversationSwitchState).not.toHaveBeenCalled();
    expect(onLoadSwitchState).not.toHaveBeenCalled();
    expect(mocks.panelProps!.providers.find((p) => p.id === "hosted-claude")?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
    // Explicit startServiceTier bypasses useChosenManager even while typed falls back to useStore
    expect(mocks.useStore).toHaveBeenCalled();
    expect(mocks.useChosenManager).not.toHaveBeenCalled();
    expect(mocks.useModelLists).not.toHaveBeenCalled();
    expect(mocks.usePanelQuotas).not.toHaveBeenCalled();
  });
});

describe("AssistantModelPanel supervised conversations and synthetic routes", () => {
  const execCatalog: ExecutionCatalog = {
    runtimes: [{ runtime: "claude" }, { runtime: "agy" }],
    channels: [
      { name: "native:claude", kind: "native", runtimes: ["claude"], models: [{ canonical: "opus", name: "Opus 5.5" }] },
      { name: "gw", display_name: "Gateway", kind: "managed", runtimes: ["claude"], model_policy: { mode: "passthrough" }, models: [{ canonical: "sonnet", name: "Sonnet 5.5" }] },
    ],
    machines: [{ machine: "example-machine", online: true, known: true, runtimes: ["claude", "agy"], channels: ["native:claude", "gw"] }],
    verdicts: [
      { spec: { runtime: "claude", channel: "native:claude", model: "opus", effort: "high" }, level: "allowed", tier: "native", recommended: true },
    ],
  };
  const supervised = (session: Session) => {
    mocks.getSession.mockReturnValue(session);
    mocks.assistantLaunchers.mockReturnValue({ info: launchersInfo });
    return mount({
      chat: makeChat({ session }),
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: session.launcher || "claude", model: "opus", effort: "high", source: "own" },
      canSwitch: true,
      typed: false,
      startServiceTier: false,
      supervisionRequired: true,
      quotas: {},
      getLatestSession: () => session,
      execution: execCatalog,
    });
  };

  it("a supervised conversation offers claude/codex routes (the node attests them) and refuses every other runtime's route", async () => {
    // The conversation runs on a hosted-claude launcher that does not attest the supervision policy: it is kept, the
    // native claude launcher stays pickable, and of the synthetic routes only the claude-runtime one is offered.
    const session = makeSession({ launcher: "hosted-claude", model: "opus" });
    await supervised(session);
    await flush();
    const providers = mocks.panelProps!.providers;
    expect(providers.find((p) => p.id === "hosted-claude")?.unavailable).toBeUndefined();
    expect(providers.find((p) => p.id === "claude")?.unavailable).toBeUndefined(); // native claude attests the policy
    // the passthrough `gw` route runs on the claude runtime: attests supervision, offered (not blanket-refused)
    expect(providers.find((p) => p.id === "execution:gw:claude")?.unavailable).toBeUndefined();
  });

  it("a route of a runtime that cannot attest supervision (agy) stays off for a supervised conversation", async () => {
    const exec: ExecutionCatalog = {
      runtimes: [{ runtime: "claude" }, { runtime: "agy" }],
      channels: [
        { name: "native:claude", kind: "native", runtimes: ["claude"], models: [{ canonical: "opus", name: "Opus 5.5" }] },
        { name: "gw", display_name: "Gateway", kind: "managed", runtimes: ["claude", "agy"], model_policy: { mode: "passthrough" }, models: [{ canonical: "sonnet", name: "Sonnet 5.5" }, { canonical: "gemini", name: "Gemini" }] },
      ],
      machines: [{ machine: "example-machine", online: true, known: true, runtimes: ["claude", "agy"], channels: ["native:claude", "gw"] }],
      verdicts: [],
    };
    const session = makeSession({ launcher: "hosted-claude", model: "opus" });
    mocks.getSession.mockReturnValue(session);
    mocks.assistantLaunchers.mockReturnValue({ info: launchersInfo });
    await mount({
      chat: makeChat({ session }), launchersInfo, getModelList: controlledListOf,
      setup: { provider: "hosted-claude", model: "opus", effort: "high", source: "own" },
      canSwitch: true, typed: false, startServiceTier: false, supervisionRequired: true, quotas: {},
      getLatestSession: () => session, execution: exec,
    });
    await flush();
    const providers = mocks.panelProps!.providers;
    expect(providers.find((p) => p.id === "execution:gw:agy")?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
    expect(providers.find((p) => p.id === "execution:gw:claude")?.unavailable).toBeUndefined();
  });

  it("a supervised conversation that runs on an attested claude route keeps that route's models", async () => {
    const session = makeSession({ launcher: "execution:gw:claude", source_kind: "runtime", model: "sonnet" });
    await supervised(session);
    await flush();
    const providers = mocks.panelProps!.providers;
    const own = providers.find((p) => p.id === "execution:gw:claude");
    expect(own).toBeTruthy();
    // its own route is the conversation, not a switch: no supervision refusal, its models pickable
    expect(own!.unavailable).toBeUndefined();
    expect(own!.models?.map((m) => m.id)).toContain("sonnet");
  });
});

describe("AssistantModelPanel default fallback compatibility", () => {
  it("keeps all four execution dimensions in the save body and preserves the route when editing only effort", async () => {
    const model = "claude-opus-5-5";
    const route = { runtime: "claude", channel: "native:claude", model };
    const session = makeSession({ launcher: "claude", model_pick: { launcher: "claude", ...route, effort: "high" } });
    mocks.getSession.mockReturnValue(session);
    mocks.assistantSetup.mockReturnValue({ provider: "claude", source: "pick", ...route, effort: "high" });
    await mount({ chat: makeChat({ session }), canSwitch: false });

    expect(mocks.panelProps!.state.current).toMatchObject(route);
    await expect(mocks.panelProps!.onPick({ provider: "claude", ...route, effort: "high" })).resolves.toBe(true);
    await expect(mocks.panelProps!.onApplyCurrent?.({ effort: "low" })).resolves.toBe(true);
    const writes = mocks.api.mock.calls.filter(([path, opts]) => path === "/assistant/conversations/example-conv/model" && opts?.method === "PUT");
    expect(writes.map(([, opts]) => opts?.json)).toEqual(["high", "low"].map((effort) => ({ launcher: "", machine_id: "example-machine", ...route, effort })));
  });

  it("uses default store, manager, model lists, quotas, API, rollback, and toast paths when controlled props are omitted", async () => {
    const session = makeSession({
      model_pick: { launcher: "relay", model: "sonnet" },
      service_tiers: [{ id: "default", name: "Standard" }, { id: "priority", name: "Fast" }],
    });
    mocks.getSession.mockReturnValue(session);
    mocks.assistantSetup.mockReturnValue({ provider: "relay", model: "sonnet", effort: "high", source: "pick" });
    // the panel also reads the four dimensions' catalog (an older hub's answer: no catalog); only the pick is refused
    let refused = false;
    mocks.api.mockImplementation(async (path: string) => {
      if (path === "/assistant/conversations/example-conv/model" && !refused) {
        refused = true;
        throw new Error("hub rejected");
      }
      return { ok: true };
    });
    mocks.forgetModel.mockResolvedValueOnce("cannot forget");

    await mount({ chat: makeChat({ session }) });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith("/execution/catalog", { query: { machine: "example-machine", purpose: "assistant" } });

    expect(mocks.panelProps?.initialView).toBe("routes");

    expect(mocks.useStore).toHaveBeenCalled();
    expect(mocks.useChosenManager).toHaveBeenCalled();
    expect(mocks.useModelLists).toHaveBeenCalled();
    expect(mocks.assistantLaunchers).toHaveBeenCalledWith("example-machine");
    expect(mocks.modelList).toHaveBeenCalled();
    expect(mocks.usePanelQuotas).toHaveBeenCalled();
    expect(mocks.assistantSetup).toHaveBeenCalled();
    expect(mocks.conversationSwitchState).toHaveBeenCalledWith({ machine_id: "example-machine", session_id: "example-conv" });

    // Default keepPick error rolls back session and toasts
    await expect(mocks.panelProps!.onPick({ provider: "claude", model: "opus", effort: "high" })).resolves.toBe(false);
    expect(mocks.api).toHaveBeenCalledWith("/assistant/conversations/example-conv/model", {
      method: "PUT",
      json: { launcher: "claude", model: "opus", effort: "high", machine_id: "example-machine" },
    });
    expect(mocks.upsertSession).toHaveBeenCalledTimes(2);
    expect(mocks.toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_failed", { error: "hub rejected" }), "error");

    // Default PickStrip back calls dropConversationPick
    act(() => host.querySelector<HTMLButtonElement>("[data-pick-strip] button")!.click());
    expect(mocks.dropConversationPick).toHaveBeenCalledWith(session);

    // Default reload, forget error toast, and setServiceTier
    mocks.panelProps!.onReload?.("claude");
    expect(mocks.readModels).toHaveBeenCalledWith("example-machine", "claude", { purpose: "assistant", refresh: true, first: false });
    mocks.panelProps!.onForget?.("claude", "vendor/x");
    await flush();
    expect(mocks.forgetModel).toHaveBeenCalledWith("example-machine", "claude", "vendor/x", "assistant");
    expect(mocks.toast).toHaveBeenCalledWith("cannot forget", "error");

    await expect(mocks.panelProps!.onApplyCurrent?.({ speed: "fast" })).resolves.toBe(true);
    expect(mocks.setServiceTier).toHaveBeenCalledWith(session, "priority");
  });

  it("uses default draft pick and explicit switch fallbacks when controlled props are omitted", async () => {
    const draftChat = makeChat({ session: undefined, kept: true });
    mocks.assistantSetup.mockReturnValue({ provider: "codex", model: "gpt-fast", effort: "low", source: "default" });
    await mount({ chat: draftChat });

    await expect(mocks.panelProps!.onPick({ provider: "codex", model: "gpt-fast", effort: "high", speed: "fast" })).resolves.toBe(true);
    expect(mocks.pickLauncher).toHaveBeenCalledWith("new", "codex");
    expect(mocks.pickModel).toHaveBeenCalledWith("new", "gpt-fast");
    expect(mocks.pickEffort).toHaveBeenCalledWith("new", "high");
    expect(mocks.pickServiceTier).toHaveBeenCalledWith("priority");

    // Default explicit switch fallback
    const session = makeSession();
    const request: ConversationSwitchRequest = {
      operation_id: "default-op-1",
      expected_epoch: 4,
      source_machine_id: session.machine_id,
      machine_id: session.machine_id,
      launcher: "codex",
      model: "gpt-fast",
      effort: "high",
    };
    mocks.getSession.mockReturnValue(session);
    mocks.assistantSetup.mockReturnValue({ provider: "claude", model: "opus", effort: "high", source: "default" });
    mocks.prepareConversationSwitch.mockResolvedValueOnce(request);
    mocks.submitConversationSwitch.mockResolvedValueOnce(undefined);

    await mount({ chat: makeChat({ session }) });
    await flush();

    await act(async () => {
      await mocks.panelProps!.onPick({ provider: "codex", model: "gpt-fast", effort: "high" });
    });
    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();

    expect(mocks.prepareConversationSwitch).toHaveBeenCalledWith(session, { launcher: "codex", model: "gpt-fast", effort: "high" });
    expect(mocks.submitConversationSwitch).toHaveBeenCalledWith(session, request);
    expect(mocks.toast).toHaveBeenCalledWith(t("chat-modelpanel.switch_requested"), undefined);
    expect(mocks.refreshAssistant).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("keeps a single ModelPanel mounted while switching engines cleanly with held state and renders last-good recovery", async () => {
    const session = makeSession({
      agent: "codex",
      launcher: "codex",
      model: "gpt-fast",
      effort: "high",
      turn_error_code: "turn_failed",
    });
    const infoWithUnavailable: AssistantLaunchers = {
      ...launchersInfo,
      unavailable: [{ name: "agy", display_name: "Antigravity CLI", kind: "launcher", agent: "agy", code: "not_main_chat", reason: "Antigravity companion disconnected" }],
    };
    mocks.assistantLaunchers.mockReturnValue({ info: infoWithUnavailable });
    mocks.getSession.mockReturnValue(session);
    mocks.assistantSetup.mockReturnValue({ provider: "codex", model: "gpt-fast", effort: "high", source: "default" });
    mocks.api.mockImplementation(async (path: string) => {
      if (path.endsWith("/model/last-good")) {
        return { last_good: { machine: "example-machine", at: "2026-11-29T00:00:00Z", spec: { runtime: "claude", channel: "native:claude", model: "opus", effort: "high" } } };
      }
      return { ok: true };
    });
    const execCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "claude" }, { runtime: "codex" }],
      channels: [{ name: "native:claude", kind: "native", runtimes: ["claude"], models: [{ canonical: "opus", name: "Opus 5.5", efforts: ["low", "high"] }] }],
      machines: [{ machine: "example-machine", online: true, known: true, runtimes: ["claude", "codex"], channels: ["native:claude", "native:codex"] }],
      verdicts: [
        { spec: { runtime: "claude", channel: "native:claude", model: "opus", effort: "high" }, level: "allowed", tier: "native", recommended: true },
      ],
    };

    await mount({ chat: makeChat({ session }), execution: execCatalog });
    await flush();

    // Unavailable launcher is rejected client-side immediately before optimistic keepPick or upsertSession.
    await expect(mocks.panelProps!.onPick({ provider: "agy", model: "gemini-4-neon" })).resolves.toBe(false);
    expect(mocks.toast).toHaveBeenCalledWith("Antigravity companion disconnected", "error");
    expect(mocks.upsertSession).not.toHaveBeenCalled();

    // Even before/after execution catalog arrives, only one ModelPanel renders (no modal swap) and banner shows last-good.
    expect(host.querySelector('[data-testid="panel-last-good"]')?.textContent).toContain("Opus 5.5");
    expect(mocks.panelProps!.held).toBe(false);

    // Cross-engine switch keeps ModelPanel mounted with held={true}.
    await act(async () => {
      await expect(mocks.panelProps!.onPick({ provider: "claude", model: "opus", effort: "high" })).resolves.toBe(false);
    });
    expect(mocks.panelProps!.held).toBe(true);
    expect(document.body.querySelector("[role=dialog]")?.textContent).toContain(t("chat-modelpanel.switch_title"));
  });

  it("never calls readModels or forgetModel for synthetic execution:<channel>:<runtime> IDs and routes Model-First spec picks through switch confirmation", async () => {
    const agySession = makeSession({
      agent: "agy",
      launcher: "agy",
      source_kind: "runtime",
      source_instance_id: "agy",
      model: "gemini-4-neon",
      effort: "high",
    });
    const agyInfo: AssistantLaunchers = {
      launchers: [
        { name: "agy", source: "agy", agent: "antigravity", display_name: "Antigravity CLI", assistant: true },
        { name: "claude", source: "builtin", agent: "claude", display_name: "Claude Code" },
      ],
      def: { provider: "claude", model: "opus", effort: "high" },
      unavailable: [],
    };
    const execCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "claude" }, { runtime: "agy" }],
      channels: [
        { name: "native:claude", kind: "native", runtimes: ["claude"], models: [{ canonical: "opus", name: "Opus 5.5" }] },
        { name: "gw", display_name: "Gateway", kind: "managed", runtimes: ["claude"], model_policy: { mode: "passthrough" }, models: [{ canonical: "sonnet", name: "Sonnet 5.5" }] },
      ],
      machines: [{ machine: "example-machine", online: true, known: true, runtimes: ["claude", "agy"], channels: ["native:claude", "gw"] }],
      verdicts: [
        { spec: { runtime: "claude", channel: "native:claude", model: "opus", effort: "high" }, level: "allowed", tier: "native", recommended: true },
      ],
    };
    const onKeepPick = vi.fn().mockResolvedValue(true);
    mocks.getSession.mockReturnValue(agySession);
    mocks.assistantLaunchers.mockReturnValue({ info: agyInfo });
    mocks.assistantSetup.mockReturnValue({ provider: "agy", model: "gemini-4-neon", effort: "high", source: "own" });

    await mount({
      chat: makeChat({ session: agySession }),
      execution: execCatalog,
      onKeepPick,
    });
    await flush();

    // Reloading or forgetting a synthetic execution: ID never triggers node launcher endpoints.
    mocks.panelProps!.onReload?.("execution:unknown:claude");
    mocks.panelProps!.onForget?.("execution:gw:claude", "vendor/custom-1");
    expect(mocks.readModels).not.toHaveBeenCalled();
    expect(mocks.forgetModel).not.toHaveBeenCalled();

    // Model-First pick (runtime + channel attached to real provider "claude") opens switch dialog with non-empty target name.
    await act(async () => {
      await expect(
        mocks.panelProps!.onPick({ provider: "claude", runtime: "claude", channel: "native:claude", model: "opus", effort: "high" }),
      ).resolves.toBe(false);
    });
    expect(onKeepPick).not.toHaveBeenCalled();
    expect(mocks.panelProps!.held).toBe(true);
    expect(document.body.querySelector("[role=dialog]")?.textContent).toContain("Claude Code");
  });

  it("keeps the open computer row stable through reconnect and validates the live destination", async () => {
    const session = makeSession();
    const current = { id: session.machine_id, name: "Laptop", online: true };
    const other = { id: "other", name: "Desktop", online: true };
    let finishPrepare!: (request: ConversationSwitchRequest) => void;
    const prepared = new Promise<ConversationSwitchRequest>((resolve) => { finishPrepare = resolve; });
    const props: AssistantModelPanelProps = {
      chat: makeChat({ session }), mid: current.id, anchor, onClose,
      canSwitch: true, typed: true, startServiceTier: false, launchersInfo,
      getModelList: controlledListOf, supervisionRequired: false, quotas: {},
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      machines: [current, other], getLatestSession: () => session,
      onPrepareSwitch: vi.fn(() => prepared), onSubmitSwitch: vi.fn(),
    };
    await mount(props);
    const selector = () => host.querySelector<HTMLButtonElement>("[data-testid=panel-computer-select]");
    const button = selector()!;
    const currentLabel = button.textContent;
    await act(async () => { button.click(); });
    expect(document.querySelector('[role="menuitemradio"]')).not.toBeNull();
    for (const change of [{ machines: [] }, { canSwitch: false }, { chat: makeChat({ session: undefined }) }, { machines: [current] }]) {
      await mount({ ...props, ...change });
      expect(selector()).toBe(button);
      expect(button.textContent).toBe(currentLabel);
      expect(button.disabled).toBe(true);
      await act(async () => { button.click(); });
      expect(document.querySelector('[role="menuitemradio"]')).toBeNull();
    }
    const restored = { ...props, machines: [current, { ...other, name: "Studio" }] };
    await mount(restored);
    expect(selector()).toBe(button);
    expect(button.disabled).toBe(false);
    await chooseComputer(button, "Studio");
    await mount({ ...props, machines: [current, { ...other, online: false }] });
    const confirm = dialogButton(t("chat-modelpanel.switch_confirm"));
    expect(confirm.disabled).toBe(true);
    await act(async () => { confirm.click(); });
    expect(props.onPrepareSwitch).not.toHaveBeenCalled();

    await mount(restored);
    await act(async () => { dialogButton(t("chat-modelpanel.switch_confirm")).click(); });
    expect(props.onPrepareSwitch).toHaveBeenCalledOnce();
    await mount({ ...restored, canSwitch: false });
    await act(async () => {
      finishPrepare({ operation_id: "move", expected_epoch: 1, source_machine_id: current.id, machine_id: other.id, launcher: "claude" });
    });
    expect(props.onSubmitSwitch).not.toHaveBeenCalled();
    await mount({ ...props, machines: [current], chat: makeChat({ session: makeSession({ session_id: "another" }) }) });
    expect(selector()).toBeNull();
  });

  it("shows a computer selector only when multiple computers exist and switches to the chosen targetMachineId", async () => {
    const session = makeSession();
    const oneMachine: Machine[] = [{ id: "example-machine", name: "Hub Mac", online: true }];
    const twoMachines: Machine[] = [
      { id: "example-machine", name: "Hub Mac", online: true },
      { id: "second-machine", name: "Studio Mac", online: true },
    ];
    const request: ConversationSwitchRequest = {
      operation_id: "move-op-1",
      expected_epoch: 5,
      source_machine_id: "example-machine",
      machine_id: "second-machine",
      launcher: "claude",
      model: "opus",
      effort: "high",
    };
    const onPrepareSwitch = vi.fn().mockResolvedValue(request);
    const onSubmitSwitch = vi.fn().mockResolvedValue(undefined);
    const onRefreshAssistant = vi.fn();

    // Hidden when only 1 computer exists (progressive disclosure).
    await mount({
      chat: makeChat({ session }),
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => session,
      machines: oneMachine,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
    });
    expect(host.querySelector("[data-testid=switch-computer-bar]")).toBeNull();

    // Hidden for guest conversations even when >1 computer exists.
    await mount({
      chat: makeChat({ session: makeSession({ guest: true }) }),
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => makeSession({ guest: true }),
      machines: twoMachines,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice: vi.fn(),
    });
    expect(host.querySelector("[data-testid=switch-computer-bar]")).toBeNull();

    // Shown for non-guest assistant conversations when >1 computer exists.
    await mount({
      chat: makeChat({ session }),
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => session,
      machines: twoMachines,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice: vi.fn(),
    });
    const select = host.querySelector<HTMLButtonElement>("[data-testid=panel-computer-select]")!;
    expect(select).not.toBeNull();
    expect(select.dataset.value).toBe("example-machine");

    await chooseComputer(select, "Studio Mac");
    expect(document.body.querySelector("[role=dialog]")?.textContent).toContain("Studio Mac");

    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();

    expect(onPrepareSwitch).toHaveBeenCalledWith(
      session,
      { launcher: "claude", model: "opus", effort: "high" },
      "second-machine",
    );
    expect(onSubmitSwitch).toHaveBeenCalledWith(session, request);
    expect(onRefreshAssistant).toHaveBeenCalledTimes(1);
    expectNoDefaultSingletons();
  });

  it.each([true, false])("requires an explicit target account and checks the target catalog before retaining an AGY model (listed=%s)", async listed => {
    const session = makeSession({ agent: "agy", launcher: "agy@work", model: "gemini", model_pick: { launcher: "agy@work", model: "gemini" } });
    const prepare = vi.fn().mockResolvedValue({ operation_id: "move" });
    const accounts = [{ name: "agy@work", agent: "agy", assistant: true }];
    mocks.api.mockImplementation(async (path: string) => path.includes("/models")
      ? { agent: "agy", models: [{ id: listed ? "gemini" : "alternative" }] }
      : { launchers: accounts });
    await mount({
      chat: makeChat({ session }), canSwitch: true, typed: true, startServiceTier: false,
      launchersInfo: { launchers: accounts, unavailable: [] }, getModelList: controlledListOf,
      setup: { provider: "agy@work", model: "gemini", source: "own" },
      supervisionRequired: false, quotas: {}, getLatestSession: () => session,
      machines: [{ id: "example-machine", name: "Main Mac", online: true }, { id: "second-machine", name: "Studio Mac", online: true }],
      onPrepareSwitch: prepare, onSubmitSwitch: vi.fn(), onRefreshAssistant: vi.fn(), onNotice: vi.fn(),
    });
    await chooseComputer(host.querySelector<HTMLButtonElement>("[data-testid=panel-computer-select]")!, "Studio Mac");
    const submit = () => dialogButton(t("chat-modelpanel.switch_confirm"));
    expect(submit().disabled).toBe(true);
    const choose = async (selector: string, value: string) => {
      const input = document.querySelector<HTMLSelectElement>(selector)!;
      await act(async () => {
        input.value = value;
        input.dispatchEvent(new Event("change", { bubbles: true }));
      });
    };
    await choose("[data-target-account]", "agy@work");
    expect(submit().disabled).toBe(!listed);
    if (!listed) await choose("[data-target-model]", "alternative");
    await act(async () => submit().click());
    expect(prepare).toHaveBeenCalledWith(session, { launcher: "agy@work", model: listed ? "gemini" : "alternative" }, "second-machine");
  });

  it("shows execution_machine_id as the current computer and lets a switched conversation move back to its logical machine", async () => {
    const twoMachines: Machine[] = [
      { id: "example-machine", name: "Main Mac", online: true },
      { id: "second-machine", name: "Studio Mac", online: true },
    ];
    const switched = makeSession({ machine_id: "example-machine", execution_machine_id: "second-machine" });
    const request: ConversationSwitchRequest = {
      operation_id: "op-back-1",
      expected_epoch: 2,
      source_machine_id: "example-machine",
      machine_id: "example-machine",
      launcher: "claude",
      model: "opus",
      effort: "high",
    };
    const onPrepareSwitch = vi.fn(async () => request);
    const onSubmitSwitch = vi.fn(async () => {});
    const onRefreshAssistant = vi.fn();

    await mount({
      chat: makeChat({ session: switched }),
      mid: "second-machine",
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => switched,
      machines: twoMachines,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice: vi.fn(),
    });

    const select = host.querySelector<HTMLButtonElement>("[data-testid=panel-computer-select]")!;
    expect(select.dataset.value).toBe("second-machine");
    expect(select.textContent).toContain(t("chat-modelpanel.switch_computer_current", { name: "Studio Mac" }));

    // Switching back to the original logical machine must work instead of being treated as a no-op.
    await chooseComputer(select, "Main Mac");
    expect(document.body.querySelector("[role=dialog]")?.textContent).toContain("Main Mac");

    await act(async () => {
      dialogButton(t("chat-modelpanel.switch_confirm")).click();
    });
    await flush();

    expect(onPrepareSwitch).toHaveBeenCalledWith(
      switched,
      { launcher: "claude", model: "opus", effort: "high" },
      "example-machine",
    );
    expect(onSubmitSwitch).toHaveBeenCalledWith(switched, request);
    expectNoDefaultSingletons();
  });

  it("shows a computer picker for new side conversations only when multiple computers exist", async () => {
    const oneMachine: Machine[] = [{ id: "example-machine", name: "Main Mac", online: true }];
    const twoMachines: Machine[] = [
      { id: "example-machine", name: "Main Mac", online: true },
      { id: "second-machine", name: "Studio Mac", online: true },
    ];
    const onPickMachine = vi.fn();

    // Hidden with a single computer.
    await mount({
      chat: makeChat({ session: undefined, isMain: false }),
      mid: "example-machine",
      defaultMachineId: "example-machine",
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => undefined,
      machines: oneMachine,
      onPickMachine,
    });
    expect(host.querySelector("[data-testid=start-computer-bar]")).toBeNull();

    // Hidden when starting the main conversation.
    await mount({
      chat: makeChat({ session: undefined, isMain: true }),
      mid: "example-machine",
      defaultMachineId: "example-machine",
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => undefined,
      machines: twoMachines,
      onPickMachine,
    });
    expect(host.querySelector("[data-testid=start-computer-bar]")).toBeNull();

    // Shown for a new side conversation when >1 computer exists.
    await mount({
      chat: makeChat({ session: undefined, isMain: false }),
      mid: "example-machine",
      defaultMachineId: "example-machine",
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      launchersInfo,
      getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "default" },
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => undefined,
      machines: twoMachines,
      onPickMachine,
    });
    const select = host.querySelector<HTMLButtonElement>("[data-testid=start-computer-bar] [data-testid=panel-computer-select]")!;
    expect(select).not.toBeNull();
    expect(select.dataset.value).toBe("example-machine");

    await chooseComputer(select, "Studio Mac");
    expect(onPickMachine).toHaveBeenLastCalledWith("second-machine");

    await chooseComputer(select, "Main Mac");
    expect(onPickMachine).toHaveBeenLastCalledWith(undefined);
    expectNoDefaultSingletons();
  });
  it("pins and unpins a conversation's own pick from the panel, only where the hub offers it", async () => {
    const picked = makeSession({ title: "Release chat", model_pick: { launcher: "claude", model: "opus" } });
    const onKeepPin = vi.fn(async () => true);
    const onNotice = vi.fn();
    const base = {
      chat: makeChat({ session: picked }), canSwitch: true, typed: true, startServiceTier: false, launchersInfo, getModelList: controlledListOf,
      setup: { provider: "claude", model: "opus", effort: "high", source: "pick" } satisfies AssistantSetup, quotas: sampleQuotas,
      supervisionRequired: false, getLatestSession: () => picked, onKeepPin, onNotice,
    };
    await mount({ ...base, canPin: false });
    expect(host.querySelector('[data-testid="panel-pin"]')).toBeNull();
    await mount({ ...base, canPin: true, chat: makeChat({ session: makeSession() }) });
    expect(host.querySelector('[data-testid="panel-pin"]')).toBeNull(); // no pick: it follows the defaults, nothing to pin
    await mount({ ...base, canPin: true });
    const toggle = host.querySelector<HTMLInputElement>('[data-testid="panel-pin-toggle"]')!;
    expect(toggle.checked).toBe(false);
    await act(async () => { toggle.click(); });
    await flush();
    expect(onKeepPin).toHaveBeenCalledWith(picked, true);
    expect(onNotice).toHaveBeenCalledWith(expect.stringContaining("Release chat"), "ok");
    const pinned = { ...picked, model_pick: { ...picked.model_pick!, pinned: true } };
    await mount({ ...base, canPin: true, chat: makeChat({ session: pinned }), getLatestSession: () => pinned });
    const on = host.querySelector<HTMLInputElement>('[data-testid="panel-pin-toggle"]')!;
    expect(on.checked).toBe(true);
    await act(async () => { on.click(); });
    await flush();
    expect(onKeepPin).toHaveBeenLastCalledWith(pinned, false);
    expectNoDefaultSingletons();
  });

  it("pins through PUT …/model {pinned} and keeps the pin when another model is picked", async () => {
    const picked = makeSession({ model_pick: { launcher: "claude", model: "opus", pinned: true } });
    mocks.useStore.mockImplementation((selector: (s: { features: string[] }) => unknown) =>
      selector({ features: ["assistant_segments", "typed_models", "assistant_model_pick_pin"] }));
    mocks.getSession.mockReturnValue(picked);
    await mount({ chat: makeChat({ session: picked }), launchersInfo, getModelList: controlledListOf, quotas: sampleQuotas, execution: null, supervisionRequired: false,
      setup: { provider: "claude", model: "opus", effort: "high", source: "pick" } satisfies AssistantSetup });
    const toggle = host.querySelector<HTMLInputElement>('[data-testid="panel-pin-toggle"]')!;
    expect(toggle.checked).toBe(true);
    await act(async () => { toggle.click(); });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith("/assistant/conversations/example-conv/model", { method: "PUT", json: { pinned: false, machine_id: "example-machine" } });
    expect(mocks.upsertSession).toHaveBeenCalledWith(expect.objectContaining({ model_pick: { launcher: "claude", model: "opus", pinned: false } }));
    mocks.api.mockClear(); mocks.upsertSession.mockClear();
    await act(async () => { await mocks.panelProps!.onPick({ provider: "claude", model: "sonnet" }); });
    await flush();
    expect(mocks.upsertSession).toHaveBeenCalledWith(expect.objectContaining({ model_pick: expect.objectContaining({ model: "sonnet", pinned: true }) }));
    const put = mocks.api.mock.calls.find((c) => String(c[0]).endsWith("/model"));
    expect((put?.[1] as { json: object }).json).not.toHaveProperty("pinned");
  });

  it("puts the pin back and says why when the hub refuses it", async () => {
    const picked = makeSession({ model_pick: { launcher: "claude", model: "opus" } });
    mocks.useStore.mockImplementation((selector: (s: { features: string[] }) => unknown) =>
      selector({ features: ["assistant_segments", "typed_models", "assistant_model_pick_pin"] }));
    mocks.getSession.mockReturnValue(picked);
    await mount({ chat: makeChat({ session: picked }), launchersInfo, getModelList: controlledListOf, quotas: sampleQuotas, execution: null, supervisionRequired: false,
      setup: { provider: "claude", model: "opus", effort: "high", source: "pick" } satisfies AssistantSetup });
    mocks.api.mockImplementation(async (path: string) => {
      if (path.endsWith("/model")) throw new Error("hub rejected");
      return {};
    });
    mocks.toast.mockClear(); mocks.upsertSession.mockClear();
    await act(async () => { host.querySelector<HTMLInputElement>('[data-testid="panel-pin-toggle"]')!.click(); });
    await flush();
    expect(mocks.upsertSession).toHaveBeenNthCalledWith(1, expect.objectContaining({ model_pick: { launcher: "claude", model: "opus", pinned: true } }));
    expect(mocks.upsertSession).toHaveBeenLastCalledWith(expect.objectContaining({ model_pick: { launcher: "claude", model: "opus" } }));
    expect(mocks.toast).toHaveBeenCalledWith(t("chat-modelpanel.pin_failed", { error: "hub rejected" }), "error");
  });

  it("offers Follow default and a selectable Default row when main chat is kept on its running launcher behind a model-less runtime default (#31512)", async () => {
    const runtimeDefaultInfo: AssistantLaunchers = {
      launchers: [
        { name: "runtime", source: "runtime", agent: "claude", assistant: true, model: "默认" },
        { name: "codex-gw", source: "persona", agent: "codex", model: "gpt-5.5" },
        { name: "team-api", source: "persona", agent: "claude", model: "claude-sonnet-4-5" },
      ],
      def: { provider: "runtime" },
      unavailable: [],
    };
    const runtimeLists: Record<string, ModelList> = {
      runtime: { list: { agent: "claude", models: [] } },
      "codex-gw": { list: { agent: "codex", models: [] } },
      "team-api": { list: { agent: "claude", models: [] } },
    };
    const mainSession = makeSession({ launcher: "claude", agent: "claude", model: "opus", effort: "high" });
    const mainChat = makeChat({ session: mainSession, isMain: true, followsDefault: true, config: "runtime" });
    const ownSetup: AssistantSetup = { provider: "claude", model: "opus", effort: "high", source: "own" };
    const switchReq: ConversationSwitchRequest = {
      operation_id: "op-follow-runtime",
      expected_epoch: 1,
      source_machine_id: "example-machine",
      machine_id: "example-machine",
      launcher: "runtime",
    };
    const onPrepareSwitch = vi.fn().mockResolvedValue(switchReq);
    const onSubmitSwitch = vi.fn().mockResolvedValue(undefined);
    const onRefreshAssistant = vi.fn().mockResolvedValue(undefined);
    const onNotice = vi.fn();

    await mount({
      chat: mainChat,
      launchersInfo: runtimeDefaultInfo,
      getModelList: (provider) => runtimeLists[provider] ?? {},
      setup: ownSetup,
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => mainSession,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
      onNotice,
    });

    // Runtime launcher has a pickable Default model row even with an empty catalog and placeholder model.
    const runtimeProvider = mocks.panelProps!.providers.find((p) => p.id === "runtime")!;
    expect(runtimeProvider.models?.map((m) => m.id)).toEqual(["default"]);

    // Picking the runtime Default row opens the explicit switch confirmation dialog targeting runtime without a model.
    await expect(act(async () => mocks.panelProps!.onPick({ provider: "runtime", model: "default" }))).resolves.toBe(false);
    await flush();
    expect(dialogButton(t("chat-modelpanel.switch_confirm"))).toBeDefined();
    await act(async () => { dialogButton(t("common.cancel")).click(); });
    await flush();

    // PickStrip exposes Follow default for source="own" on a default-following conversation.
    const followBtn = host.querySelector<HTMLButtonElement>('[data-pick-strip="own"] button')!;
    expect(followBtn).not.toBeNull();
    expect(followBtn.textContent?.trim()).toBe(t("chat-modelpill.follow_default"));

    await act(async () => { followBtn.click(); });
    await flush();

    // Opens the explicit switch confirmation dialog targeting runtime's default without pinning a model.
    const confirmBtn = dialogButton(t("chat-modelpanel.switch_confirm"));
    expect(confirmBtn).toBeDefined();
    await act(async () => { confirmBtn.click(); });
    await flush();

    expect(onPrepareSwitch).toHaveBeenCalledWith(mainSession, { launcher: "runtime" });
    expect(onSubmitSwitch).toHaveBeenCalledWith(mainSession, switchReq);
    expect(onClose).toHaveBeenCalled();
    expectNoDefaultSingletons();
  });

  it("hides Follow default on source='own' when the default launcher is unavailable or the chat does not follow defaults", async () => {
    const mainSession = makeSession({ launcher: "claude", agent: "claude", model: "opus", effort: "high" });
    const codexDefaultInfo: AssistantLaunchers = {
      launchers: [
        { name: "codex-gw", source: "persona", agent: "codex", model: "gpt-5.5" },
      ],
      def: { provider: "codex-gw" },
      unavailable: [],
    };
    const ownSetup: AssistantSetup = { provider: "claude", model: "opus", effort: "high", source: "own" };

    // Without switching support, another-engine default is marked unavailable so Follow default is not offered.
    await mount({
      chat: makeChat({ session: mainSession, isMain: true, followsDefault: true, config: "codex-gw" }),
      launchersInfo: codexDefaultInfo,
      getModelList: () => ({ list: { agent: "codex", models: [] } }),
      setup: ownSetup,
      canSwitch: false,
      typed: false,
      startServiceTier: false,
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => mainSession,
    });
    expect(host.querySelector('[data-pick-strip="own"] button')).toBeNull();

    // Side chat (followsDefault=false) never shows Follow default on source="own".
    const runtimeDefaultInfo: AssistantLaunchers = {
      launchers: [{ name: "runtime", source: "runtime", agent: "claude", assistant: true, model: "默认" }],
      def: { provider: "runtime" },
      unavailable: [],
    };
    await mount({
      chat: makeChat({ session: mainSession, isMain: false, followsDefault: false, config: "runtime" }),
      launchersInfo: runtimeDefaultInfo,
      getModelList: () => ({ list: { agent: "claude", models: [] } }),
      setup: ownSetup,
      canSwitch: true,
      typed: false,
      startServiceTier: false,
      supervisionRequired: false,
      quotas: {},
      getLatestSession: () => mainSession,
    });
    expect(host.querySelector('[data-pick-strip="own"] button')).toBeNull();
    expectNoDefaultSingletons();
  });
});
