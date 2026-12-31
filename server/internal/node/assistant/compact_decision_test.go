package assistant

import "testing"

// keptBoundaries is what the node keeps of the boundaries of the conversations it started, by id.
type keptBoundaries map[string]bool

func (k keptBoundaries) HasWriteLaunchKept(id string) bool { return k[id] }
func (k keptBoundaries) ForgetWriteLaunchKept(id string)   { delete(k, id) }

// A compaction starts a conversation as the main one by the manager's word. When the manager gives no decision of its
// own, the stored mark says so, or a boundary kept for it; the manager's word that it is another one forgets that.
func TestCompactStartsAsMain(t *testing.T) {
	kept := keptBoundaries{"kept": true}
	for _, c := range []struct {
		name                                string
		id                                  string
		stored, isMain, originKnown, answer bool
		want                                bool
	}{
		{"stored as main", "plain", true, false, false, true, true},
		{"the manager says main", "plain", false, true, false, true, true},
		{"an empty answer, a boundary kept", "kept", false, false, false, true, true},
		{"no answer, a boundary kept", "kept", false, false, false, false, true},
		{"no answer, nothing kept", "plain", false, false, false, false, false},
		{"stored as main, the manager says another", "plain", true, false, true, true, false},
		{"the manager says another, a boundary kept", "kept", false, false, true, true, false},
		{"no answer after the manager said another", "kept", false, false, false, false, false},
	} {
		if got := W122CompactStartsAsMain(kept, c.id, c.stored, c.isMain, c.originKnown, c.answer); got != c.want {
			t.Errorf("%s: main=%v, want %v", c.name, got, c.want)
		}
	}
}
