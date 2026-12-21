// An Inbox item's own read (GET /inbox/{id}), asked as its page opens: what its manager offers for handing it off (the
// asks in this page's language and its eligible destinations, #19151), its knowledge base chat (#15356). The readers
// of one opening share the request.
import { useEffect, useState } from "react";
import { api } from "../../lib/api";
import { itemKey, type InboxItem } from "../../lib/inbox";
import { itemPath, itemRequest } from "../../lib/inbox-more";

const out = new Map<string, Promise<InboxItem>>();

/** The item's read; one still out for the same item is shared. */
export function readItemPage(item: InboxItem, purpose: "preview" | "picker" | "send" = "preview"): Promise<InboxItem> {
  // Admission must not reuse a picker read that started before the user confirmed.
  const query = purpose !== "preview" ? { handoff_conversations: "all", handoff_resume: "1" } : undefined;
  if (purpose === "send") return api<InboxItem>(itemPath(item.id), { headers: itemRequest(item), query, dedupe: false });
  const key = `${itemKey(item)}\u0000${purpose}`;
  const going = out.get(key);
  if (going) return going;
  const read = api<InboxItem>(itemPath(item.id), {
    headers: itemRequest(item),
    query,
  }).finally(() => out.delete(key));
  out.set(key, read);
  return read;
}

/** The item's read as its page opened; undefined while it loads, when it failed, or for `skip`. */
export function useItemPage(item: InboxItem | undefined, skip = false): InboxItem | undefined {
  const key = item ? itemKey(item) : "";
  const [page, setPage] = useState<{ key: string; page: InboxItem } | null>(null);
  useEffect(() => {
    if (!item || skip) return;
    let live = true;
    readItemPage(item).then((r) => live && r && setPage({ key, page: r }), () => undefined);
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the item is its key; its other fields change with every list
  }, [key, skip]);
  return page?.key === key && !skip ? page.page : undefined;
}
