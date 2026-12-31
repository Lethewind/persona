package sessionexec

import (
	"sync"
	"testing"
)

// Only the connection that began last serves, from when it has loaded until it ends, in whatever order the others load
// and end.
func TestLoadedConnectionIsTheLastToBegin(t *testing.T) {
	var l LoadedConnection[string]
	serves := func(want string) {
		t.Helper()
		if got, ok := l.Serving(); got != want || ok != (want != "") {
			t.Fatalf("serving %q (%v), want %q", got, ok, want)
		}
	}
	if l.Loaded("a") {
		t.Fatal("one that never began serves")
	}
	l.Begin("a")
	serves("")
	if !l.Loaded("a") || !l.Loaded("a") {
		t.Fatal("it does not serve once loaded")
	}
	serves("a")
	l.Begin("b")
	serves("")
	if l.Loaded("a") {
		t.Fatal("one replaced serves again")
	}
	l.End("a")
	if !l.Loaded("b") {
		t.Fatal("the end of the one before ended the last")
	}
	serves("b")
	l.End("b")
	if l.Loaded("b") {
		t.Fatal("one that ended serves again")
	}
	serves("")
}

// The state of a connection may load as it ends and as the next begins: the next serves all the same.
func TestLoadedConnectionUnderContention(t *testing.T) {
	for range 500 {
		var l LoadedConnection[string]
		l.Begin("a")
		var wg sync.WaitGroup
		wg.Go(func() { l.Loaded("a") })
		wg.Go(func() { l.End("a") })
		wg.Go(func() {
			l.Begin("b")
			l.Loaded("b")
		})
		wg.Wait()
		if got, _ := l.Serving(); got != "b" {
			t.Fatalf("serving %q", got)
		}
	}
}
