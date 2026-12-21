import { api, enc } from "../../lib/api";
import { itemKey, type InboxItem } from "../../lib/inbox";
import { itemRequest } from "../../lib/inbox-more";
import { mailReading } from "../../lib/mail";
import { strippedHTML } from "../../lib/translate";
import { readItemPage } from "./item-page";

type MailContent = { text?: string; html?: string };
const visibleMail = new Map<string, MailContent>();

function mailBodyKey(item: InboxItem): string {
  return JSON.stringify([itemKey(item), item.mail?.account_id, item.mail?.mailbox, item.mail?.uids.at(-1)]);
}

/** The mail reader keeps its original body available while it is displayed. */
export function keepHandoffMail(item: InboxItem, body: MailContent): () => void {
  const key = mailBodyKey(item);
  visibleMail.set(key, body);
  return () => { if (visibleMail.get(key) === body) visibleMail.delete(key); };
}

/** Use the detail already displayed when it still describes this version. */
export async function handoffContent(item: InboxItem, page?: InboxItem): Promise<InboxItem> {
  const same = page?.id === item.id && (!item.version || page.version === item.version);
  const detail = same && page.context?.trim() ? page : await readItemPage(item);
  const full = { ...item, ...detail };
  const mail = full.mail;
  const uid = mail?.uids.at(-1);
  if (!mail || uid === undefined || mailReading().kind !== "full" || (full.context?.trim() && !full.mail_body_truncated)) return full;
  const message = visibleMail.get(mailBodyKey(full)) ?? (await api<{ message: MailContent }>(`/mail/messages/${enc(mail.account_id)}/${uid}`, {
    headers: itemRequest(item), query: { mailbox: mail.mailbox || "INBOX" },
  })).message;
  const body = message.text?.trim() || strippedHTML(message.html ?? "").trim();
  return body ? { ...full, context: [full.context, body].filter(Boolean).join("\n\n") } : full;
}
