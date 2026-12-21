package captures

import "sync"

// Work wakes the loop when a capture comes in. The Service holds it and its zero value is ready; the POST route and
// the loop share the one Work of a manager's layer, exactly as the Core component's did.
type Work struct {
	once sync.Once
	wake chan struct{}
}

func (w *Work) wakeup() chan struct{} {
	w.once.Do(func() { w.wake = make(chan struct{}, 1) })
	return w.wake
}

// Kick wakes the loop, without waiting.
func (w *Work) Kick() {
	select {
	case w.wakeup() <- struct{}{}:
	default:
	}
}
