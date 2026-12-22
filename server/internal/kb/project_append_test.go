package kb

import (
	"errors"
	"testing"
)

//persona:layer testkit

func TestProjectAppendWithCreateFalse(t *testing.T) {
	for _, op := range []string{"", "append-1"} {
		e := testEngine(t, nil)
		u := UserUpdate{Create: new(false), OpID: op, Update: Update{Log: "progress"}}
		if _, err := e.ApplyUser(KindProject, "missing", u); !errors.Is(err, ErrNotFound) {
			t.Fatalf("op %q: unknown project returned %v", op, err)
		}
		if _, ok := e.Store.Project("missing"); ok {
			t.Fatal("created unknown project")
		}
		id, err := e.ApplyUser(KindProject, "known", UserUpdate{Update: Update{Name: "known"}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.ApplyUser(KindProject, id, u); err != nil || got != id {
			t.Fatalf("op %q: append %q: %v", op, got, err)
		}
		if op != "" {
			if _, err := e.ApplyUser(KindProject, id, u); err != nil {
				t.Fatal(err)
			}
		}
		if lines := e.Store.Log(id, 10); len(lines) != 1 {
			t.Fatalf("op %q: expected one timeline entry, got %d", op, len(lines))
		}
	}
}
