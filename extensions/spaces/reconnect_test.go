package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/ui"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Exercise ordinary host-supplied data directories. Matching record keys
// neither identify a store nor let a previous render supply its contents.
func TestReconnectIsolatesPageAndCard(t *testing.T) {
	seed := func(dir, title string) string {
		t.Helper()
		var id string
		err := store.Open(dir).Update(func(b *kernel.Base, now time.Time) error {
			name := "Schedule"
			sp, err := b.PutSpace(kernel.SpaceInput{ID: "shared", Name: &name})
			if err != nil {
				return err
			}
			if err := sp.PutType(kernel.Type{
				Key: "job", Name: "Job",
				Flow:  []kernel.Stage{{Name: "Open", Phase: kernel.Todo}, {Name: "Closed", Phase: kernel.Done}},
				Props: []kernel.Prop{{Key: "due", Name: "Due", Kind: kernel.KindDate}},
			}, now); err != nil {
				return err
			}
			e, err := sp.PutEntity(b, kernel.EntityInput{
				Type: "job", Title: &title, Values: map[string]any{"due": "2000-01-01"},
			}, now)
			if err == nil {
				id = e.ID
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := t.TempDir(), t.TempDir()
	id := seed(a, "Alpha")
	if id != seed(b, "Bravo") {
		t.Fatal("fixtures must use identical record keys")
	}
	p := program()
	connect := func(dir string) {
		t.Helper()
		in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: dir}}}
		if _, err := p.Init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		for _, name := range []string{ui.PageUI, ui.CardUI} {
			r := &ext.UIRequest{}
			r.Contribution, r.Size, r.UIVersion = name, wire.SizeFull, 4
			if name == ui.CardUI {
				r.Size = wire.SizeCompact
			}
			view, err := p.UI[name].Render(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			for _, title := range []string{"Alpha", "Bravo", "Discarded", "Updated"} {
				if bytes.Contains(raw, []byte(title)) != (title == want) {
					t.Fatalf("%s expected only %q, unexpected result for %q", name, want, title)
				}
			}
		}
	}
	edit := func(title string, result error) error {
		return store.Open(a).Update(func(base *kernel.Base, now time.Time) error {
			if _, err := base.Spaces[0].PutEntity(base, kernel.EntityInput{ID: id, Title: &title}, now); err != nil {
				return err
			}
			return result
		})
	}
	connect(a)
	check("Alpha")
	rollback := errors.New("rollback")
	if err := edit("Discarded", rollback); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	check("Alpha")
	connect(b)
	check("Bravo")
	if err := edit("Updated", nil); err != nil {
		t.Fatal(err)
	}
	check("Bravo")
	connect(a)
	check("Updated")
}
