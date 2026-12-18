package telemetry

import (
	"fmt"
	"slices"
	"strings"
)

// The kinds of value an attribute key takes. A value that does not fit its key's kind is not sent.
const (
	kindEnum  = iota + 1 // one of the key's closed set
	kindInt              // an integer
	kindFloat            // a number
	kindBool             // true or false
	kindRoute            // a route template as a mux has it ("GET /api/v1/x/{id}") or a word naming a route; no id
	kindToken            // a short ASCII word naming no machine: a version, an environment's name
	kindID               // the random id of one run of a program (hex)
)

var kindNames = map[int]string{kindEnum: "enum", kindInt: "int", kindFloat: "float", kindBool: "bool",
	kindRoute: "route", kindToken: "token", kindID: "id"}

// key is one attribute key telemetry may send, and the kind of value it takes.
type key struct {
	name   string
	kind   int
	values []string // kindEnum: the closed set
}

// keys are all the attribute keys, by name; listed fills it.
var keys = map[string]key{}

func listed(k key) key {
	if _, dup := keys[k.name]; dup {
		panic("telemetry: attribute key " + k.name + " listed twice")
	}
	keys[k.name] = k
	return k
}

// The resource: what a program says of itself, on everything it sends. Nothing else about the machine, the process or
// the user is (no host.name, process.command_args or process.owner).
var (
	keyServiceName = listed(key{name: "service.name", kind: kindEnum,
		values: []string{"persona-hub", "persona-manager", "persona-node"}})
	keyServiceVersion = listed(key{name: "service.version", kind: kindToken})
	keyEnvironment    = listed(key{name: "deployment.environment.name", kind: kindToken})
	keyInstance       = listed(key{name: "service.instance.id", kind: kindID})
)

// resourceKeys are the resource's, in the order the allowlist shows them.
var resourceKeys = []key{keyServiceName, keyServiceVersion, keyEnvironment, keyInstance}

// spanNames are the span names telemetry may send besides "<METHOD> <route>" for a route template; listedSpan fills it.
var spanNames = map[string]bool{}

func listedSpan(name string) string {
	if spanNames[name] {
		panic("telemetry: span " + name + " listed twice")
	}
	spanNames[name] = true
	return name
}

// A message the hub sends to an Agent (sends.go): the whole send, and its phases.
var (
	spanSend       = listedSpan("message.send")
	spanProcessing = listedSpan("message.processing")
	spanAdmission  = listedSpan("message.admission")
	spanPrepare    = listedSpan("message.prepare")
	spanDeliver    = listedSpan("message.deliver")

	keySendOutcome = listed(key{name: "persona.send.outcome", kind: kindEnum, values: []string{"failed", "ok", "unfinished"}})

	metricFeedback = listedMetric(metricDef{name: "persona.message.feedback", unit: "ms", kind: "histogram",
		desc: "Time from the hub receiving a message to telling the apps it is Processing (feedback latency)"})
	metricExecution = listedMetric(metricDef{name: "persona.message.execution", unit: "ms", kind: "histogram",
		desc: "Time from the hub receiving a message to the Agent having it (execution latency)"})
)

// metricDef is one instrument telemetry may send: its name, unit, kind and description, and the keys its points
// may carry.
type metricDef struct {
	name, unit, kind, desc string
	keys                   []key
}

// metricDefs are all the instruments, by name; listedMetric fills it.
var metricDefs = map[string]metricDef{}

func listedMetric(m metricDef) metricDef {
	if _, dup := metricDefs[m.name]; dup {
		panic("telemetry: metric " + m.name + " listed twice")
	}
	metricDefs[m.name] = m
	return m
}

// carries says whether the metric's points may carry the attribute key name.
func (m metricDef) carries(name string) bool {
	return slices.ContainsFunc(m.keys, func(k key) bool { return k.name == name })
}

// The hub's traffic: its per-minute totals of requests and pushes, and of the frames on its bus to the managers.
// Device identities, manager ids and generations are never sent.
var (
	keyRoute    = listed(key{name: "http.route", kind: kindRoute})
	keyStatus   = listed(key{name: "http.response.status_code", kind: kindInt})
	keyPlatform = listed(key{name: "persona.client.platform", kind: kindEnum,
		values: []string{"android", "harmony", "ios", "macos", "unknown", "visionos", "watchos", "web"}})
	keyEvent        = listed(key{name: "persona.traffic.event", kind: kindToken})
	keyAction       = listed(key{name: "persona.traffic.action", kind: kindToken})
	keyBusDirection = listed(key{name: "persona.bus.direction", kind: kindEnum, values: []string{"in", "out"}})
	keyBusKind      = listed(key{name: "persona.bus.kind", kind: kindEnum, values: []string{"event", "method", "reply"}})
	keyBusName      = listed(key{name: "persona.bus.name", kind: kindToken})

	trafficKeys = []key{keyRoute, keyStatus, keyPlatform, keyEvent, keyAction}
	busKeys     = []key{keyBusDirection, keyBusKind, keyBusName}

	metricRequests = listedMetric(metricDef{name: "persona.hub.requests", unit: "{request}", kind: "counter",
		desc: "Requests, socket frames and pushes the hub handled (its per-minute traffic totals)", keys: trafficKeys})
	metricBodySize = listedMetric(metricDef{name: "persona.hub.body.size", unit: "By", kind: "counter",
		desc: "Body bytes of those requests, frames and pushes", keys: trafficKeys})
	metricTime = listedMetric(metricDef{name: "persona.hub.request.time", unit: "ms", kind: "counter",
		desc: "Time spent on them, summed: divided by persona.hub.requests it is the mean", keys: trafficKeys})
	metricBusFrames = listedMetric(metricDef{name: "persona.hub.bus.frames", unit: "{frame}", kind: "counter",
		desc: "Frames on the bus between the hub and its managers (while PERSONA_BUS_STATS=1)", keys: busKeys})
	metricBusSize = listedMetric(metricDef{name: "persona.hub.bus.size", unit: "By", kind: "counter",
		desc: "Bytes of those frames", keys: busKeys})
	metricFirstToken = listedMetric(metricDef{name: "persona.turn.first_token", unit: "ms", kind: "histogram",
		desc: "Time from a message the hub handed to an Agent to the Agent's first streamed token"})
)

// allowlist is every name telemetry may send, one per line, sorted within its section: the file
// testdata/allowlist.txt holds it.
func allowlist() string {
	var b strings.Builder
	b.WriteString("# Every name Persona's telemetry may send (server/internal/telemetry/allowlist.go). Anything else is\n" +
		"# dropped before it leaves. Regenerate: go test ./internal/telemetry -run TestAllowlistFile -update\n")
	b.WriteString("\n[resource]\n")
	for _, k := range resourceKeys {
		b.WriteString(keyLine(k))
	}
	b.WriteString("\n[attributes]\n")
	var names []string
	for name := range keys {
		if !slices.ContainsFunc(resourceKeys, func(k key) bool { return k.name == name }) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString(keyLine(keys[name]))
	}
	b.WriteString("\n[metrics]\n")
	var metricNames []string
	for name := range metricDefs {
		metricNames = append(metricNames, name)
	}
	slices.Sort(metricNames)
	for _, name := range metricNames {
		m := metricDefs[name]
		line := fmt.Sprintf("%s %s %s", m.name, m.kind, m.unit)
		for _, k := range m.keys {
			line += " " + k.name
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n[spans]\n")
	b.WriteString("<METHOD> <route>\n")
	var spans []string
	for name := range spanNames {
		spans = append(spans, name)
	}
	slices.Sort(spans)
	for _, s := range spans {
		b.WriteString(s + "\n")
	}
	return b.String()
}

func keyLine(k key) string {
	line := fmt.Sprintf("%s %s", k.name, kindNames[k.kind])
	if k.kind == kindEnum {
		line += " " + strings.Join(k.values, "|")
	}
	return line + "\n"
}
