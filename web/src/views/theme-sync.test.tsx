// @vitest-environment jsdom
// Two tabs of the same browser: the theme picked in one shows in the other. The other tab stayed light until it was
// reloaded, and its Settings said 深色 over a light page (they read the stored choice). The language: lib/language-sync.test.ts.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import html from "../../index.html?raw";
import { setTone, TONES, useTone, type Scheme } from "../ui/tone";
import { pageToken } from "../ui/page-token";

const { mediaListeners } = vi.hoisted(() => {
  const mediaListeners = new Set<() => void>();
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener(_type: string, cb: () => void) { mediaListeners.add(cb); },
    removeEventListener(_type: string, cb: () => void) { mediaListeners.delete(cb); },
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
  return { mediaListeners };
});
import { setTheme, useTheme } from "./theme";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const darkMeta = () => document.querySelector<HTMLMetaElement>('meta[data-scheme="dark"]')!;
const lightMeta = () => document.querySelector<HTMLMetaElement>('meta[data-scheme="light"]')!;
const canvas = (scheme: Scheme, tone: (typeof TONES)[number]) => pageToken("canvas", scheme, tone);

beforeEach(() => {
  localStorage.clear();
  document.documentElement.classList.remove("dark");
  delete document.documentElement.dataset.darkTheme;
  delete document.documentElement.dataset.lightTheme;
  document.head.insertAdjacentHTML("beforeend", '<meta name="theme-color" content="#f1f1f4" data-scheme="light"><meta name="theme-color" content="#0b0b0c" data-scheme="dark">');
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  darkMeta().remove();
  lightMeta().remove();
  localStorage.clear();
});

/** What another tab's choice looks like here: the stored value changed, then the storage event. */
const elsewhere = (key: string | null, value?: string) =>
  act(() => {
    if (key && value !== undefined) localStorage.setItem(key, value);
    window.dispatchEvent(new StorageEvent("storage", { key }));
  });

function Picked() {
  return <span data-theme={useTheme()} data-light-theme={useTone("light")} data-dark-theme={useTone("dark")} />;
}

describe("a theme picked in another tab", () => {
  it("shows here at once, and Settings here say what the page shows", () => {
    act(() => root.render(<Picked />));
    expect(host.querySelector("span")!.dataset.theme).toBe("system");
    elsewhere("persona.theme", "dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(host.querySelector("span")!.dataset.theme).toBe("dark");
    elsewhere("persona.theme", "light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(host.querySelector("span")!.dataset.theme).toBe("light");
  });

  it("ignores other keys, and follows a cleared storage back to the system's (light here)", () => {
    act(() => root.render(<Picked />));
    elsewhere("persona.theme", "dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    // another key changing elsewhere leaves the page as it is, though the stored theme says light now
    localStorage.setItem("persona.theme", "light");
    elsewhere("persona.sidebarWidth", "300");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    // another tab cleared the storage: the event has no key
    localStorage.clear();
    elsewhere(null);
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(host.querySelector("span")!.dataset.theme).toBe("system");
  });

  it("syncs theme changes and cross-tab storage updates to desktop setThemeSource without echoing media events", () => {
    const setThemeSource = vi.fn();
    Object.assign(window, { personaDesktop: { setThemeSource } });
    act(() => root.render(<Picked />));

    act(() => setTheme("dark"));
    expect(setThemeSource).toHaveBeenLastCalledWith("dark");

    act(() => setTheme("light"));
    expect(setThemeSource).toHaveBeenLastCalledWith("light");

    act(() => setTheme("system"));
    expect(setThemeSource).toHaveBeenLastCalledWith("system");
    expect(localStorage.getItem("jarvis.theme")).toBe("system");

    elsewhere("persona.theme", "dark");
    expect(setThemeSource).toHaveBeenLastCalledWith("dark");

    const callsBeforeMedia = setThemeSource.mock.calls.length;
    mediaListeners.forEach((cb) => cb());
    expect(setThemeSource).toHaveBeenCalledTimes(callsBeforeMedia);

    delete (window as { personaDesktop?: unknown }).personaDesktop;
    expect(() => act(() => setTheme("dark"))).not.toThrow();
  });
});

describe("tone preference", () => {
  it("persists independently of the scheme and desktop theme source", () => {
    const setThemeSource = vi.fn();
    vi.stubGlobal("personaDesktop", { setThemeSource });
    try {
      act(() => root.render(<Picked />));
      act(() => setTheme("light"));
      setThemeSource.mockClear();
      act(() => setTone("dark", "warm"));
      expect(localStorage.getItem("persona.darkTheme")).toBe("warm");
      expect(localStorage.getItem("persona.theme")).toBe("light");
      expect(document.documentElement.classList.contains("dark")).toBe(false);
      expect(setThemeSource).not.toHaveBeenCalled();
      act(() => setTheme("dark"));
      expect(document.documentElement.dataset.darkTheme).toBe("warm");
      expect(darkMeta().content).toBe(canvas("dark", "warm"));
      expect(darkMeta().media).toBe("all");
      expect(setThemeSource).toHaveBeenCalledExactlyOnceWith("dark");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("follows another tab and falls back when its stored choice is invalid or removed", () => {
    act(() => root.render(<Picked />));
    const picked = host.querySelector("span")!;
    expect(picked.dataset.darkTheme).toBe("default");
    elsewhere("persona.darkTheme", "graphite");
    expect(picked.dataset.darkTheme).toBe("graphite");
    expect(document.documentElement.dataset.darkTheme).toBe("graphite");
    expect(darkMeta().content).toBe(canvas("dark", "graphite"));
    elsewhere("persona.darkTheme", "unknown");
    expect(picked.dataset.darkTheme).toBe("default");
    expect(document.documentElement.dataset.darkTheme).toBeUndefined();
    expect(darkMeta().content).toBe(canvas("dark", "default"));
    elsewhere("persona.darkTheme", "dimmed");
    localStorage.clear();
    elsewhere(null);
    expect(picked.dataset.darkTheme).toBe("default");
    expect(document.documentElement.dataset.darkTheme).toBeUndefined();
  });

  it("keeps the light and the dark tone apart, both applied whatever the scheme", () => {
    act(() => root.render(<Picked />));
    const picked = host.querySelector("span")!;
    act(() => setTone("light", "warm"));
    act(() => setTone("dark", "midnight"));
    expect(localStorage.getItem("persona.lightTheme")).toBe("warm");
    expect(localStorage.getItem("persona.darkTheme")).toBe("midnight");
    expect([picked.dataset.lightTheme, picked.dataset.darkTheme]).toEqual(["warm", "midnight"]);
    expect([document.documentElement.dataset.lightTheme, document.documentElement.dataset.darkTheme]).toEqual(["warm", "midnight"]);
    expect([lightMeta().content, darkMeta().content]).toEqual([canvas("light", "warm"), canvas("dark", "midnight")]);
    act(() => setTone("light", "default"));
    expect(localStorage.getItem("persona.lightTheme")).toBeNull();
    expect(document.documentElement.dataset.lightTheme).toBeUndefined();
    expect(document.documentElement.dataset.darkTheme).toBe("midnight");
    elsewhere("persona.lightTheme", "dimmed");
    expect(picked.dataset.lightTheme).toBe("dimmed");
    expect(lightMeta().content).toBe(canvas("light", "dimmed"));
  });

  it.each(["light", "dark"] as const)("gives the browser chrome the canvas color of every %s tone", (scheme) => {
    const meta = scheme === "light" ? lightMeta() : darkMeta();
    // the default comes last too: it has to undo the tone before it
    for (const tone of [...TONES, "default"] as const) {
      setTone(scheme, tone);
      expect(meta.content, tone).toBe(canvas(scheme, tone));
      expect(meta.content, tone).toMatch(/^#[0-9a-f]+$/i);
    }
  });

  it("still shows a tone the browser's storage refuses to keep", () => {
    act(() => root.render(<Picked />));
    const picked = host.querySelector("span")!;
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("full", "QuotaExceededError"); });
    try {
      expect(() => act(() => setTone("light", "graphite"))).not.toThrow();
      expect(picked.dataset.lightTheme).toBe("graphite");
      expect(document.documentElement.dataset.lightTheme).toBe("graphite");
    } finally {
      setItem.mockRestore();
    }
    // another tab's choice takes over again
    elsewhere("persona.lightTheme", "midnight");
    expect(picked.dataset.lightTheme).toBe("midnight");
  });
});

describe("tones before first paint", () => {
  const bootstrap = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].find(([, script]) => script.includes('"persona.theme"'))![1];
  const run = (doc: Document, dark: boolean) => new Function("document", "localStorage", "matchMedia", bootstrap)(doc, localStorage, () => ({ matches: dark }));

  for (const scheme of ["light", "dark"] as const) {
    const key = scheme === "light" ? "persona.lightTheme" : "persona.darkTheme";
    const attr = scheme === "light" ? "lightTheme" : "darkTheme";
    it.each(TONES)(`applies the ${scheme} tone %s and its browser chrome color before the app renders`, (tone) => {
      const doc = new DOMParser().parseFromString(html, "text/html");
      localStorage.setItem(key, tone);
      run(doc, scheme === "dark");
      expect(doc.documentElement.classList.contains("dark")).toBe(scheme === "dark");
      expect(doc.documentElement.dataset[attr]).toBe(tone === "default" ? undefined : tone);
      const meta = doc.querySelector<HTMLMetaElement>(`meta[data-scheme="${scheme}"]`)!;
      expect(meta.content).toBe(canvas(scheme, tone));
      expect(meta.getAttribute("media")).toBe(`(prefers-color-scheme: ${scheme})`);
      if (tone !== "default") expect(doc.documentElement.style.getPropertyValue(`--startup-${scheme}-canvas`)).toBe(meta.content);
    });
  }

  it("applies both tones whichever scheme the page starts in", () => {
    const doc = new DOMParser().parseFromString(html, "text/html");
    localStorage.setItem("persona.lightTheme", "warm");
    localStorage.setItem("persona.darkTheme", "graphite");
    run(doc, false);
    expect([doc.documentElement.dataset.lightTheme, doc.documentElement.dataset.darkTheme]).toEqual(["warm", "graphite"]);
  });

  it("ignores invalid stored tones, including keys inherited by the palette map", () => {
    const doc = new DOMParser().parseFromString(html, "text/html");
    localStorage.setItem("persona.theme", "dark");
    localStorage.setItem("persona.darkTheme", "constructor");
    localStorage.setItem("persona.lightTheme", "toString");
    new Function("document", "localStorage", bootstrap)(doc, localStorage);
    expect(doc.documentElement.classList.contains("dark")).toBe(true);
    expect(doc.documentElement.dataset.darkTheme).toBeUndefined();
    expect(doc.documentElement.dataset.lightTheme).toBeUndefined();
    expect(doc.querySelector<HTMLMetaElement>('meta[data-scheme="dark"]')!.content).toBe(canvas("dark", "default"));
    expect(doc.querySelector<HTMLMetaElement>('meta[data-scheme="light"]')!.content).toBe(canvas("light", "default"));
  });
});
