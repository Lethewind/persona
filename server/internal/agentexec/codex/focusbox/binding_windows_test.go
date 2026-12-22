//go:build windows && focuslab

package focusbox

import "testing"

func TestFocusLabMulti(t *testing.T) {
	a, b := Open(t.TempDir()), Open(t.TempDir())
	home := t.TempDir()
	for _, st := range []Store{a, b} {
		id := t.TempDir()
		if err := st.Init(Target{Session: id, Home: home, Thread: id}); err != nil {
			t.Fatal(err)
		}
	}
	snap, _ := b.Read()
	id := snap.Target.Session
	dirs := a.dir + ";" + b.dir
	if st, _, err := focusBinding(dirs, id, id); err != nil || st != b {
		t.Fatal(st, err)
	}
	for _, bad := range []string{dirs + ";" + b.dir, dirs + ";" + t.TempDir()} {
		if _, _, err := focusBinding(bad, id, id); err == nil {
			t.Fatal("unsafe binding")
		}
	}
}
