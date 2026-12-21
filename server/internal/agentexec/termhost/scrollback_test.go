package termhost

import (
	"slices"
	"testing"
)

func TestAboveScreen(t *testing.T) {
	for _, c := range []struct {
		name            string
		out, shown, all []string
	}{
		{"blank lines", []string{"a", "b", "", "c", "$ ls"}, []string{"b", "c", "$"}, []string{"a", "b", "c", "$"}},
		{"repeats", []string{"x", "y", "x", "y", "z"}, []string{"x", "y", "z"}, []string{"x", "y", "x", "y", "z"}},
		{"latest", []string{"p", "q", "p", "q"}, []string{"p", "q"}, []string{"p", "q", "p", "q"}},
		{"no place", []string{"a", "b"}, []string{"c", "d"}, []string{"a", "b", "c", "d"}},
		{"empty screen", []string{"a", "b"}, nil, []string{"a", "b"}},
	} {
		if got := AboveScreen(c.out, c.shown); !slices.Equal(got, c.all) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
