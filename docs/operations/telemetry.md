# Telemetry: errors and OpenTelemetry

Who this is for: whoever runs a Persona server and wants its errors, traces, metrics and logs in a tracker they run
themselves. Nobody using Persona needs it, and nothing in the apps turns it on.

Persona sends two kinds of data, both **off** until the operator configures a destination:

- **Errors** (the hub's, the manager's, each node's and the apps'): through the error-report pipeline to an extension
  that takes error reports, for example one that forwards them to a Sentry-compatible backend
  ([Error reports](../extensions/extensions.md#error-reports)).
- **Traces, metrics and logs** of the hub, the manager and the nodes, plus the web app's own timings: over OTLP/HTTP to
  an OTLP Collector (`server/internal/telemetry`).

Nothing in this repository names a destination: endpoints, DSNs and their keys are the operator's, set in the
environment or in `hub.json` on their own machine.

## Errors to a Sentry-compatible backend

Install an extension with an `error_reports` contribution (for example the official market's Sentry extension) and give
it the backend's DSN in its settings. The DSN is stored as the extension's secret, never in `hub.json`. A backend
reached over plain HTTP needs the extension's own "allow HTTP" setting. While the extension runs, the hello's `features`
has `error_reports` and the apps start sending; what is sent, how it is scrubbed and limited is in
[Error reports](../extensions/extensions.md#error-reports).

## Traces, metrics and logs to an OTLP Collector

### Turning it on

Each program reads the standard OpenTelemetry variables, first from its environment, then from the `telemetry` object
in `hub.json`, which uses the same names:

```json
{
  "telemetry": {
    "OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector.example.com:4318",
    "OTEL_EXPORTER_OTLP_HEADERS": "authorization=Bearer%20<key>"
  }
}
```

| Setting | What it does | Default |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The Collector's base URL; `/v1/traces`, `/v1/metrics` and `/v1/logs` are appended. `http` or `https`. | unset: nothing starts |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `…_METRICS_ENDPOINT`, `…_LOGS_ENDPOINT` | One signal's full URL, used as written. | the shared one |
| `OTEL_EXPORTER_OTLP_HEADERS` (and `…_TRACES_HEADERS` etc.) | Headers sent with every export, `key=value` pairs separated by commas, values URL-escaped. | none |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | Only `http/protobuf` is sent; any other value leaves telemetry off with one log line. | `http/protobuf` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `always_on`, `always_off`, `traceidratio`, `parentbased_always_on`, `parentbased_always_off`, `parentbased_traceidratio`. | `parentbased_traceidratio` at 0.1 |
| `OTEL_METRIC_EXPORT_INTERVAL` | Milliseconds between metric exports (at least 1000). | 60000 |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | `none` turns that signal off. | on |
| `OTEL_SDK_DISABLED` | `true` turns everything off. | — |
| `OTEL_RESOURCE_ATTRIBUTES` | Only `deployment.environment.name` is used, when it is a short word naming no machine. | — |

Without an endpoint no exporter is created, and recording costs one nil check. When telemetry starts, each program logs
one line naming the signals it sends, never the endpoint or a header.

Where the settings apply:

- **The hub** (`personad hub`, `persona-hub`): its environment, then `hub.json`'s `telemetry`.
- **The manager** (`persona-manager assistant`): its environment, then the same `hub.json` (it runs beside the hub).
  A manager made in the app (`persona-manager run`, `personad manager run`) reads its environment, then a `hub.json`
  in its computer's data directory (`~/.persona`), as a node does.
- **A node** (`node --attach`, `node --stdio`; never the short-lived node commands): its own environment, then a
  `hub.json` on its machine. A node on another computer gets nothing from the hub: set the variables in its service's
  environment there if it should send its own logs and metrics too. Its part of a message's trace needs no Collector
  there: while the manager sends traces, it takes each node's `message.node` spans and exports them
  ([server.md](../server/server.md), "Node spans"). A node never waits on a Collector: export runs in the background,
  what an unreachable Collector cannot take is dropped, and a stopping node waits at most three seconds.
- **The web app**: never talks to a Collector. While the manager sends metrics, the hello's `features` has `telemetry`
  and the web app posts its own timings to the manager (`POST /api/v1/telemetry/web`).

Restarting a program applies a change of its settings.

### What is sent

Only what `server/internal/telemetry/testdata/allowlist.txt` lists: every span name, metric name and attribute key,
each with the kind of value it takes. Anything else, from Persona's code or any library in the process, is dropped on
the way out.

- **Resource**: `service.name` (`persona-hub`, `persona-manager`, `persona-node`), `service.version`,
  `deployment.environment.name` when set, and a random `service.instance.id` per run. No host name, process arguments
  or user.
- **Metrics**:
  - the hub's per-minute traffic: requests, body bytes and time by route template, status, platform, event and action;
  - the bus between hub and managers (counted natively in memory without needing `PERSONA_BUS_STATS=1`);
  - time to an Agent's first token;
  - feedback latency (`persona.message.feedback`, receipt to Processing) and execution latency
    (`persona.message.execution`, receipt to the Agent having the message);
  - extension calls by extension, method and outcome;
  - a manager's pulls of its nodes' spans by outcome (`persona.relay.pulls`: `ok`, `empty`, `refused`, `error`);
  - the web app's page load, largest paint, slowest interaction, long frames and layout shift.
- **Traces**: a message's path through the hub (`message.send` with `message.processing`, `message.admission`,
  `message.prepare`, `message.deliver`, and `message.execute` from dispatch to the Agent's first token), each with an
  `ok` / `failed` / `unfinished` outcome. Every message that goes ahead (told Processing, or handed to a node) is
  traced, whether or not the app gave it a client message id; a duplicate that only joins the first leaves no trace.
  - A request from one of the user's own devices that carries a W3C `traceparent` continues that trace: the hub's
    `<METHOD> <route template>` span is its child, and the message it brings hangs below
    ([server.md](../server/server.md), "Trace context").
  - The node's part (`message.node`) runs from the node receiving the message to the Agent having it, whichever way it
    goes in (`persona.node.route`), with each phase as its milliseconds
    ([protocol.md](../protocol/protocol.md), "Spans a node relays"). A message typed into a terminal's Claude runs on
    to the node's look at the transcript (`transcript_confirmed` or `transcript_unconfirmed`): the node answers the hub
    only then, so `message.deliver` minus `message.node` is the way there and back.
  - How many are kept is up to `OTEL_TRACES_SAMPLER`. Independently of OTel export, each Hub, Manager, and Node keeps a
    bounded in-memory ring of recent causal spans (`PERSONA_TRACE_RING_SIZE`, default 4096, clamped `[256, 32768]`)
    correlated by W3C `traceparent` and `lineage_id`, queryable on demand via `personad trace <id>` / `--recent`
    (with optional `--nodes` fanout).
- **Logs**: every line each program logs, `ERROR` for an error line and `INFO` otherwise, its text scrubbed as below.
  While metrics are sent, the hub's per-minute totals lines go out as the metrics above, not also as log records.
  A line is an error line as the error reports judge it: by its own level when it states one, otherwise by its words,
  where a count of zero is not a failure ([Error reports](../extensions/extensions.md#error-reports)).
- A metric export with no point in it is not sent.

### What is never sent

Message text, conversation content, prompts, tool input and output, file names and contents, paths, URLs, addresses,
emails, phone numbers, tokens and keys, machine, host and user names, device and session ids.

- Free text (a log line) goes through the error reports' scrubbing: quoted spans, secrets, one-time codes named before
  them (`setup code …`), emails, addresses, hosts with or without a scheme, home directories and machine names. It
  then loses every URL, path, run of non-ASCII text and long number, and every bracketed word that may name a computer
  becomes `[<machine>]`; a request line's id, a process tag, a number and an error code stay. It is cut to 256
  characters. Persona's code quotes what a person wrote (`%q`), so it is one of the quoted spans taken out.
- The machine names to hide are read again for each export, so a computer that has just connected is hidden from the
  next export on. A name hidden once stays hidden until the program stops, because records still queued may carry it.
- A span leaves without its events (an error's text goes through error reports instead), its links' attributes or its
  status description. A metric leaves without exemplars. A log record from another logger is dropped.
- When the environment's `OTEL_RESOURCE_ATTRIBUTES` would add a key the allowlist lacks, logs stay off (spans and
  metrics leave with Persona's own resource) and one line names the key.

The checks that keep it so: `server/internal/archguard/telemetry_imports_test.go` (only `internal/telemetry` imports the
OpenTelemetry SDK, exporters and contrib instrumentation), the allowlist golden, the redaction samples
(`TestNothingPrivateLeaves`, `TestEverythingLeavesThroughTheEgress`) and `scripts/privacy_check.py`, which refuses a
DSN-shaped string anywhere in the repository.

### Cost

The OpenTelemetry SDK, protobuf and the OTLP proto packages make the stripped Linux programs larger: the hub by about
6.7 MB, a node by about 6.5 MB, the manager by about 4.3 MB (#34811, #34887). With telemetry off they cost nothing else.
