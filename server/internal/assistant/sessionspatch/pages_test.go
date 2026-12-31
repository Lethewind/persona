package sessionspatch

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"math"
	"net"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestFleetSessionsPagesResume(t *testing.T) {
	const limit = 512
	msg := assistantwire.FleetSessions{
		MachineID: "box<&", Sessions: []proto.Session{{SessionID: "one", Title: strings.Repeat("é<&\"", 100)}, {SessionID: "two"}},
		Muted: []string{"two"}, Spaces: []assistantwire.FleetSpace{{Group: "group", Key: "first"}},
		TodosTold: []wireids.TodoID{"named"}, Incomplete: true,
	}
	raw, err := json.Marshal(msg)
	if err != nil || len(raw) < 2*limit {
		t.Fatalf("expected a multi-page snapshot, got %d bytes, %v", len(raw), err)
	}
	var list sessioncache.FleetList
	var received []byte
	var prefix, resumed, calls int
	for attempt := uint64(1); attempt <= 2; attempt++ {
		epoch := new(byte)
		a, b := net.Pipe()
		sender, receiver := rpc.New("s", a), rpc.New("h", b)
		sender.WriteLimit, receiver.ReadLimit = limit, limit
		sender.CallEpoch = func() int64 { return math.MaxInt64 }
		receiver.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			var page assistantwire.FleetSessionsPage
			if method != assistantwire.MethodFleetSessionsPage || json.Unmarshal(params, &page) != nil {
				return nil, errors.New("unexpected request")
			}
			if attempt == 1 && page.Offset != 0 {
				return nil, errors.New("interrupted")
			}
			if attempt == 2 && len(page.Data) > 0 && resumed == 0 {
				resumed = page.Offset
			}
			ack, err := list.Page(epoch, "manager", page, func(p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
				calls++
				if _, ok := sessioncache.DecodeRows(new(proto.SessionListDecoder), &p, rows, order); !ok || patches != 0 {
					return false
				}
				var encodeErr error
				received, encodeErr = json.Marshal(p)
				return encodeErr == nil
			})
			if attempt == 1 {
				prefix = ack.Next
			}
			return ack, err
		}
		go sender.Serve(t.Context(), a)
		go receiver.Serve(t.Context(), b)
		sendErr := notifyList(sender, limit, attempt, raw)
		a.Close()
		b.Close()
		if attempt == 1 && (sendErr == nil || !strings.Contains(sendErr.Error(), "interrupted") || prefix <= 0 || calls != 0) {
			t.Fatalf("interruption: err %v, prefix %d, published %d", sendErr, prefix, calls)
		}
		if attempt == 2 && (sendErr != nil || resumed != prefix || calls != 1 || !bytes.Equal(received, raw)) {
			t.Fatalf("resume: err %v, offset %d want %d, published %d, equal %v", sendErr, resumed, prefix, calls, bytes.Equal(received, raw))
		}
	}
}

func TestFleetSessionsPagesLegacyAndSmall(t *testing.T) {
	const limit = 384
	var wire bytes.Buffer
	peer := rpc.New("s", &wire)
	peer.WriteLimit = limit
	large := rpc.Marshaled(`{"machine_id":"box","sessions":[{"title":"` + strings.Repeat("a", limit) + `"}]}`)
	if err := notifyList(peer, 0, 1, large); !errors.Is(err, rpc.ErrMessageTooLarge) || wire.Len() != 0 {
		t.Fatalf("legacy peer: error %v, wrote %d bytes", err, wire.Len())
	}
	if err := notifyList(peer, 128, 2, large); !errors.Is(err, rpc.ErrMessageTooLarge) || wire.Len() != 0 {
		t.Fatalf("impossible budget: error %v, wrote %d bytes", err, wire.Len())
	}
	for _, budget := range []int{0, limit} {
		wire.Reset()
		small := rpc.Marshaled(`{"machine_id":"box","sessions":[]}`)
		if err := notifyList(peer, budget, 3, small); err != nil || wire.String() != `{"event":"fleet.sessions","params":`+string(small)+"}\n" {
			t.Fatalf("budget %d: error %v, event %q", budget, err, wire.String())
		}
	}
}
