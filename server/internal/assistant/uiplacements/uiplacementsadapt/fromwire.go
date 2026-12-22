package uiplacementsadapt

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// decoder keeps the first failure so aggregate constructors only receive validated parts.
type decoder struct {
	err          error
	timelineSeed uiplacements.TimelineSeed
}

func read[T any](d *decoder, value outcome.Of[T, uiplacements.Fail]) T {
	parsed, failure := outcome.Unpack(value)
	if failure != nil && d.err == nil {
		d.err = failureError("decode", failure)
	}
	return parsed
}

func (d *decoder) location(scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) (where uiplacements.Location) {
	key := read(d, uiplacements.ParseKey(region.String()))
	if scope == "" && d.err == nil {
		d.err = errors.New("UI placements: missing scope")
	}
	if d.err != nil {
		return where
	}
	return uiplacements.NewLocation(uiplacements.ParseScope(scope.String()), key)
}

func (d *decoder) entry(row assistantwire.UIPlacementEntry) (entry uiplacements.Entry) {
	id := read(d, uiplacements.ParseKey(row.ID.String()))
	if d.err != nil {
		return entry
	}
	binding := opt.None[uiplacements.Binding]()
	if row.Binding != nil {
		hosts := make([]uiplacements.Label, 0, len(row.Binding.Hosts))
		for _, host := range row.Binding.Hosts {
			hosts = append(hosts, uiplacements.ParseLabel(host))
		}
		binding = opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel(row.Binding.Group), hosts))
	}
	visibility := opt.None[uiplacements.Visibility]()
	if row.Visibility != "" {
		visibility = opt.Some(uiplacements.ParseVisibility(string(row.Visibility)))
	}
	slot := opt.None[uiplacements.Slot]()
	if row.Slot != "" {
		slot = opt.Some(read(d, uiplacements.ParseSlot(row.Slot.String())))
	}
	variant := opt.None[uiplacements.EntryVariant]()
	if row.Variant != "" {
		variant = opt.Some(read(d, uiplacements.ParseEntryVariant(row.Variant.String())))
	}
	return uiplacements.NewEntry(id, binding, uiplacements.NewEntryPresentation(visibility, slot, variant))
}

func (d *decoder) indent(value *assistantwire.UIPlacementIndent) (indent uiplacements.Indent) {
	if value == nil {
		return indent
	}
	heading := opt.None[uiplacements.HeadingUnits]()
	if value.HeadingUnits != nil {
		heading = opt.Some(read(d, uiplacements.ParseHeadingUnits(*value.HeadingUnits)))
	}
	row := opt.None[uiplacements.RowUnits]()
	if value.RowUnits != nil {
		row = opt.Some(read(d, uiplacements.ParseRowUnits(*value.RowUnits)))
	}
	return uiplacements.NewIndent(heading, row, uiplacements.ParseIndentAnchor(string(value.Anchor)))
}

func (d *decoder) sheet(rows []assistantwire.UIPlacementBucket) (sheet uiplacements.Sheet) {
	buckets := make([]uiplacements.Bucket, 0, len(rows))
	for _, row := range rows {
		where := d.location(row.Scope, row.RegionID)
		entries := make([]uiplacements.Entry, 0, len(row.Entries))
		for _, entry := range row.Entries {
			entries = append(entries, d.entry(entry))
		}
		order := make([]uiplacements.Key, 0, len(row.Order))
		for _, id := range row.Order {
			order = append(order, read(d, uiplacements.ParseKey(id.String())))
		}
		limit := opt.None[uiplacements.Limit]()
		if row.Limit != nil {
			limit = opt.Some(read(d, uiplacements.ParseLimit(*row.Limit)))
		}
		variant := opt.None[uiplacements.Label]()
		if row.Variant != "" {
			variant = opt.Some(uiplacements.ParseLabel(row.Variant.String()))
		}
		if d.err != nil {
			return sheet
		}
		style := uiplacements.NewStyle(limit, variant, d.indent(row.Indent))
		buckets = append(buckets, read(d, uiplacements.RestoreBucket(where, entries, order, style)))
		if d.err != nil {
			return sheet
		}
	}
	return read(d, uiplacements.RestoreSheet(buckets))
}

func (d *decoder) owner(owner assistantwire.UIPlacementOwnerRef) uiplacements.Owner {
	return read(d, uiplacements.ParseOwner(string(owner.Kind), owner.HubScope, owner.ManagerID.String()))
}

func restore(row assistantwire.UIPlacementLayout) (layout uiplacements.Layout, err error) {
	d := decoder{}
	owner := d.owner(row.Owner)
	revision := read(&d, uiplacements.ParseRevision(row.Revision.String()))
	baseline := d.sheet(row.Baseline)
	overrides := d.sheet(row.Overrides)
	if d.err != nil {
		return layout, d.err
	}
	return uiplacements.NewLayout(owner, revision, baseline, overrides), nil
}

func readRecommendation(w assistantwire.UIPlacementRecommendation) (rec uiplacements.Recommendation, err error) {
	d := decoder{}
	digest := read(&d, uiplacements.ParseDigest(w.Digest))
	baseline := d.sheet(w.Baseline)
	choices := make([]uiplacements.VariantChoices, 0, len(w.VariantChoices))
	for _, choice := range w.VariantChoices {
		where := d.location(choice.Scope, choice.RegionID)
		if d.err != nil {
			return rec, d.err
		}
		variants := make([]uiplacements.Label, 0, len(choice.Variants))
		for _, id := range choice.Variants {
			variants = append(variants, uiplacements.ParseLabel(id.String()))
		}
		choices = append(choices, uiplacements.NewVariantChoices(where, variants))
	}
	entries := make([]uiplacements.EntryChoices, 0, len(w.EntryChoices))
	for _, choice := range w.EntryChoices {
		target := d.target(assistantwire.UIPlacementTarget{Scope: choice.Scope, RegionID: choice.RegionID, ID: choice.ID})
		slots := choiceList(choice.Slots, func(id assistantwire.UIPlacementSlotID) uiplacements.Slot {
			return read(&d, uiplacements.ParseSlot(id.String()))
		})
		variants := choiceList(choice.Variants, func(id assistantwire.UIPlacementEntryVariantID) uiplacements.EntryVariant {
			return read(&d, uiplacements.ParseEntryVariant(id.String()))
		})
		visibilities := choiceList(choice.Visibilities, func(value assistantwire.UIPlacementVisibility) uiplacements.Visibility {
			return uiplacements.ParseVisibility(string(value))
		})
		entries = append(entries, uiplacements.NewEntryChoices(target, slots, variants, visibilities))
	}
	indents := make([]uiplacements.IndentChoices, 0, len(w.IndentChoices))
	for _, choice := range w.IndentChoices {
		where := d.location(choice.Scope, choice.RegionID)
		bounds := uiplacements.NewIndentBounds(
			read(&d, uiplacements.ParseHeadingUnits(choice.MinHeadingUnits)), read(&d, uiplacements.ParseHeadingUnits(choice.MaxHeadingUnits)),
			read(&d, uiplacements.ParseRowUnits(choice.MinRowUnits)), read(&d, uiplacements.ParseRowUnits(choice.MaxRowUnits)))
		anchors := choiceList(choice.Anchors, func(anchor assistantwire.UIPlacementIndentAnchor) uiplacements.IndentAnchor {
			return uiplacements.ParseIndentAnchor(string(anchor))
		})
		defaults := d.indent(&assistantwire.UIPlacementIndent{HeadingUnits: &choice.DefaultHeadingUnits, RowUnits: &choice.DefaultRowUnits, Anchor: choice.DefaultAnchor})
		indents = append(indents, uiplacements.NewIndentChoices(where, bounds, anchors, defaults))
	}
	catalog := read(&d, uiplacements.NewChoices(choices, entries, indents))
	if d.err != nil {
		return rec, d.err
	}
	recommendation := uiplacements.NewRecommendation(digest, baseline, catalog)
	if w.Timeline != nil {
		timeline, err := recommendationTimelineDomain(w.Timeline)
		if err != nil {
			return rec, err
		}
		recommendation = recommendation.WithTimeline(timeline)
	}
	return recommendation, nil
}

func choiceList[Wire, Value any](items []Wire, parse func(Wire) Value) []Value {
	if items == nil {
		return nil
	}
	values := make([]Value, len(items))
	for index, item := range items {
		values[index] = parse(item)
	}
	return values
}

func (d *decoder) target(w assistantwire.UIPlacementTarget) (target uiplacements.Target) {
	where := d.location(w.Scope, w.RegionID)
	id := opt.None[uiplacements.Key]()
	if w.ID != "" {
		id = opt.Some(read(d, uiplacements.ParseKey(w.ID.String())))
	}
	if d.err != nil {
		return target
	}
	return uiplacements.NewTarget(where, id)
}

func (d *decoder) batch(w assistantwire.UIPlacementPatch) uiplacements.Batch {
	owner := d.owner(w.Owner)
	revision := read(d, uiplacements.ParseRevision(w.Revision.String()))
	commands := make([]uiplacements.Command, 0, len(w.Operations))
	for _, operation := range w.Operations {
		commands = append(commands, d.command(operation))
		if d.err != nil {
			break
		}
	}
	return uiplacements.NewBatch(owner, revision, commands)
}

func (d *decoder) command(w assistantwire.UIPlacementOp) uiplacements.Command {
	if !w.Op.Valid() {
		return nil
	}
	if w.Op == assistantwire.UIPlacementOpAdoptRecommendation {
		revision := read(d, uiplacements.ParseRevision(w.Revision.String()))
		digest := read(d, uiplacements.ParseDigest(w.RecommendationDigest))
		confirmed := make([]uiplacements.Confirmation, 0, len(w.Confirmed))
		for _, confirmation := range w.Confirmed {
			confirmed = append(confirmed, uiplacements.NewConfirmation(d.target(confirmation.Target), uiplacements.ParseLeaf(string(confirmation.Leaf))))
		}
		return uiplacements.NewAdoption(revision, digest, confirmed)
	}
	if w.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline {
		revision := read(d, uiplacements.ParseRevision(w.Revision.String()))
		digest := read(d, uiplacements.ParseDigest(w.RecommendationDigest))
		return uiplacements.NewAdoptTimelineBaseline(revision, digest, d.timelineSeed)
	}
	switch w.Op {
	case assistantwire.UIPlacementOpSetTimelinePosition:
		class := read(d, uiplacements.ParseTimelineClass(string(w.ClassID)))
		position := read(d, uiplacements.ParseTimelinePosition(string(w.Position)))
		return uiplacements.NewSetTimelinePosition(uiplacements.ParseScope(w.Scope.String()), class, position)
	case assistantwire.UIPlacementOpSetTimelineScene:
		disclosure := opt.None[uiplacements.Label]()
		if w.InitialDisclosure != "" {
			disclosure = opt.Some(read(d, uiplacements.ParseTimelineDisclosure(string(w.InitialDisclosure))))
		}
		grouping := opt.None[uiplacements.Label]()
		if w.Grouping != "" {
			grouping = opt.Some(read(d, uiplacements.ParseTimelineGrouping(string(w.Grouping))))
		}
		style := opt.None[uiplacements.Label]()
		if w.Style != "" {
			style = opt.Some(read(d, uiplacements.ParseTimelineStyle(string(w.Style))))
		}
		scene := uiplacements.NewTimelineScene(disclosure, grouping, style)
		return uiplacements.NewSetTimelineScene(uiplacements.ParseScope(w.Scope.String()), scene)
	case assistantwire.UIPlacementOpClearTimelineOverride:
		class := opt.None[uiplacements.Label]()
		if w.ClassID != "" {
			class = opt.Some(read(d, uiplacements.ParseTimelineClass(string(w.ClassID))))
		}
		leaf := ""
		if w.TimelineLeaf != nil {
			leaf = string(*w.TimelineLeaf)
		}
		return uiplacements.NewClearTimelineOverride(
			uiplacements.ParseScope(w.Scope.String()), uiplacements.ParseLabel(leaf), class)
	}
	if w.Target == nil {
		d.err = errors.New("UI placements: missing operation target")
		return nil
	}
	target := d.target(*w.Target)
	switch w.Op {
	case assistantwire.UIPlacementOpSetVisibility:
		return uiplacements.NewSetVisibility(target, uiplacements.ParseVisibility(string(w.Visibility)))
	case assistantwire.UIPlacementOpMoveBefore:
		before := read(d, uiplacements.ParseKey(w.BeforeID.String()))
		return uiplacements.NewMoveBefore(target, before)
	case assistantwire.UIPlacementOpSetLimit:
		if w.Limit == nil {
			d.err = errors.New("UI placements: missing limit")
			return nil
		}
		return uiplacements.NewSetLimit(target, read(d, uiplacements.ParseLimit(*w.Limit)))
	case assistantwire.UIPlacementOpSetVariant:
		return uiplacements.NewSetVariant(target, uiplacements.ParseLabel(w.Variant.String()))
	case assistantwire.UIPlacementOpSetIndent:
		return uiplacements.NewSetIndent(target, d.indent(w.Indent))
	case assistantwire.UIPlacementOpSetSlot:
		return uiplacements.NewSetSlot(target, read(d, uiplacements.ParseSlot(w.Slot.String())))
	case assistantwire.UIPlacementOpSetEntryVariant:
		if w.EntryVariant == nil {
			d.err = errors.New("UI placements: missing entry variant")
			return nil
		}
		return uiplacements.NewSetEntryVariant(target, read(d, uiplacements.ParseEntryVariant(w.EntryVariant.String())))
	case assistantwire.UIPlacementOpClearOverride:
		return uiplacements.NewClearOverride(uiplacements.NewConfirmation(target, uiplacements.ParseLeaf(string(w.Leaf))))
	}
	return nil
}
