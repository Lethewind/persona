// Personal Profile — Privileged Rich WebUI v2 Workbench (0.4.0)
// Minimal Topbar + Two-Pane Titanium Vault (Apple Card × macOS Passwords).
// Zero external dependencies, pure DOM construction, memory-only ephemeral state.

import {
  copyText,
  invokeAction,
  queryOverview,
  queryRecord,
  subscribeInvalidate,
  subscribeTheme,
} from "./bridge.js";
import { createI18n, htmlLangForLocale } from "./i18n.js";
import { CUSTOM_TYPE_ICONS, createIcon, templateIconName } from "./icons.js";

const appRoot = document.getElementById("app");
const sheetRoot = document.getElementById("sheet-root");
const toastRoot = document.getElementById("toast-root");

const MONO_FIELD_KEYS = new Set([
  "phone",
  "alt_phone",
  "company_phone",
  "emergency_contact_phone",
  "claim_phone",
  "bound_phone",
  "postal_code",
  "tax_id",
  "bank_account",
  "card_number",
  "doc_number",
  "account_number",
  "plate_number",
  "vin",
  "engine_number",
  "policy_number",
  "member_number",
  "issue_date",
  "expiry_date",
  "inspection_expiry",
  "insurance_expiry",
  "effective_date",
  "birthday",
]);

const MULTILINE_FIELD_KEYS = new Set([
  "entries",
  "detail",
  "company_address",
  "address",
  "note",
  "allergies",
  "medical_notes",
]);

const DATE_FIELD_KEYS = new Set([
  "issue_date",
  "expiry_date",
  "inspection_expiry",
  "insurance_expiry",
  "effective_date",
  "birthday",
]);

const CATEGORY_ORDER = [
  "document",
  "address",
  "bank_card",
  "invoice",
  "vehicle",
  "insurance",
  "membership",
  "utility_account",
  "emergency_health",
  "contact",
  "key_contact",
  "identity",
  "custom",
];

// Built-in structured types shown in the New Record type picker.
// Standalone "identity" is omitted (owner identity lives in My Card);
// ad-hoc "custom" is shown in the dedicated bottom section alongside "+ New Record Type".
const BUILTIN_PICKER_IDS = [
  "document",
  "address",
  "bank_card",
  "invoice",
  "vehicle",
  "insurance",
  "membership",
  "utility_account",
  "emergency_health",
  "contact",
  "key_contact",
];

const CUSTOM_WIDGET_OPTIONS = ["text", "textarea", "number", "phone", "email", "date", "select"];

const ADDRESS_DEFAULT_COPY_FIELDS = [
  "recipient",
  "phone",
  "province",
  "city",
  "district",
  "detail",
];

const state = {
  loading: true,
  loadError: "",
  overview: null,

  // Filtering & Navigation
  navFilter: "all", // "all" | "pinned" | "expiring" | template_id
  subjectFilter: "", // "" (all subjects) | subject.id
  subjectMenuOpen: false,
  mobilePushed: false, // mobile <760px stack navigation
  search: "",

  // Right Canvas State
  rightMode: "mycard", // "mycard" | "record" | "edit-mycard" | "edit-record" | "new-record"
  selectedId: "",
  recordLoading: false,
  record: null,
  recordCache: new Map(),

  // Ephemeral Plaintext State (memory-only, cleared on switch/lock/invalidate/pagehide)
  revealedRecordId: "",
  revealedFields: null,
  revealedIncludesSensitive: false,

  // Multi-select copy mode in record detail
  selectMode: false,
  selectRecordId: "",
  selectedFields: [],

  // Inline editor & secondary modal sheet
  editor: null,
  sheet: null, // { kind: "sensitivity" | "subjects" | "security" | "confirm-delete", ... }

  // Feedback & Clipboard
  busyAction: "",
  copiedKey: "",
  pendingCopy: null,
  protectedCopy: null,
  theme: { dark: false, vars: {} },

  // Unlock Gate
  unlockError: "",
  unlockPass: "",
  unlockVisible: false,
};

let copiedResetTimer = null;
let protectedTicker = null;
let pendingCopyTimer = null;
let toastTimer = null;
let loadSeq = 0;
let recordSeq = 0;
let editorSeq = 0;

function t() {
  return createI18n(state.overview?.locale || "zh-Hans");
}

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function clearEphemeralSecrets() {
  state.revealedRecordId = "";
  state.revealedFields = null;
  state.revealedIncludesSensitive = false;
  state.pendingCopy = null;
  state.unlockPass = "";
  state.recordCache.clear();
  if (pendingCopyTimer) {
    clearTimeout(pendingCopyTimer);
    pendingCopyTimer = null;
  }
}

function exitSelectMode() {
  state.selectMode = false;
  state.selectRecordId = "";
  state.selectedFields = [];
}

function savedCopyPreference(templateId) {
  const pref = state.overview?.copy_preferences?.[templateId];
  return Array.isArray(pref) && pref.length > 0 ? pref : null;
}

function arraysEqual(a, b) {
  if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

function resolveOrderedSelection(allKeys, selectedSet, savedPref) {
  const out = [];
  const seen = new Set();
  if (Array.isArray(savedPref)) {
    for (const key of savedPref) {
      if (selectedSet.has(key) && !seen.has(key)) {
        out.push(key);
        seen.add(key);
      }
    }
  }
  for (const key of allKeys) {
    if (selectedSet.has(key) && !seen.has(key)) {
      out.push(key);
      seen.add(key);
    }
  }
  return out;
}

function addressTemplateFields() {
  const s = t();
  const tpl = (state.overview?.templates || []).find((item) => item.id === "address");
  if (tpl && Array.isArray(tpl.fields) && tpl.fields.length > 0) {
    return tpl.fields.map((f) => ({ key: f.key, label: f.label }));
  }
  return [
    { key: "recipient", label: s.addrFieldRecipient },
    { key: "phone", label: s.addrFieldPhone },
    { key: "province", label: s.addrFieldProvince },
    { key: "city", label: s.addrFieldCity },
    { key: "district", label: s.addrFieldDistrict },
    { key: "detail", label: s.addrFieldDetail },
    { key: "postal_code", label: s.addrFieldPostalCode },
    { key: "address_type", label: s.addrFieldAddressType },
  ];
}

function defaultSelectionForRecord(rec) {
  const existingKeys = (rec?.fields || []).map((f) => f.key);
  const existingSet = new Set(existingKeys);
  const saved = savedCopyPreference(rec?.template_id);
  if (saved) {
    const matched = saved.filter((k) => existingSet.has(k));
    if (matched.length > 0) return matched;
  }
  if (rec?.template_id === "address") {
    const delivery = ADDRESS_DEFAULT_COPY_FIELDS.filter((k) => existingSet.has(k));
    if (delivery.length > 0) return delivery;
  }
  return existingKeys.slice();
}

function templateLabel(templateId) {
  const list = state.overview?.templates || [];
  const found = list.find((item) => item.id === templateId);
  return found ? found.label : templateId;
}

function findTemplateSpec(overview, templateId) {
  return (overview?.templates || []).find((item) => item.id === templateId) || null;
}

function fieldSpecFor(overview, templateId, fieldKey) {
  const tpl = findTemplateSpec(overview, templateId);
  if (!tpl || !Array.isArray(tpl.fields)) return null;
  return tpl.fields.find((f) => f.key === fieldKey) || null;
}

function templateIconFor(overview, templateId) {
  return templateIconName(templateId, overview);
}

function levelShortLabel(level) {
  const s = t();
  if (level >= 3) return s.level3Short;
  if (level === 2) return s.level2Short;
  return s.level1Short;
}

function isMonoWidget(widget) {
  return widget === "number" || widget === "phone" || widget === "email" || widget === "date";
}

function parseSelectOptionsInput(raw) {
  const parts = String(raw || "").split(/[,，、]/);
  const out = [];
  const seen = new Set();
  for (const part of parts) {
    const clean = part.trim();
    if (clean && !seen.has(clean)) {
      seen.add(clean);
      out.push(clean);
    }
  }
  return out;
}

function nextCustomFieldKey(fields, seedSeq = 1) {
  const used = new Set((fields || []).map((f) => f.key));
  let n = Math.max(1, seedSeq);
  while (used.has(`f_${n}`)) n += 1;
  return { key: `f_${n}`, nextSeq: n + 1 };
}

function subjectTitle(subjectId) {
  const list = state.overview?.subjects || [];
  const found = list.find((item) => item.id === subjectId);
  return found ? found.title : "";
}

function parseEntryLines(text) {
  const lines = String(text || "").split("\n");
  const out = [];
  for (const raw of lines) {
    const line = raw.trim();
    if (!line) continue;
    const idx = line.search(/[:：]/);
    if (idx < 0) {
      out.push({ k: "•", v: line });
    } else {
      out.push({ k: line.slice(0, idx).trim(), v: line.slice(idx + 1).trim() });
    }
  }
  return out;
}

function myCardHeadline(overview) {
  const s = t();
  const card = overview?.my_card || {};
  const fields = Array.isArray(card.fields) ? card.fields : [];
  const byKey = new Map(fields.map((f) => [f.key, f]));
  return (
    byKey.get("display_name")?.display ||
    byKey.get("name")?.display ||
    (card.public_summary ? card.public_summary.split("·")[0].trim() : "") ||
    s.myCardTitle
  );
}

/* ============================================================
   Single Source of Truth for Record Counts & List Filtering
   ============================================================ */

function cardBackingIdSet(overview) {
  const card = overview?.my_card || {};
  const ids = new Set();
  if (card.identity_id) ids.add(card.identity_id);
  if (card.contact_id) ids.add(card.contact_id);
  return ids;
}

// Unified visible base set: subject-scoped records excluding my_card backing identity_id/contact_id.
// "All", every category pill, Pinned, Expiring, and the rendered list all derive 100% from this set.
function visibleBaseRecords(overview) {
  const records = overview?.records || [];
  const backing = cardBackingIdSet(overview);
  return records.filter((rec) => {
    if (backing.has(rec.id)) return false;
    if (state.subjectFilter && rec.subject_id !== state.subjectFilter) return false;
    return true;
  });
}

function expiryAlertMap(overview) {
  const map = new Map();
  for (const alert of overview?.expiry_alerts || []) {
    if (alert.record_id && !map.has(alert.record_id)) {
      map.set(alert.record_id, alert);
    }
  }
  return map;
}

function scopedExpiryAlerts(overview) {
  const alerts = overview?.expiry_alerts || [];
  if (!state.subjectFilter) return alerts;
  const visibleIds = new Set(visibleBaseRecords(overview).map((r) => r.id));
  return alerts.filter((a) => visibleIds.has(a.record_id));
}

function formatExpiryDays(alert) {
  const s = t();
  if (alert.days_left < 0) return s.expiryExpired(alert.days_left);
  if (alert.days_left === 0) return s.expiryToday;
  return s.expiryDays(alert.days_left);
}

function reconcileNavFilter(overview) {
  if (state.navFilter === "all") return;
  const base = visibleBaseRecords(overview);
  if (state.navFilter === "pinned") {
    if (!base.some((r) => r.pinned)) state.navFilter = "all";
    return;
  }
  if (state.navFilter === "expiring") {
    const alertMap = expiryAlertMap(overview);
    if (!base.some((r) => alertMap.has(r.id))) state.navFilter = "all";
    return;
  }
  if (!base.some((r) => r.template_id === state.navFilter)) {
    state.navFilter = "all";
  }
}

function filteredRecords() {
  const overview = state.overview;
  const base = visibleBaseRecords(overview);
  const alertMap = expiryAlertMap(overview);
  const q = state.search.trim().toLowerCase();

  return base.filter((rec) => {
    if (state.navFilter === "pinned" && !rec.pinned) return false;
    if (state.navFilter === "expiring" && !alertMap.has(rec.id)) return false;
    if (
      state.navFilter !== "all" &&
      state.navFilter !== "pinned" &&
      state.navFilter !== "expiring" &&
      rec.template_id !== state.navFilter
    ) {
      return false;
    }
    if (q) {
      const hay = [
        rec.title,
        rec.preview,
        templateLabel(rec.template_id),
        subjectTitle(rec.subject_id),
      ]
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    }
    return true;
  });
}

function orderedTemplates(overview) {
  const raw = overview?.templates || [];
  const byId = new Map(raw.map((item) => [item.id, item]));
  const out = [];
  for (const id of CATEGORY_ORDER) {
    if (byId.has(id)) {
      out.push(byId.get(id));
      byId.delete(id);
    }
  }
  for (const item of byId.values()) out.push(item);
  return out;
}

/* ============================================================
   Feedback, Clipboard & Protected Countdown
   ============================================================ */

function clearProtectedCountdown() {
  state.protectedCopy = null;
  if (protectedTicker) {
    clearInterval(protectedTicker);
    protectedTicker = null;
  }
}

function startProtectedCountdown(label, seconds = 60) {
  clearProtectedCountdown();
  const totalSeconds = Math.max(5, Number(seconds) || 60);
  state.protectedCopy = {
    label: label || "",
    totalSeconds,
    expiresAt: Date.now() + totalSeconds * 1000,
  };
  protectedTicker = setInterval(() => {
    if (!state.protectedCopy) {
      clearProtectedCountdown();
      return;
    }
    const left = Math.ceil((state.protectedCopy.expiresAt - Date.now()) / 1000);
    if (left <= 0) {
      clearProtectedCountdown();
      renderCanvasOnly();
      return;
    }
    const bars = document.querySelectorAll("[data-protected-countdown]");
    if (bars.length > 0) {
      const pct = Math.max(0, Math.min(100, (left / state.protectedCopy.totalSeconds) * 100));
      const text = t().protectedCopyTitle(state.protectedCopy.label, left);
      bars.forEach((bar) => {
        const titleEl = bar.querySelector("[data-pc-title]");
        const fillEl = bar.querySelector("[data-pc-fill]");
        if (titleEl) titleEl.textContent = text;
        if (fillEl) fillEl.style.width = `${pct}%`;
      });
    }
  }, 500);
  renderCanvasOnly();
}

function setPendingCopy(text, label) {
  state.pendingCopy = { text, label };
  if (pendingCopyTimer) clearTimeout(pendingCopyTimer);
  pendingCopyTimer = setTimeout(() => {
    state.pendingCopy = null;
    renderCanvasOnly();
  }, 15000);
  renderCanvasOnly();
}

function flashCopiedKey(key) {
  state.copiedKey = key;
  if (copiedResetTimer) clearTimeout(copiedResetTimer);
  copiedResetTimer = setTimeout(() => {
    state.copiedKey = "";
    renderListOnly();
    renderCanvasOnly();
  }, 1600);
  renderListOnly();
  renderCanvasOnly();
}

function showToast(message, isError = false) {
  if (!message) return;
  toastRoot.replaceChildren();
  const item = el("div", isError ? "pp-toast is-error" : "pp-toast");
  if (!isError) {
    item.appendChild(createIcon("check", 13));
  }
  item.appendChild(el("span", "", message));
  toastRoot.appendChild(item);
  requestAnimationFrame(() => item.classList.add("is-visible"));
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    item.classList.remove("is-visible");
  }, 2400);
}

function mapActionError(err) {
  const s = t();
  const code = err?.code || "";
  if (code === "conflict") return s.errConflict;
  if (code === "in_use") return s.errInUse;
  if (code === "locked") return s.errLocked;
  if (code === "too_large") return s.errTooLarge;
  if (code === "invalid_key") return s.lockedErrorWrong;
  if (code === "invalid" || code === "forbidden") return s.errInvalid;
  return err?.message || s.errGeneric;
}

// Synchronous click-path clipboard copy for known L1 or already-revealed L1/L2 values.
// Never call for L3 fields — L3 must always go through copy_sensitive.
function handleSyncPlaintextCopy(plaintext, feedbackKey, label) {
  const s = t();
  const copyPromise = copyText(plaintext);
  copyPromise.then((copyRes) => {
    if (copyRes.ok) {
      state.pendingCopy = null;
      flashCopiedKey(feedbackKey);
      showToast(s.copyToastOk);
    } else if (copyRes.needsGesture) {
      setPendingCopy(plaintext, label || s.btnCopy);
    } else {
      showToast(copyRes.error || s.errGeneric, true);
    }
  });
}

async function handleOrdinaryCopy(actionName, params, feedbackKey, label) {
  const s = t();
  try {
    const res = await invokeAction(actionName, params);
    const text = res?.data?.text;
    if (typeof text !== "string" || !text) {
      showToast(res?.toast || s.errGeneric, !res?.toast);
      return;
    }
    const copyRes = await copyText(text);
    if (copyRes.ok) {
      state.pendingCopy = null;
      flashCopiedKey(feedbackKey);
      showToast(res.toast || s.copyToastOk);
    } else if (copyRes.needsGesture) {
      setPendingCopy(text, label || s.btnCopy);
    } else {
      showToast(copyRes.error || s.errGeneric, true);
    }
  } catch (err) {
    if (err?.code === "sensitive") {
      await handleSensitiveCopy(params, feedbackKey, label);
      return;
    }
    if (err?.code === "locked") {
      await loadOverview();
    }
    showToast(mapActionError(err), true);
  }
}

async function handleSensitiveCopy(params, feedbackKey, label) {
  const s = t();
  try {
    const res = await invokeAction("copy_sensitive", params);
    flashCopiedKey(feedbackKey);
    startProtectedCountdown(res.label || label || s.appTitle, 60);
    showToast(res.toast || s.copySensitiveToastOk);
  } catch (err) {
    if (err?.code === "locked") {
      await loadOverview();
      showToast(s.errLocked, true);
      return;
    }
    if (err?.code === "too_large") {
      showToast(s.errTooLarge, true);
      return;
    }
    showToast(s.copySensitiveDeclined, true);
  }
}

function handleFieldCopy(rec, field, feedbackKey) {
  if (field.sensitive || field.level >= 3) {
    handleSensitiveCopy({ id: rec.id, field: field.key }, feedbackKey, field.label);
    return;
  }
  const cachedPlain =
    state.revealedRecordId === rec.id &&
    state.revealedFields &&
    typeof state.revealedFields[field.key] === "string"
      ? state.revealedFields[field.key]
      : null;
  const knownPlain = cachedPlain !== null ? cachedPlain : field.level === 1 && field.display ? field.display : null;
  if (knownPlain !== null && knownPlain !== "") {
    handleSyncPlaintextCopy(knownPlain, feedbackKey, field.label);
    return;
  }
  handleOrdinaryCopy("copy_field", { id: rec.id, field: field.key }, feedbackKey, field.label);
}

/* ============================================================
   Data Loading & Core Record Actions
   ============================================================ */

async function loadOverview(preferredRecordId = "") {
  const seq = ++loadSeq;
  try {
    const data = await queryOverview();
    if (seq !== loadSeq) return;
    state.overview = data;
    state.loading = false;
    state.loadError = "";
    state.recordCache.clear();

    const locale = data?.locale || "zh-Hans";
    document.title = createI18n(locale).appTitle;
    document.documentElement.lang = htmlLangForLocale(locale);

    if (data.status !== "ready") {
      clearEphemeralSecrets();
      clearProtectedCountdown();
      exitSelectMode();
      state.selectedId = "";
      state.record = null;
      state.editor = null;
      state.sheet = null;
      state.rightMode = "mycard";
      state.mobilePushed = false;
      render();
      return;
    }

    const records = data.records || [];
    const subjects = data.subjects || [];
    if (state.subjectFilter && !subjects.some((subj) => subj.id === state.subjectFilter)) {
      state.subjectFilter = "";
    }
    reconcileNavFilter(data);

    const backing = cardBackingIdSet(data);
    const nextId =
      preferredRecordId && !backing.has(preferredRecordId) && records.some((r) => r.id === preferredRecordId)
        ? preferredRecordId
        : state.selectedId && !backing.has(state.selectedId) && records.some((r) => r.id === state.selectedId)
          ? state.selectedId
          : "";

    state.selectedId = nextId;
    if (state.rightMode === "record" && !nextId) {
      state.rightMode = "mycard";
      state.record = null;
      state.mobilePushed = false;
    }
    if (state.selectMode && state.selectRecordId !== nextId) {
      exitSelectMode();
    }

    render();
    if (nextId && (state.rightMode === "record" || state.sheet?.kind === "sensitivity")) {
      await loadRecord(nextId, { keepReveal: true });
    }
  } catch (err) {
    if (seq !== loadSeq) return;
    state.loading = false;
    state.loadError = err?.message || "Failed to load Personal Profile";
    render();
  }
}

async function loadRecord(id, { keepReveal = false } = {}) {
  if (!id) return;
  const seq = ++recordSeq;
  if (!keepReveal && state.revealedRecordId !== id) {
    state.revealedRecordId = "";
    state.revealedFields = null;
    state.revealedIncludesSensitive = false;
  }
  state.recordLoading = true;
  renderCanvasOnly();
  try {
    const rec = await queryRecord(id);
    if (seq !== recordSeq) return;
    state.record = rec;
    state.recordCache.set(rec.id, rec);
    state.recordLoading = false;
    if (state.selectMode) {
      if (state.selectRecordId === rec.id) {
        const allKeys = (rec.fields || []).map((f) => f.key);
        const existingSet = new Set(allKeys);
        const nextSet = new Set(state.selectedFields.filter((k) => existingSet.has(k)));
        state.selectedFields = resolveOrderedSelection(allKeys, nextSet, savedCopyPreference(rec.template_id));
      } else {
        exitSelectMode();
      }
    }
    renderCanvasOnly();
    renderSheet();
  } catch (err) {
    if (seq !== recordSeq) return;
    state.recordLoading = false;
    if (err?.code === "locked") {
      await loadOverview();
      return;
    }
    showToast(mapActionError(err), true);
    renderCanvasOnly();
  }
}

async function selectRecord(id) {
  if (!id) return;
  if (state.selectedId !== id) {
    state.revealedRecordId = "";
    state.revealedFields = null;
    state.revealedIncludesSensitive = false;
    state.pendingCopy = null;
    exitSelectMode();
  }
  state.selectedId = id;
  state.rightMode = "record";
  state.editor = null;
  state.mobilePushed = true;

  if (state.recordCache.has(id)) {
    state.record = state.recordCache.get(id);
  } else if (state.record?.id !== id) {
    state.record = null;
  }
  render();
  await loadRecord(id);
}

function showMyCardView({ pushMobile = false } = {}) {
  state.rightMode = "mycard";
  state.selectedId = "";
  state.record = null;
  state.editor = null;
  state.revealedRecordId = "";
  state.revealedFields = null;
  state.revealedIncludesSensitive = false;
  exitSelectMode();
  state.mobilePushed = Boolean(pushMobile);
  render();
}

async function handleRevealToggle(rec) {
  const s = t();
  const isRevealed = state.revealedRecordId === rec.id && state.revealedFields;
  if (isRevealed && (rec.max_level < 3 || state.revealedIncludesSensitive)) {
    state.revealedRecordId = "";
    state.revealedFields = null;
    state.revealedIncludesSensitive = false;
    renderCanvasOnly();
    return;
  }
  const useSensitive = rec.max_level >= 3;
  try {
    const res = await invokeAction(useSensitive ? "reveal_sensitive" : "reveal_ordinary", { id: rec.id });
    const fields = res?.data?.fields;
    if (fields && typeof fields === "object") {
      state.revealedRecordId = rec.id;
      state.revealedFields = fields;
      state.revealedIncludesSensitive = useSensitive;
      renderCanvasOnly();
    }
  } catch (err) {
    if (err?.code === "locked") {
      await loadOverview();
      showToast(s.errLocked, true);
      return;
    }
    showToast(useSensitive ? s.revealDeclined : mapActionError(err), true);
  }
}

async function handleRowQuickCopy(rec) {
  const s = t();
  const feedbackKey = `row:${rec.id}`;
  const card = state.overview?.my_card || {};
  const label = rec.title || templateLabel(rec.template_id);

  if (card.address_id && card.address_id === rec.id) {
    const addrCopyFields =
      Array.isArray(card.address_copy_fields) && card.address_copy_fields.length > 0
        ? card.address_copy_fields
        : null;
    const params = addrCopyFields
      ? { id: rec.id, fields: addrCopyFields }
      : { id: rec.id, recipe: "delivery_full" };
    if (card.address_sensitive) {
      await handleSensitiveCopy(params, feedbackKey, label);
    } else {
      await handleOrdinaryCopy("copy_bundle", params, feedbackKey, label);
    }
    return;
  }

  try {
    let detail = state.recordCache.get(rec.id);
    if (!detail) {
      detail = await queryRecord(rec.id);
      state.recordCache.set(rec.id, detail);
    }
    const savedPref = savedCopyPreference(detail.template_id);
    if (savedPref) {
      const existing = new Set((detail.fields || []).map((f) => f.key));
      const matched = savedPref.filter((k) => existing.has(k));
      if (matched.length > 0) {
        const hasSensitive = (detail.fields || []).some((f) => matched.includes(f.key) && f.sensitive);
        const params = { id: detail.id, fields: matched };
        if (hasSensitive) {
          await handleSensitiveCopy(params, feedbackKey, label);
        } else {
          await handleOrdinaryCopy("copy_bundle", params, feedbackKey, label);
        }
        return;
      }
    }
    const primary = (detail.presets || [])[0];
    if (primary) {
      const params = { id: detail.id, recipe: primary.id };
      if (primary.sensitive) {
        await handleSensitiveCopy(params, feedbackKey, primary.label || label);
      } else {
        await handleOrdinaryCopy("copy_bundle", params, feedbackKey, primary.label || label);
      }
      return;
    }
    const fields = detail.fields || [];
    const targetField =
      fields.find(
        (f) =>
          f.key === "doc_number" ||
          f.key === "card_number" ||
          f.key === "plate_number" ||
          f.key === "policy_number" ||
          f.key === "member_number" ||
          f.key === "account_number"
      ) || fields[0];
    if (targetField) {
      const params = { id: detail.id, field: targetField.key };
      if (targetField.sensitive) {
        await handleSensitiveCopy(params, feedbackKey, targetField.label || label);
      } else {
        await handleOrdinaryCopy("copy_field", params, feedbackKey, targetField.label || label);
      }
      return;
    }
    showToast(s.errGeneric, true);
  } catch (err) {
    if (err?.code === "locked") {
      await loadOverview();
    }
    showToast(mapActionError(err), true);
  }
}

async function handleTogglePin(rec) {
  const s = t();
  try {
    const res = await invokeAction("save_record", {
      version: state.overview.version,
      id: rec.id,
      pinned: !rec.pinned,
    });
    showToast(res.toast || (rec.pinned ? s.btnUnpin : s.btnPin));
    await loadOverview(rec.id);
  } catch (err) {
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(rec.id);
    }
    showToast(mapActionError(err), true);
  }
}

async function handleDeleteRecord(rec) {
  const s = t();
  try {
    const res = await invokeAction("delete_record", {
      version: state.overview.version,
      id: rec.id,
    });
    clearEphemeralSecrets();
    exitSelectMode();
    state.sheet = null;
    if (state.selectedId === rec.id) {
      state.selectedId = "";
      state.record = null;
      state.rightMode = "mycard";
      state.mobilePushed = false;
    }
    showToast(res.toast || s.btnDelete);
    await loadOverview();
  } catch (err) {
    state.sheet = null;
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(state.selectedId);
    }
    showToast(mapActionError(err), true);
    renderSheet();
  }
}

async function handleSaveCopyPreference(templateId, fields, recordId = "") {
  const s = t();
  if (!state.overview || templateId === "custom" || !Array.isArray(fields) || fields.length === 0) return;
  state.busyAction = "save_copy_preference";
  renderCanvasOnly();
  try {
    const res = await invokeAction("save_copy_preference", {
      version: state.overview.version,
      template_id: templateId,
      fields,
    });
    state.busyAction = "";
    showToast(res.toast || s.copyPrefSaved);
    await loadOverview(recordId || state.selectedId);
  } catch (err) {
    state.busyAction = "";
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(recordId || state.selectedId);
    }
    showToast(mapActionError(err), true);
    renderCanvasOnly();
  }
}

async function handleResetCopyPreference(templateId, recordId = "") {
  const s = t();
  if (!state.overview || templateId === "custom") return;
  state.busyAction = "save_copy_preference";
  renderCanvasOnly();
  try {
    const res = await invokeAction("save_copy_preference", {
      version: state.overview.version,
      template_id: templateId,
      fields: [],
    });
    state.busyAction = "";
    showToast(res.toast || s.copyPrefReset);
    await loadOverview(recordId || state.selectedId);
    if (state.selectMode && state.record && state.record.template_id === templateId) {
      state.selectedFields = defaultSelectionForRecord(state.record);
      renderCanvasOnly();
    }
  } catch (err) {
    state.busyAction = "";
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(recordId || state.selectedId);
    }
    showToast(mapActionError(err), true);
    renderCanvasOnly();
  }
}

async function handleLockVault() {
  const s = t();
  try {
    const res = await invokeAction("lock", {});
    clearEphemeralSecrets();
    clearProtectedCountdown();
    exitSelectMode();
    state.selectedId = "";
    state.record = null;
    state.editor = null;
    state.sheet = null;
    state.rightMode = "mycard";
    state.mobilePushed = false;
    showToast(res.toast || s.btnLock);
    await loadOverview();
  } catch (err) {
    showToast(mapActionError(err), true);
  }
}

async function handleUnlockSubmit() {
  const s = t();
  const pass = state.unlockPass;
  if (!pass || !pass.trim()) {
    state.unlockError = s.lockedErrorEmpty;
    render();
    return;
  }
  state.busyAction = "unlock";
  state.unlockError = "";
  render();
  try {
    const res = await invokeAction("unlock", { passphrase: pass });
    state.unlockPass = "";
    state.busyAction = "";
    showToast(res.toast || s.appTitle);
    await loadOverview();
  } catch (err) {
    state.busyAction = "";
    state.unlockError = err?.code === "invalid_key" ? s.lockedErrorWrong : mapActionError(err);
    render();
  }
}

/* ============================================================
   Inline Editor Openers (My Card / Edit Record / New Record)
   ============================================================ */

function captureFocusedEditorControl() {
  const active = document.activeElement;
  if (!active) return null;
  const selector =
    active.dataset?.mycardField
      ? `[data-mycard-field="${active.dataset.mycardField}"]`
      : active.dataset?.fieldInput
        ? `[data-field-input="${active.dataset.fieldInput}"]`
        : active.dataset?.recordField
          ? `[data-record-field="${active.dataset.recordField}"]`
          : active.dataset?.ctField
            ? `[data-ct-field="${active.dataset.ctField}"]`
            : null;
  if (!selector) return null;
  return {
    selector,
    start: typeof active.selectionStart === "number" ? active.selectionStart : null,
    end: typeof active.selectionEnd === "number" ? active.selectionEnd : null,
  };
}

function restoreFocusedEditorControl(snap) {
  if (!snap) return;
  const node = document.querySelector(snap.selector);
  if (!node) return;
  node.focus({ preventScroll: true });
  if (snap.start !== null && typeof node.setSelectionRange === "function") {
    try {
      node.setSelectionRange(snap.start, snap.end ?? snap.start);
    } catch {
      // Ignore selection restoration errors on select/non-text inputs.
    }
  }
}

function cancelEditor() {
  const prev = state.editor?.returnMode || (state.selectedId ? "record" : "mycard");
  const prevPushed = Boolean(state.editor?.returnMobilePushed);
  state.editor = null;
  if (prev === "record" && state.selectedId) {
    state.rightMode = "record";
    state.mobilePushed = true;
  } else {
    state.rightMode = "mycard";
    state.mobilePushed = prevPushed;
  }
  render();
}

function openMyCardEditor() {
  const seq = ++editorSeq;
  const fields = state.overview?.my_card?.fields || [];
  const byKey = new Map(fields.map((f) => [f.key, f]));
  const initVal = (key) => {
    const f = byKey.get(key);
    return f && f.level === 1 ? f.display : "";
  };
  const initPlaceholder = (key) => {
    const f = byKey.get(key);
    return f ? f.display : "";
  };
  const savedAddrPref = savedCopyPreference("address");

  state.editor = {
    kind: "mycard",
    returnMode: state.rightMode === "record" && state.selectedId ? "record" : "mycard",
    returnMobilePushed: state.mobilePushed,
    loadingPlain: fields.some((f) => f.level >= 2),
    unlockingL3: false,
    saving: false,
    error: "",
    touched: {},
    loadedKeys: {
      display_name: byKey.get("display_name")?.level === 1,
    },
    sensitiveKeys: fields.filter((f) => f.level >= 3).map((f) => f.key),
    values: {
      name: initVal("name"),
      gender: initVal("gender"),
      display_name: initVal("display_name"),
      phone: initVal("phone"),
      email: initVal("email"),
    },
    placeholders: {
      name: initPlaceholder("name"),
      display_name: initPlaceholder("display_name"),
      phone: initPlaceholder("phone"),
      email: initPlaceholder("email"),
    },
    addrPrefInitial: savedAddrPref ? savedAddrPref.slice() : null,
    addrPrefSelected: savedAddrPref ? savedAddrPref.slice() : ADDRESS_DEFAULT_COPY_FIELDS.slice(),
    addrPrefResetToDefault: false,
  };
  state.rightMode = "edit-mycard";
  state.mobilePushed = true;
  render();

  if (fields.length > 0) {
    invokeAction("reveal_ordinary", { scope: "my_card" })
      .then((res) => {
        if (seq !== editorSeq || state.editor?.kind !== "mycard") return;
        const d = state.editor;
        const plain = res?.data?.fields || {};
        for (const [k, v] of Object.entries(plain)) {
          if (!d.touched[k]) {
            d.values[k] = v;
          }
          d.loadedKeys[k] = true;
        }
        d.sensitiveKeys = Array.isArray(res?.data?.sensitive_keys) ? res.data.sensitive_keys.slice() : [];
        d.loadingPlain = false;
        const focusSnap = captureFocusedEditorControl();
        renderCanvasOnly();
        restoreFocusedEditorControl(focusSnap);
      })
      .catch((err) => {
        if (seq !== editorSeq || state.editor?.kind !== "mycard") return;
        state.editor.loadingPlain = false;
        if (err?.code === "locked") {
          loadOverview();
          return;
        }
        renderCanvasOnly();
      });
  }
}

function openRecordEditor(rec) {
  if (!rec) return;
  const seq = ++editorSeq;
  const hasFullReveal =
    state.revealedRecordId === rec.id && state.revealedFields && state.revealedIncludesSensitive;
  const hasPartialReveal = state.revealedRecordId === rec.id && state.revealedFields;

  const values = {};
  const placeholders = {};
  const existingKeys = {};
  const loadedKeys = {};
  const sensitiveKeys = [];

  for (const f of rec.fields || []) {
    existingKeys[f.key] = true;
    if (hasFullReveal && typeof state.revealedFields[f.key] === "string") {
      values[f.key] = state.revealedFields[f.key];
      loadedKeys[f.key] = true;
    } else if (hasPartialReveal && f.level <= 2 && typeof state.revealedFields[f.key] === "string") {
      values[f.key] = state.revealedFields[f.key];
      loadedKeys[f.key] = true;
    } else if (f.level === 1) {
      values[f.key] = f.display;
      loadedKeys[f.key] = true;
    } else {
      values[f.key] = "";
      placeholders[f.key] = f.display;
      if (f.level >= 3) sensitiveKeys.push(f.key);
    }
  }

  const needsOrdinaryLoad = !hasFullReveal && (rec.fields || []).some((f) => f.level === 2 && !loadedKeys[f.key]);

  state.editor = {
    kind: "record",
    isEdit: true,
    step: "form",
    returnMode: "record",
    returnMobilePushed: true,
    recordId: rec.id,
    templateId: rec.template_id,
    subjectId: rec.subject_id,
    originalSubjectId: rec.subject_id,
    title: rec.title || "",
    titleTouched: false,
    pinned: Boolean(rec.pinned),
    pinnedInitial: Boolean(rec.pinned),
    moreOpen: false,
    values,
    placeholders,
    existingKeys,
    loadedKeys,
    sensitiveKeys,
    loadingPlain: needsOrdinaryLoad,
    unlockingL3: false,
    touched: {},
    cleared: {},
    saving: false,
    error: "",
  };
  state.rightMode = "edit-record";
  state.mobilePushed = true;
  render();

  if (!hasFullReveal) {
    invokeAction("reveal_ordinary", { id: rec.id })
      .then((res) => {
        if (seq !== editorSeq || state.editor?.kind !== "record" || state.editor.recordId !== rec.id) return;
        const d = state.editor;
        const plain = res?.data?.fields || {};
        for (const [k, v] of Object.entries(plain)) {
          if (!d.touched[k] && !d.cleared[k]) {
            d.values[k] = v;
          }
          d.loadedKeys[k] = true;
        }
        d.sensitiveKeys = Array.isArray(res?.data?.sensitive_keys) ? res.data.sensitive_keys.slice() : [];
        d.loadingPlain = false;
        const focusSnap = captureFocusedEditorControl();
        renderCanvasOnly();
        restoreFocusedEditorControl(focusSnap);
      })
      .catch((err) => {
        if (seq !== editorSeq || state.editor?.kind !== "record") return;
        state.editor.loadingPlain = false;
        if (err?.code === "locked") {
          loadOverview();
          return;
        }
        renderCanvasOnly();
      });
  }
}

function prefillNewRecordFromMyCard(editor, seq) {
  const tplId = editor.templateId;
  if (!["address", "bank_card", "document", "insurance"].includes(tplId)) return;
  const cardFields = state.overview?.my_card?.fields || [];
  if (cardFields.length === 0) return;

  invokeAction("reveal_ordinary", { scope: "my_card" })
    .then((res) => {
      if (seq !== editorSeq || state.editor !== editor || editor.isEdit || editor.step !== "form" || editor.templateId !== tplId) {
        return;
      }
      const plain = res?.data?.fields || {};
      let changed = false;
      const fill = (key, val) => {
        if (val && !editor.touched[key] && !editor.values[key]) {
          editor.values[key] = val;
          editor.touched[key] = true;
          changed = true;
        }
      };
      if (tplId === "address") {
        fill("recipient", plain.name);
        fill("phone", plain.phone);
      } else if (tplId === "bank_card" || tplId === "document") {
        fill("holder_name", plain.name);
      } else if (tplId === "insurance") {
        fill("insured_person", plain.name);
      }
      if (changed) {
        const focusSnap = captureFocusedEditorControl();
        renderCanvasOnly();
        restoreFocusedEditorControl(focusSnap);
      }
    })
    .catch(() => {
      // Ignore prefill errors; user can always enter fields manually.
    });
}

function openNewRecordEditor(initialTemplateId = "") {
  const seq = ++editorSeq;
  const templates = orderedTemplates(state.overview);
  const subjects = state.overview?.subjects || [];
  const defaultSubject =
    state.subjectFilter && subjects.some((s) => s.id === state.subjectFilter)
      ? state.subjectFilter
      : subjects.find((s) => s.id === "subj_self")?.id || subjects[0]?.id || "";
  const validInitial =
    initialTemplateId && templates.some((item) => item.id === initialTemplateId) ? initialTemplateId : "";

  state.editor = {
    kind: "record",
    isEdit: false,
    step: validInitial ? "form" : "pick",
    returnMode: state.selectedId ? "record" : "mycard",
    returnMobilePushed: state.mobilePushed,
    recordId: "",
    templateId: validInitial || templates[0]?.id || "document",
    subjectId: defaultSubject,
    originalSubjectId: defaultSubject,
    title: "",
    titleTouched: false,
    pinned: false,
    pinnedInitial: false,
    moreOpen: false,
    values: {},
    placeholders: {},
    existingKeys: {},
    loadedKeys: {},
    sensitiveKeys: [],
    loadingPlain: false,
    unlockingL3: false,
    touched: {},
    cleared: {},
    saving: false,
    error: "",
  };
  state.rightMode = "new-record";
  state.mobilePushed = true;
  render();
  if (validInitial) {
    prefillNewRecordFromMyCard(state.editor, seq);
  }
}

function openCustomTypeEditor(customType = null, returnToPicker = true) {
  ++editorSeq;
  const isEdit = Boolean(customType && customType.id);
  const prevReturnMode = state.editor?.returnMode || (state.selectedId ? "record" : "mycard");
  const prevReturnMobile =
    state.editor && "returnMobilePushed" in state.editor ? Boolean(state.editor.returnMobilePushed) : state.mobilePushed;

  let fields = [];
  let maxSeq = 0;
  if (isEdit && Array.isArray(customType.fields) && customType.fields.length > 0) {
    fields = customType.fields.map((f) => {
      const m = /^f_(\d+)$/.exec(f.key || "");
      if (m) maxSeq = Math.max(maxSeq, Number(m[1]));
      return {
        key: f.key,
        label: f.label || "",
        widget: f.widget || "text",
        optionsText: Array.isArray(f.options) ? f.options.join(", ") : "",
        expiry_alert: Boolean(f.expiry_alert),
        default_sensitivity: Number(f.default_sensitivity) || 2,
      };
    });
  } else {
    fields = [
      {
        key: "f_1",
        label: "",
        widget: "text",
        optionsText: "",
        expiry_alert: false,
        default_sensitivity: 2,
      },
    ];
    maxSeq = 1;
  }

  state.editor = {
    kind: "custom-type",
    isEdit,
    returnToPicker: Boolean(returnToPicker),
    returnMode: prevReturnMode,
    returnMobilePushed: prevReturnMobile,
    typeId: isEdit ? customType.id : "",
    name: isEdit ? customType.name || "" : "",
    description: isEdit ? customType.description || "" : "",
    icon: isEdit && customType.icon ? customType.icon : "folder",
    activePreset: "",
    fields,
    nextFieldSeq: maxSeq + 1,
    saving: false,
    error: "",
  };
  state.rightMode = "custom-type";
  state.mobilePushed = true;
  render();
}

async function handleDeleteCustomType(typeId) {
  const s = t();
  const returnToPicker = Boolean(state.editor?.returnToPicker);
  try {
    const res = await invokeAction("delete_custom_type", {
      version: state.overview.version,
      id: typeId,
    });
    state.sheet = null;
    if (state.navFilter === typeId) {
      state.navFilter = "all";
    }
    showToast(res.toast || s.customTypeDeleted);
    await loadOverview(state.selectedId);
    if (returnToPicker) {
      openNewRecordEditor("");
    } else {
      cancelEditor();
    }
  } catch (err) {
    state.sheet = null;
    const msg = err?.code === "in_use" ? s.customTypeErrInUse : mapActionError(err);
    if (state.editor?.kind === "custom-type") {
      state.editor.error = msg;
    }
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(state.selectedId);
    }
    showToast(msg, true);
    renderCanvasOnly();
    renderSheet();
  }
}

/* ============================================================
   Render: Banners, Skeleton & Gates
   ============================================================ */

function buildSkeleton() {
  const shell = el("div", "skel-shell");
  const top = el("div", "skel-topbar");
  const topL = el("div", "skel");
  topL.style.width = "180px";
  topL.style.height = "26px";
  const topR = el("div", "skel");
  topR.style.width = "260px";
  topR.style.height = "28px";
  top.append(topL, topR);

  const ws = el("div", "skel-workspace");
  const p1 = el("div", "skel-pane");
  for (const h of [52, 52, 52, 52]) {
    const b = el("div", "skel");
    b.style.height = `${h}px`;
    p1.appendChild(b);
  }
  const p2 = el("div", "skel-pane");
  p2.style.borderRight = "0";
  const card = el("div", "skel");
  card.style.height = "190px";
  card.style.maxWidth = "700px";
  card.style.margin = "20px auto 0";
  card.style.width = "100%";
  p2.appendChild(card);

  ws.append(p1, p2);
  shell.append(top, ws);
  return shell;
}

function buildLockedGate() {
  const s = t();
  const wrap = el("div", "gate-wrap");
  const card = el("section", "gate-card");

  const emblem = el("div", "gate-emblem");
  emblem.appendChild(createIcon("lock", 22));

  const title = el("h1", "gate-title", s.lockedTitle);
  const sub = el("p", "gate-sub", s.lockedSub);

  const group = el("div", "form-field");
  const label = el("label", "form-label", s.lockedPassLabel);
  label.htmlFor = "pp-unlock-input";

  const secretWrap = el("div", "secret-wrap");
  const input = document.createElement("input");
  input.id = "pp-unlock-input";
  input.className = "form-input";
  input.type = state.unlockVisible ? "text" : "password";
  input.autocomplete = "off";
  input.spellcheck = false;
  input.placeholder = s.lockedPassPlaceholder;
  input.value = state.unlockPass;
  input.addEventListener("input", (e) => {
    state.unlockPass = e.target.value;
    if (state.unlockError) state.unlockError = "";
  });
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      handleUnlockSubmit();
    }
  });

  const toggleBtn = el("button", "secret-toggle");
  toggleBtn.type = "button";
  toggleBtn.setAttribute("aria-label", state.unlockVisible ? s.btnHide : s.btnRevealPlain);
  toggleBtn.appendChild(createIcon(state.unlockVisible ? "eyeOff" : "eye", 15));
  toggleBtn.addEventListener("click", () => {
    state.unlockVisible = !state.unlockVisible;
    render();
  });

  secretWrap.append(input, toggleBtn);
  group.append(label, secretWrap);

  const unlockBtn = el("button", "btn btn-primary");
  unlockBtn.type = "button";
  unlockBtn.dataset.action = "unlock";
  unlockBtn.disabled = state.busyAction === "unlock";
  unlockBtn.style.height = "40px";
  unlockBtn.append(
    createIcon("unlock", 15),
    el("span", "", state.busyAction === "unlock" ? s.lockedUnlocking : s.lockedUnlockBtn)
  );
  unlockBtn.addEventListener("click", handleUnlockSubmit);

  card.append(emblem, title, sub);
  if (state.unlockError) card.append(el("div", "form-error-box", state.unlockError));
  card.append(group, unlockBtn, el("div", "gate-footer", s.lockedFooter));
  wrap.appendChild(card);
  return wrap;
}

function buildNeedsKeyGate() {
  const s = t();
  const wrap = el("div", "gate-wrap");
  const card = el("section", "gate-card");

  const emblem = el("div", "gate-emblem");
  emblem.appendChild(createIcon("key", 22));

  const list = el("ol", "gate-steps");
  for (const step of [s.needsKeyStep1, s.needsKeyStep2, s.needsKeyStep3]) {
    list.appendChild(el("li", "", step));
  }

  const retryBtn = el("button", "btn btn-primary");
  retryBtn.type = "button";
  retryBtn.style.height = "40px";
  retryBtn.append(createIcon("refresh", 15), el("span", "", s.btnRetry));
  retryBtn.addEventListener("click", () => {
    state.loading = true;
    render();
    loadOverview();
  });

  card.append(emblem, el("h1", "gate-title", s.needsKeyTitle), el("p", "gate-sub", s.needsKeySub), list, retryBtn);
  wrap.appendChild(card);
  return wrap;
}

function buildErrorGate() {
  const s = t();
  const wrap = el("div", "gate-wrap");
  const card = el("section", "gate-card");
  const emblem = el("div", "gate-emblem");
  emblem.appendChild(createIcon("alert", 22));
  const retryBtn = el("button", "btn btn-primary");
  retryBtn.type = "button";
  retryBtn.style.height = "40px";
  retryBtn.append(createIcon("refresh", 15), el("span", "", s.btnRetry));
  retryBtn.addEventListener("click", () => {
    state.loading = true;
    render();
    loadOverview();
  });
  card.append(emblem, el("h1", "gate-title", s.appTitle), el("p", "gate-sub", state.loadError || s.errGeneric), retryBtn);
  wrap.appendChild(card);
  return wrap;
}

function buildProtectedBanner() {
  if (!state.protectedCopy) return null;
  const s = t();
  const left = Math.max(0, Math.ceil((state.protectedCopy.expiresAt - Date.now()) / 1000));
  const pct = Math.max(0, Math.min(100, (left / state.protectedCopy.totalSeconds) * 100));

  const box = el("div", "protected-pill");
  box.dataset.protectedCountdown = "1";
  box.dataset.testid = "protected-countdown";

  const lead = el("div", "protected-pill-left");
  lead.appendChild(createIcon("lock", 13));
  const title = el("span", "tabular", s.protectedCopyTitle(state.protectedCopy.label, left));
  title.dataset.pcTitle = "1";
  lead.appendChild(title);

  const right = el("div", "protected-pill-right");
  const track = el("div", "protected-bar-track");
  const fill = el("div", "protected-bar-fill");
  fill.dataset.pcFill = "1";
  fill.style.width = `${pct}%`;
  track.appendChild(fill);

  const clearBtn = el("button", "btn btn-xs", s.protectedCopyClear);
  clearBtn.type = "button";
  clearBtn.addEventListener("click", () => {
    clearProtectedCountdown();
    renderCanvasOnly();
  });

  right.append(track, clearBtn);
  box.append(lead, right);
  return box;
}

function buildPendingCopyBanner() {
  if (!state.pendingCopy) return null;
  const s = t();
  const box = el("div", "protected-pill");
  box.dataset.testid = "pending-copy-banner";

  const lead = el("div", "protected-pill-left");
  lead.append(createIcon("copy", 13), el("span", "", `${s.pendingCopyTitle} · ${state.pendingCopy.label}`));

  const btn = el("button", "btn btn-primary btn-xs");
  btn.type = "button";
  btn.append(createIcon("copy", 12), el("span", "", s.pendingCopyAction));
  btn.addEventListener("click", () => {
    const payload = state.pendingCopy;
    if (!payload) return;
    copyText(payload.text).then((res) => {
      state.pendingCopy = null;
      if (res.ok) {
        showToast(s.copyToastOk);
      } else {
        showToast(s.errGeneric, true);
      }
      renderCanvasOnly();
    });
  });

  box.append(lead, btn);
  return box;
}

/* ============================================================
   Top Minimal Single-Row Toolbar
   ============================================================ */

function buildSubjectControl(overview) {
  const s = t();
  const subjects = overview.subjects || [];
  const wrap = el("div", "pp-subject-wrap");
  wrap.id = "pp-subject-control";

  if (subjects.length <= 1) {
    const onlyTitle = subjects[0]?.title || "";
    const btn = el("button", "pp-toolbar-icon-btn");
    btn.type = "button";
    btn.dataset.action = "open-subjects";
    btn.title = s.subjectManageTooltip(onlyTitle);
    btn.setAttribute("aria-label", btn.title);
    btn.appendChild(createIcon("users", 15));
    btn.addEventListener("click", openSubjectsSheet);
    wrap.appendChild(btn);
    return wrap;
  }

  const activeSubject = state.subjectFilter
    ? subjects.find((item) => item.id === state.subjectFilter)
    : null;
  const triggerText = activeSubject ? activeSubject.title : s.subjectAll;

  const trigger = el("button", activeSubject ? "pp-subject-trigger is-filtered" : "pp-subject-trigger");
  trigger.type = "button";
  trigger.dataset.testid = "subject-switcher";
  trigger.setAttribute("aria-expanded", state.subjectMenuOpen ? "true" : "false");
  trigger.append(
    createIcon(activeSubject?.kind === "organization" ? "building" : "users", 14),
    el("span", "pp-subject-trigger-text", triggerText),
    createIcon("chevronDown", 12)
  );
  trigger.addEventListener("click", (e) => {
    e.stopPropagation();
    state.subjectMenuOpen = !state.subjectMenuOpen;
    renderSubjectControlOnly();
  });
  wrap.appendChild(trigger);

  if (state.subjectMenuOpen) {
    const menu = el("div", "pp-subject-menu");
    menu.setAttribute("role", "menu");

    const allOpt = el("button", !state.subjectFilter ? "pp-subject-option is-active" : "pp-subject-option");
    allOpt.type = "button";
    allOpt.append(el("span", "", s.subjectAll), !state.subjectFilter ? createIcon("check", 13) : el("span"));
    allOpt.addEventListener("click", () => {
      state.subjectFilter = "";
      state.subjectMenuOpen = false;
      reconcileNavFilter(overview);
      render();
    });
    menu.appendChild(allOpt);

    for (const subj of subjects) {
      const isAct = state.subjectFilter === subj.id;
      const opt = el("button", isAct ? "pp-subject-option is-active" : "pp-subject-option");
      opt.type = "button";
      opt.append(el("span", "", subj.title), isAct ? createIcon("check", 13) : el("span"));
      opt.addEventListener("click", () => {
        state.subjectFilter = subj.id;
        state.subjectMenuOpen = false;
        reconcileNavFilter(overview);
        render();
      });
      menu.appendChild(opt);
    }

    menu.appendChild(el("div", "pp-subject-divider"));
    const manageOpt = el("button", "pp-subject-option");
    manageOpt.type = "button";
    manageOpt.dataset.action = "open-subjects";
    manageOpt.append(el("span", "", s.subjectManage), createIcon("sliders", 13));
    manageOpt.addEventListener("click", () => {
      state.subjectMenuOpen = false;
      openSubjectsSheet();
    });
    menu.appendChild(manageOpt);
    wrap.appendChild(menu);
  }

  return wrap;
}

function buildTopbar(overview) {
  const s = t();
  const bar = el("header", "pp-topbar");
  bar.dataset.testid = "topbar";

  // Left: Dynamic Minimal Filter Strip (100% derived from visibleBaseRecords)
  const filters = el("nav", "pp-topbar-filters");
  filters.dataset.testid = "filter-strip";
  filters.setAttribute("aria-label", s.listGroupDefault);

  const base = visibleBaseRecords(overview);
  const alertMap = expiryAlertMap(overview);
  const pinnedCount = base.filter((r) => r.pinned).length;
  const expiringRecs = base.filter((r) => alertMap.has(r.id));
  const hasExpired = expiringRecs.some((r) => (alertMap.get(r.id)?.days_left ?? 0) < 0);

  const addPill = ({ id, testKey, label, count, icon, tone, active }) => {
    const cls = ["pp-filter-pill"];
    if (tone) cls.push(tone);
    if (active) cls.push("is-active");
    const btn = el("button", cls.join(" "));
    btn.type = "button";
    btn.dataset.filter = testKey;
    btn.setAttribute("aria-pressed", active ? "true" : "false");
    if (icon) btn.appendChild(createIcon(icon, 12));
    btn.appendChild(el("span", "", label));
    btn.appendChild(el("span", "pp-filter-count", count));
    btn.addEventListener("click", () => {
      state.navFilter = id;
      render();
    });
    filters.appendChild(btn);
  };

  // Always show "All <N>"
  addPill({
    id: "all",
    testKey: "all",
    label: s.filterAllShort,
    count: base.length,
    active: state.navFilter === "all",
  });

  // Dynamically render ONLY categories that currently have count > 0
  for (const tpl of orderedTemplates(overview)) {
    const cnt = base.filter((r) => r.template_id === tpl.id).length;
    if (cnt > 0) {
      addPill({
        id: tpl.id,
        testKey: `cat:${tpl.id}`,
        label: tpl.label,
        count: cnt,
        active: state.navFilter === tpl.id,
      });
    }
  }

  // Conditional Pinned filter
  if (pinnedCount > 0) {
    addPill({
      id: "pinned",
      testKey: "pinned",
      label: s.filterPinnedShort,
      count: pinnedCount,
      icon: "pin",
      active: state.navFilter === "pinned",
    });
  }

  // Conditional Expiring alert filter
  if (expiringRecs.length > 0) {
    addPill({
      id: "expiring",
      testKey: "expiring",
      label: s.filterExpiringShort,
      count: expiringRecs.length,
      icon: "clock",
      tone: hasExpired ? "is-red" : "is-amber",
      active: state.navFilter === "expiring",
    });
  }

  // Right: Compact Actions (Search, Subject, Security, + New)
  const actions = el("div", "pp-topbar-actions");

  const searchBox = el("div", "pp-search-box");
  const sIcon = el("span", "pp-search-icon");
  sIcon.appendChild(createIcon("search", 13));

  const searchInput = document.createElement("input");
  searchInput.type = "search";
  searchInput.id = "pp-search-input";
  searchInput.className = "pp-search-input";
  searchInput.placeholder = s.searchPlaceholder;
  searchInput.value = state.search;
  searchInput.setAttribute("aria-label", s.searchPlaceholder);

  const kbd = el("span", "pp-search-kbd", "⌘K");
  kbd.id = "pp-search-kbd";
  kbd.hidden = Boolean(state.search);

  const clearBtn = el("button", "pp-search-clear");
  clearBtn.id = "pp-search-clear";
  clearBtn.type = "button";
  clearBtn.hidden = !state.search;
  clearBtn.setAttribute("aria-label", s.searchClear);
  clearBtn.appendChild(createIcon("x", 12));
  clearBtn.addEventListener("click", () => {
    state.search = "";
    searchInput.value = "";
    clearBtn.hidden = true;
    kbd.hidden = false;
    renderListOnly();
    searchInput.focus();
  });

  searchInput.addEventListener("input", (e) => {
    state.search = e.target.value;
    clearBtn.hidden = !state.search;
    kbd.hidden = Boolean(state.search);
    renderListOnly();
  });

  searchBox.append(sIcon, searchInput, kbd, clearBtn);
  actions.appendChild(searchBox);

  // Subject switcher / management button (NO avatar)
  actions.appendChild(buildSubjectControl(overview));

  // Compact security status trigger
  const isPass = overview.key_mode === "passphrase";
  const modeLabel = isPass
    ? s.modePassphrase
    : overview.key_mode === "host_secret"
      ? s.modeHostSecret
      : s.modeManualKey;

  const secBtn = el("button", "pp-toolbar-icon-btn");
  secBtn.type = "button";
  secBtn.dataset.action = "open-security";
  secBtn.title = s.securityTooltip(modeLabel);
  secBtn.setAttribute("aria-label", secBtn.title);
  secBtn.appendChild(createIcon(isPass ? "shieldCheck" : "shield", 15));
  secBtn.appendChild(el("span", "pp-sec-status-dot"));
  secBtn.addEventListener("click", openSecuritySheet);
  actions.appendChild(secBtn);

  if (isPass) {
    const lockBtn = el("button", "pp-toolbar-icon-btn");
    lockBtn.type = "button";
    lockBtn.dataset.action = "lock-vault";
    lockBtn.title = s.btnLock;
    lockBtn.setAttribute("aria-label", s.btnLock);
    lockBtn.appendChild(createIcon("lock", 15));
    lockBtn.addEventListener("click", handleLockVault);
    actions.appendChild(lockBtn);
  }

  // Prominent monochrome "+ New" pill
  const newBtn = el("button", "pp-new-pill");
  newBtn.type = "button";
  newBtn.dataset.action = "new-record";
  newBtn.append(createIcon("plus", 14), el("span", "", s.btnNew));
  newBtn.addEventListener("click", () => {
    const presetTpl =
      state.navFilter !== "all" && state.navFilter !== "pinned" && state.navFilter !== "expiring"
        ? state.navFilter
        : "";
    openNewRecordEditor(presetTpl);
  });
  actions.appendChild(newBtn);

  bar.append(filters, actions);
  return bar;
}

/* ============================================================
   Left Pane: Fixed My Card Anchor + Record List
   ============================================================ */

function activeListHeading(overview) {
  const s = t();
  if (state.search.trim()) return s.listSearchResult;
  if (state.navFilter === "all") return s.listGroupDefault;
  if (state.navFilter === "pinned") return s.filterPinnedShort;
  if (state.navFilter === "expiring") return s.filterExpiringShort;
  return templateLabel(state.navFilter);
}

function buildMyCardAnchor(overview) {
  const s = t();
  const wrap = el("div", "pp-mycard-anchor-wrap");
  const isSelected = state.rightMode === "mycard" || state.rightMode === "edit-mycard";
  const btn = el("button", isSelected ? "pp-mycard-anchor is-selected" : "pp-mycard-anchor");
  btn.type = "button";
  btn.dataset.testid = "my-card-anchor";
  btn.setAttribute("aria-current", isSelected ? "page" : "false");

  const left = el("div", "pp-item-left");
  const chip = el("span", "icon-chip");
  chip.appendChild(createIcon("card", 16));

  const textCol = el("div", "pp-item-text");
  textCol.append(
    el("span", "pp-item-title", myCardHeadline(overview)),
    el("span", "pp-item-sub", s.myCardRowSub)
  );
  left.append(chip, textCol);

  const chev = el("span", "pp-mycard-anchor-chevron");
  chev.appendChild(createIcon("chevronRight", 14));

  btn.append(left, chev);
  btn.addEventListener("click", () => {
    showMyCardView({ pushMobile: window.innerWidth < 760 });
  });
  wrap.appendChild(btn);
  return wrap;
}

function buildListColumn(overview) {
  const col = el("section", "pp-list-col");
  col.dataset.testid = "item-list-col";

  col.appendChild(buildMyCardAnchor(overview));

  const listContainer = el("div", "pp-list-dynamic");
  listContainer.id = "pp-list-dynamic";
  populateListDynamic(listContainer, overview);
  col.appendChild(listContainer);

  return col;
}

function populateListDynamic(container, overview) {
  const prevScroll = container.querySelector(".pp-list-scroll")?.scrollTop || 0;
  container.replaceChildren();

  const s = t();
  const visible = filteredRecords();
  const alertMap = expiryAlertMap(overview);
  const showSubject = !state.subjectFilter && (overview.subjects || []).length > 1;
  const hasFilter = state.navFilter !== "all" || Boolean(state.subjectFilter) || Boolean(state.search.trim());

  // Quiet section eyebrow
  const head = el("div", "pp-list-section-head");
  const title = el("span", "pp-list-section-title tabular", `${activeListHeading(overview)} · ${visible.length}`);
  head.appendChild(title);

  if (hasFilter) {
    const clearLink = el("button", "pp-list-clear-link", s.filterClear);
    clearLink.type = "button";
    clearLink.addEventListener("click", () => {
      state.navFilter = "all";
      state.subjectFilter = "";
      state.search = "";
      render();
    });
    head.appendChild(clearLink);
  }
  container.appendChild(head);

  const scroll = el("div", "pp-list-scroll");
  scroll.dataset.testid = "record-list";

  if (visible.length > 0) {
    for (const rec of visible) {
      const selected =
        state.selectedId === rec.id && (state.rightMode === "record" || state.rightMode === "edit-record");
      const row = el("div", selected ? "pp-item-row is-selected" : "pp-item-row");
      row.dataset.recordId = rec.id;
      row.setAttribute("role", "button");
      row.tabIndex = 0;

      const left = el("div", "pp-item-left");
      const iconChip = el("span", "icon-chip");
      iconChip.appendChild(createIcon(templateIconFor(overview, rec.template_id), 16));

      const textCol = el("div", "pp-item-text");
      const titleRow = el("div", "pp-item-title-row");
      titleRow.appendChild(el("span", "pp-item-title", rec.title || templateLabel(rec.template_id)));

      const recAlert = alertMap.get(rec.id);
      if (recAlert) {
        const tag = el("span", recAlert.days_left < 0 ? "status-tag is-red tabular" : "status-tag is-amber tabular");
        tag.appendChild(el("span", "", s.expiryShortDays(recAlert.days_left)));
        titleRow.appendChild(tag);
      }

      const subParts = [];
      if (rec.preview) subParts.push(rec.preview);
      else subParts.push(templateLabel(rec.template_id));
      if (showSubject) {
        const st = subjectTitle(rec.subject_id);
        if (st) subParts.push(st);
      }
      const subRow = el("div", "pp-item-sub mono", subParts.join(" · "));

      textCol.append(titleRow, subRow);
      left.append(iconChip, textCol);

      const right = el("div", "pp-item-right");
      if (rec.pinned) {
        const p = el("span", "pp-item-pin");
        p.appendChild(createIcon("pin", 12));
        right.appendChild(p);
      }
      if (rec.max_level === 3) {
        const l = el("span", "pp-item-l3");
        l.title = s.badgeL3;
        l.appendChild(createIcon("lock", 12));
        right.appendChild(l);
      }

      const copyKey = `row:${rec.id}`;
      const isCopied = state.copiedKey === copyKey;
      const copyBtn = el("button", isCopied ? "pp-item-copy-btn is-copied" : "pp-item-copy-btn");
      copyBtn.type = "button";
      copyBtn.dataset.action = "row-quick-copy";
      copyBtn.title = s.rowQuickCopy[rec.template_id] || s.rowQuickCopy.default;
      copyBtn.setAttribute("aria-label", copyBtn.title);
      copyBtn.appendChild(createIcon(isCopied ? "check" : "copy", 13));
      copyBtn.addEventListener("click", (e) => {
        e.stopPropagation();
        handleRowQuickCopy(rec);
      });
      right.appendChild(copyBtn);

      row.append(left, right);
      row.addEventListener("click", () => selectRecord(rec.id));
      row.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          selectRecord(rec.id);
        }
      });
      scroll.appendChild(row);
    }
  } else {
    // Restrained zero-jump empty state: single quiet line + single lightweight action
    const empty = el("div", "pp-list-empty");
    const q = state.search.trim();
    const isEmptyVault = visibleBaseRecords(overview).length === 0 && !q && state.navFilter === "all";
    const msg = q ? s.emptySearchTitle(q) : isEmptyVault ? s.emptyVaultHint : s.emptyFilterHint;
    empty.appendChild(el("p", "pp-list-empty-text", msg));

    if (q) {
      const clearBtn = el("button", "btn btn-soft btn-sm", s.searchClear);
      clearBtn.type = "button";
      clearBtn.addEventListener("click", () => {
        state.search = "";
        const inp = document.getElementById("pp-search-input");
        const kbd = document.getElementById("pp-search-kbd");
        const clr = document.getElementById("pp-search-clear");
        if (inp) inp.value = "";
        if (kbd) kbd.hidden = false;
        if (clr) clr.hidden = true;
        renderListOnly();
      });
      empty.appendChild(clearBtn);
    } else {
      const addBtn = el("button", "btn btn-soft btn-sm");
      addBtn.type = "button";
      addBtn.dataset.action = "empty-add-record";
      addBtn.append(createIcon("plus", 13), el("span", "", s.btnAddRecord));
      addBtn.addEventListener("click", () => {
        const presetTpl =
          state.navFilter !== "all" && state.navFilter !== "pinned" && state.navFilter !== "expiring"
            ? state.navFilter
            : "";
        openNewRecordEditor(presetTpl);
      });
      empty.appendChild(addBtn);
    }
    scroll.appendChild(empty);
  }

  container.appendChild(scroll);
  if (prevScroll > 0) scroll.scrollTop = prevScroll;
}

/* ============================================================
   Right Main Canvas (My Card / Record Detail / Inline Edit)
   ============================================================ */

function buildTitaniumMyCard(overview) {
  const s = t();
  const card = overview.my_card || {};
  const fields = Array.isArray(card.fields) ? card.fields : [];
  const fieldByKey = new Map(fields.map((f) => [f.key, f]));
  const hasCardData = Boolean(card.public_summary || fields.length > 0 || card.address_id);

  const phoneField = fieldByKey.get("phone");
  const emailField = fieldByKey.get("email");
  const headline = hasCardData ? myCardHeadline(overview) : s.myCardEmptyTitle;

  const section = el("section", "ti-card");
  section.dataset.testid = "my-card";

  // Top Row — Strictly NO avatar
  const top = el("div", "ti-card-top");
  const ident = el("div", "ti-card-ident");
  ident.append(
    el("div", "ti-card-eyebrow", s.myCardEyebrow),
    el("h2", "ti-card-name", headline)
  );
  if (!hasCardData) {
    ident.appendChild(el("p", "ti-card-desc", s.myCardEmptyDesc));
  }

  const editBtn = el("button", hasCardData ? "btn btn-soft btn-sm" : "btn btn-primary btn-sm");
  editBtn.type = "button";
  editBtn.dataset.action = "edit-mycard";
  editBtn.append(createIcon("edit", 13), el("span", "", hasCardData ? s.myCardEditFull : s.myCardSetupBtn));
  editBtn.addEventListener("click", () => openMyCardEditor());

  top.append(ident, editBtn);
  section.appendChild(top);

  // Flush 3-Column Tactile Quick-Copy Grid
  const grid = el("div", "ti-card-grid");

  const buildSlot = ({ pillId, label, value, sensitive, tooltip, emptyText, onCopy, onEmpty }) => {
    const isEmpty = !value;
    const isCopied = !isEmpty && state.copiedKey === pillId;
    const cell = el("button", isCopied ? "ti-cell is-copied" : "ti-cell");
    cell.type = "button";
    if (!isEmpty && pillId) cell.dataset.copyPill = pillId;
    if (tooltip) cell.title = tooltip;

    const kRow = el("span", "ti-cell-k");
    kRow.appendChild(el("span", "ti-cell-k-label", label));

    const hint = el("span", "ti-cell-hint");
    if (isEmpty) {
      hint.textContent = s.btnAddInline;
    } else if (isCopied) {
      hint.append(createIcon("check", 12), el("span", "", s.btnCopied));
    } else {
      hint.append(
        createIcon(sensitive ? "lock" : "copy", 12),
        el("span", "", sensitive ? s.btnCopySensitive : s.btnCopy)
      );
    }
    kRow.appendChild(hint);

    const vRow = el("span", isEmpty ? "ti-cell-v is-muted" : "ti-cell-v mono", isEmpty ? emptyText : value);
    cell.append(kRow, vRow);
    cell.addEventListener("click", isEmpty ? onEmpty : onCopy);
    return cell;
  };

  // Slot 1: Phone
  grid.appendChild(
    buildSlot({
      pillId: "card-phone",
      label: phoneField?.label || s.fieldPhone,
      value: card.contact_id && phoneField ? phoneField.display : "",
      sensitive: Boolean(phoneField?.sensitive),
      emptyText: s.myCardPhoneEmpty,
      onCopy: () => {
        if (phoneField.sensitive || phoneField.level >= 3) {
          handleSensitiveCopy({ id: card.contact_id, field: "phone" }, "card-phone", phoneField.label || s.fieldPhone);
        } else if (phoneField.level === 1 && phoneField.display) {
          handleSyncPlaintextCopy(phoneField.display, "card-phone", phoneField.label || s.fieldPhone);
        } else {
          handleOrdinaryCopy("copy_field", { id: card.contact_id, field: "phone" }, "card-phone", phoneField.label || s.fieldPhone);
        }
      },
      onEmpty: () => openMyCardEditor(),
    })
  );

  // Slot 2: Email
  grid.appendChild(
    buildSlot({
      pillId: "card-email",
      label: emailField?.label || s.fieldEmail,
      value: card.contact_id && emailField ? emailField.display : "",
      sensitive: Boolean(emailField?.sensitive),
      emptyText: s.myCardEmailEmpty,
      onCopy: () => {
        if (emailField.sensitive || emailField.level >= 3) {
          handleSensitiveCopy({ id: card.contact_id, field: "email" }, "card-email", emailField.label || s.fieldEmail);
        } else if (emailField.level === 1 && emailField.display) {
          handleSyncPlaintextCopy(emailField.display, "card-email", emailField.label || s.fieldEmail);
        } else {
          handleOrdinaryCopy("copy_field", { id: card.contact_id, field: "email" }, "card-email", emailField.label || s.fieldEmail);
        }
      },
      onEmpty: () => openMyCardEditor(),
    })
  );

  // Slot 3: Default Shipping Address
  const addrSummary = card.address_id ? (overview.records || []).find((r) => r.id === card.address_id) : null;
  const addrCopyFields =
    Array.isArray(card.address_copy_fields) && card.address_copy_fields.length > 0
      ? card.address_copy_fields
      : null;
  const addrParams = card.address_id
    ? addrCopyFields
      ? { id: card.address_id, fields: addrCopyFields }
      : { id: card.address_id, recipe: "delivery_full" }
    : null;
  const addrSensitive = Boolean(card.address_sensitive);
  const addrSpecsByKey = new Map(addressTemplateFields().map((f) => [f.key, f.label]));
  const effectiveKeys = addrCopyFields || ADDRESS_DEFAULT_COPY_FIELDS;
  const tooltipLabels = effectiveKeys.map((k) => addrSpecsByKey.get(k) || k);

  grid.appendChild(
    buildSlot({
      pillId: "card-address",
      label: card.address_id ? s.myCardAddressSlotLabel(effectiveKeys.length) : s.myCardAddressBtn,
      value: card.address_id ? addrSummary?.title || addrSummary?.preview || s.myCardAddressBtn : "",
      sensitive: addrSensitive,
      tooltip: card.address_id ? s.myCardAddressTooltip(tooltipLabels) : "",
      emptyText: s.myCardAddressEmpty,
      onCopy: () =>
        addrSensitive
          ? handleSensitiveCopy(addrParams, "card-address", s.myCardAddressBtn)
          : handleOrdinaryCopy("copy_bundle", addrParams, "card-address", s.myCardAddressBtn),
      onEmpty: () => openNewRecordEditor("address"),
    })
  );

  section.appendChild(grid);
  return section;
}

function buildMyCardCanvas(overview) {
  const s = t();
  const inner = el("div", "pp-canvas-inner is-mycard");

  const protectedBanner = buildProtectedBanner();
  if (protectedBanner) inner.appendChild(protectedBanner);
  const pendingBanner = buildPendingCopyBanner();
  if (pendingBanner) inner.appendChild(pendingBanner);

  // Pure Titanium My Card
  inner.appendChild(buildTitaniumMyCard(overview));

  // Optional compact Expiry Alert Strip (ONLY when expiring documents exist)
  const alerts = scopedExpiryAlerts(overview);
  if (alerts.length > 0) {
    const hasExpired = alerts.some((a) => a.days_left < 0);
    const card = el("section", "pp-expiry-card");
    card.dataset.testid = "expiry-strip";

    const head = el("div", hasExpired ? "pp-expiry-head is-red" : "pp-expiry-head");
    const headLead = el("span", "pp-expiry-head-lead");
    headLead.append(createIcon("clock", 12), el("span", "", s.expiryAlertTitle));
    head.append(headLead, el("span", "tabular", alerts.length));
    card.appendChild(head);

    for (const alert of alerts) {
      const row = el("button", "pp-expiry-row");
      row.type = "button";
      const lead = el("div", "pp-expiry-lead");
      const chip = el("span", "icon-chip sm");
      chip.appendChild(createIcon(templateIconFor(overview, alert.template_id), 14));
      const matchedRec = (overview.records || []).find((r) => r.id === alert.record_id);
      const alertHeadline = alert.doc_type
        ? alert.doc_type
        : matchedRec?.title && alert.title && matchedRec.title !== alert.title
          ? `${matchedRec.title} · ${alert.title}`
          : matchedRec?.title || alert.title || templateLabel(alert.template_id);
      const textWrap = el("div", "");
      textWrap.append(
        el("div", "pp-expiry-name", alertHeadline),
        el("div", "pp-expiry-date mono", alert.expiry_date || "")
      );
      lead.append(chip, textWrap);

      const tag = el("span", alert.days_left < 0 ? "status-tag is-red tabular" : "status-tag is-amber tabular");
      tag.append(el("span", "", formatExpiryDays(alert)));
      row.append(lead, tag);
      row.addEventListener("click", () => selectRecord(alert.record_id));
      card.appendChild(row);
    }
    inner.appendChild(card);
  }

  // Quiet single-line privacy footnote
  const foot = el("p", "pp-canvas-footnote");
  foot.append(createIcon("lock", 11), el("span", "", s.myCardFootnote));
  inner.appendChild(foot);

  return inner;
}

function buildRecordDetailCanvas(overview) {
  const s = t();
  const inner = el("div", "pp-canvas-inner");
  inner.dataset.testid = "record-detail";

  const protectedBanner = buildProtectedBanner();
  if (protectedBanner) inner.appendChild(protectedBanner);
  const pendingBanner = buildPendingCopyBanner();
  if (pendingBanner) inner.appendChild(pendingBanner);

  const rec = state.record && state.record.id === state.selectedId ? state.record : null;
  if (!rec) {
    const sk1 = el("div", "skel");
    sk1.style.height = "52px";
    const sk2 = el("div", "skel");
    sk2.style.height = "260px";
    inner.append(sk1, sk2);
    return { inner, dock: null };
  }

  const alertMap = expiryAlertMap(overview);
  const recAlert = alertMap.get(rec.id);

  // Document-Level Header
  const head = el("header", "pp-detail-head");
  const ident = el("div", "pp-detail-ident");
  const iconBox = el("span", "icon-chip lg");
  iconBox.appendChild(createIcon(templateIconFor(overview, rec.template_id), 20));

  const titleCol = el("div", "pp-detail-title-col");
  titleCol.appendChild(el("h2", "pp-detail-title", rec.title || templateLabel(rec.template_id)));

  const meta = el("div", "pp-detail-meta");
  const metaLabel = [templateLabel(rec.template_id)];
  if (rec.subject?.title) metaLabel.push(rec.subject.title);
  meta.appendChild(el("span", "", metaLabel.join(" · ")));

  const lvlTag = el("span", "status-tag");
  if (rec.max_level >= 3) {
    lvlTag.append(createIcon("lock", 11), el("span", "", s.badgeL3));
  } else if (rec.max_level === 2) {
    lvlTag.append(createIcon("shield", 11), el("span", "", s.badgeL2));
  } else {
    lvlTag.appendChild(el("span", "", s.badgeL1));
  }
  meta.appendChild(lvlTag);

  if (recAlert) {
    const expTag = el("span", recAlert.days_left < 0 ? "status-tag is-red tabular" : "status-tag is-amber tabular");
    expTag.append(createIcon("clock", 11), el("span", "", formatExpiryDays(recAlert)));
    meta.appendChild(expTag);
  }
  titleCol.appendChild(meta);
  ident.append(iconBox, titleCol);

  const toolbar = el("div", "pp-detail-toolbar");

  const pinBtn = el("button", rec.pinned ? "btn btn-soft btn-icon is-pinned" : "btn btn-ghost btn-icon");
  pinBtn.type = "button";
  pinBtn.title = rec.pinned ? s.btnUnpin : s.btnPin;
  pinBtn.setAttribute("aria-label", pinBtn.title);
  pinBtn.dataset.action = "toggle-pin";
  pinBtn.appendChild(createIcon("pin", 15));
  pinBtn.addEventListener("click", () => handleTogglePin(rec));

  const editBtn = el("button", "btn btn-sm");
  editBtn.type = "button";
  editBtn.dataset.action = "edit-record";
  editBtn.append(createIcon("edit", 13), el("span", "", s.btnEdit));
  editBtn.addEventListener("click", () => openRecordEditor(rec));

  const sensBtn = el("button", "btn btn-ghost btn-sm");
  sensBtn.type = "button";
  sensBtn.dataset.action = "open-sensitivity";
  sensBtn.append(createIcon("sliders", 13), el("span", "", s.btnSensitivity));
  sensBtn.addEventListener("click", () => openSensitivitySheet(rec));

  const delBtn = el("button", "btn btn-danger btn-icon");
  delBtn.type = "button";
  delBtn.title = s.btnDelete;
  delBtn.setAttribute("aria-label", s.btnDelete);
  delBtn.dataset.action = "delete-record";
  delBtn.appendChild(createIcon("trash", 15));
  delBtn.addEventListener("click", () => openDeleteConfirmSheet(rec));

  toolbar.append(pinBtn, editBtn, sensBtn, delBtn);
  head.append(ident, toolbar);
  inner.appendChild(head);

  // Smart Copy Presets Bar (only when presets exist)
  const recFields = rec.fields || [];
  const presets = rec.presets || [];
  const inSelectMode = state.selectMode && state.selectRecordId === rec.id && recFields.length > 0;

  if (presets.length > 0 && recFields.length > 1) {
    const smartBar = el("div", "pp-smart-bar");
    const presetRow = el("div", "pp-presets-row");
    for (const preset of presets) {
      const key = `preset:${rec.id}:${preset.id}`;
      const copied = state.copiedKey === key;
      const btn = el("button", copied ? "btn btn-soft btn-sm is-copied" : "btn btn-soft btn-sm");
      btn.type = "button";
      btn.dataset.presetId = preset.id;
      btn.append(
        createIcon(copied ? "check" : preset.sensitive ? "lock" : "copy", 12),
        el("span", "", copied ? s.btnCopied : preset.label)
      );
      btn.addEventListener("click", () => {
        if (preset.sensitive) {
          handleSensitiveCopy({ id: rec.id, recipe: preset.id }, key, preset.label);
        } else {
          handleOrdinaryCopy("copy_bundle", { id: rec.id, recipe: preset.id }, key, preset.label);
        }
      });
      presetRow.appendChild(btn);
    }
    smartBar.appendChild(presetRow);
    inner.appendChild(smartBar);
  }

  // Grouped Fields Table (macOS Passwords style)
  const fieldsSec = el("section", "");
  const revealed = state.revealedRecordId === rec.id && state.revealedFields ? state.revealedFields : null;
  const hasMaskedFields = recFields.some((f) => f.level >= 2);
  const savedPref = savedCopyPreference(rec.template_id);
  const canPersistPref = rec.template_id !== "custom";

  const gHead = el("div", "pp-group-head");
  const gLabel = el("span", "pp-group-label");
  gLabel.appendChild(el("span", "", s.fieldsTitle));
  if (canPersistPref && savedPref) {
    gLabel.appendChild(el("span", "status-tag", s.copyPrefSavedTag));
  }
  gHead.appendChild(gLabel);

  const gActs = el("div", "pp-group-actions");
  if (recFields.length > 1) {
    const selToggle = el("button", inSelectMode ? "btn btn-xs btn-primary" : "btn btn-xs btn-ghost");
    selToggle.type = "button";
    selToggle.dataset.action = "toggle-select-mode";
    selToggle.setAttribute("aria-pressed", inSelectMode ? "true" : "false");
    selToggle.append(createIcon("listChecks", 12), el("span", "", inSelectMode ? s.btnSelectDone : s.btnSelectCopy));
    selToggle.addEventListener("click", () => {
      if (state.selectMode && state.selectRecordId === rec.id) {
        exitSelectMode();
      } else {
        state.selectMode = true;
        state.selectRecordId = rec.id;
        state.selectedFields = defaultSelectionForRecord(rec);
      }
      renderCanvasOnly();
    });
    gActs.appendChild(selToggle);
  }
  if (hasMaskedFields) {
    const revBtn = el("button", "btn btn-xs");
    revBtn.type = "button";
    revBtn.dataset.action = "toggle-reveal";
    const showHide = Boolean(revealed && (rec.max_level < 3 || state.revealedIncludesSensitive));
    revBtn.append(
      createIcon(showHide ? "eyeOff" : rec.max_level >= 3 ? "lock" : "eye", 12),
      el("span", "", showHide ? s.btnHide : rec.max_level >= 3 ? s.btnReveal : s.btnRevealPlain)
    );
    revBtn.addEventListener("click", () => handleRevealToggle(rec));
    gActs.appendChild(revBtn);
  }
  gHead.appendChild(gActs);
  fieldsSec.appendChild(gHead);

  const groupCard = el("div", "pp-group-card");
  if (revealed) {
    const strip = el("div", "pp-reveal-strip");
    const sLeft = el("div", "pp-reveal-strip-left");
    sLeft.append(
      createIcon("eye", 13),
      el("span", "", rec.max_level >= 3 && !state.revealedIncludesSensitive ? s.revealPartialNotice : s.revealNotice)
    );
    strip.appendChild(sLeft);
    groupCard.appendChild(strip);
  }

  const selectedSet = inSelectMode ? new Set(state.selectedFields) : null;
  const allFieldKeys = recFields.map((f) => f.key);
  const orderedSelected = inSelectMode ? resolveOrderedSelection(allFieldKeys, selectedSet, savedPref) : [];

  for (const field of recFields) {
    const plainText = revealed && typeof revealed[field.key] === "string" ? revealed[field.key] : null;
    const displayVal = plainText !== null ? plainText : field.display;
    const spec = fieldSpecFor(overview, rec.template_id, field.key);
    const isMono = MONO_FIELD_KEYS.has(field.key) || isMonoWidget(spec?.widget);

    const buildValueNode = () => {
      if (field.key === "entries") {
        const subList = el("div", "pp-entries-sublist");
        for (const pair of parseEntryLines(displayVal)) {
          const line = el("div", "pp-entry-line");
          line.append(
            el("span", "pp-entry-k", pair.k),
            el("span", plainText === null && field.level >= 2 ? "pp-entry-v mono" : "pp-entry-v", pair.v)
          );
          subList.appendChild(line);
        }
        return subList;
      }
      return el("div", isMono ? "pp-field-val mono" : "pp-field-val", displayVal);
    };

    const buildLabelNode = () => {
      const lbl = el("div", "pp-field-label");
      lbl.appendChild(el("span", "", field.label));
      const lvl = el("span", field.level >= 3 ? "level-pill is-l3" : "level-pill");
      if (field.level >= 3) lvl.appendChild(createIcon("lock", 9));
      lvl.appendChild(el("span", "", levelShortLabel(field.level)));
      lbl.appendChild(lvl);
      return lbl;
    };

    if (inSelectMode) {
      const checked = selectedSet.has(field.key);
      const row = el("button", "pp-field-row");
      row.type = "button";
      row.dataset.fieldKey = field.key;
      row.setAttribute("role", "checkbox");
      row.setAttribute("aria-checked", checked ? "true" : "false");

      const left = el("div", "pp-field-select-left");
      const box = el("span", checked ? "field-check is-on" : "field-check");
      if (checked) box.appendChild(createIcon("check", 11));

      const main = el("div", "pp-field-main");
      main.append(buildLabelNode(), buildValueNode());
      left.append(box, main);
      row.appendChild(left);
      row.addEventListener("click", () => {
        const nextSet = new Set(state.selectedFields);
        if (nextSet.has(field.key)) nextSet.delete(field.key);
        else nextSet.add(field.key);
        state.selectedFields = resolveOrderedSelection(allFieldKeys, nextSet, savedPref);
        renderCanvasOnly();
      });
      groupCard.appendChild(row);
    } else {
      const feedbackKey = `field:${rec.id}:${field.key}`;
      const copied = state.copiedKey === feedbackKey;
      const row = el("button", "pp-field-row");
      row.type = "button";
      row.dataset.fieldKey = field.key;
      row.dataset.copyField = field.key;

      const main = el("div", "pp-field-main");
      main.append(buildLabelNode(), buildValueNode());

      const copyPill = el("span", copied ? "pp-field-copy is-copied" : "pp-field-copy");
      copyPill.append(
        createIcon(copied ? "check" : field.sensitive ? "lock" : "copy", 12),
        el("span", "", copied ? s.btnCopied : field.sensitive ? s.btnCopySensitive : s.btnCopy)
      );

      row.append(main, copyPill);
      row.addEventListener("click", () => handleFieldCopy(rec, field, feedbackKey));
      groupCard.appendChild(row);
    }
  }

  fieldsSec.appendChild(groupCard);
  inner.appendChild(fieldsSec);

  // Bottom Privacy Boundary Bar
  const privFoot = el("div", "pp-privacy-footer");
  privFoot.dataset.testid = "privacy-bar";
  const privLeft = el("div", "pp-privacy-footer-left");
  privLeft.append(createIcon(rec.max_level >= 3 ? "lock" : "shield", 14), el("span", "", s.privacyBarDesc(rec.max_level)));

  const adjBtn = el("button", "pp-link-btn", s.btnAdjust);
  adjBtn.type = "button";
  adjBtn.addEventListener("click", () => openSensitivitySheet(rec));

  privFoot.append(privLeft, adjBtn);
  inner.appendChild(privFoot);

  // Multi-select dock
  let dock = null;
  if (inSelectMode) {
    const fieldByKey = new Map(recFields.map((f) => [f.key, f]));
    const hasSelectedL3 = orderedSelected.some((k) => {
      const f = fieldByKey.get(k);
      return Boolean(f && (f.sensitive || f.level === 3));
    });

    dock = el("div", "multiselect-dock");
    dock.dataset.testid = "select-copy-bar";

    const info = el("div", "multiselect-dock-info");
    const countEl = el("span", "tabular", s.selectCountOf(orderedSelected.length, recFields.length));
    countEl.dataset.testid = "select-count";
    info.appendChild(countEl);
    if (hasSelectedL3) {
      const l3 = el("span", "multiselect-dock-l3");
      l3.append(createIcon("lock", 11), el("span", "", s.selectL3Hint));
      info.appendChild(l3);
    }

    const acts = el("div", "multiselect-dock-actions");
    if (canPersistPref) {
      if (savedPref) {
        const resetBtn = el("button", "ms-btn", s.btnResetCopyPref);
        resetBtn.type = "button";
        resetBtn.disabled = state.busyAction === "save_copy_preference";
        resetBtn.addEventListener("click", () => handleResetCopyPreference(rec.template_id, rec.id));
        acts.appendChild(resetBtn);
      }
      const savePrefBtn = el("button", "ms-btn", s.btnSaveCopyPref);
      savePrefBtn.type = "button";
      savePrefBtn.disabled = orderedSelected.length === 0 || state.busyAction === "save_copy_preference";
      savePrefBtn.addEventListener("click", () => handleSaveCopyPreference(rec.template_id, orderedSelected, rec.id));
      acts.appendChild(savePrefBtn);
    }

    const copySelKey = `custom-select:${rec.id}`;
    const copySelCopied = state.copiedKey === copySelKey;
    const copySelBtn = el("button", "ms-btn is-solid");
    copySelBtn.type = "button";
    copySelBtn.dataset.action = "copy-selected";
    copySelBtn.disabled = orderedSelected.length === 0;
    if (hasSelectedL3 && !copySelCopied) copySelBtn.appendChild(createIcon("lock", 11));
    else if (copySelCopied) copySelBtn.appendChild(createIcon("check", 11));
    copySelBtn.appendChild(el("span", "", copySelCopied ? s.btnCopied : s.btnCopySelected));
    copySelBtn.addEventListener("click", () => {
      if (orderedSelected.length === 0) return;
      const label = rec.title || templateLabel(rec.template_id);
      const params = { id: rec.id, fields: orderedSelected };
      if (hasSelectedL3) handleSensitiveCopy(params, copySelKey, label);
      else handleOrdinaryCopy("copy_bundle", params, copySelKey, label);
    });
    acts.appendChild(copySelBtn);

    dock.append(info, acts);
  }

  return { inner, dock };
}

/* ============================================================
   View C: Inline Editor — Edit My Card
   ============================================================ */

function buildMyCardEditorCanvas() {
  const s = t();
  const d = state.editor;

  const bar = el("div", "pp-editor-bar");
  const barInner = el("div", "pp-editor-bar-inner");

  const barLeft = el("div", "pp-editor-bar-left");
  const cancelBtn = el("button", "btn btn-ghost btn-sm", s.btnCancel);
  cancelBtn.type = "button";
  cancelBtn.dataset.action = "cancel-editor";
  cancelBtn.addEventListener("click", cancelEditor);
  barLeft.append(cancelBtn, el("h2", "pp-editor-title", s.drawerMyCardTitle));

  const addrSpecs = addressTemplateFields();
  const allAddrKeys = addrSpecs.map((f) => f.key);

  const saveBtn = el("button", "btn btn-primary btn-sm", d.saving ? s.btnSaving : s.btnSave);
  saveBtn.type = "button";
  saveBtn.dataset.action = "save-mycard";
  saveBtn.disabled = d.saving;
  saveBtn.addEventListener("click", async () => {
    const payload = {};
    let cardChanged = 0;
    for (const key of ["name", "gender", "display_name", "phone", "email"]) {
      if (d.touched[key]) {
        payload[key] = d.values[key];
        cardChanged += 1;
      }
    }

    const currentSelected = d.addrPrefResetToDefault
      ? ADDRESS_DEFAULT_COPY_FIELDS.slice()
      : resolveOrderedSelection(allAddrKeys, new Set(d.addrPrefSelected), d.addrPrefInitial);
    if (currentSelected.length === 0) {
      d.error = s.copyPrefEmptyError;
      renderCanvasOnly();
      return;
    }

    let prefChanged = false;
    let prefPayloadFields = null;
    if (d.addrPrefResetToDefault) {
      if (d.addrPrefInitial !== null) {
        prefChanged = true;
        prefPayloadFields = [];
      }
    } else if (d.addrPrefInitial === null) {
      if (!arraysEqual(currentSelected, ADDRESS_DEFAULT_COPY_FIELDS)) {
        prefChanged = true;
        prefPayloadFields = currentSelected;
      }
    } else if (!arraysEqual(currentSelected, d.addrPrefInitial)) {
      prefChanged = true;
      prefPayloadFields = currentSelected;
    }

    if (cardChanged === 0 && !prefChanged) {
      d.error = s.formNoChanges;
      renderCanvasOnly();
      return;
    }

    d.saving = true;
    d.error = "";
    renderCanvasOnly();
    try {
      let version = state.overview.version;
      let lastToast = "";
      if (cardChanged > 0) {
        const res = await invokeAction("save_mycard", { ...payload, version });
        if (typeof res?.data?.version === "number") {
          version = res.data.version;
        } else {
          const fresh = await queryOverview();
          if (typeof fresh?.version === "number") version = fresh.version;
        }
        lastToast = res?.toast || s.btnSave;
        d.touched = {};
      }
      if (prefChanged) {
        const res = await invokeAction("save_copy_preference", {
          version,
          template_id: "address",
          fields: prefPayloadFields,
        });
        lastToast = res?.toast || lastToast || (prefPayloadFields.length === 0 ? s.copyPrefReset : s.copyPrefSaved);
      }
      const keepMobile = Boolean(d.returnMobilePushed);
      state.editor = null;
      state.rightMode = "mycard";
      state.mobilePushed = keepMobile;
      showToast(lastToast || s.btnSave);
      await loadOverview(state.selectedId);
    } catch (err) {
      d.saving = false;
      d.error = mapActionError(err);
      if (err?.code === "conflict" || err?.code === "locked") {
        await loadOverview(state.selectedId);
      }
      renderCanvasOnly();
    }
  });

  const barRight = el("div", "pp-editor-bar-right");
  barRight.appendChild(saveBtn);
  barInner.append(barLeft, barRight);
  bar.appendChild(barInner);

  const inner = el("div", "pp-canvas-inner");
  inner.dataset.testid = "mycard-editor";

  if (d.error) inner.appendChild(el("div", "form-error-box", d.error));
  if (d.loadingPlain) {
    inner.appendChild(el("div", "form-hint-box", s.myCardLoadingPlain));
  } else if (d.sensitiveKeys.length > 0) {
    const l3Bar = el("div", "pp-l3-unlock-bar");
    l3Bar.dataset.testid = "mycard-l3-unlock-bar";
    const lead = el("div", "pp-l3-unlock-lead");
    lead.append(createIcon("lock", 14), el("span", "", s.myCardL3Hint(d.sensitiveKeys.length)));

    const unlockBtn = el("button", "btn btn-sm");
    unlockBtn.type = "button";
    unlockBtn.dataset.action = "unlock-mycard-l3";
    unlockBtn.disabled = d.unlockingL3;
    unlockBtn.append(
      createIcon("eye", 13),
      el("span", "", d.unlockingL3 ? s.btnRevealL3Loading : s.btnRevealL3Inline)
    );
    unlockBtn.addEventListener("click", async () => {
      d.unlockingL3 = true;
      renderCanvasOnly();
      try {
        const res = await invokeAction("reveal_sensitive", { scope: "my_card" });
        const plain = res?.data?.fields || {};
        for (const [k, v] of Object.entries(plain)) {
          if (!d.touched[k]) d.values[k] = v;
          d.loadedKeys[k] = true;
        }
        d.sensitiveKeys = [];
        d.unlockingL3 = false;
        renderCanvasOnly();
      } catch (err) {
        d.unlockingL3 = false;
        showToast(err?.code === "locked" ? s.errLocked : s.revealDeclined, true);
        renderCanvasOnly();
      }
    });
    l3Bar.append(lead, unlockBtn);
    inner.appendChild(l3Bar);
  }

  const formCard = el("div", "pp-form-card");
  const grid = el("div", "form-grid-2");

  const addTextField = (key, label, full = false) => {
    const isLockedL3 = d.sensitiveKeys.includes(key) && !d.touched[key];
    const grp = el("div", full ? "form-field is-full" : "form-field");
    const head = el("div", "form-field-head");
    const lblRow = el("div", "form-label-row");
    lblRow.appendChild(el("label", "form-label", label));
    if (d.sensitiveKeys.includes(key)) {
      const badge = el("span", "level-pill is-l3");
      badge.append(createIcon("lock", 9), el("span", "", s.level3Short));
      lblRow.appendChild(badge);
    }
    head.appendChild(lblRow);
    grp.appendChild(head);

    const inp = document.createElement("input");
    inp.className = [
      "form-input",
      key === "phone" || key === "email" ? "mono" : "",
      isLockedL3 ? "is-locked-l3" : "",
    ]
      .filter(Boolean)
      .join(" ");
    inp.dataset.mycardField = key;
    inp.value = d.values[key] || "";
    inp.placeholder = isLockedL3
      ? d.placeholders[key] || s.formL3FieldLocked
      : d.loadingPlain
        ? d.placeholders[key] || ""
        : "";
    inp.addEventListener("input", (e) => {
      d.values[key] = e.target.value;
      d.touched[key] = true;
    });
    grp.appendChild(inp);
    grid.appendChild(grp);
  };

  addTextField("name", s.fieldName);

  const gGrp = el("div", "form-field");
  gGrp.appendChild(el("label", "form-label", s.fieldGender));
  const gSel = document.createElement("select");
  gSel.className = "form-select";
  gSel.dataset.mycardField = "gender";
  for (const [val, lbl] of [
    ["", s.genderUnset],
    ["male", s.genderMale],
    ["female", s.genderFemale],
  ]) {
    const opt = document.createElement("option");
    opt.value = val;
    opt.textContent = lbl;
    if ((d.values.gender || "") === val) opt.selected = true;
    gSel.appendChild(opt);
  }
  gSel.addEventListener("change", (e) => {
    d.values.gender = e.target.value;
    d.touched.gender = true;
  });
  gGrp.appendChild(gSel);
  grid.appendChild(gGrp);

  addTextField("display_name", s.fieldDisplayName, true);
  addTextField("phone", s.fieldPhone);
  addTextField("email", s.fieldEmail);

  formCard.appendChild(grid);
  inner.appendChild(formCard);

  // Default Shipping Address Quick-Copy Field Picker
  const selectedAddrSet = new Set(d.addrPrefSelected);
  const orderedAddrSelection = d.addrPrefResetToDefault
    ? ADDRESS_DEFAULT_COPY_FIELDS.slice()
    : resolveOrderedSelection(allAddrKeys, selectedAddrSet, d.addrPrefInitial);
  const isDefaultAddrSelection = arraysEqual(orderedAddrSelection, ADDRESS_DEFAULT_COPY_FIELDS);

  const prefCard = el("div", "pp-form-card");
  prefCard.dataset.testid = "mycard-addr-pref";

  const prefHead = el("div", "pp-form-card-head");
  prefHead.appendChild(el("span", "pp-form-card-title", s.myCardAddrPrefTitle));
  if (!isDefaultAddrSelection) {
    const resetLink = el("button", "form-link-btn", s.btnResetCopyPref);
    resetLink.type = "button";
    resetLink.dataset.action = "mycard-reset-addr-pref";
    resetLink.addEventListener("click", () => {
      d.addrPrefSelected = ADDRESS_DEFAULT_COPY_FIELDS.slice();
      d.addrPrefResetToDefault = true;
      d.error = "";
      renderCanvasOnly();
    });
    prefHead.appendChild(resetLink);
  }
  prefCard.appendChild(prefHead);
  prefCard.appendChild(el("p", "form-sub-desc tabular", s.myCardAddrPrefDesc(orderedAddrSelection.length)));

  const chipGroup = el("div", "chip-picker");
  chipGroup.setAttribute("role", "group");
  chipGroup.setAttribute("aria-label", s.myCardAddrPrefTitle);

  for (const spec of addrSpecs) {
    const active = selectedAddrSet.has(spec.key);
    const chip = el("button", active ? "pick-chip is-active" : "pick-chip");
    chip.type = "button";
    chip.dataset.addrChip = spec.key;
    chip.setAttribute("role", "checkbox");
    chip.setAttribute("aria-checked", active ? "true" : "false");
    if (active) chip.appendChild(createIcon("check", 11));
    chip.appendChild(el("span", "", spec.label));
    chip.addEventListener("click", () => {
      const next = new Set(d.addrPrefSelected);
      if (next.has(spec.key)) next.delete(spec.key);
      else next.add(spec.key);
      d.addrPrefSelected = resolveOrderedSelection(allAddrKeys, next, d.addrPrefInitial);
      d.addrPrefResetToDefault = false;
      d.error = "";
      renderCanvasOnly();
    });
    chipGroup.appendChild(chip);
  }
  prefCard.appendChild(chipGroup);
  inner.appendChild(prefCard);

  return { bar, inner };
}

/* ============================================================
   View C: Inline Editor — Create / Edit Record
   ============================================================ */

function buildRecordEditorCanvas(overview) {
  const s = t();
  const d = state.editor;
  const templates = orderedTemplates(overview);
  const subjects = overview.subjects || [];
  const currentTpl = templates.find((item) => item.id === d.templateId) || templates[0];

  const selectTemplateForCreate = (templateId) => {
    const seq = ++editorSeq;
    d.templateId = templateId;
    d.step = "form";
    d.values = {};
    d.touched = {};
    d.cleared = {};
    d.error = "";
    d.moreOpen = false;
    renderCanvasOnly();
    prefillNewRecordFromMyCard(d, seq);
  };

  // Step 1 for New Record: On-demand Template Picker Grid
  if (!d.isEdit && d.step === "pick") {
    const bar = el("div", "pp-editor-bar");
    const barInner = el("div", "pp-editor-bar-inner");
    const barLeft = el("div", "pp-editor-bar-left");
    const cancelBtn = el("button", "btn btn-ghost btn-sm", s.btnCancel);
    cancelBtn.type = "button";
    cancelBtn.dataset.action = "cancel-editor";
    cancelBtn.addEventListener("click", cancelEditor);
    barLeft.append(cancelBtn, el("h2", "pp-editor-title", s.drawerNewRecordPick));
    barInner.appendChild(barLeft);
    bar.appendChild(barInner);

    const inner = el("div", "pp-canvas-inner");
    inner.dataset.testid = "template-picker";

    const byId = new Map(templates.map((item) => [item.id, item]));

    // Section 1: Built-in structured types (excludes standalone identity & ad-hoc custom)
    const builtinSec = el("section", "pp-picker-section");
    builtinSec.appendChild(el("div", "pp-picker-section-head", s.pickerBuiltinHeading));
    const builtinGrid = el("div", "pp-tpl-picker-grid");
    for (const id of BUILTIN_PICKER_IDS) {
      const tpl = byId.get(id);
      if (!tpl) continue;
      const meta = s.quickTemplates?.[tpl.id] || { title: tpl.label, desc: "" };
      const card = el("button", "pp-tpl-card");
      card.type = "button";
      card.dataset.pickTemplate = tpl.id;
      const chip = el("span", "icon-chip");
      chip.appendChild(createIcon(templateIconFor(overview, tpl.id), 17));
      const text = el("div", "pp-tpl-card-text");
      text.append(el("span", "pp-tpl-card-title", tpl.label), el("span", "pp-tpl-card-desc", meta.desc));
      card.append(chip, text);
      card.addEventListener("click", () => selectTemplateForCreate(tpl.id));
      builtinGrid.appendChild(card);
    }
    builtinSec.appendChild(builtinGrid);
    inner.appendChild(builtinSec);

    // Section 2: User-defined Custom Types (shown when present)
    const customTypes = overview.custom_types || [];
    if (customTypes.length > 0) {
      const ctSec = el("section", "pp-picker-section");
      ctSec.dataset.testid = "picker-custom-types";
      ctSec.appendChild(el("div", "pp-picker-section-head", s.pickerCustomTypesHeading));
      const ctGrid = el("div", "pp-tpl-picker-grid");
      for (const ct of customTypes) {
        const wrap = el("div", "pp-tpl-card-wrap");
        const card = el("button", "pp-tpl-card");
        card.type = "button";
        card.dataset.pickTemplate = ct.id;
        const chip = el("span", "icon-chip");
        chip.appendChild(createIcon(templateIconFor(overview, ct.id), 17));
        const text = el("div", "pp-tpl-card-text");
        text.append(
          el("span", "pp-tpl-card-title", ct.name),
          el("span", "pp-tpl-card-desc", ct.description || `${(ct.fields || []).length} ${s.fieldsTitle}`)
        );
        card.append(chip, text);
        card.addEventListener("click", () => selectTemplateForCreate(ct.id));

        const editTypeBtn = el("button", "pp-tpl-edit-btn");
        editTypeBtn.type = "button";
        editTypeBtn.dataset.editCustomType = ct.id;
        editTypeBtn.title = s.pickerEditTypeTooltip;
        editTypeBtn.setAttribute("aria-label", `${s.pickerEditTypeTooltip}: ${ct.name}`);
        editTypeBtn.appendChild(createIcon("edit", 13));
        editTypeBtn.addEventListener("click", (e) => {
          e.stopPropagation();
          openCustomTypeEditor(ct, true);
        });

        wrap.append(card, editTypeBtn);
        ctGrid.appendChild(wrap);
      }
      ctSec.appendChild(ctGrid);
      inner.appendChild(ctSec);
    }

    // Section 3: Bottom Dual Custom Workflow (Ad-hoc Custom Record + New Configurable Custom Type)
    const customSec = el("section", "pp-picker-section");
    customSec.appendChild(el("div", "pp-picker-section-head", s.pickerCustomSectionHeading));
    const customGrid = el("div", "pp-tpl-picker-grid");

    const customTpl = byId.get("custom");
    if (customTpl) {
      const meta = s.quickTemplates?.custom || { title: customTpl.label, desc: "" };
      const adHocCard = el("button", "pp-tpl-card");
      adHocCard.type = "button";
      adHocCard.dataset.pickTemplate = "custom";
      const chip = el("span", "icon-chip");
      chip.appendChild(createIcon(templateIconFor(overview, "custom"), 17));
      const text = el("div", "pp-tpl-card-text");
      text.append(el("span", "pp-tpl-card-title", meta.title || customTpl.label), el("span", "pp-tpl-card-desc", meta.desc));
      adHocCard.append(chip, text);
      adHocCard.addEventListener("click", () => selectTemplateForCreate("custom"));
      customGrid.appendChild(adHocCard);
    }

    const newTypeCard = el("button", "pp-tpl-card is-dashed");
    newTypeCard.type = "button";
    newTypeCard.dataset.action = "new-custom-type";
    const plusChip = el("span", "icon-chip");
    plusChip.appendChild(createIcon("plus", 16));
    const newTypeText = el("div", "pp-tpl-card-text");
    newTypeText.append(
      el("span", "pp-tpl-card-title", s.pickerNewCustomTypeTitle),
      el("span", "pp-tpl-card-desc", s.pickerNewCustomTypeDesc)
    );
    newTypeCard.append(plusChip, newTypeText);
    newTypeCard.addEventListener("click", () => openCustomTypeEditor(null, true));
    customGrid.appendChild(newTypeCard);

    customSec.appendChild(customGrid);
    inner.appendChild(customSec);
    return { bar, inner };
  }

  const specs = (currentTpl?.fields || []).filter((spec) => {
    if (d.templateId === "custom" && /^(label|value)_[1-3]$/.test(spec.key)) {
      return Boolean(d.existingKeys[spec.key]);
    }
    return true;
  });

  const bar = el("div", "pp-editor-bar");
  const barInner = el("div", "pp-editor-bar-inner");
  const barLeft = el("div", "pp-editor-bar-left");

  if (!d.isEdit) {
    // 2-step New Record flow: Top-left is "← Back" (returns to type picker)
    const backBtn = el("button", "btn btn-ghost btn-sm");
    backBtn.type = "button";
    backBtn.dataset.action = "back-to-picker";
    backBtn.append(createIcon("arrowLeft", 14), el("span", "", s.btnBack));
    backBtn.addEventListener("click", () => {
      d.step = "pick";
      d.error = "";
      renderCanvasOnly();
    });
    barLeft.appendChild(backBtn);
  } else {
    // Single-step Edit Record flow: Top-left is "Cancel" (no back arrow)
    const cancelBtn = el("button", "btn btn-ghost btn-sm", s.btnCancel);
    cancelBtn.type = "button";
    cancelBtn.dataset.action = "cancel-editor";
    cancelBtn.addEventListener("click", cancelEditor);
    barLeft.appendChild(cancelBtn);
  }

  const heading = d.isEdit
    ? s.drawerEditRecord(d.title || templateLabel(d.templateId))
    : `${s.drawerNewRecord} · ${currentTpl?.label || ""}`;
  barLeft.appendChild(el("h2", "pp-editor-title", heading));

  const barRight = el("div", "pp-editor-bar-right");
  if (!d.isEdit) {
    // Lightweight "Cancel" on top-right exits creation completely
    const cancelRightBtn = el("button", "btn btn-ghost btn-sm", s.btnCancel);
    cancelRightBtn.type = "button";
    cancelRightBtn.dataset.action = "cancel-editor";
    cancelRightBtn.addEventListener("click", cancelEditor);
    barRight.appendChild(cancelRightBtn);
  }

  const saveBtn = el("button", "btn btn-primary btn-sm", d.saving ? s.btnSaving : s.btnSave);
  saveBtn.type = "button";
  saveBtn.dataset.action = "save-record";
  saveBtn.disabled = d.saving;
  saveBtn.addEventListener("click", async () => {
    const fieldsPayload = {};
    for (const spec of specs) {
      if (d.cleared[spec.key]) {
        fieldsPayload[spec.key] = "";
      } else if (d.touched[spec.key]) {
        const val = String(d.values[spec.key] || "").trim();
        if (d.isEdit || val !== "") {
          fieldsPayload[spec.key] = val;
        }
      }
    }

    const payload = { version: state.overview.version };
    if (d.isEdit) {
      payload.id = d.recordId;
    } else {
      payload.template_id = d.templateId;
    }
    if (d.subjectId) payload.subject_id = d.subjectId;
    if (d.titleTouched || (!d.isEdit && d.title.trim())) {
      payload.title = d.title.trim();
    }
    if (d.pinned !== d.pinnedInitial || (!d.isEdit && d.pinned)) {
      payload.pinned = d.pinned;
    }
    if (Object.keys(fieldsPayload).length > 0) {
      payload.fields = fieldsPayload;
    }

    if (!d.isEdit && Object.keys(fieldsPayload).length === 0) {
      d.error = s.formNoChanges;
      renderCanvasOnly();
      return;
    }
    if (
      d.isEdit &&
      Object.keys(fieldsPayload).length === 0 &&
      !d.titleTouched &&
      d.pinned === d.pinnedInitial &&
      d.subjectId === d.originalSubjectId
    ) {
      d.error = s.formNoChanges;
      renderCanvasOnly();
      return;
    }

    d.saving = true;
    d.error = "";
    renderCanvasOnly();
    try {
      const res = await invokeAction("save_record", payload);
      const savedId = res?.data?.id || d.recordId;
      state.editor = null;
      state.revealedRecordId = "";
      state.revealedFields = null;
      state.revealedIncludesSensitive = false;
      state.selectedId = savedId;
      state.rightMode = savedId ? "record" : "mycard";
      showToast(res.toast || s.btnSave);
      await loadOverview(savedId);
    } catch (err) {
      d.saving = false;
      d.error = mapActionError(err);
      if (err?.code === "conflict" || err?.code === "locked") {
        await loadOverview(state.selectedId);
      }
      renderCanvasOnly();
    }
  });
  barRight.appendChild(saveBtn);
  barInner.append(barLeft, barRight);
  bar.appendChild(barInner);

  const inner = el("div", "pp-canvas-inner");
  inner.dataset.testid = "record-editor";

  if (d.error) inner.appendChild(el("div", "form-error-box", d.error));

  // Edit-mode sensitive unlock bar
  if (d.isEdit) {
    if (d.loadingPlain) {
      inner.appendChild(el("div", "form-hint-box", s.formLoadingPlain));
    } else if (d.sensitiveKeys.length > 0) {
      const l3Bar = el("div", "pp-l3-unlock-bar");
      l3Bar.dataset.testid = "record-l3-unlock-bar";

      const lead = el("div", "pp-l3-unlock-lead");
      lead.append(createIcon("lock", 14), el("span", "", s.formL3LockedHint(d.sensitiveKeys.length)));

      const unlockBtn = el("button", "btn btn-sm");
      unlockBtn.type = "button";
      unlockBtn.dataset.action = "unlock-record-l3";
      unlockBtn.disabled = d.unlockingL3;
      unlockBtn.append(
        createIcon("eye", 13),
        el("span", "", d.unlockingL3 ? s.btnRevealL3Loading : s.btnRevealL3Inline)
      );
      unlockBtn.addEventListener("click", async () => {
        d.unlockingL3 = true;
        renderCanvasOnly();
        try {
          const res = await invokeAction("reveal_sensitive", { id: d.recordId });
          const plain = res?.data?.fields || {};
          for (const [k, v] of Object.entries(plain)) {
            if (!d.touched[k] && !d.cleared[k]) {
              d.values[k] = v;
            }
            d.loadedKeys[k] = true;
          }
          state.revealedRecordId = d.recordId;
          state.revealedFields = plain;
          state.revealedIncludesSensitive = true;
          d.sensitiveKeys = [];
          d.unlockingL3 = false;
          renderCanvasOnly();
        } catch (err) {
          d.unlockingL3 = false;
          showToast(err?.code === "locked" ? s.errLocked : s.revealDeclined, true);
          renderCanvasOnly();
        }
      });

      l3Bar.append(lead, unlockBtn);
      inner.appendChild(l3Bar);
    }
  }

  // Card 1: Dynamic Widget-Driven Fields Content
  const fieldsCard = el("div", "pp-form-card");
  const fieldsHead = el("div", "pp-form-card-head");
  fieldsHead.appendChild(el("span", "pp-form-card-title", s.formFieldsSection));
  fieldsCard.appendChild(fieldsHead);

  const fieldGrid = el("div", "form-grid-2");
  for (const spec of specs) {
    const widget =
      spec.widget ||
      (MULTILINE_FIELD_KEYS.has(spec.key)
        ? "textarea"
        : DATE_FIELD_KEYS.has(spec.key)
          ? "date"
          : spec.type || "text");
    const isTextarea = widget === "textarea" || MULTILINE_FIELD_KEYS.has(spec.key);
    const isSelect = widget === "select" && Array.isArray(spec.options) && spec.options.length > 0;
    const isDate = widget === "date" || DATE_FIELD_KEYS.has(spec.key);
    const isFull = isTextarea || isSelect || spec.key === "title" || spec.key === "display_name";
    const isLockedL3 = d.isEdit && d.sensitiveKeys.includes(spec.key) && !d.touched[spec.key] && !d.cleared[spec.key];

    const grp = el("div", isFull ? "form-field is-full" : "form-field");
    const head = el("div", "form-field-head");

    const lblRow = el("div", "form-label-row");
    lblRow.appendChild(el("label", "form-label", spec.label));
    if (spec.default_level >= 3 || d.sensitiveKeys.includes(spec.key)) {
      const lvl = el("span", "level-pill is-l3");
      lvl.append(createIcon("lock", 9), el("span", "", s.level3Short));
      lblRow.appendChild(lvl);
    }
    if (isDate && spec.expiry_alert) {
      lblRow.appendChild(el("span", "level-pill", s.expiryReminderHint));
    }
    head.appendChild(lblRow);

    if (d.isEdit && d.existingKeys[spec.key]) {
      const clearBtn = el("button", "form-link-btn", d.cleared[spec.key] ? s.formUndoClear : s.formClearField);
      clearBtn.type = "button";
      clearBtn.addEventListener("click", () => {
        d.cleared[spec.key] = !d.cleared[spec.key];
        if (d.cleared[spec.key]) {
          d.values[spec.key] = "";
          d.touched[spec.key] = true;
        }
        renderCanvasOnly();
      });
      head.appendChild(clearBtn);
    }
    grp.appendChild(head);

    if (spec.key === "gender") {
      const sel = document.createElement("select");
      sel.className = "form-select";
      sel.dataset.fieldInput = spec.key;
      for (const [val, lbl] of [
        ["", s.genderUnset],
        ["male", s.genderMale],
        ["female", s.genderFemale],
      ]) {
        const opt = document.createElement("option");
        opt.value = val;
        opt.textContent = lbl;
        if ((d.values[spec.key] || "") === val) opt.selected = true;
        sel.appendChild(opt);
      }
      sel.addEventListener("change", (e) => {
        d.values[spec.key] = e.target.value;
        d.touched[spec.key] = true;
        d.cleared[spec.key] = false;
      });
      grp.appendChild(sel);
    } else if (isSelect) {
      if (d.cleared[spec.key]) {
        grp.appendChild(el("div", "form-hint-box", s.formWillClear));
      } else {
        const chips = el("div", "chip-picker");
        chips.setAttribute("role", "radiogroup");
        chips.setAttribute("aria-label", spec.label);
        chips.dataset.selectWidget = spec.key;
        for (const opt of spec.options) {
          const active = (d.values[spec.key] || "") === opt;
          const chip = el("button", active ? "pick-chip is-active" : "pick-chip");
          chip.type = "button";
          chip.setAttribute("role", "radio");
          chip.setAttribute("aria-checked", active ? "true" : "false");
          if (active) chip.appendChild(createIcon("check", 11));
          chip.appendChild(el("span", "", opt));
          chip.addEventListener("click", () => {
            d.values[spec.key] = active ? "" : opt;
            d.touched[spec.key] = true;
            d.cleared[spec.key] = false;
            renderCanvasOnly();
          });
          chips.appendChild(chip);
        }
        grp.appendChild(chips);
        if (isLockedL3) {
          grp.appendChild(el("p", "form-sub-desc", s.formL3FieldLocked));
        }
      }
    } else if (isTextarea) {
      const ta = document.createElement("textarea");
      ta.className = [
        "form-textarea",
        spec.key === "entries" ? "mono" : "",
        isLockedL3 ? "is-locked-l3" : "",
      ]
        .filter(Boolean)
        .join(" ");
      ta.dataset.fieldInput = spec.key;
      ta.disabled = Boolean(d.cleared[spec.key]);
      ta.value = d.values[spec.key] || "";
      ta.placeholder = d.cleared[spec.key]
        ? s.formWillClear
        : isLockedL3
          ? d.placeholders[spec.key] || s.formL3FieldLocked
          : spec.key === "entries"
            ? s.formEntriesPlaceholder
            : "";
      ta.addEventListener("input", (e) => {
        d.values[spec.key] = e.target.value;
        d.touched[spec.key] = true;
      });
      grp.appendChild(ta);
      if (spec.key === "entries") {
        grp.appendChild(el("p", "form-sub-desc", s.formEntriesHint));
      }
    } else {
      const inp = document.createElement("input");
      if (isDate) {
        inp.type = "date";
      } else if (widget === "phone") {
        inp.type = "tel";
      } else if (widget === "email") {
        inp.type = "email";
      } else {
        inp.type = "text";
        if (widget === "number") {
          inp.inputMode = "text";
        }
      }
      inp.className = [
        "form-input",
        MONO_FIELD_KEYS.has(spec.key) || isMonoWidget(widget) ? "mono" : "",
        isLockedL3 ? "is-locked-l3" : "",
      ]
        .filter(Boolean)
        .join(" ");
      inp.dataset.fieldInput = spec.key;
      inp.disabled = Boolean(d.cleared[spec.key]);
      inp.value = d.values[spec.key] || "";
      if (!isDate) {
        inp.placeholder = d.cleared[spec.key]
          ? s.formWillClear
          : isLockedL3
            ? `${d.placeholders[spec.key] || "****"} · ${s.formL3FieldLocked}`
            : "";
      }
      inp.addEventListener("input", (e) => {
        d.values[spec.key] = e.target.value;
        d.touched[spec.key] = true;
      });
      grp.appendChild(inp);
      if (isDate && isLockedL3) {
        grp.appendChild(el("p", "form-sub-desc", s.formL3FieldLocked));
      }
    }
    fieldGrid.appendChild(grp);
  }
  fieldsCard.appendChild(fieldGrid);
  inner.appendChild(fieldsCard);

  // Compact Collapsed-by-Default Disclosure Row (replaces redundant bottom Basic Info card)
  const hasMultiSubjects = subjects.length > 1;
  const disclosureSummary = hasMultiSubjects
    ? s.formMoreOptionsMulti(subjectTitle(d.subjectId), d.title.trim(), d.pinned)
    : d.title.trim() || d.pinned
      ? s.formMoreOptionsActive(d.title.trim(), d.pinned)
      : s.formMoreOptionsSimple;

  const discBox = el("div", "pp-disclosure-box");
  discBox.dataset.testid = "record-more-options";

  const discTrigger = el("button", "pp-disclosure-trigger");
  discTrigger.type = "button";
  discTrigger.dataset.action = "toggle-more-options";
  discTrigger.setAttribute("aria-expanded", d.moreOpen ? "true" : "false");
  discTrigger.append(
    el("span", "", disclosureSummary),
    createIcon(d.moreOpen ? "chevronDown" : "chevronRight", 14)
  );
  discTrigger.addEventListener("click", () => {
    d.moreOpen = !d.moreOpen;
    renderCanvasOnly();
  });
  discBox.appendChild(discTrigger);

  if (d.moreOpen) {
    const discBody = el("div", "pp-disclosure-body");
    const metaGrid = el("div", hasMultiSubjects ? "form-grid-2" : "");

    if (hasMultiSubjects) {
      const subjGrp = el("div", "form-field");
      subjGrp.appendChild(el("label", "form-label", s.formSubject));
      const subjSel = document.createElement("select");
      subjSel.className = "form-select";
      subjSel.dataset.recordField = "subject_id";
      for (const subj of subjects) {
        const opt = document.createElement("option");
        opt.value = subj.id;
        opt.textContent = subj.title;
        if (subj.id === d.subjectId) opt.selected = true;
        subjSel.appendChild(opt);
      }
      subjSel.addEventListener("change", (e) => {
        d.subjectId = e.target.value;
      });
      subjGrp.appendChild(subjSel);
      metaGrid.appendChild(subjGrp);
    }

    const titleGrp = el("div", "form-field");
    titleGrp.appendChild(el("label", "form-label", s.formTitle));
    const titleInp = document.createElement("input");
    titleInp.className = "form-input";
    titleInp.dataset.recordField = "title";
    titleInp.value = d.title;
    titleInp.placeholder = s.formTitlePlaceholderFor(d.templateId);
    titleInp.addEventListener("input", (e) => {
      d.title = e.target.value;
      d.titleTouched = true;
    });
    titleGrp.appendChild(titleInp);
    metaGrid.appendChild(titleGrp);

    discBody.appendChild(metaGrid);

    const pinRow = el("label", "form-check-row");
    const pinBox = document.createElement("input");
    pinBox.type = "checkbox";
    pinBox.checked = d.pinned;
    pinBox.addEventListener("change", (e) => {
      d.pinned = e.target.checked;
    });
    pinRow.append(pinBox, el("span", "", s.formPinned));
    discBody.appendChild(pinRow);

    discBox.appendChild(discBody);
  }
  inner.appendChild(discBox);

  return { bar, inner };
}

/* ============================================================
   View D: Titanium-Minimal Custom Type Builder
   ============================================================ */

function buildCustomTypeBuilderCanvas() {
  const s = t();
  const d = state.editor;

  const bar = el("div", "pp-editor-bar");
  const barInner = el("div", "pp-editor-bar-inner");
  const barLeft = el("div", "pp-editor-bar-left");

  if (d.returnToPicker) {
    const backBtn = el("button", "btn btn-ghost btn-sm");
    backBtn.type = "button";
    backBtn.dataset.action = "builder-back";
    backBtn.append(createIcon("arrowLeft", 14), el("span", "", s.btnBack));
    backBtn.addEventListener("click", () => {
      openNewRecordEditor("");
    });
    barLeft.appendChild(backBtn);
  } else {
    const cancelLeft = el("button", "btn btn-ghost btn-sm", s.btnCancel);
    cancelLeft.type = "button";
    cancelLeft.dataset.action = "cancel-editor";
    cancelLeft.addEventListener("click", cancelEditor);
    barLeft.appendChild(cancelLeft);
  }

  barLeft.appendChild(el("h2", "pp-editor-title", d.isEdit ? s.customTypeEditTitle(d.name) : s.customTypeNewTitle));

  const barRight = el("div", "pp-editor-bar-right");
  if (d.isEdit && d.typeId) {
    const delBtn = el("button", "btn btn-danger btn-sm", s.customTypeDeleteBtn);
    delBtn.type = "button";
    delBtn.dataset.action = "delete-custom-type";
    delBtn.disabled = d.saving;
    delBtn.addEventListener("click", () => {
      state.sheet = {
        kind: "confirm-delete-type",
        typeId: d.typeId,
        typeName: d.name || d.typeId,
        busy: false,
      };
      renderSheet();
    });
    barRight.appendChild(delBtn);
  }

  if (d.returnToPicker) {
    const cancelBtn = el("button", "btn btn-ghost btn-sm", s.btnCancel);
    cancelBtn.type = "button";
    cancelBtn.dataset.action = "cancel-editor";
    cancelBtn.addEventListener("click", cancelEditor);
    barRight.appendChild(cancelBtn);
  }

  const saveBtn = el("button", "btn btn-primary btn-sm", d.saving ? s.btnSaving : s.customTypeSaveBtn);
  saveBtn.type = "button";
  saveBtn.dataset.action = "save-custom-type";
  saveBtn.disabled = d.saving;
  saveBtn.addEventListener("click", async () => {
    const cleanName = d.name.trim();
    const cleanDesc = d.description.trim();
    if (!cleanName || Array.from(cleanName).length > 40) {
      d.error = s.customTypeErrName;
      renderCanvasOnly();
      return;
    }
    if (Array.from(cleanDesc).length > 80) {
      d.error = s.customTypeErrDesc;
      renderCanvasOnly();
      return;
    }
    if (!Array.isArray(d.fields) || d.fields.length < 1 || d.fields.length > 20) {
      d.error = s.customTypeErrFieldsCount;
      renderCanvasOnly();
      return;
    }

    const cleanFields = [];
    for (let i = 0; i < d.fields.length; i += 1) {
      const f = d.fields[i];
      const lbl = String(f.label || "").trim();
      if (!lbl || Array.from(lbl).length > 40) {
        d.error = s.customTypeErrFieldLabel(i + 1);
        renderCanvasOnly();
        return;
      }
      const widget = CUSTOM_WIDGET_OPTIONS.includes(f.widget) ? f.widget : "text";
      const spec = {
        key: f.key,
        label: lbl,
        widget,
        default_sensitivity: Number(f.default_sensitivity) || 2,
      };
      if (widget === "date" && f.expiry_alert) {
        spec.expiry_alert = true;
      }
      if (widget === "select") {
        const opts = parseSelectOptionsInput(f.optionsText);
        if (opts.length < 1 || opts.length > 20) {
          d.error = s.customTypeErrOptions(lbl);
          renderCanvasOnly();
          return;
        }
        spec.options = opts;
      }
      cleanFields.push(spec);
    }

    const payload = {
      version: state.overview.version,
      name: cleanName,
      icon: CUSTOM_TYPE_ICONS.includes(d.icon) ? d.icon : "folder",
      fields: cleanFields,
    };
    if (cleanDesc) payload.description = cleanDesc;
    if (d.isEdit && d.typeId) payload.id = d.typeId;

    d.saving = true;
    d.error = "";
    renderCanvasOnly();
    try {
      const res = await invokeAction("save_custom_type", payload);
      showToast(res.toast || s.customTypeSaved);
      const goBackToPicker = Boolean(d.returnToPicker);
      await loadOverview(state.selectedId);
      if (goBackToPicker) {
        openNewRecordEditor("");
      } else {
        cancelEditor();
      }
    } catch (err) {
      d.saving = false;
      d.error = err?.code === "in_use" ? s.customTypeErrInUse : mapActionError(err);
      if (err?.code === "conflict" || err?.code === "locked") {
        await loadOverview(state.selectedId);
      }
      renderCanvasOnly();
    }
  });
  barRight.appendChild(saveBtn);
  barInner.append(barLeft, barRight);
  bar.appendChild(barInner);

  const inner = el("div", "pp-canvas-inner");
  inner.dataset.testid = "custom-type-builder";

  if (d.error) inner.appendChild(el("div", "form-error-box", d.error));

  // One-click starter presets bar (shown when creating a new type)
  if (!d.isEdit && Array.isArray(s.customTypePresets) && s.customTypePresets.length > 0) {
    const presetBar = el("div", "pp-preset-bar");
    presetBar.dataset.testid = "custom-type-presets";
    presetBar.appendChild(el("span", "pp-preset-label", s.customTypePresetsLabel));
    for (const preset of s.customTypePresets) {
      const active = d.activePreset === preset.id;
      const pill = el("button", active ? "pp-preset-pill is-active" : "pp-preset-pill");
      pill.type = "button";
      pill.dataset.preset = preset.id;
      pill.append(createIcon(preset.icon, 13), el("span", "", preset.name));
      pill.addEventListener("click", () => {
        d.activePreset = preset.id;
        d.name = preset.name;
        d.description = preset.description || "";
        d.icon = preset.icon || "folder";
        d.fields = preset.fields.map((pf, idx) => ({
          key: `f_${idx + 1}`,
          label: pf.label,
          widget: pf.widget || "text",
          optionsText: Array.isArray(pf.options) ? pf.options.join(", ") : "",
          expiry_alert: Boolean(pf.expiry_alert),
          default_sensitivity: pf.default_sensitivity || 2,
        }));
        d.nextFieldSeq = d.fields.length + 1;
        d.error = "";
        renderCanvasOnly();
      });
      presetBar.appendChild(pill);
    }
    inner.appendChild(presetBar);
  }

  // Card 1: Type Basics (Name, Optional Description, 12-Icon Picker)
  const basicsCard = el("div", "pp-form-card");
  const basicsHead = el("div", "pp-form-card-head");
  basicsHead.appendChild(el("span", "pp-form-card-title", s.customTypeBasicsTitle));
  basicsCard.appendChild(basicsHead);

  const basicsGrid = el("div", "form-grid-2");

  const nameGrp = el("div", "form-field");
  nameGrp.appendChild(el("label", "form-label", s.customTypeNameLabel));
  const nameInp = document.createElement("input");
  nameInp.className = "form-input";
  nameInp.maxLength = 40;
  nameInp.dataset.ctField = "name";
  nameInp.value = d.name;
  nameInp.placeholder = s.customTypeNamePlaceholder;
  nameInp.addEventListener("input", (e) => {
    d.name = e.target.value;
    d.activePreset = "";
  });
  nameGrp.appendChild(nameInp);

  const descGrp = el("div", "form-field");
  descGrp.appendChild(el("label", "form-label", s.customTypeDescLabel));
  const descInp = document.createElement("input");
  descInp.className = "form-input";
  descInp.maxLength = 80;
  descInp.dataset.ctField = "description";
  descInp.value = d.description;
  descInp.placeholder = s.customTypeDescPlaceholder;
  descInp.addEventListener("input", (e) => {
    d.description = e.target.value;
  });
  descGrp.appendChild(descInp);

  basicsGrid.append(nameGrp, descGrp);
  basicsCard.appendChild(basicsGrid);

  const iconGrp = el("div", "form-field");
  iconGrp.appendChild(el("label", "form-label", s.customTypeIconLabel));
  const iconGrid = el("div", "pp-icon-grid");
  iconGrid.setAttribute("role", "radiogroup");
  iconGrid.setAttribute("aria-label", s.customTypeIconLabel);
  for (const iconName of CUSTOM_TYPE_ICONS) {
    const active = d.icon === iconName;
    const btn = el("button", active ? "pp-icon-choice is-active" : "pp-icon-choice");
    btn.type = "button";
    btn.dataset.ctIcon = iconName;
    btn.setAttribute("role", "radio");
    btn.setAttribute("aria-checked", active ? "true" : "false");
    btn.setAttribute("aria-label", iconName);
    btn.appendChild(createIcon(iconName, 16));
    btn.addEventListener("click", () => {
      d.icon = iconName;
      renderCanvasOnly();
    });
    iconGrid.appendChild(btn);
  }
  iconGrp.appendChild(iconGrid);
  basicsCard.appendChild(iconGrp);
  inner.appendChild(basicsCard);

  // Card 2: Configurable Fields List (1..20)
  const fieldsCard = el("div", "pp-form-card");
  const fieldsHead = el("div", "pp-form-card-head");
  fieldsHead.appendChild(el("span", "pp-form-card-title tabular", s.customTypeFieldsTitle(d.fields.length)));

  const addFieldBtn = el("button", "btn btn-soft btn-xs");
  addFieldBtn.type = "button";
  addFieldBtn.dataset.action = "builder-add-field";
  addFieldBtn.disabled = d.fields.length >= 20;
  addFieldBtn.append(createIcon("plus", 12), el("span", "", s.customTypeAddField));
  addFieldBtn.addEventListener("click", () => {
    if (d.fields.length >= 20) return;
    const { key, nextSeq } = nextCustomFieldKey(d.fields, d.nextFieldSeq);
    d.nextFieldSeq = nextSeq;
    d.fields.push({
      key,
      label: "",
      widget: "text",
      optionsText: "",
      expiry_alert: false,
      default_sensitivity: 2,
    });
    renderCanvasOnly();
  });
  fieldsHead.appendChild(addFieldBtn);
  fieldsCard.appendChild(fieldsHead);

  const list = el("div", "pp-builder-field-list");
  for (let i = 0; i < d.fields.length; i += 1) {
    const field = d.fields[i];
    const rowCard = el("div", "pp-builder-field-card");
    rowCard.dataset.ctFieldIndex = String(i);

    const rowTop = el("div", "pp-builder-field-top");
    rowTop.appendChild(el("span", "pp-builder-field-index tabular", `#${i + 1}`));

    const rowActs = el("div", "pp-builder-field-actions");
    const upBtn = el("button", "btn btn-ghost btn-icon");
    upBtn.type = "button";
    upBtn.title = s.customTypeMoveUp;
    upBtn.setAttribute("aria-label", s.customTypeMoveUp);
    upBtn.disabled = i === 0;
    upBtn.appendChild(createIcon("arrowUp", 13));
    upBtn.addEventListener("click", () => {
      if (i === 0) return;
      [d.fields[i - 1], d.fields[i]] = [d.fields[i], d.fields[i - 1]];
      renderCanvasOnly();
    });

    const downBtn = el("button", "btn btn-ghost btn-icon");
    downBtn.type = "button";
    downBtn.title = s.customTypeMoveDown;
    downBtn.setAttribute("aria-label", s.customTypeMoveDown);
    downBtn.disabled = i === d.fields.length - 1;
    downBtn.appendChild(createIcon("arrowDown", 13));
    downBtn.addEventListener("click", () => {
      if (i >= d.fields.length - 1) return;
      [d.fields[i], d.fields[i + 1]] = [d.fields[i + 1], d.fields[i]];
      renderCanvasOnly();
    });

    const remBtn = el("button", "btn btn-danger btn-icon");
    remBtn.type = "button";
    remBtn.title = s.customTypeRemoveField;
    remBtn.setAttribute("aria-label", s.customTypeRemoveField);
    remBtn.disabled = d.fields.length <= 1;
    remBtn.appendChild(createIcon("trash", 13));
    remBtn.addEventListener("click", () => {
      if (d.fields.length <= 1) return;
      d.fields.splice(i, 1);
      renderCanvasOnly();
    });

    rowActs.append(upBtn, downBtn, remBtn);
    rowTop.appendChild(rowActs);
    rowCard.appendChild(rowTop);

    const rowGrid = el("div", "pp-builder-field-grid");

    const lblGrp = el("div", "form-field");
    lblGrp.appendChild(el("label", "form-label", s.customTypeFieldLabel));
    const lblInp = document.createElement("input");
    lblInp.className = "form-input";
    lblInp.maxLength = 40;
    lblInp.dataset.ctField = `label_${i}`;
    lblInp.value = field.label;
    lblInp.placeholder = s.customTypeFieldLabelPlaceholder;
    lblInp.addEventListener("input", (e) => {
      field.label = e.target.value;
    });
    lblGrp.appendChild(lblInp);

    const wGrp = el("div", "form-field");
    wGrp.appendChild(el("label", "form-label", s.customTypeFieldWidget));
    const wSel = document.createElement("select");
    wSel.className = "form-select";
    wSel.dataset.ctField = `widget_${i}`;
    for (const w of CUSTOM_WIDGET_OPTIONS) {
      const opt = document.createElement("option");
      opt.value = w;
      opt.textContent = s.widgetLabels[w] || w;
      if (field.widget === w) opt.selected = true;
      wSel.appendChild(opt);
    }
    wSel.addEventListener("change", (e) => {
      field.widget = e.target.value;
      if (field.widget !== "date") field.expiry_alert = false;
      renderCanvasOnly();
    });
    wGrp.appendChild(wSel);

    const pGrp = el("div", "form-field");
    pGrp.appendChild(el("label", "form-label", s.customTypeFieldProt));
    const pSel = document.createElement("select");
    pSel.className = "form-select";
    pSel.dataset.ctField = `prot_${i}`;
    for (const lvl of [1, 2, 3]) {
      const opt = document.createElement("option");
      opt.value = String(lvl);
      opt.textContent = s.protLabels[lvl];
      if ((Number(field.default_sensitivity) || 2) === lvl) opt.selected = true;
      pSel.appendChild(opt);
    }
    pSel.addEventListener("change", (e) => {
      field.default_sensitivity = Number(e.target.value) || 2;
    });
    pGrp.appendChild(pSel);

    rowGrid.append(lblGrp, wGrp, pGrp);
    rowCard.appendChild(rowGrid);

    if (field.widget === "date") {
      const extra = el("div", "pp-builder-field-extra");
      const expRow = el("label", "form-check-row");
      const expCb = document.createElement("input");
      expCb.type = "checkbox";
      expCb.checked = Boolean(field.expiry_alert);
      expCb.addEventListener("change", (e) => {
        field.expiry_alert = e.target.checked;
      });
      expRow.append(expCb, el("span", "", s.customTypeFieldExpiry));
      extra.appendChild(expRow);
      rowCard.appendChild(extra);
    } else if (field.widget === "select") {
      const extra = el("div", "pp-builder-field-extra");
      const optGrp = el("div", "form-field");
      optGrp.appendChild(el("label", "form-label", s.customTypeFieldOptions));
      const optInp = document.createElement("input");
      optInp.className = "form-input";
      optInp.dataset.ctField = `options_${i}`;
      optInp.value = field.optionsText || "";
      optInp.placeholder = s.customTypeFieldOptionsPlaceholder;
      optInp.addEventListener("input", (e) => {
        field.optionsText = e.target.value;
      });
      optGrp.appendChild(optInp);
      extra.appendChild(optGrp);
      rowCard.appendChild(extra);
    }

    list.appendChild(rowCard);
  }
  fieldsCard.appendChild(list);
  inner.appendChild(fieldsCard);

  return { bar, inner };
}

function buildRightCanvas(overview) {
  const canvas = el("main", "pp-canvas");
  canvas.id = "pp-canvas";
  canvas.dataset.testid = "detail-canvas";
  populateCanvas(canvas, overview);
  return canvas;
}

function populateCanvas(canvas, overview) {
  const prevScroll = canvas.querySelector(".pp-canvas-scroll")?.scrollTop || 0;
  canvas.replaceChildren();
  const s = t();

  // Mobile-only stack navigation back bar
  if (state.rightMode === "record" || state.rightMode === "mycard") {
    const mobBar = el("div", "pp-mobile-back-bar");
    const backBtn = el("button", "pp-mobile-back-btn");
    backBtn.type = "button";
    backBtn.dataset.action = "mobile-back";
    backBtn.append(createIcon("chevronLeft", 18), el("span", "", s.btnBack));
    backBtn.addEventListener("click", () => {
      state.mobilePushed = false;
      const shell = appRoot.querySelector(".pp-shell");
      if (shell) shell.classList.remove("is-mobile-pushed");
    });
    mobBar.appendChild(backBtn);
    canvas.appendChild(mobBar);
  }

  if (state.rightMode === "edit-mycard" && state.editor?.kind === "mycard") {
    const { bar, inner } = buildMyCardEditorCanvas();
    const scroll = el("div", "pp-canvas-scroll");
    scroll.appendChild(inner);
    canvas.append(bar, scroll);
    if (prevScroll > 0) scroll.scrollTop = prevScroll;
    return;
  }

  if ((state.rightMode === "edit-record" || state.rightMode === "new-record") && state.editor?.kind === "record") {
    const { bar, inner } = buildRecordEditorCanvas(overview);
    const scroll = el("div", "pp-canvas-scroll");
    scroll.appendChild(inner);
    canvas.append(bar, scroll);
    if (prevScroll > 0) scroll.scrollTop = prevScroll;
    return;
  }

  if (state.rightMode === "custom-type" && state.editor?.kind === "custom-type") {
    const { bar, inner } = buildCustomTypeBuilderCanvas();
    const scroll = el("div", "pp-canvas-scroll");
    scroll.appendChild(inner);
    canvas.append(bar, scroll);
    if (prevScroll > 0) scroll.scrollTop = prevScroll;
    return;
  }

  if (state.rightMode === "record" && state.selectedId) {
    const { inner, dock } = buildRecordDetailCanvas(overview);
    const scroll = el("div", "pp-canvas-scroll");
    scroll.appendChild(inner);
    canvas.appendChild(scroll);
    if (dock) canvas.appendChild(dock);
    if (prevScroll > 0) scroll.scrollTop = prevScroll;
    return;
  }

  const scroll = el("div", "pp-canvas-scroll");
  scroll.appendChild(buildMyCardCanvas(overview));
  canvas.appendChild(scroll);
  if (prevScroll > 0) scroll.scrollTop = prevScroll;
}

/* ============================================================
   Secondary Management Sheets (Centered Apple-Style Modal)
   ============================================================ */

function closeSheet() {
  state.sheet = null;
  renderSheet();
}

function buildModalShell(titleText, bodyNode, footerButtons = [], compact = false) {
  const s = t();
  const backdrop = el("div", "modal-backdrop");
  backdrop.addEventListener("click", (e) => {
    if (e.target === backdrop) closeSheet();
  });

  const modal = el("div", compact ? "modal-box is-compact" : "modal-box");
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");

  const head = el("div", "modal-head");
  head.appendChild(el("h2", "modal-title", titleText));
  const closeBtn = el("button", "btn btn-ghost btn-icon");
  closeBtn.type = "button";
  closeBtn.setAttribute("aria-label", s.btnClose);
  closeBtn.appendChild(createIcon("x", 15));
  closeBtn.addEventListener("click", closeSheet);
  head.appendChild(closeBtn);

  const body = el("div", "modal-body");
  body.appendChild(bodyNode);

  modal.append(head, body);
  if (footerButtons.length > 0) {
    const foot = el("div", "modal-foot");
    for (const btn of footerButtons) foot.appendChild(btn);
    modal.appendChild(foot);
  }
  backdrop.appendChild(modal);
  return backdrop;
}

function openDeleteConfirmSheet(rec) {
  state.sheet = { kind: "confirm-delete", rec, busy: false };
  renderSheet();
}

function renderDeleteConfirmSheet() {
  const s = t();
  const d = state.sheet;
  const body = document.createDocumentFragment();
  body.appendChild(el("p", "gate-sub", s.deleteConfirmBody(d.rec.title || templateLabel(d.rec.template_id))));

  const cancelBtn = el("button", "btn btn-sm", s.btnCancel);
  cancelBtn.type = "button";
  cancelBtn.addEventListener("click", closeSheet);

  const confirmBtn = el("button", "btn btn-danger-solid btn-sm", s.deleteConfirmBtn);
  confirmBtn.type = "button";
  confirmBtn.dataset.action = "confirm-delete";
  confirmBtn.disabled = d.busy;
  confirmBtn.addEventListener("click", () => {
    d.busy = true;
    renderSheet();
    handleDeleteRecord(d.rec);
  });

  return buildModalShell(s.deleteConfirmTitle, body, [cancelBtn, confirmBtn], true);
}

function renderDeleteTypeConfirmSheet() {
  const s = t();
  const d = state.sheet;
  const body = document.createDocumentFragment();
  body.appendChild(el("p", "gate-sub", s.customTypeDeleteConfirmBody(d.typeName)));

  const cancelBtn = el("button", "btn btn-sm", s.btnCancel);
  cancelBtn.type = "button";
  cancelBtn.addEventListener("click", closeSheet);

  const confirmBtn = el("button", "btn btn-danger-solid btn-sm", s.customTypeDeleteBtn);
  confirmBtn.type = "button";
  confirmBtn.dataset.action = "confirm-delete-type";
  confirmBtn.disabled = d.busy;
  confirmBtn.addEventListener("click", () => {
    d.busy = true;
    renderSheet();
    handleDeleteCustomType(d.typeId);
  });

  return buildModalShell(s.customTypeDeleteConfirmTitle, body, [cancelBtn, confirmBtn], true);
}

function openSensitivitySheet(rec) {
  state.sheet = {
    kind: "sensitivity",
    recordId: rec.id,
    pendingConfirm: null,
    error: "",
    busy: false,
  };
  renderSheet();
}

async function applySensitivityChange(field, level, confirmed) {
  const s = t();
  const d = state.sheet;
  if (!d || d.kind !== "sensitivity") return;
  d.busy = true;
  d.error = "";
  renderSheet();
  try {
    const params = {
      version: state.overview.version,
      id: d.recordId,
      level,
    };
    if (field) params.field = field;
    if (confirmed) params.confirmed = true;
    const res = await invokeAction("update_sensitivity", params);
    d.busy = false;
    d.pendingConfirm = null;
    showToast(res.toast || s.btnSave);
    await loadOverview(d.recordId);
    renderSheet();
  } catch (err) {
    d.busy = false;
    if (err?.code === "confirmation_required") {
      d.pendingConfirm = { field, level };
      renderSheet();
      return;
    }
    d.error = mapActionError(err);
    if (err?.code === "conflict" || err?.code === "locked") {
      await loadOverview(d.recordId);
    }
    renderSheet();
  }
}

function renderSensitivitySheet() {
  const s = t();
  const d = state.sheet;
  const rec = state.record && state.record.id === d.recordId ? state.record : null;
  if (!rec) return null;

  const body = document.createDocumentFragment();
  body.appendChild(el("div", "form-hint-box", s.drawerSensitivitySub));

  const legend = el("div", "sens-legend");
  for (const [name, desc] of [
    [s.level1Full, s.level1Desc],
    [s.level2Full, s.level2Desc],
    [s.level3Full, s.level3Desc],
  ]) {
    const item = el("div", "sens-legend-item");
    item.append(el("span", "sens-legend-name", name), el("span", "", `· ${desc}`));
    legend.appendChild(item);
  }
  body.appendChild(legend);

  if (d.error) body.appendChild(el("div", "form-error-box", d.error));

  if (d.pendingConfirm) {
    const panel = el("div", "confirm-panel");
    panel.append(el("div", "confirm-panel-title", s.sensConfirmTitle), el("div", "confirm-panel-body", s.sensConfirmBody));
    const acts = el("div", "confirm-panel-actions");
    const cCancel = el("button", "btn btn-xs", s.btnCancel);
    cCancel.type = "button";
    cCancel.addEventListener("click", () => {
      d.pendingConfirm = null;
      renderSheet();
    });
    const cOk = el("button", "btn btn-primary btn-xs", s.sensConfirmBtn);
    cOk.type = "button";
    cOk.dataset.action = "confirm-l1";
    cOk.addEventListener("click", () => applySensitivityChange(d.pendingConfirm.field, d.pendingConfirm.level, true));
    acts.append(cCancel, cOk);
    panel.appendChild(acts);
    body.appendChild(panel);
  }

  const levelChoices = [
    { val: 0, label: s.levelInherit },
    { val: 1, label: s.level1Short },
    { val: 2, label: s.level2Short },
    { val: 3, label: s.level3Short, l3: true },
  ];

  const makeRow = (label, currentVal, fieldKey, currentEffective) => {
    const row = el("div", "drawer-list-row");
    row.appendChild(el("span", "form-label", label));
    const pills = el("div", "sens-pills");
    for (const ch of levelChoices) {
      const btn = el("button", ch.l3 ? "sens-pill is-l3" : "sens-pill", ch.label);
      btn.type = "button";
      btn.disabled = d.busy;
      btn.setAttribute("aria-pressed", currentVal === ch.val ? "true" : "false");
      btn.addEventListener("click", () => {
        if (ch.val === 1 && currentEffective > 1) {
          d.pendingConfirm = { field: fieldKey, level: 1 };
          renderSheet();
          return;
        }
        applySensitivityChange(fieldKey, ch.val, false);
      });
      pills.appendChild(btn);
    }
    row.appendChild(pills);
    return row;
  };

  const recGroup = el("div", "pp-group-card");
  recGroup.appendChild(makeRow(s.sensRecordRow, rec.level || 0, "", rec.max_level));
  body.appendChild(recGroup);

  body.appendChild(el("div", "form-section-eyebrow", s.sensFieldsHeading));
  const fieldGroup = el("div", "pp-group-card");
  for (const f of rec.fields || []) {
    fieldGroup.appendChild(makeRow(f.label, f.level, f.key, f.level));
  }
  body.appendChild(fieldGroup);

  const closeBtn = el("button", "btn btn-primary btn-sm", s.btnClose);
  closeBtn.type = "button";
  closeBtn.addEventListener("click", closeSheet);

  return buildModalShell(s.drawerSensitivityTitle, body, [closeBtn]);
}

function openSubjectsSheet() {
  state.sheet = {
    kind: "subjects",
    editId: "",
    kindVal: "person",
    title: "",
    saving: false,
    error: "",
  };
  renderSheet();
}

function renderSubjectsSheet() {
  const s = t();
  const d = state.sheet;
  const subjects = state.overview?.subjects || [];
  const body = document.createDocumentFragment();

  body.appendChild(el("div", "form-hint-box", s.drawerSubjectsSub));
  if (d.error) body.appendChild(el("div", "form-error-box", d.error));

  const list = el("div", "pp-group-card");
  for (const subj of subjects) {
    const row = el("div", "drawer-list-row");
    const left = el("div", "drawer-list-row-left");
    left.append(
      createIcon(subj.kind === "organization" ? "building" : "user", 15),
      el("span", "", subj.title),
      el("span", "status-tag", subj.kind === "organization" ? s.subjectKindOrg : s.subjectKindPerson)
    );
    const right = el("div", "drawer-list-row-right");
    const editBtn = el("button", "btn btn-ghost btn-xs", s.btnEdit);
    editBtn.type = "button";
    editBtn.addEventListener("click", () => {
      d.editId = subj.id;
      d.kindVal = subj.kind || "person";
      d.title = subj.title;
      d.error = "";
      renderSheet();
    });
    const delBtn = el("button", "btn btn-danger btn-xs", s.btnDelete);
    delBtn.type = "button";
    delBtn.addEventListener("click", async () => {
      d.saving = true;
      d.error = "";
      renderSheet();
      try {
        const res = await invokeAction("delete_subject", { version: state.overview.version, id: subj.id });
        d.saving = false;
        showToast(res.toast || s.btnDelete);
        await loadOverview(state.selectedId);
        renderSheet();
      } catch (err) {
        d.saving = false;
        d.error = mapActionError(err);
        renderSheet();
      }
    });
    right.append(editBtn, delBtn);
    row.append(left, right);
    list.appendChild(row);
  }
  body.appendChild(list);

  body.appendChild(el("div", "form-section-eyebrow", d.editId ? s.subjectEditTitle : s.subjectAddTitle));
  const formGrid = el("div", "form-grid-2");

  const kindGrp = el("div", "form-field");
  kindGrp.appendChild(el("label", "form-label", s.subjectKindLabel));
  const kindSel = document.createElement("select");
  kindSel.className = "form-select";
  for (const [val, lbl] of [
    ["person", s.subjectKindPerson],
    ["organization", s.subjectKindOrg],
  ]) {
    const opt = document.createElement("option");
    opt.value = val;
    opt.textContent = lbl;
    if (d.kindVal === val) opt.selected = true;
    kindSel.appendChild(opt);
  }
  kindSel.addEventListener("change", (e) => {
    d.kindVal = e.target.value;
  });
  kindGrp.appendChild(kindSel);

  const nameGrp = el("div", "form-field");
  nameGrp.appendChild(el("label", "form-label", s.subjectTitleLabel));
  const nameInp = document.createElement("input");
  nameInp.className = "form-input";
  nameInp.value = d.title;
  nameInp.placeholder = s.subjectTitlePlaceholder;
  nameInp.addEventListener("input", (e) => {
    d.title = e.target.value;
  });
  nameGrp.appendChild(nameInp);
  formGrid.append(kindGrp, nameGrp);
  body.appendChild(formGrid);

  const saveSubjBtn = el("button", "btn btn-primary btn-sm", d.saving ? s.btnSaving : d.editId ? s.btnSave : s.subjectAddBtn);
  saveSubjBtn.type = "button";
  saveSubjBtn.disabled = d.saving;
  saveSubjBtn.addEventListener("click", async () => {
    const cleanTitle = d.title.trim();
    if (!cleanTitle) {
      d.error = s.formNoChanges;
      renderSheet();
      return;
    }
    d.saving = true;
    d.error = "";
    renderSheet();
    try {
      const payload = { version: state.overview.version, kind: d.kindVal, title: cleanTitle };
      if (d.editId) payload.id = d.editId;
      const res = await invokeAction("save_subject", payload);
      d.saving = false;
      d.editId = "";
      d.title = "";
      showToast(res.toast || s.btnSave);
      await loadOverview(state.selectedId);
      renderSheet();
    } catch (err) {
      d.saving = false;
      d.error = mapActionError(err);
      renderSheet();
    }
  });

  const closeBtn = el("button", "btn btn-sm", s.btnClose);
  closeBtn.type = "button";
  closeBtn.addEventListener("click", closeSheet);

  return buildModalShell(s.drawerSubjectsTitle, body, [closeBtn, saveSubjBtn]);
}

function openSecuritySheet() {
  const isPass = state.overview?.key_mode === "passphrase";
  state.sheet = {
    kind: "security",
    op: isPass ? "change_passphrase" : "enable_passphrase",
    current: "",
    next: "",
    confirm: "",
    confirmed: false,
    saving: false,
    error: "",
  };
  renderSheet();
}

function renderSecuritySheet() {
  const s = t();
  const d = state.sheet;
  const isPass = state.overview?.key_mode === "passphrase";
  const body = document.createDocumentFragment();

  const modeLabel = isPass
    ? s.modePassphrase
    : state.overview?.key_mode === "host_secret"
      ? s.modeHostSecret
      : s.modeManualKey;

  const statusGroup = el("div", "pp-group-card");
  const r = el("div", "drawer-list-row");
  r.append(el("span", "form-label", s.securityCurrentMode), el("span", "status-tag", modeLabel));
  statusGroup.appendChild(r);
  body.appendChild(statusGroup);

  if (isPass) {
    const lockNowBtn = el("button", "btn btn-sm");
    lockNowBtn.type = "button";
    lockNowBtn.append(createIcon("lock", 14), el("span", "", s.securityLockNowBtn));
    lockNowBtn.addEventListener("click", handleLockVault);
    body.appendChild(lockNowBtn);

    const tabs = el("div", "seg-tabs");
    for (const [op, label] of [
      ["change_passphrase", s.securityChangeTab],
      ["disable_passphrase", s.securityDisableTab],
    ]) {
      const btn = el("button", "seg-btn", label);
      btn.type = "button";
      btn.setAttribute("aria-pressed", d.op === op ? "true" : "false");
      btn.addEventListener("click", () => {
        d.op = op;
        d.error = "";
        renderSheet();
      });
      tabs.appendChild(btn);
    }
    body.appendChild(tabs);
  } else {
    body.appendChild(el("div", "form-section-eyebrow", s.securityEnableTab));
  }

  if (d.error) body.appendChild(el("div", "form-error-box", d.error));

  const addSecretInput = (labelText, key) => {
    const grp = el("div", "form-field");
    grp.appendChild(el("label", "form-label", labelText));
    const inp = document.createElement("input");
    inp.className = "form-input";
    inp.type = "password";
    inp.autocomplete = "off";
    inp.value = d[key] || "";
    inp.addEventListener("input", (e) => {
      d[key] = e.target.value;
    });
    grp.appendChild(inp);
    body.appendChild(grp);
  };

  if (d.op === "change_passphrase" || d.op === "disable_passphrase") {
    addSecretInput(s.securityCurrentPass, "current");
  }
  if (d.op === "enable_passphrase" || d.op === "change_passphrase") {
    addSecretInput(s.securityNewPass, "next");
    addSecretInput(s.securityConfirmPass, "confirm");
  }

  const checkRow = el("label", "form-check-row");
  const cb = document.createElement("input");
  cb.type = "checkbox";
  cb.checked = d.confirmed;
  cb.addEventListener("change", (e) => {
    d.confirmed = e.target.checked;
  });
  checkRow.append(cb, el("span", "", s.securityConfirmCheck));
  body.appendChild(checkRow);

  const cancelBtn = el("button", "btn btn-sm", s.btnCancel);
  cancelBtn.type = "button";
  cancelBtn.addEventListener("click", closeSheet);

  const applyBtn = el("button", "btn btn-primary btn-sm", d.saving ? s.btnSaving : s.securitySubmitBtn);
  applyBtn.type = "button";
  applyBtn.disabled = d.saving;
  applyBtn.addEventListener("click", async () => {
    if (!d.confirmed) {
      d.error = s.securityNeedCheck;
      renderSheet();
      return;
    }
    if (d.op !== "disable_passphrase") {
      const trimmed = d.next.trim();
      if (Array.from(trimmed).length < 8 || d.next !== d.confirm) {
        d.error = s.securityPassMismatch;
        renderSheet();
        return;
      }
    }
    d.saving = true;
    d.error = "";
    renderSheet();
    try {
      const payload = { operation: d.op, confirmed: true };
      if (d.op === "change_passphrase" || d.op === "disable_passphrase") {
        payload.current_passphrase = d.current;
      }
      if (d.op === "enable_passphrase" || d.op === "change_passphrase") {
        payload.new_passphrase = d.next;
        payload.confirm_passphrase = d.confirm;
      }
      const res = await invokeAction("security_action", payload);
      closeSheet();
      showToast(res.toast || s.btnSave);
      await loadOverview(state.selectedId);
    } catch (err) {
      d.saving = false;
      d.error = mapActionError(err);
      renderSheet();
    }
  });

  return buildModalShell(s.drawerSecurityTitle, body, [cancelBtn, applyBtn]);
}

function renderSheet() {
  const prevScroll = sheetRoot.querySelector(".modal-body")?.scrollTop || 0;
  sheetRoot.replaceChildren();
  if (!state.sheet || state.overview?.status !== "ready") return;

  let modal = null;
  if (state.sheet.kind === "sensitivity") modal = renderSensitivitySheet();
  else if (state.sheet.kind === "subjects") modal = renderSubjectsSheet();
  else if (state.sheet.kind === "security") modal = renderSecuritySheet();
  else if (state.sheet.kind === "confirm-delete") modal = renderDeleteConfirmSheet();
  else if (state.sheet.kind === "confirm-delete-type") modal = renderDeleteTypeConfirmSheet();

  if (modal) {
    sheetRoot.appendChild(modal);
    const body = modal.querySelector(".modal-body");
    if (body && prevScroll > 0) body.scrollTop = prevScroll;
  }
}

/* ============================================================
   Targeted & Full Rendering
   ============================================================ */

function renderSubjectControlOnly() {
  const existing = document.getElementById("pp-subject-control");
  if (existing && state.overview?.status === "ready") {
    existing.replaceWith(buildSubjectControl(state.overview));
  }
}

function renderListOnly() {
  const container = document.getElementById("pp-list-dynamic");
  if (container && state.overview?.status === "ready") {
    populateListDynamic(container, state.overview);
  }
}

function renderCanvasOnly() {
  const canvas = document.getElementById("pp-canvas");
  if (canvas && state.overview?.status === "ready") {
    populateCanvas(canvas, state.overview);
  }
}

function render() {
  const prevListScroll = appRoot.querySelector(".pp-list-scroll")?.scrollTop || 0;
  const prevCanvasScroll = appRoot.querySelector(".pp-canvas-scroll")?.scrollTop || 0;

  appRoot.replaceChildren();
  if (state.loading) {
    appRoot.appendChild(buildSkeleton());
    renderSheet();
    return;
  }
  if (state.loadError && !state.overview) {
    appRoot.appendChild(buildErrorGate());
    renderSheet();
    return;
  }
  const overview = state.overview;
  if (!overview || overview.status === "needs_key") {
    appRoot.appendChild(buildNeedsKeyGate());
    renderSheet();
    return;
  }
  if (overview.status === "locked_passphrase") {
    appRoot.appendChild(buildLockedGate());
    renderSheet();
    return;
  }

  const shellCls = ["pp-shell"];
  if (state.mobilePushed) shellCls.push("is-mobile-pushed");

  const shell = el("div", shellCls.join(" "));
  shell.dataset.testid = "vault-shell";

  const topbar = buildTopbar(overview);
  const workspace = el("div", "pp-workspace");
  const listCol = buildListColumn(overview);
  const canvas = buildRightCanvas(overview);

  workspace.append(listCol, canvas);
  shell.append(topbar, workspace);
  appRoot.appendChild(shell);

  const listSc = listCol.querySelector(".pp-list-scroll");
  if (listSc && prevListScroll > 0) listSc.scrollTop = prevListScroll;
  const canvasSc = canvas.querySelector(".pp-canvas-scroll");
  if (canvasSc && prevCanvasScroll > 0) canvasSc.scrollTop = prevCanvasScroll;

  renderSheet();
}

/* ============================================================
   Lifecycle & Keyboard Shortcuts
   ============================================================ */

function init() {
  subscribeTheme((theme) => {
    state.theme = theme;
  });
  subscribeInvalidate(() => {
    clearEphemeralSecrets();
    loadOverview(state.selectedId);
  });

  document.addEventListener("click", () => {
    if (state.subjectMenuOpen) {
      state.subjectMenuOpen = false;
      renderSubjectControlOnly();
    }
  });

  window.addEventListener("keydown", (e) => {
    const tag = (e.target?.tagName || "").toLowerCase();
    const inEditable = tag === "input" || tag === "textarea" || tag === "select";

    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
      e.preventDefault();
      const inp = document.getElementById("pp-search-input");
      if (inp) {
        inp.focus();
        inp.select();
      }
      return;
    }

    if (e.key === "/" && !inEditable && !e.metaKey && !e.ctrlKey && !e.altKey) {
      const inp = document.getElementById("pp-search-input");
      if (inp) {
        e.preventDefault();
        inp.focus();
      }
      return;
    }

    if (e.key === "Escape") {
      if (state.sheet) {
        closeSheet();
      } else if (state.subjectMenuOpen) {
        state.subjectMenuOpen = false;
        renderSubjectControlOnly();
      } else if (state.editor) {
        cancelEditor();
      }
    }
  });

  window.addEventListener("pagehide", () => {
    clearEphemeralSecrets();
    clearProtectedCountdown();
  });

  render();
  loadOverview();
}

init();
