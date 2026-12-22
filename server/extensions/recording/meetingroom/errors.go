package meetingroom

import (
	"errors"
	"fmt"
)

// Stable sentinel errors the host adapter and tests match with errors.Is.
// They mirror the Core module's classifications without importing it.
var (
	// ErrNoDevice mirrors assistantwire.ErrNoDevice: the machine has no node.
	ErrNoDevice = errors.New("no such machine")
	// ErrClosed mirrors rpc.ErrClosed: the node link dropped mid-call.
	ErrClosed = errors.New("rpc: connection closed")
	// ErrPortMissing reports an orchestration method called without its port.
	ErrPortMissing = errors.New("meetingroom: required port is not configured")
	// ErrInvalidRequest reports a malformed command/body.
	ErrInvalidRequest = errors.New("meetingroom: invalid request")
	// ErrMeetingEnded reports a send into a room that is over.
	ErrMeetingEnded = errors.New("meeting room has ended")
	// ErrAsksFull mirrors the 100-question cap.
	ErrAsksFull = errors.New("meeting asks full")
	// ErrAskBusy mirrors the two-in-flight cap.
	ErrAskBusy = errors.New("meeting ask busy")
	// ErrOpIDReused mirrors a reused client operation id with a different body.
	ErrOpIDReused = errors.New("operation id reused with a different request")
)

// Delivery error codes. They are the same stable literals the Core module and
// node protocol use, so the host adapter can map classified RPC errors.
const (
	codeBadRequest     = "bad_request"
	codeMachineOffline = "machine_offline"
	codeNodeClosed     = "node_closed"
)

// deliveryError is a send failure classified for the Just-me rollback decision.
// Its fields are unexported; construct with NewDeliveryError.
type deliveryError struct {
	code         string
	status       int
	notDelivered bool
	cause        error
}

// NewDeliveryError builds a classified delivery failure. notDelivered is true
// when the message is known never to have reached the computer.
func NewDeliveryError(code string, notDelivered bool, cause error) error {
	return &deliveryError{code: code, notDelivered: notDelivered, cause: cause}
}

func (e *deliveryError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("meetingroom: %s: %v", e.code, e.cause)
	}
	return "meetingroom: " + e.code
}

// Unwrap exposes the cause for errors.Is.
func (e *deliveryError) Unwrap() error { return e.cause }

// Code returns the stable error code.
func (e *deliveryError) Code() string { return e.code }

// Status returns an optional HTTP status (0 when none).
func (e *deliveryError) Status() int { return e.status }

// NotDelivered reports the classified delivery outcome.
func (e *deliveryError) NotDelivered() bool { return e.notDelivered }

// codedError is the structural code surface sessionport.Error and the Core
// rpc.Error adapters can expose.
type codedError interface {
	Code() string
}

// notDeliveredError is an explicit classification a host adapter can provide.
type notDeliveredError interface {
	NotDelivered() bool
}

// sendNotDelivered reports errors where the message never reached the computer,
// so a provisional Just-me mark is safe to roll back. Timeouts and mid-flight
// drops where the turn may still run are NOT undelivered. It ports the Core
// sendNotDelivered predicate; an optional injected classifier (the host wires
// the real rpc classifier) is consulted first.
func sendNotDelivered(err error, classify func(error) bool) bool {
	if err == nil {
		return false
	}
	if classify != nil && classify(err) {
		return true
	}
	if nd, ok := err.(notDeliveredError); ok && nd.NotDelivered() {
		return true
	}
	if errors.Is(err, ErrNoDevice) || errors.Is(err, ErrClosed) {
		return true
	}
	var de *deliveryError
	if errors.As(err, &de) {
		return de.notDelivered
	}
	var ce codedError
	if errors.As(err, &ce) {
		switch ce.Code() {
		case codeBadRequest, codeMachineOffline, codeNodeClosed:
			return true
		}
	}
	return false
}
