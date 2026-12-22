package ai

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	messagesEffortCompatTTL   = time.Hour
	messagesEffortCompatLimit = 128
)

// MessagesLowestEffort returns the weakest valid Messages output_config.effort level present in efforts,
// or "" when none of low/medium/high/xhigh/max is listed.
func MessagesLowestEffort(efforts []string) string {
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		for _, candidate := range efforts {
			if strings.EqualFold(strings.TrimSpace(candidate), level) {
				return level
			}
		}
	}
	return ""
}

func containsEffortFold(efforts []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, candidate := range efforts {
		if strings.EqualFold(strings.TrimSpace(candidate), target) {
			return true
		}
	}
	return false
}

// messagesEffortForRequest resolves the Messages effort for one call, combining Request.DisableThinking with
// the model's declared capabilities (ModelNoEffort / ModelEfforts).
//
// Thinking-off is the protocol's thinking.type=disabled (or a Claude model's own fallback, encodeReasoningEffort)
// whatever levels the catalog lists: a catalog's levels are the ones Claude Code offers (low..max), which never
// include off, so a list without off says nothing about whether the model can stop thinking, and a thinking level in
// its place (output_config.effort=low) leaves a model that ignores effort thinking until max_tokens. Only
// ModelNoEffort omits it, until a reply has spent its whole budget on thinking (Request.thoughtThrough). A gateway that
// rejects the off value for a model gets its lowest declared level instead (messagesOffFallback, after the HTTP 400
// that Client.messages remembers).
func messagesEffortForRequest(cfg Config, r Request) string {
	effort := strings.TrimSpace(effortForRequest(cfg, r))
	if effort == "" || (cfg.ModelNoEffort && !r.thoughtThrough) {
		return ""
	}
	if ChatNoThinking(effort) {
		return "off"
	}
	if len(cfg.ModelEfforts) > 0 && !containsEffortFold(cfg.ModelEfforts, effort) {
		return ""
	}
	return strings.ToLower(effort)
}

// messagesOffFallback is the level to ask for once a gateway has rejected thinking-off for cfg's model: the weakest
// level the catalog declares, or "" when it declares none (the request then goes without thinking/output_config).
func messagesOffFallback(cfg Config) string {
	if cfg.ModelNoEffort {
		return ""
	}
	return MessagesLowestEffort(cfg.ModelEfforts)
}

// normalizeMessagesEffortKey collapses off/none/disabled to one key so all spellings of "off" share a cache entry.
func normalizeMessagesEffortKey(effort string) string {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	if ChatNoThinking(normalized) {
		return "off"
	}
	return normalized
}

// messagesEffortCompatibility separates a gateway that rejects thinking/output_config as a whole field from one
// that rejects only a specific effort value (such as "off" / "none").
type messagesEffortCompatibility struct {
	allUntil time.Time
	efforts  map[string]time.Time
}

func (e *messagesEffortCompatibility) latestUntil() time.Time {
	latest := e.allUntil
	for _, until := range e.efforts {
		if until.After(latest) {
			latest = until
		}
	}
	return latest
}

func (e *messagesEffortCompatibility) prune(current time.Time) bool {
	for k, until := range e.efforts {
		if !until.After(current) {
			delete(e.efforts, k)
		}
	}
	return e.allUntil.After(current) || len(e.efforts) > 0
}

type messagesEffortCache struct {
	mu      sync.Mutex
	entries map[string]*messagesEffortCompatibility
}

var processMessagesEffortCache messagesEffortCache

func messagesEffortCacheKey(baseURL, key, model, viaMachine string) string {
	return gateKeyFor("messages", apiEndpoint(baseURL, "messages"), key) + "\x00" + viaMachine + "\x00" + normalizeGateModel(model)
}

func (c *messagesEffortCache) omitMessagesEffort(key, effort string) bool {
	effortKey := normalizeMessagesEffortKey(effort)
	if effortKey == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return false
	}
	current := now()
	if !entry.prune(current) {
		delete(c.entries, key)
		return false
	}
	if entry.allUntil.After(current) {
		return true
	}
	if until, ok := entry.efforts[effortKey]; ok && until.After(current) {
		return true
	}
	return false
}

func (c *messagesEffortCache) rememberMessagesEffortRejection(key, effort string, allEfforts bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*messagesEffortCompatibility{}
	}
	current := now()
	for id, entry := range c.entries {
		if !entry.prune(current) {
			delete(c.entries, id)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= messagesEffortCompatLimit {
		oldestID, oldest := "", current
		for id, entry := range c.entries {
			latest := entry.latestUntil()
			if oldestID == "" || latest.Before(oldest) {
				oldestID, oldest = id, latest
			}
		}
		delete(c.entries, oldestID)
	}
	entry := c.entries[key]
	if entry == nil {
		entry = &messagesEffortCompatibility{}
		c.entries[key] = entry
	}
	until := current.Add(messagesEffortCompatTTL)
	if allEfforts {
		entry.allUntil = until
		return
	}
	effortKey := normalizeMessagesEffortKey(effort)
	if effortKey == "" {
		entry.allUntil = until
		return
	}
	if entry.efforts == nil {
		entry.efforts = map[string]time.Time{}
	}
	entry.efforts[effortKey] = until
}

// OmitMessagesEffort reports whether this Messages connection/model already rejected thinking or output_config
// for the requested effort recently.
func OmitMessagesEffort(baseURL, key, model, viaMachine, effort string) bool {
	return processMessagesEffortCache.omitMessagesEffort(messagesEffortCacheKey(baseURL, key, model, viaMachine), effort)
}

// RememberMessagesEffortRejection caches a Messages gateway's explicit rejection of thinking or output_config
// for subsequent calls and probes. When allEfforts is false, only the rejected effort (e.g. "off") is suppressed.
func RememberMessagesEffortRejection(baseURL, key, model, viaMachine, effort string, allEfforts bool) {
	processMessagesEffortCache.rememberMessagesEffortRejection(messagesEffortCacheKey(baseURL, key, model, viaMachine), effort, allEfforts)
}

type messagesDetailItem struct {
	Loc  []any  `json:"loc"`
	Msg  string `json:"msg"`
	Type string `json:"type"`
}

type messagesErrorObject struct {
	Error   json.RawMessage `json:"error"`
	Code    json.RawMessage `json:"code"`
	Param   json.RawMessage `json:"param"`
	Message json.RawMessage `json:"message"`
	Detail  json.RawMessage `json:"detail"`
}

type extractedMessagesError struct {
	code              string
	param             string
	hasRecognizedCode bool
	hasCeiling        bool
	specificMessages  []string
	detailStrings     []string
	errorStrings      []string
	details           []messagesDetailItem
}

func (e *extractedMessagesError) collectObject(raw json.RawMessage, depth int) {
	if depth > 2 || len(raw) == 0 || string(raw) == "null" {
		return
	}
	var obj messagesErrorObject
	if json.Unmarshal(raw, &obj) != nil {
		return
	}
	if c := decodeErrorCode(obj.Code); c != "" {
		e.code = c
		if _, recognized := failureKindForCode(c); recognized {
			e.hasRecognizedCode = true
		}
		if _, limited := limitReasonForCode(c, ""); limited {
			e.hasRecognizedCode = true
		}
		if chatReasoningCeilingCode(c) {
			e.hasCeiling = true
		}
	}
	if p := decodeErrorString(obj.Param); p != "" {
		e.param = p
	}
	topMsg := decodeErrorString(obj.Message)

	// Recurse into nested error first so deeper explicit messages have higher priority than outer ones.
	if len(obj.Error) > 0 && string(obj.Error) != "null" {
		if errText := decodeErrorString(obj.Error); errText != "" {
			e.errorStrings = append(e.errorStrings, errText)
		} else {
			e.collectObject(obj.Error, depth+1)
		}
	}
	if len(obj.Detail) > 0 && string(obj.Detail) != "null" {
		var items []messagesDetailItem
		if json.Unmarshal(obj.Detail, &items) == nil {
			e.details = append(e.details, items...)
		} else if detailText := decodeErrorString(obj.Detail); detailText != "" {
			e.detailStrings = append(e.detailStrings, detailText)
		} else {
			e.collectObject(obj.Detail, depth+1)
		}
	}
	if topMsg != "" {
		e.specificMessages = append(e.specificMessages, topMsg)
	}
}

func (e *extractedMessagesError) candidates() []string {
	seen := make(map[string]bool, len(e.specificMessages)+len(e.detailStrings)+len(e.errorStrings))
	out := make([]string, 0, len(e.specificMessages)+len(e.detailStrings)+len(e.errorStrings))
	for _, group := range [][]string{e.specificMessages, e.detailStrings, e.errorStrings} {
		for _, msg := range group {
			if msg == "" || seen[msg] {
				continue
			}
			seen[msg] = true
			out = append(out, msg)
		}
	}
	return out
}

// MessagesRejectsEffort inspects an HTTP 400 body from a Messages request carrying thinking or output_config and
// reports whether the gateway rejected thinking/output_config/reasoning/effort (and whether the whole field was
// rejected, as opposed to a single unsupported effort value). Recognized error codes, policy ceilings, and
// unrelated 400s (such as prompt-too-long or other fields) always return (false, false).
func MessagesRejectsEffort(raw []byte) (rejected, allEfforts bool) {
	if HasRecognizedErrorCode(raw) {
		return false, false
	}
	var probe messagesErrorObject
	if json.Unmarshal(raw, &probe) != nil {
		text := string(raw)
		if isUnrelatedMessages400(strings.ToLower(text), "") {
			return false, false
		}
		if messagesEffortFieldError(text, "") {
			return true, true
		}
		if messagesEffortValueError(text, "") {
			return true, false
		}
		return false, false
	}

	var parsed extractedMessagesError
	parsed.collectObject(raw, 0)
	code, param := parsed.code, parsed.param
	candidates := parsed.candidates()

	if parsed.hasRecognizedCode || parsed.hasCeiling {
		return false, false
	}
	for _, msg := range candidates {
		if isUnrelatedMessages400(strings.ToLower(msg), param) {
			return false, false
		}
	}
	for _, detail := range parsed.details {
		if strings.Contains(strings.ToLower(detail.Msg), "reasoning_effort_above_ceiling") {
			return false, false
		}
	}

	for _, detail := range parsed.details {
		if detailLocHasBudgetTokens(detail.Loc) {
			continue
		}
		for _, part := range detail.Loc {
			name, ok := part.(string)
			if !ok || !isMessagesEffortParam(name) {
				continue
			}
			if isUnrelatedMessages400(strings.ToLower(detail.Msg), name) {
				return false, false
			}
			detailType := strings.ToLower(strings.TrimSpace(detail.Type))
			switch detailType {
			case "extra_forbidden", "value_error.extra":
				return true, true
			case "literal_error", "enum", "value_error.const":
				return true, false
			default:
				if strings.HasPrefix(detailType, "type_error.enum") {
					return true, false
				}
			}
			if messagesEffortFieldError(detail.Msg, name) {
				return true, true
			}
			if messagesEffortValueError(detail.Msg, name) {
				return true, false
			}
		}
	}

	if param != "" && !isMessagesEffortParam(param) {
		return false, false
	}
	if chatReasoningValueCode(code) {
		if isMessagesEffortParam(param) {
			return true, false
		}
		for _, msg := range candidates {
			if messagesEffortValueError(msg, param) {
				return true, false
			}
		}
		return false, false
	}
	for _, msg := range candidates {
		if messagesEffortFieldError(msg, param) {
			return true, true
		}
		if messagesEffortValueError(msg, param) {
			return true, false
		}
	}
	return false, false
}

func detailLocHasBudgetTokens(loc []any) bool {
	for _, part := range loc {
		if name, ok := part.(string); ok && strings.EqualFold(strings.TrimSpace(name), "budget_tokens") {
			return true
		}
	}
	return false
}

var messagesMissingModelWords = lazyre.New(`(?i)\b(?:invalid|unknown)\s+model\b|\bmodel_not_found\b|\bknows\s+no\s+model\b|\bno\s+such\s+model\b|\bmodel(?:\s+['"]?[a-z0-9_.:/@-]+['"]?)?\s+(?:not\s+found|does\s+not\s+exist|not\s+exist|is\s+invalid|is\s+unknown|is\s+unavailable|is\s+not\s+available)\b`)

func isUnrelatedMessages400(lower, param string) bool {
	if strings.Contains(lower, "reasoning_effort_above_ceiling") {
		return true
	}
	if contextFailureWords.MatchString(lower) {
		return true
	}
	if messagesMissingModelWords.MatchString(lower) {
		return true
	}
	for _, marker := range []string{
		"when thinking is enabled",
		"when extended thinking is enabled",
		"while thinking is enabled",
		"while extended thinking is enabled",
		"with thinking enabled",
		"tool_choice",
		"budget_tokens",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if !isMessagesEffortParam(param) {
		for _, marker := range []string{
			"invalid max_tokens",
			"invalid image",
			"invalid temperature",
			"invalid top_p",
			"invalid top_k",
			"invalid messages",
			"invalid role",
			"invalid content",
			"invalid system",
			"invalid tool",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	return false
}

func isMessagesEffortParam(param string) bool {
	p := strings.ToLower(strings.TrimSpace(param))
	switch p {
	case "thinking", "output_config", "reasoning", "reasoning_effort", "effort":
		return true
	}
	return strings.HasPrefix(p, "thinking.") || strings.HasPrefix(p, "output_config.") || strings.HasPrefix(p, "reasoning.")
}

func isIdentByte(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-'
}

func isCompoundIdentByte(r rune) bool {
	return isIdentByte(r) || r == '/' || r == ':' || r == '.'
}

func splitLowerCompoundTokens(lower string) []string {
	return strings.FieldsFunc(lower, func(r rune) bool { return !isCompoundIdentByte(r) })
}

func isMessagesEffortToken(tok string) bool {
	tok = strings.Trim(tok, ".:")
	switch tok {
	case "thinking", "output_config", "reasoning_effort", "reasoning", "effort":
		return true
	}
	return strings.HasPrefix(tok, "thinking.") ||
		strings.HasPrefix(tok, "output_config.") ||
		strings.HasPrefix(tok, "reasoning.")
}

func hasMessagesEffortWord(lower string) bool {
	for _, tok := range splitLowerCompoundTokens(lower) {
		if isMessagesEffortToken(tok) {
			return true
		}
	}
	return false
}

func normalizeEffortSpaces(lower string) string {
	s := strings.NewReplacer("doesn't", "does not", "doesnt", "does not").Replace(lower)
	s = strings.NewReplacer(`\`, " ", `"`, " ", `'`, " ", "`", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func isEffortValueToken(tok string) bool {
	switch strings.Trim(tok, ".,;:)=(") {
	case "disabled", "none", "off", "enabled", "adaptive", "between_tools",
		"minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return true
	}
	return false
}

func hasPrecedingEffortValueAction(prefix string) bool {
	trimmed := strings.TrimRight(prefix, " :,=(")
	if trimmed == "" {
		return false
	}
	words := strings.Fields(strings.NewReplacer(":", " ", ",", " ", "(", " ").Replace(trimmed))
	if len(words) == 0 {
		return false
	}
	switch words[len(words)-1] {
	case "disabling", "disable", "disabled", "setting", "set", "enabling", "enable":
		return true
	case "off":
		if len(words) >= 2 && (words[len(words)-2] == "turning" || words[len(words)-2] == "turn") {
			return true
		}
	}
	return false
}

func hasTrailingEffortValueClause(trailing string) bool {
	clause := trailing
	if i := strings.Index(clause, ". "); i >= 0 {
		clause = clause[:i]
	}
	if i := strings.IndexByte(clause, ';'); i >= 0 {
		clause = clause[:i]
	}
	trimmed := strings.TrimSpace(clause)
	if trimmed == "" {
		return false
	}
	hasPunctQualifier := strings.HasPrefix(trimmed, ":") || strings.HasPrefix(trimmed, "=") || strings.HasPrefix(trimmed, "(")
	words := strings.Fields(strings.NewReplacer(":", " ", "=", " ", "(", " ", ")", " ", ",", " ").Replace(trimmed))
	if len(words) == 0 {
		return false
	}
	if isEffortValueToken(words[0]) {
		return true
	}
	if hasPunctQualifier {
		for _, w := range words[:min(len(words), 4)] {
			if isEffortValueToken(w) {
				return true
			}
		}
	}
	switch words[0] {
	case "with", "when", "in", "of", "to", "as", "for":
		for _, w := range words[1:] {
			if isEffortValueToken(w) {
				return true
			}
		}
	}
	return false
}

func hasWholeEffortPhrase(spaced, phrase string) bool {
	for offset := 0; offset < len(spaced); {
		idx := strings.Index(spaced[offset:], phrase)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(phrase)
		beforeOK := start == 0 || spaced[start-1] == ' ' || spaced[start-1] == ':' || spaced[start-1] == ',' || spaced[start-1] == '('
		afterOK := end == len(spaced) || spaced[end] == ' ' || spaced[end] == '.' || spaced[end] == ',' || spaced[end] == ';' || spaced[end] == ':' || spaced[end] == ')'
		if beforeOK && afterOK {
			if hasPrecedingEffortValueAction(spaced[:start]) {
				offset = end
				continue
			}
			if end+1 < len(spaced) && spaced[end] == '.' && isIdentByte(rune(spaced[end+1])) {
				offset = end
				continue
			}
			if hasTrailingEffortValueClause(spaced[end:]) {
				offset = end
				continue
			}
			return true
		}
		offset = end
	}
	return false
}

func messagesEffortFieldError(message, param string) bool {
	lower := strings.ToLower(message)
	if isUnrelatedMessages400(lower, param) {
		return false
	}
	if param != "" && !isMessagesEffortParam(param) {
		return false
	}
	if !isMessagesEffortParam(param) && !hasMessagesEffortWord(lower) {
		return false
	}
	for _, valueMarker := range []string{
		"unsupported value", "invalid value", "unexpected value", "supported values", "allowed values", "valid values",
		"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
		"cannot be disabled", "cannot disable", "may not be disabled",
		"cannot turn off", "cannot be turned off", "may not turn off", "turning off", "turn off",
		"disabling thinking", "disable thinking", "disabled thinking",
		"must be enabled", "must be 'enabled'", `must be "enabled"`,
		"must be 'adaptive'", `must be "adaptive"`,
		"thinking is required", "reasoning_effort_above_ceiling",
	} {
		if strings.Contains(lower, valueMarker) {
			return false
		}
	}
	for _, fieldMarker := range []string{
		"unsupported parameter", "not supported parameter", "unknown parameter", "unrecognized parameter",
		"unrecognized request argument", "unknown field", "unrecognized field", "unexpected field",
		"extra inputs are not permitted", "extra fields not permitted", "additional properties are not allowed",
	} {
		if strings.Contains(lower, fieldMarker) {
			return true
		}
	}
	spaced := normalizeEffortSpaces(lower)
	for _, field := range []string{"thinking", "output_config", "reasoning_effort", "reasoning", "effort"} {
		if hasWholeEffortPhrase(spaced, field+" is not supported") ||
			hasWholeEffortPhrase(spaced, field+" is not allowed") ||
			hasWholeEffortPhrase(spaced, field+" is not available") ||
			hasWholeEffortPhrase(spaced, "does not support "+field) {
			return true
		}
	}
	return false
}

func messagesEffortValueError(message, param string) bool {
	lower := strings.ToLower(message)
	if isUnrelatedMessages400(lower, param) {
		return false
	}
	if param != "" && !isMessagesEffortParam(param) {
		return false
	}
	// Anchor A: error explicitly names thinking, output_config, reasoning, reasoning_effort, or effort.
	if isMessagesEffortParam(param) || hasMessagesEffortWord(lower) {
		if isMessagesEffortParam(param) && strings.Contains(lower, "invalid") {
			return true
		}
		for _, marker := range []string{
			"unsupported value", "invalid value", "unexpected value", "invalid type", "invalid enum",
			"invalid thinking", "invalid output_config", "invalid reasoning", "invalid effort", "is invalid",
			"supported values", "allowed values", "valid values",
			"not supported", "not available", "unsupported", "does not support", "doesn't support", "doesnt support",
			"cannot be disabled", "cannot disable", "may not be disabled",
			"cannot turn off", "cannot be turned off", "may not turn off",
			"must be enabled", "must be 'enabled'", `must be "enabled"`,
			"must be 'adaptive'", `must be "adaptive"`, "thinking is required",
			"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
			"is not allowed", "not allowed",
		} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	}
	// Anchor B: gateways translating thinking/output_config to OpenAI reasoning_effort often omit the field name
	// in an Anthropic error envelope (e.g. "Unsupported value: 'none' is not supported with the 'gpt-6-astra' model.
	// Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."). Match only when an explicit value/enum
	// error names at least two distinct effort vocabulary tokens including at least one concrete thinking level.
	hasValuePhrase := false
	for _, marker := range []string{
		"unsupported value", "invalid value", "unexpected value", "supported values", "allowed values", "valid values",
		"input should be", "not one of", "must be one of", "not a valid enum", "not a valid enumeration",
	} {
		if strings.Contains(lower, marker) {
			hasValuePhrase = true
			break
		}
	}
	if !hasValuePhrase {
		return false
	}
	concreteSeen := map[string]bool{}
	offSeen := map[string]bool{}
	for _, rawTok := range splitLowerCompoundTokens(lower) {
		switch strings.Trim(rawTok, ".:") {
		case "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "between_tools", "adaptive":
			concreteSeen[strings.Trim(rawTok, ".:")] = true
		case "none", "disabled", "enabled":
			offSeen[strings.Trim(rawTok, ".:")] = true
		}
	}
	return len(concreteSeen) >= 1 && len(concreteSeen)+len(offSeen) >= 2
}
