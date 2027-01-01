import { StrictMode, createElement, useLayoutEffect, useState, type ReactElement } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
// The modules with a page of their own (the live screen, /screen/<machine>): never the whole list (it says why).
import { standalonePage } from "./modules/standalone";
import { takeImportLinkOnStart } from "./lib/import-link";
import { initI18n, startI18n } from "./i18n";
import "./styles.css";
import { applyLook } from "./ui/look";
import { logCaughtError } from "./lib/caught-error";
import { bufferEarlyErrors, discardEarlyErrors } from "./lib/error-hook";
import { startPWA } from "./lib/pwa";
import { recoverStartup } from "./lib/startup-recovery";
import { reloadIfStaleBuild } from "./lib/chunk-recovery";
import { deferMainRestCatalog } from "./lib/first-screen-gate";
import { startEarlyReads } from "./lib/early-reads";
import { settleSidebarConversationTreeMigration } from "./lib/sidebar-conversation-tree";

const boot = window as Window & {
  __personaBootProgress?: (stage: string) => void;
  __personaBootOk?: () => void;
  __personaAppMounted?: boolean;
};

type ShowPage = (page: ReactElement) => void;

function BootShell({ ready }: { ready: (show: ShowPage) => void }) {
  const [page, show] = useState<ReactElement>();
  useLayoutEffect(() => {
    if (page) {
      boot.__personaBootOk?.();
    } else {
      boot.__personaBootProgress?.("react-shell");
      performance.mark?.("react-shell");
      ready(show);
    }
  }, [page, ready]);
  return page ?? <div className="boot-shell" role="status">Persona<i /><i /></div>;
}

boot.__personaBootProgress?.("entry");

// A provider import link (#5420) may hold a key: out of the address bar before the page waits for anything, the
// language's strings or App (lib/import-link.ts). Any other fragment stays, so a sign-in link's `#token=` still signs in.
takeImportLinkOnStart();

// Pin the browser's sidebar conversation tree generation before sign-in or settings writes mutate localStorage.
settleSidebarConversationTreeMigration();

// Theme color and text size (docs/web/web.md "Theme color and text size") before anything draws.
applyLook();

const mount = document.getElementById("root")!;
let root: Root | undefined;
try {
  // The shell uses only inline styles and the product name. Even a missing catalog leaves it visible.
  const shellCommit = new Promise<ShowPage>((ready) => {
    (root = createRoot(mount, { onCaughtError: logCaughtError })).render(<BootShell ready={ready} />);
  });
  startEarlyReads();
  // app-first includes modules that call t() at evaluation time, including via back-close.
  // Preload the bytes in HTML but evaluate only after the startup catalog is ready.
  const [, showPage] = await Promise.all([
    import.meta.env.DEV ? initI18n() : startI18n(undefined, deferMainRestCatalog),
    shellCommit,
  ]);
  boot.__personaBootProgress?.("routes");
  startPWA();

  // Handle Vite chunk preload errors after startup finishes: reload only once the server confirms the build is gone.
  window.addEventListener("vite:preloadError", (event) => {
    if (!boot.__personaAppMounted) return;
    reloadIfStaleBuild((event as Event & { payload?: unknown }).payload ?? event);
  });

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
    return <StrictMode>{Bridge ? createElement(Bridge, null, node) : node}</StrictMode>;
  };
  const page = await standalonePage(window.location.href);
  boot.__personaBootProgress?.("workspace");
  if (page) {
    showPage(await wrapRoot(page));
  } else if (window.location.pathname === "/login/device") {
    const { NativePasswordLogin } = await import("./views/PasswordLogin");
    showPage(await wrapRoot(createElement(NativePasswordLogin)));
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
    showPage(tree);
    void import("./app-after-render").catch(() => {});
  }
} catch (error) {
  // unmount synchronously cancels a pending shell commit before recovery takes over the DOM.
  flushSync(() => root?.unmount());
  recoverStartup(mount, error);
}
