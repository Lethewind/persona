// Atlas-like page annotation mode. Loaded before content.js; exposes
// globalThis.__personaStartAnnotation which content.js's command message calls.
// Isolated Shadow DOM overlay: click an element to describe it, or drag a region;
// hold Space to temporarily interact with the page; crops captureVisibleTab and
// sends {text <persona-context kind="annotation">, images:[{mime,data}]} via background.
(() => {
  if (globalThis.__personaAnnotationLoaded) return;
  globalThis.__personaAnnotationLoaded = true;

  const logic = () => globalThis.PersonaAnnotationLogic;
  let host = null;
  let shadow = null;
  let active = false;
  let spaceDown = false;
  let drag = null;
  // "inspect" = DevTools-like DOM tree picker (default); "region" = drag rectangle fallback.
  let mode = "inspect";
  // Element the highlight currently follows (mouse hover, moved by arrow keys / Alt+wheel).
  let currentEl = null;
  // Shift+click multi-selection; a plain click replaces it with one element and composes.
  let picked = [];
  let lastTarget = null;
  let lastKind = "element";
  let lastRect = null;

  function i18n(key, fallback) {
    try {
      return chrome.i18n.getMessage(key) || fallback;
    } catch {
      return fallback;
    }
  }

  const CSS = `
  :host{all:initial;color:var(--ext-ink);font:13px/1.45 var(--ext-font)}
  .veil{position:fixed;inset:0;z-index:2147483646;cursor:crosshair;background:color-mix(in srgb,var(--ext-ink) 6%,transparent);pointer-events:none}
  .veil.passthrough{background:transparent}
  .bar,.composer{pointer-events:auto}
  .hit,.pick-box,.region{position:fixed;z-index:2147483646;pointer-events:none;border:var(--ext-focus);
       background:color-mix(in srgb,var(--ext-accent) 14%,transparent);border-radius:var(--ext-radius-chip)}
  .hit.picked,.pick-box{border-color:var(--ext-ai);background:color-mix(in srgb,var(--ext-ai) 16%,transparent)}
  .region{border-style:dashed}
  .badge{position:fixed;z-index:2147483647;pointer-events:none;max-width:70vw;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;
       background:var(--ext-action);color:var(--ext-action-text);font:600 11.5px/1.4 var(--ext-mono);
       padding:2px 7px;border-radius:var(--ext-radius-chip);box-shadow:var(--ext-shadow-raised)}
  .bar,.composer{background:var(--ext-surface);border:var(--ext-border);box-shadow:var(--ext-shadow-overlay)}
  .bar{position:fixed;top:14px;left:50%;transform:translateX(-50%);z-index:2147483647;display:flex;gap:8px;align-items:center;
       max-width:calc(100vw - 24px);padding:6px 10px;border-radius:var(--ext-radius-pill)}
  .bar .hint{white-space:nowrap;overflow:hidden;text-overflow:ellipsis;color:var(--ext-ink-2)}
  .bar button,.row button{min-height:30px;padding:0 12px;border:var(--ext-border);border-radius:var(--ext-radius-control);
       background:var(--ext-inset);color:inherit;font:500 13px var(--ext-font);cursor:pointer;white-space:nowrap}
  .bar button{border-radius:var(--ext-radius-pill)}
  .bar button:hover,.row button:hover:not(:disabled){background:var(--ext-hover)}
  .bar .mode-on,.row .send{background:var(--ext-action);color:var(--ext-action-text);border-color:transparent}
  .bar .mode-on:hover,.row .send:hover:not(:disabled){background:var(--ext-action-hover)}
  .bar .count{background:var(--ext-accent-tint);color:var(--ext-accent-ink);border-radius:var(--ext-radius-pill);
       padding:2px 8px;font-size:11.5px;font-weight:700;white-space:nowrap}
  .composer{position:fixed;z-index:2147483647;width:min(360px,calc(100vw - 24px));
       border-radius:var(--ext-radius-card);padding:12px;display:flex;flex-direction:column;gap:9px}
  .composer h4{margin:0;font-size:13.5px;font-weight:700}
  .composer img{width:100%;max-height:190px;object-fit:contain;border-radius:var(--ext-radius-control);border:var(--ext-border);background:var(--ext-inset)}
  .composer textarea{width:100%;min-height:64px;resize:vertical;border:var(--ext-border);border-radius:var(--ext-radius-control);
       padding:8px 10px;font:inherit;color:inherit;background:var(--ext-field)}
  .meta{font-size:11.5px;color:var(--ext-ink-2);max-height:64px;overflow:auto;overflow-wrap:anywhere}
  .row{display:flex;flex-wrap:wrap;justify-content:flex-end;gap:8px}
  .row button:disabled{opacity:.55;cursor:default}
  .err{color:var(--ext-danger);font-size:12px}
  `;

  function ensureHost() {
    if (host) return;
    host = document.createElement("div");
    host.id = "persona-annotation-host";
    shadow = host.attachShadow({ mode: "open" });
    globalThis.PersonaExtensionTheme.apply(shadow, CSS + globalThis.PersonaDestinationPicker.css);
    (document.documentElement || document.body).appendChild(host);
  }

  let composerDestination;
  function removeHost() {
    composerDestination?.dispose();
    composerDestination = null;
    host?.remove();
    host = null;
    shadow = null;
  }

  function setHit(rect, opts = {}) {
    let el = shadow.querySelector(".hit");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "hit";
      shadow.appendChild(el);
    }
    el.classList.toggle("picked", Boolean(opts.picked));
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function setBadge(text, rect) {
    let el = shadow.querySelector(".badge");
    if (!text || !rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "badge";
      shadow.appendChild(el);
    }
    el.textContent = text;
    // Prefer the top-left just above the highlight; flip below near the viewport top.
    const bw = el.offsetWidth || 120;
    let x = Math.min(Math.max(6, rect.x), innerWidth - bw - 6);
    let y = rect.y - 24;
    if (y < 6) y = rect.y + rect.height + 4;
    el.style.left = `${x}px`;
    el.style.top = `${y}px`;
  }

  function renderPickedBoxes() {
    shadow.querySelectorAll(".pick-box").forEach((n) => n.remove());
    for (const el of picked) {
      if (!el || !el.isConnected) continue;
      const r = el.getBoundingClientRect();
      const box = document.createElement("div");
      box.className = "pick-box";
      box.style.left = `${Math.round(r.x)}px`;
      box.style.top = `${Math.round(r.y)}px`;
      box.style.width = `${Math.round(r.width)}px`;
      box.style.height = `${Math.round(r.height)}px`;
      shadow.appendChild(box);
    }
    const count = shadow.querySelector(".bar .count");
    if (count) {
      count.hidden = picked.length <= 1;
      count.textContent = String(picked.length);
    }
  }

  function highlightCurrent() {
    if (!currentEl || !currentEl.isConnected) {
      currentEl = null;
      setHit(null);
      setBadge("", null);
      return;
    }
    const r = currentEl.getBoundingClientRect();
    const rect = { x: r.x, y: r.y, width: r.width, height: r.height };
    const isPicked = picked.includes(currentEl);
    setHit(rect, { picked: isPicked });
    setBadge(logic().elementBadge(currentEl, rect), rect);
  }

  function navigateTree(action) {
    const next = logic().moveInTree(currentEl || document.body, action);
    if (next) {
      currentEl = next;
      try { next.scrollIntoView?.({ block: "nearest", inline: "nearest" }); } catch { /* noop */ }
      highlightCurrent();
    }
  }

  function setRegion(rect) {
    let el = shadow.querySelector(".region");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "region";
      shadow.appendChild(el);
    }
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function eventPoint(e) {
    return { x: e.clientX, y: e.clientY };
  }

  function pickElementAt(clientX, clientY) {
    const el = document.elementFromPoint(clientX, clientY);
    return el && el.nodeType === 1 && !host.contains(el) ? el : null;
  }

  function onMove(e) {
    if (spaceDown) return;
    // Never retarget the highlight onto our own bar/composer/shadow nodes.
    if (e.composedPath?.().some((n) => n === host || (shadow && n.getRootNode && n.getRootNode() === shadow))) return;
    if (mode === "region") {
      if (drag) {
        const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
        setRegion(rect);
        drag.rect = rect;
      }
      return;
    }
    // Inspect mode: hover follows the DOM element under the cursor (DevTools style).
    const el = pickElementAt(e.clientX, e.clientY);
    if (el && el !== currentEl) {
      currentEl = el;
      highlightCurrent();
    }
  }

  function onWheel(e) {
    // Alt + wheel = walk the DOM tree without moving the pointer (Atlas/DevTools-like).
    if (mode !== "inspect" || !e.altKey || spaceDown) return;
    e.preventDefault();
    e.stopPropagation();
    navigateTree(e.deltaY < 0 ? "parent" : "child");
  }

  function onDown(e) {
    if (spaceDown || e.button !== 0) return;
    if (e.composedPath().some((n) => n === host)) return;
    e.preventDefault();
    e.stopPropagation();
    if (mode === "region") drag = { start: eventPoint(e), rect: null };
  }

  function onUp(e) {
    if (spaceDown || e.button !== 0) return;
    if (e.composedPath().some((n) => n === host)) return;
    e.preventDefault();
    e.stopPropagation();
    if (mode === "region") {
      if (!drag) return;
      const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
      setRegion(null);
      drag = null;
      if (logic().isUsefulRect(rect)) {
        lastKind = "region";
        lastRect = rect;
        lastTarget = null;
        void captureAndCompose(rect, null);
      }
      return;
    }
    // Inspect mode: click selects; Shift+click toggles into a multi-selection.
    const el = pickElementAt(e.clientX, e.clientY) || currentEl;
    if (!el) return;
    currentEl = el;
    if (e.shiftKey) {
      picked = logic().togglePicked(picked, el);
      renderPickedBoxes();
      highlightCurrent();
      return;
    }
    picked = [el];
    renderPickedBoxes();
    commitElements([el]);
  }

  function commitElements(els) {
    const list = (els || []).filter(Boolean);
    if (!list.length) return;
    lastKind = "element";
    lastTarget = list[0];
    const rects = list.map((el) => {
      const r = el.getBoundingClientRect();
      return { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) };
    });
    lastRect = list.length > 1 ? logic().unionRect(rects) : rects[0];
    void captureAndCompose(lastRect, list.length > 1 ? list : list[0]);
  }

  function eventInsideComposer(e) {
    // Let the editor and its picker keep their keys after the event is retargeted to the shadow host.
    const path = e.composedPath?.() || [];
    return path.includes(shadow?.querySelector(".composer")) ||
      path.some((n) => n?.matches?.("textarea,input,[contenteditable='true']")) || isTyping(e.target);
  }

  function onKeyDown(e) {
    if (eventInsideComposer(e)) return;
    if (e.code === "Space") {
      e.preventDefault();
      spaceDown = true;
      shadow.querySelector(".veil")?.classList.add("passthrough");
      return;
    }
    if (e.key === "Escape") {
      // First Esc clears a multi-selection; a second exits (handled by stop on empty).
      if (picked.length > 1) {
        picked = [];
        renderPickedBoxes();
        highlightCurrent();
        return;
      }
      stopAnnotation();
      return;
    }
    if (mode !== "inspect") return;
    // Arrow keys walk the DOM tree: ↑ parent, ↓ first child, ←/→ siblings.
    const map = { ArrowUp: "parent", ArrowDown: "child", ArrowLeft: "prev", ArrowRight: "next" };
    if (map[e.key]) {
      e.preventDefault();
      e.stopPropagation();
      navigateTree(map[e.key]);
    } else if (e.key === "Enter") {
      e.preventDefault();
      commitElements(picked.length ? picked : (currentEl ? [currentEl] : []));
    }
  }
  function onKeyUp(e) {
    if (e.code === "Space") {
      spaceDown = false;
      shadow.querySelector(".veil")?.classList.remove("passthrough");
    }
  }
  function isTyping(t) {
    return t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable);
  }

  function renderBar() {
    const bar = shadow.querySelector(".bar");
    if (!bar) return;
    const hint = bar.querySelector(".hint");
    if (hint) {
      hint.textContent = mode === "inspect"
        ? i18n("annotationInspectHint", "Click an element · ↑ parent ↓ child ← → siblings · Shift+click multi-select · Enter to annotate")
        : i18n("annotationBarHint", "Drag a region · click “Pick element” for the DOM tree selector · hold Space to use the page");
    }
    const modeBtn = bar.querySelector(".mode-toggle");
    if (modeBtn) {
      modeBtn.textContent = mode === "inspect"
        ? i18n("annotationModeRegion", "Drag region")
        : i18n("annotationModeInspect", "Pick element");
      modeBtn.classList.toggle("mode-on", mode === "region");
    }
    renderPickedBoxes();
  }

  function setMode(next) {
    mode = next === "region" ? "region" : "inspect";
    setHit(null);
    setBadge("", null);
    setRegion(null);
    drag = null;
    renderBar();
  }

  function startAnnotation() {
    if (active) return true;
    if (typeof chrome === "undefined" || !chrome.runtime?.id || !logic()) return false;
    active = true;
    mode = "inspect";
    currentEl = null;
    picked = [];
    ensureHost();
    const veil = document.createElement("div");
    veil.className = "veil";
    shadow.appendChild(veil);

    const bar = document.createElement("div");
    bar.className = "bar";
    const hint = document.createElement("span");
    hint.className = "hint";
    bar.appendChild(hint);
    const count = document.createElement("span");
    count.className = "count";
    count.hidden = true;
    bar.appendChild(count);
    const modeBtn = document.createElement("button");
    modeBtn.type = "button";
    modeBtn.className = "ghost mode-toggle";
    // mousedown inside the bar must not start a page pick/drag.
    modeBtn.addEventListener("mousedown", (e) => e.stopPropagation());
    modeBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      setMode(mode === "inspect" ? "region" : "inspect");
    });
    bar.appendChild(modeBtn);
    const cancel = document.createElement("button");
    cancel.className = "ghost";
    cancel.textContent = i18n("annotationCancel", "Exit");
    cancel.addEventListener("mousedown", (e) => e.stopPropagation());
    cancel.addEventListener("click", stopAnnotation);
    bar.appendChild(cancel);
    shadow.appendChild(bar);
    renderBar();

    document.addEventListener("mousemove", onMove, true);
    document.addEventListener("mousedown", onDown, true);
    document.addEventListener("mouseup", onUp, true);
    document.addEventListener("wheel", onWheel, { capture: true, passive: false });
    document.addEventListener("keydown", onKeyDown, true);
    document.addEventListener("keyup", onKeyUp, true);
    return true;
  }

  function stopAnnotation() {
    if (!active) return;
    active = false;
    spaceDown = false;
    document.removeEventListener("mousemove", onMove, true);
    document.removeEventListener("mousedown", onDown, true);
    document.removeEventListener("mouseup", onUp, true);
    document.removeEventListener("wheel", onWheel, { capture: true });
    document.removeEventListener("keydown", onKeyDown, true);
    document.removeEventListener("keyup", onKeyUp, true);
    currentEl = null;
    picked = [];
    drag = null;
    removeHost();
  }

  function requestScreenshot() {
    // Never block the composer on capture: captureVisibleTab can fail or, on a
    // background/CDP-driven tab, not respond. Resolve null after a short timeout.
    return new Promise((resolve) => {
      let settled = false;
      const done = (v) => { if (!settled) { settled = true; resolve(v); } };
      const timer = setTimeout(() => done(null), 2500);
      try {
        chrome.runtime.sendMessage({ type: "persona.captureScreenshot" }, (res) => {
          clearTimeout(timer);
          if (chrome.runtime.lastError || !res?.ok) done(null);
          else done(res.dataUrl);
        });
      } catch {
        clearTimeout(timer);
        done(null);
      }
    });
  }

  function loadImage(src) {
    return new Promise((resolve, reject) => {
      const img = new Image();
      img.onload = () => resolve(img);
      img.onerror = reject;
      img.src = src;
    });
  }

  // captureVisibleTab is in device pixels; scale the CSS-pixel rect by devicePixelRatio.
  async function cropScreenshot(dataUrl, rect) {
    if (!dataUrl || !rect) return null;
    try {
      const img = await loadImage(dataUrl);
      const dpr = globalThis.devicePixelRatio || 1;
      const sx = Math.max(0, Math.min(img.width, Math.round(rect.x * dpr)));
      const sy = Math.max(0, Math.min(img.height, Math.round(rect.y * dpr)));
      const ex = Math.max(0, Math.min(img.width, Math.round((rect.x + rect.width) * dpr)));
      const ey = Math.max(0, Math.min(img.height, Math.round((rect.y + rect.height) * dpr)));
      const sw = ex - sx;
      const sh = ey - sy;
      if (sw <= 0 || sh <= 0) return null;
      const canvas = document.createElement("canvas");
      canvas.width = sw;
      canvas.height = sh;
      canvas.getContext("2d").drawImage(img, sx, sy, sw, sh, 0, 0, sw, sh);
      // Cap payload size for the hub JSON image contract.
      for (const quality of [0.82, 0.65, 0.45]) {
        const dataUrl = canvas.toDataURL("image/jpeg", quality);
        if (dataUrl.length <= 512 * 1024) return { mime: "image/jpeg", dataUrl };
      }
      return null;
    } catch {
      return null;
    }
  }

  function base64FromDataUrl(dataUrl) {
    const i = dataUrl.indexOf(",");
    return i >= 0 ? dataUrl.slice(i + 1) : "";
  }

  async function captureAndCompose(rect, elOrList) {
    const els = Array.isArray(elOrList) ? elOrList : (elOrList ? [elOrList] : []);
    // For a single element describe with its own border rect; the union rect is only for crop/position.
    const targets = els.map((el) => logic().describeElement(el));
    const target = targets[0] || { rect };
    const kind = els.length ? "element" : "region";
    // Open the composer immediately with element/region metadata; attach the
    // cropped screenshot asynchronously so a slow/failed capture never blocks note-taking.
    const capturedUrl = location.href;
    const viewport = () => JSON.stringify([location.href, scrollX, scrollY, innerWidth, innerHeight, devicePixelRatio]);
    const geometry = viewport();
    const shotPromise = (async () => {
      const currentHost = host;
      const restoreDrafts = globalThis.PersonaDrafts.hideForCapture();
      if (currentHost) currentHost.style.setProperty("visibility", "hidden", "important");
      try {
        await new Promise((r) => setTimeout(r, 60));
        if (host !== currentHost || document.hidden || geometry !== viewport()) return null;
        const full = await requestScreenshot();
        if (host !== currentHost || document.hidden || geometry !== viewport()) return null;
        return await cropScreenshot(full, rect);
      } finally {
        restoreDrafts();
        currentHost?.style.removeProperty("visibility");
      }
    })();
    const origin = { x: rect.x + scrollX, y: rect.y + scrollY };
    const anchor = {
      rect: () => location.href !== capturedUrl ? null : els.length
        ? els.every((el) => el.isConnected) && logic().unionRect(els.map((el) => el.getBoundingClientRect()))
        : new DOMRect(origin.x - scrollX, origin.y - scrollY, rect.width, rect.height),
      visit: () => els.length
        ? els[0].isConnected && els[0].scrollIntoView({ block: "nearest" })
        : scrollTo({ top: Math.max(0, origin.y - innerHeight / 3), left: scrollX }),
    };
    openComposer({ target, targets, anchor, kind, shotPromise, capturedUrl });
  }

  function openComposer({ target, targets, anchor, kind, shotPromise, capturedUrl }) {
    // Replace any prior composer.
    shadow?.querySelector(".composer")?.remove();
    const box = document.createElement("div");
    box.className = "composer";
    box.setAttribute("data-persona-role", "annotation-composer");
    const drafts = globalThis.PersonaDrafts;
    const destination = drafts.destinationControl();
    composerDestination?.dispose();
    composerDestination = destination;
    const title = i18n("annotationComposerTitle", "Send annotation to Persona");
    const list = Array.isArray(targets) && targets.length ? targets : [target];
    const meta = kind === "element"
      ? (list.length > 1
        ? `${list.length} elements · ${list.map((t) => t?.path || t?.selector || t?.tag).filter(Boolean).slice(0, 3).join(" , ")}`
        : (target?.path || target?.selector || (target?.tag ? `<${target.tag}>` : "element")))
      : `region ${target?.rect?.width || 0}×${target?.rect?.height || 0}`;
    box.innerHTML = `
      <h4></h4>
      <div class="meta"></div>
      <textarea placeholder="${i18n("annotationPlaceholder", "Add a note about this annotation…")}"></textarea>
      <div class="destination"></div>
      <div class="err" role="alert" hidden></div>
      <div class="row">
        <button type="button" class="cancel">${i18n("annotationCancel2", "Cancel")}</button>
        <button type="button" class="draft"></button>
        <button type="button" class="send">${i18n("annotationSend", "Send")}</button>
      </div>`;
    box.querySelector("h4").textContent = title;
    box.querySelector(".destination").append(destination.section);
    box.querySelector(".meta").textContent = meta;
    let resolvedShot = null;
    // Attach the crop whenever capture finishes; send awaits it if still pending.
    if (shotPromise) {
      shotPromise.then((s) => {
        resolvedShot = s;
        if (s && box.isConnected && !box.querySelector("img")) {
          const img = document.createElement("img");
          img.alt = "";
          img.src = s.dataUrl;
          box.insertBefore(img, box.querySelector(".meta"));
        }
      }).catch(() => {});
    }
    const ta = box.querySelector("textarea");
    const err = box.querySelector(".err");
    const placeNear = () => {
      const vw = innerWidth, vh = innerHeight;
      const w = 360, h = 300;
      let left = Math.min(Math.max(12, (lastRect?.x ?? vw / 2) + 12), vw - w - 12);
      let top = Math.min(Math.max(70, (lastRect?.y ?? 120) + (lastRect?.height ?? 0) + 12), vh - h - 12);
      box.style.left = `${left}px`; box.style.top = `${top}px`;
    };
    placeNear();
    shadow.appendChild(box);
    setTimeout(() => ta.focus(), 30);

    box.querySelector(".cancel").addEventListener("click", () => { box.remove(); stopAnnotation(); });
    const sender = drafts.sender();
    const sendBtn = box.querySelector(".send");
    const addBtn = box.querySelector(".draft");
    const image = () => resolvedShot ? [{ mime: resolvedShot.mime, data: base64FromDataUrl(resolvedShot.dataUrl) }] : [];
    const error = (message) => { err.hidden = false; err.textContent = message; };
    addBtn.textContent = i18n("draftAdd", "Add to drafts");
    addBtn.addEventListener("click", (event) => {
      if (!event.isTrusted || sender.locked() || sendBtn.disabled || location.href !== capturedUrl) return;
      const failed = drafts.add({ kind, target, targets: list, comment: ta.value }, anchor, image);
      if (failed) error(failed);
      else stopAnnotation();
    });
    async function submit() {
      if (sendBtn.disabled || location.href !== capturedUrl) return;
      destination.setDisabled(true);
      sendBtn.disabled = addBtn.disabled = ta.disabled = true;
      err.hidden = true;
      const note = ta.value;
      const picked = drafts.destination();
      if (!sender.locked()) {
        try { await shotPromise; } catch { /* retain the note without an image */ }
      }
      if (!box.isConnected || location.href !== capturedUrl) return;
      const res = await sender.send(() => ({
        text: logic().formatAnnotationMessage({ title: document.title, url: capturedUrl, comment: note, target, targets: list, kind }),
        images: image(),
      }), picked);
      if (!box.isConnected) return;
      if (res?.ok) {
        stopAnnotation();
        globalThis.__personaAnnotationSent();
      } else {
        sendBtn.disabled = false;
        sendBtn.textContent = i18n("popoverRetry", "Retry");
        const locked = sender.locked();
        destination.setDisabled(locked);
        addBtn.disabled = ta.disabled = locked;
        error(res?.error || i18n("annotationSendFailed", "Couldn't send annotation"));
      }
    }
    sendBtn.addEventListener("click", (event) => { if (event.isTrusted) void submit(); });
    ta.addEventListener("keydown", (e) => {
      if (!e.isTrusted) return;
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") { e.preventDefault(); void submit(); }
      if (e.key === "Escape") stopAnnotation();
    });
  }

  globalThis.__personaStartAnnotation = startAnnotation;
  globalThis.__personaStopAnnotation = stopAnnotation;
})();
