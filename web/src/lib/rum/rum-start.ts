// The page's operations (lib/rum/rum.ts) on the app's own router, store and API. lib/error-reports-start.ts loads
// this only while the hello's `features` has `telemetry_rum`, and passes in what it uses of lib/error-reports.ts: this
// chunk importing that module too would split it into a chunk of its own, named on the first screen's preload list.
import { registeredModules } from "../../core/module-host";
import { api } from "../api";
import { BASE, stripBase } from "../base";
import { parse, subscribeRoute } from "../router";
import { appSocketReady, getState, onAppSocket, onHubEvent, subscribe } from "../store";
import { entryBuild } from "./names";
import { RUM_FEATURE, startRum, type RumDeps } from "./rum";
import type { SendReply } from "./sender";

export function startPageRum(reports: Pick<RumDeps, "pathPattern" | "crumb" | "errorContext" | "sdk" | "sdkSpan">): () => void {
  return startRum({
    ...reports,
    send: (spans, keepalive) => api<SendReply>("/telemetry/web", { method: "POST", json: { spans }, keepalive }),
    enabled: () => getState().features.includes(RUM_FEATURE),
    route: () => {
      const search = location.search.replace(/^\?/, "");
      return { route: parse(stripBase(location.pathname), search, location.hash), search };
    },
    subscribeRoute,
    onHubEvent: (type, fn) => onHubEvent(type, fn),
    modules: () => registeredModules().map((m) => m.id),
    link: { onAppSocket, socketLive: appSocketReady, subscribe, link: () => getState().link },
    base: BASE,
    build: entryBuild(Array.from(document.querySelectorAll<HTMLScriptElement>('script[type="module"][src]'), (s) => s.src), location.href),
  });
}
