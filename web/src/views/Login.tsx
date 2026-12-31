import { lazy, Suspense, useEffect, useState } from "react";
import { ApiError, errorText } from "../lib/api";
import { pair } from "../lib/auth";
import { isDesktopApp } from "../lib/desktop-runtime";
import { checkSignInInput } from "../lib/login-link";
import { here, rememberHub } from "../lib/hubs";
import { hubToRemember } from "../lib/desktop-hub-rosters";
import { Button, cx, Spinner } from "../ui/atoms";
import { DisclosureSection } from "../ui/DisclosureSection";
import { Icon } from "../ui/icons";
import { OtherHubs } from "./Hubs";
import { t } from "../i18n";
import { useSignInIdentity } from "../lib/signin-identity";
import type { PasswordState } from "../lib/password";
import { SignInHeader, useSignInAccentStyle } from "./SignInHeader";

import { BrowserLoginQR } from "./BrowserLoginQR";

const PasswordLogin = lazy(() => import("./PasswordLogin").then((m) => ({ default: m.PasswordLogin })));

// what went wrong, under the button of the form it came from (the link's, or the master key's)
const formError = "text-center text-[12.5px] leading-snug text-red";

// The platform paths the Help panel lists for the copy-a-sign-in-link flow (step 1): each uses the menu names of
// that platform's current Settings (web lists Devices at the top of Settings, Android nests it under Advanced; Apple's
// link flow is Devices & Persona Server › Devices & Pairing › Devices › Connect New Device › Browser). The QR scan
// hint instead uses the unified login.path_scan_signin key for the one-tap Settings-root scanner row shared across
// iPhone/iPad, Android, and HarmonyOS.
const PLATFORM_PATHS: readonly (readonly [string, string])[] = [
  ["login.platform_web", "login.path_web_devices"],
  ["login.platform_apple", "login.path_apple_devices"],
  ["login.platform_android", "login.path_android_devices"],
];

// Sign in without a terminal (docs/assistant/onboarding.md 4.2, 4.5): first a login link from a device that is already
// signed in (Settings › Devices › Connect a new device › Browser makes a `#token=jp_…` link: opened here it
// signs in by itself, App.tsx), then a pasted link. The QR panel is the default first screen (the WhatsApp/Telegram
// pattern, UX review G4): this browser shows a code the Persona phone app scans. The hub's own master key is a folded
// advanced method and the page never prints its file path or shell commands (G1); the CLI recipes stay in the
// operations docs. `error` is what went wrong with a token that came in the link. Each form says what went wrong under
// its own button, and editing its field takes that away (web usability audit item 41).
export function Login({ onDone, error: linkError = "" }: { onDone: () => void; error?: string }) {
  const [passwordMode, setPasswordMode] = useState(false);
  // The hub's self-reported name for the identity line (D3); the host is the synchronous fallback.
  const [hubName, setHubName] = useState("");
  const host = typeof window === "undefined" ? "" : window.location.host;
  // The authoritative address includes the reverse-proxy sub-path (BASE); the bare host alone would not distinguish
  // two hubs on one origin under different prefixes (round-2 finding 2).
  const address = here();
  const signIn = useSignInIdentity();
  const accent = useSignInAccentStyle(signIn.identity);
  useEffect(() => {
    let live = true;
    import("../lib/password")
      .then((m) => m.passwordApi<PasswordState>("/state"))
      .then((s) => {
        if (!live) return;
        setPasswordMode(s.enabled);
        const name = s.hub_name?.trim().slice(0, 64) ?? "";
        if (name) {
          setHubName(name);
          void rememberHub(hubToRemember(), name);
        }
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, []);
  useEffect(() => void rememberHub(hubToRemember()), []);

  const [link, setLink] = useState("");
  const [master, setMaster] = useState("");
  const [busy, setBusy] = useState<"" | "link" | "master">("");
  // the link form's error (a shape problem or a link's token that didn't work starts there) and the master key's
  const [error, setError] = useState(linkError);
  const [masterError, setMasterError] = useState("");
  // G4: the QR code is the default panel so the first screen already shows the code a phone scans.
  const [panel, setPanel] = useState<"qr" | "help" | "advanced" | null>("qr");

  const submitLink = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    // Shape check first (G3): a typo or a foreign page gets its own message instead of a hub rejection.
    const check = checkSignInInput(link);
    if (check.kind !== "ready") {
      setError(t(check.kind === "malformed" ? "login.err_link_format" : "login.err_link_not_persona"));
      return;
    }
    setBusy("link");
    setError("");
    try {
      await pair(check.value);
      onDone();
    } catch (err) {
      const msg = errorText(err);
      // Only a 401/invalid-token means the link itself is bad; a 403 (e.g. master_token_local_only) is a different
      // refusal and keeps the server's wording (review round 1, verified-good note).
      const invalid = (err instanceof ApiError && err.status === 401) || msg === "invalid token";
      setError(invalid ? t("login.invalid_link") : msg);
      // The pasted link carries a credential: drop it from the field after an auth rejection so the token is not left
      // visible in the form (round-2 finding 6). Network/other failures keep the value for a quick retry.
      if (invalid) setLink("");
    } finally {
      setBusy("");
    }
  };

  const submitMaster = async (e: React.FormEvent) => {
    e.preventDefault();
    const tok = master.trim();
    if (!tok || busy) return;
    setBusy("master");
    setMasterError("");
    try {
      await pair(tok);
      onDone();
    } catch (err) {
      const msg = errorText(err);
      const invalid = (err instanceof ApiError && err.status === 401) || msg === "invalid token";
      setMasterError(invalid ? t("login.invalid_token") : msg);
    } finally {
      setBusy("");
    }
  };

  const desktop = isDesktopApp();
  const field = "flex min-h-11 items-center gap-2 rounded-control bg-inset px-3 shadow-hairline focus-within:shadow-[0_0_0_1px_var(--line-strong)]";
  // Sans for the pasted link/key: the value and the placeholder use one typeface (UX review G3 noted the mono/sans mix).
  const input = "min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3";

  return (
    // Top-anchored rather than vertically centered: opening a panel changes the column's height, and centering the
    // whole column moved the logo by ~200px (UX review D2). The brand header and the link field stay at one y in both
    // the link/QR modes and the connection-password mode (round-2 finding 3).
    <div className="flex min-h-full justify-center bg-page px-5 py-10 sm:py-14" style={accent.style}>
      <div className="w-full max-w-[400px]" style={{ animation: "fade-up 450ms cubic-bezier(0.23,1,0.32,1) both" }}>
        <SignInHeader identity={signIn.identity} ready={signIn.ready} hubName={hubName} host={host} address={address} />

        {passwordMode ? (
          <>
            <Suspense fallback={<div className="flex justify-center py-6"><Spinner /></div>}>
              <PasswordLogin onDone={onDone} error={linkError} embedded hasAccent={accent.hasAccent} />
            </Suspense>
            <button
              type="button"
              onClick={() => setPasswordMode(false)}
              className="mx-auto mt-4 block text-meta text-ink-2 hover:underline"
            >
              {t("login.password_pairing")}
            </button>
          </>
        ) : (
          <>
            <div className="rounded-card bg-surface shadow-card">
              <form onSubmit={submitLink} aria-labelledby="login-title" className="p-2">
                <div className="flex items-center gap-2">
                  <label className={cx(field, "min-w-0 flex-1")}>
                    <Icon name="link" size={14} className="text-ink-3" />
                    <input
                      autoFocus={typeof document === "undefined" || !document.documentElement.classList.contains("is-spatial")}
                      // The pasted value is a credential-bearing link; mask it like a secret (round-2 finding 6).
                      type="password"
                      value={link}
                      onChange={(e) => {
                        setLink(e.target.value);
                        setError("");
                      }}
                      placeholder={t("login.link_placeholder")}
                      aria-label={t("login.link_placeholder")}
                      aria-describedby="login-link-error"
                      aria-invalid={error ? true : undefined}
                      autoComplete="off"
                      autoCapitalize="off"
                      spellCheck={false}
                      className={input}
                    />
                  </label>
                  <Button
                    type="submit"
                    tone={accent.hasAccent ? "accent" : "primary"}
                    disabled={!link.trim() || busy !== ""}
                    aria-label={t("login.sign_in")}
                    title={t("login.sign_in")}
                    className={cx(
                      "min-h-11 w-11 shrink-0 !p-0",
                      accent.hasAccent && "dark:disabled:bg-hover-2 dark:disabled:text-ink-3 dark:disabled:shadow-hairline dark:disabled:opacity-70",
                    )}
                  >
                    {busy === "link" ? <Spinner /> : <Icon name="arrowRight" size={20} />}
                  </Button>
                </div>
                {/* The error takes its natural height only when there is one: a permanent two-line slot left a visible
                    ~40 px hole under the field at rest (#27390). The paragraph stays mounted for aria and the
                    tests, but an empty one has no height or top margin. The column is top-anchored (see the shell
                    below), so the brand header and title never move when the line appears; editing clears it. */}
                <p id="login-link-error" className={cx(formError, error && "mt-2")} role="alert">
                  {error}
                </p>
              </form>
            </div>

            <div className="mt-5 flex justify-center gap-3">
              {([
                ["qr", "phone", "login.qr_short", "login.qr_open"],
                ["help", "info", "login.help_short", "login.get_link"],
                ["advanced", "key", "login.key_short", "login.advanced"],
              ] as const).map(([id, icon, caption, titleKey]) => (
                <button
                  key={id}
                  type="button"
                  title={t(titleKey)}
                  aria-label={t(titleKey)}
                  aria-expanded={panel === id}
                  aria-controls={`login-${id}`}
                  onClick={() => setPanel(panel === id ? null : id)}
                  className="group flex min-w-16 flex-col items-center gap-1.5 rounded-control text-meta text-ink-2"
                >
                  <span
                    className={cx(
                      "grid size-11 place-items-center rounded-full bg-surface shadow-hairline group-hover:bg-hover",
                      panel === id && "bg-field ring-1 ring-current",
                    )}
                  >
                    <Icon name={icon} size={20} />
                  </span>
                  {t(caption)}
                </button>
              ))}
            </div>

            <div id="login-qr" className="mt-4" hidden={panel !== "qr"}>
              {panel === "qr" && <BrowserLoginQR onDone={onDone} />}
            </div>

            <div id="login-help" hidden={panel !== "help"} className="mt-4 rounded-card bg-surface p-4 text-meta text-ink-2 shadow-card">
              <h2 className="mb-2 font-semibold text-ink">{t("login.get_link")}</h2>
              <p className="leading-relaxed">{t(desktop ? "login.help_intro_app" : "login.help_intro")}</p>
              <ol className="mt-2 list-decimal space-y-2 pl-5 leading-relaxed">
                <li>
                  {t("login.help_step1")}
                  <div className="mt-1.5 space-y-1.5">
                    {PLATFORM_PATHS.map(([labelKey, pathKey]) => (
                      <div key={pathKey} className="flex flex-col gap-0.5">
                        <span className="font-medium text-ink">{t(labelKey)}</span>
                        <span className="text-label leading-relaxed text-ink-2">{t(pathKey)}</span>
                      </div>
                    ))}
                  </div>
                </li>
                <li>{t(desktop ? "login.help_step2_app" : "login.help_step2")}</li>
              </ol>
              <p className="mt-2 leading-relaxed">{t("login.help_scan")}</p>
              <p className="mb-3 mt-3">{t(desktop ? "login.credential_note_app" : "login.credential_note")}</p>
              <DisclosureSection
                headerClassName="flex w-full min-w-0 items-center gap-2 py-2"
                bodyClassName="space-y-1.5 px-3 pb-2 text-label leading-relaxed text-ink-2"
                header={t("login.no_hub")}
              >
                <p>{t("login.no_hub_what")}</p>
                <p>{t(desktop ? "login.no_hub_yours_app" : "login.no_hub_yours")}</p>
                <p>{t("login.no_hub_others")}</p>
              </DisclosureSection>
            </div>

            <div id="login-advanced" hidden={panel !== "advanced"} className="mt-4 rounded-card bg-surface p-4 shadow-card">
              <form onSubmit={submitMaster} aria-label={t("login.connect")}>
                <p className="flex items-start gap-1.5 text-label leading-relaxed text-ink-2">
                  <Icon name="warning" size={13} className="mt-0.5 shrink-0 text-orange" />
                  <span>{t(desktop ? "login.master_warning_app" : "login.master_warning")}</span>
                </p>
                <p className="mt-2 text-label leading-relaxed text-ink-2">{t("login.master_how")}</p>
                <button
                  type="button"
                  onClick={() => setPanel("help")}
                  className="mt-1 inline-flex items-center gap-1 py-1 text-meta font-medium text-accent hover:underline"
                >
                  <Icon name="info" size={14} />
                  {t("login.get_link")}
                </button>
                <div className="mt-2 rounded-card bg-surface p-1.5 shadow-card">
                  <label className={field}>
                    <Icon name="key" size={14} className="text-ink-3" />
                    <input
                      type="password"
                      value={master}
                      onChange={(e) => {
                        setMaster(e.target.value);
                        setMasterError("");
                      }}
                      placeholder={t("login.master_placeholder")}
                      aria-label={t("login.master_placeholder")}
                      autoComplete="off"
                      className={input}
                    />
                  </label>
                  <Button type="submit" tone="secondary" disabled={!master.trim() || busy !== ""} className="mt-1.5 min-h-11 w-full">
                    {busy === "master" ? <Spinner /> : t("login.connect")}
                  </Button>
                </div>
                <p className={`mt-2 ${formError}`} role="alert">
                  {masterError}
                </p>
              </form>
            </div>

            <OtherHubs />
          </>
        )}
      </div>
    </div>
  );
}
