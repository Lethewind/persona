// Bridge v2 adapter for window.persona (data.query, actions.invoke, clipboard.copy, theme.subscribe, events.subscribe).

function getPersona() {
  return typeof window !== "undefined" && window.persona ? window.persona : null;
}

function unwrapData(result) {
  if (result && typeof result === "object" && "data" in result && result.data && typeof result.data === "object") {
    return result.data;
  }
  return result;
}

export function querySnapshot(city) {
  const persona = getPersona();
  const params = city ? { city } : {};
  if (persona?.data && typeof persona.data.query === "function") {
    return Promise.resolve(persona.data.query("snapshot", params)).then(unwrapData);
  }
  if (persona?.ui && typeof persona.ui.query === "function") {
    return Promise.resolve(persona.ui.query("snapshot", params)).then(unwrapData);
  }
  return Promise.reject(new Error("当前宿主未提供天气数据桥接（Bridge v2）"));
}

export function invokeRefresh(city) {
  const persona = getPersona();
  const params = city ? { city } : {};
  if (persona?.actions && typeof persona.actions.invoke === "function") {
    return Promise.resolve(persona.actions.invoke("refresh", params)).then((res) => ({
      toast: typeof res?.toast === "string" ? res.toast : "",
      snapshot: unwrapData(res),
    }));
  }
  if (persona?.ui && typeof persona.ui.action === "function") {
    return Promise.resolve(persona.ui.action("refresh", params)).then((res) => ({
      toast: typeof res?.toast === "string" ? res.toast : "",
      snapshot: unwrapData(res),
    }));
  }
  return querySnapshot(city).then((snapshot) => ({ toast: "", snapshot }));
}

export function copySummaryText(text) {
  const persona = getPersona();
  if (persona?.clipboard && typeof persona.clipboard.copy === "function") {
    return Promise.resolve(persona.clipboard.copy(text));
  }
  if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    return navigator.clipboard.writeText(text);
  }
  return Promise.reject(new Error("当前环境不支持剪贴板复制"));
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
    const prefersDark = typeof window !== "undefined" && window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
    const initial = { dark: Boolean(prefersDark), vars: {} };
    applyThemeSnapshot(initial);
    onChange(initial);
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
