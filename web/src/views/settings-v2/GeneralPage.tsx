// Settings v2 polished General page (#23352):
// Consolidates General into 4 high-cohesion titled cards with 1:1 SSOT right-rail TOC alignment,
// unified 13.5px dark headings, inline single-line compact hints, and zero outer footers or cross-domain clutter:
// 1. Language (UI + assistant/hub reply language)
// 2. Translation (auto-translate, model, reply display, target language, mail & Lark chats in one card)
// 3. Start & Main Chat (start page, reply animation, starred messages, Needs you auto-open, return position)
// 4. About Persona (desktop app local options when available, source code, Developing Persona diagnostics)
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText, getToken } from "../../lib/api";
import { hasSlots } from "../../lib/extension-slots";
import { setMainChatReturnPosition, useMainChatReturnPosition } from "../../lib/main-chat-return";
import { otherManager, useChosenManager } from "../../lib/manager-choice";
import { managerOf, useRoster } from "../../lib/managers";
import { modelPurpose, modelSummary, type ModelPurposeBody } from "../../lib/model-config";
import { setNeedsYouAutoOpen, useNeedsYouAutoOpen } from "../../lib/needs-you-auto-open";
import { defaultReplyMode, setDefaultReplyMode, type ReplyTranslationMode } from "../../lib/reply-translation-mode";
import { ordered, useSidebarPrefs } from "../../lib/sidebar-pages";
import { showTurnedOnPage } from "../../lib/sidebar-page-more";
import { setStarredEnabled, useStarredSetting } from "../../lib/starred-summary";
import {
  startPageGone,
  useExtensionPagesKnown,
  useStartPage,
  useStartPageSynced,
} from "../../lib/start-page";
import { useLarkOn, useStore } from "../../lib/store";
import {
  LANGUAGES,
  larkChatChoices,
  setTranslatePrefs,
  useTranslatePrefs,
  type TranslateChat,
} from "../../lib/translate";
import { useWorkspaceBoardSetting } from "../../lib/workspace-board-setting";
import { Button, cx, Dialog, IconButton, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { setReplyMotionEnabled, useReplyMotionSetting } from "../../ui/stream/motion";
import { LarkAvatar } from "../inbox/InboxParts";
import { useNavPages } from "../SidebarParts";
import { AccountLanguageRow } from "../settings/AccountLanguageRow";
import { DevModeRows } from "../settings/DevModeSettings";
import { ReplyMotionPreview, TranslationDisplayPreview } from "../settings/GeneralSettingPreviews";
import { LanguageRow } from "../settings/LanguageRow";
import {
  CompactRowHints,
  Group,
  Row,
  SettingMetaBadge,
  settingsFieldClass,
  Switch,
} from "../settings/SettingsParts";
import { chooseStartPage } from "../settings/StartPage";

export function GeneralPage({ onModel }: { onModel: () => void }) {
  return (
    <>
      <Group title={t("settings-v2.section_language")} anchor="general-basics">
        <LanguageRow />
        <AccountLanguageRow />
      </Group>

      <TranslationCard onModel={onModel} />

      <StartAndChatCard />

      <AboutPersonaCard />
    </>
  );
}

function TranslationCard({ onModel }: { onModel: () => void }) {
  const prefs = useTranslatePrefs();
  const [model, setModel] = useState<ModelPurposeBody | null>(null);
  const [picking, setPicking] = useState(false);
  const [replyMode, setReplyMode] = useState(defaultReplyMode);
  const lark = useLarkOn();
  const roster = useRoster();
  const other = otherManager(useChosenManager() ?? undefined);
  const defaultName = other ? managerOf(roster, roster?.default ?? "")?.name ?? "" : "";

  useEffect(() => {
    let live = true;
    modelPurpose("translate").then(
      (body) => {
        if (live) setModel(body);
      },
      () => {},
    );
    return () => {
      live = false;
    };
  }, []);

  const modelHint = other
    ? t("settings-translationsettings.model_default_note", { name: defaultName })
    : model?.purpose
      ? modelSummary(model.purpose, model.providers)
      : t("settings-v2.translate_model_hint");

  return (
    <>
      <Group title={t("settings-nav.tab_translate")} anchor="settings-translation" collapsible>
        <Row
          icon="translate"
          anchor="translate-auto"
          label={t("settings-translationsettings.auto")}
          hint={t("settings-v2.translate_auto_hint")}
          wrapHint
        >
          <Switch
            on={prefs.enabled}
            onChange={(on) => setTranslatePrefs({ enabled: on })}
            label={t("settings-translationsettings.auto")}
          />
        </Row>

        <Row
          anchor="translate-model"
          label={t("settings-translationsettings.model")}
          hint={modelHint}
          wrapHint
          onClick={other ? undefined : onModel}
        />

        <CompactRowHints.Provider value={false}>
          <div>
            <Row
              anchor="translate-reply-display"
              label={t("settings-translationsettings.reply_display")}
              hint={t("settings-general.reply_display_hint")}
              wrapHint
              stackOnNarrow
            >
              <select
                value={replyMode}
                onChange={(e) => {
                  const mode = e.target.value as ReplyTranslationMode;
                  setDefaultReplyMode(mode);
                  setReplyMode(mode);
                }}
                className={cx(settingsFieldClass, "min-w-36 max-sm:w-full")}
                aria-label={t("settings-translationsettings.reply_display")}
              >
                <option value="bilingual">{t("chat-messageactions.translation_bilingual")}</option>
                <option value="translation">{t("chat-messageactions.translation_only")}</option>
              </select>
            </Row>
            <TranslationDisplayPreview mode={replyMode} />
          </div>
        </CompactRowHints.Provider>

        {prefs.enabled && (
          <>
            <Row
              anchor="translate-target"
              label={t("settings-translationsettings.target")}
              hint={t("settings-v2.translate_target_hint")}
              wrapHint
              stackOnNarrow
            >
              <select
                value={prefs.target}
                onChange={(e) => setTranslatePrefs({ target: e.target.value })}
                className={cx(settingsFieldClass, "min-w-36 max-sm:w-full")}
                aria-label={t("settings-translationsettings.target")}
              >
                {LANGUAGES.map((l) => (
                  <option key={l.code} value={l.code}>
                    {l.name}
                  </option>
                ))}
              </select>
            </Row>

            <Row
              icon="mail"
              anchor="translate-mail"
              label={t("settings-translationsettings.mail")}
              hint={t("settings-translationsettings.mail_switch")}
              wrapHint
            >
              <Switch
                on={prefs.mail}
                onChange={(on) => setTranslatePrefs({ mail: on })}
                label={t("settings-translationsettings.mail_switch")}
              />
            </Row>

            {lark && (
              <Row
                icon="chat"
                anchor="translate-lark-chats"
                label={t("settings-translationsettings.lark_chats")}
                hint={t("settings-translationsettings.scope_footer")}
                wrapHint
                onClick={() => setPicking(true)}
              >
                <span className="text-ink-3">
                  {prefs.chats.length
                    ? t("settings-translationsettings.chat_count", { count: prefs.chats.length })
                    : t("settings-translationsettings.none")}
                </span>
              </Row>
            )}

            {lark &&
              prefs.chats.map((c) => (
                <Row key={c.id} label={c.name} hint={t("settings-translationsettings.picked_title")}>
                  <IconButton
                    icon="x"
                    label={t("settings-translationsettings.stop", { name: c.name })}
                    size={24}
                    iconSize={12}
                    onClick={() =>
                      setTranslatePrefs({ chats: prefs.chats.filter((x) => x.id !== c.id) })
                    }
                  />
                </Row>
              ))}
          </>
        )}
      </Group>

      {lark && picking && (
        <TranslationChatPicker
          selected={prefs.chats}
          onClose={() => setPicking(false)}
          onSave={(chats) => setTranslatePrefs({ chats })}
        />
      )}
    </>
  );
}

function TranslationChatPicker({
  selected,
  onClose,
  onSave,
}: {
  selected: TranslateChat[];
  onClose: () => void;
  onSave: (chats: TranslateChat[]) => void;
}) {
  const [picked, setPicked] = useState(selected);
  const [choices, setChoices] = useState<Awaited<ReturnType<typeof larkChatChoices>> | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");

  useEffect(() => {
    let live = true;
    larkChatChoices(getToken())
      .then((list) => live && setChoices(list))
      .catch((e) => {
        if (!live) return;
        setError(errorText(e));
        setChoices([]);
      });
    return () => {
      live = false;
    };
  }, []);

  const rows = useMemo(() => {
    const out: TranslateChat[] = [...selected];
    for (const c of choices ?? []) {
      if (!out.some((x) => x.id === c.id)) out.push({ id: c.id, name: c.name });
    }
    const q = query.trim().toLocaleLowerCase();
    return q ? out.filter((c) => c.name.toLocaleLowerCase().includes(q)) : out;
  }, [selected, choices, query]);

  const toggle = (c: TranslateChat) =>
    setPicked((p) => (p.some((x) => x.id === c.id) ? p.filter((x) => x.id !== c.id) : [...p, c]));

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("settings-translationsettings.picker_title")}
      width={460}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            tone="accent"
            onClick={() => {
              onSave(picked);
              onClose();
            }}
          >
            {t("settings-translationsettings.done")}
          </Button>
        </>
      }
    >
      <label className="sv2-picker-search">
        <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t("settings-translationsettings.search")}
          aria-label={t("settings-translationsettings.search")}
          className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
        />
      </label>
      {error && <p className="mt-2 text-label text-red">{error}</p>}
      <div className="mt-2 max-h-[46vh] overflow-y-auto">
        {choices === null && !selected.length ? (
          <div className="py-4">
            <Loading label={t("settings-translationsettings.loading")} />
          </div>
        ) : !rows.length ? (
          <p className="py-6 text-center text-meta text-ink-3">
            {query
              ? t("settings-translationsettings.no_match")
              : t("settings-translationsettings.no_chats")}
          </p>
        ) : (
          rows.map((c) => {
            const on = picked.some((x) => x.id === c.id);
            const conv = choices?.find((x) => x.id === c.id);
            return (
              <button
                key={c.id}
                type="button"
                role="checkbox"
                aria-checked={on}
                onClick={() => toggle(c)}
                className="flex w-full items-center gap-3 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover"
              >
                <LarkAvatar
                  name={c.name}
                  size={28}
                  avatarURL={conv?.avatar_url}
                  avatar={conv?.avatar}
                />
                <span className="min-w-0 flex-1 truncate text-meta text-ink">{c.name}</span>
                <span className="sv2-check-dot" data-checked={on ? "true" : "false"}>
                  {on && <Icon name="check" size={11} stroke={3} />}
                </span>
              </button>
            );
          })
        )}
        {choices === null && selected.length > 0 && (
          <div className="py-2">
            <Loading label={t("settings-translationsettings.loading")} />
          </div>
        )}
      </div>
    </Dialog>
  );
}

function StartAndChatCard() {
  const { all, starredKnown } = useNavPages();
  const order = useSidebarPrefs().order;
  const startKey = useStartPage();
  const synced = useStartPageSynced() !== false;
  const slots = useStore((s) => hasSlots(s.features));
  const online = useStore((s) => s.conn === "online");
  const extensionsKnown = useExtensionPagesKnown();
  const boardKnown = useWorkspaceBoardSetting().enabled !== null;

  const byKey = new Map(all.map((p) => [p.k, p]));
  const pages = ordered(
    all.map((p) => p.k),
    order,
  )
    .filter((k) => k !== "settings")
    .map((k) => byKey.get(k)!);
  const listed = !startKey || byKey.has(startKey);
  const gone =
    !listed &&
    online &&
    startPageGone(startKey, false, {
      extensions: extensionsKnown || !slots,
      board: boardKnown,
      starred: starredKnown,
    }) === true;
  const pageName = (p: (typeof all)[number]) =>
    p.k.startsWith("p:") && p.title?.startsWith(`${p.label} · `) ? p.title : p.label;

  const starred = useStarredSetting();
  const autoOpenNeedsYou = useNeedsYouAutoOpen();
  const replyMotion = useReplyMotionSetting();
  const returnPosition = useMainChatReturnPosition();

  return (
    <Group title={t("settings-v2.section_main_chat")} anchor="start-page" collapsible>
      <Row
        anchor="open-on"
        label={
          <span className="inline-flex flex-wrap items-center gap-1.5">
            <span>{t("settings.start_page")}</span>
            <SettingMetaBadge kind={synced ? "synced" : "device"} />
          </span>
        }
        hint={
          gone
            ? t("settings.start_page_gone")
            : synced
              ? t("settings.start_page_hint")
              : t("settings.start_page_footer_local")
        }
        wrapHint
        stackOnNarrow
      >
        <select
          value={startKey}
          onChange={(e) => void chooseStartPage(e.target.value)}
          aria-label={t("settings.start_page_open_on")}
          className={cx(settingsFieldClass, "min-w-36 max-sm:w-full")}
        >
          <option value="">{t("settings.start_page_main")}</option>
          {pages.map((p) => (
            <option key={p.k} value={p.k}>
              {pageName(p)}
            </option>
          ))}
          {!listed && (
            <option value={startKey} disabled>
              {gone ? t("settings.start_page_unavailable") : t("settings.start_page_checking")}
            </option>
          )}
        </select>
      </Row>

      <CompactRowHints.Provider value={false}>
        <div>
          <Row
            label={t("settings.reply_motion")}
            hint={t("settings.reply_motion_hint")}
            wrapHint
            anchor="reply-motion"
          >
            <Switch
              on={replyMotion}
              onChange={setReplyMotionEnabled}
              label={t("settings.reply_motion")}
            />
          </Row>
          <ReplyMotionPreview />
        </div>
      </CompactRowHints.Provider>

      <Row
        label={t("settings.starred_messages")}
        hint={t("settings.starred_messages_hint")}
        wrapHint
        anchor="starred-messages"
      >
        <Switch
          on={starred}
          onChange={(on) => {
            setStarredEnabled(on);
            if (on) showTurnedOnPage("starred");
          }}
          label={t("settings.starred_messages")}
        />
      </Row>

      <Row
        label={t("settings.needs_you_auto_open")}
        hint={t("settings.needs_you_auto_open_hint")}
        wrapHint
        stackOnNarrow
        anchor="needs-you-auto-open"
      >
        <Switch
          on={autoOpenNeedsYou}
          onChange={setNeedsYouAutoOpen}
          label={t("settings.needs_you_auto_open")}
        />
      </Row>

      <Row
        label={t("settings.main_chat_return_position")}
        hint={t("settings.main_chat_return_position_hint")}
        wrapHint
        stackOnNarrow
        anchor="main-chat-return-position"
      >
        <select
          value={returnPosition}
          onChange={(e) =>
            setMainChatReturnPosition(e.target.value === "restore" ? "restore" : "latest")
          }
          aria-label={t("settings.main_chat_return_position")}
          className={cx(settingsFieldClass, "min-w-36 max-sm:w-full")}
        >
          <option value="latest">{t("settings.main_chat_return_latest")}</option>
          <option value="restore">{t("settings.main_chat_return_restore")}</option>
        </select>
      </Row>
    </Group>
  );
}

function AboutPersonaCard() {
  const openDesktopSettings =
    typeof window !== "undefined" ? window.personaDesktop?.openLocalSettings : undefined;

  return (
    <Group title={t("settings.about_persona")} anchor="about-persona" collapsible>
      {typeof openDesktopSettings === "function" && (
        <Row
          anchor="desktop-options"
          label={t("settings-desktop.open")}
          hint={t("settings-desktop.hint")}
          onClick={() => openDesktopSettings.call(window.personaDesktop)}
          wrapHint
        />
      )}
      <Row label={t("settings.source_code")} stackOnNarrow anchor="source-code">
        <a
          href="https://github.com/nwverse/persona"
          target="_blank"
          rel="noopener noreferrer"
          className="touch-hit break-all text-accent-ink underline underline-offset-2"
        >
          github.com/nwverse/persona
        </a>
      </Row>
      <DevModeRows />
    </Group>
  );
}
