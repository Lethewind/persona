//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// listsOut is what the manager was written of the session list, in order: a whole sessions.changed or a sessions.patch.
func listsOut(w *wireRec) []wireList {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wireList
	for _, l := range w.lines {
		var e struct {
			Event  string          `json:"event"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(l, &e) != nil || (e.Event != "sessions.changed" && e.Event != nodeproto.EventSessionsPatch) {
			continue
		}
		out = append(out, wireList{patch: e.Event == nodeproto.EventSessionsPatch, params: e.Params})
	}
	return out
}

type wireList struct {
	patch  bool
	params json.RawMessage
}

// managerCopy is the manager's copy of the list, kept as the devices manager keeps it (devices/session_list_patch.go):
// each row's bytes by id, in order, and the patches applied since the last whole list.
type managerCopy struct {
	ids     []string
	rows    map[string]json.RawMessage
	patches int
}

// take applies what was written; it fails the test on a patch that does not apply.
func (c *managerCopy) take(t *testing.T, l wireList) {
	t.Helper()
	if !l.patch {
		var p struct {
			Sessions []json.RawMessage `json:"sessions"`
		}
		if err := json.Unmarshal(l.params, &p); err != nil {
			t.Fatal(err)
		}
		c.ids, c.rows, c.patches = nil, map[string]json.RawMessage{}, 0
		for _, r := range p.Sessions {
			var s struct {
				ID string `json:"session_id"`
			}
			_ = json.Unmarshal(r, &s)
			c.ids, c.rows[s.ID] = append(c.ids, s.ID), r
		}
		return
	}
	var p struct {
		Base  *int                       `json:"base"`
		Rows  map[string]json.RawMessage `json:"rows"`
		Order *[]string                  `json:"order"`
	}
	if err := json.Unmarshal(l.params, &p); err != nil || p.Base == nil {
		t.Fatalf("patch %s: %v", l.params, err)
	}
	if *p.Base != c.patches {
		t.Fatalf("patch base %d, the manager applied %d since the whole list", *p.Base, c.patches)
	}
	if p.Order != nil {
		c.ids = *p.Order
	}
	for id, r := range p.Rows {
		if !slices.Contains(c.ids, id) {
			t.Fatalf("patch row %q not in the list", id)
		}
		c.rows[id] = r
	}
	c.patches++
}

// list is the manager's copy as sessions.changed params.
func (c *managerCopy) list() []byte {
	b := []byte(`{"sessions":[`)
	for i, id := range c.ids {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, c.rows[id]...)
	}
	return append(b, "]}"...)
}

// newID is a session id written escaped or not as json.Marshal writes it.
const newID = "ext:k/é@1"

// patchNode is dedupeNode with a manager that takes sessions.patch.
func patchNode(t *testing.T) (*Node, *wireRec, func()) {
	n, w, list := dedupeNode(t)
	n.managerListPatch.Store(true)
	return n, w, list
}

// With a manager that takes patches, a list the manager does not hold goes as the rows that changed, and the ids in
// order when they changed; the manager's copy rebuilt from them is the list, byte for byte (#18637).
func TestSessionsPatchCarriesWhatChanged(t *testing.T) {
	n, w, _ := patchNode(t)
	rows := sentRows(40)
	at := func(f func([]proto.Session) []proto.Session) []proto.Session {
		return f(slices.Clone(rows))
	}
	type step struct {
		name  string
		list  []proto.Session
		patch bool     // a patch went, not the whole list
		rows  []string // the patch's rows
		order bool     // the patch says the order
	}
	steps := []step{
		{"first", rows, false, nil, false},
		{"one title", at(func(l []proto.Session) []proto.Session { l[3].Title = "renamed"; return l }), true, []string{listID(3)}, false},
		{"two rows", at(func(l []proto.Session) []proto.Session {
			l[3].Title, l[7].Status = "renamed", proto.StatusWorking
			return l
		}), true, []string{listID(7)}, false},
		{"one gone", at(func(l []proto.Session) []proto.Session {
			l[3].Title, l[7].Status = "renamed", proto.StatusWorking
			return slices.Delete(l, 10, 11)
		}), true, nil, true},
		{"one new", at(func(l []proto.Session) []proto.Session {
			l[3].Title, l[7].Status = "renamed", proto.StatusWorking
			l = slices.Delete(l, 10, 11)
			return append(l, proto.Session{SessionID: newID, Title: "new <one> & \"quoted\"", Status: proto.StatusIdle})
		}), true, []string{newID}, true},
		{"moved to the top", at(func(l []proto.Session) []proto.Session {
			l[3].Title, l[7].Status = "renamed", proto.StatusWorking
			l = slices.Delete(l, 10, 11)
			l = append(l, proto.Session{SessionID: newID, Title: "new <one> & \"quoted\"", Status: proto.StatusIdle})
			return append([]proto.Session{l[len(l)-1]}, l[:len(l)-1]...)
		}), true, nil, true},
		{"most rows", at(func(l []proto.Session) []proto.Session {
			for i := range l {
				l[i].LastText = fmt.Sprint("now ", i)
			}
			return l
		}), false, nil, false},
		{"after the whole list", at(func(l []proto.Session) []proto.Session {
			for i := range l {
				l[i].LastText = fmt.Sprint("now ", i)
			}
			l[0].Status = proto.StatusWorking
			return l
		}), true, []string{listID(0)}, false},
		{"empty: the patch is no smaller", []proto.Session{}, false, nil, false},
	}
	var c managerCopy
	for i, s := range steps {
		before := len(listsOut(w))
		n.notifyList(s.list, false)
		got := listsOut(w)
		if len(got) != before+1 {
			t.Fatalf("step %d (%s): %d lists written, want 1", i, s.name, len(got)-before)
		}
		l := got[len(got)-1]
		if l.patch != s.patch {
			t.Fatalf("step %d (%s): patch %v, want %v: %s", i, s.name, l.patch, s.patch, l.params)
		}
		if l.patch {
			var p struct {
				Rows  map[string]json.RawMessage `json:"rows"`
				Order []string                   `json:"order"`
			}
			if err := json.Unmarshal(l.params, &p); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for id := range p.Rows {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			if want := slices.Sorted(slices.Values(s.rows)); !slices.Equal(ids, want) {
				t.Fatalf("step %d (%s): rows %v, want %v", i, s.name, ids, want)
			}
			if (p.Order != nil) != s.order {
				t.Fatalf("step %d (%s): order %v, want one: %v", i, s.name, p.Order, s.order)
			}
		}
		c.take(t, l)
		params, _ := json.Marshal(map[string]any{"sessions": s.list})
		if !bytes.Equal(c.list(), params) {
			t.Fatalf("step %d (%s): the manager's copy\n%s\nthe list\n%s", i, s.name, c.list(), params)
		}
		before = len(listsOut(w))
		n.notifyList(s.list, false) // held now: nothing goes
		if got := len(listsOut(w)); got != before {
			t.Fatalf("step %d (%s): the same list again was written", i, s.name)
		}
	}
}

// Whatever leaves the manager holding something else than the node's last list makes the next one go whole: a
// manager that does not take patches, a sessions.list answer, another connection, a failed write, a sessions.resync,
// an id given twice or empty. A sessions.revs does not: the rows whose rev moved go in the next patch; the list it
// moved the revs of, unchanged, goes whole, as it always did.
func TestSessionsPatchOnlyOnWhatTheManagerHolds(t *testing.T) {
	base := sentRows(20) // a patch of a row or two is well under half of it
	with := func(f func([]proto.Session)) []proto.Session {
		l := slices.Clone(base)
		f(l)
		return l
	}
	renamed := with(func(l []proto.Session) { l[1].Title = "three" })
	grew := with(func(l []proto.Session) { l[0].Rev++ }) // revs only
	twice := append(slices.Clone(base), base[0])
	noID := append(slices.Clone(base), proto.Session{Title: "no id"})
	type step struct {
		do    string // notify, publish, list, reconnect, break, mend, resync, old (a manager without patches)
		list  []proto.Session
		wrote string // "", "whole" or "patch"
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"a manager without patches", []step{{"old", nil, ""}, {"notify", base, "whole"}, {"notify", renamed, "whole"}}},
		{"after a sessions.list answer", []step{{"notify", base, "whole"}, {"list", nil, ""}, {"notify", renamed, "whole"}, {"notify", base, "patch"}}},
		{"on another connection", []step{{"notify", base, "whole"}, {"reconnect", nil, ""}, {"notify", renamed, "whole"}, {"notify", base, "patch"}}},
		{"after a failed write", []step{{"notify", base, "whole"}, {"break", nil, ""}, {"notify", renamed, ""}, {"mend", nil, ""}, {"notify", renamed, "whole"}}},
		{"after a resync", []step{{"notify", base, "whole"}, {"resync", nil, ""}, {"notify", renamed, "whole"}, {"notify", base, "patch"}}},
		{"an id twice", []step{{"notify", base, "whole"}, {"notify", twice, "whole"}, {"notify", base, "whole"}, {"notify", renamed, "patch"}}},
		{"an id empty", []step{{"notify", base, "whole"}, {"notify", noID, "whole"}, {"notify", base, "whole"}, {"notify", renamed, "patch"}}},
		{"revs, then a change", []step{{"notify", base, "whole"}, {"publish", grew, ""}, {"notify", with(func(l []proto.Session) { l[0].Rev, l[1].Title = l[0].Rev+1, "three" }), "patch"}}},
		{"revs, then the list as it was", []step{{"notify", base, "whole"}, {"publish", grew, ""}, {"notify", base, "whole"}, {"notify", base, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, w, list := patchNode(t)
			for i, s := range tc.steps {
				before := len(listsOut(w))
				switch s.do {
				case "notify":
					n.notifyList(s.list, false)
				case "publish":
					n.publish(s.list, false)
				case "list":
					list()
				case "reconnect":
					w = &wireRec{}
					n.peer = rpc.New("n", w)
					before = 0
				case "break", "mend":
					w.mu.Lock()
					w.fail = s.do == "break"
					w.mu.Unlock()
				case "resync":
					resync(t, n)
					if got := listsOut(w); len(got) > before && got[len(got)-1].patch {
						t.Fatalf("step %d: the list pushed after the resync was a patch", i)
					}
					before = len(listsOut(w)) // what the resync pushed itself (the node's own listing), whole
				case "old":
					n.managerListPatch.Store(false)
				}
				got := listsOut(w)
				wrote := ""
				if len(got) > before {
					wrote = "whole"
					if got[len(got)-1].patch {
						wrote = "patch"
					}
				}
				if wrote != s.wrote {
					t.Fatalf("step %d (%s): wrote %q, want %q", i, s.do, wrote, s.wrote)
				}
			}
		})
	}
}

// resync hands the node the manager's sessions.resync and waits for the list push it starts.
func resync(t *testing.T, n *Node) {
	t.Helper()
	n.listPush.mu.Lock()
	before := n.listPush.pushed
	n.listPush.mu.Unlock()
	if !n.onSessionsResync(nodeproto.EventSessionsResync) {
		t.Fatal("sessions.resync not taken")
	}
	waitFor(t, "the list pushed after the resync", func() bool {
		n.listPush.mu.Lock()
		defer n.listPush.mu.Unlock()
		return n.listPush.pushed > before && !n.listPush.building
	})
}

// The manager's node.info says whether it takes patches.
func TestNodeInfoSaysTheManagerTakesPatches(t *testing.T) {
	for _, feats := range [][]string{nil, {nodeproto.SessionListPatch}} {
		n, _ := testNode(t)
		n.peer = rpc.New("n", io.Discard)
		params, _ := json.Marshal(nodeproto.NodeInfoQuery{ManagerFeatures: feats})
		if _, err := n.handle(context.Background(), "node.info", params); err != nil {
			t.Fatal(err)
		}
		if got, want := n.managerListPatch.Load(), feats != nil; got != want {
			t.Errorf("features %v: patches %v, want %v", feats, got, want)
		}
	}
	if !slices.Contains(nodeproto.Announced, nodeproto.SessionListPatch) {
		t.Errorf("the node does not announce %s", nodeproto.SessionListPatch)
	}
}

// A patch of one row out of 300 is a row's bytes, not the list's.
func TestSessionsPatchOfOneRowIsSmall(t *testing.T) {
	n, w, _ := patchNode(t)
	list := sentRows(300)
	n.notifyList(list, false)
	list[150].Status = proto.StatusWorking
	n.notifyList(list, false)
	got := listsOut(w)
	if len(got) != 2 || !got[1].patch {
		t.Fatalf("wrote %d lists, the last a patch: %v", len(got), len(got) == 2 && got[1].patch)
	}
	if whole, patch := len(got[0].params), len(got[1].params); patch > 2*whole/300+64 {
		t.Fatalf("a patch of one row is %d bytes, the list %d", patch, whole)
	}
}

// BenchmarkSendSessionsPatch is BenchmarkSendSessionsChanged with a manager that takes patches: one session changed
// goes as that row.
func BenchmarkSendSessionsPatch(b *testing.B) {
	for _, rows := range []int{80, 300} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			n, _ := testNode(b)
			n.peer = rpc.New("n", io.Discard)
			n.managerListPatch.Store(true)
			list := sentRows(rows)
			n.sendSessions(list, false, false, 0)
			b.ReportAllocs()
			for b.Loop() {
				list[0].Rev++
				n.sendSessions(list, false, false, 0)
			}
		})
	}
}

// patchGolden is the file both ends read: what this node writes for a run of lists (patchGoldenLists), and the whole
// list each makes. The devices manager's test applies the same events and checks it hands on the same whole lists
// (devices/session_list_patch_test.go), so the two ends are held to one wire.
const patchGolden = "../nodeproto/testdata/session_list_patch.json"

// patchGoldenLists is a run of lists covering a row changed, removed, added and moved, a list mostly changed (whole),
// and a row with characters json.Marshal escapes.
func patchGoldenLists() [][]proto.Session {
	rows := sentRows(8)
	var out [][]proto.Session
	next := func(f func([]proto.Session) []proto.Session) {
		rows = f(slices.Clone(rows))
		out = append(out, rows)
	}
	next(func(l []proto.Session) []proto.Session { return l })
	next(func(l []proto.Session) []proto.Session { l[2].Title = `<b>fix</b> & "ship"`; return l })
	next(func(l []proto.Session) []proto.Session { return slices.Delete(l, 5, 6) })
	next(func(l []proto.Session) []proto.Session {
		return append(l, proto.Session{SessionID: newID, Title: "new", Status: proto.StatusIdle})
	})
	next(func(l []proto.Session) []proto.Session { return append([]proto.Session{l[len(l)-1]}, l[:len(l)-1]...) })
	next(func(l []proto.Session) []proto.Session {
		for i := range l {
			l[i].LastText = fmt.Sprint("now ", i)
		}
		return l
	})
	next(func(l []proto.Session) []proto.Session { l[1].Status = proto.StatusWorking; return l })
	return out
}

// The node's events for patchGoldenLists are the golden file's (UPDATE_GOLDEN=1 writes it).
func TestSessionsPatchGolden(t *testing.T) {
	n, w, _ := patchNode(t)
	type step struct {
		Event  string `json:"event"`
		Params string `json:"params"`
		Full   string `json:"full"` // the whole list's sessions.changed params
	}
	var steps []step
	for _, list := range patchGoldenLists() {
		n.notifyList(list, false)
		got := listsOut(w)
		l := got[len(got)-1]
		full, _ := json.Marshal(map[string]any{"sessions": list})
		ev := "sessions.changed"
		if l.patch {
			ev = nodeproto.EventSessionsPatch
		}
		steps = append(steps, step{ev, string(l.params), string(full)})
	}
	b, _ := json.MarshalIndent(steps, "", "  ")
	b = append(b, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(patchGolden, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(patchGolden)
	if err != nil {
		t.Fatalf("%v (UPDATE_GOLDEN=1 writes it)", err)
	}
	if !bytes.Equal(b, want) {
		t.Fatalf("the node's events differ from %s (UPDATE_GOLDEN=1 writes them):\n%s", patchGolden, b)
	}
	patches := 0
	for _, s := range steps {
		if s.Event == nodeproto.EventSessionsPatch {
			patches++
		}
	}
	if patches < 4 {
		t.Fatalf("%d patches in the run, want most of it", patches)
	}
}
