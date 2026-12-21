import type { ReactElement } from "react";
// The modules with a page of their own (the live screen, /screen/<machine>): never the whole list (it says why).
import { standalonePage } from "./modules/standalone";
import { takeImportLinkOnStart } from "./lib/import-link";
import { initI18n, startI18n } from "./i18n";
import "./styles.css";
import { applyLook } from "./ui/look";
import { logCaughtError } from "./lib/caught-error";
import { bufferEarlyErrors, discardEarlyErrors } from "./lib/error-hook";
import { recoverStartup } from "./lib/startup-recovery";
import { deferMainRestCatalog } from "./lib/first-screen-gate";
import { startEarlyReads } from "./lib/early-reads";

// A provider import link (#5420) may hold a key: out of the address bar before the page waits for anything, the
// language's strings or App (lib/import-link.ts). Any other fragment stays, so a sign-in link's `#token=` still signs in.
takeImportLinkOnStart();

// Theme color and text size (docs/web/web.md "Theme color and text size") before anything draws.
applyLook();

const mount = document.getElementById("root")!;
try {
  startEarlyReads();
  // The language's catalog loads before the rest of the app: their modules call t() as they load (docs/web/web.md "Internationalization").
  // The build waits only for startup strings. Its lazy imports wait for their catalog tier.
  // React and the PWA helper say no t(), so they load alongside it rather than after it.
  // An overlay's history entry a reload left behind goes before the app reads the address (lib/back-close.ts, #5134),
  // but lib/back-close.ts is bundled into app-first alongside modules that call t() at module scope (e.g.
  // lib/state-labels.ts and lib/agent-filter.ts), so importing it must wait until startI18n()/initI18n() resolves.
  const [, { StrictMode, createElement }, { createRoot }, { startPWA }] = await Promise.all([
    import.meta.env.DEV ? initI18n() : startI18n(undefined, deferMainRestCatalog),
    import("react"),
    import("react-dom/client"),
    import("./lib/pwa"),
  ]);

  startPWA();

  await import("./lib/back-close").then((m) => m.settleOverlayEntry()).catch(() => {});

  // A module's page of its own (the live screen): no sign-in flow, no sidebar, and its code loads only there. While its
  // module is off the address is an unknown one, and its fragment (a token the app meant for that page) goes before App
  // could take it for a sign-in (modules/standalone.ts).
  // Inline runtime check keeps `main.tsx` (top-level await) from forcing a separate tiny shared chunk on the first screen.
  const spatialRuntime =
    /\b(?:WebSpatial|WSAppShell|PicoOS|PicoWebApp|PicoBrowser|SpaceWebApp)\b/i.test(navigator.userAgent) ||
    Boolean(window.__WebSpatial__ || window.__XR_ENV__) ||
    document.documentElement.classList.contains("is-spatial") ||
    new URLSearchParams(window.location.search).get("spatial") === "1";
  const spatialBridge = spatialRuntime
    ? (document.documentElement.dataset.spatial = "true",
      document.documentElement.classList.add("is-spatial"),
      import("./views/SpatialBridge").then(async (m) => {
        await m.preloadWebSpatialSdk();
        return m.SpatialBridge;
      }))
    : null;
  const wrapRoot = async (node: ReactElement) => {
    const Bridge = spatialBridge ? await spatialBridge : null;
    return createElement(StrictMode, null, Bridge ? createElement(Bridge, null, node) : node);
  };
  const page = await standalonePage(window.location.href);
  // a crash a boundary catches is logged with its component stack (lib/caught-error.ts)
  const root = createRoot(mount, { onCaughtError: logCaughtError });
  if (page) {
    root.render(await wrapRoot(page));
  } else if (window.location.pathname === "/login/device") {
    const { NativePasswordLogin } = await import("./views/PasswordLogin");
    root.render(await wrapRoot(createElement(NativePasswordLogin)));
  } else {
    // Match devModeSince() without pulling the Developing Persona probe onto the first screen.
    let developing = false;
    try {
      developing = Boolean(localStorage.getItem("persona.devMode"));
    } catch {
      // Storage may be blocked.
    }
    const shell = Promise.all([
      import("./ui/extension-theme-provider"),
      import("./App"),
    ]);
    const diagnostics = import("./lib/error-reports-start").then((m) => m.startDiagnostics()).catch(() => {});
    const [{ ExtensionThemeProvider }, { App }] = await shell;
    if (developing) await diagnostics; // Wrap WebSocket before App opens the first connection.
    const tree = await wrapRoot(createElement(ExtensionThemeProvider, null, createElement(App)));
    bufferEarlyErrors();
    void diagnostics.then(discardEarlyErrors); // A failed import has no reporter to take the buffer.
    root.render(tree);
    void import("./app-after-render").catch(() => {});
  }
} catch (error) {
  recoverStartup(mount, error);
}
