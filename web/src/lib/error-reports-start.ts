// Wires the page's error reporter (lib/error-reports.ts) to the hub: reports go to POST /api/v1/error-reports, and the
// hello's `features` say whether to send them at all. A frozen page (lib/freeze-watch.ts) uses the same gate, and the
// page's own timings (lib/web-telemetry.ts) the hello's `telemetry`, and its operations (lib/rum/rum.ts) `telemetry_rum`.
// While the hello has `telemetry_sdk`, the Sentry SDK (lib/sentry/sentry-start.ts) takes the page's errors instead of the
// error reports, and its page loads and requests instead of lib/rum/'s page views and request spans.
import { api, ApiError } from "./api";
import { ERROR_REPORTS_FEATURE, opCrumb, pathPattern, reportFreeze, scrubText, setErrorContext, setFreezeDropListener, setSdkReporter, startErrorReports, type SendResult } from "./error-reports";
import { startFreezeWatch } from "./freeze-watch";
import { devModeSince, watchSockets } from "./dev-probe";
import type { ErrorReport } from "./extension-wire";
import type { SentryHandle } from "./sentry/sentry-start";
import { uuid } from "./format";
import { getState, subscribe } from "./store";

export async function sendErrorReports(reports: ErrorReport[]): Promise<SendResult> {
  try {
    const r = await api<{ enabled?: boolean }>("/error-reports", { method: "POST", json: { reports } });
    return { ok: true, enabled: r.enabled !== false };
  } catch (e) {
    return { ok: false, status: e instanceof ApiError ? e.status : 0 };
  }
}

export function startDiagnostics() {
  startErrorReports({
    send: sendErrorReports,
    subscribe,
    features: () => {
      const s = getState();
      return { online: s.conn === "online", features: s.features };
    },
    uuid,
  });

  // After the reporter, so a hello applies the feature before the watch starts and a buffered freeze can be queued.
  // A warning still in the queue when the feature turns off did not count: watch again if it comes back.
  const watchFreezes = startFreezeWatch({
    subscribe,
    enabled: () => getState().features.includes(ERROR_REPORTS_FEATURE),
    report: reportFreeze,
  });
  setFreezeDropListener(() => watchFreezes.rearm());

  // The page's own timings, only while the hello says `telemetry` (lib/web-telemetry.ts, loaded then and not before).
  let telemetry = false;
  const startTelemetry = () => {
    if (telemetry || !getState().features.includes("telemetry")) return;
    telemetry = true;
    void import("./web-telemetry")
      .then((m) =>
        m.startWebTelemetry({
          send: async (measures) => {
            const r = await api<{ enabled?: boolean }>("/telemetry/web", { method: "POST", json: { measures } });
            return r.enabled !== false;
          },
          enabled: () => getState().features.includes(m.TELEMETRY_FEATURE),
        }),
      )
      .catch(() => {});
  };
  startTelemetry();
  subscribe(startTelemetry);

  // The Sentry SDK, only while the hello says `telemetry_sdk` (lib/sentry/sentry-start.ts, loaded then and not before):
  // it takes the page's errors from the error reports while it runs; stopped, and the errors given back, when a hello no
  // longer says it.
  let sdk: Promise<{ stop(): void } | null> | null = null;
  let sdkOn = false;
  let sdkSpan: SentryHandle["span"] | null = null;
  const watchSdk = () => {
    const on = getState().features.includes("telemetry_sdk");
    if (on && !sdk) {
      sdk = import("./sentry/sentry-start")
        .then((m) => m.startSentry({ pathPattern, scrubText }))
        .then((h) => {
          if (h && sdk) {
            setSdkReporter(h);
            sdkOn = true;
            sdkSpan = h.span;
          }
          return h;
        })
        .catch(() => null);
    } else if (!on && sdk) {
      const running = sdk;
      sdk = null;
      sdkOn = false;
      sdkSpan = null;
      setSdkReporter(null);
      void running.then((h) => h?.stop());
    }
  };
  watchSdk();
  subscribe(watchSdk);

  // The page's operations and traces, only while the hello says `telemetry_rum` (lib/rum/rum.ts, loaded then and not
  // before); stopped, with the fetch wrapper taken off, when a hello no longer says it.
  let rum: Promise<(() => void) | null> | null = null;
  const watchRum = () => {
    const on = getState().features.includes("telemetry_rum");
    if (on && !rum) {
      rum = import("./rum/rum-start").then((m) => m.startPageRum({ pathPattern, crumb: opCrumb, errorContext: setErrorContext, sdk: () => sdkOn, sdkSpan: (...a) => sdkSpan?.(...a) })).catch(() => null);
    } else if (!on && rum) {
      const running = rum;
      rum = null;
      void running.then((stop) => stop?.());
    }
  };
  watchRum();
  subscribe(watchRum);

  // Developing Persona (docs/operations/developing-persona.md): wrap the socket before the app opens it and load the recorder.
  if (devModeSince()) {
    watchSockets();
    void import("./dev-mode").then((m) => m.startDevMode());
  }
}
