// Settings › Connectors › Lark bot (docs/extensions/bots.md, the app's FeishuBotModel): GET / PUT /api/v1/bots/feishu, pairing with a
// code sent to the bot from Feishu, and what the bot may do. Pure helpers here; Settings uses views/settings/integrations/FeishuBotSection.tsx.
import { t } from "../i18n";
import { api } from "./api";
import type { ScopedAssistantClient } from "./scoped-assistant-api";

export interface BotFeatures {
  main: boolean;
  cards: boolean;
  /** Opt-in: questions and approvals from agents and tasks started by Persona go to Lark, leaving manually opened desktop sessions off Lark; off by default, and a hub from before leaves it out. */
  persona_cards?: boolean;
  all_cards: boolean;
  pushes: boolean;
  /** Routine normal background-agent completions also post a digest card to the Lark DM; off by default so only failed, blocked, or needs-reply turns interrupt. A hub from before leaves it out. */
  agent_done?: boolean;
  sync: boolean;
  agents: boolean;
  /** The main conversation's tasks are told in the chat (#2768); a hub from before leaves it out. */
  reports?: boolean;
  /** /tasks keeps one standing "waiting for you" card, edited in place (#6052); a hub from before leaves it out. */
  board?: boolean;
  workbench?: boolean;
  /** Only tasks' conclusions are pushed; a finished turn, waiting and interrupted stay in the to-do list and the briefing (#1226); a hub from before leaves it out. */
  only_conclusions?: boolean;
  /** The task report also pushes execution steps (each finished turn, interruptions, closings), the card as before #3218; off: only goal-level changes. A hub from before leaves it out (and pushes them). */
  report_steps?: boolean;
  /** A finished run's answer is posted as a new card and the progress card folds (#5396); a hub from before leaves it out. */
  answer_new_card?: boolean;
  /** A topic run also shows thinking and tools in a native agent message beside the progress card. */
  topic_cot?: boolean;
  /** A private-chat turn also shows thinking and tools in a native agent message beside the progress card; off by default, and a hub from before leaves it out. */
  dm_cot?: boolean;
  /** When a turn's native agent message is allowed (dm_cot in a DM, topic_cot in a topic), the answer is written into it and no progress or answer card is sent; off by default, and a hub from before leaves it out. */
  cot_answer?: boolean;
  /** The owner's "@bot /read <task>" in a group reads the group's recent messages, images and files first (#11803); off by default, and a hub from before leaves it out. */
  read_group?: boolean;
  /** A /read's answer goes straight under the owner's message in the group, as before #14437; off (the default), it goes to the owner's private chat first and into the group only when they post it. A hub from before leaves it out. */
  read_group_direct?: boolean;
  /** Allow the bot to accept online meeting invitations from the paired owner; off by default, and a hub from before leaves it out. */
  meetings?: boolean;
}

export type TopicTodoMode = "answer_only" | "main_decides" | "always_todo";

export interface BotTopicChat {
  chat_id: string;
  name?: string;
  home?: boolean;
  require_owner_mention?: boolean;
  todo_mode?: TopicTodoMode;
  added_at?: number;
}

export interface FeishuBotStatus {
  topic_chats?: BotTopicChat[];
  enabled: boolean;
  app_id: string;
  /** The open platform's URL the hub resolved (feishu / lark / a custom one). */
  domain: string;
  has_secret: boolean;
  /** The credentials are hub.json's. */
  from_config: boolean;
  features: BotFeatures;
  connected: boolean;
  error?: string;
  last_event_at?: number;
  bot_name?: string;
  owner?: { name: string; paired_at: number } | null;
  pairing?: { code: string; expires_at: number } | null;
  /** Where the chat's messages go now. */
  target?: string;
  agents?: { title: string; machine_id: string; session_id: string }[] | null;
  /** Minutes an unanswered card waits before the one nudge under it, 0 off (#6084); a hub from before leaves it out (60). */
  nudge_after?: number;
  source_report_delay_minutes?: number;
  source_report_full_reply?: boolean;
  larkcli?: LarkCLIStatus;
  /** The app can get its tokens (a stored App Secret, or an extension that supplies them): the hub's own "set up" judgement. A hub
   * from before leaves it out; has_secret then says the same. */
  configured?: boolean;
  /** An App Secret is actually kept for the app; false while an extension supplies the tokens. A hub from before leaves it out. */
  secret_stored?: boolean;
  /** Where the app's access tokens come from: its App Secret, or an installed extension (docs/extensions/bots.md). A hub from before leaves it out: the secret. */
  token_source?: TokenSource;
  /** Extension mode: the provider in use, "<extension>/<contribution>". */
  token_provider?: string;
  token_provider_name?: string;
  /** The installed, enabled providers that supply tokens for this app's platform ([] when none). */
  token_providers?: TokenProviderOption[];
  /** The last time the hub asked the provider, and how it went; never a token. */
  token_status?: TokenStatus;
  /** The Persona server's configuration still holds an App Secret that extension mode ignores. */
  config_secret_ignored?: boolean;
  /** The app is the Persona server configuration's, and its token_source there is neither "secret" nor "extension": no extension is
   * chosen and every token call fails until the file is fixed. */
  config_token_source_invalid?: boolean;
}

export type TokenSource = "secret" | "extension";

export interface TokenProviderOption {
  /** "<extension>/<contribution>". */
  id: string;
  name: string;
  extension: string;
}

export interface TokenStatus {
  /** Unix seconds. */
  at: number;
  ok: boolean;
  call: "tenant" | "user" | "endpoint" | "test" | string;
  error?: string;
}

/** The token-source fields of a status, read defensively: a hub from before (or a malformed answer) means the App Secret and no providers. */
export interface TokenSourceView {
  source: TokenSource;
  provider: string;
  providerName: string;
  providers: TokenProviderOption[];
  status: TokenStatus | null;
  configSecretIgnored: boolean;
  configTokenSourceInvalid: boolean;
}

export function tokenSourceOf(st: FeishuBotStatus | null | undefined): TokenSourceView {
  const raw = (st ?? {}) as Partial<Record<keyof FeishuBotStatus, unknown>>;
  const source: TokenSource = raw.token_source === "extension" ? "extension" : "secret";
  const providers = Array.isArray(raw.token_providers)
    ? (raw.token_providers as unknown[]).flatMap((p): TokenProviderOption[] => {
      if (!p || typeof p !== "object") return [];
      const o = p as Record<string, unknown>;
      if (typeof o.id !== "string" || !o.id) return [];
      const extension = typeof o.extension === "string" ? o.extension : "";
      return [{ id: o.id, name: typeof o.name === "string" && o.name ? o.name : o.id, extension }];
    })
    : [];
  const provider = source === "extension" && typeof raw.token_provider === "string" ? raw.token_provider : "";
  const named = providers.find((p) => p.id === provider)?.name ?? "";
  const providerName = source === "extension"
    ? (typeof raw.token_provider_name === "string" && raw.token_provider_name) || named || provider
    : "";
  let status: TokenStatus | null = null;
  const ts = raw.token_status;
  if (ts && typeof ts === "object") {
    const o = ts as Record<string, unknown>;
    if (typeof o.at === "number" && o.at > 0 && typeof o.ok === "boolean") {
      status = { at: o.at, ok: o.ok, call: typeof o.call === "string" ? o.call : "", ...(typeof o.error === "string" && o.error ? { error: o.error } : {}) };
    }
  }
  return {
    source, provider, providerName, providers, status,
    configSecretIgnored: raw.config_secret_ignored === true,
    configTokenSourceInvalid: source === "extension" && raw.config_token_source_invalid === true,
  };
}

/** The app can get tokens, as the hub judges it (configured; has_secret from a hub before). What gates pairing, tests and the chat
 * features. */
export function botConfigured(st: FeishuBotStatus | null | undefined): boolean {
  if (!st) return false;
  return typeof st.configured === "boolean" ? st.configured : st.has_secret;
}

/** An App Secret is actually kept for the app (secret_stored; has_secret from a hub before, which only had secrets). */
export function secretStored(st: FeishuBotStatus | null | undefined): boolean {
  if (!st) return false;
  return typeof st.secret_stored === "boolean" ? st.secret_stored : st.has_secret;
}

export interface LarkCLIProfile {
  name: string;
  app_id?: string;
  user?: string;
  token_status?: string;
}

export interface LarkCLIStatus {
  profile: string;
  app_id?: string;
  same_app: boolean;
  mode: "config" | "chosen" | "bot" | "default";
  choice: string;
  profiles: LarkCLIProfile[];
  /** An extension supplies the bot app's tokens, yet lark-cli still has the profile Persona made for the app, holding its App Secret
   * (lark-cli refuses to remove its only profile). A hub from before leaves it out. */
  managed_profile_kept?: boolean;
  /** That kept profile is lark-cli's default, so lark-cli still uses it and its App Secret. */
  managed_profile_active?: boolean;
}

/** The edit sent to PUT: only what is set changes. */
export interface FeishuBotUpdate {
  topic_chats?: BotTopicChat[];
  enabled?: boolean;
  app_id?: string;
  app_secret?: string;
  domain?: string;
  /** The switches to change: the hub merges them over its own (a hub before 0.1.12 replaces them all, see `featureEdit`). */
  features?: Partial<BotFeatures>;
  nudge_after?: number;
  source_report_delay_minutes?: number;
  source_report_full_reply?: boolean;
  larkcli_profile?: string;
}

export const DEFAULT_FEATURES: BotFeatures = { main: true, cards: true, persona_cards: false, all_cards: false, pushes: false, agent_done: false, sync: false, agents: false, reports: true, board: false, only_conclusions: false, workbench: false, report_steps: false, answer_new_card: false, topic_cot: true, dm_cot: false, cot_answer: false, read_group: false, read_group_direct: false, meetings: false };

/** What a hub from before the setting does: nudge after an hour. */
export const DEFAULT_NUDGE_AFTER = 60;
const NUDGE_CHOICES = [0, 15, 30, 60, 120, 240, 480];

/** The nudge delays to pick from; the one in force is there even when it is not one of the usual (set by the API). */
export function nudgeChoices(current: number): number[] {
  return NUDGE_CHOICES.includes(current) ? NUDGE_CHOICES : [...NUDGE_CHOICES, current].sort((a, b) => a - b);
}

/** "Off", "30 min", "2 h". */
export function nudgeLabel(minutes: number): string {
  if (minutes <= 0) return t("lib-feishu-bot.nudge_off");
  return minutes % 60 === 0 ? t("lib-feishu-bot.nudge_hours", { hours: minutes / 60 }) : t("lib-feishu-bot.nudge_minutes", { minutes });
}

export interface MeetingConfigureResult {
  ok: boolean;
  configured: boolean;
  published: boolean;
  skipped?: boolean;
  version_id?: string;
  issue?: string;
  reason?: string;
  apply_url?: string;
  material_apply_url?: string;
  console_url?: string;
}

export const botStatus = (client?: ScopedAssistantClient) => (client?.request ?? api)<FeishuBotStatus>("/bots/feishu");
export const updateBot = (u: FeishuBotUpdate, client?: ScopedAssistantClient) =>
  (client?.request ?? api)<FeishuBotStatus>("/bots/feishu", { method: "PUT", json: u });
export const pairBot = (client?: ScopedAssistantClient) => (client?.request ?? api)<FeishuBotStatus>("/bots/feishu/pair", { method: "POST" });
export const unpairBot = (client?: ScopedAssistantClient) => (client?.request ?? api)<FeishuBotStatus>("/bots/feishu/owner", { method: "DELETE" });
export const testBot = (client?: ScopedAssistantClient) => (client?.request ?? api)<{ ok: boolean }>("/bots/feishu/test", { method: "POST" });
export const configureBotMeeting = (client?: ScopedAssistantClient) =>
  (client?.request ?? api)<MeetingConfigureResult>("/bots/feishu/meetings/configure", { method: "POST" });

/** "Test and switch": the hub gets one token through the provider and asks for the bot's info; only when both work does it switch to the
 * provider and delete the stored App Secret. It answers the updated status; a failure throws with the hub's words (errorText) and saves nothing. */
export interface TokenSourceSwitch {
  provider: string;
  app_id?: string;
  domain?: string;
}

export const switchTokenSource = (body: TokenSourceSwitch, client?: ScopedAssistantClient) =>
  (client?.request ?? api)<FeishuBotStatus>("/bots/feishu/token-source", { method: "POST", json: body });

/** "Test again" in extension mode: the hub tries the saved provider (a fresh token and the bot's info) and changes nothing else, not
 * the app, the pairing or the connection. It answers the status with the result; a failure throws with the hub's words. */
export const testTokenSource = (client?: ScopedAssistantClient) =>
  (client?.request ?? api)<FeishuBotStatus>("/bots/feishu/token-source/test", { method: "POST", json: {} });

/** The body for "Test and switch" from the form: the provider, plus the App ID and platform being edited. */
export function tokenSourceSwitch(provider: string, c: BotCredentials): TokenSourceSwitch {
  const appID = c.appID.trim();
  return { provider, ...(appID ? { app_id: appID } : {}), ...(c.domain ? { domain: c.domain } : {}) };
}

/** The platform picker's choice for what the hub resolved: feishu, lark, or the custom URL itself. */
export function domainChoice(resolved: string): string {
  if (resolved.includes("larksuite")) return "lark";
  if (!resolved || resolved.includes("open.feishu.cn")) return "feishu";
  return resolved;
}

export interface BotCredentials {
  appID: string;
  appSecret: string;
  domain: string;
}

/** The form filled from what the hub has (the secret is never read back). */
export function credentialsOf(st: FeishuBotStatus): BotCredentials {
  return { appID: st.app_id, appSecret: "", domain: domainChoice(st.domain) };
}

export function credentialsChanged(st: FeishuBotStatus | null, c: BotCredentials): boolean {
  if (!st) return c.appID.trim() !== "";
  return c.appID.trim() !== st.app_id || c.appSecret.trim() !== "" || c.domain !== domainChoice(st.domain);
}

/** The PUT for "Use another app" while an extension supplies the tokens (the App ID is locked then): it clears the app, its token
 * source and the pairing, as any change of app does; the owner then enters the other app and chooses its token source. */
export function clearAppUpdate(): FeishuBotUpdate {
  return { app_id: "" };
}

/** The PUT for "Verify and save": an empty secret keeps the saved one. */
export function credentialsUpdate(c: BotCredentials): FeishuBotUpdate {
  const secret = c.appSecret.trim();
  return { app_id: c.appID.trim(), domain: c.domain, ...(secret ? { app_secret: secret } : {}) };
}

/** The switches after turning one: card scopes ("Questions from Persona-started agents" and "Questions from all agents") need "Questions and approvals". */
export function withFeature(f: BotFeatures, key: keyof BotFeatures, on: boolean): BotFeatures {
  const next = { ...f, [key]: on };
  if (key === "cards" && !on) {
    next.all_cards = false;
    if (f.persona_cards !== undefined) next.persona_cards = false;
  }
  if ((key === "all_cards" || key === "persona_cards") && on) next.cards = true;
  return next;
}

/**
 * What turning one switch sends: that switch alone, so one changed elsewhere since this page loaded keeps its value (the
 * hub merges the switches it is sent over its own). The card-scope switches that go with "cards" name both ("all_cards" or
 * "persona_cards" on brings "cards" along; "cards" off clears "all_cards" and, when the hub supports it, "persona_cards"):
 * PUT /bots/feishu does not tie them. A hub from before 0.1.12 replaces the whole object it is sent, and says so by
 * leaving `reports` out of its status: it gets every switch, as it always did.
 */
export function featureEdit(f: BotFeatures, key: keyof BotFeatures, on: boolean): Partial<BotFeatures> {
  if (f.reports === undefined) return withFeature(f, key, on);
  const edit: Partial<BotFeatures> = { [key]: on };
  if (key === "cards" && !on) {
    edit.all_cards = false;
    if (f.persona_cards !== undefined) edit.persona_cards = false;
  }
  if ((key === "all_cards" || key === "persona_cards") && on) edit.cards = true;
  return edit;
}

/** Another Lark bot the workbench links to (docs/extensions/bots.md, "Companion bots"). */
export interface CompanionBot {
  kind: "inbox" | "notify" | "other";
  name: string;
  icon: string;
  app_id: string;
}

/** How many companions the hub keeps. */
export const COMPANIONS_MOST = 6;

/** The hub's own rules for one companion, so Save waits for an entry it will take. Lengths count characters, not UTF-16 units. */
export function companionValid(b: CompanionBot): boolean {
  const name = [...b.name].length;
  return /^cli_[A-Za-z0-9]{6,40}$/.test(b.app_id) && name > 0 && name <= 20 && [...b.icon].length <= 4;
}

/** Rows are identified by position in a checked snapshot. Old registrations can repeat an app ID. */
export function upsertCompanion(list: CompanionBot[], bot: CompanionBot, index?: number): CompanionBot[] | null {
  if (list.some((other) => other.app_id === bot.app_id) && (index === undefined || list[index].app_id !== bot.app_id)) {
    return null;
  }
  const next = list.slice();
  next[index ?? list.length] = bot;
  return next;
}

const COMPANIONS_PATH = "/assistant/feishu/companions";

export const companionBots = async (client: ScopedAssistantClient) =>
  (await client.read<{ bots: CompanionBot[] }>(COMPANIONS_PATH, { fresh: true })).bots;

/** Compare the displayed snapshot under the same lock that replaces the list, including when it was empty. */
export async function changeCompanions(client: ScopedAssistantClient, expected: CompanionBot[], bots: CompanionBot[]) {
  const result = await client.request<{ bots: CompanionBot[] }>(COMPANIONS_PATH, {
    method: "PUT", json: { bots, expected_bots: expected },
  });
  return result.bots;
}

/** What the status line says. */
export function botStateText(st: FeishuBotStatus | null, loading = false): string {
  if (!st) return loading ? t("lib-feishu-bot.state_checking") : t("lib-feishu-bot.state_unreadable");
  if (!st.enabled) return t("lib-feishu-bot.state_off");
  if (!botConfigured(st)) return t("lib-feishu-bot.state_no_credentials");
  if (!st.connected) return st.error ? t("lib-feishu-bot.state_error", { error: st.error }) : t("lib-feishu-bot.state_connecting");
  return st.owner ? t("lib-feishu-bot.state_connected") : t("lib-feishu-bot.state_connected_unpaired");
}

/** The status dot's tone (none: off or unknown). */
export function botTone(st: FeishuBotStatus | null): "green" | "red" | "orange" | undefined {
  if (!st?.enabled) return undefined;
  if (!st.connected) return "red";
  return st.owner ? "green" : "orange";
}

/** The connectors list's one-word summary. */
export function botSummary(st: FeishuBotStatus | null): string {
  if (!st) return "";
  if (!st.enabled) return t("lib-feishu-bot.summary_off");
  if (!st.connected) return t("lib-feishu-bot.summary_disconnected");
  return st.owner ? t("lib-feishu-bot.summary_connected") : t("lib-feishu-bot.summary_unpaired");
}

/** A pairing code still valid at `now` (ms). */
export function livePairing(st: FeishuBotStatus | null, now = Date.now()) {
  const p = st?.pairing;
  return p && p.expires_at * 1000 > now ? p : null;
}

/** "Valid for 9 min 3 s". */
export function pairingLeft(expiresAt: number, now = Date.now()): string {
  const left = Math.max(0, Math.floor(expiresAt - now / 1000));
  return t("lib-feishu-bot.pairing_left", { minutes: Math.floor(left / 60), seconds: left % 60 });
}
