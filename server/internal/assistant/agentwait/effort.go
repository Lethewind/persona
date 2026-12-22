//persona:layer library
package agentwait

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agentModesMaxInputBytes = 16 << 10
	agentModesMaxModelLen   = 200
	effortRestoreTimeout    = 5 * time.Second
	// EffortPendingWait bounds how long agent_send holds a message while waiting for a queued
	// thinking-effort change on a busy session to settle before dispatching.
	EffortPendingWait = 30 * time.Second
	// EffortPendingPoll is the polling cadence while holding for pending_effort to settle.
	EffortPendingPoll = 250 * time.Millisecond
)

// DecodeAgentModesArgs strictly decodes and validates agent_modes JSON input.
func DecodeAgentModesArgs(args json.RawMessage) (machine, sessionID, model, effort, perm string, err error) {
	var a struct {
		Machine        string `json:"machine"`
		SessionID      string `json:"session_id"`
		Model          string `json:"model"`
		Effort         string `json:"effort"`
		PermissionMode string `json:"permission_mode"`
	}
	if len(args) > agentModesMaxInputBytes {
		return "", "", "", "", "", fmt.Errorf("arguments exceed %d bytes", agentModesMaxInputBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", "", "", "", "", fmt.Errorf("arguments: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", "", "", "", "", errors.New("arguments: exactly one JSON object is required")
	}
	machine = strings.TrimSpace(a.Machine)
	sessionID = strings.TrimSpace(a.SessionID)
	model = strings.TrimSpace(a.Model)
	effort = strings.TrimSpace(a.Effort)
	perm = strings.TrimSpace(a.PermissionMode)
	if model == "" && effort == "" && perm == "" {
		return "", "", "", "", "", errors.New("at least one of model, effort, or permission_mode is required")
	}
	if model != "" {
		if len(model) > agentModesMaxModelLen {
			return "", "", "", "", "", fmt.Errorf("model exceeds %d bytes", agentModesMaxModelLen)
		}
		if strings.ContainsFunc(model, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", "", "", "", "", errors.New("model cannot contain control characters")
		}
	}
	if effort, err = ValidateEffortValue(effort); err != nil {
		return "", "", "", "", "", err
	}
	if perm != "" && !slices.Contains(proto.PermissionModes, perm) {
		return "", "", "", "", "", fmt.Errorf("invalid permission_mode %q", perm)
	}
	return machine, sessionID, model, effort, perm, nil
}

// MarshalAgentModesProposal encodes the canonical approval payload for agent_modes.
func MarshalAgentModesProposal(machineID, sessionID, fromPerm, model, effort, perm string) (json.RawMessage, error) {
	p := map[string]string{"machine": machineID, "session_id": sessionID}
	for _, kv := range [][2]string{{"model", model}, {"effort", effort}, {"permission_mode", perm}} {
		if kv[1] != "" {
			p[kv[0]] = kv[1]
		}
	}
	if perm != "" && fromPerm != "" {
		p["from_permission_mode"] = fromPerm
	}
	return json.Marshal(p)
}

// FormatAgentModesChanges renders a concise summary of mode changes for cards and logs.
func FormatAgentModesChanges(fromPerm, model, effort, perm string) string {
	var parts []string
	if model != "" {
		parts = append(parts, "model="+model)
	}
	if effort != "" {
		parts = append(parts, "effort="+effort)
	}
	if perm != "" {
		if fromPerm != "" {
			parts = append(parts, fmt.Sprintf("permission_mode=%s→%s", fromPerm, perm))
		} else {
			parts = append(parts, "permission_mode="+perm)
		}
	}
	return strings.Join(parts, ", ")
}

// AgentModesNotes says what of an agent_modes change waits, from session.modes' reply: a permission restart (applied
// "restart"), a stopped session's saved settings ("resume"), a Claude Code effort (pending_effort), a model change the
// Agent's runtime queued for after its turn (queued: docs/protocol/protocol.md "Queuing a model change").
func AgentModesNotes(applied, pendingEffort string, queued bool) []string {
	var notes []string
	if applied == "restart" {
		notes = append(notes, "permission_mode restart queued for the end of the current turn")
	} else if applied == "resume" {
		notes = append(notes, "saved to take effect on next start")
	}
	if pendingEffort != "" {
		notes = append(notes, fmt.Sprintf("effort %s queued for the end of the current turn", pendingEffort))
	}
	if queued {
		notes = append(notes, "model change queued for the end of the current turn")
	}
	return notes
}

// ValidateEffortValue trims raw and checks that it is empty, "auto", or a known effort level.
func ValidateEffortValue(raw string) (string, error) {
	effort := strings.TrimSpace(raw)
	if effort == "" || effort == "auto" || slices.Contains(proto.CodexEffortLevels, effort) {
		return effort, nil
	}
	return "", fmt.Errorf("invalid effort %q", effort)
}

// ModesCapabilityRefusal rejects changes that the session's advertised Capabilities explicitly forbid.
// Nil capability pointers (older nodes) fall through to the node's own session.modes validation.
func ModesCapabilityRefusal(c proto.Session, label, machineName, model, effort, perm string) error {
	caps := c.Capabilities
	if caps == nil {
		return nil
	}
	withReason := func(msg string) error {
		if r := strings.TrimSpace(c.ReadOnlyReason); r != "" {
			return fmt.Errorf("%s (%s). Nothing changed", msg, r)
		}
		return fmt.Errorf("%s. Nothing changed", msg)
	}
	if perm != "" {
		if caps.PermissionModes != 0 {
			if !caps.PermissionModes.Has(perm) {
				return fmt.Errorf("%s on %s does not support permission_mode %q (supported: %s). Nothing changed",
					label, machineName, perm, strings.Join(caps.PermissionModes.List(), ", "))
			}
		} else if caps.Modes != nil && !*caps.Modes {
			return withReason(fmt.Sprintf("%s on %s does not support changing permission_mode via session.modes", label, machineName))
		}
	}
	if model != "" && caps.Model != nil && !*caps.Model {
		return withReason(fmt.Sprintf("%s on %s does not support changing model via session.modes", label, machineName))
	}
	if effort != "" {
		if len(c.Efforts) > 0 && effort != "auto" && !slices.Contains(c.Efforts, effort) {
			return fmt.Errorf("%s on %s does not support effort %q (supported: %s). Nothing changed",
				label, machineName, effort, strings.Join(c.Efforts, ", "))
		}
		if caps.Modes != nil && !*caps.Modes && len(c.Efforts) == 0 && (caps.Model == nil || !*caps.Model) {
			return withReason(fmt.Sprintf("%s on %s does not support changing effort via session.modes", label, machineName))
		}
	}
	return nil
}

// ValidateSendEffort checks whether an effort override on agent_send is allowed for session c.
// It fails closed for exit commands, stopped/offline/resumed sessions, and incompatible capabilities.
func ValidateSendEffort(c proto.Session, label, machineName, effort string, resume, isStopped, isExit bool) error {
	if effort == "" {
		return nil
	}
	if isExit {
		return errors.New("effort cannot be changed when stopping an Agent with /exit or /quit; nothing was sent")
	}
	if isStopped || c.Status == proto.StatusOffline {
		return errors.New("effort on agent_send only adjusts a running Agent; omit effort when resuming or starting an offline Agent")
	}
	if resume {
		return errors.New("effort on agent_send cannot be combined with resume")
	}
	return ModesCapabilityRefusal(c, label, machineName, "", effort, "")
}

func pendingEffortOf(c proto.Session) string {
	if c.PendingEffort == nil {
		return ""
	}
	return strings.TrimSpace(*c.PendingEffort)
}

// PriorEffortSnapshot captures both the confirmed and any pre-existing pending effort on c
// prior to applying a new effort override, so rollback preserves earlier owner choices.
func PriorEffortSnapshot(c proto.Session) (confirmed, pending string) {
	return strings.TrimSpace(c.Effort), pendingEffortOf(c)
}

// NeedsEffortApply reports whether applying effort requires a session.modes RPC on c.
// When a pending effort change is already queued on the session, this always returns true
// so the caller can replace or clear it (choosing the confirmed effort clears pending_effort).
func NeedsEffortApply(c proto.Session, effort string) bool {
	if effort == "" {
		return false
	}
	if pendingEffortOf(c) != "" {
		return true
	}
	if effort != "auto" && c.Effort != "" && strings.EqualFold(strings.TrimSpace(c.Effort), effort) {
		return false
	}
	return true
}

// ApplySendEffort invokes session.modes with the requested effort (and queue_effort: true so busy
// Claude terminal sessions queue the switch rather than refusing) before agent_send dispatches text.
// It rejects deferred stopped-session saves (applied="resume") and fails closed on node errors.
// It returns the receipt suffix, whether session state was mutated, whether the change is queued, and any error.
func ApplySendEffort(
	ctx context.Context,
	call func(ctx context.Context, params map[string]any, out any) error,
	c proto.Session,
	label, machineName, effort string,
) (note string, mutated bool, queued bool, err error) {
	if !NeedsEffortApply(c, effort) {
		return "", false, false, nil
	}
	var reply struct {
		Changed       *bool  `json:"changed"`
		Applied       string `json:"applied"`
		PendingEffort string `json:"pending_effort"`
	}
	params := map[string]any{
		"session_id":   c.SessionID,
		"effort":       effort,
		"queue_effort": true,
	}
	if err := call(ctx, params, &reply); err != nil {
		return "", false, false, fmt.Errorf("%s on %s: %w; nothing was sent", label, machineName, err)
	}
	if reply.Applied == "resume" {
		return "", false, false, fmt.Errorf("%s on %s stopped and deferred effort %s to next start; nothing was sent", label, machineName, effort)
	}
	if reply.PendingEffort != "" {
		return fmt.Sprintf(" Effort %s queued for end of current turn.", reply.PendingEffort), true, true, nil
	}
	if reply.Changed != nil && !*reply.Changed {
		return "", false, false, nil
	}
	return fmt.Sprintf(" Effort set to %s.", effort), true, false, nil
}

// WaitPendingEffort polls the session row until pending_effort settles (confirming requestedEffort or
// completing an observed pending-to-clear transition), fails (EffortChangeFailed), stops/goes offline,
// or exceeds budget. Requiring either a matching confirmed effort or an observed pending_effort prevents
// treating a lagging pre-pending fleet cache row as settled or superseded.
func WaitPendingEffort(
	ctx context.Context,
	poll func(ctx context.Context) (proto.Session, error),
	isStopped func(proto.Session) bool,
	requestedEffort string,
	budget, interval time.Duration,
) (proto.Session, error) {
	if budget <= 0 {
		budget = EffortPendingWait
	}
	if interval <= 0 {
		interval = EffortPendingPoll
	}
	wctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var last proto.Session
	sawPending := false
	req := strings.TrimSpace(requestedEffort)
	check := func() (done bool, err error) {
		cur, perr := poll(wctx)
		if perr != nil {
			return true, perr
		}
		last = cur
		if cur.EffortChangeFailed {
			return true, errors.New("queued effort change failed on the Agent; nothing was sent")
		}
		if (isStopped != nil && isStopped(cur)) || cur.Status == proto.StatusOffline {
			return true, errors.New("the Agent stopped while waiting for queued effort to apply; nothing was sent")
		}
		if pendingEffortOf(cur) != "" {
			sawPending = true
			return false, nil
		}
		curEffort := strings.TrimSpace(cur.Effort)
		if !sawPending && req != "" && req != "auto" && curEffort != "" && !strings.EqualFold(curEffort, req) {
			return false, nil
		}
		return true, nil
	}
	if done, err := check(); done {
		return last, err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-wctx.Done():
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return last, errors.New("timed out waiting for queued effort change to apply while the Agent is busy; retry once the turn finishes (nothing was sent)")
		case <-ticker.C:
			if done, err := check(); done {
				return last, err
			}
		}
	}
}

// ErrEffortSuperseded indicates another effort choice took effect while waiting for pending_effort to clear.
var ErrEffortSuperseded = errors.New("effort changed while waiting")

// FormatSendMsgID formats a client_msg_id for agent_send with the wait_ or asend_ route prefix.
func FormatSendMsgID(withWait bool, hex string) string {
	if withWait {
		return "wait_" + hex
	}
	return "asend_" + hex
}

// CheckSettledEffort verifies that a session row whose pending_effort just cleared actually reflects
// the requested effort (except "auto", or when the row does not report a confirmed effort).
func CheckSettledEffort(settled proto.Session, requested string) error {
	if settled.Effort != "" && requested != "" && requested != "auto" && !strings.EqualFold(strings.TrimSpace(settled.Effort), requested) {
		return fmt.Errorf("%w: the Agent's effort changed to %s while waiting for %s; nothing was sent", ErrEffortSuperseded, settled.Effort, requested)
	}
	return nil
}

// SendWithEffortWait dispatches a message with wait_for_effort enabled and, if the node refuses with
// effort_change_pending (delivered: "none"), waits for pending_effort to settle, verifies the settled
// effort and target invariants via revalidate, and retries with a fresh client_msg_id (#10428).
func SendWithEffortWait(
	ctx context.Context,
	poll func(ctx context.Context) (proto.Session, error),
	revalidate func(ctx context.Context) error,
	send func(ctx context.Context, params map[string]any) error,
	rotateMsgID func() string,
	isPendingErr func(error) bool,
	isStopped func(proto.Session) bool,
	requestedEffort string,
	params map[string]any,
	budget, interval time.Duration,
) error {
	const maxRetries = 3
	deadline := time.Now().Add(budget)
	if budget <= 0 {
		deadline = time.Now().Add(EffortPendingWait)
	}
	for attempt := 0; ; attempt++ {
		err := send(ctx, params)
		if err == nil || isPendingErr == nil || !isPendingErr(err) || attempt >= maxRetries {
			return err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return err
		}
		settled, werr := WaitPendingEffort(ctx, poll, isStopped, requestedEffort, rem, interval)
		if werr != nil {
			return werr
		}
		if err := CheckSettledEffort(settled, requestedEffort); err != nil {
			return err
		}
		if revalidate != nil {
			if err := revalidate(ctx); err != nil {
				return err
			}
		}
		if rotateMsgID != nil {
			params["client_msg_id"] = rotateMsgID()
		}
	}
}

// CompensateSendEffort handles confirmed post-modes send failure so neither a confirmed nor a
// queued effort mutation is left silently behind, and any pre-existing owner pending_effort is
// restored instead of clobbered. It decodes the restore reply to report whether restoration itself
// remains queued or deferred.
func CompensateSendEffort(
	ctx context.Context,
	call func(ctx context.Context, params map[string]any, out any) error,
	latest proto.Session,
	priorConfirmed, priorPending, requestedEffort string,
	queued, stopped bool,
	sendErr error,
	unknownOutcome bool,
) error {
	if sendErr == nil || errors.Is(sendErr, ErrEffortSuperseded) {
		return sendErr
	}
	priorConf := strings.TrimSpace(priorConfirmed)
	priorPend := strings.TrimSpace(priorPending)
	restoreTarget := priorConf
	if priorPend != "" {
		restoreTarget = priorPend
	}
	cur := strings.TrimSpace(latest.Effort)
	curPending := pendingEffortOf(latest)
	if curPending == "" && priorPend == "" && cur != "" && strings.EqualFold(cur, priorConf) {
		return sendErr
	}
	canRestore := false
	if !unknownOutcome && !stopped && latest.Status != proto.StatusOffline && restoreTarget != "" && !strings.EqualFold(restoreTarget, requestedEffort) {
		if queued {
			// Restore only if no intervening edit replaced our queued choice.
			canRestore = (curPending == "" || strings.EqualFold(curPending, requestedEffort)) &&
				(cur == "" || strings.EqualFold(cur, priorConf) || strings.EqualFold(cur, requestedEffort))
		} else {
			// Also restore if our request cleared a pre-existing owner pending_effort (cur == priorConf == requestedEffort).
			canRestore = curPending == "" && (cur == "" || strings.EqualFold(cur, requestedEffort))
		}
	}
	if canRestore {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), effortRestoreTimeout)
		var reply struct {
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		}
		err := call(rctx, map[string]any{"session_id": latest.SessionID, "effort": restoreTarget, "queue_effort": true}, &reply)
		cancel()
		if err == nil {
			if reply.Applied == "resume" {
				return fmt.Errorf("%w (note: restoring prior effort %s was deferred to next start)", sendErr, restoreTarget)
			}
			if reply.PendingEffort != "" {
				return fmt.Errorf("%w (note: restoring prior effort %s remains queued on the session)", sendErr, reply.PendingEffort)
			}
			return sendErr
		}
	}
	if queued {
		return fmt.Errorf("%w (note: effort %s remains queued on the session)", sendErr, requestedEffort)
	}
	return fmt.Errorf("%w (note: session effort was already updated to %s)", sendErr, requestedEffort)
}
