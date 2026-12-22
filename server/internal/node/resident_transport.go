package node

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// LocalConfig gives the node's data and protocol endpoints independent locations.
type LocalConfig struct {
	DataDir             string
	AttachPath          string
	HookPath            string
	RuntimePath         string
	OnStandaloneClaimed func(context.Context)
}

// DefaultLocalConfig resolves the installed layout for the node being started.
func DefaultLocalConfig() LocalConfig {
	return LocalConfig{
		DataDir:     identity.HomeDir(),
		AttachPath:  AttachSocketPath(),
		HookPath:    nodeclient.SocketPath(),
		RuntimePath: RuntimeSocketPath(),
	}
}

// ResidentTransport owns the public listeners and their run lock for the
// resident's lifetime, including the descriptor handover through exec.
type ResidentTransport struct {
	config  LocalConfig
	sockets *socketOwner
	reload  *ResidentReload
}

// SetReload attaches the resident's reload coordinator for bundle_update.* calls in standby.
func (t *ResidentTransport) SetReload(reload *ResidentReload) {
	t.reload = reload
}

func newResidentTransport(config LocalConfig, lock *os.File) *ResidentTransport {
	return &ResidentTransport{
		config:  config,
		sockets: newSocketOwner(config.AttachPath+".run", lock, config.AttachPath, config.HookPath, config.RuntimePath),
	}
}

func OpenResidentTransport(ctx context.Context, config LocalConfig) (*ResidentTransport, error) {
	if transport, inherited, err := inheritedResidentTransport(config); inherited || err != nil {
		return transport, err
	}
	path := config.AttachPath
	lock, err := lockSocketRun(ctx, path+".run", socketLockWait)
	if errors.Is(err, link.ErrLocked) {
		return nil, fmt.Errorf("a resident node is already running (%s.run is locked)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("resident node lock: %w", err)
	}
	t := newResidentTransport(config, lock)
	if err := prepareResidentSocketDirs(config.DataDir); err != nil {
		t.Close()
		return nil, err
	}
	if err := t.sockets.listenLocked(ctx, path, false, nil); err != nil {
		t.Close()
		return nil, err
	}
	sweepLegacyResidentSocket(ctx, config)
	return t, nil
}

func (t *ResidentTransport) Close() { t.sockets.close(nil) }

func (o *socketOwner) close(sweep func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return
	}
	o.closed = true
	for _, endpoint := range o.endpoints {
		if endpoint.binding != nil {
			_ = endpoint.binding.Close()
		}
	}
	if sweep != nil {
		sweep()
	}
	if o.lock != nil {
		_ = o.lock.Close()
	}
}
