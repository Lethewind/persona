package nodebrowser

import (
	"encoding/json"
	"strings"
)

// cdpBlockedPrefixes are entire CDP domains unconditionally forbidden from browser_run scripts on Linux CDP:
// global browser control, target escape, credential/storage extraction, and TLS/security weakening.
var cdpBlockedPrefixes = []string{
	"browser.",
	"target.",
	"storage.",
	"domstorage.",
	"indexeddb.",
	"cachestorage.",
	"security.",
}

// cdpBlockedMethods are individual CDP commands unconditionally forbidden from browser_run scripts on Linux CDP:
// cookie/credential exfiltration, download path escape, local file upload, and network interception/cache wipe.
var cdpBlockedMethods = map[string]bool{
	"network.getallcookies":          true,
	"network.getcookies":             true,
	"network.clearbrowsercookies":    true,
	"network.clearbrowsercache":      true,
	"network.setcookies":             true,
	"network.setcookie":              true,
	"network.deletecookies":          true,
	"network.setrequestinterception": true,
	"page.setdownloadbehavior":       true,
	"dom.setfileinputfiles":          true,
}

// isCDPMethodBlocked reports whether method is forbidden from a browser_run script's page.cdp(...) call.
func isCDPMethodBlocked(method string, allowlist bool) (bool, string) {
	norm := strings.ToLower(strings.TrimSpace(method))
	if norm == "" {
		return true, "page.cdp: method is required"
	}
	for _, prefix := range cdpBlockedPrefixes {
		if strings.HasPrefix(norm, prefix) {
			return true, "page.cdp: " + prefix + "* methods are blocked for credential and browser isolation"
		}
	}
	if cdpBlockedMethods[norm] {
		return true, "page.cdp: method " + strings.TrimSpace(method) + " is blocked for credential and browser isolation"
	}
	if allowlist {
		if strings.HasPrefix(norm, "fetch.") {
			return true, "browser_site_guard_required: Fetch.* is reserved while permissions.browser.sites is declared"
		}
		if norm == "page.navigatetohistoryentry" {
			return true, "browser_site_guard_required: historical navigation is not available while permissions.browser.sites is declared"
		}
	}
	return false, ""
}

// cdpSnapshotExpr returns a self-contained JS expression that generates an accessible [ref=N] snapshot of the target
// document and records element references on globalThis.__personaRefs. It never reads password input values.
func cdpSnapshotExpr(full bool) string {
	fullLit := "false"
	if full {
		fullLit = "true"
	}
	return `(function(full) {
  const refs = Object.create(null);
  let nextRef = 1;
  const lines = [];
  const vw = window.innerWidth || 1280;
  const vh = window.innerHeight || 800;
  const title = document.title || "";
  if (title) lines.push("title: " + title);
  const clip = (s, n) => {
    s = String(s || "").replace(/\s+/g, " ").trim();
    return s.length > n ? s.slice(0, n) + "…" : s;
  };
  const visible = (el) => {
    if (!el || el.nodeType !== 1) return false;
    if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === "none" || style.visibility === "hidden" || style.opacity === "0") return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0 && rect.height <= 0) return false;
    if (!full && (rect.bottom < 0 || rect.top > vh || rect.right < 0 || rect.left > vw)) return false;
    return true;
  };
  const roleOf = (el) => {
    const r = el.getAttribute("role");
    if (r) return r.toLowerCase();
    const tag = el.tagName.toLowerCase();
    if (tag === "a" && el.hasAttribute("href")) return "link";
    if (tag === "button") return "button";
    if (tag === "textarea") return "textbox";
    if (tag === "select") return "combobox";
    if (tag === "input") {
      const t = (el.getAttribute("type") || "text").toLowerCase();
      if (t === "button" || t === "submit" || t === "reset") return "button";
      if (t === "checkbox") return "checkbox";
      if (t === "radio") return "radio";
      if (t === "password") return "password";
      return "textbox";
    }
    if (/^h[1-6]$/.test(tag)) return "heading";
    return "";
  };
  const labelOf = (el) => {
    const aria = el.getAttribute("aria-label");
    if (aria) return clip(aria, 120);
    if (el.id) {
      try {
        const lbl = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
        if (lbl) return clip(lbl.innerText || lbl.textContent, 120);
      } catch (_) {}
    }
    const ph = el.getAttribute("placeholder");
    if (ph) return clip(ph, 120);
    const alt = el.getAttribute("alt") || el.getAttribute("title");
    if (alt) return clip(alt, 120);
    return clip(el.innerText || el.textContent, 120);
  };
  const interactiveSel = 'a[href],button,input,textarea,select,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="radio"],[role="combobox"],[role="tab"],[role="menuitem"],[contenteditable="true"],h1,h2,h3,h4';
  const nodes = document.querySelectorAll(interactiveSel);
  for (let i = 0; i < nodes.length && lines.length < 400; i++) {
    const el = nodes[i];
    if (!visible(el)) continue;
    const role = roleOf(el);
    if (!role) continue;
    const label = labelOf(el);
    if (role === "heading") {
      if (label) lines.push("heading " + JSON.stringify(label));
      continue;
    }
    const ref = nextRef++;
    refs[ref] = el;
    let line = "[ref=" + ref + "] " + role;
    if (label) line += " " + JSON.stringify(label);
    const tag = el.tagName.toLowerCase();
    if (tag === "a" && el.href) line += " (" + clip(el.href, 120) + ")";
    if (tag === "input") {
      const t = (el.getAttribute("type") || el.type || "text").toLowerCase();
      if (role !== "password" && t !== "password" && el.type !== "password") {
        if (t === "checkbox" || t === "radio") {
          line += el.checked ? " [checked]" : " [unchecked]";
        } else if (el.value) {
          line += " value=" + JSON.stringify(clip(el.value, 80));
        }
      }
    } else if (tag === "textarea" && el.value) {
      line += " value=" + JSON.stringify(clip(el.value, 80));
    } else if (tag === "select" && el.selectedIndex >= 0 && el.options[el.selectedIndex]) {
      line += " value=" + JSON.stringify(clip(el.options[el.selectedIndex].text, 80));
    }
    lines.push(line);
  }
  const bodyText = clip(document.body && (document.body.innerText || document.body.textContent) || "", 4000);
  if (bodyText && lines.length < 5) lines.push("text: " + bodyText);
  globalThis.__personaRefs = refs;
  return lines.join("\n");
})(` + fullLit + `)`
}

// cdpNeedsLoginExpr performs strictly read-only structural login/2FA/CAPTCHA/SSO detection.
// It NEVER reads input values, document.cookie, or web storage.
const cdpNeedsLoginExpr = `(function() {
  const visible = (el) => {
    if (!el || el.nodeType !== 1) return false;
    if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;
    const s = window.getComputedStyle(el);
    if (!s || s.display === "none" || s.visibility === "hidden" || s.opacity === "0") return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  };
  const captchaSel = 'iframe[src*="recaptcha"],iframe[src*="hcaptcha"],iframe[src*="turnstile"],iframe[src*="arkoselabs"],iframe[src*="geetest"],.g-recaptcha,.h-captcha,.cf-turnstile,[data-sitekey]';
  for (const el of document.querySelectorAll(captchaSel)) {
    if (visible(el)) return { needs_login: true, reason: "captcha" };
  }
  for (const el of document.querySelectorAll('input[type="password"]')) {
    if (visible(el)) return { needs_login: true, reason: "password_form" };
  }
  const otpRe = /\b(otp|totp|2fa|mfa|passcode|verification[\s_-]*code|auth[\s_-]*code|one[\s_-]*time)\b|验证码|動態碼|二段階/i;
  for (const el of document.querySelectorAll('input')) {
    if (!visible(el)) continue;
    const ac = (el.getAttribute("autocomplete") || "").toLowerCase();
    const meta = [el.getAttribute("name"), el.id, el.getAttribute("placeholder"), el.getAttribute("aria-label")].filter(Boolean).join(" ");
    if (ac === "one-time-code" || otpRe.test(meta)) {
      return { needs_login: true, reason: "mfa_or_otp" };
    }
  }
  const href = String(location.href || "").toLowerCase();
  const loginUrlRe = /(\/login|\/signin|\/sign-in|\/auth\/|\/oauth|\/sso|accounts\.google\.com|login\.microsoftonline\.com|github\.com\/login)/i;
  if (loginUrlRe.test(href)) {
    const hasForm = !!document.querySelector('form input, button[type="submit"]');
    if (hasForm) return { needs_login: true, reason: "sign_in_required" };
  }
  return { needs_login: false, reason: "" };
})()`

const cdpResolveElementHelperJS = `
  const __resolveTarget = (target) => {
    const raw = String(target || "").trim();
    if (!raw) return { error: "empty target" };
    const refMatch = raw.match(/^(?:@|ref=)(\d+)$/);
    if (refMatch) {
      const n = Number(refMatch[1]);
      const refs = globalThis.__personaRefs || {};
      const el = refs[n];
      if (!el || !el.isConnected) return { error: "Stale ref @" + n };
      return { el: el };
    }
    if (raw.startsWith("text=")) {
      const needle = raw.slice(5).trim().toLowerCase();
      const cands = document.querySelectorAll('a,button,input,textarea,select,[role="button"],[role="link"],label,span,div');
      for (const el of cands) {
        const s = window.getComputedStyle(el);
        if (!s || s.display === "none" || s.visibility === "hidden") continue;
        const txt = String(el.innerText || el.textContent || el.getAttribute("aria-label") || el.getAttribute("placeholder") || "").replace(/\s+/g, " ").trim().toLowerCase();
        if (txt === needle || (needle && txt.includes(needle))) return { el: el };
      }
      return { error: "target not found: " + raw };
    }
    try {
      const el = document.querySelector(raw);
      if (!el) return { error: "selector not found: " + raw };
      return { el: el };
    } catch (e) {
      return { error: "invalid selector " + raw + ": " + String(e && e.message || e) };
    }
  };
`

func cdpClickExpr(target string) string {
	tJSON, _ := json.Marshal(target)
	return `(function(target) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  if (res.error) return res;
  const el = res.el;
  try { el.scrollIntoView({ block: "center", inline: "center" }); } catch (_) {}
  const r = el.getBoundingClientRect();
  if (r.width > 0 && r.height > 0) {
    return { ok: true, x: r.left + r.width / 2, y: r.top + r.height / 2 };
  }
  el.click();
  return { ok: true, clicked: true };
})(` + string(tJSON) + `)`
}

func cdpFillExpr(target, value string) string {
	tJSON, _ := json.Marshal(target)
	vJSON, _ := json.Marshal(value)
	return `(function(target, value) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  if (res.error) return res;
  const el = res.el;
  try { el.scrollIntoView({ block: "center", inline: "center" }); } catch (_) {}
  try { el.focus(); } catch (_) {}
  const tag = (el.tagName || "").toLowerCase();
  if (tag === "input" || tag === "textarea") {
    const proto = tag === "textarea" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const desc = Object.getOwnPropertyDescriptor(proto, "value");
    if (desc && typeof desc.set === "function") {
      desc.set.call(el, value);
    } else {
      el.value = value;
    }
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    return { ok: true };
  }
  if (el.isContentEditable) {
    el.textContent = value;
    el.dispatchEvent(new Event("input", { bubbles: true }));
    return { ok: true };
  }
  return { error: "target is not an editable field" };
})(` + string(tJSON) + `, ` + string(vJSON) + `)`
}

func cdpHasSelectorExpr(target string) string {
	tJSON, _ := json.Marshal(target)
	return `(function(target) {` + cdpResolveElementHelperJS + `
  const res = __resolveTarget(target);
  return !res.error;
})(` + string(tJSON) + `)`
}

// cdpRunnerWrapperExpr wraps the user's async browser_run script inside an isolated about:blank runner target.
// Every page.* / task.* action delegates through __personaCdpHost to Go host CDP handlers operating on the session's
// tab(s), so cross-origin navigations on p1 never tear down the runner script.
func cdpRunnerWrapperExpr(userScript string) string {
	scriptJSON, _ := json.Marshal("\"use strict\";\n" + userScript)
	return `(async function() {
  let __nextId = 1;
  const __pending = new Map();
  globalThis.__personaResolve = (id, ok, payload) => {
    const p = __pending.get(id);
    if (!p) return;
    __pending.delete(id);
    if (ok) {
      p.resolve(payload);
    } else {
      const err = new Error(payload && payload.message ? payload.message : String(payload || "host error"));
      if (payload && payload.code) err.code = payload.code;
      if (payload && payload.origin) err.origin = payload.origin;
      p.reject(err);
    }
  };
  const __callHost = (op, pageAlias, args) => new Promise((resolve, reject) => {
    const id = __nextId++;
    __pending.set(id, { resolve, reject });
    try {
      globalThis.__personaCdpHost(JSON.stringify({ id: id, op: op, page: pageAlias || "p1", args: args || [] }));
    } catch (e) {
      __pending.delete(id);
      reject(e);
    }
  });
  const __makePage = (alias) => ({
    goto: (url, opts) => __callHost("goto", alias, [url, opts || {}]),
    reload: (opts) => __callHost("reload", alias, [opts || {}]),
    snapshot: (opts) => __callHost("snapshot", alias, [opts || {}]),
    click: (target, opts) => __callHost("click", alias, [target, opts || {}]),
    fill: (target, value, opts) => __callHost("fill", alias, [target, value, opts || {}]),
    press: (key) => __callHost("press", alias, [key]),
    waitForURL: (pattern, opts) => __callHost("waitForURL", alias, [pattern instanceof RegExp ? { regex: pattern.source, flags: pattern.flags } : pattern, opts || {}]),
    waitForSelector: (target, opts) => __callHost("waitForSelector", alias, [target, opts || {}]),
    title: () => __callHost("title", alias, []),
    url: () => __callHost("url", alias, []),
    evaluate: (fn, arg) => __callHost("evaluate", alias, [typeof fn === "function" ? fn.toString() : String(fn), arg === undefined ? null : arg, typeof fn === "function"]),
    keyboard: {
      type: (text) => __callHost("keyboard.type", alias, [text]),
      press: (key) => __callHost("press", alias, [key]),
    },
    mouse: {
      click: (x, y) => __callHost("mouse.click", alias, [x, y]),
    },
    cdp: (method, params) => __callHost("cdp", alias, [method, params || {}]),
  });
  const __pages = new Map();
  const __getPage = (alias) => {
    const key = String(alias || "p1");
    if (!__pages.has(key)) __pages.set(key, __makePage(key));
    return __pages.get(key);
  };
  const task = {
    page: (name) => __getPage(name),
    newPage: async () => {
      const alias = await __callHost("newPage", "p1", []);
      return __getPage(alias);
    },
  };
  const page = task.page("p1");
  const __fn = new (Object.getPrototypeOf(async function () {}).constructor)("task", "page", ` + string(scriptJSON) + `);
  try {
    const value = await __fn(task, page);
    return { value: value === undefined ? null : value };
  } catch (e) {
    return {
      error: String(e && e.message || e),
      code: e && e.code || "",
      origin: e && e.origin || "",
    };
  }
})()`
}
