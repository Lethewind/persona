package logicalhistory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"net/http"
	"time"
)

const (
	DirectionClearHandoff = `{"clear":true}`

	clearConfirmationRequired = "segment_confirmation_required"
	clearConfirmationExpired  = string(assistantwire.SegmentConfirmExpired)
	clearTurnChanged          = string(assistantwire.SegmentTurnChanged)
	clearTurnUnverified       = string(assistantwire.SegmentTurnUnverified)
	ClearInteractionPending   = string(assistantwire.SegmentInteraction)
	clearInterruptUnconfirmed = string(assistantwire.SegmentInterruptUnknown)
	clearUnsupported          = "segment_clear_unsupported"
	clearIneligible           = "segment_clear_ineligible"
	clearEpochChanged         = "segment_clear_epoch_changed"
	clearUnavailable          = "segment_clear_unavailable"
	ClearNotLoggedIn          = "segment_clear_not_logged_in" // the node refused the new conversation's signed-out profile
)

type directionClearConfirmation struct {
	TurnID    assistantwire.SegmentTurnID `json:"turn_id"`
	ExpiresAt time.Time                   `json:"expires_at"`
}

type directionClearIntent struct {
	Target       convswitch.LogicalSwitchRequest `json:"target"`
	Confirmation *directionClearConfirmation     `json:"confirmation,omitempty"`
	SignedOut    string                          `json:"signed_out,omitempty"` // the pick Clear left: its profile is signed out
}

// DirectionClearIntent is the exported alias for the clear intent the root's switch book forwards.
type DirectionClearIntent = directionClearIntent

// The regular switch endpoint cannot accept this envelope. A previous manager has no runnable target at the top
// level and cannot activate a clear operation as a regular switch during a rollback.
type directionClearOperation struct {
	Clear *DirectionClearIntent `json:"direction_clear"`
}

// DirectionClearOperation is the exported alias for the clear envelope.
type DirectionClearOperation = directionClearOperation

type directionClearPreflight struct {
	Machine, Session, PhysicalMachine, PhysicalSession string
	Epoch                                              int64
	OperationID                                        assistantwire.DirectionClearOperationID
	Proof                                              directionClearConfirmation
	TokenHash                                          string
}

func clearPreflightKey(machine, session string) string {
	return "assistant.direction_clear." + logicalNodeOperation(&db.LogicalConversation{MachineID: machine, SessionID: session}, "preflight")
}

func clearTokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

// logicalNodeOperation derives the deterministic node operation name for a logical conversation and operation. It is
// the same pure digest the root's switch slice owns; that slice later names this component's copy.
func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	data, _ := json.Marshal([3]string{c.MachineID, c.SessionID, operation})
	digest := sha256.Sum256(data)
	return "segment-" + hex.EncodeToString(digest[:])
}

func ClearIntent(op *db.ConversationSwitch) *DirectionClearIntent {
	if op == nil {
		return nil
	}
	var p DirectionClearOperation
	_ = json.Unmarshal(op.Request, &p)
	return p.Clear
}

func (c *Component) DirectionClearRoutes() {
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/clear", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p assistantwire.DirectionClearRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if p.MachineID == "" || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch <= 0 {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		out, err := c.clearDirection(r.Context(), r.PathValue("id"), p)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		status := http.StatusOK
		switch {
		case out.Code != "":
			status = http.StatusConflict
		case out.Phase != assistantwire.DirectionClearAccepted:
			status = http.StatusAccepted
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		apierr.WriteJSON(w, out)
	})
}

func clearRefusal(ctx context.Context, out assistantwire.DirectionClearResponse, code string) assistantwire.DirectionClearResponse {
	out.Code = code
	key := code
	if code == assistantwire.CodeConversationBusy {
		key = "busy"
	}
	out.Message = i18n.T(i18n.From(ctx), "assistant-conversation_segments."+key, i18n.Args{"launcher": out.Launcher})
	return out
}

func (c *Component) DirectionClearEligible(ctx context.Context, id string) bool {
	if seat, ok := c.supervision.ActiveSupervisor(ctx, id); ok && seat.IsSpace() {
		return true
	}
	outside, ended, loaded := c.spaces.DirectionClearFacts(ctx, id)
	return loaded && !outside && !ended
}

func (c *Component) SupportsDirectionClear(machine string) bool {
	nodes, ok := c.PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, nodeproto.AssistantSegmentClear)
}

func (c *Component) directionClearTurn(ctx context.Context, machine, session string) (*assistantwire.DirectionClearTurn, error) {
	body, err := c.devices.PhysicalCall(ctx, PhysicalReadOnly, 0, nil, machine, "assistant.segment.turn", map[string]any{"session_id": session})
	if err != nil {
		return nil, err
	}
	var state assistantwire.DirectionClearTurn
	if err := json.Unmarshal(body, &state); err != nil {
		return nil, err
	}
	if !state.Status.Valid() {
		state.Status = assistantwire.DirectionClearTurnUnknown
	}
	return &state, nil
}

func (c *Component) issueClearConfirmation(ctx context.Context, p assistantwire.DirectionClearRequest, id, machine, session string, state *assistantwire.DirectionClearTurn) (string, error) {
	token := randomHex(32)
	proof := directionClearPreflight{Machine: string(p.MachineID), Session: id, PhysicalMachine: machine, PhysicalSession: session,
		Epoch: p.ExpectedEpoch, OperationID: p.OperationID, Proof: directionClearConfirmation{TurnID: state.TurnID, ExpiresAt: state.ExpiresAt}, TokenHash: clearTokenHash(token)}
	if err := c.host.Store().PutSetting(ctx, clearPreflightKey(string(p.MachineID), id), proof); err != nil {
		return "", err
	}
	return token, nil
}

func (c *Component) openClearConfirmation(ctx context.Context, p assistantwire.DirectionClearRequest, id, machine, session string) (*directionClearConfirmation, error) {
	var proof directionClearPreflight
	found, err := c.host.Store().Setting(ctx, clearPreflightKey(string(p.MachineID), id), &proof)
	if err != nil || !found {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(proof.TokenHash), []byte(clearTokenHash(p.ConfirmationToken))) != 1 || proof.Machine != string(p.MachineID) || proof.Session != id ||
		proof.PhysicalMachine != machine || proof.PhysicalSession != session || proof.Epoch != p.ExpectedEpoch || proof.OperationID != p.OperationID ||
		proof.Proof.TurnID == "" || !time.Now().Before(proof.Proof.ExpiresAt) {
		return nil, nil
	}
	return &proof.Proof, nil
}

func directionClearTurnAtRest(status assistantwire.DirectionClearTurnStatus) bool {
	switch status {
	case assistantwire.DirectionClearTurnIdle,
		assistantwire.DirectionClearTurnDone,
		assistantwire.DirectionClearTurnInterrupted,
		assistantwire.DirectionClearTurnOffline:
		return true
	default:
		return false
	}
}

func (c *Component) ClearHasInteraction(machine, id, physicalMachine, physicalSession string) bool {
	if c.supervision == nil {
		return false
	}
	for _, ix := range c.supervision.PendingInteractions() {
		if c.sameMachine(ix.MachineID, machine) && ix.SessionID == id ||
			c.sameMachine(ix.MachineID, physicalMachine) && ix.SessionID == physicalSession {
			return true
		}
	}
	return false
}

func (s *Component) clearDirection(ctx context.Context, id string, p assistantwire.DirectionClearRequest) (assistantwire.DirectionClearResponse, error) {
	out := assistantwire.DirectionClearResponse{OperationID: p.OperationID, Epoch: 1}
	rootMachine, operation := string(p.MachineID), string(p.OperationID)
	st, ok := s.host.Store().(LogicalSwitchStore)
	if !ok {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	if p.MachineID != s.platform.Settings(ctx).MachineID || !s.DirectionClearEligible(ctx, id) {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	c, err := s.host.LogicalConversation(ctx, st, rootMachine, id)
	if err != nil {
		return out, err
	}
	machine, session := rootMachine, id
	if c != nil {
		a, active := c.Active()
		if c.MachineID != rootMachine || c.SessionID != id || !active {
			return clearRefusal(ctx, out, clearIneligible), nil
		}
		out.Epoch, machine, session = c.Epoch, a.MachineID, a.SessionID
	}
	if old, err := st.ConversationSwitch(ctx, rootMachine, id, operation); err != nil {
		return out, err
	} else if old != nil {
		if ClearIntent(old) == nil || old.ExpectedEpoch != p.ExpectedEpoch {
			return clearRefusal(ctx, out, clearEpochChanged), nil
		}
		if c == nil {
			c, err = st.LogicalConversation(ctx, rootMachine, id)
			if err != nil {
				return out, err
			}
			if c == nil || c.Deleted {
				return out, db.ErrConversationDeleted
			}
		}
		return s.DirectionClearReceipt(ctx, st, c, old, out)
	}
	if !s.platform.SegmentsEnabled(ctx) {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	_, guest, err := s.supervision.GuestOf(ctx, rootMachine, id)
	if err != nil {
		return out, err
	}
	row, known := s.host.Session(ctx, rootMachine, id)
	if !known || !row.Assistant || row.PaneID != "" || row.LogicalPlaceholder || guest {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	if !s.SupportsDirectionClear(machine) {
		return clearRefusal(ctx, out, clearUnsupported), nil
	}
	state, err := s.directionClearTurn(ctx, machine, session)
	if err != nil {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	out.State = state
	if out.Epoch != p.ExpectedEpoch {
		return clearRefusal(ctx, out, clearEpochChanged), nil
	}
	if state.Status == assistantwire.DirectionClearTurnBlocked || row.PendingInteractions > 0 || s.ClearHasInteraction(rootMachine, id, machine, session) {
		return clearRefusal(ctx, out, ClearInteractionPending), nil
	}
	if c != nil && c.Switch != nil {
		return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
	}
	var proof *directionClearConfirmation
	if p.ConfirmationToken != "" {
		proof, err = s.openClearConfirmation(ctx, p, id, machine, session)
		if err != nil {
			return out, err
		}
		if proof == nil {
			return clearRefusal(ctx, out, clearConfirmationExpired), nil
		}
		if state.TurnID != proof.TurnID || state.Status != assistantwire.DirectionClearTurnWorking {
			return clearRefusal(ctx, out, clearTurnChanged), nil
		}
		if state.Reason != "" {
			return clearRefusal(ctx, out, string(state.Reason)), nil
		}
	} else if state.Status == assistantwire.DirectionClearTurnWorking {
		if state.TurnID == "" || state.ExpiresAt.IsZero() || state.Reason != "" {
			return clearRefusal(ctx, out, clearStoredCode(cmp.Or(string(state.Reason), clearTurnUnverified))), nil
		}
		out.ConfirmationToken, err = s.issueClearConfirmation(ctx, p, id, machine, session, state)
		if err != nil {
			return out, err
		}
		return clearRefusal(ctx, out, clearConfirmationRequired), nil
	} else if !directionClearTurnAtRest(state.Status) {
		return clearRefusal(ctx, out, clearStoredCode(cmp.Or(string(state.Reason), clearTurnUnverified))), nil
	} else if state.Reason != "" && state.Reason != assistantwire.SegmentTurnUnverified && state.Reason != assistantwire.SegmentTurnChanged {
		return clearRefusal(ctx, out, clearStoredCode(string(state.Reason))), nil
	} else if todoruntime.BackgroundRunning(row) {
		return clearRefusal(ctx, out, string(assistantwire.SegmentBackground)), nil
	} else if row.Starting || len(row.Queued) > 0 || (row.Compaction != nil && row.Compaction.State == proto.CompactionRunning) {
		return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
	}
	exec := models.ExecutionNow(machine, row, c)
	target := convswitch.LogicalSwitchRequest{OperationID: operation, ExpectedEpoch: p.ExpectedEpoch, MachineID: machine, Launcher: exec.Launcher,
		Runtime: exec.Runtime, Channel: exec.Channel, Model: exec.Model, Effort: exec.Effort, PermissionMode: cmp.Or(row.PermissionMode, exec.PermissionMode, "default")}
	if target.Launcher == "" {
		return clearRefusal(ctx, out, clearUnavailable), nil
	}
	// A pick saved in place out of a managed private profile left sends refused; Clear moves on where it last ran, and
	// says so once it commits (signedOut, clearSignedOutNotice).
	var signedOut string
	if ran, known := s.PhysicalDevices().Session(machine, session); known && s.models.Models().SignedOutFallback(ctx, machine, target.Launcher, ran.Launcher) {
		signedOut, target.Launcher, target.Runtime, target.Channel, target.Model, target.Effort = target.Launcher, ran.Launcher, "", "", "", ""
	}
	targetInfo, err := s.models.LogicalTarget(ctx, machine, target.Launcher, "")
	if err != nil {
		return out, err
	}
	if !targetInfo.SupervisionPolicy {
		return out, s.supervision.SupervisionRuntimeRefusal(ctx, machine)
	}
	target.ConfigDir, err = s.models.Models().SwitchConfigDir(ctx, targetInfo.Engine, "")
	if err != nil {
		return out, err
	}
	if c == nil {
		c, err = s.AdoptLogicalSwitchSource(ctx, st, rootMachine, id, row, known, false)
		if err != nil {
			return out, err
		}
	}
	if c == nil || c.Deleted || c.MachineID != rootMachine || c.SessionID != id {
		return clearRefusal(ctx, out, clearIneligible), nil
	}
	a, ok := c.Active()
	if !ok || a.MachineID != machine || a.SessionID != session || c.Epoch != p.ExpectedEpoch {
		out.Epoch = c.Epoch
		return clearRefusal(ctx, out, clearEpochChanged), nil
	}
	raw, err := json.Marshal(DirectionClearOperation{Clear: &DirectionClearIntent{Target: target, Confirmation: proof, SignedOut: signedOut}})
	if err != nil {
		return out, err
	}
	op := db.ConversationSwitch{OperationID: operation, ExpectedEpoch: p.ExpectedEpoch, SourceSegment: a.ID, Request: raw, Phase: "preparing"}
	if err := st.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, op); err != nil {
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return clearRefusal(ctx, out, assistantwire.CodeConversationBusy), nil
		}
		if errors.Is(err, db.ErrConversationEpoch) {
			return clearRefusal(ctx, out, clearEpochChanged), nil
		}
		return out, err
	}
	s.LogicalChanged()
	c.Switch = &op
	return s.DirectionClearReceipt(ctx, st, c, &op, out)
}

func (s *Component) DirectionClearReceipt(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, op *db.ConversationSwitch, out assistantwire.DirectionClearResponse) (assistantwire.DirectionClearResponse, error) {
	if op.Phase != "accepted" && op.Phase != "rejected" {
		if err := s.AdvanceDirectionClear(context.WithoutCancel(ctx), st, c, op.OperationID); err != nil {
			s.host.Logf("assistant: direction clear awaits reconciliation: %v", err)
		}
		s.historyFeed.HistoryWake()
		var err error
		op, err = st.ConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID)
		if err != nil || op == nil {
			return out, err
		}
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return out, err
		}
		if c == nil || c.Deleted {
			return out, db.ErrConversationDeleted
		}
	}
	out.Phase = assistantwire.DirectionClearPhase(op.Phase)
	if !out.Phase.Valid() {
		out.Phase = assistantwire.DirectionClearUnknown
	}
	out.Epoch, out.ClearFloorSeq, out.History = c.Epoch, c.ClearFloorSeq, c.History
	if c.ClearFloorAt != nil {
		out.ClearFloorAt = *c.ClearFloorAt
	}
	if out.Phase == assistantwire.DirectionClearRejected {
		if a, ok := c.Active(); ok && s.SupportsDirectionClear(a.MachineID) {
			out.State, _ = s.directionClearTurn(ctx, a.MachineID, a.SessionID)
		}
		if intent := ClearIntent(op); intent != nil && clearStoredCode(op.Error) == ClearNotLoggedIn {
			out.Launcher = intent.Target.Launcher // which connection's sign-in the refusal is about
		}
		out = clearRefusal(ctx, out, clearStoredCode(op.Error))
	}
	return out, nil
}

type DirectionClearFirstTurnKey struct{}

func (s *Component) directionClearContext(ctx context.Context, st LogicalConversationStore, conv *db.LogicalConversation) (context.Context, error) {
	a, active := conv.Active()
	switches, ok := st.(LogicalSwitchStore)
	if !active || !ok {
		return ctx, nil
	}
	handoff, err := convswitch.InputHandoff(ctx, switches, conv, a.ID)
	if err != nil || len(handoff) == 0 {
		return ctx, err
	}
	var h struct {
		Clear bool `json:"clear"`
	}
	if err := json.Unmarshal(handoff, &h); err != nil || !h.Clear {
		return ctx, err
	}
	return context.WithValue(ctx, DirectionClearFirstTurnKey{}, true), nil
}

func (s *Component) DirectionClearInProgress(ctx context.Context, machine, id string) bool {
	st, ok := s.host.Store().(LogicalConversationStore)
	if !ok || !s.supervision.SupervisionRoleOf(ctx, id).IsLeader() {
		return false
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	return err != nil || c != nil && ClearIntent(c.Switch) != nil
}

func clearStoredCode(reason string) string {
	switch reason {
	case clearConfirmationExpired, clearTurnChanged, clearTurnUnverified, ClearInteractionPending, clearInterruptUnconfirmed,
		clearUnsupported, clearIneligible, assistantwire.CodeConversationBusy, string(assistantwire.SegmentBackground), ClearNotLoggedIn:
		return reason
	default:
		return clearUnavailable
	}
}

// The existing switch row blocks dispatch at the public identity. The named lease gives the request and background
// sweeps one driver for the clear, including when another manager resumes it after a restart.
type directionClearLeaseStore interface {
	AcquireManagerBackgroundLease(context.Context, string, string, time.Duration) (*db.ManagerBackgroundLease, error)
	ReleaseManagerBackgroundLease(context.Context, *db.ManagerBackgroundLease) error
}

func (s *Component) AdvanceDirectionClear(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, operation string) error {
	leases, ok := st.(directionClearLeaseStore)
	if !ok {
		return s.host.Refusal(ctx, "unavailable")
	}
	name := "direction-clear:" + logicalNodeOperation(c, operation)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	lease, err := leases.AcquireManagerBackgroundLease(ctx, name, randomHex(16), LogicalLeaseTTL)
	if err != nil || lease == nil {
		return err
	}
	defer func() {
		release, done := context.WithTimeout(context.WithoutCancel(ctx), LogicalLeaseOpTimeout)
		defer done()
		_ = leases.ReleaseManagerBackgroundLease(release, lease)
	}()
	current, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil || current == nil || current.Switch == nil || current.Switch.OperationID != operation {
		return err
	}
	intent := ClearIntent(current.Switch)
	if intent == nil {
		return db.ErrConversationEpoch
	}
	if s.ExpireLogicalSwitch(ctx, st, current, time.Now()) {
		return nil
	}
	if !s.DirectionClearEligible(ctx, current.SessionID) {
		return s.RejectDirectionClear(ctx, st, current, clearIneligible)
	}
	if !s.SupportsDirectionClear(intent.Target.MachineID) {
		if s.devices.MachinePhysicallyOffline(ctx, intent.Target.MachineID) {
			return apierr.ErrOffline
		}
		return s.RejectDirectionClear(ctx, st, current, clearUnsupported)
	}
	return s.AdvanceLogicalSwitch(ctx, st, current, intent)
}

func (s *Component) RejectDirectionClear(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, reason string) error {
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, c.Epoch, reason)
	if cancelled {
		s.AfterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
		s.ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	}
	return err
}

func (c *Component) ResumeDirectionClearDeliveries(machine, session string) {
	c.schedule.WakeSchedule()
	c.delivery.WakeRelaysFor(machine, session)
}

func (s *Component) PrepareDirectionClear(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, intent *DirectionClearIntent) error {
	a, ok := c.Active()
	if !ok || a.ID != c.Switch.SourceSegment || a.MachineID != intent.Target.MachineID {
		return db.ErrConversationEpoch
	}
	var reason string
	switch {
	case !s.SupportsDirectionClear(a.MachineID):
		return apierr.ErrOffline
	case s.ClearHasInteraction(c.MachineID, c.SessionID, a.MachineID, a.SessionID):
		reason = ClearInteractionPending
	case intent.Confirmation != nil:
		var err error
		reason, err = s.interruptDirectionTurn(ctx, st, c, intent.Confirmation)
		if err != nil {
			return err
		}
	}
	if reason != "" {
		err := st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, "rejected", reason)
		if err == nil {
			s.LogicalChanged()
			s.ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
		}
		return err
	}
	// This receipt also lets the existing preparation claim proceed. The new segment's normal node context request
	// supplies current direction state on its first input, without a transcript handoff.
	return st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, json.RawMessage(DirectionClearHandoff))
}

// ClearSignedOutNotice tells conversation c, once its clear committed, that it continues on the connection the session
// last ran on because the picked one's new-conversation profile is signed out, and moves a direction pin on that one
// there too. It is dated after the clear floor, so the cleared feed shows it, and a clear that never commits writes none.
func (s *Component) ClearSignedOutNotice(ctx context.Context, c *db.LogicalConversation, operation string, intent *DirectionClearIntent) {
	if a, ok := c.Active(); ok && intent.SignedOut != "" && c.ClearFloorAt != nil {
		s.models.Models().SignedOutPinMoved(ctx, c.SessionID, intent.SignedOut, a.Launcher)
		text := i18n.T(s.host.Lang(ctx), "assistant-conversation_segments.clear_signed_out_notice", i18n.Args{"launcher": intent.SignedOut, "fallback": a.Launcher})
		_, _, _ = s.historyFeed.AppendFeedItem(ctx, "clear-signed-out-"+operation, true, c.SessionID, assistantwire.FeedNotice, "", assistantwire.FeedNoticeBody{Text: text}, c.ClearFloorAt.Add(time.Microsecond))
	}
}

func (s *Component) ActivateDirectionClear(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation) error {
	activation, ok := st.(interface {
		ActivateClearedConversationSegment(context.Context, string, string, string, int64, int) error
	})
	a, active := c.Active()
	if !ok || !active {
		return db.ErrConversationEpoch
	}
	end, err := s.LogicalSwitchTail(histguard.WithLiveRead(ctx), c, a)
	if err != nil {
		return err
	}
	return activation.ActivateClearedConversationSegment(ctx, c.MachineID, c.SessionID, c.Switch.OperationID, c.Epoch, end)
}

func (s *Component) interruptDirectionTurn(ctx context.Context, st LogicalSwitchStore, c *db.LogicalConversation, proof *directionClearConfirmation) (string, error) {
	if !time.Now().Before(proof.ExpiresAt) {
		return clearConfirmationExpired, nil
	}
	lease, current, err := s.AcquireLogicalLease(ctx, st, c.MachineID, c.SessionID, c.Epoch, db.LeaseControl, "assistant.segment.interrupt", "", false)
	if err != nil {
		return "", err
	}
	defer lease.Release()
	if current.Switch == nil || current.Switch.OperationID != c.Switch.OperationID {
		return "", db.ErrConversationEpoch
	}
	a, ok := current.Active()
	if !ok || a.ID != current.Switch.SourceSegment {
		return "", db.ErrConversationEpoch
	}
	data, err := s.devices.PhysicalCall(ctx, PhysicalLeased, 0, lease, a.MachineID, "assistant.segment.interrupt", map[string]any{
		"session_id": a.SessionID, "expected_turn_id": proof.TurnID, "expires_at": proof.ExpiresAt, "segment_epoch": current.Epoch,
	})
	if err != nil {
		var refusal *rpc.Error
		if errors.As(s.supervision.BusError(err), &refusal) {
			return clearStoredCode(refusal.Code), nil
		}
		return clearInterruptUnconfirmed, nil
	}
	var reply struct {
		Settled bool                                   `json:"settled"`
		Status  assistantwire.DirectionClearTurnStatus `json:"status"`
	}
	if json.Unmarshal(data, &reply) != nil || !reply.Settled || reply.Status != assistantwire.DirectionClearTurnIdle {
		return clearInterruptUnconfirmed, nil
	}
	return "", nil
}
