// Settings v2 Knowledge page (#23508):
// Consolidates knowledge topics, item overrides, chat rules, document rules, per-source rule
// overrides, and retention controls into 5 cohesive <Group title> cards (1:1 right-rail TOC) with
// compact inline hints, zero orphan paragraphs, and full hub API & concurrency parity.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { hubServes, moduleFeature } from "../../core/module-host";
import { t } from "../../i18n";
import { api, credentialOwner, enc, errorText, getToken, subscribeCredentialOwner } from "../../lib/api";
import type { HubConnector } from "../../lib/connectors";
import type { KBDetailResponse, KBList } from "../../lib/kb";
import {
  groupSelectionRule,
  isSelectionSources,
  moveSelectionLevel,
  selectChatSources,
  selectionItemKey,
  validSelection,
  type KBSelection,
  type SelectionCandidates,
  type SelectionItem,
  type SelectionRules,
  type SelectionSources,
} from "../../lib/kb-selection";
import { defaultManager, MANAGER_HEADER, messageManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { onHubEvent, useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { SourceRuleOverrides } from "../settings/KnowledgeSourceOverrides";
import { Group, Row, RowFailed, settingsInputClass, Switch } from "../settings/SettingsParts";

const text = (key: string, values?: Record<string, string | number>) => t(`settings-knowledge.${key}`, values);

export function KnowledgePage({ manager }: { manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <>
          <KnowledgeTopicsCard key={`topics/${owner}/${target}`} manager={target} />
          <KnowledgeSelectionV2 key={`${owner}/${target}`} manager={target} owner={owner} />
        </>
      )}
    </ConfigurationManager>
  );
}

function KnowledgeTopicsCard({ manager }: { manager: string }) {
  const [on, setOn] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const headers = { [MANAGER_HEADER]: manager };

  useEffect(() => {
    const ac = new AbortController();
    api<{ kb_topics?: boolean }>("/assistant", { headers, signal: ac.signal }).then(
      (r) => setOn(r.kb_topics ?? true),
      (e) => !ac.signal.aborted && setError(errorText(e)),
    );
    return () => ac.abort();
    // Wrapper remounts when manager changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const change = async (next: boolean) => {
    setBusy(true);
    setOn(next);
    try {
      const r = await api<{ kb_topics?: boolean }>("/assistant", { method: "PUT", json: { kb_topics: next }, headers });
      setOn(r.kb_topics ?? next);
    } catch (e) {
      setOn(!next);
      toast(t("settings-knowledgetopics.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Group title={text("topics_title")} anchor="knowledge-topics">
      <Row
        anchor="knowledge-topics-switch"
        label={text("topics_switch")}
        hint={error ? t("settings-knowledgetopics.load_failed", { error }) : t("settings-v2.knowledge_topics_hint")}
        wrapHint
      >
        <Switch
          on={on ?? true}
          onChange={(v) => void change(v)}
          disabled={on === null || busy}
          label={text("topics_switch")}
        />
      </Row>
      <Row
        anchor="knowledge-map"
        label={t("settings-knowledgetopics.open_map")}
        hint={t("settings-v2.knowledge_map_hint")}
        onClick={() => navigate({ name: "kb", kind: "map" })}
      />
    </Group>
  );
}

function KnowledgeSelectionV2({ manager, owner }: { manager: string; owner: string }) {
  const [token] = useState(getToken);
  const historyModule = useStore((s) => hubServes(moduleFeature("knowledge-ui"), s));
  const [selection, setSelection] = useState<KBSelection | null>(null);
  const [saved, setSaved] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [stale, setStale] = useState(false);
  const [notice, setNotice] = useState("");
  const [picker, setPicker] = useState<"chat" | "doc" | null>(null);
  const form = useRef<HTMLFormElement>(null);
  const active = useRef(false);
  const readEpoch = useRef(0);
  const changeEpoch = useRef(0);
  const state = useRef({ dirty: false, saving: false });
  const controllers = useRef(new Set<AbortController>());
  const dirty = selection !== null && JSON.stringify(selection) !== saved;
  state.current = { dirty, saving };

  const current = () => active.current && credentialOwner() === owner && getToken() === token;

  async function request<T>(path: string, method = "GET", json?: unknown): Promise<T> {
    const controller = new AbortController();
    controllers.current.add(controller);
    try {
      return await api<T>(path, {
        method,
        json,
        token,
        tokenOwner: owner,
        headers: { [MANAGER_HEADER]: manager },
        signal: controller.signal,
      });
    } finally {
      controllers.current.delete(controller);
    }
  }

  async function load() {
    const epoch = ++readEpoch.current;
    setLoading(true);
    setError("");
    setPicker(null);
    try {
      const next = await request<unknown>("/kb/selection");
      if (!current() || epoch !== readEpoch.current) return;
      if (!validSelection(next)) throw new Error(text("unsupported"));
      setSelection(next);
      setSaved(JSON.stringify(next));
      setStale(false);
      setNotice("");
    } catch (e) {
      if (current() && epoch === readEpoch.current) setError(errorText(e));
    } finally {
      if (current() && epoch === readEpoch.current) setLoading(false);
    }
  }

  useEffect(() => {
    active.current = true;
    void load();
    const stop = onHubEvent("kb_selection", (msg) => {
      if (!current() || messageManager(msg) !== manager) return;
      changeEpoch.current++;
      if (state.current.dirty || state.current.saving) setStale(true);
      else void load();
    });
    return () => {
      active.current = false;
      readEpoch.current++;
      controllers.current.forEach((c) => c.abort());
      stop();
    };
    // Wrapper remounts the editor for a different credential or manager.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const edit = (change: (draft: KBSelection) => void) => {
    state.current.dirty = true;
    setSelection((before) => {
      if (!before) return before;
      const next = structuredClone(before);
      change(next);
      return next;
    });
    setNotice("");
  };

  async function save() {
    if (
      !current() ||
      !selection ||
      !dirty ||
      loading ||
      state.current.saving ||
      stale ||
      !form.current?.reportValidity() ||
      !validSelection(selection)
    ) {
      return;
    }
    setSaving(true);
    state.current.saving = true;
    const changesBeforeSave = changeEpoch.current;
    setError("");
    try {
      const next = await request<unknown>("/kb/selection", "PUT", selection);
      if (!current()) return;
      if (!validSelection(next)) throw new Error(text("unsupported"));
      setSelection(next);
      setSaved(JSON.stringify(next));
      state.current.dirty = false;
      setNotice(text("saved"));
      if (changeEpoch.current !== changesBeforeSave) {
        const changesBeforeRead = changeEpoch.current;
        const canonical = await request<unknown>("/kb/selection");
        if (current() && changesBeforeRead === changeEpoch.current && JSON.stringify(canonical) === JSON.stringify(next)) {
          setStale(false);
        }
      }
    } catch (e) {
      if (current()) setError(errorText(e));
    } finally {
      if (current()) {
        setSaving(false);
        state.current.saving = false;
      }
    }
  }

  const add = (item: SelectionItem) => {
    if (!current()) return;
    edit((s) => {
      s.items ??= [];
      if (!s.items.some((it) => selectionItemKey(it) === selectionItemKey(item))) s.items.push(item);
    });
    setPicker(null);
  };

  const valid = selection ? validSelection(selection) : true;

  return (
    <form ref={form} onSubmit={(e) => { e.preventDefault(); void save(); }} aria-label={text("title")}>
      {loading && (
        <div className="mb-6">
          <Loading />
        </div>
      )}
      {error && (
        <Group toc={false}>
          <RowFailed text={error} retry={text("reload")} onRetry={() => void load()} />
        </Group>
      )}
      {stale && (
        <div role="alert" className="sv2-safe-banner">
          <span>{text("external_change")}</span>
          <Button size="sm" tone="secondary" onClick={() => void load()}>
            {text("reload")}
          </Button>
        </div>
      )}
      {selection && (
        <>
          <fieldset disabled={loading || saving} className="min-w-0">
            <Group title={t("settings-v2.section_knowledge_items")} anchor="knowledge-items">
              {(selection.items ?? []).length === 0 ? (
                <div className="flex flex-wrap items-center justify-between gap-2.5 px-4 py-3">
                  <p className="min-w-0 flex-1 text-label text-ink-3">{text("no_items")}</p>
                  <div className="flex shrink-0 flex-wrap items-center gap-2">
                    {historyModule && (
                      <Button size="sm" tone="secondary" onClick={() => setPicker(picker === "chat" ? null : "chat")}>
                        {text("add_chat")}
                      </Button>
                    )}
                    <Button size="sm" tone="secondary" onClick={() => setPicker(picker === "doc" ? null : "doc")}>
                      {text("add_doc")}
                    </Button>
                  </div>
                </div>
              ) : (
                <>
                  {(selection.items ?? []).map((item, index) => (
                    <div key={selectionItemKey(item)} className="px-4 py-3" data-selection-item={selectionItemKey(item)}>
                      <div className="flex min-w-0 items-start justify-between gap-2">
                        <div className="min-w-0 flex-1">
                          <div className="break-words text-meta font-medium text-ink">{item.name || item.id}</div>
                          <div className="mt-0.5 break-all text-submeta text-ink-3">
                            {text(item.kind)} · {item.source} · {item.id}
                          </div>
                        </div>
                        <Button
                          size="sm"
                          tone="quiet"
                          onClick={() => edit((s) => { s.items!.splice(index, 1); })}
                        >
                          {text("remove")}
                        </Button>
                      </div>
                      <div className="mt-2.5 flex flex-wrap items-center gap-x-4 gap-y-2">
                        <InlineToggle
                          label={text("read")}
                          on={item.read}
                          onChange={(on) =>
                            edit((s) => {
                              s.items![index].read = on;
                              if (!on) s.items![index].store = false;
                            })
                          }
                        />
                        <InlineToggle
                          label={text("store")}
                          on={item.store}
                          disabled={!item.read}
                          onChange={(on) => edit((s) => { s.items![index].store = on; })}
                        />
                        <DaysInput
                          label={text("days")}
                          value={item.days}
                          onChange={(n) => edit((s) => { s.items![index].days = n; })}
                        />
                      </div>
                      <p className="mt-1.5 text-submeta leading-snug text-ink-3">
                        {text(
                          !item.read
                            ? "not_read"
                            : item.store
                              ? item.kind === "doc"
                                ? "store_all_doc"
                                : "store_all"
                              : item.kind === "chat"
                                ? "chat_personal"
                                : "doc_rules",
                        )}
                      </p>
                    </div>
                  ))}
                  <div className="flex flex-wrap items-center gap-2 px-4 py-2.5">
                    {historyModule && (
                      <Button size="sm" tone="secondary" onClick={() => setPicker(picker === "chat" ? null : "chat")}>
                        {text("add_chat")}
                      </Button>
                    )}
                    <Button size="sm" tone="secondary" onClick={() => setPicker(picker === "doc" ? null : "doc")}>
                      {text("add_doc")}
                    </Button>
                  </div>
                </>
              )}
              {picker && (
                <ItemPicker
                  key={picker}
                  kind={picker}
                  request={request}
                  current={current}
                  items={selection.items ?? []}
                  onAdd={add}
                  manager={manager}
                />
              )}
            </Group>

            {(["messages", "docs"] as const).map((kind) => (
              <RuleGroup
                key={kind}
                kind={kind}
                value={selection[kind]}
                reveal={!valid}
                onChange={(value) => edit((s) => { s[kind] = value; })}
              />
            ))}
            <SourceRuleOverrides
              selection={selection}
              edit={edit}
              request={request}
              current={current}
              manager={manager}
            />
          </fieldset>

          {!valid && (
            <p role="alert" className="mb-3 text-label text-red">
              {text("invalid_fields")}
            </p>
          )}

          <div className="sv2-kb-actions" data-knowledge-actions="">
            <span role="status" className="min-w-0 flex-1 text-submeta leading-snug text-ink-3">
              {notice || (dirty ? text("unsaved") : t("settings-v2.knowledge_pruning_hint"))}
            </span>
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              <Button disabled={saving || loading} onClick={() => void load()}>
                {text(dirty ? "discard_reload" : "reload")}
              </Button>
              <Button type="submit" tone="primary" busy={saving} disabled={!dirty || loading || stale || !valid}>
                {text("save")}
              </Button>
            </div>
          </div>
        </>
      )}
    </form>
  );
}

function DaysInput({
  label,
  value,
  onChange,
  context = false,
}: {
  label: string;
  value: number | null | undefined;
  onChange: (n: number | null) => void;
  context?: boolean;
}) {
  return (
    <label className="flex min-w-0 items-center gap-2 text-label text-ink-2">
      <span className="shrink-0">{label}</span>
      <input
        type="number"
        min={context ? 0 : 1}
        max={context ? 200 : 36500}
        step={1}
        value={value ?? ""}
        placeholder={text("default")}
        onChange={(e) => onChange(e.target.value === "" ? null : Number(e.target.value))}
        className={`${settingsInputClass} max-w-24 shrink-0`}
      />
    </label>
  );
}

function InlineToggle(props: { label: string; on: boolean; disabled?: boolean; onChange: (on: boolean) => void }) {
  return (
    <span className="inline-flex items-center gap-2 text-meta text-ink">
      <span>{props.label}</span>
      <Switch {...props} />
    </span>
  );
}

function RuleGroup({
  kind,
  value,
  reveal,
  onChange,
}: {
  kind: "messages" | "docs";
  value: SelectionRules;
  reveal: boolean;
  onChange: (rules: SelectionRules) => void;
}) {
  const rule = (name: string, field: string, next: number | boolean | null) =>
    onChange({ ...value, rules: { ...value.rules, [name]: { ...value.rules[name], [field]: next } } });

  return (
    <Group
      title={text(kind)}
      anchor={`knowledge-${kind}`}
      footer={t(kind === "messages" ? "settings-v2.knowledge_messages_hint" : "settings-v2.knowledge_docs_hint")}
      collapsible
      reveal={reveal}
    >
      {value.order.map((level, index) => (
        <div key={level.join("/")} className="px-4 py-3" data-selection-level={`${kind}/${index}`}>
          <div className="mb-2.5 flex flex-wrap items-center gap-2">
            <span className="flex-1 text-label font-medium text-ink-3">{text("level", { n: index + 1 })}</span>
            <Button
              size="sm"
              tone="quiet"
              disabled={index === 0}
              onClick={() => onChange({ ...value, order: moveSelectionLevel(value.order, index, -1) })}
            >
              {text("up")}
            </Button>
            <Button
              size="sm"
              tone="quiet"
              disabled={index === value.order.length - 1}
              onClick={() => onChange({ ...value, order: moveSelectionLevel(value.order, index, 1) })}
            >
              {text("down")}
            </Button>
          </div>
          <div className="flex flex-col gap-3">
            {level.map((name) => (
              <div key={name} className="sv2-kb-rule" data-selection-rule={`${kind}/${name}`}>
                <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
                  <InlineToggle
                    label={text(`rule_${kind}_${name}`)}
                    on={value.rules[name].on}
                    onChange={(on) => rule(name, "on", on)}
                  />
                  <DaysInput
                    label={text("days")}
                    value={value.rules[name].days}
                    onChange={(n) => rule(name, "days", n)}
                  />
                  {kind === "messages" && (
                    <DaysInput
                      label={text("attachments")}
                      value={value.rules[name].attachment_days}
                      onChange={(n) => rule(name, "attachment_days", n)}
                    />
                  )}
                </div>
                {kind === "messages" && name === "mentions" && (
                  <div className="mt-2 flex items-center justify-between gap-3">
                    <span className="text-label text-ink-2">{text("include_all")}</span>
                    <Switch
                      label={text("include_all")}
                      on={value.rules[name].include_all ?? true}
                      onChange={(on) => rule(name, "include_all", on)}
                    />
                  </div>
                )}
                {kind === "messages" && name === "mine" && (
                  <div className="mt-2">
                    <DaysInput
                      context
                      label={text("context")}
                      value={value.rules[name].context}
                      onChange={(n) => rule(name, "context", n)}
                    />
                  </div>
                )}
                {(index > 0 || level.length > 1) && (
                  <div className="mt-2 flex flex-wrap gap-1.5">
                    <Button
                      size="sm"
                      tone="quiet"
                      disabled={index === 0}
                      onClick={() => onChange({ ...value, order: groupSelectionRule(value.order, name, true) })}
                    >
                      {text("join")}
                    </Button>
                    <Button
                      size="sm"
                      tone="quiet"
                      disabled={level.length === 1}
                      onClick={() => onChange({ ...value, order: groupSelectionRule(value.order, name, false) })}
                    >
                      {text("split")}
                    </Button>
                  </div>
                )}
              </div>
            ))}
          </div>
        </div>
      ))}
    </Group>
  );
}

function ItemPicker({
  kind,
  request,
  current,
  items,
  onAdd,
  manager,
}: {
  kind: "chat" | "doc";
  request: <T>(path: string) => Promise<T>;
  current: () => boolean;
  items: SelectionItem[];
  onAdd: (item: SelectionItem) => void;
  manager: string;
}) {
  const [sources, setSources] = useState<HubConnector[]>([]);
  const [advertised, setAdvertised] = useState<SelectionSources | null>(null);
  const [source, setSource] = useState("");
  const [choices, setChoices] = useState<SelectionItem[]>([]);
  const [docs, setDocs] = useState<KBList["items"]>([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(true);
  const [cached, setCached] = useState(false);
  const [query, setQuery] = useState("");
  const epoch = useRef(0);

  useEffect(() => {
    let live = true;
    setBusy(true);
    if (kind === "chat") {
      const connectorsRead = request<{ connectors: HubConnector[] }>("/connectors");
      const sourcesRead = request<unknown>("/kb/selection/sources").catch(() => null);
      void Promise.all([connectorsRead, sourcesRead])
        .then(([data, sourcesData]) => {
          if (!live || !current()) return;
          setSources(data.connectors ?? []);
          setAdvertised(isSelectionSources(sourcesData) ? sourcesData : null);
        })
        .catch((e) => {
          if (live && current()) setError(errorText(e));
        })
        .finally(() => {
          if (live && current()) setBusy(false);
        });
    } else {
      void request<KBList>("/kb/docs")
        .then((data) => {
          if (!live || !current()) return;
          setDocs(data.items ?? []);
        })
        .catch((e) => {
          if (live && current()) setError(errorText(e));
        })
        .finally(() => {
          if (live && current()) setBusy(false);
        });
    }
    return () => {
      live = false;
      epoch.current++;
    };
    // Request ownership is immutable for the lifetime of this picker.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const sourceList = selectChatSources(sources, manager, defaultManager(), advertised);

  async function chats(id: string) {
    setSource(id);
    setChoices([]);
    setError("");
    setCached(false);
    const seq = ++epoch.current;
    if (!id) {
      setBusy(false);
      return;
    }
    setBusy(true);
    try {
      const data = await request<SelectionCandidates>(`/kb/selection/candidates?source=${enc(id)}`);
      if (seq !== epoch.current || !current()) return;
      setCached(data.cached === true);
      setChoices(
        (data.chats ?? [])
          .filter((c) => c.source && c.id)
          .map((c) => ({ source: c.source, kind: "chat", id: c.id, name: c.name, read: true, store: false, days: null })),
      );
    } catch (e) {
      if (seq === epoch.current && current()) setError(errorText(e));
    } finally {
      if (seq === epoch.current && current()) setBusy(false);
    }
  }

  async function document(id: string, name: string) {
    const seq = ++epoch.current;
    setBusy(true);
    setError("");
    try {
      const data = await request<KBDetailResponse>(`/kb/docs/${enc(id)}`);
      if (seq !== epoch.current || !current()) return;
      const meta = data.detail?.meta;
      if (typeof meta?.source !== "string" || !meta.source || typeof meta.id !== "string" || !meta.id) {
        throw new Error(text("missing_identity"));
      }
      onAdd({ source: meta.source, kind: "doc", id: meta.id, name, read: true, store: false, days: null });
    } catch (e) {
      if (seq === epoch.current && current()) setError(errorText(e));
    } finally {
      if (seq === epoch.current && current()) setBusy(false);
    }
  }

  const exists = (item: SelectionItem) => items.some((it) => selectionItemKey(it) === selectionItemKey(item));
  const needle = query.toLocaleLowerCase();

  return (
    <div className="bg-inset px-4 py-3" aria-label={text(kind === "chat" ? "add_chat" : "add_doc")}>
      {kind === "chat" && (
        <label className="mb-2.5 block text-label text-ink-2">
          <span className="mb-1 block">{text("source")}</span>
          <select
            aria-label={text("source")}
            value={source}
            onChange={(e) => void chats(e.target.value)}
            className={settingsInputClass}
          >
            <option value="">{text("choose_source")}</option>
            {sourceList.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} · {s.id}
              </option>
            ))}
          </select>
        </label>
      )}
      <input
        aria-label={text("search")}
        placeholder={text("search")}
        className={settingsInputClass}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
      />
      {busy && (
        <div className="mt-2">
          <Loading />
        </div>
      )}
      {error && (
        <p role="alert" className="mt-2 text-label text-red">
          {error}
        </p>
      )}
      {cached && <p className="mt-2 text-submeta text-ink-3">{text("cached")}</p>}
      {!busy && !error && kind === "chat" && sourceList.length === 0 && (
        <p className="mt-2 text-submeta text-ink-3">{text("no_sources")}</p>
      )}
      {!busy && (
        <div className="mt-2 max-h-64 divide-y divide-line overflow-y-auto rounded-control bg-surface shadow-hairline">
          {kind === "chat"
            ? choices
                .filter((it) => `${it.name} ${it.id}`.toLocaleLowerCase().includes(needle))
                .map((it) => (
                  <Row key={selectionItemKey(it)} label={it.name || it.id} hint={`${it.source} · ${it.id}`} wrapHint>
                    <Button size="sm" disabled={exists(it)} onClick={() => onAdd(it)}>
                      {text(exists(it) ? "added" : "add")}
                    </Button>
                  </Row>
                ))
            : docs
                ?.filter((it) => `${it.name} ${it.id}`.toLocaleLowerCase().includes(needle))
                .map((it) => (
                  <Row key={it.id} label={it.name} hint={it.id} wrapHint>
                    <Button size="sm" onClick={() => void document(it.id, it.name)}>
                      {text("add")}
                    </Button>
                  </Row>
                ))}
          {((kind === "doc" && !docs?.length) || (kind === "chat" && source && choices.length === 0)) && (
            <p className="px-3 py-2.5 text-label text-ink-3">{text("no_candidates")}</p>
          )}
        </div>
      )}
    </div>
  );
}
