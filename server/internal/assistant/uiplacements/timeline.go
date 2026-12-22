package uiplacements

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Timeline class IDs are the closed configurable vocabulary shared with the wire contract. protected and unknown
// are deliberately absent: those entries are hard-locked or fail-closed and can never be placed by this resource.
func timelineClassList() []string {
	return []string{
		"supervision", "conversation_relay", "patrol_followup", "scheduled_task", "settled_dispatch",
		"settled_approval", "inbox_auto_forward", "extension_info", "task_done_notice", "auto_rollover",
		"today_briefing", "active_task_card", "answered_receipt", "draft_suggestion", "dynamic_view_report",
		"compaction_recap", "mode_change", "device_handoff",
	}
}

func timelineClassRegistered(raw string) bool {
	return slices.Contains(timelineClassList(), raw)
}

// ParseTimelineClass validates a class that a write may address. Unknown, protected and unregistered classes fail.
func ParseTimelineClass(raw string) (out outcome.Of[Label, Fail]) {
	if !timelineClassRegistered(raw) {
		return out.Err(bad("timelineClass"))
	}
	return out.Ok(ParseLabel(raw))
}

// TimelineClassCatalog is the closed configurable class collection. The zero TimelineClassCatalog is empty; use
// NewTimelineClassCatalog for the complete contract set.
type TimelineClassCatalog struct{ timelineClassCatalog []Label }

// NewTimelineClassCatalog returns the configurable classes in contract order.
func NewTimelineClassCatalog() TimelineClassCatalog {
	ids := timelineClassList()
	classes := make([]Label, 0, len(ids))
	for _, id := range ids {
		classes = append(classes, ParseLabel(id))
	}
	return TimelineClassCatalog{timelineClassCatalog: classes}
}

// TimelineClassVisitor receives one configurable class.
type TimelineClassVisitor interface{ VisitTimelineClass(Label) }

// Accept visits every configurable class in contract order.
func (c TimelineClassCatalog) Accept(v TimelineClassVisitor) {
	for _, class := range c.timelineClassCatalog {
		v.VisitTimelineClass(class)
	}
}

func timelinePositionValid(value Label) bool {
	switch value.label {
	case "inside", "outside":
		return true
	}
	return false
}

func timelineDisclosureValid(value Label) bool {
	switch value.label {
	case "collapsed", "expanded":
		return true
	}
	return false
}

func timelineGroupingValid(value Label) bool {
	switch value.label {
	case "adjacent", "same_class", "single":
		return true
	}
	return false
}

func timelineStyleValid(value Label) bool {
	switch value.label {
	case "compact", "card":
		return true
	}
	return false
}

// ParseTimelinePosition validates a timeline position.
func ParseTimelinePosition(raw string) (out outcome.Of[Label, Fail]) {
	value := ParseLabel(raw)
	if !timelinePositionValid(value) {
		return out.Err(bad("timelinePosition"))
	}
	return out.Ok(value)
}

// ParseTimelineDisclosure validates an initial disclosure scene leaf.
func ParseTimelineDisclosure(raw string) (out outcome.Of[Label, Fail]) {
	value := ParseLabel(raw)
	if !timelineDisclosureValid(value) {
		return out.Err(bad("timelineDisclosure"))
	}
	return out.Ok(value)
}

// ParseTimelineGrouping validates a grouping scene leaf.
func ParseTimelineGrouping(raw string) (out outcome.Of[Label, Fail]) {
	value := ParseLabel(raw)
	if !timelineGroupingValid(value) {
		return out.Err(bad("timelineGrouping"))
	}
	return out.Ok(value)
}

// ParseTimelineStyle validates a style scene leaf.
func ParseTimelineStyle(raw string) (out outcome.Of[Label, Fail]) {
	value := ParseLabel(raw)
	if !timelineStyleValid(value) {
		return out.Err(bad("timelineStyle"))
	}
	return out.Ok(value)
}

// TimelineAdoption records whether the one-time legacy fold seed has happened. The zero TimelineAdoption is unadopted.
type TimelineAdoption struct{ timelineAdoption string }

// ParseTimelineAdoption restores the adoption marker from its stored spelling.
func ParseTimelineAdoption(raw string) TimelineAdoption {
	return TimelineAdoption{timelineAdoption: raw}
}

// IsAdopted reports whether the baseline has completed its first adoption.
func (a TimelineAdoption) IsAdopted() bool { return a.timelineAdoption == "adopted" }

// TimelineScene holds the independently inherited scene leaves. The zero TimelineScene is the all-inherited scene.
type TimelineScene struct {
	disclosure opt.Option[Label]
	grouping   opt.Option[Label]
	style      opt.Option[Label]
}

// NewTimelineScene sets only the supplied scene leaves.
func NewTimelineScene(disclosure, grouping, style opt.Option[Label]) TimelineScene {
	return TimelineScene{disclosure: disclosure, grouping: grouping, style: style}
}

func (s TimelineScene) overlay(next TimelineScene) TimelineScene {
	if !next.disclosure.IsNone() {
		s.disclosure = next.disclosure
	}
	if !next.grouping.IsNone() {
		s.grouping = next.grouping
	}
	if !next.style.IsNone() {
		s.style = next.style
	}
	return s
}

// TimelineEntry is one class's position in a scope layer. The zero TimelineEntry is invalid to construct directly because it has no class.
type TimelineEntry struct {
	class    Label
	position opt.Option[Label]
}

// NewTimelineEntry records a class and its optional position leaf.
func NewTimelineEntry(class Label, position opt.Option[Label]) TimelineEntry {
	if class == (Label{}) {
		defect.Raise("uiplacements.TimelineEntry", "the zero class")
	}
	return TimelineEntry{class: class, position: position}
}

// TimelineBucket is one scope layer. Entries address class positions; the scene leaves apply to the whole timeline. The zero TimelineBucket is invalid to construct directly because it has no scope.
type TimelineBucket struct {
	scope   Scope
	entries []TimelineEntry
	scene   TimelineScene
}

// NewTimelineBucket builds one scope layer.
func NewTimelineBucket(scope Scope, entries []TimelineEntry, scene TimelineScene) TimelineBucket {
	if scope == (Scope{}) {
		defect.Raise("uiplacements.TimelineBucket", "the zero scope")
	}
	return TimelineBucket{scope: scope, entries: slices.Clone(entries), scene: scene}
}

func (b TimelineBucket) entry(class Label) TimelineEntry {
	for _, entry := range b.entries {
		if entry.class == class {
			return entry
		}
	}
	return TimelineEntry{class: class}
}

func withTimelineEntry(bucket TimelineEntry, entries []TimelineEntry) []TimelineEntry {
	next := slices.Clone(entries)
	for i, old := range next {
		if old.class == bucket.class {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// Timeline is the accepted baseline and explicit override sheets. The zero Timeline is an unadopted empty section.
type Timeline struct {
	adoption  TimelineAdoption
	baseline  []TimelineBucket
	overrides []TimelineBucket
}

// RestoreTimeline validates sheet uniqueness before accepting a stored or recommended timeline section.
func RestoreTimeline(adoption TimelineAdoption, baseline, overrides []TimelineBucket) (out outcome.Of[Timeline, Fail]) {
	if !timelineSheetsUnique(baseline) || !timelineSheetsUnique(overrides) {
		return out.Err(bad("timelineScope"))
	}
	return out.Ok(Timeline{adoption: adoption, baseline: slices.Clone(baseline), overrides: slices.Clone(overrides)})
}

func timelineSheetsUnique(buckets []TimelineBucket) bool {
	seen := make(map[Scope]bool, len(buckets))
	for _, bucket := range buckets {
		if bucket.scope == (Scope{}) || seen[bucket.scope] {
			return false
		}
		seen[bucket.scope] = true
	}
	return true
}

func (t Timeline) at(sheet []TimelineBucket, scope Scope) TimelineBucket {
	for _, bucket := range sheet {
		if bucket.scope == scope {
			return bucket
		}
	}
	return TimelineBucket{scope: scope}
}

func (t Timeline) withBucket(sheet []TimelineBucket, bucket TimelineBucket) []TimelineBucket {
	next := slices.Clone(sheet)
	for i, old := range next {
		if old.scope == bucket.scope {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// TimelineRecommendation supplies the previewed baseline and catalog position defaults. The zero TimelineRecommendation is unset and only valid when timeline negotiation is absent.
type TimelineRecommendation struct {
	baseline []TimelineBucket
	defaults []TimelineEntry
}

// NewTimelineRecommendation binds a recommendation baseline and catalog defaults.
func NewTimelineRecommendation(baseline []TimelineBucket, defaults []TimelineEntry) TimelineRecommendation {
	return TimelineRecommendation{baseline: slices.Clone(baseline), defaults: slices.Clone(defaults)}
}

// WithTimeline attaches an adopted timeline section to a canonical layout.
func (l Layout) WithTimeline(timeline Timeline) Layout {
	l.timeline = timeline
	return l
}

// WithTimeline attaches the negotiated timeline recommendation to a recommendation.
func (r Recommendation) WithTimeline(timeline TimelineRecommendation) Recommendation {
	r.timeline = timeline
	return r
}

// TimelineSeed is the one-time legacy fold conversion applied at the first adoption. The zero TimelineSeed is a no-op seed.
type TimelineSeed struct {
	position Label
	classes  []Label
}

// NewTimelineSeed names the position every listed class receives once, derived from the old fold boolean.
func NewTimelineSeed(position Label, classes []Label) TimelineSeed {
	return TimelineSeed{position: position, classes: slices.Clone(classes)}
}

type setTimelinePosition struct {
	scope    Scope
	class    Label
	position Label
}

type setTimelineScene struct {
	scope Scope
	scene TimelineScene
}

type clearTimelineOverride struct {
	scope Scope
	leaf  Label
	class opt.Option[Label]
}

type adoptTimelineBaseline struct {
	revision Revision
	digest   Digest
	seed     TimelineSeed
}

// NewSetTimelinePosition changes one registered class's position in one editable scope.
func NewSetTimelinePosition(scope Scope, class, position Label) Command {
	return setTimelinePosition{scope: scope, class: class, position: position}
}

// NewSetTimelineScene changes only the supplied scene leaves in one editable scope.
func NewSetTimelineScene(scope Scope, scene TimelineScene) Command {
	return setTimelineScene{scope: scope, scene: scene}
}

// NewClearTimelineOverride removes one position or scene leaf from an override layer.
func NewClearTimelineOverride(scope Scope, leaf Label, class opt.Option[Label]) Command {
	return clearTimelineOverride{scope: scope, leaf: leaf, class: class}
}

// NewAdoptTimelineBaseline adopts the previewed recommendation and seeds the legacy fold once.
func NewAdoptTimelineBaseline(revision Revision, digest Digest, seed TimelineSeed) Command {
	return adoptTimelineBaseline{revision: revision, digest: digest, seed: seed}
}

func (c setTimelinePosition) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() || !timelineClassRegistered(c.class.label) || !timelinePositionValid(c.position) {
		return bad("timelinePosition")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	entry := bucket.entry(c.class)
	entry.position = opt.Some(c.position)
	bucket.entries = withTimelineEntry(entry, bucket.entries)
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func (c setTimelineScene) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() {
		return bad("timelineScope")
	}
	if !validScene(c.scene) || c.scene == (TimelineScene{}) {
		return bad("timelineScene")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	bucket.scene = bucket.scene.overlay(c.scene)
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func validScene(scene TimelineScene) bool {
	valid := true
	scene.disclosure.Match(func(value Label) { valid = valid && timelineDisclosureValid(value) }, func() {})
	scene.grouping.Match(func(value Label) { valid = valid && timelineGroupingValid(value) }, func() {})
	scene.style.Match(func(value Label) { valid = valid && timelineStyleValid(value) }, func() {})
	return valid
}

func (c clearTimelineOverride) edit(layout *Layout, _ Recommendation) Fail {
	if !c.scope.editable() {
		return bad("timelineScope")
	}
	leaf := c.leaf.label
	if leaf == "position" {
		var class Label
		c.class.Match(func(value Label) { class = value }, func() {})
		if class == (Label{}) || !timelineClassRegistered(class.label) {
			return bad("timelineClass")
		}
		bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
		entry := bucket.entry(class)
		if entry.position.IsNone() {
			return nil
		}
		entry.position = opt.None[Label]()
		// Keep the class addressable so nested unknown members survive a clear, like legacy entry clears.
		bucket.entries = withTimelineEntry(entry, bucket.entries)
		layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
		return nil
	}
	if !c.class.IsNone() || !timelineSceneLeaf(leaf) {
		return bad("timelineLeaf")
	}
	bucket := layout.timeline.at(layout.timeline.overrides, c.scope)
	switch leaf {
	case "initial_disclosure":
		bucket.scene.disclosure = opt.None[Label]()
	case "grouping":
		bucket.scene.grouping = opt.None[Label]()
	case "style":
		bucket.scene.style = opt.None[Label]()
	}
	layout.timeline.overrides = layout.timeline.withBucket(layout.timeline.overrides, bucket)
	return nil
}

func timelineSceneLeaf(leaf string) bool {
	switch leaf {
	case "initial_disclosure", "grouping", "style":
		return true
	}
	return false
}

func (c adoptTimelineBaseline) edit(layout *Layout, recommendation Recommendation) Fail {
	if c.revision != layout.revision {
		return reread("revision_conflict")
	}
	if c.digest != recommendation.digest || recommendation.timeline.baseline == nil {
		return reread("recommendation_conflict")
	}
	baseline := slices.Clone(recommendation.timeline.baseline)
	if !layout.timeline.adoption.IsAdopted() && timelinePositionValid(c.seed.position) && len(c.seed.classes) != 0 {
		global := Scope{scope: "global"}
		bucket := timelineBucketFrom(baseline, global)
		for _, class := range c.seed.classes {
			if !timelineClassRegistered(class.label) {
				return bad("timelineClass")
			}
			entry := bucket.entry(class)
			entry.position = opt.Some(c.seed.position)
			bucket.entries = withTimelineEntry(entry, bucket.entries)
		}
		baseline = setTimelineBucket(baseline, bucket)
	}
	layout.timeline = Timeline{
		adoption:  ParseTimelineAdoption("adopted"),
		baseline:  baseline,
		overrides: nil,
	}
	return nil
}

func timelineBucketFrom(buckets []TimelineBucket, scope Scope) TimelineBucket {
	for _, bucket := range buckets {
		if bucket.scope == scope {
			return bucket
		}
	}
	return TimelineBucket{scope: scope}
}

func setTimelineBucket(buckets []TimelineBucket, bucket TimelineBucket) []TimelineBucket {
	next := slices.Clone(buckets)
	for i, old := range next {
		if old.scope == bucket.scope {
			next[i] = bucket
			return next
		}
	}
	return append(next, bucket)
}

// TimelinePlacement is one class's effective leaves and the scope that supplied each leaf. The zero TimelinePlacement is an empty placement with no class. A zero source scope means
// the catalog default or that the leaf is unset.
type TimelinePlacement struct {
	class           Label
	position        Label
	positionScope   Scope
	disclosure      Label
	disclosureScope Scope
	grouping        Label
	groupingScope   Scope
	style           Label
	styleScope      Scope
}

// TimelinePlacementVisitor receives one effective class at a time.
type TimelinePlacementVisitor interface {
	VisitTimelinePosition(Label, Label, Scope)
	VisitTimelineDisclosure(Label, Label, Scope)
	VisitTimelineGrouping(Label, Label, Scope)
	VisitTimelineStyle(Label, Label, Scope)
}

// Accept visits all four effective leaves and their source scopes.
func (p TimelinePlacement) Accept(v TimelinePlacementVisitor) {
	v.VisitTimelinePosition(p.class, p.position, p.positionScope)
	v.VisitTimelineDisclosure(p.class, p.disclosure, p.disclosureScope)
	v.VisitTimelineGrouping(p.class, p.grouping, p.groupingScope)
	v.VisitTimelineStyle(p.class, p.style, p.styleScope)
}

// TimelineView is the effective timeline for one requested scope. The zero TimelineView is empty.
type TimelineView struct{ timelineView []TimelinePlacement }

// Accept visits every registered class in contract order.
func (v TimelineView) Accept(visitor TimelinePlacementVisitor) {
	for _, placement := range v.timelineView {
		placement.Accept(visitor)
	}
}

// ProjectTimeline evaluates catalog defaults, baseline and overrides through global, form factor and client scope.
// Each leaf inherits independently; a narrower explicit leaf replaces only that leaf.
func ProjectTimeline(timeline Timeline, recommendation TimelineRecommendation, scope Scope) (out outcome.Of[TimelineView, Fail]) {
	scopes := scope.layers()
	if len(scopes) == 0 {
		return out.Err(bad("timelineScope"))
	}
	placements := make([]TimelinePlacement, 0, len(timelineClassList()))
	for _, class := range NewTimelineClassCatalog().timelineClassCatalog {
		placement := TimelinePlacement{class: class}
		for _, entry := range recommendation.defaults {
			if entry.class == class {
				entry.position.Match(func(value Label) {
					placement.position = value
				}, func() {})
			}
		}
		for _, sheet := range [][]TimelineBucket{timeline.baseline, timeline.overrides} {
			for _, layerScope := range scopes {
				bucket := timeline.at(sheet, layerScope)
				for _, entry := range bucket.entries {
					if entry.class != class {
						continue
					}
					entry.position.Match(func(value Label) {
						placement.position, placement.positionScope = value, layerScope
					}, func() {})
				}
				bucket.scene.disclosure.Match(func(value Label) {
					placement.disclosure, placement.disclosureScope = value, layerScope
				}, func() {})
				bucket.scene.grouping.Match(func(value Label) {
					placement.grouping, placement.groupingScope = value, layerScope
				}, func() {})
				bucket.scene.style.Match(func(value Label) {
					placement.style, placement.styleScope = value, layerScope
				}, func() {})
			}
		}
		placements = append(placements, placement)
	}
	return out.Ok(TimelineView{timelineView: placements})
}

// TimelineVisitor receives the adoption marker and each stored bucket in order.
type TimelineVisitor interface {
	VisitTimelineAdoption(TimelineAdoption)
	VisitTimelineBaseline(TimelineBucket)
	VisitTimelineOverride(TimelineBucket)
}

// Accept visits a layout's timeline section.
func (t Timeline) Accept(v TimelineVisitor) {
	v.VisitTimelineAdoption(t.adoption)
	for _, bucket := range t.baseline {
		v.VisitTimelineBaseline(bucket)
	}
	for _, bucket := range t.overrides {
		v.VisitTimelineOverride(bucket)
	}
}

// AcceptTimeline visits the timeline held by a canonical layout.
func (l Layout) AcceptTimeline(v TimelineVisitor) {
	l.timeline.Accept(v)
}

// TimelineBucketVisitor receives one bucket's scope, scene options and class entries.
type TimelineBucketVisitor interface {
	VisitTimelineBucket(Scope, opt.Option[Label], opt.Option[Label], opt.Option[Label])
	VisitTimelineEntry(Label, opt.Option[Label])
}

// Accept visits one timeline layer.
func (b TimelineBucket) Accept(v TimelineBucketVisitor) {
	v.VisitTimelineBucket(b.scope, b.scene.disclosure, b.scene.grouping, b.scene.style)
	for _, entry := range b.entries {
		v.VisitTimelineEntry(entry.class, entry.position)
	}
}
