package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

const agyProfileDrainKind = "agy.profile_drain"

func drainLocalAgyProfile(home, id string) error {
	current, err := os.UserHomeDir()
	if err != nil || home != current {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, path := range []string{nodeclient.SocketPath(), nodeclient.LegacySocketPath()} {
		if path == "" {
			continue
		}
		entry, err := socketEntry(path)
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		line, err := nodeclient.DialAt(ctx, path, nodeclient.Request{Kind: agyProfileDrainKind, Name: id})
		if errors.Is(err, nodeclient.ErrNoNode) && probeSocket(ctx, path, nil) == nil {
			continue
		}
		var reply struct {
			Drained bool `json:"drained"`
		}
		if err != nil || json.Unmarshal(line, &reply) != nil || !reply.Drained {
			return errors.New("agy-profile: the local node could not confirm that profile workers stopped")
		}
		return nil
	}
	return nil
}

func (n *Node) drainDisabledAgyProfile(id string) bool {
	if !validAgyProfileID(id) {
		return false
	}
	profiles, err := loadAgyProfiles(n.home)
	if err != nil {
		return false
	}
	for _, profile := range profiles {
		if profile.ID == id && profile.Enabled {
			return false
		}
	}
	return n.drainAgyProfile(id) == nil
}

func (n *Node) trackAgyProfileCall(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	n.mu.Lock()
	if n.agyProfileCalls == nil {
		n.agyProfileCalls = make(map[string]map[chan struct{}]context.CancelFunc)
	}
	if n.agyProfileCalls[id] == nil {
		n.agyProfileCalls[id] = make(map[chan struct{}]context.CancelFunc)
	}
	n.agyProfileCalls[id][done] = cancel
	n.mu.Unlock()
	return ctx, func() {
		cancel()
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.agyProfileCalls[id], done)
		if len(n.agyProfileCalls[id]) == 0 {
			delete(n.agyProfileCalls, id)
		}
		close(done)
	}
}

func (n *Node) drainAgyProfile(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	n.mu.Lock()
	var pending []chan struct{}
	for done, stop := range n.agyProfileCalls[id] {
		stop()
		pending = append(pending, done)
	}
	n.mu.Unlock()
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	n.mu.Lock()
	pool := n.agyModelPool
	n.mu.Unlock()
	if pool != nil {
		pool.stopProfile(id)
	}
	if n.runtimes == nil {
		return nil
	}
	var peers []*rpc.Peer
	for _, host := range n.runtimes.ready() {
		if n.isBuiltinAgyRuntime(host) || host.localAgyRuntime() {
			peers = append(peers, host.peer)
		}
	}
	return profile.DrainPeers(ctx, peers, agyProfilePrefix+id)
}

func (pool *agyModelRunPool) stopProfile(id string) {
	pool.StopProfile(agyProfileScope(id))
}
