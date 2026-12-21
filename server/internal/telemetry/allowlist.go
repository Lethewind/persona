package telemetry

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The kinds of value an attribute key takes. A value that does not fit its key's kind is not sent.
const (
	kindEnum   = iota + 1 // one of the key's closed set
	kindInt               // an integer
	kindFloat             // a number
	kindBool              // true or false
	kindRoute             // a route template as a mux has it ("GET /api/v1/x/{id}") or a word naming a route; no id
	kindToken             // a short ASCII word naming no machine: a version, an environment's name
	kindID                // the random id of one run of a program, or a keyed hash that names nothing (hex)
	kindPage              // a page type the web app names from its route ("session.chat", "settings/labs"); no id
	kindOp                // an operation's name from the web app's own table ("chat.send", "sidebar.expand", "nav")
	kindChunk             // the name of one of the web app's own script files, without its hash ("App"), or "other"
	kindFunc              // a function's name as a browser reports it of the web app's own (minified) script
	kindSource            // a file of the web app's source ("web/src/…", "node_modules/<package>"), or "unknown"
	kindHash              // the 8-character hash in one of the web app's own script file names ("6EAXKiiT")
)

var kindNames = map[int]string{kindEnum: "enum", kindInt: "int", kindFloat: "float", kindBool: "bool",
	kindRoute: "route", kindToken: "token", kindID: "id", kindPage: "page", kindOp: "op", kindChunk: "chunk",
	kindFunc: "func", kindSource: "source", kindHash: "hash"}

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
		values: []string{"persona-hub", "persona-manager", "persona-node", webProgram}})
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

// A manager's extensions: each one's calls (by method, the HTTP it relays by its route), as the admin page counts
// them (extmgr's extension_metrics.go).
var (
	keyExtension        = listed(key{name: "persona.extension.id", kind: kindToken})
	keyExtensionMethod  = listed(key{name: "persona.extension.method", kind: kindRoute})
	keyExtensionOutcome = listed(key{name: "persona.extension.outcome", kind: kindEnum, values: []string{"error", "ok"}})

	extensionKeys = []key{keyExtension, keyExtensionMethod, keyExtensionOutcome}

	metricExtensionCalls = listedMetric(metricDef{name: "persona.extension.calls", unit: "{call}", kind: "counter",
		desc: "Calls to a manager's extensions", keys: extensionKeys})
	metricExtensionTime = listedMetric(metricDef{name: "persona.extension.duration", unit: "ms", kind: "histogram",
		desc: "How long those calls took (a WebSocket's are not timed)", keys: extensionKeys})
)

// The web app's own timings, which it sends to its manager while telemetry is on (WebMeasure): its page loads, its
// largest paint, its slowest interaction, its long frames, and how much its layout shifted.
var (
	keyWebMeasure = listed(key{name: "persona.web.measure", kind: kindEnum,
		values: []string{"dom_ready", "inp", "lcp", "load", "long_frame", "ttfb"}})

	metricWebTiming = listedMetric(metricDef{name: "persona.web.timing", unit: "ms", kind: "histogram",
		desc: "The web app's timings: page load (ttfb, dom_ready, load), largest paint, slowest interaction, long frames",
		keys: []key{keyWebMeasure}})
	metricWebShift = listedMetric(metricDef{name: "persona.web.layout_shift", unit: "1", kind: "histogram",
		desc: "The web app's cumulative layout shift per page, in thousandths"})
)

// The web app's own spans (web.go), under service.name persona-web: its page views, its operations, its requests and
// its long frames. An attribute leaves as "persona.web." and the name the page sent it under, only on the kinds of span
// that carry it and, for an integer, only from 0 to its most; kind, status and source are the manager's own.
var (
	keyWebKind   = listed(key{name: "persona.web.kind", kind: kindEnum, values: []string{"http", "long_frame", "net", "op", "page", "probe"}})
	keyWebStatus = listed(key{name: "persona.web.status", kind: kindEnum,
		values: []string{"cancelled", "failed", "hidden", "ok", "timeout"}})
	keyWebSource = listed(key{name: "persona.web.source", kind: kindSource})

	webAttrs = listedWeb(map[string]webAttr{
		"page":          {on: []string{"op", "long_frame", "probe"}, kind: kindPage},
		"build":         {on: []string{"page", "op", "http", "long_frame", "net", "probe"}, kind: kindHash}, // the page's own build (its entry script's hash)
		"op":            {on: []string{"long_frame"}, kind: kindOp},
		"input":         {on: []string{"op"}, kind: kindEnum, values: []string{"hub", "key", "pointer", "route", "wheel"}},
		"from":          {on: []string{"op"}, kind: kindPage},
		"requests":      {on: []string{"op"}, kind: kindInt, most: 1000},
		"t.first_paint": {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.route_paint": {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.response":    {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.processing":  {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.echo":        {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.data":        {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.first_token": {on: []string{"op"}, kind: kindInt, most: webMs},
		"t.rendered":    {on: []string{"op"}, kind: kindInt, most: webMs},
		"frames":        {on: []string{"op"}, kind: kindInt, most: 600},
		"frame_p50":     {on: []string{"op"}, kind: kindInt, most: webMs},
		"frame_p95":     {on: []string{"op"}, kind: kindInt, most: webMs},
		"frame_max":     {on: []string{"op"}, kind: kindInt, most: webMs},
		"dropped":       {on: []string{"op"}, kind: kindInt, most: 600},
		"keys":          {on: []string{"op"}, kind: kindInt, most: 1000},  // composer.input: keys in a stretch of typing
		"key_p50":       {on: []string{"op"}, kind: kindInt, most: webMs}, // and the median and longest time from a key to
		"key_max":       {on: []string{"op"}, kind: kindInt, most: webMs}, // the next frame painted
		"long_frames":   {on: []string{"page"}, kind: kindInt, most: webCount},
		"ops":           {on: []string{"page"}, kind: kindInt, most: webCount},
		"blocking":      {on: []string{"page", "long_frame"}, kind: kindInt, most: webMs},
		"route":         {on: []string{"http", "net"}, kind: kindRoute},
		"method":        {on: []string{"http", "net"}, kind: kindEnum, values: webMethods},
		"status_code":   {on: []string{"http", "net"}, kind: kindInt, most: 599},
		"render":        {on: []string{"long_frame"}, kind: kindInt, most: webMs},
		"layout":        {on: []string{"long_frame"}, kind: kindInt, most: webMs},
		"script_ms":     {on: []string{"long_frame"}, kind: kindInt, most: webMs},
		"scripts":       {on: []string{"long_frame"}, kind: kindInt, most: webCount},
		"chunk":         {on: []string{"long_frame"}, kind: kindChunk},
		"fn":            {on: []string{"long_frame"}, kind: kindFunc},
		"char_pos":      {on: []string{"long_frame"}, kind: kindInt, most: 1 << 30},
		"invoker_type": {on: []string{"long_frame"}, kind: kindEnum, values: []string{"classic-script", "event-listener",
			"module-script", "other", "reject-promise", "resolve-promise", "user-callback"}},

		// The page's link (web.go webNetNames): the connection as navigator.connection and navigator.onLine say, on an
		// operation, a page view and a net span; a dropped socket's or a retried request's attempts, a drop's cause, how
		// long the page was hidden or offline in it and its whole length (a net span itself covers at most its last
		// minutes, so its start stays in the window); the requests an operation sent again.
		"net.state":          {on: webNetOn, kind: kindEnum, values: []string{"offline", "online"}},
		"net.type":           {on: webNetOn, kind: kindEnum, values: webNetTypes},
		"net.effective_type": {on: webNetOn, kind: kindEnum, values: []string{"2g", "3g", "4g", "slow-2g"}},
		"net.rtt":            {on: webNetOn, kind: kindInt, most: webMs},
		"net.downlink_kbps":  {on: webNetOn, kind: kindInt, most: 10_000_000},
		"net.save_data":      {on: webNetOn, kind: kindEnum, values: []string{"off", "on"}},
		"attempts":           {on: []string{"net"}, kind: kindInt, most: 10_000},
		"cause":              {on: []string{"net"}, kind: kindEnum, values: []string{"hidden", "offline", "other", "restart"}},
		"hidden_ms":          {on: []string{"net"}, kind: kindInt, most: webWeekMs},
		"offline_ms":         {on: []string{"net"}, kind: kindInt, most: webWeekMs},
		"down_ms":            {on: []string{"net"}, kind: kindInt, most: webWeekMs},
		"retries":            {on: []string{"op"}, kind: kindInt, most: 1000},
		// the layout probe (web/src/lib/rum/layout-probe.ts): its times in microseconds, the page's counts, whether the
		// page has shown the inbox, and seconds since the last route change and since the page loaded
		"layout_us":     {on: []string{"probe"}, kind: kindInt, most: webMs * 1000},
		"style_us":      {on: []string{"probe"}, kind: kindInt, most: webMs * 1000},
		"composer_us":   {on: []string{"probe"}, kind: kindInt, most: webMs * 1000},
		"counts_us":     {on: []string{"probe"}, kind: kindInt, most: webMs * 1000},
		"elements":      {on: []string{"probe"}, kind: kindInt, most: 10_000_000},
		"sheets":        {on: []string{"probe"}, kind: kindInt, most: webCount},
		"rules":         {on: []string{"probe"}, kind: kindInt, most: 10_000_000},
		"has_rules":     {on: []string{"probe"}, kind: kindInt, most: 10_000_000},
		"fonts":         {on: []string{"probe"}, kind: kindInt, most: webCount},
		"fonts_loading": {on: []string{"probe"}, kind: kindInt, most: webCount},
		"animations":    {on: []string{"probe"}, kind: kindInt, most: 10_000_000},
		"inbox":         {on: []string{"probe"}, kind: kindInt, most: 1},
		"since_route_s": {on: []string{"probe"}, kind: kindInt, most: 1 << 30},
		"age_s":         {on: []string{"probe"}, kind: kindInt, most: 1 << 30},
	})
)

// The kinds of web span that carry the connection, its types as NetworkInformation.type names them, and a week in
// milliseconds: the longest a drop or an offline stretch is counted.
var (
	webNetOn    = []string{"op", "page", "net"}
	webNetTypes = []string{"bluetooth", "cellular", "ethernet", "mixed", "none", "other", "unknown", "wifi", "wimax"}
)

const webWeekMs = 7 * 24 * 3600 * 1000

// webAttr is an attribute a web span may carry: the kinds of span that carry it, its kind of value, and an integer's
// largest value. key is how it leaves (listedWeb sets it).
type webAttr struct {
	on     []string
	kind   int
	values []string
	most   int64
	key    key
}

// listedWeb lists each of attrs under "persona.web." and its name.
func listedWeb(attrs map[string]webAttr) map[string]webAttr {
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		a := attrs[name]
		a.key = listed(key{name: webPrefix + name, kind: a.kind, values: a.values})
		attrs[name] = a
	}
	return attrs
}

// A message the hub sends to an Agent (sends.go): the whole send, its phases, and from dispatch to the Agent's first
// token. persona.send.trace is the send's trace id as its send_timing lines on the hub and the node print it (a hash
// of the client's message id, never the id), so a trace and those lines can be joined.
var (
	spanSend       = listedSpan("message.send")
	spanProcessing = listedSpan("message.processing")
	spanAdmission  = listedSpan("message.admission")
	spanPrepare    = listedSpan("message.prepare")
	spanDeliver    = listedSpan("message.deliver")
	spanExecute    = listedSpan("message.execute")

	keySendOutcome = listed(key{name: "persona.send.outcome", kind: kindEnum, values: []string{"failed", "ok", "unfinished"}})
	keySendTrace   = listed(key{name: "persona.send.trace", kind: kindID})

	metricFeedback = listedMetric(metricDef{name: "persona.message.feedback", unit: "ms", kind: "histogram",
		desc: "Time from the hub receiving a message to telling the apps it is Processing (feedback latency)"})
	metricExecution = listedMetric(metricDef{name: "persona.message.execution", unit: "ms", kind: "histogram",
		desc: "Time from the hub receiving a message to the Agent having it (execution latency)"})
)

// The node's part of a send the hub handed it (node.go): from the node receiving it to the Agent's input being
// written (to the node's look at the transcript after typing, for a terminal's Claude: Wrote), under the hub's
// message.send, with each phase on the way as its milliseconds since the node received it.
var (
	spanNode = listedSpan("message.node")

	nodePhaseKeys = listedPhases("persona.node.t.", "checkpoint_waited", "typing_locked", "model_checked",
		"agent_resolved", "profile_selected", "files_selected", "auth_checked", "preflight_done", "lifecycle_locked",
		"catalog_checked", "policy_checked", "context_received", "preparation_joined", "start_attempt_failed", phaseInputWritten,
		phaseConfirmed, phaseUnconfirmed, phaseRuntimeCalled, phaseRuntimeAnswered, "runtime_turn", "runtime_credentials",
		"runtime_worker", "runtime_process", "runtime_session", "runtime_sent")
	// the way the send went in (Via): the assistant's own session (assistantSend), a Codex app-server's turn or queue,
	// the desktop app, an outside Claude's inbox, a runtime, typed into a terminal
	keyNodeRoute = listed(key{name: "persona.node.route", kind: kindEnum,
		values: []string{"assistant", "codex_app", "desktop_app", "outside", "runtime", "terminal"}})
)

// A manager's pulls of its nodes' spans (devices' node_spans.go), by what each got: spans (ok), none (empty), the node
// saying no (refused) or no answer (error). A manager that pulls and gets nothing can be told from one whose pulls fail.
var (
	keyRelayOutcome = listed(key{name: "persona.relay.outcome", kind: kindEnum, values: []string{"empty", "error", "ok", "refused"}})

	metricRelayPulls = listedMetric(metricDef{name: "persona.relay.pulls", unit: "{pull}", kind: "counter",
		desc: "A manager's pulls of its nodes' spans, by what each pull got", keys: []key{keyRelayOutcome}})
)

// A node's spans its manager pulls (nodespans.go) carry which of the user's computers they came from as a keyed hash
// of its machine id (NodeMachine): one computer's spans can be told from another's, and none is named.
var keyNodeMachine = listed(key{name: "persona.node.machine", kind: kindID})

// listedPhases lists prefix+phase, an integer, for each phase: its key's name by phase.
func listedPhases(prefix string, phases ...string) map[string]string {
	names := map[string]string{}
	for _, phase := range phases {
		names[phase] = listed(key{name: prefix + phase, kind: kindInt}).name
	}
	return names
}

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

	// A session items read's request span only (ItemsRead): which read it is and how the hub's cache answered it.
	keyItemsRead = listed(key{name: "persona.items.read", kind: kindEnum, values: []string{"after", "before",
		"before_clear", "fold_range", "latest", "navigation", "strict", "user_inputs"}})
	keyItemsCache = listed(key{name: "persona.items.cache", kind: kindEnum, values: []string{"absent", "assistant",
		"hit", "images", "not_cacheable", "range", "rev", "stale"}})

	trafficKeys = []key{keyRoute, keyStatus, keyPlatform, keyEvent, keyAction}
	busKeys     = []key{keyBusDirection, keyBusKind, keyBusName}

	metricRequests = listedMetric(metricDef{name: "persona.hub.requests", unit: "{request}", kind: "counter",
		desc: "Requests, socket frames and pushes the hub handled (its per-minute traffic totals)", keys: trafficKeys})
	metricBodySize = listedMetric(metricDef{name: "persona.hub.body.size", unit: "By", kind: "counter",
		desc: "Body bytes of those requests, frames and pushes", keys: trafficKeys})
	metricTime = listedMetric(metricDef{name: "persona.hub.request.time", unit: "ms", kind: "counter",
		desc: "Time spent on them, summed: divided by persona.hub.requests it is the mean", keys: trafficKeys})
	metricBusFrames = listedMetric(metricDef{name: "persona.hub.bus.frames", unit: "{frame}", kind: "counter",
		desc: "Frames on the bus between the hub and its managers", keys: busKeys})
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
	// The web app's spans (service.name persona-web) are named by their kind: a page view by its page, an operation by
	// its name, a request by its method and route, a long frame as such, a span of the page's link by one of its names.
	b.WriteString("\n[web spans]\n")
	b.WriteString("http <METHOD> <route>\nlong_frame long_frame\n")
	for _, name := range webNetNames {
		b.WriteString("net " + name + "\n")
	}
	b.WriteString("op <op>\npage <page>\n")
	return b.String()
}

func keyLine(k key) string {
	line := fmt.Sprintf("%s %s", k.name, kindNames[k.kind])
	if k.kind == kindEnum {
		line += " " + strings.Join(k.values, "|")
	}
	return line + "\n"
}
