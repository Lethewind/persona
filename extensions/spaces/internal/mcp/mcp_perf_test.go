package mcp

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// scannedValues are the values entityOf answered when it asked HiddenField about every property of every record.
func scannedValues(sp *kernel.Space, w *kernel.World, e *kernel.Entity) map[string]any {
	out := map[string]any{}
	t := typeByKey(sp, e.Type)
	for _, p := range t.Props {
		if travel.HiddenField(sp, t, p.Key) {
			continue
		}
		if v := w.Value(e, p.Key); v != nil {
			out[p.Key] = v
		}
	}
	return out
}

// tripStore holds a trip with three priced plans, and n plans of other trips. ledger says where the first trip is
// among the records, "first" or "last", when it has shared costs, a repayment and an imported booking, or is "none".
func tripStore(tb testing.TB, n int, ledger string) (st *memStore, trip, plan string) {
	tb.Helper()
	st = &memStore{}
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		sp, err := templates.Apply(b, "travel", "", false, now)
		if err != nil {
			return err
		}
		put := func(typ, title, status string, values map[string]any) string {
			b.Seq++
			id := "e" + strconv.FormatUint(uint64(b.Seq), 36)
			sp.Entities = append(sp.Entities, &kernel.Entity{ID: id, Type: typ, Title: title, Status: status, Values: values, Created: now, Updated: now})
			return id
		}
		shared := func() {
			trip = put("trip", "Two cities", "计划中", map[string]any{"start": "2026-04-01", "end": "2026-04-03", "budget": 400.0})
			for i := range 3 {
				plan = put("plan", fmt.Sprintf("Train %d", i), "", map[string]any{"trip": []string{trip}, "date": "2026-04-02", "cost": 30.0})
			}
		}
		if ledger != "last" {
			shared()
		}
		other := ""
		for i := range n {
			if i%100 == 0 {
				other = put("trip", fmt.Sprintf("Trip %d", i), "计划中", map[string]any{"budget": 900.0})
			}
			put("plan", fmt.Sprintf("Visit %d", i), "", map[string]any{"trip": []string{other}, "date": "2026-05-02", "place": "Old town", "cost": 12.0, "note": "Leave early"})
		}
		if ledger == "last" {
			shared()
		}
		if ledger == "none" {
			return nil
		}
		return shareCosts(b, sp, trip, now)
	}); err != nil {
		tb.Fatal(err)
	}
	return st, trip, plan
}

// shareCosts imports a booking into the trip and gives it a group ledger that divides every price, with a repayment.
func shareCosts(b *kernel.Base, sp *kernel.Space, id string, now time.Time) error {
	trip, err := travel.Open(sp, id)
	if err != nil {
		return err
	}
	zone, minutes, places := "Europe/London", 30, 2
	if err := trip.Configure(now, travel.Setup{Enabled: true, Zone: &zone, Minutes: &minutes}); err != nil {
		return err
	}
	if trip, err = travel.Open(sp, id); err != nil {
		return err
	}
	in := travel.Import{Calendar: "Main", Data: icsBookings(1)}
	seen, err := trip.PreviewImport(in)
	if err != nil {
		return err
	}
	if _, err := trip.ApplyImport(b, now, in, seen.Token, []travel.Selection{{Row: 1, Decision: travel.Accept}}); err != nil {
		return err
	}
	var split []travel.ExpenseEdit
	for _, e := range sp.Entities {
		if to, _ := e.Values["trip"].([]string); e.Type != "plan" || to[0] != id {
			continue
		}
		if _, err := sp.PutEntity(b, kernel.EntityInput{ID: e.ID, Values: map[string]any{"cost": 30}}, now); err != nil {
			return err
		}
		split = append(split, travel.ExpenseEdit{PlanID: e.ID, Rule: settle.Rule{Payer: 1, Method: "equal"}})
	}
	for _, change := range []travel.LedgerEdit{
		{Setup: &travel.LedgerSetup{Names: []string{"Ann", "Bob"}, Places: &places}},
		{Assignments: split},
		{Repayment: &settle.Payment{From: 2, To: 1, Amount: "5.00"}},
	} {
		if trip, err = travel.Open(sp, id); err != nil {
			return err
		}
		seen, err := trip.PreviewCosts(change, now)
		if err != nil {
			return err
		}
		if _, err := trip.ApplyCosts(change, seen.Token, now); err != nil {
			return err
		}
	}
	return nil
}

// checkReplies passes every record of the first space through every tool that answers records. Each record of a reply
// must have exactly the values the old scan let through. It returns the replies as one text.
func checkReplies(t *testing.T, st *memStore) string {
	t.Helper()
	s := start(t, st)
	defer s.finish()
	var all strings.Builder
	check := func(tool string, args map[string]any) {
		t.Helper()
		reply := s.done(tool, rawArgs(t, args))
		all.WriteString(rawArgs(t, map[string]any{tool: reply}))
		records := []any{reply}
		if m := asMap(t, reply); m["entities"] != nil {
			records = asList(t, m["entities"])
		} else if m["entity"] != nil {
			records = []any{m["entity"]}
		}
		sp := st.base().Spaces[0]
		w := kernel.Open(travel.PublicSpace(sp))
		for _, r := range records {
			rec := asMap(t, r)
			want := scannedValues(sp, w, w.Entity(asStr(t, rec["id"])))
			if got, _ := rec["values"].(map[string]any); len(got)+len(want) > 0 && !reflect.DeepEqual(norm(t, got), norm(t, want)) {
				t.Fatalf("%s %v: values of %v = %v, want %v", tool, args, rec["id"], got, want)
			}
		}
	}
	for _, typ := range []string{"", "trip", "plan"} {
		check("query", map[string]any{"type": typ, "limit": 200})
		check("query", map[string]any{"type": typ, "limit": 200, "brief": true})
	}
	for _, e := range st.base().Spaces[0].Entities {
		check("query", map[string]any{"id": e.ID})
		check("entity_write", map[string]any{"id": e.ID, "title": e.Title + " 1"})
		check("entity_write", map[string]any{"entities": []any{map[string]any{"id": e.ID, "title": e.Title + " 2"}}})
		check("entity_derive", map[string]any{"id": e.ID, "type": e.Type})
	}
	return all.String()
}

func TestRepliesHideTravelPayloads(t *testing.T) {
	intact, _, _ := tripStore(t, 1, "first")
	for _, payload := range []string{"spaces-cost-v1/", "spaces-booking-v1/"} {
		if !strings.Contains(string(intact.data), payload) {
			t.Fatalf("the stored trip has no %s payload", payload)
		}
	}
	for _, edit := range []string{"trip.trip_split_group", "trip.trip_repayments", "trip.budget",
		"plan.trip_cost_share", "plan.booking_link", "plan.booking_calendar", "plan.booking_canceled_for", "plan.place"} {
		for _, how := range []string{"delete", "new key", "new name"} {
			st := &memStore{data: intact.data}
			if err := st.Update(func(b *kernel.Base, now time.Time) error {
				typ, key, _ := strings.Cut(edit, ".")
				old := typeByKey(b.Spaces[0], typ)
				nt := kernel.Type{Key: old.Key, Name: old.Name, Flow: old.Flow, Props: slices.Clone(old.Props)}
				i := slices.IndexFunc(nt.Props, func(p kernel.Prop) bool { return p.Key == key })
				switch how {
				case "delete":
					nt.Props = slices.Delete(nt.Props, i, i+1)
				case "new key":
					nt.Props[i].Key = "renamed"
				case "new name":
					nt.Props[i].Name = "Renamed"
				}
				return b.Spaces[0].PutType(nt, now)
			}); err != nil {
				t.Fatalf("%s %s: %v", how, edit, err)
			}
			replies := checkReplies(t, st)
			if strings.Contains(replies, "spaces-cost-v1/") || strings.Contains(replies, "spaces-booking-v1/") {
				t.Errorf("%s %s: a reply shows a hidden payload", how, edit)
			}
			if !strings.Contains(replies, `"spent":120`) {
				t.Errorf("%s %s: no reply has the rollup of the trip's prices", how, edit)
			}
		}
	}
}

// The keys are reserved only where they hold bookkeeping.
func TestRepliesShowCustomFieldsWithReservedKeys(t *testing.T) {
	st := &memStore{}
	s := start(t, st)
	s.done("space_write", `{"name":"Custom","template":"blank"}`)
	s.done("type_write", `{"type":{"key":"trip","name":"Trip","props":[{"key":"trip_split_group","name":"Group","kind":"text"}]}}`)
	s.done("type_write", `{"type":{"key":"plan","name":"Plan","props":[{"key":"booking_link","name":"Link","kind":"text"}]}}`)
	s.done("entity_write", `{"entities":[{"type":"trip","title":"Road","values":{"trip_split_group":"Friends"}},`+
		`{"type":"plan","title":"Stay","values":{"booking_link":"https://hotel.example/1"}}]}`)
	s.finish()
	// Each is in two full and two brief lists, and alone in a query, both writes and the copy.
	replies := checkReplies(t, st)
	for _, value := range []string{"Friends", "https://hotel.example/1"} {
		if n := strings.Count(replies, value); n != 8 {
			t.Errorf("%q is in %d replies, want 8", value, n)
		}
	}
}

// entityOf shows every value it is given, so PublicSpace has to remove each value the old scan skipped.
func TestPublicValuesMatchScan(t *testing.T) {
	intact, _, _ := tripStore(t, 0, "first")
	r := rand.New(rand.NewPCG(3, 4))
	optional := []string{"trip_split_group", "trip_repayments", "trip_cost_share", "booking_link", "booking_calendar", "booking_canceled_for", "budget", "place", "note"}
	removed, shown := 0, 0
	for range 4000 {
		b := intact.base()
		sp := b.Spaces[0]
		for _, typ := range sp.Types {
			if typ.Key == "pack" {
				for _, key := range optional[:4] {
					typ.Props = append(typ.Props, kernel.Prop{Key: key, Name: key, Kind: kernel.KindText})
				}
			}
			typ.Card, typ.Views = kernel.Card{}, nil
			typ.Props = slices.DeleteFunc(typ.Props, func(p kernel.Prop) bool { return slices.Contains(optional, p.Key) && r.IntN(6) == 0 })
		}
		sp.Entities = append(sp.Entities, &kernel.Entity{ID: "pack", Type: "pack", Title: "Guide", Values: map[string]any{}})
		for _, e := range sp.Entities {
			props := typeByKey(sp, e.Type).Props
			for key := range e.Values {
				if !slices.ContainsFunc(props, func(p kernel.Prop) bool { return p.Key == key }) {
					delete(e.Values, key)
				}
			}
			for _, p := range props {
				if p.Kind == kernel.KindText && r.IntN(3) == 0 {
					e.Values[p.Key] = []any{nil, "plain", "spaces-cost-v1/{}", "spaces-booking-v1/{}"}[r.IntN(4)]
				}
			}
		}
		if err := b.Check(); err != nil {
			t.Fatal(err)
		}
		pub := travel.PublicSpace(sp)
		w := kernel.Open(pub)
		for i, e := range pub.Entities {
			got, want := entityOf(sp, w, e).Values, scannedValues(sp, w, e)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("values of %s %v = %v, want %v", e.Type, sp.Entities[i].Values, got, want)
			}
			removed += len(sp.Entities[i].Values) - len(e.Values)
			for _, key := range optional[:4] {
				if want[key] != nil {
					shown++
				}
			}
		}
	}
	if removed == 0 || shown == 0 {
		t.Errorf("%d values were removed and %d shown under reserved keys, want some of both", removed, shown)
	}
}

// Answering a record must not read the ledger again: it may cost one allocation for each property the ledger adds.
func TestEntityReadsNoLedger(t *testing.T) {
	measure := func(ledger string) (allocs float64, props int) {
		st, _, plan := tripStore(t, 0, ledger)
		sp := st.base().Spaces[0]
		w := kernel.Open(travel.PublicSpace(sp))
		e := w.Entity(plan)
		return testing.AllocsPerRun(20, func() { entityOf(sp, w, e) }), len(typeByKey(sp, e.Type).Props)
	}
	plain, fewer := measure("none")
	shared, more := measure("first")
	if limit := plain + float64(more-fewer); shared > limit {
		t.Errorf("a plan with shared costs takes %v allocations, want at most %v (%v without)", shared, limit, plain)
	}
}

func BenchmarkRecordReplies(b *testing.B) {
	for _, n := range []int{20, 1000} {
		for _, ledger := range []string{"none", "first", "last"} {
			st, trip, plan := tripStore(b, n, ledger)
			for _, call := range []struct{ name, tool, args string }{
				{"query", "query", `{"type":"plan"}`},
				{"query200", "query", `{"type":"plan","limit":200}`},
				{"query200brief", "query", `{"type":"plan","limit":200,"brief":true}`},
				{"byID", "query", fmt.Sprintf(`{"id":%q}`, trip)},
				{"write", "entity_write", fmt.Sprintf(`{"id":%q,"title":"Train"}`, plan)},
			} {
				b.Run(fmt.Sprintf("records=%d/ledger=%s/%s", n, ledger, call.name), func(b *testing.B) {
					s := &server{st: st, now: clock()}
					line := fmt.Appendf(nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, call.tool, call.args)
					if out, err := s.handle(context.Background(), line); err != nil || !strings.Contains(string(out), `"isError":false`) {
						b.Fatalf("%s %v", out, err)
					}
					b.ReportAllocs()
					for b.Loop() {
						if _, err := s.handle(context.Background(), line); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// BenchmarkEntityOf is one record alone, without loading the base.
func BenchmarkEntityOf(b *testing.B) {
	for _, ledger := range []string{"none", "first", "last"} {
		b.Run("ledger="+ledger, func(b *testing.B) {
			st, _, plan := tripStore(b, 1000, ledger)
			sp := st.base().Spaces[0]
			w := kernel.Open(travel.PublicSpace(sp))
			e := w.Entity(plan)
			b.ReportAllocs()
			for b.Loop() {
				entityOf(sp, w, e)
			}
		})
	}
}
