package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

func storeBridge(t *testing.T, st *platformtest.MemStore) (*BackgroundActivityBridge, *int) {
	t.Helper()
	changes := 0
	var mu sync.Mutex
	b := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {
		mu.Lock()
		changes++
		mu.Unlock()
	})
	return b, &changes
}

func TestBackgroundActivityStoreReadDefaults(t *testing.T) {
	ctx := context.Background()

	// No profile row: the documented default is folded.
	b, _ := storeBridge(t, &platformtest.MemStore{})
	if folded, err := b.Folded(ctx); err != nil || !folded {
		t.Fatalf("missing row Folded=(%v,%v), want (true,nil)", folded, err)
	}

	cases := map[string]bool{
		`{"main_background_folded":true}`:  true,
		`{"main_background_folded":false}`: false,
		`{}`:                               true,
		`{"main_background_folded":null}`:  true,
		`null`:                             true,
	}
	for raw, want := range cases {
		st := &platformtest.MemStore{}
		if err := st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
		b, _ := storeBridge(t, st)
		got, err := b.Folded(ctx)
		if err != nil {
			t.Fatalf("raw %s: %v", raw, err)
		}
		if got != want {
			t.Fatalf("raw %s folded=%v, want %v", raw, got, want)
		}
	}
}

func TestBackgroundActivityStoreWriteMergesOnlyFoldKey(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	// A rich profile with declared siblings and a future unknown member must survive the merge.
	original := json.RawMessage(`{"pinned_conversations":["c1"],"main_background_folded":false,"future_member":{"keep":[1,2]}}`)
	if err := st.PutSetting(ctx, backgroundActivityProfileKey, original); err != nil {
		t.Fatal(err)
	}
	b, changes := storeBridge(t, st)

	if err := b.SetVisibility(ctx, hidden); err != nil {
		t.Fatal(err)
	}
	if *changes != 1 {
		t.Fatalf("afterChange calls=%d, want 1", *changes)
	}
	var got map[string]json.RawMessage
	var stored json.RawMessage
	if _, err := st.Setting(ctx, backgroundActivityProfileKey, &stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stored, &got); err != nil {
		t.Fatal(err)
	}
	var folded bool
	if err := json.Unmarshal(got["main_background_folded"], &folded); err != nil || !folded {
		t.Fatalf("fold key = %s, want true", got["main_background_folded"])
	}
	var pins []string
	if err := json.Unmarshal(got["pinned_conversations"], &pins); err != nil || len(pins) != 1 || pins[0] != "c1" {
		t.Fatalf("sibling lost: %s", got["pinned_conversations"])
	}
	if string(got["future_member"]) != `{"keep":[1,2]}` {
		t.Fatalf("unknown future member not preserved: %s", got["future_member"])
	}

	// Expanding writes false and the hook fires again.
	if err := b.SetVisibility(ctx, pinned); err != nil {
		t.Fatal(err)
	}
	if *changes != 2 {
		t.Fatalf("afterChange calls=%d, want 2", *changes)
	}
	if _, err := st.Setting(ctx, backgroundActivityProfileKey, &stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stored, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got["main_background_folded"], &folded); err != nil || folded {
		t.Fatalf("fold key after pinned = %s, want false", got["main_background_folded"])
	}
}

func TestMergeBackgroundActivityFoldTable(t *testing.T) {
	out, err := mergeBackgroundActivityFold(nil, false)
	if err != nil || string(out) != `{"main_background_folded":false}` {
		t.Fatalf("empty merge = %s,%v", out, err)
	}
	out, err = mergeBackgroundActivityFold(json.RawMessage(`{"a":1}`), true)
	if err != nil || string(out) != `{"a":1,"main_background_folded":true}` {
		t.Fatalf("merge = %s,%v", out, err)
	}
	// A literal JSON null must be treated as an empty object, not panic on a nil map write.
	out, err = mergeBackgroundActivityFold(json.RawMessage(`null`), false)
	if err != nil || string(out) != `{"main_background_folded":false}` {
		t.Fatalf("null merge = %s,%v", out, err)
	}
	if _, err := mergeBackgroundActivityFold(json.RawMessage(`{not-json`), true); err == nil {
		t.Fatal("malformed current row must error")
	}
}

// A persisted literal null profile row must not panic the read-modify-write toggle path.
func TestBackgroundActivityStoreWriteOnNullProfileDoesNotPanic(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`null`)); err != nil {
		t.Fatal(err)
	}
	b, _ := storeBridge(t, st)
	if err := b.SetVisibility(ctx, pinned); err != nil {
		t.Fatalf("toggle on null profile: %v", err)
	}
	var stored json.RawMessage
	if _, err := st.Setting(ctx, backgroundActivityProfileKey, &stored); err != nil {
		t.Fatal(err)
	}
	var profile struct {
		Folded *bool `json:"main_background_folded"`
	}
	if err := json.Unmarshal(stored, &profile); err != nil || profile.Folded == nil || *profile.Folded {
		t.Fatalf("null profile after toggle = %s", stored)
	}
}

func TestBackgroundActivityStoreWriteErrorAndNilStore(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	st.FailSettings(errors.New("db down"))
	b, _ := storeBridge(t, st)
	if _, err := b.Folded(ctx); err == nil {
		t.Fatal("read error must propagate")
	}

	st2 := &platformtest.MemStore{}
	b2, _ := storeBridge(t, st2)
	st2.FailPuts(errors.New("write down"))
	if err := b2.SetVisibility(ctx, pinned); err == nil {
		t.Fatal("write error must propagate")
	}

	var nilStore func() Store
	b3 := NewStoreBackgroundActivityBridge(nilStore, nil)
	if folded, err := b3.Folded(ctx); err != nil || !folded {
		t.Fatalf("nil store read=(%v,%v), want (true,nil)", folded, err)
	}
	if err := b3.SetVisibility(ctx, pinned); err == nil {
		t.Fatal("nil store write must error")
	}
}

func TestBackgroundActivityStoreConcurrentToggles(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	b, _ := storeBridge(t, st)
	const goroutines, iterations = 16, 64
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				vis := hidden
				if (g+i)%2 == 0 {
					vis = pinned
				}
				if err := b.SetVisibility(ctx, vis); err != nil {
					t.Errorf("toggle: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	var stored json.RawMessage
	if _, err := st.Setting(ctx, backgroundActivityProfileKey, &stored); err != nil {
		t.Fatal(err)
	}
	var profile struct {
		Folded *bool `json:"main_background_folded"`
	}
	if err := json.Unmarshal(stored, &profile); err != nil || profile.Folded == nil {
		t.Fatalf("final profile invalid: %s %v", stored, err)
	}
}
