// What the first screen's lib/inbox.ts uses of an inbox item's event (lib/inbox-events.ts, which re-exports it): the
// section an open item is in. Acting on its suggestion and the toast that follows are lazy code's only
// (lib/inbox-suggestion-acts.ts); the rest of the event helpers and their words are the lazily loaded Inbox page's and
// hand-off card's only.

import type { InboxItem } from "./inbox";
import type { InboxStatus } from "./inbox-events";

/** The section of an open item: the hub's `status` when it sends one, else the triage tier as before (empty = "Needs you"). */
export function statusOf(it: InboxItem): InboxStatus {
  switch (it.status) {
    case "action":
    case "working":
    case "fyi":
    case "noise":
      return it.status;
  }
  return it.tier === "fyi" || it.tier === "noise" ? it.tier : "action";
}
