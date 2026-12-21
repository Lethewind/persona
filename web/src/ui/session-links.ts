// Which links in a message open a conversation or an Agent, or one message of them, and whether a link's text only
// names that destination (Markdown.tsx then shows the title the page holds: #28774, #36373).
import { linkRoute, type LinkRoute } from "../lib/links";
import { sameManager } from "../lib/manager-choice";
import { parse as parseRoute } from "../lib/router";

/** A conversation or an Agent a link opens; `at`: the one message it lands on (`?at=<item>`, docs/protocol/deep-links.md). */
export type SessionTarget =
  | { kind: "conversation"; sid: string; mid?: string; manager?: string; at?: string }
  | { kind: "agent"; mid: string; sid: string; at?: string };

export function sessionTarget(route: LinkRoute | undefined): SessionTarget | undefined {
  switch (route?.kind) {
    case "agent":
    case "session": // persona://session/<machine>/<session>
      return { kind: "agent", mid: route.mid, sid: route.sid };
    case "conversation":
      return { kind: "conversation", sid: route.sid, mid: route.mid, manager: route.manager };
    case "page":
      return pageTarget(route.path);
  }
  // App links in the route table's other forms (persona://session/…?at= among them, which nothing writes now) stay as
  // written: reading them (lib/deep-links.ts) here would add that chunk to every load of Markdown.
  return undefined;
}

// linkRoute reads one message of an Agent or a conversation (`?at=`), and an Agent's older address (/t/…), as pages.
function pageTarget(path: string): SessionTarget | undefined {
  const u = new URL(path, "https://hub.invalid");
  const r = parseRoute(u.pathname, u.search);
  if (r.name === "session" && r.at) return { kind: "agent", mid: r.mid, sid: r.sid, at: r.at };
  if (r.name === "tab" && r.sid) return { kind: "agent", mid: r.mid, sid: r.sid, at: r.at };
  if (r.name === "persona" && r.sid && r.at) return { kind: "conversation", sid: r.sid, mid: r.mid, manager: r.manager, at: r.at };
  return undefined;
}

// Same minimum as the hub's conversation lookup.
export function conversationPrefix(prefix: string, sid: string): boolean {
  return prefix.length >= 8 && sid.startsWith(prefix);
}

/** Whether a link's text only names where it goes: the link itself, the id, or another way to write the same link. */
export function bareSessionLabel(label: string, href: string, target: SessionTarget): boolean {
  if (label === href) return true;
  if (!target.at && label === target.sid) return true;
  if (!target.at && target.kind === "conversation" && conversationPrefix(label, target.sid)) return true;
  if (!label.startsWith("/") && !label.includes("://")) return false;
  const written = sessionTarget(linkRoute(label));
  if (!written || written.kind !== target.kind || written.at !== target.at || written.sid !== target.sid) return false;
  if (written.kind === "agent" || target.kind === "agent") return written.mid === target.mid;
  return (!written.mid || written.mid === target.mid) && (!written.manager || sameManager(written.manager, target.manager));
}
