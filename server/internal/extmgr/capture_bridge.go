package extmgr

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
)

// The capture transport lives with the meetingbook capture projection so this
// package stays limited to extension lifecycle and generic host wiring. These
// aliases and forwarders preserve the Core seam's entry point without adding a
// second recording-specific implementation to the extension manager.
type CaptureBridge = meetingbook.CaptureBridge

// CaptureBridgeError is a classified capture bridge transport or protocol
// error. Its Code and Status methods expose the stable wire classification.
type CaptureBridgeError = meetingbook.CaptureBridgeError

// CaptureBridgeOption configures optional capture capabilities for one run.
type CaptureBridgeOption = meetingbook.CaptureBridgeOption

// ErrCaptureBridgeConfig says the bridge was constructed without its local
// socket or per-run token.
var ErrCaptureBridgeConfig = meetingbook.ErrCaptureBridgeConfig

// NewCaptureBridge builds the strongly typed Core capture client for one
// extension run. Production traffic is not switched to it in this change.
func NewCaptureBridge(socketPath, token string, opts ...CaptureBridgeOption) (meetingbook.CaptureBridgePort, error) {
	return meetingbook.NewCaptureBridge(socketPath, token, opts...)
}

// WithCaptureAskFromCaptions exposes AskFromCaptions on the returned capture.
func WithCaptureAskFromCaptions() CaptureBridgeOption {
	return meetingbook.WithCaptureAskFromCaptions()
}

// WithCaptureMarkOwnerAsked exposes MarkCaptureOwnerAsked on the returned
// capture.
func WithCaptureMarkOwnerAsked() CaptureBridgeOption {
	return meetingbook.WithCaptureMarkOwnerAsked()
}

// WithCaptureFeedEndWait bounds how long End waits for the extension to flush
// final lines and close the feed.
func WithCaptureFeedEndWait(d time.Duration) CaptureBridgeOption {
	return meetingbook.WithCaptureFeedEndWait(d)
}
