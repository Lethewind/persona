/** The id of a device token this browser signed out of without the hub revoking it (lib/disconnect.ts): the next
 *  sign-in here names it in `replaces`, so the hub takes it off then. */
export const UNREVOKED_KEY = "persona.unrevokedTokenId";

export const unrevokedTokenId = (): string => {
  try {
    return localStorage.getItem(UNREVOKED_KEY) ?? "";
  } catch {
    return "";
  }
};

export function keepUnrevoked(id: string) {
  try {
    localStorage.setItem(UNREVOKED_KEY, id);
  } catch {
    // blocked or full storage must not interrupt sign-out
  }
}

export function forgetUnrevoked() {
  try {
    if (localStorage.getItem(UNREVOKED_KEY) !== null) localStorage.removeItem(UNREVOKED_KEY);
  } catch {
    // blocked storage must not interrupt sign-in
  }
}

// takeToken finds a token in a link (`?token=…`, or `#token=…`, which never reaches the server) and returns it with
// the link it came in minus the token, to put in the address bar at once: the token stays out of history and
// bookmarks of the page, and out of anything copied from the address bar.
export function takeToken(href: string): { token: string; rest: string } | null {
  const u = new URL(href);
  let token = u.searchParams.get("token")?.trim() ?? "";
  u.searchParams.delete("token");
  const hash = new URLSearchParams(u.hash.replace(/^#/, ""));
  if (hash.has("token")) {
    token ||= hash.get("token")?.trim() ?? "";
    hash.delete("token");
    const h = hash.toString();
    u.hash = h ? "#" + h : "";
  }
  if (!token && !href.includes("token=")) return null;
  return { token, rest: u.pathname + u.search + u.hash };
}
