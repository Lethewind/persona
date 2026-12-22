package uiplacements

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Binding freezes a group and eligible implementations. The zero Binding is ungrouped with no eligible hosts.
type Binding struct {
	group Label
	hosts []Label
}

// NewBinding records the group and hosts accepted together.
func NewBinding(group Label, hosts []Label) Binding {
	return Binding{group: group, hosts: slices.Clone(hosts)}
}

// EntryPresentation holds independently inherited leaves. The zero EntryPresentation is entirely inherited.
type EntryPresentation struct {
	visibility opt.Option[Visibility]
	slot       opt.Option[Slot]
	variant    opt.Option[EntryVariant]
}

// NewEntryPresentation sets only the supplied leaves.
func NewEntryPresentation(visibility opt.Option[Visibility], slot opt.Option[Slot], variant opt.Option[EntryVariant]) EntryPresentation {
	return EntryPresentation{visibility: visibility, slot: slot, variant: variant}
}

func (base EntryPresentation) overlay(next EntryPresentation) EntryPresentation {
	if !next.visibility.IsNone() {
		base.visibility = next.visibility
	}
	if !next.slot.IsNone() {
		base.slot = next.slot
	}
	if !next.variant.IsNone() {
		base.variant = next.variant
	}
	return base
}

// Entry is an entry's properties in one layer. The zero Entry is no ID.
type Entry struct {
	key          Key
	binding      opt.Option[Binding]
	presentation EntryPresentation
}

// NewEntry adds the supplied leaves for one ID.
func NewEntry(id Key, binding opt.Option[Binding], presentation EntryPresentation) Entry {
	id.known()
	return Entry{key: id, binding: binding, presentation: presentation}
}

// Style holds the region-wide leaves. The zero Style is entirely inherited.
type Style struct {
	limit   opt.Option[Limit]
	variant opt.Option[Label]
	indent  Indent
}

// NewStyle sets the supplied region-wide leaves.
func NewStyle(limit opt.Option[Limit], variant opt.Option[Label], indent Indent) Style {
	return Style{limit: limit, variant: variant, indent: indent}
}

// Bucket holds one region in one scope. The zero Bucket is no location.
type Bucket struct {
	location Location
	entries  []Entry
	order    []Key
	style    Style
}

// RestoreBucket validates the uniqueness of entry and order IDs before accepting a layer.
func RestoreBucket(location Location, entries []Entry, order []Key, style Style) (out outcome.Of[Bucket, Fail]) {
	location.key.known()
	seen := make(map[Key]bool, len(entries))
	for _, entry := range entries {
		entry.key.known()
		if seen[entry.key] {
			return out.Err(bad("entry"))
		}
		seen[entry.key] = true
	}
	clear(seen)
	for _, id := range order {
		id.known()
		if seen[id] {
			return out.Err(bad("order"))
		}
		seen[id] = true
	}
	return out.Ok(Bucket{location: location, entries: slices.Clone(entries), order: slices.Clone(order), style: style})
}

func (b Bucket) entry(id Key) Entry {
	id.known()
	for _, entry := range b.entries {
		if entry.key == id {
			return entry
		}
	}
	return Entry{key: id}
}

func withEntry(b Bucket, entry Entry) Bucket {
	b.entries = slices.Clone(b.entries)
	for i, old := range b.entries {
		if old.key == entry.key {
			b.entries[i] = entry
			return b
		}
	}
	b.entries = append(b.entries, entry)
	return b
}

// Sheet is one baseline or override collection. The zero Sheet is empty.
type Sheet struct{ sheet []Bucket }

// RestoreSheet accepts one bucket per region and scope.
func RestoreSheet(buckets []Bucket) (out outcome.Of[Sheet, Fail]) {
	seen := make(map[Location]bool, len(buckets))
	for _, bucket := range buckets {
		bucket.location.key.known()
		if seen[bucket.location] {
			return out.Err(bad("region"))
		}
		seen[bucket.location] = true
	}
	return out.Ok(Sheet{sheet: slices.Clone(buckets)})
}

func (s Sheet) at(location Location) Bucket {
	for _, bucket := range s.sheet {
		if bucket.location == location {
			return bucket
		}
	}
	return Bucket{location: location}
}

func withBucket(sheet Sheet, bucket Bucket) Sheet {
	next := slices.Clone(sheet.sheet)
	for i, old := range next {
		if old.location == bucket.location {
			next[i] = bucket
			return Sheet{sheet: next}
		}
	}
	return Sheet{sheet: append(next, bucket)}
}

func (s Sheet) layers(where Location) []Bucket {
	scopes := where.scope.layers()
	layers := make([]Bucket, 0, len(scopes))
	for _, scope := range scopes {
		layers = append(layers, s.at(Location{scope: scope, key: where.key}))
	}
	return layers
}

func (s Sheet) defines(where Location) bool {
	scopes := where.scope.layers()
	return slices.ContainsFunc(s.sheet, func(bucket Bucket) bool {
		return bucket.location.key == where.key && slices.Contains(scopes, bucket.location.scope)
	})
}

// Layout is the accepted baseline and explicit overrides for one owner. The zero Layout is unset.
type Layout struct {
	owner     Owner
	revision  Revision
	baseline  Sheet
	overrides Sheet
	timeline  Timeline
}

// NewLayout restores a canonical snapshot. An initial layout has an empty override sheet.
func NewLayout(owner Owner, revision Revision, baseline, overrides Sheet) Layout {
	if owner == (Owner{}) || revision == (Revision{}) {
		defect.Raise("uiplacements.NewLayout", "the zero Owner or Revision")
	}
	return Layout{owner: owner, revision: revision, baseline: baseline, overrides: overrides}
}

func (l Layout) known() {
	if l.owner == (Owner{}) {
		defect.Raise("uiplacements.Layout", "the zero Layout")
	}
}

// VariantChoices lists authorized alternative implementations at one location. The zero VariantChoices is no location.
type VariantChoices struct {
	location Location
	variants []Label
}

// NewVariantChoices records variants declared for a region in this scope.
func NewVariantChoices(location Location, variants []Label) VariantChoices {
	location.key.known()
	return VariantChoices{location: location, variants: slices.Clone(variants)}
}

// EntryChoices declares the editable leaves of one scoped entry. The zero EntryChoices is unspecified.
type EntryChoices struct {
	target       Target
	slots        []Slot
	variants     []EntryVariant
	visibilities []Visibility
}

// NewEntryChoices keeps omitted lists inheritable and explicit empty lists closed.
func NewEntryChoices(target Target, slots []Slot, variants []EntryVariant, visibilities []Visibility) EntryChoices {
	return EntryChoices{target, slices.Clone(slots), slices.Clone(variants), slices.Clone(visibilities)}
}

func (choices EntryChoices) allowsVisibility(value Visibility) bool {
	return value.editable() && (choices.visibilities == nil || slices.Contains(choices.visibilities, value))
}

func (choices EntryChoices) allows(value EntryPresentation) bool {
	if !value.slot.IsNone() {
		return slices.ContainsFunc(choices.slots, func(slot Slot) bool { return value.slot == opt.Some(slot) })
	}
	if !value.variant.IsNone() {
		return slices.ContainsFunc(choices.variants, func(variant EntryVariant) bool { return value.variant == opt.Some(variant) })
	}
	return choices.allowsVisibility(visibilityOf(value.visibility))
}

// Choices indexes the available changes. The zero Choices is an empty catalog.
type Choices struct {
	variants []VariantChoices
	entries  map[Target]EntryChoices
	indents  map[Location]IndentChoices
}

// NewChoices rejects ambiguous declarations before they can authorize an edit.
func NewChoices(variants []VariantChoices, entries []EntryChoices, indents []IndentChoices) (out outcome.Of[Choices, Fail]) {
	index := make(map[Target]EntryChoices, len(entries))
	for _, entry := range entries {
		target := entry.target
		if _, duplicate := index[target]; duplicate || target.key.IsNone() || !target.location.scope.editable() {
			return out.Err(bad("entryChoices"))
		}
		index[target] = entry
	}
	grids := make(map[Location]IndentChoices, len(indents))
	for _, choice := range indents {
		where := choice.location
		if _, duplicate := grids[where]; duplicate || !where.scope.editable() || !choice.valid() {
			return out.Err(bad("indentChoices"))
		}
		grids[where] = choice
	}
	return out.Ok(Choices{variants: slices.Clone(variants), entries: index, indents: grids})
}

// Recommendation is the current offered layout and native choices for an owner. The zero Recommendation is unset.
type Recommendation struct {
	digest   Digest
	baseline Sheet
	choices  Choices
	timeline TimelineRecommendation
}

// NewRecommendation binds the current recommendations and choices to their digest.
func NewRecommendation(digest Digest, baseline Sheet, choices Choices) Recommendation {
	if digest == (Digest{}) {
		defect.Raise("uiplacements.NewRecommendation", "the zero Digest")
	}
	return Recommendation{digest: digest, baseline: baseline, choices: choices}
}

func (r Recommendation) choicesFor(target Target) EntryChoices {
	var result EntryChoices
	for _, scope := range target.location.scope.layers() {
		target.location.scope = scope
		choice, found := r.choices.entries[target]
		if !found {
			continue
		}
		result.target = choice.target
		if choice.slots != nil {
			result.slots = choice.slots
		}
		if choice.variants != nil {
			result.variants = choice.variants
		}
		if choice.visibilities != nil {
			result.visibilities = choice.visibilities
		}
	}
	return result
}

func (r Recommendation) known() {
	if r.digest == (Digest{}) {
		defect.Raise("uiplacements.Recommendation", "the zero Recommendation")
	}
}

func (r Recommendation) allowsVariant(where Location, variant Label) bool {
	recommended := combine(where, r.baseline.layers(where))
	if recommended.style.variant == opt.Some(variant) {
		return true
	}
	scopes := where.scope.layers()
	for _, choice := range r.choices.variants {
		if choice.location.key == where.key &&
			slices.Contains(scopes, choice.location.scope) &&
			slices.Contains(choice.variants, variant) {
			return true
		}
	}
	return false
}
