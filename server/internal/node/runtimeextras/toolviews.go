package runtimeextras

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// CloneToolViews returns a shallow copy of views, or nil when empty.
func CloneToolViews(views []wire.View) []wire.View {
	if len(views) == 0 {
		return nil
	}
	return append([]wire.View(nil), views...)
}

// CouldInvokeConnector reports whether toolName may invoke an MCP/CLI connector that emits ToolViews.
func CouldInvokeConnector(toolName string) bool {
	if toolName == "" {
		return false
	}
	toolName = compat.CanonicalMCPToolName(toolName)
	if strings.HasPrefix(toolName, "mcp__") || strings.Contains(toolName, "_") {
		return true
	}
	return isShellTool(toolName)
}

func isShellTool(toolName string) bool {
	switch strings.ToLower(toolName) {
	case "bash", "powershell", "shell", "shell_command", "exec_command", "run_command":
		return true
	}
	return false
}

// PendingToolViewMatchesUse reports whether a captured ToolView for (tool, connector) correlates to a transcript tool use.
func PendingToolViewMatchesUse(tool, connector string, use proto.Item) bool {
	if tool == "" {
		return false
	}
	// Folded-call display (#23568): resolve mcp__persona__persona_tool_call envelopes first.
	if inner, _, ok := compat.FoldInnerCall(use.ToolName, use.ToolInput); ok {
		if tool == inner || strings.HasSuffix(tool, "__"+inner) || strings.HasSuffix(tool, "."+inner) {
			return true
		}
	}
	name := compat.CanonicalMCPToolName(use.ToolName)
	if strings.HasPrefix(name, "mcp__") {
		if i := strings.LastIndex(name, "__"); i > len("mcp_") {
			name = name[i+2:]
		}
	}
	if name == tool {
		return true
	}
	if !isShellTool(use.ToolName) {
		return false
	}
	input := string(use.ToolInput)
	if containsToken(input, tool) {
		return true
	}
	return connector != "" && containsToken(input, connector)
}

func containsToken(haystack, needle string) bool {
	if needle == "" || haystack == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		leftOK := start == 0 || !isIdentChar(haystack[start-1])
		rightOK := end == len(haystack) || !isIdentChar(haystack[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + len(needle)
	}
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// AttachToolViewsRaw decodes obj[field] as []proto.Item, applies attach, and re-encodes only when attach reports changes.
func AttachToolViewsRaw(raw json.RawMessage, field string, attach func([]proto.Item) bool) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	var items []proto.Item
	if json.Unmarshal(obj[field], &items) != nil || len(items) == 0 || !attach(items) {
		return raw
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	obj[field] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

// AttachToolViewItemRaw decodes raw as a single proto.Item, applies attach, and writes tool_views back when attached.
func AttachToolViewItemRaw(raw json.RawMessage, attach func([]proto.Item) bool) json.RawMessage {
	var it proto.Item
	if json.Unmarshal(raw, &it) != nil || (it.ID == "" && it.Kind == "") {
		return raw
	}
	items := []proto.Item{it}
	if !attach(items) || len(items[0].ToolViews) == 0 {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	encoded, err := json.Marshal(items[0].ToolViews)
	if err != nil {
		return raw
	}
	obj["tool_views"] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

// StripToolViewsRaw extracts top-level tool_views from raw JSON via record and returns JSON with "tool_views" removed.
func StripToolViewsRaw(raw json.RawMessage, record func([]wire.View)) json.RawMessage {
	if len(raw) == 0 || !bytes.Contains(raw, []byte(`"tool_views"`)) {
		return raw
	}
	var tr proto.ToolResult
	if json.Unmarshal(raw, &tr) == nil && len(tr.ToolViews) > 0 && record != nil {
		record(tr.ToolViews)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	if _, ok := obj["tool_views"]; !ok {
		return raw
	}
	delete(obj, "tool_views")
	cleaned, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return cleaned
}

const (
	toolViewsMaxSessions       = 256
	toolViewsMaxPendingPerSess = 64
	toolViewsMaxUsesPerSess    = 64
	toolViewsMaxBoundPerSess   = 128
)

// ToolViewTracker captures out-of-band ToolViews from mcp.call / cli.call results BEFORE
// returning sanitized tool outputs to model runtimes, then correlates and attaches them onto
// KindToolResult transcript items on outbound page/push paths.
type ToolViewTracker struct {
	mu       sync.Mutex
	sessions map[string]*toolViewSessionState
	minGen   map[int]uint64
}

type pendingToolView struct {
	tool      string
	connector string
	recorded  time.Time
	views     []wire.View
}

type toolViewSessionState struct {
	ownerSerial int
	ownerGen    uint64
	touchedAt   time.Time
	pending     []pendingToolView
	recentUses  map[string]proto.Item
	useOrder    []string
	bound       map[string][]wire.View
	boundOrder  []string
}

func (t *ToolViewTracker) PurgeConn(serial int, minGen uint64) {
	if t == nil || serial <= 0 {
		return
	}
	t.mu.Lock()
	PurgeScopedKeys(t.sessions, &t.minGen, serial, minGen)
	cut := t.minGen[serial]
	for k, st := range t.sessions {
		if st != nil && st.ownerSerial == serial && st.ownerGen < cut {
			delete(t.sessions, k)
		}
	}
	t.mu.Unlock()
}

func (t *ToolViewTracker) entryLocked(id string, now time.Time) *toolViewSessionState {
	if t.sessions == nil {
		t.sessions = map[string]*toolViewSessionState{}
	}
	st := t.sessions[id]
	if st == nil {
		if len(t.sessions) >= toolViewsMaxSessions {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range t.sessions {
				if oldestKey == "" || v.touchedAt.Before(oldestTime) {
					oldestKey, oldestTime = k, v.touchedAt
				}
			}
			if oldestKey != "" {
				delete(t.sessions, oldestKey)
			}
		}
		st = &toolViewSessionState{}
		t.sessions[id] = st
	}
	st.touchedAt = now
	return st
}

func (st *toolViewSessionState) rememberUseLocked(it proto.Item) {
	if it.Kind != proto.KindToolUse || it.ToolUseID == "" || !CouldInvokeConnector(it.ToolName) {
		return
	}
	if st.recentUses == nil {
		st.recentUses = map[string]proto.Item{}
	}
	if _, exists := st.recentUses[it.ToolUseID]; exists {
		st.recentUses[it.ToolUseID] = it
		return
	}
	if len(st.useOrder) >= toolViewsMaxUsesPerSess {
		evict := st.useOrder[0]
		st.useOrder = st.useOrder[1:]
		delete(st.recentUses, evict)
	}
	st.recentUses[it.ToolUseID] = it
	st.useOrder = append(st.useOrder, it.ToolUseID)
}

func (st *toolViewSessionState) bindLocked(itemID string, views []wire.View) {
	if itemID == "" || len(views) == 0 {
		return
	}
	if st.bound == nil {
		st.bound = map[string][]wire.View{}
	}
	if _, exists := st.bound[itemID]; exists {
		return
	}
	if len(st.boundOrder) >= toolViewsMaxBoundPerSess {
		evict := st.boundOrder[0]
		st.boundOrder = st.boundOrder[1:]
		delete(st.bound, evict)
	}
	st.bound[itemID] = CloneToolViews(views)
	st.boundOrder = append(st.boundOrder, itemID)
}

func (t *ToolViewTracker) RecordOwned(sessionID string, serial int, gen uint64, toolName string, views []wire.View) {
	if t == nil || sessionID == "" || len(views) == 0 {
		return
	}
	clean := connector.SanitizeToolViews(views)
	if len(clean) == 0 {
		return
	}
	conn, _, _ := strings.Cut(toolName, "_")
	if base, ok := strings.CutSuffix(toolName, "_cli"); ok && base != "" {
		conn = base
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(sessionID, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return
	}
	st := t.entryLocked(sessionID, now)
	if serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen) {
		st.pending, st.recentUses, st.useOrder, st.bound, st.boundOrder = nil, nil, nil, nil, nil
	}
	if serial > 0 {
		st.ownerSerial, st.ownerGen = serial, gen
	}
	if len(st.pending) >= toolViewsMaxPendingPerSess {
		st.pending = st.pending[len(st.pending)-toolViewsMaxPendingPerSess+1:]
	}
	st.pending = append(st.pending, pendingToolView{tool: toolName, connector: conn, recorded: now, views: clean})
}

func (t *ToolViewTracker) StripResultOwned(sessionID string, serial int, gen uint64, toolName string, res *proto.ToolResult, allow func() bool) {
	if res == nil || len(res.ToolViews) == 0 {
		return
	}
	if allow == nil || allow() {
		t.RecordOwned(sessionID, serial, gen, toolName, res.ToolViews)
	}
	res.ToolViews = nil
}

func (t *ToolViewTracker) StripRawOwned(sessionID string, serial int, gen uint64, toolName string, raw json.RawMessage) json.RawMessage {
	return StripToolViewsRaw(raw, func(views []wire.View) {
		if sessionID != "" {
			t.RecordOwned(sessionID, serial, gen, toolName, views)
		}
	})
}

func (t *ToolViewTracker) Attach(sessionID string, items []proto.Item, allowBind bool, f *transcript.File) bool {
	if t == nil || sessionID == "" || len(items) == 0 {
		return false
	}
	var extraUses map[string]proto.Item
	if allowBind && f != nil {
		pageUses := map[string]bool{}
		for _, it := range items {
			if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
				pageUses[it.ToolUseID] = true
			}
		}
		for _, it := range items {
			if it.Kind == proto.KindToolResult && it.ToolUseID != "" && !pageUses[it.ToolUseID] {
				if use, ok := f.ToolUse(it.ToolUseID); ok {
					if extraUses == nil {
						extraUses = map[string]proto.Item{}
					}
					extraUses[it.ToolUseID] = use
				}
			}
		}
	}
	return t.AttachWithUsesLazyIf(sessionID, items, allowBind, func() map[string]proto.Item { return extraUses }, nil)
}

func (t *ToolViewTracker) AttachWithUsesLazyIf(sessionID string, items []proto.Item, allowBind bool, extraUsesFn func() map[string]proto.Item, allow func() bool) bool {
	return t.AttachWithUsesLazyOwnedIf(sessionID, 0, 0, items, allowBind, extraUsesFn, allow)
}

func (t *ToolViewTracker) AttachWithUsesLazyOwnedIf(sessionID string, serial int, gen uint64, items []proto.Item, allowBind bool, extraUsesFn func() map[string]proto.Item, allow func() bool) bool {
	if t == nil || sessionID == "" || len(items) == 0 {
		return false
	}
	var batchUses map[string]proto.Item
	hasCandidateResult, hasRelevantUse := false, false
	for _, it := range items {
		switch it.Kind {
		case proto.KindToolUse:
			if it.ToolUseID != "" {
				if batchUses == nil {
					batchUses = make(map[string]proto.Item)
				}
				batchUses[it.ToolUseID] = it
				if CouldInvokeConnector(it.ToolName) {
					hasRelevantUse = true
				}
			}
		case proto.KindToolResult:
			hasCandidateResult = true
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(sessionID, t.minGen) || (serial > 0 && gen < t.minGen[serial]) || (allow != nil && !allow()) {
		return false
	}
	st := t.sessions[sessionID]
	if st != nil && serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen) {
		if !allowBind || !hasRelevantUse {
			return false
		}
		st.pending, st.recentUses, st.useOrder, st.bound, st.boundOrder = nil, nil, nil, nil, nil
		st.ownerSerial, st.ownerGen = serial, gen
		st.touchedAt = time.Now()
		for _, it := range items {
			if it.Kind == proto.KindToolUse {
				st.rememberUseLocked(it)
			}
		}
		return false
	}
	if st == nil {
		if !allowBind || !hasRelevantUse {
			return false
		}
		st = t.entryLocked(sessionID, time.Now())
		if serial > 0 {
			st.ownerSerial, st.ownerGen = serial, gen
		}
	} else {
		st.touchedAt = time.Now()
	}
	if allowBind {
		for _, it := range items {
			if it.Kind == proto.KindToolUse {
				st.rememberUseLocked(it)
			}
		}
	}
	if !hasCandidateResult || (len(st.bound) == 0 && (!allowBind || len(st.pending) == 0)) {
		return false
	}
	var extraUses map[string]proto.Item
	extraLoaded, changed := false, false
	for i := range items {
		it := &items[i]
		if it.Kind != proto.KindToolResult {
			continue
		}
		if len(it.ToolViews) > 0 {
			st.bindLocked(it.ID, it.ToolViews)
			continue
		}
		if it.ID != "" {
			if bound, ok := st.bound[it.ID]; ok {
				it.ToolViews = CloneToolViews(bound)
				changed = true
				continue
			}
		}
		if !allowBind || len(st.pending) == 0 {
			continue
		}
		use, hasUse := batchUses[it.ToolUseID]
		if !hasUse && extraUsesFn != nil {
			if !extraLoaded {
				extraUses = extraUsesFn()
				extraLoaded = true
			}
			if extraUses != nil {
				use, hasUse = extraUses[it.ToolUseID]
			}
		}
		if !hasUse && st.recentUses != nil {
			use, hasUse = st.recentUses[it.ToolUseID]
		}
		if !hasUse && it.ToolName != "" {
			use, hasUse = proto.Item{ToolName: it.ToolName, ToolUseID: it.ToolUseID}, true
		}
		if !hasUse {
			continue
		}
		matched := -1
		for k, p := range st.pending {
			if PendingToolViewMatchesUse(p.tool, p.connector, use) {
				matched = k
				break
			}
		}
		if matched < 0 {
			continue
		}
		p := st.pending[matched]
		st.pending = append(st.pending[:matched], st.pending[matched+1:]...)
		it.ToolViews = CloneToolViews(p.views)
		st.bindLocked(it.ID, p.views)
		changed = true
	}
	return changed
}

func (t *ToolViewTracker) HasSession(id string) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return HasScopedSession(t.sessions, id, func(st *toolViewSessionState) bool { return st != nil })
}

func (t *ToolViewTracker) HasSessionExact(id string) bool {
	return t.HasSessionExactOwned(id, 0, 0)
}

func (t *ToolViewTracker) HasSessionExactOwned(id string, serial int, gen uint64) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return false
	}
	st := t.sessions[id]
	if st == nil {
		return false
	}
	return serial == 0 || st.ownerSerial == 0 || (st.ownerSerial == serial && st.ownerGen == gen)
}

func (t *ToolViewTracker) MayAttachRaw(sessionID string, raw json.RawMessage, allowBind bool) bool {
	return t.MayAttachRawOwned(sessionID, 0, 0, raw, allowBind)
}

func (t *ToolViewTracker) MayAttachRawOwned(sessionID string, serial int, gen uint64, raw json.RawMessage, allowBind bool) bool {
	if t == nil || len(raw) == 0 {
		return false
	}
	return t.HasSessionExactOwned(sessionID, serial, gen) || (allowBind && bytes.Contains(raw, []byte(`"tool_use"`)))
}

func (t *ToolViewTracker) AttachRawChecked(sessionID string, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	return t.AttachRawOwnedChecked(sessionID, 0, 0, raw, field, allowBind, allow)
}

func (t *ToolViewTracker) AttachRawOwnedChecked(sessionID string, serial int, gen uint64, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	if !t.MayAttachRawOwned(sessionID, serial, gen, raw, allowBind) {
		return raw
	}
	return AttachToolViewsRaw(raw, field, func(items []proto.Item) bool {
		return t.AttachWithUsesLazyOwnedIf(sessionID, serial, gen, items, allowBind, nil, allow)
	})
}

func (t *ToolViewTracker) AttachItemRawChecked(sessionID string, raw json.RawMessage, allow func() bool) json.RawMessage {
	return t.AttachItemRawOwnedChecked(sessionID, 0, 0, raw, allow)
}

func (t *ToolViewTracker) AttachItemRawOwnedChecked(sessionID string, serial int, gen uint64, raw json.RawMessage, allow func() bool) json.RawMessage {
	if len(raw) == 0 || !t.HasSessionExactOwned(sessionID, serial, gen) {
		return raw
	}
	return AttachToolViewItemRaw(raw, func(items []proto.Item) bool {
		return t.AttachWithUsesLazyOwnedIf(sessionID, serial, gen, items, false, nil, allow)
	})
}
