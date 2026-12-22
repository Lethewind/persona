package sessionspatch

type source struct {
	generation *byte
	segments   map[string]*byte
	complete   bool
}

// Delivery is a single snapshot on the manager's current node connection.
// The caller serializes history access through the final write to the Hub.
type Delivery struct {
	history *History
	machine string
	next    source
	refresh bool
}

// Delivery rejects partial reports on a replacement connection. The Hub
// marks both live and archived rows unknown on disconnect, so a patch
// relative to the old list cannot restore it, even for unchanged rows.
func (h *History) Delivery(machine string, generation *byte, complete bool, segments map[string]*byte) (Delivery, bool) {
	prior, published := h.sources[machine]
	changed := published && prior.generation != generation
	if changed && !complete {
		return Delivery{}, false
	}
	// Logical roots can remain on the same connection (or have none)
	// while one of their contributing machines reconnects. A partial or
	// offline contributor must not prevent other sources from publishing.
	refresh := changed || published && complete && !prior.complete
	for id, version := range segments {
		if last, ok := prior.segments[id]; !ok || last != version {
			refresh = true
			break
		}
	}
	next := source{generation: generation, complete: complete || prior.complete, segments: segments}
	return Delivery{history: h, machine: machine, next: next, refresh: refresh}, true
}

// Begin rejects a snapshot crossing connections without consuming the refresh.
func (d Delivery) Begin(current *byte) bool {
	if d.next.generation != current {
		return false
	}
	if d.refresh {
		d.forget()
	}
	return true
}

func (d Delivery) forget() {
	d.history.Forget(d.machine)
	delete(d.history.archived, d.machine)
}

// Finish commits the source only after the archive and primary sends
// succeed. If either failed, retry both with a complete snapshot.
func (d Delivery) Finish(ok bool) {
	if !ok {
		d.forget()
		return
	}
	if d.history.sources == nil {
		d.history.sources = make(map[string]source)
	}
	d.history.sources[d.machine] = d.next
}
