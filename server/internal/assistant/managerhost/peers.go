//persona:layer application
package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

type LocalBus interface {
	Answer(context.Context, string, json.RawMessage) (json.RawMessage, error)
	TellLocal(string, json.RawMessage)
	Connected() bool
}

type Cards interface {
	AskCard(context.Context, proto.Interaction) (proto.Resolution, error)
	AskPreparedCard(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error)
}

type SecretFill interface {
	SecretFillReady(context.Context, string) error
	ApproveSecretFill(context.Context, string, string, string, string, []string, proto.SecretHandoffInput) (string, string, error)
}

type Recording interface {
	ServeSocket(http.ResponseWriter, *http.Request)
	RecordingCapture() recordinghost.Capture
}

type Assistant interface {
	DispatchCollabTurn(context.Context, collabwire.TurnDispatchRequest, func(context.Context) error) (collabwire.TurnDispatchOutput, error)
	Cards
	SecretFill
	Recording
}

type Peers struct {
	host       atomic.Pointer[generation]
	report     func(error)
	runDevices func(context.Context) error
	startGate  <-chan struct{}
}

// SetStartGate delays launching devices and extension hosts until ready closes (Stage-B post-Confirm).
func (peers *Peers) SetStartGate(ready <-chan struct{}) {
	if peers != nil {
		peers.startGate = ready
	}
}

type generation struct {
	devicePorts
	run func(context.Context) error
}

func New(opts devices.Options, report func(error)) (*Peers, *devices.Devices) {
	peers := &Peers{report: report}
	fleet := devices.New(peers.devices(opts))
	peers.runDevices = fleet.Run
	return peers, fleet
}

func (peers *Peers) NewExtensions(opts extmgr.Options, bus LocalBus, assistant Assistant) *extmgr.Manager {
	defer peers.contain()
	opts.Assistant, opts.AssistantEvent, opts.Connected = bus.Answer, bus.TellLocal, bus.Connected
	opts.DispatchCollabTurn = assistant.DispatchCollabTurn
	opts.Ask, opts.AskPrepared = assistant.AskCard, assistant.AskPreparedCard
	opts.SecretFillReady, opts.ApproveSecretFill = assistant.SecretFillReady, assistant.ApproveSecretFill
	opts.AssistantSocket, opts.RecordingCapture = assistant.ServeSocket, assistant.RecordingCapture
	host := extmgr.New(opts)
	peers.host.Store(&generation{host, host.Run})
	return host
}

func (peers *Peers) contain() {
	if failure := recover(); failure != nil {
		peers.report(fmt.Errorf("extension host panic (%T)\n%s", failure, debug.Stack()))
	}
}

func (peers *Peers) Run(ctx context.Context, stop context.CancelFunc, assistant func(context.Context) error) error {
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var joined sync.WaitGroup
	defer func() {
		stop()
		cancel()
		joined.Wait()
	}()
	startPeers := func() {
		joined.Go(func() { _ = peers.runDevices(lifetime) })
		if current := peers.host.Load(); current != nil {
			joined.Go(func() {
				defer peers.contain()
				defer peers.host.CompareAndSwap(current, nil)
				err := current.run(lifetime)
				if lifetime.Err() == nil {
					if err == nil {
						err = errors.New("extension host exited unexpectedly")
					}
					peers.report(err)
				}
			})
		}
	}
	if peers.startGate == nil {
		startPeers()
	} else {
		joined.Go(func() {
			select {
			case <-peers.startGate:
				if lifetime.Err() == nil {
					startPeers()
				}
			case <-lifetime.Done():
			}
		})
	}
	return assistant(ctx)
}
