package host

import (
	"reflect"
	"slices"
	"strings"
	"sync"
)

// PaneRef is a pane of some host: the host's kind and the host's own id for it.
//
// Stored and sent (the hub's database, sessions, hook payloads) as String: "<kind>:<id>", except herdr panes, which
// stay bare as they always were ("w1:p2") — a string with no known host prefix is a herdr pane.
type PaneRef struct {
	Kind string
	ID   string
}

// String is the stored form: bare for herdr, "<kind>:<id>" for any other host.
func (p PaneRef) String() string {
	if p.Kind == Herdr || p.Kind == "" {
		return p.ID
	}
	return p.Kind + ":" + p.ID
}

// Registry holds the hosts a node drives, by kind, in the order added. Set replaces them all at once (the node
// switching engines); the slices it hands out are never changed afterwards.
type Registry struct {
	mu    sync.RWMutex
	hosts []Host
}

// NewRegistry holds hosts; the first one of a kind wins.
func NewRegistry(hosts ...Host) *Registry {
	r := &Registry{}
	r.Set(hosts...)
	return r
}

// Set replaces the hosts; the first one of a kind wins.
func (r *Registry) Set(hosts ...Host) {
	if r == nil {
		return
	}
	var out []Host
	for _, h := range hosts {
		if h != nil && h.Kind() != "" && !slices.ContainsFunc(out, func(o Host) bool { return o.Kind() == h.Kind() }) {
			out = append(out, h)
		}
	}
	r.mu.Lock()
	r.hosts = out
	r.mu.Unlock()
}

// All are the hosts in the order added.
func (r *Registry) All() []Host {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.hosts)
}

// Get is the host of a kind, nil when none is registered.
func (r *Registry) Get(kind string) Host {
	if r == nil || kind == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, h := range r.hosts {
		if h.Kind() == kind {
			return h
		}
	}
	return nil
}

// Ref parses a stored pane (ParsePane); it does not depend on which hosts are registered.
func (r *Registry) Ref(pane string) PaneRef { return ParsePane(pane) }

// ParsePane parses a stored pane: "<kind>:<id>" for a known host kind other than herdr (Kinds), anything else is a
// herdr pane — herdr's own ids hold a colon too ("w79:p2"), and so does an unprefixed "<uuid>:<uuid>".
func ParsePane(pane string) PaneRef {
	if kind, id, ok := strings.Cut(pane, ":"); ok && kind != Herdr && slices.Contains(Kinds, kind) {
		return PaneRef{Kind: kind, ID: id}
	}
	return PaneRef{Kind: Herdr, ID: pane}
}

// Pane is the host a stored pane belongs to (nil when that host is not registered on this machine) and its ref.
func (r *Registry) Pane(pane string) (Host, PaneRef) {
	ref := r.Ref(pane)
	return r.Get(ref.Kind), ref
}

// SameHost compares registrations by identity. An uncomparable host cannot
// establish that a snapshot still belongs to the registered instance.
func SameHost(a, b Host) bool {
	return a != nil && b != nil && reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

// SameInventory requires the complete set of hosts and the original sequence
// of every observation. The caller holds the node's discovery lock.
func (r *Registry) SameInventory(targets []Host, sequences []uint64, current map[string]uint64) bool {
	all := r.All()
	if len(all) != len(targets) || len(sequences) != len(targets) {
		return false
	}
	for i, h := range targets {
		if h == nil || current[h.Kind()] != sequences[i] || !slices.ContainsFunc(all, func(a Host) bool { return SameHost(a, h) }) {
			return false
		}
		for _, earlier := range targets[:i] {
			if earlier.Kind() == h.Kind() {
				return false
			}
		}
	}
	return true
}
