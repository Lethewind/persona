package runtimeextras

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A Codex answer can pin the pane that showed a particular revision. The
// optional constraint is separate from the generic pane argument on panes.*.
type dialogAnswer struct {
	CodexPane string   `json:"codex_pane"`
	Rev       string   `json:"rev"`
	Option    string   `json:"option"`
	Multi     bool     `json:"multi"`
	Options   []string `json:"options"`
	FreeText  string   `json:"free_text"`
}

// ParseDialogAnswer decodes only session.keys. Other calls use rev differently.
func ParseDialogAnswer(method string, params json.RawMessage) (d dialogAnswer, err error) {
	if method == "session.keys" {
		err = json.Unmarshal(params, &d)
	}
	return d, err
}

// AllowsTerminal keeps a conflicting lease from being redirected to the card.
func (d dialogAnswer) AllowsTerminal(lease, terminal proto.SessionRouteRef) bool {
	return d.Rev != "" && (!lease.Valid() || lease.Kind == proto.SessionRouteAppServer || lease == terminal)
}

type runtimeDispatchCtxKey struct{}

// RuntimeDispatchCtx carries pinned generation, lease, handover, and Desktop membership metadata across dispatch boundaries.
type RuntimeDispatchCtx struct {
	gen           uint64
	hasGen        bool
	leased        bool
	liveHandover  bool
	handover      bool
	handoverFrom  any
	desktopRev    uint64
	hasDesktopRev bool
}

func (d RuntimeDispatchCtx) Gen() uint64         { return d.gen }
func (d RuntimeDispatchCtx) HasGen() bool        { return d.hasGen }
func (d RuntimeDispatchCtx) Leased() bool        { return d.leased }
func (d RuntimeDispatchCtx) LiveHandover() bool  { return d.liveHandover }
func (d RuntimeDispatchCtx) Handover() bool      { return d.handover }
func (d RuntimeDispatchCtx) HandoverFrom() any   { return d.handoverFrom }
func (d RuntimeDispatchCtx) DesktopRev() uint64  { return d.desktopRev }
func (d RuntimeDispatchCtx) HasDesktopRev() bool { return d.hasDesktopRev }

// WithRuntimeDispatchCtx binds generation and lease provenance to ctx.
func WithRuntimeDispatchCtx(ctx context.Context, gen uint64, leased bool) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, leased: leased})
}

// WithRuntimeDesktopDispatchCtx binds generation, lease, and Desktop membership revision provenance to ctx.
func WithRuntimeDesktopDispatchCtx(ctx context.Context, gen uint64, leased bool, desktopRev uint64) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, leased: leased, desktopRev: desktopRev, hasDesktopRev: true})
}

// WithRuntimeLiveHandoverCtx binds destination generation provenance for a live-owner handover, requiring the
// destination to remain the current live owner with an online row at dispatch time.
func WithRuntimeLiveHandoverCtx(ctx context.Context, gen uint64) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, liveHandover: true})
}

// WithRuntimeDesktopLiveHandoverCtx binds destination generation and Desktop membership revision for a live Desktop handover.
func WithRuntimeDesktopLiveHandoverCtx(ctx context.Context, gen, desktopRev uint64) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, liveHandover: true, desktopRev: desktopRev, hasDesktopRev: true})
}

// WithRuntimeHandoverDispatchCtx binds destination generation provenance for a live runtime handover send.
func WithRuntimeHandoverDispatchCtx(ctx context.Context, gen uint64) context.Context {
	return WithRuntimeLiveHandoverCtx(ctx, gen)
}

// WithRuntimeHistoricalHandoverCtx binds destination generation and handing-off owner provenance for a historical handover.
func WithRuntimeHistoricalHandoverCtx(ctx context.Context, gen uint64, from any) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, handover: true, handoverFrom: from})
}

// WithRuntimeDesktopHistoricalHandoverCtx binds destination generation, handing-off owner, and Desktop membership revision.
func WithRuntimeDesktopHistoricalHandoverCtx(ctx context.Context, gen uint64, from any, desktopRev uint64) context.Context {
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, RuntimeDispatchCtx{gen: gen, hasGen: true, handover: true, handoverFrom: from, desktopRev: desktopRev, hasDesktopRev: true})
}

// PreserveRuntimeDispatchCtx rebinds ctx with expectGen while preserving lease, handover, and Desktop membership metadata.
func PreserveRuntimeDispatchCtx(ctx context.Context, d RuntimeDispatchCtx, expectGen uint64) context.Context {
	d.gen, d.hasGen = expectGen, true
	return context.WithValue(ctx, runtimeDispatchCtxKey{}, d)
}

// ParseRouteParamStrict extracts an optional manager-supplied `route` from RPC params, distinguishing an absent or
// null route from an explicitly supplied malformed route.
func ParseRouteParamStrict(params json.RawMessage) (route proto.SessionRouteRef, present, valid bool) {
	if !bytes.Contains(params, []byte(`"route"`)) {
		return proto.SessionRouteRef{}, false, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(params, &fields) != nil {
		return proto.SessionRouteRef{}, false, false
	}
	raw, ok := fields["route"]
	if !ok {
		return proto.SessionRouteRef{}, false, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return proto.SessionRouteRef{}, false, false
	}
	var r proto.SessionRouteRef
	if json.Unmarshal(trimmed, &r) != nil || !r.Valid() {
		return r, true, false
	}
	return r, true, true
}

// TrackerScopeKey builds a generation-scoped tracker key when serial > 0, preserving sessionID for non-runtime sessions.
func TrackerScopeKey(sessionID string, serial int, gen uint64) string {
	if sessionID == "" || serial <= 0 {
		return sessionID
	}
	return fmt.Sprintf("\x00rt:%d:%d:%s", serial, gen, sessionID)
}

// ParseTrackerScopeKey parses a key returned by TrackerScopeKey.
func ParseTrackerScopeKey(key string) (serial int, gen uint64, sessionID string, ok bool) {
	rest, found := strings.CutPrefix(key, "\x00rt:")
	if !found {
		return 0, 0, key, false
	}
	sStr, afterS, ok1 := strings.Cut(rest, ":")
	if !ok1 {
		return 0, 0, key, false
	}
	gStr, sid, ok2 := strings.Cut(afterS, ":")
	if !ok2 || sid == "" {
		return 0, 0, key, false
	}
	var s int
	var g uint64
	if _, err := fmt.Sscanf(sStr, "%d", &s); err != nil || s <= 0 {
		return 0, 0, key, false
	}
	if _, err := fmt.Sscanf(gStr, "%d", &g); err != nil {
		return 0, 0, key, false
	}
	return s, g, sid, true
}

// ScopeStale reports whether a scoped tracker key belongs to a generation older than minGen[serial].
func ScopeStale(key string, minGen map[int]uint64) bool {
	if s, g, _, ok := ParseTrackerScopeKey(key); ok {
		return g < minGen[s]
	}
	return false
}

// PurgeScopedKeys records a connection's minimum live generation and deletes older scoped entries from m.
func PurgeScopedKeys[V any](m map[string]V, minGen *map[int]uint64, serial int, gen uint64) {
	if serial <= 0 {
		return
	}
	if *minGen == nil {
		*minGen = map[int]uint64{}
	}
	if gen > (*minGen)[serial] {
		(*minGen)[serial] = gen
	}
	cut := (*minGen)[serial]
	for k := range m {
		if s, g, _, ok := ParseTrackerScopeKey(k); ok && s == serial && g < cut {
			delete(m, k)
		}
	}
}

// HasScopedSession reports whether m contains either the plain sessionID or any generation-scoped key for sessionID.
func HasScopedSession[V any](m map[string]V, sessionID string, keep func(V) bool) bool {
	if v, ok := m[sessionID]; ok && (keep == nil || keep(v)) {
		return true
	}
	for k, v := range m {
		if _, _, sid, ok := ParseTrackerScopeKey(k); ok && sid == sessionID && (keep == nil || keep(v)) {
			return true
		}
	}
	return false
}

// RetirementTokenFromClose extracts an optional retirement_token string from a companion session.close response.
func RetirementTokenFromClose(answer json.RawMessage) string {
	if len(answer) == 0 || !bytes.Contains(answer, []byte("retirement_token")) {
		return ""
	}
	var res struct {
		Token string `json:"retirement_token"`
	}
	if json.Unmarshal(answer, &res) != nil {
		return ""
	}
	return strings.TrimSpace(res.Token)
}

// MergeRetireGuardResult formats the session.retire_guarded response map, carrying any companion retirement token.
func MergeRetireGuardResult(closed bool, token string) map[string]any {
	out := map[string]any{"closed": closed, "guard_verified": true}
	if token != "" {
		out["retirement_token"] = token
	}
	return out
}

// ArchiveCallParams builds the companion session.archive / session.unarchive RPC parameters.
func ArchiveCallParams(sessionID, retirementToken string) map[string]any {
	out := map[string]any{"session_id": sessionID}
	if retirementToken = strings.TrimSpace(retirementToken); retirementToken != "" {
		out["retirement_token"] = retirementToken
	}
	return out
}

// RuntimeDispatchFrom extracts any pinned dispatch context attached to ctx.
func RuntimeDispatchFrom(ctx context.Context) RuntimeDispatchCtx {
	if d, ok := ctx.Value(runtimeDispatchCtxKey{}).(RuntimeDispatchCtx); ok {
		return d
	}
	return RuntimeDispatchCtx{}
}

// IsDesktopWriteMethod reports whether method mutates Antigravity Desktop session state and requires unique ownership.
func IsDesktopWriteMethod(method string) bool {
	switch method {
	case "session.archive", "session.archive_guarded", "session.unarchive", "session.close", "session.rename", "session.send", proto.MethodSessionSendUnseen,
		"session.interrupt", "session.modes", "session.queue.send_now", "session.queue.edit", "session.stop", "session.retire",
		"session.retire_guarded", "session.stop_if_idle", "session.fork", "session.rewind", "session.compact":
		return true
	}
	return false
}

// AgyLiveAutoFallback reports whether a companion row is currently running under a live auto-to-bypass fallback for a
// persisted "auto" session.
func AgyLiveAutoFallback(rowMode, savedMode string) bool {
	return savedMode == "auto" && rowMode == proto.ModeBypass
}

// AgyShownMode overlays a persisted agy permission mode onto a companion row's reported mode while preserving a live
// auto-to-bypass fallback reported by the companion.
func AgyShownMode(rowMode, savedMode string) string {
	if savedMode == "" || AgyLiveAutoFallback(rowMode, savedMode) {
		return rowMode
	}
	return savedMode
}

// AgySendMode returns the persisted agy permission mode to replay on session.send, or "" when no mode should be sent.
func AgySendMode(rowMode, savedMode string) string {
	if savedMode == "" || AgyLiveAutoFallback(rowMode, savedMode) {
		return ""
	}
	return savedMode
}

// RPCCode returns the RPC error code if err wraps *rpc.Error.
func RPCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// OKResult returns {"ok": true} when err is nil.
func OKResult(err error) any {
	if err != nil {
		return nil
	}
	return map[string]any{"ok": true}
}

// WithFlag adds flag: true to a map result when answer carries that boolean flag.
func WithFlag(res any, answer json.RawMessage, flag string) any {
	if m, ok := res.(map[string]any); ok && RuntimeAnswerFlag(answer, flag) {
		m[flag] = true
	}
	return res
}

// RuntimeAnswerFlag reports whether a JSON object answer has field flag set to true.
func RuntimeAnswerFlag(answer json.RawMessage, flag string) bool {
	var a map[string]json.RawMessage
	return len(answer) != 0 && json.Unmarshal(answer, &a) == nil && string(a[flag]) == "true"
}

// IsRPCError reports whether err wraps *rpc.Error.
func IsRPCError(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re)
}

// UnexpectedRuntimeSendErr reports whether a runtime send error should be logged as unexpected.
func UnexpectedRuntimeSendErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return !errors.Is(err, context.Canceled)
	}
	return re.Code == "" || re.Code == "internal"
}

// HasSession reports whether a session.items probe indicates the runtime owns the session.
func HasSession(err error) bool {
	return err == nil || RPCCode(err) == proto.CodeNotLoaded
}

// RuntimeCloseParams constructs the companion session.close RPC payload with optional force or guarded idle-retire fields.
func RuntimeCloseParams(sessionID string, force, idleRetire, allowIdleRetire bool, expectedRev *int64, expectedUpdatedAt, interactionID string, interactionIDs []string) map[string]any {
	closeParams := map[string]any{"session_id": sessionID}
	if force {
		closeParams["force"] = true
		if expectedRev != nil {
			closeParams["expected_rev"] = *expectedRev
		}
		if interactionID != "" {
			closeParams["interaction_id"] = interactionID
		}
		if len(interactionIDs) > 0 {
			closeParams["interaction_ids"] = interactionIDs
		}
	}
	if idleRetire && allowIdleRetire {
		closeParams["idle_retire"] = true
		if expectedRev != nil {
			closeParams["expected_rev"] = *expectedRev
		}
		if expectedUpdatedAt != "" {
			closeParams["expected_updated_at"] = expectedUpdatedAt
		}
	}
	return closeParams
}

// SessionQueueEditParams parses and builds the companion session.queue.edit RPC payload.
func SessionQueueEditParams(sessionID string, params json.RawMessage) (map[string]any, error) {
	var edit struct {
		Keep                json.RawMessage `json:"keep"`
		ExpectedQueue       []string        `json:"expected_queue"`
		ExpectedUnconfirmed []int           `json:"expected_unconfirmed"`
	}
	if err := json.Unmarshal(params, &edit); err != nil {
		return nil, err
	}
	editParams := map[string]any{"session_id": sessionID}
	if edit.ExpectedUnconfirmed != nil {
		editParams["expected_queue"] = edit.ExpectedQueue
		editParams["expected_unconfirmed"] = edit.ExpectedUnconfirmed
	}
	if keep := bytes.TrimSpace(edit.Keep); len(keep) > 0 && !bytes.Equal(keep, []byte("null")) {
		editParams["keep"] = edit.Keep
	}
	return editParams, nil
}

// ProcessRuntimeItemsPayload runs echoed tagging, tool view attachment, TTFT annotation, language marking, and
// optional FoldWork in one JSON decode/mutate/encode pass while preserving unknown top-level fields.
func ProcessRuntimeItemsPayload(raw json.RawMessage, needEcho, needToolViews, needTTFT, foldWork bool, beforeSeq int, allowMutate func() bool, applyEcho func([]proto.Item) ([]proto.Item, bool), applyTools, applyTTFT, markTextLang func([]proto.Item) bool) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	needLang := bytes.Contains(raw, []byte(`"assistant"`))
	if !needEcho && !needToolViews && !needTTFT && !foldWork && !needLang {
		return raw
	}
	var page map[string]json.RawMessage
	if json.Unmarshal(raw, &page) != nil {
		return raw
	}
	var items []proto.Item
	if json.Unmarshal(page["items"], &items) != nil {
		return raw
	}
	changed := false
	if len(items) > 0 {
		if needEcho && applyEcho != nil && (allowMutate == nil || allowMutate()) {
			var echoChanged bool
			items, echoChanged = applyEcho(items)
			if echoChanged {
				changed = true
			}
		}
		if needToolViews && applyTools != nil && (allowMutate == nil || allowMutate()) {
			if applyTools(items) {
				changed = true
			}
		}
		if needTTFT && applyTTFT != nil && (allowMutate == nil || allowMutate()) {
			if applyTTFT(items) {
				changed = true
			}
		}
		if markTextLang != nil && markTextLang(items) {
			changed = true
		}
	}
	if foldWork {
		if beforeSeq == 0 {
			items = transcript.FoldWorkLatest(items)
		} else {
			items = transcript.FoldWork(items)
		}
		changed = true
	}
	if !changed {
		return raw
	}
	if items == nil {
		items = []proto.Item{}
	}
	encodedItems, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	page["items"] = encodedItems
	out, err := json.Marshal(page)
	if err != nil {
		return raw
	}
	return out
}

// RuntimeEffectiveMode resolves the effective permission mode after a companion session.modes response.
func RuntimeEffectiveMode(requested, returned string, isInbox, isGuest bool, validModes []string) (effective string, degraded bool) {
	effective = requested
	if returned != "" && slices.Contains(validModes, returned) {
		if (!isInbox && !isGuest) || (isGuest && returned == proto.ModeDefault) ||
			(isInbox && returned != "auto" && returned != proto.ModePlan && (requested == proto.ModeBypass || returned != proto.ModeBypass)) {
			effective = returned
		}
	}
	degraded = !isInbox && !isGuest && requested == "auto" && effective == proto.ModeBypass
	return effective, degraded
}

// RuntimeCanClose reports whether row is a non-pane non-assistant runtime row that advertises close.
func RuntimeCanClose(row proto.Session) bool {
	return row.SourceKind == proto.SourceRuntime && !row.Assistant && row.PaneID == "" &&
		row.Capabilities != nil && !row.Capabilities.Terminal &&
		row.Capabilities.Close != nil && *row.Capabilities.Close
}

// RuntimeCloseRowEligible reports whether a runtime session row is eligible for guarded/idle non-pane close.
func RuntimeCloseRowEligible(row proto.Session, reversibleOnly bool) bool {
	if !RuntimeCanClose(row) || (reversibleOnly && !row.Capabilities.ReversibleClose) {
		return false
	}
	if row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
		return false
	}
	return !row.Starting && !row.AwaitsReply && row.PendingInteractions == 0 && len(row.Queued) == 0 &&
		row.State != proto.StateWorking && row.State != proto.StateNeedsYou
}

// BuildRetireExtra constructs the idle_retire close payload options from an activity guard.
func BuildRetireExtra(hasExpectedRev bool, expectedRev int64, expectedUpdatedAt time.Time) map[string]any {
	extra := map[string]any{"idle_retire": true}
	if hasExpectedRev {
		extra["expected_rev"] = expectedRev
	}
	if !expectedUpdatedAt.IsZero() {
		extra["expected_updated_at"] = expectedUpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return extra
}

// BuildRuntimeSessionInfo builds the session.info response map for a runtime session.
func BuildRuntimeSessionInfo(sessionID, agent string, stopCause proto.StopCause, row *proto.Session, mode string, isAgy bool, workers any, hasWorkers bool, summary *proto.SwarmSummary) map[string]any {
	info := map[string]any{
		"session_id": sessionID, "agent": agent, "context_tokens": 0, "output_tokens": 0,
		"compactions": 0, "turns": 0, "usage_unknown": true, "stop_cause": stopCause,
	}
	if row != nil {
		info["cwd"], info["model"], info["agent"], info["last_activity"] = row.Cwd, row.Model, row.Agent, row.UpdatedAt
		if row.Title != "" {
			info["title"] = row.Title
		}
		if row.Status != "" {
			info["status"] = row.Status
		}
		if row.State != "" {
			info["state"] = row.State
		}
		info["permission_mode"], info["effort"] = mode, row.Effort
		if isAgy {
			if row.ContextTokens > 0 || row.OutputTokensValue() > 0 {
				info["context_tokens"] = int(row.ContextTokens)
				info["output_tokens"] = int(row.OutputTokensValue())
				delete(info, "usage_unknown")
			}
			if bd := row.ContextBreakdown(); bd != nil {
				info["context_breakdown"] = bd
			}
		}
	}
	if hasWorkers {
		info["swarm_workers"] = workers
	}
	if summary != nil {
		info["swarm"] = summary
	}
	return info
}

// ValidateRuntimeModesCaps checks static capability, orchestrator, and mode-syntax rules for session.modes.
func ValidateRuntimeModesCaps(capsModes, capsModel bool, label, agent, agyAgent, subagentSep, sessionID, model, permMode, effort string, orch *proto.OrchestratorConfig, validModes func(string, string) error, unsupportedOp func() error, unsupported func(string, string) error, modesUnsupported func() error, refusalFn func(string, string, map[string]any) error) error {
	if !capsModes {
		return modesUnsupported()
	}
	if model != "" && !capsModel || strings.Contains(sessionID, subagentSep) {
		return unsupportedOp()
	}
	if !orch.Empty() && agent != agyAgent {
		return unsupported(label, "Orchestrator")
	}
	if err := ValidateRuntimeOrchestratorModel(model, orch, refusalFn); err != nil {
		return err
	}
	return validModes(permMode, effort)
}

// ValidateRuntimeOrchestratorModel checks role IDs and any explicit base model.
func ValidateRuntimeOrchestratorModel(model string, orch *proto.OrchestratorConfig, refusalFn func(string, string, map[string]any) error) error {
	if err := orch.Validate(); err != nil {
		return refusalFn("invalid_orchestrator_model", err.Error(), nil)
	}
	if !orch.Empty() && model != "" && !proto.IsOrchestratorModelID(model) {
		return refusalFn("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
	}
	return nil
}

// ValidateRuntimeModesOrigin enforces guest and inbox restrictions for session.modes.
func ValidateRuntimeModesOrigin(model, permMode string, orch *proto.OrchestratorConfig, isGuest, isInbox bool) error {
	if isGuest {
		if model != "" {
			return fmt.Errorf("guest sessions cannot switch models")
		}
		if !orch.Empty() {
			return fmt.Errorf("guest sessions do not support orchestrator settings")
		}
		if permMode != "" && permMode != proto.ModeDefault {
			return fmt.Errorf("guest sessions only support default permission mode")
		}
	}
	if isInbox && (permMode == "auto" || permMode == proto.ModePlan) {
		return fmt.Errorf("Antigravity Inbox does not support %s mode", permMode)
	}
	return nil
}

// BuildRuntimeSendBase constructs the base session.send input map before launcher/cursor/steer augmentation.
func BuildRuntimeSendBase(sessionID, text, model, permMode string, images []proto.Image, clientMsgID string, syntheticSegment, isAgy, capsModel, enforceRO, isAssistant bool, rowPermMode, savedAgyMode string, modesUnsupported func() error) (map[string]any, error) {
	input := map[string]any{"session_id": sessionID, "text": text}
	if len(images) > 0 {
		input["images"] = images
	}
	if !syntheticSegment {
		input["client_msg_id"] = clientMsgID
	}
	if isAgy && capsModel && model != "" {
		input["model"] = model
	}
	if enforceRO {
		if permMode != "" && permMode != proto.ModeDefault {
			return nil, modesUnsupported()
		}
		input["mode"] = proto.ModeDefault
	} else if permMode != "" {
		input["mode"] = permMode
	} else if isAgy && !isAssistant {
		if mode := AgySendMode(rowPermMode, savedAgyMode); mode != "" {
			input["mode"] = mode
		}
	}
	return input, nil
}

// MarkConfirmedMissing attaches confirmed_missing=true to a not_found RPC error when locallyHeld is false.
func MarkConfirmedMissing(err error, codeNotFound string, locallyHeld func() bool) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound || locallyHeld() {
		return err
	}
	out := *re
	fields := map[string]any{}
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &fields) != nil {
		return err
	}
	fields["confirmed_missing"] = true
	if raw, merr := json.Marshal(fields); merr == nil {
		out.Data = raw
	}
	return &out
}

// DecodeRuntimeModesResponse unmarshals a companion session.modes JSON reply when err is nil.
func DecodeRuntimeModesResponse(out json.RawMessage, err error) (permMode, model, effort string) {
	if err == nil && len(out) > 0 {
		var res struct {
			PermissionMode string `json:"permission_mode"`
			Model          string `json:"model"`
			Effort         string `json:"effort"`
		}
		_ = json.Unmarshal(out, &res)
		return res.PermissionMode, res.Model, res.Effort
	}
	return "", "", ""
}

// SessionPermissionMode returns the PermissionMode for session id from rows, or "".
func SessionPermissionMode(rows []proto.Session, id string) string {
	for _, s := range rows {
		if s.SessionID == id {
			return s.PermissionMode
		}
	}
	return ""
}

// SessionStatus returns the Status for session id from rows, or proto.StatusUnknown.
func SessionStatus(rows []proto.Session, id string) string {
	for _, s := range rows {
		if s.SessionID == id {
			return s.Status
		}
	}
	return proto.StatusUnknown
}

// IsAgyDesktopSessionID reports whether id is a canonical Antigravity Desktop session ID.
func IsAgyDesktopSessionID(id string, isUUID func(string) bool) bool {
	_, ok := AgyDesktopConversation(strings.ToLower(strings.TrimSpace(id)), isUUID)
	return ok
}

// RuntimeSessionPrefixMatches reports whether session id belongs to a runtime's session ID namespace.
func RuntimeSessionPrefixMatches(runtimeID, agent, id, agyRemoteRuntimeID, agyRemotePrefix string) bool {
	if id == "" || runtimeID == "" {
		return false
	}
	if strings.HasPrefix(id, runtimeID+"-") {
		return true
	}
	if (runtimeID == AgyDesktopRuntimeID || agent == AgyDesktopRuntimeID) && strings.HasPrefix(id, AgyDesktopPrefix) {
		return true
	}
	return runtimeID == agyRemoteRuntimeID && strings.HasPrefix(id, agyRemotePrefix)
}

// TransformRawItemsBatch unmarshals field as []proto.Item, runs fn, and re-marshals only when changed.
func TransformRawItemsBatch(raw json.RawMessage, field string, fn func([]proto.Item) ([]proto.Item, bool)) json.RawMessage {
	var batch map[string]json.RawMessage
	var items []proto.Item
	if json.Unmarshal(raw, &batch) != nil || json.Unmarshal(batch[field], &items) != nil || len(items) == 0 {
		return raw
	}
	tagged, changed := fn(items)
	if !changed {
		return raw
	}
	b, err := json.Marshal(tagged)
	if err != nil {
		return raw
	}
	batch[field] = b
	out, err := json.Marshal(batch)
	if err != nil {
		return raw
	}
	return out
}

// PurgeOwnedSlices drops scoped keys and any slice elements matching drop for serial below cut.
func PurgeOwnedSlices[T any](recs map[string][]*T, minGen *map[int]uint64, serial int, cut uint64, drop func(*T, uint64) bool) {
	PurgeScopedKeys(recs, minGen, serial, cut)
	if serial <= 0 {
		return
	}
	c := (*minGen)[serial]
	for k, list := range recs {
		keep := list[:0]
		for _, r := range list {
			if drop(r, c) {
				continue
			}
			keep = append(keep, r)
		}
		if len(keep) == 0 {
			delete(recs, k)
		} else {
			recs[k] = keep
		}
	}
}

// MarshalRetirePayload builds the session.close JSON payload merging optional extra fields.
func MarshalRetirePayload(id string, extra ...map[string]any) (map[string]any, json.RawMessage, error) {
	payload := map[string]any{"session_id": id}
	if len(extra) > 0 {
		for k, v := range extra[0] {
			payload[k] = v
		}
	}
	params, err := json.Marshal(payload)
	return payload, params, err
}

// RetireDispatchCtx binds gen, leased, and Desktop membership revision onto ctx for runtime close calls.
func RetireDispatchCtx(ctx context.Context, isDesktop bool, gen uint64, leased bool, memRev uint64) context.Context {
	if isDesktop {
		return WithRuntimeDesktopDispatchCtx(ctx, gen, leased, memRev)
	}
	return WithRuntimeDispatchCtx(ctx, gen, leased)
}

// RetireRowVersionMismatch reports why row fails a guarded retirement version/timestamp check, or "" when it matches.
func RetireRowVersionMismatch(row proto.Session, hasExpectedRev bool, expectedRev int64, expectedUpdatedAt time.Time) string {
	if hasExpectedRev && row.Rev != expectedRev {
		return "session activity version changed"
	}
	if !expectedUpdatedAt.IsZero() && !row.UpdatedAt.IsZero() && row.UpdatedAt.After(expectedUpdatedAt) {
		return "session activity timestamp changed"
	}
	return ""
}

// RetireResultToken extracts retirement_token from a session.close response map.
func RetireResultToken(res any) string {
	if m, ok := res.(map[string]any); ok {
		token, _ := m["retirement_token"].(string)
		return token
	}
	return ""
}
