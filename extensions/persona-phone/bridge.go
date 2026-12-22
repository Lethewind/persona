package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Timeout budgets matching SINGLE_APP_BRIDGE_DESIGN.md §1.6.2.
const (
	bridgeDevicesRPCTimeout = 8 * time.Second
	bridgeCancelRPCTimeout  = 3 * time.Second

	bridgeDeviceStateTimeoutMs  = 8000
	bridgeDeviceStateRPCTimeout = 10 * time.Second

	bridgeSessionTimeoutMs  = 8000
	bridgeSessionRPCTimeout = 10 * time.Second

	bridgeOtpConsumeTimeoutMs  = 8000
	bridgeOtpConsumeRPCTimeout = 10 * time.Second

	bridgeObserveTimeoutMs  = 15000
	bridgeObserveRPCTimeout = 18 * time.Second

	bridgeActionTimeoutMs  = 20000
	bridgeActionRPCTimeout = 23 * time.Second
)

var (
	errNoDevices            = errors.New("no online Persona Android phone is currently connected (the phone may be temporarily offline while screen-off/switching networks, or Remote Screen Control is turned off); check phone network, open Persona App › Settings › Connectors › This Phone (设置 › 连接器 › 这台手机), or run personaphone_doctor")
	errPermissionDenied     = errors.New("Persona Hub permission device.relay:phone_control is not granted; approve it in extension settings")
	errInvalidArgument      = errors.New("Persona Phone rejected the request")
	errDeviceNotFound       = errors.New("target Persona Android phone was not found")
	errDeviceOffline        = errors.New("target Persona Android phone is currently offline; check phone network and Persona App, or run personaphone_doctor")
	errDeviceDisconnected   = errors.New("target Persona Android phone disconnected mid-call")
	errControlDisabled      = errors.New("remote screen control is turned off on this phone; enable it in Persona App › Settings › Connectors › This Phone (设置 › 连接器 › 这台手机)")
	errAccessibilityOffline = errors.New("Accessibility Service is not enabled on this phone; enable Persona Remote Control in Android Accessibility settings (无障碍设置)")
	errDeviceBusy           = errors.New("target Persona Android phone control queue is busy")
	errTimeout              = errors.New("Persona Phone control operation timed out")
	errCancelled            = errors.New("Persona Phone control operation was cancelled")
	errConflict             = errors.New("Persona Phone rejected the action for the current task state (409)")
	errNotFound             = errors.New("Persona Phone could not find that task (404)")
	errForbidden            = errors.New("Persona Phone denied access (403)")
	errRateLimited          = errors.New("Persona Phone rate-limited requests (429); wait before retrying")
	errUnavailable          = errors.New("Persona Phone Hub bridge is unavailable")
)

type hubClient interface {
	Call(ctx context.Context, method string, params, out any) error
	Invalidate(string) error
	ModelComplete(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
	DeviceRelayDevices(context.Context, wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error)
	DeviceRelayCall(context.Context, wire.DeviceRelayCallParams) (wire.DeviceRelayCallResult, error)
	DeviceRelayCancel(context.Context, wire.DeviceRelayCancelParams) (wire.DeviceRelayCancelResult, error)
	AssistantEvent(context.Context, wire.AssistantEventParams) (wire.AssistantEventResult, error)
}

var _ hubClient = (*ext.Hub)(nil)

type bridgeError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter int
	Err        error
}

func (e *bridgeError) Error() string {
	base := ""
	if e.Err != nil {
		base = e.Err.Error()
	}
	if e.Status == 429 && e.RetryAfter > 0 {
		if e.Message != "" {
			return fmt.Sprintf("Persona Phone rate-limited requests (429, retry after %ds): %s", e.RetryAfter, e.Message)
		}
		return fmt.Sprintf("Persona Phone rate-limited requests (429); wait %d seconds before retrying", e.RetryAfter)
	}
	if e.Message != "" {
		if base == "" {
			if e.Code != "" {
				return fmt.Sprintf("%s: %s", e.Code, e.Message)
			}
			return e.Message
		}
		if e.Code != "" {
			return fmt.Sprintf("%s (%s): %s", base, e.Code, e.Message)
		}
		return fmt.Sprintf("%s: %s", base, e.Message)
	}
	if e.Code != "" {
		if base == "" {
			return e.Code
		}
		return fmt.Sprintf("%s (%s)", base, e.Code)
	}
	return base
}

func (e *bridgeError) Unwrap() error { return e.Err }

func mapBridgeCode(code, message string) error {
	c := strings.TrimSpace(code)
	m := clipText(strings.TrimSpace(message), 300)
	switch c {
	case relayErrorPermissionDenied:
		return &bridgeError{Status: 403, Code: c, Message: m, Err: errPermissionDenied}
	case relayErrorInvalidParams, "invalid":
		return &bridgeError{Status: 400, Code: c, Message: m, Err: errInvalidArgument}
	case relayErrorDeviceNotFound:
		return &bridgeError{Status: 404, Code: c, Message: m, Err: errDeviceNotFound}
	case relayErrorDeviceOffline:
		return &bridgeError{Status: 503, Code: c, Message: m, Err: errDeviceOffline}
	case relayErrorDeviceDisconnected:
		return &bridgeError{Status: 503, Code: c, Message: m, Err: errDeviceDisconnected}
	case relayErrorChannelUnavailable, relayErrorControlDisabled:
		return &bridgeError{Status: 403, Code: c, Message: m, Err: errControlDisabled}
	case relayErrorAccessibilityOffline:
		return &bridgeError{Status: 503, Code: c, Message: m, Err: errAccessibilityOffline}
	case relayErrorBusy:
		return &bridgeError{Status: 429, Code: c, Message: m, Err: errDeviceBusy}
	case relayErrorTimeout:
		return &bridgeError{Status: 504, Code: c, Message: m, Err: errTimeout}
	case relayErrorCancelled:
		return &bridgeError{Status: 499, Code: c, Message: m, Err: errCancelled}
	case relayErrorResponseTooLarge:
		return &bridgeError{Status: 503, Code: c, Message: m, Err: errUnavailable}
	default:
		return &bridgeError{Status: 503, Code: c, Message: m, Err: errUnavailable}
	}
}

func mapRPCError(err error) error {
	if err == nil {
		return nil
	}
	var be *bridgeError
	if errors.As(err, &be) {
		return err
	}
	var extErr *ext.Error
	if errors.As(err, &extErr) {
		if extErr.Code != "" {
			return mapBridgeCode(extErr.Code, extErr.Message)
		}
		return &bridgeError{Status: 503, Message: clipText(extErr.Message, 300), Err: errUnavailable}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &bridgeError{Status: 504, Code: relayErrorTimeout, Message: "RPC deadline exceeded", Err: errTimeout}
	}
	if errors.Is(err, context.Canceled) {
		return &bridgeError{Status: 499, Code: relayErrorCancelled, Message: "RPC cancelled", Err: errCancelled}
	}
	if errors.Is(err, ext.ErrClosed) {
		return &bridgeError{Status: 503, Code: "closed", Message: "Hub RPC connection closed", Err: errUnavailable}
	}
	return &bridgeError{Status: 503, Message: clipText(err.Error(), 300), Err: errUnavailable}
}

// phoneControlBridge wraps Persona Hub's generic device.relay.* Plugin-Protocol RPC methods
// bound strictly to channel "phone_control".
type phoneControlBridge struct {
	hub hubClient
}

func newPhoneControlBridge(hub hubClient) *phoneControlBridge {
	if hub == nil {
		return nil
	}
	return &phoneControlBridge{hub: hub}
}

func newCallID() string {
	return "pc_" + randomHex(8)
}

func (b *phoneControlBridge) ListDevices(ctx context.Context) ([]wire.DeviceRelayDevice, error) {
	if b == nil || b.hub == nil {
		return nil, errUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, bridgeDevicesRPCTimeout)
	defer cancel()
	res, err := b.hub.DeviceRelayDevices(callCtx, wire.DeviceRelayDevicesParams{
		Channel: phoneControlChannel,
	})
	if err != nil {
		return nil, mapRPCError(err)
	}
	return res.Devices, nil
}

func encodeRelayPayload(op, idempotencyKey string, args any) (json.RawMessage, error) {
	op = strings.TrimSpace(op)
	if op == "" {
		return nil, fmt.Errorf("%w: op is required", errInvalidArgument)
	}
	rawArgs := json.RawMessage("{}")
	if args != nil {
		encoded, err := json.Marshal(args)
		if err != nil {
			return nil, fmt.Errorf("%w: failed to encode %s args", errInvalidArgument, op)
		}
		trimmed := bytes.TrimSpace(encoded)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			if trimmed[0] != '{' {
				return nil, fmt.Errorf("%w: %s args must be a JSON object", errInvalidArgument, op)
			}
			rawArgs = trimmed
		}
	}
	rawPayload, err := json.Marshal(phoneControlRelayPayload{
		Op:             op,
		IdempotencyKey: strings.TrimSpace(idempotencyKey),
		Args:           rawArgs,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: failed to encode %s relay payload", errInvalidArgument, op)
	}
	return rawPayload, nil
}

func (b *phoneControlBridge) callOp(
	ctx context.Context,
	deviceID, op, callID, idempotencyKey string,
	timeoutMs int,
	rpcTimeout time.Duration,
	args any,
	out any,
) error {
	if b == nil || b.hub == nil {
		return errUnavailable
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return fmt.Errorf("%w: device_id is required", errInvalidArgument)
	}
	if callID == "" {
		callID = newCallID()
	}
	rawPayload, err := encodeRelayPayload(op, idempotencyKey, args)
	if err != nil {
		return err
	}

	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()

	res, err := b.hub.DeviceRelayCall(callCtx, wire.DeviceRelayCallParams{
		DeviceID:  wire.DeviceRelayDeviceID(deviceID),
		Channel:   phoneControlChannel,
		CallID:    wire.DeviceRelayCallID(callID),
		TimeoutMs: timeoutMs,
		Payload:   wire.DeviceRelayPayload(rawPayload),
	})
	if err != nil {
		if ctx.Err() != nil {
			reason := "caller_cancelled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = "timeout"
			}
			b.cancelBestEffort(deviceID, callID, reason)
		} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			b.cancelBestEffort(deviceID, callID, "timeout")
		}
		return mapRPCError(err)
	}
	if res.Channel != "" && res.Channel != phoneControlChannel {
		return &bridgeError{
			Status:  503,
			Code:    "channel_mismatch",
			Message: fmt.Sprintf("unexpected relay channel %q for %s", res.Channel, op),
			Err:     errUnavailable,
		}
	}
	if res.DeviceID != "" && string(res.DeviceID) != deviceID {
		return &bridgeError{
			Status:  503,
			Code:    "device_mismatch",
			Message: fmt.Sprintf("unexpected relay device %q for %s", res.DeviceID, op),
			Err:     errUnavailable,
		}
	}
	if !res.Ok {
		if res.Error != nil {
			return mapBridgeCode(res.Error.Code, res.Error.Message)
		}
		return &bridgeError{Status: 503, Message: fmt.Sprintf("phone control %s failed without error details", op), Err: errUnavailable}
	}
	trimmedResult := bytes.TrimSpace([]byte(res.Result))
	if out != nil && len(trimmedResult) > 0 && !bytes.Equal(trimmedResult, []byte("null")) {
		if err := json.Unmarshal(trimmedResult, out); err != nil {
			return &bridgeError{Status: 503, Message: fmt.Sprintf("invalid %s JSON result from phone", op), Err: errUnavailable}
		}
	}
	return nil
}

func (b *phoneControlBridge) cancelBestEffort(deviceID, callID, reason string) {
	deviceID = strings.TrimSpace(deviceID)
	callID = strings.TrimSpace(callID)
	if b == nil || b.hub == nil || deviceID == "" || callID == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.Background(), bridgeCancelRPCTimeout)
	defer cancel()
	_, _ = b.hub.DeviceRelayCancel(cctx, wire.DeviceRelayCancelParams{
		DeviceID: wire.DeviceRelayDeviceID(deviceID),
		Channel:  phoneControlChannel,
		CallID:   wire.DeviceRelayCallID(callID),
		Reason:   reason,
	})
}

func (b *phoneControlBridge) Cancel(ctx context.Context, deviceID, callID, reason string) error {
	if b == nil || b.hub == nil {
		return errUnavailable
	}
	deviceID = strings.TrimSpace(deviceID)
	callID = strings.TrimSpace(callID)
	if deviceID == "" || callID == "" {
		return nil
	}
	if reason == "" {
		reason = "caller_cancelled"
	}
	callCtx, cancel := context.WithTimeout(ctx, bridgeCancelRPCTimeout)
	defer cancel()
	_, err := b.hub.DeviceRelayCancel(callCtx, wire.DeviceRelayCancelParams{
		DeviceID: wire.DeviceRelayDeviceID(deviceID),
		Channel:  phoneControlChannel,
		CallID:   wire.DeviceRelayCallID(callID),
		Reason:   reason,
	})
	return mapRPCError(err)
}

func (b *phoneControlBridge) DeviceState(ctx context.Context, deviceID string) (deviceResponse, error) {
	var out deviceResponse
	err := b.callOp(
		ctx, deviceID, phoneControlOpDeviceState, newCallID(), "",
		bridgeDeviceStateTimeoutMs, bridgeDeviceStateRPCTimeout,
		map[string]any{}, &out,
	)
	return out, err
}

func (b *phoneControlBridge) Observe(ctx context.Context, deviceID, callID string, req screenObserveRequest) (screenObserveResponse, error) {
	var out screenObserveResponse
	err := b.callOp(
		ctx, deviceID, phoneControlOpObserve, callID, "",
		bridgeObserveTimeoutMs, bridgeObserveRPCTimeout,
		req, &out,
	)
	return out, err
}

func (b *phoneControlBridge) Action(ctx context.Context, deviceID, callID, idempotencyKey string, req screenActionRequest) (screenActionResponse, error) {
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	var out screenActionResponse
	err := b.callOp(
		ctx, deviceID, phoneControlOpAction, callID, idempotencyKey,
		bridgeActionTimeoutMs, bridgeActionRPCTimeout,
		req, &out,
	)
	return out, err
}

func (b *phoneControlBridge) Session(ctx context.Context, deviceID string, req screenSessionRequest) (screenSessionResponse, error) {
	var out screenSessionResponse
	err := b.callOp(
		ctx, deviceID, phoneControlOpSession, newCallID(), "",
		bridgeSessionTimeoutMs, bridgeSessionRPCTimeout,
		req, &out,
	)
	return out, err
}

func (b *phoneControlBridge) ConsumeOtp(ctx context.Context, deviceID, callID, idempotencyKey string, req otpConsumeRequest) (otpConsumeResponse, error) {
	var out otpConsumeResponse
	err := b.callOp(
		ctx, deviceID, phoneControlOpOtpConsume, callID, idempotencyKey,
		bridgeOtpConsumeTimeoutMs, bridgeOtpConsumeRPCTimeout,
		req, &out,
	)
	return out, err
}
