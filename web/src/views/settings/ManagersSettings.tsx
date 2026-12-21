// Settings › Managers (docs/assistant/managers.md, docs/web/web.md"Settings"): the hub's managers (each a whole assistant) — where each runs,
// online or when it last synced, the default; one's details with Rename / Set as default / Install elsewhere / Delete; New manager gives a
// one-time install code (and the install commands when the hub has them). The list follows the hub's `managers` pushes.
import { useCallback, useEffect, useState } from "react";
import { formatList, t } from "../../i18n";
import { isAbort } from "../../lib/api";
import { ago } from "../../lib/format";
import {
  listManagers, statusLine, unsupported, type BotConflict, type InstallCode, type Manager, type Tone,
} from "../../lib/managers";
import {
  deleteBlocked, deleteManager, hideManager, makeDefault, managerError, NAME_MAX, renameManager, renewCode, validName, whereText,
} from "../../lib/managers-admin";
import { loadNotifyPrefs, managerMuted, saveManagerPush, useNotifyPrefs, useNotifyPrefsGeneration } from "../../lib/notify";
import { onHubEvent, useStore } from "../../lib/store";
import { Button, cx, Dialog, Loading, toast, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { inputClass } from "../assistant/parts";
import { CodeDialog, NewManager, type ShownCode } from "../ManagerInstall";
import { Group, Pill, Row, Switch } from "./SettingsParts";

const DOT: Record<Tone, string> = { green: "bg-green", grey: "bg-line-strong", accent: "bg-accent" };

export function ManagersSettings({
  title,
  anchor,
  showFooter = true,
}: {
  title?: React.ReactNode;
  anchor?: string;
  showFooter?: boolean;
} = {}) {
  const [list, setList] = useState<Manager[] | null>(null);
  const [conflicts, setConflicts] = useState<BotConflict[]>([]);
  const [error, setError] = useState("");
  const [old, setOld] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [shown, setShown] = useState<ShownCode | null>(null);
  const now = useNow(15_000);
  const machines = useStore((s) => s.machines);

  const load = useCallback(
    () =>
      listManagers()
        .then((r) => (setList(r.managers ?? []), setConflicts(r.bot_conflicts ?? []), setError("")))
        .catch((e) => (unsupported(e) ? setOld(true) : setError(managerError(e)))),
    [],
  );
  useEffect(() => {
    void load();
    return onHubEvent("managers", () => void load());
  }, [load]);

  if (old) {
    return (
      <Group title={title} anchor={anchor}>
        <p className="px-4 py-3 text-[12.5px] leading-relaxed text-ink-3">{t("settings-managers.unsupported")}</p>
      </Group>
    );
  }
  if (!list) return error ? <p role="alert" className="px-1 text-[13px] text-red">{error}</p> : <Loading />;

  const current = list.find((m) => m.id === open) ?? null;
  return (
    <>
      {!!conflicts.length && (
        <div role="alert" className="mb-6 flex items-start gap-3 rounded-card bg-orange-tint p-4 text-sm leading-relaxed">
          <Icon name="warning" className="mt-1 size-4 shrink-0 text-orange" />
          <div className="min-w-0 flex-1 break-words">
            <h3 className="font-medium text-orange">{t("settings-managers.bot_conflicts_title")}</h3>
            <ul className="mt-2 space-y-1 text-ink">
              {conflicts.map((conflict, i) => (
                <li key={i}>
                  {t(`settings-managers.bot_conflict_${conflict.platform}`, {
                    names: formatList(conflict.managers.map((id) => list.find((m) => m.id === id)?.name ?? id)),
                  })}
                </li>
              ))}
            </ul>
            <p className="mt-2 text-ink-2">{t("settings-managers.bot_conflicts_hint")}</p>
          </div>
        </div>
      )}
      <Group
        title={title}
        anchor={anchor}
        footer={showFooter ? t("settings-managers.hint") : undefined}
        right={
          <Button tone="quiet" icon="plus" onClick={() => setCreating(true)}>
            {t("settings-managers.new")}
          </Button>
        }
      >
        {list.map((m) => (
          <ManagerRow key={m.id} m={m} now={now} where={whereText(m, machines)} onOpen={() => setOpen(m.id)} />
        ))}
      </Group>
      {error && <p role="alert" className="px-1 text-[12.5px] text-red">{error}</p>}
      <ManagerDetail
        m={current}
        onClose={() => setOpen(null)}
        onChanged={() => void load()}
        onCode={(code, id) => current && (setOpen(null), setShown({ id: id ?? current.id, name: current.name, code, fresh: !!current.installing }), void load())}
      />
      <NewManager
        open={creating}
        onClose={() => setCreating(false)}
        onMade={(m, code) => {
          setCreating(false);
          setShown({ id: m.id, name: m.name, code, fresh: true });
          void load();
        }}
      />
      <CodeDialog shown={shown} onClose={() => setShown(null)} onCode={(code, id) => (setShown((s) => (s ? { ...s, code, id } : s)), void load())} />
    </>
  );
}

function ManagerRow({ m, now, where, onOpen }: { m: Manager; now: number; where: string; onOpen: () => void }) {
  const status = statusLine(m, now);
  return (
    <button type="button" onClick={onOpen} className="flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11">
      <span aria-hidden className={cx("size-2 shrink-0 rounded-full", DOT[status.tone])} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className={cx("truncate text-[13px]", m.online || m.installing ? "text-ink" : "text-ink-2")}>{m.name}</span>
          {m.default && <Pill tone="accent">{t("settings-managers.default")}</Pill>}
          {m.pending_restart && <Pill tone="orange">{t("settings-managers.pending_restart")}</Pill>}
          {m.needs_update && <Pill tone="orange">{t("settings-managers.needs_update")}</Pill>}
        </div>
        <div className="mt-0.5 truncate text-[11.5px] text-ink-3">{[status.text, where].filter(Boolean).join(" · ")}</div>
      </div>
      <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
    </button>
  );
}

/** This device's pushes from one manager (NotifyPrefs.muted_managers); not shown by a hub from before them. */
function PushSwitch({ id }: { id: string }) {
  const prefs = useNotifyPrefs();
  const generation = useNotifyPrefsGeneration();
  useEffect(() => void loadNotifyPrefs().catch(() => {}), [generation]);
  if (!prefs.muted_managers) return null;
  const on = !managerMuted(prefs, id, id);
  return (
    <div className="flex flex-col gap-1.5">
      <div className="overflow-hidden rounded-card bg-inset shadow-hairline">
        <Row label={t("settings-managers.push")}>
          <Switch
            on={on}
            label={t("settings-managers.push")}
            onChange={(next) => void saveManagerPush(id, next).catch((e) => {
              if (!isAbort(e)) toast(t("settings-managers.push_failed", { error: managerError(e) }), "error");
            })}
          />
        </Row>
      </div>
      <p className="px-1 text-[11.5px] leading-snug text-ink-3">{t("settings-managers.push_note")}</p>
    </div>
  );
}

/** The built-in assistant's place in the switcher (#9055): off keeps it out while it is not used. The hub refuses to
 *  hide it while it is the default or has a computer, so the switch cannot turn off then; it can always turn on. */
function SwitcherSwitch({ m, ownMachines, onChanged }: { m: Manager; ownMachines: number; onChanged: () => void }) {
  const [busy, setBusy] = useState(false);
  const inUse = !!m.default || ownMachines > 0;
  const on = !m.hide;
  const save = (next: boolean) => {
    setBusy(true);
    hideManager(m.id, !next)
      .then(onChanged, (e) => {
        if (!isAbort(e)) toast(t("settings-managers.in_switcher_failed", { error: managerError(e) }), "error");
      })
      .finally(() => setBusy(false));
  };
  return (
    <div className="flex flex-col gap-1.5">
      <div className="overflow-hidden rounded-card bg-inset shadow-hairline">
        <Row label={t("settings-managers.in_switcher")}>
          <Switch on={on} label={t("settings-managers.in_switcher")} disabled={busy || (on && inUse)} onChange={save} />
        </Row>
      </div>
      <p className="px-1 text-submeta leading-snug text-ink-3">
        {t(inUse ? "settings-managers.in_switcher_in_use" : "settings-managers.in_switcher_note")}
      </p>
    </div>
  );
}

type Step = "view" | "rename" | "move" | "delete";

function ManagerDetail({ m, onClose, onChanged, onCode }: { m: Manager | null; onClose: () => void; onChanged: () => void; onCode: (c: InstallCode, id?: string) => void }) {
  const [step, setStep] = useState<Step>("view");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const id = m?.id;
  useEffect(() => {
    setStep("view");
    setError("");
  }, [id]);
  const machines = useStore((s) => s.machines);
  // what the dialog shows while closing (m is null by then)
  const [last, setLast] = useState<Manager | null>(null);
  useEffect(() => void (m && setLast(m)), [m]);
  const shownM = m ?? last;
  if (!shownM) return null;

  const run = async (work: () => Promise<unknown>, after?: () => void) => {
    setBusy(true);
    setError("");
    try {
      await work();
      onChanged();
      (after ?? (() => setStep("view")))();
    } catch (e) {
      setError(managerError(e));
    } finally {
      setBusy(false);
    }
  };
  const installing = !!shownM.installing;
  const ownMachines = machines.filter((x) => x.manager === shownM.id).length;
  const blocked = deleteBlocked(shownM);
  const status = statusLine(shownM);
  const where = whereText(shownM, machines);
  const code = () => run(() => renewCode(shownM.id, shownM.name, installing).then((r) => onCode(r.code, r.id)));

  let body: React.ReactNode;
  let footer: React.ReactNode;
  if (step === "rename") {
    const ok = validName(name);
    body = (
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (ok && !busy) void run(() => renameManager(shownM.id, name.trim()));
        }}
      >
        <input
          autoFocus
          value={name}
          maxLength={NAME_MAX * 2}
          onChange={(e) => setName(e.target.value)}
          placeholder={t("settings-managers.name_placeholder")}
          aria-label={t("settings-managers.name")}
          className={inputClass}
        />
      </form>
    );
    footer = (
      <>
        <Button tone="quiet" disabled={busy} onClick={() => setStep("view")}>{t("common.cancel")}</Button>
        <Button tone="primary" busy={busy} disabled={!ok} onClick={() => void run(() => renameManager(shownM.id, name.trim()))}>{t("settings-managers.save")}</Button>
      </>
    );
  } else if (step === "move") {
    body = <p className="text-[12.5px] leading-relaxed text-ink-2">{t("settings-managers.move_confirm")}</p>;
    footer = (
      <>
        <Button tone="quiet" disabled={busy} onClick={() => setStep("view")}>{t("common.cancel")}</Button>
        <Button tone="danger" busy={busy} onClick={() => void code()}>{t("settings-managers.move")}</Button>
      </>
    );
  } else if (step === "delete") {
    body = (
      <div className="flex flex-col gap-2 text-[12.5px] leading-relaxed text-ink-2">
        <p>{t(installing ? "settings-managers.cancel_install_confirm" : "settings-managers.delete_confirm", { name: shownM.name })}</p>
        {/* what goes with it (docs/assistant/managers.md "Moving a machine or a source"): its computers come back, its sources don't */}
        {!installing && ownMachines > 0 && <p>{t("settings-managers.delete_machines", { count: ownMachines })}</p>}
        {!installing && <p className="text-orange">{t("settings-managers.delete_sources")}</p>}
      </div>
    );
    footer = (
      <>
        <Button tone="quiet" disabled={busy} onClick={() => setStep("view")}>{t("settings-managers.keep")}</Button>
        <Button tone="danger" busy={busy} onClick={() => void run(() => deleteManager(shownM.id), onClose)}>
          {t(installing ? "settings-managers.cancel_install" : "settings-managers.delete")}
        </Button>
      </>
    );
  } else {
    body = (
      <div className="flex flex-col gap-4">
        <div className="divide-y divide-line overflow-hidden rounded-card bg-inset shadow-hairline">
          <Row label={t("settings-managers.row_status")}>
            {shownM.pending_restart && <Pill tone="orange">{t("settings-managers.pending_restart")}</Pill>}
            {shownM.needs_update && <Pill tone="orange">{t("settings-managers.needs_update")}</Pill>}
            <span aria-hidden className={cx("size-2 shrink-0 rounded-full", DOT[status.tone])} />
            <span className="truncate">{status.text}</span>
          </Row>
          {where && <Row label={t("settings-managers.row_where")}><span className="max-w-[240px] truncate" title={where}>{where}</span></Row>}
          {shownM.version && <Row label={t("settings-managers.row_version")} mono><span className="max-w-[240px] truncate">{shownM.version}</span></Row>}
          {shownM.online && shownM.since && <Row label={t("settings-managers.row_since")}>{ago(shownM.since)}</Row>}
          {!shownM.online && shownM.last_seen && <Row label={t("settings-managers.row_last_seen")}>{ago(shownM.last_seen)}</Row>}
        </div>
        {shownM.pending_restart && <p className="-mt-2 px-1 text-submeta leading-snug text-orange" data-testid="pending-restart-note">{t("settings-managers.pending_restart_note")}</p>}
        {shownM.needs_update && <p className="-mt-2 px-1 text-[11.5px] leading-snug text-ink-3">{t("settings-managers.needs_update_note")}</p>}
        {!installing && <PushSwitch id={shownM.id} />}
        {shownM.builtin && !installing && <SwitcherSwitch m={shownM} ownMachines={ownMachines} onChanged={onChanged} />}
        <div className="flex flex-wrap gap-2">
          {!installing && (
            <Button icon="pencil" disabled={busy} onClick={() => (setName(shownM.name), setStep("rename"))}>{t("settings-managers.rename")}</Button>
          )}
          {!installing && !shownM.default && (
            <Button icon="star" busy={busy} onClick={() => void run(() => makeDefault(shownM.id))}>{t("settings-managers.make_default")}</Button>
          )}
          {!shownM.builtin && (
            <Button icon="retry" disabled={busy} onClick={() => (installing ? void code() : setStep("move"))}>
              {t(installing ? "settings-managers.new_code" : "settings-managers.move")}
            </Button>
          )}
          <Button
            icon="trash"
            disabled={busy || !!blocked}
            title={blocked || undefined}
            onClick={() => setStep("delete")}
            className="text-red enabled:hover:text-red"
          >
            {t(installing ? "settings-managers.cancel_install" : "settings-managers.delete")}
          </Button>
        </div>
        {blocked && <p className="-mt-2 text-[11.5px] leading-snug text-ink-3">{blocked}</p>}
      </div>
    );
    footer = <Button tone="primary" onClick={onClose}>{t("settings-managers.done")}</Button>;
  }

  return (
    <Dialog
      open={!!m}
      onClose={onClose}
      width={440}
      title={
        <span className="flex min-w-0 items-center gap-2">
          <span className="truncate">{step === "rename" ? t("settings-managers.rename") : shownM.name}</span>
          {step !== "rename" && shownM.default && <Pill tone="accent">{t("settings-managers.default")}</Pill>}
        </span>
      }
      footer={footer}
    >
      {body}
      {error && <p role="alert" className="mt-3 text-[12.5px] text-red">{error}</p>}
    </Dialog>
  );
}
