package historyread

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// Machine supplies the visible rows of one node and its source states.
type Machine struct {
	id    string
	fetch func(context.Context, map[string]any) (historywire.Answer, error)
}

// NewMachine binds the machine id to its sessions.history call.
func NewMachine(id string, fetch func(context.Context, map[string]any) (historywire.Answer, error)) Machine {
	return Machine{id: id, fetch: fetch}
}

// Machines reads each node concurrently. Keep input order for source states regardless of response order.
func Machines(ctx context.Context, q historywire.Query, machines []Machine) historywire.Answer {
	parts, states := SideBySide(machines, func(m Machine) (sessionhistory.Part[historywire.Row], []historywire.SourceState) {
		return m.read(ctx, q)
	})
	sources := []historywire.SourceState{}
	for _, list := range states {
		sources = append(sources, list...)
	}
	return Answer(parts, sources, q.Limit)
}

// SideBySide reads every source at once. What each gave is in the order of the sources.
func SideBySide[S, P, T any](sources []S, read func(S) (P, T)) ([]P, []T) {
	parts, states := make([]P, len(sources)), make([]T, len(sources))
	var wg sync.WaitGroup
	wg.Add(len(sources))
	for i, s := range sources {
		go func() {
			defer wg.Done()
			parts[i], states[i] = read(s)
		}()
	}
	wg.Wait()
	return parts, states
}

func (m Machine) read(ctx context.Context, q historywire.Query) (sessionhistory.Part[historywire.Row], []historywire.SourceState) {
	id := m.id
	prefix := id + "\x00"
	var sources []historywire.SourceState
	fetch := func(ctx context.Context, sub historywire.Query, cursor string) (Page[historywire.Row], error) {
		ans, err := m.fetch(ctx, sub.Params(cursor))
		if err != nil {
			return Page[historywire.Row]{}, err
		}
		sources = mergeSources(sources, ans.Sources)
		page := NewPage[historywire.Row](ans.NextCursor, ans.Complete)
		// A node key includes progress past filtered rows. Other source cursors are opaque.
		if k, err := historywire.DecodeCursor(ans.NextCursor); err == nil && k != nil {
			page.Reach(sessionhistory.NewKey(k.T, prefix+k.K))
		}
		for _, r := range ans.Rows {
			r.Session.MachineID = id
			page.Add(sessionhistory.NewKey(r.At().UnixMilli(), prefix+r.NodeKey()), r)
		}
		return page, nil
	}
	part, complete, err := Collect(ctx, fetch, q)
	if err != nil {
		reason := historywire.ReasonFailed
		switch {
		case errors.Is(err, apierr.ErrOffline):
			reason = historywire.ReasonOffline
		case strings.Contains(err.Error(), "unknown method"):
			reason = historywire.ReasonNodeUnsupported
		}
		return part, []historywire.SourceState{{Machine: id, Reason: reason}}
	}
	if len(sources) == 0 { // A node that names no source: what it gave is all it has.
		return part, []historywire.SourceState{{Machine: id, Honored: true, Complete: complete}}
	}
	allComplete := true
	for i := range sources {
		s := &sources[i]
		s.Machine = id
		allComplete = allComplete && s.Honored && s.Complete
	}
	// A node can flag a gap without attributing it to an individual source.
	if !complete && allComplete {
		for i := range sources {
			sources[i].Complete = false
		}
	}
	return part, sources
}

func mergeSources(acc, next []historywire.SourceState) []historywire.SourceState {
	for _, s := range next {
		idx := -1
		for i := range acc {
			if acc[i].Source == s.Source && acc[i].Runtime == s.Runtime {
				idx = i
				break
			}
		}
		if idx < 0 {
			acc = append(acc, s)
			continue
		}
		acc[idx].Honored = acc[idx].Honored && s.Honored
		acc[idx].Complete = acc[idx].Complete && s.Complete
		if acc[idx].Reason == "" && s.Reason != "" {
			acc[idx].Reason = s.Reason
		}
	}
	return acc
}
