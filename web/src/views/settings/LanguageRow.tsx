// Settings › General › Appearance › Language (docs/protocol/i18n.md): Match system, or one of the three languages, each by its own name.
import { useState } from "react";
import { LANG_NAMES, LANGS, languagePreference, setLanguagePreference, systemLanguage, t, type LangPreference } from "../../i18n";
import { isDesktopApp } from "../../lib/desktop-runtime";
import { Row } from "./SettingsParts";
import { SettingsSelect, settingsSelectTriggerClass, type SettingsSelectOption } from "./SettingsSelect";

export const controlClass = settingsSelectTriggerClass;

// Let the system choose a local font for names written in non-Latin scripts.
const nonLatin = /[^\p{Script=Latin}\p{Script=Common}\p{Script=Inherited}]/u;

export function languageSelectOptions(): SettingsSelectOption<typeof LANGS[number]>[] {
  return LANGS.map((l) => ({
    value: l,
    label: LANG_NAMES[l],
    lang: l,
    systemFont: nonLatin.test(LANG_NAMES[l]),
  }));
}

export function LanguageOptions() {
  return LANGS.map((l) => (
    <option key={l} value={l} lang={l} className={nonLatin.test(LANG_NAMES[l]) ? "font-system" : undefined}>
      {LANG_NAMES[l]}
    </option>
  ));
}

export function LanguageRow() {
  const [pref, setPref] = useState<LangPreference>(languagePreference);
  const choose = (p: LangPreference) => {
    setPref(p);
    setLanguagePreference(p);
  };
  const options: SettingsSelectOption<LangPreference>[] = [
    { value: "system", label: t("language.system_detail", { language: LANG_NAMES[systemLanguage()] }) },
    ...languageSelectOptions(),
  ];
  return (
    <Row label={t("language.label")} hint={t(isDesktopApp() ? "language.hint_app" : "language.hint")} wrapHint stackOnNarrow anchor="language">
      {/* on a phone under its sentence, the width of the row */}
      <SettingsSelect
        value={pref}
        options={options}
        onChange={choose}
        ariaLabel={t("language.label")}
      />
    </Row>
  );
}
