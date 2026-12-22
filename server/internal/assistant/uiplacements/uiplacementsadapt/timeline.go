package uiplacementsadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// storedTimelineSection is the optional timeline member of the same settings row as the legacy layout. Every array
// boundary is preserving so a legacy PATCH that carries this section forward also keeps future nested members.
type storedTimelineSection struct {
	Adopted   bool                                            `json:"adopted,omitempty"`
	Baseline  []settingshape.Preserving[storedTimelineBucket] `json:"baseline"`
	Overrides []settingshape.Preserving[storedTimelineBucket] `json:"overrides"`
}

type storedTimelineBucket struct {
	Scope             assistantwire.UIPlacementScope                 `json:"scope"`
	Entries           []settingshape.Preserving[storedTimelineEntry] `json:"entries,omitempty"`
	InitialDisclosure assistantwire.UIPlacementTimelineDisclosure    `json:"initial_disclosure,omitempty"`
	Grouping          assistantwire.UIPlacementTimelineGrouping      `json:"grouping,omitempty"`
	Style             assistantwire.UIPlacementTimelineStyle         `json:"style,omitempty"`
}

type storedTimelineEntry struct {
	ClassID  assistantwire.UIPlacementTimelineClassID  `json:"class_id"`
	Position assistantwire.UIPlacementTimelinePosition `json:"position,omitempty"`
}

func timelineSectionWire(section *settingshape.Preserving[storedTimelineSection]) *assistantwire.UIPlacementTimelineSection {
	if section == nil {
		return nil
	}
	value := section.Value()
	return &assistantwire.UIPlacementTimelineSection{
		Adopted:   value.Adopted,
		Baseline:  timelineBucketsWire(value.Baseline),
		Overrides: timelineBucketsWire(value.Overrides),
	}
}

// projectTimelineMembership omits the section from legacy bodies and materializes the unadopted empty section for a
// negotiated first read without writing it to the row.
func projectTimelineMembership(layout *assistantwire.UIPlacementLayout, include bool) {
	if !include {
		layout.Timeline = nil
		return
	}
	if layout.Timeline == nil {
		layout.Timeline = &assistantwire.UIPlacementTimelineSection{
			Baseline: []assistantwire.UIPlacementTimelineBucket{}, Overrides: []assistantwire.UIPlacementTimelineBucket{},
		}
	}
}

func timelineBucketsWire(buckets []settingshape.Preserving[storedTimelineBucket]) []assistantwire.UIPlacementTimelineBucket {
	result := make([]assistantwire.UIPlacementTimelineBucket, 0, len(buckets))
	for _, preserving := range buckets {
		bucket := preserving.Value()
		wire := assistantwire.UIPlacementTimelineBucket{
			Scope:             bucket.Scope,
			InitialDisclosure: bucket.InitialDisclosure,
			Grouping:          bucket.Grouping,
			Style:             bucket.Style,
		}
		for _, entry := range bucket.Entries {
			value := entry.Value()
			wire.Entries = append(wire.Entries, assistantwire.UIPlacementTimelineEntry{ClassID: value.ClassID, Position: value.Position})
		}
		result = append(result, wire)
	}
	return result
}

func restoreStoredTimeline(section storedTimelineSection) (uiplacements.Timeline, error) {
	baseline, err := timelineBucketsDomain(section.Baseline)
	if err != nil {
		return emptyTimelineValue(), err
	}
	overrides, err := timelineBucketsDomain(section.Overrides)
	if err != nil {
		return emptyTimelineValue(), err
	}
	adoption := uiplacements.ParseTimelineAdoption("")
	if section.Adopted {
		adoption = uiplacements.ParseTimelineAdoption("adopted")
	}
	restored, failure := outcome.Unpack(uiplacements.RestoreTimeline(adoption, baseline, overrides))
	if failure != nil {
		return emptyTimelineValue(), failureError("timeline", failure)
	}
	return restored, nil
}

func timelineBucketsDomain(buckets []settingshape.Preserving[storedTimelineBucket]) ([]uiplacements.TimelineBucket, error) {
	return timelineWireBucketsDomain(timelineBucketsWire(buckets))
}

func timelineWireBucketsDomain(buckets []assistantwire.UIPlacementTimelineBucket) ([]uiplacements.TimelineBucket, error) {
	result := make([]uiplacements.TimelineBucket, 0, len(buckets))
	for _, bucket := range buckets {
		if bucket.Scope == "" {
			return nil, errInvalidTimeline("missing scope")
		}
		entries := make([]uiplacements.TimelineEntry, 0, len(bucket.Entries))
		for _, entry := range bucket.Entries {
			if entry.ClassID == "" {
				return nil, errInvalidTimeline("missing class_id")
			}
			var position opt.Option[uiplacements.Label]
			if entry.Position != "" {
				position = opt.Some(uiplacements.ParseLabel(string(entry.Position)))
			}
			entries = append(entries, uiplacements.NewTimelineEntry(uiplacements.ParseLabel(string(entry.ClassID)), position))
		}
		scene := uiplacements.NewTimelineScene(
			timelineLabelOption(string(bucket.InitialDisclosure)),
			timelineLabelOption(string(bucket.Grouping)),
			timelineLabelOption(string(bucket.Style)),
		)
		result = append(result, uiplacements.NewTimelineBucket(uiplacements.ParseScope(bucket.Scope.String()), entries, scene))
	}
	return result, nil
}

func recommendationTimelineDomain(wire *assistantwire.UIPlacementTimelineRecommendation) (uiplacements.TimelineRecommendation, error) {
	if wire == nil {
		return emptyTimelineRecommendation(), nil
	}
	baseline, err := timelineWireBucketsDomain(wire.Baseline)
	if err != nil {
		return emptyTimelineRecommendation(), err
	}
	if _, failure := outcome.Unpack(uiplacements.RestoreTimeline(uiplacements.ParseTimelineAdoption(""), baseline, nil)); failure != nil {
		return emptyTimelineRecommendation(), failureError("timeline recommendation", failure)
	}
	defaults := make([]uiplacements.TimelineEntry, 0, len(wire.Catalog))
	for _, entry := range wire.Catalog {
		if entry.ClassID == "" {
			return emptyTimelineRecommendation(), errInvalidTimeline("missing catalog class_id")
		}
		var position opt.Option[uiplacements.Label]
		if entry.DefaultPosition != "" {
			position = opt.Some(uiplacements.ParseLabel(string(entry.DefaultPosition)))
		}
		defaults = append(defaults, uiplacements.NewTimelineEntry(uiplacements.ParseLabel(string(entry.ClassID)), position))
	}
	return uiplacements.NewTimelineRecommendation(baseline, defaults), nil
}

func timelineLabelOption(raw string) opt.Option[uiplacements.Label] {
	if raw == "" {
		return opt.None[uiplacements.Label]()
	}
	return opt.Some(uiplacements.ParseLabel(raw))
}

func errInvalidTimeline(reason string) error {
	return &timelineDecodeError{reason: reason}
}

type timelineDecodeError struct{ reason string }

func (e *timelineDecodeError) Error() string { return "UI placements timeline: " + e.reason }

type timelineWireVisitor struct {
	value assistantwire.UIPlacementTimelineSection
}

func newTimelineWireVisitor() *timelineWireVisitor {
	return &timelineWireVisitor{value: assistantwire.UIPlacementTimelineSection{
		Baseline: []assistantwire.UIPlacementTimelineBucket{}, Overrides: []assistantwire.UIPlacementTimelineBucket{},
	}}
}

func (v *timelineWireVisitor) VisitTimelineAdoption(adoption uiplacements.TimelineAdoption) {
	v.value.Adopted = adoption.IsAdopted()
}

func (v *timelineWireVisitor) VisitTimelineBaseline(bucket uiplacements.TimelineBucket) {
	v.value.Baseline = append(v.value.Baseline, timelineBucketWire(bucket))
}

func (v *timelineWireVisitor) VisitTimelineOverride(bucket uiplacements.TimelineBucket) {
	v.value.Overrides = append(v.value.Overrides, timelineBucketWire(bucket))
}

type timelineBucketWireVisitor struct {
	value assistantwire.UIPlacementTimelineBucket
}

func timelineBucketWire(bucket uiplacements.TimelineBucket) assistantwire.UIPlacementTimelineBucket {
	visitor := timelineBucketWireVisitor{}
	bucket.Accept(&visitor)
	return visitor.value
}

func (v *timelineBucketWireVisitor) VisitTimelineBucket(scope uiplacements.Scope, disclosure, grouping, style opt.Option[uiplacements.Label]) {
	v.value.Scope = assistantwire.UIPlacementScope(scope.Wire())
	disclosure.Match(func(value uiplacements.Label) {
		v.value.InitialDisclosure = assistantwire.UIPlacementTimelineDisclosure(value.Wire())
	}, func() {})
	grouping.Match(func(value uiplacements.Label) {
		v.value.Grouping = assistantwire.UIPlacementTimelineGrouping(value.Wire())
	}, func() {})
	style.Match(func(value uiplacements.Label) {
		v.value.Style = assistantwire.UIPlacementTimelineStyle(value.Wire())
	}, func() {})
}

func (v *timelineBucketWireVisitor) VisitTimelineEntry(class uiplacements.Label, position opt.Option[uiplacements.Label]) {
	entry := assistantwire.UIPlacementTimelineEntry{ClassID: assistantwire.UIPlacementTimelineClassID(class.Wire())}
	position.Match(func(value uiplacements.Label) {
		entry.Position = assistantwire.UIPlacementTimelinePosition(value.Wire())
	}, func() {})
	v.value.Entries = append(v.value.Entries, entry)
}

// mergeTimeline replaces known timeline members by scope and class while retaining unknown members on every object
// that survives the write. Legacy layout operations never call this: they carry the whole previous pointer forward.
func mergeTimeline(previous *settingshape.Preserving[storedTimelineSection], next assistantwire.UIPlacementTimelineSection) *settingshape.Preserving[storedTimelineSection] {
	var preserved settingshape.Preserving[storedTimelineSection]
	if previous != nil {
		preserved = *previous
	}
	old := preserved.Value()
	value := storedTimelineSection{
		Adopted:   next.Adopted,
		Baseline:  mergeTimelineBuckets(old.Baseline, next.Baseline),
		Overrides: mergeTimelineBuckets(old.Overrides, next.Overrides),
	}
	merged := preserved.With(value)
	return &merged
}

func mergeTimelineBuckets(before []settingshape.Preserving[storedTimelineBucket], after []assistantwire.UIPlacementTimelineBucket) []settingshape.Preserving[storedTimelineBucket] {
	old := make(map[assistantwire.UIPlacementScope]settingshape.Preserving[storedTimelineBucket], len(before))
	for _, bucket := range before {
		old[bucket.Value().Scope] = bucket
	}
	result := make([]settingshape.Preserving[storedTimelineBucket], 0, len(after))
	for _, wire := range after {
		preserved := old[wire.Scope]
		value := storedTimelineBucket{
			Scope:             wire.Scope,
			InitialDisclosure: wire.InitialDisclosure,
			Grouping:          wire.Grouping,
			Style:             wire.Style,
			Entries:           mergeTimelineEntries(preserved.Value().Entries, wire.Entries),
		}
		result = append(result, preserved.With(value))
	}
	return result
}

func mergeTimelineEntries(before []settingshape.Preserving[storedTimelineEntry], after []assistantwire.UIPlacementTimelineEntry) []settingshape.Preserving[storedTimelineEntry] {
	old := make(map[assistantwire.UIPlacementTimelineClassID]settingshape.Preserving[storedTimelineEntry], len(before))
	for _, entry := range before {
		old[entry.Value().ClassID] = entry
	}
	result := make([]settingshape.Preserving[storedTimelineEntry], 0, len(after))
	for _, wire := range after {
		preserved := old[wire.ClassID]
		value := storedTimelineEntry{ClassID: wire.ClassID, Position: wire.Position}
		result = append(result, preserved.With(value))
	}
	return result
}

func requestTouchesTimeline(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			return true
		}
	}
	return false
}

func timelineOnlyOperations(operations []assistantwire.UIPlacementOp) bool {
	if len(operations) == 0 {
		return false
	}
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
		default:
			return false
		}
	}
	return true
}

// defaultTimelineFoldClasses are the categories the server already folds and every supported native surface can
// summarize. Only these receive the one-time legacy boolean seed; newer card classes keep their catalog default.
var defaultTimelineFoldClasses = []string{
	"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_approval",
	"extension_info", "task_done_notice",
}

func timelineFoldSeed(folded bool) uiplacements.TimelineSeed {
	position := "outside"
	if folded {
		position = "inside"
	}
	classes := make([]uiplacements.Label, 0, len(defaultTimelineFoldClasses))
	for _, class := range defaultTimelineFoldClasses {
		classes = append(classes, uiplacements.ParseLabel(class))
	}
	return uiplacements.NewTimelineSeed(uiplacements.ParseLabel(position), classes)
}

func emptyTimelineValue() uiplacements.Timeline {
	var value uiplacements.Timeline
	return value
}

func emptyTimelineRecommendation() uiplacements.TimelineRecommendation {
	var value uiplacements.TimelineRecommendation
	return value
}
