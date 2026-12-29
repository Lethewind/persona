package apierr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrDeviceInventoryUnavailable marks a failed lookup before a target was selected.
var ErrDeviceInventoryUnavailable = errors.New("device inventory unavailable")

// DeliveryFailure determines what the owner of a failed send may do next.
// Reuse the session receipt states so every consumer uses the same vocabulary.
type DeliveryFailure = proto.SessionDeliveryState

const (
	DeliveryPermanentRefusal    = proto.SessionDeliveryRejected
	DeliveryNotReachedTransient = proto.SessionDeliveryNotSent
	DeliveryInDoubt             = proto.SessionDeliveryUnknown
)

func parseDeliveryData(raw json.RawMessage) (delivered string, retryable *bool, hasWriteEvidence bool) {
	if len(raw) == 0 {
		return "", nil, false
	}
	if raw[0] != '{' {
		return "", nil, true
	}
	var receipt proto.SessionSendReceipt
	var meta struct {
		Delivered json.RawMessage `json:"delivered"`
		Retryable *bool           `json:"retryable"`
	}
	if json.Unmarshal(raw, &receipt) != nil || json.Unmarshal(raw, &meta) != nil {
		return "", nil, true
	}
	if len(meta.Delivered) > 0 {
		if !bytes.Equal(bytes.TrimSpace(meta.Delivered), []byte(`"none"`)) {
			return "", nil, true
		}
		delivered = "none"
	}
	evidence := receipt.OK || receipt.Queued || receipt.Held || receipt.Waits || receipt.Compact || receipt.Compacted || receipt.Duplicate
	return delivered, meta.Retryable, evidence
}

// HasWriteEvidence reports explicit evidence that a write may already have reached the target
// (a dropped transport, a completed session write marker, or a positive/ambiguous/malformed receipt).
func HasWriteEvidence(err error) bool {
	var completed interface{ SessionWriteCompleted() bool }
	if errors.Is(err, rpc.ErrDropped) || errors.As(err, &completed) && completed.SessionWriteCompleted() {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		_, _, evidence := parseDeliveryData(re.Data)
		return evidence
	}
	return false
}

// HasInDoubtEvidence reports explicit write evidence or an explicit in-doubt RPC code.
func HasInDoubtEvidence(err error) bool {
	if HasWriteEvidence(err) {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case assistantwire.CodeChannelSendInDoubt, assistantwire.CodeChannelStartEpoch, assistantwire.CodeDeliveryUnknown,
			proto.CodeStartOutcomeUnknown, proto.CodeEchoUnconfirmed:
			return true
		}
	}
	return false
}

// IsRestartingRefusal reports a node_restarting refusal with no evidence of delivery.
func IsRestartingRefusal(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re != nil && re.Code == "node_restarting" &&
		ClassifyDeliveryError(err) == DeliveryNotReachedTransient
}

// IsHeldNotWritten reports an error proving nothing was written to the node
// and eligible to be held for reconnect delivery.
func IsHeldNotWritten(err error) bool {
	if ClassifyDeliveryError(err) != DeliveryNotReachedTransient {
		return false
	}
	if errors.Is(err, ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrSuspended) {
		return true
	}
	var re *rpc.Error
	return !errors.As(err, &re) ||
		re.Code == devicewire.CodeMachineOffline ||
		re.Code == devicewire.CodeNodeReconnecting ||
		re.Code == "node_restarting"
}

// ClassifyDeliveryError is for failed writes. Only a proven temporary refusal
// permits another attempt. An ambiguous receipt permits read-only lookup.
func ClassifyDeliveryError(err error) DeliveryFailure {
	if HasInDoubtEvidence(err) {
		return DeliveryInDoubt
	}
	if errors.Is(err, rpc.ErrMessageTooLarge) {
		return DeliveryPermanentRefusal
	}
	if errors.Is(err, rpc.ErrNotSent) {
		return DeliveryNotReachedTransient
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		delivered, retryable, _ := parseDeliveryData(re.Data)
		switch re.Code {
		case devicewire.CodeNodeClosed, devicewire.CodeDeadline:
			if delivered != "none" {
				return DeliveryInDoubt
			}
			if retryable != nil && !*retryable {
				return DeliveryPermanentRefusal
			}
			return DeliveryNotReachedTransient
		case devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting, devicewire.CodeNoDevice,
			assistantwire.CodeAssistantOffline, assistantwire.CodeTryAgain, "stale_connection", "hub_stopping":
			return DeliveryNotReachedTransient
		}
		if IsNodeBusyRefusal(re.Code) {
			return DeliveryNotReachedTransient
		}
		if re.Code != "" {
			return DeliveryPermanentRefusal
		}
	}
	switch {
	case errors.Is(err, ErrOffline), errors.Is(err, ErrReconnecting), errors.Is(err, ErrDeviceInventoryUnavailable), errors.Is(err, rpc.ErrSuspended):
		return DeliveryNotReachedTransient
	case errors.Is(err, rpc.ErrClosed), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return DeliveryInDoubt
	}
	// Older relays preserve only the canonical transport message.
	if err != nil {
		switch err.Error() {
		case rpc.ErrClosed.Error(), context.DeadlineExceeded.Error(), context.Canceled.Error(), io.EOF.Error():
			return DeliveryInDoubt
		case "not connected to the hub", "hub stopping", ErrOffline.Error(), ErrReconnecting.Error(), rpc.ErrSuspended.Error():
			return DeliveryNotReachedTransient
		}
	}
	return DeliveryPermanentRefusal
}

// ChannelSendUncertain is the send-once boundary shared by the claim owner
// and the sender. Unrecognized failures alone cannot release a durable claim.
func ChannelSendUncertain(err error) bool {
	if err == nil {
		return false
	}
	switch ClassifyDeliveryError(err) {
	case DeliveryInDoubt:
		return true
	case DeliveryNotReachedTransient:
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		delivered, _, _ := parseDeliveryData(re.Data)
		if delivered == "none" {
			return false
		}
		switch re.Code {
		case proto.CodeAgentStopped, "dialog_open", "input_draft", "not_delivered":
			return false
		}
	}
	return !errors.Is(err, rpc.ErrNotWritten)
}
