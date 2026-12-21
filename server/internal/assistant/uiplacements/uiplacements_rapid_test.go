package uiplacements_test

// Property and state-machine tests for the uiplacements core:
//
//   - Decide batch atomicity: a batch that reaches any failure leaves the caller's Layout untouched, while a fully
//     accepted batch advances the revision strictly and keeps every bucket's identifier uniqueness.
//   - Adoption moves only the confirmed leaves into the baseline and clears only those override leaves; unconfirmed
//     leaves survive; revision/digest preconditions reject.
//   - Project applies the shared -> platform -> device scope chain with later layers winning, conserves entry
//     identifiers under permutation (no duplication, loss or invention), and is idempotent.
//
// The tests are black-box (package uiplacements_test) so they exercise only the exported contract and never read a
// value through .Wire (the core's out-wire-ref guard). Internals such as Scope.layers, permute and overlay are
// observed through Project/Decide and visitor snapshots.

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"pgregory.net/rapid"
)

// ---------- deterministic catalogs (valid syntax only; no free-form whitespace) ----------

var (
	rpOwner        = mustRPOwner("hub_public", "example-hub", "layout-manager")
	rpRegionRaw    = "core/actions"
	rpRegion       = mustRPKey("core/actions")
	rpEntryRaws    = []string{"core/task-alpha", "core/task-beta", "core/task-gamma", "core/task-delta", "core/nav-home", "core/nav-search"}
	rpScopeNames   = []string{"global", "regular", "compact", "web:regular", "web:compact", "ios:regular", "android:compact"}
	rpHostRaws     = []string{"web", "ios", "android"}
	rpSlotRaws     = []string{"inline", "bottom", "top", "floating"}
	rpVariantRaws  = []string{"ring", "bar", "pill", "chip"}
	rpRegionVars   = []string{"dense", "comfortable", "compact"}
	rpVisibilities = []uiplacements.Visibility{
		uiplacements.ParseVisibility("pinned"),
		uiplacements.ParseVisibility("more"),
		uiplacements.ParseVisibility("hidden"),
	}
	rpAnchors = []uiplacements.IndentAnchor{
		uiplacements.ParseIndentAnchor("disclosure"),
		uiplacements.ParseIndentAnchor("dot"),
	}

	// Zero values declared without composite literals: the core's out-literal guard forbids building core values
	// by literal from an external test package.
	rpZeroLabel  uiplacements.Label
	rpZeroKey    uiplacements.Key
	rpZeroIndent uiplacements.Indent
	rpZeroAnchor uiplacements.IndentAnchor
)

func mustRPKey(raw string) uiplacements.Key {
	key, failure := outcome.Unpack(uiplacements.ParseKey(raw))
	if failure != nil {
		panic("invalid test key " + raw + ": " + domaintest.Describe(failure))
	}
	return key
}

func mustRPOwner(kind, hub, manager string) uiplacements.Owner {
	owner, failure := outcome.Unpack(uiplacements.ParseOwner(kind, hub, manager))
	if failure != nil {
		panic("invalid test owner: " + domaintest.Describe(failure))
	}
	return owner
}

func rpKeys(raws []string) []uiplacements.Key {
	keys := make([]uiplacements.Key, 0, len(raws))
	for _, raw := range raws {
		keys = append(keys, mustRPKey(raw))
	}
	return keys
}

// ---------- visitor snapshots: a deep, comparable read of a Layout without .Wire ----------

type rpSnapLayout struct {
	owner     uiplacements.Owner
	revision  uiplacements.Revision
	baseline  []rpSnapBucket
	overrides []rpSnapBucket
}

type rpSnapBucket struct {
	scope   uiplacements.Scope
	region  uiplacements.Key
	limit   opt.Option[uiplacements.Limit]
	variant opt.Option[uiplacements.Label]
	heading opt.Option[uiplacements.HeadingUnits]
	row     opt.Option[uiplacements.RowUnits]
	anchor  uiplacements.IndentAnchor
	entries []rpSnapEntry
	order   []uiplacements.Key
}

type rpSnapEntry struct {
	id         uiplacements.Key
	binding    opt.Option[uiplacements.Binding]
	visibility opt.Option[uiplacements.Visibility]
	slot       opt.Option[uiplacements.Slot]
	variant    opt.Option[uiplacements.EntryVariant]
}

type rpLayoutVisitor struct{ snap rpSnapLayout }

func (v *rpLayoutVisitor) VisitLayout(owner uiplacements.Owner, revision uiplacements.Revision, baseline, overrides uiplacements.Sheet) {
	v.snap.owner = owner
	v.snap.revision = revision
	v.snap.baseline = rpSnapshotSheet(baseline)
	v.snap.overrides = rpSnapshotSheet(overrides)
}

type rpSheetVisitor struct{ buckets []rpSnapBucket }

func (v *rpSheetVisitor) VisitBucket(bucket uiplacements.Bucket) {
	visitor := rpBucketVisitor{}
	bucket.Accept(&visitor)
	v.buckets = append(v.buckets, visitor.snap)
}

type rpBucketVisitor struct{ snap rpSnapBucket }

func (v *rpBucketVisitor) VisitLocation(scope uiplacements.Scope, key uiplacements.Key) {
	v.snap.scope, v.snap.region = scope, key
}
func (v *rpBucketVisitor) VisitStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label]) {
	v.snap.limit, v.snap.variant = limit, variant
}
func (v *rpBucketVisitor) VisitIndent(heading opt.Option[uiplacements.HeadingUnits], row opt.Option[uiplacements.RowUnits], anchor uiplacements.IndentAnchor) {
	v.snap.heading, v.snap.row, v.snap.anchor = heading, row, anchor
}
func (v *rpBucketVisitor) VisitEntry(entry uiplacements.Entry) {
	visitor := rpEntryVisitor{}
	entry.Accept(&visitor)
	v.snap.entries = append(v.snap.entries, visitor.snap)
}
func (v *rpBucketVisitor) VisitOrder(key uiplacements.Key) { v.snap.order = append(v.snap.order, key) }

type rpEntryVisitor struct{ snap rpSnapEntry }

func (v *rpEntryVisitor) VisitEntry(key uiplacements.Key, binding opt.Option[uiplacements.Binding]) {
	v.snap.id, v.snap.binding = key, binding
}
func (v *rpEntryVisitor) VisitPresentation(visibility opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], variant opt.Option[uiplacements.EntryVariant]) {
	v.snap.visibility, v.snap.slot, v.snap.variant = visibility, slot, variant
}

func rpSnapshotLayout(layout uiplacements.Layout) rpSnapLayout {
	visitor := rpLayoutVisitor{}
	layout.Accept(&visitor)
	return visitor.snap
}

func rpSnapshotSheet(sheet uiplacements.Sheet) []rpSnapBucket {
	visitor := rpSheetVisitor{}
	sheet.Accept(&visitor)
	return visitor.buckets
}

func rpFindBucket(snap rpSnapLayout, scope string, region uiplacements.Key) (rpSnapBucket, bool) {
	return rpFindBucketIn(slices.Concat(snap.baseline, snap.overrides), scope, region)
}

func rpFindBucketIn(buckets []rpSnapBucket, scope string, region uiplacements.Key) (rpSnapBucket, bool) {
	wantScope := uiplacements.ParseScope(scope)
	for _, bucket := range buckets {
		if bucket.scope == wantScope && bucket.region == region {
			return bucket, true
		}
	}
	return rpSnapBucket{}, false
}

func rpFindEntry(bucket rpSnapBucket, id uiplacements.Key) (rpSnapEntry, bool) {
	for _, entry := range bucket.entries {
		if entry.id == id {
			return entry, true
		}
	}
	return rpSnapEntry{}, false
}

// rpAssertIdentifiersUnique checks the bucket construction invariants Decide must preserve.
func rpAssertIdentifiersUnique(t *rapid.T, snap rpSnapLayout) {
	t.Helper()
	for _, sheet := range [][]rpSnapBucket{snap.baseline, snap.overrides} {
		for _, bucket := range sheet {
			entries := map[uiplacements.Key]int{}
			for _, entry := range bucket.entries {
				if previous, dup := entries[entry.id]; dup {
					t.Fatalf("duplicate entry id in bucket %v/%v at %d and %d", bucket.scope, bucket.region, previous, len(entries))
				}
				entries[entry.id] = len(entries)
			}
			orders := map[uiplacements.Key]bool{}
			for _, id := range bucket.order {
				if orders[id] {
					t.Fatalf("duplicate order id %v in bucket %v/%v", id, bucket.scope, bucket.region)
				}
				orders[id] = true
			}
		}
	}
}

// ---------- a permissive, accepted world ----------

type rpWorld struct {
	owner    uiplacements.Owner
	revision uiplacements.Revision
	fresh    uiplacements.Revision
	digest   uiplacements.Digest
	region   uiplacements.Key
	entries  []uiplacements.Key
	hosts    []uiplacements.Label
	slots    []uiplacements.Slot
	variants []uiplacements.EntryVariant
	labels   []uiplacements.Label
	baseline uiplacements.Sheet
	choices  uiplacements.Choices
	layout   uiplacements.Layout
	rec      uiplacements.Recommendation
}

func rpDrawWorld(t *rapid.T) *rpWorld {
	t.Helper()
	allEntries := rpKeys(rpEntryRaws)
	count := rapid.IntRange(2, len(allEntries)).Draw(t, "entryCount")
	entries := allEntries[:count]
	hosts := make([]uiplacements.Label, 0, len(rpHostRaws))
	for _, raw := range rpHostRaws {
		hosts = append(hosts, uiplacements.ParseLabel(raw))
	}
	slots := make([]uiplacements.Slot, 0, len(rpSlotRaws))
	for _, raw := range rpSlotRaws {
		slots = append(slots, mustRPSlot(raw))
	}
	variants := make([]uiplacements.EntryVariant, 0, len(rpVariantRaws))
	for _, raw := range rpVariantRaws {
		variants = append(variants, mustRPEntryVariant(raw))
	}
	labels := make([]uiplacements.Label, 0, len(rpRegionVars))
	for _, raw := range rpRegionVars {
		labels = append(labels, uiplacements.ParseLabel(raw))
	}

	revision := mustRPRevision("rev-current")
	fresh := mustRPRevision("rev-fresh")
	digest := mustRPDigest("digest-preview")

	// Accepted baseline: every entry is bound to every host and visibly pinned at shared scope.
	acceptedEntries := make([]uiplacements.Entry, 0, len(entries))
	for _, id := range entries {
		binding := uiplacements.NewBinding(rpZeroLabel, hosts)
		presentation := uiplacements.NewEntryPresentation(opt.Some(rpVisibilities[0]), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())
		acceptedEntries = append(acceptedEntries, uiplacements.NewEntry(id, opt.Some(binding), presentation))
	}
	globalLocation := uiplacements.NewLocation(uiplacements.ParseScope("global"), rpRegion)
	baselineBucket := rpMustBucket(t, uiplacements.RestoreBucket(globalLocation, acceptedEntries, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
	baseline := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{baselineBucket}))
	layout := uiplacements.NewLayout(rpOwner, revision, baseline, rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{})))

	// Recommendation baseline carries the same bindings so availability/acceptance holds in every scope.
	activeEntries := make([]uiplacements.Entry, 0, len(entries))
	for _, id := range entries {
		binding := uiplacements.NewBinding(rpZeroLabel, hosts)
		activeEntries = append(activeEntries, uiplacements.NewEntry(id, opt.Some(binding), uiplacements.NewEntryPresentation(opt.None[uiplacements.Visibility](), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())))
	}
	activeBucket := rpMustBucket(t, uiplacements.RestoreBucket(globalLocation, activeEntries, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
	recBaseline := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{activeBucket}))

	// Broad entry choices in every editable scope so every catalog value is authorized.
	var entryChoices []uiplacements.EntryChoices
	for _, scope := range rpScopeNames {
		for _, id := range entries {
			target := rpTarget(scope, rpRegion, opt.Some(id))
			entryChoices = append(entryChoices, uiplacements.NewEntryChoices(target, slots, variants, rpVisibilities))
		}
	}
	variantChoices := []uiplacements.VariantChoices{uiplacements.NewVariantChoices(globalLocation, labels)}

	// A wide valid indent grid in every scope.
	var indentChoices []uiplacements.IndentChoices
	for _, scope := range rpScopeNames {
		where := uiplacements.NewLocation(uiplacements.ParseScope(scope), rpRegion)
		minH := mustRPHeading(0)
		maxH := mustRPHeading(12)
		minR := mustRPRow(0)
		maxR := mustRPRow(16)
		defaults := uiplacements.NewIndent(opt.Some(mustRPHeading(2)), opt.Some(mustRPRow(4)), rpAnchors[0])
		grid := uiplacements.NewIndentChoices(where, uiplacements.NewIndentBounds(minH, maxH, minR, maxR), rpAnchors, defaults)
		indentChoices = append(indentChoices, grid)
	}
	choices := rpMustChoices(t, uiplacements.NewChoices(variantChoices, entryChoices, indentChoices))
	rec := uiplacements.NewRecommendation(digest, recBaseline, choices)

	return &rpWorld{
		owner: rpOwner, revision: revision, fresh: fresh, digest: digest, region: rpRegion,
		entries: entries, hosts: hosts, slots: slots, variants: variants, labels: labels,
		baseline: baseline, choices: choices, layout: layout, rec: rec,
	}
}

func rpTarget(scope string, region uiplacements.Key, id opt.Option[uiplacements.Key]) uiplacements.Target {
	return uiplacements.NewTarget(uiplacements.NewLocation(uiplacements.ParseScope(scope), region), id)
}

func (w *rpWorld) entryTarget(t *rapid.T) (uiplacements.Target, uiplacements.Key) {
	id := w.entries[rapid.IntRange(0, len(w.entries)-1).Draw(t, "entryIndex")]
	scope := rapid.SampledFrom(rpScopeNames).Draw(t, "scope")
	return rpTarget(scope, w.region, opt.Some(id)), id
}

func (w *rpWorld) regionTarget(t *rapid.T) uiplacements.Target {
	scope := rapid.SampledFrom(rpScopeNames).Draw(t, "scope")
	return rpTarget(scope, w.region, opt.None[uiplacements.Key]())
}

// drawLegalCommand draws a command the permissive world accepts at the moment it is drawn. Commands only add or
// clear override leaves; baseline bindings and choices are stable, so a random sequence stays accepted.
func (w *rpWorld) drawLegalCommand(t *rapid.T) uiplacements.Command {
	kind := rapid.IntRange(0, 8).Draw(t, "commandKind")
	switch kind {
	case 0:
		target, _ := w.entryTarget(t)
		value := rapid.SampledFrom(rpVisibilities).Draw(t, "visibility")
		return uiplacements.NewSetVisibility(target, value)
	case 1:
		target, _ := w.entryTarget(t)
		value := rapid.SampledFrom(w.slots).Draw(t, "slot")
		return uiplacements.NewSetSlot(target, value)
	case 2:
		target, _ := w.entryTarget(t)
		value := rapid.SampledFrom(w.variants).Draw(t, "entryVariant")
		return uiplacements.NewSetEntryVariant(target, value)
	case 3:
		target, source := w.entryTarget(t)
		anchor := w.entries[rapid.IntRange(0, len(w.entries)-1).Draw(t, "anchorIndex")]
		for anchor == source && len(w.entries) > 1 {
			anchor = w.entries[rapid.IntRange(0, len(w.entries)-1).Draw(t, "anchorIndex")]
		}
		return uiplacements.NewMoveBefore(target, anchor)
	case 4:
		target := w.regionTarget(t)
		limit := mustRPLimit(rapid.IntRange(0, 20).Draw(t, "limit"))
		return uiplacements.NewSetLimit(target, limit)
	case 5:
		target := w.regionTarget(t)
		value := rapid.SampledFrom(w.labels).Draw(t, "regionVariant")
		return uiplacements.NewSetVariant(target, value)
	case 6:
		target := w.regionTarget(t)
		heading := opt.None[uiplacements.HeadingUnits]()
		row := opt.None[uiplacements.RowUnits]()
		if rapid.Bool().Draw(t, "setHeading") {
			heading = opt.Some(mustRPHeading(rapid.IntRange(0, 12).Draw(t, "heading")))
		}
		if rapid.Bool().Draw(t, "setRow") {
			row = opt.Some(mustRPRow(rapid.IntRange(0, 16).Draw(t, "row")))
		}
		anchor := rapid.SampledFrom(rpAnchors).Draw(t, "anchor")
		// The grid allows any in-range axis and either anchor; ensure the indent is not the zero value.
		if heading.IsNone() && row.IsNone() && anchor == rpZeroAnchor {
			anchor = rpAnchors[0]
		}
		return uiplacements.NewSetIndent(target, uiplacements.NewIndent(heading, row, anchor))
	case 7:
		return w.drawClear(t)
	default:
		return w.drawClear(t)
	}
}

func (w *rpWorld) drawClear(t *rapid.T) uiplacements.Command {
	leaf := rapid.SampledFrom([]string{"visibility", "slot", "entry_variant", "order", "limit", "variant", "indent"}).Draw(t, "clearLeaf")
	var target uiplacements.Target
	switch leaf {
	case "limit", "variant", "indent":
		target = w.regionTarget(t)
	default:
		target, _ = w.entryTarget(t)
	}
	return uiplacements.NewClearOverride(uiplacements.NewConfirmation(target, uiplacements.ParseLeaf(leaf)))
}

// drawInvalidCommand draws a command that must be rejected by the stable world.
func (w *rpWorld) drawInvalidCommand(t *rapid.T) uiplacements.Command {
	kind := rapid.IntRange(0, 10).Draw(t, "invalidKind")
	switch kind {
	case 0:
		return nil // unrecognized operation
	case 1:
		target, _ := w.entryTarget(t)
		return uiplacements.NewSetVisibility(target, uiplacements.ParseVisibility("not-a-real-visibility"))
	case 2:
		target, _ := w.entryTarget(t)
		return uiplacements.NewSetSlot(target, mustRPSlot("slot-not-offered"))
	case 3:
		target, _ := w.entryTarget(t)
		return uiplacements.NewSetEntryVariant(target, mustRPEntryVariant("variant-not-offered"))
	case 4:
		target, _ := w.entryTarget(t) // a region leaf addressed with an entry ID is rejected
		return uiplacements.NewSetLimit(target, mustRPLimit(1))
	case 5:
		target := w.regionTarget(t)
		return uiplacements.NewSetVariant(target, rpZeroLabel)
	case 6:
		target := w.regionTarget(t)
		indent := uiplacements.NewIndent(opt.None[uiplacements.HeadingUnits](), opt.None[uiplacements.RowUnits](), uiplacements.ParseIndentAnchor("anchor-not-offered"))
		return uiplacements.NewSetIndent(target, indent)
	case 7:
		target, source := w.entryTarget(t)
		return uiplacements.NewMoveBefore(target, source) // move before itself
	case 8:
		target, _ := w.entryTarget(t)
		return uiplacements.NewMoveBefore(target, rpZeroKey) // missing anchor
	case 9:
		// Adoption with a stale recommendation digest is rejected before any leaf is adopted.
		target, _ := w.entryTarget(t)
		confirmation := uiplacements.NewConfirmation(target, uiplacements.ParseLeaf("visibility"))
		return uiplacements.NewAdoption(w.revision, mustRPDigest("digest-stale"), []uiplacements.Confirmation{confirmation})
	default:
		target, _ := w.entryTarget(t)
		return uiplacements.NewClearOverride(uiplacements.NewConfirmation(target, uiplacements.ParseLeaf("binding")))
	}
}

// ---------- parse helpers that fail the rapid check with context ----------

func mustRPRevision(raw string) uiplacements.Revision {
	v, f := outcome.Unpack(uiplacements.ParseRevision(raw))
	if f != nil {
		panic("revision " + raw + ": " + domaintest.Describe(f))
	}
	return v
}
func mustRPDigest(raw string) uiplacements.Digest {
	v, f := outcome.Unpack(uiplacements.ParseDigest(raw))
	if f != nil {
		panic("digest " + raw + ": " + domaintest.Describe(f))
	}
	return v
}
func mustRPSlot(raw string) uiplacements.Slot {
	v, f := outcome.Unpack(uiplacements.ParseSlot(raw))
	if f != nil {
		panic("slot " + raw + ": " + domaintest.Describe(f))
	}
	return v
}
func mustRPEntryVariant(raw string) uiplacements.EntryVariant {
	v, f := outcome.Unpack(uiplacements.ParseEntryVariant(raw))
	if f != nil {
		panic("entry variant " + raw + ": " + domaintest.Describe(f))
	}
	return v
}
func mustRPLimit(n int) uiplacements.Limit {
	v, f := outcome.Unpack(uiplacements.ParseLimit(n))
	if f != nil {
		panic("invalid limit")
	}
	return v
}
func mustRPHeading(n int) uiplacements.HeadingUnits {
	v, f := outcome.Unpack(uiplacements.ParseHeadingUnits(n))
	if f != nil {
		panic("invalid heading units")
	}
	return v
}
func mustRPRow(n int) uiplacements.RowUnits {
	v, f := outcome.Unpack(uiplacements.ParseRowUnits(n))
	if f != nil {
		panic("invalid row units")
	}
	return v
}
func rpMustBucket(t *rapid.T, o outcome.Of[uiplacements.Bucket, uiplacements.Fail]) uiplacements.Bucket {
	t.Helper()
	v, f := outcome.Unpack(o)
	if f != nil {
		t.Fatalf("RestoreBucket: %s", domaintest.Describe(f))
	}
	return v
}
func rpMustSheet(t *rapid.T, o outcome.Of[uiplacements.Sheet, uiplacements.Fail]) uiplacements.Sheet {
	t.Helper()
	v, f := outcome.Unpack(o)
	if f != nil {
		t.Fatalf("RestoreSheet: %s", domaintest.Describe(f))
	}
	return v
}
func rpMustChoices(t *rapid.T, o outcome.Of[uiplacements.Choices, uiplacements.Fail]) uiplacements.Choices {
	t.Helper()
	v, f := outcome.Unpack(o)
	if f != nil {
		t.Fatalf("NewChoices: %s", domaintest.Describe(f))
	}
	return v
}

// ---------- tests ----------

// TestRapidDecideLegalBatchesAdvanceRevision runs random batches of authorized commands and requires success, a
// strict revision advance and preserved identifier uniqueness.
func TestRapidDecideLegalBatchesAdvanceRevision(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		count := rapid.IntRange(1, 12).Draw(t, "batchSize")
		commands := make([]uiplacements.Command, 0, count)
		for i := 0; i < count; i++ {
			commands = append(commands, world.drawLegalCommand(t))
		}
		batch := uiplacements.NewBatch(world.owner, world.revision, commands)
		result, failure := outcome.Unpack(uiplacements.Decide(world.layout, world.rec, batch, world.fresh))
		if failure != nil {
			t.Fatalf("legal batch rejected: %s; commands=%d", domaintest.Describe(failure), len(commands))
		}
		snap := rpSnapshotLayout(result)
		if snap.revision != world.fresh {
			t.Fatalf("revision = %v, want fresh %v", snap.revision, world.fresh)
		}
		if snap.revision == world.revision {
			t.Fatal("revision did not advance")
		}
		if snap.owner != world.owner {
			t.Fatal("owner changed")
		}
		rpAssertIdentifiersUnique(t, snap)

		// The accepted result must be usable as the next base: a follow-up batch keyed to the fresh revision and a
		// newer revision succeeds, proving the advanced revision is the new optimistic-lock token.
		nextRevision := mustRPRevision("rev-second")
		followUp := uiplacements.NewBatch(world.owner, world.fresh, []uiplacements.Command{world.drawLegalCommand(t)})
		if _, failure := outcome.Unpack(uiplacements.Decide(result, world.rec, followUp, nextRevision)); failure != nil {
			t.Fatalf("follow-up batch on advanced revision rejected: %s", domaintest.Describe(failure))
		}
	})
}

// TestRapidDecideAnyFailureIsAtomic places a guaranteed-invalid command among legal commands and requires the
// original Layout to remain byte-for-byte identical through a deep snapshot.
func TestRapidDecideAnyFailureIsAtomic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		before := rpSnapshotLayout(world.layout)

		leading := rapid.IntRange(1, 5).Draw(t, "leadingLegal")
		trailing := rapid.IntRange(0, 3).Draw(t, "trailingLegal")
		commands := make([]uiplacements.Command, 0, leading+1+trailing)
		for i := 0; i < leading; i++ {
			commands = append(commands, world.drawLegalCommand(t))
		}
		invalid := world.drawInvalidCommand(t)
		commands = append(commands, invalid)
		for i := 0; i < trailing; i++ {
			commands = append(commands, world.drawLegalCommand(t))
		}

		batch := uiplacements.NewBatch(world.owner, world.revision, commands)
		_, failure := outcome.Unpack(uiplacements.Decide(world.layout, world.rec, batch, world.fresh))
		if failure == nil {
			t.Fatalf("mixed batch with invalid command %T unexpectedly succeeded", invalid)
		}
		if got := rpSnapshotLayout(world.layout); !reflect.DeepEqual(got, before) {
			t.Fatalf("failed batch mutated the original layout:\nbefore=%#v\nafter =%#v", before, got)
		}
	})
}

// TestRapidDecidePreconditionRejectionsCovered checks owner/revision/empty/nil preconditions and that they too are
// fail-closed.
func TestRapidDecidePreconditionRejections(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		before := rpSnapshotLayout(world.layout)
		otherOwner := mustRPOwner("assistant_private", "other-hub", "other-manager")

		cases := []struct {
			name     string
			batch    uiplacements.Batch
			wantPart string
		}{
			{"owner mismatch", uiplacements.NewBatch(otherOwner, world.revision, []uiplacements.Command{world.drawLegalCommand(t)}), "owner_mismatch"},
			{"revision conflict", uiplacements.NewBatch(world.owner, mustRPRevision("rev-stale"), []uiplacements.Command{world.drawLegalCommand(t)}), "revision_conflict"},
			{"empty operations", uiplacements.NewBatch(world.owner, world.revision, nil), "operations"},
			{"nil command", uiplacements.NewBatch(world.owner, world.revision, []uiplacements.Command{nil}), "unknown_operation"},
		}
		for _, tc := range cases {
			_, failure := outcome.Unpack(uiplacements.Decide(world.layout, world.rec, tc.batch, world.fresh))
			if failure == nil {
				t.Fatalf("%s: expected rejection", tc.name)
			}
			if got := rpSnapshotLayout(world.layout); !reflect.DeepEqual(got, before) {
				t.Fatalf("%s mutated the layout", tc.name)
			}
		}
	})
}

// TestRapidAdoptionClearsOnlyConfirmedLeaves builds a layout carrying three override leaves on one entry, adopts a
// random proper subset, and checks exactly the confirmed leaves move to baseline and leave overrides while the rest
// survive.
func TestRapidAdoptionClearsOnlyConfirmedLeaves(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		entry := world.entries[0]
		scope := "web:regular"
		target := rpTarget(scope, world.region, opt.Some(entry))

		// Recommendation offers distinct recommended values for all three presentation leaves.
		recommended := uiplacements.NewEntryPresentation(
			opt.Some(uiplacements.ParseVisibility("more")),
			opt.Some(mustRPSlot("bottom")),
			opt.Some(mustRPEntryVariant("bar")),
		)
		recEntry := uiplacements.NewEntry(entry, opt.Some(uiplacements.NewBinding(rpZeroLabel, world.hosts)), recommended)
		recBucket := rpMustBucket(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(uiplacements.ParseScope("global"), world.region),
			[]uiplacements.Entry{recEntry}, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		recBaseline := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recBucket}))
		// Keep the broad catalog choices from the world but replace the recommendation baseline.
		rec := uiplacements.NewRecommendation(world.digest, recBaseline, world.choices)

		// The current override carries all three leaves with values different from the recommendation.
		overridePres := uiplacements.NewEntryPresentation(
			opt.Some(uiplacements.ParseVisibility("hidden")),
			opt.Some(mustRPSlot("inline")),
			opt.Some(mustRPEntryVariant("ring")),
		)
		overrideEntry := uiplacements.NewEntry(entry, opt.None[uiplacements.Binding](), overridePres)
		overrideBucket := rpMustBucket(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(uiplacements.ParseScope(scope), world.region),
			[]uiplacements.Entry{overrideEntry}, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		overrides := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{overrideBucket}))
		layout := uiplacements.NewLayout(world.owner, world.revision, world.baseline, overrides)

		leaves := []string{"visibility", "slot", "entry_variant"}
		// Pick a non-empty proper subset so at least one override leaf survives.
		confirmed := []string{}
		for _, leaf := range leaves {
			if rapid.Bool().Draw(t, "confirm-"+leaf) {
				confirmed = append(confirmed, leaf)
			}
		}
		if len(confirmed) == 0 || len(confirmed) == len(leaves) {
			// Force a proper subset deterministically while staying randomized in which leaf is held back.
			keep := rapid.IntRange(0, len(leaves)-1).Draw(t, "keptLeaf")
			confirmed = nil
			for i, leaf := range leaves {
				if i != keep {
					confirmed = append(confirmed, leaf)
				}
			}
		}
		confirmations := make([]uiplacements.Confirmation, 0, len(confirmed))
		for _, leaf := range confirmed {
			confirmations = append(confirmations, uiplacements.NewConfirmation(target, uiplacements.ParseLeaf(leaf)))
		}
		adoption := uiplacements.NewAdoption(world.revision, world.digest, confirmations)
		batch := uiplacements.NewBatch(world.owner, world.revision, []uiplacements.Command{adoption})
		result, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, world.fresh))
		if failure != nil {
			t.Fatalf("adoption of %v rejected: %s", confirmed, domaintest.Describe(failure))
		}
		snap := rpSnapshotLayout(result)
		if snap.revision != world.fresh {
			t.Fatal("adoption did not advance revision")
		}

		overrideSnap, ok := rpFindBucketIn(snap.overrides, scope, world.region)
		if !ok {
			t.Fatal("override bucket vanished entirely")
		}
		gotOverride, ok := rpFindEntry(overrideSnap, entry)
		if !ok {
			t.Fatalf("override entry vanished despite unconfirmed leaves %v", confirmed)
		}
		confirmedSet := map[string]bool{}
		for _, leaf := range confirmed {
			confirmedSet[leaf] = true
		}
		// Confirmed leaves must be absent from the override; unconfirmed leaves must retain their value.
		if confirmedSet["visibility"] {
			if !gotOverride.visibility.IsNone() {
				t.Fatalf("confirmed visibility still overridden: %+v", gotOverride.visibility)
			}
		} else if gotOverride.visibility != opt.Some(uiplacements.ParseVisibility("hidden")) {
			t.Fatalf("unconfirmed visibility lost: %+v", gotOverride.visibility)
		}
		if confirmedSet["slot"] {
			if !gotOverride.slot.IsNone() {
				t.Fatalf("confirmed slot still overridden: %+v", gotOverride.slot)
			}
		} else if gotOverride.slot != opt.Some(mustRPSlot("inline")) {
			t.Fatalf("unconfirmed slot lost: %+v", gotOverride.slot)
		}
		if confirmedSet["entry_variant"] {
			if !gotOverride.variant.IsNone() {
				t.Fatalf("confirmed entry variant still overridden: %+v", gotOverride.variant)
			}
		} else if gotOverride.variant != opt.Some(mustRPEntryVariant("ring")) {
			t.Fatalf("unconfirmed entry variant lost: %+v", gotOverride.variant)
		}

		// Every confirmed leaf must now be present in the device-scope baseline with the recommended value.
		baselineSnap, ok := rpFindBucketIn(snap.baseline, scope, world.region)
		if !ok {
			t.Fatal("adoption did not create a device-scope baseline bucket")
		}
		gotBase, ok := rpFindEntry(baselineSnap, entry)
		if !ok {
			t.Fatal("adopted entry missing from baseline")
		}
		if confirmedSet["visibility"] && gotBase.visibility != opt.Some(uiplacements.ParseVisibility("more")) {
			t.Fatalf("adopted visibility = %+v, want more", gotBase.visibility)
		}
		if confirmedSet["slot"] && gotBase.slot != opt.Some(mustRPSlot("bottom")) {
			t.Fatalf("adopted slot = %+v, want bottom", gotBase.slot)
		}
		if confirmedSet["entry_variant"] && gotBase.variant != opt.Some(mustRPEntryVariant("bar")) {
			t.Fatalf("adopted variant = %+v, want bar", gotBase.variant)
		}
		rpAssertIdentifiersUnique(t, snap)
	})
}

// TestRapidAdoptionPreImageIsStableAndReplayable pins the property the server's protected undo relies on: Decide is a
// pure transition, so the retained pre-adoption Layout is untouched by the commit and replaying the same adoption
// batch against that same pre-image reproduces the identical sheets (apart from the freshly minted revision).
func TestRapidAdoptionPreImageIsStableAndReplayable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		entry := world.entries[0]
		scope := "web:regular"
		target := rpTarget(scope, world.region, opt.Some(entry))

		recommended := uiplacements.NewEntryPresentation(
			opt.Some(uiplacements.ParseVisibility("more")),
			opt.Some(mustRPSlot("bottom")),
			opt.Some(mustRPEntryVariant("bar")),
		)
		recEntry := uiplacements.NewEntry(entry, opt.Some(uiplacements.NewBinding(rpZeroLabel, world.hosts)), recommended)
		recBucket := rpMustBucket(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(uiplacements.ParseScope("global"), world.region),
			[]uiplacements.Entry{recEntry}, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		recBaseline := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{recBucket}))
		rec := uiplacements.NewRecommendation(world.digest, recBaseline, world.choices)

		overridePres := uiplacements.NewEntryPresentation(
			opt.Some(uiplacements.ParseVisibility("hidden")),
			opt.Some(mustRPSlot("inline")),
			opt.Some(mustRPEntryVariant("ring")),
		)
		overrideEntry := uiplacements.NewEntry(entry, opt.None[uiplacements.Binding](), overridePres)
		overrideBucket := rpMustBucket(t, uiplacements.RestoreBucket(
			uiplacements.NewLocation(uiplacements.ParseScope(scope), world.region),
			[]uiplacements.Entry{overrideEntry}, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		overrides := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{overrideBucket}))
		layout := uiplacements.NewLayout(world.owner, world.revision, world.baseline, overrides)
		preImage := rpSnapshotLayout(layout)

		confirmation := uiplacements.NewConfirmation(target, uiplacements.ParseLeaf("slot"))
		adoption := uiplacements.NewAdoption(world.revision, world.digest, []uiplacements.Confirmation{confirmation})
		batch := uiplacements.NewBatch(world.owner, world.revision, []uiplacements.Command{adoption})

		first, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, mustRPRevision("rev-adopted")))
		if failure != nil {
			t.Fatalf("adoption rejected: %s", domaintest.Describe(failure))
		}
		// The retained pre-image the undo restores is never mutated by the commit.
		if got := rpSnapshotLayout(layout); !reflect.DeepEqual(got, preImage) {
			t.Fatalf("Decide mutated the retained pre-image:\nbefore=%#v\nafter =%#v", preImage, got)
		}
		// Replaying the identical batch on that same pre-image yields the same sheets.
		second, failure := outcome.Unpack(uiplacements.Decide(layout, rec, batch, mustRPRevision("rev-adopted-2")))
		if failure != nil {
			t.Fatalf("replay adoption rejected: %s", domaintest.Describe(failure))
		}
		firstSnap, secondSnap := rpSnapshotLayout(first), rpSnapshotLayout(second)
		// The fresh revision differs by construction; the committed sheets must be identical.
		if !reflect.DeepEqual(firstSnap.baseline, secondSnap.baseline) || !reflect.DeepEqual(firstSnap.overrides, secondSnap.overrides) {
			t.Fatalf("adoption replay is not deterministic:\nfirst =%#v\nsecond=%#v", firstSnap, secondSnap)
		}
	})
}

// TestRapidAdoptionRejectsStaleRevisionOrDigest checks both preview preconditions and empty confirmation.
func TestRapidAdoptionRejectsStaleRevisionOrDigest(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		entry := world.entries[0]
		target := rpTarget("web:regular", world.region, opt.Some(entry))
		confirmation := uiplacements.NewConfirmation(target, uiplacements.ParseLeaf("slot"))
		before := rpSnapshotLayout(world.layout)

		cases := []struct {
			name string
			cmd  uiplacements.Command
		}{
			{"stale adoption revision", uiplacements.NewAdoption(mustRPRevision("rev-other"), world.digest, []uiplacements.Confirmation{confirmation})},
			{"stale recommendation digest", uiplacements.NewAdoption(world.revision, mustRPDigest("digest-other"), []uiplacements.Confirmation{confirmation})},
			{"no confirmations", uiplacements.NewAdoption(world.revision, world.digest, nil)},
		}
		for _, tc := range cases {
			batch := uiplacements.NewBatch(world.owner, world.revision, []uiplacements.Command{tc.cmd})
			if _, failure := outcome.Unpack(uiplacements.Decide(world.layout, world.rec, batch, world.fresh)); failure == nil {
				t.Fatalf("%s: expected rejection", tc.name)
			}
			if got := rpSnapshotLayout(world.layout); !reflect.DeepEqual(got, before) {
				t.Fatalf("%s mutated the layout", tc.name)
			}
		}
	})
}

// ---------- projection algebra ----------

// rpLayerSpec is one generated layer's contribution to the shared -> platform -> device chain.
type rpLayerSpec struct {
	scope   string
	vis     map[uiplacements.Key]uiplacements.Visibility
	slot    map[uiplacements.Key]uiplacements.Slot
	variant map[uiplacements.Key]uiplacements.EntryVariant
	limit   *uiplacements.Limit
	label   *uiplacements.Label
}

// TestRapidProjectLaterLayersWinAndFoldAssociatively builds random multi-layer chains and checks the projection
// against an independent last-non-none-wins fold. The per-leaf merge is associative, so a balanced fold must equal the
// left fold the domain applies in scope order.
func TestRapidProjectLaterLayersWinAndFoldAssociatively(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		chain := []string{"global", "regular", "web:regular"}
		layers := rapid.IntRange(2, len(chain)).Draw(t, "layerCount")

		specs := make([]rpLayerSpec, 0, layers)
		for i := 0; i < layers; i++ {
			spec := rpLayerSpec{scope: chain[i], vis: map[uiplacements.Key]uiplacements.Visibility{}, slot: map[uiplacements.Key]uiplacements.Slot{}, variant: map[uiplacements.Key]uiplacements.EntryVariant{}}
			for _, id := range world.entries {
				// The shared (first) layer always grants an editable visibility so every entry survives Project's
				// visibility filter; later layers randomly override it to exercise last-layer-wins.
				if i == 0 || rapid.Bool().Draw(t, "setVis") {
					spec.vis[id] = rapid.SampledFrom(rpVisibilities).Draw(t, "vis")
				}
				if rapid.Bool().Draw(t, "setSlot") {
					spec.slot[id] = rapid.SampledFrom(world.slots).Draw(t, "slot")
				}
				if rapid.Bool().Draw(t, "setVariant") {
					spec.variant[id] = rapid.SampledFrom(world.variants).Draw(t, "variant")
				}
			}
			if rapid.Bool().Draw(t, "setLimit") {
				limit := mustRPLimit(rapid.IntRange(0, 30).Draw(t, "limit"))
				spec.limit = &limit
			}
			if rapid.Bool().Draw(t, "setLabel") {
				label := rapid.SampledFrom(world.labels).Draw(t, "label")
				spec.label = &label
			}
			specs = append(specs, spec)
		}

		// Build one baseline bucket per layer scope; entries carry bindings so projection keeps them.
		buckets := make([]uiplacements.Bucket, 0, len(specs))
		for _, spec := range specs {
			entries := make([]uiplacements.Entry, 0, len(world.entries))
			for _, id := range world.entries {
				binding := uiplacements.NewBinding(rpZeroLabel, world.hosts)
				pres := uiplacements.NewEntryPresentation(
					rpMapOption(spec.vis, id), rpMapOption(spec.slot, id), rpMapOption(spec.variant, id))
				entries = append(entries, uiplacements.NewEntry(id, opt.Some(binding), pres))
			}
			style := uiplacements.NewStyle(rpPtrOption(spec.limit), rpPtrOption(spec.label), rpZeroIndent)
			where := uiplacements.NewLocation(uiplacements.ParseScope(spec.scope), world.region)
			buckets = append(buckets, rpMustBucket(t, uiplacements.RestoreBucket(where, entries, []uiplacements.Key{}, style)))
		}
		sheet := rpMustSheet(t, uiplacements.RestoreSheet(buckets))
		layout := uiplacements.NewLayout(world.owner, world.revision, sheet, rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{})))

		// Independent oracle: last layer that supplies a leaf wins.
		wantVis := map[uiplacements.Key]opt.Option[uiplacements.Visibility]{}
		wantSlot := map[uiplacements.Key]opt.Option[uiplacements.Slot]{}
		wantVariant := map[uiplacements.Key]opt.Option[uiplacements.EntryVariant]{}
		var wantLimit opt.Option[uiplacements.Limit]
		var wantLabel opt.Option[uiplacements.Label]
		for _, spec := range specs {
			for _, id := range world.entries {
				if v, ok := spec.vis[id]; ok {
					wantVis[id] = opt.Some(v)
				}
				if v, ok := spec.slot[id]; ok {
					wantSlot[id] = opt.Some(v)
				}
				if v, ok := spec.variant[id]; ok {
					wantVariant[id] = opt.Some(v)
				}
			}
			if spec.limit != nil {
				wantLimit = opt.Some(*spec.limit)
			}
			if spec.label != nil {
				wantLabel = opt.Some(*spec.label)
			}
		}
		// Associativity cross-check: fold the same frames from both ends with a balanced grouping and require the same
		// per-leaf result as the left fold above.
		for _, id := range world.entries {
			if rpBalancedVis(specs, id) != wantVis[id] {
				t.Fatalf("visibility fold not associative for %v", id)
			}
		}

		projected, failure := outcome.Unpack(uiplacements.Project(layout, world.rec, uiplacements.ParseScope("web:regular")))
		if failure != nil {
			t.Fatalf("Project rejected a valid chain: %s", domaintest.Describe(failure))
		}
		snap := rpSnapshotSheet(projected)
		if len(snap) != 1 {
			t.Fatalf("expected exactly one projected region, got %d", len(snap))
		}
		bucket := snap[0]
		if bucket.scope != uiplacements.ParseScope("web:regular") {
			t.Fatalf("projected scope = %v, want web:regular", bucket.scope)
		}
		if bucket.limit != wantLimit {
			t.Fatalf("limit = %+v, want %+v (later layer must win)", bucket.limit, wantLimit)
		}
		if bucket.variant != wantLabel {
			t.Fatalf("region variant = %+v, want %+v", bucket.variant, wantLabel)
		}
		got := map[uiplacements.Key]rpSnapEntry{}
		for _, entry := range bucket.entries {
			got[entry.id] = entry
		}
		if len(got) != len(world.entries) {
			t.Fatalf("projected %d entries, want %d", len(got), len(world.entries))
		}
		for _, id := range world.entries {
			entry := got[id]
			if entry.visibility != wantVis[id] {
				t.Fatalf("entry %v visibility = %+v, want %+v", id, entry.visibility, wantVis[id])
			}
			if entry.slot != wantSlot[id] {
				t.Fatalf("entry %v slot = %+v, want %+v", id, entry.slot, wantSlot[id])
			}
			if entry.variant != wantVariant[id] {
				t.Fatalf("entry %v variant = %+v, want %+v", id, entry.variant, wantVariant[id])
			}
		}

		// Idempotency: projecting the same layout twice yields identical snapshots.
		again, failure := outcome.Unpack(uiplacements.Project(layout, world.rec, uiplacements.ParseScope("web:regular")))
		if failure != nil {
			t.Fatalf("second Project failed: %s", domaintest.Describe(failure))
		}
		if !reflect.DeepEqual(rpSnapshotSheet(again), snap) {
			t.Fatal("Project is not idempotent")
		}
	})
}

func rpMapOption[T any](m map[uiplacements.Key]T, id uiplacements.Key) opt.Option[T] {
	if v, ok := m[id]; ok {
		return opt.Some(v)
	}
	return opt.None[T]()
}

func rpPtrOption[T any](v *T) opt.Option[T] {
	if v == nil {
		return opt.None[T]()
	}
	return opt.Some(*v)
}

// rpBalancedVis computes the associative last-wins fold via a balanced reduction to cross-check the left fold.
func rpBalancedVis(specs []rpLayerSpec, id uiplacements.Key) opt.Option[uiplacements.Visibility] {
	values := make([]opt.Option[uiplacements.Visibility], 0, len(specs))
	for _, spec := range specs {
		values = append(values, rpMapOption(spec.vis, id))
	}
	for len(values) > 1 {
		next := make([]opt.Option[uiplacements.Visibility], 0, (len(values)+1)/2)
		for i := 0; i < len(values); i += 2 {
			if i+1 < len(values) {
				next = append(next, rpOverlayOption(values[i], values[i+1]))
			} else {
				next = append(next, values[i])
			}
		}
		values = next
	}
	return values[0]
}

func rpOverlayOption[T any](base, next opt.Option[T]) opt.Option[T] {
	if next.IsNone() {
		return base
	}
	return next
}

// TestRapidProjectPermutationConservation proves permute/Order never duplicates, loses or invents entries and that a
// full explicit order is realized exactly.
func TestRapidProjectPermutationConservation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)

		// Random base entry order and an independent random permutation used as the explicit order.
		baseOrder := slices.Clone(world.entries)
		rpShuffle(t, baseOrder)
		explicit := slices.Clone(baseOrder)
		rpShuffle(t, explicit)

		entries := make([]uiplacements.Entry, 0, len(baseOrder))
		for _, id := range baseOrder {
			binding := uiplacements.NewBinding(rpZeroLabel, world.hosts)
			pres := uiplacements.NewEntryPresentation(opt.Some(rpVisibilities[0]), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())
			entries = append(entries, uiplacements.NewEntry(id, opt.Some(binding), pres))
		}
		where := uiplacements.NewLocation(uiplacements.ParseScope("global"), world.region)
		bucket := rpMustBucket(t, uiplacements.RestoreBucket(where, entries, explicit, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		sheet := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{bucket}))
		layout := uiplacements.NewLayout(world.owner, world.revision, sheet, rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{})))

		projected, failure := outcome.Unpack(uiplacements.Project(layout, world.rec, uiplacements.ParseScope("global")))
		if failure != nil {
			t.Fatalf("Project failed: %s", domaintest.Describe(failure))
		}
		snap := rpSnapshotSheet(projected)
		if len(snap) != 1 {
			t.Fatalf("want one bucket, got %d", len(snap))
		}
		gotIDs := make([]uiplacements.Key, 0, len(snap[0].entries))
		seen := map[uiplacements.Key]bool{}
		for _, entry := range snap[0].entries {
			if seen[entry.id] {
				t.Fatalf("projected duplicate id %v", entry.id)
			}
			seen[entry.id] = true
			gotIDs = append(gotIDs, entry.id)
		}
		if len(gotIDs) != len(explicit) {
			t.Fatalf("projected %d ids, input has %d", len(gotIDs), len(explicit))
		}
		// Set conservation: exactly the input set, nothing invented or lost (uniqueness above already holds).
		if len(seen) != len(explicit) {
			t.Fatalf("id set size changed: got %d unique, want %d", len(seen), len(explicit))
		}
		for _, id := range explicit {
			if !seen[id] {
				t.Fatalf("projected id set lost %v; got %v", id, gotIDs)
			}
		}
		// A full order naming every id must be realized verbatim.
		if !slices.Equal(gotIDs, explicit) {
			t.Fatalf("explicit order not realized:\ngot  %v\nwant %v", gotIDs, explicit)
		}
	})
}

func rpShuffle[T any](t *rapid.T, items []T) {
	t.Helper()
	for i := len(items) - 1; i > 0; i-- {
		j := rapid.IntRange(0, i).Draw(t, "shuffle")
		items[i], items[j] = items[j], items[i]
	}
}

// TestRapidProjectFiltersExactlyTheUnavailableEntries pins the projection survival predicate: an entry survives
// only with an editable visibility, an accepted binding in the layout and a binding still present in the
// recommendation. Randomized order and editable value keep the boundary from being a single hard-coded example.
func TestRapidProjectFiltersExactlyTheUnavailableEntries(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keepPinned := mustRPKey("core/keep-pinned")
		keepHidden := mustRPKey("core/keep-hidden")
		dropNoVisibility := mustRPKey("core/drop-no-visibility")
		dropUnknownVisibility := mustRPKey("core/drop-unknown-visibility")
		dropNoBinding := mustRPKey("core/drop-no-binding")
		dropInactive := mustRPKey("core/drop-inactive")
		region := rpRegion
		hosts := []uiplacements.Label{uiplacements.ParseLabel("web"), uiplacements.ParseLabel("ios")}
		bound := uiplacements.NewBinding(rpZeroLabel, hosts)
		editable := rapid.SampledFrom(rpVisibilities).Draw(t, "keptVisibility")

		entry := func(id uiplacements.Key, visibility opt.Option[uiplacements.Visibility], binding opt.Option[uiplacements.Binding]) uiplacements.Entry {
			return uiplacements.NewEntry(id, binding, uiplacements.NewEntryPresentation(visibility, opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()))
		}
		layoutEntries := []uiplacements.Entry{
			entry(keepPinned, opt.Some(editable), opt.Some(bound)),
			entry(keepHidden, opt.Some(uiplacements.ParseVisibility("hidden")), opt.Some(bound)),
			entry(dropNoVisibility, opt.None[uiplacements.Visibility](), opt.Some(bound)),
			entry(dropUnknownVisibility, opt.Some(uiplacements.ParseVisibility("future-visibility")), opt.Some(bound)),
			entry(dropNoBinding, opt.Some(rpVisibilities[0]), opt.None[uiplacements.Binding]()),
			entry(dropInactive, opt.Some(rpVisibilities[0]), opt.Some(bound)),
		}
		rpShuffle(t, layoutEntries)
		where := uiplacements.NewLocation(uiplacements.ParseScope("global"), region)
		bucket := rpMustBucket(t, uiplacements.RestoreBucket(where, layoutEntries, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		sheet := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{bucket}))
		layout := uiplacements.NewLayout(rpOwner, mustRPRevision("rev-filter"), sheet, rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{})))

		// The recommendation still binds every entry except dropInactive.
		activeEntries := []uiplacements.Entry{
			entry(keepPinned, opt.None[uiplacements.Visibility](), opt.Some(bound)),
			entry(keepHidden, opt.None[uiplacements.Visibility](), opt.Some(bound)),
			entry(dropNoVisibility, opt.None[uiplacements.Visibility](), opt.Some(bound)),
			entry(dropUnknownVisibility, opt.None[uiplacements.Visibility](), opt.Some(bound)),
			entry(dropNoBinding, opt.None[uiplacements.Visibility](), opt.Some(bound)),
		}
		activeBucket := rpMustBucket(t, uiplacements.RestoreBucket(where, activeEntries, []uiplacements.Key{}, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), rpZeroIndent)))
		recBaseline := rpMustSheet(t, uiplacements.RestoreSheet([]uiplacements.Bucket{activeBucket}))
		var emptyChoices uiplacements.Choices
		rec := uiplacements.NewRecommendation(mustRPDigest("digest-filter"), recBaseline, emptyChoices)

		projected, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope("global")))
		if failure != nil {
			t.Fatalf("Project failed: %s", domaintest.Describe(failure))
		}
		snap := rpSnapshotSheet(projected)
		got := map[uiplacements.Key]bool{}
		for _, b := range snap {
			for _, e := range b.entries {
				got[e.id] = true
			}
		}
		want := map[uiplacements.Key]bool{keepPinned: true, keepHidden: true}
		if len(got) != len(want) {
			t.Fatalf("survivors=%v, want exactly %v", got, want)
		}
		for id := range want {
			if !got[id] {
				t.Fatalf("editable bound entry %v was filtered out; survivors=%v", id, got)
			}
		}
		for _, id := range []uiplacements.Key{dropNoVisibility, dropUnknownVisibility, dropNoBinding, dropInactive} {
			if got[id] {
				t.Fatalf("unavailable entry %v survived projection", id)
			}
		}
	})
}

// TestRapidProjectRejectsUnrecognizedScope checks the scope-chain contract on random scope strings.
func TestRapidProjectRejectsUnrecognizedScope(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		world := rpDrawWorld(t)
		bad := rapid.SampledFrom([]string{"", "unknown", "web", "web:mobile", "1web:regular", "web:regular:extra", "WEB:regular"}).Draw(t, "badScope")
		if _, failure := outcome.Unpack(uiplacements.Project(world.layout, world.rec, uiplacements.ParseScope(bad))); failure == nil {
			t.Fatalf("scope %q was accepted", bad)
		}
	})
}
