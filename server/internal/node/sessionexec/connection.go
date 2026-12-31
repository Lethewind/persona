package sessionexec

import "sync/atomic"

// ConnectionRef publishes one immutable binding per logical connection.
// A transport resume keeps its binding. Replacement publishes a fresh
// generation, even if the same endpoint is bound again.
type ConnectionRef[T any] struct {
	current atomic.Pointer[Binding[T]]
}

type Binding[T any] struct {
	ref        *ConnectionRef[T]
	value      T
	generation uint64
}

func (r *ConnectionRef[T]) Bind(value T) *Binding[T] {
	for {
		old := r.current.Load()
		b := &Binding[T]{ref: r, value: value, generation: 1}
		if old != nil {
			b.generation = old.generation + 1
		}
		if r.current.CompareAndSwap(old, b) {
			return b
		}
	}
}

func (r *ConnectionRef[T]) Snapshot() *Binding[T] {
	b := r.current.Load()
	if b == nil || b.ref == nil {
		return nil
	}
	return b
}

func (r *ConnectionRef[T]) Load() T { return r.Snapshot().Value() }

func (b *Binding[T]) Value() T {
	if b == nil {
		var zero T
		return zero
	}
	return b.value
}

func (b *Binding[T]) Current() bool { return b != nil && b.ref.current.Load() == b }

// Generation is the connection's replacement generation, starting at one. A
// zero binding reports zero.
func (b *Binding[T]) Generation() uint64 {
	if b == nil {
		return 0
	}
	return b.generation
}

func (b *Binding[T]) Release() bool {
	if b == nil {
		return false
	}
	return b.ref.current.CompareAndSwap(b, &Binding[T]{generation: b.generation})
}

// LoadedConnection is which connection of a resident node serves: the one that began last, from when its state has
// loaded until it ends. State loads beside the connection, so it can finish after that connection ended or a later one
// began: it then takes nothing.
type LoadedConnection[C comparable] struct {
	current atomic.Pointer[arrival[C]]
}

type arrival[C comparable] struct {
	conn   C
	loaded bool
}

// Begin makes conn the connection to serve once its state has loaded. The one before it serves no more.
func (l *LoadedConnection[C]) Begin(conn C) { l.current.Store(&arrival[C]{conn: conn}) }

// Loaded has conn serve, and says whether it does: false when it ended meanwhile, or a later one began.
func (l *LoadedConnection[C]) Loaded(conn C) bool {
	for {
		a := l.current.Load()
		if a == nil || a.conn != conn {
			return false
		}
		if a.loaded || l.current.CompareAndSwap(a, &arrival[C]{conn: conn, loaded: true}) {
			return true
		}
	}
}

// End has conn serve no more. It leaves a later one as it is.
func (l *LoadedConnection[C]) End(conn C) {
	for a := l.current.Load(); a != nil && a.conn == conn; a = l.current.Load() {
		if l.current.CompareAndSwap(a, nil) {
			return
		}
	}
}

// Serving is the connection that serves now, the zero C and false when none does.
func (l *LoadedConnection[C]) Serving() (conn C, ok bool) {
	if a := l.current.Load(); a != nil && a.loaded {
		return a.conn, true
	}
	return conn, false
}
