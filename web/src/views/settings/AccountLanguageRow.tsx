// Settings › General › Appearance › Assistant and hub reply language (docs/protocol/i18n.md): account-wide, explicit,
// and separate from this browser's UI language. Only this control calls the Hub setting; LanguageRow stays local.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, errorText, isAbort, onCredentialChange } from "../../lib/api";
import { isDesktopApp } from "../../lib/desktop-runtime";
import { Button, Spinner, toast } from "../../ui/atoms";
import { languageSelectOptions } from "./LanguageRow";
import { Row, RowFailed } from "./SettingsParts";
import { SettingsSelect } from "./SettingsSelect";

type AccountLanguage = { locale: string; configured: boolean };
type State = "loading" | "unsupported" | AccountLanguage | { error: string };

function missingRoute(e: unknown): boolean {
  return typeof e === "object" && e !== null && "status" in e && (e.status === 404 || e.status === 405);
}

export function AccountLanguageRow() {
  const [state, setState] = useState<State>("loading");
  const [busy, setBusy] = useState(false);
  const latest = useRef(0);
  const abort = useRef<AbortController | null>(null);

  const load = useCallback(() => {
    const id = ++latest.current;
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    setBusy(false);
    setState("loading");
    api<AccountLanguage>("/settings/account-language", { signal: controller.signal }).then(
      (r) => {
        if (id === latest.current) setState(r);
      },
      (e) => {
        if (id !== latest.current || isAbort(e)) return;
        setState(missingRoute(e) ? "unsupported" : { error: errorText(e) });
      },
    );
  }, []);

  useEffect(() => {
    load();
    const stop = onCredentialChange(load);
    return () => {
      stop();
      latest.current++;
      abort.current?.abort();
    };
  }, [load]);

  const save = async (locale: string, force: boolean) => {
    if (typeof state !== "object" || !("locale" in state) || (!force && locale === state.locale)) return;
    const previous = state;
    const id = ++latest.current;
    abort.current?.abort();
    setBusy(true);
    setState({ ...previous, locale, configured: true });
    try {
      const next = await api<AccountLanguage>("/settings/account-language", { method: "PUT", json: { locale } });
      if (id === latest.current) setState(next);
    } catch (e) {
      if (id !== latest.current) return;
      setState(previous);
      if (!isAbort(e)) toast(t("language.account_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (id === latest.current) setBusy(false);
    }
  };
  const choose = (locale: string) => void save(locale, false);

  const label = t("language.account_label");
  const hint = typeof state === "object" && "locale" in state && !state.configured
    ? t("language.account_unset_hint")
    : t(isDesktopApp() ? "language.account_hint_app" : "language.account_hint");
  if (typeof state === "object" && "error" in state) {
    return (
      <div data-settings-row="account-language">
        <RowFailed text={t("language.account_load_failed")} retry={t("language.retry")} onRetry={load} />
      </div>
    );
  }
  return (
    <Row label={label} hint={state === "unsupported" ? t("language.account_unsupported") : hint} wrapHint stackOnNarrow anchor="account-language">
      {state === "loading" ? (
        <Spinner />
      ) : state === "unsupported" ? null : (
        <>
          <SettingsSelect
            value={state.locale}
            options={languageSelectOptions()}
            onChange={choose}
            disabled={busy}
            ariaLabel={label}
          />
          {state.configured ? null : (
            <Button tone="secondary" disabled={busy} onClick={() => void save(state.locale, true)} className="max-sm:w-full">
              {t("language.account_apply")}
            </Button>
          )}
        </>
      )}
    </Row>
  );
}
