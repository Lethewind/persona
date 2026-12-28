// Dedicated L1-L4 Feishu Bot detail composition in unified Settings:
//   - L1 Hero: unique master enable switch, paired owner + last message summary, quick actions (Send test / Scan to create / Get pairing code),
//     and conditional alert strip for errors, missing lark-cli scopes, or unauthorized reading.
//   - L2-A Chat & group conversations: Card 1 (Conversation routing & topic groups), Card 2 (Group access with folded Blocked disclosure),
//     Card 3 (6 core switches + folded DisclosureRow for advanced display & reply tuning).
//   - L2-B Message reading & daily sync: Card 4 (lark-cli reading + Inbox/Knowledge/owned comments + folded triage & docs, no jump row),
//     Card 5 (LarkSync relocated from top + Knowledge scope), Card 6 (PolicySummaryRow + Subscriptions).
//   - L3 Related context: non-empty ConnectedWorkGroup + folded Agents driven in Feishu.
//   - L4 App credentials & danger zone: folded custom Feishu credentials & lark-cli profile switcher + unified DangerZone with Dialog confirmations.
import { Fragment, useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { ConnectedWorkGroup, useExternalBindingSummary } from "../../../features/external-sources/ConnectedWorkGroup";
import { PolicySummaryGroup } from "../../../features/external-sources/PolicySummaryRow";
import { isExternalSourcesUnsupported } from "../../../features/external-sources/api";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { settingsTarget, type ChannelDetail } from "../../../lib/channels";
import {
  connectorState, connectorSummary, connectorTone, deleteConnectorArchive, deleteConnectorData, deletedLine,
  feedsFooter, isEnabled, larkcliOptions, setConnector, signsInHere, storesData,
  type ConnectorTone, type HubConnector,
} from "../../../lib/connectors";
import {
  botConfigured, botStateText, botStatus, botTone, configureBotMeeting, credentialsChanged, credentialsOf, credentialsUpdate, secretStored,
  DEFAULT_FEATURES, DEFAULT_NUDGE_AFTER, featureEdit, livePairing, nudgeChoices,
  nudgeLabel, pairBot, pairingLeft, testBot, tokenSourceOf, unpairBot, updateBot,
  type BotCredentials, type BotFeatures, type FeishuBotStatus, type MeetingConfigureResult, type TokenSource,
} from "../../../lib/feishu-bot";
import { ago, safeWebURL } from "../../../lib/format";
import { ownedAssistant, type ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { useStore } from "../../../lib/store";
import { countsOf, useSubscriptionSummary } from "../../../lib/subscriptions";
import { documentPage, visiblePoll } from "../../../lib/visible-poll";
import { Button, copyText, cx, Dialog, Spinner, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { scrollBehavior } from "../../../ui/stream/motion";
import { BindSteps, ChannelTargetControls } from "./ChannelControls";
import { LarkCLIDocuments, LarkCLITriage, useActions } from "./ConnectorControls";
import { SignInSteps } from "./ConnectorSignIn";
import { LarkSyncSection } from "../LarkSyncSection";
import { Group, Row, settingsFieldClass, settingsInputClass, SettingsHint, Switch } from "../SettingsParts";
import { useChannelController } from "./ChannelSection";
import { ConnectorConnectionBlock } from "./ConnectorSection";
import {
  BuiltinMark, ConnectorReadError, IntegrationDetailShell, IntegrationSubscriptionsRow,
  KnowledgeScopeRow, LastChannelEvent, originBadgeLabel, IntegrationStatus,
  type IntegrationDetailSlots,
} from "./DetailShell";
import { FEATURES, STEPS, TopicGroups } from "./FeishuBotControls";
import { FeishuCompanions } from "./FeishuCompanions";
import { FeishuGroupAccess } from "./FeishuGroupAccess";
import { MeetingRules } from "./MeetingRules";
import { MEETING_AUTO_JOIN, projectMeetingAutoJoin } from "./meeting-auto-join-placements";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../../lib/viewport";
import { LarkCLIKeptHint, TokenProviderRows, TokenSourceChoiceRow, UseAnotherApp } from "./FeishuBotTokenSource";
import { type IntegrationTarget } from "./model";
import { DangerZone, DisclosureRow, SectionHeading } from "./primitives";
import { withChannelAccess, type IntegrationDetailModel } from "./detailModel";
import { useDetailConnectors } from "./useDetailConnectors";
import { useScopedAssistant } from "../../../lib/useScopedAssistant";

const SOURCE_REPORT_DELAYS = [0, 1, 2, 5, 10, 15, 30, 60];

function meetingConfigureReason(res: MeetingConfigureResult | null): string {
  if (!res || res.ok) return "";
  if (res.issue === "patch_scope") return t("settings-feishubot.meetings_configure_patch_scope");
  return res.reason ?? "";
}

const BOT_DOT: Record<"green" | "red" | "orange", string> = {
  green: "bg-green",
  red: "bg-red",
  orange: "bg-orange",
};

const CONN_DOT: Record<ConnectorTone, string> = {
  green: "bg-green",
  orange: "bg-orange",
  red: "bg-red",
  idle: "bg-line-strong",
};

/** Highest-frequency everyday bot toggles kept directly visible in L2-A Card 3. */
export const FEISHU_CORE_FEATURE_KEYS: readonly (keyof BotFeatures)[] = [
  "main",
  "cards",
  "pushes",
  "sync",
  "reports",
  "agents",
];

const CORE_FEATURE_SET = new Set<keyof BotFeatures>(FEISHU_CORE_FEATURE_KEYS);

const HUB_GATED_FEATURE_KEYS = new Set<keyof BotFeatures>([
  "persona_cards",
  "agent_done",
  "report_steps",
  "answer_new_card",
  "topic_cot",
  "dm_cot",
  "cot_answer",
  "read_group",
  "read_group_direct",
  "meetings",
]);

function shortAppID(id: string): string {
  return id.length > 14 ? `${id.slice(0, 8)}…${id.slice(-4)}` : id;
}

function readTone(c: HubConnector): ConnectorTone {
  if (c.status === "no_permission" || c.status === "not_signed_in" || c.status === "rate_limited") return "orange";
  return connectorTone(c);
}

function permissionLink(c: HubConnector): string {
  return safeWebURL(c.guide_url, true) || safeWebURL(c.permission_url, true) || "";
}

function isFeatureVisible(key: keyof BotFeatures, features: BotFeatures): boolean {
  return !HUB_GATED_FEATURE_KEYS.has(key) || features[key] !== undefined;
}

function isFeatureDisabled(key: keyof BotFeatures, features: BotFeatures): boolean {
  return (
    (key === "persona_cards" && !features.cards) ||
    (key === "all_cards" && !features.cards) ||
    (key === "agent_done" && !features.pushes) ||
    (key === "only_conclusions" && features.reports === false) ||
    (key === "report_steps" && features.reports === false) ||
    (key === "read_group_direct" && !features.read_group) ||
    (key === "cot_answer" && !features.dm_cot && features.topic_cot === false)
  );
}

export interface FeishuBotController {
  client: ScopedAssistantClient;
  status: FeishuBotStatus | null;
  loading: boolean;
  saving: boolean;
  error: string;
  form: BotCredentials;
  changed: boolean;
  created: boolean;
  now: number;
  load: () => Promise<void>;
  reloadAll: (afterCreate?: boolean) => Promise<void>;
  edit: (next: BotCredentials) => void;
  run: (what: string, call: () => Promise<FeishuBotStatus>, done?: string, replace?: boolean) => Promise<boolean>;
  sendTest: () => Promise<void>;
}

/** Order status reads and confirmed writes for the detail. */
function useBot(client: ScopedAssistantClient, enabled: boolean) {
  const [status, setStatus] = useState<FeishuBotStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const requests = useRef({ issued: 0, confirmed: 0, loading: 0, live: false });
  // Reads are ordered by when they started, but only successful responses advance the confirmed state.
  // A confirmed write takes a new position at receipt time, fencing every read already in flight.
  const accept = useCallback((next: FeishuBotStatus, sequence = ++requests.current.issued) => {
    const state = requests.current;
    if (!state.live || sequence < state.confirmed) return false;
    state.confirmed = sequence;
    setStatus(next);
    setError("");
    if (sequence >= state.loading) setLoading(false);
    return true;
  }, []);
  const readStatus = useCallback(async (feedback = false) => {
    const sequence = ++requests.current.issued;
    if (feedback) {
      requests.current.loading = sequence;
      setLoading(true);
    }
    try {
      const next = await botStatus(client);
      if (!accept(next, sequence)) return;
      return { status: next, current: () => requests.current.live && requests.current.confirmed === sequence };
    } catch (e) {
      if (feedback && requests.current.live && sequence >= requests.current.confirmed) {
        setError(t("settings-feishubot.status_error", { error: errorText(e) }));
      }
      throw e;
    } finally {
      if (feedback && requests.current.live && requests.current.loading === sequence) setLoading(false);
    }
  }, [accept, client]);
  const load = useCallback(() => readStatus(true).then(() => {}, () => {}), [readStatus]);
  useEffect(() => {
    if (!enabled) return;
    requests.current.live = true;
    void load();
    return () => { requests.current.live = false; };
  }, [enabled, load]);
  return { status, accept, readStatus, loading, error, setError, load };
}

/** Shared Feishu Bot state powering Hero, Chat & group conversations, Message reading, and Credentials. */
export function useFeishuBotController(
  client: ScopedAssistantClient,
  enabled: boolean,
  reloadLarkcli: () => Promise<void>,
  reloadChannel: () => Promise<void>,
): FeishuBotController {
  const bot = useBot(client, enabled);
  const { status, accept, readStatus, loading, error, setError, load } = bot;
  const [form, setForm] = useState<BotCredentials>(() => (status ? credentialsOf(status) : { appID: "", appSecret: "", domain: "feishu" }));
  const [saving, setSaving] = useState(false);
  const [created, setCreated] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const changed = credentialsChanged(status, form);
  const pairing = livePairing(status, now);

  const changedRef = useRef(changed);
  changedRef.current = changed;
  const editedRef = useRef(false);
  const edit = useCallback((next: BotCredentials) => {
    editedRef.current = true;
    setForm(next);
  }, []);

  const adoptForm = useCallback((s: FeishuBotStatus, replace = false) => {
    if (replace || !editedRef.current || !changedRef.current) {
      editedRef.current = false;
      setForm(credentialsOf(s));
    }
  }, []);

  useEffect(() => {
    if (status && (!editedRef.current || !changed)) setForm(credentialsOf(status));
    // Only sync when saved credentials change on the hub.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [status?.app_id, status?.domain]);

  useEffect(() => {
    if (!enabled || !pairing || status?.owner) return;
    const tick = setInterval(() => setNow(Date.now()), 1000);
    let started = false;
    const stop = visiblePoll(() => {
      if (started) void readStatus().then((r) => { if (r?.current()) adoptForm(r.status); }, () => {});
    }, 3000, documentPage);
    started = true;
    return () => {
      clearInterval(tick);
      stop();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, pairing?.code, status?.owner]);

  const reloadAll = useCallback(async (afterCreate = false) => {
    const [next] = await Promise.all([
      readStatus().then((result) => {
        if (result?.current()) adoptForm(result.status);
        return result;
      }),
      reloadLarkcli().catch(() => {}),
      reloadChannel(),
    ]);
    if (afterCreate && next?.current()) setCreated(true);
  }, [readStatus, adoptForm, reloadLarkcli, reloadChannel]);

  const run = useCallback(async (what: string, call: () => Promise<FeishuBotStatus>, done?: string, replace = false) => {
    setSaving(true);
    try {
      const next = await call();
      if (accept(next)) {
        adoptForm(next, replace);
        void reloadChannel();
      }
      setError("");
      if (done) toast(done, "ok");
      return true;
    } catch (e) {
      const msg = t("settings-feishubot.error_with", { what, error: errorText(e) });
      setError(msg);
      toast(msg, "error");
      return false;
    } finally {
      setSaving(false);
    }
  }, [accept, adoptForm, reloadChannel, setError]);

  const sendTest = useCallback(async () => {
    setSaving(true);
    try {
      await testBot(client);
      toast(t("settings-feishubot.test_sent"), "ok");
      setError("");
    } catch (e) {
      const msg = t("settings-feishubot.test_failed", { error: errorText(e) });
      setError(msg);
      toast(msg, "error");
    } finally {
      setSaving(false);
    }
  }, [client, setError]);

  return { client, status, loading, saving, error, form, changed, created, now, load, reloadAll, edit, run, sendTest };
}

/** L2-B Card 4: Read Feishu messages as you (lark-cli) with inline Inbox/Knowledge switches and folded triage/docs. */
function FeishuReadCard({
  connector,
  client,
  waitsForApp,
  autoStart,
  editInbox,
  reload,
  onSaved,
}: {
  connector: HubConnector;
  client: ScopedAssistantClient;
  waitsForApp: boolean;
  autoStart: boolean;
  editInbox: boolean;
  reload: () => Promise<void>;
  onSaved: (next: HubConnector) => void;
}) {
  const actions = useActions(reload, client);
  const [rechecking, setRechecking] = useState(false);
  const [switching, setSwitching] = useState(false);

  const on = isEnabled(connector);
  const owned = larkcliOptions(connector.options);
  const scopes = connector.missing_scopes ?? [];
  const link = permissionLink(connector);
  const lacksPermission = connector.status === "no_permission" || scopes.length > 0;
  const tone = readTone(connector);

  const toggle = async (enabled: boolean) => {
    setSwitching(true);
    try {
      await setConnector(connector.id, { enabled }, connector.manager, client);
      await reload();
    } catch (e) {
      toast(t("settings-feishubot.error_with", { what: t("settings-feishubot.read_section"), error: errorText(e) }), "error");
    } finally {
      setSwitching(false);
    }
  };

  const setOwned = async (v: boolean) => {
    if (!owned) return;
    setSwitching(true);
    try {
      await setConnector(connector.id, { options: { ...owned, owned_all_comments: v } }, connector.manager, client);
      await reload();
    } catch (e) {
      toast(t("settings-feishubot.error_with", { what: t("settings-hubconnector.lark_docs_owned"), error: errorText(e) }), "error");
    } finally {
      setSwitching(false);
    }
  };

  const check = async () => {
    setRechecking(true);
    try {
      await reload();
    } finally {
      setRechecking(false);
    }
  };

  const triageDocsCount = owned
    ? (owned.triage_rules.trim() ? 1 : 0) + owned.documents.length + owned.wiki_spaces.length
    : 0;
  const triageDocsSummary = triageDocsCount > 0
    ? t("settings-integrations.feishu_triage_docs_summary_count", { count: triageDocsCount })
    : t("settings-integrations.feishu_triage_docs_summary_empty");

  const footerText = on
    ? (editInbox ? feedsFooter(connector) : "") || t("settings-feishubot.larkcli_dialog_footer")
    : t("settings-feishubot.read_off_footer");

  return (
    <div data-feishu-read-card>
      <Group
        anchor="feishu-read"
        title={t("settings-feishubot.read_section")}
        footer={footerText}
        right={
          <Switch
            on={on}
            onChange={(v) => void toggle(v)}
            disabled={switching || !!actions.busy}
            label={t("settings-feishubot.read_section")}
          />
        }
      >
        <Row label={t("settings-feishubot.read_as_you")}>
          <span className="flex min-w-0 items-center gap-1.5 text-label text-ink-2">
            <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", CONN_DOT[tone])} />
            <span className="truncate">
              {connectorState(connector)}
              {connector.status === "ok" && connector.account ? ` · ${connectorSummary(connector)}` : ""}
            </span>
          </span>
        </Row>

        {lacksPermission && (
          <div className="flex flex-col gap-2 px-4 py-2.5">
            <div className="text-label font-medium text-orange">{t("settings-feishubot.read_missing_title")}</div>
            {scopes.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {scopes.map((scope) => (
                  <span key={scope} className="rounded-control bg-orange-tint px-1.5 py-0.5 font-mono text-submeta text-orange">
                    {scope}
                  </span>
                ))}
              </div>
            ) : connector.error ? (
              <p className="text-label break-words text-ink-2 select-text">{connector.error}</p>
            ) : null}
            <div className="flex flex-wrap justify-end gap-2 pt-0.5">
              {link && (
                <Button tone="secondary" size="sm" onClick={() => window.open(link, "_blank", "noopener,noreferrer")}>
                  {t("settings-feishubot.read_open_platform")}
                </Button>
              )}
              <Button tone="quiet" size="sm" icon="retry" busy={rechecking} onClick={() => void check()}>
                {t("settings-feishubot.recheck")}
              </Button>
            </div>
          </div>
        )}

        {waitsForApp ? (
          <SettingsHint>{t("settings-feishubot.read_needs_app")}</SettingsHint>
        ) : signsInHere(connector) ? (
          <SignInSteps
            c={connector}
            client={client}
            reload={reload}
            autoStart={autoStart}
            startLabel={t(connector.status === "ok" ? "settings-feishubot.read_reauthorize" : "settings-feishubot.read_authorize")}
            startTone={connector.status === "ok" ? "quiet" : "accent"}
            bare
          />
        ) : null}

        {editInbox && connector.inbox !== undefined && (
          <div className="flex items-center gap-3 px-4 py-2.5">
            <span className="min-w-0 flex-1 truncate text-meta text-ink">{t("settings-hubconnector.to_inbox")}</span>
            {actions.busy === "inbox" && <Spinner />}
            <Switch
              on={connector.inbox}
              disabled={!!actions.busy || switching}
              label={t("settings-hubconnector.to_inbox")}
              onChange={(v) => void actions.run("inbox", () => setConnector(connector.id, { inbox: v }, connector.manager, client))}
            />
          </div>
        )}

        {editInbox && connector.archive !== undefined && (
          <div className="flex items-center gap-3 px-4 py-2.5">
            <span className="min-w-0 flex-1 truncate text-meta text-ink">{t("settings-hubconnector.to_knowledge")}</span>
            {actions.busy === "archive" && <Spinner />}
            <Switch
              on={connector.archive}
              disabled={!!actions.busy || switching}
              label={t("settings-hubconnector.to_knowledge")}
              onChange={(v) => void actions.run("archive", () => setConnector(connector.id, { archive: v }, connector.manager, client))}
            />
          </div>
        )}

        {on && owned && (
          <Row label={t("settings-hubconnector.lark_docs_owned")} hint={t("settings-hubconnector.lark_docs_owned_sub")} wrapHint>
            <Switch
              on={owned.owned_all_comments}
              disabled={switching || !!actions.busy}
              label={t("settings-hubconnector.lark_docs_owned")}
              onChange={(v) => void setOwned(v)}
            />
          </Row>
        )}

        {editInbox && owned && (
          <DisclosureRow
            icon="filter"
            anchor="feishu-triage-docs"
            title={t("settings-integrations.feishu_triage_docs_title")}
            summary={triageDocsSummary}
            lazy
          >
            <div className="divide-y divide-line">
              <LarkCLITriage key={`t:${JSON.stringify(connector.options)}`} options={owned} onSaved={onSaved} client={client} embedded />
              <LarkCLIDocuments key={`d:${JSON.stringify(connector.options)}`} options={owned} onSaved={onSaved} client={client} embedded />
            </div>
          </DisclosureRow>
        )}
      </Group>
    </div>
  );
}

/** Unified L1-L4 Feishu Bot detail view (built-in `feishu-bot`, `larkcli`, and `LarkSync`). */
export function FeishuBotDetail({
  resourceKey,
  target,
  model,
  manager,
  onBack,
  onSwitchAssistant,
  onSettings,
  onOpenSources,
}: {
  resourceKey: string;
  target: Extract<IntegrationTarget, { kind: "builtin" }>;
  model: IntegrationDetailModel;
  manager: string;
  onBack?: () => void;
  onSwitchAssistant?: () => void;
  onSettings?: (url: string, manager?: string) => void;
  onOpenSources?: (state?: string, manager?: string) => void;
}) {
  const channelId = target.channelId ?? null;
  const connectorId = target.connectorId ?? null;
  const { client } = useScopedAssistant(ownedAssistant(manager), "service", target.id);

  const channelCtl = withChannelAccess(useChannelController(channelId, manager), model);
  const { connectors: [larkcli], load: loadLarkcli, loading: connectorLoading, error: connectorError, onSaved } =
    useDetailConnectors(connectorId ? [connectorId] : [], manager, model.readConnectors);

  const showService = model.canShow("connection", "service");
  const botEditable = model.canEdit("connection", "service");
  const canDeliver = !!channelId && model.canEdit("conversation_and_push", "channel", channelId);
  const editInbox = model.canEdit("inbox_and_sync", "connector", connectorId ?? undefined);
  const showExternalSources = !!channelId && model.canEdit("external_sources", "channel", channelId);

  const feishuCtl = useFeishuBotController(client, botEditable || canDeliver, loadLarkcli, channelCtl.load);
  const { status, loading, saving, error, form, changed, created, now, reloadAll, edit, run, sendTest } = feishuCtl;
  const credentialsReadOnly = model.credentialsReadOnly === true || status?.from_config === true;

  const subscriptions = countsOf(useSubscriptionSummary(manager), (l) => l.connector === connectorId);
  const bindingSummary = useExternalBindingSummary(manager, "lark");
  const machines = useStore((s) => s.machines);
  const fullReplyDetail = useId();
  const larkcliActions = useActions(() => loadLarkcli({ fresh: true }), client);

  const [scanStarted, setScanStarted] = useState(false);
  const [hasLarkSync, setHasLarkSync] = useState(false);
  const [profileSaving, setProfileSaving] = useState(false);
  const [credError, setCredError] = useState("");
  const [confirmAction, setConfirmAction] = useState<"" | "unpair" | "deleteData" | "deleteArchive">("");
  const [deletedNotice, setDeletedNotice] = useState("");
  const [configuringMeetings, setConfiguringMeetings] = useState(false);
  const [meetingConfigResult, setMeetingConfigResult] = useState<MeetingConfigureResult | null>(null);
  // The auto-join rules are an optional placement, hidden until the owner turns them on in Settings › Labs.
  const rulesPlacements = usePublicUIPlacements();
  const rulesPhone = useMedia(PHONE);
  const rulesPlaced = useMemo(() => projectMeetingAutoJoin(rulesPlacements, rulesPhone ? "compact" : "regular"), [rulesPlacements, rulesPhone]);
  // Where the app's tokens come from (FeishuBotTokenSource.tsx): the choice follows the hub's until the user picks the other.
  const tokenView = useMemo(() => tokenSourceOf(status), [status]);
  const [sourceChoice, setSourceChoice] = useState<TokenSource>(tokenView.source);
  // While an extension supplies the tokens, the app and its platform stay as they are: another app is chosen by switching back
  // to its App Secret (a test then never moves the bot to another app or ends its pairing).
  const appLocked = tokenView.source === "extension" && sourceChoice === "extension";
  useEffect(() => setSourceChoice(tokenView.source), [tokenView.source]);

  const runMeetingConfigure = async () => {
    setConfiguringMeetings(true);
    try {
      const res = await configureBotMeeting(client);
      setMeetingConfigResult(res);
      if (res.ok) {
        toast(t("settings-feishubot.meetings_configure_ok"), "ok");
      } else {
        const msg = meetingConfigureReason(res);
        if (msg) toast(msg, "error");
      }
    } catch (e) {
      toast(t("settings-feishubot.meetings_configure_failed", { error: errorText(e) }), "error");
    } finally {
      setConfiguringMeetings(false);
    }
  };

  const handleLarkSyncPresence = useCallback((present: boolean) => setHasLarkSync(present), []);

  const refreshAll = () => {
    model.refresh();
    void loadLarkcli({ fresh: true });
    if (channelId) void channelCtl.load();
    if (botEditable || canDeliver) void feishuCtl.load();
  };

  const title = target.name ?? status?.bot_name ?? t("settings-feishubot.title");
  const description = target.description ?? t("settings-integrations.feishu_bot_description");
  const pairing = livePairing(status, now);
  const configured = botConfigured(status);
  const noApp = Boolean(botEditable && status && !configured && !credentialsReadOnly);
  const serviceReadOnly = showService && !botEditable;

  // Determine channel settings link (avoid self-link back to feishu-bot).
  const channelDetail: ChannelDetail | null = channelCtl.detail;
  const selfChannelLink = useMemo(() => {
    const link = channelDetail?.settings_url ? settingsTarget(channelDetail.settings_url) : null;
    return Boolean(link && !link.anchor && link.sub === target.id && link.tab === "connectors");
  }, [channelDetail?.settings_url, target.id]);
  const openChannelSettings = selfChannelLink ? undefined : onSettings ? (url: string) => onSettings(url, manager) : undefined;

  // L1 Hero status line: live state + paired account + last message time.
  const tone = botTone(status);
  const lastEventIso = status?.last_event_at
    ? new Date(status.last_event_at * 1000).toISOString()
    : channelDetail?.last_event_at;
  const heroStatusParts = status
    ? [
        botStateText(status, loading),
        status.owner ? t("settings-integrations.feishu_paired_inline", { name: status.owner.name || t("settings-feishubot.lark_user") }) : "",
        lastEventIso ? t("settings-integrations.lark_last_event_inline", { when: ago(lastEventIso) }) : "",
      ].filter(Boolean)
    : [];

  const heroStatus = status && (botEditable || canDeliver) ? (
    <>
      <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", tone ? BOT_DOT[tone] : "bg-line-strong")} />
      <span className="truncate">{heroStatusParts.join(" · ")}</span>
    </>
  ) : model.status ? (
    <IntegrationStatus status={model.status} channel={channelDetail} />
  ) : channelDetail ? (
    <>
      <span className="truncate">{channelDetail.account?.name}</span>
      <LastChannelEvent detail={channelDetail} />
    </>
  ) : undefined;

  // L1 Hero top-right master enable switch.
  const heroControl = botEditable ? (
    <div className="flex items-center gap-2">
      {saving && <Spinner />}
      <Switch
        on={status?.enabled ?? false}
        disabled={!status || saving}
        label={t("settings-feishubot.enable")}
        onChange={(on) =>
          void run(
            on ? t("settings-feishubot.enable_failed") : t("settings-feishubot.disable_failed"),
            () => updateBot({ enabled: on }, client),
          )}
      />
    </div>
  ) : undefined;

  // Conditional Hero alert strip & quick action row.
  const larkcliScopes = larkcli?.missing_scopes ?? [];
  const larkcliPermLink = larkcli ? permissionLink(larkcli) : "";
  const larkcliLacksPerm = Boolean(larkcli && (larkcli.status === "no_permission" || larkcliScopes.length > 0));
  const larkcliNeedsAuth = Boolean(larkcli && isEnabled(larkcli) && larkcli.status === "not_signed_in" && !noApp);
  const botErrorText = error || (status?.enabled && !status.connected && status.error ? status.error : "");
  const showQuickTest = Boolean(botEditable && configured && status?.owner);
  const showQuickPair = Boolean(botEditable && configured && !status?.owner && !pairing);
  const showQuickScan = Boolean(noApp && !scanStarted);

  const hasHeroStrip = Boolean(botErrorText || larkcliLacksPerm || larkcliNeedsAuth || showQuickTest || showQuickPair || showQuickScan);
  const heroActionTone: "neutral" | "caution" | "danger" =
    botErrorText ? "danger" : (larkcliLacksPerm || larkcliNeedsAuth) ? "caution" : "neutral";

  const scrollToReadCard = () => {
    const el = document.querySelector<HTMLElement>("[data-feishu-read-card]");
    el?.scrollIntoView({ behavior: scrollBehavior(), block: "center" });
    el?.querySelector<HTMLButtonElement>("button:not([role='switch'])")?.focus({ preventScroll: true });
  };

  const heroActionStrip = hasHeroStrip ? (
    <div data-feishu-hero-strip className="flex flex-col gap-2">
      {botErrorText && (
        <div role="alert" className="flex items-start gap-2 text-label leading-relaxed text-red">
          <Icon name="info" size={14} className="mt-0.5 shrink-0" />
          <span className="min-w-0 flex-1 break-words select-text">{botErrorText}</span>
        </div>
      )}
      {larkcliLacksPerm && (
        <div data-feishu-perm-alert className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 flex-1 text-label text-orange">
            {t("settings-feishubot.read_missing_title")}
            {larkcliScopes.length > 0 ? ` (${larkcliScopes.length})` : ""}
          </span>
          <div className="flex shrink-0 items-center gap-2">
            {larkcliPermLink && (
              <Button tone="secondary" size="sm" className="whitespace-nowrap" onClick={() => window.open(larkcliPermLink, "_blank", "noopener,noreferrer")}>
                {t("settings-feishubot.read_open_platform")}
              </Button>
            )}
            <Button tone="quiet" size="sm" icon="retry" className="whitespace-nowrap" busy={connectorLoading} onClick={refreshAll}>
              {t("settings-feishubot.recheck")}
            </Button>
          </div>
        </div>
      )}
      {!larkcliLacksPerm && larkcliNeedsAuth && (
        <div data-feishu-auth-alert className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 flex-1 text-label text-orange">{t("settings-integrations.feishu_read_needs_auth_alert")}</span>
          <Button tone="secondary" size="sm" icon="key" className="whitespace-nowrap" onClick={scrollToReadCard}>
            {t("settings-integrations.feishu_read_jump_authorize")}
          </Button>
        </div>
      )}
      {(showQuickTest || showQuickPair || showQuickScan) && (
        <div className="flex flex-wrap items-center justify-end gap-2">
          {showQuickTest && (
            <Button tone="secondary" size="sm" icon="send" className="whitespace-nowrap" disabled={saving || !status?.connected} onClick={() => void sendTest()}>
              {t("settings-feishubot.send_test")}
            </Button>
          )}
          {showQuickPair && (
            <Button
              tone="accent"
              size="sm"
              icon="link"
              className="whitespace-nowrap"
              disabled={saving || !status?.enabled}
              onClick={() => void run(t("settings-feishubot.pair_code_failed"), () => pairBot(client))}
            >
              {t("settings-feishubot.pair")}
            </Button>
          )}
          {showQuickScan && (
            <Button tone="accent" size="sm" icon="image" className="whitespace-nowrap" onClick={() => setScanStarted(true)}>
              {t("settings-feishubot.create_start")}
            </Button>
          )}
        </div>
      )}
    </div>
  ) : undefined;

  // L2 Setup / Pairing slot (shown ONLY when needed: scanning to create app, active pairing code, read error, or read-only larkcli fallback).
  const showSetupConnection = Boolean(
    connectorError ||
    (noApp && scanStarted) ||
    (botEditable && configured && !status?.owner && pairing) ||
    (!botEditable && larkcli),
  );

  const connectionSlot = showSetupConnection ? (
    <>
      {connectorError && (
        <ConnectorReadError error={connectorError} onRetry={() => void loadLarkcli({ fresh: true })} loading={connectorLoading} />
      )}
      {noApp && scanStarted && (
        <BindSteps
          c={{ name: t("settings-feishubot.lark_name"), bind: "fields" }}
          bind={channelCtl.bind}
          title={t("settings-feishubot.create_title")}
          footer={t(larkcli ? "settings-feishubot.create_footer_shared" : "settings-feishubot.create_footer")}
          startLabel={t("settings-feishubot.create_start")}
          autoStart
          onDone={async () => {
            setScanStarted(false);
            await reloadAll(true);
          }}
        />
      )}
      {botEditable && configured && !status?.owner && pairing && (
        <Group title={t("settings-feishubot.pairing")}>
          <div className="flex items-end gap-3 px-4 py-3">
            <div className="min-w-0 flex-1">
              <div className="text-label text-ink-3">{t("settings-feishubot.pair_code_prompt")}</div>
              <div className="mt-1 font-mono text-2xl font-semibold tracking-widest text-ink tabular-nums select-all">{pairing.code}</div>
              <div className="mt-0.5 text-submeta text-ink-3 tabular-nums">{pairingLeft(pairing.expires_at, now)}</div>
            </div>
            <Button icon="copy" onClick={() => void copyText(pairing.code, { done: t("settings-feishubot.code_copied") })}>
              {t("settings-feishubot.copy_code")}
            </Button>
          </div>
        </Group>
      )}
      {!botEditable && larkcli && (
        <ConnectorConnectionBlock
          manager={manager}
          connector={larkcli}
          reload={() => loadLarkcli({ fresh: true })}
          loading={connectorLoading}
          showStatusCard={false}
          hideDanger
          readOnly={!model.canEdit("connection", "connector", larkcli.id)}
        />
      )}
    </>
  ) : undefined;

  // L2-A: Chat & group conversations (Card 1 routing & topic groups, Card 2 group access, Card 3 core 6 switches + folded advanced tuning).
  const features = status?.features ?? DEFAULT_FEATURES;
  const visibleFeatures = FEATURES.filter((f) => isFeatureVisible(f.key, features));
  const coreFeatures = visibleFeatures.filter((f) => CORE_FEATURE_SET.has(f.key));
  const advancedFeatures = visibleFeatures.filter((f) => !CORE_FEATURE_SET.has(f.key));
  const nudgeAfter = status?.nudge_after ?? DEFAULT_NUDGE_AFTER;
  const reportDelay = status?.source_report_delay_minutes;
  const fullReply = status?.source_report_full_reply;
  const canConfigureMeetings = Boolean(botEditable && status?.owner && features.meetings !== undefined);
  const meetingFailureReason = meetingConfigureReason(meetingConfigResult);
  const meetingActionLink = meetingConfigResult
    ? safeWebURL(meetingConfigResult.apply_url || meetingConfigResult.console_url, true)
    : "";
  const meetingMaterialLink = meetingConfigResult
    ? safeWebURL(meetingConfigResult.material_apply_url, true)
    : "";
  const advancedTuningCount = advancedFeatures.length + 1 + (fullReply !== undefined ? 1 : 0) + (reportDelay !== undefined ? 1 : 0) + (canConfigureMeetings ? 1 : 0);

  const renderFeatureRow = (f: (typeof FEATURES)[number]) => {
    const off = isFeatureDisabled(f.key, features);
    // The auto-join rules depend on Join online meetings, so they sit right under it (inactive, saying why, while off),
    // once the owner turned their optional placement on in Settings › Labs; only then does its description name them.
    const rules = f.key === "meetings" && botEditable && Boolean(status?.owner) && rulesPlaced.shown;
    const row = renderFeatureSwitch(f, off, rules ? t("settings-feishubot.feature_meetings_detail_with_rules") : f.detail);
    if (f.key !== "meetings" || !botEditable || !status?.owner) return row;
    return (
      <Fragment key={f.key}>
        {row}
        {rulesPlaced.shown && <MeetingRules data-ui-placement={MEETING_AUTO_JOIN} client={client} joinOn={features.meetings ?? false} busy={saving} />}
      </Fragment>
    );
  };
  const renderFeatureSwitch = (f: (typeof FEATURES)[number], off: boolean, detail: string) => {
    return (
      <div key={f.key} className={cx("flex items-start gap-3 px-4 py-2.5", off && "opacity-50")}>
        <Icon name={f.icon} size={15} className="mt-0.5 shrink-0 text-accent" />
        <div className="min-w-0 flex-1">
          <div className="text-meta text-ink">{f.title}</div>
          <div className="mt-0.5 text-submeta leading-snug text-ink-3">{detail}</div>
        </div>
        <Switch
          on={features[f.key] ?? false}
          disabled={saving || off}
          label={f.title}
          onChange={(on) => void run(t("settings-feishubot.save_failed"), () => updateBot({ features: featureEdit(features, f.key, on) }, client))}
        />
      </div>
    );
  };

  const hasTargetControl = Boolean(channelDetail && !channelDetail.read_only && channelDetail.source !== "market" && channelDetail.target);
  const hasTopics = Boolean(canDeliver && configured && status?.owner);

  const channelSlot = (channelId && (hasTargetControl || hasTopics || (canDeliver && configured) || channelCtl.error)) ? (
    <>
      {channelCtl.error && (
        <Group>
          <SettingsHint alert>{t("settings-integrations.channel_unavailable", { error: channelCtl.error })}</SettingsHint>
        </Group>
      )}

      {/* Card 1: Conversation routing & topic groups */}
      {hasTopics && status ? (
        <TopicGroups
          status={status}
          saving={saving}
          title={t("settings-integrations.feishu_card_routing_topics")}
          prependRows={hasTargetControl ? <ChannelTargetControls ctl={channelCtl} onSettings={openChannelSettings} embedded /> : undefined}
          save={(topic_chats) => run(t("settings-feishubot.save_failed"), () => updateBot({ topic_chats }, client))}
        />
      ) : hasTargetControl ? (
        <Group title={t("settings-integrations.feishu_card_routing_topics")} footer={t("settings-channels.target_footer")}>
          <ChannelTargetControls ctl={channelCtl} onSettings={openChannelSettings} embedded />
        </Group>
      ) : null}

      {/* Card 2: Group access (directly adjacent to Topic groups) */}
      {hasTopics && status && <FeishuGroupAccess status={status} saving={saving} client={client} />}

      {/* Card 3: Core notifications & interaction (6 core toggles + folded advanced tuning DisclosureRow) */}
      {canDeliver && configured && (
        <Group
          anchor="feishu-core-features"
          title={t("settings-integrations.feishu_card_core_features")}
          footer={t("settings-feishubot.features_footer")}
        >
          {coreFeatures.map(renderFeatureRow)}
          <DisclosureRow
            icon="sliders"
            anchor="feishu-advanced-tuning"
            title={t("settings-integrations.feishu_advanced_tuning_title")}
            summary={t("settings-integrations.feishu_advanced_tuning_summary", { count: advancedTuningCount })}
            lazy
          >
            <div className="divide-y divide-line">
              {advancedFeatures.map(renderFeatureRow)}
              {canConfigureMeetings && (
                <div className="px-4 py-2.5">
                  <div className="flex items-start gap-3">
                    <Icon name="video" size={15} className="mt-0.5 shrink-0 text-accent" />
                    <div className="min-w-0 flex-1">
                      <div className="text-meta text-ink">{t("settings-feishubot.meetings_configure_title")}</div>
                      <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-feishubot.meetings_configure_detail")}</div>
                    </div>
                    <Button
                      busy={configuringMeetings}
                      disabled={saving || configuringMeetings}
                      onClick={() => void runMeetingConfigure()}
                    >
                      {t("settings-feishubot.meetings_configure_button")}
                    </Button>
                  </div>
                  {meetingConfigResult && !meetingConfigResult.ok && meetingFailureReason && (
                    <div className="mt-2 ml-7 space-y-1.5 text-submeta text-orange">
                      <div>{meetingFailureReason}</div>
                      {meetingActionLink && (
                        <a
                          href={meetingActionLink}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="inline-flex items-center gap-1 text-accent underline underline-offset-2"
                        >
                          {t(meetingConfigResult.apply_url ? "settings-feishubot.meetings_configure_apply" : "settings-feishubot.meetings_configure_console")}
                        </a>
                      )}
                    </div>
                  )}
                  {meetingMaterialLink && (
                    <div className="mt-2 ml-7 text-submeta text-ink-3">
                      <a
                        href={meetingMaterialLink}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex items-center gap-1 text-accent underline underline-offset-2"
                      >
                        {t("settings-feishubot.meetings_configure_material_apply")}
                      </a>
                    </div>
                  )}
                </div>
              )}
              <div className="flex flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-start sm:gap-3">
                <div className="flex min-w-0 flex-1 items-start gap-3">
                  <Icon name="clock" size={15} className="mt-0.5 shrink-0 text-accent" />
                  <div className="min-w-0 flex-1">
                    <div className="text-meta text-ink">{t("settings-feishubot.nudge_title")}</div>
                    <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-feishubot.nudge_detail")}</div>
                  </div>
                </div>
                <div className="pl-7 sm:shrink-0 sm:pl-0">
                  <select
                    value={nudgeAfter}
                    disabled={saving}
                    aria-label={t("settings-feishubot.nudge_title")}
                    onChange={(e) => void run(t("settings-feishubot.save_failed"), () => updateBot({ nudge_after: Number(e.target.value) }, client))}
                    className={cx(settingsFieldClass, "w-auto max-sm:w-full")}
                  >
                    {nudgeChoices(nudgeAfter).map((m) => (
                      <option key={m} value={m}>{nudgeLabel(m)}</option>
                    ))}
                  </select>
                </div>
              </div>
              {fullReply !== undefined && (
                <div className="flex items-start gap-3 px-4 py-2.5">
                  <Icon name="chat" size={15} className="mt-0.5 shrink-0 text-accent" />
                  <div className="min-w-0 flex-1">
                    <div className="text-meta text-ink">{t("settings-feishubot.source_report_full_title")}</div>
                    <div id={fullReplyDetail} className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-feishubot.source_report_full_detail")}</div>
                  </div>
                  <Switch
                    on={fullReply}
                    disabled={saving}
                    describedBy={fullReplyDetail}
                    label={t("settings-feishubot.source_report_full_title")}
                    onChange={(on) => void run(t("settings-feishubot.save_failed"), () => updateBot({ source_report_full_reply: on }, client))}
                  />
                </div>
              )}
              {reportDelay !== undefined && (
                <div className="flex flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-start sm:gap-3">
                  <div className="flex min-w-0 flex-1 items-start gap-3">
                    <Icon name="clock" size={15} className="mt-0.5 shrink-0 text-accent" />
                    <div className="min-w-0 flex-1">
                      <div className="text-meta text-ink">{t("settings-feishubot.source_report_delay_title")}</div>
                      <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-feishubot.source_report_delay_detail")}</div>
                    </div>
                  </div>
                  <div className="pl-7 sm:shrink-0 sm:pl-0">
                    <select
                      value={reportDelay}
                      disabled={saving}
                      aria-label={t("settings-feishubot.source_report_delay_title")}
                      onChange={(e) => void run(t("settings-feishubot.save_failed"), () => updateBot({ source_report_delay_minutes: Number(e.target.value) }, client))}
                      className={cx(settingsFieldClass, "w-auto max-sm:w-full")}
                    >
                      {[...new Set([...SOURCE_REPORT_DELAYS, reportDelay])].sort((a, b) => a - b).map((minutes) => (
                        <option key={minutes} value={minutes}>
                          {minutes === 0 ? t("settings-feishubot.source_report_delay_now") : t("settings-feishubot.source_report_delay_minutes", { minutes })}
                        </option>
                      ))}
                    </select>
                  </div>
                </div>
              )}
            </div>
          </DisclosureRow>
        </Group>
      )}

      {botEditable && hasTopics && status?.owner && <FeishuCompanions key={`${client.key}:${status.owner.paired_at}`} client={client} />}
    </>
  ) : undefined;

  // L2-B: Message reading & daily sync (Card 4 lark-cli + Card 5 LarkSync + Card 6 PolicySummaryGroup & Subscriptions).
  const showInboxSlot = model.canShow("inbox_and_sync") || showExternalSources;
  const hasPolicySubsOtherRows = Boolean((subscriptions && larkcli) || !hasLarkSync);
  const showPolicySubsCard = Boolean(showExternalSources || hasPolicySubsOtherRows);

  const inboxSlot = showInboxSlot ? (
    <>
      {larkcli && botEditable && (
        <FeishuReadCard
          connector={larkcli}
          client={client}
          waitsForApp={Boolean(noApp && status?.larkcli?.mode === "default" && !status.larkcli.app_id)}
          autoStart={created && larkcli.status !== "ok"}
          editInbox={editInbox}
          reload={reloadAll}
          onSaved={onSaved}
        />
      )}

      {botEditable && (
        <LarkSyncSection
          appID={status?.app_id}
          client={client}
          v2Layout
          extraRows={<KnowledgeScopeRow manager={manager} onSettings={onSettings} />}
          onPresence={handleLarkSyncPresence}
        />
      )}

      {showPolicySubsCard && (
        <PolicySummaryGroup
          manager={manager}
          anchor="feishu-policy-subs"
          title={t("settings-integrations.feishu_card_policy_subs")}
          hasOtherRows={hasPolicySubsOtherRows}
          items={showExternalSources ? [{
            externalRef: { provider: "lark" },
            fixedProvider: "lark",
            label: t("external-sources.channel_defaults"),
            icon: "sliders",
          }] : []}
          extraRows={(
            <>
              {subscriptions && larkcli && (
                <IntegrationSubscriptionsRow
                  counts={subscriptions}
                  scope={{ c: larkcli.id }}
                  onOpen={onOpenSources ? (st) => onOpenSources(st, manager) : undefined}
                />
              )}
              {!hasLarkSync && <KnowledgeScopeRow manager={manager} onSettings={onSettings} />}
            </>
          )}
        />
      )}
    </>
  ) : undefined;

  // L3: Related context (non-empty ConnectedWorkGroup + folded Agents driven in Feishu).
  const agents = status?.agents ?? [];
  const hasConnectedWork = Boolean(
    showExternalSources &&
    !isExternalSourcesUnsupported(bindingSummary.error) &&
    (bindingSummary.loading ||
      bindingSummary.error !== undefined ||
      (bindingSummary.data?.bindings?.length ?? 0) > 0 ||
      (bindingSummary.data?.omitted_done_count ?? 0) > 0),
  );
  const showRelated = hasConnectedWork || (canDeliver && agents.length > 0);

  const externalSourcesSlot = showRelated ? (
    <section data-feishu-related aria-label={t("settings-integrations.feishu_section_related")} className="mb-6">
      <SectionHeading title={t("settings-integrations.feishu_section_related")} />
      {showExternalSources && !isExternalSourcesUnsupported(bindingSummary.error) && (
        <ConnectedWorkGroup
          manager={manager}
          provider="lark"
          summary={bindingSummary}
          hideEmpty
          separateFinishedSection
        />
      )}
      {canDeliver && agents.length > 0 && (
        <Group anchor="feishu-agents">
          <DisclosureRow
            icon="agent"
            anchor="feishu-agents"
            title={t("settings-integrations.feishu_agents_disclosure")}
            summary={t("settings-integrations.feishu_agents_count", { count: agents.length })}
            lazy
          >
            <div className="divide-y divide-line">
              {agents.map((a) => (
                <Row key={a.session_id} label={a.title}>
                  <span className="max-w-[160px] truncate">{machines.find((m) => m.id === a.machine_id)?.name || a.machine_id}</span>
                </Row>
              ))}
            </div>
          </DisclosureRow>
        </Group>
      )}
    </section>
  ) : undefined;

  // L4: Custom credentials + lark-cli profile DisclosureRow, plus bottom DangerZone with Dialog confirmations.
  const profile = status?.larkcli;
  const profileInUse = !profile
    ? ""
    : profile.mode === "bot" || (profile.mode === "default" && !profile.choice)
      ? t(profile.mode === "bot" ? "settings-feishubot.larkcli_profile_auto_short" : "settings-feishubot.larkcli_profile_default")
      : profile.mode === "config"
        ? t("settings-feishubot.larkcli_profile_fixed", { name: profile.profile })
        : profile.profile || profile.choice;

  const saveProfile = async (choice: string) => {
    setProfileSaving(true);
    try {
      await updateBot({ larkcli_profile: choice }, client);
      await reloadAll();
    } catch (e) {
      toast(t("settings-feishubot.error_with", { what: t("settings-feishubot.larkcli_profile_title"), error: errorText(e) }), "error");
    } finally {
      setProfileSaving(false);
    }
  };

  const credSummary = [
    status?.app_id ? shortAppID(status.app_id) : "",
    tokenView.source === "extension"
      ? tokenView.providerName ? t("settings-feishubot.token_summary", { provider: tokenView.providerName }) : t("settings-feishubot.token_summary_none")
      : "",
    profileInUse ? t("settings-feishubot.larkcli_profile_using", { name: profileInUse }) : "",
  ].filter(Boolean).join(" · ");

  const lifecycleSlot = botEditable ? (
    <DisclosureRow
      icon="key"
      anchor="feishu-credentials"
      title={t("settings-integrations.feishu_credentials_profile_title")}
      summary={credSummary || t(noApp ? "settings-feishubot.advanced_have_app" : "settings-feishubot.advanced_other_app")}
      lazy
    >
      <div className="divide-y divide-line">
        <Row label="App ID">
          <input
            value={form.appID}
            disabled={credentialsReadOnly || appLocked}
            onChange={(e) => edit({ ...form, appID: e.target.value })}
            placeholder={t("settings-feishubot.required")}
            aria-label="App ID"
            autoComplete="off"
            spellCheck={false}
            className={cx(settingsInputClass, "max-w-[240px] font-mono")}
          />
        </Row>
        <TokenSourceChoiceRow
          choice={sourceChoice}
          onChoice={(next) => { setCredError(""); setSourceChoice(next); }}
          view={tokenView}
          disabled={credentialsReadOnly || saving}
        />
        {sourceChoice === "secret" && <Row label="App Secret">
          <input
            type="password"
            value={form.appSecret}
            disabled={credentialsReadOnly}
            onChange={(e) => edit({ ...form, appSecret: e.target.value })}
            placeholder={secretStored(status) ? t("settings-feishubot.secret_saved") : t("settings-feishubot.required")}
            aria-label="App Secret"
            autoComplete="new-password"
            className={cx(settingsInputClass, "max-w-[240px]")}
          />
        </Row>}
        {sourceChoice === "secret" && tokenView.source === "extension" && (
          <SettingsHint>{t("settings-feishubot.token_back_to_secret")}</SettingsHint>
        )}
        <Row label={t("settings-feishubot.platform")}>
          <select
            value={form.domain}
            disabled={credentialsReadOnly || appLocked}
            onChange={(e) => edit({ ...form, domain: e.target.value })}
            aria-label={t("settings-feishubot.platform")}
            className={cx(settingsInputClass, "max-w-[240px]")}
          >
            <option value="feishu">{t("settings-feishubot.platform_feishu")}</option>
            <option value="lark">Lark</option>
            {form.domain !== "feishu" && form.domain !== "lark" && <option value={form.domain}>{form.domain}</option>}
          </select>
        </Row>
        {appLocked && <SettingsHint>{t("settings-feishubot.token_app_locked")}</SettingsHint>}
        {appLocked && !credentialsReadOnly && status?.app_id && (
          <UseAnotherApp
            appID={status.app_id}
            owner={status.owner ? status.owner.name || t("settings-feishubot.lark_user") : undefined}
            client={client}
            disabled={saving}
            run={feishuCtl.run}
          />
        )}
        {sourceChoice === "extension" && (
          <TokenProviderRows
            view={tokenView}
            form={form}
            client={client}
            savedAppID={status?.app_id ?? ""}
            paired={Boolean(status?.owner)}
            larkcli={Boolean(larkcli)}
            disabled={credentialsReadOnly || saving}
            run={feishuCtl.run}
            reloadAll={() => feishuCtl.reloadAll()}
          />
        )}
        {credError && <SettingsHint alert>{credError}</SettingsHint>}
        {sourceChoice === "secret" && <div className="flex justify-end px-4 py-2.5">
          <Button
            tone="accent"
            busy={saving && changed}
            disabled={credentialsReadOnly || !changed || !form.appID.trim() || saving || (tokenView.source === "extension" && !form.appSecret.trim())}
            onClick={() => {
              setCredError("");
              void run(
                t("settings-feishubot.save_failed"),
                async () => {
                  try {
                    return await updateBot(credentialsUpdate(form), client);
                  } catch (e) {
                    setCredError(t("settings-feishubot.error_with", { what: t("settings-feishubot.save_failed"), error: errorText(e) }));
                    throw e;
                  }
                },
                t("settings-feishubot.credentials_saved"),
                true,
              );
            }}
          >
            {t("settings-feishubot.verify_save")}
          </Button>
        </div>}
        <p className="px-4 py-2 text-submeta leading-relaxed text-ink-3">
          {/* With manager.json still holding a secret, "no App Secret is stored" would be wrong: the caution above says so instead. */}
          {credentialsReadOnly
            ? t("settings-feishubot.credentials_managed")
            : sourceChoice === "extension"
              ? (tokenView.configSecretIgnored ? "" : t("settings-feishubot.token_extension_secret_note"))
              : t("settings-feishubot.credentials_secret_note")}
          {larkcli && (
            <>
              <br />
              {t("settings-feishubot.credentials_shared_note")}
            </>
          )}
        </p>

        {profile && (
          <Row label={t("settings-feishubot.larkcli_profile_title")} hint={t("settings-feishubot.larkcli_profile_using", { name: profileInUse })} wrapHint stackOnNarrow>
            {profile.mode !== "config" ? (
              <select
                aria-label={t("settings-feishubot.larkcli_profile_title")}
                value={profile.choice}
                disabled={profileSaving || saving}
                onChange={(e) => void saveProfile(e.target.value)}
                className={cx(settingsInputClass, "max-w-[260px]")}
              >
                <option value="">{t("settings-feishubot.larkcli_profile_auto")}</option>
                {profile.profiles.map((p) => (
                  <option key={p.name} value={p.name}>
                    {p.name} · {p.user || t("settings-feishubot.larkcli_profile_not_logged_in")} · {p.app_id ? shortAppID(p.app_id) : t("settings-feishubot.larkcli_profile_no_app")}
                  </option>
                ))}
              </select>
            ) : (
              <span className="text-label text-ink-3">{profileInUse}</span>
            )}
          </Row>
        )}
        <LarkCLIKeptHint larkcli={profile} />

        <div className="px-4 py-2.5">
          <div className="mb-1.5 text-label font-medium text-ink-3">{t("settings-feishubot.howto")}</div>
          {STEPS.map((s, i) => (
            <div key={i} className="flex items-baseline gap-3 py-1">
              <span className="w-3 shrink-0 text-submeta font-semibold text-accent tabular-nums">{i + 1}</span>
              <span className="text-submeta leading-relaxed text-ink-3">{s}</span>
            </div>
          ))}
          <p className="mt-1 text-submeta leading-relaxed text-ink-3">{t("settings-feishubot.howto_footer")}</p>
        </div>
      </div>
    </DisclosureRow>
  ) : undefined;

  const canUnpair = Boolean(botEditable && configured && status?.owner);
  const canDeleteData = Boolean(botEditable && larkcli && storesData(larkcli));
  const canDeleteArchive = Boolean(botEditable && larkcli && larkcli.archive !== undefined);
  const showDanger = canUnpair || canDeleteData || canDeleteArchive;

  const dangerSlot = showDanger ? (
    <DangerZone
      title={t("settings-integrations.danger_data_title")}
      footer={deletedNotice || (canDeleteData ? t("settings-hubconnector.data_footer") : undefined)}
    >
      {canUnpair && (
        <Row label={t("settings-integrations.feishu_unpair_title")} hint={status?.owner?.name || t("settings-feishubot.lark_user")}>
          <Button
            tone="quiet"
            size="sm"
            disabled={saving}
            className="whitespace-nowrap text-red"
            onClick={() => setConfirmAction("unpair")}
          >
            {t("settings-feishubot.unpair")}
          </Button>
        </Row>
      )}
      {canDeleteData && (
        <Row label={t("settings-hubconnector.delete_data")}>
          <Button
            tone="quiet"
            size="sm"
            disabled={!!larkcliActions.busy}
            className="whitespace-nowrap text-red"
            onClick={() => setConfirmAction("deleteData")}
          >
            {t("settings-hubconnector.delete")}
          </Button>
        </Row>
      )}
      {canDeleteArchive && (
        <Row label={t("settings-hubconnector.delete_archive")}>
          <Button
            tone="quiet"
            size="sm"
            disabled={!!larkcliActions.busy}
            className="whitespace-nowrap text-red"
            onClick={() => setConfirmAction("deleteArchive")}
          >
            {t("settings-hubconnector.delete")}
          </Button>
        </Row>
      )}
    </DangerZone>
  ) : undefined;

  const dialogs = (
    <>
      <Dialog
        open={confirmAction === "unpair"}
        onClose={() => !saving && setConfirmAction("")}
        title={t("settings-integrations.feishu_unpair_title")}
        width={420}
        footer={
          <>
            <Button tone="quiet" onClick={() => setConfirmAction("")} disabled={saving}>{t("common.cancel")}</Button>
            <Button
              tone="danger"
              busy={saving}
              onClick={() =>
                void run(t("settings-feishubot.unpair_failed"), () => unpairBot(client), t("settings-feishubot.unpaired")).then((ok) => {
                  if (ok) setConfirmAction("");
                })}
            >
              {t("settings-feishubot.unpair")}
            </Button>
          </>
        }
      >
        <p className="text-meta leading-relaxed text-ink-2">{t("settings-feishubot.unpair_confirm")}</p>
      </Dialog>

      {larkcli && (
        <>
          <Dialog
            open={confirmAction === "deleteData"}
            onClose={() => larkcliActions.busy !== "delete" && setConfirmAction("")}
            title={t("settings-hubconnector.delete_data_title", { name: larkcli.name })}
            width={420}
            footer={
              <>
                <Button tone="quiet" onClick={() => setConfirmAction("")} disabled={larkcliActions.busy === "delete"}>
                  {t("common.cancel")}
                </Button>
                <Button
                  tone="danger"
                  busy={larkcliActions.busy === "delete"}
                  onClick={() =>
                    void larkcliActions.run("delete", () => deleteConnectorData(larkcli.id, client), (r) => {
                      setDeletedNotice(deletedLine(r as object));
                      setConfirmAction("");
                    })}
                >
                  {t("settings-hubconnector.delete")}
                </Button>
              </>
            }
          >
            <p className="text-meta leading-relaxed text-ink-2">
              {t("settings-hubconnector.delete_data_message", { name: larkcli.name })}
            </p>
          </Dialog>

          <Dialog
            open={confirmAction === "deleteArchive"}
            onClose={() => larkcliActions.busy !== "deleteArchive" && setConfirmAction("")}
            title={t("settings-hubconnector.delete_archive_title", { name: larkcli.name })}
            width={420}
            footer={
              <>
                <Button tone="quiet" onClick={() => setConfirmAction("")} disabled={larkcliActions.busy === "deleteArchive"}>
                  {t("common.cancel")}
                </Button>
                <Button
                  tone="danger"
                  busy={larkcliActions.busy === "deleteArchive"}
                  onClick={() =>
                    void larkcliActions.run("deleteArchive", () => deleteConnectorArchive(larkcli.id, client), (r) => {
                      setDeletedNotice(deletedLine(r as object, false));
                      setConfirmAction("");
                    })}
                >
                  {t("settings-hubconnector.delete")}
                </Button>
              </>
            }
          >
            <p className="text-meta leading-relaxed text-ink-2">
              {t("settings-hubconnector.delete_archive_message", { name: larkcli.name })}
            </p>
          </Dialog>
        </>
      )}
    </>
  );

  const slots: IntegrationDetailSlots = {
    connection: connectionSlot,
    channel: channelSlot,
    inbox: inboxSlot,
    externalSources: externalSourcesSlot,
    lifecycle: lifecycleSlot,
    danger: dangerSlot,
  };

  return (
    <IntegrationDetailShell
      id={target.id}
      kind="builtin"
      resourceKey={resourceKey}
      manager={manager}
      onBack={onBack}
      onSwitchAssistant={onSwitchAssistant}
      onRefresh={refreshAll}
      refreshDisabled={connectorLoading || channelCtl.loading || loading || model.loading}
      mark={<BuiltinMark id={target.id} channel={channelDetail} />}
      title={title}
      badge={originBadgeLabel(model.item?.origin, "builtin")}
      status={heroStatus}
      headerLoading={(channelCtl.loading || loading) && !channelDetail && !status}
      headerBody={description ? <p className="text-meta leading-relaxed text-ink-2">{description}</p> : undefined}
      heroControl={heroControl}
      heroActionStrip={heroActionStrip}
      heroActionTone={heroActionTone}
      readOnlyNotice={serviceReadOnly ? `${t("settings-integrations.projection_read_only")} · ${t("settings-integrations.read_only_admin_hint")}` : undefined}
      model={model}
      slots={slots}
      sectionTitles={{
        channel: t("settings-integrations.feishu_section_chat"),
        inbox: t("settings-integrations.feishu_section_ingest_sync"),
        management: t("settings-integrations.feishu_section_credentials_danger"),
      }}
      dialogs={dialogs}
    />
  );
}
