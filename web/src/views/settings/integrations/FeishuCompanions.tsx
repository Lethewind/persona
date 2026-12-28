// The companion bots on the Lark bot's page (docs/extensions/bots.md "Companion bots"): the owner lists, adds, edits and
// removes them. Hidden on a hub without the read route, with the module off, and for a credential that may not read them.
import { useCallback, useEffect, useId, useState } from "react";
import { t } from "../../../i18n";
import { ApiError, errorText } from "../../../lib/api";
import {
  changeCompanions, companionBots, companionValid, COMPANIONS_MOST, upsertCompanion, type CompanionBot,
} from "../../../lib/feishu-bot";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button } from "../../../ui/atoms";
import { Group, Row, RowConfirm, RowFailed, settingsInputClass, SettingsHint } from "../SettingsParts";

const KINDS: CompanionBot["kind"][] = ["inbox", "notify", "other"];
const EMPTY: CompanionBot = { kind: "inbox", name: "", icon: "", app_id: "" };
const HIDDEN = new Set([403, 404, 405]);

const kindLabel = (kind: CompanionBot["kind"]) =>
  t(kind === "inbox" ? "settings-feishubot.companions_kind_inbox"
    : kind === "notify" ? "settings-feishubot.companions_kind_notify" : "settings-feishubot.companions_kind_other");

export function FeishuCompanions({ client }: { client: ScopedAssistantClient }) {
  const duplicateId = useId();
  const [bots, setBots] = useState<CompanionBot[] | null>(null);
  const [error, setError] = useState("");
  const [saveFailed, setSaveFailed] = useState(false);
  const [draft, setDraft] = useState<{ index?: number; bot: CompanionBot } | null>(null);
  const [removing, setRemoving] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setBusy(true);
    try {
      setBots(await companionBots(client));
      setError("");
    } catch (e) {
      setError(e instanceof ApiError && HIDDEN.has(e.status) ? "" : errorText(e));
    } finally {
      setBusy(false);
    }
  }, [client]);
  useEffect(() => { void load(); }, [load]);

  const closeEditor = () => {
    setDraft(null);
    setRemoving(null);
    setSaveFailed(false);
  };

  const change = async (next: CompanionBot[]) => {
    if (!bots || busy) return;
    setBusy(true);
    setSaveFailed(false);
    try {
      setBots(await changeCompanions(client, bots, next));
      closeEditor();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        closeEditor();
        setBots(null);
        setError(t("settings-feishubot.companions_stale"));
      } else {
        setSaveFailed(true);
      }
    } finally {
      setBusy(false);
    }
  };

  if (!bots && !error) return null;

  const entry = draft ? { ...draft.bot, name: draft.bot.name.trim(), app_id: draft.bot.app_id.trim() } : null;
  const next = bots && entry ? upsertCompanion(bots, entry, draft?.index) : null;
  const valid = entry && companionValid(entry);
  const duplicate = !!entry && !next;
  const actionPending = busy || !!draft || removing !== null;
  const failure = saveFailed && (
    <span role="alert" className="block text-submeta text-red">{t("settings-feishubot.companions_save_failed")}</span>
  );
  const set = (patch: Partial<CompanionBot>) => setDraft((d) => d && { ...d, bot: { ...d.bot, ...patch } });
  const field = (key: "name" | "icon" | "app_id", label: string) => (
    <input
      aria-label={label}
      aria-invalid={key === "app_id" && duplicate}
      aria-describedby={key === "app_id" && duplicate ? duplicateId : undefined}
      placeholder={label}
      className={settingsInputClass}
      value={draft!.bot[key]}
      disabled={busy}
      onChange={(e) => set({ [key]: e.target.value })}
    />
  );

  return (
    <div className="pointer-coarse:[&_:is(button,input,select)]:min-h-11 pointer-coarse:[&_button]:min-w-11">
      <Group anchor="feishu-companions" title={t("settings-feishubot.companions_title")} footer={t("settings-feishubot.companions_footer")}>
        {error && <RowFailed text={error} retry={t("settings-feishubot.companions_refresh")} busy={busy} onRetry={() => void load()} />}
        {bots?.length === 0 && !draft && <SettingsHint>{t("settings-feishubot.companions_empty")}</SettingsHint>}
        {bots?.map((b, index) => (
          <Row
            key={`${index}:${b.app_id}`}
            label={`${b.icon} ${b.name}`.trim()}
            hint={<>{kindLabel(b.kind)} · {b.app_id}{removing === index && failure}</>}
            wrapHint wrapLabel stackOnNarrow
          >
            {removing !== index && (
              <Button tone="quiet" size="sm" disabled={actionPending} onClick={() => setDraft({ index, bot: b })}>
                {t("settings-feishubot.companions_edit")}
              </Button>
            )}
            <RowConfirm
              open={removing === index}
              trigger={<Button tone="quiet" size="sm" disabled={actionPending} onClick={() => setRemoving(index)}>{t("settings-feishubot.companions_remove")}</Button>}
              confirm={t("settings-feishubot.companions_confirm")}
              busy={busy}
              onCancel={closeEditor}
              onConfirm={() => void change(bots.filter((_, i) => i !== index))}
            />
          </Row>
        ))}
        {draft && entry ? (
          <form
            className="flex flex-col gap-2 px-4 py-3"
            onSubmit={(e) => {
              e.preventDefault();
              if (valid && next) void change(next);
            }}
          >
            <select
              aria-label={t("settings-feishubot.companions_kind")}
              className={settingsInputClass}
              value={draft.bot.kind}
              disabled={busy}
              onChange={(e) => set({ kind: e.target.value as CompanionBot["kind"] })}
            >
              {KINDS.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
            </select>
            {field("name", t("settings-feishubot.companions_name"))}
            {field("icon", t("settings-feishubot.companions_icon"))}
            {field("app_id", t("settings-feishubot.companions_app_id"))}
            {duplicate && <p id={duplicateId} role="alert" className="text-submeta text-red">{t("settings-feishubot.companions_duplicate")}</p>}
            {failure}
            <div className="flex justify-end gap-2">
              <Button tone="quiet" size="sm" disabled={busy} onClick={closeEditor}>{t("common.cancel")}</Button>
              <Button type="submit" tone="accent" size="sm" busy={busy} disabled={!valid || !next}>{t("common.save")}</Button>
            </div>
          </form>
        ) : bots && bots.length < COMPANIONS_MOST ? (
          <div className="flex justify-end px-4 py-2.5">
            <Button tone="secondary" size="sm" icon="plus" disabled={actionPending} onClick={() => setDraft({ bot: EMPTY })}>
              {t("settings-feishubot.companions_add")}
            </Button>
          </div>
        ) : null}
      </Group>
    </div>
  );
}
