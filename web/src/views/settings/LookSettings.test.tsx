// @vitest-environment jsdom
// Theme color "Match avatar" (ui/look.ts): the persona store keeps the chosen persona's accent (views/assistant/Persona.tsx setPS),
// and the picker offers "Match avatar" only while that accent is there or it is already the choice.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const hub = vi.hoisted(() => ({ result: null as unknown, fail: false, token: "" }));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...real,
    getToken: () => hub.token,
    // An older hub (no /looks): the packages from /personas, the choice this browser's (Persona.test.tsx has /looks).
    api: vi.fn((path: string, init?: { json?: unknown }) =>
      path === "/auth/url-sign" ? Promise.resolve(mockUrlSignResponse(init))
      : hub.fail ? Promise.reject(new Error("offline")) : path === "/looks" ? Promise.reject(new real.ApiError(404, "not found", {})) : Promise.resolve(hub.result)),
  };
});
import { t } from "../../i18n";
import { applyFonts, fontPreference } from "../../ui/font-preference";
import { BUILTIN_PERSONA, type PersonaInfo } from "../../lib/persona";
import { ACCENT_PRESETS, applyLook, REPLY_HIGHLIGHT_KEY, savedPersonaAccent, setAccentChoice, setGlassTranslucency, setPersonaAccent, setReplyHighlight, setSurfaceStyle } from "../../ui/look";
import { TONES } from "../../ui/tone";
import { choosePersona, refreshPersonas } from "../assistant/Persona";
import { AgentIconStyleRows, AssistantTokenSpeedRow, ConversationTopicsBarRow, FontRows, NavRailSideRow, ReplyHighlightRow, SurfaceStyleRow, ThemeColorPicker, ToneRow, TurnLoadingStyleRows } from "./LookSettings";
import { ASSISTANT_TOKEN_SPEED_KEY, setAssistantTokenSpeedShown } from "../../lib/assistant-token-speed";
import { setAgentEngineBadgeShown, setAgentIconBackdrop } from "../../lib/agent-avatar-style";
import { setTurnLoadingIcon, setTurnLoadingSurface } from "../../lib/turn-loading-style";
import { NAV_RAIL_SIDE_KEY, navRailSide, setNavRailSide } from "../../lib/nav-rail-side";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
// preload() waits on <img> loads, which jsdom never fires
vi.stubGlobal("Image", class { onload: (() => void) | null = null; onerror: (() => void) | null = null; set src(_: string) { queueMicrotask(() => this.onload?.()); } });

const pack = (rev: string, accent?: string): PersonaInfo => ({
  id: "frog",
  rev,
  manifest: {
    format: 1, id: "frog", name: "奶蛙",
    avatar: { sizes: { "128": "avatar.png" } },
    dot: { states: { idle: { file: "idle.png" } } },
    ...(accent ? { colors: { light: { accent } } } : {}),
  },
});
const list = (...p: PersonaInfo[]) => ({ personas: p });

it("shows the light and the dark tone in the same place whatever the scheme, and marks the one in use", async () => {
  localStorage.clear();
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const layout = () => [...host.querySelectorAll('[role="radiogroup"]')].map((g) => [g.getAttribute("aria-label"), g.querySelectorAll('[role="radio"]').length]);
  try {
    act(() => root.render(<ToneRow />));
    const before = layout();
    expect(TONES).toEqual(["default", "graphite", "dimmed", "warm", "midnight", "oled", "forest", "lavender", "paper"]);
    expect(before).toEqual([[t("ui-look.tone_light_label"), TONES.length], [t("ui-look.tone_dark_label"), TONES.length]]);
    const inUse = () => [...host.querySelectorAll("[data-tone-scheme]")].filter((s) => s.textContent?.includes(t("ui-look.tone_in_use"))).map((s) => s.getAttribute("data-tone-scheme"));
    expect(inUse()).toEqual(["light"]);
    await act(async () => document.documentElement.classList.add("dark"));
    expect(layout()).toEqual(before);
    expect(inUse()).toEqual(["dark"]);
  } finally {
    act(() => root.unmount());
    host.remove();
    document.documentElement.classList.remove("dark");
  }
});

it("previews the actual bubbles and check colors for each scheme and respects a fixed accent", () => {
  localStorage.clear();
  const host = document.createElement("div");
  const root = createRoot(host);
  try {
    act(() => root.render(<ToneRow />));
    const card = (scheme: string, tone: typeof TONES[number]) =>
      host.querySelectorAll<HTMLButtonElement>(`[data-tone-scheme="${scheme}"] [role="radio"]`)[TONES.indexOf(tone)];
    const paper = card("light", "paper"), slate = card("dark", "dimmed");
    act(() => { paper.click(); slate.click(); });
    const bubble = (el: HTMLElement) => el.querySelector<HTMLElement>(".ml-auto")!.style.background;
    const check = (el: HTMLElement) => el.querySelector<HTMLElement>(".absolute")!.style;
    expect(bubble(paper)).toBe("rgb(220, 234, 255)");
    expect(bubble(slate)).toBe("rgb(29, 53, 87)");
    expect(check(paper).background).toBe("rgb(53, 109, 163)");
    expect(check(paper).color).toBe("rgb(255, 255, 255)");
    expect(check(slate).color).toBe("rgb(17, 17, 19)");
    act(() => setAccentChoice("lark"));
    expect(bubble(paper)).toBe("rgb(209, 227, 255)");
    expect(bubble(slate)).toBe("rgb(19, 48, 99)");
    expect(check(paper).background).not.toBe("rgb(53, 109, 163)");
  } finally {
    act(() => root.unmount());
    setAccentChoice("default");
    localStorage.clear();
    delete document.documentElement.dataset.darkTheme;
    delete document.documentElement.dataset.lightTheme;
  }
});

it("picks each scheme's tone on its own and can return to Default", () => {
  localStorage.clear();
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    act(() => root.render(<ToneRow />));
    const [light, dark] = [...host.querySelectorAll('[role="radiogroup"]')].map((g) => g.querySelectorAll<HTMLButtonElement>('[role="radio"]'));
    expect([...light].map((radio) => radio.textContent)).toEqual(
      TONES.map((tone) => t(`ui-look.tone_${tone}`)),
    );
    expect(light[0].getAttribute("aria-label")).toBe(t("ui-look.tone_option", { scheme: t("ui-look.tone_light_label"), name: t("ui-look.tone_default") }));
    expect([light[0], dark[0]].map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "true"]);
    act(() => light[3].click());
    act(() => dark[1].click());
    expect([light[3], dark[1]].map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "true"]);
    expect(localStorage.getItem("persona.lightTheme")).toBe("warm");
    expect(localStorage.getItem("persona.darkTheme")).toBe("graphite");
    expect(document.documentElement.dataset.lightTheme).toBe("warm");
    expect(document.documentElement.dataset.darkTheme).toBe("graphite");
    act(() => light[0].click());
    expect(light[0].getAttribute("aria-checked")).toBe("true");
    expect(localStorage.getItem("persona.lightTheme")).toBeNull();
    expect(document.documentElement.dataset.lightTheme).toBeUndefined();
    expect(document.documentElement.dataset.darkTheme).toBe("graphite");
  } finally {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    delete document.documentElement.dataset.darkTheme;
    delete document.documentElement.dataset.lightTheme;
  }
});

describe("the persona store keeps 跟随形象's accent", () => {
  beforeEach(() => {
    hub.fail = false;
    hub.token = "tok";
  });
  afterEach(() => {
    hub.token = "";
  });

  it("saves the chosen pack's accent, keeps it through a failed load, and clears it for a built-in or a pack gone", async () => {
    hub.result = list(pack("1", "#94600A"));
    choosePersona("frog");
    await refreshPersonas();
    expect(savedPersonaAccent()).toEqual({ light: "#94600a", dark: "#94600a" });

    // new colors in the list: the accent follows
    hub.result = list(pack("2", "#27747F"));
    await refreshPersonas();
    expect(savedPersonaAccent()).toEqual({ light: "#27747f", dark: "#27747f" });

    // the hub out of reach: the last accent stays
    hub.fail = true;
    await refreshPersonas();
    expect(savedPersonaAccent()).toEqual({ light: "#27747f", dark: "#27747f" });
    hub.fail = false;

    // a built-in has no accent
    choosePersona(BUILTIN_PERSONA);
    expect(savedPersonaAccent()).toBeNull();
    choosePersona("frog");
    expect(savedPersonaAccent()).toEqual({ light: "#27747f", dark: "#27747f" });

    // the pack is gone from the hub's list
    hub.result = list();
    await refreshPersonas();
    expect(savedPersonaAccent()).toBeNull();
  });
});

describe("主题色's options", () => {
  let host: HTMLDivElement;
  let root: Root;
  const draw = async () => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<ThemeColorPicker />));
    return [...host.querySelectorAll('[role="radio"]')];
  };
  beforeEach(() => {
    localStorage.clear();
    setPersonaAccent(null);
    setAccentChoice("default");
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("has no 跟随形象 while the persona brings no colors", async () => {
    const radios = await draw();
    expect(radios).toHaveLength(1 + ACCENT_PRESETS.length);
    expect(radios.some((r) => r.getAttribute("aria-label")?.startsWith("跟随形象"))).toBe(false);
  });

  it("offers 跟随形象 when the persona brings an accent", async () => {
    setPersonaAccent({ light: "#94600a", dark: "#b47a0c" });
    const radios = await draw();
    expect(radios).toHaveLength(2 + ACCENT_PRESETS.length);
    expect(radios[1]!.getAttribute("aria-label")).toMatch(/^跟随形象/);
  });

  it("keeps 跟随形象 in sight once chosen, saying this persona has none", async () => {
    setAccentChoice("persona");
    const radios = await draw();
    expect(radios).toHaveLength(2 + ACCENT_PRESETS.length);
    expect(radios[1]!.getAttribute("aria-checked")).toBe("true");
    expect(radios[1]!.getAttribute("aria-label")).toBe("跟随形象，该形象未设置");
  });

  it("offers and applies 跟随形象 for an uploaded avatar with colors", async () => {
    const uploaded: PersonaInfo = {
      id: "u-demo0002",
      rev: "r1",
      manifest: {
        format: 1,
        id: "u-demo0002",
        name: "Mikan",
        avatar: { sizes: { "128": "avatar/128.png" } },
        dot: { states: { idle: { file: "dot/idle.png" } } },
        source: { kind: "upload", color: { seed: "#3A7BD5", auto: false } },
        colors: { light: { primary: "#3A7BD5", accent: "#2255A0" }, dark: { primary: "#3A7BD5", accent: "#6BA0E8" } },
      },
    };
    hub.result = list(uploaded);
    choosePersona("u-demo0002");
    await refreshPersonas();
    expect(savedPersonaAccent()).toEqual({ light: "#2255a0", dark: "#6ba0e8" });
    const radios = await draw();
    expect(radios).toHaveLength(2 + ACCENT_PRESETS.length);
    const matchAvatar = radios[1] as HTMLButtonElement;
    expect(matchAvatar.getAttribute("aria-label")).toBe("跟随形象，Mikan");
    await act(async () => matchAvatar.click());
    expect(document.documentElement.dataset.accent).toBe("persona");
    expect(document.getElementById("persona-accent")?.textContent).toContain("--accent: #2255a0;");
  });

  it("keeps Reply highlighting out of the theme color picker", async () => {
    const radios = await draw();
    expect(radios).toHaveLength(1 + ACCENT_PRESETS.length);
    expect(radios.some((radio) => radio.getAttribute("aria-label")?.includes(t("ui-look.reply_highlight")))).toBe(false);
  });
});

describe("Reply highlighting", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(async () => {
    localStorage.clear();
    setAccentChoice("coral");
    setReplyHighlight("off");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<ReplyHighlightRow />));
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    applyLook();
  });

  it("turns Auto on independently of the selected accent, updates the preview, and restores Off", () => {
    const group = host.querySelector<HTMLElement>('[data-settings-row="reply-highlight"] [role="radiogroup"]')!;
    const [off, auto] = group.querySelectorAll<HTMLButtonElement>('[role="radio"]');
    const after = host.querySelector('[data-reply-highlight-preview="after"]');
    expect(off!.getAttribute("aria-checked")).toBe("true");
    expect(after?.getAttribute("data-selected")).toBe("false");
    act(() => auto!.click());
    expect(auto!.getAttribute("aria-checked")).toBe("true");
    expect(after?.getAttribute("data-selected")).toBe("true");
    expect(localStorage.getItem(REPLY_HIGHLIGHT_KEY)).toBe("auto");
    expect(localStorage.getItem("persona.accent")).toBe("coral");
    expect(document.documentElement.dataset.accent).toBe("coral");
    expect(document.documentElement.dataset.replyHighlight).toBe("auto");
    act(() => off!.click());
    expect(after?.getAttribute("data-selected")).toBe("false");
    expect(document.documentElement.dataset.replyHighlight).toBeUndefined();
  });
});

describe("Appearance font settings", () => {
  let host: HTMLDivElement;
  let root: Root;
  const select = async (name: string, value: string) => {
    const input = [...host.querySelectorAll("select")].find((el) => el.getAttribute("aria-label") === name)!;
    await act(async () => { input.value = value; input.dispatchEvent(new Event("change", { bubbles: true })); });
  };
  const button = (label: string) => [...host.querySelectorAll("button")].find((el) => el.textContent === label);
  const setFamily = async (family: string) => {
    const input = host.querySelector("input")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, family);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };

  beforeEach(async () => {
    localStorage.clear();
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(() => ({
      measureText: () => ({ width: 100 }),
    }) as unknown as CanvasRenderingContext2D);
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<FontRows />));
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    applyFonts();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("shows terminal guidance only for code and previews a custom font before applying it", async () => {
    expect(host.textContent?.match(new RegExp(t("ui-look.font_mono_hint"), "g"))).toHaveLength(1);
    expect(host.querySelector("pre code")?.textContent).toContain("const");
    await select(t("ui-look.font_sans"), "custom");
    expect(button(t("ui-look.font_browse"))).toBeUndefined();
    await setFamily("Unavailable Sample");
    expect(host.querySelector<HTMLElement>(".prose-j")!.style.fontFamily).toContain("Unavailable Sample");
    expect(host.textContent).toContain(t("ui-look.font_unavailable", { kind: t("ui-look.font_sans") }));
    expect(fontPreference().sans.preset).toBe("default");
    await act(async () => button(t("ui-look.font_apply"))!.click());
    expect(fontPreference().sans).toEqual({ preset: "custom", family: "Unavailable Sample" });
  });

  it("asks for installed fonts on click and leaves manual entry available after denial", async () => {
    const list = vi.fn().mockRejectedValueOnce(new Error("denied")).mockResolvedValueOnce([
      { family: "Example Mono" }, { family: "Example Mono" }, { family: "A;B" },
    ]);
    vi.stubGlobal("queryLocalFonts", list);
    await select(t("ui-look.font_mono"), "custom");
    expect(list).not.toHaveBeenCalled();
    await act(async () => button(t("ui-look.font_browse"))!.click());
    expect(host.textContent).toContain(t("ui-look.font_browse_unavailable"));
    expect(host.querySelector("input")).not.toBeNull();
    await act(async () => button(t("ui-look.font_browse"))!.click());
    const local = [...host.querySelectorAll("select")].at(-1)!;
    expect([...local.options].map((o) => o.value)).toEqual(["", "Example Mono"]);
    await select(t("ui-look.font_local_label", { kind: t("ui-look.font_mono") }), "Example Mono");
    expect(host.querySelector("input")!.value).toBe("Example Mono");
    expect(fontPreference().mono.preset).toBe("default");
  });
});

describe("Window style & glass translucency controls", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setSurfaceStyle("default");
    setGlassTranslucency(75);
    applyLook();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<SurfaceStyleRow />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    applyLook();
  });

  it("keeps a saved translucency ready under Default and applies it when Frosted Glass is selected", async () => {
    const slider = host.querySelector<HTMLInputElement>('input[type="range"]')!;
    expect(slider.value).toBe("75");
    expect(slider.step).toBe("5");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(slider, "90");
      slider.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(slider.value).toBe("90");
    expect(document.documentElement.style.getPropertyValue("--glass-t")).toBe("");

    const liquidGlassBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("ui-look.surface_liquid_glass"))!;
    await act(async () => liquidGlassBtn.click());
    expect(document.documentElement.style.getPropertyValue("--glass-t")).toBe("0.90");

    const defaultBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("ui-look.surface_default"))!;
    await act(async () => defaultBtn.click());
    expect(host.querySelector('input[type="range"]')).toBe(slider);
    expect(slider.value).toBe("90");
    expect(document.documentElement.style.getPropertyValue("--glass-t")).toBe("");
  });
});

describe("Agent icon presentation controls", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setAgentIconBackdrop("none");
    setAgentEngineBadgeShown(true);
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<AgentIconStyleRows />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
  });

  it("toggles circular backdrop and hosting engine badge preferences", async () => {
    const circleBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("ui-look.agent_icon_backdrop_circle"))!;
    await act(async () => circleBtn.click());
    expect(localStorage.getItem("persona.agent-icon-backdrop")).toBe("circle");

    const badgeSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="agent-engine-badge"] [role="switch"]')!;
    expect(badgeSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => badgeSwitch.click());
    expect(badgeSwitch.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem("persona.agent-engine-badge")).toBe("0");

    const bareBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("ui-look.agent_icon_backdrop_none"))!;
    await act(async () => bareBtn.click());
    expect(localStorage.getItem("persona.agent-icon-backdrop")).toBeNull();
  });
});

describe("Turn loading indicator and capsule controls", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setTurnLoadingIcon("auto");
    setTurnLoadingSurface("plain");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<TurnLoadingStyleRows />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
  });

  it("updates loading icon and capsule background preferences and refreshes live preview", async () => {
    const previewRoot = host.querySelector<HTMLElement>("[data-turn-loading-preview]")!;
    const previewCapsules = () => [...previewRoot.querySelectorAll<HTMLElement>(".turn-capsule")];
    expect(previewRoot.querySelectorAll("button")).toHaveLength(0);
    expect(previewCapsules()).toHaveLength(2);
    expect(previewCapsules().every((el) => el.dataset.expandable === "false")).toBe(true);
    expect(previewCapsules().map((el) => el.dataset.surface)).toEqual(["plain", "plain"]);
    expect(previewCapsules().map((el) => el.dataset.lead)).toEqual(["avatar", "mark"]);

    const radios = () => [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="turn-loading-icon"] [role="radio"]')];
    expect(radios().map((r) => r.tabIndex)).toEqual([0, -1, -1, -1, -1, -1]);

    const gridRadio = host.querySelector<HTMLButtonElement>(`[data-settings-row="turn-loading-icon"] [role="radio"][aria-label="${t("ui-look.turn_loading_icon_grid")}"]`)!;
    await act(async () => gridRadio.click());
    expect(localStorage.getItem("persona.turn-loading-icon")).toBe("grid");
    expect(previewCapsules().map((el) => el.dataset.lead)).toEqual(["mark", "mark"]);

    await act(async () => gridRadio.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })));
    expect(localStorage.getItem("persona.turn-loading-icon")).toBe("pulse");
    expect(document.activeElement).toBe(radios()[5]);

    await act(async () => radios()[5].dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true })));
    expect(localStorage.getItem("persona.turn-loading-icon")).toBeNull();
    expect(document.activeElement).toBe(radios()[0]);

    const surfaceRadios = () => [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="turn-loading-surface"] [role="radio"]')];
    expect(surfaceRadios().map((r) => r.tabIndex)).toEqual([0, -1, -1]);
    expect(surfaceRadios().every((r) => r.className.includes("pointer-coarse:min-h-11"))).toBe(true);
    expect(host.querySelector('[data-settings-row="turn-loading-icon"] [role="radiogroup"]')?.className).toContain("md:grid-cols-6");
    expect(radios().every((r) => !r.innerHTML.includes("whitespace-nowrap"))).toBe(true);

    const glowBtn = surfaceRadios().find((b) => b.textContent === t("ui-look.turn_loading_surface_glow"))!;
    await act(async () => glowBtn.click());
    expect(localStorage.getItem("persona.turn-loading-surface")).toBe("glow");
    expect(previewCapsules().map((el) => el.dataset.surface)).toEqual(["glow", "glow"]);
    expect(previewCapsules().map((el) => el.dataset.tone)).toEqual(["warm", "warm"]);

    await act(async () => glowBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true })));
    expect(localStorage.getItem("persona.turn-loading-icon")).toBeNull();
    expect(localStorage.getItem("persona.turn-loading-surface")).toBeNull();
    expect(document.activeElement).toBe(surfaceRadios()[0]);
  });
});

describe("Top conversation topics bar setting", () => {
  let host: HTMLDivElement;
  let root: Root;
  const storageKey = "persona.conversation-topics-bar";

  beforeEach(async () => {
    localStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<ConversationTopicsBarRow />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
  });

  it("defaults to off, persists an opt-in, and syncs across tabs", async () => {
    const sw = host.querySelector<HTMLButtonElement>('[data-settings-row="conversation-topics-bar"] [role="switch"]')!;
    expect(sw).not.toBeNull();
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(storageKey)).toBeNull();

    await act(async () => sw.click());
    expect(sw.getAttribute("aria-checked")).toBe("true");
    expect(localStorage.getItem(storageKey)).toBe("true");

    await act(async () => sw.click());
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(storageKey)).toBeNull();

    localStorage.setItem(storageKey, "true");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: storageKey, newValue: "true" }));
    });
    expect(sw.getAttribute("aria-checked")).toBe("true");

    localStorage.removeItem(storageKey);
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: storageKey, oldValue: "true" }));
    });
    expect(sw.getAttribute("aria-checked")).toBe("false");
  });
});

describe("Message navigation bar position setting", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setNavRailSide("right");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<NavRailSideRow />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    setNavRailSide("right");
  });

  it("defaults to right, switches to left, clears storage on right, and syncs across tabs", async () => {
    const radios = () => [...host.querySelectorAll<HTMLButtonElement>('[data-settings-row="nav-rail-side"] [role="radio"]')];
    expect(radios().map((r) => r.textContent)).toEqual([t("ui-look.nav_rail_side_right"), t("ui-look.nav_rail_side_left")]);
    expect(radios().map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false"]);
    expect(navRailSide()).toBe("right");
    expect(localStorage.getItem(NAV_RAIL_SIDE_KEY)).toBeNull();

    await act(async () => radios()[1].click());
    expect(radios().map((r) => r.getAttribute("aria-checked"))).toEqual(["false", "true"]);
    expect(navRailSide()).toBe("left");
    expect(localStorage.getItem(NAV_RAIL_SIDE_KEY)).toBe("left");

    await act(async () => radios()[0].click());
    expect(radios().map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false"]);
    expect(navRailSide()).toBe("right");
    expect(localStorage.getItem(NAV_RAIL_SIDE_KEY)).toBeNull();

    // Cross-tab storage sync
    localStorage.setItem(NAV_RAIL_SIDE_KEY, "left");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: NAV_RAIL_SIDE_KEY }));
    });
    expect(radios().map((r) => r.getAttribute("aria-checked"))).toEqual(["false", "true"]);

    localStorage.clear();
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: null }));
    });
    expect(radios().map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false"]);
  });
});

describe("Show token speed (TPS) in Assistant chats setting (#26174)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setAssistantTokenSpeedShown(false);
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root.render(<AssistantTokenSpeedRow />));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    setAssistantTokenSpeedShown(false);
  });

  it("defaults to off, persists an opt-in, and syncs across tabs", async () => {
    const sw = host.querySelector<HTMLButtonElement>('[data-settings-row="assistant-token-speed"] [role="switch"]')!;
    expect(sw).not.toBeNull();
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(ASSISTANT_TOKEN_SPEED_KEY)).toBeNull();

    await act(async () => sw.click());
    expect(sw.getAttribute("aria-checked")).toBe("true");
    expect(localStorage.getItem(ASSISTANT_TOKEN_SPEED_KEY)).toBe("1");

    await act(async () => sw.click());
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(ASSISTANT_TOKEN_SPEED_KEY)).toBeNull();

    localStorage.setItem(ASSISTANT_TOKEN_SPEED_KEY, "1");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: ASSISTANT_TOKEN_SPEED_KEY, newValue: "1" }));
    });
    expect(sw.getAttribute("aria-checked")).toBe("true");

    const { resolveSettingsV2Route } = await import("../../lib/settings/compat-routes");
    const { detectModifiedCategories, searchV2Settings } = await import("../settings-v2/registry");
    expect(resolveSettingsV2Route(new URL("/settings#assistant-token-speed", "https://example.invalid"))).toEqual({
      category: "appearance",
      anchor: "assistant-token-speed",
    });
    expect(searchV2Settings("tok/s").items).toContainEqual(
      expect.objectContaining({ category: "appearance", anchor: "assistant-token-speed" }),
    );
    expect(detectModifiedCategories().has("appearance")).toBe(true);
  });
});
