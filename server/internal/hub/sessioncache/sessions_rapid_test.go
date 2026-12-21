package sessioncache

// Triggered property tests for the session-list convergence core: space-order merge/sort, project/folder naming,
// archived-row partition/dedup and the delta projection/filter. Oracles are written from the stated contracts.
// No time.Sleep, no goroutines, no global capacity mutation and no unsafe usage.

import (
	"bytes"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func fleetSpace(key, group string) assistantwire.FleetSpace {
	return assistantwire.FleetSpace{Key: key, Group: group}
}

// ---------- Space ordering ----------

func TestRapidSpaceOrderMerge(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		machineCount := rapid.IntRange(1, 5).Draw(rt, "machineCount")
		keys := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9]{0,4}`), 1, 8).Draw(rt, "keys")
		groups := rapid.SliceOfN(rapid.StringMatching(`[a-z0-9]{0,3}`), 1, 4).Draw(rt, "groups")

		var told []ToldSpace
		covered := map[string]bool{}
		for i := 0; i < 14; i++ {
			mid := "m" + string(rune('a'+i%machineCount))
			told = append(told, ToldSpace{
				Machine: mid,
				Space:   fleetSpace(keys[i%len(keys)], groups[i%len(groups)]),
			})
			// Deterministic coverage: every other machine is excluded.
			covered[mid] = (i % 3) != 0
		}
		cover := func(mid string) bool { return covered[mid] }

		got := OrderSpaces(told, cover)

		wantCount := 0
		for _, sp := range told {
			if covered[sp.Machine] {
				wantCount++
			}
		}
		if len(got) != wantCount {
			rt.Fatalf("order length %d, want %d", len(got), wantCount)
		}
		for _, ref := range got {
			if !covered[ref.MachineID] {
				rt.Fatalf("uncovered machine %q emitted", ref.MachineID)
			}
		}

		// Independent tuple ordering oracle: (key, machine, group) ascending.
		type tuple struct{ k, m, g string }
		var want []tuple
		for _, sp := range told {
			if covered[sp.Machine] {
				want = append(want, tuple{sp.Space.Key, sp.Machine, sp.Space.Group})
			}
		}
		sort.SliceStable(want, func(i, j int) bool {
			a, b := want[i], want[j]
			if a.k != b.k {
				return a.k < b.k
			}
			if a.m != b.m {
				return a.m < b.m
			}
			return a.g < b.g
		})
		if len(want) != len(got) {
			rt.Fatalf("oracle length %d vs %d", len(want), len(got))
		}
		for i := range want {
			if got[i].ID != want[i].g || got[i].MachineID != want[i].m {
				rt.Fatalf("order[%d] = (%s,%s), want (%s,%s)", i, got[i].ID, got[i].MachineID, want[i].g, want[i].m)
			}
		}
	})
}

// ---------- Project / folder naming ----------

func TestRapidProjectNaming(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		path := rapid.StringMatching(`[A-Za-z0-9_./\\-]{0,24}`).Draw(rt, "path")
		origin := rapid.OneOf(
			rapid.Just(""),
			rapid.StringMatching(`[a-z0-9.-]+\.[a-z]{2,3}(/[A-Za-z0-9_.-]+){0,3}`),
		).Draw(rt, "origin")

		id, name := ProjectOf(path, origin)
		if path != "" && name == "" {
			rt.Fatalf("empty name for nonempty path %q origin %q", path, origin)
		}
		if origin != "" {
			if !strings.HasPrefix(id, "git:") {
				rt.Fatalf("origin project id %q missing git: prefix", id)
			}
			if id != "git:"+strings.ToLower(origin) {
				rt.Fatalf("git id %q != git:%q", id, strings.ToLower(origin))
			}
			trimmed := strings.TrimRight(origin, "/")
			if !strings.HasSuffix(trimmed, name) {
				rt.Fatalf("name %q not the origin tail of %q", name, origin)
			}
		} else {
			if !strings.HasPrefix(id, "dir:") {
				rt.Fatalf("folder project id %q missing dir: prefix", id)
			}
			if want := FolderName(path); want != name {
				rt.Fatalf("ProjectOf name %q != FolderName %q", name, want)
			}
		}
		if LastIfEmpty("", "x") != 1 || LastIfEmpty("x", "") != -1 || LastIfEmpty("", "") != 0 {
			rt.Fatal("LastIfEmpty ordering contract violated")
		}
	})
}

// ---------- Archive partition / dedup ----------

func TestRapidArchivePartition(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rawIDs := rapid.SliceOfN(rapid.StringMatching(`s[0-9]{1,3}`), 1, 6).Draw(rt, "ids")
		ids := dedupStrings(rawIDs)
		restrictMachines := rapid.Bool().Draw(rt, "restrictMachines")
		manager := rapid.SampledFrom([]string{"", "mgr-a", "mgr-b"}).Draw(rt, "manager")

		var sources []ArchiveSource
		for si := 0; si < 3; si++ {
			mid := "box" + string(rune('a'+si))
			owner := []string{"mgr-a", "mgr-b"}[si%2]
			hiddenSet := map[string]bool{}
			mkRows := func(prefix string) []proto.Session {
				var rows []proto.Session
				for ri, id := range ids {
					row := proto.Session{SessionID: prefix + id, Title: id}
					switch (ri + si) % 5 {
					case 0:
						row.Assistant = true
					case 1:
						row.Archived = true
					case 2:
						row.Archived = true
						row.SetDeleted(true)
					case 3:
						row.Archived = true
						if ri%2 == 0 {
							hiddenSet[prefix+id] = true
						}
					default:
						row.Archived = true
					}
					rows = append(rows, row)
				}
				return rows
			}
			archived := mkRows("a")
			kept := mkRows("k")
			// Cross-list duplicate id: the archived pass and the kept pass name the same session.
			if len(ids) > 0 {
				archived = append(archived, proto.Session{SessionID: "k" + ids[0], Archived: true})
			}
			hidden := func(row proto.Session) bool { return hiddenSet[row.SessionID] }
			sources = append(sources, ArchiveSource{
				MachineID: mid, Owner: owner,
				Rows: func() ([]proto.Session, []proto.Session, func(proto.Session) bool) { return archived, kept, hidden },
			})
		}
		var allowedMachines []string
		if restrictMachines {
			allowedMachines = []string{"boxa", "boxb"} // boxc excluded
		}

		// Independent oracle for the scope/visibility/dedup partition. The hub identity is the composite
		// (machine, session) key: the generated rows reuse the same session ids on every machine, so equal ids on
		// different machines must both survive, while the cross-list duplicate inside one machine must collapse.
		var want []proto.Session
		seen := map[archiveKey]bool{}
		for _, s := range sources {
			if allowedMachines != nil && !containsString(allowedMachines, s.MachineID) {
				continue
			}
			if manager != "" && s.Owner != manager {
				continue
			}
			archived, kept, hidden := s.Rows()
			for _, group := range [][]proto.Session{archived, kept} {
				for _, row := range group {
					key := archiveKey{machine: s.MachineID, session: row.SessionID}
					if !ArchivedRowVisible(row, hidden) || seen[key] {
						continue
					}
					seen[key] = true
					row.MachineID = s.MachineID
					row.Manager = s.Owner
					want = append(want, row)
				}
			}
		}

		got := CollectArchiveRows(sources, manager, allowedMachines)
		if len(got) != len(want) {
			rt.Fatalf("collected %d rows, want %d", len(got), len(want))
		}
		// Count how many distinct machines contribute each reused session id, so a cross-machine collapse is
		// reported explicitly instead of only as an order/length mismatch.
		wantMachinesByID := map[string]map[string]bool{}
		for _, row := range want {
			if wantMachinesByID[row.SessionID] == nil {
				wantMachinesByID[row.SessionID] = map[string]bool{}
			}
			wantMachinesByID[row.SessionID][row.MachineID] = true
		}
		gotMachinesByID := map[string]map[string]bool{}
		for i := range got {
			if got[i].MachineID != want[i].MachineID || got[i].SessionID != want[i].SessionID {
				rt.Fatalf("partition order[%d] = (%s,%s), want (%s,%s)", i, got[i].MachineID, got[i].SessionID, want[i].MachineID, want[i].SessionID)
			}
			if got[i].Manager == "" {
				rt.Fatalf("row (%s,%s) missing owner stamp", got[i].MachineID, got[i].SessionID)
			}
			if gotMachinesByID[got[i].SessionID] == nil {
				gotMachinesByID[got[i].SessionID] = map[string]bool{}
			}
			gotMachinesByID[got[i].SessionID][got[i].MachineID] = true
		}
		for id, machines := range wantMachinesByID {
			if len(gotMachinesByID[id]) != len(machines) {
				rt.Fatalf("session %q kept on %d machines %v, want %d %v", id, len(gotMachinesByID[id]), gotMachinesByID[id], len(machines), machines)
			}
		}
	})
}

// ---------- Delta projection / filter ----------

func TestRapidDeltaProjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rawIDs := rapid.SliceOfN(rapid.StringMatching(`s[0-9]`), 1, 6).Draw(rt, "ids")
		ids := dedupStrings(rawIDs)
		var rows []SentRow
		have := map[string][]byte{}
		for i, id := range ids {
			raw := []byte("row-" + id)
			rows = append(rows, SentRow{ID: id, Raw: raw, History: i%2 == 0})
			if i%3 != 0 {
				have[id] = []byte("old-" + id)
			}
		}
		// ForDelta drops only history rows the app has not seen.
		shown := ForDelta(rows, have)
		for _, s := range shown {
			if s.History {
				if _, ok := have[s.ID]; !ok {
					rt.Fatalf("unseen history row %s survived ForDelta", s.ID)
				}
			}
		}
		// Unchanged matches the independent visible-byte/count oracle.
		wantUnchanged := true
		n := 0
		for _, s := range rows {
			old, had := have[s.ID]
			if s.History && !had {
				continue
			}
			if !had || !bytes.Equal(old, s.Raw) {
				wantUnchanged = false
			}
			n++
		}
		if n != len(have) {
			wantUnchanged = false
		}
		if got := Unchanged(rows, have); got != wantUnchanged {
			rt.Fatalf("Unchanged=%v, oracle=%v", got, wantUnchanged)
		}
		// Delta: nil message when unchanged; otherwise the next map holds every visible row.
		msg, next := Delta("m", rows, have)
		if wantUnchanged {
			if msg != nil {
				rt.Fatal("unchanged list produced a delta message")
			}
			if !bytesEqualMap(next, have) {
				rt.Fatal("unchanged delta returned a different next map")
			}
			return
		}
		if msg == nil {
			rt.Fatal("changed list produced nil delta")
		}
		for _, s := range rows {
			if s.History {
				if _, ok := have[s.ID]; !ok {
					if _, ok := next[s.ID]; ok {
						rt.Fatalf("unseen history %s entered next map", s.ID)
					}
					continue
				}
			}
			if !bytes.Equal(next[s.ID], s.Raw) {
				rt.Fatalf("next[%s] not the listed row", s.ID)
			}
		}
	})
}

func bytesEqualMap(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !bytes.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range in {
		if x == "" || seen[x] {
			continue
		}
		seen[x] = true
		out = append(out, x)
	}
	if len(out) == 0 {
		return []string{"s0"}
	}
	return out
}

// ---------- Space-order query parsing ----------

func TestRapidSpaceOrderQuery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		for _, v := range []string{"1", "true"} {
			got, err := ParseSpaceOrderAsked(url.Values{"with_space_order": []string{v}})
			if err != nil || !got {
				rt.Fatalf("value %q: got %v %v", v, got, err)
			}
		}
		for _, v := range []string{"0", "false"} {
			got, err := ParseSpaceOrderAsked(url.Values{"with_space_order": []string{v}})
			if err != nil || got {
				rt.Fatalf("value %q: got %v %v", v, got, err)
			}
		}
		for _, v := range []string{"yes", "2", ""} {
			if _, err := ParseSpaceOrderAsked(url.Values{"with_space_order": []string{v}}); err == nil {
				rt.Fatalf("value %q must be rejected", v)
			}
		}
		// Missing key is a clean "not asked".
		if got, err := ParseSpaceOrderAsked(url.Values{}); err != nil || got {
			rt.Fatalf("missing key: got %v %v", got, err)
		}
		// Repeated key is invalid.
		if _, err := ParseSpaceOrderAsked(url.Values{"with_space_order": []string{"1", "0"}}); err == nil {
			rt.Fatal("repeated key must be rejected")
		}
	})
}
