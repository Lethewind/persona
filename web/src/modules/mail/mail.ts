import { api, enc } from "../../lib/api";
import type { MailAccount } from "../../lib/agent-settings";
import { safeWebURL } from "../../lib/format";
import { itemHeaders } from "../../lib/manager-choice";
import { addressText, type MailAddress } from "../../lib/mail-stored";
import { t } from "../../i18n";

export interface MailMessage {
  uid: number;
  message_id?: string;
  subject?: string;
  from?: MailAddress;
  to?: MailAddress[];
  cc?: MailAddress[];
  date?: string;
  text?: string;
  html?: string;
  seen?: boolean;
  references?: string[];
  open_url?: string;
  attachments?: { id?: string; filename?: string; mime?: string; size?: number }[];
}

// ── writing ──────────────────────────────────────────────

export interface ComposeDraft {
  accountID: string;
  to: string;
  cc: string;
  bcc: string;
  subject: string;
  body: string;
  inReplyTo?: string;
  references?: string[];
}

export function newDraft(accountID: string): ComposeDraft {
  return { accountID, to: "", cc: "", bcc: "", subject: "", body: "" };
}

function splitAddressEntries(s: string): string[] {
  const out: string[] = [];
  let cur = "";
  let inQuotes = false;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (inQuotes) {
      if (ch === "\\" && i + 1 < s.length) {
        cur += ch + s[++i];
        continue;
      }
      if (ch === '"') inQuotes = false;
      cur += ch;
      continue;
    }
    if (ch === '"') {
      inQuotes = true;
      cur += ch;
    } else if (/[,，;；\r\n]/.test(ch)) { // i18n-ignore: full-width separators people type
      out.push(cur);
      cur = "";
    } else {
      cur += ch;
    }
  }
  out.push(cur);
  return out;
}

/** Addresses typed into one field: separated by commas (either width), semicolons or new lines; `Name <a@b>` keeps the name. */
export function parseAddresses(s: string): MailAddress[] {
  return splitAddressEntries(s)
    .map((x) => x.trim())
    .filter(Boolean)
    .map((x) => {
      const m = /^(.*?)\s*<([^<>\s]+)>$/s.exec(x);
      if (m) {
        const raw = m[1].trim();
        const unquoted = raw.startsWith('"') && raw.endsWith('"') && raw.length >= 2 ? raw.slice(1, -1).replace(/\\(.)/gs, "$1") : raw.replace(/^"|"$/g, "");
        const name = unquoted.replace(/\s*[\r\n]+\s*/g, " ").trim();
        return name ? { name, email: m[2] } : { email: m[2] };
      }
      return { email: x };
    });
}

const EMAIL = /^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/;

/** The addresses in a field that do not look like one (the dialog names them before sending). */
export function badAddresses(s: string): string[] {
  return parseAddresses(s)
    .map((a) => a.email ?? "")
    .filter((e) => !EMAIL.test(e));
}

function pad(n: number) {
  return String(n).padStart(2, "0");
}

/** 2026-10-28 14:05, the line above a quoted mail. */
function quoteDate(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// Generated fields use bare addresses: display names containing separators cannot round-trip through the composer.
function recipientEmail(email?: string): string {
  const value = email?.trim() ?? "";
  return EMAIL.test(value) && !/[,;\uFF0C\uFF1B]/.test(value) ? value : "";
}

function uniqueIds(ids: readonly (string | undefined)[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of ids) {
    const id = raw?.trim() ?? "";
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out;
}

/** A reply to `msg` from the account it came to: Re: subject, In-Reply-To / References, the first 40 lines quoted
 * (ComposeDraft.reply in the app). */
export function replyDraft(accountID: string, msg: MailMessage): ComposeDraft {
  const subject = msg.subject ?? "";
  const quoted = (msg.text ?? "").split("\n").slice(0, 40).map((l) => `> ${l}`).join("\n");
  const head = [quoteDate(msg.date), addressText(msg.from)].filter(Boolean).join(t("mail.quote_head_separator"));
  const messageId = msg.message_id?.trim() || undefined;
  return {
    accountID,
    to: recipientEmail(msg.from?.email),
    cc: "",
    bcc: "",
    subject: /^re:/i.test(subject) ? subject : `Re: ${subject}`,
    body: `\n\n${t("mail.quote_head", { head })}\n${quoted}`,
    inReplyTo: messageId,
    references: uniqueIds([...(msg.references ?? []), messageId]),
  };
}

/** Reply to visible participants only, once each. Without the receiving identity, wait rather than include self.
 * A self-sent message uses its other recipients; if only Cc remains, promote the first one to To. */
export function replyAllDraft(accountID: string, msg: MailMessage, receivingEmail?: string): ComposeDraft | null {
  const mine = recipientEmail(receivingEmail);
  if (!mine) return null;
  const seen = new Set([mine.toLowerCase()]);
  const keep = (addresses: (MailAddress | undefined)[]) => addresses.flatMap((address) => {
    const email = recipientEmail(address?.email);
    const key = email.toLowerCase();
    if (!email || seen.has(key)) return [];
    seen.add(key);
    return [email];
  });
  const to = keep([msg.from, ...(msg.to ?? [])]);
  const cc = keep(msg.cc ?? []);
  if (!to.length && cc.length) to.push(cc.shift()!);
  return { ...replyDraft(accountID, msg), to: to.join(", "), cc: cc.join(", ") };
}

/** POST /api/v1/mail/send's body. The hub takes References as one string of ids (mail.SendRequest). */
export function sendBody(d: ComposeDraft) {
  const inReplyTo = d.inReplyTo?.trim() || undefined;
  const refs = uniqueIds(d.references ?? []);
  return {
    account_id: d.accountID,
    to: parseAddresses(d.to),
    cc: parseAddresses(d.cc),
    bcc: parseAddresses(d.bcc),
    subject: d.subject,
    text: d.body,
    ...(inReplyTo ? { in_reply_to: inReplyTo } : {}),
    ...(refs.length ? { references: refs.join(" ") } : {}),
  };
}

/** Sends as one of manager's accounts (another manager's mail is its own, docs/assistant/managers.md "Clients"; none: the default's). */
export async function sendMail(d: ComposeDraft, manager?: string): Promise<void> {
  await api("/mail/send", { method: "POST", json: sendBody(d), headers: itemHeaders(manager) });
}

/** Marks one message seen on the mail server (rejects on failure so explicit UI actions can report errors). */
export async function setMailSeen(accountID: string, uid: number, mailbox: string, seen = true, manager?: string): Promise<void> {
  await api(`/mail/messages/${enc(accountID)}/${uid}/flags`, { method: "POST", json: { mailbox, seen }, headers: itemHeaders(manager) });
}

/** Best-effort wrapper kept for callers that do not surface flag errors. */
export function markMailSeen(accountID: string, uid: number, mailbox: string, manager?: string): Promise<unknown> {
  return setMailSeen(accountID, uid, mailbox, true, manager).catch(() => undefined);
}

/** Validated http(s) URL to open this message or its mailbox on the original mail platform. */
export function mailOpenURL(msg?: Pick<MailMessage, "open_url"> | null, account?: Pick<MailAccount, "web_url">): string | undefined {
  return safeWebURL(msg?.open_url) ?? safeWebURL(account?.web_url);
}

/** Whether `url` points directly to a specific message rather than the provider's mailbox home page. */
export function isExactMailDeepLink(url: string): boolean {
  try {
    const parsed = new URL(url);
    return parsed.hostname.toLowerCase() === "mail.google.com" && parsed.hash.toLowerCase().includes("rfc822msgid");
  } catch {
    return false;
  }
}

/** Display name of the mailbox platform for `url`. */
export function mailProviderName(url: string): string {
  try {
    const host = new URL(url).hostname.toLowerCase();
    if (host === "mail.google.com") return "Gmail";
    if (host === "mail.qq.com" || host === "exmail.qq.com") return t("inbox-inboxbodies.provider_qq");
    if (host === "mail.163.com" || host === "mail.126.com" || host === "mail.yeah.net" || host === "vip.163.com" || host === "vip.126.com" || host === "www.188.com") {
      return t("inbox-inboxbodies.provider_netease");
    }
    if (host === "outlook.live.com" || host === "outlook.office.com") return "Outlook";
    if (host === "www.icloud.com" || host === "icloud.com") return "iCloud Mail";
    if (host === "mail.feishu.cn") return t("inbox-inboxbodies.provider_feishu");
    if (host === "mail.larkoffice.com") return t("inbox-inboxbodies.provider_lark");
    if (host === "mail.yahoo.com" || host === "mail.yahoo.co.jp") return "Yahoo Mail";
    if (host === "app.fastmail.com") return "Fastmail";
    if (host === "mail.zoho.com" || host === "mail.zoho.com.cn") return "Zoho Mail";
    if (host === "mail.yandex.com") return "Yandex Mail";
  } catch {
    // Fall back to generic webmail label.
  }
  return t("inbox-inboxbodies.provider_webmail");
}

export async function accounts(manager?: string): Promise<MailAccount[]> {
  const response = await api<{ accounts?: MailAccount[] }>("/mail/accounts", { headers: itemHeaders(manager) });
  return response.accounts ?? [];
}
