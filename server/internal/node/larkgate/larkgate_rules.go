package larkgate

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
)

func LarkGateRules() larkgateport.Gate { return larkgateport.Get(NodeModules()) }

// LarkDecision is the gate's call on one call: its command gate's rules (the user's first, the hub put them there),
// or for a lark-cli command the configured rules and then the lark module's CLI risk/method rules (a rule for one:
// `{"method":"CLI","path":"im/+messages-send","action":"allow"}`).
func LarkDecision(cfg proto.AssistantLark, c LarkCall) string {
	if c.CLI {
		if action, ok := MatchLark(cfg.Rules, c); ok {
			return action
		}
		if r := LarkGateRules(); r != nil && r.CLIRead(c.Method, c.Risk) {
			return "allow"
		}
		return "confirm"
	}
	if c.Gate < 0 || c.Gate >= len(cfg.Gates) {
		return "confirm"
	}
	g := cfg.Gates[c.Gate]
	route := larkgateport.ForRoute(c.Method, c.Path, g.Rules)
	if !c.OpaqueBody && c.FileBody && g.Auth == nil {
		return route.DecideSnapshot(c.MatchesRuleBody, func(want map[string]any) bool {
			return FileBodyTriggersDeny(want, c)
		})
	}
	read := LarkGateRead(g, c)
	if c.OpaqueBody || HasAmbiguousOrOpaqueRuleBody(g, c) {
		return route.Decide(read, read && LarkDeletionCall(c), nil)
	}
	return route.Decide(read, read && LarkDeletionCall(c), c.MatchesRuleBody)
}

func (c LarkCall) MatchesRuleBody(want map[string]any) bool {
	return BodyMatches(want, c.Body)
}

func FileBodyTriggersDeny(want map[string]any, c LarkCall) bool {
	if c.FileBodyAmbiguous {
		return true
	}
	if c.FileBodyTruncated || strings.TrimSpace(c.Body) == "" ||
		strings.HasPrefix(c.Body, "（") || strings.HasPrefix(c.Body, "-d ") {
		return false
	}
	v, ok := DecodeGateJSON([]byte(c.Body))
	if !ok {
		return true
	}
	obj, isObj := v.(map[string]any)
	if !isObj {
		return true
	}
	return HasCaseVariantRuleKey(want, obj)
}

// LarkRead: a call that only reads (lark-cli's own read risk via the lark module, or an HTTP GET / HEAD).
func LarkRead(c LarkCall) bool {
	if c.CLI {
		r := LarkGateRules()
		return r != nil && r.CLIRead(c.Method, c.Risk)
	}
	return c.LocalQuery || c.Method == "GET" || c.Method == "HEAD"
}

// Agent API's NOT_READ_ONLY_GET_ROUTES are shared with the manager's ledger
// through proto.AgentAPIWriteGET. Ordinary GET/HEAD routes remain card-free.
func LarkGateRead(g proto.CommandGate, c LarkCall) bool {
	if LarkRead(c) && (c.Method == http.MethodGet || c.Method == http.MethodHead) {
		if _, ok := GateAgentToken(g); ok && proto.AgentAPIWriteGET(c.Method, c.Path) {
			return false
		}
	}
	return LarkRead(c)
}

func LarkCallRead(gates []proto.CommandGate, c LarkCall) bool {
	if !c.CLI && c.Gate >= 0 && c.Gate < len(gates) {
		return LarkGateRead(gates[c.Gate], c)
	}
	return LarkRead(c)
}

// MatchLark is the action of the first rule that matches the call.
func MatchLark(rules []proto.LarkRule, c LarkCall) (string, bool) {
	r, ok := FirstLark(rules, c)
	return r.Action, ok
}

func FirstLarkForGate(g proto.CommandGate, c LarkCall) (proto.LarkRule, bool) {
	route := larkgateport.ForRoute(c.Method, c.Path, g.Rules)
	if c.OpaqueBody || HasAmbiguousOrOpaqueRuleBody(g, c) {
		return route.First(nil)
	}
	return route.First(c.MatchesRuleBody)
}

func FirstLark(rules []proto.LarkRule, c LarkCall) (proto.LarkRule, bool) {
	return larkgateport.ForRoute(c.Method, c.Path, rules).First(c.MatchesRuleBody)
}

// HasAmbiguousOrOpaqueRuleBody reports whether c carries a non-empty body on a route with body-scoped rules
// that either cannot be decoded unambiguously (duplicate/case-folded keys, depth limit, invalid UTF-8, non-object)
// or uses a case-variant top-level key (e.g. "RECEIVE_ID" for a rule on "receive_id") that case-insensitive
// upstreams (such as Go's encoding/json) can still bind to the restricted field.
func HasAmbiguousOrOpaqueRuleBody(g proto.CommandGate, c LarkCall) bool {
	if c.FileBody || c.DataInQuery || strings.TrimSpace(c.Body) == "" {
		return false
	}
	route := larkgateport.ForRoute(c.Method, c.Path, g.Rules)
	if !route.HasBodyRule(nil) {
		return false
	}
	v, ok := DecodeGateJSON([]byte(c.Body))
	if !ok {
		return g.Auth == nil || c.BodyLiteral || !strings.Contains(c.Body, "$")
	}
	obj, isObj := v.(map[string]any)
	if !isObj {
		return g.Auth == nil || c.BodyLiteral || !strings.Contains(c.Body, "$")
	}
	return route.HasBodyRule(func(want map[string]any) bool {
		return HasCaseVariantRuleKey(want, obj)
	})
}

// HasCaseVariantRuleKey reports whether got contains a key that matches a required key in want case-insensitively
// without exact case equality, recursively across nested objects and arrays.
func HasCaseVariantRuleKey(want, got any) bool {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for wk, wv := range w {
			if gv, exact := g[wk]; exact {
				if HasCaseVariantRuleKey(wv, gv) {
					return true
				}
				continue
			}
			for gk := range g {
				if strings.EqualFold(gk, wk) {
					return true
				}
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok {
			return false
		}
		for i := 0; i < len(w) && i < len(g); i++ {
			if HasCaseVariantRuleKey(w[i], g[i]) {
				return true
			}
		}
	}
	return false
}

func BodyMatches(want map[string]any, body string) bool {
	if len(want) == 0 {
		return true
	}
	v, ok := DecodeGateJSON([]byte(body))
	if !ok {
		return false
	}
	got, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k, w := range want {
		gv, exists := got[k]
		if !exists || !GateRuleValueEqual(w, gv) {
			return false
		}
	}
	return true
}

func NormalizeRuleJSONValue(v any) (any, bool) {
	switch x := v.(type) {
	case nil, bool, string, json.Number:
		return x, true
	case int:
		return json.Number(strconv.Itoa(x)), true
	case int64:
		return json.Number(strconv.FormatInt(x, 10)), true
	case uint64:
		return json.Number(strconv.FormatUint(x, 10)), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		return json.Number(strconv.FormatFloat(x, 'f', -1, 64)), true
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			nv, ok := NormalizeRuleJSONValue(elem)
			if !ok {
				return nil, false
			}
			out[i] = nv
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, elem := range x {
			nv, ok := NormalizeRuleJSONValue(elem)
			if !ok {
				return nil, false
			}
			out[k] = nv
		}
		return out, true
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		return DecodeGateJSON(b)
	}
}

func GateRuleValueEqual(want, got any) bool {
	nw, ok := NormalizeRuleJSONValue(want)
	return ok && GateJSONEqual(nw, got)
}

// LarkPattern: the call's route with its ids blanked, what "Always allow for this session" remembers.
func LarkPattern(c LarkCall) string {
	segs := strings.Split(strings.Trim(c.Path, "/"), "/")
	for i, s := range segs {
		if strings.ContainsAny(s, "0123456789") || len(s) > 24 {
			segs[i] = "*"
		}
	}
	return c.Method + " /" + strings.Join(segs, "/")
}

// GenericGateActions holds generic HTTP deletion and outbound action patterns shared by all proto.CommandGates.
// lark-cli patterns come from the lark module via larkgateport, but the OpenAPI IM route stays in core because
// non-CLI extension gates must still require confirmation when the lark module is excluded or switched off.
var GenericGateActions = []struct {
	re       *lazyre.Regexp
	what     string
	boundary int
}{
	{lazyre.New(`^DELETE `), "删除", larkgateport.BoundaryDeletion},
	{lazyre.New(`^(?:GET|HEAD|POST|PUT|PATCH|OPTIONS) /.*(?:delete|remove|trash|recall)`), "删除", larkgateport.BoundaryDeletion},
	{lazyre.New(`^(POST|PUT|PATCH) /(?:open-apis/)?im/(?:v[0-9]+/)?(?:messages|batch_messages|threads)(?:/|$)`), "发消息", larkgateport.BoundaryOutbound},
	{lazyre.New(`^POST /(?:conversations/[^/]+/messages/[^/]+/replies|messages/[^/]+/replies)(?:/|$)`), "回复消息", larkgateport.BoundaryOutbound},
	{lazyre.New(`^POST /(?:conversations/[^/]+/(?:messages|files|images)|messages/[^/]+/(?:reply|forward|recall|reactions))`), "发消息", larkgateport.BoundaryOutbound},
	{lazyre.New(`^(POST|PUT|PATCH) /.*(?:comments|replies)(?:/|$)`), "发表评论", larkgateport.BoundaryOutbound},
	{lazyre.New(`^POST /.*(?:mail|mailboxes).*/(?:send|reply|forward)$`), "发邮件", larkgateport.BoundaryOutbound},
}

func ClassifyGateAction(method, path string) (string, int) {
	target := method + " " + path
	for _, a := range GenericGateActions[:2] {
		if a.re.MatchString(target) {
			return a.what, a.boundary
		}
	}
	if r := LarkGateRules(); r != nil {
		if what, boundary, ok := r.ClassifyAction(method, path); ok {
			return what, boundary
		}
	}
	for _, a := range GenericGateActions[2:] {
		if a.re.MatchString(target) {
			return a.what, a.boundary
		}
	}
	return "", larkgateport.BoundaryOrdinary
}

type gateCurlMethodInfo struct {
	posMethod        string
	posDynamic       bool
	explicitOverride string
	overrideDynamic  bool
	hasGetFlag       bool
	hasBodyUpload    bool
	forcePost        bool
}

func scanGateCurlMethodFlags(args []string) gateCurlMethodInfo {
	var info gateCurlMethodInfo
	if len(args) == 0 {
		return info
	}
	start := 0
	if !strings.HasPrefix(args[0], "-") {
		info.posMethod = strings.ToUpper(args[0])
		info.posDynamic = strings.ContainsAny(args[0], "$`")
		start = 1
		if start < len(args) && !strings.HasPrefix(args[start], "-") {
			start++
		}
		if start < len(args) && (strings.HasPrefix(args[start], "{") || strings.HasPrefix(args[start], "[") || strings.HasPrefix(args[start], "@")) {
			start++
		}
	}
	setOverride := func(val string) {
		if val == "" || strings.ContainsAny(val, "$`") {
			info.overrideDynamic = true
			return
		}
		info.explicitOverride = strings.ToUpper(val)
	}
	rest := args[start:]
	for i := 0; i < len(rest); i++ {
		f := rest[i]
		if f == "--" {
			break
		}
		if f == "-X" || f == "--request" {
			if i+1 < len(rest) {
				i++
				setOverride(rest[i])
			} else {
				info.overrideDynamic = true
			}
			continue
		}
		if val, ok := strings.CutPrefix(f, "--request="); ok {
			setOverride(val)
			continue
		}
		if strings.HasPrefix(f, "-X") && len(f) > 2 {
			setOverride(f[2:])
			continue
		}
		if f == "-G" || f == "--get" {
			info.hasGetFlag = true
			continue
		}
		name, _, inline := strings.Cut(f, "=")
		switch name {
		case "-d", "--data", "--data-raw", "--data-urlencode", "--data-binary", "--data-ascii":
			info.hasBodyUpload = true
			if !inline && i+1 < len(rest) {
				i++
			}
			continue
		case "--json", "-F", "--form", "--form-string", "--upload", "--upload-file", "-T":
			info.hasBodyUpload = true
			info.forcePost = true
			if !inline && i+1 < len(rest) {
				i++
			}
			continue
		}
		if !strings.HasPrefix(f, "--") && len(f) > 2 {
			if strings.HasPrefix(f, "-d") {
				info.hasBodyUpload = true
				continue
			}
			if strings.HasPrefix(f, "-T") || strings.HasPrefix(f, "-F") {
				info.hasBodyUpload = true
				info.forcePost = true
				continue
			}
			consumed := false
			for j := 1; j < len(f); j++ {
				switch f[j] {
				case 'G':
					info.hasGetFlag = true
				case 'X':
					if j+1 < len(f) {
						setOverride(f[j+1:])
					} else if i+1 < len(rest) {
						i++
						setOverride(rest[i])
					} else {
						info.overrideDynamic = true
					}
					consumed = true
				case 'd':
					info.hasBodyUpload = true
					if j+1 == len(f) && i+1 < len(rest) {
						i++
					}
					consumed = true
				case 'T', 'F':
					info.hasBodyUpload = true
					info.forcePost = true
					if j+1 == len(f) && i+1 < len(rest) {
						i++
					}
					consumed = true
				case 'o', 'm', 'H':
					if j+1 == len(f) && i+1 < len(rest) {
						i++
					}
					consumed = true
				}
				if consumed {
					break
				}
			}
			if consumed {
				continue
			}
		}
		if takes, known := GateCurlFlags[name]; known && takes && !inline && i+1 < len(rest) {
			i++
		}
	}
	return info
}

// effectiveGateRawMethod derives the effective HTTP method of a raw gated
// invocation when ParseGateCall rejected the route, honoring -X/--request
// overrides and body-upload flags (-d/--data/--data-raw/--data-urlencode/--json/
// -F/--form/--form-string/--upload) without -G/--get (or always for --json/-F/--form/--upload).
func effectiveGateRawMethod(args []string) string {
	if len(args) == 0 {
		return ""
	}
	info := scanGateCurlMethodFlags(args)
	effective := info.posMethod
	if info.posDynamic {
		effective = http.MethodPost
	}
	if info.explicitOverride != "" {
		effective = info.explicitOverride
	}
	if info.overrideDynamic {
		effective = http.MethodPost
	}
	if (info.forcePost || info.hasBodyUpload && !info.hasGetFlag) &&
		(info.explicitOverride == "" && !info.overrideDynamic || effective == http.MethodGet || effective == http.MethodHead) {
		effective = http.MethodPost
	}
	return effective
}

// gateRawRouteSuspectsOutbound is the fail-closed net for a gate route the strict parser rejects (dot segments,
// encoded separators or other ambiguous encoding) or that decodes to a case variant the canonical table misses. It
// best-effort unescapes (repeatedly, to see through double encoding) and cleans the route, then asks the outbound
// taxonomy case-insensitively. Because the route was already rejected as ambiguous, a loose write-plus-keyword check
// is enough to keep Full access from auto-approving it; it only answers yes for write methods carrying an
// outward-message keyword, so a rejected read route keeps the ordinary unknown-command flow.
func gateRawRouteSuspectsOutbound(method, rawRoute string) bool {
	route := rawRoute
	if i := strings.IndexAny(route, "?#"); i >= 0 {
		route = route[:i]
	}
	for range 3 {
		decoded, err := url.PathUnescape(route)
		if err != nil || decoded == route {
			break
		}
		route = decoded
	}
	cleaned := path.Clean(route)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	upper := strings.ToUpper(method)
	if _, boundary := ClassifyGateAction(upper, strings.ToLower(cleaned)); boundary == larkgateport.BoundaryOutbound {
		return true
	}
	if !slices.Contains([]string{http.MethodPost, http.MethodPut, http.MethodPatch}, upper) {
		return false
	}
	// Loose keyword net on both the cleaned and the un-cleaned decoded spelling: a traversal may collapse the
	// conversation segment away (c1/.. -> /conversations) while still naming a messages/send/comment action.
	return LarkLooseOutboundKeyword.MatchString(strings.ToLower(cleaned)) ||
		LarkLooseOutboundKeyword.MatchString(strings.ToLower(route))
}

// LarkLooseOutboundKeyword is the broad segment keyword net used only for an already-rejected ambiguous write
// route, where failing closed (a card) is the safe direction.
var LarkLooseOutboundKeyword = lazyre.New(`/(?:messages?|batch_messages|threads|comments?|replies?|send|reply|forward|urgent)(?:/|$)`)

func LarkDeletionCall(c LarkCall) bool {
	_, boundary := ClassifyGateAction(c.Method, c.Path) // the lark module's rules live in modules/lark/larkgate now
	return boundary == larkgateport.BoundaryDeletion
}

// LarkSummary is the phone card's text: what each write does, then its method, path and body.
func LarkSummary(gates []proto.CommandGate, calls []LarkCall) string {
	return LarkSummaryWithContext(gates, calls, nil, i18n.Default)
}

// LarkSummaryWithContext renders clean human-readable summaries for unambiguous message sends/replies (with
// resolved conversation/reply context when available, or target id fallback otherwise). Ambiguous, dynamic,
// query-bearing, extra-field, or non-message calls keep the full method/path/body summary.
func LarkSummaryWithContext(gates []proto.CommandGate, calls []LarkCall, contexts []LarkCardContext, lang i18n.Lang) string {
	var b strings.Builder
	for i, c := range calls {
		if i > 0 {
			b.WriteString("\n\n")
		}
		what := "写操作"
		if LarkCallRead(gates, c) {
			what = "读操作"
		}
		if action, _ := ClassifyGateAction(c.Method, c.Path); action != "" {
			what = action
		}
		if c.Gate >= 0 && c.Gate < len(gates) {
			for _, a := range gates[c.Gate].Actions {
				if re, err := regexp.Compile(a.Pattern); err == nil && re.MatchString(c.Method+" "+c.Path) {
					what = a.What
					break
				}
			}
		}
		if c.CLI {
			if r := LarkGateRules(); r != nil {
				b.WriteString(r.CLISummary(c.Method, c.Path, c.Risk, c.Args, what))
				continue
			}
			b.WriteString("lark-cli " + c.Method + " " + c.Path)
			continue
		}
		if i < len(contexts) {
			if summary, ok := LarkMessageSummary(gates, c, contexts[i], lang); ok {
				b.WriteString(summary)
				continue
			}
		}
		b.WriteString("以你的身份在" + CallTitle(gates, c) + "上" + what + "\n" + c.Method + " " + c.Path)
		if c.Query != "" {
			b.WriteString("?" + c.Query)
		}
		if body := PrettyBody(c.Body); body != "" {
			b.WriteString("\n" + body)
		}
	}
	return b.String()
}

func PrettyBody(body string) string {
	if v, ok := DecodeGateJSON([]byte(body)); ok {
		if b, err := json.MarshalIndent(v, "", "  "); err == nil {
			body = string(b)
		}
	}
	if r := []rune(body); len(r) > 2000 {
		body = string(r[:2000]) + "…"
	}
	return body
}

// LarkBypassSafe uses the same action classification as the card. Unknown CLI risk is not an ordinary write.
func LarkBypassSafe(c LarkCall) bool {
	if c.LocalQuery {
		return !c.Unverified
	}
	if c.CLI {
		r := LarkGateRules()
		if r == nil {
			return false
		}
		if c.Method == "CLI" {
			// Only the scoped output exception makes a download safe to run in bypass mode.
			if c.IsCLIResourceDownload() && !c.CliRead() {
				return false
			}
			return r.CLIBypassSafe(c.Path, c.Risk, c.Args)
		}
	}
	if _, boundary := ClassifyGateAction(c.Method, c.Path); boundary != larkgateport.BoundaryOrdinary {
		return false
	}
	return HttpMethod.MatchString(c.Method) && !strings.Contains(c.Path, "$")
}

// LarkCallCanBypass honors specific extension write confirmation rules even in bypass mode,
// failing closed when an opaque or ambiguous body could hide a body-scoped restriction (#23694).
func LarkCallCanBypass(gates []proto.CommandGate, c LarkCall) bool {
	if !LarkBypassSafe(c) {
		return false
	}
	if c.CLI || c.Gate < 0 || c.Gate >= len(gates) || LarkCallRead(gates, c) {
		return true
	}
	g := gates[c.Gate]
	route := larkgateport.ForRoute(c.Method, c.Path, g.Rules)
	if c.OpaqueBody || HasAmbiguousOrOpaqueRuleBody(g, c) || (c.FileBody && g.Auth == nil) {
		return route.CanBypass(nil)
	}
	return route.CanBypass(c.MatchesRuleBody)
}

// LarkCallOutwardWrite reports whether c is a gated connector write acting as the owner
// (not a read-only call and not an explicit lark-cli --as bot call).
func LarkCallOutwardWrite(gates []proto.CommandGate, c LarkCall) bool {
	if c.downloadLocal || LarkCallRead(gates, c) {
		return false
	}
	if c.CLI && c.Method == "CLI" {
		if r := LarkGateRules(); r != nil && r.CLIBotActor(c.Args) {
			return false
		}
	}
	return true
}

// WholeCommandOutwardWrite conservatively routes a complex-command card to the owner when it could
// write on their behalf. Its display risk is calculated separately.
func WholeCommandOutwardWrite(gates []proto.CommandGate, v LarkVerdict, write bool, title string) bool {
	if title == "" || WholeCommandReads(gates, v, write) {
		return false
	}
	if write || len(v.Calls) == 0 || v.Unknown || v.Dynamic || v.Unparsed {
		return true
	}
	return slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return LarkCallOutwardWrite(gates, c) })
}
