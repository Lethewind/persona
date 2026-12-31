package sessionspatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Publisher orders offers across retries. A replacement connection starts with its own hello.
type Publisher struct{ attempt atomic.Uint64 }

// Tell preserves the event gate and ordinary notifications. Only a whole list can use pages.
func (s *Publisher) Tell(client *bus.Client, hello func() assistantwire.Hello, gate *rpc.SideEffectGate, event string, params any) error {
	if err := gate.TryPassOp("bus.tell:"+event, ""); err != nil {
		return err
	}
	raw, ok := params.(rpc.Marshaled)
	if event != assistantwire.EventFleetSessions || !ok {
		return client.Notify(event, params)
	}
	peer := client.Peer()
	if peer == nil {
		return bus.ErrOffline
	}
	limit := hello().SessionsPageBytes
	err := notifyList(peer, limit, s.attempt.Add(1), raw)
	if err != nil && client.Logf != nil && limit > 0 && len(raw)+assistantwire.FleetSessionsEnvelopeBytes > limit {
		client.Logf("fleet.sessions_page: delivery failed for %d encoded bytes", len(raw))
	}
	return err
}

// notifyList pins every call to the peer that advertised the limit. The ordinary event
// keeps its existing sender guard, including for older hubs that cannot take pages.
func notifyList(peer *rpc.Peer, limit int, attempt uint64, raw rpc.Marshaled) error {
	limit = min(limit, bus.MaxMessage)
	if peer.WriteLimit > 0 {
		limit = min(limit, peer.WriteLimit)
	}
	eventBytes := assistantwire.FleetSessionsEnvelopeBytes + len(raw)
	if peer.CallEpoch != nil {
		eventBytes += len(`,"epoch":9223372036854775807`)
	}
	if limit <= 0 || eventBytes <= limit {
		return peer.Notify(assistantwire.EventFleetSessions, raw)
	}
	if len(raw) > assistantwire.MaxFleetSessionsBytes {
		return rpc.ErrMessageTooLarge
	}
	var target assistantwire.FleetSessionsResync
	if err := json.Unmarshal(raw, &target); err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	p := assistantwire.FleetSessionsPage{
		MachineID: target.MachineID, Revision: hex.EncodeToString(sum[:]), Attempt: attempt, Size: len(raw),
		Offset: len(raw), Data: []byte{},
	}
	// Reserve the widest offset, manager call ID and writer epoch. These calls carry
	// no trace or lineage. Each three bytes of data cost four bytes of base64.
	const envelope = len("{\"id\":\"s-9223372036854775808\",\"method\":\"" + assistantwire.MethodFleetSessionsPage + "\",\"epoch\":9223372036854775807,\"params\":}\n")
	header, err := rpc.Marshal(p)
	if err != nil {
		return err
	}
	chunk := (min(limit, 1<<20) - envelope - len(header)) / 4 * 3
	if chunk <= 0 {
		return rpc.ErrMessageTooLarge
	}

	p.Offset = 0
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		ack, err := buswire.Call(ctx, peer, assistantwire.FleetSessionsPageMethod, p)
		cancel()
		if err != nil {
			return err
		}
		if ack.Next < 0 || ack.Next > p.Size || len(p.Data) != 0 && ack.Next != p.Offset+len(p.Data) {
			return errors.New("fleet.sessions_page: invalid progress")
		}
		if ack.Next == p.Size {
			return nil
		}
		p.Offset = ack.Next
		p.Data = raw[p.Offset:min(p.Offset+chunk, p.Size)]
	}
}
