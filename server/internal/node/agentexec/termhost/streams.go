package termhost

import (
	"sync"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Streams are the terminals one node connection streams to the hub, by session or pane address, and the local sockets
// that read along. It owns both with their locks: everything else asks it by name. The zero value is ready.
//
// Its lock is innermost: it is never held while another package is called, except for the match of Take.
type Streams struct {
	mu   sync.Mutex
	byID map[string]*Stream
	out  OutputHub
}

// Of is the stream of id, nil when it has none.
func (t *Streams) Of(id string) *Stream {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.byID[id]
}

// Set makes s the stream of id, stopping the one before it. The new one is registered before the old one is canceled.
func (t *Streams) Set(id string, s *Stream) {
	t.mu.Lock()
	old := t.byID[id]
	if s == nil {
		delete(t.byID, id)
	} else {
		if t.byID == nil {
			t.byID = map[string]*Stream{}
		}
		t.byID[id] = s
	}
	t.mu.Unlock()
	if old != nil && old != s {
		t.stop(old)
	}
}

// Unwatch stops the stream of id, if any.
func (t *Streams) Unwatch(id string) { t.Set(id, nil) }

// removeIfCurrent drops s when it still is the stream of id, and reports whether it was.
func (t *Streams) removeIfCurrent(id string, s *Stream) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byID[id] != s {
		return false
	}
	delete(t.byID, id)
	return true
}

// Take detaches the streams match picks by their id and hands them over, still running: End stops them. match runs
// under the lock and calls nothing of Streams.
func (t *Streams) Take(match func(id string) bool) map[string]*Stream {
	t.mu.Lock()
	defer t.mu.Unlock()
	taken := map[string]*Stream{}
	for id, s := range t.byID {
		if match(id) {
			taken[id] = s
			delete(t.byID, id)
		}
	}
	return taken
}

// End stops streams Take detached and tells the hub why, on peer when there is one.
func (t *Streams) End(peer *rpc.Peer, taken map[string]*Stream, why string) {
	for id, s := range taken {
		control := s.Driver() != nil || s.IsFit() // a fit gives its size back as its drive ends (fitmgr.go)
		t.stop(s)
		if peer != nil {
			_ = peer.Notify(endEvent, endedStream{SessionID: id, Error: why, Control: new(control)})
		}
	}
}

// stop revokes the stream's local readers and cancels it.
func (t *Streams) stop(s *Stream) {
	t.out.RevokeWatch(s.Output())
	s.CancelFunc()()
}

// anyLiveOutput reports whether some stream carries local output for this machine on this transport epoch.
func (t *Streams) anyLiveOutput(machineID string, epoch uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.byID {
		if s.Output().Live(machineID, epoch) {
			return true
		}
	}
	return false
}

// RevokeOutput drops every local reader: the connection ended, a reload froze admission, or the machine changed.
func (t *Streams) RevokeOutput() { t.out.RevokeAll() }
