// Settings › Advanced › Appearance's "Theme color", "Font" and "Sidebar icons" (#13398), and General's "Text size"
// (ui/look.ts; the app's ThemeColorPicker and StyleSettingsPage's "Text size"), plus General's "Recent chats in the
// sidebar" (lib/sidebar-recent.ts). Moving the rows changed no component and no browser storage key.
import { useContext, useId, useState, useSyncExternalStore, type ComponentProps, type CSSProperties } from "react";
import { t } from "../../i18n";
import { Button, cx } from "../../ui/atoms";
import { pageToken } from "../../ui/page-token";
import { setTone, TONES, useTone, type Scheme, type Tone } from "../../ui/tone";
import { useActiveExtensionTheme } from "../../ui/ExtensionThemePicker";
import { contentThemeKey } from "../../ui/extension-theme-choice";
import { PaletteContext } from "../../ui/extension-theme-provider";
import { Icon } from "../../ui/icons";
import {
  ACCENT_PRESETS, accentTokens, PRESET_COLORS, setTextSize,
  SURFACE_STYLES, TEXT_SIZES, useAccentChoice, useGlassTranslucency, usePersonaAccent, useSurfaceStyle, useTextSize,
  type AccentChoice, type Pair, type SurfaceStyle, type TextSize,
  TRAY_HEIGHTS, useTrayHeight, type TrayHeight,
  setAccentChoice, setGlassTranslucency, setSurfaceStyle, setTrayHeight,
  CHAT_WIDTHS, CHAT_COMPOSER_WIDTHS, type ChatWidth, type ChatComposerWidth,
  setReplyHighlight, useReplyHighlight,
} from "../../ui/look";
import { saveDisplayEdits, useDisplayLayout, useRecentChatsSetting, useTopicsBarSetting, visibilityEdit } from "../display-placement-edits";
import { PHONE } from "../../lib/viewport";
import { webUIPlacementScope } from "../../lib/ui-placements-projection";
import { uIPlacementID } from "../../lib/ui-placements-wire";
import { MESSAGE_FOOTER_REGION, resolveMessageFooterPlacements } from "../chat/message-footer-placements";
import { NAV_SIDEBAR_USAGE, projectSidebarFooter, SIDEBAR_FOOTER_REGION } from "../sidebar-placements";
import { setChatComposerWidth, setChatWidth, useChatComposerWidth, useChatWidth } from "../../ui/look-chat";
import { useSidebarConversationTreeEnabled, writeSidebarConversationTreeEnabled } from "../../lib/sidebar-conversation-tree";
import {
  DIRECTIONS_ORDER_OPTIONS,
  setDirectionsOrder,
  setSidebarTimeSort,
  TIME_SORT_MODES,
  useDirectionsOrder,
  useSidebarTimeSort,
  type DirectionsOrder,
  type SidebarTimeSortMode,
} from "../../lib/sidebar-time-sort";
import { USAGE_ALERT_MAX, USAGE_ALERT_MIN, useSidebarUsageMode, useUsageAlertAt, type SidebarUsageMode } from "../../lib/sidebar-usage";
import { setSidebarUsageMode, setUsageAlertAt, SIDEBAR_USAGE_MODES, USAGE_ALERT_STEP } from "../../lib/sidebar-usage-settings";
import {
  COMPOSER_QUOTA_WINDOWS,
  setComposerQuotaWindow,
  useComposerQuotaWindow,
  type ComposerQuotaWindow,
} from "../../lib/composer-quota-window";
import { setSidebarIconMode, useSidebarIconMode } from "../../lib/sidebar-icons";
import {
  AGENT_ICON_BACKDROPS,
  setAgentEngineBadgeShown,
  setAgentIconBackdrop,
  useAgentEngineBadgeShown,
  useAgentIconBackdrop,
  type AgentIconBackdrop,
} from "../../lib/agent-avatar-style";
import { setPhoneNavMode, usePhoneNavMode } from "../../lib/phone-nav";
import { NAV_RAIL_SIDES, setNavRailSide, useNavRailSide, type NavRailSide } from "../../lib/nav-rail-side";
import {
  setTurnLoadingIcon,
  setTurnLoadingSurface,
  TURN_LOADING_ICONS,
  TURN_LOADING_SURFACES,
  useTurnLoadingIcon,
  useTurnLoadingSurface,
  type TurnLoadingIcon,
  type TurnLoadingSurface,
} from "../../lib/turn-loading-style";
import { TurnStatusCapsuleBody as TurnStatusCapsule, TurnStatusLeading } from "../chat/TurnStatusCapsuleBody";
import { setAssistantTokenSpeedShown, useAssistantTokenSpeed } from "../../lib/assistant-token-speed";
import { usePersona } from "../assistant/Persona";
import { Segmented } from "../assistant/parts";
import { SegmentedTrack } from "../../ui/Segmented";
import { Slider } from "../../ui/Slider";
import { AgentIconPreview, ChatWidthPreview, PhoneNavPreviews, ReplyHighlightPreviews, SidebarConversationTreePreview, SidebarIconPreviews, TrayHeightPreview, WindowMaterialPreview } from "./AppearanceVisualPreviews";
import { CompactRowHints, Row, settingsFieldClass, Switch } from "./SettingsParts";
import { FONT_FALLBACKS, FONT_PRESETS, FONT_SERIF, fontFamily, quoteFont, setBrowserFonts, useFontSettings, validFontFamily, type FontChoice, type FontKind, type FontPreference } from "../../ui/font-preference";
import { useFontAvailability } from "../../ui/font-availability";
import { refreshSharedFonts, saveFontChoice, useFontSync } from "../../ui/font-sync";

function subscribeScheme(l: () => void) {
  const o = new MutationObserver(l);
  o.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
  return () => o.disconnect();
}
const darkNow = () => document.documentElement.classList.contains("dark");

/** Resolve each miniature against its own surface, even when the page uses the opposite scheme. */
function previewColors(c: AccentChoice, personaAccent: Pair | null, scheme: Scheme, tone: Tone) {
  const preset = c === "default" || c === "persona" ? undefined : PRESET_COLORS[c];
  const pair = c === "persona" ? personaAccent : preset?.accent;
  if (!pair) return { accent: pageToken("accent", scheme, tone), bubble: pageToken("user-bubble", scheme, tone) };
  const tokens = accentTokens(pair, preset?.bubble, { [scheme]: tone })[scheme];
  return { accent: tokens["--accent"], bubble: tokens["--user-bubble"].replace("var(--surface)", pageToken("surface", scheme, tone)) };
}

const checkColor = (scheme: Scheme) => pageToken(scheme === "dark" ? "ink" : "surface", "light");

/**
 * "Theme color": "Default" (the page's own blue), "Match avatar" when the persona brings colors (or it is the choice already, so it stays in
 * sight), then the fixed colors, each a disc of its accent with where it comes from under its name.
 */
export function ThemeColorPicker() {
  const choice = useAccentChoice();
  const tones = { light: useTone("light"), dark: useTone("dark") };
  const personaAccent = usePersonaAccent();
  const persona = usePersona();
  const extension = useActiveExtensionTheme();
  const scheme = useSyncExternalStore(subscribeScheme, darkNow) ? "dark" : "light";
  const options: AccentChoice[] = ["default", ...(personaAccent || choice === "persona" ? (["persona"] as const) : []), ...ACCENT_PRESETS];
  const disc = (c: AccentChoice) => previewColors(c, personaAccent, scheme, tones[scheme]).accent;
  const sub = (c: AccentChoice) => (c === "persona" ? (personaAccent ? persona.name : t("ui-look.persona_none")) : t(`ui-look.${c}_sub`));
  return (
    <div className="px-4 py-3" data-settings-row="theme-color">
      <div className="text-[13px] text-ink">{t("ui-look.accent")}</div>
      <div className="mt-0.5 text-[11.5px] text-ink-3">{t("ui-look.accent_hint")}</div>
      <div role="radiogroup" aria-label={t("ui-look.accent")} className="mt-3 grid grid-cols-4 gap-x-1 gap-y-3 sm:grid-cols-5">
        {options.map((c) => {
          const selected = c === choice;
          const color = disc(c);
          return (
            <button
              key={c}
              type="button"
              role="radio"
              aria-checked={selected}
              aria-label={t("ui-look.swatch_label", { name: t(`ui-look.${c}`), origin: sub(c) })}
              onClick={() => !selected && setAccentChoice(c)}
              className="group flex min-w-0 flex-col items-center gap-1.5 rounded-control px-0.5 py-1 transition-colors hover:bg-hover"
            >
              <span
                className="flex size-10 items-center justify-center rounded-full p-[3px] transition-shadow duration-150"
                style={selected ? { boxShadow: `inset 0 0 0 2px ${color}` } : undefined}
              >
                {/* the disc is data (a color to choose), like the persona picker's swatches */}
                <span className="flex size-full items-center justify-center rounded-full shadow-hairline" style={{ background: color, color: checkColor(scheme) }}>
                  {selected && <Icon name="check" size={14} stroke={2.6} />}
                </span>
              </span>
              {/* a color's name wraps in a phone's four columns rather than being cut ("システムブルー") */}
              <span className={cx("max-w-full text-center text-[12px] break-words", selected ? "font-medium text-ink" : "text-ink-2")}>{t(`ui-look.${c}`)}</span>
              <span className="-mt-1 max-w-full truncate text-[11px] whitespace-nowrap text-ink-3">{sub(c)}</span>
            </button>
          );
        })}
      </div>
      {extension && <p className="mt-2.5 text-[11.5px] leading-relaxed text-ink-3">{t("ui-look.extension_over", { name: extension.name })}</p>}
    </div>
  );
}

/** Markdown colors are a reading preference, not part of the interface accent. */
export function ReplyHighlightRow() {
  const value = useReplyHighlight();
  const palette = useContext(PaletteContext);
  const contentTheme = palette.content.find((theme) => contentThemeKey(theme) === palette.selected);
  const extension = useActiveExtensionTheme() ?? contentTheme;
  return (
    <>
      <ReplyHighlightPreviews value={value} onChange={setReplyHighlight} />
      {extension && <p className="px-4 pb-2 text-submeta leading-relaxed text-ink-3">{t("ui-look.reply_highlight_extension_over", { name: extension.name })}</p>}
    </>
  );
}

/** "Text size": "Small" / "Standard" / "Large", the whole page's text (src/lib/text-scale.ts). */
export function TextSizeRow() {
  const size = useTextSize();
  return (
    <Row label={t("ui-look.text_size")} hint={t("ui-look.text_size_hint")} wrapHint anchor="text-size">
      <Segmented<TextSize> label={t("ui-look.text_size")} value={size} options={TEXT_SIZES.map((v) => ({ v, label: t(`ui-look.${v}`) }))} onChange={setTextSize} />
    </Row>
  );
}

/** "Chat width" and "Message box width": how wide the conversation reads, and whether the message box matches it or
 *  overhangs it by 64 px (ui/look.ts, styles.css). One live sketch below both controls. */
export function ChatWidthRows() {
  const width = useChatWidth();
  const composer = useChatComposerWidth();
  const widthLabel = t("ui-look.chat_width");
  const composerLabel = t("ui-look.chat_composer_width");
  return (
    <CompactRowHints.Provider value={false}>
      <Row label={widthLabel} hint={t("ui-look.chat_width_hint")} wrapHint wrapLabel stackOnNarrow anchor="chat-width">
        <Segmented<ChatWidth> label={widthLabel} value={width} options={CHAT_WIDTHS.map((v) => ({ v, label: t(`ui-look.chat_width_${v}`) }))} onChange={setChatWidth} />
      </Row>
      <Row label={composerLabel} hint={t("ui-look.chat_composer_hint")} wrapHint wrapLabel stackOnNarrow anchor="chat-composer-width">
        <Segmented<ChatComposerWidth> label={composerLabel} value={composer} options={CHAT_COMPOSER_WIDTHS.map((v) => ({ v, label: t(`ui-look.chat_composer_${v}`) }))} onChange={setChatComposerWidth} />
      </Row>
      <ChatWidthPreview width={width} composer={composer} />
    </CompactRowHints.Provider>
  );
}

export function TrayHeightRow() {
  const label = t("ui-look.tray_height");
  const height = useTrayHeight();
  return (
    <CompactRowHints.Provider value={false}>
      <Row label={label} hint={t("ui-look.tray_height_hint")} wrapHint wrapLabel stackOnNarrow anchor="tray-height">
        <Segmented<TrayHeight> label={label} value={height} options={TRAY_HEIGHTS.map((v) => ({ v, label: `${v}%` }))} onChange={setTrayHeight} />
      </Row>
      <TrayHeightPreview value={height} onChange={setTrayHeight} />
    </CompactRowHints.Provider>
  );
}

/** "Directions order": default manual drag-and-drop order, or opt-in sorting by recent activity (lib/sidebar-time-sort.ts). */
export function DirectionsOrderRow() {
  const order = useDirectionsOrder();
  const label = t("ui-look.directions_order");
  return (
    <Row label={label} hint={t("ui-look.directions_order_hint")} wrapHint stackOnNarrow anchor="directions-order">
      <Segmented<DirectionsOrder>
        label={label}
        value={order}
        options={DIRECTIONS_ORDER_OPTIONS.map((v) => ({ v, label: t(`ui-look.directions_order_${v}`) }))}
        onChange={setDirectionsOrder}
      />
    </Row>
  );
}

/** "Steady time sorting": single-tier 4-way opt-in time-bucketed sorting (lib/sidebar-time-sort.ts). */
export function SidebarTimeSortRow() {
  const mode = useSidebarTimeSort();
  const label = t("ui-look.sidebar_time_sort");
  return (
    <Row label={label} hint={t("ui-look.sidebar_time_sort_hint")} wrapHint stackOnNarrow anchor="sidebar-time-sort">
      <Segmented<SidebarTimeSortMode>
        label={label}
        value={mode}
        options={TIME_SORT_MODES.map((v) => ({ v, label: t(`ui-look.sidebar_time_sort_${v}`) }))}
        onChange={setSidebarTimeSort}
      />
    </Row>
  );
}

/** "Recent chats in the sidebar": how many Persona chats › Recent lists before Show more (lib/sidebar-recent.ts, #5146).
 *  On a phone its four choices go under the sentence, so the name is not cut beside them (audit item 17). */
export function RecentChatsRow() {
  const { count, label, options, save } = useRecentChatsSetting();
  return (
    <Row label={t("ui-look.recent_chats")} hint={t("ui-look.recent_chats_hint")} wrapHint stackOnNarrow anchor="recent-chats">
      <Segmented label={t("ui-look.recent_chats")} value={String(count)} options={options.map((value) => ({ v: String(value), label: label(value) }))} onChange={(value) => save(Number(value))} />
    </Row>
  );
}

export function SidebarConversationTreeRow() {
  const enabled = useSidebarConversationTreeEnabled();
  const label = t("ui-look.sidebar_conversation_tree");
  const hintId = useId();
  return (
    <div>
      <Row label={label} hint={t("ui-look.sidebar_conversation_tree_hint")} hintId={hintId} wrapHint wrapLabel anchor="sidebar-conversation-tree">
        <Switch on={enabled} onChange={writeSidebarConversationTreeEnabled} label={label} describedBy={hintId} />
      </Row>
      <SidebarConversationTreePreview enabled={enabled} />
    </div>
  );
}

const fontKinds = ["sans", "mono"] as const;
type LocalFontWindow = Window & { queryLocalFonts?: () => Promise<{ family: string }[]> };

export function FontRows() {
  const { fonts, browser } = useFontSettings();
  const sync = useFontSync();
  const [drafts, setDrafts] = useState<Partial<FontPreference>>({});
  const [failed, setFailed] = useState<{ kind: FontKind; choice: FontChoice }>();
  const [localError, setLocalError] = useState(false);
  const draft = (kind: FontKind, choice?: FontChoice) => setDrafts((current) => ({ ...current, [kind]: choice }));
  const commit = async (kind: FontKind, choice: FontChoice) => {
    draft(kind, choice);
    setFailed(undefined);
    setLocalError(false);
    if (await saveFontChoice(kind, choice)) draft(kind);
    else setFailed({ kind, choice });
  };
  const preview = { ...fonts, ...Object.fromEntries(fontKinds.flatMap((kind) => {
    const choice = drafts[kind];
    return choice && (choice.preset !== "custom" || validFontFamily(choice.family)) ? [[kind, choice]] : [];
  })) };
  return <div data-settings-row="font">
    <div className="flex items-center gap-2 px-4 pt-3 text-meta font-medium text-ink">
      {t("ui-look.font")}
      <span className="truncate text-submeta font-normal text-ink-2" role="status">
        {sync === "saving" && t("ui-look.font_saving")}
      </span>
    </div>
    {sync !== "local" && <Row label={t("ui-look.font_browser")} hint={t("ui-look.font_browser_hint")} wrapHint stackOnNarrow>
      <Switch label={t("ui-look.font_browser")} on={browser} disabled={sync === "saving"} onChange={(on) => {
        if (setBrowserFonts(on)) {
          setDrafts({});
          setFailed(undefined);
          setLocalError(false);
          if (!on) void refreshSharedFonts();
        } else setLocalError(true);
      }} />
    </Row>}
    {fontKinds.map((kind) => <FontRow key={kind} kind={kind} choice={drafts[kind] ?? fonts[kind]} saved={fonts[kind]}
      disabled={sync === "saving"} onDraft={(choice) => { if (failed?.kind === kind) setFailed(undefined); draft(kind, choice); }} onSave={(choice) => void commit(kind, choice)} />)}
    {(failed || localError) && <div className="flex flex-wrap items-center gap-2 px-4 pb-2">
      <p className="text-submeta text-ink-2" role="status">{t("ui-look.font_save_failed")}</p>
      {failed && <Button className="touch-hit whitespace-nowrap" onClick={() => void commit(failed.kind, failed.choice)}>{t("settings.retry")}</Button>}
    </div>}
    <FontPreview fonts={preview} />
  </div>;
}

function FontRow({ kind, choice, saved, disabled, onDraft, onSave }: {
  kind: FontKind;
  choice: FontChoice;
  saved: FontChoice;
  disabled: boolean;
  onDraft: (choice: FontChoice) => void;
  onSave: (choice: FontChoice) => void;
}) {
  const label = t(`ui-look.font_${kind}`);
  const family = choice.family ?? "";
  const valid = validFontFamily(family);
  return <div>
    <Row label={label} hint={kind === "mono" ? t("ui-look.font_mono_hint") : undefined} wrapHint stackOnNarrow>
      <select aria-label={label} className={settingsFieldClass} value={choice.preset} disabled={disabled} onChange={(event) => {
        const preset = event.target.value;
        if (preset === "custom") onDraft({ preset, family: saved.family ?? "" });
        else onSave({ preset });
      }}>
        <option value="default">{t("ui-look.default")}</option>
        {Object.entries(FONT_PRESETS[kind]).map(([preset, name]) => <option key={preset} value={preset}>
          {preset === "system" ? t(`ui-look.font_system_${kind}`) : preset === "serif" ? t("ui-look.font_serif") : name}
        </option>)}
        <option value="custom">{t("ui-look.font_custom")}</option>
      </select>
    </Row>
    {choice.preset === "custom" && <div className="space-y-2 px-4 pb-3">
      <form className="flex flex-wrap items-end gap-2" onSubmit={(event) => { event.preventDefault(); if (valid && !disabled) onSave(choice); }}>
        <label className="min-w-0 flex-1 text-label text-ink-2">{t("ui-look.font_family")}
          <input aria-label={t("ui-look.font_custom_label", { kind: label })} aria-invalid={family.length > 0 && !valid}
            value={family} maxLength={100} spellCheck={false} autoComplete="off" disabled={disabled}
            className={cx("mt-1 w-full", settingsFieldClass)} onChange={(event) => onDraft({ preset: "custom", family: event.target.value })} />
        </label>
        <Button type="submit" className="touch-hit whitespace-nowrap" disabled={disabled || !valid || family.trim() === saved.family}>{t("ui-look.font_apply")}</Button>
      </form>
      {family.length > 0 && !valid && <p className="text-submeta text-ink-3" role="alert">{t("ui-look.font_invalid")}</p>}
      {typeof (window as LocalFontWindow).queryLocalFonts === "function" &&
        <LocalFontPicker label={label} disabled={disabled} onSelect={(family) => onDraft({ preset: "custom", family })} />}
    </div>}
  </div>;
}

function LocalFontPicker({ label, disabled, onSelect }: { label: string; disabled: boolean; onSelect: (family: string) => void }) {
  const [families, setFamilies] = useState<string[]>();
  const [pending, setPending] = useState(false);
  const browse = async () => {
    setPending(true);
    try {
      const fonts = await (window as LocalFontWindow).queryLocalFonts!();
      setFamilies([...new Set(fonts.map((font) => font.family).filter(validFontFamily))].sort((a, b) => a.localeCompare(b)));
    } catch {
      setFamilies([]);
    } finally {
      setPending(false);
    }
  };
  return <div className="flex flex-wrap items-center gap-2">
    <Button className="touch-hit whitespace-nowrap" disabled={disabled || pending} onClick={() => void browse()}>{t("ui-look.font_browse")}</Button>
    {families?.length ? <select aria-label={t("ui-look.font_local_label", { kind: label })} value="" disabled={disabled} className={settingsFieldClass}
      onChange={(event) => onSelect(event.target.value)}>
      <option value="" disabled>{t("ui-look.font_choose_local")}</option>
      {families.map((family) => <option key={family} value={family}>{family}</option>)}
    </select> : families && <p role="status" className="text-submeta text-ink-3">{t("ui-look.font_browse_unavailable")}</p>}
  </div>;
}

function FontPreview({ fonts }: { fonts: FontPreference }) {
  const sans = useFontAvailability("sans", fonts.sans);
  const mono = useFontAvailability("mono", fonts.mono);
  const baseFallback = (kind: FontKind) => document.documentElement.style.getPropertyValue(`--font-${kind}`) || FONT_FALLBACKS[kind];
  const stack = (kind: FontKind) => {
    const family = fontFamily(kind, fonts[kind]);
    const fallback = baseFallback(kind);
    if (!family) return fallback;
    return `${fonts[kind].preset === "system" ? family : quoteFont(family)}, ${fallback}`;
  };
  const readingOnlySerif = fonts.sans.preset === "serif";
  const uiStyle = { fontFamily: readingOnlySerif ? baseFallback("sans") : stack("sans") };
  const readingStyle = { fontFamily: readingOnlySerif ? FONT_SERIF : stack("sans") };
  const codeStyle = { fontFamily: stack("mono") };
  return <div className="mx-4 mb-3.5 rounded-card border border-line bg-inset/70 p-3" data-font-preview>
    <div className="flex flex-wrap items-center justify-between gap-2" style={uiStyle} data-font-preview-interface>
      <div className="flex items-center gap-1.5">
        <span className="text-label font-medium text-ink">{t("ui-look.font_preview")}</span>
        <span className="rounded-full bg-hover px-1.5 py-0.5 text-submeta text-ink-2">{t("ui-look.font_preview_ui_label")}</span>
      </div>
      <span className="text-submeta text-ink-3">{t("ui-look.font_preview_meta")}</span>
    </div>
    <div className="mt-2 rounded-control border border-line bg-surface p-2.5">
      <div className="flex flex-wrap items-center justify-between gap-1.5" style={uiStyle}>
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-submeta font-medium text-ink-3">{t("ui-look.font_preview_reading_label")}</span>
          {readingOnlySerif && (
            <span className="rounded-full bg-hover px-1.5 py-0.5 text-submeta text-ink-2" data-font-preview-serif-only>
              {t("ui-look.font_preview_serif_badge")}
            </span>
          )}
        </div>
        <span className="max-w-full truncate rounded bg-inset px-1.5 py-0.5 text-submeta text-ink-2" style={codeStyle} data-font-preview-path>
          src/ui/font-preference.ts
        </span>
      </div>
      <div className="prose-j mt-1.5 space-y-1.5 text-meta leading-relaxed text-ink" style={readingStyle}>
        <div className="font-semibold text-ink">{t("ui-look.font_preview_heading")}</div>
        <p className="m-0">
          {t("ui-look.font_sample")}{" "}
          <code className="rounded bg-inset px-1 py-0.5 text-label" style={codeStyle}>formatSummary()</code>
        </p>
        <pre className="m-0 overflow-x-auto rounded-control border border-line bg-inset px-2.5 py-2 text-label leading-snug"><code style={codeStyle}>const summary = formatSummary(notes);</code></pre>
      </div>
    </div>
    {(sans !== null || mono !== null) && <div className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-submeta" role="status">
      {([sans, mono] as const).map((available, i) => available === null ? null : (
        <span key={fontKinds[i]} className={available ? "text-ink-3" : "font-medium text-orange"} data-font-availability={available ? "available" : "fallback"}>
          {t(available ? "ui-look.font_available" : "ui-look.font_unavailable", { kind: t(`ui-look.font_${fontKinds[i]}`) })}
        </span>
      ))}
    </div>}
  </div>;
}

export function SidebarIconsRow() {
  const mode = useSidebarIconMode();
  return <SidebarIconPreviews value={mode} onChange={setSidebarIconMode} />;
}

export function PhoneNavRow() {
  const mode = usePhoneNavMode();
  return <PhoneNavPreviews value={mode} onChange={setPhoneNavMode} />;
}

/**
 * "Tone" (#19395): the light and the dark palette, each picked on its own, both always shown in the same place so the
 * row never moves when the scheme changes; the one the page uses now says so (with System, the system decides which).
 * Each choice is a small window in that tone: its shell, its main card and a line of its text.
 */
export function ToneRow() {
  const now: Scheme = useSyncExternalStore(subscribeScheme, darkNow) ? "dark" : "light";
  return (
    <div className="px-4 py-3" data-settings-row="tone">
      <div className="text-meta text-ink">{t("ui-look.tone")}</div>
      <div className="mt-0.5 text-submeta text-ink-3">{t("ui-look.tone_hint")}</div>
      {(["light", "dark"] as const).map((scheme) => <TonePicker key={scheme} scheme={scheme} inUse={scheme === now} />)}
    </div>
  );
}

function TonePicker({ scheme, inUse }: { scheme: Scheme; inUse: boolean }) {
  const value = useTone(scheme);
  const choice = useAccentChoice();
  const personaAccent = usePersonaAccent();
  const label = t(`ui-look.tone_${scheme}_label`);
  return (
    <div className="mt-3" data-tone-scheme={scheme}>
      <div className="flex items-center gap-1.5 text-label text-ink-2">
        <Icon name={scheme === "light" ? "sun" : "moon"} size={13} />
        <span>{t(`ui-look.tone_${scheme}`)}</span>
        {inUse && <span className="rounded-full bg-hover px-1.5 text-submeta leading-[18px] text-ink-2">{t("ui-look.tone_in_use")}</span>}
      </div>
      <div role="radiogroup" aria-label={label} className="mt-2 grid grid-cols-2 gap-x-2.5 gap-y-3 xs:grid-cols-3 sm:grid-cols-4 md:grid-cols-5">
        {TONES.map((v) => {
          const selected = v === value;
          return (
            <button
              key={v}
              type="button"
              role="radio"
              aria-checked={selected}
              aria-label={t("ui-look.tone_option", { scheme: label, name: t(`ui-look.tone_${v}`) })}
              onClick={() => !selected && setTone(scheme, v)}
              className="group flex min-w-0 flex-col gap-1.5 rounded-[12px] text-left"
            >
              <TonePreview scheme={scheme} tone={v} {...previewColors(choice, personaAccent, scheme, v)} selected={selected} />
              <span className={cx("max-w-full truncate px-0.5 text-label", selected ? "font-medium text-ink" : "text-ink-2 group-hover:text-ink")}>{t(`ui-look.tone_${v}`)}</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}

/**
 * A tone drawn as a small Persona window (4:3), in that tone's own colors and the theme color it would get: the sidebar
 * with its open row, the main card with a reply, a code block, my bubble and the composer. Its colors are data (the
 * choice itself), like the theme color's discs, so they are inline.
 */
function TonePreview({ scheme, tone, accent, bubble, selected }: { scheme: Scheme; tone: Tone; accent: string; bubble: string; selected: boolean }) {
  const c = (role: string) => pageToken(role, scheme, tone);
  const bar = (background: string, width: string, opacity = 1) => <span className="block rounded-full" style={{ height: 3, background, width, opacity }} />;
  return (
    <span
      aria-hidden
      className={cx(
        "relative flex w-full overflow-hidden transition-transform duration-150",
        !selected && "group-hover:-translate-y-px",
      )}
      style={{
        aspectRatio: "4 / 3",
        gap: "5%",
        padding: "5%",
        borderRadius: 10,
        background: c("canvas"),
        boxShadow: selected ? `0 0 0 2px var(--page), 0 0 0 3.5px ${accent}` : `0 0 0 1px ${c("line-strong")}`,
      }}
    >
      {/* sidebar: the open row, then quieter ones */}
      <span className="flex flex-col" style={{ width: "27%", gap: "9%", paddingTop: "6%" }}>
        <span className="flex items-center" style={{ gap: "10%", borderRadius: 3, padding: "9% 8%", background: c("hover-2") }}>
          <span className="shrink-0 rounded-full" style={{ width: 4, height: 4, background: accent }} />
          {bar(c("ink"), "70%")}
        </span>
        {["80%", "60%", "72%"].map((w) => <span key={w} style={{ paddingInline: "8%" }}>{bar(c("ink-3"), w, 0.7)}</span>)}
      </span>
      {/* main card */}
      <span className="flex min-w-0 flex-1 flex-col" style={{ gap: "6%", borderRadius: 6, padding: "7%", background: c("page"), boxShadow: `0 0 0 1px ${c("line")}` }}>
        {bar(c("ink"), "86%")}
        {bar(c("ink-2"), "64%")}
        <span className="flex flex-col" style={{ gap: 3, borderRadius: 3, padding: "5% 6%", background: c("inset"), boxShadow: `0 0 0 1px ${c("line")}` }}>
          {bar(accent, "38%", 0.9)}
          {bar(c("ink-3"), "58%")}
        </span>
        <span className="ml-auto shrink-0" style={{ height: "11%", width: "52%", borderRadius: 4, background: bubble }} />
        <span className="mt-auto flex shrink-0 items-center justify-end" style={{ height: "15%", borderRadius: 5, paddingInline: "4%", background: c("surface"), boxShadow: `0 0 0 1px ${c("line-strong")}` }}>
          <span className="aspect-square rounded-full" style={{ height: "55%", background: accent }} />
        </span>
      </span>
      {selected && (
        <span className="absolute flex items-center justify-center rounded-full shadow-hairline" style={{ bottom: "6%", left: "6%", width: 18, height: 18, background: accent, color: checkColor(scheme) }}>
          <Icon name="check" size={11} stroke={3} />
        </span>
      )}
    </span>
  );
}

function AppearanceSliderRow({ anchor, hint, inactiveHint, label, ...slider }: {
  anchor: string;
  hint: string;
  inactiveHint?: string;
} & Omit<ComponentProps<typeof Slider>, "className" | "disabled">) {
  const descriptionId = useId();
  const description = inactiveHint ? <>{hint} <span className="mt-1 block text-ink-2">{inactiveHint}</span></> : hint;
  return (
    <Row
      anchor={anchor}
      label={label}
      hint={description}
      hintId={descriptionId}
      indented
      muted={Boolean(inactiveHint)}
      wrapHint
      wrapLabel
      stackOnNarrow
    >
      <div
        className="flex items-center gap-3"
        role="group"
        aria-label={label}
        aria-describedby={inactiveHint ? descriptionId : undefined}
        style={inactiveHint ? { "--accent": "var(--ink-3)" } as CSSProperties : undefined}
      >
        <Slider {...slider} label={label} className="w-36 sm:w-44 pointer-coarse:min-h-11" />
        <span aria-hidden="true" className="w-9 text-right text-label font-medium tabular-nums text-ink-2">{slider.value}%</span>
      </div>
    </Row>
  );
}

/** "Window style" (#16607): Default (opaque surfaces) or Liquid Glass (translucent frosted material + macOS vibrancy). */
export function SurfaceStyleRow() {
  const style = useSurfaceStyle();
  const translucency = useGlassTranslucency();
  const label = t("ui-look.surface_style");
  const options = SURFACE_STYLES.map((v) => ({
    v,
    label: t(v === "liquid-glass" ? "ui-look.surface_liquid_glass" : "ui-look.surface_default"),
  }));
  return (
    <>
      <Row label={label} hint={t("ui-look.surface_style_hint")} wrapHint wrapLabel stackOnNarrow anchor="surface-style">
        <Segmented<SurfaceStyle> label={label} value={style} options={options} onChange={setSurfaceStyle} />
      </Row>
      <AppearanceSliderRow
        anchor="glass-translucency"
        label={t("ui-look.glass_translucency")}
        hint={t("ui-look.glass_translucency_hint")}
        inactiveHint={style === "default" ? t("ui-look.glass_translucency_inactive") : undefined}
        value={translucency}
        min={0}
        max={100}
        step={5}
        valueText={`${translucency}%`}
        onInput={setGlassTranslucency}
        onCommit={setGlassTranslucency}
      />
      <WindowMaterialPreview value={style} translucency={translucency} options={options} onChange={setSurfaceStyle} />
    </>
  );
}

/** "Launcher quota in the sidebar": when the usage card under the sidebar shows (by default while a quota is low), and
 *  the alert level that makes a quota low. */
export function SidebarUsageRow() {
  const layout = useDisplayLayout();
  const mode = useSidebarUsageMode(layout && projectSidebarFooter(layout.base, layout.formFactor).showUsage);
  const save = async (next: SidebarUsageMode) => {
    if (!layout) return setSidebarUsageMode(next);
    const edit = visibilityEdit(SIDEBAR_FOOTER_REGION, NAV_SIDEBAR_USAGE, next !== "off");
    if (await saveDisplayEdits(layout, [edit]) && next !== "off") setSidebarUsageMode(next);
  };
  const alertAt = useUsageAlertAt();
  const label = (v: SidebarUsageMode) =>
    v === "off" ? t("ui-look.sidebar_usage_off") : v === "always" ? t("ui-look.sidebar_usage_always") : t("ui-look.sidebar_usage_attention");
  return (
    <>
      <Row label={t("ui-look.sidebar_usage")} hint={t("ui-look.sidebar_usage_hint")} wrapHint wrapLabel stackOnNarrow anchor="sidebar-usage">
        <Segmented<SidebarUsageMode> label={t("ui-look.sidebar_usage")} value={mode} options={SIDEBAR_USAGE_MODES.map((v) => ({ v, label: label(v) }))} onChange={save} />
      </Row>
      <AppearanceSliderRow
        anchor="sidebar-usage-alert"
        label={t("ui-look.sidebar_usage_alert")}
        hint={t("ui-look.sidebar_usage_alert_hint")}
        inactiveHint={mode === "off" ? t("ui-look.sidebar_usage_alert_inactive") : undefined}
        value={alertAt}
        min={USAGE_ALERT_MIN}
        max={USAGE_ALERT_MAX}
        step={USAGE_ALERT_STEP}
        valueText={t("ui-look.sidebar_usage_alert_value", { percent: alertAt })}
        onInput={setUsageAlertAt}
        onCommit={() => undefined /* stored as it moves: a late commit would undo another tab's newer choice */}
      />
    </>
  );
}

/** "Message box quota ring": which usage window the ring beside the message box tracks (lib/composer-quota-window.ts). */
export function ComposerQuotaWindowRow() {
  const mode = useComposerQuotaWindow();
  const label = t("ui-look.composer_quota_window");
  return (
    <Row label={label} hint={t("ui-look.composer_quota_window_hint")} wrapHint wrapLabel stackOnNarrow anchor="composer-quota-window">
      <Segmented<ComposerQuotaWindow>
        label={label}
        value={mode}
        options={COMPOSER_QUOTA_WINDOWS.map((v) => ({ v, label: t(`ui-look.composer_quota_window_${v}`) }))}
        onChange={setComposerQuotaWindow}
      />
    </Row>
  );
}

export function AgentIconStyleRows() {
  const backdrop = useAgentIconBackdrop();
  const badgeShown = useAgentEngineBadgeShown();
  const styleLabel = t("ui-look.agent_icon_backdrop");
  const badgeLabel = t("ui-look.agent_engine_badge");
  return (
    <div>
      <CompactRowHints.Provider value={false}>
        <Row label={styleLabel} hint={t("ui-look.agent_icon_backdrop_hint")} wrapHint wrapLabel stackOnNarrow anchor="agent-icon-backdrop">
          <Segmented<AgentIconBackdrop>
            label={styleLabel}
            value={backdrop}
            options={AGENT_ICON_BACKDROPS.map((v) => ({ v, label: t(`ui-look.agent_icon_backdrop_${v}`) }))}
            onChange={setAgentIconBackdrop}
          />
        </Row>
        <Row label={badgeLabel} hint={t("ui-look.agent_engine_badge_hint")} wrapHint wrapLabel anchor="agent-engine-badge">
          <Switch on={badgeShown} onChange={setAgentEngineBadgeShown} label={badgeLabel} />
        </Row>
      </CompactRowHints.Provider>
      <AgentIconPreview />
    </div>
  );
}

function TurnLoadingTileGlyph({ choice }: { choice: TurnLoadingIcon }) {
  if (choice === "auto") {
    return (
      <span className="relative inline-flex items-center justify-center">
        <TurnStatusLeading mode="assistant" phase="working" icon="persona" />
        <span className="absolute -right-1.5 -bottom-1 flex size-3.5 items-center justify-center rounded-full bg-surface shadow-hairline">
          <span className="inline-flex" style={{ transform: "scale(0.75)" }}>
            <TurnStatusLeading mode="agents" phase="working" icon="arc" />
          </span>
        </span>
      </span>
    );
  }
  return <TurnStatusLeading mode={choice === "persona" ? "assistant" : "agents"} phase="working" icon={choice} />;
}

function TurnLoadingPreview({ icon, surface }: { icon: TurnLoadingIcon; surface: TurnLoadingSurface }) {
  return (
    <div className="mx-4 mb-3.5 rounded-card border border-line bg-inset/70 px-3.5 py-3" data-turn-loading-preview>
      <div className="text-submeta font-medium text-ink-3">{t("ui-look.turn_loading_preview")}</div>
      <div aria-hidden="true" className="mt-2.5 space-y-2.5">
        <div className="flex min-w-0 flex-col items-start gap-1.5">
          <span className="text-submeta text-ink-3">{t("ui-look.turn_loading_preview_assistant")}</span>
          <TurnStatusCapsule
            mode="assistant"
            phase="working"
            tone="warm"
            iconOverride={icon}
            surfaceOverride={surface}
            label={t("ui-look.turn_loading_preview_assistant_action")}
            meta={<span className="turn-capsule-line h-[1lh] shrink-0 font-mono text-label text-tool-ink tabular-nums">18s</span>}
            metaDivider
            metaOpen
            disclosure={<Icon name="chevronRight" size={14} stroke={2.2} className="shrink-0 text-tool-ink" />}
            opens
          />
        </div>
        <div className="flex min-w-0 flex-col items-start gap-1.5">
          <span className="text-submeta text-ink-3">{t("ui-look.turn_loading_preview_agents")}</span>
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            tone="warm"
            iconOverride={icon}
            surfaceOverride={surface}
            label={t("ui-look.turn_loading_preview_agent_action")}
            disclosure={<Icon name="chevronRight" size={14} stroke={2.2} className="shrink-0 text-tool-ink" />}
            opens
          />
        </div>
      </div>
    </div>
  );
}

/** Status loading icon and capsule background pickers under Settings › Appearance (#turn-loading). */
export function TurnLoadingStyleRows() {
  const icon = useTurnLoadingIcon();
  const surface = useTurnLoadingSurface();

  return (
    <>
      <div className="px-4 py-3" id="turn-loading-icon" data-settings-row="turn-loading-icon">
        <div className="text-meta text-ink">{t("ui-look.turn_loading_icon")}</div>
        <div className="mt-0.5 text-submeta text-ink-3">{t("ui-look.turn_loading_icon_hint")}</div>
        <div role="radiogroup" aria-label={t("ui-look.turn_loading_icon")} className="mt-3 grid grid-cols-3 gap-2 md:grid-cols-6">
          {TURN_LOADING_ICONS.map((choice, i) => {
            const selected = choice === icon;
            const label = t(`ui-look.turn_loading_icon_${choice}`);
            return (
              <button
                key={choice}
                type="button"
                role="radio"
                tabIndex={selected ? 0 : -1}
                aria-checked={selected}
                aria-label={label}
                onClick={() => !selected && setTurnLoadingIcon(choice)}
                onKeyDown={(e) => {
                  const n = TURN_LOADING_ICONS.length;
                  const k = e.key;
                  const next = k === "ArrowRight" || k === "ArrowDown" ? (i + 1) % n : k === "ArrowLeft" || k === "ArrowUp" ? (i - 1 + n) % n : k === "Home" ? 0 : k === "End" ? n - 1 : -1;
                  if (next < 0) return;
                  e.preventDefault();
                  setTurnLoadingIcon(TURN_LOADING_ICONS[next]);
                  e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus();
                }}
                className={cx(
                  "flex min-h-11 min-w-11 flex-col items-center justify-start gap-1.5 rounded-card px-2 py-2.5 transition-colors",
                  selected
                    ? "bg-accent-tint text-accent-ink shadow-[inset_0_0_0_1.5px_var(--accent)]"
                    : "bg-inset/70 text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
                )}
              >
                <span className="flex size-8 items-center justify-center rounded-full bg-surface shadow-hairline">
                  <TurnLoadingTileGlyph choice={choice} />
                </span>
                <span className={cx("max-w-full text-center text-label leading-tight break-words", selected ? "font-medium" : "")}>{label}</span>
              </button>
            );
          })}
        </div>
      </div>
      <Row label={t("ui-look.turn_loading_surface")} hint={t("ui-look.turn_loading_surface_hint")} wrapHint stackOnNarrow anchor="turn-loading-surface">
        <SegmentedTrack role="radiogroup" label={t("ui-look.turn_loading_surface")} className="flex flex-wrap gap-0.5 rounded-control p-0.5" thumbClassName="rounded-[7px]">
          {TURN_LOADING_SURFACES.map((v, i) => {
            const selected = v === surface;
            return (
              <button
                key={v}
                type="button"
                role="radio"
                tabIndex={selected ? 0 : -1}
                aria-checked={selected}
                data-selected={selected}
                onClick={() => setTurnLoadingSurface(v)}
                onKeyDown={(e) => {
                  const n = TURN_LOADING_SURFACES.length;
                  const k = e.key;
                  const next = k === "ArrowRight" || k === "ArrowDown" ? (i + 1) % n : k === "ArrowLeft" || k === "ArrowUp" ? (i - 1 + n) % n : k === "Home" ? 0 : k === "End" ? n - 1 : -1;
                  if (next < 0) return;
                  e.preventDefault();
                  setTurnLoadingSurface(TURN_LOADING_SURFACES[next]);
                  e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus();
                }}
                className={cx(
                  "relative z-[1] flex min-h-7 flex-auto items-center justify-center rounded-[7px] px-3 text-label whitespace-nowrap transition-colors duration-150 pointer-coarse:min-h-11",
                  selected ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2",
                )}
              >
                {t(`ui-look.turn_loading_surface_${v}`)}
              </button>
            );
          })}
        </SegmentedTrack>
      </Row>
      <TurnLoadingPreview icon={icon} surface={surface} />
      <AssistantTokenSpeedRow />
    </>
  );
}

/** "Show token speed (TPS) in Assistant chats": browser-local opt-in switch (default off) (#26174). */
export function AssistantTokenSpeedRow() {
  const shown = useAssistantTokenSpeed();
  const label = t("ui-look.assistant_token_speed");
  const hintId = useId();
  return (
    <Row
      label={label}
      hint={t("ui-look.assistant_token_speed_hint")}
      hintId={hintId}
      wrapHint
      wrapLabel
      anchor="assistant-token-speed"
    >
      <Switch on={shown} onChange={setAssistantTokenSpeedShown} label={label} describedBy={hintId} />
    </Row>
  );
}

export function MessageReactionsRow() {
  const layout = useDisplayLayout(PHONE);
  const [saving, setSaving] = useState(false);
  const hintId = useId();
  const entry = "core/message.react";
  if (!layout?.base.recommendation.baseline.some(bucket => bucket.region_id === MESSAGE_FOOTER_REGION &&
    bucket.entries?.some(item => item.id === entry && item.binding?.hosts.includes("web")))) return null;
  const label = t("settings-ui-layout.item_msg_react");
  const shown = resolveMessageFooterPlacements(layout.base, layout.formFactor).visibility[entry] !== "hidden";
  const save = (show: boolean) => {
    setSaving(true);
    void saveDisplayEdits(layout, (["compact", "regular"] as const).map(form => ({
      op: "set_visibility", target: { scope: webUIPlacementScope(form), region_id: MESSAGE_FOOTER_REGION, id: uIPlacementID(entry) },
      visibility: show ? "more" : "hidden",
    }))).finally(() => setSaving(false));
  };
  return (
    <Row label={label} hint={t("settings-ui-layout.item_msg_react_desc")} hintId={hintId} wrapHint wrapLabel anchor="message-reactions">
      <Switch on={shown} onChange={save} disabled={saving} label={label} describedBy={hintId} />
    </Row>
  );
}

export function ConversationTopicsBarRow() {
  const { shown, save } = useTopicsBarSetting();
  return (
    <Row
      label={t("ui-look.conversation_topics_bar")}
      hint={t("ui-look.conversation_topics_bar_hint")}
      wrapHint
      wrapLabel
      anchor="conversation-topics-bar"
    >
      <Switch on={shown} onChange={save} label={t("ui-look.conversation_topics_bar")} />
    </Row>
  );
}

/** "Message navigation bar" (lib/nav-rail-side.ts): right edge by default, or mirrored to the left edge. */
export function NavRailSideRow() {
  const side = useNavRailSide();
  return (
    <Row label={t("ui-look.nav_rail_side")} hint={t("ui-look.nav_rail_side_hint")} wrapHint wrapLabel stackOnNarrow anchor="nav-rail-side">
      <Segmented<NavRailSide>
        label={t("ui-look.nav_rail_side")}
        value={side}
        options={NAV_RAIL_SIDES.map((v) => ({ v, label: t(`ui-look.nav_rail_side_${v}`) }))}
        onChange={setNavRailSide}
      />
    </Row>
  );
}
