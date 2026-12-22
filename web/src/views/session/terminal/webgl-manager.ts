import type { WebglAddon } from "@xterm/addon-webgl";
import type { Terminal } from "@xterm/xterm";

export const WEBGL_BUDGET = 8;
const RETRY_DELAYS = [100, 200] as const;
const VISIBILITY_SETTLE_MS = 120;
// Repeated losses just after reattachment belong to the same recovery. A context that stays up gets a fresh budget.
const STABLE_MS = 1000;

/** How a terminal draws: WebGL, or the standard renderer it falls back to when WebGL cannot start or recover. */
export type TerminalRenderer = "standard" | "webgl";

export interface TerminalRendererState {
  renderer: TerminalRenderer;
  /** WebGL could not start or recover in this terminal. Temporary hibernation is not a failure. */
  rendererFellBack: boolean;
}

interface Surface {
  addon: WebglAddon;
  canvas: HTMLCanvasElement;
  context: WebGL2RenderingContext;
  extension: WEBGL_lose_context | null;
  loss: { dispose(): void };
  size: MutationObserver;
}

// Insertion order is least to most recently presented or interacted with. Dormant terminals do not occupy a slot.
const active = new Set<TerminalWebgl>();
let addonModule: Promise<typeof import("@xterm/addon-webgl")> | undefined;

/** Xterm owns the buffer, input, selection and search. This only swaps what paints the existing terminal. */
export class TerminalWebgl {
  private host: HTMLElement;
  private presented: boolean;
  private intersecting = false;
  private visible = false;
  private disposed = false;
  private failed = false;
  private loading = false;
  private surface: Surface | null = null;
  private retries: number | null = null;
  private retryTimer = 0;
  private stableTimer = 0;
  private intersection?: IntersectionObserver;
  private visibility: MutationObserver;
  private visibilityTimer = 0;

  constructor(
    private term: Terminal,
    host: HTMLElement,
    private onChange: (state: TerminalRendererState) => void,
    presented = true,
  ) {
    this.host = host;
    this.presented = presented;
    this.visibility = new MutationObserver(this.visibilityChanged);
    host.ownerDocument.addEventListener("visibilitychange", this.visibilityChanged);
    this.observeHost(host);
  }

  /** Full View calls this after moving xterm and fitting it in its new box. */
  observeHost(host: HTMLElement) {
    this.stopObservingHost();
    this.host = host;
    const observe = typeof IntersectionObserver !== "undefined";
    this.intersecting = !observe;
    if (observe) {
      // A box can move from touching the viewport to having area without crossing the default threshold of zero.
      this.intersection = new IntersectionObserver((entries, observer) => {
        const entry = entries.at(-1);
        if (this.intersection !== observer || !entry) return;
        this.intersecting = entry.intersectionRect.width > 0 && entry.intersectionRect.height > 0;
        this.visibilityChanged();
      }, { threshold: [0, Number.EPSILON] });
      this.intersection.observe(host);
    }
    // Kept shell tabs switch inert/visibility without changing their size or intersection.
    for (let node: HTMLElement | null = host; node; node = node.parentElement) {
      this.visibility.observe(node, { attributes: true, attributeFilter: ["inert", "hidden", "class", "style"] });
    }
    host.addEventListener("focusin", this.interact);
    host.addEventListener("pointerdown", this.interact, true);
    this.visibilityChanged();
  }

  setPresented(presented: boolean) {
    this.presented = presented;
    this.visibilityChanged();
    if (presented) this.interact();
  }

  dispose() {
    this.disposed = true;
    this.stopObservingHost();
    this.host.ownerDocument.removeEventListener("visibilitychange", this.visibilityChanged);
    clearTimeout(this.retryTimer);
    this.detach();
  }

  private stopObservingHost() {
    this.intersection?.disconnect();
    this.intersection = undefined;
    this.visibility.disconnect();
    clearTimeout(this.visibilityTimer);
    this.host.removeEventListener("focusin", this.interact);
    this.host.removeEventListener("pointerdown", this.interact, true);
  }

  private inFront() {
    return this.presented && this.intersecting && this.host.isConnected
      && !this.host.ownerDocument.hidden && !this.host.closest("[inert], [hidden]");
  }

  private isVisible() {
    if (!this.inFront()) return false;
    const { visibility } = getComputedStyle(this.host);
    return visibility !== "hidden" && visibility !== "collapse";
  }

  private checkVisibility = () => {
    const visible = this.isVisible();
    if (visible === this.visible || this.disposed) return;
    this.visible = visible;
    if (visible) this.interact();
    else {
      clearTimeout(this.retryTimer);
      this.retryTimer = 0;
      this.detach();
    }
  };

  private visibilityChanged = () => {
    clearTimeout(this.visibilityTimer);
    this.checkVisibility();
    if (this.visible || this.disposed || this.failed || !this.inFront()) return;
    // A retained tab's inherited visibility can lag behind the removal of inert, even when its box never
    // moves. Check once after styles settle. The DOM renderer keeps drawing during that interval.
    this.visibilityTimer = window.setTimeout(this.checkVisibility, VISIBILITY_SETTLE_MS);
  };

  private interact = () => {
    if (this.disposed || this.failed || !this.isVisible()) return;
    if (this.surface) {
      active.delete(this);
      active.add(this);
    } else if (this.retries !== null) {
      this.scheduleRetry();
    } else {
      void this.attach();
    }
  };

  private async attach() {
    if (this.loading || this.disposed || !this.isVisible()) return;
    this.loading = true;
    const retry = this.retries;
    try {
      addonModule ??= import("@xterm/addon-webgl").catch((error: unknown) => {
        addonModule = undefined;
        throw error;
      });
      const { WebglAddon } = await addonModule;
      if (this.disposed || !this.isVisible()) return;
      if (active.size >= WEBGL_BUDGET) active.values().next().value?.detach();
      this.activate(WebglAddon);
    } catch {
      if (this.disposed || !this.isVisible()) return;
      if (retry === null) this.fallback();
      else {
        this.retries = retry + 1;
        this.scheduleRetry();
      }
      return;
    } finally {
      this.loading = false;
    }
    active.add(this);
    if (retry !== null) {
      this.retries = retry + 1;
      this.stableTimer = window.setTimeout(() => {
        this.stableTimer = 0;
        this.retries = null;
      }, STABLE_MS);
    }
    this.onChange({ renderer: "webgl", rendererFellBack: false });
    this.repaint();
  }

  private activate(Addon: typeof WebglAddon) {
    const screen = this.term.element?.querySelector(".xterm-screen");
    if (!screen) throw new Error("Terminal has no screen");
    const previous = new Set(screen.querySelectorAll<HTMLCanvasElement>(":scope > canvas"));
    const addon = new Addon();
    let canvas: HTMLCanvasElement | undefined;
    let context: WebGL2RenderingContext | null = null;
    let extension: WEBGL_lose_context | null = null;
    try {
      try {
        this.term.loadAddon(addon);
      } finally {
        // Addon-webgl 0.19 appends its WebGL2 canvas without a CSS class. The 2D link and image layers have
        // their own classes, and a renderer swap can reinsert the image layer after the WebGL canvas.
        for (const candidate of screen.querySelectorAll<HTMLCanvasElement>(":scope > canvas:not([class])")) {
          if (previous.has(candidate)) continue;
          context = candidate.getContext("webgl2");
          if (!context) continue;
          canvas = candidate;
          extension = context.getExtension("WEBGL_lose_context");
          break;
        }
      }
      if (!canvas || !context || context.isContextLost()) throw new Error("WebGL2 context unavailable");
      const loss = addon.onContextLoss(this.contextLost);
      canvas.addEventListener("webglcontextlost", this.contextLost, true);
      const size = new MutationObserver(this.checkCanvasSize);
      size.observe(canvas, { attributes: true, attributeFilter: ["width", "height"] });
      this.surface = { addon, canvas, context, extension, loss, size };
    } catch (error) {
      try {
        addon.dispose();
      } finally {
        // If its constructor failed partway through, the renderer may have appended layers before registering cleanup.
        if (context && !context.isContextLost()) extension?.loseContext();
        canvas?.remove();
        for (const linkLayer of screen.querySelectorAll<HTMLCanvasElement>(":scope > canvas.xterm-link-layer")) {
          if (!previous.has(linkLayer)) linkLayer.remove();
        }
      }
      throw error;
    }
  }

  private checkCanvasSize = () => {
    if (!this.surface) return;
    const { canvas, context } = this.surface;
    const dpr = canvas.ownerDocument.defaultView?.devicePixelRatio ?? 1;
    const width = parseFloat(canvas.style.width) * dpr;
    const height = parseFloat(canvas.style.height) * dpr;
    if (!width || !height || context.isContextLost()) return;
    if (Math.abs(canvas.width - width) <= 1 && Math.abs(canvas.height - height) <= 1) return;
    // Chromium can report CSS pixels in the device box at an emulated DPR. Xterm 0.19 resizes the canvas to
    // that box without updating its GL viewport. Restore the grid's backing size, allowing ordinary rounding.
    const viewport = context.getParameter(context.VIEWPORT) as Int32Array | null;
    if (!viewport || viewport.length < 4) return;
    const [, , viewportWidth, viewportHeight] = viewport;
    if (Math.abs(viewportWidth - width) > 1 || Math.abs(viewportHeight - height) > 1) return;
    canvas.width = viewportWidth;
    canvas.height = viewportHeight;
    this.repaint();
  };

  private contextLost = () => {
    if (!this.surface) return;
    // The addon's own notification waits for browser restoration. The native event lets DOM take over at once.
    clearTimeout(this.stableTimer);
    this.stableTimer = 0;
    this.retries ??= 0;
    this.detach();
    this.scheduleRetry();
  };

  private scheduleRetry() {
    if (this.retries === null || this.retryTimer || !this.isVisible()) return;
    const delay = RETRY_DELAYS[this.retries];
    if (delay === undefined) {
      this.fallback();
      return;
    }
    this.retryTimer = window.setTimeout(() => {
      this.retryTimer = 0;
      void this.attach();
    }, delay);
  }

  private fallback() {
    this.failed = true;
    this.onChange({ renderer: "standard", rendererFellBack: true });
  }

  private detach() {
    const surface = this.surface;
    if (!surface) return;
    this.surface = null;
    active.delete(this);
    if (this.stableTimer) {
      // An intentional detach ends a successful reattachment even during the stability window.
      clearTimeout(this.stableTimer);
      this.stableTimer = 0;
      this.retries = null;
    }
    surface.canvas.removeEventListener("webglcontextlost", this.contextLost, true);
    surface.loss.dispose();
    surface.size.disconnect();
    try {
      surface.addon.dispose();
    } finally {
      // Removing the canvas and GL resources leaves the browser context alive. Explicitly return its slot.
      if (!surface.context.isContextLost()) surface.extension?.loseContext();
    }
    if (!this.disposed) {
      this.onChange({ renderer: "standard", rendererFellBack: false });
      if (this.visible) this.repaint();
    }
  }

  private repaint() {
    this.term.refresh(0, this.term.rows - 1);
  }
}
