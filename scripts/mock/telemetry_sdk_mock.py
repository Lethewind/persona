"""Sentry SDK envelopes (#35649, #35954; docs/apple/ios.md "Sentry SDK"): MOCK_TELEMETRY_SDK=<directory>. The web
app's own spans (docs/web/web.md "Telemetry"): MOCK_TELEMETRY_RUM=<directory>.

Answers POST /api/v1/telemetry/envelope (docs/protocol/protocol.md "Sentry SDK envelopes") whether the switch is on or
not. On, the hub offers the `telemetry_sdk` feature and answers 200 {"enabled": true}, keeping each envelope the app
sends as <n>.envelope in the directory the switch names (any other non-empty value keeps none). Off, it answers
200 {"enabled": false}, as a server without a backend does.

GET /mock/telemetry-fail?s=20[&status=502][&wait=10]: for the next s seconds every envelope is answered with that
status (502 by default: the hub could not reach its backend, extmgr/sdk_envelope.go), after waiting `wait` seconds as
the hub does for a backend that does not answer (10 s, sdkEnvelopeForwardBy), and kept nowhere. s=0 ends it;
/mock/reset too.

Answers POST /api/v1/telemetry/web the same way. On, the hub offers `telemetry_rum` and answers {"enabled": true,
"trace_ratio": 1}, keeping each batch of spans as <n>.json; the web app's Sentry SDK also takes its trace ratio from
this answer, so its spans are sent only while this switch is on. Off, {"enabled": false}: no trace is sampled.
"""
import itertools
import os
import time

MODE = os.environ.get("MOCK_TELEMETRY_SDK", "")
RUM = os.environ.get("MOCK_TELEMETRY_RUM", "")
HELP = (
    "MOCK_TELEMETRY_SDK=<directory>  the telemetry_sdk feature; each Sentry SDK envelope the app sends is kept "
    "there as <n>.envelope (any other value keeps none) (#35649)",
    "MOCK_TELEMETRY_RUM=<directory>  the telemetry_rum feature and a trace ratio of 1 (the web app's Sentry SDK "
    "samples its traces at it); each batch of the web app's own spans is kept there as <n>.json (any other value "
    "keeps none)",
    "GET /mock/telemetry-fail?s=20[&status=502][&wait=10]  for s seconds every envelope is refused with that status "
    "(502: the hub could not reach its backend), after `wait` seconds",
)
ENVELOPES = itertools.count(1)
BATCHES = itertools.count(1)
FAIL = {"until": 0.0, "status": 502, "wait": 0.0, "refused": 0}


def fail(h, req):
    def number(name, default):
        try:
            return float((req.query.get(name) or [default])[0])
        except ValueError:
            return float(default)

    FAIL.update(until=time.time() + max(0.0, number("s", "20")), status=int(number("status", "502")), wait=max(0.0, number("wait", "0")))
    h.send_json({"until": FAIL["until"], "status": FAIL["status"], "wait": FAIL["wait"], "refused": FAIL["refused"]})


def envelope(h, req):
    if time.time() < FAIL["until"]:
        if FAIL["wait"]:
            time.sleep(FAIL["wait"])
        FAIL["refused"] += 1
        return h.send_json({"error": "the Sentry-compatible backend could not take the envelope"}, FAIL["status"])
    if MODE and os.path.isdir(MODE):
        with open(os.path.join(MODE, "%d.envelope" % next(ENVELOPES)), "wb") as f:
            f.write(req.body or b"")
    h.send_json({"enabled": bool(MODE)})


def spans(h, req):
    if RUM and os.path.isdir(RUM):
        with open(os.path.join(RUM, "%d.json" % next(BATCHES)), "wb") as f:
            f.write(req.body or b"")
    h.send_json({"enabled": True, "trace_ratio": 1} if RUM else {"enabled": False})


def register(d):
    d.help(*HELP)
    d.route("POST", "/api/v1/telemetry/envelope", envelope)
    d.route("POST", "/api/v1/telemetry/web", spans)
    d.route("GET", "/mock/telemetry-fail", fail)
    d.on_reset(lambda: FAIL.update(until=0.0, refused=0))
    if MODE:
        d.feature("telemetry_sdk")
    if RUM:
        d.feature("telemetry_rum")
