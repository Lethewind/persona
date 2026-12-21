package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// These property tests pin the compatibility invariants of the release
// transition rules, the multi-hop migration planner and the Hub preflight
// write-window/bridge checks. Every oracle below is written from the source
// contract independently of the implementation under test.

// ---------------------------------------------------------------------------
// Release transition and bridge rules (release_policy.go)
// ---------------------------------------------------------------------------

func rapidValidTrack(rt *rapid.T) releaseTrack {
	readMin := rapid.Int64Range(int64(db.BaselineGeneration), 4).Draw(rt, "readMin")
	readMax := rapid.Int64Range(readMin, 7).Draw(rt, "readMax")
	writeMin := rapid.Int64Range(int64(db.BaselineGeneration), readMax).Draw(rt, "writeMin")
	writeMax := rapid.Int64Range(writeMin, readMax).Draw(rt, "writeMax")
	from := rapid.Int64Range(0, 5).Draw(rt, "from")
	return releaseTrack{Read: [2]int64{readMin, readMax}, Write: [2]int64{writeMin, writeMax}, From: from}
}

func rapidValidPreviousPolicy(rt *rapid.T) releasePolicy {
	return releasePolicy{
		Schema:            1,
		Protocol:          rapid.IntRange(1, 4).Draw(rt, "protocol"),
		MinClientProtocol: rapid.IntRange(0, 2).Draw(rt, "prevMinProtocol"),
		MinAppBuild:       rapid.IntRange(0, 3).Draw(rt, "prevMinBuild"),
		Hub:               rapidValidTrack(rt),
		Manager:           rapidValidTrack(rt),
	}
}

func rapidRandomPolicy(rt *rapid.T) releasePolicy {
	return releasePolicy{
		Schema:            rapid.IntRange(0, 3).Draw(rt, "schema"),
		Protocol:          rapid.IntRange(0, 5).Draw(rt, "protocol"),
		MinClientProtocol: rapid.IntRange(0, 5).Draw(rt, "minProtocol"),
		MinAppBuild:       rapid.IntRange(0, 5).Draw(rt, "minBuild"),
		Hub:               rapidValidTrack(rt),
		Manager:           rapidValidTrack(rt),
		RecommendedBridge: rapid.SampledFrom([]string{
			"v0.20.0", "0.20.0", "v0.19.0", "v1.2.3", "v0.20", "v0.20.0-rc1", "",
			"v" + strings.Repeat("1", 40) + ".0.0",
		}).Draw(rt, "recommendedBridge"),
		format: rapid.SampledFrom([]int{0, 1}).Draw(rt, "format"),
	}
}

func releaseRaiseFlags(prev, cur releasePolicy) (clientRaised, databaseRaised bool) {
	clientRaised = cur.MinClientProtocol > prev.MinClientProtocol || cur.MinAppBuild > prev.MinAppBuild
	databaseRaised = cur.Hub.raisedSince(prev.Hub) || cur.Manager.raisedSince(prev.Manager)
	return
}

// TestRapidReleaseGuardIsExactlyClientAndDatabaseRaise is the core iron rule:
// a release may never raise a client floor and a database floor/cutover in the
// same transition. With an otherwise valid required-bridge plan the guard is
// the only possible verdict, so the property is an exact equivalence.
func TestRapidReleaseGuardIsExactlyClientAndDatabaseRaise(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		previous := rapidValidPreviousPolicy(rt)
		current := rapidRandomPolicy(rt)
		current.RecommendedBridge = "v0.20.0"
		plan := releasePlan{
			Schema: 1, Version: "0.21.0", Channel: update.ChannelStable, Bridge: "required",
		}
		_, err := ValidateReleaseTransition(&previous, current, plan)
		clientRaised, databaseRaised := releaseRaiseFlags(previous, current)
		if clientRaised && databaseRaised {
			if err == nil || !strings.Contains(err.Error(), "same release") {
				rt.Fatalf("both raises must fail closed, got %v", err)
			}
			return
		}
		if err != nil {
			rt.Fatalf("single-side raise must pass the guard with a valid bridge plan, got %v", err)
		}
	})
}

// TestRapidReleaseGuardCatchesBothRaisesWithMinimalShape pins the rule on a
// deliberately minimal transition where no other check can reject the plan.
func TestRapidReleaseGuardCatchesBothRaisesWithMinimalShape(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		previous := releasePolicy{
			Schema: 1, Protocol: 1, MinClientProtocol: 1,
			Hub:     releaseTrack{Read: [2]int64{1, 2}, Write: [2]int64{1, 2}},
			Manager: releaseTrack{Read: [2]int64{1, 1}, Write: [2]int64{1, 1}},
		}
		current := previous
		current.MinClientProtocol = 2
		current.Hub.Read[0] = 2
		current.Hub.Write[0] = 2
		current.Hub.Read[1] = 2
		current.Hub.Write[1] = 2
		current.RecommendedBridge = "v0.20.0"
		plan := releasePlan{Schema: 1, Version: "0.21.0", Channel: update.ChannelStable, Bridge: "required"}
		if _, err := ValidateReleaseTransition(&previous, current, plan); err == nil ||
			!strings.Contains(err.Error(), "same release") {
			rt.Fatalf("minimal combined client+DB raise must be rejected, got %v", err)
		}
	})
}

func rapidReleaseVersion(rt *rapid.T) string {
	major := rapid.IntRange(0, 3).Draw(rt, "major")
	minor := rapid.IntRange(0, 40).Draw(rt, "minor")
	patch := rapid.IntRange(0, 20).Draw(rt, "patch")
	base := fmt.Sprintf("%d.%d.%d", major, minor, patch)
	switch rapid.IntRange(0, 5).Draw(rt, "versionShape") {
	case 0:
		return base
	case 1:
		return base + "-beta." + strconv.Itoa(rapid.IntRange(1, 99).Draw(rt, "beta"))
	case 2:
		return "v" + base
	case 3:
		return base + "-rc.1"
	case 4:
		return strconv.Itoa(major) + "." + strconv.Itoa(minor)
	default:
		return rapid.SampledFrom([]string{"", "1.2", "1.2.3.4", "x.y.z", "01.2.3", "1.02.3"}).Draw(rt, "malformed")
	}
}

// TestRapidReleaseBridgeSwitchContract drives every bridge mode against
// randomized policies, channels and versions and checks the exact contract.
func TestRapidReleaseBridgeSwitchContract(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		previous := rapidValidPreviousPolicy(rt)
		current := rapidRandomPolicy(rt)
		version := rapidReleaseVersion(rt)
		channel := rapid.SampledFrom([]string{
			update.ChannelStable, update.ChannelBeta, "dev", "nightly", "",
		}).Draw(rt, "channel")
		bridge := rapid.SampledFrom([]string{"none", "self", "required", "unknown", ""}).Draw(rt, "bridge")
		plan := releasePlan{Schema: 1, Version: version, Channel: channel, Bridge: bridge}

		stable := channel == update.ChannelStable && stableNumber.MatchString(version)
		beta := channel == update.ChannelBeta && betaNumber.MatchString(version)
		intent, err := ValidateReleaseTransition(&previous, current, plan)
		if !stable && !beta {
			if err == nil {
				rt.Fatalf("version %q on channel %q must be rejected", version, channel)
			}
			return
		}
		clientRaised, databaseRaised := releaseRaiseFlags(previous, current)
		if clientRaised && databaseRaised {
			if err == nil || !strings.Contains(err.Error(), "same release") {
				rt.Fatalf("combined raise must fail before bridge handling, got %v", err)
			}
			return
		}
		switch bridge {
		case "none":
			breaking := current.MinClientProtocol > 0 || current.MinAppBuild > 0 ||
				current.Hub.needsBridge() || current.Manager.needsBridge()
			if breaking && err == nil {
				rt.Fatalf("bridge=none accepted a breaking policy: %+v", current)
			}
			if !breaking && err != nil {
				rt.Fatalf("bridge=none rejected a non-breaking policy: %v", err)
			}
		case "self":
			wantOK := stable && bridgeAnchorSafe(previous, current)
			if wantOK && err != nil {
				rt.Fatalf("bridge=self should pass for stable safe policy: %v", err)
			}
			if !wantOK && err == nil {
				rt.Fatalf("bridge=self accepted unstable/unsafe policy stable=%v safe=%v", stable, bridgeAnchorSafe(previous, current))
			}
			if wantOK && intent.bridgeTag != "v"+version {
				rt.Fatalf("bridge=self tag = %q, want v%s", intent.bridgeTag, version)
			}
		case "required":
			anchor := strings.TrimPrefix(current.RecommendedBridge, "v")
			wantOK := validBridgeVersion(current.RecommendedBridge) &&
				stableNumber.MatchString(anchor) && update.NewerVersion(version, anchor)
			if wantOK && err != nil {
				rt.Fatalf("bridge=required should pass for %q > %q: %v", version, anchor, err)
			}
			if !wantOK && err == nil {
				rt.Fatalf("bridge=required accepted anchor %q for %q", current.RecommendedBridge, version)
			}
			if wantOK && intent.bridgeTag != "v"+anchor {
				rt.Fatalf("bridge=required tag = %q, want v%s", intent.bridgeTag, anchor)
			}
		default:
			if err == nil {
				rt.Fatalf("bridge %q must be rejected", bridge)
			}
		}
	})
}

// TestRapidInvalidPreviousPolicyIsRejected proves the previous-stable evidence
// is validated fail-closed before any transition reasoning.
func TestRapidInvalidPreviousPolicyIsRejected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		previous := rapidValidPreviousPolicy(rt)
		switch rapid.IntRange(0, 5).Draw(rt, "damage") {
		case 0:
			previous.Schema = 0
		case 1:
			previous.Protocol = 0
		case 2:
			previous.MinClientProtocol = -1
		case 3:
			previous.MinAppBuild = -1
		case 4:
			previous.Hub.Read[0] = db.BaselineGeneration - 1
		default:
			previous.Manager.Write[1] = previous.Manager.Write[0] - 1
		}
		current := rapidRandomPolicy(rt)
		plan := releasePlan{Schema: 1, Version: "0.21.0", Channel: update.ChannelStable, Bridge: "none"}
		if _, err := ValidateReleaseTransition(&previous, current, plan); err == nil {
			rt.Fatalf("invalid previous policy %+v accepted", previous)
		}
	})
}

// TestRapidTrackPredicatesMatchTheirDefinition pins raisedSince/needsBridge and
// the relation-based bridgeAnchorSafe projection to their exact source semantics
// and determinism.
func TestRapidTrackPredicatesMatchTheirDefinition(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := rapidValidTrack(rt)
		old := rapidValidTrack(rt)
		wantNeeds := p.Read[0] > db.BaselineGeneration || p.Write[0] > db.BaselineGeneration || p.From > 0
		if p.needsBridge() != wantNeeds {
			rt.Fatalf("needsBridge()=%v, want %v for %+v", p.needsBridge(), wantNeeds, p)
		}
		wantRaised := p.Read[0] > old.Read[0] || p.Write[0] > old.Write[0] || p.From > old.From
		if p.raisedSince(old) != wantRaised {
			rt.Fatalf("raisedSince()=%v, want %v (%+v vs %+v)", p.raisedSince(old), wantRaised, p, old)
		}
		// Deterministic and stable across repeated calls.
		if p.needsBridge() != p.needsBridge() || p.raisedSince(old) != p.raisedSince(old) {
			rt.Fatal("track predicate is not deterministic")
		}
		previous := rapidValidPreviousPolicy(rt)
		policy := rapidRandomPolicy(rt)
		preserves := func(cur, old releaseTrack) bool {
			return cur.Read[0] <= old.Read[0] && cur.Write[0] <= old.Write[0] &&
				cur.Read[1] >= old.Read[1] && cur.Write[1] >= old.Write[1]
		}
		wantAnchorSafe := policy.format == preflightFormat &&
			!clientFloorRaised(previous, policy) &&
			policy.Hub.From == 0 && policy.Manager.From == 0 &&
			preserves(policy.Hub, previous.Hub) && preserves(policy.Manager, previous.Manager)
		if bridgeAnchorSafe(previous, policy) != wantAnchorSafe {
			rt.Fatalf("bridgeAnchorSafe=%v, want %v for %+v vs %+v",
				bridgeAnchorSafe(previous, policy), wantAnchorSafe, policy, previous)
		}
		if bridgeAnchorSafe(previous, policy) != bridgeAnchorSafe(previous, policy) {
			rt.Fatal("bridgeAnchorSafe is not deterministic")
		}
	})
}

// TestRapidBridgeVersionOrdering checks validBridgeVersion and the strict
// "recommend only when the bridge is newer than the running build" order.
func TestRapidBridgeVersionOrdering(t *testing.T) {
	valid := []string{"0.20.0", "v0.20.0", "1.2.3", "v10.20.30", "0.0.0"}
	for _, v := range valid {
		if !validBridgeVersion(v) {
			t.Errorf("validBridgeVersion(%q) = false", v)
		}
	}
	fourPartVersion := fmt.Sprintf("%d.%d.%d.%d", 1, 2, 3, 4)
	for _, v := range []string{"", "v0.20", "0.20", "v0.20.0-rc1", fourPartVersion, "v1.2", "abc",
		"v" + strings.Repeat("9", 30) + ".0.0"} {
		if validBridgeVersion(v) {
			t.Errorf("validBridgeVersion(%q) = true", v)
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		a := rapidVersionTriple(rt, "bridge")
		b := rapidVersionTriple(rt, "current")
		bridge := fmt.Sprintf("%d.%d.%d", a[0], a[1], a[2])
		current := fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])
		err := bridgeAfter(current, bridge)
		var required bridgeRequired
		if !errors.As(err, &required) {
			rt.Fatalf("bridgeAfter returned %T, want bridgeRequired", err)
		}
		newer := tripleGreater(a, b)
		if newer && required.version != bridge {
			rt.Fatalf("newer bridge %s over %s: recommendation %q", bridge, current, required.version)
		}
		if !newer && required.version != "" {
			rt.Fatalf("older bridge %s over %s got recommendation %q", bridge, current, required.version)
		}
		rec := BridgeRecommendation(err)
		if rec == nil {
			rt.Fatal("BridgeRecommendation returned nil for bridgeRequired")
		}
		if want := PublicBridgeVersion(required.version); *rec != *want {
			rt.Fatalf("recommendation %q != %q", *rec, *want)
		}
	})
}

func rapidVersionTriple(rt *rapid.T, label string) [3]int {
	return [3]int{
		rapid.IntRange(0, 5).Draw(rt, label+"Major"),
		rapid.IntRange(0, 20).Draw(rt, label+"Minor"),
		rapid.IntRange(0, 10).Draw(rt, label+"Patch"),
	}
}

func tripleGreater(a, b [3]int) bool {
	for i := range 3 {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Multi-hop migration planning and startup compatibility (pipeline.go, migration.go)
// ---------------------------------------------------------------------------

type rapidGraph struct {
	track db.MigrationTrack
	n     int64
	reg   Registry
	steps []db.ControlledMigration
}

func newRapidGraph(rt *rapid.T, track db.MigrationTrack) *rapidGraph {
	return newRapidGraphMin(rt, track, 1)
}

func newRapidGraphMin(rt *rapid.T, track db.MigrationTrack, minN int) *rapidGraph {
	n := int64(rapid.IntRange(minN, 6).Draw(rt, "chainLength"))
	steps := make([]db.ControlledMigration, 0, n)
	units := make([]MigrationUnit, 0, n)
	for g := int64(1); g <= n; g++ {
		m := db.ControlledMigration{
			Track:          track,
			ID:             fmt.Sprintf("rapid-%s-g%d", track.String(), g),
			FromGeneration: g,
			Transform:      func(context.Context, db.MigrationSQL) error { return nil },
			Assert:         func(context.Context, db.MigrationSQL) error { return nil },
		}
		steps = append(steps, m)
		units = append(units, NewMigrationUnit(m, true))
	}
	catalog := func(tr db.MigrationTrack) []db.ControlledMigration {
		if tr == track {
			return steps
		}
		return nil
	}
	return &rapidGraph{track: track, n: n, reg: Registry{units: units, catalog: catalog}, steps: steps}
}

func (g *rapidGraph) receiptsThrough(live int64) []db.MigrationReceipt {
	receipts := make([]db.MigrationReceipt, 0, max(0, live-1))
	for gen := int64(1); gen < live; gen++ {
		receipts = append(receipts, db.MigrationReceipt{
			Track: g.track, Generation: gen + 1, UnitID: g.steps[int(gen-1)].ID,
		})
	}
	return receipts
}

func rapidWritableClassify(_ db.CompatibilityPolicy, target int64) (db.Compatibility, error) {
	return db.Compatibility{Readable: true, Writable: true, Generation: target}, nil
}

// TestRapidLegalPlanIsMonotonicUniqueAndExact is the positive planning
// invariant: every coherent ledger/release pair yields a strictly contiguous,
// duplicate-free step sequence that ends exactly at the target generation.
func TestRapidLegalPlanIsMonotonicUniqueAndExact(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := rapid.SampledFrom([]db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()}).Draw(rt, "track")
		g := newRapidGraph(rt, track)
		live := int64(rapid.IntRange(1, int(g.n)+1).Draw(rt, "live"))
		from := int64(rapid.IntRange(0, int(g.n)).Draw(rt, "from"))
		target := max(live, from+1)
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: db.BaselineGeneration, Max: g.n + 2},
			Write: db.GenerationRange{Min: db.BaselineGeneration, Max: g.n + 2},
		}
		steps, err := g.reg.resolveMigrationRange(policy, from, live, false, g.receiptsThrough(live), rapidWritableClassify)
		if err != nil {
			rt.Fatalf("coherent plan rejected: %v", err)
		}
		if int64(len(steps)) != target-live {
			rt.Fatalf("got %d steps for live=%d target=%d", len(steps), live, target)
		}
		seen := map[string]bool{}
		expectedFrom := live
		for _, unit := range steps {
			if unit.migration.FromGeneration != expectedFrom {
				rt.Fatalf("step from %d, want contiguous %d", unit.migration.FromGeneration, expectedFrom)
			}
			if seen[unit.ID()] {
				rt.Fatalf("duplicate step %s", unit.ID())
			}
			seen[unit.ID()] = true
			if !unit.RequiresStoppedBackup() {
				rt.Fatalf("step %s must require a stopped backup", unit.ID())
			}
			expectedFrom++
		}
		if expectedFrom != target {
			rt.Fatalf("plan ends at %d, want target %d", expectedFrom, target)
		}
	})
}

// TestRapidFreshLedgerSkipsStepsButPassesWindow pins the fresh-install branch:
// a fresh ledger plans no steps, yet an unwritable target still fails closed.
func TestRapidFreshLedgerSkipsStepsButPassesWindow(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := db.HubMigrationTrack()
		g := newRapidGraph(rt, track)
		from := int64(rapid.IntRange(0, int(g.n)).Draw(rt, "from"))
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: 1, Max: g.n + 2},
			Write: db.GenerationRange{Min: 1, Max: g.n + 2},
		}
		steps, err := g.reg.resolveMigrationRange(policy, from, 1, true, nil, rapidWritableClassify)
		if err != nil || len(steps) != 0 {
			rt.Fatalf("fresh writable ledger: steps=%v err=%v", steps, err)
		}
		unwritable := func(_ db.CompatibilityPolicy, target int64) (db.Compatibility, error) {
			return db.Compatibility{Readable: true, Writable: false, Generation: target}, nil
		}
		_, err = g.reg.resolveMigrationRange(policy, from, 1, true, nil, unwritable)
		if !errors.Is(err, db.ErrUnsupportedGeneration) {
			rt.Fatalf("fresh unwritable target must fail the window, got %v", err)
		}
	})
}

// TestRapidWriteWindowFailClosed uses the real snapshot classifier and an
// independently computed window-membership oracle.
func TestRapidWriteWindowFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := rapid.SampledFrom([]db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()}).Draw(rt, "track")
		readMin := int64(rapid.IntRange(1, 3).Draw(rt, "readMin"))
		readMax := int64(rapid.IntRange(int(readMin), 8).Draw(rt, "readMax"))
		writeMin := int64(rapid.IntRange(int(readMin), int(readMax)).Draw(rt, "writeMin"))
		writeMax := int64(rapid.IntRange(int(writeMin), int(readMax)).Draw(rt, "writeMax"))
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: readMin, Max: readMax},
			Write: db.GenerationRange{Min: writeMin, Max: writeMax},
		}
		target := int64(rapid.IntRange(1, 10).Draw(rt, "target"))
		snapshot := db.MigrationCompatibilitySnapshot{Generation: target, LatestMigration: 42}
		err := checkWriteWindow(policy, target, snapshot.ClassifyAt)
		wantWritable := readMin <= target && target <= readMax && writeMin <= target && target <= writeMax
		if wantWritable && err != nil {
			rt.Fatalf("target %d inside windows read[%d,%d] write[%d,%d] rejected: %v",
				target, readMin, readMax, writeMin, writeMax, err)
		}
		if !wantWritable && !errors.Is(err, db.ErrUnsupportedGeneration) {
			rt.Fatalf("target %d outside write window must wrap ErrUnsupportedGeneration, got %v", target, err)
		}
	})
}

// TestRapidWindowCheckPrecedesPlanning proves that even a complete registry and
// coherent receipts cannot plan through an unwritable target.
func TestRapidWindowCheckPrecedesPlanning(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := db.ManagerMigrationTrack()
		g := newRapidGraph(rt, track)
		writeMax := int64(rapid.IntRange(1, int(g.n)).Draw(rt, "writeMax"))
		target := writeMax + 1
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: 1, Max: g.n + 2},
			Write: db.GenerationRange{Min: 1, Max: writeMax},
		}
		steps, err := g.reg.resolveMigrationRange(policy, 0, target, false, nil,
			db.MigrationCompatibilitySnapshot{Generation: target, LatestMigration: 99}.ClassifyAt)
		if !errors.Is(err, db.ErrUnsupportedGeneration) || steps != nil {
			rt.Fatalf("unwritable target planned steps=%v err=%v", steps, err)
		}
	})
}

// TestRapidMalformedReceiptsAreRejected randomizes gaps, duplicates, wrong IDs
// and ordering; every corrupted chain must be rejected without steps.
func TestRapidMalformedReceiptsAreRejected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := rapid.SampledFrom([]db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()}).Draw(rt, "track")
		g := newRapidGraphMin(rt, track, 3)
		live := int64(rapid.IntRange(3, int(g.n)+1).Draw(rt, "live"))
		receipts := g.receiptsThrough(live)
		corruption := rapid.IntRange(0, 5).Draw(rt, "corruption")
		switch corruption {
		case 0: // gap: skip one receipt
			receipts = append(receipts[:1], receipts[2:]...)
		case 1: // jump: advance one generation twice
			i := rapid.IntRange(0, len(receipts)-1).Draw(rt, "jumpIndex")
			receipts[i].Generation++
		case 2: // duplicate the last receipt
			receipts = append(receipts, receipts[len(receipts)-1])
		case 3: // wrong unit identity
			i := rapid.IntRange(0, len(receipts)-1).Draw(rt, "idIndex")
			receipts[i].UnitID = "rapid-unknown-unit"
		case 4: // reverse order
			for i, j := 0, len(receipts)-1; i < j; i, j = i+1, j-1 {
				receipts[i], receipts[j] = receipts[j], receipts[i]
			}
		default: // extra receipt at an impossible generation
			receipts = append(receipts, db.MigrationReceipt{Track: track, Generation: 999, UnitID: g.steps[0].ID})
		}
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: 1, Max: g.n + 2},
			Write: db.GenerationRange{Min: 1, Max: g.n + 2},
		}
		steps, err := g.reg.resolveMigrationRange(policy, 0, live, false, receipts, rapidWritableClassify)
		if err == nil || steps != nil {
			rt.Fatalf("corrupted receipts accepted: steps=%v err=%v", steps, err)
		}
	})
}

// TestRapidInvalidPredecessorAndMissingStepAreRejected covers the predecessor
// guard and a gap in registered execution units.
func TestRapidInvalidPredecessorAndMissingStepAreRejected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := db.HubMigrationTrack()
		g := newRapidGraphMin(rt, track, 2)
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: 1, Max: g.n + 2},
			Write: db.GenerationRange{Min: 1, Max: g.n + 2},
		}
		for _, from := range []int64{-1, 1<<63 - 1} {
			if _, err := g.reg.resolveMigrationRange(policy, from, 1, false, nil, rapidWritableClassify); err == nil {
				rt.Fatalf("invalid predecessor %d accepted", from)
			}
		}
		// A registry that stops at generation k cannot plan past it.
		k := int64(rapid.IntRange(1, int(g.n)-1).Draw(rt, "registeredPrefix"))
		short := Registry{catalog: g.reg.catalog}
		for _, unit := range g.reg.units[:k] {
			short.units = append(short.units, unit)
		}
		from := g.n
		target := max(int64(1), from+1)
		if _, err := short.resolveMigrationRange(policy, from, 1, false, nil, rapidWritableClassify); err == nil {
			rt.Fatalf("missing step after generation %d was accepted (target %d)", k, target)
		}
	})
}

// TestRapidEmptyRegistryCheckStartupFailClosed proves the exported startup entry
// never succeeds against an unreadable ledger even with no registered work.
func TestRapidEmptyRegistryCheckStartupFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := rapid.SampledFrom([]db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()}).Draw(rt, "track")
		target := int64(rapid.IntRange(-1, 6).Draw(rt, "target"))
		policy := db.CurrentCompatibility(track)
		if err := (Registry{}).CheckStartup(policy, HubPolicy{}, target, db.MigrationLedger{}); err == nil {
			rt.Fatalf("CheckStartup succeeded with an unread ledger at target %d", target)
		}
		if _, err := (Registry{}).ResolveMigrationRange(policy, 0, db.MigrationLedger{}); err == nil {
			rt.Fatal("ResolveMigrationRange succeeded with an unread ledger")
		}
	})
}

// TestRapidCandidateStartupChainIsConsistent drives the candidate-ledger view
// used by Hub preflight, including the needsChain gate and receipt planning.
func TestRapidCandidateStartupChainIsConsistent(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		track := rapid.SampledFrom([]db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()}).Draw(rt, "track")
		g := newRapidGraph(rt, track)
		live := int64(rapid.IntRange(1, int(g.n)+1).Draw(rt, "live"))
		from := int64(rapid.IntRange(0, int(g.n)).Draw(rt, "from"))
		target := max(live, from+1)
		fresh := rapid.Bool().Draw(rt, "fresh")
		cl := &candidateLedger{MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{
			Generation: live, LatestMigration: 99, Fresh: fresh,
		}}
		if !fresh {
			for _, r := range g.receiptsThrough(live) {
				cl.Receipts = append(cl.Receipts, candidateReceipt{Generation: r.Generation, Unit: r.UnitID})
			}
		}
		policy := db.CompatibilityPolicy{
			Track: track,
			Read:  db.GenerationRange{Min: 1, Max: g.n + 2},
			Write: db.GenerationRange{Min: 1, Max: g.n + 2},
		}
		err := g.reg.checkCandidateStartup(policy, from, target, cl)
		if fresh {
			if err != nil {
				rt.Fatalf("fresh candidate startup rejected: %v", err)
			}
			return
		}
		// Coherent receipts plus a wide window must plan successfully.
		if err != nil {
			rt.Fatalf("coherent candidate chain rejected: %v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// Hub policy parsing and write-window checks (hub_policy.go, hub_checks.go, candidate.go)
// ---------------------------------------------------------------------------

func rapidValidHubWire(rt *rapid.T) hubPolicyWire {
	w := hubPolicyWire{
		hubRequirements: hubRequirements{
			Format:      1,
			HubFrom:     int64(rapid.IntRange(0, 6).Draw(rt, "hubFrom")),
			ManagerFrom: int64(rapid.IntRange(0, 6).Draw(rt, "managerFrom")),
		},
	}
	if rapid.Bool().Draw(rt, "client") {
		w.Client = clientRule{
			MinAppBuild:       rapid.IntRange(0, 4).Draw(rt, "appBuild"),
			MinClientProtocol: rapid.IntRange(0, 4).Draw(rt, "protocol"),
		}
	}
	if rapid.Bool().Draw(rt, "retired") {
		kind := rapid.SampledFrom([]string{"api", "mcp"}).Draw(rt, "kind")
		w.Retired = []retiredRule{{Kind: kind, Name: "sample-name", Path: "sample.path"}}
	}
	if rapid.Bool().Draw(rt, "config") {
		w.Config = []configRule{{Path: "sample.version", MinVersion: rapid.IntRange(0, 9).Draw(rt, "minVersion")}}
	}
	if rapid.Bool().Draw(rt, "capabilities") {
		w.RequiredCapability = map[string][]string{"feature-id": {"future_capability"}}
	}
	return w
}

// TestRapidParseHubPolicyAcceptsValidDeclarations round-trips every generated
// valid declaration.
func TestRapidParseHubPolicyAcceptsValidDeclarations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		wire := rapidValidHubWire(rt)
		raw, err := json.Marshal(wire)
		if err != nil {
			rt.Fatal(err)
		}
		policy, err := ParseHubPolicy(raw)
		if err != nil {
			rt.Fatalf("valid declaration rejected: %v\n%s", err, raw)
		}
		hubFrom, managerFrom := policy.MigrationGenerations()
		if hubFrom != wire.HubFrom || managerFrom != wire.ManagerFrom {
			rt.Fatalf("generations %d/%d want %d/%d", hubFrom, managerFrom, wire.HubFrom, wire.ManagerFrom)
		}
		if policy.Declared() != (wire.Format == preflightFormat) {
			rt.Fatal("Declared mismatch")
		}
		if policy.rules.Client.MinAppBuild != wire.Client.MinAppBuild ||
			policy.rules.Client.MinClientProtocol != wire.Client.MinClientProtocol {
			rt.Fatal("client floors did not round-trip")
		}
	})
}

// TestRapidParseHubPolicyRejectsInvalidDeclarations is the fail-closed matrix.
func TestRapidParseHubPolicyRejectsInvalidDeclarations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var bad []byte
		switch rapid.IntRange(0, 11).Draw(rt, "invalidKind") {
		case 0:
			bad = []byte(`{"format":2}`)
		case 1:
			bad = []byte(`{"hub_from_generation":-1}`)
		case 2:
			bad = []byte(`{"hub_from_generation":9223372036854775807}`)
		case 3:
			bad = []byte(`{"manager_from_generation":null}`)
		case 4:
			bad = []byte(`{"format":1,"unknown_field":true}`)
		case 5:
			bad = []byte(`{"format":1`)
		case 6:
			bad = []byte(`[1,2,3]`)
		case 7:
			bad = []byte(`{"format":1,"retired":[{"kind":"bogus","name":"x","config_path":"y"}]}`)
		case 8:
			bad = []byte(`{"format":1,"retired":[{"kind":"api","name":"","config_path":"y"}]}`)
		case 9:
			bad = []byte(`{"format":1,"config":[{"path":"","min_version":1}]}`)
		case 10:
			bad = []byte(`{"format":1,"client":{"min_app_build":-2}}`)
		default:
			bad = []byte(`{"format":1,"extension_capabilities":{"BAD-ID":[]}}`)
		}
		if _, err := ParseHubPolicy(bad); err == nil {
			rt.Fatalf("invalid declaration accepted: %s", bad)
		}
	})
}

// TestRapidDatabaseGenerationsCheckWrites counts exactly the active generations
// the supplied writable predicate rejects and emits blocking DB findings.
func TestRapidDatabaseGenerationsCheckWrites(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hub := rapid.Int64Range(-2, 6).Draw(rt, "hubGen")
		manager := rapid.Int64Range(-2, 6).Draw(rt, "managerGen")
		limit := rapid.Int64Range(-1, 4).Draw(rt, "writableLimit")
		g := &databaseGenerations{Hub: hub, Manager: manager}
		checks := g.checkWrites(func(_ db.MigrationTrack, generation int64) bool {
			return generation <= limit
		})
		type want struct {
			gen      int64
			affected proto.HubUpgradeAffected
		}
		var wants []want
		if hub != 0 && hub > limit {
			wants = append(wants, want{hub, proto.HubUpgradeAffectedHubDatabase})
		}
		if manager != 0 && manager > limit {
			wants = append(wants, want{manager, proto.HubUpgradeAffectedManagerDatabase})
		}
		if len(checks) != len(wants) {
			rt.Fatalf("got %d checks, want %d (%+v)", len(checks), len(wants), checks)
		}
		for i, check := range checks {
			if check.Code != proto.HubUpgradeCodeDatabaseIncompatible ||
				check.Severity != proto.HubUpgradeSeverityBlocking ||
				check.Category != proto.HubUpgradeCategoryDb || len(check.Affected) != 1 ||
				check.Affected[0] != wants[i].affected {
				rt.Fatalf("check %d is not the expected blocking finding for gen %d: %+v want %s",
					i, wants[i].gen, check, wants[i].affected)
			}
		}
	})
}

// TestRapidBaselineWriteChecksAcceptOnlyBaseline pins the artifact baseline
// rule: only generation 1 is writable without a candidate declaration.
func TestRapidBaselineWriteChecksAcceptOnlyBaseline(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hub := rapid.Int64Range(0, 5).Draw(rt, "hubGen")
		manager := rapid.Int64Range(0, 5).Draw(rt, "managerGen")
		snapshot := HubSnapshot{data: hubSnapshotWire{
			DatabaseGenerations: &databaseGenerations{Hub: hub, Manager: manager},
		}}
		checks := snapshot.BaselineDatabaseWriteChecks()
		want := 0
		if hub != 0 && hub != db.BaselineGeneration {
			want++
		}
		if manager != 0 && manager != db.BaselineGeneration {
			want++
		}
		if len(checks) != want {
			rt.Fatalf("baseline checks=%d want %d for hub=%d manager=%d", len(checks), want, hub, manager)
		}
		for _, check := range checks {
			if check.Severity != proto.HubUpgradeSeverityBlocking ||
				check.Code != proto.HubUpgradeCodeDatabaseIncompatible {
				rt.Fatalf("baseline finding not blocking: %+v", check)
			}
		}
	})
}

// TestRapidNeedsChainIsStrictlyOrdered pins the chain gate: existing ledger at
// or above baseline, with a declared predecessor strictly ahead of live.
func TestRapidNeedsChainIsStrictlyOrdered(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fresh := rapid.Bool().Draw(rt, "fresh")
		generation := rapid.Int64Range(0, 8).Draw(rt, "generation")
		from := rapid.Int64Range(0, 8).Draw(rt, "from")
		ledger := &candidateLedger{MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{
			Generation: generation, Fresh: fresh,
		}}
		want := !fresh && generation >= db.BaselineGeneration && from > generation
		if got := ledger.needsChain(from); got != want {
			rt.Fatalf("needsChain(from=%d,gen=%d,fresh=%v)=%v want %v", from, generation, fresh, got, want)
		}
		var nilLedger *candidateLedger
		if nilLedger.needsChain(from) {
			rt.Fatal("nil ledger must not need a chain")
		}
	})
}
