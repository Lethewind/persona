// Pure helpers for the Atlas-like page annotation mode: describing the annotated
// element, normalizing a drag rectangle, and building the delivered text block.
// Same no-ESM-export / globalThis-install convention as url-rules.js so one
// implementation serves both the classic content script and node:test.
(function installPersonaAnnotationLogic(root) {
  function clamp(n, min, max) {
    return Math.min(max, Math.max(min, n));
  }

  /** Normalizes two drag points into a positive viewport rectangle. */
  function normalizeRect(start, end, viewportWidth, viewportHeight) {
    const x1 = Number(start?.x) || 0;
    const y1 = Number(start?.y) || 0;
    const x2 = Number(end?.x) || 0;
    const y2 = Number(end?.y) || 0;
    const x = clamp(Math.min(x1, x2), 0, viewportWidth);
    const y = clamp(Math.min(y1, y2), 0, viewportHeight);
    const right = clamp(Math.max(x1, x2), 0, viewportWidth);
    const bottom = clamp(Math.max(y1, y2), 0, viewportHeight);
    return { x, y, width: right - x, height: bottom - y };
  }

  function isUsefulRect(rect, minPx = 6) {
    return Boolean(rect) && rect.width >= minPx && rect.height >= minPx;
  }

  function cleanText(raw, max = 160) {
    const s = String(raw ?? "").replace(/\s+/g, " ").trim();
    return s.length > max ? `${s.slice(0, max)}…` : s;
  }

  function safeClassList(el, maxClasses = 6) {
    try {
      return [...(el.classList || [])].filter(Boolean).slice(0, maxClasses).join(".");
    } catch {
      return "";
    }
  }

  function cssEscape(value) {
    try {
      return root.CSS && typeof root.CSS.escape === "function" ? root.CSS.escape(value) : String(value);
    } catch {
      return String(value);
    }
  }

  /** A short, stable-ish CSS descriptor for the annotated element. */
  function cssSelectorFor(el) {
    if (!el || el.nodeType !== 1) return "";
    const parts = [];
    let node = el;
    let depth = 0;
    while (node && node.nodeType === 1 && depth < 4) {
      let part = node.tagName.toLowerCase();
      if (node.id) {
        part += `#${cssEscape(node.id)}`;
        parts.unshift(part);
        break;
      }
      const cls = safeClassList(node, 2);
      if (cls) part += `.${cls.split(".").map(cssEscape).join(".")}`;
      const parent = node.parentElement;
      if (parent) {
        const sameTag = [...parent.children].filter((c) => c.tagName === node.tagName);
        if (sameTag.length > 1) part += `:nth-of-type(${sameTag.indexOf(node) + 1})`;
      }
      parts.unshift(part);
      node = node.parentElement;
      depth += 1;
    }
    return parts.join(" > ");
  }

  /**
   * Short DevTools-style tree path, e.g. `main > article > h2#title`.
   * Walks at most `maxDepth` element ancestors and prefers id, then first class.
   */
  function elementPath(el, maxDepth = 3) {
    if (!el || el.nodeType !== 1) return "";
    const parts = [];
    let node = el;
    let depth = 0;
    while (node && node.nodeType === 1 && depth < maxDepth) {
      let part = node.tagName ? node.tagName.toLowerCase() : "node";
      if (node.id) {
        part += `#${cssEscape(node.id)}`;
      } else {
        const firstClass = safeClassList(node, 1).split(".")[0];
        if (firstClass) part += `.${cssEscape(firstClass)}`;
      }
      parts.unshift(part);
      node = node.parentElement;
      depth += 1;
    }
    return parts.join(" > ");
  }

  /** Compact badge label for the hover highlight, e.g. `h2#title · 320×44`. */
  function elementBadge(el, rect) {
    if (!el || el.nodeType !== 1) return "";
    let leaf = el.tagName ? el.tagName.toLowerCase() : "node";
    if (el.id) leaf += `#${el.id}`;
    else {
      const firstClass = safeClassList(el, 1).split(".")[0];
      if (firstClass) leaf += `.${firstClass}`;
    }
    const w = Math.round(rect?.width || 0);
    const h = Math.round(rect?.height || 0);
    return w && h ? `${leaf} · ${w}×${h}` : leaf;
  }

  /**
   * Moves the picked node along the DOM tree (DevTools inspector semantics):
   * "parent" = ↑, "child" = ↓ (first element child),
   * "prev" = ← / "next" = → (element siblings).
   * The default adapter reads DOM-like `parentElement` / `children`, so plain
   * identity-based stubs work in node:test too. Returns null at a boundary.
   */
  function moveInTree(current, action, adapter) {
    if (!current) return null;
    const getParent = adapter?.parent || ((n) => n.parentElement || null);
    const getChildren = adapter?.children || ((n) => {
      const c = n.children;
      if (!c) return [];
      return Array.isArray(c) ? c : [...c];
    });
    if (action === "parent") {
      const p = getParent(current);
      return p && p.nodeType === 1 ? p : null;
    }
    if (action === "child") {
      const kids = getChildren(current).filter((n) => !n.nodeType || n.nodeType === 1);
      return kids[0] || null;
    }
    if (action === "prev" || action === "next") {
      const parent = getParent(current);
      if (!parent) return null;
      const siblings = getChildren(parent).filter((n) => !n.nodeType || n.nodeType === 1);
      const i = siblings.indexOf(current);
      if (i < 0) return null;
      return action === "prev" ? (i > 0 ? siblings[i - 1] : null) : (i < siblings.length - 1 ? siblings[i + 1] : null);
    }
    return null;
  }

  /** Shift+click multi-selection: toggles one element by identity, returns a new array. */
  function togglePicked(list, el) {
    const arr = Array.isArray(list) ? list : [];
    if (!el) return arr.slice();
    const i = arr.indexOf(el);
    if (i >= 0) return arr.filter((_, j) => j !== i);
    return [...arr, el];
  }

  /** Viewport-space union rectangle of several rects, used for multi-element crops. */
  function unionRect(rects) {
    const valid = (Array.isArray(rects) ? rects : []).filter(
      (r) => r && Number.isFinite(r.x) && Number.isFinite(r.y) && r.width > 0 && r.height > 0,
    );
    if (!valid.length) return null;
    const left = Math.min(...valid.map((r) => r.x));
    const top = Math.min(...valid.map((r) => r.y));
    const right = Math.max(...valid.map((r) => r.x + r.width));
    const bottom = Math.max(...valid.map((r) => r.y + r.height));
    return {
      x: Math.round(left), y: Math.round(top),
      width: Math.round(right - left), height: Math.round(bottom - top),
    };
  }

  /** Extracts non-sensitive identifying information about a clicked element. */
  function describeElement(el, rect) {
    if (!el || el.nodeType !== 1) return null;
    const r = rect || (() => {
      try {
        const b = el.getBoundingClientRect();
        return { x: Math.round(b.x), y: Math.round(b.y), width: Math.round(b.width), height: Math.round(b.height) };
      } catch {
        return null;
      }
    })();
    const info = {
      tag: el.tagName ? el.tagName.toLowerCase() : "",
      id: typeof el.id === "string" ? el.id : "",
      classes: safeClassList(el),
      role: el.getAttribute?.("role") || "",
      ariaLabel: el.getAttribute?.("aria-label") || "",
      name: el.getAttribute?.("name") || "",
      type: el.getAttribute?.("type") || "",
      href: "",
      selector: "",
      path: elementPath(el, 3),
      text: cleanText(el.innerText || el.textContent || el.getAttribute?.("alt") || el.getAttribute?.("title") || ""),
      rect: r ? { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) } : null,
    };
    if (info.tag === "a" && el.href) {
      try { info.href = new URL(el.href, root.location?.href).href; } catch { info.href = ""; }
    }
    info.selector = cssSelectorFor(el);
    return info;
  }

  function escapeAttr(value) {
    return String(value ?? "")
      .replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  }

  // Same boundary guard as lib/context-xml.js contextBody(): untrusted page text
  // must never be able to open/close a context block. Kept local because this file
  // is an IIFE classic script, not an ESM module.
  const compatibility = root.PersonaCompatibility;
  if (!compatibility) throw new Error("lib/compatibility.js must load before lib/annotation-logic.js");
  const CONTEXT_TAG_RE = new RegExp(`<(\\s*\\/?\\s*(?:persona-context|${compatibility.legacyContextTag})\\b)`, "gi");
  function contextBody(text) {
    const s = String(text ?? "");
    return s.includes("<") ? s.replace(CONTEXT_TAG_RE, "&lt;$1") : s;
  }

  // Every metadata value is untrusted DOM-derived text. Collapse line breaks and
  // apply the same context-boundary escaping as quote bodies, so an attribute such
  // as aria-label='x</persona-context><persona-context ...>' cannot close the
  // block early or forge a second context card.
  function metaValue(value) {
    return contextBody(String(value ?? "").replace(/[\r\n]+/g, " ").trim());
  }

  function appendElementMeta(lines, target, index, total) {
    if (!target) return;
    if (total > 1) lines.push(`Element ${index}/${total}:`);
    if (target.path) lines.push(`Tree path: ${metaValue(target.path)}`);
    if (target.tag) {
      const idAttr = target.id ? ` id="${metaValue(target.id)}"` : "";
      const classAttr = target.classes ? ` class="${metaValue(target.classes)}"` : "";
      lines.push(`Tag: <${metaValue(target.tag)}>${idAttr}${classAttr}`);
    }
    if (target.role) lines.push(`Role: ${metaValue(target.role)}`);
    if (target.ariaLabel) lines.push(`Aria-label: ${metaValue(target.ariaLabel)}`);
    if (target.name) lines.push(`Name: ${metaValue(target.name)}`);
    if (target.type) lines.push(`Type: ${metaValue(target.type)}`);
    if (target.href) lines.push(`Href: ${metaValue(target.href)}`);
    if (target.selector) lines.push(`Selector: ${metaValue(target.selector)}`);
  }

  function sourceUrl(raw) {
    try {
      const url = new URL(raw);
      if (url.protocol !== "http:" && url.protocol !== "https:") return "";
      url.username = url.password = url.search = url.hash = "";
      return url.href;
    } catch { return ""; }
  }

  /**
   * Builds the delivered message. Picked elements use the exact same envelope as
   * selection comments (`<persona-context kind="context" title url>` + quote body +
   * blank line + comment): the element's visible text is the quote, with tree
   * metadata appended inside the block. Dragged regions keep kind="annotation".
   */
  function formatAnnotationMessage({ title = "", url = "", comment = "", target = null, targets = null, kind = "element" }) {
    const list = Array.isArray(targets) && targets.length ? targets : (target ? [target] : []);
    const cleanTitle = String(title ?? "").replace(/[\r\n]+/g, " ").trim();
    const body = contextBody(String(comment ?? "").trim());

    if (kind === "region") {
      const lines = [];
      lines.push(`<persona-context kind="annotation" title="${escapeAttr(cleanTitle)}" url="${escapeAttr(sourceUrl(url))}">`);
      lines.push("Annotation target: dragged region");
      if (target?.rect) {
        const r = target.rect;
        lines.push(`Viewport rect: x=${r.x}, y=${r.y}, width=${r.width}, height=${r.height} (CSS px)`);
      }
      lines.push("</persona-context>");
      return body ? `${lines.join("\n")}\n\n${body}` : lines.join("\n");
    }

    const lines = [];
    lines.push(`<persona-context kind="context" title="${escapeAttr(cleanTitle)}" url="${escapeAttr(sourceUrl(url))}">`);
    // Quote body first, exactly like a text selection (escaped, bounded upstream).
    const quotes = list.map((t) => contextBody(t?.text || "")).filter((s) => s.trim());
    if (quotes.length) {
      lines.push(quotes.join("\n\n"));
    }
    lines.push("--- element info ---");
    if (list.length > 1) lines.push(`Selected elements: ${list.length}`);
    const rectForHeader = list.length > 1 ? unionRect(list.map((t) => t?.rect)) : target?.rect;
    if (rectForHeader) {
      const r = rectForHeader;
      lines.push(`Viewport rect: x=${r.x}, y=${r.y}, width=${r.width}, height=${r.height} (CSS px)`);
    }
    list.forEach((t, i) => appendElementMeta(lines, t, i + 1, list.length));
    lines.push("</persona-context>");
    return body ? `${lines.join("\n")}\n\n${body}` : lines.join("\n");
  }

  /**
   * Pure gate for starting the element/annotation picker.
   * The picker has its OWN switch (annotateEnabled) and obeys URL rules. It is
   * deliberately independent of showSelectionButton, which only controls the
   * text-selection floating button: turning that button off must not silently
   * break the popup "Select an element" CTA or the picker shortcut.
   * Returns { allowed, reason } with reason "disabled" | "url-blocked" | null.
   */
  function annotationGate({ annotateEnabled, urlAllowed } = {}) {
    if (annotateEnabled !== true) return { allowed: false, reason: "disabled" };
    if (!urlAllowed) return { allowed: false, reason: "url-blocked" };
    return { allowed: true, reason: null };
  }

  root.PersonaAnnotationLogic = {
    annotationGate,
    normalizeRect,
    isUsefulRect,
    cleanText,
    cssSelectorFor,
    elementPath,
    elementBadge,
    moveInTree,
    togglePicked,
    unionRect,
    contextBody,
    describeElement,
    formatAnnotationMessage,
  };
})(typeof globalThis !== "undefined" ? globalThis : this);
