package sessioncache

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func pageOffer(raw string, attempt uint64) assistantwire.FleetSessionsPage {
	return assistantwire.FleetSessionsPage{MachineID: "box", Attempt: attempt, Size: len(raw), Revision: fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}
}

func TestFleetSessionsPagesStale(t *testing.T) {
	const old = `{"machine_id":"box","sessions":[{"session_id":"a"}]}`
	const next = `{"machine_id":"box","sessions":[{"session_id":"b"}]}`
	var list FleetList
	epoch := new(byte)
	owner := "manager"
	published := 0
	apply := func(p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
		raws, ok := DecodeRows(new(proto.SessionListDecoder), &p, rows, order)
		if ok {
			list.Take(epoch, p, raws, patches)
			published++
		}
		return ok
	}
	check := func(p assistantwire.FleetSessionsPage, offset int, data string, want int) {
		t.Helper()
		p.Data, p.Offset = []byte(data), offset
		ack, err := list.Page(epoch, owner, p, apply)
		if want < 0 && err == nil || want >= 0 && (err != nil || ack.Next != want) {
			t.Fatalf("attempt %d offset %d: next %d error %v, want %d (-1 means rejected)", p.Attempt, offset, ack.Next, err, want)
		}
	}
	a, b := pageOffer(old, 1), pageOffer(next, 2)
	check(a, 0, "", 0)
	check(a, 0, old[:10], 10)
	check(a, 0, old[:10], -1)
	check(a, 11, old[11:], -1)
	check(b, 0, "", 0)
	check(a, 0, "", -1)
	check(a, 10, old[10:], -1)
	check(b, 0, next[:10], 10)
	epoch = new(byte)
	check(b, 10, next[10:], -1)
	owner = "other"
	check(b, 0, "", 0)
	check(b, 0, next[:10], 10)
	if published != 0 {
		t.Fatal("published a partial or stale list")
	}
	check(b, 10, next[10:], len(next))
	check(b, 10, next[10:], -1)
	check(a, 0, "", -1)
	if published != 1 || len(list.order) != 1 || list.order[0] != "b" {
		t.Fatalf("published %d lists, order %v", published, list.order)
	}

	// An ordinary list also supersedes any unfinished revision.
	a.Attempt = 3
	check(a, 0, "", 0)
	check(a, 0, old[:10], 10)
	list.Take(epoch, assistantwire.FleetSessions{}, nil, 0)
	check(a, 10, old[10:], -1)
	if published != 1 || list.pages.data != nil {
		t.Fatal("a superseded page survived a whole list")
	}
}

func TestFleetSessionsPagesRejectInvalid(t *testing.T) {
	const good = `{"machine_id":"box","sessions":[]}`
	for _, raw := range []string{good, `{"machine_id":"other","sessions":[]}`, `{"machine_id":"box","sessions":[7]}`, `{"machine_id":"box",`} {
		list, epoch := new(FleetList), new(byte)
		page := pageOffer(raw, 1)
		apply := func(p assistantwire.FleetSessions, rows []jsontext.Value, order []wireids.SessionID, patches int) bool {
			_, ok := DecodeRows(new(proto.SessionListDecoder), &p, rows, order)
			if ok {
				t.Fatal("published invalid revision")
			}
			return ok
		}
		over := page
		over.Size = assistantwire.MaxFleetSessionsBytes + 1
		if _, err := list.Page(epoch, "manager", over, apply); err == nil {
			t.Fatal("accepted oversized offer")
		}
		if _, err := list.Page(epoch, "manager", page, apply); err != nil {
			t.Fatal(err)
		}
		page.Data = []byte(raw)
		if raw == good {
			page.Data[0] = ' '
		}
		if _, err := list.Page(epoch, "manager", page, apply); err == nil || list.pages.data != nil {
			t.Fatal("invalid revision accepted or retained")
		}
	}
}
