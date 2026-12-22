// Bridge v2 adapter for window.persona across Web, Desktop, Apple, and Android hosts.

function getPersona() {
  return typeof window !== "undefined" && window.persona ? window.persona : null;
}

function unwrapData(result) {
  if (result && typeof result === "object" && "data" in result && result.data !== undefined) {
    return result.data;
  }
  return result;
}

function normalizeError(err) {
  if (err && typeof err === "object") {
    const code = typeof err.code === "string" ? err.code : "";
    const message = typeof err.message === "string" ? err.message : String(err);
    return Object.assign(new Error(message || "Request failed"), { code });
  }
  return Object.assign(new Error(String(err || "Request failed")), { code: "" });
}

export function queryOverview() {
  const persona = getPersona();
  if (persona?.data && typeof persona.data.query === "function") {
    return Promise.resolve(persona.data.query("overview", {})).then(unwrapData, (e) => {
      throw normalizeError(e);
    });
  }
  if (persona?.ui && typeof persona.ui.query === "function") {
    return Promise.resolve(persona.ui.query("overview", {})).then(unwrapData, (e) => {
      throw normalizeError(e);
    });
  }
  return Promise.reject(Object.assign(new Error("Bridge v2 unavailable"), { code: "unavailable" }));
}

export function queryRecord(id) {
  const persona = getPersona();
  const params = { id };
  if (persona?.data && typeof persona.data.query === "function") {
    return Promise.resolve(persona.data.query("record", params)).then(unwrapData, (e) => {
      throw normalizeError(e);
    });
  }
  if (persona?.ui && typeof persona.ui.query === "function") {
    return Promise.resolve(persona.ui.query("record", params)).then(unwrapData, (e) => {
      throw normalizeError(e);
    });
  }
  return Promise.reject(Object.assign(new Error("Bridge v2 unavailable"), { code: "unavailable" }));
}

export function invokeAction(name, params = {}) {
  const persona = getPersona();
  const runner =
    persona?.actions && typeof persona.actions.invoke === "function"
      ? () => persona.actions.invoke(name, params)
      : persona?.ui && typeof persona.ui.action === "function"
        ? () => persona.ui.action(name, params)
        : null;
  if (!runner) {
    return Promise.reject(Object.assign(new Error("Bridge v2 actions unavailable"), { code: "unavailable" }));
  }
  return Promise.resolve()
    .then(runner)
    .then(
      (res) => {
        if (!res || typeof res !== "object") {
          return { toast: "", data: null, copied: false, protectedCopyApplied: false, label: "" };
        }
        return {
          toast: typeof res.toast === "string" ? res.toast : "",
          data: "data" in res ? res.data : null,
          copied: Boolean(res.copied),
          protectedCopyApplied: Boolean(res.protectedCopyApplied || res.protected_copy_applied),
          label: typeof res.label === "string" ? res.label : "",
        };
      },
      (e) => {
        throw normalizeError(e);
      }
    );
}

// Writes ordinary (L1/L2) plaintext to the host clipboard with no auto-clear timer.
// Invokes the underlying clipboard API synchronously inside the caller's click stack
// so strict single-gesture hosts receive an active user gesture when plaintext is already known.
export function copyText(text) {
  const persona = getPersona();
  if (persona?.clipboard && typeof persona.clipboard.copy === "function") {
    try {
      return Promise.resolve(persona.clipboard.copy(text)).then(
        () => ({ ok: true, needsGesture: false }),
        (err) => {
          const msg = String(err?.message || err || "");
          if (/gesture|denied/i.test(msg)) {
            return { ok: false, needsGesture: true, error: msg };
          }
          return { ok: false, needsGesture: false, error: msg };
        }
      );
    } catch (err) {
      const msg = String(err?.message || err || "");
      return Promise.resolve({
        ok: false,
        needsGesture: /gesture|denied/i.test(msg),
        error: msg,
      });
    }
  }
  if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    try {
      return Promise.resolve(navigator.clipboard.writeText(text)).then(
        () => ({ ok: true, needsGesture: false }),
        (err) => ({ ok: false, needsGesture: true, error: String(err?.message || err || "") })
      );
    } catch (err) {
      return Promise.resolve({ ok: false, needsGesture: true, error: String(err?.message || err || "") });
    }
  }
  return Promise.resolve({ ok: false, needsGesture: false, error: "Clipboard unavailable" });
}

export function applyThemeSnapshot(theme) {
  if (!theme || typeof theme !== "object") return;
  const root = document.documentElement;
  root.classList.add("theme-switching");
  const dark = Boolean(theme.dark);
  root.dataset.scheme = dark ? "dark" : "light";
  root.style.colorScheme = dark ? "dark" : "light";
  const vars = theme.vars || theme.tokens;
  if (vars && typeof vars === "object") {
    for (const [key, value] of Object.entries(vars)) {
      if (typeof key === "string" && key.startsWith("--p-") && typeof value === "string" && value.trim()) {
        root.style.setProperty(key, value);
      }
    }
  }
  if (typeof requestAnimationFrame === "function") {
    requestAnimationFrame(() => root.classList.remove("theme-switching"));
  } else {
    root.classList.remove("theme-switching");
  }
}

export function subscribeTheme(onChange) {
  const persona = getPersona();
  if (!persona?.theme) {
    const mq =
      typeof window !== "undefined" && window.matchMedia
        ? window.matchMedia("(prefers-color-scheme: dark)")
        : null;
    const initial = { dark: Boolean(mq?.matches), vars: {} };
    applyThemeSnapshot(initial);
    onChange(initial);
    if (mq && typeof mq.addEventListener === "function") {
      const handler = (e) => {
        const next = { dark: Boolean(e.matches), vars: {} };
        applyThemeSnapshot(next);
        onChange(next);
      };
      mq.addEventListener("change", handler);
      return () => mq.removeEventListener("change", handler);
    }
    return () => {};
  }
  const initial = {
    dark: Boolean(persona.theme.dark),
    vars: persona.theme.vars || persona.theme.tokens || {},
  };
  applyThemeSnapshot(initial);
  onChange(initial);
  if (typeof persona.theme.subscribe === "function") {
    return persona.theme.subscribe((next) => {
      const normalized = {
        dark: Boolean(next?.dark),
        vars: next?.vars || next?.tokens || {},
      };
      applyThemeSnapshot(normalized);
      onChange(normalized);
    });
  }
  return () => {};
}

export function subscribeInvalidate(onInvalidate) {
  const persona = getPersona();
  if (persona?.events && typeof persona.events.subscribe === "function") {
    try {
      return persona.events.subscribe("ui.invalidate", () => onInvalidate());
    } catch {
      return () => {};
    }
  }
  return () => {};
}
