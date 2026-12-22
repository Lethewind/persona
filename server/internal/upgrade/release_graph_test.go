package upgrade

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// stableTagPattern matches only released stable versions (vX.Y.Z), excluding
// prereleases such as v0.10.1-beta.1 which never carry a stable policy snapshot.
var stableTagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// gitStableTags enumerates the strict vX.Y.Z stable tags present in this
// checkout. A shallow CI clone may carry no tags at all; the caller skips in
// that case, because an empty tag list is not evidence of full coverage.
func gitStableTags(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("git", "tag", "--list").Output()
	if err != nil {
		t.Skipf("git tag enumeration unavailable: %v", err)
	}
	var tags []string
	for _, tag := range strings.Fields(string(out)) {
		if stableTagPattern.MatchString(tag) {
			tags = append(tags, tag)
		}
	}
	if len(tags) == 0 {
		t.Skip("checkout carries no strict stable tags; tag coverage cannot be verified")
	}
	slices.Sort(tags)
	return tags
}

// The embedded ledger is self-validating (canonical snapshot SHA-256), but the
// evidence it records must also match the actual tagged commits. When the test
// checkout has the tags, re-derive every verified node straight from git.
func TestReleaseLedgerMatchesTaggedCommits(t *testing.T) {
	l, err := loadReleaseLedger()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range l.Verified {
		if _, err := exec.Command("git", "rev-parse", n.Tag+"^{commit}").Output(); err != nil {
			t.Skipf("tag %s not present in this checkout: %v", n.Tag, err)
		}
		sha, err := exec.Command("git", "rev-parse", n.Tag+"^{commit}").Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(sha)) != n.Commit {
			t.Fatalf("%s commit ledger=%s git=%s", n.Tag, n.Commit, strings.TrimSpace(string(sha)))
		}
		raw, err := exec.Command("git", "show", n.Tag+":server/internal/upgrade/testdata/release-policy.json").Output()
		if err != nil {
			t.Fatalf("%s snapshot missing at tag: %v", n.Tag, err)
		}
		if got := fmtSHA256(raw); got != n.SnapshotSHA256 {
			t.Fatalf("%s snapshot hash ledger=%s git=%s", n.Tag, n.SnapshotSHA256, got)
		}
	}
}

func TestReleaseLedgerCoverageIsExactlyTheStableTags(t *testing.T) {
	l, err := loadReleaseLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Verified) != 5 {
		t.Fatalf("verified nodes = %d, want 5", len(l.Verified))
	}
	wantVerified := []string{"v0.20.0", "v0.21.0", "v0.22.0", "v0.23.0", "v0.24.0"}
	for i, want := range wantVerified {
		if l.Verified[i].Tag != want {
			t.Fatalf("verified[%d] = %s, want %s", i, l.Verified[i].Tag, want)
		}
	}
	if len(l.MissingEvidence) != 28 {
		t.Fatalf("missing evidence entries = %d, want 28", len(l.MissingEvidence))
	}
	// The oldest tags through v0.19.0 are precisely the pre-snapshot era and
	// must each be called out, never silently omitted or fabricated as edges.
	wantMissing := map[string]bool{}
	for _, g := range l.MissingEvidence {
		if g.Reason == "" {
			t.Fatalf("%s missing-evidence entry has no reason", g.Tag)
		}
		if _, dup := wantMissing[g.Tag]; dup {
			t.Fatalf("duplicate missing entry %s", g.Tag)
		}
		wantMissing[g.Tag] = true
	}
	for _, tag := range []string{"v0.1.0", "v0.9.1", "v0.10.1", "v0.16.0", "v0.17.0", "v0.18.0", "v0.19.0"} {
		if !wantMissing[tag] {
			t.Errorf("expected %s in missing_evidence", tag)
		}
	}
	for _, tag := range wantVerified {
		if wantMissing[tag] {
			t.Errorf("%s must not be both verified and missing", tag)
		}
	}
	// Enumerate the actual stable tags in Git and require the ledger's verified
	// plus missing-evidence union to cover exactly them. Hard-coded counts alone
	// would let a newly tagged stable release be omitted from both arrays.
	gitTags := gitStableTags(t)
	ledgerTags := map[string]bool{}
	for _, n := range l.Verified {
		ledgerTags[n.Tag] = true
	}
	for tag := range wantMissing {
		ledgerTags[tag] = true
	}
	for _, tag := range gitTags {
		if !ledgerTags[tag] {
			t.Errorf("stable tag %s is absent from both verified and missing_evidence", tag)
		}
	}
	for tag := range ledgerTags {
		if !slices.Contains(gitTags, tag) {
			t.Errorf("ledger records %s but this checkout has no such strict stable tag", tag)
		}
	}
	if len(gitTags) != len(ledgerTags) {
		t.Errorf("tag coverage count: git=%d ledger=%d", len(gitTags), len(ledgerTags))
	}
}

func TestVerifyReleaseLedgerReachability(t *testing.T) {
	report, err := VerifyReleaseLedger()
	if err != nil {
		t.Fatal(err)
	}
	if report.VerifiedCount() != 5 || report.MissingEvidenceCount() != 28 {
		t.Fatalf("report counts = %d/%d", report.VerifiedCount(), report.MissingEvidenceCount())
	}
	if len(report.Paths()) != 5 {
		t.Fatalf("paths = %d, want one per verified node: %+v", len(report.Paths()), report.Paths())
	}
	for tag, path := range report.Paths() {
		if len(path) < 2 || path[0] != tag || path[len(path)-1] != headNodeTag {
			t.Fatalf("path for %s invalid: %v", tag, path)
		}
		t.Logf("%s reaches HEAD via %s", tag, strings.Join(path, " -> "))
	}
	// The bridge pin must be the v0.20.0 anchor across v0.21, v0.22, v0.23, v0.24 and HEAD.
	wantTail := []string{"", "v0.20.0", "v0.20.0", "v0.20.0", "v0.20.0", "v0.20.0"}
	if strings.Join(report.BridgeAdvancement(), ",") != strings.Join(wantTail, ",") {
		t.Fatalf("bridge sequence = %v, want %v", report.BridgeAdvancement(), wantTail)
	}
	// The JSON gate output must keep the stable snake_case wire shape.
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Verified      int                 `json:"verified"`
		Missing       int                 `json:"missing_evidence"`
		Paths         map[string][]string `json:"paths"`
		BridgeAdvance []string            `json:"bridge_advancement"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Verified != 5 || wire.Missing != 28 || len(wire.Paths) != 5 {
		t.Fatalf("JSON report shape wrong: %s", body)
	}
}

func TestReleaseGraphBFSIsDeterministicAndFast(t *testing.T) {
	l, err := loadReleaseLedger()
	if err != nil {
		t.Fatal(err)
	}
	current, err := CurrentReleasePolicy()
	if err != nil {
		t.Fatal(err)
	}
	nodes := []policyNode{}
	for _, n := range l.Verified {
		p := n.Policy
		p.format = n.PreflightFormat
		nodes = append(nodes, policyNode{tag: n.Tag, version: parseLedgerVersion(strings.TrimPrefix(n.Tag, "v")), policy: p})
	}
	nodes = append(nodes, policyNode{tag: headNodeTag, version: [3]int{99, 0, 0}, policy: current})
	g, err := buildReleaseGraph(nodes)
	if err != nil {
		t.Fatal(err)
	}
	want, err := g.shortestPath("v0.20.0", headNodeTag)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 2000 {
		got, err := g.shortestPath("v0.20.0", headNodeTag)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("BFS nondeterministic: %v vs %v", got, want)
		}
	}
	elapsed := time.Since(start)
	t.Logf("2000 BFS runs over %d nodes took %s (single ~%s)", len(g.nodes), elapsed, elapsed/2000)
	if elapsed > 250*time.Millisecond {
		t.Fatalf("BFS too slow: 2000 runs took %s", elapsed)
	}
}

func TestReleaseGraphBridgeSplitsDualRaise(t *testing.T) {
	// Axis A raises the client floor; axis B raises the Hub read minimum. The
	// direct A->C hop is a forbidden dual raise, but an intermediate release
	// that raises only one axis at a time yields a legal bridged path.
	base := releasePolicy{
		Schema:            1,
		Protocol:          1,
		MinClientProtocol: 1,
		Hub:               releaseTrack{Read: [2]int64{1, 2}, Write: [2]int64{1, 2}},
		Manager:           releaseTrack{Read: [2]int64{1, 1}, Write: [2]int64{1, 1}},
	}
	base.format = preflightFormat
	clientStep := base
	clientStep.MinClientProtocol = 2
	dbStep := clientStep
	dbStep.Hub.Read[0] = 2
	dbStep.Hub.Read[1] = 2
	dbStep.Hub.Write[0] = 2
	dbStep.Hub.Write[1] = 2

	direct := base
	direct.MinClientProtocol = 2
	direct.Hub.Read[0] = 2
	direct.Hub.Read[1] = 2
	direct.Hub.Write[0] = 2
	direct.Hub.Write[1] = 2
	if legalTransition(base, direct) {
		t.Fatal("a dual client+database raise must not be a legal edge")
	}

	bridgeGraph, err := buildReleaseGraph([]policyNode{
		{tag: "v1.0.0", version: [3]int{1, 0, 0}, policy: base},
		{tag: "v1.1.0", version: [3]int{1, 1, 0}, policy: clientStep},
		{tag: "v1.2.0", version: [3]int{1, 2, 0}, policy: dbStep},
	})
	if err != nil {
		t.Fatal(err)
	}
	path, err := bridgeGraph.shortestPath("v1.0.0", "v1.2.0")
	if err != nil {
		t.Fatalf("legal split path must exist: %v", err)
	}
	if strings.Join(path, "->") != "v1.0.0->v1.1.0->v1.2.0" {
		t.Fatalf("bridged path = %v", path)
	}

	// With no intermediate split, the dual-raise pair is disconnected.
	bareGraph, err := buildReleaseGraph([]policyNode{
		{tag: "v1.0.0", version: [3]int{1, 0, 0}, policy: base},
		{tag: "v1.2.0", version: [3]int{1, 2, 0}, policy: direct},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bareGraph.shortestPath("v1.0.0", "v1.2.0"); err == nil {
		t.Fatal("dual-raise-only graph must have no legal path")
	}
}

// TestBetaNilPreviousUsesLedgerBaseline closes the beta/prerelease bypass: a
// beta with no explicit previous_stable is checked against the newest verified
// stable policy instead of skipping the single-axis rule.
func TestBetaNilPreviousUsesLedgerBaseline(t *testing.T) {
	baseline, tag, err := LatestVerifiedReleasePolicy()
	if err != nil {
		t.Fatal(err)
	}
	if tag != "v0.24.0" {
		t.Fatalf("ledger baseline = %s, want v0.24.0", tag)
	}
	dual := baseline
	dual.MinClientProtocol = baseline.MinClientProtocol + 1
	dual.Hub.Read[0] = baseline.Hub.Read[0] + 1
	dual.Hub.Read[1] = dual.Hub.Read[0]
	beta := releasePlan{Version: "0.23.0-beta.1", Channel: "beta", Bridge: "none"}
	if _, err := ValidateReleaseTransition(nil, dual, beta); err == nil ||
		!strings.Contains(err.Error(), "same release") {
		t.Fatalf("beta nil-previous dual raise must be rejected, got %v", err)
	}
	// A beta with an explicit previous stable keeps the same guard.
	if _, err := ValidateReleaseTransition(&baseline, dual, beta); err == nil ||
		!strings.Contains(err.Error(), "same release") {
		t.Fatalf("beta explicit-previous dual raise must be rejected, got %v", err)
	}
	// A single-axis client raise is not a dual raise; it reaches the bridge
	// switch and is rejected only because bridge=none is breaking.
	clientOnly := baseline
	clientOnly.MinClientProtocol = baseline.MinClientProtocol + 1
	if _, err := ValidateReleaseTransition(nil, clientOnly, beta); err == nil ||
		strings.Contains(err.Error(), "same release") {
		t.Fatalf("single-axis beta raise should pass the axis guard, got %v", err)
	}
}

func TestBridgeAdvancementRejectsBackwardAnchor(t *testing.T) {
	l := releaseLedger{Verified: []ledgerReleaseNode{
		{Tag: "v1.0.0", Policy: releasePolicy{RecommendedBridge: "v0.9.0"}},
		{Tag: "v1.1.0", Policy: releasePolicy{RecommendedBridge: "v0.8.0"}},
	}}
	current := releasePolicy{RecommendedBridge: "v0.9.0"}
	if err := verifyBridgeAdvancement(l, current); err == nil ||
		!strings.Contains(err.Error(), "backward") {
		t.Fatalf("backward anchor must be rejected, got %v", err)
	}
	good := releaseLedger{Verified: []ledgerReleaseNode{
		{Tag: "v0.20.0", Policy: releasePolicy{RecommendedBridge: ""}},
		{Tag: "v0.21.0", Policy: releasePolicy{RecommendedBridge: "v0.20.0"}},
		{Tag: "v0.22.0", Policy: releasePolicy{RecommendedBridge: "v0.20.0"}},
	}}
	if err := verifyBridgeAdvancement(good, releasePolicy{RecommendedBridge: "v0.20.0"}); err != nil {
		t.Fatalf("pinned anchor sequence must pass: %v", err)
	}
}

// TestRapidMultiGenerationGraphReachability builds bounded legal multi-generation
// sequences where each step moves at most one axis, then proves every node
// reaches the terminal and every graph edge respects the single-axis rule.
func TestRapidMultiGenerationGraphReachability(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 8).Draw(rt, "chainLength")
		policies := make([]releasePolicy, 0, n+1)
		cur := releasePolicy{
			Schema: 1, Protocol: 1, format: preflightFormat,
			Hub:     releaseTrack{Read: [2]int64{1, 2}, Write: [2]int64{1, 2}},
			Manager: releaseTrack{Read: [2]int64{1, 1}, Write: [2]int64{1, 1}},
		}
		cur.MinClientProtocol = rapid.IntRange(0, 1).Draw(rt, "startClient")
		versions := make([][3]int, 0, n+1)
		tags := make([]string, 0, n+1)
		for i := 0; i <= n; i++ {
			policies = append(policies, cur)
			versions = append(versions, [3]int{1, i, 0})
			tags = append(tags, "v1."+strconv.Itoa(i)+".0")
			if i == n {
				break
			}
			axis := rapid.IntRange(0, 2).Draw(rt, "axis")
			switch axis {
			case 0: // client floor only
				cur.MinClientProtocol++
			case 1: // hub database minimum only
				cur.Hub.Read[0]++
				cur.Hub.Write[0]++
				cur.Hub.Read[1] = max(cur.Hub.Read[1], cur.Hub.Read[0])
				cur.Hub.Write[1] = max(cur.Hub.Write[1], cur.Hub.Write[0])
			default: // manager cutover predecessor only
				cur.Manager.From++
			}
		}
		nodes := make([]policyNode, 0, len(policies))
		for i, p := range policies {
			nodes = append(nodes, policyNode{tag: tags[i], version: versions[i], policy: p})
		}
		g, err := buildReleaseGraph(nodes)
		if err != nil {
			rt.Fatalf("legal chain rejected: %v", err)
		}
		last := tags[len(tags)-1]
		for _, tag := range tags[:len(tags)-1] {
			path, err := g.shortestPath(tag, last)
			if err != nil {
				rt.Fatalf("node %s cannot reach terminal: %v", tag, err)
			}
			for i := 0; i+1 < len(path); i++ {
				a := g.nodes[g.byTag[path[i]]].policy
				b := g.nodes[g.byTag[path[i+1]]].policy
				if transitionRaisesBoth(a, b) {
					rt.Fatalf("path edge %s->%s dual-raises", path[i], path[i+1])
				}
			}
		}
		// Every adjacency edge the graph emits must itself be single-axis legal.
		for i, next := range g.adj {
			for _, j := range next {
				if transitionRaisesBoth(g.nodes[i].policy, g.nodes[j].policy) {
					rt.Fatalf("illegal edge emitted %s->%s", g.nodes[i].tag, g.nodes[j].tag)
				}
			}
		}
	})
}
