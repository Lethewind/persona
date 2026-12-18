package donealert

import "time"

// TurnGen: key's followed turn's generation, for the root's finished-push tests that run its delayed check at once.
func TurnGen(t *Turns, key string) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil {
		return 0, false
	}
	return tr.gen, true
}

// SetTurnStart: key's followed turn's start, for the root's tests of a turn begun earlier.
func SetTurnStart(t *Turns, key string, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turns[key].start = at
}
