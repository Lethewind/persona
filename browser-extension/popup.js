import {
  buildAuthorizeBrowserUrl,
  checkHubHealth,
  confirmBrowserLogin,
  HubRequestError,
  normalizeHubUrl,
  pollBrowserLogin,
  revokeDeviceCredential,
  startBrowserLogin,
} from "./lib/hub-client.js";
import { renderQrSvg } from "./lib/qr-render.js";
import "./lib/actions.js";
import "./lib/hotkeys.js";
import "./lib/extension-theme.js";
import "./lib/destination-picker.js";
// Side-effect module: installs globalThis.PersonaUrlRules (classic + ESM shared).
import "./lib/url-rules.js";

const { appendRule, hostRuleForUrl, parseRules, removeRule } = globalThis.PersonaUrlRules;
import {
  clearPairing,
  clearPendingPairing,
  readPendingPairing,
  readState,
  saveHubUrl,
  savePairing,
  savePendingPairing,
  saveShowSelectionButton,
  saveAnnotateEnabled,
  saveInPageHotkeys,
  saveContextMenusEnabled,
  saveUrlRules,
} from "./lib/storage.js";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function applyI18n() {
  for (const el of document.querySelectorAll("[data-i18n]")) {
    const key = el.getAttribute("data-i18n");
    if (el.type === "submit" && el.tagName === "INPUT") el.value = msg(key);
    else el.textContent = msg(key);
  }
  const urlInput = document.getElementById("hub-url-input");
  if (urlInput) urlInput.placeholder = msg("popupServerPlaceholder");
}

const { popup, shortcuts, tools } = globalThis.PersonaActions;
const {
  webAuthSetupBtn, connectForm, connectBtn, confirmForm, confirmBtn, qrWebAuthBtn, qrBackBtn, qrRefreshBtn,
  commentForm, pickElementBtn, pickElementRetry, openPersonaBtn, shortcutsSettingsBtn,
  signOutBtn, signOutCancelBtn, signOutYesBtn, toggleSelectionBtn, toggleContextMenus,
  toggleAnnotateBtn, toggleInPageHotkeys, urlRuleCurrentSiteBtn,
} = Object.fromEntries(Object.entries(popup).map(([name, { elementId }]) => [name, document.getElementById(elementId)]));

const viewSetup = document.getElementById("view-setup");
const viewQr = document.getElementById("view-qr");
const viewConnected = document.getElementById("view-connected");
const connectedBadge = document.getElementById("connected-badge");

const hubUrlInput = document.getElementById("hub-url-input");
const setupError = document.getElementById("setup-error");

const qrBox = document.getElementById("qr-box");
const confirmNumber = document.getElementById("confirm-number");
const qrStatus = document.getElementById("qr-status");
const qrError = document.getElementById("qr-error");

const hubNameEl = document.getElementById("hub-name");
const hubUrlDisplay = document.getElementById("hub-url-display");
const commentError = document.getElementById("comment-selection-error");
const shortcutsHint = document.querySelector(".shortcuts-hint");
const urlRulesMode = document.getElementById("url-rules-mode");
const urlRulesList = document.getElementById("url-rules-list");
const urlRulesSaved = document.getElementById("url-rules-saved");
const urlRulesChips = document.getElementById("url-rules-chips");
const urlRulesEmpty = document.getElementById("url-rules-empty");
const shortcutToggleKeys = document.getElementById(shortcuts.toggle.label);
const shortcutAnnotateKeys = document.getElementById(shortcuts.annotate.label);
const pickElementStatus = document.getElementById("pick-element-status");
const pickElementStatusText = document.getElementById("pick-element-status-text");
const connectedActions = document.getElementById("connected-actions");
const signOutConfirm = document.getElementById("signout-confirm");
const signOutMessage = document.getElementById("signout-message");

let state = null;
let activeChallenge = null;
let activeHubMeta = null;
let pollTimer = null;
let flowSeq = 0;
let forceLocalSignOut = false;

function stopPolling() {
  clearTimeout(pollTimer);
  pollTimer = null;
}

function stopLoginForUpgrade(messageKey) {
  // A poll and a confirmation can be in flight together. Ignore the other reply
  // and prevent the popup from resuming this challenge when it reopens.
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  showView("setup");
  showSetupError(msg(messageKey));
  return clearPendingPairing();
}

function endChallengeWithError(messageKey) {
  // Advance flowSeq synchronously so any in-flight poll or confirmation from
  // this challenge cannot reopen confirmForm, overwrite the error, or re-poll.
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  qrBox.hidden = true;
  qrWebAuthBtn.hidden = true;
  confirmForm.hidden = true;
  qrStatus.textContent = "";
  showQrError(msg(messageKey));
  return clearPendingPairing();
}

function showView(name) {
  if (name !== "connected") {
    destinationPicker?.dispose();
    destinationPicker = null;
  }
  viewSetup.hidden = name !== "setup";
  viewQr.hidden = name !== "qr";
  viewConnected.hidden = name !== "connected";
  connectedBadge.hidden = name !== "connected";
}

function showSetupError(text) {
  setupError.textContent = text;
  setupError.hidden = !text;
}

function showQrError(text) {
  qrError.textContent = text;
  qrError.hidden = !text;
}

function setSetupBusy(busy, mode = "qr") {
  connectBtn.disabled = busy;
  webAuthSetupBtn.disabled = busy;
  connectBtn.textContent = busy && mode === "qr" ? msg("popupConnecting") : msg("popupConnectButton");
  webAuthSetupBtn.textContent = busy && mode === "web" ? msg("popupConnecting") : msg("popupWebAuthButton");
}

function renderRuleChips(rulesText) {
  const rules = parseRules(rulesText);
  urlRulesChips.textContent = "";
  urlRulesEmpty.hidden = rules.length > 0;
  for (const rule of rules) {
    const li = document.createElement("li");
    li.className = "url-rule-chip";
    const code = document.createElement("code");
    code.textContent = rule;
    const del = document.createElement("button");
    del.type = "button";
    del.className = "url-rule-remove";
    del.setAttribute("aria-label", `${msg("urlRulesRemoveRule")}: ${rule}`);
    del.textContent = "×";
    del.addEventListener("click", async () => {
      const next = removeRule(urlRulesList.value, rule);
      urlRulesList.value = next;
      await saveUrlRules({ rulesText: next });
      renderRuleChips(next);
      flashUrlRulesSaved();
    });
    li.append(code, del);
    urlRulesChips.appendChild(li);
  }
}

function renderConnected(current) {
  stopPolling();
  state = current;
  hubNameEl.textContent = current.hubName || current.hubUrl;
  hubUrlDisplay.textContent = current.hubUrl;
  toggleSelectionBtn.checked = tools.selection(current);
  toggleContextMenus.checked = tools.menus(current);
  toggleAnnotateBtn.checked = tools.picker(current);
  toggleInPageHotkeys.checked = tools.shortcuts(current);
  renderPageTools();
  urlRulesMode.value = current.urlRulesMode === "whitelist" ? "whitelist" : "blacklist";
  if (document.activeElement !== urlRulesList) {
    urlRulesList.value = current.urlRules || "";
  }
  renderRuleChips(current.urlRules || "");
  refreshCurrentSiteButton();
  void refreshAnnotationDestination();
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
  showView("connected");
}

const annotationDestination = document.getElementById("annotation-destination");
const { create: createDestinationPicker, css: destinationCss } = globalThis.PersonaDestinationPicker;
let destinationPicker = null;

async function refreshAnnotationDestination() {
  destinationPicker?.dispose();
  let tabId, pageKey;
  const picker = createDestinationPicker({
    text: msg,
    locale: chrome.i18n.getUILanguage(),
    loadTargets: () => chrome.runtime.sendMessage({ type: "persona.listDestinations" }),
    onSelect: (target) => chrome.tabs.sendMessage(tabId, { type: "persona.setDestination", pageKey, target }),
  });
  destinationPicker = picker;
  picker.setDisabled(true);
  annotationDestination.replaceChildren(picker.section);
  try {
    const [tab] = await chrome.tabs.query({ currentWindow: true, active: true });
    if (!tab?.id || !/^https?:/.test(tab.url || "")) return;
    const current = await chrome.tabs.sendMessage(tab.id, { type: "persona.getDestination" });
    if (!current?.ok || destinationPicker !== picker) return;
    tabId = tab.id;
    pageKey = current.pageKey;
    picker.setSelected(current.target);
    picker.setDisabled(false);
  } catch { /* No content script in this tab. Keep the selector disabled. */ }
}

function refreshCurrentSiteButton() {
  if (!urlRuleCurrentSiteBtn || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (chrome.runtime?.lastError) return;
    const host = hostRuleForUrl(tabs?.[0]?.url || "");
    if (host) {
      urlRuleCurrentSiteBtn.hidden = false;
      urlRuleCurrentSiteBtn.dataset.host = host;
      urlRuleCurrentSiteBtn.textContent = `${msg("urlRulesDisableCurrentSite")} (${host})`;
    } else {
      urlRuleCurrentSiteBtn.hidden = true;
    }
  });
}

function renderPageTools() {
  pickElementBtn.hidden = !toggleAnnotateBtn.checked;
  const enabled = toggleInPageHotkeys.checked;
  shortcutToggleKeys.closest(".shortcut-line").hidden = !enabled;
  shortcutAnnotateKeys.closest(".shortcut-line").hidden = !enabled || !toggleAnnotateBtn.checked;
  shortcutsHint.hidden = !enabled;
  if (enabled) refreshShortcutLabel();
}

function refreshShortcutLabel() {
  const render = (commands) => {
    for (const shortcut of Object.values(shortcuts)) {
      const el = document.getElementById(shortcut.label);
      const { text, fallback } = globalThis.PersonaHotkeys.shortcutFor(shortcut, commands);
      el.textContent = text;
      el.classList.toggle("is-fallback", fallback);
      el.title = fallback ? msg("popupShortcutFallbackTitle") : "";
    }
  };
  render([]);
  chrome.commands?.getAll?.((commands) => {
    if (!chrome.runtime?.lastError && Array.isArray(commands)) render(commands);
  });
}

if (shortcutsSettingsBtn) {
  shortcutsSettingsBtn.addEventListener("click", () => {
    // Chrome exposes no API to rebind directly; this opens the shortcuts settings page.
    const url = "chrome://extensions/shortcuts";
    if (chrome.tabs?.create) chrome.tabs.create({ url });
    else window.open(url, "_blank", "noopener");
  });
}

function prefillFromActivePersonaTab(current) {
  if (current.hubUrl || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (chrome.runtime?.lastError || hubUrlInput.value.trim()) return;
    const tab = tabs?.[0];
    if (!tab?.url || !/Persona/i.test(tab.title || "")) return;
    try {
      const u = new URL(tab.url);
      if (u.protocol === "http:" || u.protocol === "https:") {
        hubUrlInput.value = u.origin;
      }
    } catch {
      // ignore invalid active tab URLs
    }
  });
}

function renderSetup(current) {
  stopPolling();
  state = current;
  hubUrlInput.value = current.hubUrl || "";
  showSetupError("");
  setSetupBusy(false);
  showView("setup");
  prefillFromActivePersonaTab(current);
}

function renderChallengeView(challenge, { statusText = msg("popupQrHint") } = {}) {
  const rows = challenge?.qr?.rows || [];
  if (rows.length > 0) {
    qrBox.innerHTML = renderQrSvg(rows, {
      size: 184,
      label: msg("popupQrTitle"),
    });
    qrBox.hidden = false;
  } else {
    qrBox.hidden = true;
  }
  confirmForm.hidden = true;
  confirmNumber.value = "";
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirm");
  qrWebAuthBtn.hidden = false;
  qrStatus.textContent = statusText;
  showQrError("");
  showView("qr");
}

function openWebAuthTab(hubUrl, requestId) {
  const authUrl = buildAuthorizeBrowserUrl(hubUrl, requestId);
  if (!authUrl || typeof chrome === "undefined" || !chrome.tabs?.create) return;
  chrome.tabs.create({ url: authUrl });
}

async function completeSignIn(credential) {
  stopPolling();
  const hubUrl = activeHubMeta?.hubUrl || state?.hubUrl || "";
  const hubName = activeHubMeta?.hubName || "";
  await savePairing({
    hubUrl,
    hubName,
    token: credential.token,
    deviceId: credential.id,
  });
  activeChallenge = null;
  const updated = await readState();
  renderConnected(updated);
}

async function pollOnce(seq) {
  if (seq !== flowSeq || !activeChallenge || !activeHubMeta) return;
  try {
    const res = await pollBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
    });
    if (seq !== flowSeq) return;

    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    if (res.state === "scanned") {
      qrStatus.textContent = msg("popupQrScanned");
      schedulePoll(seq);
      return;
    }
    if (res.state === "confirm") {
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = false;
      qrStatus.textContent = "";
      confirmNumber.focus();
      schedulePoll(seq);
      return;
    }
    if (res.state === "denied") {
      await endChallengeWithError("popupQrDenied");
      return;
    }
    if (res.state === "voided") {
      await endChallengeWithError("popupQrVoided");
      return;
    }
    schedulePoll(seq);
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err.upgradeMessageKey) return stopLoginForUpgrade(err.upgradeMessageKey);
    if (err instanceof HubRequestError && err.status === 410) {
      await endChallengeWithError("popupQrExpired");
      return;
    }
    // Transient network hiccup: keep polling until expiry or user cancels.
    schedulePoll(seq);
  }
}

function schedulePoll(seq) {
  stopPolling();
  pollTimer = setTimeout(() => {
    void pollOnce(seq);
  }, 1500);
}

async function beginAuthFlow(rawUrl, { openWebAuth = false } = {}) {
  const normalized = normalizeHubUrl(rawUrl);
  if (!normalized) {
    showSetupError(msg("popupErrorBadUrl"));
    return;
  }

  const seq = ++flowSeq;
  stopPolling();
  showSetupError("");
  setSetupBusy(true, openWebAuth ? "web" : "qr");

  try {
    const health = await checkHubHealth(normalized);
    if (seq !== flowSeq) return;
    if (!health.supportsBrowserQrLogin) {
      setSetupBusy(false);
      showSetupError(msg("popupErrorNoQrSupport"));
      return;
    }

    await saveHubUrl(health.hubUrl);
    activeHubMeta = health;
    const latest = await readState();
    const challenge = await startBrowserLogin(health.hubUrl, {
      name: msg("popupDeviceName"),
      replaces: latest.unrevokedDeviceId || "",
    });
    if (seq !== flowSeq) return;

    activeChallenge = challenge;
    // Keep secret exclusively inside extension storage; only the public request id goes into the Web URL.
    await savePendingPairing({
      hubUrl: health.hubUrl,
      hubName: health.hubName,
      id: challenge.id,
      secret: challenge.secret,
      qr: challenge.qr || null,
      expiresAt: challenge.expires_at || "",
    });
    if (seq !== flowSeq) return;

    setSetupBusy(false);
    renderChallengeView(challenge, {
      statusText: openWebAuth ? msg("popupWebAuthWaiting") : msg("popupQrHint"),
    });
    schedulePoll(seq);
    if (openWebAuth) {
      openWebAuthTab(health.hubUrl, challenge.id);
    }
  } catch (err) {
    if (seq !== flowSeq) return;
    setSetupBusy(false);
    if (err.upgradeMessageKey) return stopLoginForUpgrade(err.upgradeMessageKey);
    showSetupError(err?.message || "Connection failed");
  }
}

connectForm.addEventListener("submit", (e) => {
  e.preventDefault();
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: false });
});

webAuthSetupBtn.addEventListener("click", () => {
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: true });
});

qrWebAuthBtn.addEventListener("click", () => {
  if (!activeChallenge || !activeHubMeta) return;
  qrStatus.textContent = msg("popupWebAuthWaiting");
  openWebAuthTab(activeHubMeta.hubUrl, activeChallenge.id);
});

qrBackBtn.addEventListener("click", async () => {
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  await clearPendingPairing();
  renderSetup(await readState());
});

qrRefreshBtn.addEventListener("click", () => {
  void beginAuthFlow(activeHubMeta?.hubUrl || hubUrlInput.value, { openWebAuth: false });
});

confirmNumber.addEventListener("input", () => {
  confirmNumber.value = confirmNumber.value.replace(/\D/g, "").slice(0, 2);
  confirmBtn.disabled = confirmNumber.value.length !== 2;
});

confirmForm.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!activeChallenge || !activeHubMeta || confirmNumber.value.length !== 2) return;
  const seq = flowSeq;
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirming");
  showQrError("");
  try {
    const res = await confirmBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
      number: confirmNumber.value,
    });
    if (seq !== flowSeq) return;
    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err.upgradeMessageKey) return stopLoginForUpgrade(err.upgradeMessageKey);
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
    if (err instanceof HubRequestError && err.state === "voided") {
      await endChallengeWithError("popupQrVoided");
      return;
    }
    if (err instanceof HubRequestError && err.status === 410) {
      await endChallengeWithError("popupQrExpired");
      return;
    }
    showQrError(err?.message || "Confirmation failed");
  }
});

commentForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  commentError.hidden = true;
  let key = "errorContextInvalidated";
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (!tab?.id || !/^https?:/i.test(tab.url || "")) {
      key = "popupPickElementUnsupportedPage";
    } else {
      const reply = await chrome.tabs.sendMessage(tab.id, { type: popup.commentForm.message });
      if (reply?.ok) {
        window.close();
        return;
      }
      if (reply?.reason === "no-selection") key = "errorNoSelection";
      if (reply?.reason === "url-blocked") key = "popupPickElementBlockedSite";
    }
  } catch { /* The tab may not have a content script after an update. */ }
  commentError.textContent = msg(key);
  commentError.hidden = false;
});

toggleSelectionBtn.addEventListener("change", () => saveShowSelectionButton(toggleSelectionBtn.checked));
toggleContextMenus.addEventListener("change", () => saveContextMenusEnabled(toggleContextMenus.checked));
toggleAnnotateBtn.addEventListener("change", async () => {
  await saveAnnotateEnabled(toggleAnnotateBtn.checked);
  hidePickerStatus();
  renderPageTools();
});
toggleInPageHotkeys.addEventListener("change", async () => {
  await saveInPageHotkeys(toggleInPageHotkeys.checked);
  renderPageTools();
});

let pickerTargetTabId = null;

function showPickerStatus(messageKey, { retry = false } = {}) {
  pickElementStatusText.textContent = msg(messageKey);
  pickElementStatus.hidden = false;
  pickElementRetry.hidden = !retry;
}

function hidePickerStatus() {
  if (pickElementStatus) pickElementStatus.hidden = true;
  if (pickElementRetry) pickElementRetry.hidden = true;
}

function sendPickerStart(tabId, attempt = 0) {
  if (!toggleAnnotateBtn.checked) return;
  chrome.tabs.sendMessage(tabId, { type: popup.pickElementBtn.message }, (res) => {
    const err = chrome.runtime?.lastError;
    if (err || !res) {
      // Right after a reload the content script is not listening yet; retry briefly.
      if (attempt < 12) {
        setTimeout(() => sendPickerStart(tabId, attempt + 1), 250);
        return;
      }
      showPickerStatus("popupPickElementStaleHint", { retry: true });
      return;
    }
    if (res.ok) {
      hidePickerStatus();
      window.close();
      return;
    }
    if (res.reason === "url-blocked") {
      showPickerStatus("popupPickElementBlockedSite");
    } else if (res.reason === "disabled") {
      showPickerStatus("popupPickElementDisabledHint");
    } else {
      showPickerStatus("popupPickElementStaleHint", { retry: true });
    }
  });
}

function launchPickerForActiveTab() {
  hidePickerStatus();
  if (!toggleAnnotateBtn.checked) return;
  try {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      const tab = tabs?.[0];
      if (!tab?.id) {
        showPickerStatus("popupPickElementNoTab");
        return;
      }
      if (!/^https?:/i.test(tab.url || "")) {
        showPickerStatus("popupPickElementUnsupportedPage");
        return;
      }
      pickerTargetTabId = tab.id;
      sendPickerStart(tab.id);
    });
  } catch {
    showPickerStatus("popupPickElementStaleHint", { retry: true });
  }
}

if (pickElementBtn) {
  pickElementBtn.addEventListener("click", launchPickerForActiveTab);
}

if (pickElementRetry) {
  pickElementRetry.addEventListener("click", () => {
    const tabId = pickerTargetTabId;
    if (!tabId) return;
    hidePickerStatus();
    try {
      chrome.tabs.reload(tabId, () => {
        if (chrome.runtime?.lastError) {
          showPickerStatus("popupPickElementStaleHint", { retry: true });
          return;
        }
        // Give the reloaded document time to reach document_idle, then poll.
        setTimeout(() => sendPickerStart(tabId), 700);
      });
    } catch {
      showPickerStatus("popupPickElementStaleHint", { retry: true });
    }
  });
}

let urlRulesSaveTimer = null;
let urlRulesSavedTimer = null;
function flashUrlRulesSaved() {
  if (!urlRulesSaved) return;
  urlRulesSaved.hidden = false;
  clearTimeout(urlRulesSavedTimer);
  urlRulesSavedTimer = setTimeout(() => {
    urlRulesSavedTimer = null;
    urlRulesSaved.hidden = true;
  }, 1400);
}

urlRulesMode.addEventListener("change", async () => {
  await saveUrlRules({ mode: urlRulesMode.value });
  flashUrlRulesSaved();
});

urlRulesList.addEventListener("input", () => {
  renderRuleChips(urlRulesList.value);
  clearTimeout(urlRulesSaveTimer);
  urlRulesSaveTimer = setTimeout(async () => {
    urlRulesSaveTimer = null;
    await saveUrlRules({ rulesText: urlRulesList.value });
    flashUrlRulesSaved();
  }, 350);
});

if (urlRuleCurrentSiteBtn) {
  urlRuleCurrentSiteBtn.addEventListener("click", async () => {
    const host = urlRuleCurrentSiteBtn.dataset.host || "";
    if (!host) return;
    const next = appendRule(urlRulesList.value, host);
    urlRulesList.value = next;
    urlRulesMode.value = "blacklist";
    await saveUrlRules({ mode: "blacklist", rulesText: next });
    renderRuleChips(next);
    flashUrlRulesSaved();
  });
}

openPersonaBtn.addEventListener("click", () => {
  if (state?.hubUrl) {
    chrome.tabs.create({ url: state.hubUrl });
  }
});

signOutBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutMessage.textContent = msg("popupSignOutConfirm");
  signOutYesBtn.textContent = msg("popupSignOutYes");
  connectedActions.hidden = true;
  signOutConfirm.hidden = false;
});

signOutCancelBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
});

signOutYesBtn.addEventListener("click", async () => {
  const current = await readState();
  if (forceLocalSignOut) {
    await clearPairing({ unrevokedDeviceId: current.deviceId });
    renderSetup(await readState());
    return;
  }
  signOutYesBtn.disabled = true;
  const revoke = await revokeDeviceCredential(current.hubUrl, current.token, current.deviceId);
  signOutYesBtn.disabled = false;
  if (revoke.ok) {
    await clearPairing();
    renderSetup(await readState());
    return;
  }
  forceLocalSignOut = true;
  signOutMessage.textContent = revoke.upgradeMessageKey
    ? msg("popupSignOutUpgrade", [msg(revoke.upgradeMessageKey)])
    : msg("popupSignOutRevokeFailed", [revoke.error || "Network error"]);
  signOutYesBtn.textContent = msg("popupSignOutAnyway");
});

window.addEventListener("unload", () => {
  destinationPicker?.dispose();
  flowSeq++;
  stopPolling();
});

globalThis.PersonaExtensionTheme.apply(document, destinationCss);
applyI18n();
readState().then(async (current) => {
  if (current.hubUrl && current.token) {
    renderConnected(current);
    return;
  }
  const pending = await readPendingPairing();
  if (pending) {
    state = current;
    hubUrlInput.value = pending.hubUrl;
    activeHubMeta = { hubUrl: pending.hubUrl, hubName: pending.hubName || pending.hubUrl };
    activeChallenge = {
      id: pending.id,
      secret: pending.secret,
      qr: pending.qr,
      expires_at: pending.expiresAt,
    };
    const seq = ++flowSeq;
    renderChallengeView(activeChallenge, { statusText: msg("popupWebAuthWaiting") });
    void pollOnce(seq);
    return;
  }
  renderSetup(current);
});
