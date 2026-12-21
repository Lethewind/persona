package echomatch

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type binding struct {
	id     string
	source *proto.MessageSource
	start  bool
}

// Bindings snapshots the identity of matched user lines in a session.
// Its zero value leaves a page unchanged.
type Bindings struct {
	byLine, byItem map[string]binding
	hasStart       bool
}

// Bind associates a whole line, or only the send's parts of a shared line.
func (b *Bindings) Bind(line string, parts []string, clientID string, source *proto.MessageSource, start bool) {
	if b.byLine == nil {
		b.byLine, b.byItem = map[string]binding{}, map[string]binding{}
	}
	b.hasStart = b.hasStart || start
	r := binding{id: clientID, source: source, start: start}
	if len(parts) == 0 {
		b.byLine[line] = r
		return
	}
	for _, part := range parts {
		b.byItem[part] = r
	}
}

func (b Bindings) lookup(id string) (binding, bool) {
	r, ok := b.byItem[id]
	if !ok {
		r, ok = b.byLine[LineKey(id)]
	}
	return r, ok
}

// Apply returns a copy only when it needs to add metadata or remove the
// sender note. An explicit runtime ID has priority over a remembered start
// on every part of the input, including an image that has no ID of its own.
func (b Bindings) Apply(items []proto.Item) []proto.Item {
	if b.byLine == nil {
		return items
	}
	var conflicts map[string]bool
	if b.hasStart {
		for _, it := range items {
			if it.ClientMsgID == "" {
				continue
			}
			if r, ok := b.lookup(it.ID); ok && r.start && it.ClientMsgID != r.id {
				if conflicts == nil {
					conflicts = map[string]bool{}
				}
				conflicts[r.id] = true
			}
		}
	}
	var out []proto.Item
	for i, it := range items {
		r, ok := b.lookup(it.ID)
		if !ok || r.start && conflicts[r.id] {
			continue
		}
		source := it.Source
		if it.Role == "user" && r.source != nil && (source == nil || *source != *r.source) {
			source = r.source
		}
		text := it.Text
		if it.ClientMsgID != r.id && it.Role == "user" && it.Kind == proto.KindText {
			text, _ = transcript.CutT3CodeNote(text)
		}
		if it.ClientMsgID == r.id && it.Source == source && it.Text == text {
			continue
		}
		if out == nil {
			out = slices.Clone(items)
		}
		out[i].ClientMsgID, out[i].Source, out[i].Text = r.id, source, text
	}
	if out == nil {
		return items
	}
	return out
}

// ApplyReadOnlySources attaches known message sources onto user items carrying explicit ClientMsgIDs without
// mutating existing slices when nothing changes.
func ApplyReadOnlySources(items []proto.Item, byClientMsgID map[string]*proto.MessageSource) []proto.Item {
	if len(items) == 0 || len(byClientMsgID) == 0 {
		return items
	}
	var out []proto.Item
	for i, it := range items {
		if it.Role != "user" || it.ClientMsgID == "" {
			continue
		}
		src := byClientMsgID[it.ClientMsgID]
		if src == nil || (it.Source != nil && *it.Source == *src) {
			continue
		}
		if out == nil {
			out = slices.Clone(items)
		}
		out[i].Source = src
	}
	if out == nil {
		return items
	}
	return out
}
